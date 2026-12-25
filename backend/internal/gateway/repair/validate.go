package repair

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/ak/aid/backend/internal/gateway/ir"
)

// MalformedToolAttempt captures an unrepairable malformed tool call observed
// before any user-visible text byte was flushed.
type MalformedToolAttempt struct {
	Raw        string
	SourceKind string
	Reason     string
}

// ValidateToolCall validates a structured upstream tool call against declared
// tool schemas, attempting bounded JSON repair (single quotes, trailing commas,
// unescaped newlines, truncated closing braces) before failing loud.
func ValidateToolCall(tc ir.ToolCall, declared []ir.ToolDef) (ir.ToolCall, []string, error) {
	name := strings.TrimSpace(tc.Name)
	if name == "" {
		return ir.ToolCall{}, nil, fmt.Errorf("empty tool name")
	}
	tools := make(map[string]toolSchemaInfo, len(declared))
	for _, td := range declared {
		tools[td.Name] = parseRequiredFields(td.SchemaJSON)
	}
	schema, exists := tools[name]
	if !exists {
		return ir.ToolCall{}, nil, fmt.Errorf("undeclared tool %q", name)
	}

	rawArgs := strings.TrimSpace(string(tc.Arguments))
	if rawArgs == "" {
		rawArgs = "{}"
	}

	var applied []string
	var argsVal any
	if err := json.Unmarshal([]byte(rawArgs), &argsVal); err != nil {
		fixed, lexApplied := lexerFixJSON(rawArgs)
		applied = append(applied, lexApplied...)
		if err2 := json.Unmarshal([]byte(fixed), &argsVal); err2 != nil {
			closed, didClose := closeTruncatedJSON(fixed)
			if !didClose {
				return ir.ToolCall{}, nil, fmt.Errorf("invalid tool arguments json: %w", err)
			}
			if err3 := json.Unmarshal([]byte(closed), &argsVal); err3 != nil {
				return ir.ToolCall{}, nil, fmt.Errorf("invalid tool arguments json: %w", err3)
			}
			applied = append(applied, "missing_close_brace")
		}
	}

	argsMap, ok := argsVal.(map[string]any)
	if !ok || argsMap == nil {
		return ir.ToolCall{}, nil, fmt.Errorf("tool %q arguments must be a JSON object", name)
	}
	for _, reqKey := range schema.required {
		if _, present := argsMap[reqKey]; !present {
			return ir.ToolCall{}, nil, fmt.Errorf("tool %q missing required argument %q", name, reqKey)
		}
	}
	argsBytes, err := json.Marshal(argsMap)
	if err != nil {
		return ir.ToolCall{}, nil, fmt.Errorf("marshal normalized arguments: %w", err)
	}
	out := tc
	out.Name = name
	out.Arguments = argsBytes
	return out, applied, nil
}

func truncateMalformedPreview(s string, maxLen int) string {
	if maxLen <= 0 || len(s) <= maxLen {
		return s
	}
	return s[:maxLen] + "..."
}
