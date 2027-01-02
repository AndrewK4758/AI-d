package runtime_test

import (
	"context"
	"encoding/json"
	"io"
	"iter"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ak/aid/backend/internal/config"
	"github.com/ak/aid/backend/internal/gateway"
	"github.com/ak/aid/backend/internal/runtime"
	"github.com/ak/aid/backend/internal/runtime/policy"
	"github.com/ak/aid/backend/internal/store"
	"github.com/ak/aid/backend/internal/store/sqlite"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/tool"
	"google.golang.org/adk/v2/tool/mcptoolset"
	"google.golang.org/genai"
)

type scriptedModel struct {
	step atomic.Int32
}

func (m *scriptedModel) Name() string                  { return "scripted" }
func (m *scriptedModel) Capabilities() model.Capabilities { return model.Capabilities{AcceptsOutputSchemaAndTools: true} }

func (m *scriptedModel) GenerateContent(_ context.Context, _ *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		switch m.step.Add(1) {
		case 1:
			// Auto-allowed read + MCP tool call
			yield(&model.LLMResponse{
				Content: &genai.Content{
					Role: genai.RoleModel,
					Parts: []*genai.Part{
						{Text: "Checking workspace", Thought: true},
						{FunctionCall: &genai.FunctionCall{ID: "fc_1", Name: "fs_read", Args: map[string]any{"path": "hello.txt"}}},
						{FunctionCall: &genai.FunctionCall{ID: "fc_2", Name: "mcp_demo_echo", Args: map[string]any{"message": "hi"}}},
					},
				},
				TurnComplete: true,
			}, nil)
		case 2:
			// Triggers HITL approval modal for fs_edit
			yield(&model.LLMResponse{
				Content: &genai.Content{
					Role:  genai.RoleModel,
					Parts: []*genai.Part{{FunctionCall: &genai.FunctionCall{ID: "fc_3", Name: "fs_edit", Args: map[string]any{"path": "hello.txt", "old_text": "world", "new_text": "aid"}}}},
				},
				TurnComplete: true,
			}, nil)
		default:
			yield(&model.LLMResponse{
				Content: &genai.Content{
					Role:  genai.RoleModel,
					Parts: []*genai.Part{{Text: "Updated hello.txt successfully."}},
				},
				TurnComplete: true,
			}, nil)
		}
	}
}

func TestManagerMultiTurnMCPAndHITLApprovalPersistence(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	ws := t.TempDir()
	target := filepath.Join(ws, "hello.txt")
	if err := os.WriteFile(target, []byte("hello world"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	dbPath := filepath.Join(t.TempDir(), "state.db")
	db, err := sqlite.Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}

	// In-memory MCP server exposing echo tool (allowed via policy rule).
	mcpSrv := mcp.NewServer(&mcp.Implementation{Name: "demo", Version: "1.0.0"}, nil)
	type echoArgs struct {
		Message string `json:"message"`
	}
	mcp.AddTool(mcpSrv, &mcp.Tool{Name: "echo", Description: "Echo text"}, func(_ context.Context, _ *mcp.CallToolRequest, a echoArgs) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "echo:" + a.Message}}}, nil, nil
	})
	clientT, serverT := mcp.NewInMemoryTransports()
	go func() { _ = mcpSrv.Run(ctx, serverT) }()
	mcpTS, err := mcptoolset.New(mcptoolset.Config{Transport: clientT, ToolNamePrefix: "mcp_demo"})
	if err != nil {
		t.Fatalf("mcptoolset.New: %v", err)
	}
	if closer, ok := mcpTS.(interface{ Close() error }); ok {
		defer func() { _ = closer.Close() }()
	}

	cfg := config.DefaultConfig()
	cfg.Sandbox.Mode = "policy-only" // Bazel linux-sandbox test uses policy-only; real bwrap tested in bwrap_live_test
	cfg.Policy.Rules = []config.PolicyRuleConfig{
		{ToolPattern: "mcp_demo_*", Tier: "read_only", Action: "allow"},
	}

	sm := &scriptedModel{}
	mgr, err := runtime.NewManager(runtime.ManagerOptions{
		Config:        cfg,
		Store:         db,
		ArtifactsDir:  t.TempDir(),
		ExtraToolsets: []tool.Toolset{mcpTS},
		ModelFactory:  func(_, _ string) model.LLM { return sm },
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}

	run, err := mgr.StartRun(ctx, runtime.StartRunParams{
		Prompt:        "Update hello.txt",
		WorkspaceRoot: ws,
	})
	if err != nil {
		t.Fatalf("StartRun: %v", err)
	}

	// Wait for HITL approval pause on fs_edit.
	var pending []policy.PendingApproval
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		pending = mgr.ListPendingApprovals()
		if len(pending) == 1 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if len(pending) != 1 || pending[0].ToolName != "fs_edit" {
		t.Fatalf("expected pending fs_edit approval, got %+v", pending)
	}

	if _, err := mgr.DecideApproval(ctx, pending[0].ApprovalID, "approve_once", "looks good", "test"); err != nil {
		t.Fatalf("DecideApproval: %v", err)
	}

	// Wait for completion.
	var final runtime.RunRecord
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		final, err = mgr.GetRun(run.RunID)
		if err == nil && final.Status == runtime.RunStatusCompleted {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if final.Status != runtime.RunStatusCompleted || !strings.Contains(final.ResponseText, "Updated hello.txt") {
		t.Fatalf("unexpected final run state: %+v", final)
	}

	// Verify file edited atomically.
	gotBytes, _ := os.ReadFile(target)
	if string(gotBytes) != "hello aid" {
		t.Fatalf("file content = %q, want 'hello aid'", string(gotBytes))
	}

	// Verify approvals_audit persisted.
	audits, err := db.ListApprovalsAudit(ctx, run.SessionID)
	if err != nil || len(audits) != 1 || audits[0].Decision != "approve_once" {
		t.Fatalf("unexpected audits: %+v err=%v", audits, err)
	}

	// Reopen DB and confirm adk_events survived restart.
	_ = db.Close()
	db2, err := sqlite.Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("reopen db: %v", err)
	}
	defer func() { _ = db2.Close() }()
	evs, err := db2.ListADKEvents(ctx, run.SessionID)
	if err != nil || len(evs) < 3 {
		t.Fatalf("expected >=3 persisted adk_events after reopen, got %d err=%v", len(evs), err)
	}
}

func TestGatewayLLMOverPlane1MockLlamaSwap(t *testing.T) {
	ctx := context.Background()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"<think>Thinking</think>Hello from llama-swap!\"}}]}\n\n")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer upstream.Close()

	db, _ := sqlite.Open(ctx, filepath.Join(t.TempDir(), "gwllm.db"))
	defer func() { _ = db.Close() }()
	cfg := config.DefaultConfig()
	cfg.Lanes = map[string]config.LaneConfig{
		"local-gpu": {
			Driver: "llamacpp", BaseURL: upstream.URL, MaxConcurrent: 1, QueueTimeout: 2 * time.Second,
			CircuitBreaker: config.CircuitBreakerConfig{FailureThreshold: 3, OpenDuration: time.Second, HalfOpenMaxProbes: 1},
			Retries:        config.RetryConfig{MaxAttempts: 1},
		},
	}
	gw, err := gateway.New(gateway.Options{Config: cfg, Store: db, CassettesDir: t.TempDir()})
	if err != nil {
		t.Fatalf("gateway.New: %v", err)
	}

	llm := runtime.NewGatewayLLM(gw, "aid/local-gpu/qwen3", "ses_gwllm")
	req := &model.LLMRequest{
		Contents: []*genai.Content{{Role: genai.RoleUser, Parts: []*genai.Part{{Text: "Say hi"}}}},
	}
	var gotText, gotThought strings.Builder
	for resp, err := range llm.GenerateContent(ctx, req, true) {
		if err != nil {
			t.Fatalf("GenerateContent: %v", err)
		}
		if !resp.Partial && resp.Content != nil {
			for _, p := range resp.Content.Parts {
				if p.Thought {
					gotThought.WriteString(p.Text)
				} else {
					gotText.WriteString(p.Text)
				}
			}
		}
	}
	if gotThought.String() != "Thinking" || gotText.String() != "Hello from llama-swap!" {
		t.Fatalf("unexpected GatewayLLM output: thought=%q text=%q", gotThought.String(), gotText.String())
	}

	traces, _ := db.ListProxyTraces(ctx, store.TraceFilter{})
	if len(traces) != 1 || traces[0].CallerTag != "adk-internal" {
		t.Fatalf("expected adk-internal proxy trace, got %+v", traces)
	}
}

type blockingModel struct {
	started chan string
	release chan struct{}
	order   chan string
}

func (m *blockingModel) Name() string                  { return "blocking" }
func (m *blockingModel) Capabilities() model.Capabilities { return model.Capabilities{AcceptsOutputSchemaAndTools: true} }

func (m *blockingModel) GenerateContent(ctx context.Context, req *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		var prompt string
		if len(req.Contents) > 0 && len(req.Contents[len(req.Contents)-1].Parts) > 0 {
			prompt = req.Contents[len(req.Contents)-1].Parts[0].Text
		}
		m.started <- prompt
		if strings.Contains(prompt, "block-first") {
			select {
			case <-m.release:
			case <-ctx.Done():
				yield(nil, ctx.Err())
				return
			}
		}
		m.order <- prompt
		yield(&model.LLMResponse{
			Content:      &genai.Content{Role: genai.RoleModel, Parts: []*genai.Part{{Text: "done:" + prompt}}},
			TurnComplete: true,
		}, nil)
	}
}

func TestManagerPerSessionQueueFIFOAndCancel(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "queue.db"))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	defer func() { _ = db.Close() }()

	cfg := config.DefaultConfig()
	cfg.Sandbox.Mode = "policy-only"
	bm := &blockingModel{
		started: make(chan string, 8),
		release: make(chan struct{}),
		order:   make(chan string, 8),
	}
	mgr, err := runtime.NewManager(runtime.ManagerOptions{
		Config:       cfg,
		Store:        db,
		ArtifactsDir: t.TempDir(),
		ModelFactory: func(_, _ string) model.LLM { return bm },
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}

	ws := t.TempDir()
	r1, err := mgr.StartRun(ctx, runtime.StartRunParams{SessionID: "ses_q", Prompt: "block-first", WorkspaceRoot: ws})
	if err != nil || r1.Status != runtime.RunStatusRunning {
		t.Fatalf("StartRun r1 = %+v err=%v", r1, err)
	}
	<-bm.started

	r2, err := mgr.StartRun(ctx, runtime.StartRunParams{SessionID: "ses_q", Prompt: "second", WorkspaceRoot: ws})
	if err != nil || r2.Status != runtime.RunStatusQueued || r2.QueuePosition != 1 {
		t.Fatalf("StartRun r2 = %+v err=%v", r2, err)
	}
	r3, err := mgr.StartRun(ctx, runtime.StartRunParams{SessionID: "ses_q", Prompt: "third", WorkspaceRoot: ws})
	if err != nil || r3.Status != runtime.RunStatusQueued || r3.QueuePosition != 2 {
		t.Fatalf("StartRun r3 = %+v err=%v", r3, err)
	}

	if _, err := mgr.CancelRun(r2.RunID); err != nil {
		t.Fatalf("CancelRun r2: %v", err)
	}
	activeID, queued := mgr.GetSessionQueue("ses_q")
	if activeID != r1.RunID || len(queued) != 1 || queued[0].RunID != r3.RunID || queued[0].QueuePosition != 1 {
		t.Fatalf("unexpected queue after cancel: active=%s queued=%+v", activeID, queued)
	}

	close(bm.release)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		got3, _ := mgr.GetRun(r3.RunID)
		if got3.Status == runtime.RunStatusCompleted {
			if !strings.Contains(got3.ResponseText, "done:third") {
				t.Fatalf("unexpected r3 response: %+v", got3)
			}
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("r3 did not complete after r1 finished")
}

type cancelEventSpy struct {
	ch chan string
}

func (s *cancelEventSpy) PublishEvent(topic, _, _, _ string, _ map[string]any) {
	if topic == "run.cancelled" {
		select {
		case s.ch <- topic:
		default:
		}
	}
}

func TestManagerCancelActiveRunPublishesCancelled(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "active_cancel.db"))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	defer func() { _ = db.Close() }()

	cfg := config.DefaultConfig()
	cfg.Sandbox.Mode = "policy-only"
	bm := &blockingModel{
		started: make(chan string, 4),
		release: make(chan struct{}),
		order:   make(chan string, 4),
	}
	spy := &cancelEventSpy{ch: make(chan string, 4)}
	mgr, err := runtime.NewManager(runtime.ManagerOptions{
		Config:       cfg,
		Store:        db,
		Publisher:    spy,
		ArtifactsDir: t.TempDir(),
		ModelFactory: func(_, _ string) model.LLM { return bm },
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}

	r1, err := mgr.StartRun(ctx, runtime.StartRunParams{SessionID: "ses_c", Prompt: "block-first", WorkspaceRoot: t.TempDir()})
	if err != nil {
		t.Fatalf("StartRun: %v", err)
	}
	<-bm.started

	cancelled, err := mgr.CancelRun(r1.RunID)
	if err != nil {
		t.Fatalf("CancelRun: %v", err)
	}
	if cancelled.Status != runtime.RunStatusCancelled {
		t.Fatalf("expected status cancelled, got %s", cancelled.Status)
	}

	select {
	case topic := <-spy.ch:
		if topic != "run.cancelled" {
			t.Fatalf("expected run.cancelled, got %s", topic)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for run.cancelled event")
	}
}

type steerTestModel struct {
	step         atomic.Int32
	injectSeen   chan string
	interruptHit chan struct{}
	releaseHang  chan struct{}
	mode         string
}

func (m *steerTestModel) Name() string                  { return "steer-model" }
func (m *steerTestModel) Capabilities() model.Capabilities { return model.Capabilities{AcceptsOutputSchemaAndTools: true} }

func (m *steerTestModel) GenerateContent(ctx context.Context, req *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		n := m.step.Add(1)
		var lastText strings.Builder
		for _, c := range req.Contents {
			if c == nil {
				continue
			}
			for _, p := range c.Parts {
				if p != nil && p.Text != "" {
					lastText.WriteString(p.Text)
					lastText.WriteByte('\n')
				}
			}
		}
		all := lastText.String()
		if m.mode == "inject" && n == 1 {
			yield(&model.LLMResponse{
				Content: &genai.Content{
					Role: genai.RoleModel,
					Parts: []*genai.Part{{
						FunctionCall: &genai.FunctionCall{
							ID:   "fc_steps",
							Name: "update_steps",
							Args: map[string]any{
								"steps": []map[string]any{
									{"title": "Inspect code", "status": "done"},
									{"title": "Apply steer", "status": "in_progress"},
								},
							},
						},
					}},
				},
				TurnComplete: true,
			}, nil)
			return
		}
		if strings.Contains(all, "STEERING UPDATE") {
			select {
			case m.injectSeen <- all:
			default:
			}
			yield(&model.LLMResponse{
				Content:      &genai.Content{Role: genai.RoleModel, Parts: []*genai.Part{{Text: "steered-ok"}}},
				TurnComplete: true,
			}, nil)
			return
		}
		if m.mode == "interrupt" && n == 1 {
			select {
			case m.interruptHit <- struct{}{}:
			default:
			}
			select {
			case <-m.releaseHang:
			case <-ctx.Done():
				yield(nil, ctx.Err())
				return
			}
		}
		yield(&model.LLMResponse{
			Content:      &genai.Content{Role: genai.RoleModel, Parts: []*genai.Part{{Text: "initial"}}},
			TurnComplete: true,
		}, nil)
	}
}

func TestManagerMidRunSteeringInjectAndInterrupt(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "steer.db"))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	defer func() { _ = db.Close() }()
	cfg := config.DefaultConfig()
	cfg.Sandbox.Mode = "policy-only"

	// 1. Interrupt mode cancels hanging turn 1 and immediately redirects.
	im := &steerTestModel{
		mode:         "interrupt",
		injectSeen:   make(chan string, 2),
		interruptHit: make(chan struct{}, 2),
		releaseHang:  make(chan struct{}),
	}
	mgr, err := runtime.NewManager(runtime.ManagerOptions{
		Config:       cfg,
		Store:        db,
		ArtifactsDir: t.TempDir(),
		ModelFactory: func(_, _ string) model.LLM { return im },
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	runInt, err := mgr.StartRun(ctx, runtime.StartRunParams{SessionID: "ses_int", Prompt: "start slow", WorkspaceRoot: t.TempDir()})
	if err != nil {
		t.Fatalf("StartRun interrupt: %v", err)
	}
	<-im.interruptHit
	if _, _, err := mgr.SteerRun(ctx, runInt.RunID, "pivot to tests", "interrupt"); err != nil {
		t.Fatalf("SteerRun interrupt: %v", err)
	}
	select {
	case seen := <-im.injectSeen:
		if !strings.Contains(seen, "pivot to tests") {
			t.Fatalf("expected steer text in redirected turn, got %q", seen)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for interrupt steer")
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		got, _ := mgr.GetRun(runInt.RunID)
		if got.Status == runtime.RunStatusCompleted {
			if len(got.Steers) != 1 || !got.Steers[0].Applied {
				t.Fatalf("expected applied steer record, got %+v", got.Steers)
			}
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	// 2. Inject mode + update_steps tool persistence.
	jm := &steerTestModel{
		mode:       "inject",
		injectSeen: make(chan string, 2),
	}
	mgr2, err := runtime.NewManager(runtime.ManagerOptions{
		Config:       cfg,
		Store:        db,
		ArtifactsDir: t.TempDir(),
		ModelFactory: func(_, _ string) model.LLM { return jm },
	})
	if err != nil {
		t.Fatalf("NewManager 2: %v", err)
	}
	runInj, err := mgr2.StartRun(ctx, runtime.StartRunParams{SessionID: "ses_inj", Prompt: "do steps", WorkspaceRoot: t.TempDir()})
	if err != nil {
		t.Fatalf("StartRun inject: %v", err)
	}
	if _, _, err := mgr2.SteerRun(ctx, runInj.RunID, "keep it concise", "inject"); err != nil {
		t.Fatalf("SteerRun inject: %v", err)
	}
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		got, _ := mgr2.GetRun(runInj.RunID)
		if got.Status == runtime.RunStatusCompleted {
			if len(got.Steps) != 2 || got.Steps[0].Title != "Inspect code" || got.Steps[0].Status != "done" {
				t.Fatalf("unexpected RunDetail.Steps: %+v", got.Steps)
			}
			if len(got.Steers) != 1 || !got.Steers[0].Applied {
				t.Fatalf("expected applied inject steer, got %+v", got.Steers)
			}
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("inject run did not complete")
}

func TestManagerSessionLiveSnapshotAndTurns(t *testing.T) {
	ctx := context.Background()
	ws := t.TempDir()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "snap.db"))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	defer func() { _ = db.Close() }()

	cfg := config.DefaultConfig()
	cfg.Sandbox.Mode = "policy-only"
	sm := &scriptedModel{}
	mgr, err := runtime.NewManager(runtime.ManagerOptions{
		Config:       cfg,
		Store:        db,
		ArtifactsDir: t.TempDir(),
		ModelFactory: func(_, _ string) model.LLM { return sm },
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	if err := os.WriteFile(filepath.Join(ws, "hello.txt"), []byte("hello world"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	run, err := mgr.StartRun(ctx, runtime.StartRunParams{
		Prompt:        "Inspect hello.txt and update greeting",
		WorkspaceRoot: ws,
	})
	if err != nil {
		t.Fatalf("StartRun: %v", err)
	}

	sesRec, err := db.GetSession(ctx, run.SessionID)
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if sesRec.Title != "Inspect hello.txt and update greeting" {
		t.Fatalf("auto-generated title = %q, want prompt text", sesRec.Title)
	}

	// Wait until waiting_approval.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		live := mgr.SessionLiveSnapshot(run.SessionID)
		if live.Status == "waiting_approval" && len(live.PendingApprovals) == 1 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	live := mgr.SessionLiveSnapshot(run.SessionID)
	if live.Status != "waiting_approval" || len(live.PendingApprovals) != 1 || live.ActiveRun == nil {
		t.Fatalf("unexpected live snapshot while waiting approval: %+v", live)
	}
	if _, err := mgr.DecideApproval(ctx, live.PendingApprovals[0].ApprovalID, "deny", "stop", "test"); err != nil {
		t.Fatalf("DecideApproval: %v", err)
	}
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		got, _ := mgr.GetRun(run.RunID)
		if got.Status == runtime.RunStatusCompleted || got.Status == runtime.RunStatusFailed {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	turns, err := mgr.ListSessionTurns(ctx, run.SessionID)
	if err != nil {
		t.Fatalf("ListSessionTurns: %v", err)
	}
	if len(turns) == 0 {
		t.Fatalf("expected non-empty persisted turns")
	}
	var sawUser, sawTool bool
	thoughtIdx := -1
	toolCallIdx := -1
	for idx, tr := range turns {
		if tr.Role == "user" && strings.Contains(tr.Text, "Inspect hello.txt") {
			sawUser = true
		}
		if tr.Role == "assistant" && strings.Contains(tr.Thinking, "Checking workspace") && thoughtIdx < 0 {
			thoughtIdx = idx
		}
		if tr.Role == "tool" {
			sawTool = true
			if tr.ToolName == "fs_read" && tr.ToolStatus == "" && toolCallIdx < 0 {
				toolCallIdx = idx
			}
		}
	}
	if !sawUser || !sawTool {
		t.Fatalf("expected user and tool turns in snapshot, got %+v", turns)
	}
	if thoughtIdx < 0 || toolCallIdx < 0 || thoughtIdx >= toolCallIdx {
		t.Fatalf("expected assistant thought before fs_read tool call, got thoughtIdx=%d toolCallIdx=%d turns=%+v", thoughtIdx, toolCallIdx, turns)
	}
}

func TestManagerSmartAutoTitleAndRenameSession(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "rename.db"))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	defer func() { _ = db.Close() }()

	cfg := config.DefaultConfig()
	cfg.Sandbox.Mode = "policy-only"
	bm := &blockingModel{
		started: make(chan string, 4),
		release: make(chan struct{}),
		order:   make(chan string, 4),
	}
	close(bm.release)
	mgr, err := runtime.NewManager(runtime.ManagerOptions{
		Config:       cfg,
		Store:        db,
		ArtifactsDir: t.TempDir(),
		ModelFactory: func(_, _ string) model.LLM { return bm },
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}

	ws := t.TempDir()
	// 1. Conversational filler stripped and first letter capitalized.
	r1, err := mgr.StartRun(ctx, runtime.StartRunParams{
		Prompt:        "Hey, please can you fix the gateway retry loop?",
		WorkspaceRoot: ws,
	})
	if err != nil {
		t.Fatalf("StartRun r1: %v", err)
	}
	<-bm.started
	ses1, _ := db.GetSession(ctx, r1.SessionID)
	if !strings.Contains(ses1.Title, "Fix the gateway retry loop") {
		t.Fatalf("smart auto-title = %q, expected stripped prompt", ses1.Title)
	}

	// 2. Explicit rename works and persists.
	renamed, err := mgr.RenameSession(ctx, r1.SessionID, "Gateway Retry Fix", false)
	if err != nil || renamed.Title != "Gateway Retry Fix" {
		t.Fatalf("RenameSession explicit: rec=%+v err=%v", renamed, err)
	}

	// 3. Auto-generate on empty session falls back to workspace basename + " session".
	emptySes, err := db.CreateSession(ctx, store.CreateSessionParams{
		SessionID:     "ses_empty_rename",
		AgentName:     "aid",
		WorkspaceRoot: filepath.Join(ws, "my-app"),
	})
	if err != nil {
		t.Fatalf("CreateSession empty: %v", err)
	}
	autoEmpty, err := mgr.RenameSession(ctx, emptySes.SessionID, "", true)
	if err != nil || autoEmpty.Title != "my-app session" {
		t.Fatalf("RenameSession auto on empty: rec=%+v err=%v", autoEmpty, err)
	}

	// 4. Backfill untitled existing session when StartRun runs on it.
	if _, err := mgr.StartRun(ctx, runtime.StartRunParams{
		SessionID:     "ses_untitled",
		Prompt:        "## help me audit token usage!",
		WorkspaceRoot: ws,
	}); err != nil {
		t.Fatalf("StartRun untitled: %v", err)
	}
	<-bm.started
	untitled, _ := db.GetSession(ctx, "ses_untitled")
	if untitled.Title != "Audit token usage" {
		t.Fatalf("backfilled title = %q, want Audit token usage", untitled.Title)
	}
}

func TestManagerCompactSessionAndAutoCompactConfig(t *testing.T) {
	ctx := context.Background()

	// 1. Capture outbound OpenAI Chat request to confirm GenerationOptions propagation.
	var capturedBody atomic.Value
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		capturedBody.Store(string(raw))
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Compact ok.\"}}]}\n\n")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer upstream.Close()

	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "compact.db"))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	defer func() { _ = db.Close() }()

	cfg := config.DefaultConfig()
	cfg.Sandbox.Mode = "policy-only"
	cfg.Lanes = map[string]config.LaneConfig{
		"local-gpu": {
			Driver: "llamacpp", BaseURL: upstream.URL, MaxConcurrent: 1, QueueTimeout: 2 * time.Second,
			CircuitBreaker: config.CircuitBreakerConfig{FailureThreshold: 3, OpenDuration: time.Second, HalfOpenMaxProbes: 1},
			Retries:        config.RetryConfig{MaxAttempts: 1},
		},
	}
	gw, err := gateway.New(gateway.Options{Config: cfg, Store: db, CassettesDir: t.TempDir()})
	if err != nil {
		t.Fatalf("gateway.New: %v", err)
	}

	temp := 0.25
	topP := 0.85
	topK := 32
	minP := 0.08
	repPen := 1.12
	presPen := 0.15
	freqPen := 0.05
	maxTok := 512
	seed := 99
	gwLLM := runtime.NewGatewayLLM(gw, "aid/local-gpu/qwen3", "ses_opts")
	gwLLM.SetOptions(runtime.GenerationOptions{
		Temperature:      &temp,
		TopP:             &topP,
		TopK:             &topK,
		MinP:             &minP,
		RepeatPenalty:    &repPen,
		PresencePenalty:  &presPen,
		FrequencyPenalty: &freqPen,
		MaxTokens:        &maxTok,
		Seed:             &seed,
	})
	for _, err := range gwLLM.GenerateContent(ctx, &model.LLMRequest{
		Contents: []*genai.Content{{Role: genai.RoleUser, Parts: []*genai.Part{{Text: "ping"}}}},
	}, true) {
		if err != nil {
			t.Fatalf("GatewayLLM.GenerateContent: %v", err)
		}
	}
	bodyStr, _ := capturedBody.Load().(string)
	for _, want := range []string{`"temperature":0.25`, `"top_p":0.85`, `"top_k":32`, `"min_p":0.08`, `"repeat_penalty":1.12`, `"presence_penalty":0.15`, `"frequency_penalty":0.05`, `"max_tokens":512`, `"seed":99`} {
		if !strings.Contains(bodyStr, want) {
			t.Fatalf("expected %s in outbound payload: %s", want, bodyStr)
		}
	}

	// 2. Seed a multi-turn session with long history and verify CompactSession persists checkpoint and reduces tokens.
	ses, err := db.CreateSession(ctx, store.CreateSessionParams{
		SessionID:     "ses_compact_1",
		AgentName:     "aid",
		WorkspaceRoot: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	baseTS := time.Now().Add(-10 * time.Minute)
	longChunk := strings.Repeat("Detailed technical note about gateway retry backoff and sqlite checkpointing. ", 18)
	for i := 0; i < 6; i++ {
		author := "user"
		if i%2 == 1 {
			author = "aid"
		}
		payload, _ := json.Marshal(map[string]any{
			"id":        "evt_seed_" + string(rune('a'+i)),
			"author":    author,
			"timestamp": baseTS.Add(time.Duration(i) * time.Second).Format(time.RFC3339Nano),
			"content": map[string]any{
				"role":  author,
				"parts": []map[string]any{{"text": longChunk}},
			},
		})
		if _, err := db.AppendADKEvent(ctx, store.ADKEventRecord{
			SessionID:    ses.SessionID,
			InvocationID: "inv_seed",
			Author:       author,
			Kind:         author,
			PayloadJSON:  string(payload),
			TokenCount:   int64(len(payload) / 4),
			CreatedAtNS:  baseTS.Add(time.Duration(i) * time.Second).UnixNano(),
		}); err != nil {
			t.Fatalf("AppendADKEvent %d: %v", i, err)
		}
	}

	mgr, err := runtime.NewManager(runtime.ManagerOptions{
		Config:                 cfg,
		Store:                  db,
		Gateway:                gw,
		ArtifactsDir:           t.TempDir(),
		CompactionNCtxOverride: 4096,
		ModelFactory:           func(alias, sid string) model.LLM { return runtime.NewGatewayLLM(gw, alias, sid) },
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	compRes, err := mgr.CompactSession(ctx, ses.SessionID, "aid/local-gpu/qwen3", "Keep retry decisions", 2)
	if err != nil {
		t.Fatalf("CompactSession: %v", err)
	}
	if compRes.EventsSummarized != 4 {
		t.Fatalf("EventsSummarized = %d, want 4", compRes.EventsSummarized)
	}
	if compRes.TokensAfter >= compRes.TokensBefore {
		t.Fatalf("expected TokensAfter (%d) < TokensBefore (%d)", compRes.TokensAfter, compRes.TokensBefore)
	}
	if compRes.ContextWindow != 4096 {
		t.Fatalf("ContextWindow = %d, want 4096", compRes.ContextWindow)
	}
	rows, err := db.ListADKEvents(ctx, ses.SessionID)
	if err != nil {
		t.Fatalf("ListADKEvents: %v", err)
	}
	var sawCP bool
	for _, r := range rows {
		if r.IsCheckpoint {
			sawCP = true
		}
	}
	if !sawCP {
		t.Fatalf("expected persisted checkpoint event with IsCheckpoint=true")
	}
	statsTok, statsCtx := mgr.SessionContextStats(ctx, ses.SessionID, "aid/local-gpu/qwen3")
	if statsCtx != 4096 || statsTok <= 0 || statsTok >= compRes.TokensBefore {
		t.Fatalf("unexpected SessionContextStats tokens=%d nCtx=%d (before=%d)", statsTok, statsCtx, compRes.TokensBefore)
	}

	// 3. AutoCompact=false skips automatic compaction on StartRun without failing.
	autoOff := false
	thresh := 0.50
	run, err := mgr.StartRun(ctx, runtime.StartRunParams{
		SessionID:        ses.SessionID,
		Prompt:           "Say done",
		WorkspaceRoot:    t.TempDir(),
		Model:            "aid/local-gpu/qwen3",
		Generation:       runtime.GenerationOptions{Temperature: &temp, TopK: &topK},
		AutoCompact:      &autoOff,
		CompactThreshold: &thresh,
	})
	if err != nil {
		t.Fatalf("StartRun with autoCompact=false: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		got, _ := mgr.GetRun(run.RunID)
		if got.Status == runtime.RunStatusCompleted {
			return
		}
		if got.Status == runtime.RunStatusFailed {
			t.Fatalf("run failed: %+v", got)
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("run with autoCompact=false did not complete")
}

type contextDirTestModel struct {
	step         atomic.Int32
	instructions []string
	roEditErr    string
	globSawRW    bool
	globSawRO    bool
	searchSawRW  bool
	searchSawRO  bool
	lastSearch   string
	rwPath       string
	roPath       string
	wsPath       string
}

func (m *contextDirTestModel) Name() string                  { return "ctx-dir-model" }
func (m *contextDirTestModel) Capabilities() model.Capabilities { return model.Capabilities{AcceptsOutputSchemaAndTools: true} }

func (m *contextDirTestModel) GenerateContent(_ context.Context, req *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		if req.Config != nil && req.Config.SystemInstruction != nil {
			var sb strings.Builder
			for _, p := range req.Config.SystemInstruction.Parts {
				if p != nil {
					sb.WriteString(p.Text)
				}
			}
			m.instructions = append(m.instructions, sb.String())
		}
		for _, c := range req.Contents {
			if c == nil {
				continue
			}
			for _, p := range c.Parts {
				if p == nil || p.FunctionResponse == nil {
					continue
				}
				raw, _ := json.Marshal(p.FunctionResponse.Response)
				s := string(raw)
				switch p.FunctionResponse.Name {
				case "fs_glob":
					if strings.Contains(s, "extra_rw.txt") {
						m.globSawRW = true
					}
					if strings.Contains(s, "extra_ro.txt") {
						m.globSawRO = true
					}
				case "fs_search":
					m.lastSearch = s
					if strings.Contains(s, "extra_rw.txt") {
						m.searchSawRW = true
					}
					if strings.Contains(s, "extra_ro.txt") {
						m.searchSawRO = true
					}
				case "fs_edit":
					if strings.Contains(s, "read-only") || strings.Contains(s, "error") {
						m.roEditErr = s
					}
				}
			}
		}

		switch m.step.Add(1) {
		case 1:
			yield(&model.LLMResponse{
				Content: &genai.Content{
					Role: genai.RoleModel,
					Parts: []*genai.Part{
						{FunctionCall: &genai.FunctionCall{ID: "c1", Name: "fs_glob", Args: map[string]any{"pattern": "*.txt"}}},
						{FunctionCall: &genai.FunctionCall{ID: "c2", Name: "fs_search", Args: map[string]any{"query": "EXTRA_MARKER"}}},
						{FunctionCall: &genai.FunctionCall{ID: "c3", Name: "fs_read", Args: map[string]any{"path": filepath.Join(m.roPath, "extra_ro.txt")}}},
						{FunctionCall: &genai.FunctionCall{ID: "c4", Name: "fs_edit", Args: map[string]any{"path": filepath.Join(m.rwPath, "extra_rw.txt"), "old_text": "before", "new_text": "after"}}},
						{FunctionCall: &genai.FunctionCall{ID: "c5", Name: "fs_edit", Args: map[string]any{"path": filepath.Join(m.roPath, "extra_ro.txt"), "old_text": "locked", "new_text": "hacked"}}},
					},
				},
				TurnComplete: true,
			}, nil)
		default:
			yield(&model.LLMResponse{
				Content:      &genai.Content{Role: genai.RoleModel, Parts: []*genai.Part{{Text: "ctx-done"}}},
				TurnComplete: true,
			}, nil)
		}
	}
}

func TestManagerContextDirsInstructionAndTools(t *testing.T) {
	ctx := context.Background()
	ws := t.TempDir()
	ws2 := t.TempDir()
	rwDir := t.TempDir()
	roDir := t.TempDir()

	_ = os.WriteFile(filepath.Join(ws, "ws.txt"), []byte("EXTRA_MARKER ws"), 0o644)
	_ = os.WriteFile(filepath.Join(rwDir, "extra_rw.txt"), []byte("EXTRA_MARKER before"), 0o644)
	_ = os.WriteFile(filepath.Join(roDir, "extra_ro.txt"), []byte("EXTRA_MARKER locked"), 0o644)

	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "ctxmgr.db"))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	defer func() { _ = db.Close() }()

	cfg := config.DefaultConfig()
	cfg.Sandbox.Mode = "policy-only"
	mdl := &contextDirTestModel{wsPath: ws, rwPath: rwDir, roPath: roDir}
	mgr, err := runtime.NewManager(runtime.ManagerOptions{
		Config:       cfg,
		Store:        db,
		ArtifactsDir: t.TempDir(),
		ModelFactory: func(_, _ string) model.LLM { return mdl },
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}

	r1, err := mgr.StartRun(ctx, runtime.StartRunParams{
		Prompt:        "Inspect context dirs",
		WorkspaceRoot: ws,
		ContextDirs: []store.ContextDir{
			{Path: rwDir, Mode: "rw"},
			{Path: roDir, Mode: "ro"},
		},
		PolicyProfile: "auto-edit",
	})
	if err != nil {
		t.Fatalf("StartRun r1: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		got, _ := mgr.GetRun(r1.RunID)
		if got.Status == runtime.RunStatusCompleted {
			break
		}
		if got.Status == runtime.RunStatusFailed {
			t.Fatalf("r1 failed: %+v", got)
		}
		time.Sleep(15 * time.Millisecond)
	}

	if len(mdl.instructions) == 0 {
		t.Fatalf("expected system instruction captured")
	}
	inst := mdl.instructions[0]
	if !strings.Contains(inst, ws) || !strings.Contains(inst, rwDir+" (read-write)") || !strings.Contains(inst, roDir+" (read-only)") {
		t.Fatalf("system instruction missing workspace/context dirs: %s", inst)
	}
	if !mdl.globSawRW || !mdl.globSawRO || !mdl.searchSawRW || !mdl.searchSawRO {
		t.Fatalf("multi-root glob/search missing files: globRW=%v globRO=%v searchRW=%v searchRO=%v lastSearch=%s", mdl.globSawRW, mdl.globSawRO, mdl.searchSawRW, mdl.searchSawRO, mdl.lastSearch)
	}
	rwBytes, _ := os.ReadFile(filepath.Join(rwDir, "extra_rw.txt"))
	if !strings.Contains(string(rwBytes), "after") {
		t.Fatalf("expected RW extra dir edited, got %q", string(rwBytes))
	}
	roBytes, _ := os.ReadFile(filepath.Join(roDir, "extra_ro.txt"))
	if !strings.Contains(string(roBytes), "locked") {
		t.Fatalf("expected RO extra dir unchanged, got %q", string(roBytes))
	}
	if mdl.roEditErr == "" {
		t.Fatalf("expected RO edit error captured in function response")
	}

	// UpdateSessionWorkspace switches workspace and clears extra dirs for subsequent runs.
	empty := []store.ContextDir{}
	if _, err := mgr.UpdateSessionWorkspace(ctx, r1.SessionID, &ws2, &empty); err != nil {
		t.Fatalf("UpdateSessionWorkspace: %v", err)
	}
	mdl.instructions = nil
	r2, err := mgr.StartRun(ctx, runtime.StartRunParams{
		SessionID: r1.SessionID,
		Prompt:    "Follow up",
	})
	if err != nil {
		t.Fatalf("StartRun r2: %v", err)
	}
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		got, _ := mgr.GetRun(r2.RunID)
		if got.Status == runtime.RunStatusCompleted {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if len(mdl.instructions) == 0 || !strings.Contains(mdl.instructions[0], ws2) || strings.Contains(mdl.instructions[0], rwDir) {
		t.Fatalf("expected updated workspace %q without %q in instruction, got %v", ws2, rwDir, mdl.instructions)
	}
}

func TestManagerDockerDriverFailClosedAndUpdateConfig(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "drv.db"))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	defer func() { _ = db.Close() }()

	// NewManager with strict docker driver and missing binary fails loud.
	badCfg := config.DefaultConfig()
	badCfg.Sandbox.Mode = "strict"
	badCfg.Sandbox.Driver = "docker"
	badCfg.Sandbox.DockerPath = "/nonexistent/docker"
	badCfg.Sandbox.DockerImage = "alpine:3.21"
	if _, err := runtime.NewManager(runtime.ManagerOptions{
		Config:       badCfg,
		Store:        db,
		ArtifactsDir: t.TempDir(),
	}); err == nil {
		t.Fatalf("expected NewManager to fail loud when strict docker binary missing")
	}

	// UpdateConfig failing to init docker leaves existing sandbox driver intact.
	okCfg := config.DefaultConfig()
	okCfg.Sandbox.Mode = "policy-only"
	mgr, err := runtime.NewManager(runtime.ManagerOptions{
		Config:       okCfg,
		Store:        db,
		ArtifactsDir: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("NewManager policy-only: %v", err)
	}
	prevProfile := mgr.SandboxProfile()
	if err := mgr.UpdateConfig(badCfg); err == nil {
		t.Fatalf("expected UpdateConfig to fail loud when switching to unavailable strict docker")
	}
	if mgr.SandboxProfile() != prevProfile {
		t.Fatalf("sandbox profile mutated on failed UpdateConfig: got %q, want %q", mgr.SandboxProfile(), prevProfile)
	}
}

type webSearchTestModel struct {
	step          atomic.Int32
	sawWebSearch  atomic.Bool
	sawWebFetch   atomic.Bool
	searchResp    atomic.Value
}

func (m *webSearchTestModel) Name() string                  { return "web-search-test" }
func (m *webSearchTestModel) Capabilities() model.Capabilities { return model.Capabilities{AcceptsOutputSchemaAndTools: true} }
func (m *webSearchTestModel) GenerateContent(_ context.Context, req *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		if req.Config != nil {
			for _, t := range req.Config.Tools {
				for _, fd := range t.FunctionDeclarations {
					if fd.Name == "web_search" {
						m.sawWebSearch.Store(true)
					}
					if fd.Name == "web_fetch" {
						m.sawWebFetch.Store(true)
					}
				}
			}
		}
		for _, c := range req.Contents {
			for _, p := range c.Parts {
				if p.FunctionResponse != nil && p.FunctionResponse.Name == "web_search" {
					b, _ := json.Marshal(p.FunctionResponse.Response)
					m.searchResp.Store(string(b))
				}
			}
		}
		if m.step.Add(1) == 1 && m.sawWebSearch.Load() {
			yield(&model.LLMResponse{
				Content: &genai.Content{
					Role: genai.RoleModel,
					Parts: []*genai.Part{{
						FunctionCall: &genai.FunctionCall{
							ID:   "fc_ws_1",
							Name: "web_search",
							Args: map[string]any{"query": "aid bazel"},
						},
					}},
				},
				TurnComplete: true,
			}, nil)
			return
		}
		yield(&model.LLMResponse{
			Content:      &genai.Content{Role: genai.RoleModel, Parts: []*genai.Part{{Text: "done"}}},
			TurnComplete: true,
		}, nil)
	}
}

func TestManagerWebSearchIntegrationAndDisabledGating(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"results": []map[string]any{
				{"title": "Aid Docs", "url": "https://example.com/aid", "content": "Search result snippet"},
			},
		})
	}))
	defer srv.Close()

	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "ws_rt.db"))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	defer func() { _ = db.Close() }()

	// 1. Disabled by default: web_search and web_fetch are not registered.
	offCfg := config.DefaultConfig()
	offCfg.Sandbox.Mode = "policy-only"
	offMdl := &webSearchTestModel{}
	offMgr, err := runtime.NewManager(runtime.ManagerOptions{
		Config:       offCfg,
		Store:        db,
		ArtifactsDir: t.TempDir(),
		ModelFactory: func(_, _ string) model.LLM { return offMdl },
	})
	if err != nil {
		t.Fatalf("NewManager off: %v", err)
	}
	offRun, err := offMgr.StartRun(ctx, runtime.StartRunParams{
		WorkspaceRoot: t.TempDir(),
		Prompt:        "check",
	})
	if err != nil {
		t.Fatalf("StartRun off: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		got, _ := offMgr.GetRun(offRun.RunID)
		if got.Status == runtime.RunStatusCompleted || got.Status == runtime.RunStatusFailed {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if offMdl.sawWebSearch.Load() || offMdl.sawWebFetch.Load() {
		t.Fatalf("web tools must not be exposed when disabled")
	}

	// 2. Enabled with SearXNG: triggers TierNetwork approval and executes after approve_once.
	onCfg := config.DefaultConfig()
	onCfg.Sandbox.Mode = "policy-only"
	onCfg.WebSearch = config.WebSearchConfig{
		Enabled:  true,
		Provider: "searxng",
		BaseURL:  srv.URL,
	}
	onMdl := &webSearchTestModel{}
	onMgr, err := runtime.NewManager(runtime.ManagerOptions{
		Config:       onCfg,
		Store:        db,
		ArtifactsDir: t.TempDir(),
		ModelFactory: func(_, _ string) model.LLM { return onMdl },
	})
	if err != nil {
		t.Fatalf("NewManager on: %v", err)
	}
	var sawNetworkTier atomic.Bool
	go func() {
		dl := time.Now().Add(5 * time.Second)
		for time.Now().Before(dl) {
			pending := onMgr.ListPendingApprovals()
			if len(pending) > 0 {
				if pending[0].ToolName == "web_search" && pending[0].CapabilityTier == policy.TierNetwork {
					sawNetworkTier.Store(true)
				}
				_, _ = onMgr.DecideApproval(ctx, pending[0].ApprovalID, "approve_once", "ok", "operator")
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	onRun, err := onMgr.StartRun(ctx, runtime.StartRunParams{
		WorkspaceRoot: t.TempDir(),
		Prompt:        "search",
	})
	if err != nil {
		t.Fatalf("StartRun on: %v", err)
	}
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		got, _ := onMgr.GetRun(onRun.RunID)
		if got.Status == runtime.RunStatusCompleted || got.Status == runtime.RunStatusFailed {
			if got.Status != runtime.RunStatusCompleted {
				t.Fatalf("run failed: %s", got.Error)
			}
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !onMdl.sawWebSearch.Load() || !onMdl.sawWebFetch.Load() {
		t.Fatalf("expected both web_search and web_fetch registered when enabled")
	}
	if !sawNetworkTier.Load() {
		t.Fatalf("expected web_search approval requested with TierNetwork")
	}
	gotResp, _ := onMdl.searchResp.Load().(string)
	if !strings.Contains(gotResp, "Search result snippet") {
		t.Fatalf("expected searxng snippet in function response, got %q", gotResp)
	}
}
