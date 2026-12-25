package runtime

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ak/aid/backend/internal/runtime/policy"
	"github.com/ak/aid/backend/internal/runtime/tools"
	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/agent/workflowagent"
	"google.golang.org/adk/v2/plugin"
	"google.golang.org/adk/v2/runner"
	"google.golang.org/adk/v2/session"
	"google.golang.org/adk/v2/workflow"
	"google.golang.org/genai"
)

// WorkflowNodeSpec describes a node in a directed ADK v2 workflow graph.
// Exactly one of Agent or Node must be provided.
type WorkflowNodeSpec struct {
	Name    string
	Agent   agent.Agent
	Node    workflow.Node
	Timeout time.Duration
	Retry   *workflow.RetryConfig
}

// ConditionalRouteSpec declares a directed edge (unconditional when Route == nil).
type ConditionalRouteSpec struct {
	From  string
	To    string
	Route workflow.Route
}

// PredicateRoute adapts a Go predicate into a workflow.Route.
// Note: ADK v2's scheduler only evaluates concrete Route.Matches callbacks when
// the source node emits a *session.Event with a non-nil Routes slice (e.g.
// ev.Routes = []string{} alongside ev.Output).
type PredicateRoute func(*session.Event) bool

func (p PredicateRoute) Matches(ev *session.Event) bool {
	if p == nil || ev == nil {
		return false
	}
	return p(ev)
}

// LoopEvalFunc evaluates whether a loop workflow should repeat after a body activation.
// iteration is 1-indexed for the current invocation.
type LoopEvalFunc func(ctx agent.Context, lastOutput any, iteration int) (repeat bool, nextInput any, err error)

// RunWorkflowParams configures execution of a compiled workflow agent via Manager.
type RunWorkflowParams struct {
	SessionID     string
	Workflow      agent.Agent
	Prompt        string
	WorkspaceRoot string
	PolicyProfile string
}

func resolveWorkflowNode(spec WorkflowNodeSpec) (workflow.Node, agent.Agent, error) {
	hasAgent := spec.Agent != nil
	hasNode := spec.Node != nil
	if hasAgent == hasNode {
		return nil, nil, fmt.Errorf("workflow node %q must set exactly one of Agent or Node", spec.Name)
	}
	if hasNode {
		if spec.Timeout > 0 || spec.Retry != nil {
			return nil, nil, fmt.Errorf("workflow node %q with prebuilt Node cannot override Timeout or Retry (set NodeConfig when building Node)", spec.Name)
		}
		if spec.Name != "" && spec.Node.Name() != spec.Name {
			return nil, nil, fmt.Errorf("workflow node spec name %q does not match Node.Name() %q", spec.Name, spec.Node.Name())
		}
		return spec.Node, nil, nil
	}
	n, err := workflow.NewAgentNode(spec.Agent, workflow.NodeConfig{
		Timeout:     spec.Timeout,
		RetryConfig: spec.Retry,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("build agent node %q: %w", spec.Name, err)
	}
	return n, spec.Agent, nil
}

// NewSequentialWorkflow compiles a strictly ordered chain START -> step[0] -> ... -> step[n-1].
func NewSequentialWorkflow(name, desc string, steps []WorkflowNodeSpec) (agent.Agent, error) {
	if strings.TrimSpace(name) == "" {
		return nil, errors.New("workflow name is required")
	}
	if len(steps) == 0 {
		return nil, errors.New("sequential workflow requires at least one step")
	}
	chain := make([]workflow.Node, 0, len(steps)+1)
	chain = append(chain, workflow.Start)
	var subAgents []agent.Agent
	seen := make(map[string]bool, len(steps))
	for _, s := range steps {
		n, sub, err := resolveWorkflowNode(s)
		if err != nil {
			return nil, err
		}
		if seen[n.Name()] {
			return nil, fmt.Errorf("duplicate workflow node name %q", n.Name())
		}
		seen[n.Name()] = true
		chain = append(chain, n)
		if sub != nil {
			subAgents = append(subAgents, sub)
		}
	}
	return workflowagent.New(workflowagent.Config{
		Name:        name,
		Description: desc,
		SubAgents:   subAgents,
		Edges:       workflow.Chain(chain...),
	})
}

// NewParallelWorkflow fans out from START to all branches concurrently, converges at a
// JoinNode barrier emitting map[string]any keyed by branch name, and optionally feeds a reducer.
func NewParallelWorkflow(name, desc string, branches []WorkflowNodeSpec, joinName string, reducer *WorkflowNodeSpec) (agent.Agent, error) {
	if strings.TrimSpace(name) == "" {
		return nil, errors.New("workflow name is required")
	}
	if len(branches) == 0 {
		return nil, errors.New("parallel workflow requires at least one branch")
	}
	if strings.TrimSpace(joinName) == "" {
		return nil, errors.New("parallel workflow joinName is required")
	}
	seen := map[string]bool{joinName: true}
	branchNodes := make([]workflow.Node, 0, len(branches))
	var subAgents []agent.Agent
	for _, b := range branches {
		n, sub, err := resolveWorkflowNode(b)
		if err != nil {
			return nil, err
		}
		if seen[n.Name()] {
			return nil, fmt.Errorf("duplicate workflow node name %q", n.Name())
		}
		seen[n.Name()] = true
		branchNodes = append(branchNodes, n)
		if sub != nil {
			subAgents = append(subAgents, sub)
		}
	}
	join := workflow.NewJoinNode(joinName)
	eb := workflow.NewEdgeBuilder().
		AddFanOut(workflow.Start, branchNodes...).
		AddFanIn(join, branchNodes...)
	if reducer != nil {
		redNode, sub, err := resolveWorkflowNode(*reducer)
		if err != nil {
			return nil, err
		}
		if seen[redNode.Name()] {
			return nil, fmt.Errorf("duplicate workflow node name %q", redNode.Name())
		}
		eb.Add(join, redNode)
		if sub != nil {
			subAgents = append(subAgents, sub)
		}
	}
	return workflowagent.New(workflowagent.Config{
		Name:        name,
		Description: desc,
		SubAgents:   subAgents,
		Edges:       eb.Build(),
	})
}

func readLoopIter(val any) int {
	switch v := val.(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	case uint64:
		return int(v)
	default:
		return 0
	}
}

// NewLoopWorkflow executes body repeatedly using a conditional StringRoute("repeat") back-edge
// until evalFn returns repeat=false or maxIterations is reached.
func NewLoopWorkflow(name, desc string, body WorkflowNodeSpec, evalFn LoopEvalFunc, maxIterations int) (agent.Agent, error) {
	if strings.TrimSpace(name) == "" {
		return nil, errors.New("workflow name is required")
	}
	if evalFn == nil {
		return nil, errors.New("loop workflow requires evalFn")
	}
	if maxIterations < 1 {
		return nil, fmt.Errorf("loop workflow maxIterations must be >= 1, got %d", maxIterations)
	}
	bodyNode, sub, err := resolveWorkflowNode(body)
	if err != nil {
		return nil, err
	}
	evalName := name + "_eval"
	exitName := name + "_exit"
	if bodyNode.Name() == evalName || bodyNode.Name() == exitName {
		return nil, fmt.Errorf("loop body node name %q conflicts with reserved loop node", bodyNode.Name())
	}

	evalNode := workflow.NewFunctionNode(evalName, func(ctx agent.Context, input any) (*session.Event, error) {
		stateKey := fmt.Sprintf("aid:loop:%s:%s", name, ctx.InvocationID())
		iter := 0
		if raw, gerr := ctx.State().Get(stateKey); gerr == nil {
			iter = readLoopIter(raw)
		}
		iter++
		if serr := ctx.State().Set(stateKey, iter); serr != nil {
			return nil, fmt.Errorf("persist loop iteration: %w", serr)
		}
		repeat, nextInput, eerr := evalFn(ctx, input, iter)
		if eerr != nil {
			return nil, eerr
		}
		route := "exit"
		if repeat && iter < maxIterations {
			route = "repeat"
		}
		ev := session.NewEvent(ctx, ctx.InvocationID())
		ev.Routes = []string{route}
		ev.Output = nextInput
		return ev, nil
	}, workflow.NodeConfig{})

	exitNode := workflow.NewFunctionNode(exitName, func(ctx agent.Context, input any) (*session.Event, error) {
		ev := session.NewEvent(ctx, ctx.InvocationID())
		ev.Output = input
		if s, ok := input.(string); ok && s != "" {
			ev.Content = &genai.Content{Role: genai.RoleModel, Parts: []*genai.Part{{Text: s}}}
		}
		return ev, nil
	}, workflow.NodeConfig{})

	eb := workflow.NewEdgeBuilder().
		Add(workflow.Start, bodyNode).
		Add(bodyNode, evalNode).
		AddRoute(evalNode, bodyNode, workflow.StringRoute("repeat")).
		AddRoute(evalNode, exitNode, workflow.StringRoute("exit"))

	var subAgents []agent.Agent
	if sub != nil {
		subAgents = append(subAgents, sub)
	}
	return workflowagent.New(workflowagent.Config{
		Name:        name,
		Description: desc,
		SubAgents:   subAgents,
		Edges:       eb.Build(),
	})
}

// NewDirectedGraphWorkflow builds an arbitrary directed ADK v2 workflow graph with
// optional conditional routes and node-level retry/timeout config. Conditional edges
// targeting a *workflow.JoinNode are rejected fail-loud because ADK skips JoinNode in
// validateFanIn.
func NewDirectedGraphWorkflow(name, desc string, nodes []WorkflowNodeSpec, edges []ConditionalRouteSpec) (agent.Agent, error) {
	if strings.TrimSpace(name) == "" {
		return nil, errors.New("workflow name is required")
	}
	if len(nodes) == 0 {
		return nil, errors.New("directed graph workflow requires at least one node")
	}
	nodeByName := map[string]workflow.Node{
		workflow.Start.Name(): workflow.Start,
	}
	var subAgents []agent.Agent
	for _, spec := range nodes {
		n, sub, err := resolveWorkflowNode(spec)
		if err != nil {
			return nil, err
		}
		if _, exists := nodeByName[n.Name()]; exists {
			return nil, fmt.Errorf("duplicate workflow node name %q", n.Name())
		}
		nodeByName[n.Name()] = n
		if sub != nil {
			subAgents = append(subAgents, sub)
		}
	}

	eb := workflow.NewEdgeBuilder()
	for _, e := range edges {
		from, ok := nodeByName[e.From]
		if !ok {
			return nil, fmt.Errorf("workflow edge references unknown source node %q", e.From)
		}
		to, ok := nodeByName[e.To]
		if !ok {
			return nil, fmt.Errorf("workflow edge references unknown target node %q", e.To)
		}
		if e.Route != nil {
			if _, isJoin := to.(*workflow.JoinNode); isJoin {
				return nil, fmt.Errorf("conditional edge %q -> %q cannot target JoinNode (fail closed)", e.From, e.To)
			}
			eb.AddRoute(from, to, e.Route)
		} else {
			eb.Add(from, to)
		}
	}

	return workflowagent.New(workflowagent.Config{
		Name:        name,
		Description: desc,
		SubAgents:   subAgents,
		Edges:       eb.Build(),
	})
}

// RunWorkflow executes a compiled ADK v2 workflow agent through Manager's SQLite-backed
// session/artifact/memory services and unified aid-policy plugin.
func (m *Manager) RunWorkflow(ctx context.Context, params RunWorkflowParams) (RunRecord, error) {
	if params.Workflow == nil {
		return RunRecord{}, errors.New("workflow agent is required")
	}
	if strings.TrimSpace(params.Prompt) == "" {
		return RunRecord{}, errors.New("prompt is required")
	}
	ws := strings.TrimSpace(params.WorkspaceRoot)
	if ws != "" {
		norm, err := ValidateAndNormalizeDir(ws)
		if err != nil {
			return RunRecord{}, err
		}
		ws = norm
	}
	policyProfile := strings.TrimSpace(params.PolicyProfile)
	if policyProfile == "" {
		policyProfile = "default-strict"
	}
	sessionID := strings.TrimSpace(params.SessionID)
	appName := params.Workflow.Name()
	if appName == "" {
		appName = defaultAppName
	}
	if sessionID == "" {
		cr, err := m.sessions.Create(ctx, &session.CreateRequest{
			AppName: appName,
			UserID:  defaultUserID,
			State: map[string]any{
				"title":          sessionTitleFromPrompt(params.Prompt),
				"workspace_root": ws,
				"policy_profile": policyProfile,
			},
		})
		if err != nil {
			return RunRecord{}, err
		}
		sessionID = cr.Session.ID()
	}

	runID := newRunID()
	rec := RunRecord{
		RunID:         runID,
		SessionID:     sessionID,
		Status:        RunStatusRunning,
		PolicyProfile: policyProfile,
		Model:         "workflow:" + appName,
		Prompt:        params.Prompt,
		CreatedAtNS:   time.Now().UnixNano(),
	}
	entry := &runEntry{rec: rec}
	m.mu.Lock()
	m.runs[runID] = entry
	m.mu.Unlock()

	setStatus := func(st RunStatus, errMsg string) {
		entry.mu.Lock()
		entry.rec.Status = st
		if errMsg != "" {
			entry.rec.Error = errMsg
		}
		if st == RunStatusCompleted || st == RunStatusFailed || st == RunStatusCancelled {
			entry.rec.FinishedAtNS = time.Now().UnixNano()
		}
		entry.mu.Unlock()
	}

	cfg := m.Config()
	runPolicyEngine := policy.NewEngineForProfile(effectivePolicyRules(cfg), policyProfile)
	polPlugin, err := policy.NewPlugin(
		runPolicyEngine,
		m.broker,
		sessionID,
		runID,
		func(st string) { setStatus(RunStatus(st), "") },
		policy.PluginOffloadConfig{
			Artifacts:     m.artifacts,
			AppName:       appName,
			UserID:        defaultUserID,
			NetworkGrants: tools.NewNetworkGrantStore(),
		},
	)
	if err != nil {
		setStatus(RunStatusFailed, err.Error())
		m.emitFailure(sessionID, runID, err.Error())
		return cloneRunRecord(entry.rec), err
	}

	r, err := runner.New(runner.Config{
		AppName:           appName,
		Agent:             params.Workflow,
		SessionService:    m.sessions,
		ArtifactService:   m.artifacts,
		MemoryService:     m.memory,
		AutoCreateSession: true,
		PluginConfig: runner.PluginConfig{
			Plugins: []*plugin.Plugin{polPlugin},
		},
	})
	if err != nil {
		setStatus(RunStatusFailed, err.Error())
		m.emitFailure(sessionID, runID, err.Error())
		return cloneRunRecord(entry.rec), err
	}

	if m.pub != nil {
		m.pub.PublishEvent("run.started", "", sessionID, runID, map[string]any{
			"run_id":         runID,
			"session_id":     sessionID,
			"model":          rec.Model,
			"policy_profile": policyProfile,
			"prompt":         params.Prompt,
		})
	}

	msg := &genai.Content{
		Role:  genai.RoleUser,
		Parts: []*genai.Part{{Text: params.Prompt}},
	}
	var respBuf, thinkBuf strings.Builder
	var streamedText, streamedThink bool
	for ev, rerr := range r.Run(ctx, defaultUserID, sessionID, msg, agent.RunConfig{}) {
		if rerr != nil {
			status := RunStatusFailed
			if ctx.Err() != nil {
				status = RunStatusCancelled
			}
			setStatus(status, rerr.Error())
			m.emitFailure(sessionID, runID, rerr.Error())
			entry.mu.RLock()
			out := cloneRunRecord(entry.rec)
			entry.mu.RUnlock()
			return out, rerr
		}
		if ev == nil || ev.Content == nil {
			continue
		}
		for _, p := range ev.Content.Parts {
			if p == nil || p.Text == "" {
				continue
			}
			if p.Thought {
				if !ev.Partial && streamedThink {
					continue
				}
				if ev.Partial {
					streamedThink = true
				}
				thinkBuf.WriteString(p.Text)
				entry.mu.Lock()
				entry.rec.ThinkingText = thinkBuf.String()
				entry.mu.Unlock()
				if m.pub != nil {
					m.pub.PublishEvent("run.thinking", "", sessionID, runID, map[string]any{"run_id": runID, "delta": p.Text})
				}
			} else {
				if !ev.Partial && streamedText {
					continue
				}
				if ev.Partial {
					streamedText = true
				}
				respBuf.WriteString(p.Text)
				entry.mu.Lock()
				entry.rec.ResponseText = respBuf.String()
				entry.mu.Unlock()
				if m.pub != nil {
					m.pub.PublishEvent("run.token", "", sessionID, runID, map[string]any{"run_id": runID, "delta": p.Text})
				}
			}
		}
		if !ev.Partial {
			streamedText = false
			streamedThink = false
		}
	}

	setStatus(RunStatusCompleted, "")
	if m.pub != nil {
		m.pub.PublishEvent("run.completed", "", sessionID, runID, map[string]any{
			"run_id":        runID,
			"session_id":    sessionID,
			"response_text": respBuf.String(),
			"thinking_text": thinkBuf.String(),
		})
	}
	entry.mu.RLock()
	out := cloneRunRecord(entry.rec)
	entry.mu.RUnlock()
	return out, nil
}
