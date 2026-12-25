package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/ak/aid/backend/internal/config"
	"github.com/ak/aid/backend/internal/control"
	"github.com/ak/aid/backend/internal/eval"
	"github.com/ak/aid/backend/internal/gateway"
	"github.com/ak/aid/backend/internal/runtime"
	"github.com/ak/aid/backend/internal/store/sqlite"
	"github.com/ak/aid/backend/pkg/aidclient"
)

func main() {
	if len(os.Args) < 2 {
		_, _ = fmt.Fprintln(os.Stderr, "usage: aidd <serve|status|doctor|run|eval|version> [flags]")
		os.Exit(2)
	}

	sub := os.Args[1]
	args := os.Args[2:]
	var err error
	switch sub {
	case "serve":
		err = cmdServe(args)
	case "status":
		err = cmdStatus(args)
	case "doctor":
		err = cmdDoctor(args)
	case "run":
		err = cmdRun(args)
	case "eval":
		err = cmdEval(args)
	case "version":
		fmt.Printf("aidd %s\n", control.Version)
	default:
		err = fmt.Errorf("unknown subcommand %q (expected serve, status, doctor, run, eval, or version)", sub)
	}

	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "aidd %s: %v\n", sub, err)
		os.Exit(1)
	}
}

func defaultSocketPath() string {
	if v := os.Getenv("AID_SOCKET"); v != "" {
		return v
	}
	if xdg := os.Getenv("XDG_RUNTIME_DIR"); xdg != "" {
		return filepath.Join(xdg, "aid", "daemon.sock")
	}
	return filepath.Join(os.TempDir(), fmt.Sprintf("aid-%d", os.Getuid()), "daemon.sock")
}

func defaultDataDir() string {
	if xdg := os.Getenv("XDG_DATA_HOME"); xdg != "" {
		return filepath.Join(xdg, "aid")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(os.TempDir(), fmt.Sprintf("aid-%d", os.Getuid()))
	}
	return filepath.Join(home, ".local", "share", "aid")
}

func defaultDBPath() string {
	if v := os.Getenv("AID_DB"); v != "" {
		return v
	}
	return filepath.Join(defaultDataDir(), "state.db")
}

func defaultCassettesDir() string {
	if v := os.Getenv("AID_CASSETTES_DIR"); v != "" {
		return v
	}
	return filepath.Join(defaultDataDir(), "cassettes")
}

func defaultArtifactsDir() string {
	if v := os.Getenv("AID_ARTIFACTS_DIR"); v != "" {
		return v
	}
	return filepath.Join(defaultDataDir(), "artifacts")
}

func defaultSuitesDir() string {
	if v := os.Getenv("AID_SUITES_DIR"); v != "" {
		return v
	}
	return filepath.Join("evals", "suites")
}

func defaultConfigPath() string {
	if v := os.Getenv("AID_CONFIG"); v != "" {
		return v
	}
	cfgHome := os.Getenv("XDG_CONFIG_HOME")
	if cfgHome == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		cfgHome = filepath.Join(home, ".config")
	}
	cand := filepath.Join(cfgHome, "aid", "config.yaml")
	if info, err := os.Stat(cand); err == nil && !info.IsDir() {
		return cand
	}
	return ""
}

func cmdServe(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	socketPath := fs.String("socket", defaultSocketPath(), "Unix domain socket path")
	dbPath := fs.String("db", defaultDBPath(), "SQLite database path")
	configPath := fs.String("config", defaultConfigPath(), "Optional YAML config path")
	cassettesDir := fs.String("cassettes-dir", defaultCassettesDir(), "Directory for recorded JSONL cassettes")
	artifactsDir := fs.String("artifacts-dir", defaultArtifactsDir(), "Directory for ADK artifacts")
	suitesDir := fs.String("suites-dir", defaultSuitesDir(), "Directory for YAML eval suites")
	sandboxMode := fs.String("sandbox-mode", "", "Override sandbox mode (strict or policy-only)")
	proxyListen := fs.String("proxy-listen", "", "Override Plane 1 proxy listen address (empty uses config; 'none' disables)")
	controlTCP := fs.String("control-tcp", "", "Optional authenticated TCP control-plane listen address (requires bearer token)")
	controlTCPTokenEnv := fs.String("control-tcp-token-env", "", "Environment variable name holding the bearer token for --control-tcp")
	a2aListen := fs.String("a2a-listen", "", "Optional TCP listen address for ADK v2 A2A server")
	_ = fs.Bool("daemon", false, "Background spawn hint (managed by launcher)")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, err := config.Load(*configPath)
	if err != nil {
		return err
	}
	persistedServerCfg := cfg.Server
	if *sandboxMode != "" {
		cfg.Sandbox.Mode = *sandboxMode
	}
	if *proxyListen != "" {
		if *proxyListen == "none" {
			cfg.Server.ProxyListen = ""
		} else {
			cfg.Server.ProxyListen = *proxyListen
		}
	}
	if *controlTCP != "" {
		cfg.Server.ControlTCP = *controlTCP
	}
	if *controlTCPTokenEnv != "" {
		cfg.Server.ControlTCPTokenEnv = *controlTCPTokenEnv
	}
	if err := config.Validate(cfg); err != nil {
		return err
	}
	var tcpToken string
	if strings.TrimSpace(cfg.Server.ControlTCP) != "" {
		tcpToken = cfg.Server.ResolveControlTCPToken()
		if tcpToken == "" {
			return errors.New("server.control_tcp requires a bearer token")
		}
	}

	lockPath := filepath.Join(filepath.Dir(*socketPath), "daemon.lock")
	lockFile, err := control.AcquireLock(lockPath)
	if err != nil {
		return err
	}
	defer func() { _ = lockFile.Close() }()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	db, err := sqlite.Open(ctx, *dbPath)
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	defer func() { _ = db.Close() }()

	ln, err := control.ListenUnix(*socketPath)
	if err != nil {
		return err
	}
	defer func() {
		_ = ln.Close()
		_ = os.Remove(*socketPath)
	}()

	broker := control.NewEventBroker(1024)
	gw, err := gateway.New(gateway.Options{
		Config:       cfg,
		Store:        db,
		Publisher:    broker,
		CassettesDir: *cassettesDir,
	})
	if err != nil {
		return fmt.Errorf("init gateway: %w", err)
	}

	rtMgr, err := runtime.NewManager(runtime.ManagerOptions{
		Config:       cfg,
		Store:        db,
		Gateway:      gw,
		Publisher:    broker,
		ArtifactsDir: *artifactsDir,
	})
	if err != nil {
		return fmt.Errorf("init runtime: %w", err)
	}

	evalEng := eval.NewEngine(gw, db, gw.Scanner(), broker, *suitesDir, *cassettesDir)

	saveConfigPath := *configPath
	if strings.TrimSpace(saveConfigPath) == "" {
		saveConfigPath = config.DefaultConfigPath()
	}

	var a2aHandler http.Handler
	wsDir, _ := os.Getwd()
	// noinspection HttpUrlsUsage
	a2aBaseURL := "http://127.0.0.1:4001"
	if *a2aListen != "" {
		a2aBaseURL = "http://" + *a2aListen
	}
	if h, _, aErr := rtMgr.A2AHandler(a2aBaseURL, wsDir, ""); aErr == nil {
		a2aHandler = h
	}

	boundProxy := cfg.Server.ProxyListen
	var proxyLn net.Listener
	var proxyHTTPSrv *http.Server
	if cfg.Server.ProxyListen != "" {
		proxyLn, err = net.Listen("tcp", cfg.Server.ProxyListen)
		if err != nil {
			return fmt.Errorf("listen proxy %s: %w", cfg.Server.ProxyListen, err)
		}
		boundProxy = proxyLn.Addr().String()
		proxyHTTPSrv = &http.Server{Handler: gw.ProxyHandler()}
		defer func() { _ = proxyLn.Close() }()
	}

	var a2aLn net.Listener
	var a2aHTTPSrv *http.Server
	if *a2aListen != "" && a2aHandler != nil {
		a2aLn, err = net.Listen("tcp", *a2aListen)
		if err != nil {
			return fmt.Errorf("listen a2a %s: %w", *a2aListen, err)
		}
		a2aHTTPSrv = &http.Server{Handler: a2aHandler}
		defer func() { _ = a2aLn.Close() }()
	}

	srv := control.NewServer(control.ServerConfig{
		ProxyListen:           boundProxy,
		ControlSocket:         *socketPath,
		Config:                cfg,
		PersistedServerConfig: &persistedServerCfg,
		ConfigPath:            saveConfigPath,
		Store:                 db,
		Broker:                broker,
		Gateway:               gw,
		Runtime:               rtMgr,
		Eval:                  evalEng,
		A2AHandler:            a2aHandler,
	})
	baseCtx := func(net.Listener) context.Context { return ctx }
	ctrlHTTPSrv := &http.Server{Handler: srv.Handler(), BaseContext: baseCtx}

	var tcpLn net.Listener
	var tcpHTTPSrv *http.Server
	if strings.TrimSpace(cfg.Server.ControlTCP) != "" {
		tcpHandler, err := srv.TCPHandler(tcpToken)
		if err != nil {
			return fmt.Errorf("init control tcp auth: %w", err)
		}
		tcpLn, err = net.Listen("tcp", cfg.Server.ControlTCP)
		if err != nil {
			return fmt.Errorf("listen control tcp %s: %w", cfg.Server.ControlTCP, err)
		}
		tcpHTTPSrv = &http.Server{Handler: tcpHandler, BaseContext: baseCtx}
		defer func() { _ = tcpLn.Close() }()
	}

	errCh := make(chan error, 4)
	go func() {
		if err := ctrlHTTPSrv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- fmt.Errorf("control server: %w", err)
		}
	}()
	if tcpHTTPSrv != nil {
		go func() {
			if err := tcpHTTPSrv.Serve(tcpLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errCh <- fmt.Errorf("control tcp server: %w", err)
			}
		}()
	}
	if proxyHTTPSrv != nil {
		go func() {
			if err := proxyHTTPSrv.Serve(proxyLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errCh <- fmt.Errorf("proxy server: %w", err)
			}
		}()
	}
	if a2aHTTPSrv != nil {
		go func() {
			if err := a2aHTTPSrv.Serve(a2aLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errCh <- fmt.Errorf("a2a server: %w", err)
			}
		}()
	}

	select {
	case err := <-errCh:
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.CloseWebSockets()
		_ = ctrlHTTPSrv.Shutdown(shutdownCtx)
		if tcpHTTPSrv != nil {
			_ = tcpHTTPSrv.Shutdown(shutdownCtx)
		}
		if proxyHTTPSrv != nil {
			_ = proxyHTTPSrv.Shutdown(shutdownCtx)
		}
		if a2aHTTPSrv != nil {
			_ = a2aHTTPSrv.Shutdown(shutdownCtx)
		}
		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.CloseWebSockets()
		if a2aHTTPSrv != nil {
			_ = a2aHTTPSrv.Shutdown(shutdownCtx)
		}
		if proxyHTTPSrv != nil {
			if err := proxyHTTPSrv.Shutdown(shutdownCtx); err != nil {
				return fmt.Errorf("graceful proxy shutdown: %w", err)
			}
		}
		if tcpHTTPSrv != nil {
			if err := tcpHTTPSrv.Shutdown(shutdownCtx); err != nil {
				return fmt.Errorf("graceful control tcp shutdown: %w", err)
			}
		}
		if err := ctrlHTTPSrv.Shutdown(shutdownCtx); err != nil {
			return fmt.Errorf("graceful control shutdown: %w", err)
		}
		return nil
	}
}

func unixGetHealthz(socketPath string) ([]byte, error) {
	client := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", socketPath)
			},
		},
		Timeout: 2 * time.Second,
	}
	resp, err := client.Get("http://unix/healthz")
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("healthz status %d", resp.StatusCode)
	}
	var raw json.RawMessage
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		return nil, err
	}
	return raw, nil
}

func cmdStatus(args []string) error {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	socketPath := fs.String("socket", defaultSocketPath(), "Unix domain socket path")
	if err := fs.Parse(args); err != nil {
		return err
	}
	raw, err := unixGetHealthz(*socketPath)
	if err != nil {
		return fmt.Errorf("daemon unreachable at %s: %w", *socketPath, err)
	}
	fmt.Println(string(raw))
	return nil
}

type doctorReport struct {
	Version         string          `json:"version"`
	ControlSocket   string          `json:"control_socket"`
	DBPath          string          `json:"db_path"`
	BwrapAvailable  bool            `json:"bwrap_available"`
	BwrapPath       string          `json:"bwrap_path,omitempty"`
	DockerAvailable bool            `json:"docker_available"`
	DockerPath      string          `json:"docker_path,omitempty"`
	SQLiteOK        bool            `json:"sqlite_ok"`
	SQLiteVersion   int64           `json:"sqlite_schema_version"`
	SQLiteError     string          `json:"sqlite_error,omitempty"`
	DaemonReachable bool            `json:"daemon_reachable"`
	DaemonHealth    json.RawMessage `json:"daemon_health,omitempty"`
}

func checkBinary(path string) (bool, string) {
	if info, err := os.Stat(path); err == nil && !info.IsDir() {
		return true, path
	}
	return false, ""
}

func cmdDoctor(args []string) error {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	socketPath := fs.String("socket", defaultSocketPath(), "Unix domain socket path")
	dbPath := fs.String("db", defaultDBPath(), "SQLite database path")
	if err := fs.Parse(args); err != nil {
		return err
	}

	bwrapOK, bwrapPath := checkBinary("/usr/bin/bwrap")
	dockerOK, dockerPath := checkBinary("/usr/bin/docker")

	rep := doctorReport{
		Version:         control.Version,
		ControlSocket:   *socketPath,
		DBPath:          *dbPath,
		BwrapAvailable:  bwrapOK,
		BwrapPath:       bwrapPath,
		DockerAvailable: dockerOK,
		DockerPath:      dockerPath,
	}

	if _, err := os.Stat(*dbPath); err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		db, err := sqlite.Open(ctx, *dbPath)
		if err != nil {
			rep.SQLiteError = err.Error()
		} else {
			ver, vErr := db.SchemaVersion(ctx)
			_ = db.Close()
			if vErr != nil {
				rep.SQLiteError = vErr.Error()
			} else {
				rep.SQLiteOK = true
				rep.SQLiteVersion = ver
			}
		}
	} else {
		rep.SQLiteError = "not yet created"
	}

	if health, err := unixGetHealthz(*socketPath); err == nil {
		rep.DaemonReachable = true
		rep.DaemonHealth = health
	}

	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(rep)
}

type stringSliceFlag []string

func (s *stringSliceFlag) String() string { return strings.Join(*s, ",") }
func (s *stringSliceFlag) Set(v string) error {
	*s = append(*s, v)
	return nil
}

func parseContextDirFlag(raw string) (aidclient.ContextDir, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return aidclient.ContextDir{}, errors.New("--add-dir value cannot be empty")
	}
	mode := "rw"
	pathPart := trimmed
	if strings.HasSuffix(trimmed, ":ro") {
		mode = "ro"
		pathPart = strings.TrimSuffix(trimmed, ":ro")
	} else if strings.HasSuffix(trimmed, ":rw") {
		mode = "rw"
		pathPart = strings.TrimSuffix(trimmed, ":rw")
	}
	norm, err := config.NormalizeDirPath(pathPart)
	if err != nil {
		return aidclient.ContextDir{}, err
	}
	return aidclient.ContextDir{Path: norm, Mode: mode}, nil
}

func cmdRun(args []string) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	socketPath := fs.String("socket", defaultSocketPath(), "Unix domain socket path")
	model := fs.String("model", "", "Model alias override")
	workspace := fs.String("workspace", "", "Workspace root (defaults to cwd)")
	var addDirs stringSliceFlag
	fs.Var(&addDirs, "add-dir", "Add extra directory to context and bwrap sandbox (<path>[:ro|rw]); repeatable")
	sessionID := fs.String("session", "", "Existing session ID to continue")
	jsonOut := fs.Bool("json", false, "Emit JSON result")
	if err := fs.Parse(args); err != nil {
		return err
	}
	prompt := strings.TrimSpace(strings.Join(fs.Args(), " "))
	if prompt == "" {
		return errors.New("usage: aidd run [flags] <prompt>")
	}
	ws := *workspace
	if ws == "" {
		ws, _ = os.Getwd()
	}
	var ctxDirs []aidclient.ContextDir
	for _, raw := range addDirs {
		d, err := parseContextDirFlag(raw)
		if err != nil {
			return err
		}
		ctxDirs = append(ctxDirs, d)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	client := aidclient.NewUnixClient(*socketPath)
	started, err := client.StartRun(ctx, aidclient.StartRunRequest{
		SessionID:     *sessionID,
		Prompt:        prompt,
		WorkspaceRoot: ws,
		ContextDirs:   ctxDirs,
		Model:         *model,
	})
	if err != nil {
		return err
	}
	for {
		det, err := client.GetRun(ctx, started.RunID)
		if err != nil {
			return err
		}
		switch det.Status {
		case "completed", "failed", "cancelled":
			if *jsonOut {
				enc := json.NewEncoder(os.Stdout)
				enc.SetIndent("", "  ")
				return enc.Encode(det)
			}
			if det.Status == "failed" {
				return fmt.Errorf("run %s failed: %s", det.RunID, det.Error)
			}
			fmt.Println(det.ResponseText)
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func cmdEval(args []string) error {
	if len(args) > 0 && args[0] == "run" {
		args = args[1:]
	}
	fs := flag.NewFlagSet("eval", flag.ContinueOnError)
	socketPath := fs.String("socket", defaultSocketPath(), "Unix domain socket path")
	suite := fs.String("suite", "tool-repair-v1", "Eval suite name")
	suitePath := fs.String("suite-path", "", "Optional explicit YAML suite path")
	mode := fs.String("mode", "replay", "Eval mode (replay or live)")
	modelsRaw := fs.String("models", "", "Comma-separated model targets for live mode")
	jsonOut := fs.Bool("json", false, "Emit JSON report")
	if err := fs.Parse(args); err != nil {
		return err
	}
	var models []string
	if strings.TrimSpace(*modelsRaw) != "" {
		for _, m := range strings.Split(*modelsRaw, ",") {
			if t := strings.TrimSpace(m); t != "" {
				models = append(models, t)
			}
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	client := aidclient.NewUnixClient(*socketPath)
	rep, err := client.RunEval(ctx, aidclient.RunEvalRequest{
		SuiteName: *suite,
		SuitePath: *suitePath,
		Mode:      *mode,
		Models:    models,
	})
	if err != nil {
		return err
	}
	if *jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(rep)
	}
	fmt.Printf("Eval %v (suite=%v mode=%v)\n", rep["eval_run_id"], rep["suite_name"], rep["mode"])
	if rows, ok := rep["summary_rows"].([]any); ok {
		for _, raw := range rows {
			if m, ok := raw.(map[string]any); ok {
				fmt.Printf("  %-24v %v/%v tool=%.1f%% schema=%.0f%% ttft=%.1fms cost=$%.2f\n",
					m["model"], m["passed"], m["total"],
					asFloat(m["tool_accuracy"])*100, asFloat(m["schema_validity"])*100,
					asFloat(m["p50_ttft_ms"]), asFloat(m["total_cost_usd"]),
				)
			}
		}
	}
	return nil
}

func asFloat(v any) float64 {
	f, _ := v.(float64)
	return f
}
