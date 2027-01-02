package policy

import (
	"fmt"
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
	rules        []config.PolicyRuleConfig
	profile      string
	allowedTiers map[Tier]bool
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

// WithAllowedTiers returns a copy of Engine that denies any tool call whose
// classified tier is absent from allowed, regardless of autonomy profile.
func (e *Engine) WithAllowedTiers(allowed map[Tier]bool) *Engine {
	cp := &Engine{
		rules:        e.rules,
		profile:      e.profile,
		allowedTiers: make(map[Tier]bool, len(allowed)),
	}
	for t, ok := range allowed {
		if ok {
			cp.allowedTiers[t] = true
		}
	}
	return cp
}

func (e *Engine) Profile() string {
	return e.profile
}

// Classify evaluates declarative policy rules first, then built-in defaults,
// and applies the active autonomy profile (default-strict, auto-edit, plan-readonly).
// Unknown or unclassified tools fail closed to TierUnknown / ActionDeny (INV-4).
func (e *Engine) Classify(toolName string) Decision {
	return e.ClassifyToolCall(toolName, nil)
}

// ClassifyToolCall evaluates policy rules using both toolName and per-call arguments
// (for example shell_exec allow_network and delegate_subagent requested tiers).
func (e *Engine) ClassifyToolCall(toolName string, args map[string]any) Decision {
	dec := e.baseClassifyCall(toolName, args)
	if dec.Action == ActionDeny {
		return dec
	}
	switch e.profile {
	case "plan-readonly":
		if dec.Tier == TierWorkspaceWrite || dec.Tier == TierExecShell || dec.Tier == TierNetwork || dec.Tier == TierDestructive {
			return Decision{Tier: dec.Tier, Action: ActionDeny, Reason: "blocked in plan-readonly mode"}
		}
	case "auto-edit":
		if dec.Tier == TierWorkspaceWrite && dec.Action != ActionDeny {
			dec = Decision{Tier: dec.Tier, Action: ActionAllow, Reason: "allowed in auto-edit mode"}
		}
	}
	if e.allowedTiers != nil && !e.allowedTiers[dec.Tier] {
		return Decision{
			Tier:   dec.Tier,
			Action: ActionDeny,
			Reason: fmt.Sprintf("tier %q outside allowed scope", dec.Tier),
		}
	}
	return dec
}

func (e *Engine) baseClassifyCall(toolName string, args map[string]any) Decision {
	if toolName == "shell_exec" || toolName == "shell.exec" {
		if raw, has := args["allow_network"]; has && raw != nil {
			allowNet, ok := raw.(bool)
			if !ok {
				return Decision{Tier: TierUnknown, Action: ActionDeny, Reason: "invalid allow_network argument (expected bool, fail closed)"}
			}
			if allowNet {
				return e.classifyNetworkShell(toolName)
			}
		}
	}
	if toolName == "delegate_subagent" || toolName == "delegate.subagent" {
		return e.classifyDelegateSubagent(toolName, args)
	}
	if toolName == "web_search" || toolName == "web.search" || toolName == "web_fetch" || toolName == "web.fetch" {
		return e.classifyNetworkWeb(toolName)
	}
	return e.baseClassify(toolName)
}

func (e *Engine) classifyNetworkWeb(toolName string) Decision {
	for _, r := range e.rules {
		if !matchPattern(r.ToolPattern, toolName) {
			continue
		}
		action := Action(r.Action)
		if action != ActionAllow && action != ActionAskUser && action != ActionDeny {
			return Decision{Tier: TierUnknown, Action: ActionDeny, Reason: "invalid policy action (fail closed)"}
		}
		if action == ActionDeny {
			return Decision{Tier: TierNetwork, Action: ActionDeny, Reason: "matched policy rule " + r.ToolPattern}
		}
		// Only empty-tier or explicit tier="network" rules may allow/govern web tools.
		ruleTier := Tier(strings.TrimSpace(r.Tier))
		if ruleTier != "" && ruleTier != TierNetwork {
			continue
		}
		return Decision{Tier: TierNetwork, Action: action, Reason: "matched network policy rule " + r.ToolPattern}
	}
	return Decision{Tier: TierNetwork, Action: ActionAskUser, Reason: "web access requires network approval"}
}

func (e *Engine) classifyNetworkShell(toolName string) Decision {
	for _, r := range e.rules {
		if !matchPattern(r.ToolPattern, toolName) {
			continue
		}
		// Only explicit tier="network" rules may govern network-enabled shell calls.
		if Tier(strings.TrimSpace(r.Tier)) != TierNetwork {
			continue
		}
		action := Action(r.Action)
		if action != ActionAllow && action != ActionAskUser && action != ActionDeny {
			return Decision{Tier: TierUnknown, Action: ActionDeny, Reason: "invalid policy action (fail closed)"}
		}
		return Decision{Tier: TierNetwork, Action: action, Reason: "matched network policy rule " + r.ToolPattern}
	}
	return Decision{Tier: TierNetwork, Action: ActionAskUser, Reason: "network-enabled shell execution requires approval"}
}

func tierRank(t Tier) int {
	switch t {
	case TierReadOnly:
		return 1
	case TierWorkspaceWrite:
		return 2
	case TierExecShell:
		return 3
	case TierNetwork:
		return 4
	case TierDestructive:
		return 5
	default:
		return 0
	}
}

func parseKnownTier(raw string) (Tier, bool) {
	t := Tier(strings.TrimSpace(raw))
	if tierRank(t) == 0 {
		return TierUnknown, false
	}
	return t, true
}

func (e *Engine) classifyDelegateSubagent(toolName string, args map[string]any) Decision {
	highest := TierReadOnly
	if rawTiers, has := args["allowed_tiers"]; has && rawTiers != nil {
		var tierStrings []string
		switch v := rawTiers.(type) {
		case []any:
			for _, elem := range v {
				s, ok := elem.(string)
				if !ok {
					return Decision{Tier: TierUnknown, Action: ActionDeny, Reason: "invalid allowed_tiers element (expected string, fail closed)"}
				}
				tierStrings = append(tierStrings, s)
			}
		case []string:
			tierStrings = append(tierStrings, v...)
		case []Tier:
			for _, t := range v {
				tierStrings = append(tierStrings, string(t))
			}
		default:
			return Decision{Tier: TierUnknown, Action: ActionDeny, Reason: "invalid allowed_tiers argument (expected string list, fail closed)"}
		}
		for _, s := range tierStrings {
			parsed, ok := parseKnownTier(s)
			if !ok {
				return Decision{Tier: TierUnknown, Action: ActionDeny, Reason: fmt.Sprintf("unknown subagent tier %q (fail closed)", s)}
			}
			if tierRank(parsed) > tierRank(highest) {
				highest = parsed
			}
		}
	}
	if rawNet, has := args["allow_network"]; has && rawNet != nil {
		allowNet, ok := rawNet.(bool)
		if !ok {
			return Decision{Tier: TierUnknown, Action: ActionDeny, Reason: "invalid allow_network argument (expected bool, fail closed)"}
		}
		if allowNet && tierRank(TierNetwork) > tierRank(highest) {
			highest = TierNetwork
		}
	}
	for _, r := range e.rules {
		if !matchPattern(r.ToolPattern, toolName) {
			continue
		}
		action := Action(r.Action)
		if action != ActionAllow && action != ActionAskUser && action != ActionDeny {
			return Decision{Tier: TierUnknown, Action: ActionDeny, Reason: "invalid policy action (fail closed)"}
		}
		if action == ActionDeny || Tier(strings.TrimSpace(r.Tier)) == highest {
			return Decision{Tier: highest, Action: action, Reason: "matched policy rule " + r.ToolPattern}
		}
	}
	if highest == TierReadOnly {
		return Decision{Tier: TierReadOnly, Action: ActionAllow, Reason: "read-only subagent delegation"}
	}
	return Decision{Tier: highest, Action: ActionAskUser, Reason: fmt.Sprintf("subagent delegation requesting %s requires approval", highest)}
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
	case "web_search", "web.search", "web_fetch", "web.fetch":
		return TierNetwork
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
