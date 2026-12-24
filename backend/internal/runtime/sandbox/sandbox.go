package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"syscall"
	"time"
)

const DefaultMaxOutputBytes = 64 * 1024

type Mount struct {
	Path     string
	ReadOnly bool
}

type ExecRequest struct {
	WorkspaceRoot  string
	ExtraMounts    []Mount
	Command        string
	Timeout        time.Duration
	MaxOutputBytes int
	AllowNetwork   bool
}

type ExecResult struct {
	Stdout    string
	Stderr    string
	ExitCode  int
	Truncated bool
	Duration  time.Duration
}

type Driver interface {
	Name() string
	Profile() string
	Exec(ctx context.Context, req ExecRequest) (ExecResult, error)
}

type BwrapDriver struct {
	BwrapPath    string
	Strict       bool
	AllowNetwork bool
}

func NewBwrapDriver(bwrapPath string, strict, allowNetwork bool) (*BwrapDriver, error) {
	if bwrapPath == "" {
		bwrapPath = "/usr/bin/bwrap"
	}
	if strict {
		info, err := os.Stat(bwrapPath)
		if err != nil || info.IsDir() || info.Mode()&0o111 == 0 {
			return nil, fmt.Errorf("sandbox strict mode requires executable bwrap at %s (fail closed)", bwrapPath)
		}
	}
	return &BwrapDriver{
		BwrapPath:    bwrapPath,
		Strict:       strict,
		AllowNetwork: allowNetwork,
	}, nil
}

func (d *BwrapDriver) Name() string { return "bwrap" }

func (d *BwrapDriver) Profile() string {
	net := "no-net"
	if d.AllowNetwork {
		net = "net"
	}
	mode := "lenient"
	if d.Strict {
		mode = "strict"
	}
	return fmt.Sprintf("bwrap:%s:%s", mode, net)
}

// BuildArgs returns the exact argv passed to bwrap for deterministic testing.
func (d *BwrapDriver) BuildArgs(req ExecRequest) ([]string, error) {
	if req.WorkspaceRoot == "" {
		return nil, fmt.Errorf("workspace root must be an absolute path, got %q", req.WorkspaceRoot)
	}
	ws := filepath.Clean(req.WorkspaceRoot)
	if !filepath.IsAbs(ws) {
		return nil, fmt.Errorf("workspace root must be an absolute path, got %q", req.WorkspaceRoot)
	}
	if ws == string(filepath.Separator) {
		return nil, errors.New("filesystem root '/' is not allowed as sandbox workspace root")
	}

	extraByPath := make(map[string]Mount, len(req.ExtraMounts))
	for _, m := range req.ExtraMounts {
		if m.Path == "" {
			return nil, errors.New("extra mount path cannot be empty")
		}
		p := filepath.Clean(m.Path)
		if !filepath.IsAbs(p) {
			return nil, fmt.Errorf("extra mount path must be absolute, got %q", m.Path)
		}
		if p == string(filepath.Separator) {
			return nil, errors.New("filesystem root '/' is not allowed as sandbox extra mount")
		}
		if p == ws {
			continue
		}
		extraByPath[p] = Mount{Path: p, ReadOnly: m.ReadOnly}
	}

	mounts := make([]Mount, 0, 1+len(extraByPath))
	mounts = append(mounts, Mount{Path: ws, ReadOnly: false})
	for _, m := range extraByPath {
		mounts = append(mounts, m)
	}
	sort.Slice(mounts, func(i, j int) bool {
		if len(mounts[i].Path) != len(mounts[j].Path) {
			return len(mounts[i].Path) < len(mounts[j].Path)
		}
		return mounts[i].Path < mounts[j].Path
	})

	args := []string{
		"--ro-bind", "/", "/",
		"--tmpfs", "/tmp",
	}
	for _, m := range mounts {
		if m.ReadOnly {
			args = append(args, "--ro-bind", m.Path, m.Path)
		} else {
			args = append(args, "--bind", m.Path, m.Path)
		}
	}
	args = append(args,
		"--proc", "/proc",
		"--dev", "/dev",
		"--unshare-pid",
		"--unshare-ipc",
		"--unshare-uts",
	)
	if !d.AllowNetwork && !req.AllowNetwork {
		args = append(args, "--unshare-net")
	}
	args = append(args,
		"--die-with-parent",
		"--new-session",
		"--clearenv",
		"--setenv", "PATH", "/usr/local/bin:/usr/bin:/bin",
		"--setenv", "HOME", "/tmp",
		"--setenv", "TERM", "dumb",
		"--chdir", ws,
		"--", "/usr/bin/sh", "-lc", req.Command,
	)
	return args, nil
}

func validateAndCanonicalizeMountDir(raw string) (string, error) {
	if raw == "" {
		return "", errors.New("mount directory path cannot be empty")
	}
	clean := filepath.Clean(raw)
	if !filepath.IsAbs(clean) {
		return "", fmt.Errorf("mount directory must be absolute, got %q", raw)
	}
	info, err := os.Stat(clean)
	if err != nil {
		return "", fmt.Errorf("mount directory %q unavailable (fail closed): %w", raw, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("mount path %q is not a directory (fail closed)", raw)
	}
	if resolved, err := filepath.EvalSymlinks(clean); err == nil {
		clean = resolved
	}
	if clean == string(filepath.Separator) {
		return "", errors.New("filesystem root '/' is not allowed as sandbox mount directory")
	}
	return clean, nil
}

func (d *BwrapDriver) Exec(ctx context.Context, req ExecRequest) (ExecResult, error) {
	if d.Strict {
		info, err := os.Stat(d.BwrapPath)
		if err != nil || info.IsDir() || info.Mode()&0o111 == 0 {
			return ExecResult{}, fmt.Errorf("bwrap missing at %s (fail closed)", d.BwrapPath)
		}
	}
	ws, err := validateAndCanonicalizeMountDir(req.WorkspaceRoot)
	if err != nil {
		return ExecResult{}, err
	}
	canonMounts := make([]Mount, 0, len(req.ExtraMounts))
	for _, m := range req.ExtraMounts {
		p, merr := validateAndCanonicalizeMountDir(m.Path)
		if merr != nil {
			return ExecResult{}, merr
		}
		canonMounts = append(canonMounts, Mount{Path: p, ReadOnly: m.ReadOnly})
	}
	req.WorkspaceRoot = ws
	req.ExtraMounts = canonMounts
	args, err := d.BuildArgs(req)
	if err != nil {
		return ExecResult{}, err
	}
	return runWithLimits(ctx, d.BwrapPath, args, req.WorkspaceRoot, req.Timeout, req.MaxOutputBytes, nil)
}

// PolicyOnlyDriver executes commands directly without OS namespace isolation.
// It is explicitly forbidden when sandbox.mode == "strict".
type PolicyOnlyDriver struct{}

func NewPolicyOnlyDriver(strictMode bool) (*PolicyOnlyDriver, error) {
	if strictMode {
		return nil, errors.New("policy-only sandbox driver is forbidden when sandbox.mode=strict (fail closed)")
	}
	return &PolicyOnlyDriver{}, nil
}

func (d *PolicyOnlyDriver) Name() string    { return "policy-only" }
func (d *PolicyOnlyDriver) Profile() string { return "policy-only:no-ns" }

func (d *PolicyOnlyDriver) Exec(ctx context.Context, req ExecRequest) (ExecResult, error) {
	env := []string{
		"PATH=/usr/local/bin:/usr/bin:/bin",
		"HOME=/tmp",
		"TERM=dumb",
	}
	return runWithLimits(ctx, "/usr/bin/sh", []string{"-lc", req.Command}, req.WorkspaceRoot, req.Timeout, req.MaxOutputBytes, env)
}

type limitedBuffer struct {
	max       int
	buf       bytes.Buffer
	truncated bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.buf.Len() >= b.max {
		b.truncated = true
		return len(p), nil
	}
	rem := b.max - b.buf.Len()
	if len(p) > rem {
		b.buf.Write(p[:rem])
		b.truncated = true
		return len(p), nil
	}
	return b.buf.Write(p)
}

func runWithLimits(ctx context.Context, bin string, args []string, cwd string, timeout time.Duration, maxBytes int, env []string) (ExecResult, error) {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	if maxBytes <= 0 {
		maxBytes = DefaultMaxOutputBytes
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, bin, args...)
	cmd.Dir = cwd
	if env != nil {
		cmd.Env = env
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		return nil
	}

	stdout := &limitedBuffer{max: maxBytes}
	stderr := &limitedBuffer{max: maxBytes}
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	started := time.Now()
	err := cmd.Run()
	dur := time.Since(started)

	res := ExecResult{
		Stdout:    stdout.buf.String(),
		Stderr:    stderr.buf.String(),
		Truncated: stdout.truncated || stderr.truncated,
		Duration:  dur,
	}
	if err != nil {
		if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			res.ExitCode = -1
			return res, fmt.Errorf("command timed out after %s", timeout)
		}
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			res.ExitCode = exitErr.ExitCode()
			return res, nil
		}
		return res, err
	}
	return res, nil
}
