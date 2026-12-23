package policy_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/ak/aid/backend/internal/config"
	"github.com/ak/aid/backend/internal/gateway/guard"
	"github.com/ak/aid/backend/internal/runtime/policy"
	"github.com/ak/aid/backend/internal/store"
	"github.com/ak/aid/backend/internal/store/sqlite"
)

func TestPolicyEngineClassificationTable(t *testing.T) {
	eng := policy.NewEngine([]config.PolicyRuleConfig{
		{ToolPattern: "mcp_demo_*", Tier: "read_only", Action: "allow"},
	})
	cases := []struct {
		tool       string
		wantTier   policy.Tier
		wantAction policy.Action
	}{
		{"fs_read", policy.TierReadOnly, policy.ActionAllow},
		{"fs_glob", policy.TierReadOnly, policy.ActionAllow},
		{"update_steps", policy.TierReadOnly, policy.ActionAllow},
		{"fs_edit", policy.TierWorkspaceWrite, policy.ActionAskUser},
		{"shell_exec", policy.TierExecShell, policy.ActionAskUser},
		{"mcp_demo_echo", policy.TierReadOnly, policy.ActionAllow},
		{"mcp_unknown_drop", policy.TierUnknown, policy.ActionDeny},
	}
	for _, tc := range cases {
		dec := eng.Classify(tc.tool)
		if dec.Tier != tc.wantTier || dec.Action != tc.wantAction {
			t.Fatalf("Classify(%q) = %+v, want (%s, %s)", tc.tool, dec, tc.wantTier, tc.wantAction)
		}
	}
}

func TestPolicyEngineProfiles(t *testing.T) {
	rules := []config.PolicyRuleConfig{
		{ToolPattern: "fs_edit", Tier: "workspace_write", Action: "ask_user"},
		{ToolPattern: "shell_exec", Tier: "exec_shell", Action: "ask_user"},
	}
	plan := policy.NewEngineForProfile(rules, "plan-readonly")
	if dec := plan.Classify("fs_read"); dec.Action != policy.ActionAllow {
		t.Fatalf("plan-readonly fs_read = %+v, want allow", dec)
	}
	if dec := plan.Classify("update_steps"); dec.Action != policy.ActionAllow {
		t.Fatalf("plan-readonly update_steps = %+v, want allow", dec)
	}
	if dec := plan.Classify("fs_edit"); dec.Action != policy.ActionDeny {
		t.Fatalf("plan-readonly fs_edit = %+v, want deny", dec)
	}
	if dec := plan.Classify("shell_exec"); dec.Action != policy.ActionDeny {
		t.Fatalf("plan-readonly shell_exec = %+v, want deny", dec)
	}

	auto := policy.NewEngineForProfile(rules, "auto-edit")
	if dec := auto.Classify("fs_edit"); dec.Action != policy.ActionAllow {
		t.Fatalf("auto-edit fs_edit = %+v, want allow", dec)
	}
	if dec := auto.Classify("shell_exec"); dec.Action != policy.ActionAskUser {
		t.Fatalf("auto-edit shell_exec = %+v, want ask_user", dec)
	}
	deniedAuto := policy.NewEngineForProfile([]config.PolicyRuleConfig{
		{ToolPattern: "fs_edit", Tier: "workspace_write", Action: "deny"},
	}, "auto-edit")
	if dec := deniedAuto.Classify("fs_edit"); dec.Action != policy.ActionDeny {
		t.Fatalf("auto-edit explicit deny fs_edit = %+v, want deny", dec)
	}
}

func TestApprovalBrokerApproveSessionAndAudit(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "pol.db"))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	defer func() { _ = db.Close() }()
	_, _ = db.CreateSession(ctx, store.CreateSessionParams{SessionID: "ses_1", AgentName: "aid", WorkspaceRoot: "/tmp"})

	sc, _ := guard.NewScanner(guard.ModeRedact, nil)
	broker := policy.NewApprovalBroker(db, sc, nil, "bwrap:strict:no-net", 5*time.Second)

	resCh := make(chan policy.ApprovalResolution, 1)
	go func() {
		r, _ := broker.RequestAndWait(ctx, "ses_1", "run_1", "fs_edit", policy.TierWorkspaceWrite, map[string]any{"path": "a.go"})
		resCh <- r
	}()

	var pending []policy.PendingApproval
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		pending = broker.ListPending()
		if len(pending) == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(pending) != 1 {
		t.Fatalf("expected 1 pending approval, got %d", len(pending))
	}

	if _, err := broker.Decide(ctx, pending[0].ApprovalID, "approve_session", "trusted edit", "tui"); err != nil {
		t.Fatalf("Decide: %v", err)
	}
	res := <-resCh
	if res.Decision != "approve_session" {
		t.Fatalf("got decision %q, want approve_session", res.Decision)
	}
	if !broker.HasSessionGrant("ses_1", "fs_edit") {
		t.Fatalf("expected session grant cached")
	}

	audits, err := db.ListApprovalsAudit(ctx, "ses_1")
	if err != nil || len(audits) != 1 || audits[0].Decision != "approve_session" {
		t.Fatalf("unexpected audits: %+v err=%v", audits, err)
	}
}
