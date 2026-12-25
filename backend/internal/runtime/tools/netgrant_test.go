package tools_test

import (
	"context"
	"testing"

	"github.com/ak/aid/backend/internal/runtime/sandbox"
	"github.com/ak/aid/backend/internal/runtime/tools"
	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/tool"
	"google.golang.org/adk/v2/tool/toolconfirmation"
)

type callIDToolCtx struct {
	agent.Context
	callID string
}

func (c callIDToolCtx) FunctionCallID() string                           { return c.callID }
func (c callIDToolCtx) ToolConfirmation() *toolconfirmation.ToolConfirmation { return nil }

type captureSandbox struct {
	called int
	last   sandbox.ExecRequest
}

func (s *captureSandbox) Name() string    { return "capture" }
func (s *captureSandbox) Profile() string { return "capture:strict:no-net" }
func (s *captureSandbox) Exec(_ context.Context, req sandbox.ExecRequest) (sandbox.ExecResult, error) {
	s.called++
	s.last = req
	return sandbox.ExecResult{Stdout: "ok"}, nil
}

func TestNetworkGrantStoreFailClosedAndSingleUse(t *testing.T) {
	gs := tools.NewNetworkGrantStore()
	if gs.Grant("") || gs.Grant("   ") {
		t.Fatalf("expected empty/whitespace callID grant rejected")
	}
	if gs.Consume("") || gs.Consume("   ") {
		t.Fatalf("expected empty/whitespace callID consume rejected")
	}
	if gs.Consume("fc_missing") {
		t.Fatalf("expected missing grant rejected")
	}
	if !gs.Grant("fc_1") {
		t.Fatalf("expected Grant(fc_1) true")
	}
	if !gs.Consume("fc_1") {
		t.Fatalf("expected first Consume(fc_1) true")
	}
	if gs.Consume("fc_1") {
		t.Fatalf("expected second Consume(fc_1) false (single-use)")
	}
	if !gs.Grant("fc_2") {
		t.Fatalf("expected Grant(fc_2) true")
	}
	gs.Revoke("fc_2")
	if gs.Consume("fc_2") {
		t.Fatalf("expected revoked grant rejected")
	}
}

func TestShellExecAllowNetworkRequiresGrant(t *testing.T) {
	type runnableTool interface {
		Run(ctx agent.Context, args any) (map[string]any, error)
	}
	findShell := func(list []tool.Tool) runnableTool {
		for _, tl := range list {
			if tl.Name() == "shell_exec" {
				return tl.(runnableTool)
			}
		}
		t.Fatalf("shell_exec not found")
		return nil
	}

	ws := t.TempDir()

	// No NetworkGrantStore configured -> fail closed before Sandbox.Exec.
	sbNoStore := &captureSandbox{}
	packNoStore, err := tools.BuildWorkspaceTools(tools.PackOptions{
		WorkspaceRoot: ws,
		Sandbox:       sbNoStore,
	})
	if err != nil {
		t.Fatalf("BuildWorkspaceTools: %v", err)
	}
	if _, err := findShell(packNoStore).Run(callIDToolCtx{callID: "fc_net_1"}, map[string]any{
		"command":       "curl example.com",
		"allow_network": true,
	}); err == nil {
		t.Fatalf("expected shell_exec(allow_network=true) rejected without NetworkGrantStore")
	}
	if sbNoStore.called != 0 {
		t.Fatalf("sandbox must not be called without grant, called=%d", sbNoStore.called)
	}

	// With NetworkGrantStore: ungranted fails, granted succeeds once, replay fails.
	sb := &captureSandbox{}
	gs := tools.NewNetworkGrantStore()
	pack, err := tools.BuildWorkspaceTools(tools.PackOptions{
		WorkspaceRoot: ws,
		Sandbox:       sb,
		NetworkGrants: gs,
	})
	if err != nil {
		t.Fatalf("BuildWorkspaceTools with store: %v", err)
	}
	sh := findShell(pack)

	if _, err := sh.Run(callIDToolCtx{callID: "fc_net_2"}, map[string]any{
		"command":       "curl example.com",
		"allow_network": true,
	}); err == nil {
		t.Fatalf("expected ungranted shell_exec(allow_network=true) rejected")
	}
	if sb.called != 0 {
		t.Fatalf("sandbox must not be called on ungranted call, called=%d", sb.called)
	}

	// Default allow_network=false works without network grant.
	if _, err := sh.Run(callIDToolCtx{callID: "fc_nonet"}, map[string]any{
		"command": "echo hi",
	}); err != nil {
		t.Fatalf("shell_exec default nonet: %v", err)
	}
	if sb.called != 1 || sb.last.AllowNetwork {
		t.Fatalf("expected nonet call passed AllowNetwork=false, got called=%d allowNet=%v", sb.called, sb.last.AllowNetwork)
	}

	if !gs.Grant("fc_net_2") {
		t.Fatalf("Grant failed")
	}
	if _, err := sh.Run(callIDToolCtx{callID: "fc_net_2"}, map[string]any{
		"command":       "curl example.com",
		"allow_network": true,
	}); err != nil {
		t.Fatalf("expected granted shell_exec(allow_network=true) to succeed: %v", err)
	}
	if sb.called != 2 || !sb.last.AllowNetwork {
		t.Fatalf("expected AllowNetwork=true passed to sandbox, got called=%d allowNet=%v", sb.called, sb.last.AllowNetwork)
	}
	if _, err := sh.Run(callIDToolCtx{callID: "fc_net_2"}, map[string]any{
		"command":       "curl example.com",
		"allow_network": true,
	}); err == nil {
		t.Fatalf("expected replay of consumed network grant rejected")
	}
	if sb.called != 2 {
		t.Fatalf("sandbox must not be called on replayed grant, called=%d", sb.called)
	}
}
