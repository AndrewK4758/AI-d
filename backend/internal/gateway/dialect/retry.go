package dialect

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/ak/aid/backend/internal/gateway/ir"
)

const MalformedToolRetryReminder = "Your previous tool call was malformed JSON. Emit a valid tool call matching the declared JSON schema."

// BuildToolCallGBNF constructs a deterministic llama.cpp GBNF grammar matching
// a JSON object with a declared tool name and JSON-object arguments.
func BuildToolCallGBNF(tools []ir.ToolDef) string {
	var names []string
	seen := make(map[string]bool, len(tools))
	for _, t := range tools {
		if t.Name == "" || seen[t.Name] {
			continue
		}
		seen[t.Name] = true
		esc := strings.ReplaceAll(t.Name, `\`, `\\`)
		esc = strings.ReplaceAll(esc, `"`, `\"`)
		names = append(names, `"\"`+esc+`\""`)
	}
	nameRule := "string"
	if len(names) > 0 {
		nameRule = strings.Join(names, " | ")
	}
	return strings.Join([]string{
		`root ::= "{" ws "\"name\"" ws ":" ws toolname ws "," ws "\"arguments\"" ws ":" ws object ws "}"`,
		"toolname ::= " + nameRule,
		`object ::= "{" ws ( pair ( ws "," ws pair )* )? ws "}"`,
		`pair ::= string ws ":" ws value`,
		`array ::= "[" ws ( value ( ws "," ws value )* )? ws "]"`,
		`value ::= object | array | string | number | ("true" | "false" | "null")`,
		`string ::= "\"" ( [^"\\\x7F\x00-\x1F] | "\\" ( ["\\/bfnrt] | "u" [0-9a-fA-F]{4} ) )* "\""`,
		`number ::= ("-"? ([0-9] | [1-9][0-9]*)) ("." [0-9]+)? ([eE] [-+]? [0-9]+)?`,
		`ws ::= [ \t\n\r]*`,
	}, "\n")
}

// BuildConstrainedRetryBody derives a single-shot constrained recovery payload
// from the attempt-0 upstream body. System and prior historical messages remain
// verbatim; a corrective reminder is appended strictly at the tail. Tool defs
// keep canonical order with strict:true on OpenAI dialects, tool selection is
// forced, temperature is pinned to 0, and llama.cpp receives a GBNF grammar
// only for text-embedded markup failures when the caller did not supply one.
func BuildConstrainedRetryBody(raw []byte, req *ir.Request, egress ir.Dialect, driver string, attachGBNF bool) ([]byte, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		return nil, fmt.Errorf("parse retry body: %w", err)
	}
	zeroTemp := json.RawMessage(`0`)
	var tools []ir.ToolDef
	if req != nil {
		tools = req.Tools
	}

	switch egress {
	case ir.DialectAnthropic:
		var msgs []json.RawMessage
		if prev, ok := top["messages"]; ok && len(prev) > 0 {
			if err := json.Unmarshal(prev, &msgs); err != nil {
				return nil, fmt.Errorf("parse anthropic messages for retry: %w", err)
			}
		}
		tail, _ := json.Marshal(map[string]any{
			"role":    "user",
			"content": []map[string]any{{"type": "text", "text": MalformedToolRetryReminder}},
		})
		msgs = append(msgs, tail)
		b, err := json.Marshal(msgs)
		if err != nil {
			return nil, err
		}
		top["messages"] = b
		top["tool_choice"] = json.RawMessage(`{"type":"any"}`)
		top["temperature"] = zeroTemp

	case ir.DialectGemini:
		var contents []json.RawMessage
		if prev, ok := top["contents"]; ok && len(prev) > 0 {
			if err := json.Unmarshal(prev, &contents); err != nil {
				return nil, fmt.Errorf("parse gemini contents for retry: %w", err)
			}
		}
		tail, _ := json.Marshal(map[string]any{
			"role":  "user",
			"parts": []map[string]any{{"text": MalformedToolRetryReminder}},
		})
		contents = append(contents, tail)
		b, err := json.Marshal(contents)
		if err != nil {
			return nil, err
		}
		top["contents"] = b
		top["toolConfig"] = json.RawMessage(`{"functionCallingConfig":{"mode":"ANY"}}`)
		genCfg := map[string]json.RawMessage{}
		if prev, ok := top["generationConfig"]; ok && len(prev) > 0 {
			if err := json.Unmarshal(prev, &genCfg); err != nil {
				return nil, fmt.Errorf("parse gemini generationConfig for retry: %w", err)
			}
		}
		genCfg["temperature"] = zeroTemp
		gb, err := json.Marshal(genCfg)
		if err != nil {
			return nil, err
		}
		top["generationConfig"] = gb

	case ir.DialectOpenAIResponses:
		var items []json.RawMessage
		if prev, ok := top["input"]; ok && len(prev) > 0 {
			var plain string
			if err := json.Unmarshal(prev, &plain); err == nil {
				orig, _ := json.Marshal(map[string]any{"role": "user", "content": plain})
				items = append(items, orig)
			} else if err := json.Unmarshal(prev, &items); err != nil {
				return nil, fmt.Errorf("parse responses input for retry: %w", err)
			}
		}
		tail, _ := json.Marshal(map[string]any{"role": "user", "content": MalformedToolRetryReminder})
		items = append(items, tail)
		ib, err := json.Marshal(items)
		if err != nil {
			return nil, err
		}
		top["input"] = ib
		if rawTools, ok := top["tools"]; ok && len(rawTools) > 0 {
			var tlist []map[string]json.RawMessage
			if err := json.Unmarshal(rawTools, &tlist); err == nil {
				for i := range tlist {
					tlist[i]["strict"] = json.RawMessage(`true`)
				}
				if tb, err := json.Marshal(tlist); err == nil {
					top["tools"] = tb
				}
			}
		}
		top["tool_choice"] = json.RawMessage(`"required"`)
		top["temperature"] = zeroTemp

	default: // OpenAI Chat
		var msgs []json.RawMessage
		if prev, ok := top["messages"]; ok && len(prev) > 0 {
			if err := json.Unmarshal(prev, &msgs); err != nil {
				return nil, fmt.Errorf("parse openai messages for retry: %w", err)
			}
		}
		tail, _ := json.Marshal(map[string]any{"role": "user", "content": MalformedToolRetryReminder})
		msgs = append(msgs, tail)
		mb, err := json.Marshal(msgs)
		if err != nil {
			return nil, err
		}
		top["messages"] = mb
		if rawTools, ok := top["tools"]; ok && len(rawTools) > 0 {
			var tlist []map[string]json.RawMessage
			if err := json.Unmarshal(rawTools, &tlist); err == nil {
				for i := range tlist {
					var fn map[string]json.RawMessage
					if rawFn, hasFn := tlist[i]["function"]; hasFn && json.Unmarshal(rawFn, &fn) == nil {
						fn["strict"] = json.RawMessage(`true`)
						if fb, err := json.Marshal(fn); err == nil {
							tlist[i]["function"] = fb
						}
					}
				}
				if tb, err := json.Marshal(tlist); err == nil {
					top["tools"] = tb
				}
			}
		}
		top["tool_choice"] = json.RawMessage(`"required"`)
		top["temperature"] = zeroTemp
		if strings.ToLower(driver) == "llamacpp" && attachGBNF {
			if _, hasGrammar := top["grammar"]; !hasGrammar || string(top["grammar"]) == "null" || string(top["grammar"]) == `""` {
				gb, _ := json.Marshal(BuildToolCallGBNF(tools))
				top["grammar"] = gb
			}
		}
	}

	return json.Marshal(top)
}

// ExtractAnthropicNonStream extracts thinking, text, raw tool_use calls, and
// usage metrics from a non-streaming Anthropic Messages JSON response.
func ExtractAnthropicNonStream(raw []byte) OpenAINonStreamResult {
	var r struct {
		Content []struct {
			Type     string          `json:"type"`
			Text     string          `json:"text"`
			Thinking string          `json:"thinking"`
			ID       string          `json:"id"`
			Name     string          `json:"name"`
			Input    json.RawMessage `json:"input"`
		} `json:"content"`
		Usage struct {
			InputTokens          int64 `json:"input_tokens"`
			OutputTokens         int64 `json:"output_tokens"`
			CacheReadInputTokens int64 `json:"cache_read_input_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return OpenAINonStreamResult{Text: string(raw)}
	}
	var thinking, text strings.Builder
	var calls []ir.ToolCall
	for idx, c := range r.Content {
		switch c.Type {
		case "thinking":
			thinking.WriteString(c.Thinking)
		case "text":
			text.WriteString(c.Text)
		case "tool_use":
			id := c.ID
			if id == "" {
				id = fmt.Sprintf("call_%d", idx)
			}
			args := c.Input
			if len(strings.TrimSpace(string(args))) == 0 {
				args = json.RawMessage(`{}`)
			}
			calls = append(calls, ir.ToolCall{ID: id, Name: c.Name, Arguments: args})
		}
	}
	return OpenAINonStreamResult{
		Thinking:  thinking.String(),
		Text:      text.String(),
		ToolCalls: calls,
		Usage: ir.UsageMetrics{
			InputTokens:       r.Usage.InputTokens,
			OutputTokens:      r.Usage.OutputTokens,
			CachedInputTokens: r.Usage.CacheReadInputTokens,
		},
	}
}

// ExtractOpenAIResponsesNonStream extracts reasoning, text, raw function_call
// items, and usage metrics from a non-streaming OpenAI /v1/responses body.
func ExtractOpenAIResponsesNonStream(raw []byte) OpenAINonStreamResult {
	var r struct {
		Output []struct {
			Type    string `json:"type"`
			Summary []struct {
				Text string `json:"text"`
			} `json:"summary"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
			CallID    string `json:"call_id"`
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		} `json:"output"`
		Usage struct {
			InputTokens        int64 `json:"input_tokens"`
			OutputTokens       int64 `json:"output_tokens"`
			InputTokensDetails struct {
				CachedTokens int64 `json:"cached_tokens"`
			} `json:"input_tokens_details"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return OpenAINonStreamResult{Text: string(raw)}
	}
	var thinking, text strings.Builder
	var calls []ir.ToolCall
	for idx, it := range r.Output {
		switch it.Type {
		case "reasoning":
			for _, sm := range it.Summary {
				thinking.WriteString(sm.Text)
			}
		case "message":
			for _, c := range it.Content {
				text.WriteString(c.Text)
			}
		case "function_call":
			id := it.CallID
			if id == "" {
				id = fmt.Sprintf("call_%d", idx)
			}
			args := strings.TrimSpace(it.Arguments)
			if args == "" {
				args = "{}"
			}
			calls = append(calls, ir.ToolCall{ID: id, Name: it.Name, Arguments: json.RawMessage(args)})
		}
	}
	return OpenAINonStreamResult{
		Thinking:  thinking.String(),
		Text:      text.String(),
		ToolCalls: calls,
		Usage: ir.UsageMetrics{
			InputTokens:       r.Usage.InputTokens,
			OutputTokens:      r.Usage.OutputTokens,
			CachedInputTokens: r.Usage.InputTokensDetails.CachedTokens,
		},
	}
}

// ExtractGeminiNonStream extracts thoughts, text, raw functionCall parts, and
// usageMetadata from a non-streaming Gemini generateContent JSON response.
func ExtractGeminiNonStream(raw []byte) OpenAINonStreamResult {
	var r struct {
		Candidates []struct {
			Content struct {
				Parts []struct {
					Text         string `json:"text"`
					Thought      bool   `json:"thought"`
					FunctionCall *struct {
						ID   string          `json:"id"`
						Name string          `json:"name"`
						Args json.RawMessage `json:"args"`
					} `json:"functionCall"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
		UsageMetadata struct {
			PromptTokenCount        int64 `json:"promptTokenCount"`
			CandidatesTokenCount    int64 `json:"candidatesTokenCount"`
			CachedContentTokenCount int64 `json:"cachedContentTokenCount"`
		} `json:"usageMetadata"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return OpenAINonStreamResult{Text: string(raw)}
	}
	var thinking, text strings.Builder
	var calls []ir.ToolCall
	if len(r.Candidates) > 0 {
		for idx, p := range r.Candidates[0].Content.Parts {
			switch {
			case p.FunctionCall != nil:
				id := p.FunctionCall.ID
				if id == "" {
					id = fmt.Sprintf("call_gemini_%d", idx)
				}
				args := p.FunctionCall.Args
				if len(strings.TrimSpace(string(args))) == 0 {
					args = json.RawMessage(`{}`)
				}
				calls = append(calls, ir.ToolCall{ID: id, Name: p.FunctionCall.Name, Arguments: args})
			case p.Thought:
				thinking.WriteString(p.Text)
			case p.Text != "":
				text.WriteString(p.Text)
			}
		}
	}
	return OpenAINonStreamResult{
		Thinking:  thinking.String(),
		Text:      text.String(),
		ToolCalls: calls,
		Usage: ir.UsageMetrics{
			InputTokens:       r.UsageMetadata.PromptTokenCount,
			OutputTokens:      r.UsageMetadata.CandidatesTokenCount,
			CachedInputTokens: r.UsageMetadata.CachedContentTokenCount,
		},
	}
}
