package config

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"go.yaml.in/yaml/v4"
)

type Config struct {
	Server     ServerConfig          `yaml:"server"`
	Guardrails GuardrailsConfig      `yaml:"guardrails"`
	Sandbox    SandboxConfig         `yaml:"sandbox"`
	Policy     PolicyConfig          `yaml:"policy"`
	MCPServers []MCPServerConfig     `yaml:"mcp_servers"`
	Lanes      map[string]LaneConfig `yaml:"lanes"`
	Routes     []RouteConfig         `yaml:"routes"`
	Budgets    BudgetsConfig         `yaml:"budgets"`
}

type SandboxConfig struct {
	Mode         string `yaml:"mode"` // strict | policy-only
	BwrapPath    string `yaml:"bwrap_path"`
	AllowNetwork bool   `yaml:"allow_network"`
}

type PolicyRuleConfig struct {
	ToolPattern string `yaml:"tool_pattern"`
	Tier        string `yaml:"tier"`   // read_only | workspace_write | exec_shell | network | destructive | unknown
	Action      string `yaml:"action"` // allow | ask_user | deny
}

type PolicyConfig struct {
	Rules []PolicyRuleConfig `yaml:"rules"`
}

type MCPServerConfig struct {
	Name         string            `yaml:"name"`
	Command      string            `yaml:"command,omitempty"`
	Args         []string          `yaml:"args,omitempty"`
	Env          map[string]string `yaml:"env,omitempty"`
	URL          string            `yaml:"url,omitempty"`
	TierDefaults map[string]string `yaml:"tier_defaults,omitempty"`
}

type ServerConfig struct {
	ProxyListen   string `yaml:"proxy_listen"`
	ControlSocket string `yaml:"control_socket"`
	CassettesDir  string `yaml:"cassettes_dir"`
}

type CustomRedactRule struct {
	Name    string `yaml:"name"`
	Pattern string `yaml:"pattern"`
}

type GuardrailsConfig struct {
	SecretMode           string             `yaml:"secret_mode"` // redact | block | warn
	ReversibleMemoryMap  bool               `yaml:"reversible_memory_map"`
	MaxRepairBufferBytes int                `yaml:"max_repair_buffer_bytes"`
	TagLookaheadBytes    int                `yaml:"tag_lookahead_bytes"`
	RetryOnMalformedTool bool               `yaml:"retry_on_malformed_tool"`
	CustomRules          []CustomRedactRule `yaml:"custom_rules"`
}

type CircuitBreakerConfig struct {
	FailureThreshold  int           `yaml:"failure_threshold"`
	OpenDuration      time.Duration `yaml:"open_duration"`
	HalfOpenMaxProbes int           `yaml:"half_open_max_probes"`
}

type RetryConfig struct {
	MaxAttempts int           `yaml:"max_attempts"`
	BackoffBase time.Duration `yaml:"backoff_base"`
}

type LaneConfig struct {
	Driver            string               `yaml:"driver"` // llamacpp | vllm | ollama | openai | anthropic | gemini
	BaseURL           string               `yaml:"base_url"`
	APIKeyEnv         string               `yaml:"api_key_env"`
	MaxConcurrent     int                  `yaml:"max_concurrent"`
	QueueTimeout      time.Duration        `yaml:"queue_timeout"`
	StickyModelWindow time.Duration        `yaml:"sticky_model_window"`
	SwitchCooldown    time.Duration        `yaml:"switch_cooldown"`
	CachePrompt       bool                 `yaml:"cache_prompt"`
	SlotAffinity      bool                 `yaml:"slot_affinity"`
	SlotCount         int                  `yaml:"slot_count"`
	CircuitBreaker    CircuitBreakerConfig `yaml:"circuit_breaker"`
	Retries           RetryConfig          `yaml:"retries"`
}

type RouteMatchConfig struct {
	RequiresTools    *bool  `yaml:"requires_tools,omitempty"`
	MaxContextTokens int    `yaml:"max_context_tokens,omitempty"`
	Endpoint         string `yaml:"endpoint,omitempty"`
}

type RouteConfig struct {
	Alias     string           `yaml:"alias"`
	Match     RouteMatchConfig `yaml:"match,omitempty"`
	Primary   string           `yaml:"primary"`
	Fallbacks []string         `yaml:"fallbacks,omitempty"`
}

type BudgetsConfig struct {
	PerSessionUSD       float64 `yaml:"per_session_usd"`
	DailyUSD            float64 `yaml:"daily_usd"`
	MonthlyUSD          float64 `yaml:"monthly_usd"`
	PerSessionMaxTokens int64   `yaml:"per_session_max_tokens"`
	OnExceed            string  `yaml:"on_exceed"` // deny | deny_cloud_allow_local | warn
}

var validDrivers = map[string]bool{
	"llamacpp":  true,
	"vllm":      true,
	"ollama":    true,
	"openai":    true,
	"anthropic": true,
	"gemini":    true,
}

var validSecretModes = map[string]bool{
	"redact": true,
	"block":  true,
	"warn":   true,
}

var validBudgetActions = map[string]bool{
	"":                       true,
	"deny":                   true,
	"deny_cloud_allow_local": true,
	"warn":                   true,
}

func DefaultConfig() Config {
	return Config{
		Server: ServerConfig{
			ProxyListen: "127.0.0.1:4000",
		},
		Guardrails: GuardrailsConfig{
			SecretMode:           "redact",
			ReversibleMemoryMap:  true,
			MaxRepairBufferBytes: 262144,
			TagLookaheadBytes:    32,
			RetryOnMalformedTool: true,
		},
		Sandbox: SandboxConfig{
			Mode:      "strict",
			BwrapPath: "/usr/bin/bwrap",
		},
		Lanes: map[string]LaneConfig{
			"local-gpu": {
				Driver:            "llamacpp",
				BaseURL:           "http://127.0.0.1:11434",
				MaxConcurrent:     1,
				QueueTimeout:      45 * time.Second,
				StickyModelWindow: 90 * time.Second,
				SwitchCooldown:    8 * time.Second,
				CachePrompt:       true,
				SlotAffinity:      true,
				SlotCount:         4,
				CircuitBreaker: CircuitBreakerConfig{
					FailureThreshold:  3,
					OpenDuration:      30 * time.Second,
					HalfOpenMaxProbes: 1,
				},
				Retries: RetryConfig{
					MaxAttempts: 2,
					BackoffBase: 250 * time.Millisecond,
				},
			},
		},
		Budgets: BudgetsConfig{
			OnExceed: "deny_cloud_allow_local",
		},
	}
}

func Load(path string) (Config, error) {
	if strings.TrimSpace(path) == "" {
		return DefaultConfig(), nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("read config %s: %w", path, err)
	}
	return Parse(data)
}

func Parse(data []byte) (Config, error) {
	cfg := DefaultConfig()
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return Config{}, fmt.Errorf("parse config yaml: %w", err)
	}
	applyDefaults(&cfg)
	if err := Validate(cfg); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func applyDefaults(cfg *Config) {
	if cfg.Server.ProxyListen == "" {
		cfg.Server.ProxyListen = "127.0.0.1:4000"
	}
	if cfg.Guardrails.SecretMode == "" {
		cfg.Guardrails.SecretMode = "redact"
	}
	if cfg.Guardrails.MaxRepairBufferBytes == 0 {
		cfg.Guardrails.MaxRepairBufferBytes = 262144
	}
	if cfg.Guardrails.TagLookaheadBytes == 0 {
		cfg.Guardrails.TagLookaheadBytes = 32
	}
	if cfg.Sandbox.Mode == "" {
		cfg.Sandbox.Mode = "strict"
	}
	if cfg.Sandbox.BwrapPath == "" {
		cfg.Sandbox.BwrapPath = "/usr/bin/bwrap"
	}
	for name, lane := range cfg.Lanes {
		if lane.MaxConcurrent == 0 {
			lane.MaxConcurrent = 1
		}
		if lane.QueueTimeout == 0 {
			lane.QueueTimeout = 45 * time.Second
		}
		if lane.SlotCount == 0 {
			lane.SlotCount = 4
		}
		if lane.CircuitBreaker.FailureThreshold == 0 {
			lane.CircuitBreaker.FailureThreshold = 3
		}
		if lane.CircuitBreaker.OpenDuration == 0 {
			lane.CircuitBreaker.OpenDuration = 30 * time.Second
		}
		if lane.CircuitBreaker.HalfOpenMaxProbes == 0 {
			lane.CircuitBreaker.HalfOpenMaxProbes = 1
		}
		if lane.Retries.MaxAttempts == 0 {
			lane.Retries.MaxAttempts = 1
		}
		if lane.Retries.BackoffBase == 0 {
			lane.Retries.BackoffBase = 250 * time.Millisecond
		}
		cfg.Lanes[name] = lane
	}
}

func Validate(cfg Config) error {
	if !validSecretModes[cfg.Guardrails.SecretMode] {
		return fmt.Errorf("invalid guardrails.secret_mode %q (expected redact, block, or warn)", cfg.Guardrails.SecretMode)
	}
	if cfg.Sandbox.Mode != "strict" && cfg.Sandbox.Mode != "policy-only" {
		return fmt.Errorf("invalid sandbox.mode %q (expected strict or policy-only)", cfg.Sandbox.Mode)
	}
	validActions := map[string]bool{"allow": true, "ask_user": true, "deny": true}
	validTiers := map[string]bool{
		"read_only": true, "workspace_write": true, "exec_shell": true,
		"network": true, "destructive": true, "unknown": true,
	}
	for _, rule := range cfg.Policy.Rules {
		if strings.TrimSpace(rule.ToolPattern) == "" {
			return errors.New("policy rule tool_pattern cannot be empty")
		}
		if rule.Tier != "" && !validTiers[rule.Tier] {
			return fmt.Errorf("policy rule %q: invalid tier %q", rule.ToolPattern, rule.Tier)
		}
		if !validActions[rule.Action] {
			return fmt.Errorf("policy rule %q: invalid action %q", rule.ToolPattern, rule.Action)
		}
	}
	for _, srv := range cfg.MCPServers {
		if strings.TrimSpace(srv.Name) == "" {
			return errors.New("mcp_servers name cannot be empty")
		}
		if strings.TrimSpace(srv.Command) == "" && strings.TrimSpace(srv.URL) == "" {
			return fmt.Errorf("mcp_servers %q: requires command or url", srv.Name)
		}
	}
	if cfg.Guardrails.MaxRepairBufferBytes < 0 {
		return errors.New("guardrails.max_repair_buffer_bytes must be >= 0")
	}
	if cfg.Guardrails.TagLookaheadBytes < 0 {
		return errors.New("guardrails.tag_lookahead_bytes must be >= 0")
	}
	if cfg.Budgets.PerSessionUSD < 0 || cfg.Budgets.DailyUSD < 0 || cfg.Budgets.MonthlyUSD < 0 || cfg.Budgets.PerSessionMaxTokens < 0 {
		return errors.New("budget caps must be >= 0")
	}
	if !validBudgetActions[cfg.Budgets.OnExceed] {
		return fmt.Errorf("invalid budgets.on_exceed %q", cfg.Budgets.OnExceed)
	}
	for name, lane := range cfg.Lanes {
		if strings.TrimSpace(name) == "" {
			return errors.New("lane name cannot be empty")
		}
		if !validDrivers[lane.Driver] {
			return fmt.Errorf("lane %q: unknown driver %q", name, lane.Driver)
		}
		if lane.MaxConcurrent < 1 {
			return fmt.Errorf("lane %q: max_concurrent must be >= 1", name)
		}
		if lane.QueueTimeout < 0 || lane.StickyModelWindow < 0 || lane.SwitchCooldown < 0 {
			return fmt.Errorf("lane %q: durations must be >= 0", name)
		}
		if lane.CircuitBreaker.FailureThreshold < 1 {
			return fmt.Errorf("lane %q: circuit_breaker.failure_threshold must be >= 1", name)
		}
		if lane.CircuitBreaker.HalfOpenMaxProbes < 1 {
			return fmt.Errorf("lane %q: circuit_breaker.half_open_max_probes must be >= 1", name)
		}
		if lane.Retries.MaxAttempts < 1 {
			return fmt.Errorf("lane %q: retries.max_attempts must be >= 1", name)
		}
	}
	for _, r := range cfg.Routes {
		if strings.TrimSpace(r.Alias) == "" {
			return errors.New("route alias cannot be empty")
		}
		if strings.TrimSpace(r.Primary) == "" {
			return fmt.Errorf("route %q: primary is required", r.Alias)
		}
	}
	return nil
}

// ParseTarget splits "lane/model" into lane name and model ID.
func ParseTarget(spec string) (lane string, model string, ok bool) {
	lane, model, ok = strings.Cut(strings.TrimSpace(spec), "/")
	if !ok || lane == "" || model == "" {
		return "", "", false
	}
	return lane, model, true
}
