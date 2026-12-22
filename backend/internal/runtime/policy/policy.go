package policy

import (
	"path"
	"strings"

	"github.com/ak/aid/backend/internal/config"
)

type Tier string

const (
	TierReadOnly       Tier = "read_only"
	TierWorkspaceWrite Tier = "workspace_write"
	TierExecShell      Tier = "exec_shell"
	TierNetwork        Tier = "network"
	TierDestructive    Tier = "destructive"
	TierUnknown        Tier = "unknown"
)

type Action string

const (
	ActionAllow   Action = "allow"
	ActionAskUser Action = "ask_user"
	ActionDeny    Action = "deny"
)

type Decision struct {
	Tier   Tier
	Action Action
	Reason string
}

type Engine struct {
	rules   []config.PolicyRuleConfig
	profile string
}

func NewEngine(rules []config.PolicyRuleConfig) *Engine {
	return NewEngineForProfile(rules, "default-strict")
}

func NewEngineForProfile(rules []config.PolicyRuleConfig, profile string) *Engine {
	p := strings.TrimSpace(strings.ToLower(profile))
	if p == "" {
		p = "default-strict"
	}
	return &Engine{rules: rules, profile: p}
}

func (e *Engine) Profile() string {
	return e.profile
}

// Classify evaluates declarative policy rules first, then built-in defaults,
// and applies the active autonomy profile (default-strict, auto-edit, plan-readonly).
// Unknown or unclassified tools fail closed to TierUnknown / ActionDeny (INV-4).
func (e *Engine) Classify(toolName string) Decision {
	dec := e.baseClassify(toolName)
	switch e.profile {
	case "plan-readonly":
		if dec.Tier == TierWorkspaceWrite || dec.Tier == TierExecShell || dec.Tier == TierNetwork || dec.Tier == TierDestructive {
			return Decision{Tier: dec.Tier, Action: ActionDeny, Reason: "blocked in plan-readonly mode"}
		}
	case "auto-edit":
		if dec.Tier == TierWorkspaceWrite && dec.Action != ActionDeny {
			return Decision{Tier: dec.Tier, Action: ActionAllow, Reason: "allowed in auto-edit mode"}
		}
	}
	return dec
}

func (e *Engine) baseClassify(toolName string) Decision {
	for _, r := range e.rules {
		if matchPattern(r.ToolPattern, toolName) {
			tier := Tier(r.Tier)
			if tier == "" {
				tier = defaultTierForTool(toolName)
			}
			action := Action(r.Action)
			if action != ActionAllow && action != ActionAskUser && action != ActionDeny {
				return Decision{Tier: TierUnknown, Action: ActionDeny, Reason: "invalid policy action (fail closed)"}
			}
			return Decision{Tier: tier, Action: action, Reason: "matched policy rule " + r.ToolPattern}
		}
	}

	switch toolName {
	case "fs_read", "fs.read", "fs_glob", "fs.glob", "fs_search", "fs.search", "artifact_read", "artifact.read", "memory_search", "memory.search", "update_steps":
		return Decision{Tier: TierReadOnly, Action: ActionAllow, Reason: "built-in read-only workspace tool"}
	case "fs_edit", "fs.edit", "fs_write", "fs.write":
		return Decision{Tier: TierWorkspaceWrite, Action: ActionAskUser, Reason: "workspace modification requires approval"}
	case "shell_exec", "shell.exec":
		return Decision{Tier: TierExecShell, Action: ActionAskUser, Reason: "sandboxed shell execution requires approval"}
	default:
		return Decision{Tier: TierUnknown, Action: ActionDeny, Reason: "unclassified tool denied by default (INV-4)"}
	}
}

func defaultTierForTool(toolName string) Tier {
	switch toolName {
	case "fs_read", "fs.read", "fs_glob", "fs.glob", "fs_search", "fs.search", "artifact_read", "artifact.read", "memory_search", "memory.search", "update_steps":
		return TierReadOnly
	case "fs_edit", "fs.edit", "fs_write", "fs.write":
		return TierWorkspaceWrite
	case "shell_exec", "shell.exec":
		return TierExecShell
	default:
		return TierUnknown
	}
}

func matchPattern(pattern, name string) bool {
	if pattern == name || pattern == "*" {
		return true
	}
	if strings.HasSuffix(pattern, "*") {
		return strings.HasPrefix(name, strings.TrimSuffix(pattern, "*"))
	}
	ok, err := path.Match(pattern, name)
	return err == nil && ok
}
