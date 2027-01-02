package runtime

import (
	"net/http"
	"strings"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
	"github.com/ak/aid/backend/internal/runtime/tools"
	"google.golang.org/adk/v2/agent/llmagent"
	"google.golang.org/adk/v2/runner"
	"google.golang.org/adk/v2/server/adka2a/v2"
)

// A2AHandler exposes Plane 2's ADK v2 agent via A2A v2 (Agent Card at
// /.well-known/agent-card.json and JSON-RPC/SSE endpoint at /a2a), reusing
// GatewayLLM, SQLite sessions, disk artifacts, and hybrid memory.
func (m *Manager) A2AHandler(baseURL, workspaceRoot, modelAlias string) (http.Handler, *a2a.AgentCard, error) {
	if strings.TrimSpace(baseURL) == "" {
		baseURL = "http://127.0.0.1:4000"
	}
	if strings.TrimSpace(modelAlias) == "" {
		if len(m.cfg.Routes) > 0 {
			modelAlias = "aid/" + m.cfg.Routes[0].Alias
		} else {
			modelAlias = "aid/local-gpu/auto"
		}
	}

	cfg := m.Config()
	contextDirs := mergeContextDirs(workspaceRoot, cfg.Sandbox.ExtraDirs, nil)
	builtInTools, err := tools.BuildWorkspaceTools(tools.PackOptions{
		WorkspaceRoot:   workspaceRoot,
		ContextDirs:     contextDirs,
		Sandbox:         m.sandbox,
		ArtifactService: m.artifacts,
		MemoryService:   m.memory,
		Scanner:         m.scanner,
		AppName:         defaultAppName,
		UserID:          defaultUserID,
		SessionID:       "a2a-default",
	})
	if err != nil {
		return nil, nil, err
	}
	mcpSets, err := tools.BuildMCPToolsets(cfg.MCPServers)
	if err != nil {
		return nil, nil, err
	}
	allToolsets := append(mcpSets, m.extraToolsets...)

	ag, err := llmagent.New(llmagent.Config{
		Name:        defaultAppName,
		Description: "aid dual-mode AI daemon workspace engineering agent",
		Instruction: buildAgentInstruction(workspaceRoot, contextDirs, false),
		Model:       m.modelFactory(modelAlias, "a2a"),
		Tools:       builtInTools,
		Toolsets:    allToolsets,
	})
	if err != nil {
		return nil, nil, err
	}

	agentPath := "/a2a"
	card := &a2a.AgentCard{
		Name:        ag.Name(),
		Description: ag.Description(),
		Version:     "0.2.1",
		SupportedInterfaces: []*a2a.AgentInterface{{
			URL:             strings.TrimRight(baseURL, "/") + agentPath,
			ProtocolBinding: a2a.TransportProtocolJSONRPC,
			ProtocolVersion: a2a.Version,
		}},
		DefaultInputModes:  []string{"text/plain"},
		DefaultOutputModes: []string{"text/plain"},
		Skills:             adka2a.BuildAgentSkills(ag),
		Capabilities:       a2a.AgentCapabilities{Streaming: true},
	}

	executor := adka2a.NewExecutor(adka2a.ExecutorConfig{
		RunnerConfig: runner.Config{
			AppName:           defaultAppName,
			Agent:             ag,
			SessionService:    m.sessions,
			ArtifactService:   m.artifacts,
			MemoryService:     m.memory,
			AutoCreateSession: true,
		},
	})
	reqHandler := a2asrv.NewHandler(executor)
	mux := http.NewServeMux()
	mux.Handle(a2asrv.WellKnownAgentCardPath, a2asrv.NewStaticAgentCardHandler(card))
	mux.Handle(agentPath, a2asrv.NewJSONRPCHandler(reqHandler))
	return mux, card, nil
}
