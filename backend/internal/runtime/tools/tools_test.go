package tools_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/ak/aid/backend/internal/runtime/tools"
	"github.com/modelcontextprotocol/go-sdk/mcp"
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

	okPath, err := tools.ResolveWorkspacePath(ws, "sub/file.go")
	if err != nil || !filepath.IsAbs(okPath) {
		t.Fatalf("expected valid path inside workspace, got %q err=%v", okPath, err)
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
