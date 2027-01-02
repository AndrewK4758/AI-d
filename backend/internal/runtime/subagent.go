package runtime

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/ak/aid/backend/internal/config"
	"github.com/ak/aid/backend/internal/runtime/policy"
	"github.com/ak/aid/backend/internal/runtime/sandbox"
	"github.com/ak/aid/backend/internal/runtime/tools"
	"github.com/ak/aid/backend/internal/store"
	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/agent/llmagent"
	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/plugin"
	"google.golang.org/adk/v2/runner"
	"google.golang.org/adk/v2/tool"
	"google.golang.org/adk/v2/tool/functiontool"
	"google.golang.org/genai"
)

const DefaultMaxDelegationDepth = 3

var (
	ErrMaxDelegationDepth = errors.New("subagent delegation depth limit exceeded")
	ErrWorkspaceEscape    = errors.New("subagent workspace or context directory escapes parent scope")
	ErrTierEscalation     = errors.New("subagent requested capability tier not granted to parent")
	ErrNetworkEscalation  = errors.New("subagent requested network access not granted to parent")
	ErrBudgetEscalation   = errors.New("subagent requested budget exceeds remaining parent budget")
	ErrBudgetExhausted    = errors.New("budget exhausted")
	ErrPolicyEscalation   = errors.New("subagent policy profile is more permissive than parent")
)

// BudgetTrackerSnapshot summarizes a BudgetTracker's current state.
type BudgetTrackerSnapshot struct {
	SpentUSD       float64
	ReservedUSD    float64
	MaxUSD         float64
	SpentTokens    int64
	ReservedTokens int64
	MaxTokens      int64
}

// BudgetTracker enforces atomic, hierarchical USD and token non-amplification across
// concurrent parent and sibling subagent runs.
type BudgetTracker struct {
	mu                       sync.Mutex
	maxUSD                   float64
	maxTokens                int64
	spentUSD                 float64
	spentTokens              int64
	reservedUSD              float64
	reservedTokens           int64
	parent                   *BudgetTracker
	reservedFromParentUSD    float64
	reservedFromParentTokens int64
	released                 bool
}

// NewBudgetTracker constructs a root BudgetTracker (0 means unlimited for that dimension).
func NewBudgetTracker(maxUSD float64, maxTokens int64) (*BudgetTracker, error) {
	if maxUSD < 0 || maxTokens < 0 {
		return nil, fmt.Errorf("%w: negative budget limit", ErrBudgetEscalation)
	}
	return &BudgetTracker{maxUSD: maxUSD, maxTokens: maxTokens}, nil
}

// ReserveChild atomically carves a child budget out of the parent's unspent, unreserved
// pool. Requesting 0 inherits the full remaining available budget for bounded parents.
func (b *BudgetTracker) ReserveChild(reqUSD float64, reqTokens int64) (*BudgetTracker, error) {
	if b == nil {
		return NewBudgetTracker(reqUSD, reqTokens)
	}
	if reqUSD < 0 || reqTokens < 0 {
		return nil, fmt.Errorf("%w: negative child budget", ErrBudgetEscalation)
	}
	b.mu.Lock()
	defer b.mu.Unlock()

	var childMaxUSD, resUSD float64
	if b.maxUSD > 0 {
		availUSD := b.maxUSD - b.spentUSD - b.reservedUSD
		if availUSD <= 0 {
			return nil, fmt.Errorf("%w: no USD budget remaining", ErrBudgetExhausted)
		}
		if reqUSD > availUSD {
			return nil, fmt.Errorf("%w: requested $%.4f > available $%.4f", ErrBudgetEscalation, reqUSD, availUSD)
		}
		if reqUSD == 0 {
			childMaxUSD = availUSD
		} else {
			childMaxUSD = reqUSD
		}
		resUSD = childMaxUSD
	} else {
		childMaxUSD = reqUSD
	}

	var childMaxTok, resTok int64
	if b.maxTokens > 0 {
		availTok := b.maxTokens - b.spentTokens - b.reservedTokens
		if availTok <= 0 {
			return nil, fmt.Errorf("%w: no token budget remaining", ErrBudgetExhausted)
		}
		if reqTokens > availTok {
			return nil, fmt.Errorf("%w: requested %d tokens > available %d", ErrBudgetEscalation, reqTokens, availTok)
		}
		if reqTokens == 0 {
			childMaxTok = availTok
		} else {
			childMaxTok = reqTokens
		}
		resTok = childMaxTok
	} else {
		childMaxTok = reqTokens
	}

	b.reservedUSD += resUSD
	b.reservedTokens += resTok
	return &BudgetTracker{
		maxUSD:                   childMaxUSD,
		maxTokens:                childMaxTok,
		parent:                   b,
		reservedFromParentUSD:    resUSD,
		reservedFromParentTokens: resTok,
	}, nil
}

// CheckAvailable returns ErrBudgetExhausted if no USD or token capacity remains.
func (b *BudgetTracker) CheckAvailable() error {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.maxUSD > 0 && b.maxUSD-b.spentUSD-b.reservedUSD <= 0 {
		return fmt.Errorf("%w: USD limit $%.4f reached", ErrBudgetExhausted, b.maxUSD)
	}
	if b.maxTokens > 0 && b.maxTokens-b.spentTokens-b.reservedTokens <= 0 {
		return fmt.Errorf("%w: token limit %d reached", ErrBudgetExhausted, b.maxTokens)
	}
	return nil
}

// Charge records actual USD and token usage on this tracker and returns
// ErrBudgetExhausted once a bounded limit is reached or exceeded.
func (b *BudgetTracker) Charge(deltaUSD float64, deltaTokens int64) error {
	if b == nil {
		return nil
	}
	if deltaUSD < 0 || deltaTokens < 0 {
		return errors.New("negative budget charge rejected")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.spentUSD += deltaUSD
	b.spentTokens += deltaTokens
	if b.maxUSD > 0 && b.spentUSD >= b.maxUSD {
		return fmt.Errorf("%w: USD spent $%.4f reached limit $%.4f", ErrBudgetExhausted, b.spentUSD, b.maxUSD)
	}
	if b.maxTokens > 0 && b.spentTokens >= b.maxTokens {
		return fmt.Errorf("%w: tokens spent %d reached limit %d", ErrBudgetExhausted, b.spentTokens, b.maxTokens)
	}
	return nil
}

// Release settles actual child spend back to the parent and refunds any unused
// reservation. Safe to call multiple times (idempotent).
func (b *BudgetTracker) Release() {
	if b == nil {
		return
	}
	b.mu.Lock()
	if b.released {
		b.mu.Unlock()
		return
	}
	b.released = true
	parent := b.parent
	resUSD := b.reservedFromParentUSD
	resTok := b.reservedFromParentTokens
	spentUSD := b.spentUSD
	spentTok := b.spentTokens
	b.mu.Unlock()

	if parent == nil {
		return
	}
	parent.mu.Lock()
	parent.reservedUSD -= resUSD
	if parent.reservedUSD < 0 {
		parent.reservedUSD = 0
	}
	parent.reservedTokens -= resTok
	if parent.reservedTokens < 0 {
		parent.reservedTokens = 0
	}
	parent.spentUSD += spentUSD
	parent.spentTokens += spentTok
	parent.mu.Unlock()
}

// Snapshot returns a consistent copy of the tracker's counters.
func (b *BudgetTracker) Snapshot() BudgetTrackerSnapshot {
	if b == nil {
		return BudgetTrackerSnapshot{}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return BudgetTrackerSnapshot{
		SpentUSD:       b.spentUSD,
		ReservedUSD:    b.reservedUSD,
		MaxUSD:         b.maxUSD,
		SpentTokens:    b.spentTokens,
		ReservedTokens: b.reservedTokens,
		MaxTokens:      b.maxTokens,
	}
}

// AgentScope defines the capability, workspace, network, budget, and depth envelope
// held by an agent or subagent.
type AgentScope struct {
	WorkspaceRoot string
	ContextDirs   []tools.ContextDir
	AllowedTiers  map[policy.Tier]bool
	AllowNetwork  bool
	PolicyProfile string
	MaxBudgetUSD  float64
	MaxTokens     int64
	Depth         int
	MaxDepth      int
	Budget        *BudgetTracker
}

// SubagentRequest asks to spawn a monotonically narrowed child agent run.
type SubagentRequest struct {
	Name          string
	Prompt        string
	WorkspaceRoot string
	ContextDirs   []tools.ContextDir
	AllowedTiers  []policy.Tier
	AllowNetwork  bool
	MaxBudgetUSD  float64
	MaxTokens     int64
	Model         string
	PolicyProfile string
	CostReader    func(ctx context.Context, sessionID string) (float64, error)
}

func isKnownScopeTier(t policy.Tier) bool {
	switch t {
	case policy.TierReadOnly, policy.TierWorkspaceWrite, policy.TierExecShell, policy.TierNetwork, policy.TierDestructive:
		return true
	default:
		return false
	}
}

func strictCanonicalDir(raw string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return "", fmt.Errorf("%w: directory path is empty", ErrWorkspaceEscape)
	}
	abs, err := filepath.Abs(raw)
	if err != nil {
		return "", fmt.Errorf("%w: resolve %q: %w", ErrWorkspaceEscape, raw, err)
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", fmt.Errorf("%w: directory %q unavailable: %w", ErrWorkspaceEscape, raw, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%w: %q is not a directory", ErrWorkspaceEscape, raw)
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", fmt.Errorf("%w: eval symlinks %q: %w", ErrWorkspaceEscape, raw, err)
	}
	if resolved == string(filepath.Separator) {
		return "", fmt.Errorf("%w: filesystem root '/' is forbidden", ErrWorkspaceEscape)
	}
	return resolved, nil
}

func isWithinDir(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func policyProfileRank(raw string) (string, int, error) {
	p := strings.TrimSpace(strings.ToLower(raw))
	switch p {
	case "plan-readonly":
		return p, 1, nil
	case "default-strict":
		return p, 2, nil
	case "auto-edit":
		return p, 3, nil
	default:
		return "", 0, fmt.Errorf("%w: unknown policy profile %q", ErrPolicyEscalation, raw)
	}
}

// NarrowScope derives a strictly monotonic child AgentScope from parent and req.
// It fails closed on depth overflow, symlink/path escape, context-dir ro->rw widening
// (including nested read-only overlays inside parent.WorkspaceRoot), policy profile
// widening, capability-tier escalation, network escalation, and budget amplification.
func NarrowScope(parent AgentScope, req SubagentRequest, parentSpentUSD float64, parentSpentTokens int64) (AgentScope, error) {
	maxDepth := parent.MaxDepth
	if maxDepth <= 0 {
		maxDepth = DefaultMaxDelegationDepth
	}
	childDepth := parent.Depth + 1
	if childDepth > maxDepth {
		return AgentScope{}, fmt.Errorf("%w: depth %d > max %d", ErrMaxDelegationDepth, childDepth, maxDepth)
	}

	parentProfileRaw := parent.PolicyProfile
	if strings.TrimSpace(parentProfileRaw) == "" {
		parentProfileRaw = "default-strict"
	}
	parentProfile, parentRank, err := policyProfileRank(parentProfileRaw)
	if err != nil {
		return AgentScope{}, err
	}
	childProfile := parentProfile
	if strings.TrimSpace(req.PolicyProfile) != "" {
		var childRank int
		childProfile, childRank, err = policyProfileRank(req.PolicyProfile)
		if err != nil {
			return AgentScope{}, err
		}
		if childRank > parentRank {
			return AgentScope{}, fmt.Errorf("%w: requested %q > parent %q", ErrPolicyEscalation, childProfile, parentProfile)
		}
	}

	parentWS, err := strictCanonicalDir(parent.WorkspaceRoot)
	if err != nil {
		return AgentScope{}, err
	}
	childWSRaw := req.WorkspaceRoot
	if strings.TrimSpace(childWSRaw) == "" {
		childWSRaw = parentWS
	}
	childWS, err := strictCanonicalDir(childWSRaw)
	if err != nil {
		return AgentScope{}, err
	}
	if !isWithinDir(parentWS, childWS) {
		return AgentScope{}, fmt.Errorf("%w: %q is outside parent workspace %q", ErrWorkspaceEscape, childWS, parentWS)
	}

	type allowedRoot struct {
		path     string
		readOnly bool
	}
	parentRoots := make([]allowedRoot, 0, 1+len(parent.ContextDirs))
	parentRootIdx := make(map[string]int, 1+len(parent.ContextDirs))
	addParentRoot := func(p string, ro bool) {
		if idx, exists := parentRootIdx[p]; exists {
			if ro {
				parentRoots[idx].readOnly = true
			}
			return
		}
		parentRootIdx[p] = len(parentRoots)
		parentRoots = append(parentRoots, allowedRoot{path: p, readOnly: ro})
	}
	addParentRoot(parentWS, false)
	for _, d := range parent.ContextDirs {
		canon, derr := strictCanonicalDir(d.Path)
		if derr != nil {
			return AgentScope{}, derr
		}
		addParentRoot(canon, d.ReadOnly)
	}
	mostSpecificParent := func(target string) *allowedRoot {
		var best *allowedRoot
		for i := range parentRoots {
			r := &parentRoots[i]
			if !isWithinDir(r.path, target) {
				continue
			}
			if best == nil || len(r.path) > len(best.path) {
				best = r
			}
		}
		return best
	}
	if bestWS := mostSpecificParent(childWS); bestWS == nil || bestWS.readOnly {
		return AgentScope{}, fmt.Errorf("%w: child workspace %q falls inside read-only parent context directory", ErrWorkspaceEscape, childWS)
	}

	childDirs := make([]tools.ContextDir, 0, len(req.ContextDirs))
	childDirIdx := make(map[string]int, len(req.ContextDirs))
	for _, d := range req.ContextDirs {
		canon, derr := strictCanonicalDir(d.Path)
		if derr != nil {
			return AgentScope{}, derr
		}
		best := mostSpecificParent(canon)
		if best == nil {
			return AgentScope{}, fmt.Errorf("%w: context dir %q outside parent scope", ErrWorkspaceEscape, canon)
		}
		if best.readOnly && !d.ReadOnly {
			return AgentScope{}, fmt.Errorf("%w: context dir %q cannot widen read-only parent grant to read-write", ErrWorkspaceEscape, canon)
		}
		if idx, exists := childDirIdx[canon]; exists {
			if d.ReadOnly {
				childDirs[idx].ReadOnly = true
			}
			continue
		}
		childDirIdx[canon] = len(childDirs)
		childDirs = append(childDirs, tools.ContextDir{Path: canon, ReadOnly: d.ReadOnly})
	}
	// Propagate any parent read-only overlay nested inside childWS or a writable child context dir
	// so delegation can never strip a locked subtree back to read-write.
	for _, r := range parentRoots {
		if !r.readOnly {
			continue
		}
		needsLock := isWithinDir(childWS, r.path) && r.path != childWS
		if !needsLock {
			for _, cd := range childDirs {
				if !cd.ReadOnly && isWithinDir(cd.Path, r.path) && r.path != cd.Path {
					needsLock = true
					break
				}
			}
		}
		if !needsLock {
			continue
		}
		if idx, exists := childDirIdx[r.path]; exists {
			childDirs[idx].ReadOnly = true
		} else {
			childDirIdx[r.path] = len(childDirs)
			childDirs = append(childDirs, tools.ContextDir{Path: r.path, ReadOnly: true})
		}
	}

	requestedTiers := req.AllowedTiers
	if len(requestedTiers) == 0 {
		requestedTiers = []policy.Tier{policy.TierReadOnly}
	}
	childTiers := make(map[policy.Tier]bool, len(requestedTiers))
	for _, t := range requestedTiers {
		if !isKnownScopeTier(t) {
			return AgentScope{}, fmt.Errorf("%w: unknown tier %q", ErrTierEscalation, t)
		}
		if !parent.AllowedTiers[t] {
			return AgentScope{}, fmt.Errorf("%w: tier %q not in parent AllowedTiers", ErrTierEscalation, t)
		}
		childTiers[t] = true
	}

	if req.AllowNetwork && !parent.AllowNetwork {
		return AgentScope{}, fmt.Errorf("%w: parent does not allow network", ErrNetworkEscalation)
	}
	childAllowNet := parent.AllowNetwork && req.AllowNetwork
	if childTiers[policy.TierNetwork] && !childAllowNet {
		return AgentScope{}, fmt.Errorf("%w: tier network requires allow_network=true", ErrNetworkEscalation)
	}

	var childBudget *BudgetTracker
	var childMaxUSD float64
	var childMaxTok int64
	if parent.Budget != nil {
		childBudget, err = parent.Budget.ReserveChild(req.MaxBudgetUSD, req.MaxTokens)
		if err != nil {
			return AgentScope{}, err
		}
		snap := childBudget.Snapshot()
		childMaxUSD = snap.MaxUSD
		childMaxTok = snap.MaxTokens
	} else {
		if parentSpentUSD < 0 || parentSpentTokens < 0 || req.MaxBudgetUSD < 0 || req.MaxTokens < 0 {
			return AgentScope{}, fmt.Errorf("%w: negative budget value", ErrBudgetEscalation)
		}
		if parent.MaxBudgetUSD > 0 {
			remUSD := parent.MaxBudgetUSD - parentSpentUSD
			if remUSD <= 0 {
				return AgentScope{}, fmt.Errorf("%w: parent USD budget exhausted", ErrBudgetExhausted)
			}
			if req.MaxBudgetUSD > remUSD {
				return AgentScope{}, fmt.Errorf("%w: requested $%.4f > remaining $%.4f", ErrBudgetEscalation, req.MaxBudgetUSD, remUSD)
			}
			if req.MaxBudgetUSD == 0 {
				childMaxUSD = remUSD
			} else {
				childMaxUSD = req.MaxBudgetUSD
			}
		} else {
			childMaxUSD = req.MaxBudgetUSD
		}
		if parent.MaxTokens > 0 {
			remTok := parent.MaxTokens - parentSpentTokens
			if remTok <= 0 {
				return AgentScope{}, fmt.Errorf("%w: parent token budget exhausted", ErrBudgetExhausted)
			}
			if req.MaxTokens > remTok {
				return AgentScope{}, fmt.Errorf("%w: requested %d tokens > remaining %d", ErrBudgetEscalation, req.MaxTokens, remTok)
			}
			if req.MaxTokens == 0 {
				childMaxTok = remTok
			} else {
				childMaxTok = req.MaxTokens
			}
		} else {
			childMaxTok = req.MaxTokens
		}
		childBudget, err = NewBudgetTracker(childMaxUSD, childMaxTok)
		if err != nil {
			return AgentScope{}, err
		}
	}

	return AgentScope{
		WorkspaceRoot: childWS,
		ContextDirs:   childDirs,
		AllowedTiers:  childTiers,
		AllowNetwork:  childAllowNet,
		PolicyProfile: childProfile,
		MaxBudgetUSD:  childMaxUSD,
		MaxTokens:     childMaxTok,
		Depth:         childDepth,
		MaxDepth:      maxDepth,
		Budget:        childBudget,
	}, nil
}

type clampedSandbox struct {
	sandbox.Driver
	allowNetwork bool
}

func (c *clampedSandbox) Profile() string {
	p := c.Driver.Profile()
	if !c.allowNetwork && strings.HasSuffix(p, ":net") {
		return strings.TrimSuffix(p, ":net") + ":no-net"
	}
	return p
}

func (c *clampedSandbox) Exec(ctx context.Context, req sandbox.ExecRequest) (sandbox.ExecResult, error) {
	req.AllowNetwork = req.AllowNetwork && c.allowNetwork
	return c.Driver.Exec(ctx, req)
}

func deriveChildSandbox(base sandbox.Driver, allowNetwork bool) sandbox.Driver {
	if base == nil {
		return nil
	}
	switch d := base.(type) {
	case *sandbox.BwrapDriver:
		cp := *d
		cp.AllowNetwork = d.AllowNetwork && allowNetwork
		return &clampedSandbox{Driver: &cp, allowNetwork: allowNetwork}
	case *sandbox.DockerDriver:
		return &clampedSandbox{Driver: d.WithAllowNetwork(allowNetwork), allowNetwork: allowNetwork}
	default:
		return &clampedSandbox{Driver: base, allowNetwork: allowNetwork}
	}
}

// RunSubagent creates a child session linked via ParentID, enforces monotonically
// narrowed workspace/context/tier/network/budget limits, and settles actual spend
// back to parentScope.Budget when the child finishes.
func (m *Manager) RunSubagent(ctx context.Context, parentSessionID string, parentScope AgentScope, req SubagentRequest) (RunRecord, error) {
	if strings.TrimSpace(req.Prompt) == "" {
		return RunRecord{}, errors.New("subagent prompt is required")
	}
	effectiveParent := parentScope
	if strings.TrimSpace(parentSessionID) != "" {
		parentSes, serr := m.store.GetSession(ctx, strings.TrimSpace(parentSessionID))
		if serr != nil && !errors.Is(serr, store.ErrNotFound) {
			return RunRecord{}, serr
		}
		if serr == nil && strings.TrimSpace(parentSes.PolicyProfile) != "" {
			storedProf, storedRank, perr := policyProfileRank(parentSes.PolicyProfile)
			if perr != nil {
				return RunRecord{}, perr
			}
			if strings.TrimSpace(effectiveParent.PolicyProfile) == "" {
				effectiveParent.PolicyProfile = storedProf
			} else {
				scopeProf, scopeRank, sperr := policyProfileRank(effectiveParent.PolicyProfile)
				if sperr != nil {
					return RunRecord{}, sperr
				}
				if storedRank < scopeRank {
					effectiveParent.PolicyProfile = storedProf
				} else {
					effectiveParent.PolicyProfile = scopeProf
				}
			}
		}
	}
	childScope, err := NarrowScope(effectiveParent, req, 0, 0)
	if err != nil {
		return RunRecord{}, err
	}
	defer childScope.Budget.Release()

	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = "subagent"
	}
	cfg := m.Config()
	modelAlias := strings.TrimSpace(req.Model)
	if modelAlias == "" {
		if len(cfg.Routes) > 0 {
			modelAlias = "aid/" + cfg.Routes[0].Alias
		} else {
			modelAlias = "aid/local-gpu/auto"
		}
	}
	policyProfile := childScope.PolicyProfile
	if policyProfile == "" {
		policyProfile = "default-strict"
	}

	childCtxDirs := make([]store.ContextDir, 0, len(childScope.ContextDirs))
	for _, d := range childScope.ContextDirs {
		mode := "rw"
		if d.ReadOnly {
			mode = "ro"
		}
		childCtxDirs = append(childCtxDirs, store.ContextDir{Path: d.Path, Mode: mode})
	}
	var parentPtr *string
	if strings.TrimSpace(parentSessionID) != "" {
		p := strings.TrimSpace(parentSessionID)
		parentPtr = &p
	}
	childSes, err := m.store.CreateSession(ctx, store.CreateSessionParams{
		ParentID:      parentPtr,
		Title:         sessionTitleFromPrompt(req.Prompt),
		AgentName:     name,
		WorkspaceRoot: childScope.WorkspaceRoot,
		ContextDirs:   childCtxDirs,
		PolicyProfile: policyProfile,
	})
	if err != nil {
		return RunRecord{}, err
	}
	childSessionID := childSes.SessionID

	runID := newRunID()
	entry := &runEntry{
		rec: RunRecord{
			RunID:         runID,
			SessionID:     childSessionID,
			Status:        RunStatusRunning,
			PolicyProfile: policyProfile,
			Model:         modelAlias,
			Prompt:        req.Prompt,
			CreatedAtNS:   time.Now().UnixNano(),
		},
	}
	m.mu.Lock()
	m.runs[runID] = entry
	m.mu.Unlock()

	setStatus := func(st RunStatus, errMsg string) {
		entry.mu.Lock()
		entry.rec.Status = st
		if errMsg != "" {
			entry.rec.Error = errMsg
		}
		if st == RunStatusCompleted || st == RunStatusFailed || st == RunStatusCancelled {
			entry.rec.FinishedAtNS = time.Now().UnixNano()
		}
		entry.mu.Unlock()
	}

	m.mu.RLock()
	baseSandbox := m.sandbox
	m.mu.RUnlock()
	childSandbox := deriveChildSandbox(baseSandbox, childScope.AllowNetwork)
	netGrants := tools.NewNetworkGrantStore()

	var childWebSearch config.WebSearchConfig
	if cfg.WebSearch.Enabled && childScope.AllowNetwork && childScope.AllowedTiers[policy.TierNetwork] {
		childWebSearch = cfg.WebSearch
	}

	childTools, err := tools.BuildWorkspaceTools(tools.PackOptions{
		WorkspaceRoot:   childScope.WorkspaceRoot,
		ContextDirs:     childScope.ContextDirs,
		Sandbox:         childSandbox,
		NetworkGrants:   netGrants,
		ArtifactService: m.artifacts,
		MemoryService:   m.memory,
		Scanner:         m.scanner,
		AppName:         name,
		UserID:          defaultUserID,
		SessionID:       childSessionID,
		WebSearch:       childWebSearch,
	})
	if err != nil {
		setStatus(RunStatusFailed, err.Error())
		return cloneRunRecord(entry.rec), err
	}

	maxDepth := childScope.MaxDepth
	if maxDepth <= 0 {
		maxDepth = DefaultMaxDelegationDepth
	}
	if childScope.Depth < maxDepth {
		delTool, derr := BuildDelegateSubagentTool(m, childSessionID, childScope)
		if derr != nil {
			setStatus(RunStatusFailed, derr.Error())
			return cloneRunRecord(entry.rec), derr
		}
		childTools = append(childTools, delTool)
	}

	childEngine := policy.NewEngineForProfile(effectivePolicyRules(cfg), policyProfile).WithAllowedTiers(childScope.AllowedTiers)
	polPlugin, err := policy.NewPlugin(
		childEngine,
		m.broker,
		childSessionID,
		runID,
		func(st string) { setStatus(RunStatus(st), "") },
		policy.PluginOffloadConfig{
			Artifacts:     m.artifacts,
			AppName:       name,
			UserID:        defaultUserID,
			NetworkGrants: netGrants,
		},
	)
	if err != nil {
		setStatus(RunStatusFailed, err.Error())
		return cloneRunRecord(entry.rec), err
	}

	costReader := req.CostReader
	if costReader == nil && m.gw != nil {
		gw := m.gw
		costReader = func(c context.Context, sid string) (float64, error) {
			st, berr := gw.BudgetSnapshot(c, sid)
			if berr != nil {
				return 0, berr
			}
			return st.SessionUSD, nil
		}
	}
	var usdMu sync.Mutex
	var prevUSD float64
	budgetPlugin, err := plugin.New(plugin.Config{
		Name: "aid-subagent-budget",
		BeforeModelCallback: func(_ agent.Context, _ *model.LLMRequest) (*model.LLMResponse, error) {
			if berr := childScope.Budget.CheckAvailable(); berr != nil {
				return nil, berr
			}
			return nil, nil
		},
		AfterModelCallback: func(c agent.Context, resp *model.LLMResponse, llmErr error) (*model.LLMResponse, error) {
			if llmErr != nil || resp == nil || resp.Partial {
				return nil, nil
			}
			var tokDelta int64
			if resp.UsageMetadata != nil {
				if resp.UsageMetadata.TotalTokenCount > 0 {
					tokDelta = int64(resp.UsageMetadata.TotalTokenCount)
				} else {
					tokDelta = int64(resp.UsageMetadata.PromptTokenCount + resp.UsageMetadata.CandidatesTokenCount)
				}
			}
			var usdDelta float64
			if costReader != nil {
				curUSD, cerr := costReader(c, childSessionID)
				if cerr != nil {
					return nil, fmt.Errorf("read subagent budget cost: %w", cerr)
				}
				usdMu.Lock()
				if curUSD > prevUSD {
					usdDelta = curUSD - prevUSD
					prevUSD = curUSD
				}
				usdMu.Unlock()
			}
			if cerr := childScope.Budget.Charge(usdDelta, tokDelta); cerr != nil {
				return nil, cerr
			}
			return nil, nil
		},
	})
	if err != nil {
		setStatus(RunStatusFailed, err.Error())
		return cloneRunRecord(entry.rec), err
	}

	modelLLM := m.modelFactory(modelAlias, childSessionID)
	ag, err := llmagent.New(llmagent.Config{
		Name:        name,
		Description: "Scoped aid subagent",
		Instruction: buildAgentInstruction(childScope.WorkspaceRoot, childScope.ContextDirs, childWebSearch.Enabled),
		Model:       modelLLM,
		Tools:       childTools,
	})
	if err != nil {
		setStatus(RunStatusFailed, err.Error())
		return cloneRunRecord(entry.rec), err
	}

	r, err := runner.New(runner.Config{
		AppName:           name,
		Agent:             ag,
		SessionService:    m.sessions,
		ArtifactService:   m.artifacts,
		MemoryService:     m.memory,
		AutoCreateSession: true,
		PluginConfig: runner.PluginConfig{
			Plugins: []*plugin.Plugin{polPlugin, budgetPlugin},
		},
	})
	if err != nil {
		setStatus(RunStatusFailed, err.Error())
		return cloneRunRecord(entry.rec), err
	}

	msg := &genai.Content{Role: genai.RoleUser, Parts: []*genai.Part{{Text: req.Prompt}}}
	var respBuf, thinkBuf strings.Builder
	var streamedText, streamedThink bool
	for ev, rerr := range r.Run(ctx, defaultUserID, childSessionID, msg, agent.RunConfig{}) {
		if rerr != nil {
			status := RunStatusFailed
			if ctx.Err() != nil {
				status = RunStatusCancelled
			}
			setStatus(status, rerr.Error())
			m.emitFailure(childSessionID, runID, rerr.Error())
			entry.mu.RLock()
			out := cloneRunRecord(entry.rec)
			entry.mu.RUnlock()
			return out, rerr
		}
		if ev == nil || ev.Content == nil {
			continue
		}
		for _, p := range ev.Content.Parts {
			if p == nil || p.Text == "" {
				continue
			}
			if p.Thought {
				if !ev.Partial && streamedThink {
					continue
				}
				if ev.Partial {
					streamedThink = true
				}
				thinkBuf.WriteString(p.Text)
				entry.mu.Lock()
				entry.rec.ThinkingText = thinkBuf.String()
				entry.mu.Unlock()
			} else {
				if !ev.Partial && streamedText {
					continue
				}
				if ev.Partial {
					streamedText = true
				}
				respBuf.WriteString(p.Text)
				entry.mu.Lock()
				entry.rec.ResponseText = respBuf.String()
				entry.mu.Unlock()
			}
		}
		if !ev.Partial {
			streamedText = false
			streamedThink = false
		}
	}

	setStatus(RunStatusCompleted, "")
	entry.mu.RLock()
	out := cloneRunRecord(entry.rec)
	entry.mu.RUnlock()
	return out, nil
}

// DelegateSubagentArgs is the JSON schema accepted by the delegate_subagent tool.
type DelegateSubagentArgs struct {
	Name          string   `json:"name,omitempty"`
	Prompt        string   `json:"prompt"`
	WorkspaceRoot string   `json:"workspace_root,omitempty"`
	AllowedTiers  []string `json:"allowed_tiers,omitempty"`
	AllowNetwork  bool     `json:"allow_network,omitempty"`
	MaxBudgetUSD  float64  `json:"max_budget_usd,omitempty"`
	MaxTokens     int64    `json:"max_tokens,omitempty"`
	Model         string   `json:"model,omitempty"`
}

// DelegateSubagentResult is returned to the parent LLM when a subagent completes.
type DelegateSubagentResult struct {
	RunID        string `json:"run_id"`
	SessionID    string `json:"session_id"`
	Status       string `json:"status"`
	ResponseText string `json:"response_text"`
}

// BuildDelegateSubagentTool constructs the delegate_subagent function tool bound to
// parentScope so every delegated child is monotonically restricted.
func BuildDelegateSubagentTool(mgr *Manager, parentSessionID string, parentScope AgentScope) (tool.Tool, error) {
	if mgr == nil {
		return nil, errors.New("manager is required")
	}
	return functiontool.New(functiontool.Config{
		Name:        "delegate_subagent",
		Description: "Delegate a task to a child agent strictly scoped inside the parent workspace, allowed capability tiers, network flag, budget, and delegation depth.",
	}, func(ctx agent.Context, args DelegateSubagentArgs) (DelegateSubagentResult, error) {
		tiers := make([]policy.Tier, 0, len(args.AllowedTiers))
		for _, raw := range args.AllowedTiers {
			tiers = append(tiers, policy.Tier(strings.TrimSpace(raw)))
		}
		rec, err := mgr.RunSubagent(ctx, parentSessionID, parentScope, SubagentRequest{
			Name:          args.Name,
			Prompt:        args.Prompt,
			WorkspaceRoot: args.WorkspaceRoot,
			AllowedTiers:  tiers,
			AllowNetwork:  args.AllowNetwork,
			MaxBudgetUSD:  args.MaxBudgetUSD,
			MaxTokens:     args.MaxTokens,
			Model:         args.Model,
		})
		if err != nil {
			return DelegateSubagentResult{}, err
		}
		return DelegateSubagentResult{
			RunID:        rec.RunID,
			SessionID:    rec.SessionID,
			Status:       string(rec.Status),
			ResponseText: rec.ResponseText,
		}, nil
	})
}
