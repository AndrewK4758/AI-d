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
	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/artifact"
	"google.golang.org/adk/v2/session"
	"google.golang.org/adk/v2/tool"
	"google.golang.org/adk/v2/tool/mcptoolset"
	"google.golang.org/adk/v2/tool/toolconfirmation"
)

type stubToolCtx struct {
	agent.Context
}

func (stubToolCtx) ToolConfirmation() *toolconfirmation.ToolConfirmation { return nil }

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

func TestResolveAllowedPathAndMultiRootTools(t *testing.T) {
	ws := t.TempDir()
	rwDir := t.TempDir()
	roDir := t.TempDir()
	unlisted := t.TempDir()

	// Nested roots inside rwDir (ro sub) and inside roDir (rw sub).
	roSub := filepath.Join(rwDir, "readonly-sub")
	rwSub := filepath.Join(roDir, "writable-sub")
	if err := os.MkdirAll(roSub, 0o755); err != nil {
		t.Fatalf("mkdir roSub: %v", err)
	}
	if err := os.MkdirAll(rwSub, 0o755); err != nil {
		t.Fatalf("mkdir rwSub: %v", err)
	}

	wsFile := filepath.Join(ws, "ws.txt")
	rwFile := filepath.Join(rwDir, "extra.txt")
	roFile := filepath.Join(roDir, "doc.txt")
	unlistedFile := filepath.Join(unlisted, "nope.txt")
	_ = os.WriteFile(wsFile, []byte("NEEDLE ws"), 0o644)
	_ = os.WriteFile(rwFile, []byte("NEEDLE rw"), 0o644)
	_ = os.WriteFile(roFile, []byte("NEEDLE ro"), 0o644)
	_ = os.WriteFile(unlistedFile, []byte("NEEDLE unlisted"), 0o644)

	extra := []tools.ContextDir{
		{Path: rwDir, ReadOnly: false},
		{Path: roDir, ReadOnly: true},
		{Path: roSub, ReadOnly: true},
		{Path: rwSub, ReadOnly: false},
	}

	if _, err := tools.ResolveAllowedPath(ws, extra, rwFile, true); err != nil {
		t.Fatalf("expected RW extra dir writable: %v", err)
	}
	if _, err := tools.ResolveAllowedPath(ws, extra, roFile, false); err != nil {
		t.Fatalf("expected RO extra dir readable: %v", err)
	}
	if _, err := tools.ResolveAllowedPath(ws, extra, roFile, true); err == nil {
		t.Fatalf("expected RO extra dir write rejected")
	}
	if _, err := tools.ResolveAllowedPath(ws, extra, unlistedFile, false); err == nil {
		t.Fatalf("expected unlisted path rejected")
	}
	// Nested precedence: longest matching root wins.
	if _, err := tools.ResolveAllowedPath(ws, extra, filepath.Join(roSub, "x.txt"), true); err == nil {
		t.Fatalf("expected RO subdir inside RW extra dir to reject writes")
	}
	if _, err := tools.ResolveAllowedPath(ws, extra, filepath.Join(rwSub, "x.txt"), true); err != nil {
		t.Fatalf("expected RW subdir inside RO extra dir to allow writes: %v", err)
	}
	// Symlink escape from extra dir pointing outside must fail.
	escLink := filepath.Join(rwDir, "escape")
	if err := os.Symlink(unlistedFile, escLink); err == nil {
		if _, err := tools.ResolveAllowedPath(ws, extra, escLink, false); err == nil {
			t.Fatalf("expected symlink escape from extra dir rejected")
		}
	}

	// Verify fs_glob and fs_search cover primary workspace + extra context dirs (and honor optional path scope).
	pack, err := tools.BuildWorkspaceTools(tools.PackOptions{
		WorkspaceRoot: ws,
		ContextDirs: []tools.ContextDir{
			{Path: rwDir, ReadOnly: false},
			{Path: roDir, ReadOnly: true},
		},
	})
	if err != nil {
		t.Fatalf("BuildWorkspaceTools: %v", err)
	}
	findTool := func(name string) tool.Tool {
		for _, tl := range pack {
			if tl.Name() == name {
				return tl
			}
		}
		t.Fatalf("tool %q not found", name)
		return nil
	}
	type runnableTool interface {
		Run(ctx agent.Context, args any) (map[string]any, error)
	}
	globTool := findTool("fs_glob").(runnableTool)
	globAll, err := globTool.Run(stubToolCtx{}, map[string]any{"pattern": "*.txt"})
	if err != nil {
		t.Fatalf("fs_glob all: %v", err)
	}
	globMatches, _ := globAll["matches"].([]any)
	var sawWS, sawRW, sawRO bool
	for _, m := range globMatches {
		s, _ := m.(string)
		switch {
		case s == "ws.txt":
			sawWS = true
		case strings.Contains(s, "extra.txt"):
			sawRW = true
		case strings.Contains(s, "doc.txt"):
			sawRO = true
		}
	}
	if !sawWS || !sawRW || !sawRO {
		t.Fatalf("fs_glob missing roots: ws=%v rw=%v ro=%v matches=%v", sawWS, sawRW, sawRO, globMatches)
	}
	// Optional path scope restricts fs_glob to roDir.
	globScoped, err := globTool.Run(stubToolCtx{}, map[string]any{"pattern": "*.txt", "path": roDir})
	if err != nil {
		t.Fatalf("fs_glob scoped: %v", err)
	}
	scopedMatches, _ := globScoped["matches"].([]any)
	if len(scopedMatches) != 1 || !strings.Contains(scopedMatches[0].(string), "doc.txt") {
		t.Fatalf("fs_glob scoped unexpected matches: %v", scopedMatches)
	}

	searchTool := findTool("fs_search").(runnableTool)
	searchAll, err := searchTool.Run(stubToolCtx{}, map[string]any{"query": "NEEDLE"})
	if err != nil {
		t.Fatalf("fs_search all: %v", err)
	}
	searchMatches, _ := searchAll["matches"].([]any)
	var sWS, sRW, sRO bool
	for _, m := range searchMatches {
		s, _ := m.(string)
		switch {
		case strings.Contains(s, "ws.txt"):
			sWS = true
		case strings.Contains(s, "extra.txt"):
			sRW = true
		case strings.Contains(s, "doc.txt"):
			sRO = true
		}
	}
	if !sWS || !sRW || !sRO {
		t.Fatalf("fs_search missing roots: ws=%v rw=%v ro=%v matches=%v", sWS, sRW, sRO, searchMatches)
	}
	// Scoped search rejects unlisted directory outside workspace and extra dirs.
	if _, err := searchTool.Run(stubToolCtx{}, map[string]any{"query": "NEEDLE", "path": unlisted}); err == nil {
		t.Fatalf("expected fs_search scoped to unlisted dir rejected")
	}
}
