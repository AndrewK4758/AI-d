package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"go.yaml.in/yaml/v4"
)

type Config struct {
	Server     ServerConfig          `yaml:"server"`
	Guardrails GuardrailsConfig      `yaml:"guardrails"`
	Sandbox    SandboxConfig         `yaml:"sandbox"`
	WebSearch  WebSearchConfig       `yaml:"web_search,omitempty"`
	Policy     PolicyConfig          `yaml:"policy"`
	MCPServers []MCPServerConfig     `yaml:"mcp_servers"`
	Lanes      map[string]LaneConfig `yaml:"lanes"`
	Routes     []RouteConfig         `yaml:"routes"`
	Budgets    BudgetsConfig         `yaml:"budgets"`
}

type WebSearchConfig struct {
	Enabled       bool          `yaml:"enabled"`
	Provider      string        `yaml:"provider,omitempty"`        // "" | searxng | brave | tavily
	BaseURL       string        `yaml:"base_url,omitempty"`        // required for searxng; optional override for brave/tavily
	APIKeyEnv     string        `yaml:"api_key_env,omitempty"`     // env var name only (never raw key)
	MaxResults    int           `yaml:"max_results,omitempty"`     // default 8, max 20
	Timeout       time.Duration `yaml:"timeout,omitempty"`         // default 10s, max 60s
	FetchMaxBytes int           `yaml:"fetch_max_bytes,omitempty"` // default 131072 (128 KiB), max 2097152 (2 MiB)
}

// ResolveAPIKeyEnv returns the configured environment variable name, falling back
// to provider defaults for Brave and Tavily.
func (w WebSearchConfig) ResolveAPIKeyEnv() string {
	if envName := strings.TrimSpace(w.APIKeyEnv); envName != "" {
		return envName
	}
	switch strings.ToLower(strings.TrimSpace(w.Provider)) {
	case "brave":
		return "BRAVE_API_KEY"
	case "tavily":
		return "TAVILY_API_KEY"
	default:
		return ""
	}
}

type ContextDir struct {
	Path string `yaml:"path" json:"path"`
	Mode string `yaml:"mode,omitempty" json:"mode,omitempty"` // rw | ro (default rw)
}

type SandboxConfig struct {
	Mode         string       `yaml:"mode"`                  // strict | policy-only
	Driver       string       `yaml:"driver,omitempty"`      // "" | bwrap | docker
	BwrapPath    string       `yaml:"bwrap_path"`
	DockerPath   string       `yaml:"docker_path,omitempty"`
	DockerImage  string       `yaml:"docker_image,omitempty"`
	AllowNetwork bool         `yaml:"allow_network"`
	ExtraDirs    []ContextDir `yaml:"extra_dirs,omitempty"`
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
	Enabled      *bool             `yaml:"enabled,omitempty"`
	Transport    string            `yaml:"transport,omitempty"` // "" | auto | stdio | streamable_http | sse
	Command      string            `yaml:"command,omitempty"`
	Args         []string          `yaml:"args,omitempty"`
	Env          map[string]string `yaml:"env,omitempty"`
	URL          string            `yaml:"url,omitempty"`
	Headers      map[string]string `yaml:"headers,omitempty"`
	ToolPolicy   string            `yaml:"tool_policy,omitempty"` // "" | ask_user | allow | deny
	TierDefaults map[string]string `yaml:"tier_defaults,omitempty"`
}

func (m MCPServerConfig) IsEnabled() bool {
	return m.Enabled == nil || *m.Enabled
}

type ServerConfig struct {
	ProxyListen        string `yaml:"proxy_listen"`
	ControlSocket      string `yaml:"control_socket"`
	ControlTCP         string `yaml:"control_tcp,omitempty"`
	ControlTCPToken    string `yaml:"control_tcp_token,omitempty"`
	ControlTCPTokenEnv string `yaml:"control_tcp_token_env,omitempty"`
	CassettesDir       string `yaml:"cassettes_dir"`
}

// ResolveControlTCPToken resolves the bearer token for server.control_tcp.
// When control_tcp_token_env is explicitly configured, only that environment
// variable is consulted (empty/unset fails closed without falling back).
func (s ServerConfig) ResolveControlTCPToken() string {
	if envName := strings.TrimSpace(s.ControlTCPTokenEnv); envName != "" {
		return strings.TrimSpace(os.Getenv(envName))
	}
	if tok := strings.TrimSpace(s.ControlTCPToken); tok != "" {
		return tok
	}
	return strings.TrimSpace(os.Getenv("AID_CONTROL_TCP_TOKEN"))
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

var validMCPTransports = map[string]bool{
	"":                true,
	"auto":            true,
	"stdio":           true,
	"streamable_http": true,
	"sse":             true,
}

var validMCPPolicies = map[string]bool{
	"":         true,
	"ask_user": true,
	"allow":    true,
	"deny":     true,
}

var validWebSearchProviders = map[string]bool{
	"":        true,
	"searxng": true,
	"brave":   true,
	"tavily":  true,
}

var envVarNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

var mcpNameRE = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)

// NormalizeDirPath trims whitespace, expands a leading "~" or "~/", resolves
// to a clean absolute path, and rejects the filesystem root ("/").
func NormalizeDirPath(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", errors.New("directory path cannot be empty")
	}
	if trimmed == "~" || strings.HasPrefix(trimmed, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("resolve home directory: %w", err)
		}
		if trimmed == "~" {
			trimmed = home
		} else {
			trimmed = filepath.Join(home, trimmed[2:])
		}
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		return "", fmt.Errorf("resolve directory %q: %w", raw, err)
	}
	clean := filepath.Clean(abs)
	if clean == string(filepath.Separator) {
		return "", errors.New("filesystem root '/' is not allowed as a workspace or context directory")
	}
	return clean, nil
}

// NormalizeContextMode normalizes a context directory access mode to "rw" or "ro".
func NormalizeContextMode(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "rw":
		return "rw", nil
	case "ro":
		return "ro", nil
	default:
		return "", fmt.Errorf("invalid context dir mode %q (expected rw or ro)", raw)
	}
}

func DefaultConfigPath() string {
	if v := strings.TrimSpace(os.Getenv("AID_CONFIG")); v != "" {
		return v
	}
	cfgHome := os.Getenv("XDG_CONFIG_HOME")
	if cfgHome == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		cfgHome = filepath.Join(home, ".config")
	}
	return filepath.Join(cfgHome, "aid", "config.yaml")
}

func Save(path string, cfg Config) error {
	target := strings.TrimSpace(path)
	if target == "" {
		return errors.New("config path cannot be empty")
	}
	applyDefaults(&cfg)
	if err := Validate(cfg); err != nil {
		return err
	}
	data, err := yaml.Marshal(cfg)
	if err != nil {
		return fmt.Errorf("marshal config yaml: %w", err)
	}
	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create config dir %s: %w", dir, err)
	}
	tmp := fmt.Sprintf("%s.%d.%d.tmp", target, os.Getpid(), time.Now().UnixNano())
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return fmt.Errorf("write temp config %s: %w", tmp, err)
	}
	if err := os.Rename(tmp, target); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("replace config %s: %w", target, err)
	}
	return nil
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
		WebSearch: WebSearchConfig{
			Enabled:       false,
			Provider:      "",
			MaxResults:    8,
			Timeout:       10 * time.Second,
			FetchMaxBytes: 128 * 1024,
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
	cfg.WebSearch.Provider = strings.ToLower(strings.TrimSpace(cfg.WebSearch.Provider))
	cfg.WebSearch.BaseURL = strings.TrimSpace(cfg.WebSearch.BaseURL)
	cfg.WebSearch.APIKeyEnv = strings.TrimSpace(cfg.WebSearch.APIKeyEnv)
	if cfg.WebSearch.MaxResults == 0 {
		cfg.WebSearch.MaxResults = 8
	}
	if cfg.WebSearch.Timeout == 0 {
		cfg.WebSearch.Timeout = 10 * time.Second
	}
	if cfg.WebSearch.FetchMaxBytes == 0 {
		cfg.WebSearch.FetchMaxBytes = 128 * 1024
	}
	for i := range cfg.Sandbox.ExtraDirs {
		if strings.TrimSpace(cfg.Sandbox.ExtraDirs[i].Mode) == "" {
			cfg.Sandbox.ExtraDirs[i].Mode = "rw"
		}
		if p, err := NormalizeDirPath(cfg.Sandbox.ExtraDirs[i].Path); err == nil {
			cfg.Sandbox.ExtraDirs[i].Path = p
		}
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
	if addr := strings.TrimSpace(cfg.Server.ControlTCP); addr != "" {
		host, portStr, err := net.SplitHostPort(addr)
		if err != nil || strings.TrimSpace(host) == "" {
			return fmt.Errorf("invalid server.control_tcp %q (expected host:port)", cfg.Server.ControlTCP)
		}
		port, err := strconv.Atoi(portStr)
		if err != nil || port < 0 || port > 65535 {
			return fmt.Errorf("invalid server.control_tcp port %q in %q", portStr, cfg.Server.ControlTCP)
		}
		tok := cfg.Server.ResolveControlTCPToken()
		if tok == "" {
			if envName := strings.TrimSpace(cfg.Server.ControlTCPTokenEnv); envName != "" {
				return fmt.Errorf("server.control_tcp requires bearer token, but env %q is unset or empty", envName)
			}
			return errors.New("server.control_tcp requires a bearer token (set control_tcp_token_env, control_tcp_token, or AID_CONTROL_TCP_TOKEN)")
		}
		if strings.IndexFunc(tok, unicode.IsSpace) >= 0 {
			return errors.New("server.control_tcp bearer token must not contain whitespace")
		}
	}
	if !validSecretModes[cfg.Guardrails.SecretMode] {
		return fmt.Errorf("invalid guardrails.secret_mode %q (expected redact, block, or warn)", cfg.Guardrails.SecretMode)
	}
	if cfg.Sandbox.Mode != "strict" && cfg.Sandbox.Mode != "policy-only" {
		return fmt.Errorf("invalid sandbox.mode %q (expected strict or policy-only)", cfg.Sandbox.Mode)
	}
	if cfg.Sandbox.Driver != "" && cfg.Sandbox.Driver != "bwrap" && cfg.Sandbox.Driver != "docker" {
		return fmt.Errorf("invalid sandbox.driver %q (expected bwrap or docker)", cfg.Sandbox.Driver)
	}
	if img := cfg.Sandbox.DockerImage; img != "" {
		if strings.HasPrefix(img, "-") || strings.IndexFunc(img, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
			return fmt.Errorf("invalid sandbox.docker_image %q (cannot start with '-' or contain whitespace/control chars)", img)
		}
	}
	if dp := cfg.Sandbox.DockerPath; dp != "" {
		if strings.IndexFunc(dp, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
			return fmt.Errorf("invalid sandbox.docker_path %q (cannot contain whitespace/control chars)", dp)
		}
	}
	seenExtraDirs := make(map[string]bool, len(cfg.Sandbox.ExtraDirs))
	for i, d := range cfg.Sandbox.ExtraDirs {
		normPath, err := NormalizeDirPath(d.Path)
		if err != nil {
			return fmt.Errorf("sandbox.extra_dirs[%d]: %w", i, err)
		}
		if _, err := NormalizeContextMode(d.Mode); err != nil {
			return fmt.Errorf("sandbox.extra_dirs[%d] %q: %w", i, d.Path, err)
		}
		if seenExtraDirs[normPath] {
			return fmt.Errorf("sandbox.extra_dirs[%d]: duplicate directory %q", i, normPath)
		}
		seenExtraDirs[normPath] = true
	}
	wsProvider := strings.ToLower(strings.TrimSpace(cfg.WebSearch.Provider))
	if !validWebSearchProviders[wsProvider] {
		return fmt.Errorf("invalid web_search.provider %q (expected searxng, brave, or tavily)", cfg.WebSearch.Provider)
	}
	if cfg.WebSearch.MaxResults < 0 || cfg.WebSearch.MaxResults > 20 {
		return fmt.Errorf("invalid web_search.max_results %d (expected 1..20)", cfg.WebSearch.MaxResults)
	}
	if cfg.WebSearch.Timeout < 0 || cfg.WebSearch.Timeout > 60*time.Second {
		return fmt.Errorf("invalid web_search.timeout %s (expected 0s..60s)", cfg.WebSearch.Timeout)
	}
	if cfg.WebSearch.FetchMaxBytes < 0 || cfg.WebSearch.FetchMaxBytes > 2*1024*1024 {
		return fmt.Errorf("invalid web_search.fetch_max_bytes %d (expected 0..2097152)", cfg.WebSearch.FetchMaxBytes)
	}
	wsBaseURL := strings.TrimSpace(cfg.WebSearch.BaseURL)
	if wsBaseURL != "" {
		if strings.IndexFunc(wsBaseURL, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
			return fmt.Errorf("invalid web_search.base_url %q (cannot contain whitespace/control chars)", cfg.WebSearch.BaseURL)
		}
		u, err := url.Parse(wsBaseURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
			return fmt.Errorf("invalid web_search.base_url %q (expected http:// or https:// URL without userinfo)", cfg.WebSearch.BaseURL)
		}
	}
	wsAPIKeyEnv := strings.TrimSpace(cfg.WebSearch.APIKeyEnv)
	if wsAPIKeyEnv != "" && !envVarNameRE.MatchString(wsAPIKeyEnv) {
		return fmt.Errorf("invalid web_search.api_key_env %q (expected env var name matching [A-Za-z_][A-Za-z0-9_]*)", cfg.WebSearch.APIKeyEnv)
	}
	if cfg.WebSearch.Enabled {
		if wsProvider == "" {
			return errors.New("web_search.provider is required when web_search.enabled is true")
		}
		if wsProvider == "searxng" && wsBaseURL == "" {
			return errors.New("web_search.base_url is required when web_search.provider is searxng")
		}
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
	seenMCP := make(map[string]bool, len(cfg.MCPServers))
	for _, srv := range cfg.MCPServers {
		name := strings.TrimSpace(srv.Name)
		if name == "" {
			return errors.New("mcp_servers name cannot be empty")
		}
		if !mcpNameRE.MatchString(name) {
			return fmt.Errorf("mcp_servers %q: name must match [a-zA-Z0-9_-]+", srv.Name)
		}
		lowerName := strings.ToLower(name)
		if seenMCP[lowerName] {
			return fmt.Errorf("mcp_servers %q: duplicate server name", srv.Name)
		}
		seenMCP[lowerName] = true
		if !validMCPTransports[srv.Transport] {
			return fmt.Errorf("mcp_servers %q: invalid transport %q", srv.Name, srv.Transport)
		}
		if !validMCPPolicies[srv.ToolPolicy] {
			return fmt.Errorf("mcp_servers %q: invalid tool_policy %q", srv.Name, srv.ToolPolicy)
		}
		cmd := strings.TrimSpace(srv.Command)
		urlStr := strings.TrimSpace(srv.URL)
		switch srv.Transport {
		case "stdio":
			if cmd == "" {
				return fmt.Errorf("mcp_servers %q: stdio transport requires command", srv.Name)
			}
		case "streamable_http", "sse":
			if !strings.HasPrefix(urlStr, "http://") && !strings.HasPrefix(urlStr, "https://") {
				return fmt.Errorf("mcp_servers %q: %s transport requires http:// or https:// url", srv.Name, srv.Transport)
			}
		default:
			if cmd == "" && urlStr == "" {
				return fmt.Errorf("mcp_servers %q: requires command or url", srv.Name)
			}
			if cmd == "" && !strings.HasPrefix(urlStr, "http://") && !strings.HasPrefix(urlStr, "https://") {
				return fmt.Errorf("mcp_servers %q: url must start with http:// or https://", srv.Name)
			}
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
