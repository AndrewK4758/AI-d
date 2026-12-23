package sandbox_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ak/aid/backend/internal/runtime/sandbox"
)

func TestBwrapBuildArgsAndFailClosed(t *testing.T) {
	if _, err := sandbox.NewBwrapDriver("/nonexistent/bwrap", true, false); err == nil {
		t.Fatalf("expected fail-closed error when bwrap missing in strict mode")
	}
	if _, err := sandbox.NewPolicyOnlyDriver(true); err == nil {
		t.Fatalf("expected PolicyOnlyDriver forbidden in strict mode")
	}

	d := &sandbox.BwrapDriver{BwrapPath: "/usr/bin/bwrap", Strict: true, AllowNetwork: false}
	args, err := d.BuildArgs(sandbox.ExecRequest{WorkspaceRoot: "/tmp/ws", Command: "ls"})
	if err != nil {
		t.Fatalf("BuildArgs: %v", err)
	}
	for _, flag := range []string{"--ro-bind", "--bind", "--tmpfs", "--unshare-pid", "--unshare-ipc", "--unshare-uts", "--unshare-net", "--die-with-parent", "--clearenv"} {
		if !slices.Contains(args, flag) {
			t.Fatalf("missing bwrap flag %q in %v", flag, args)
		}
	}
	if d.Profile() != "bwrap:strict:no-net" {
		t.Fatalf("unexpected profile %q", d.Profile())
	}

	// Reject "/" and relative paths for WorkspaceRoot and ExtraMounts.
	if _, err := d.BuildArgs(sandbox.ExecRequest{WorkspaceRoot: "/", Command: "ls"}); err == nil {
		t.Fatalf("expected '/' workspace root rejected")
	}
	if _, err := d.BuildArgs(sandbox.ExecRequest{
		WorkspaceRoot: "/tmp/ws",
		ExtraMounts:   []sandbox.Mount{{Path: "/", ReadOnly: true}},
		Command:       "ls",
	}); err == nil {
		t.Fatalf("expected '/' extra mount rejected")
	}
	if _, err := d.BuildArgs(sandbox.ExecRequest{
		WorkspaceRoot: "/tmp/ws",
		ExtraMounts:   []sandbox.Mount{{Path: "relative/dir", ReadOnly: false}},
		Command:       "ls",
	}); err == nil {
		t.Fatalf("expected relative extra mount rejected")
	}

	// Verify RW/RO flags and parent-before-child ordering (RO parent before RW workspace, RW workspace before RO child).
	nestedArgs, err := d.BuildArgs(sandbox.ExecRequest{
		WorkspaceRoot: "/tmp/parent/ws",
		ExtraMounts: []sandbox.Mount{
			{Path: "/tmp/parent/ws/locked", ReadOnly: true},
			{Path: "/tmp/parent", ReadOnly: true},
			{Path: "/tmp/extra-rw", ReadOnly: false},
			{Path: "/tmp/parent/ws", ReadOnly: true}, // must not downgrade workspace root
		},
		Command: "true",
	})
	if err != nil {
		t.Fatalf("BuildArgs nested: %v", err)
	}
	joined := strings.Join(nestedArgs, " ")
	idxParent := strings.Index(joined, "--ro-bind /tmp/parent /tmp/parent")
	idxExtra := strings.Index(joined, "--bind /tmp/extra-rw /tmp/extra-rw")
	idxWS := strings.Index(joined, "--bind /tmp/parent/ws /tmp/parent/ws")
	idxLocked := strings.Index(joined, "--ro-bind /tmp/parent/ws/locked /tmp/parent/ws/locked")
	if idxParent < 0 || idxExtra < 0 || idxWS < 0 || idxLocked < 0 {
		t.Fatalf("missing expected mounts in %q", joined)
	}
	if !(idxParent < idxWS && idxWS < idxLocked) {
		t.Fatalf("expected parent < ws < locked mount order, got %d, %d, %d in %q", idxParent, idxWS, idxLocked, joined)
	}
}

func TestPolicyOnlyDriverLimits(t *testing.T) {
	d, err := sandbox.NewPolicyOnlyDriver(false)
	if err != nil {
		t.Fatalf("NewPolicyOnlyDriver: %v", err)
	}
	res, err := d.Exec(context.Background(), sandbox.ExecRequest{
		WorkspaceRoot:  t.TempDir(),
		Command:        "printf '0123456789abcdef0123456789abcdef'",
		MaxOutputBytes: 10,
		Timeout:        3 * time.Second,
	})
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if !res.Truncated || len(res.Stdout) != 10 {
		t.Fatalf("expected truncated 10B stdout, got truncated=%v len=%d %q", res.Truncated, len(res.Stdout), res.Stdout)
	}
	if _, err := d.Exec(context.Background(), sandbox.ExecRequest{
		WorkspaceRoot: t.TempDir(),
		Command:       "sleep 2",
		Timeout:       100 * time.Millisecond,
	}); err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("expected timeout error, got %v", err)
	}
}
