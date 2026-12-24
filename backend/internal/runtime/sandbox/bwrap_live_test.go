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

func TestBwrapLiveExtraMounts(t *testing.T) {
	parent := t.TempDir()
	ws := filepath.Join(parent, "ws")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatalf("MkdirAll ws: %v", err)
	}
	extraRW := t.TempDir()
	extraRO := t.TempDir()
	unmounted := t.TempDir()

	if err := os.WriteFile(filepath.Join(extraRO, "readme.txt"), []byte("ro-data"), 0o644); err != nil {
		t.Fatalf("write readme.txt: %v", err)
	}
	if err := os.WriteFile(filepath.Join(parent, "parent.txt"), []byte("parent-data"), 0o644); err != nil {
		t.Fatalf("write parent.txt: %v", err)
	}

	d, err := sandbox.NewBwrapDriver("/usr/bin/bwrap", true, false)
	if err != nil {
		t.Fatalf("NewBwrapDriver: %v", err)
	}

	// 1. External rw directory can be written & read.
	rwRes, err := d.Exec(context.Background(), sandbox.ExecRequest{
		WorkspaceRoot: ws,
		ExtraMounts: []sandbox.Mount{
			{Path: extraRW, ReadOnly: false},
			{Path: extraRO, ReadOnly: true},
			{Path: parent, ReadOnly: true},
		},
		Command: "echo rw-ok > " + filepath.Join(extraRW, "written.txt") + " && cat " + filepath.Join(extraRW, "written.txt"),
		Timeout: 5 * time.Second,
	})
	if err != nil || rwRes.ExitCode != 0 || strings.TrimSpace(rwRes.Stdout) != "rw-ok" {
		t.Fatalf("extra RW mount failed: err=%v res=%+v", err, rwRes)
	}
	if _, err := os.Stat(filepath.Join(extraRW, "written.txt")); err != nil {
		t.Fatalf("expected written.txt on host in extraRW: %v", err)
	}

	// 2. External ro directory can be read (even under /tmp) and rejects writes.
	roRead, err := d.Exec(context.Background(), sandbox.ExecRequest{
		WorkspaceRoot: ws,
		ExtraMounts:   []sandbox.Mount{{Path: extraRO, ReadOnly: true}},
		Command:       "cat " + filepath.Join(extraRO, "readme.txt"),
		Timeout:       5 * time.Second,
	})
	if err != nil || roRead.ExitCode != 0 || strings.TrimSpace(roRead.Stdout) != "ro-data" {
		t.Fatalf("extra RO read failed: err=%v res=%+v", err, roRead)
	}
	roWrite, err := d.Exec(context.Background(), sandbox.ExecRequest{
		WorkspaceRoot: ws,
		ExtraMounts:   []sandbox.Mount{{Path: extraRO, ReadOnly: true}},
		Command:       "touch " + filepath.Join(extraRO, "nope.txt"),
		Timeout:       5 * time.Second,
	})
	if err != nil || roWrite.ExitCode == 0 {
		t.Fatalf("expected RO write blocked: err=%v res=%+v", err, roWrite)
	}

	// 3. Unmounted outside dir still blocks writes.
	unmRes, err := d.Exec(context.Background(), sandbox.ExecRequest{
		WorkspaceRoot: ws,
		ExtraMounts:   []sandbox.Mount{{Path: extraRW, ReadOnly: false}},
		Command:       "touch " + filepath.Join(unmounted, "blocked.txt"),
		Timeout:       5 * time.Second,
	})
	if err != nil || unmRes.ExitCode == 0 {
		t.Fatalf("expected unmounted dir write blocked: err=%v res=%+v", err, unmRes)
	}

	// 4. Mounting parent of ws as RO still keeps ws itself writable while parent stays RO.
	nestedRes, err := d.Exec(context.Background(), sandbox.ExecRequest{
		WorkspaceRoot: ws,
		ExtraMounts:   []sandbox.Mount{{Path: parent, ReadOnly: true}},
		Command:       "cat " + filepath.Join(parent, "parent.txt") + " && echo ws-ok > ok.txt && ! touch " + filepath.Join(parent, "nope-parent.txt"),
		Timeout:       5 * time.Second,
	})
	if err != nil || nestedRes.ExitCode != 0 || strings.TrimSpace(nestedRes.Stdout) != "parent-data" {
		t.Fatalf("nested RO parent + RW ws failed: err=%v res=%+v", err, nestedRes)
	}
	if _, err := os.Stat(filepath.Join(ws, "ok.txt")); err != nil {
		t.Fatalf("expected ws/ok.txt on host: %v", err)
	}
}
