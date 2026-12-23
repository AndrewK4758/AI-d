package tools_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ak/aid/backend/internal/config"
	"github.com/ak/aid/backend/internal/gateway/guard"
	"github.com/ak/aid/backend/internal/runtime/adkstore"
	"github.com/ak/aid/backend/internal/runtime/tools"
	"github.com/ak/aid/backend/internal/store/sqlite"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"google.golang.org/adk/v2/artifact"
	"google.golang.org/adk/v2/session"
	"google.golang.org/adk/v2/tool/mcptoolset"
)

func TestResolveWorkspacePathConfinement(t *testing.T) {
	ws := t.TempDir()
	outside := filepath.Join(t.TempDir(), "secret.txt")
	_ = os.WriteFile(outside, []byte("nope"), 0o600)

	if _, err := tools.ResolveWorkspacePath(ws, "../secret.txt"); err == nil {
		t.Fatalf("expected .. traversal rejected")
	}
	if _, err := tools.ResolveWorkspacePath(ws, outside); err == nil {
		t.Fatalf("expected absolute path outside workspace rejected")
	}

	linkPath := filepath.Join(ws, "escape")
	if err := os.Symlink(outside, linkPath); err == nil {
		if _, err := tools.ResolveWorkspacePath(ws, "escape"); err == nil {
			t.Fatalf("expected symlink escape rejected")
		}
	}

	outsideDir := t.TempDir()
	escapeDir := filepath.Join(ws, "escape_dir")
	if err := os.Symlink(outsideDir, escapeDir); err == nil {
		if _, err := tools.ResolveWorkspacePath(ws, "escape_dir/newsub/deep/file.txt"); err == nil {
			t.Fatalf("expected multi-level symlink escape rejected")
		}
	}

	okPath, err := tools.ResolveWorkspacePath(ws, "sub/file.go")
	if err != nil || !filepath.IsAbs(okPath) {
		t.Fatalf("expected valid path inside workspace, got %q err=%v", okPath, err)
	}
	nestedPath, err := tools.ResolveWorkspacePath(ws, "newdir/sub/file.go")
	if err != nil || !filepath.IsAbs(nestedPath) {
		t.Fatalf("expected multi-level non-existent path inside workspace, got %q err=%v", nestedPath, err)
	}
}

func TestInMemoryMCPToolsetDiscovery(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	srv := mcp.NewServer(&mcp.Implementation{Name: "demo", Version: "1.0.0"}, nil)
	type echoArgs struct {
		Message string `json:"message"`
	}
	mcp.AddTool(srv, &mcp.Tool{Name: "echo", Description: "Echo message"}, func(_ context.Context, _ *mcp.CallToolRequest, a echoArgs) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "echo:" + a.Message}}}, nil, nil
	})

	clientT, serverT := mcp.NewInMemoryTransports()
	go func() { _ = srv.Run(ctx, serverT) }()

	ts, err := mcptoolset.New(mcptoolset.Config{
		Transport:      clientT,
		ToolNamePrefix: "mcp_demo",
	})
	if err != nil {
		t.Fatalf("mcptoolset.New: %v", err)
	}
	if closer, ok := ts.(interface{ Close() error }); ok {
		defer func() { _ = closer.Close() }()
	}
	if ts.Name() == "" {
		t.Fatalf("expected non-empty toolset name")
	}
}

func TestOffloadIfOversizedAndSecretScrubbing(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "offload.db"))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	defer func() { _ = db.Close() }()
	sc, _ := guard.NewScanner(guard.ModeRedact, nil)
	sesSvc := adkstore.NewSessionService(db, sc)
	if _, err := sesSvc.Create(ctx, &session.CreateRequest{AppName: "aid", UserID: "local", SessionID: "ses_off"}); err != nil {
		t.Fatalf("Create session: %v", err)
	}
	artSvc := adkstore.NewArtifactService(t.TempDir(), db)

	canary := "sk-proj-OFFLOADSECRET0123456789ABCD"
	big := "HEAD_MARKER\n" + strings.Repeat("line payload\n", 900) + "secret=" + canary + "\nTAIL_MARKER\n"
	preview, fileName, offloaded, err := tools.OffloadIfOversized(ctx, artSvc, sc, "aid", "local", "ses_off", "shell_exec", big)
	if err != nil || !offloaded || fileName == "" {
		t.Fatalf("OffloadIfOversized: offloaded=%v file=%q err=%v", offloaded, fileName, err)
	}
	if !strings.Contains(preview, "HEAD_MARKER") || !strings.Contains(preview, "TAIL_MARKER") || !strings.Contains(preview, fileName) {
		t.Fatalf("unexpected offload preview: %s", preview)
	}
	if strings.Contains(preview, canary) {
		t.Fatalf("secret leaked in offload preview")
	}
	loaded, err := artSvc.Load(ctx, &artifact.LoadRequest{AppName: "aid", UserID: "local", SessionID: "ses_off", FileName: fileName})
	if err != nil {
		t.Fatalf("Load offloaded artifact: %v", err)
	}
	if strings.Contains(loaded.Part.Text, canary) {
		t.Fatalf("secret leaked in stored artifact")
	}
}

func TestBuildMCPToolsetsResilientAndProbeHTTP(t *testing.T) {
	ctx := context.Background()
	disabled := false
	enabled := true
	sets, warns := tools.BuildMCPToolsetsResilient([]config.MCPServerConfig{
		{Name: "off", Enabled: &disabled, Transport: "stdio", Command: "definitely-not-used"},
		{Name: "bad", Enabled: &enabled, Transport: "stdio"},
		{Name: "echo_stdio", Enabled: &enabled, Transport: "stdio", Command: "/bin/true", Env: map[string]string{"AID_TEST_ENV": "1"}},
	})
	defer tools.CloseToolsets(sets)
	if len(warns) != 1 || warns[0].Name != "bad" {
		t.Fatalf("expected 1 warning for 'bad', got %+v", warns)
	}
	if len(sets) != 1 {
		t.Fatalf("expected 1 initialized toolset, got %d", len(sets))
	}

	mcpSrv := mcp.NewServer(&mcp.Implementation{Name: "jetbrains-mock", Version: "2.0.0"}, nil)
	type pingArgs struct {
		Value string `json:"value"`
	}
	mcp.AddTool(mcpSrv, &mcp.Tool{Name: "jb_ping", Description: "Ping IDE"}, func(_ context.Context, _ *mcp.CallToolRequest, a pingArgs) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: a.Value}}}, nil, nil
	})
	handler := mcp.NewStreamableHTTPHandler(func(_ *http.Request) *mcp.Server { return mcpSrv }, nil)
	httpSrv := httptest.NewServer(handler)
	defer httpSrv.Close()

	cfg, err := tools.JetBrainsMCPServerConfig("intellij", httpSrv.URL, "", "ask_user")
	if err != nil {
		t.Fatalf("JetBrainsMCPServerConfig: %v", err)
	}
	if cfg.Name != "jetbrains_intellij" || cfg.Transport != "streamable_http" {
		t.Fatalf("unexpected JetBrains config: %+v", cfg)
	}
	probe := tools.ProbeMCPServer(ctx, cfg)
	if !probe.Connected || probe.ToolCount != 1 || len(probe.Tools) != 1 || probe.Tools[0] != "jb_ping" {
		t.Fatalf("unexpected probe result: %+v", probe)
	}
	if probe.ServerName != "jetbrains-mock" || probe.ServerVersion != "2.0.0" {
		t.Fatalf("unexpected server info in probe: %+v", probe)
	}

	defCfg, err := tools.JetBrainsMCPServerConfig("goland", "", "", "")
	if err != nil || defCfg.URL != "http://127.0.0.1:64422/stream" || defCfg.ToolPolicy != "ask_user" {
		t.Fatalf("unexpected default goland config: %+v err=%v", defCfg, err)
	}
	if _, err := tools.JetBrainsMCPServerConfig("unknown_ide", "", "", ""); err == nil {
		t.Fatalf("expected error for unknown IDE slug")
	}
}
