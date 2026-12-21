package runtime

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/ak/aid/backend/internal/config"
	"github.com/ak/aid/backend/internal/gateway"
	"github.com/ak/aid/backend/internal/gateway/guard"
	"github.com/ak/aid/backend/internal/runtime/adkstore"
	"github.com/ak/aid/backend/internal/runtime/policy"
	"github.com/ak/aid/backend/internal/runtime/sandbox"
	"github.com/ak/aid/backend/internal/runtime/tools"
	"github.com/ak/aid/backend/internal/store"
	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/agent/llmagent"
	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/plugin"
	"google.golang.org/adk/v2/runner"
	"google.golang.org/adk/v2/session"
	"google.golang.org/adk/v2/tool"
	"google.golang.org/genai"
)

const defaultAppName = "aid"
const defaultUserID = "local"

type RunStatus string

const (
	RunStatusRunning         RunStatus = "running"
	RunStatusWaitingApproval RunStatus = "waiting_approval"
	RunStatusCompleted       RunStatus = "completed"
	RunStatusFailed          RunStatus = "failed"
	RunStatusCancelled       RunStatus = "cancelled"
)

type StartRunParams struct {
	SessionID     string
	AgentName     string
	Prompt        string
	WorkspaceRoot string
	Model         string
	PolicyProfile string
}

type RunRecord struct {
	RunID        string
	SessionID    string
	Status       RunStatus
	Model        string
	Prompt       string
	ResponseText string
	ThinkingText string
	Error        string
	CreatedAtNS  int64
	FinishedAtNS int64
}

type ManagerOptions struct {
	Config                 config.Config
	Store                  store.Store
	Gateway                *gateway.Service
	Publisher              policy.EventPublisher
	ArtifactsDir           string
	ExtraToolsets          []tool.Toolset
	ModelFactory           func(alias, sessionID string) model.LLM
	Embedder               adkstore.Embedder
	CompactionNCtxOverride int
}

type runEntry struct {
	mu     sync.RWMutex
	rec    RunRecord
	cancel context.CancelFunc
}

type Manager struct {
	cfg                    config.Config
	store                  store.Store
	gw                     *gateway.Service
	scanner                *guard.Scanner
	pub                    policy.EventPublisher
	sessions               *adkstore.SessionService
	artifacts              *adkstore.ArtifactService
	memory                 *adkstore.MemoryService
	sandbox                sandbox.Driver
	policyEngine           *policy.Engine
	broker                 *policy.ApprovalBroker
	extraToolsets          []tool.Toolset
	modelFactory           func(alias, sessionID string) model.LLM
	compactionNCtxOverride int

	mu   sync.RWMutex
	runs map[string]*runEntry
}

func NewManager(opts ManagerOptions) (*Manager, error) {
	if opts.Store == nil {
		return nil, errors.New("runtime.Manager requires Store")
	}
	var sc *guard.Scanner
	if opts.Gateway != nil {
		sc = opts.Gateway.Scanner()
		SetDefaultGateway(opts.Gateway)
	} else {
		var err error
		sc, err = guard.NewScanner(guard.ModeRedact, nil)
		if err != nil {
			return nil, err
		}
	}

	var drv sandbox.Driver
	var err error
	if opts.Config.Sandbox.Mode == "policy-only" {
		drv, err = sandbox.NewPolicyOnlyDriver(false)
	} else {
		drv, err = sandbox.NewBwrapDriver(opts.Config.Sandbox.BwrapPath, true, opts.Config.Sandbox.AllowNetwork)
	}
	if err != nil {
		return nil, fmt.Errorf("init sandbox driver: %w", err)
	}

	artDir := opts.ArtifactsDir
	if artDir == "" {
		home, _ := os.UserHomeDir()
		artDir = home + "/.local/share/aid/artifacts"
	}

	mf := opts.ModelFactory
	if mf == nil {
		mf = func(alias, sessionID string) model.LLM {
			return NewGatewayLLM(opts.Gateway, alias, sessionID)
		}
	}

	emb := opts.Embedder
	if emb == nil && opts.Gateway != nil {
		emb = gwEmbedAdapter{gw: opts.Gateway}
	}

	return &Manager{
		cfg:                    opts.Config,
		store:                  opts.Store,
		gw:                     opts.Gateway,
		scanner:                sc,
		pub:                    opts.Publisher,
		sessions:               adkstore.NewSessionService(opts.Store, sc),
		artifacts:              adkstore.NewArtifactService(artDir, opts.Store),
		memory:                 adkstore.NewMemoryService(opts.Store, sc, emb),
		sandbox:                drv,
		policyEngine:           policy.NewEngine(opts.Config.Policy.Rules),
		broker:                 policy.NewApprovalBroker(opts.Store, sc, opts.Publisher, drv.Profile(), 5*time.Minute),
		extraToolsets:          opts.ExtraToolsets,
		modelFactory:           mf,
		compactionNCtxOverride: opts.CompactionNCtxOverride,
		runs:                   make(map[string]*runEntry),
	}, nil
}

func (m *Manager) SandboxProfile() string {
	return m.sandbox.Profile()
}

func (m *Manager) MemoryService() *adkstore.MemoryService {
	return m.memory
}

func (m *Manager) ArtifactService() *adkstore.ArtifactService {
	return m.artifacts
}

func (m *Manager) ListPendingApprovals() []policy.PendingApproval {
	return m.broker.ListPending()
}

func (m *Manager) DecideApproval(ctx context.Context, approvalID, decision, reason, decidedBy string) (policy.ApprovalResolution, error) {
	return m.broker.Decide(ctx, approvalID, decision, reason, decidedBy)
}

func (m *Manager) GetRun(runID string) (RunRecord, error) {
	m.mu.RLock()
	e, ok := m.runs[runID]
	m.mu.RUnlock()
	if !ok {
		return RunRecord{}, store.ErrNotFound
	}
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.rec, nil
}

func (m *Manager) CancelRun(runID string) (RunRecord, error) {
	m.mu.RLock()
	e, ok := m.runs[runID]
	m.mu.RUnlock()
	if !ok {
		return RunRecord{}, store.ErrNotFound
	}
	e.cancel()
	e.mu.Lock()
	if e.rec.Status == RunStatusRunning || e.rec.Status == RunStatusWaitingApproval {
		e.rec.Status = RunStatusCancelled
		e.rec.FinishedAtNS = time.Now().UnixNano()
	}
	rec := e.rec
	e.mu.Unlock()
	return rec, nil
}

func (m *Manager) StartRun(ctx context.Context, params StartRunParams) (RunRecord, error) {
	if strings.TrimSpace(params.Prompt) == "" {
		return RunRecord{}, errors.New("prompt is required")
	}
	agentName := strings.TrimSpace(params.AgentName)
	if agentName == "" {
		agentName = defaultAppName
	}
	ws := strings.TrimSpace(params.WorkspaceRoot)
	if ws == "" {
		ws, _ = os.Getwd()
	}
	modelAlias := strings.TrimSpace(params.Model)
	if modelAlias == "" {
		if len(m.cfg.Routes) > 0 {
			modelAlias = "aid/" + m.cfg.Routes[0].Alias
		} else {
			modelAlias = "aid/local-gpu/auto"
		}
	}
	policyProfile := strings.TrimSpace(params.PolicyProfile)
	if policyProfile == "" {
		policyProfile = "default-strict"
	}

	sessionID := strings.TrimSpace(params.SessionID)
	if sessionID == "" {
		cr, err := m.sessions.Create(ctx, &session.CreateRequest{
			AppName: agentName,
			UserID:  defaultUserID,
			State: map[string]any{
				"workspace_root": ws,
				"policy_profile": policyProfile,
			},
		})
		if err != nil {
			return RunRecord{}, err
		}
		sessionID = cr.Session.ID()
	} else {
		if rec, err := m.store.GetSession(ctx, sessionID); err == nil {
			if params.WorkspaceRoot == "" && rec.WorkspaceRoot != "" {
				ws = rec.WorkspaceRoot
			}
		} else if errors.Is(err, store.ErrNotFound) {
			if _, cerr := m.sessions.Create(ctx, &session.CreateRequest{
				AppName:   agentName,
				UserID:    defaultUserID,
				SessionID: sessionID,
				State: map[string]any{
					"workspace_root": ws,
					"policy_profile": policyProfile,
				},
			}); cerr != nil {
				return RunRecord{}, cerr
			}
		} else {
			return RunRecord{}, err
		}
	}

	runID := newRunID()
	runCtx, cancel := context.WithCancel(context.Background())
	entry := &runEntry{
		rec: RunRecord{
			RunID:       runID,
			SessionID:   sessionID,
			Status:      RunStatusRunning,
			Model:       modelAlias,
			Prompt:      params.Prompt,
			CreatedAtNS: time.Now().UnixNano(),
		},
		cancel: cancel,
	}
	m.mu.Lock()
	m.runs[runID] = entry
	m.mu.Unlock()

	if m.pub != nil {
		m.pub.PublishEvent("run.started", "", sessionID, runID, map[string]any{
			"run_id":     runID,
			"session_id": sessionID,
			"model":      modelAlias,
			"prompt":     params.Prompt,
		})
	}

	go m.executeRun(runCtx, entry, agentName, ws, params.Prompt, modelAlias)
	return entry.rec, nil
}

func (m *Manager) executeRun(ctx context.Context, entry *runEntry, agentName, workspace, prompt, modelAlias string) {
	defer entry.cancel()

	setStatus := func(st RunStatus, errMsg string) {
		entry.mu.Lock()
		if entry.rec.Status != RunStatusCancelled {
			entry.rec.Status = st
			if errMsg != "" {
				entry.rec.Error = errMsg
			}
			if st == RunStatusCompleted || st == RunStatusFailed || st == RunStatusCancelled {
				entry.rec.FinishedAtNS = time.Now().UnixNano()
			}
		}
		entry.mu.Unlock()
	}

	builtInTools, err := tools.BuildWorkspaceTools(tools.PackOptions{
		WorkspaceRoot:   workspace,
		Sandbox:         m.sandbox,
		ArtifactService: m.artifacts,
		MemoryService:   m.memory,
		Scanner:         m.scanner,
		AppName:         agentName,
		UserID:          defaultUserID,
		SessionID:       entry.rec.SessionID,
	})
	if err != nil {
		setStatus(RunStatusFailed, err.Error())
		m.emitFailure(entry.rec.SessionID, entry.rec.RunID, err.Error())
		return
	}

	mcpSets, err := tools.BuildMCPToolsets(m.cfg.MCPServers)
	if err != nil {
		setStatus(RunStatusFailed, err.Error())
		m.emitFailure(entry.rec.SessionID, entry.rec.RunID, err.Error())
		return
	}
	allToolsets := append(mcpSets, m.extraToolsets...)

	polPlugin, err := policy.NewPlugin(
		m.policyEngine,
		m.broker,
		entry.rec.SessionID,
		entry.rec.RunID,
		func(st string) { setStatus(RunStatus(st), "") },
		policy.PluginOffloadConfig{
			Artifacts: m.artifacts,
			AppName:   agentName,
			UserID:    defaultUserID,
		},
	)
	if err != nil {
		setStatus(RunStatusFailed, err.Error())
		m.emitFailure(entry.rec.SessionID, entry.rec.RunID, err.Error())
		return
	}

	modelLLM := m.modelFactory(modelAlias, entry.rec.SessionID)
	ag, err := llmagent.New(llmagent.Config{
		Name:        agentName,
		Description: "aid workspace engineering agent",
		Instruction: "You are aid, a concise engineering assistant working strictly inside the configured workspace.",
		Model:       modelLLM,
		Tools:       builtInTools,
		Toolsets:    allToolsets,
	})
	if err != nil {
		setStatus(RunStatusFailed, err.Error())
		m.emitFailure(entry.rec.SessionID, entry.rec.RunID, err.Error())
		return
	}

	compCfg := buildWatermarkedCompaction(ctx, m.gw, m.scanner, m.pub, modelLLM, modelAlias, entry.rec.SessionID, entry.rec.RunID, m.compactionNCtxOverride)
	r, err := runner.New(runner.Config{
		AppName:           agentName,
		Agent:             ag,
		SessionService:    m.sessions,
		ArtifactService:   m.artifacts,
		MemoryService:     m.memory,
		Compaction:        compCfg,
		AutoCreateSession: true,
		PluginConfig: runner.PluginConfig{
			Plugins: []*plugin.Plugin{polPlugin},
		},
	})
	if err != nil {
		setStatus(RunStatusFailed, err.Error())
		m.emitFailure(entry.rec.SessionID, entry.rec.RunID, err.Error())
		return
	}

	userMsg := &genai.Content{
		Role:  genai.RoleUser,
		Parts: []*genai.Part{{Text: prompt}},
	}

	var respBuf, thinkBuf strings.Builder
	var streamedTextInTurn, streamedThinkInTurn bool
	for ev, err := range r.Run(ctx, defaultUserID, entry.rec.SessionID, userMsg, agent.RunConfig{
		StreamingMode: agent.StreamingModeSSE,
	}) {
		if err != nil {
			if errors.Is(ctx.Err(), context.Canceled) {
				setStatus(RunStatusCancelled, "")
			} else {
				setStatus(RunStatusFailed, err.Error())
				m.emitFailure(entry.rec.SessionID, entry.rec.RunID, err.Error())
			}
			return
		}
		if ev == nil || ev.Content == nil {
			continue
		}
		for _, p := range ev.Content.Parts {
			if p == nil || p.Text == "" {
				continue
			}
			if p.Thought {
				if !ev.Partial && streamedThinkInTurn {
					continue
				}
				if ev.Partial {
					streamedThinkInTurn = true
				}
				thinkBuf.WriteString(p.Text)
				entry.mu.Lock()
				entry.rec.ThinkingText = thinkBuf.String()
				entry.mu.Unlock()
				if m.pub != nil {
					m.pub.PublishEvent("run.thinking", "", entry.rec.SessionID, entry.rec.RunID, map[string]any{
						"run_id": entry.rec.RunID,
						"delta":  p.Text,
					})
				}
			} else {
				if !ev.Partial && streamedTextInTurn {
					continue
				}
				if ev.Partial {
					streamedTextInTurn = true
				}
				respBuf.WriteString(p.Text)
				entry.mu.Lock()
				entry.rec.ResponseText = respBuf.String()
				entry.mu.Unlock()
				if m.pub != nil {
					m.pub.PublishEvent("run.token", "", entry.rec.SessionID, entry.rec.RunID, map[string]any{
						"run_id": entry.rec.RunID,
						"delta":  p.Text,
					})
				}
			}
		}
		if !ev.Partial {
			streamedTextInTurn = false
			streamedThinkInTurn = false
		}
	}

	setStatus(RunStatusCompleted, "")
	if m.memory != nil {
		if got, gerr := m.sessions.Get(context.Background(), &session.GetRequest{
			AppName:   agentName,
			UserID:    defaultUserID,
			SessionID: entry.rec.SessionID,
		}); gerr == nil {
			_ = m.memory.AddSessionToMemory(context.Background(), got.Session)
		}
	}
	if m.pub != nil {
		m.pub.PublishEvent("run.completed", "", entry.rec.SessionID, entry.rec.RunID, map[string]any{
			"run_id":        entry.rec.RunID,
			"session_id":    entry.rec.SessionID,
			"response_text": respBuf.String(),
			"thinking_text": thinkBuf.String(),
		})
	}
}

func (m *Manager) emitFailure(sessionID, runID, msg string) {
	if m.pub != nil {
		m.pub.PublishEvent("run.failed", "", sessionID, runID, map[string]any{
			"run_id": runID,
			"error":  msg,
		})
	}
}

func newRunID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "run_" + hex.EncodeToString(b[:])
}
