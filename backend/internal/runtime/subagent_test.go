package runtime_test

import (
	"context"
	"errors"
	"iter"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ak/aid/backend/internal/config"
	"github.com/ak/aid/backend/internal/runtime"
	"github.com/ak/aid/backend/internal/runtime/policy"
	"github.com/ak/aid/backend/internal/runtime/tools"
	"github.com/ak/aid/backend/internal/store"
	"github.com/ak/aid/backend/internal/store/sqlite"
	"google.golang.org/adk/v2/model"
	"google.golang.org/genai"
)

func TestNarrowScopeMonotonicity(t *testing.T) {
	parentWS := t.TempDir()
	childWS := filepath.Join(parentWS, "sub")
	if err := os.MkdirAll(childWS, 0o755); err != nil {
		t.Fatalf("mkdir childWS: %v", err)
	}
	outside := t.TempDir()
	escapeLink := filepath.Join(parentWS, "escape")
	if err := os.Symlink(outside, escapeLink); err != nil {
		t.Fatalf("symlink escape: %v", err)
	}
	roDir := t.TempDir()

	baseParent := runtime.AgentScope{
		WorkspaceRoot: parentWS,
		ContextDirs:   []tools.ContextDir{{Path: roDir, ReadOnly: true}},
		AllowedTiers: map[policy.Tier]bool{
			policy.TierReadOnly:       true,
			policy.TierWorkspaceWrite: true,
		},
		AllowNetwork: false,
		MaxBudgetUSD: 1.00,
		MaxTokens:    1000,
		Depth:        0,
		MaxDepth:     2,
	}

	// Valid narrowing succeeds.
	narrowed, err := runtime.NarrowScope(baseParent, runtime.SubagentRequest{
		WorkspaceRoot: childWS,
		ContextDirs:   []tools.ContextDir{{Path: roDir, ReadOnly: true}},
		AllowedTiers:  []policy.Tier{policy.TierReadOnly},
		AllowNetwork:  false,
		MaxBudgetUSD:  0.40,
		MaxTokens:     400,
	}, 0.10, 100)
	if err != nil {
		t.Fatalf("expected valid narrowing to succeed: %v", err)
	}
	if narrowed.Depth != 1 || narrowed.AllowNetwork || narrowed.MaxBudgetUSD != 0.40 || narrowed.MaxTokens != 400 {
		t.Fatalf("unexpected narrowed scope: %+v", narrowed)
	}
	if len(narrowed.AllowedTiers) != 1 || !narrowed.AllowedTiers[policy.TierReadOnly] {
		t.Fatalf("unexpected narrowed tiers: %+v", narrowed.AllowedTiers)
	}

	// Symlink escape rejected.
	if _, err := runtime.NarrowScope(baseParent, runtime.SubagentRequest{WorkspaceRoot: escapeLink}, 0, 0); !errors.Is(err, runtime.ErrWorkspaceEscape) {
		t.Fatalf("expected ErrWorkspaceEscape on symlink, got %v", err)
	}
	// Parent '..' escape rejected.
	if _, err := runtime.NarrowScope(baseParent, runtime.SubagentRequest{WorkspaceRoot: filepath.Join(childWS, "..", "..")}, 0, 0); !errors.Is(err, runtime.ErrWorkspaceEscape) {
		t.Fatalf("expected ErrWorkspaceEscape on traversal, got %v", err)
	}
	// ContextDir ro -> rw widening rejected.
	if _, err := runtime.NarrowScope(baseParent, runtime.SubagentRequest{
		ContextDirs: []tools.ContextDir{{Path: roDir, ReadOnly: false}},
	}, 0, 0); !errors.Is(err, runtime.ErrWorkspaceEscape) {
		t.Fatalf("expected ErrWorkspaceEscape on ro->rw widening, got %v", err)
	}
	// Tier widening rejected.
	if _, err := runtime.NarrowScope(baseParent, runtime.SubagentRequest{
		AllowedTiers: []policy.Tier{policy.TierExecShell},
	}, 0, 0); !errors.Is(err, runtime.ErrTierEscalation) {
		t.Fatalf("expected ErrTierEscalation, got %v", err)
	}
	// Unknown tier rejected.
	if _, err := runtime.NarrowScope(baseParent, runtime.SubagentRequest{
		AllowedTiers: []policy.Tier{policy.Tier("sudo")},
	}, 0, 0); !errors.Is(err, runtime.ErrTierEscalation) {
		t.Fatalf("expected ErrTierEscalation on unknown tier, got %v", err)
	}
	// Network widening rejected.
	if _, err := runtime.NarrowScope(baseParent, runtime.SubagentRequest{
		AllowNetwork: true,
	}, 0, 0); !errors.Is(err, runtime.ErrNetworkEscalation) {
		t.Fatalf("expected ErrNetworkEscalation, got %v", err)
	}
	// Budget escalation & exhaustion rejected.
	if _, err := runtime.NarrowScope(baseParent, runtime.SubagentRequest{
		MaxBudgetUSD: 0.90,
	}, 0.25, 0); !errors.Is(err, runtime.ErrBudgetEscalation) {
		t.Fatalf("expected ErrBudgetEscalation, got %v", err)
	}
	if _, err := runtime.NarrowScope(baseParent, runtime.SubagentRequest{
		MaxBudgetUSD: 0.10,
	}, 1.00, 0); !errors.Is(err, runtime.ErrBudgetExhausted) {
		t.Fatalf("expected ErrBudgetExhausted, got %v", err)
	}
	if _, err := runtime.NarrowScope(baseParent, runtime.SubagentRequest{
		MaxTokens: 500,
	}, 0, 600); !errors.Is(err, runtime.ErrBudgetEscalation) {
		t.Fatalf("expected ErrBudgetEscalation on tokens, got %v", err)
	}
	// Depth overflow rejected.
	deep := baseParent
	deep.Depth = 2
	if _, err := runtime.NarrowScope(deep, runtime.SubagentRequest{}, 0, 0); !errors.Is(err, runtime.ErrMaxDelegationDepth) {
		t.Fatalf("expected ErrMaxDelegationDepth, got %v", err)
	}
}

func TestBudgetTrackerSiblingNonAmplificationAndRefund(t *testing.T) {
	parent, err := runtime.NewBudgetTracker(1.00, 1000)
	if err != nil {
		t.Fatalf("NewBudgetTracker: %v", err)
	}

	child1, err := parent.ReserveChild(0.60, 600)
	if err != nil {
		t.Fatalf("ReserveChild 1: %v", err)
	}
	if _, err := parent.ReserveChild(0.60, 100); !errors.Is(err, runtime.ErrBudgetEscalation) {
		t.Fatalf("expected sibling $0.60 rejected (would amplify $1.00), got %v", err)
	}
	if _, err := parent.ReserveChild(0.10, 600); !errors.Is(err, runtime.ErrBudgetEscalation) {
		t.Fatalf("expected sibling 600 tokens rejected (would amplify 1000), got %v", err)
	}

	if err := child1.Charge(0.25, 200); err != nil {
		t.Fatalf("child1.Charge: %v", err)
	}
	child1.Release()
	child1.Release() // idempotent

	snap := parent.Snapshot()
	if snap.SpentUSD != 0.25 || snap.ReservedUSD != 0 || snap.SpentTokens != 200 || snap.ReservedTokens != 0 {
		t.Fatalf("unexpected parent snapshot after refund: %+v", snap)
	}

	child3, err := parent.ReserveChild(0.60, 600)
	if err != nil {
		t.Fatalf("expected child3 $0.60/600tok to succeed with $0.75/800tok remaining: %v", err)
	}
	child3.Release()
}

type subagentScriptModel struct {
	step       atomic.Int32
	childWS    string
	parentFile string
	lastResp   atomic.Value
}

func (m *subagentScriptModel) Name() string                  { return "subagent-script" }
func (m *subagentScriptModel) Capabilities() model.Capabilities { return model.Capabilities{AcceptsOutputSchemaAndTools: true} }
func (m *subagentScriptModel) GenerateContent(_ context.Context, req *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		switch m.step.Add(1) {
		case 1:
			yield(&model.LLMResponse{
				Content: &genai.Content{
					Role: genai.RoleModel,
					Parts: []*genai.Part{
						{FunctionCall: &genai.FunctionCall{ID: "fc_ok", Name: "fs_read", Args: map[string]any{"path": "inside.txt"}}},
						{FunctionCall: &genai.FunctionCall{ID: "fc_esc", Name: "fs_read", Args: map[string]any{"path": m.parentFile}}},
					},
				},
				UsageMetadata: &genai.GenerateContentResponseUsageMetadata{TotalTokenCount: 25},
				TurnComplete:  true,
			}, nil)
		default:
			var sawInside, sawEscapeErr bool
			for _, c := range req.Contents {
				for _, p := range c.Parts {
					if p.FunctionResponse != nil {
						if p.FunctionResponse.ID == "fc_ok" && strings.Contains(strings.TrimSpace(p.FunctionResponse.Response["content"].(string)), "hello-child") {
							sawInside = true
						}
						if p.FunctionResponse.ID == "fc_esc" {
							if _, hasErr := p.FunctionResponse.Response["error"]; hasErr {
								sawEscapeErr = true
							}
						}
					}
				}
			}
			out := "bad"
			if sawInside && sawEscapeErr {
				out = "isolated-ok"
			}
			m.lastResp.Store(out)
			yield(&model.LLMResponse{
				Content:       &genai.Content{Role: genai.RoleModel, Parts: []*genai.Part{{Text: out}}},
				UsageMetadata: &genai.GenerateContentResponseUsageMetadata{TotalTokenCount: 25},
				TurnComplete:  true,
			}, nil)
		}
	}
}

func TestRunSubagentIsolationAndBudgetEnforcement(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	parentWS := t.TempDir()
	childWS := filepath.Join(parentWS, "child")
	if err := os.MkdirAll(childWS, 0o755); err != nil {
		t.Fatalf("mkdir childWS: %v", err)
	}
	parentSecret := filepath.Join(parentWS, "parent-sibling.txt")
	_ = os.WriteFile(parentSecret, []byte("top-secret"), 0o644)
	_ = os.WriteFile(filepath.Join(childWS, "inside.txt"), []byte("hello-child"), 0o644)

	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "sub.db"))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.CreateSession(ctx, store.CreateSessionParams{SessionID: "ses_parent", AgentName: "aid", WorkspaceRoot: parentWS}); err != nil {
		t.Fatalf("CreateSession parent: %v", err)
	}

	sm := &subagentScriptModel{childWS: childWS, parentFile: parentSecret}
	cfg := config.DefaultConfig()
	cfg.Sandbox.Mode = "policy-only"
	mgr, err := runtime.NewManager(runtime.ManagerOptions{
		Config:       cfg,
		Store:        db,
		ArtifactsDir: t.TempDir(),
		ModelFactory: func(_, _ string) model.LLM { return sm },
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}

	parentBudget, _ := runtime.NewBudgetTracker(1.00, 500)
	parentScope := runtime.AgentScope{
		WorkspaceRoot: parentWS,
		AllowedTiers:  map[policy.Tier]bool{policy.TierReadOnly: true, policy.TierWorkspaceWrite: true},
		AllowNetwork:  false,
		Budget:        parentBudget,
	}

	var calls atomic.Int32
	rec, err := mgr.RunSubagent(ctx, "ses_parent", parentScope, runtime.SubagentRequest{
		Name:          "reader",
		Prompt:        "inspect",
		WorkspaceRoot: childWS,
		AllowedTiers:  []policy.Tier{policy.TierReadOnly},
		MaxBudgetUSD:  0.50,
		MaxTokens:     200,
		CostReader: func(context.Context, string) (float64, error) {
			return float64(calls.Add(1)) * 0.10, nil
		},
	})
	if err != nil {
		t.Fatalf("RunSubagent: %v", err)
	}
	if rec.Status != runtime.RunStatusCompleted || !strings.Contains(rec.ResponseText, "isolated-ok") {
		t.Fatalf("unexpected subagent run: status=%s resp=%q err=%q", rec.Status, rec.ResponseText, rec.Error)
	}
	childSes, err := db.GetSession(ctx, rec.SessionID)
	if err != nil || childSes.ParentID == nil || *childSes.ParentID != "ses_parent" {
		t.Fatalf("expected child session ParentID=ses_parent, got %+v err=%v", childSes, err)
	}
	snap := parentBudget.Snapshot()
	if snap.ReservedUSD != 0 || snap.SpentUSD <= 0 || snap.SpentTokens != 50 {
		t.Fatalf("expected actual spend charged and reservation released on parent, got %+v", snap)
	}

	// Budget exhaustion must abort before firing an extra LLM call.
	var llmTurns atomic.Int32
	exhaustModel := &fixedTextModel{
		name: "exhaust",
		onCall: func() {
			llmTurns.Add(1)
		},
		replyFn: func(*model.LLMRequest) string { return "turn" },
	}
	mgr2, err := runtime.NewManager(runtime.ManagerOptions{
		Config:       cfg,
		Store:        db,
		ArtifactsDir: t.TempDir(),
		ModelFactory: func(_, _ string) model.LLM { return exhaustModel },
	})
	if err != nil {
		t.Fatalf("NewManager2: %v", err)
	}
	parentBudget2, _ := runtime.NewBudgetTracker(0.20, 500)
	parentScope2 := parentScope
	parentScope2.Budget = parentBudget2
	_, err = mgr2.RunSubagent(ctx, "ses_parent", parentScope2, runtime.SubagentRequest{
		Name:          "spender",
		Prompt:        "spend",
		WorkspaceRoot: childWS,
		AllowedTiers:  []policy.Tier{policy.TierReadOnly},
		MaxBudgetUSD:  0.15,
		CostReader:    func(context.Context, string) (float64, error) { return 0.15, nil },
	})
	if !errors.Is(err, runtime.ErrBudgetExhausted) {
		t.Fatalf("expected ErrBudgetExhausted, got %v", err)
	}
	if llmTurns.Load() != 1 {
		t.Fatalf("expected exactly 1 LLM turn before abort, got %d", llmTurns.Load())
	}

	// BuildDelegateSubagentTool constructs delegate_subagent tool cleanly.
	delTool, err := runtime.BuildDelegateSubagentTool(mgr, "ses_parent", parentScope)
	if err != nil || delTool.Name() != "delegate_subagent" {
		t.Fatalf("BuildDelegateSubagentTool: tool=%v err=%v", delTool, err)
	}
}

func TestNarrowScopeNestedLockedOverlayAndPolicyProfileMonotonicity(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	parentWS := t.TempDir()
	lockedDir := filepath.Join(parentWS, "locked")
	if err := os.MkdirAll(lockedDir, 0o755); err != nil {
		t.Fatalf("mkdir lockedDir: %v", err)
	}
	lockedSub := filepath.Join(lockedDir, "deep")
	if err := os.MkdirAll(lockedSub, 0o755); err != nil {
		t.Fatalf("mkdir lockedSub: %v", err)
	}

	extraRW := t.TempDir()
	extraLocked := filepath.Join(extraRW, "secret")
	if err := os.MkdirAll(extraLocked, 0o755); err != nil {
		t.Fatalf("mkdir extraLocked: %v", err)
	}

	parent := runtime.AgentScope{
		WorkspaceRoot: parentWS,
		ContextDirs: []tools.ContextDir{
			{Path: lockedDir, ReadOnly: true},
			{Path: extraRW, ReadOnly: false},
			{Path: extraLocked, ReadOnly: true},
		},
		AllowedTiers: map[policy.Tier]bool{
			policy.TierReadOnly:       true,
			policy.TierWorkspaceWrite: true,
		},
		PolicyProfile: "default-strict",
	}

	// Setting child WorkspaceRoot inside locked RO overlay (or subdir) MUST fail closed.
	for _, target := range []string{lockedDir, lockedSub} {
		if _, err := runtime.NarrowScope(parent, runtime.SubagentRequest{WorkspaceRoot: target}, 0, 0); !errors.Is(err, runtime.ErrWorkspaceEscape) {
			t.Fatalf("expected ErrWorkspaceEscape when child workspace=%q inside RO overlay, got %v", target, err)
		}
	}

	// Keeping child WorkspaceRoot=parentWS with empty ContextDirs MUST preserve lockedDir as ReadOnly.
	// Passing writable extraRW without mentioning extraLocked MUST propagate extraLocked as ReadOnly.
	narrowed, err := runtime.NarrowScope(parent, runtime.SubagentRequest{
		WorkspaceRoot: parentWS,
		ContextDirs:   []tools.ContextDir{{Path: extraRW, ReadOnly: false}},
		AllowedTiers:  []policy.Tier{policy.TierReadOnly, policy.TierWorkspaceWrite},
	}, 0, 0)
	if err != nil {
		t.Fatalf("NarrowScope valid: %v", err)
	}
	resolvedLocked, _ := filepath.EvalSymlinks(lockedDir)
	resolvedExtraLocked, _ := filepath.EvalSymlinks(extraLocked)
	var sawLockedRO, sawExtraLockedRO bool
	for _, d := range narrowed.ContextDirs {
		if d.Path == resolvedLocked && d.ReadOnly {
			sawLockedRO = true
		}
		if d.Path == resolvedExtraLocked && d.ReadOnly {
			sawExtraLockedRO = true
		}
	}
	if !sawLockedRO || !sawExtraLockedRO {
		t.Fatalf("expected locked overlays propagated as ReadOnly, got %+v (want %q and %q)", narrowed.ContextDirs, resolvedLocked, resolvedExtraLocked)
	}

	// PolicyProfile widening rejected and unknown rejected in NarrowScope.
	if _, err := runtime.NarrowScope(parent, runtime.SubagentRequest{PolicyProfile: "auto-edit"}, 0, 0); !errors.Is(err, runtime.ErrPolicyEscalation) {
		t.Fatalf("expected ErrPolicyEscalation default-strict->auto-edit, got %v", err)
	}
	if _, err := runtime.NarrowScope(parent, runtime.SubagentRequest{PolicyProfile: "yolo"}, 0, 0); !errors.Is(err, runtime.ErrPolicyEscalation) {
		t.Fatalf("expected ErrPolicyEscalation for unknown profile, got %v", err)
	}
	roChild, err := runtime.NarrowScope(parent, runtime.SubagentRequest{PolicyProfile: "plan-readonly"}, 0, 0)
	if err != nil || roChild.PolicyProfile != "plan-readonly" {
		t.Fatalf("expected narrowing default-strict->plan-readonly to succeed, got prof=%q err=%v", roChild.PolicyProfile, err)
	}

	// RunSubagent enforces parent session's stored PolicyProfile even when parentScope.PolicyProfile is empty.
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "pol_esc.db"))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.CreateSession(ctx, store.CreateSessionParams{
		SessionID:     "ses_ro_parent",
		AgentName:     "aid",
		WorkspaceRoot: parentWS,
		PolicyProfile: "plan-readonly",
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	cfg := config.DefaultConfig()
	cfg.Sandbox.Mode = "policy-only"
	mgr, err := runtime.NewManager(runtime.ManagerOptions{
		Config:       cfg,
		Store:        db,
		ArtifactsDir: t.TempDir(),
		ModelFactory: func(_, _ string) model.LLM {
			return &fixedTextModel{name: "ok", replyFn: func(*model.LLMRequest) string { return "inherited" }}
		},
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	emptyProfScope := runtime.AgentScope{
		WorkspaceRoot: parentWS,
		AllowedTiers:  map[policy.Tier]bool{policy.TierReadOnly: true, policy.TierWorkspaceWrite: true},
	}
	if _, err := mgr.RunSubagent(ctx, "ses_ro_parent", emptyProfScope, runtime.SubagentRequest{
		Name:          "widen",
		Prompt:        "try auto-edit",
		PolicyProfile: "auto-edit",
	}); !errors.Is(err, runtime.ErrPolicyEscalation) {
		t.Fatalf("expected ErrPolicyEscalation when parent session is plan-readonly and child requests auto-edit, got %v", err)
	}
	if _, err := mgr.RunSubagent(ctx, "ses_ro_parent", emptyProfScope, runtime.SubagentRequest{
		Name:          "widen-default",
		Prompt:        "try default-strict",
		PolicyProfile: "default-strict",
	}); !errors.Is(err, runtime.ErrPolicyEscalation) {
		t.Fatalf("expected ErrPolicyEscalation when parent session is plan-readonly and child requests default-strict, got %v", err)
	}
	okRec, err := mgr.RunSubagent(ctx, "ses_ro_parent", emptyProfScope, runtime.SubagentRequest{
		Name:   "inherit",
		Prompt: "inherit profile",
	})
	if err != nil || okRec.PolicyProfile != "plan-readonly" {
		t.Fatalf("expected child to inherit plan-readonly from parent session, got prof=%q err=%v", okRec.PolicyProfile, err)
	}
}

type interactiveDelegateModel struct {
	childWS    string
	outsideDir string
	parentTurn atomic.Int32
}

func (m *interactiveDelegateModel) Name() string                  { return "interactive-delegate" }
func (m *interactiveDelegateModel) Capabilities() model.Capabilities { return model.Capabilities{AcceptsOutputSchemaAndTools: true} }

func (m *interactiveDelegateModel) GenerateContent(_ context.Context, req *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		isChild := false
		for _, c := range req.Contents {
			for _, p := range c.Parts {
				if strings.Contains(p.Text, "child-marker-xyz") {
					isChild = true
				}
			}
		}
		if isChild {
			yield(&model.LLMResponse{
				Content:      &genai.Content{Role: genai.RoleModel, Parts: []*genai.Part{{Text: "child-delegated-ok"}}},
				TurnComplete: true,
			}, nil)
			return
		}
		turn := m.parentTurn.Add(1)
		if turn == 1 {
			yield(&model.LLMResponse{
				Content: &genai.Content{
					Role: genai.RoleModel,
					Parts: []*genai.Part{
						{FunctionCall: &genai.FunctionCall{
							ID:   "del_ok",
							Name: "delegate_subagent",
							Args: map[string]any{
								"name":           "helper",
								"prompt":         "child-marker-xyz",
								"workspace_root": m.childWS,
								"allowed_tiers":  []any{"read_only"},
							},
						}},
						{FunctionCall: &genai.FunctionCall{
							ID:   "del_esc",
							Name: "delegate_subagent",
							Args: map[string]any{
								"name":           "escape",
								"prompt":         "should-fail",
								"workspace_root": m.outsideDir,
								"allowed_tiers":  []any{"read_only"},
							},
						}},
					},
				},
				TurnComplete: true,
			}, nil)
			return
		}
		var sawChildOK, sawEscapeErr bool
		for _, c := range req.Contents {
			for _, p := range c.Parts {
				if p.FunctionResponse == nil {
					continue
				}
				if p.FunctionResponse.ID == "del_ok" {
					if rt, _ := p.FunctionResponse.Response["response_text"].(string); strings.Contains(rt, "child-delegated-ok") {
						sawChildOK = true
					}
				}
				if p.FunctionResponse.ID == "del_esc" {
					if _, hasErr := p.FunctionResponse.Response["error"]; hasErr {
						sawEscapeErr = true
					}
				}
			}
		}
		reply := "delegation-failed"
		if sawChildOK && sawEscapeErr {
			reply = "interactive-delegation-verified"
		}
		yield(&model.LLMResponse{
			Content:      &genai.Content{Role: genai.RoleModel, Parts: []*genai.Part{{Text: reply}}},
			TurnComplete: true,
		}, nil)
	}
}

func TestInteractiveRunInvokesDelegateSubagentTool(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	parentWS := t.TempDir()
	childWS := filepath.Join(parentWS, "sub")
	outsideDir := t.TempDir()
	if err := os.MkdirAll(childWS, 0o755); err != nil {
		t.Fatalf("mkdir childWS: %v", err)
	}

	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "interactive-del.db"))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	defer func() { _ = db.Close() }()

	cfg := config.DefaultConfig()
	cfg.Sandbox.Mode = "policy-only"
	llm := &interactiveDelegateModel{childWS: childWS, outsideDir: outsideDir}
	mgr, err := runtime.NewManager(runtime.ManagerOptions{
		Config:       cfg,
		Store:        db,
		ArtifactsDir: t.TempDir(),
		ModelFactory: func(_, _ string) model.LLM { return llm },
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}

	rec, err := mgr.StartRun(ctx, runtime.StartRunParams{
		SessionID:     "ses_interactive_parent",
		Prompt:        "delegate this task",
		WorkspaceRoot: parentWS,
		PolicyProfile: "default-strict",
	})
	if err != nil {
		t.Fatalf("StartRun: %v", err)
	}

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		cur, gerr := mgr.GetRun(rec.RunID)
		if gerr != nil {
			t.Fatalf("GetRun(%s): %v", rec.RunID, gerr)
		}
		if cur.Status == runtime.RunStatusCompleted || cur.Status == runtime.RunStatusFailed || cur.Status == runtime.RunStatusCancelled {
			if cur.Status != runtime.RunStatusCompleted {
				t.Fatalf("parent run ended %s: %s", cur.Status, cur.Error)
			}
			if !strings.Contains(cur.ResponseText, "interactive-delegation-verified") {
				t.Fatalf("unexpected parent response: %q", cur.ResponseText)
			}
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	sessions, err := db.ListSessions(ctx)
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	foundChild := false
	for _, s := range sessions {
		if s.ParentID != nil && *s.ParentID == "ses_interactive_parent" {
			foundChild = true
			if s.WorkspaceRoot != childWS {
				t.Fatalf("child workspace = %q, want %q", s.WorkspaceRoot, childWS)
			}
		}
	}
	if !foundChild {
		t.Fatalf("expected child session with ParentID=ses_interactive_parent; got %+v", sessions)
	}
}
