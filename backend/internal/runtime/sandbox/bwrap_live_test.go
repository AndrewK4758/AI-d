package sandbox_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ak/aid/backend/internal/runtime/sandbox"
)

func TestBwrapLiveIsolation(t *testing.T) {
	ws := t.TempDir()
	outside := filepath.Join(t.TempDir(), "should-fail.txt")
	t.Setenv("AID_TEST_SECRET", "SUPER_SECRET_DO_NOT_LEAK")

	d, err := sandbox.NewBwrapDriver("/usr/bin/bwrap", true, false)
	if err != nil {
		t.Fatalf("NewBwrapDriver: %v", err)
	}

	// 1. Read-only / blocks writes outside workspace.
	res, err := d.Exec(context.Background(), sandbox.ExecRequest{
		WorkspaceRoot: ws,
		Command:       "touch " + outside,
		Timeout:       5 * time.Second,
	})
	if err != nil {
		t.Fatalf("bwrap Exec(outside): %v", err)
	}
	if res.ExitCode == 0 {
		t.Fatalf("expected non-zero exit writing outside workspace, stdout=%q stderr=%q", res.Stdout, res.Stderr)
	}

	// 2. Write inside workspace succeeds.
	okRes, err := d.Exec(context.Background(), sandbox.ExecRequest{
		WorkspaceRoot: ws,
		Command:       "echo hello > ok.txt && cat ok.txt",
		Timeout:       5 * time.Second,
	})
	if err != nil || okRes.ExitCode != 0 || strings.TrimSpace(okRes.Stdout) != "hello" {
		t.Fatalf("workspace write failed: err=%v res=%+v", err, okRes)
	}
	if _, err := os.Stat(filepath.Join(ws, "ok.txt")); err != nil {
		t.Fatalf("expected ok.txt inside workspace: %v", err)
	}

	// 3. --clearenv hides host secret env vars.
	envRes, err := d.Exec(context.Background(), sandbox.ExecRequest{
		WorkspaceRoot: ws,
		Command:       "printenv",
		Timeout:       5 * time.Second,
	})
	if err != nil {
		t.Fatalf("env exec: %v", err)
	}
	if strings.Contains(envRes.Stdout, "SUPER_SECRET_DO_NOT_LEAK") {
		t.Fatalf("host secret leaked into bwrap env: %s", envRes.Stdout)
	}

	// 4. --unshare-net isolates network namespace (no external route/interfaces besides loopback).
	netRes, err := d.Exec(context.Background(), sandbox.ExecRequest{
		WorkspaceRoot: ws,
		Command:       "cat /proc/net/route",
		Timeout:       5 * time.Second,
	})
	if err != nil {
		t.Fatalf("net exec: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(netRes.Stdout), "\n")
	if len(lines) > 1 {
		t.Fatalf("expected isolated empty routing table under --unshare-net, got:\n%s", netRes.Stdout)
	}
}
