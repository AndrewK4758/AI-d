package guard

import (
	"fmt"
	"math"
	"regexp"
	"strings"
	"sync"
)

type Mode string

const (
	ModeRedact Mode = "redact"
	ModeBlock  Mode = "block"
	ModeWarn   Mode = "warn"
)

type Rule struct {
	Name    string
	Pattern *regexp.Regexp
}

type Hit struct {
	Rule  string `json:"rule"`
	Count int    `json:"count"`
}

type RedactionManifest struct {
	RulesHit []string `json:"rules_hit"`
	Count    int      `json:"count"`
}

// ReversibleMap holds placeholder->secret mappings in RAM strictly for one
// request lifetime. It must never be logged or persisted.
type ReversibleMap struct {
	mu      sync.Mutex
	counter map[string]int
	rev     map[string]string
	fwd     map[string]string
}

func NewReversibleMap() *ReversibleMap {
	return &ReversibleMap{
		counter: make(map[string]int),
		rev:     make(map[string]string),
		fwd:     make(map[string]string),
	}
}

func (m *ReversibleMap) Placeholder(rule, raw string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if existing, ok := m.fwd[raw]; ok {
		return existing
	}
	m.counter[rule]++
	ph := fmt.Sprintf("[REDACTED:%s:%d]", rule, m.counter[rule])
	m.fwd[raw] = ph
	m.rev[ph] = raw
	return ph
}

func (m *ReversibleMap) Restore(text string) string {
	if m == nil {
		return text
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	out := text
	for ph, raw := range m.rev {
		out = strings.ReplaceAll(out, ph, raw)
	}
	return out
}

type Scanner struct {
	mode  Mode
	rules []Rule
}

type CustomRuleSpec struct {
	Name    string
	Pattern string
}

var defaultRuleSpecs = []CustomRuleSpec{
	{Name: "pem_private_key", Pattern: `-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z0-9 ]*PRIVATE KEY-----`},
	{Name: "anthropic_key", Pattern: `sk-ant-[A-Za-z0-9_\-]{12,}`},
	{Name: "openai_key", Pattern: `sk-[A-Za-z0-9_\-]{20,}`},
	{Name: "google_api_key", Pattern: `AIza[0-9A-Za-z_\-]{20,}`},
	{Name: "aws_access_key", Pattern: `AKIA[0-9A-Z]{16}`},
	{Name: "github_pat", Pattern: `(?:ghp_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,})`},
	{Name: "bearer_token", Pattern: `Bearer\s+[A-Za-z0-9._\-]{24,}`},
}

func NewScanner(mode Mode, custom []CustomRuleSpec) (*Scanner, error) {
	if mode == "" {
		mode = ModeRedact
	}
	if mode != ModeRedact && mode != ModeBlock && mode != ModeWarn {
		return nil, fmt.Errorf("invalid guardrail mode %q", mode)
	}
	rules := make([]Rule, 0, len(defaultRuleSpecs)+len(custom))
	for _, spec := range append(append([]CustomRuleSpec{}, defaultRuleSpecs...), custom...) {
		re, err := regexp.Compile(spec.Pattern)
		if err != nil {
			return nil, fmt.Errorf("compile guardrail rule %q: %w", spec.Name, err)
		}
		rules = append(rules, Rule{Name: spec.Name, Pattern: re})
	}
	return &Scanner{mode: mode, rules: rules}, nil
}

func (s *Scanner) Mode() Mode {
	if s == nil {
		return ""
	}
	return s.mode
}

// ScanAndTransform applies the configured guardrail mode. Fails closed if s is nil.
func (s *Scanner) ScanAndTransform(text string, revMap *ReversibleMap) (out string, hits []Hit, blocked bool, err error) {
	if s == nil {
		return "", nil, true, fmt.Errorf("secret scanner uninitialized (fail closed)")
	}
	out = text
	hitCounts := make(map[string]int)

	for _, rule := range s.rules {
		matches := rule.Pattern.FindAllString(out, -1)
		if len(matches) == 0 {
			continue
		}
		validMatches := make([]string, 0, len(matches))
		for _, m := range matches {
			if rule.Name == "bearer_token" {
				tok := strings.TrimSpace(strings.TrimPrefix(m, "Bearer"))
				if shannonEntropy(tok) < 3.2 {
					continue
				}
			}
			validMatches = append(validMatches, m)
		}
		if len(validMatches) == 0 {
			continue
		}
		hitCounts[rule.Name] += len(validMatches)

		switch s.mode {
		case ModeBlock:
			return "", collectHits(hitCounts), true, nil
		case ModeWarn:
			// Preserve text, report hits.
		case ModeRedact:
			for _, m := range validMatches {
				var ph string
				if revMap != nil {
					ph = revMap.Placeholder(rule.Name, m)
				} else {
					ph = fmt.Sprintf("[REDACTED:%s]", rule.Name)
				}
				out = strings.ReplaceAll(out, m, ph)
			}
		}
	}
	return out, collectHits(hitCounts), false, nil
}

// ScrubBytes ALWAYS redacts irreversibly regardless of mode before writing to
// SQLite, event streams, or JSONL cassettes. Fails closed if scanner is nil.
func (s *Scanner) ScrubBytes(raw []byte) ([]byte, RedactionManifest, error) {
	if s == nil {
		return nil, RedactionManifest{}, fmt.Errorf("secret scanner uninitialized (fail closed)")
	}
	out := string(raw)
	hitCounts := make(map[string]int)
	for _, rule := range s.rules {
		matches := rule.Pattern.FindAllString(out, -1)
		for _, m := range matches {
			if rule.Name == "bearer_token" {
				tok := strings.TrimSpace(strings.TrimPrefix(m, "Bearer"))
				if shannonEntropy(tok) < 3.2 {
					continue
				}
			}
			hitCounts[rule.Name]++
			ph := fmt.Sprintf("[REDACTED:%s:%d]", rule.Name, hitCounts[rule.Name])
			out = strings.ReplaceAll(out, m, ph)
		}
	}
	manifest := RedactionManifest{RulesHit: make([]string, 0, len(hitCounts))}
	for name, c := range hitCounts {
		manifest.RulesHit = append(manifest.RulesHit, name)
		manifest.Count += c
	}
	return []byte(out), manifest, nil
}

func collectHits(m map[string]int) []Hit {
	if len(m) == 0 {
		return nil
	}
	out := make([]Hit, 0, len(m))
	for name, c := range m {
		out = append(out, Hit{Rule: name, Count: c})
	}
	return out
}

func shannonEntropy(s string) float64 {
	if len(s) == 0 {
		return 0
	}
	freq := make(map[rune]float64)
	for _, r := range s {
		freq[r]++
	}
	n := float64(len([]rune(s)))
	var ent float64
	for _, c := range freq {
		p := c / n
		ent -= p * math.Log2(p)
	}
	return ent
}
