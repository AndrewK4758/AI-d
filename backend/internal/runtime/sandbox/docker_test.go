package sandbox_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ak/aid/backend/internal/runtime/sandbox"
)

func TestDockerBuildArgsHardenedFlagsAndOrdering(t *testing.T) {
	d, err := sandbox.NewDockerDriver(sandbox.DockerOptions{
		DockerPath: "/usr/bin/docker",
		Image:      "alpine:3.21",
		Strict:     true,
		Probe:      func(context.Context, string) error { return nil },
	})
	if err != nil {
		t.Fatalf("NewDockerDriver: %v", err)
	}
	if d.Name() != "docker" {
		t.Fatalf("Name() = %q, want docker", d.Name())
	}
	if d.Profile() != "docker:strict:no-net" {
		t.Fatalf("Profile() = %q, want docker:strict:no-net", d.Profile())
	}

	args, err := d.BuildArgsWithName(sandbox.ExecRequest{
		WorkspaceRoot: "/tmp/parent/ws",
		ExtraMounts: []sandbox.Mount{
			{Path: "/tmp/parent/ws/locked", ReadOnly: true},
			{Path: "/tmp/parent", ReadOnly: true},
			{Path: "/tmp/extra-rw", ReadOnly: false},
			{Path: "/tmp/parent/ws", ReadOnly: true}, // must not downgrade workspace root
		},
		Command: "echo ok",
	}, "aid-sbx-test01")
	if err != nil {
		t.Fatalf("BuildArgsWithName: %v", err)
	}

	required := []string{
		"run", "--rm", "--init", "--name", "aid-sbx-test01",
		"--read-only", "--cap-drop=ALL", "--security-opt=no-new-privileges:true",
		"--pids-limit=128", "--memory=512m", "--cpus=1.0",
		"--tmpfs=/tmp:rw,noexec,nosuid,size=64m",
		"--network=none",
		"--workdir=/tmp/parent/ws",
		"PATH=/usr/local/bin:/usr/bin:/bin",
		"HOME=/tmp",
		"TERM=dumb",
		"alpine:3.21", "/bin/sh", "-lc", "echo ok",
	}
	for _, flag := range required {
		if !slices.Contains(args, flag) {
			t.Fatalf("missing required docker flag %q in %v", flag, args)
		}
	}
	if !slices.ContainsFunc(args, func(a string) bool { return strings.HasPrefix(a, "--user=") }) {
		t.Fatalf("missing --user=<uid:gid> in %v", args)
	}

	joined := strings.Join(args, " ")
	idxTmpfs := strings.Index(joined, "--tmpfs=/tmp:rw,noexec,nosuid,size=64m")
	idxParent := strings.Index(joined, "--mount type=bind,src=/tmp/parent,dst=/tmp/parent,readonly")
	idxExtra := strings.Index(joined, "--mount type=bind,src=/tmp/extra-rw,dst=/tmp/extra-rw")
	idxWS := strings.Index(joined, "--mount type=bind,src=/tmp/parent/ws,dst=/tmp/parent/ws")
	idxLocked := strings.Index(joined, "--mount type=bind,src=/tmp/parent/ws/locked,dst=/tmp/parent/ws/locked,readonly")
	if idxTmpfs < 0 || idxParent < 0 || idxExtra < 0 || idxWS < 0 || idxLocked < 0 {
		t.Fatalf("missing expected tmpfs or mount flags in %q", joined)
	}
	if !(idxTmpfs < idxParent && idxParent < idxWS && idxWS < idxLocked) {
		t.Fatalf("expected tmpfs < parent < ws < locked order, got tmpfs=%d parent=%d ws=%d locked=%d in %q", idxTmpfs, idxParent, idxWS, idxLocked, joined)
	}
	if strings.Contains(joined, "--mount type=bind,src=/tmp/parent/ws,dst=/tmp/parent/ws,readonly") {
		t.Fatalf("workspace root must not be downgraded to readonly in %q", joined)
	}
}

func TestDockerNetworkFlagBehavior(t *testing.T) {
	d, err := sandbox.NewDockerDriver(sandbox.DockerOptions{
		Image:  "alpine:3.21",
		Strict: false,
	})
	if err != nil {
		t.Fatalf("NewDockerDriver: %v", err)
	}
	argsNet, err := d.BuildArgsWithName(sandbox.ExecRequest{
		WorkspaceRoot: "/tmp/ws",
		Command:       "wget example.com",
		AllowNetwork:  true,
	}, "aid-sbx-net")
	if err != nil {
		t.Fatalf("BuildArgsWithName net: %v", err)
	}
	if slices.Contains(argsNet, "--network=none") {
		t.Fatalf("expected --network=none omitted when req.AllowNetwork=true, got %v", argsNet)
	}
	if slices.ContainsFunc(argsNet, func(a string) bool { return strings.Contains(a, "host") && strings.Contains(a, "network") }) {
		t.Fatalf("must never emit --network=host, got %v", argsNet)
	}
	argsNoNet, err := d.BuildArgsWithName(sandbox.ExecRequest{
		WorkspaceRoot: "/tmp/ws",
		Command:       "true",
	}, "aid-sbx-nonet")
	if err != nil {
		t.Fatalf("BuildArgsWithName nonet: %v", err)
	}
	if !slices.Contains(argsNoNet, "--network=none") {
		t.Fatalf("expected --network=none by default, got %v", argsNoNet)
	}
}

func TestDockerStrictProbeCleanupEnvAndSymlinks(t *testing.T) {
	if _, err := sandbox.NewDockerDriver(sandbox.DockerOptions{
		DockerPath: "/nonexistent/docker",
		Image:      "alpine:3.21",
		Strict:     true,
		Probe:      func(context.Context, string) error { return errors.New("daemon unavailable") },
	}); err == nil {
		t.Fatalf("expected fail-closed error when strict probe fails")
	}

	t.Setenv("OPENAI_API_KEY", "sk-secret-must-not-leak")
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-secret-must-not-leak")

	var mu sync.Mutex
	var calls [][]string
	var envs [][]string
	callNum := 0
	runner := func(_ context.Context, _ string, args []string, _ string, _ time.Duration, _ int, env []string) (sandbox.ExecResult, error) {
		mu.Lock()
		calls = append(calls, slices.Clone(args))
		envs = append(envs, slices.Clone(env))
		callNum++
		n := callNum
		mu.Unlock()
		if n == 1 {
			return sandbox.ExecResult{ExitCode: -1}, context.DeadlineExceeded
		}
		return sandbox.ExecResult{ExitCode: 0}, nil
	}

	d, err := sandbox.NewDockerDriver(sandbox.DockerOptions{
		DockerPath: "/usr/bin/docker",
		Image:      "alpine:3.21",
		Strict:     true,
		Probe:      func(context.Context, string) error { return nil },
		Runner:     runner,
	})
	if err != nil {
		t.Fatalf("NewDockerDriver: %v", err)
	}

	ws := t.TempDir()
	if _, err := d.Exec(context.Background(), sandbox.ExecRequest{
		WorkspaceRoot: ws,
		Command:       "sleep 10",
		Timeout:       100 * time.Millisecond,
	}); err == nil {
		t.Fatalf("expected timeout error from Exec")
	}

	mu.Lock()
	gotCalls := slices.Clone(calls)
	gotEnvs := slices.Clone(envs)
	mu.Unlock()
	if len(gotCalls) != 2 {
		t.Fatalf("expected 2 runner calls (run + rm -f), got %d: %v", len(gotCalls), gotCalls)
	}
	nameIdx := slices.Index(gotCalls[0], "--name")
	if nameIdx < 0 || nameIdx+1 >= len(gotCalls[0]) {
		t.Fatalf("missing --name in run args: %v", gotCalls[0])
	}
	containerName := gotCalls[0][nameIdx+1]
	if !strings.HasPrefix(containerName, "aid-sbx-") || len(containerName) <= len("aid-sbx-") {
		t.Fatalf("unexpected container name %q", containerName)
	}
	if !slices.Equal(gotCalls[1], []string{"rm", "-f", containerName}) {
		t.Fatalf("expected cleanup [rm -f %s], got %v", containerName, gotCalls[1])
	}
	for _, kv := range gotEnvs[0] {
		if strings.Contains(kv, "API_KEY") || strings.Contains(kv, "secret-must-not-leak") {
			t.Fatalf("sensitive env leaked to docker CLI: %q", kv)
		}
	}

	// Broken symlink mount must fail closed.
	brokenLink := filepath.Join(ws, "broken")
	if err := os.Symlink(filepath.Join(ws, "does-not-exist"), brokenLink); err != nil {
		t.Fatalf("Symlink: %v", err)
	}
	if _, err := d.Exec(context.Background(), sandbox.ExecRequest{
		WorkspaceRoot: brokenLink,
		Command:       "true",
	}); err == nil {
		t.Fatalf("expected broken symlink workspace root rejected fail-closed")
	}

	// Two successful calls must get distinct container names.
	var seenNames []string
	d2, err := sandbox.NewDockerDriver(sandbox.DockerOptions{
		Image: "alpine:3.21",
		Runner: func(_ context.Context, _ string, args []string, _ string, _ time.Duration, _ int, _ []string) (sandbox.ExecResult, error) {
			idx := slices.Index(args, "--name")
			seenNames = append(seenNames, args[idx+1])
			return sandbox.ExecResult{Stdout: "ok"}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewDockerDriver d2: %v", err)
	}
	for i := 0; i < 2; i++ {
		if _, err := d2.Exec(context.Background(), sandbox.ExecRequest{WorkspaceRoot: ws, Command: "echo ok"}); err != nil {
			t.Fatalf("Exec %d: %v", i, err)
		}
	}
	if len(seenNames) != 2 || seenNames[0] == seenNames[1] {
		t.Fatalf("expected distinct random container names, got %v", seenNames)
	}
}

func TestDockerValidationRejectsInjections(t *testing.T) {
	badOpts := []sandbox.DockerOptions{
		{Image: "-v"},
		{Image: "alpine evil"},
		{Image: "alpine\n3.21"},
		{Image: "alpine:3.21", MemoryLimit: "512m --privileged"},
		{Image: "alpine:3.21", MemoryLimit: "0m"},
		{Image: "alpine:3.21", CPULimit: "0"},
		{Image: "alpine:3.21", CPULimit: "1.0 --net=host"},
		{Image: "alpine:3.21", PidsLimit: -1},
		{Image: "alpine:3.21", User: "root"},
		{Image: "alpine:3.21", User: "1000:1000 --cap-add=ALL"},
	}
	for _, opt := range badOpts {
		if _, err := sandbox.NewDockerDriver(opt); err == nil {
			t.Fatalf("expected NewDockerDriver(%+v) rejected fail-closed", opt)
		}
	}

	d, err := sandbox.NewDockerDriver(sandbox.DockerOptions{Image: "alpine:3.21"})
	if err != nil {
		t.Fatalf("NewDockerDriver valid: %v", err)
	}
	badReqs := []sandbox.ExecRequest{
		{WorkspaceRoot: "/", Command: "true"},
		{WorkspaceRoot: "relative/ws", Command: "true"},
		{WorkspaceRoot: "/tmp/ws,readonly", Command: "true"},
		{WorkspaceRoot: "/tmp/ws\"bad", Command: "true"},
		{WorkspaceRoot: "/tmp/ws\nbad", Command: "true"},
		{WorkspaceRoot: "/tmp/ws\x00bad", Command: "true"},
		{WorkspaceRoot: "/tmp/ws", ExtraMounts: []sandbox.Mount{{Path: "/tmp/a,b", ReadOnly: true}}, Command: "true"},
		{WorkspaceRoot: "/tmp/ws", ExtraMounts: []sandbox.Mount{{Path: "/", ReadOnly: true}}, Command: "true"},
	}
	for _, req := range badReqs {
		if _, err := d.BuildArgsWithName(req, "aid-sbx-val"); err == nil {
			t.Fatalf("expected BuildArgsWithName(%+v) rejected fail-closed", req)
		}
	}
}
