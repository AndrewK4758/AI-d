package runtime_test

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ak/aid/backend/internal/config"
	"github.com/ak/aid/backend/internal/runtime"
	"github.com/ak/aid/backend/internal/store/sqlite"
	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/agent/llmagent"
	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/runner"
	"google.golang.org/adk/v2/session"
	"google.golang.org/adk/v2/workflow"
	"google.golang.org/genai"
)

type fixedTextModel struct {
	name    string
	onCall  func()
	replyFn func(req *model.LLMRequest) string
}

func (m *fixedTextModel) Name() string                  { return m.name }
func (m *fixedTextModel) Capabilities() model.Capabilities { return model.Capabilities{} }
func (m *fixedTextModel) GenerateContent(_ context.Context, req *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		if m.onCall != nil {
			m.onCall()
		}
		text := m.replyFn(req)
		yield(&model.LLMResponse{
			Content:      &genai.Content{Role: genai.RoleModel, Parts: []*genai.Part{{Text: text}}},
			TurnComplete: true,
		}, nil)
	}
}

func makeStepAgent(t *testing.T, name string, order *[]string, mu *sync.Mutex, tag string) agent.Agent {
	t.Helper()
	ag, err := llmagent.New(llmagent.Config{
		Name:        name,
		Description: name,
		Model: &fixedTextModel{
			name: name + "-llm",
			onCall: func() {
				mu.Lock()
				*order = append(*order, name)
				mu.Unlock()
			},
			replyFn: func(req *model.LLMRequest) string {
				return tag
			},
		},
	})
	if err != nil {
		t.Fatalf("llmagent.New(%s): %v", name, err)
	}
	return ag
}

func TestSequentialWorkflowOrderAndPersistence(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var mu sync.Mutex
	var order []string
	stepA := makeStepAgent(t, "stepA", &order, &mu, "alpha")
	stepB := makeStepAgent(t, "stepB", &order, &mu, "beta")
	stepC := makeStepAgent(t, "stepC", &order, &mu, "gamma")

	wf, err := runtime.NewSequentialWorkflow("seq-demo", "sequential", []runtime.WorkflowNodeSpec{
		{Name: "stepA", Agent: stepA},
		{Name: "stepB", Agent: stepB},
		{Name: "stepC", Agent: stepC},
	})
	if err != nil {
		t.Fatalf("NewSequentialWorkflow: %v", err)
	}

	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "wf.db"))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	defer func() { _ = db.Close() }()

	cfg := config.DefaultConfig()
	cfg.Sandbox.Mode = "policy-only"
	mgr, err := runtime.NewManager(runtime.ManagerOptions{
		Config:       cfg,
		Store:        db,
		ArtifactsDir: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}

	rec, err := mgr.RunWorkflow(ctx, runtime.RunWorkflowParams{
		Workflow:      wf,
		Prompt:        "start",
		WorkspaceRoot: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("RunWorkflow: %v", err)
	}
	if rec.Status != runtime.RunStatusCompleted {
		t.Fatalf("status = %s, err = %q", rec.Status, rec.Error)
	}
	mu.Lock()
	gotOrder := append([]string(nil), order...)
	mu.Unlock()
	if strings.Join(gotOrder, ",") != "stepA,stepB,stepC" {
		t.Fatalf("execution order = %v, want [stepA stepB stepC]", gotOrder)
	}
	if !strings.Contains(rec.ResponseText, "gamma") {
		t.Fatalf("expected final output gamma in %q", rec.ResponseText)
	}
}

func TestParallelWorkflowJoinReducer(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var started atomic.Int32
	bothStarted := make(chan struct{})
	barrier := func(label string) workflow.Node {
		return workflow.NewFunctionNode(label, func(ctx agent.Context, _ any) (string, error) {
			if started.Add(1) == 2 {
				close(bothStarted)
			}
			select {
			case <-bothStarted:
			case <-time.After(3 * time.Second):
				return "", fmt.Errorf("%s did not run concurrently with peer", label)
			}
			return "out:" + label, nil
		}, workflow.NodeConfig{})
	}

	var reduced map[string]any
	reducer := runtime.WorkflowNodeSpec{
		Name: "reducer",
		Node: workflow.NewFunctionNode("reducer", func(_ agent.Context, in map[string]any) (string, error) {
			reduced = in
			return fmt.Sprintf("b1=%v,b2=%v", in["branch1"], in["branch2"]), nil
		}, workflow.NodeConfig{}),
	}

	wf, err := runtime.NewParallelWorkflow("par-demo", "parallel", []runtime.WorkflowNodeSpec{
		{Name: "branch1", Node: barrier("branch1")},
		{Name: "branch2", Node: barrier("branch2")},
	}, "join", &reducer)
	if err != nil {
		t.Fatalf("NewParallelWorkflow: %v", err)
	}

	r, err := runner.New(runner.Config{
		AppName:           "aid",
		Agent:             wf,
		SessionService:    session.InMemoryService(),
		AutoCreateSession: true,
	})
	if err != nil {
		t.Fatalf("runner.New: %v", err)
	}
	for _, err := range r.Run(ctx, "local", "ses_par", &genai.Content{Role: genai.RoleUser, Parts: []*genai.Part{{Text: "go"}}}, agent.RunConfig{}) {
		if err != nil {
			t.Fatalf("runner.Run: %v", err)
		}
	}
	if reduced["branch1"] != "out:branch1" || reduced["branch2"] != "out:branch2" {
		t.Fatalf("unexpected join reducer input: %#v", reduced)
	}
}

func TestLoopWorkflowConditionAndMaxIterationsCap(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Case 1: stops when condition satisfied before cap.
	var runs1 atomic.Int32
	wf1, err := runtime.NewLoopWorkflow("loop-cond", "loop until 3", runtime.WorkflowNodeSpec{
		Name: "body",
		Node: workflow.NewFunctionNode("body", func(_ agent.Context, _ any) (int, error) {
			return int(runs1.Add(1)), nil
		}, workflow.NodeConfig{}),
	}, func(_ agent.Context, last any, iter int) (bool, any, error) {
		return iter < 3, last, nil
	}, 10)
	if err != nil {
		t.Fatalf("NewLoopWorkflow cond: %v", err)
	}
	r1, err := runner.New(runner.Config{AppName: "aid", Agent: wf1, SessionService: session.InMemoryService(), AutoCreateSession: true})
	if err != nil {
		t.Fatalf("runner.New: %v", err)
	}
	for _, err := range r1.Run(ctx, "local", "ses_l1", &genai.Content{Role: genai.RoleUser, Parts: []*genai.Part{{Text: "go"}}}, agent.RunConfig{}) {
		if err != nil {
			t.Fatalf("runner.Run loop1: %v", err)
		}
	}
	if runs1.Load() != 3 {
		t.Fatalf("loop cond runs = %d, want 3", runs1.Load())
	}

	// Case 2: evaluator always requests repeat -> terminates cleanly at maxIterations.
	var runs2 atomic.Int32
	wf2, err := runtime.NewLoopWorkflow("loop-cap", "loop cap", runtime.WorkflowNodeSpec{
		Name: "body",
		Node: workflow.NewFunctionNode("body", func(_ agent.Context, _ any) (int, error) {
			return int(runs2.Add(1)), nil
		}, workflow.NodeConfig{}),
	}, func(_ agent.Context, last any, _ int) (bool, any, error) {
		return true, last, nil
	}, 4)
	if err != nil {
		t.Fatalf("NewLoopWorkflow cap: %v", err)
	}
	r2, err := runner.New(runner.Config{AppName: "aid", Agent: wf2, SessionService: session.InMemoryService(), AutoCreateSession: true})
	if err != nil {
		t.Fatalf("runner.New: %v", err)
	}
	for _, err := range r2.Run(ctx, "local", "ses_l2", &genai.Content{Role: genai.RoleUser, Parts: []*genai.Part{{Text: "go"}}}, agent.RunConfig{}) {
		if err != nil {
			t.Fatalf("runner.Run loop2: %v", err)
		}
	}
	if runs2.Load() != 4 {
		t.Fatalf("loop cap runs = %d, want 4", runs2.Load())
	}

	if _, err := runtime.NewLoopWorkflow("bad", "bad", runtime.WorkflowNodeSpec{
		Name: "b",
		Node: workflow.NewFunctionNode("b", func(_ agent.Context, in any) (any, error) { return in, nil }, workflow.NodeConfig{}),
	}, func(_ agent.Context, last any, _ int) (bool, any, error) { return false, last, nil }, 0); err == nil {
		t.Fatalf("expected maxIterations < 1 rejected fail-loud")
	}
}

func TestDirectedGraphConditionalRoutingRetryAndJoinRejection(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var attempts atomic.Int32
	var hitBranch atomic.Value
	retryCfg := workflow.DefaultRetryConfig()
	retryCfg.MaxAttempts = 3
	retryCfg.InitialDelay = time.Millisecond
	retryCfg.MaxDelay = 5 * time.Millisecond

	classifier := workflow.NewFunctionNode("classify", func(ctx agent.Context, _ any) (*session.Event, error) {
		if attempts.Add(1) == 1 {
			return nil, errors.New("transient boom")
		}
		ev := session.NewEvent(ctx, ctx.InvocationID())
		ev.Output = "special"
		ev.Routes = []string{}
		return ev, nil
	}, workflow.NodeConfig{RetryConfig: retryCfg})
	special := workflow.NewFunctionNode("special", func(_ agent.Context, _ any) (string, error) {
		hitBranch.Store("special")
		return "done-special", nil
	}, workflow.NodeConfig{})
	fallback := workflow.NewFunctionNode("fallback", func(_ agent.Context, _ any) (string, error) {
		hitBranch.Store("fallback")
		return "done-fallback", nil
	}, workflow.NodeConfig{})

	wf, err := runtime.NewDirectedGraphWorkflow("graph-demo", "cond", []runtime.WorkflowNodeSpec{
		{Name: "classify", Node: classifier},
		{Name: "special", Node: special},
		{Name: "fallback", Node: fallback},
	}, []runtime.ConditionalRouteSpec{
		{From: "START", To: "classify"},
		{From: "classify", To: "special", Route: runtime.PredicateRoute(func(ev *session.Event) bool {
			s, _ := ev.Output.(string)
			return s == "special"
		})},
		{From: "classify", To: "fallback", Route: workflow.Default},
	})
	if err != nil {
		t.Fatalf("NewDirectedGraphWorkflow: %v", err)
	}
	r, err := runner.New(runner.Config{AppName: "aid", Agent: wf, SessionService: session.InMemoryService(), AutoCreateSession: true})
	if err != nil {
		t.Fatalf("runner.New: %v", err)
	}
	for _, err := range r.Run(ctx, "local", "ses_g1", &genai.Content{Role: genai.RoleUser, Parts: []*genai.Part{{Text: "go"}}}, agent.RunConfig{}) {
		if err != nil {
			t.Fatalf("runner.Run graph: %v", err)
		}
	}
	if attempts.Load() != 2 {
		t.Fatalf("expected retry to recover on attempt 2, got %d", attempts.Load())
	}
	if hitBranch.Load() != "special" {
		t.Fatalf("expected route to special, got %v", hitBranch.Load())
	}

	// Conditional edge targeting JoinNode MUST be rejected fail-loud.
	joinNode := workflow.NewJoinNode("join")
	aNode := workflow.NewFunctionNode("a", func(_ agent.Context, _ any) (string, error) { return "a", nil }, workflow.NodeConfig{})
	if _, err := runtime.NewDirectedGraphWorkflow("bad-join", "bad", []runtime.WorkflowNodeSpec{
		{Name: "a", Node: aNode},
		{Name: "join", Node: joinNode},
	}, []runtime.ConditionalRouteSpec{
		{From: "START", To: "a"},
		{From: "a", To: "join", Route: workflow.StringRoute("go")},
	}); err == nil {
		t.Fatalf("expected conditional edge targeting JoinNode rejected fail-loud")
	}
}
