package config_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ak/aid/backend/internal/config"
)

func TestLoadEmptyUsesDefaults(t *testing.T) {
	cfg, err := config.Load("")
	if err != nil {
		t.Fatalf("Load(\"\"): %v", err)
	}
	if cfg.Server.ProxyListen != "127.0.0.1:4000" {
		t.Fatalf("proxy_listen = %q, want 127.0.0.1:4000", cfg.Server.ProxyListen)
	}
	if cfg.Guardrails.MaxRepairBufferBytes != 262144 {
		t.Fatalf("max_repair_buffer_bytes = %d, want 262144", cfg.Guardrails.MaxRepairBufferBytes)
	}
	if cfg.Guardrails.TagLookaheadBytes != 32 {
		t.Fatalf("tag_lookahead_bytes = %d, want 32", cfg.Guardrails.TagLookaheadBytes)
	}
	lane, ok := cfg.Lanes["local-gpu"]
	if !ok {
		t.Fatalf("expected default local-gpu lane")
	}
	if lane.BaseURL != "http://127.0.0.1:11434" || lane.MaxConcurrent != 1 || lane.StickyModelWindow != 90*time.Second || lane.SwitchCooldown != 8*time.Second {
		t.Fatalf("unexpected local-gpu defaults: %+v", lane)
	}
}

func TestParseAndValidationTable(t *testing.T) {
	cases := []struct {
		name    string
		yaml    string
		wantErr bool
	}{
		{
			name: "valid multi-lane yaml",
			yaml: `
server:
  proxy_listen: "127.0.0.1:4100"
guardrails:
  secret_mode: block
lanes:
  cloud-fast:
    driver: gemini
    base_url: "https://generativelanguage.googleapis.com"
    api_key_env: GEMINI_API_KEY
    max_concurrent: 4
routes:
  - alias: default-code
    primary: local-gpu/qwen3-coder-30b
    fallbacks: ["cloud-fast/gemini-flash"]
`,
		},
		{
			name:    "invalid secret_mode",
			yaml:    "guardrails:\n  secret_mode: ignore\n",
			wantErr: true,
		},
		{
			name:    "unknown lane driver",
			yaml:    "lanes:\n  bad:\n    driver: unknown\n",
			wantErr: true,
		},
		{
			name:    "negative max_repair_buffer_bytes",
			yaml:    "guardrails:\n  max_repair_buffer_bytes: -1\n",
			wantErr: true,
		},
		{
			name:    "negative budget cap",
			yaml:    "budgets:\n  daily_usd: -5\n",
			wantErr: true,
		},
		{
			name:    "invalid yaml syntax",
			yaml:    "lanes: [unclosed",
			wantErr: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := config.Parse([]byte(tc.yaml))
			if tc.wantErr && err == nil {
				t.Fatalf("expected error, got nil")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func TestParseTarget(t *testing.T) {
	lane, model, ok := config.ParseTarget("local-gpu/qwen3-coder-30b")
	if !ok || lane != "local-gpu" || model != "qwen3-coder-30b" {
		t.Fatalf("got (%q, %q, %v)", lane, model, ok)
	}
	if _, _, ok := config.ParseTarget("bare-model"); ok {
		t.Fatalf("expected ok=false for bare model")
	}
}

func TestSaveLoadAndMCPValidation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "aid", "config.yaml")
	enabledFalse := false
	cfg := config.DefaultConfig()
	cfg.MCPServers = []config.MCPServerConfig{
		{
			Name:       "intellij",
			Transport:  "streamable_http",
			URL:        "http://127.0.0.1:64342/stream",
			Headers:    map[string]string{"X-Test": "1"},
			ToolPolicy: "ask_user",
		},
		{
			Name:       "local_stdio",
			Enabled:    &enabledFalse,
			Transport:  "stdio",
			Command:    "npx",
			Args:       []string{"-y", "@example/mcp"},
			Env:        map[string]string{"FOO": "bar"},
			ToolPolicy: "deny",
		},
	}
	if !cfg.MCPServers[0].IsEnabled() {
		t.Fatalf("expected nil Enabled to default to true")
	}
	if cfg.MCPServers[1].IsEnabled() {
		t.Fatalf("expected explicit false Enabled to return false")
	}
	if err := config.Save(path, cfg); err != nil {
		t.Fatalf("Save: %v", err)
	}
	loaded, err := config.Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(loaded.MCPServers) != 2 || loaded.MCPServers[0].Name != "intellij" || loaded.MCPServers[1].IsEnabled() {
		t.Fatalf("unexpected loaded MCP servers: %+v", loaded.MCPServers)
	}

	cases := []struct {
		name string
		yaml string
	}{
		{"invalid name", "mcp_servers:\n  - name: bad name!\n    url: http://127.0.0.1:1/stream\n"},
		{"duplicate name", "mcp_servers:\n  - name: Dup\n    url: http://127.0.0.1:1/stream\n  - name: dup\n    url: http://127.0.0.1:2/stream\n"},
		{"bad transport", "mcp_servers:\n  - name: srv\n    transport: grpc\n    url: http://127.0.0.1:1/stream\n"},
		{"bad policy", "mcp_servers:\n  - name: srv\n    tool_policy: yolo\n    url: http://127.0.0.1:1/stream\n"},
		{"stdio missing command", "mcp_servers:\n  - name: srv\n    transport: stdio\n"},
		{"http missing scheme", "mcp_servers:\n  - name: srv\n    transport: streamable_http\n    url: 127.0.0.1:64342/stream\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := config.Parse([]byte(tc.yaml)); err == nil {
				t.Fatalf("expected validation error for %s", tc.name)
			}
		})
	}
}

func TestSandboxExtraDirsValidationAndNormalization(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatalf("UserHomeDir: %v", err)
	}
	cfg, err := config.Parse([]byte(`
sandbox:
  mode: strict
  extra_dirs:
    - path: "~/notes"
    - path: "/tmp/shared/"
      mode: ro
`))
	if err != nil {
		t.Fatalf("Parse valid extra_dirs: %v", err)
	}
	if len(cfg.Sandbox.ExtraDirs) != 2 {
		t.Fatalf("expected 2 extra_dirs, got %+v", cfg.Sandbox.ExtraDirs)
	}
	wantNotes := filepath.Join(home, "notes")
	if cfg.Sandbox.ExtraDirs[0].Path != wantNotes || cfg.Sandbox.ExtraDirs[0].Mode != "rw" {
		t.Fatalf("extra_dirs[0] = %+v, want path=%q mode=rw", cfg.Sandbox.ExtraDirs[0], wantNotes)
	}
	if cfg.Sandbox.ExtraDirs[1].Path != "/tmp/shared" || cfg.Sandbox.ExtraDirs[1].Mode != "ro" {
		t.Fatalf("extra_dirs[1] = %+v, want path=/tmp/shared mode=ro", cfg.Sandbox.ExtraDirs[1])
	}

	// Save + Load round-trip
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	if err := config.Save(cfgPath, cfg); err != nil {
		t.Fatalf("Save: %v", err)
	}
	reloaded, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(reloaded.Sandbox.ExtraDirs) != 2 || reloaded.Sandbox.ExtraDirs[1].Mode != "ro" {
		t.Fatalf("reloaded extra_dirs mismatch: %+v", reloaded.Sandbox.ExtraDirs)
	}

	if _, err := config.NormalizeDirPath("/"); err == nil {
		t.Fatalf("expected '/' rejected by NormalizeDirPath")
	}
	if _, err := config.NormalizeDirPath("   "); err == nil {
		t.Fatalf("expected empty path rejected by NormalizeDirPath")
	}
	if got, err := config.NormalizeDirPath("~"); err != nil || got != home {
		t.Fatalf("NormalizeDirPath('~') = (%q, %v), want (%q, nil)", got, err, home)
	}
	if !strings.HasPrefix(cfg.Sandbox.ExtraDirs[0].Path, home) {
		t.Fatalf("expected home prefix in normalized path")
	}

	badCases := []struct {
		name string
		yaml string
	}{
		{"root path", "sandbox:\n  extra_dirs:\n    - path: /\n"},
		{"empty path", "sandbox:\n  extra_dirs:\n    - path: ''\n"},
		{"invalid mode", "sandbox:\n  extra_dirs:\n    - path: /tmp/a\n      mode: admin\n"},
		{"duplicate path", "sandbox:\n  extra_dirs:\n    - path: /tmp/dup\n    - path: /tmp/dup/\n      mode: ro\n"},
		{"duplicate tilde and abs", "sandbox:\n  extra_dirs:\n    - path: ~/dup\n    - path: " + filepath.Join(home, "dup") + "\n"},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := config.Parse([]byte(tc.yaml)); err == nil {
				t.Fatalf("expected validation error for %s", tc.name)
			}
		})
	}
}

func TestControlTCPValidationAndTokenPrecedence(t *testing.T) {
	t.Run("missing token fails validation", func(t *testing.T) {
		t.Setenv("AID_CONTROL_TCP_TOKEN", "")
		_, err := config.Parse([]byte("server:\n  control_tcp: 127.0.0.1:4001\n"))
		if err == nil {
			t.Fatalf("expected error when control_tcp set without token")
		}
	})

	t.Run("invalid host port fails validation", func(t *testing.T) {
		t.Setenv("AID_CONTROL_TCP_TOKEN", "s3cr3t")
		_, err := config.Parse([]byte("server:\n  control_tcp: not-a-host-port\n"))
		if err == nil {
			t.Fatalf("expected error for invalid control_tcp address")
		}
		_, err = config.Parse([]byte("server:\n  control_tcp: 127.0.0.1:99999\n"))
		if err == nil {
			t.Fatalf("expected error for out-of-range control_tcp port")
		}
	})

	t.Run("explicit empty token env fails without fallback", func(t *testing.T) {
		t.Setenv("CUSTOM_CTRL_TOK", "")
		t.Setenv("AID_CONTROL_TCP_TOKEN", "fallback-global")
		cfg, err := config.Parse([]byte(`
server:
  control_tcp: 127.0.0.1:4001
  control_tcp_token: fallback-inline
  control_tcp_token_env: CUSTOM_CTRL_TOK
`))
		if err == nil {
			t.Fatalf("expected error when explicit control_tcp_token_env is unset/empty, got token=%q", cfg.Server.ResolveControlTCPToken())
		}
	})

	t.Run("explicit populated token env wins", func(t *testing.T) {
		t.Setenv("CUSTOM_CTRL_TOK", "env-tok-123")
		t.Setenv("AID_CONTROL_TCP_TOKEN", "global-tok")
		cfg, err := config.Parse([]byte(`
server:
  control_tcp: 127.0.0.1:4001
  control_tcp_token: inline-tok
  control_tcp_token_env: CUSTOM_CTRL_TOK
`))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got := cfg.Server.ResolveControlTCPToken(); got != "env-tok-123" {
			t.Fatalf("ResolveControlTCPToken() = %q, want env-tok-123", got)
		}
	})

	t.Run("inline token and global env fallback", func(t *testing.T) {
		t.Setenv("AID_CONTROL_TCP_TOKEN", "global-tok")
		cfgInline, err := config.Parse([]byte(`
server:
  control_tcp: 127.0.0.1:4001
  control_tcp_token: inline-tok
`))
		if err != nil {
			t.Fatalf("inline token Parse: %v", err)
		}
		if got := cfgInline.Server.ResolveControlTCPToken(); got != "inline-tok" {
			t.Fatalf("inline ResolveControlTCPToken() = %q, want inline-tok", got)
		}
		cfgEnv, err := config.Parse([]byte("server:\n  control_tcp: 127.0.0.1:4001\n"))
		if err != nil {
			t.Fatalf("global env Parse: %v", err)
		}
		if got := cfgEnv.Server.ResolveControlTCPToken(); got != "global-tok" {
			t.Fatalf("global ResolveControlTCPToken() = %q, want global-tok", got)
		}
	})

	t.Run("whitespace inside token rejected", func(t *testing.T) {
		t.Setenv("AID_CONTROL_TCP_TOKEN", "")
		for _, tok := range []string{"bad token", "bad\ttoken", "bad\ntoken"} {
			cfg := config.DefaultConfig()
			cfg.Server.ControlTCP = "127.0.0.1:4001"
			cfg.Server.ControlTCPToken = tok
			if err := config.Validate(cfg); err == nil {
				t.Fatalf("expected error for whitespace token %q", tok)
			}
		}
	})

	t.Run("disabled control_tcp does not require token", func(t *testing.T) {
		t.Setenv("AID_CONTROL_TCP_TOKEN", "")
		if _, err := config.Parse([]byte("server:\n  proxy_listen: 127.0.0.1:4000\n")); err != nil {
			t.Fatalf("unexpected error when control_tcp unset: %v", err)
		}
	})
}

func TestSandboxDriverAndDockerValidation(t *testing.T) {
	cfg, err := config.Parse([]byte(`
sandbox:
  mode: strict
  driver: docker
  docker_path: /usr/bin/docker
  docker_image: alpine:3.21
`))
	if err != nil {
		t.Fatalf("Parse valid docker sandbox config: %v", err)
	}
	if cfg.Sandbox.Driver != "docker" || cfg.Sandbox.DockerPath != "/usr/bin/docker" || cfg.Sandbox.DockerImage != "alpine:3.21" {
		t.Fatalf("unexpected docker sandbox config: %+v", cfg.Sandbox)
	}

	bwrapCfg, err := config.Parse([]byte("sandbox:\n  mode: strict\n  driver: bwrap\n"))
	if err != nil || bwrapCfg.Sandbox.Driver != "bwrap" {
		t.Fatalf("Parse valid bwrap sandbox config: cfg=%+v err=%v", bwrapCfg.Sandbox, err)
	}

	bad := []struct {
		name string
		yaml string
	}{
		{"unknown driver", "sandbox:\n  mode: strict\n  driver: podman\n"},
		{"flag injection image", "sandbox:\n  mode: strict\n  driver: docker\n  docker_image: -v\n"},
		{"whitespace image", "sandbox:\n  mode: strict\n  driver: docker\n  docker_image: alpine evil\n"},
		{"control char docker_path", "sandbox:\n  mode: strict\n  driver: docker\n  docker_path: \"/usr/bin/docker\\n\"\n"},
	}
	for _, tc := range bad {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := config.Parse([]byte(tc.yaml)); err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
		})
	}
}
