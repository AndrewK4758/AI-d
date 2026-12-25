package policy

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/ak/aid/backend/internal/gateway/guard"
	"github.com/ak/aid/backend/internal/runtime/tools"
	"github.com/ak/aid/backend/internal/store"
	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/artifact"
	"google.golang.org/adk/v2/plugin"
	"google.golang.org/adk/v2/tool"
)

type EventPublisher interface {
	PublishEvent(topic, traceID, sessionID, runID string, payload map[string]any)
}

type PendingApproval struct {
	ApprovalID     string `json:"approval_id"`
	SessionID      string `json:"session_id"`
	RunID          string `json:"run_id,omitempty"`
	ToolName       string `json:"tool_name"`
	CapabilityTier Tier   `json:"capability_tier"`
	ArgsSummary    string `json:"args_summary"`
	DiffPreview    string `json:"diff_preview,omitempty"`
	SandboxProfile string `json:"sandbox_profile"`
	Status         string `json:"status"`
	CreatedAtNS    int64  `json:"created_at_ns"`
	ExpiresAtNS    int64  `json:"expires_at_ns"`
}

type ApprovalResolution struct {
	ApprovalID  string `json:"approval_id"`
	Decision    string `json:"decision"` // approve_once | approve_session | deny | timeout
	Reason      string `json:"reason"`
	DecidedAtNS int64  `json:"decided_at_ns"`
}

type pendingWaiter struct {
	approval PendingApproval
	ch       chan ApprovalResolution
}

// ApprovalBroker coordinates asynchronous HITL approval pause/resume across
// ADK BeforeToolCallback goroutines, SQLite audit logs, and TUI/REST clients.
type ApprovalBroker struct {
	store          store.Store
	scanner        *guard.Scanner
	pub            EventPublisher
	sandboxProfile string
	timeout        time.Duration

	mu      sync.Mutex
	pending map[string]*pendingWaiter
	grants  map[string]map[string]map[Tier]bool // sessionID -> toolName -> tier -> granted
}

func NewApprovalBroker(st store.Store, scanner *guard.Scanner, pub EventPublisher, sandboxProfile string, timeout time.Duration) *ApprovalBroker {
	if sandboxProfile == "" {
		sandboxProfile = "bwrap:strict:no-net"
	}
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	return &ApprovalBroker{
		store:          st,
		scanner:        scanner,
		pub:            pub,
		sandboxProfile: sandboxProfile,
		timeout:        timeout,
		pending:        make(map[string]*pendingWaiter),
		grants:         make(map[string]map[string]map[Tier]bool),
	}
}

func (b *ApprovalBroker) ListPending() []PendingApproval {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]PendingApproval, 0, len(b.pending))
	for _, pw := range b.pending {
		out = append(out, pw.approval)
	}
	return out
}

func (b *ApprovalBroker) HasSessionGrant(sessionID, toolName string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if m, ok := b.grants[sessionID]; ok {
		for _, granted := range m[toolName] {
			if granted {
				return true
			}
		}
	}
	return false
}

// HasSessionGrantForTier checks whether sessionID holds a session-scoped grant
// specifically for (toolName, tier), preventing cross-tier escalation.
func (b *ApprovalBroker) HasSessionGrantForTier(sessionID, toolName string, tier Tier) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if m, ok := b.grants[sessionID]; ok {
		return m[toolName][tier]
	}
	return false
}

func (b *ApprovalBroker) Decide(ctx context.Context, approvalID, decision, reason, decidedBy string) (ApprovalResolution, error) {
	if decision != "approve_once" && decision != "approve_session" && decision != "deny" {
		return ApprovalResolution{}, fmt.Errorf("invalid decision %q", decision)
	}
	b.mu.Lock()
	pw, ok := b.pending[approvalID]
	if !ok {
		b.mu.Unlock()
		return ApprovalResolution{}, store.ErrNotFound
	}
	delete(b.pending, approvalID)
	if decision == "approve_session" {
		if b.grants[pw.approval.SessionID] == nil {
			b.grants[pw.approval.SessionID] = make(map[string]map[Tier]bool)
		}
		if b.grants[pw.approval.SessionID][pw.approval.ToolName] == nil {
			b.grants[pw.approval.SessionID][pw.approval.ToolName] = make(map[Tier]bool)
		}
		b.grants[pw.approval.SessionID][pw.approval.ToolName][pw.approval.CapabilityTier] = true
	}
	b.mu.Unlock()

	now := time.Now().UnixNano()
	if b.store != nil {
		_ = b.store.UpdateApprovalAudit(ctx, approvalID, decision, decidedBy, reason, now)
	}
	res := ApprovalResolution{
		ApprovalID:  approvalID,
		Decision:    decision,
		Reason:      reason,
		DecidedAtNS: now,
	}
	if b.pub != nil {
		b.pub.PublishEvent("run.approval.resolved", "", pw.approval.SessionID, pw.approval.RunID, map[string]any{
			"approval_id": approvalID,
			"decision":    decision,
			"reason":      reason,
		})
	}
	pw.ch <- res
	close(pw.ch)
	return res, nil
}

func (b *ApprovalBroker) cancelMatching(ctx context.Context, match func(*pendingWaiter) bool, clearSessionID, reason string) {
	b.mu.Lock()
	var waiters []*pendingWaiter
	for id, pw := range b.pending {
		if match(pw) {
			waiters = append(waiters, pw)
			delete(b.pending, id)
		}
	}
	if clearSessionID != "" {
		delete(b.grants, clearSessionID)
	}
	b.mu.Unlock()

	if len(waiters) == 0 {
		return
	}
	now := time.Now().UnixNano()
	for _, pw := range waiters {
		if b.store != nil {
			_ = b.store.UpdateApprovalAudit(ctx, pw.approval.ApprovalID, "deny", "system", reason, now)
		}
		if b.pub != nil {
			b.pub.PublishEvent("run.approval.resolved", "", pw.approval.SessionID, pw.approval.RunID, map[string]any{
				"approval_id": pw.approval.ApprovalID,
				"decision":    "deny",
				"reason":      reason,
			})
		}
		res := ApprovalResolution{
			ApprovalID:  pw.approval.ApprovalID,
			Decision:    "deny",
			Reason:      reason,
			DecidedAtNS: now,
		}
		select {
		case pw.ch <- res:
		default:
		}
		close(pw.ch)
	}
}

// CancelSession denies and unblocks any pending approval waiters for sessionID
// and drops session-scoped tool grants.
func (b *ApprovalBroker) CancelSession(ctx context.Context, sessionID, reason string) {
	b.cancelMatching(ctx, func(pw *pendingWaiter) bool {
		return pw.approval.SessionID == sessionID
	}, sessionID, reason)
}

// CancelRun denies and unblocks any pending approval waiters for runID without
// removing session-scoped tool grants.
func (b *ApprovalBroker) CancelRun(ctx context.Context, runID, reason string) {
	b.cancelMatching(ctx, func(pw *pendingWaiter) bool {
		return pw.approval.RunID == runID
	}, "", reason)
}

func (b *ApprovalBroker) RequestAndWait(ctx context.Context, sessionID, runID, toolName string, tier Tier, args map[string]any) (ApprovalResolution, error) {
	if b.HasSessionGrantForTier(sessionID, toolName, tier) {
		return ApprovalResolution{Decision: "approve_session", DecidedAtNS: time.Now().UnixNano()}, nil
	}

	argsSummary, diffPreview := b.summarizeArgs(toolName, args)
	id := newApprovalID()
	now := time.Now()
	pa := PendingApproval{
		ApprovalID:     id,
		SessionID:      sessionID,
		RunID:          runID,
		ToolName:       toolName,
		CapabilityTier: tier,
		ArgsSummary:    argsSummary,
		DiffPreview:    diffPreview,
		SandboxProfile: b.sandboxProfile,
		Status:         "pending",
		CreatedAtNS:    now.UnixNano(),
		ExpiresAtNS:    now.Add(b.timeout).UnixNano(),
	}

	if b.store != nil {
		_ = b.store.InsertApprovalAudit(ctx, store.ApprovalAuditRecord{
			ApprovalID:     id,
			SessionID:      sessionID,
			ToolName:       toolName,
			CapabilityTier: string(tier),
			ArgsSummary:    argsSummary,
			Decision:       "pending",
			DecidedBy:      "pending",
			CreatedAtNS:    pa.CreatedAtNS,
		})
	}

	pw := &pendingWaiter{approval: pa, ch: make(chan ApprovalResolution, 1)}
	b.mu.Lock()
	b.pending[id] = pw
	b.mu.Unlock()

	if b.pub != nil {
		b.pub.PublishEvent("run.approval.required", "", sessionID, runID, map[string]any{
			"approval_id":     pa.ApprovalID,
			"session_id":      pa.SessionID,
			"run_id":          pa.RunID,
			"tool_name":       pa.ToolName,
			"capability_tier": string(pa.CapabilityTier),
			"args_summary":    pa.ArgsSummary,
			"diff_preview":    pa.DiffPreview,
			"sandbox_profile": pa.SandboxProfile,
			"status":          pa.Status,
			"created_at_ns":   pa.CreatedAtNS,
			"expires_at_ns":   pa.ExpiresAtNS,
		})
	}

	waitCtx, cancel := context.WithTimeout(ctx, b.timeout)
	defer cancel()

	select {
	case res := <-pw.ch:
		return res, nil
	case <-waitCtx.Done():
		b.mu.Lock()
		delete(b.pending, id)
		b.mu.Unlock()
		reason := "cancelled"
		if errors.Is(waitCtx.Err(), context.DeadlineExceeded) {
			reason = "approval timed out"
		}
		if b.store != nil {
			_ = b.store.UpdateApprovalAudit(context.Background(), id, "timeout", "policy", reason, time.Now().UnixNano())
		}
		return ApprovalResolution{ApprovalID: id, Decision: "timeout", Reason: reason, DecidedAtNS: time.Now().UnixNano()}, nil
	}
}

func (b *ApprovalBroker) summarizeArgs(toolName string, args map[string]any) (string, string) {
	raw, _ := json.Marshal(args)
	text := string(raw)
	if b.scanner != nil {
		if scrubbed, _, err := b.scanner.ScrubBytes(raw); err == nil {
			text = string(scrubbed)
		} else {
			text = "[scrubber error - redacted]"
		}
	}
	var diff string
	if toolName == "fs_edit" || toolName == "fs.edit" {
		p, _ := args["path"].(string)
		oldT, _ := args["old_text"].(string)
		newT, _ := args["new_text"].(string)
		diffRaw := fmt.Sprintf("--- a/%s\n+++ b/%s\n- %s\n+ %s", p, p, oldT, newT)
		if b.scanner != nil {
			if sd, _, err := b.scanner.ScrubBytes([]byte(diffRaw)); err == nil {
				diff = string(sd)
			}
		} else {
			diff = diffRaw
		}
	}
	if len(text) > 1000 {
		text = text[:1000] + "..."
	}
	return text, diff
}

// PluginOffloadConfig optionally configures automatic >8 KiB artifact offloading
// and per-call network grant issuance for built-in and MCP tools.
type PluginOffloadConfig struct {
	Artifacts     artifact.Service
	AppName       string
	UserID        string
	NetworkGrants *tools.NetworkGrantStore
}

// NewPlugin creates the unified ADK v2 plugin enforcing capability-tier policy
// and HITL approvals across all built-in and MCP tools.
func NewPlugin(engine *Engine, broker *ApprovalBroker, sessionID, runID string, onStateChange func(status string), offload ...PluginOffloadConfig) (*plugin.Plugin, error) {
	var offCfg *PluginOffloadConfig
	if len(offload) > 0 && (offload[0].Artifacts != nil || offload[0].NetworkGrants != nil) {
		c := offload[0]
		offCfg = &c
	}
	grantIfNetwork := func(ctx agent.Context, tier Tier) (map[string]any, error) {
		if tier != TierNetwork || offCfg == nil || offCfg.NetworkGrants == nil {
			return nil, nil
		}
		if ctx == nil || !offCfg.NetworkGrants.Grant(ctx.FunctionCallID()) {
			return map[string]any{"denied": true, "error": "network_grant_failed", "reason": "missing function call ID for network grant (fail closed)"}, nil
		}
		return nil, nil
	}
	return plugin.New(plugin.Config{
		Name: "aid-policy",
		BeforeToolCallback: func(ctx agent.Context, t tool.Tool, args map[string]any) (map[string]any, error) {
			name := t.Name()
			dec := engine.ClassifyToolCall(name, args)
			if broker != nil && broker.pub != nil {
				argsPreview, _ := broker.summarizeArgs(name, args)
				broker.pub.PublishEvent("run.tool.called", "", sessionID, runID, map[string]any{
					"tool_name":       name,
					"capability_tier": string(dec.Tier),
					"args_summary":    argsPreview,
				})
			}

			switch dec.Action {
			case ActionAllow:
				return grantIfNetwork(ctx, dec.Tier)
			case ActionDeny:
				if broker != nil && broker.store != nil {
					argsSummary, _ := broker.summarizeArgs(name, args)
					now := time.Now().UnixNano()
					_ = broker.store.InsertApprovalAudit(ctx, store.ApprovalAuditRecord{
						ApprovalID:     newApprovalID(),
						SessionID:      sessionID,
						ToolName:       name,
						CapabilityTier: string(dec.Tier),
						ArgsSummary:    argsSummary,
						Decision:       "deny",
						DecidedBy:      "policy",
						Reason:         dec.Reason,
						CreatedAtNS:    now,
						DecidedAtNS:    now,
					})
				}
				return map[string]any{"denied": true, "error": "policy_denied", "reason": dec.Reason}, nil
			case ActionAskUser:
				if broker == nil {
					return map[string]any{"denied": true, "error": "approval_broker_unavailable"}, nil
				}
				if onStateChange != nil {
					onStateChange("waiting_approval")
				}
				res, err := broker.RequestAndWait(ctx, sessionID, runID, name, dec.Tier, args)
				if onStateChange != nil {
					onStateChange("running")
				}
				if err != nil {
					return map[string]any{"denied": true, "error": err.Error()}, nil
				}
				if res.Decision == "approve_once" || res.Decision == "approve_session" {
					return grantIfNetwork(ctx, dec.Tier)
				}
				reason := res.Reason
				if strings.TrimSpace(reason) == "" {
					reason = "denied by operator"
				}
				return map[string]any{"denied": true, "error": "operator_denied", "reason": reason}, nil
			default:
				return map[string]any{"denied": true, "error": "unknown_policy_action"}, nil
			}
		},
		AfterToolCallback: func(ctx agent.Context, t tool.Tool, _, result map[string]any, toolErr error) (map[string]any, error) {
			if offCfg != nil && offCfg.NetworkGrants != nil && ctx != nil {
				offCfg.NetworkGrants.Revoke(ctx.FunctionCallID())
			}
			var replacement map[string]any
			if toolErr == nil && offCfg != nil && offCfg.Artifacts != nil && result != nil {
				rawRes, err := json.Marshal(result)
				if err == nil && len(rawRes) > tools.OffloadThresholdBytes {
					var sc *guard.Scanner
					if broker != nil {
						sc = broker.scanner
					}
					preview, artFile, offloaded, oerr := tools.OffloadIfOversized(ctx, offCfg.Artifacts, sc, offCfg.AppName, offCfg.UserID, sessionID, t.Name(), string(rawRes))
					if oerr == nil && offloaded {
						replacement = map[string]any{
							"offloaded":   true,
							"artifact_id": artFile,
							"preview":     preview,
						}
						result = replacement
					}
				}
			}
			if broker != nil && broker.pub != nil {
				status := "ok"
				if toolErr != nil {
					status = "error"
				} else if denied, _ := result["denied"].(bool); denied {
					status = "denied"
				}
				raw, _ := json.Marshal(result)
				summary := string(raw)
				if len(summary) > 1000 {
					summary = summary[:1000] + "..."
				}
				broker.pub.PublishEvent("run.tool.result", "", sessionID, runID, map[string]any{
					"tool_name": t.Name(),
					"status":    status,
					"summary":   summary,
				})
			}
			return replacement, nil
		},
	})
}

func newApprovalID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "apr_" + hex.EncodeToString(b[:])
}
