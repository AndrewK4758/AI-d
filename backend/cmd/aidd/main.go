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
	"syscall"
	"time"

	"github.com/ak/aid/backend/internal/config"
	"github.com/ak/aid/backend/internal/control"
	"github.com/ak/aid/backend/internal/gateway"
	"github.com/ak/aid/backend/internal/runtime"
	"github.com/ak/aid/backend/internal/store/sqlite"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: aidd <serve|status|doctor|version> [flags]")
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
	case "version":
		fmt.Printf("aidd %s\n", control.Version)
	default:
		err = fmt.Errorf("unknown subcommand %q (expected serve, status, doctor, or version)", sub)
	}

	if err != nil {
		fmt.Fprintf(os.Stderr, "aidd %s: %v\n", sub, err)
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

func cmdServe(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	socketPath := fs.String("socket", defaultSocketPath(), "Unix domain socket path")
	dbPath := fs.String("db", defaultDBPath(), "SQLite database path")
	configPath := fs.String("config", os.Getenv("AID_CONFIG"), "Optional YAML config path")
	cassettesDir := fs.String("cassettes-dir", defaultCassettesDir(), "Directory for recorded JSONL cassettes")
	artifactsDir := fs.String("artifacts-dir", defaultArtifactsDir(), "Directory for ADK artifacts")
	sandboxMode := fs.String("sandbox-mode", "", "Override sandbox mode (strict or policy-only)")
	proxyListen := fs.String("proxy-listen", "", "Override Plane 1 proxy listen address (empty uses config; 'none' disables)")
	_ = fs.Bool("daemon", false, "Background spawn hint (managed by launcher)")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, err := config.Load(*configPath)
	if err != nil {
		return err
	}
	if *sandboxMode != "" {
		cfg.Sandbox.Mode = *sandboxMode
		if err := config.Validate(cfg); err != nil {
			return err
		}
	}
	if *proxyListen != "" {
		if *proxyListen == "none" {
			cfg.Server.ProxyListen = ""
		} else {
			cfg.Server.ProxyListen = *proxyListen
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

	srv := control.NewServer(control.ServerConfig{
		ProxyListen:   boundProxy,
		ControlSocket: *socketPath,
		Store:         db,
		Broker:        broker,
		Gateway:       gw,
		Runtime:       rtMgr,
	})
	ctrlHTTPSrv := &http.Server{Handler: srv.Handler()}

	errCh := make(chan error, 2)
	go func() {
		if err := ctrlHTTPSrv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- fmt.Errorf("control server: %w", err)
		}
	}()
	if proxyHTTPSrv != nil {
		go func() {
			if err := proxyHTTPSrv.Serve(proxyLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errCh <- fmt.Errorf("proxy server: %w", err)
			}
		}()
	}

	select {
	case err := <-errCh:
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = ctrlHTTPSrv.Shutdown(shutdownCtx)
		if proxyHTTPSrv != nil {
			_ = proxyHTTPSrv.Shutdown(shutdownCtx)
		}
		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if proxyHTTPSrv != nil {
			if err := proxyHTTPSrv.Shutdown(shutdownCtx); err != nil {
				return fmt.Errorf("graceful proxy shutdown: %w", err)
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
	defer resp.Body.Close()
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
