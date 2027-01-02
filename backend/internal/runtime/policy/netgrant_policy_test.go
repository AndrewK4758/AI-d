package policy_test

import (
	"context"
	"iter"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/ak/aid/backend/internal/config"
	"github.com/ak/aid/backend/internal/gateway/guard"
	"github.com/ak/aid/backend/internal/runtime/policy"
	"github.com/ak/aid/backend/internal/runtime/sandbox"
	"github.com/ak/aid/backend/internal/runtime/tools"
	"github.com/ak/aid/backend/internal/store"
	"github.com/ak/aid/backend/internal/store/sqlite"
	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/agent/llmagent"
	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/plugin"
	"google.golang.org/adk/v2/runner"
	"google.golang.org/adk/v2/session"
	"google.golang.org/genai"
)

func TestClassifyToolCallNetworkDelegateAndAllowedTiers(t *testing.T) {
	// Blanket empty-tier and exec_shell rules MUST NOT match shell_exec(allow_network: true).
	eng := policy.NewEngine([]config.PolicyRuleConfig{
		{ToolPattern: "shell_exec", Action: "allow"},
		{ToolPattern: "shell_exec", Tier: "exec_shell", Action: "allow"},
	})
	if dec := eng.ClassifyToolCall("shell_exec", map[string]any{"command": "ls"}); dec.Tier != policy.TierExecShell || dec.Action != policy.ActionAllow {
		t.Fatalf("plain shell_exec = %+v, want (exec_shell, allow)", dec)
	}
	if dec := eng.ClassifyToolCall("shell_exec", map[string]any{"command": "curl", "allow_network": true}); dec.Tier != policy.TierNetwork || dec.Action != policy.ActionAskUser {
		t.Fatalf("network shell_exec = %+v, want (network, ask_user)", dec)
	}
	if dec := eng.ClassifyToolCall("shell_exec", map[string]any{"command": "curl", "allow_network": "true"}); dec.Tier != policy.TierUnknown || dec.Action != policy.ActionDeny {
		t.Fatalf("non-bool allow_network = %+v, want (unknown, deny)", dec)
	}

	netEng := policy.NewEngine([]config.PolicyRuleConfig{
		{ToolPattern: "shell_exec", Tier: "network", Action: "allow"},
	})
	if dec := netEng.ClassifyToolCall("shell_exec", map[string]any{"command": "curl", "allow_network": true}); dec.Tier != policy.TierNetwork || dec.Action != policy.ActionAllow {
		t.Fatalf("explicit network rule = %+v, want (network, allow)", dec)
	}

	planNet := policy.NewEngineForProfile([]config.PolicyRuleConfig{
		{ToolPattern: "shell_exec", Tier: "network", Action: "allow"},
	}, "plan-readonly")
	if dec := planNet.ClassifyToolCall("shell_exec", map[string]any{"command": "curl", "allow_network": true}); dec.Action != policy.ActionDeny {
		t.Fatalf("plan-readonly network shell_exec = %+v, want deny", dec)
	}

	// WithAllowedTiers overrides auto-edit profile.
	scoped := policy.NewEngineForProfile(nil, "auto-edit").WithAllowedTiers(map[policy.Tier]bool{
		policy.TierReadOnly: true,
	})
	if dec := scoped.ClassifyToolCall("fs_edit", nil); dec.Action != policy.ActionDeny {
		t.Fatalf("scoped auto-edit fs_edit = %+v, want deny", dec)
	}
	if dec := scoped.ClassifyToolCall("fs_read", nil); dec.Action != policy.ActionAllow {
		t.Fatalf("scoped auto-edit fs_read = %+v, want allow", dec)
	}

	// delegate_subagent classification + fail-closed validation.
	cases := []struct {
		name       string
		args       map[string]any
		wantTier   policy.Tier
		wantAction policy.Action
	}{
		{"default_ro", map[string]any{"prompt": "scan"}, policy.TierReadOnly, policy.ActionAllow},
		{"write_tier", map[string]any{"allowed_tiers": []any{"read_only", "workspace_write"}}, policy.TierWorkspaceWrite, policy.ActionAskUser},
		{"exec_tier", map[string]any{"allowed_tiers": []string{"read_only", "exec_shell"}}, policy.TierExecShell, policy.ActionAskUser},
		{"net_flag", map[string]any{"allowed_tiers": []any{"read_only"}, "allow_network": true}, policy.TierNetwork, policy.ActionAskUser},
		{"bad_tier", map[string]any{"allowed_tiers": []any{"read_only", "sudo"}}, policy.TierUnknown, policy.ActionDeny},
		{"non_string_tier", map[string]any{"allowed_tiers": []any{123}}, policy.TierUnknown, policy.ActionDeny},
		{"bad_net_type", map[string]any{"allow_network": "yes"}, policy.TierUnknown, policy.ActionDeny},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dec := eng.ClassifyToolCall("delegate_subagent", tc.args)
			if dec.Tier != tc.wantTier || dec.Action != tc.wantAction {
				t.Fatalf("ClassifyToolCall(delegate_subagent, %v) = %+v, want (%s, %s)", tc.args, dec, tc.wantTier, tc.wantAction)
			}
		})
	}
	if dec := planNet.ClassifyToolCall("delegate_subagent", map[string]any{"allowed_tiers": []any{"workspace_write"}}); dec.Action != policy.ActionDeny {
		t.Fatalf("plan-readonly delegate_subagent workspace_write = %+v, want deny", dec)
	}

	// Web search & fetch: default (network, ask_user), immune to wildcard read_only allow,
	// governed by empty-tier or explicit network rules, blocked in plan-readonly and scoped tiers.
	webWildcard := policy.NewEngine([]config.PolicyRuleConfig{
		{ToolPattern: "*", Tier: "read_only", Action: "allow"},
	})
	for _, wn := range []string{"web_search", "web.search", "web_fetch", "web.fetch"} {
		if dec := eng.ClassifyToolCall(wn, nil); dec.Tier != policy.TierNetwork || dec.Action != policy.ActionAskUser {
			t.Fatalf("default %s = %+v, want (network, ask_user)", wn, dec)
		}
		if dec := webWildcard.ClassifyToolCall(wn, nil); dec.Tier != policy.TierNetwork || dec.Action != policy.ActionAskUser {
			t.Fatalf("wildcard read_only must not downgrade %s: got %+v", wn, dec)
		}
		if dec := planNet.ClassifyToolCall(wn, nil); dec.Action != policy.ActionDeny {
			t.Fatalf("plan-readonly %s = %+v, want deny", wn, dec)
		}
		if dec := scoped.ClassifyToolCall(wn, nil); dec.Action != policy.ActionDeny {
			t.Fatalf("scoped without network %s = %+v, want deny", wn, dec)
		}
	}
	webAllow := policy.NewEngine([]config.PolicyRuleConfig{
		{ToolPattern: "web_search", Tier: "network", Action: "allow"},
		{ToolPattern: "web_fetch", Action: "allow"},
	})
	if dec := webAllow.ClassifyToolCall("web_search", nil); dec.Tier != policy.TierNetwork || dec.Action != policy.ActionAllow {
		t.Fatalf("explicit network web_search = %+v, want (network, allow)", dec)
	}
	if dec := webAllow.ClassifyToolCall("web_fetch", nil); dec.Tier != policy.TierNetwork || dec.Action != policy.ActionAllow {
		t.Fatalf("empty-tier web_fetch = %+v, want (network, allow)", dec)
	}
	webDeny := policy.NewEngine([]config.PolicyRuleConfig{
		{ToolPattern: "web_*", Tier: "read_only", Action: "deny"},
	})
	if dec := webDeny.ClassifyToolCall("web_search", nil); dec.Tier != policy.TierNetwork || dec.Action != policy.ActionDeny {
		t.Fatalf("deny rule web_search = %+v, want (network, deny)", dec)
	}
}

type recordSandbox struct {
	calls []sandbox.ExecRequest
}

func (s *recordSandbox) Name() string    { return "record" }
func (s *recordSandbox) Profile() string { return "record:strict:no-net" }
func (s *recordSandbox) Exec(_ context.Context, req sandbox.ExecRequest) (sandbox.ExecResult, error) {
	s.calls = append(s.calls, req)
	return sandbox.ExecResult{Stdout: "ran"}, nil
}

type scriptedCallsModel struct {
	step  int
	calls []*genai.FunctionCall
}

func (m *scriptedCallsModel) Name() string                  { return "scripted-calls" }
func (m *scriptedCallsModel) Capabilities() model.Capabilities { return model.Capabilities{AcceptsOutputSchemaAndTools: true} }
func (m *scriptedCallsModel) GenerateContent(_ context.Context, _ *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		if m.step < len(m.calls) {
			fc := m.calls[m.step]
			m.step++
			yield(&model.LLMResponse{
				Content:      &genai.Content{Role: genai.RoleModel, Parts: []*genai.Part{{FunctionCall: fc}}},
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

func TestTierScopedSessionGrantsAndNetworkGrantIntegration(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "pol_net.db"))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	defer func() { _ = db.Close() }()
	_, _ = db.CreateSession(ctx, store.CreateSessionParams{SessionID: "ses_net", AgentName: "aid", WorkspaceRoot: t.TempDir()})

	sc, _ := guard.NewScanner(guard.ModeRedact, nil)
	broker := policy.NewApprovalBroker(db, sc, nil, "docker:strict:no-net", 5*time.Second)
	netGrants := tools.NewNetworkGrantStore()
	sb := &recordSandbox{}

	wsTools, err := tools.BuildWorkspaceTools(tools.PackOptions{
		WorkspaceRoot: t.TempDir(),
		Sandbox:       sb,
		NetworkGrants: netGrants,
	})
	if err != nil {
		t.Fatalf("BuildWorkspaceTools: %v", err)
	}

	eng := policy.NewEngine(nil)
	polPlugin, err := policy.NewPlugin(eng, broker, "ses_net", "run_1", nil, policy.PluginOffloadConfig{
		NetworkGrants: netGrants,
	})
	if err != nil {
		t.Fatalf("NewPlugin: %v", err)
	}

	// 1) approve_session on exec_shell, 2) deny network, 3) approve_once network.
	decisions := []string{"approve_session", "deny", "approve_once"}
	var mu sync.Mutex
	seenTiers := make([]policy.Tier, 0, 3)
	deciderDone := make(chan struct{})
	go func() {
		defer close(deciderDone)
		for _, dec := range decisions {
			deadline := time.Now().Add(3 * time.Second)
			for time.Now().Before(deadline) {
				pending := broker.ListPending()
				if len(pending) == 1 {
					mu.Lock()
					seenTiers = append(seenTiers, pending[0].CapabilityTier)
					mu.Unlock()
					_, _ = broker.Decide(ctx, pending[0].ApprovalID, dec, "test", "operator")
					break
				}
				time.Sleep(5 * time.Millisecond)
			}
		}
	}()

	mdl := &scriptedCallsModel{
		calls: []*genai.FunctionCall{
			{ID: "fc_exec_1", Name: "shell_exec", Args: map[string]any{"command": "echo 1"}},
			{ID: "fc_net_deny", Name: "shell_exec", Args: map[string]any{"command": "curl a", "allow_network": true}},
			{ID: "fc_net_ok", Name: "shell_exec", Args: map[string]any{"command": "curl b", "allow_network": true}},
		},
	}
	ag, err := llmagent.New(llmagent.Config{
		Name:  "aid",
		Model: mdl,
		Tools: wsTools,
	})
	if err != nil {
		t.Fatalf("llmagent.New: %v", err)
	}
	r, err := runner.New(runner.Config{
		AppName:           "aid",
		Agent:             ag,
		SessionService:    session.InMemoryService(),
		AutoCreateSession: true,
		PluginConfig: runner.PluginConfig{
			Plugins: []*plugin.Plugin{polPlugin},
		},
	})
	if err != nil {
		t.Fatalf("runner.New: %v", err)
	}
	for _, err := range r.Run(ctx, "local", "ses_net", &genai.Content{Role: genai.RoleUser, Parts: []*genai.Part{{Text: "go"}}}, agent.RunConfig{}) {
		if err != nil {
			t.Fatalf("runner.Run: %v", err)
		}
	}
	<-deciderDone

	if broker.HasSessionGrantForTier("ses_net", "shell_exec", policy.TierNetwork) {
		t.Fatalf("exec_shell session grant must not grant TierNetwork")
	}
	if !broker.HasSessionGrantForTier("ses_net", "shell_exec", policy.TierExecShell) {
		t.Fatalf("expected exec_shell session grant recorded")
	}
	if len(sb.calls) != 2 {
		t.Fatalf("expected exactly 2 sandbox executions (exec_shell + approved net), got %d: %+v", len(sb.calls), sb.calls)
	}
	if sb.calls[0].AllowNetwork {
		t.Fatalf("call 0 must have AllowNetwork=false")
	}
	if !sb.calls[1].AllowNetwork {
		t.Fatalf("call 1 must have AllowNetwork=true")
	}
	mu.Lock()
	gotTiers := append([]policy.Tier(nil), seenTiers...)
	mu.Unlock()
	if len(gotTiers) != 3 || gotTiers[0] != policy.TierExecShell || gotTiers[1] != policy.TierNetwork || gotTiers[2] != policy.TierNetwork {
		t.Fatalf("unexpected approval tiers: %v", gotTiers)
	}
}
