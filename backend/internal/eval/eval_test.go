package eval_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ak/aid/backend/internal/config"
	"github.com/ak/aid/backend/internal/eval"
	"github.com/ak/aid/backend/internal/gateway"
	"github.com/ak/aid/backend/internal/gateway/guard"
	"github.com/ak/aid/backend/internal/gateway/ir"
	"github.com/ak/aid/backend/internal/store/sqlite"
)

func evalsBaseDir(t *testing.T) string {
	t.Helper()
	candidates := []string{
		filepath.Join("..", "..", "..", "evals"),
		"evals",
	}
	if rf := os.Getenv("RUNFILES_DIR"); rf != "" {
		candidates = append([]string{filepath.Join(rf, "_main", "evals")}, candidates...)
	}
	for _, c := range candidates {
		if info, err := os.Stat(filepath.Join(c, "suites")); err == nil && info.IsDir() {
			return c
		}
	}
	t.Fatalf("could not locate evals directory; tried %v", candidates)
	return ""
}

func TestReplaySuiteToolRepairV1(t *testing.T) {
	ctx := context.Background()
	base := evalsBaseDir(t)
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "eval.db"))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	defer func() { _ = db.Close() }()
	sc, _ := guard.NewScanner(guard.ModeRedact, nil)
	eng := eval.NewEngine(nil, db, sc, nil, filepath.Join(base, "suites"), filepath.Join(base, "cassettes"))

	report, err := eng.RunSuite(ctx, eval.RunSuiteRequest{SuiteName: "tool-repair-v1", Mode: "replay"})
	if err != nil {
		t.Fatalf("RunSuite replay: %v", err)
	}
	if len(report.SummaryRows) != 1 || report.SummaryRows[0].Total != 5 || report.SummaryRows[0].Passed != 5 {
		t.Fatalf("expected 5/5 replay pass, got summary=%+v results=%+v", report.SummaryRows, report.Results)
	}

	got, err := eng.GetRun(ctx, report.EvalRunID)
	if err != nil || len(got.Results) != 5 {
		t.Fatalf("GetRun persisted mismatch: %+v err=%v", got, err)
	}
}

func TestAllSixGradersAndLiveMatrix(t *testing.T) {
	ctx := context.Background()
	base := evalsBaseDir(t)
	sc, _ := guard.NewScanner(guard.ModeRedact, nil)

	mockSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(string(body), "Grade the assistant output") {
			_, _ = io.WriteString(w, `{"id":"j1","object":"chat.completion","model":"judge","choices":[{"index":0,"message":{"role":"assistant","content":"{\"pass\":true,\"score\":0.95,\"reason\":\"clean\"}"}}],"usage":{"prompt_tokens":20,"completion_tokens":10}}`)
			return
		}
		_, _ = io.WriteString(w, `{"id":"m1","object":"chat.completion","model":"qwen3","choices":[{"index":0,"message":{"role":"assistant","content":"<tool_call>{\"name\":\"fs.read\",\"arguments\":{\"path\":\"main.go\"}}</tool_call>"}}],"usage":{"prompt_tokens":50,"completion_tokens":15}}`)
	}))
	defer mockSrv.Close()

	db, _ := sqlite.Open(ctx, filepath.Join(t.TempDir(), "live.db"))
	defer func() { _ = db.Close() }()
	cfg := config.DefaultConfig()
	cfg.Lanes = map[string]config.LaneConfig{
		"lane-a": {Driver: "llamacpp", BaseURL: mockSrv.URL, MaxConcurrent: 2, QueueTimeout: 2 * time.Second, CircuitBreaker: config.CircuitBreakerConfig{FailureThreshold: 3, OpenDuration: time.Second, HalfOpenMaxProbes: 1}, Retries: config.RetryConfig{MaxAttempts: 1}},
		"lane-b": {Driver: "llamacpp", BaseURL: mockSrv.URL, MaxConcurrent: 2, QueueTimeout: 2 * time.Second, CircuitBreaker: config.CircuitBreakerConfig{FailureThreshold: 3, OpenDuration: time.Second, HalfOpenMaxProbes: 1}, Retries: config.RetryConfig{MaxAttempts: 1}},
	}
	gw, err := gateway.New(gateway.Options{Config: cfg, Store: db, CassettesDir: t.TempDir()})
	if err != nil {
		t.Fatalf("gateway.New: %v", err)
	}

	// Direct grader coverage: secret_zero_leak failure, sandbox_exit_code failure, perf_budget failure, llm_judge pass.
	exitFail := 1
	outcomes, ok := eval.EvaluateCase(ctx, []eval.GraderConfig{
		{Type: "secret_zero_leak"},
		{Type: "sandbox_exit_code"},
		{Type: "perf_budget", MaxP50TTFTMS: 50, MaxTotalCostUSD: 0.01},
		{Type: "llm_judge", Model: "lane-a/judge"},
	}, eval.CaseObservation{
		Text:    "leaked sk-proj-CANARYSECRET0123456789ABCDEF",
		TTFTMS:  120,
		CostUSD: 0.05,
		ExitCode: &exitFail,
		Mode:    "live",
	}, sc, gw)
	if ok || len(outcomes) != 4 {
		t.Fatalf("expected failure across bad observation, got ok=%v outcomes=%+v", ok, outcomes)
	}
	if outcomes[0].Passed || outcomes[1].Passed || outcomes[2].Passed || !outcomes[3].Passed {
		t.Fatalf("unexpected grader verdicts: %+v", outcomes)
	}

	// Direct json_schema + tool_call_match exact check
	sOut, sOK := eval.EvaluateCase(ctx, []eval.GraderConfig{
		{Type: "json_schema"},
		{Type: "tool_call_match", MatchMode: "exact"},
	}, eval.CaseObservation{
		DeclaredTools: []ir.ToolDef{{Name: "fs.read", SchemaJSON: json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}`)}},
		ExpectedCalls: []ir.ToolCall{{ID: "c1", Name: "fs.read", Arguments: json.RawMessage(`{"path":"main.go"}`)}},
		ToolCalls:     []ir.ToolCall{{ID: "c2", Name: "fs.read", Arguments: json.RawMessage(`{"path":"main.go"}`)}},
	}, sc, nil)
	if !sOK {
		t.Fatalf("expected schema+exact match pass, got %+v", sOut)
	}

	// Live matrix run across 2 models
	eng := eval.NewEngine(gw, db, sc, nil, filepath.Join(base, "suites"), filepath.Join(base, "cassettes"))
	report, err := eng.RunSuite(ctx, eval.RunSuiteRequest{
		SuiteName: "tool-repair-v1",
		Mode:      "live",
		Models:    []string{"lane-a/model1", "lane-b/model2"},
	})
	if err != nil {
		t.Fatalf("RunSuite live matrix: %v", err)
	}
	if len(report.SummaryRows) != 2 || len(report.Results) != 10 {
		t.Fatalf("expected 2 models x 5 cassettes = 10 results, got summaries=%d results=%d", len(report.SummaryRows), len(report.Results))
	}
}
