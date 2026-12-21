package eval

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"go.yaml.in/yaml/v4"
)

type GraderConfig struct {
	Type             string  `yaml:"type"`
	Enabled          *bool   `yaml:"enabled,omitempty"`
	MatchMode        string  `yaml:"match_mode,omitempty"`
	RequiredPassRate float64 `yaml:"required_pass_rate,omitempty"`
	MaxP50TTFTMS     float64 `yaml:"max_p50_ttft_ms,omitempty"`
	MaxTotalCostUSD  float64 `yaml:"max_total_cost_usd,omitempty"`
	Model            string  `yaml:"model,omitempty"`
}

func (g GraderConfig) IsEnabled() bool {
	if g.Enabled != nil {
		return *g.Enabled
	}
	return true
}

type SuiteConfig struct {
	Suite       string         `yaml:"suite"`
	Version     int            `yaml:"version"`
	ModeDefault string         `yaml:"mode_default"`
	Cassettes   []string       `yaml:"cassettes"`
	Graders     []GraderConfig `yaml:"graders"`
}

func LoadSuite(path string) (SuiteConfig, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return SuiteConfig{}, fmt.Errorf("read suite %s: %w", path, err)
	}
	var cfg SuiteConfig
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		return SuiteConfig{}, fmt.Errorf("parse suite yaml %s: %w", path, err)
	}
	if strings.TrimSpace(cfg.Suite) == "" {
		return SuiteConfig{}, fmt.Errorf("suite %s missing suite name", path)
	}
	if cfg.ModeDefault == "" {
		cfg.ModeDefault = "replay"
	}
	return cfg, nil
}

func FindSuite(suitesDir, name string) (SuiteConfig, string, error) {
	if strings.HasSuffix(name, ".yaml") || strings.HasSuffix(name, ".yml") {
		if _, err := os.Stat(name); err == nil {
			cfg, err := LoadSuite(name)
			return cfg, name, err
		}
	}
	candidate := filepath.Join(suitesDir, name+".yaml")
	if _, err := os.Stat(candidate); err == nil {
		cfg, err := LoadSuite(candidate)
		return cfg, candidate, err
	}
	entries, err := os.ReadDir(suitesDir)
	if err != nil {
		return SuiteConfig{}, "", fmt.Errorf("read suites dir %s: %w", suitesDir, err)
	}
	for _, e := range entries {
		if e.IsDir() || (!strings.HasSuffix(e.Name(), ".yaml") && !strings.HasSuffix(e.Name(), ".yml")) {
			continue
		}
		p := filepath.Join(suitesDir, e.Name())
		cfg, err := LoadSuite(p)
		if err == nil && cfg.Suite == name {
			return cfg, p, nil
		}
	}
	return SuiteConfig{}, "", fmt.Errorf("eval suite %q not found in %s", name, suitesDir)
}
