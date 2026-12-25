package tools

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"sort"
	"strings"
	"time"

	"github.com/ak/aid/backend/internal/config"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"google.golang.org/adk/v2/tool"
	"google.golang.org/adk/v2/tool/mcptoolset"
)

type MCPServerWarning struct {
	Name  string
	Error string
}

type MCPProbeResult struct {
	Name          string
	Connected     bool
	Transport     string
	ServerName    string
	ServerVersion string
	ToolCount     int
	Tools         []string
	LatencyMS     int64
	Error         string
}

type headerRoundTripper struct {
	base    http.RoundTripper
	headers map[string]string
}

func (h headerRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	for k, v := range h.headers {
		if strings.TrimSpace(k) != "" {
			clone.Header.Set(k, v)
		}
	}
	base := h.base
	if base == nil {
		base = http.DefaultTransport
	}
	return base.RoundTrip(clone)
}

func newHTTPClientWithHeaders(headers map[string]string, timeout time.Duration) *http.Client {
	hc := &http.Client{Timeout: timeout}
	if len(headers) > 0 {
		hc.Transport = headerRoundTripper{
			base:    http.DefaultTransport,
			headers: headers,
		}
	}
	return hc
}

func resolveTransport(sc config.MCPServerConfig) (mcp.Transport, string, error) {
	mode := strings.TrimSpace(strings.ToLower(sc.Transport))
	if mode == "" {
		mode = "auto"
	}
	cmdName := strings.TrimSpace(sc.Command)
	rawURL := strings.TrimSpace(sc.URL)

	switch mode {
	case "stdio":
		if cmdName == "" {
			return nil, "stdio", fmt.Errorf("mcp server %q: stdio transport requires command", sc.Name)
		}
		cmd := exec.Command(cmdName, sc.Args...)
		cmd.Env = append([]string{}, os.Environ()...)
		for k, v := range sc.Env {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
		return &mcp.CommandTransport{Command: cmd}, "stdio", nil
	case "sse":
		if rawURL == "" {
			return nil, "sse", fmt.Errorf("mcp server %q: sse transport requires url", sc.Name)
		}
		return &mcp.SSEClientTransport{
			Endpoint:   rawURL,
			HTTPClient: newHTTPClientWithHeaders(sc.Headers, 0),
		}, "sse", nil
	case "streamable_http":
		if rawURL == "" {
			return nil, "streamable_http", fmt.Errorf("mcp server %q: streamable_http transport requires url", sc.Name)
		}
		return &mcp.StreamableClientTransport{
			Endpoint:   rawURL,
			HTTPClient: newHTTPClientWithHeaders(sc.Headers, 0),
		}, "streamable_http", nil
	case "auto":
		if cmdName != "" {
			cmd := exec.Command(cmdName, sc.Args...)
			cmd.Env = append([]string{}, os.Environ()...)
			for k, v := range sc.Env {
				cmd.Env = append(cmd.Env, k+"="+v)
			}
			return &mcp.CommandTransport{Command: cmd}, "stdio", nil
		}
		if rawURL == "" {
			return nil, "auto", fmt.Errorf("mcp server %q requires command or url", sc.Name)
		}
		if u, err := url.Parse(rawURL); err == nil && strings.HasSuffix(strings.ToLower(strings.TrimRight(u.Path, "/")), "/sse") {
			return &mcp.SSEClientTransport{
				Endpoint:   rawURL,
				HTTPClient: newHTTPClientWithHeaders(sc.Headers, 0),
			}, "sse", nil
		}
		return &mcp.StreamableClientTransport{
			Endpoint:   rawURL,
			HTTPClient: newHTTPClientWithHeaders(sc.Headers, 0),
		}, "streamable_http", nil
	default:
		return nil, mode, fmt.Errorf("mcp server %q: unknown transport %q", sc.Name, sc.Transport)
	}
}

// BuildMCPToolsets initializes ADK v2 MCP toolsets using ToolNamePrefix
// ("mcp_<server>") so every remote tool matches provider regexes and traverses
// the unified policy/HITL plugin hooks.
func BuildMCPToolsets(cfgs []config.MCPServerConfig) ([]tool.Toolset, error) {
	sets, warns := BuildMCPToolsetsResilient(cfgs)
	if len(warns) > 0 {
		CloseToolsets(sets)
		return nil, fmt.Errorf("init mcp toolset %q: %s", warns[0].Name, warns[0].Error)
	}
	return sets, nil
}

// BuildMCPToolsetsResilient skips disabled servers and records per-server init
// warnings instead of failing the entire run when one external server is down.
func BuildMCPToolsetsResilient(cfgs []config.MCPServerConfig) ([]tool.Toolset, []MCPServerWarning) {
	out := make([]tool.Toolset, 0, len(cfgs))
	var warnings []MCPServerWarning
	for _, sc := range cfgs {
		if !sc.IsEnabled() {
			continue
		}
		transport, _, err := resolveTransport(sc)
		if err != nil {
			warnings = append(warnings, MCPServerWarning{Name: sc.Name, Error: err.Error()})
			continue
		}
		ts, err := mcptoolset.New(mcptoolset.Config{
			Transport:      transport,
			ToolNamePrefix: "mcp_" + sc.Name,
		})
		if err != nil {
			warnings = append(warnings, MCPServerWarning{Name: sc.Name, Error: err.Error()})
			continue
		}
		out = append(out, ts)
	}
	return out, warnings
}

// CloseToolsets closes any toolset implementing Close() error so stdio MCP
// subprocesses and HTTP SSE streams do not leak when a run finishes.
func CloseToolsets(sets []tool.Toolset) {
	for _, ts := range sets {
		if closer, ok := ts.(interface{ Close() error }); ok {
			_ = closer.Close()
		}
	}
}

// ProbeMCPServer connects to an MCP server with a bounded timeout, enumerates
// its exposed tools, and closes the probe session cleanly.
func ProbeMCPServer(ctx context.Context, sc config.MCPServerConfig) MCPProbeResult {
	started := time.Now()
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	transport, resolvedKind, err := resolveTransport(sc)
	res := MCPProbeResult{
		Name:      sc.Name,
		Transport: resolvedKind,
	}
	if err != nil {
		res.Error = err.Error()
		res.LatencyMS = time.Since(started).Milliseconds()
		return res
	}

	client := mcp.NewClient(&mcp.Implementation{Name: "aid", Version: "0.2.0"}, nil)
	cs, err := client.Connect(probeCtx, transport, nil)
	if err != nil {
		res.Error = err.Error()
		res.LatencyMS = time.Since(started).Milliseconds()
		return res
	}
	defer func() { _ = cs.Close() }()

	if initRes := cs.InitializeResult(); initRes != nil && initRes.ServerInfo != nil {
		res.ServerName = initRes.ServerInfo.Name
		res.ServerVersion = initRes.ServerInfo.Version
	}

	listRes, err := cs.ListTools(probeCtx, &mcp.ListToolsParams{})
	if err != nil {
		res.Error = err.Error()
		res.LatencyMS = time.Since(started).Milliseconds()
		return res
	}

	names := make([]string, 0, len(listRes.Tools))
	for _, t := range listRes.Tools {
		if t != nil && t.Name != "" {
			names = append(names, t.Name)
		}
	}
	sort.Strings(names)
	res.ToolCount = len(names)
	if len(names) > 50 {
		res.Tools = names[:50]
	} else {
		res.Tools = names
	}
	res.Connected = true
	res.LatencyMS = time.Since(started).Milliseconds()
	return res
}
