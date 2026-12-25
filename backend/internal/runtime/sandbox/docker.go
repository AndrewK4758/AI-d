package sandbox

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
)

const (
	defaultDockerPath   = "/usr/bin/docker"
	defaultDockerImage  = "alpine:3.21"
	defaultDockerMemory = "512m"
	defaultDockerCPU    = "1.0"
	defaultDockerPids   = 128
	dockerProbeTimeout  = 3 * time.Second
	dockerCleanupTime   = 5 * time.Second
)

var (
	memoryLimitRe   = regexp.MustCompile(`^[0-9]+[bkmgBKMG]?$`)
	cpuLimitRe      = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?$`)
	userSpecRe      = regexp.MustCompile(`^[0-9]+(:[0-9]+)?$`)
	containerNameRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)
)

// CommandRunner executes a command binary and returns captured output/exit code.
type CommandRunner func(ctx context.Context, bin string, args []string, cwd string, timeout time.Duration, maxBytes int, env []string) (ExecResult, error)

// DockerOptions configures the hardened Docker sandbox driver.
type DockerOptions struct {
	DockerPath   string
	Image        string
	Strict       bool
	AllowNetwork bool
	MemoryLimit  string
	CPULimit     string
	PidsLimit    int
	User         string
	Runner       CommandRunner
	Probe        func(ctx context.Context, dockerPath string) error
}

// DockerDriver runs workspace shell commands inside hardened, ephemeral Docker containers.
type DockerDriver struct {
	DockerPath   string
	Image        string
	Strict       bool
	AllowNetwork bool
	MemoryLimit  string
	CPULimit     string
	PidsLimit    int
	User         string
	runner       CommandRunner
	probe        func(ctx context.Context, dockerPath string) error
}

func validateDockerImage(image string) error {
	if image == "" {
		return errors.New("docker image cannot be empty (fail closed)")
	}
	if strings.HasPrefix(image, "-") {
		return fmt.Errorf("docker image %q cannot start with '-' (fail closed)", image)
	}
	if strings.IndexFunc(image, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		return fmt.Errorf("docker image %q contains whitespace or control characters (fail closed)", image)
	}
	return nil
}

func validateMemoryLimit(mem string) error {
	if !memoryLimitRe.MatchString(mem) {
		return fmt.Errorf("invalid docker memory limit %q (fail closed)", mem)
	}
	digits := strings.TrimRight(mem, "bkmgBKMG")
	v, err := strconv.ParseInt(digits, 10, 64)
	if err != nil || v <= 0 {
		return fmt.Errorf("docker memory limit %q must be positive (fail closed)", mem)
	}
	return nil
}

func validateCPULimit(cpu string) error {
	if !cpuLimitRe.MatchString(cpu) {
		return fmt.Errorf("invalid docker cpu limit %q (fail closed)", cpu)
	}
	v, err := strconv.ParseFloat(cpu, 64)
	if err != nil || v <= 0 {
		return fmt.Errorf("docker cpu limit %q must be positive (fail closed)", cpu)
	}
	return nil
}

func validateUserSpec(user string) error {
	if !userSpecRe.MatchString(user) {
		return fmt.Errorf("invalid docker user %q (expected numeric uid[:gid], fail closed)", user)
	}
	return nil
}

func validateDockerMountPath(raw string) (string, error) {
	if raw == "" {
		return "", errors.New("mount path cannot be empty (fail closed)")
	}
	if strings.ContainsAny(raw, ",\"\n\r\x00") {
		return "", fmt.Errorf("mount path %q contains forbidden characters (fail closed)", raw)
	}
	clean := filepath.Clean(raw)
	if !filepath.IsAbs(clean) {
		return "", fmt.Errorf("mount path must be absolute, got %q (fail closed)", raw)
	}
	if clean == string(filepath.Separator) {
		return "", errors.New("filesystem root '/' is not allowed as sandbox mount path (fail closed)")
	}
	return clean, nil
}

func validateAndCanonicalizeStrictMountDir(raw string) (string, error) {
	clean, err := validateDockerMountPath(raw)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(clean)
	if err != nil {
		return "", fmt.Errorf("mount directory %q unavailable (fail closed): %w", raw, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("mount path %q is not a directory (fail closed)", raw)
	}
	resolved, err := filepath.EvalSymlinks(clean)
	if err != nil {
		return "", fmt.Errorf("resolve symlinks for mount directory %q (fail closed): %w", raw, err)
	}
	return validateDockerMountPath(resolved)
}

func defaultDockerProbe(runner CommandRunner) func(ctx context.Context, dockerPath string) error {
	return func(ctx context.Context, dockerPath string) error {
		info, err := os.Stat(dockerPath)
		if err != nil || info.IsDir() || info.Mode()&0o111 == 0 {
			return fmt.Errorf("sandbox strict mode requires executable docker at %s (fail closed)", dockerPath)
		}
		res, err := runner(ctx, dockerPath, []string{"info", "--format", "{{.ServerVersion}}"}, "", dockerProbeTimeout, 4096, filteredDockerEnv())
		if err != nil {
			return fmt.Errorf("docker daemon unavailable at %s (fail closed): %w", dockerPath, err)
		}
		if res.ExitCode != 0 {
			return fmt.Errorf("docker info failed (exit %d): %s", res.ExitCode, strings.TrimSpace(res.Stderr))
		}
		return nil
	}
}

func filteredDockerEnv() []string {
	allow := []string{"PATH", "HOME", "DOCKER_HOST", "XDG_RUNTIME_DIR"}
	out := make([]string, 0, len(allow))
	for _, k := range allow {
		if v, ok := os.LookupEnv(k); ok {
			out = append(out, k+"="+v)
		}
	}
	return out
}

func newDockerContainerName() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate container name: %w", err)
	}
	return "aid-sbx-" + hex.EncodeToString(b[:]), nil
}

// NewDockerDriver validates options, applies hardened defaults, and probes Docker in strict mode.
func NewDockerDriver(opts DockerOptions) (*DockerDriver, error) {
	dockerPath := opts.DockerPath
	if dockerPath == "" {
		dockerPath = defaultDockerPath
	}
	image := opts.Image
	if image == "" {
		image = defaultDockerImage
	}
	mem := opts.MemoryLimit
	if mem == "" {
		mem = defaultDockerMemory
	}
	cpu := opts.CPULimit
	if cpu == "" {
		cpu = defaultDockerCPU
	}
	pids := opts.PidsLimit
	if pids == 0 {
		pids = defaultDockerPids
	}
	user := opts.User
	if user == "" {
		user = fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid())
	}
	runner := opts.Runner
	if runner == nil {
		runner = runWithLimits
	}

	if err := validateDockerImage(image); err != nil {
		return nil, err
	}
	if err := validateMemoryLimit(mem); err != nil {
		return nil, err
	}
	if err := validateCPULimit(cpu); err != nil {
		return nil, err
	}
	if pids < 0 {
		return nil, fmt.Errorf("docker pids limit %d must be positive (fail closed)", pids)
	}
	if err := validateUserSpec(user); err != nil {
		return nil, err
	}

	probe := opts.Probe
	if probe == nil {
		probe = defaultDockerProbe(runner)
	}
	if opts.Strict {
		pctx, cancel := context.WithTimeout(context.Background(), dockerProbeTimeout)
		err := probe(pctx, dockerPath)
		cancel()
		if err != nil {
			return nil, fmt.Errorf("docker sandbox probe failed: %w", err)
		}
	}

	return &DockerDriver{
		DockerPath:   dockerPath,
		Image:        image,
		Strict:       opts.Strict,
		AllowNetwork: opts.AllowNetwork,
		MemoryLimit:  mem,
		CPULimit:     cpu,
		PidsLimit:    pids,
		User:         user,
		runner:       runner,
		probe:        probe,
	}, nil
}

func (d *DockerDriver) Name() string { return "docker" }

func (d *DockerDriver) Profile() string {
	net := "no-net"
	if d.AllowNetwork {
		net = "net"
	}
	mode := "lenient"
	if d.Strict {
		mode = "strict"
	}
	return fmt.Sprintf("docker:%s:%s", mode, net)
}

// WithAllowNetwork returns a shallow copy whose AllowNetwork is clamped monotonically
// to d.AllowNetwork && allow.
func (d *DockerDriver) WithAllowNetwork(allow bool) *DockerDriver {
	cp := *d
	cp.AllowNetwork = d.AllowNetwork && allow
	return &cp
}

// BuildArgs constructs hardened docker run arguments with a fresh crypto-random container name.
func (d *DockerDriver) BuildArgs(req ExecRequest) ([]string, error) {
	name, err := newDockerContainerName()
	if err != nil {
		return nil, err
	}
	return d.BuildArgsWithName(req, name)
}

// BuildArgsWithName constructs hardened docker run arguments using an explicit container name
// for deterministic testing.
func (d *DockerDriver) BuildArgsWithName(req ExecRequest, containerName string) ([]string, error) {
	if !containerNameRe.MatchString(containerName) {
		return nil, fmt.Errorf("invalid docker container name %q (fail closed)", containerName)
	}
	if err := validateDockerImage(d.Image); err != nil {
		return nil, err
	}
	if err := validateMemoryLimit(d.MemoryLimit); err != nil {
		return nil, err
	}
	if err := validateCPULimit(d.CPULimit); err != nil {
		return nil, err
	}
	if d.PidsLimit <= 0 {
		return nil, fmt.Errorf("docker pids limit %d must be positive (fail closed)", d.PidsLimit)
	}
	if err := validateUserSpec(d.User); err != nil {
		return nil, err
	}

	ws, err := validateDockerMountPath(req.WorkspaceRoot)
	if err != nil {
		return nil, err
	}

	extraByPath := make(map[string]Mount, len(req.ExtraMounts))
	for _, m := range req.ExtraMounts {
		p, merr := validateDockerMountPath(m.Path)
		if merr != nil {
			return nil, merr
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
		"run",
		"--rm",
		"--init",
		"--name", containerName,
		"--read-only",
		"--cap-drop=ALL",
		"--security-opt=no-new-privileges:true",
		fmt.Sprintf("--pids-limit=%d", d.PidsLimit),
		"--memory=" + d.MemoryLimit,
		"--cpus=" + d.CPULimit,
		"--tmpfs=/tmp:rw,noexec,nosuid,size=64m",
		"--user=" + d.User,
	}
	if !d.AllowNetwork && !req.AllowNetwork {
		args = append(args, "--network=none")
	}
	for _, m := range mounts {
		spec := fmt.Sprintf("type=bind,src=%s,dst=%s", m.Path, m.Path)
		if m.ReadOnly {
			spec += ",readonly"
		}
		args = append(args, "--mount", spec)
	}
	args = append(args,
		"--workdir="+ws,
		"-e", "PATH=/usr/local/bin:/usr/bin:/bin",
		"-e", "HOME=/tmp",
		"-e", "TERM=dumb",
		d.Image,
		"/bin/sh", "-lc", req.Command,
	)
	return args, nil
}

// Exec runs req.Command inside a hardened ephemeral Docker container and forces
// container cleanup (`docker rm -f`) if execution times out or is cancelled.
func (d *DockerDriver) Exec(ctx context.Context, req ExecRequest) (ExecResult, error) {
	ws, err := validateAndCanonicalizeStrictMountDir(req.WorkspaceRoot)
	if err != nil {
		return ExecResult{}, err
	}
	canonMounts := make([]Mount, 0, len(req.ExtraMounts))
	for _, m := range req.ExtraMounts {
		p, merr := validateAndCanonicalizeStrictMountDir(m.Path)
		if merr != nil {
			return ExecResult{}, merr
		}
		canonMounts = append(canonMounts, Mount{Path: p, ReadOnly: m.ReadOnly})
	}
	req.WorkspaceRoot = ws
	req.ExtraMounts = canonMounts

	name, err := newDockerContainerName()
	if err != nil {
		return ExecResult{}, err
	}
	args, err := d.BuildArgsWithName(req, name)
	if err != nil {
		return ExecResult{}, err
	}

	runner := d.runner
	if runner == nil {
		runner = runWithLimits
	}
	env := filteredDockerEnv()
	res, err := runner(ctx, d.DockerPath, args, ws, req.Timeout, req.MaxOutputBytes, env)
	if err != nil && (ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || strings.Contains(err.Error(), "timed out")) {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), dockerCleanupTime)
		_, _ = runner(cleanupCtx, d.DockerPath, []string{"rm", "-f", name}, "", dockerCleanupTime, 4096, env)
		cancel()
	}
	return res, err
}
