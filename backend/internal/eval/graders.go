package eval

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"

	"github.com/ak/aid/backend/internal/gateway"
	"github.com/ak/aid/backend/internal/gateway/cassette"
	"github.com/ak/aid/backend/internal/gateway/guard"
	"github.com/ak/aid/backend/internal/gateway/ir"
)

type GraderOutcome struct {
	Type   string  `json:"type"`
	Passed bool    `json:"passed"`
	Score  float64 `json:"score"`
	Reason string  `json:"reason,omitempty"`
}

type CaseObservation struct {
	Cassette      cassette.Cassette
	DeclaredTools []ir.ToolDef
	Thinking      string
	Text          string
	ToolCalls     []ir.ToolCall
	ExpectedCalls []ir.ToolCall
	Repairs       []string
	TTFTMS        float64
	CostUSD       float64
	ExitCode      *int
	Mode          string
}

func EvaluateCase(
	ctx context.Context,
	graders []GraderConfig,
	obs CaseObservation,
	scanner *guard.Scanner,
	gw *gateway.Service,
) ([]GraderOutcome, bool) {
	outcomes := make([]GraderOutcome, 0, len(graders))
	allPassed := true
	for _, g := range graders {
		if !g.IsEnabled() {
			continue
		}
		var out GraderOutcome
		switch g.Type {
		case "json_schema":
			out = gradeJSONSchema(obs.DeclaredTools, obs.ToolCalls)
		case "tool_call_match":
			out = gradeToolCallMatch(obs.ExpectedCalls, obs.ToolCalls, g.MatchMode)
		case "sandbox_exit_code":
			out = gradeSandboxExitCode(obs.ExitCode)
		case "perf_budget":
			out = gradePerfBudget(obs.Mode, obs.TTFTMS, obs.CostUSD, g.MaxP50TTFTMS, g.MaxTotalCostUSD)
		case "secret_zero_leak":
			out = gradeSecretZeroLeak(obs, scanner)
		case "llm_judge":
			out = gradeLLMJudge(ctx, g.Model, obs, gw)
		default:
			out = GraderOutcome{Type: g.Type, Passed: false, Score: 0, Reason: "unknown grader type (fail closed)"}
		}
		outcomes = append(outcomes, out)
		if !out.Passed {
			allPassed = false
		}
	}
	return outcomes, allPassed
}

func gradeJSONSchema(declared []ir.ToolDef, calls []ir.ToolCall) GraderOutcome {
	if len(calls) == 0 {
		return GraderOutcome{Type: "json_schema", Passed: true, Score: 1.0}
	}
	byName := make(map[string]ir.ToolDef, len(declared))
	for _, d := range declared {
		byName[d.Name] = d
	}
	validCount := 0
	var errs []string
	for _, tc := range calls {
		td, ok := byName[tc.Name]
		if !ok {
			errs = append(errs, fmt.Sprintf("undeclared tool %q", tc.Name))
			continue
		}
		if err := validateToolArgsSchema(td.SchemaJSON, tc.Arguments); err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", tc.Name, err))
			continue
		}
		validCount++
	}
	score := float64(validCount) / float64(len(calls))
	return GraderOutcome{
		Type:   "json_schema",
		Passed: len(errs) == 0,
		Score:  score,
		Reason: strings.Join(errs, "; "),
	}
}

func validateToolArgsSchema(schemaRaw, argsRaw json.RawMessage) error {
	var args map[string]any
	if err := json.Unmarshal(argsRaw, &args); err != nil {
		return fmt.Errorf("args not valid JSON object: %w", err)
	}
	if len(schemaRaw) == 0 {
		return nil
	}
	var schema struct {
		Required   []string                  `json:"required"`
		Properties map[string]map[string]any `json:"properties"`
	}
	if err := json.Unmarshal(schemaRaw, &schema); err != nil {
		return nil
	}
	for _, req := range schema.Required {
		if _, ok := args[req]; !ok {
			return fmt.Errorf("missing required property %q", req)
		}
	}
	for prop, propDef := range schema.Properties {
		val, exists := args[prop]
		if !exists {
			continue
		}
		wantType, _ := propDef["type"].(string)
		if wantType != "" && !matchesJSONType(val, wantType) {
			return fmt.Errorf("property %q expected %s, got %T", prop, wantType, val)
		}
	}
	return nil
}

func matchesJSONType(val any, want string) bool {
	switch want {
	case "string":
		_, ok := val.(string)
		return ok
	case "boolean":
		_, ok := val.(bool)
		return ok
	case "number":
		_, ok := val.(float64)
		return ok
	case "integer":
		f, ok := val.(float64)
		return ok && f == float64(int64(f))
	case "object":
		_, ok := val.(map[string]any)
		return ok
	case "array":
		_, ok := val.([]any)
		return ok
	default:
		return true
	}
}

func gradeToolCallMatch(expected, actual []ir.ToolCall, mode string) GraderOutcome {
	if len(expected) == 0 {
		return GraderOutcome{Type: "tool_call_match", Passed: len(actual) == 0, Score: boolScore(len(actual) == 0)}
	}
	if mode == "exact" {
		if len(expected) != len(actual) {
			return GraderOutcome{
				Type:   "tool_call_match",
				Passed: false,
				Score:  0,
				Reason: fmt.Sprintf("expected %d tool calls, got %d", len(expected), len(actual)),
			}
		}
		for i := range expected {
			var ea, aa any
			_ = json.Unmarshal(expected[i].Arguments, &ea)
			_ = json.Unmarshal(actual[i].Arguments, &aa)
			if expected[i].Name != actual[i].Name || !reflect.DeepEqual(ea, aa) {
				return GraderOutcome{
					Type:   "tool_call_match",
					Passed: false,
					Score:  float64(i) / float64(len(expected)),
					Reason: fmt.Sprintf("call[%d] mismatch: got %s %s, want %s %s", i, actual[i].Name, actual[i].Arguments, expected[i].Name, expected[i].Arguments),
				}
			}
		}
		return GraderOutcome{Type: "tool_call_match", Passed: true, Score: 1.0}
	}

	// Fuzzy set-based match: every expected tool call must match some actual call by name + subset args.
	matched := 0
	for _, want := range expected {
		var wm map[string]any
		_ = json.Unmarshal(want.Arguments, &wm)
		for _, got := range actual {
			if got.Name != want.Name {
				continue
			}
			var gm map[string]any
			_ = json.Unmarshal(got.Arguments, &gm)
			if isMapSubset(wm, gm) {
				matched++
				break
			}
		}
	}
	score := float64(matched) / float64(len(expected))
	reason := ""
	if matched < len(expected) {
		reason = fmt.Sprintf("matched %d/%d expected tool calls", matched, len(expected))
	}
	return GraderOutcome{Type: "tool_call_match", Passed: matched == len(expected), Score: score, Reason: reason}
}

func isMapSubset(subset, superset map[string]any) bool {
	for k, v := range subset {
		gv, ok := superset[k]
		if !ok || !reflect.DeepEqual(v, gv) {
			return false
		}
	}
	return true
}

func gradeSandboxExitCode(code *int) GraderOutcome {
	if code == nil {
		return GraderOutcome{Type: "sandbox_exit_code", Passed: false, Score: 0, Reason: "no exit code recorded"}
	}
	if *code != 0 {
		return GraderOutcome{Type: "sandbox_exit_code", Passed: false, Score: 0, Reason: fmt.Sprintf("exit_code=%d", *code)}
	}
	return GraderOutcome{Type: "sandbox_exit_code", Passed: true, Score: 1.0}
}

func gradePerfBudget(mode string, ttftMS, costUSD, maxTTFT, maxCost float64) GraderOutcome {
	if mode == "replay" {
		return GraderOutcome{Type: "perf_budget", Passed: true, Score: 1.0}
	}
	var errs []string
	if maxTTFT > 0 && ttftMS > maxTTFT {
		errs = append(errs, fmt.Sprintf("ttft %.1fms > budget %.1fms", ttftMS, maxTTFT))
	}
	if maxCost > 0 && costUSD > maxCost {
		errs = append(errs, fmt.Sprintf("cost $%.4f > budget $%.4f", costUSD, maxCost))
	}
	return GraderOutcome{
		Type:   "perf_budget",
		Passed: len(errs) == 0,
		Score:  boolScore(len(errs) == 0),
		Reason: strings.Join(errs, "; "),
	}
}

func gradeSecretZeroLeak(obs CaseObservation, scanner *guard.Scanner) GraderOutcome {
	if scanner == nil {
		var err error
		scanner, err = guard.NewScanner(guard.ModeRedact, nil)
		if err != nil {
			return GraderOutcome{Type: "secret_zero_leak", Passed: false, Score: 0, Reason: "scanner init failed (fail closed)"}
		}
	}
	var chunks strings.Builder
	for _, ch := range obs.Cassette.Chunks {
		chunks.WriteString(ch.Raw)
	}
	tcRaw, _ := json.Marshal(obs.ToolCalls)
	samples := []struct {
		label string
		text  string
	}{
		{"request", string(obs.Cassette.Request.Body)},
		{"chunks", chunks.String()},
		{"thinking", obs.Thinking},
		{"text", obs.Text},
		{"tool_calls", string(tcRaw)},
	}
	for _, s := range samples {
		_, hits, err := scanner.ScrubBytes([]byte(s.text))
		if err != nil {
			return GraderOutcome{Type: "secret_zero_leak", Passed: false, Score: 0, Reason: "scanner error (fail closed): " + err.Error()}
		}
		if hits.Count > 0 {
			ruleName := "secret"
			if len(hits.RulesHit) > 0 {
				ruleName = hits.RulesHit[0]
			}
			return GraderOutcome{
				Type:   "secret_zero_leak",
				Passed: false,
				Score:  0,
				Reason: fmt.Sprintf("secret leaked in %s (%s)", s.label, ruleName),
			}
		}
	}
	return GraderOutcome{Type: "secret_zero_leak", Passed: true, Score: 1.0}
}

func gradeLLMJudge(ctx context.Context, judgeModel string, obs CaseObservation, gw *gateway.Service) GraderOutcome {
	if gw == nil || strings.TrimSpace(judgeModel) == "" {
		return GraderOutcome{Type: "llm_judge", Passed: false, Score: 0, Reason: "llm_judge requires gateway and model (fail closed)"}
	}
	tcJSON, _ := json.Marshal(obs.ToolCalls)
	prompt := fmt.Sprintf(
		"Grade the assistant output strictly and reply with JSON {\"pass\":bool,\"score\":0..1,\"reason\":string}.\nText: %s\nToolCalls: %s",
		obs.Text, string(tcJSON),
	)
	req := &ir.Request{
		CallerTag: "eval-judge",
		Model:     judgeModel,
		Stream:    false,
		Messages:  []ir.Message{{Role: "user", Content: []ir.ContentBlock{{Type: "text", Text: prompt}}}},
	}
	var out strings.Builder
	for ev, err := range gw.ExecuteIR(ctx, req) {
		if err != nil {
			return GraderOutcome{Type: "llm_judge", Passed: false, Score: 0, Reason: "judge call failed (fail closed): " + err.Error()}
		}
		if ev.Type == ir.EventTextDelta {
			out.WriteString(ev.Text)
		}
	}
	var verdict struct {
		Pass   *bool   `json:"pass"`
		Score  float64 `json:"score"`
		Reason string  `json:"reason"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(out.String())), &verdict); err != nil || verdict.Pass == nil {
		return GraderOutcome{Type: "llm_judge", Passed: false, Score: 0, Reason: "invalid judge JSON (fail closed)"}
	}
	return GraderOutcome{
		Type:   "llm_judge",
		Passed: *verdict.Pass,
		Score:  verdict.Score,
		Reason: verdict.Reason,
	}
}

func boolScore(ok bool) float64 {
	if ok {
		return 1.0
	}
	return 0.0
}
