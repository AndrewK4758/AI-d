package config_test

import (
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
