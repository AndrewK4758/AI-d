package tools

import (
	"fmt"
	"os/exec"

	"github.com/ak/aid/backend/internal/config"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"google.golang.org/adk/v2/tool"
	"google.golang.org/adk/v2/tool/mcptoolset"
)

// BuildMCPToolsets initializes ADK v2 MCP toolsets using ToolNamePrefix
// ("mcp_<server>") so every remote tool matches provider regexes and traverses
// the unified policy/HITL plugin hooks.
func BuildMCPToolsets(cfgs []config.MCPServerConfig) ([]tool.Toolset, error) {
	out := make([]tool.Toolset, 0, len(cfgs))
	for _, sc := range cfgs {
		var transport mcp.Transport
		if sc.Command != "" {
			cmd := exec.Command(sc.Command, sc.Args...)
			for k, v := range sc.Env {
				cmd.Env = append(cmd.Env, k+"="+v)
			}
			transport = &mcp.CommandTransport{Command: cmd}
		} else if sc.URL != "" {
			transport = &mcp.StreamableClientTransport{Endpoint: sc.URL}
		} else {
			return nil, fmt.Errorf("mcp server %q requires command or url", sc.Name)
		}

		ts, err := mcptoolset.New(mcptoolset.Config{
			Transport:      transport,
			ToolNamePrefix: "mcp_" + sc.Name,
		})
		if err != nil {
			return nil, fmt.Errorf("init mcp toolset %q: %w", sc.Name, err)
		}
		out = append(out, ts)
	}
	return out, nil
}
