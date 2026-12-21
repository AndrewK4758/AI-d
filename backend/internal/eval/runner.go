package eval

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/ak/aid/backend/internal/gateway"
	"github.com/ak/aid/backend/internal/gateway/cassette"
	"github.com/ak/aid/backend/internal/gateway/dialect"
	"github.com/ak/aid/backend/internal/gateway/guard"
	"github.com/ak/aid/backend/internal/gateway/ir"
	"github.com/ak/aid/backend/internal/gateway/repair"
	"github.com/ak/aid/backend/internal/store"
)

type EventPublisher interface {
	PublishEvent(topic, traceID, sessionID, runID string, payload map[string]any)
}

type RunSuiteRequest struct {
	SuiteName string
	SuitePath string
	Mode      string   // replay | live
	Models    []string // used in live mode
}

type ModelSummary struct {
	Model          string  `json:"model"`
	Mode           string  `json:"mode"`
	Passed         int64   `json:"passed"`
	Total          int64   `json:"total"`
	ToolAccuracy   float64 `json:"tool_accuracy"`
	SchemaValidity float64 `json:"schema_validity"`
	P50TTFTMS      float64 `json:"p50_ttft_ms"`
	AvgTokPerSec   float64 `json:"avg_tok_per_sec"`
	TotalCostUSD   float64 `json:"total_cost_usd"`
}

type CaseResult struct {
	CassetteSHA256 string          `json:"cassette_sha256"`
	CassetteName   string          `json:"cassette_name"`
	Model          string          `json:"model"`
	Passed         bool            `json:"passed"`
	Scores         []GraderOutcome `json:"scores"`
	Diff           string          `json:"diff,omitempty"`
}

type RunReport struct {
	EvalRunID   string         `json:"eval_run_id"`
	SuiteName   string         `json:"suite_name"`
	Mode        string         `json:"mode"`
	Models      []string       `json:"models"`
	CreatedAtNS int64          `json:"created_at_ns"`
	SummaryRows []ModelSummary `json:"summary_rows"`
	Results     []CaseResult   `json:"results"`
}

type Engine struct {
	gw           *gateway.Service
	store        store.Store
	scanner      *guard.Scanner
	pub          EventPublisher
	suitesDir    string
	cassettesDir string
}

func NewEngine(gw *gateway.Service, st store.Store, sc *guard.Scanner, pub EventPublisher, suitesDir, cassettesDir string) *Engine {
	return &Engine{
		gw:           gw,
		store:        st,
		scanner:      sc,
		pub:          pub,
		suitesDir:    suitesDir,
		cassettesDir: cassettesDir,
	}
}

func (e *Engine) RunSuite(ctx context.Context, req RunSuiteRequest) (*RunReport, error) {
	var suite SuiteConfig
	var suitePath string
	var err error
	if strings.TrimSpace(req.SuitePath) != "" {
		suite, err = LoadSuite(req.SuitePath)
		suitePath = req.SuitePath
	} else {
		suiteName := strings.TrimSpace(req.SuiteName)
		if suiteName == "" {
			suiteName = "tool-repair-v1"
		}
		suite, suitePath, err = FindSuite(e.suitesDir, suiteName)
	}
	if err != nil {
		return nil, err
	}

	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode == "" {
		mode = suite.ModeDefault
	}
	if mode != "replay" && mode != "live" {
		return nil, fmt.Errorf("invalid eval mode %q (expected replay or live)", mode)
	}

	models := req.Models
	if mode == "replay" {
		models = []string{"cassette-baseline"}
	} else if len(models) == 0 {
		return nil, errors.New("live eval mode requires at least one model")
	}

	evalID := newEvalID()
	createdAt := time.Now().UnixNano()
	repoRoot := inferRepoRoot(suitePath)

	var results []CaseResult
	var summaries []ModelSummary

	for _, modelName := range models {
		var passedCount int64
		var toolAccSum, schemaSum, tokSecSum, costSum float64
		var ttfts []float64
		var totalCount int64

		for _, cassPath := range suite.Cassettes {
			resolved := resolveCassettePath(cassPath, repoRoot, e.cassettesDir)
			raw, err := os.ReadFile(resolved)
			if err != nil {
				return nil, fmt.Errorf("read cassette %s: %w", cassPath, err)
			}
			c, err := cassette.ParseJSONL(raw)
			if err != nil {
				return nil, fmt.Errorf("parse cassette %s: %w", cassPath, err)
			}
			parsedReq, err := parseCassetteRequest(c)
			if err != nil {
				return nil, fmt.Errorf("parse cassette request %s: %w", cassPath, err)
			}
			var expectedCalls []ir.ToolCall
			if len(c.RepairedOutput.ToolCalls) > 0 {
				_ = json.Unmarshal(c.RepairedOutput.ToolCalls, &expectedCalls)
			}

			var obs CaseObservation
			obs.Cassette = c
			obs.DeclaredTools = parsedReq.Tools
			obs.ExpectedCalls = expectedCalls
			obs.Mode = mode
			var tokSec float64

			if mode == "replay" {
				started := time.Now()
				obs.Thinking, obs.Text, obs.ToolCalls, obs.Repairs = replayCassetteFSM(c, parsedReq.Tools)
				obs.TTFTMS = float64(time.Since(started).Microseconds()) / 1000.0
			} else {
				if e.gw == nil {
					return nil, errors.New("live eval mode requires Plane 1 gateway")
				}
				started := time.Now()
				reqClone := *parsedReq
				reqClone.CallerTag = "eval-matrix"
				reqClone.Model = modelName
				reqClone.Stream = true
				var thinkBuf, textBuf strings.Builder
				var calls []ir.ToolCall
				var usage ir.UsageMetrics
				var ttft float64
				for ev, gErr := range e.gw.ExecuteIR(ctx, &reqClone) {
					if gErr != nil {
						obs.Text = "ERROR: " + gErr.Error()
						break
					}
					if ttft == 0 && (ev.Type == ir.EventTextDelta || ev.Type == ir.EventThinkingDelta || ev.Type == ir.EventToolCall) {
						ttft = float64(time.Since(started).Microseconds()) / 1000.0
					}
					switch ev.Type {
					case ir.EventThinkingDelta:
						thinkBuf.WriteString(ev.Text)
					case ir.EventTextDelta:
						textBuf.WriteString(ev.Text)
					case ir.EventToolCall:
						if ev.ToolCall != nil {
							calls = append(calls, *ev.ToolCall)
						}
					case ir.EventUsage:
						if ev.Usage != nil {
							usage = *ev.Usage
						}
					}
				}
				obs.Thinking = thinkBuf.String()
				obs.Text = textBuf.String()
				obs.ToolCalls = calls
				obs.TTFTMS = ttft
				obs.CostUSD = usage.EstimatedCostUSD
				if secs := time.Since(started).Seconds(); secs > 0 && usage.OutputTokens > 0 {
					tokSec = float64(usage.OutputTokens) / secs
				}
			}

			outcomes, passed := EvaluateCase(ctx, suite.Graders, obs, e.scanner, e.gw)
			totalCount++
			if passed {
				passedCount++
			}
			ttfts = append(ttfts, obs.TTFTMS)
			costSum += obs.CostUSD
			tokSecSum += tokSec

			var diffMsgs []string
			for _, o := range outcomes {
				if o.Type == "tool_call_match" {
					toolAccSum += o.Score
				} else if o.Type == "json_schema" {
					schemaSum += o.Score
				}
				if !o.Passed && o.Reason != "" {
					diffMsgs = append(diffMsgs, o.Type+": "+o.Reason)
				}
			}
			diffText := strings.Join(diffMsgs, " | ")
			results = append(results, CaseResult{
				CassetteSHA256: c.Header.CassetteSHA256,
				CassetteName:   filepath.Base(resolved),
				Model:          modelName,
				Passed:         passed,
				Scores:         outcomes,
				Diff:           diffText,
			})
			if e.pub != nil {
				e.pub.PublishEvent("eval.progress", "", "", evalID, map[string]any{
					"eval_run_id": evalID,
					"model":       modelName,
					"cassette":    filepath.Base(resolved),
					"passed":      passed,
				})
			}
		}

		p50 := median(ttfts)
		denom := float64(totalCount)
		if denom == 0 {
			denom = 1
		}
		summaries = append(summaries, ModelSummary{
			Model:          modelName,
			Mode:           mode,
			Passed:         passedCount,
			Total:          totalCount,
			ToolAccuracy:   toolAccSum / denom,
			SchemaValidity: schemaSum / denom,
			P50TTFTMS:      p50,
			AvgTokPerSec:   tokSecSum / denom,
			TotalCostUSD:   costSum,
		})
	}

	report := &RunReport{
		EvalRunID:   evalID,
		SuiteName:   suite.Suite,
		Mode:        mode,
		Models:      models,
		CreatedAtNS: createdAt,
		SummaryRows: summaries,
		Results:     results,
	}

	if e.store != nil {
		mj, _ := json.Marshal(models)
		sj, _ := json.Marshal(summaries)
		_ = e.store.RecordEvalRun(ctx, store.EvalRunRecord{
			EvalRunID:   evalID,
			SuiteName:   suite.Suite,
			Mode:        mode,
			ModelsJSON:  string(mj),
			SummaryJSON: string(sj),
			CreatedAtNS: createdAt,
		})
		for _, r := range results {
			scj, _ := json.Marshal(r.Scores)
			dj, _ := json.Marshal(map[string]string{"diff": r.Diff, "cassette_name": r.CassetteName})
			_ = e.store.RecordEvalResult(ctx, store.EvalResultRecord{
				EvalRunID:      evalID,
				CassetteSHA256: r.CassetteSHA256,
				Model:          r.Model,
				Passed:         r.Passed,
				ScoresJSON:     string(scj),
				DiffJSON:       string(dj),
			})
		}
	}

	if e.pub != nil {
		e.pub.PublishEvent("eval.completed", "", "", evalID, map[string]any{
			"eval_run_id": evalID,
			"suite_name":  suite.Suite,
			"mode":        mode,
			"models":      models,
		})
	}
	return report, nil
}

func (e *Engine) GetRun(ctx context.Context, evalRunID string) (*RunReport, error) {
	if e.store == nil {
		return nil, store.ErrNotFound
	}
	rec, err := e.store.GetEvalRun(ctx, evalRunID)
	if err != nil {
		return nil, err
	}
	var models []string
	var summaries []ModelSummary
	_ = json.Unmarshal([]byte(rec.ModelsJSON), &models)
	_ = json.Unmarshal([]byte(rec.SummaryJSON), &summaries)
	resRecs, err := e.store.ListEvalResults(ctx, evalRunID)
	if err != nil {
		return nil, err
	}
	results := make([]CaseResult, 0, len(resRecs))
	for _, rr := range resRecs {
		var scores []GraderOutcome
		var diffObj struct {
			Diff         string `json:"diff"`
			CassetteName string `json:"cassette_name"`
		}
		_ = json.Unmarshal([]byte(rr.ScoresJSON), &scores)
		_ = json.Unmarshal([]byte(rr.DiffJSON), &diffObj)
		results = append(results, CaseResult{
			CassetteSHA256: rr.CassetteSHA256,
			CassetteName:   diffObj.CassetteName,
			Model:          rr.Model,
			Passed:         rr.Passed,
			Scores:         scores,
			Diff:           diffObj.Diff,
		})
	}
	return &RunReport{
		EvalRunID:   rec.EvalRunID,
		SuiteName:   rec.SuiteName,
		Mode:        rec.Mode,
		Models:      models,
		CreatedAtNS: rec.CreatedAtNS,
		SummaryRows: summaries,
		Results:     results,
	}, nil
}

func (e *Engine) ListRuns(ctx context.Context) ([]store.EvalRunRecord, error) {
	if e.store == nil {
		return nil, nil
	}
	return e.store.ListEvalRuns(ctx, 50)
}

func parseCassetteRequest(c cassette.Cassette) (*ir.Request, error) {
	switch ir.Dialect(c.Header.IngressDialect) {
	case ir.DialectAnthropic:
		return dialect.ParseAnthropicRequest(c.Request.Body)
	case ir.DialectOpenAIResponses:
		return dialect.ParseOpenAIResponsesRequest(c.Request.Body)
	case ir.DialectGemini:
		return dialect.ParseGeminiRequest(c.Header.ModelServed, c.Request.Body)
	default:
		return dialect.ParseOpenAIChatRequest(c.Request.Body)
	}
}

func replayCassetteFSM(c cassette.Cassette, tools []ir.ToolDef) (string, string, []ir.ToolCall, []string) {
	fsm := repair.NewFSM(repair.Options{DeclaredTools: tools})
	var thinking, text strings.Builder
	var calls []ir.ToolCall
	collect := func(ev ir.StreamEvent) {
		switch ev.Type {
		case ir.EventThinkingDelta:
			thinking.WriteString(ev.Text)
		case ir.EventTextDelta:
			text.WriteString(ev.Text)
		case ir.EventToolCall:
			if ev.ToolCall != nil {
				calls = append(calls, *ev.ToolCall)
			}
		}
	}
	eg := ir.Dialect(c.Header.EgressDialect)
	oaiParser := dialect.NewOpenAIStreamParser()
	for _, ch := range c.Chunks {
		data := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(ch.Raw), "data: "))
		var evs []ir.StreamEvent
		switch eg {
		case ir.DialectAnthropic:
			evs, _ = dialect.ParseAnthropicSSEEvent("", data)
		case ir.DialectOpenAIResponses:
			evs, _ = dialect.ParseOpenAIResponsesSSEEvent("", data)
		case ir.DialectGemini:
			evs, _ = dialect.ParseGeminiSSEData(data)
		default:
			evs, _ = oaiParser.Feed(data)
		}
		for _, ev := range evs {
			if ev.Type == ir.EventTextDelta {
				for _, pe := range fsm.Feed(ev.Text) {
					collect(pe)
				}
			} else {
				collect(ev)
			}
		}
	}
	for _, ev := range oaiParser.Flush() {
		if ev.Type == ir.EventDone {
			for _, pe := range fsm.Flush() {
				collect(pe)
			}
		}
		collect(ev)
	}
	for _, pe := range fsm.Flush() {
		collect(pe)
	}
	return thinking.String(), text.String(), calls, fsm.Repairs()
}

func inferRepoRoot(suitePath string) string {
	dir := filepath.Dir(suitePath)
	return filepath.Clean(filepath.Join(dir, "..", ".."))
}

func resolveCassettePath(p, repoRoot, cassettesDir string) string {
	if filepath.IsAbs(p) {
		return p
	}
	if _, err := os.Stat(p); err == nil {
		return p
	}
	if repoRoot != "" {
		cand := filepath.Join(repoRoot, p)
		if _, err := os.Stat(cand); err == nil {
			return cand
		}
	}
	if cassettesDir != "" {
		cand := filepath.Join(cassettesDir, filepath.Base(p))
		if _, err := os.Stat(cand); err == nil {
			return cand
		}
	}
	return p
}

func median(vals []float64) float64 {
	if len(vals) == 0 {
		return 0
	}
	cp := make([]float64, len(vals))
	copy(cp, vals)
	sort.Float64s(cp)
	mid := len(cp) / 2
	if len(cp)%2 == 0 {
		return (cp[mid-1] + cp[mid]) / 2
	}
	return cp[mid]
}

func newEvalID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "eval_" + hex.EncodeToString(b[:])
}
