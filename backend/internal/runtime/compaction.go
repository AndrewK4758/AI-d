package runtime

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/ak/aid/backend/internal/gateway"
	"github.com/ak/aid/backend/internal/gateway/guard"
	"github.com/ak/aid/backend/internal/runtime/policy"
	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/session"
	"google.golang.org/adk/v2/session/compaction"
	"google.golang.org/genai"
)

const (
	compactionHighWatermark = 0.75
	compactionLowWatermark  = 0.35
)

type gwEmbedAdapter struct {
	gw *gateway.Service
}

func (a gwEmbedAdapter) Embed(ctx context.Context, inputs []string) ([][]float32, string, error) {
	res, err := a.gw.Embed(ctx, "", inputs)
	if err != nil {
		return nil, "", err
	}
	return res.Vectors, res.Model, nil
}

// structuredSummarizer implements compaction.Summarizer with verbatim-fact
// preservation, fail-closed secret scrubbing, and deterministic fallback.
type structuredSummarizer struct {
	llm            model.LLM
	scanner        *guard.Scanner
	pub            policy.EventPublisher
	sessionID      string
	runID          string
	nCtx           int
	lowTargetChars int
}

var _ compaction.Summarizer = (*structuredSummarizer)(nil)

func (s *structuredSummarizer) SummarizeEvents(ctx context.Context, events []*session.Event) (compaction.SummarizeResult, error) {
	if len(events) == 0 {
		return compaction.SummarizeResult{}, nil
	}
	var transcript strings.Builder
	for _, ev := range events {
		if ev == nil || ev.Content == nil {
			continue
		}
		author := ev.Author
		if author == "" {
			author = "unknown"
		}
		for _, p := range ev.Content.Parts {
			if p == nil || p.Thought {
				continue
			}
			if p.Text != "" {
				fmt.Fprintf(&transcript, "[%s]: %s\n", author, p.Text)
			} else if p.FunctionCall != nil {
				fmt.Fprintf(&transcript, "[%s tool_call]: %s\n", author, p.FunctionCall.Name)
			} else if p.FunctionResponse != nil {
				fmt.Fprintf(&transcript, "[%s tool_result]: %s\n", author, p.FunctionResponse.Name)
			}
		}
	}
	rawTx := transcript.String()
	if s.scanner != nil {
		if sb, _, err := s.scanner.ScrubBytes([]byte(rawTx)); err != nil {
			return compaction.SummarizeResult{}, fmt.Errorf("scrub compaction transcript (fail closed): %w", err)
		} else {
			rawTx = string(sb)
		}
	}

	var summary string
	var usage *genai.GenerateContentResponseUsageMetadata
	if s.llm != nil {
		sumCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		prompt := fmt.Sprintf(
			"Summarize the conversation history below into structured markdown sections:\n"+
				"## Task Goal\n## Modified Files\n## Verbatim Decisions & Facts\n## Open Blockers\n"+
				"Carry forward all concrete values, paths, IDs, and decisions VERBATIM (do not generalize).\n"+
				"Stay under %d characters.\n\n%s",
			s.lowTargetChars, rawTx,
		)
		var llmBuf strings.Builder
		req := &model.LLMRequest{
			Model: s.llm.Name(),
			Contents: []*genai.Content{{
				Role:  genai.RoleUser,
				Parts: []*genai.Part{{Text: prompt}},
			}},
		}
		for resp, err := range s.llm.GenerateContent(sumCtx, req, false) {
			if err != nil {
				llmBuf.Reset()
				break
			}
			if resp != nil {
				if resp.UsageMetadata != nil {
					usage = resp.UsageMetadata
				}
				if resp.Content != nil {
					for _, p := range resp.Content.Parts {
						if p != nil && !p.Thought && p.Text != "" {
							llmBuf.WriteString(p.Text)
						}
					}
				}
			}
		}
		cancel()
		summary = strings.TrimSpace(llmBuf.String())
	}

	if summary == "" {
		summary = buildDeterministicCheckpoint(rawTx, s.lowTargetChars)
	}
	if len(summary) > s.lowTargetChars && s.lowTargetChars > 128 {
		summary = summary[:s.lowTargetChars]
	}
	if s.scanner != nil {
		sb, _, err := s.scanner.ScrubBytes([]byte(summary))
		if err != nil {
			return compaction.SummarizeResult{}, fmt.Errorf("scrub compaction summary (fail closed): %w", err)
		}
		summary = string(sb)
	}

	if s.pub != nil {
		s.pub.PublishEvent("run.compacted", "", s.sessionID, s.runID, map[string]any{
			"run_id":            s.runID,
			"session_id":        s.sessionID,
			"n_ctx":             s.nCtx,
			"high_watermark":    compactionHighWatermark,
			"low_watermark":     compactionLowWatermark,
			"events_summarized": len(events),
			"summary_chars":     len(summary),
		})
	}

	return compaction.SummarizeResult{
		Content: &genai.Content{
			Role:  genai.RoleUser,
			Parts: []*genai.Part{{Text: summary}},
		},
		Usage: usage,
	}, nil
}

func buildDeterministicCheckpoint(transcript string, maxChars int) string {
	lines := strings.Split(strings.TrimSpace(transcript), "\n")
	var sb strings.Builder
	sb.WriteString("## Task Goal & Verbatim Checkpoint\n")
	for _, ln := range lines {
		if strings.TrimSpace(ln) == "" {
			continue
		}
		if sb.Len()+len(ln)+1 > maxChars && sb.Len() > 64 {
			break
		}
		sb.WriteString(ln)
		sb.WriteByte('\n')
	}
	return strings.TrimSpace(sb.String())
}

func buildWatermarkedCompaction(
	ctx context.Context,
	gw *gateway.Service,
	scanner *guard.Scanner,
	pub policy.EventPublisher,
	llm model.LLM,
	modelAlias, sessionID, runID string,
	overrideNCtx int,
) *compaction.Config {
	nCtx := overrideNCtx
	if nCtx <= 0 {
		if gw != nil {
			nCtx = gw.ContextWindowFor(ctx, strings.TrimPrefix(modelAlias, "aid/"))
		} else {
			nCtx = 32768
		}
	}
	if nCtx < 256 {
		nCtx = 256
	}
	highThreshold := int(float64(nCtx) * compactionHighWatermark)
	if highThreshold < 64 {
		highThreshold = 64
	}
	lowTargetChars := int(float64(nCtx) * compactionLowWatermark * 4)
	if lowTargetChars < 256 {
		lowTargetChars = 256
	}
	return &compaction.Config{
		TokenThreshold:     highThreshold,
		EventRetentionSize: 2,
		Summarizer: &structuredSummarizer{
			llm:            llm,
			scanner:        scanner,
			pub:            pub,
			sessionID:      sessionID,
			runID:          runID,
			nCtx:           nCtx,
			lowTargetChars: lowTargetChars,
		},
	}
}
