package tools_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
		defer closer.Close()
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
	defer db.Close()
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
