package runtime_test

import (
	"context"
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
		defer closer.Close()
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
	defer db2.Close()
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
	defer db.Close()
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
