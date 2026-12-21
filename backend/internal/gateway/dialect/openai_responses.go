package dialect

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/ak/aid/backend/internal/gateway/ir"
)

type oaiRespTool struct {
	Type        string          `json:"type"`
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
	Strict      bool            `json:"strict,omitempty"`
}

type oaiRespRequest struct {
	Model              string          `json:"model"`
	Instructions       string          `json:"instructions,omitempty"`
	Input              json.RawMessage `json:"input"`
	Tools              []oaiRespTool   `json:"tools,omitempty"`
	Stream             bool            `json:"stream,omitempty"`
	Temperature        *float64        `json:"temperature,omitempty"`
	TopP               *float64        `json:"top_p,omitempty"`
	MaxOutputTokens    *int            `json:"max_output_tokens,omitempty"`
	PreviousResponseID string          `json:"previous_response_id,omitempty"`
	Reasoning          json.RawMessage `json:"reasoning,omitempty"`
}

// ParseOpenAIResponsesRequest parses an OpenAI /v1/responses body into Canonical IR,
// preserving previous_response_id and reasoning hints in VendorExtensions.
func ParseOpenAIResponsesRequest(raw []byte) (*ir.Request, error) {
	var in oaiRespRequest
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, fmt.Errorf("parse openai responses request: %w", err)
	}
	req := &ir.Request{
		Model:  in.Model,
		Stream: in.Stream,
		Params: ir.GenerationParams{
			Temperature: in.Temperature,
			TopP:        in.TopP,
			MaxTokens:   in.MaxOutputTokens,
		},
		VendorExtensions: map[string]json.RawMessage{},
	}
	if in.PreviousResponseID != "" {
		b, _ := json.Marshal(in.PreviousResponseID)
		req.VendorExtensions["previous_response_id"] = b
	}
	if len(in.Reasoning) > 0 {
		req.VendorExtensions["reasoning"] = in.Reasoning
	}
	if strings.TrimSpace(in.Instructions) != "" {
		req.System = append(req.System, ir.ContentBlock{Type: "text", Text: in.Instructions})
	}
	for _, t := range in.Tools {
		if t.Name == "" {
			continue
		}
		req.Tools = append(req.Tools, ir.ToolDef{
			Name:        t.Name,
			Description: t.Description,
			SchemaJSON:  t.Parameters,
			Strict:      t.Strict,
		})
	}

	if len(in.Input) > 0 {
		var plain string
		if err := json.Unmarshal(in.Input, &plain); err == nil {
			req.Messages = append(req.Messages, ir.Message{
				Role:    "user",
				Content: []ir.ContentBlock{{Type: "text", Text: plain}},
			})
		} else {
			var items []map[string]any
			if err := json.Unmarshal(in.Input, &items); err != nil {
				return nil, fmt.Errorf("parse responses input array: %w", err)
			}
			for _, it := range items {
				itType, _ := it["type"].(string)
				switch itType {
				case "function_call":
					callID, _ := it["call_id"].(string)
					name, _ := it["name"].(string)
					argsStr, _ := it["arguments"].(string)
					if argsStr == "" {
						argsStr = "{}"
					}
					req.Messages = append(req.Messages, ir.Message{
						Role: "assistant",
						Content: []ir.ContentBlock{{
							Type:     "tool_use",
							ToolID:   callID,
							ToolName: name,
							ArgsJSON: json.RawMessage(argsStr),
						}},
					})
				case "function_call_output":
					callID, _ := it["call_id"].(string)
					outStr, _ := it["output"].(string)
					req.Messages = append(req.Messages, ir.Message{
						Role: "tool",
						Content: []ir.ContentBlock{{
							Type:   "tool_result",
							ToolID: callID,
							Text:   outStr,
						}},
					})
				default:
					role, _ := it["role"].(string)
					if role == "" {
						role = "user"
					}
					text := extractOAIContentText(it["content"])
					if role == "system" || role == "developer" {
						if text != "" {
							req.System = append(req.System, ir.ContentBlock{Type: "text", Text: text})
						}
						continue
					}
					if text != "" {
						req.Messages = append(req.Messages, ir.Message{
							Role:    role,
							Content: []ir.ContentBlock{{Type: "text", Text: text}},
						})
					}
				}
			}
		}
	}
	req.PrefixHash, req.SystemToolsHash = ir.ComputePrefixHashes(req.System, req.Tools, req.Messages)
	return req, nil
}

// EncodeOpenAIResponsesRequest serializes Canonical IR back to /v1/responses format.
func EncodeOpenAIResponsesRequest(req *ir.Request) ([]byte, error) {
	var instr strings.Builder
	for _, b := range req.System {
		instr.WriteString(b.Text)
	}
	var tools []oaiRespTool
	for _, t := range req.Tools {
		tools = append(tools, oaiRespTool{
			Type:        "function",
			Name:        t.Name,
			Description: t.Description,
			Parameters:  t.SchemaJSON,
			Strict:      t.Strict,
		})
	}
	var inputItems []map[string]any
	for _, m := range req.Messages {
		for _, b := range m.Content {
			switch b.Type {
			case "tool_use":
				args := string(b.ArgsJSON)
				if args == "" {
					args = "{}"
				}
				inputItems = append(inputItems, map[string]any{
					"type":      "function_call",
					"call_id":   b.ToolID,
					"name":      b.ToolName,
					"arguments": args,
				})
			case "tool_result":
				inputItems = append(inputItems, map[string]any{
					"type":    "function_call_output",
					"call_id": b.ToolID,
					"output":  b.Text,
				})
			case "text":
				if b.Text != "" {
					inputItems = append(inputItems, map[string]any{
						"role":    m.Role,
						"content": b.Text,
					})
				}
			}
		}
	}
	inputRaw, _ := json.Marshal(inputItems)
	out := oaiRespRequest{
		Model:           req.Model,
		Instructions:    instr.String(),
		Input:           inputRaw,
		Tools:           tools,
		Stream:          req.Stream,
		Temperature:     req.Params.Temperature,
		TopP:            req.Params.TopP,
		MaxOutputTokens: req.Params.MaxTokens,
	}
	if prev, ok := req.VendorExtensions["previous_response_id"]; ok {
		_ = json.Unmarshal(prev, &out.PreviousResponseID)
	}
	if r, ok := req.VendorExtensions["reasoning"]; ok {
		out.Reasoning = r
	}
	return json.Marshal(out)
}

func EncodeOpenAIResponsesJSON(id, model, thinking, text string, calls []ir.ToolCall, usage ir.UsageMetrics) []byte {
	var output []map[string]any
	if thinking != "" {
		output = append(output, map[string]any{
			"type":    "reasoning",
			"id":      id + "_rs",
			"summary": []map[string]any{{"type": "summary_text", "text": thinking}},
		})
	}
	if text != "" || len(calls) == 0 {
		output = append(output, map[string]any{
			"type":   "message",
			"id":     id + "_msg",
			"role":   "assistant",
			"status": "completed",
			"content": []map[string]any{{
				"type": "output_text",
				"text": text,
			}},
		})
	}
	for _, tc := range calls {
		args := string(tc.Arguments)
		if args == "" {
			args = "{}"
		}
		output = append(output, map[string]any{
			"type":      "function_call",
			"call_id":   tc.ID,
			"name":      tc.Name,
			"arguments": args,
			"status":    "completed",
		})
	}
	b, _ := json.Marshal(map[string]any{
		"id":     id,
		"object": "response",
		"model":  model,
		"status": "completed",
		"output": output,
		"usage": map[string]any{
			"input_tokens":  usage.InputTokens,
			"output_tokens": usage.OutputTokens,
			"total_tokens":  usage.InputTokens + usage.OutputTokens,
			"input_tokens_details": map[string]any{
				"cached_tokens": usage.CachedInputTokens,
			},
		},
	})
	return b
}

// ParseOpenAIResponsesSSEEvent translates OpenAI Responses SSE frames into IR stream events.
func ParseOpenAIResponsesSSEEvent(eventName, data string) ([]ir.StreamEvent, error) {
	trimmed := strings.TrimSpace(data)
	if trimmed == "" || trimmed == "[DONE]" {
		if trimmed == "[DONE]" {
			return []ir.StreamEvent{{Type: ir.EventDone, FinishReason: "stop"}}, nil
		}
		return nil, nil
	}
	var raw map[string]any
	if err := json.Unmarshal([]byte(trimmed), &raw); err != nil {
		return nil, err
	}
	evType := eventName
	if evType == "" {
		evType, _ = raw["type"].(string)
	}
	switch evType {
	case "response.output_text.delta":
		if d, ok := raw["delta"].(string); ok && d != "" {
			return []ir.StreamEvent{{Type: ir.EventTextDelta, Text: d}}, nil
		}
	case "response.reasoning_summary_text.delta":
		if d, ok := raw["delta"].(string); ok && d != "" {
			return []ir.StreamEvent{{Type: ir.EventThinkingDelta, Text: d}}, nil
		}
	case "response.output_item.done":
		if item, ok := raw["item"].(map[string]any); ok {
			if itType, _ := item["type"].(string); itType == "function_call" {
				callID, _ := item["call_id"].(string)
				name, _ := item["name"].(string)
				argsStr, _ := item["arguments"].(string)
				if argsStr == "" {
					argsStr = "{}"
				}
				return []ir.StreamEvent{{
					Type: ir.EventToolCall,
					ToolCall: &ir.ToolCall{
						ID:        callID,
						Name:      name,
						Arguments: json.RawMessage(argsStr),
					},
				}}, nil
			}
		}
	case "response.completed":
		var out []ir.StreamEvent
		if resp, ok := raw["response"].(map[string]any); ok {
			if u, ok := resp["usage"].(map[string]any); ok {
				var metrics ir.UsageMetrics
				if v, ok := u["input_tokens"].(float64); ok {
					metrics.InputTokens = int64(v)
				}
				if v, ok := u["output_tokens"].(float64); ok {
					metrics.OutputTokens = int64(v)
				}
				if det, ok := u["input_tokens_details"].(map[string]any); ok {
					if v, ok := det["cached_tokens"].(float64); ok {
						metrics.CachedInputTokens = int64(v)
					}
				}
				out = append(out, ir.StreamEvent{Type: ir.EventUsage, Usage: &metrics})
			}
		}
		out = append(out, ir.StreamEvent{Type: ir.EventDone, FinishReason: "stop"})
		return out, nil
	}
	return nil, nil
}

type OpenAIResponsesStreamEncoder struct {
	id      string
	model   string
	started bool
	usage   ir.UsageMetrics
	calls   int
}

func NewOpenAIResponsesStreamEncoder(id, model string) *OpenAIResponsesStreamEncoder {
	return &OpenAIResponsesStreamEncoder{id: id, model: model}
}

func (e *OpenAIResponsesStreamEncoder) Encode(ev ir.StreamEvent) string {
	var sb strings.Builder
	writeEvent := func(name string, body map[string]any) {
		body["type"] = name
		b, _ := json.Marshal(body)
		sb.WriteString("event: " + name + "\ndata: " + string(b) + "\n\n")
	}
	if !e.started {
		e.started = true
		writeEvent("response.created", map[string]any{
			"response": map[string]any{"id": e.id, "object": "response", "model": e.model, "status": "in_progress"},
		})
	}
	switch ev.Type {
	case ir.EventThinkingDelta:
		writeEvent("response.reasoning_summary_text.delta", map[string]any{"delta": ev.Text})
	case ir.EventTextDelta:
		writeEvent("response.output_text.delta", map[string]any{"delta": ev.Text})
	case ir.EventToolCall:
		if ev.ToolCall != nil {
			e.calls++
			args := string(ev.ToolCall.Arguments)
			if args == "" {
				args = "{}"
			}
			writeEvent("response.output_item.done", map[string]any{
				"item": map[string]any{
					"type":      "function_call",
					"call_id":   ev.ToolCall.ID,
					"name":      ev.ToolCall.Name,
					"arguments": args,
					"status":    "completed",
				},
			})
		}
	case ir.EventUsage:
		if ev.Usage != nil {
			e.usage = *ev.Usage
		}
	case ir.EventDone:
		writeEvent("response.completed", map[string]any{
			"response": map[string]any{
				"id":     e.id,
				"object": "response",
				"model":  e.model,
				"status": "completed",
				"usage": map[string]any{
					"input_tokens":  e.usage.InputTokens,
					"output_tokens": e.usage.OutputTokens,
					"total_tokens":  e.usage.InputTokens + e.usage.OutputTokens,
				},
			},
		})
	}
	return sb.String()
}
