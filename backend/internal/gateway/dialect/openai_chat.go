package dialect

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/ak/aid/backend/internal/gateway/ir"
)

type oaiToolDef struct {
	Type     string `json:"type"`
	Function struct {
		Name        string          `json:"name"`
		Description string          `json:"description,omitempty"`
		Parameters  json.RawMessage `json:"parameters,omitempty"`
		Strict      bool            `json:"strict,omitempty"`
	} `json:"function"`
}

type oaiToolCall struct {
	Index    *int   `json:"index,omitempty"`
	ID       string `json:"id,omitempty"`
	Type     string `json:"type,omitempty"`
	Function struct {
		Name      string `json:"name,omitempty"`
		Arguments string `json:"arguments,omitempty"`
	} `json:"function"`
}

type oaiMessage struct {
	Role       string        `json:"role"`
	Content    any           `json:"content,omitempty"`
	ToolCallID string        `json:"tool_call_id,omitempty"`
	ToolCalls  []oaiToolCall `json:"tool_calls,omitempty"`
}

type oaiRequest struct {
	Model       string       `json:"model"`
	Messages    []oaiMessage `json:"messages"`
	Tools       []oaiToolDef `json:"tools,omitempty"`
	Stream      bool         `json:"stream,omitempty"`
	Temperature *float64     `json:"temperature,omitempty"`
	TopP        *float64     `json:"top_p,omitempty"`
	MaxTokens   *int         `json:"max_tokens,omitempty"`
	Stop        []string     `json:"stop,omitempty"`
	CachePrompt *bool        `json:"cache_prompt,omitempty"`
	SlotID      *int         `json:"slot_id,omitempty"`
}

func ParseOpenAIChatRequest(raw []byte) (*ir.Request, error) {
	var in oaiRequest
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, fmt.Errorf("parse openai chat request: %w", err)
	}
	req := &ir.Request{
		Model:  in.Model,
		Stream: in.Stream,
		Params: ir.GenerationParams{
			Temperature: in.Temperature,
			TopP:        in.TopP,
			MaxTokens:   in.MaxTokens,
			Stop:        in.Stop,
		},
	}
	for _, t := range in.Tools {
		req.Tools = append(req.Tools, ir.ToolDef{
			Name:        t.Function.Name,
			Description: t.Function.Description,
			SchemaJSON:  t.Function.Parameters,
			Strict:      t.Function.Strict,
		})
	}
	for _, m := range in.Messages {
		text := extractOAIContentText(m.Content)
		switch m.Role {
		case "system":
			if text != "" {
				req.System = append(req.System, ir.ContentBlock{Type: "text", Text: text})
			}
		case "tool":
			req.Messages = append(req.Messages, ir.Message{
				Role: "tool",
				Content: []ir.ContentBlock{{
					Type:   "tool_result",
					ToolID: m.ToolCallID,
					Text:   text,
				}},
			})
		default:
			var blocks []ir.ContentBlock
			if text != "" {
				blocks = append(blocks, ir.ContentBlock{Type: "text", Text: text})
			}
			for _, tc := range m.ToolCalls {
				args := json.RawMessage(tc.Function.Arguments)
				if len(args) == 0 {
					args = json.RawMessage(`{}`)
				}
				blocks = append(blocks, ir.ContentBlock{
					Type:     "tool_use",
					ToolID:   tc.ID,
					ToolName: tc.Function.Name,
					ArgsJSON: args,
				})
			}
			req.Messages = append(req.Messages, ir.Message{Role: m.Role, Content: blocks})
		}
	}
	req.PrefixHash, req.SystemToolsHash = ir.ComputePrefixHashes(req.System, req.Tools, req.Messages)
	return req, nil
}

func EncodeOpenAIChatRequest(req *ir.Request, cachePrompt *bool, slotID *int) ([]byte, error) {
	out := oaiRequest{
		Model:       req.Model,
		Stream:      req.Stream,
		Temperature: req.Params.Temperature,
		TopP:        req.Params.TopP,
		MaxTokens:   req.Params.MaxTokens,
		Stop:        req.Params.Stop,
		CachePrompt: cachePrompt,
		SlotID:      slotID,
	}
	if len(req.System) > 0 {
		var sb strings.Builder
		for _, b := range req.System {
			sb.WriteString(b.Text)
		}
		out.Messages = append(out.Messages, oaiMessage{Role: "system", Content: sb.String()})
	}
	for _, t := range req.Tools {
		var td oaiToolDef
		td.Type = "function"
		td.Function.Name = t.Name
		td.Function.Description = t.Description
		td.Function.Parameters = t.SchemaJSON
		td.Function.Strict = t.Strict
		out.Tools = append(out.Tools, td)
	}
	for _, m := range req.Messages {
		if m.Role == "tool" {
			for _, b := range m.Content {
				out.Messages = append(out.Messages, oaiMessage{
					Role:       "tool",
					ToolCallID: b.ToolID,
					Content:    b.Text,
				})
			}
			continue
		}
		var text strings.Builder
		var calls []oaiToolCall
		for _, b := range m.Content {
			switch b.Type {
			case "text":
				text.WriteString(b.Text)
			case "tool_use":
				var tc oaiToolCall
				tc.ID = b.ToolID
				tc.Type = "function"
				tc.Function.Name = b.ToolName
				tc.Function.Arguments = string(b.ArgsJSON)
				if tc.Function.Arguments == "" {
					tc.Function.Arguments = "{}"
				}
				calls = append(calls, tc)
			}
		}
		msg := oaiMessage{Role: m.Role, ToolCalls: calls}
		if text.Len() > 0 || len(calls) == 0 {
			msg.Content = text.String()
		}
		out.Messages = append(out.Messages, msg)
	}
	return json.Marshal(out)
}

type oaiStreamChunk struct {
	Choices []struct {
		Delta struct {
			Content          string        `json:"content,omitempty"`
			ReasoningContent string        `json:"reasoning_content,omitempty"`
			ToolCalls        []oaiToolCall `json:"tool_calls,omitempty"`
		} `json:"delta"`
		FinishReason *string `json:"finish_reason,omitempty"`
	} `json:"choices"`
	Usage *struct {
		PromptTokens        int64 `json:"prompt_tokens"`
		CompletionTokens    int64 `json:"completion_tokens"`
		PromptTokensDetails struct {
			CachedTokens int64 `json:"cached_tokens"`
		} `json:"prompt_tokens_details"`
	} `json:"usage,omitempty"`
}

// ParseOpenAISSEData extracts text, reasoning, tool calls, usage, and finish events.
func ParseOpenAISSEData(data string) ([]ir.StreamEvent, error) {
	trimmed := strings.TrimSpace(data)
	if trimmed == "" || trimmed == "[DONE]" {
		if trimmed == "[DONE]" {
			return []ir.StreamEvent{{Type: ir.EventDone, FinishReason: "stop"}}, nil
		}
		return nil, nil
	}
	var chunk oaiStreamChunk
	if err := json.Unmarshal([]byte(trimmed), &chunk); err != nil {
		return nil, err
	}
	var events []ir.StreamEvent
	if chunk.Usage != nil {
		events = append(events, ir.StreamEvent{
			Type: ir.EventUsage,
			Usage: &ir.UsageMetrics{
				InputTokens:       chunk.Usage.PromptTokens,
				OutputTokens:      chunk.Usage.CompletionTokens,
				CachedInputTokens: chunk.Usage.PromptTokensDetails.CachedTokens,
			},
		})
	}
	if len(chunk.Choices) > 0 {
		ch := chunk.Choices[0]
		if ch.Delta.ReasoningContent != "" {
			events = append(events, ir.StreamEvent{Type: ir.EventThinkingDelta, Text: ch.Delta.ReasoningContent})
		}
		if ch.Delta.Content != "" {
			events = append(events, ir.StreamEvent{Type: ir.EventTextDelta, Text: ch.Delta.Content})
		}
		for _, tc := range ch.Delta.ToolCalls {
			if tc.Function.Name != "" || tc.Function.Arguments != "" {
				events = append(events, ir.StreamEvent{
					Type: ir.EventToolCall,
					ToolCall: &ir.ToolCall{
						ID:        tc.ID,
						Name:      tc.Function.Name,
						Arguments: json.RawMessage(tc.Function.Arguments),
					},
				})
			}
		}
		if ch.FinishReason != nil && *ch.FinishReason != "" {
			events = append(events, ir.StreamEvent{Type: ir.EventDone, FinishReason: *ch.FinishReason})
		}
	}
	return events, nil
}

func EncodeOpenAISSEChunk(id, model string, ev ir.StreamEvent, toolIdx int) string {
	delta := map[string]any{}
	var finish any
	switch ev.Type {
	case ir.EventTextDelta:
		delta["content"] = ev.Text
	case ir.EventThinkingDelta:
		delta["reasoning_content"] = ev.Text
	case ir.EventToolCall:
		if ev.ToolCall == nil {
			return ""
		}
		delta["tool_calls"] = []map[string]any{{
			"index": toolIdx,
			"id":    ev.ToolCall.ID,
			"type":  "function",
			"function": map[string]any{
				"name":      ev.ToolCall.Name,
				"arguments": string(ev.ToolCall.Arguments),
			},
		}}
	case ir.EventDone:
		if ev.FinishReason != "" {
			finish = ev.FinishReason
		} else {
			finish = "stop"
		}
	default:
		return ""
	}
	payload := map[string]any{
		"id":      id,
		"object":  "chat.completion.chunk",
		"model":   model,
		"choices": []map[string]any{{"index": 0, "delta": delta, "finish_reason": finish}},
	}
	b, _ := json.Marshal(payload)
	return "data: " + string(b) + "\n\n"
}

func EncodeOpenAICompletionJSON(id, model, thinking, text string, calls []ir.ToolCall, usage ir.UsageMetrics) []byte {
	msg := map[string]any{
		"role":    "assistant",
		"content": text,
	}
	if thinking != "" {
		msg["reasoning_content"] = thinking
	}
	finish := "stop"
	if len(calls) > 0 {
		finish = "tool_calls"
		arr := make([]map[string]any, 0, len(calls))
		for _, tc := range calls {
			arr = append(arr, map[string]any{
				"id":   tc.ID,
				"type": "function",
				"function": map[string]any{
					"name":      tc.Name,
					"arguments": string(tc.Arguments),
				},
			})
		}
		msg["tool_calls"] = arr
	}
	b, _ := json.Marshal(map[string]any{
		"id":      id,
		"object":  "chat.completion",
		"model":   model,
		"choices": []map[string]any{{"index": 0, "message": msg, "finish_reason": finish}},
		"usage": map[string]any{
			"prompt_tokens":     usage.InputTokens,
			"completion_tokens": usage.OutputTokens,
			"total_tokens":      usage.InputTokens + usage.OutputTokens,
		},
	})
	return b
}

func extractOAIContentText(c any) string {
	switch v := c.(type) {
	case string:
		return v
	case []any:
		var sb strings.Builder
		for _, item := range v {
			if m, ok := item.(map[string]any); ok {
				if t, ok := m["text"].(string); ok {
					sb.WriteString(t)
				}
			}
		}
		return sb.String()
	default:
		return ""
	}
}
