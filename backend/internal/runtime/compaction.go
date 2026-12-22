package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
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

type CompactSessionResult struct {
	SessionID        string
	EventsSummarized int
	TokensBefore     int64
	TokensAfter      int64
	ContextWindow    int
	Summary          string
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
	highWatermark  float64
	lowWatermark   float64
	lowTargetChars int
	instructions   string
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
				_, _ = fmt.Fprintf(&transcript, "[%s]: %s\n", author, p.Text)
			} else if p.FunctionCall != nil {
				_, _ = fmt.Fprintf(&transcript, "[%s tool_call]: %s\n", author, p.FunctionCall.Name)
			} else if p.FunctionResponse != nil {
				_, _ = fmt.Fprintf(&transcript, "[%s tool_result]: %s\n", author, p.FunctionResponse.Name)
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
		focus := ""
		if strings.TrimSpace(s.instructions) != "" {
			focus = "Additional operator focus: " + strings.TrimSpace(s.instructions) + "\n"
		}
		prompt := fmt.Sprintf(
			"Summarize the conversation history below into structured markdown sections:\n"+
				"## Task Goal\n## Modified Files\n## Verbatim Decisions & Facts\n## Open Blockers\n"+
				"Carry forward all concrete values, paths, IDs, and decisions VERBATIM (do not generalize).\n"+
				"%sStay under %d characters.\n\n%s",
			focus, s.lowTargetChars, rawTx,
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
		hw := s.highWatermark
		if hw <= 0 {
			hw = compactionHighWatermark
		}
		lw := s.lowWatermark
		if lw <= 0 {
			lw = compactionLowWatermark
		}
		s.pub.PublishEvent("run.compacted", "", s.sessionID, s.runID, map[string]any{
			"run_id":            s.runID,
			"session_id":        s.sessionID,
			"n_ctx":             s.nCtx,
			"high_watermark":    hw,
			"low_watermark":     lw,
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

func resolveCompactionWatermarks(nCtx int, highWatermark float64) (int, float64, float64, int, int) {
	if nCtx < 256 {
		nCtx = 256
	}
	hw := highWatermark
	if hw <= 0 {
		hw = compactionHighWatermark
	}
	if hw < 0.30 {
		hw = 0.30
	}
	if hw > 0.95 {
		hw = 0.95
	}
	lw := math.Max(0.15, math.Min(0.45, hw*0.45))
	highThreshold := int(float64(nCtx) * hw)
	if highThreshold < 64 {
		highThreshold = 64
	}
	lowTargetChars := int(float64(nCtx) * lw * 4)
	if lowTargetChars < 256 {
		lowTargetChars = 256
	}
	if lowTargetChars > 24000 {
		lowTargetChars = 24000
	}
	return nCtx, hw, lw, highThreshold, lowTargetChars
}

func buildWatermarkedCompaction(
	ctx context.Context,
	gw *gateway.Service,
	scanner *guard.Scanner,
	pub policy.EventPublisher,
	llm model.LLM,
	modelAlias, sessionID, runID string,
	overrideNCtx int,
	autoCompact bool,
	highWatermark float64,
	extraInstructions string,
) *compaction.Config {
	if !autoCompact {
		return nil
	}
	nCtx := overrideNCtx
	if nCtx <= 0 {
		if gw != nil {
			nCtx = gw.ContextWindowFor(ctx, strings.TrimPrefix(modelAlias, "aid/"))
		} else {
			nCtx = 32768
		}
	}
	nCtx, hw, lw, highThreshold, lowTargetChars := resolveCompactionWatermarks(nCtx, highWatermark)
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
			highWatermark:  hw,
			lowWatermark:   lw,
			lowTargetChars: lowTargetChars,
			instructions:   strings.TrimSpace(extraInstructions),
		},
	}
}

func estimateContentTokens(c *genai.Content) int64 {
	if c == nil {
		return 0
	}
	var chars int
	for _, p := range c.Parts {
		if p == nil || p.Thought {
			continue
		}
		chars += len(p.Text)
		if p.FunctionCall != nil {
			chars += len(p.FunctionCall.Name) + 16
			for k, v := range p.FunctionCall.Args {
				chars += len(k) + len(fmt.Sprint(v))
			}
		}
		if p.FunctionResponse != nil {
			chars += len(p.FunctionResponse.Name) + 16
			for k, v := range p.FunctionResponse.Response {
				chars += len(k) + len(fmt.Sprint(v))
			}
		}
	}
	if chars == 0 {
		return 0
	}
	toks := int64(chars / 4)
	if toks < 1 {
		toks = 1
	}
	return toks
}

func estimateEventTokens(ev *session.Event) int64 {
	if ev == nil {
		return 0
	}
	if ev.Actions.Compaction != nil {
		return estimateContentTokens(ev.Actions.Compaction.CompactedContent)
	}
	return estimateContentTokens(ev.Content)
}

// SessionContextStats computes estimated active context tokens (respecting the
// latest compaction checkpoint) and resolves the cached context window nCtx
// without blocking list/snapshot calls on uncached HTTP /props probes.
func (m *Manager) SessionContextStats(ctx context.Context, sessionID, modelAlias string) (int64, int) {
	alias := strings.TrimSpace(modelAlias)
	if alias == "" {
		if len(m.cfg.Routes) > 0 {
			alias = m.cfg.Routes[0].Alias
		} else {
			alias = "local-gpu/auto"
		}
	}
	alias = strings.TrimPrefix(alias, "aid/")
	nCtx := m.compactionNCtxOverride
	if nCtx <= 0 {
		if m.gw != nil {
			probeCtx, cancel := context.WithCancel(ctx)
			cancel()
			nCtx = m.gw.ContextWindowFor(probeCtx, alias)
		} else {
			nCtx = 32768
		}
	}
	if nCtx < 256 {
		nCtx = 256
	}
	rows, err := m.store.ListADKEvents(ctx, sessionID)
	if err != nil || len(rows) == 0 {
		return 0, nCtx
	}
	var latestCP *session.Event
	latestCPIdx := -1
	for i := len(rows) - 1; i >= 0; i-- {
		if !rows[i].IsCheckpoint {
			continue
		}
		var ev session.Event
		if err := json.Unmarshal([]byte(rows[i].PayloadJSON), &ev); err != nil {
			continue
		}
		if ev.Actions.Compaction != nil {
			latestCP = &ev
			latestCPIdx = i
			break
		}
	}
	var total int64
	var cutoff time.Time
	if latestCP != nil && latestCP.Actions.Compaction != nil {
		total += estimateContentTokens(latestCP.Actions.Compaction.CompactedContent)
		cutoff = latestCP.Actions.Compaction.EndTimestamp
	}
	for i, row := range rows {
		if i == latestCPIdx {
			continue
		}
		var ev session.Event
		if err := json.Unmarshal([]byte(row.PayloadJSON), &ev); err != nil {
			if latestCP == nil || i > latestCPIdx {
				total += int64(len(row.PayloadJSON) / 4)
			}
			continue
		}
		if ev.Actions.Compaction != nil || ev.Partial {
			continue
		}
		if latestCP != nil {
			if !cutoff.IsZero() {
				if !ev.Timestamp.After(cutoff) {
					continue
				}
			} else if i <= latestCPIdx {
				continue
			}
		}
		total += estimateEventTokens(&ev)
	}
	return total, nCtx
}

// CompactSession summarizes older active session events into a persisted ADK
// compaction checkpoint while retaining the newest retainEvents events.
func (m *Manager) CompactSession(ctx context.Context, sessionID, modelAlias, instructions string, retainEvents int) (CompactSessionResult, error) {
	rec, err := m.store.GetSession(ctx, sessionID)
	if err != nil {
		return CompactSessionResult{}, err
	}
	got, err := m.sessions.Get(ctx, &session.GetRequest{
		AppName:   rec.AgentName,
		UserID:    defaultUserID,
		SessionID: sessionID,
	})
	if err != nil {
		return CompactSessionResult{}, err
	}
	alias := strings.TrimSpace(modelAlias)
	if alias == "" {
		live := m.SessionLiveSnapshot(sessionID)
		alias = live.ActiveModel
	}
	if alias == "" {
		if len(m.cfg.Routes) > 0 {
			alias = "aid/" + m.cfg.Routes[0].Alias
		} else {
			alias = "aid/local-gpu/auto"
		}
	}
	nCtx := m.compactionNCtxOverride
	if nCtx <= 0 {
		if m.gw != nil {
			nCtx = m.gw.ContextWindowFor(ctx, strings.TrimPrefix(alias, "aid/"))
		} else {
			nCtx = 32768
		}
	}
	nCtx, hw, lw, _, lowTargetChars := resolveCompactionWatermarks(nCtx, compactionHighWatermark)

	allLen := got.Session.Events().Len()
	var latestCP *session.Event
	var nonCP []*session.Event
	for i := 0; i < allLen; i++ {
		ev := got.Session.Events().At(i)
		if ev == nil || ev.Partial {
			continue
		}
		if ev.Actions.Compaction != nil {
			latestCP = ev
		}
	}
	var cutoff time.Time
	var tokensBefore int64
	if latestCP != nil && latestCP.Actions.Compaction != nil {
		tokensBefore += estimateContentTokens(latestCP.Actions.Compaction.CompactedContent)
		cutoff = latestCP.Actions.Compaction.EndTimestamp
	}
	for i := 0; i < allLen; i++ {
		ev := got.Session.Events().At(i)
		if ev == nil || ev.Partial || ev.Actions.Compaction != nil {
			continue
		}
		if !cutoff.IsZero() && !ev.Timestamp.After(cutoff) {
			continue
		}
		nonCP = append(nonCP, ev)
		tokensBefore += estimateEventTokens(ev)
	}

	if retainEvents < 0 {
		retainEvents = 2
	}
	if len(nonCP) <= retainEvents || len(nonCP) == 0 {
		return CompactSessionResult{
			SessionID:        sessionID,
			EventsSummarized: 0,
			TokensBefore:     tokensBefore,
			TokensAfter:      tokensBefore,
			ContextWindow:    nCtx,
		}, nil
	}

	split := len(nonCP) - retainEvents
	older := nonCP[:split]
	retained := nonCP[split:]

	var toSummarize []*session.Event
	if latestCP != nil && latestCP.Actions.Compaction != nil && latestCP.Actions.Compaction.CompactedContent != nil {
		toSummarize = append(toSummarize, &session.Event{
			Author:    "checkpoint",
			Content:   latestCP.Actions.Compaction.CompactedContent,
			Timestamp: latestCP.Actions.Compaction.StartTimestamp,
		})
	}
	toSummarize = append(toSummarize, older...)

	startTS := older[0].Timestamp
	if latestCP != nil && latestCP.Actions.Compaction != nil && !latestCP.Actions.Compaction.StartTimestamp.IsZero() {
		startTS = latestCP.Actions.Compaction.StartTimestamp
	}
	endTS := older[len(older)-1].Timestamp
	if len(retained) > 0 && !retained[0].Timestamp.After(endTS) {
		endTS = retained[0].Timestamp.Add(-time.Nanosecond)
	}

	var llm model.LLM
	if m.modelFactory != nil {
		llm = m.modelFactory(alias, sessionID)
	}
	sum := &structuredSummarizer{
		llm:            llm,
		scanner:        m.scanner,
		pub:            m.pub,
		sessionID:      sessionID,
		runID:          "compact_" + newRunID(),
		nCtx:           nCtx,
		highWatermark:  hw,
		lowWatermark:   lw,
		lowTargetChars: lowTargetChars,
		instructions:   strings.TrimSpace(instructions),
	}
	res, err := sum.SummarizeEvents(ctx, toSummarize)
	if err != nil {
		return CompactSessionResult{}, err
	}
	compEv := &session.Event{
		Author:    "aid",
		Timestamp: time.Now(),
		Actions: session.EventActions{
			Compaction: &session.EventCompaction{
				StartTimestamp:   startTS,
				EndTimestamp:     endTS,
				CompactedContent: res.Content,
			},
		},
	}
	if err := m.sessions.AppendEvent(ctx, got.Session, compEv); err != nil {
		return CompactSessionResult{}, err
	}

	var summaryText string
	if res.Content != nil {
		var parts []string
		for _, p := range res.Content.Parts {
			if p != nil && p.Text != "" {
				parts = append(parts, p.Text)
			}
		}
		summaryText = strings.Join(parts, "\n")
	}
	tokensAfter := estimateContentTokens(res.Content)
	for _, ev := range retained {
		tokensAfter += estimateEventTokens(ev)
	}
	return CompactSessionResult{
		SessionID:        sessionID,
		EventsSummarized: len(older),
		TokensBefore:     tokensBefore,
		TokensAfter:      tokensAfter,
		ContextWindow:    nCtx,
		Summary:          summaryText,
	}, nil
}
