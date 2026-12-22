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
	Model            string       `json:"model"`
	Messages         []oaiMessage `json:"messages"`
	Tools            []oaiToolDef `json:"tools,omitempty"`
	Stream           bool         `json:"stream,omitempty"`
	Temperature      *float64     `json:"temperature,omitempty"`
	TopP             *float64     `json:"top_p,omitempty"`
	TopK             *int         `json:"top_k,omitempty"`
	MinP             *float64     `json:"min_p,omitempty"`
	RepeatPenalty    *float64     `json:"repeat_penalty,omitempty"`
	PresencePenalty  *float64     `json:"presence_penalty,omitempty"`
	FrequencyPenalty *float64     `json:"frequency_penalty,omitempty"`
	MaxTokens        *int         `json:"max_tokens,omitempty"`
	Seed             *int         `json:"seed,omitempty"`
	Stop             []string     `json:"stop,omitempty"`
	CachePrompt      *bool        `json:"cache_prompt,omitempty"`
	SlotID           *int         `json:"slot_id,omitempty"`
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
			Temperature:      in.Temperature,
			TopP:             in.TopP,
			TopK:             in.TopK,
			MinP:             in.MinP,
			RepeatPenalty:    in.RepeatPenalty,
			PresencePenalty:  in.PresencePenalty,
			FrequencyPenalty: in.FrequencyPenalty,
			MaxTokens:        in.MaxTokens,
			Seed:             in.Seed,
			Stop:             in.Stop,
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
		Model:            req.Model,
		Stream:           req.Stream,
		Temperature:      req.Params.Temperature,
		TopP:             req.Params.TopP,
		TopK:             req.Params.TopK,
		MinP:             req.Params.MinP,
		RepeatPenalty:    req.Params.RepeatPenalty,
		PresencePenalty:  req.Params.PresencePenalty,
		FrequencyPenalty: req.Params.FrequencyPenalty,
		MaxTokens:        req.Params.MaxTokens,
		Seed:             req.Params.Seed,
		Stop:             req.Params.Stop,
		CachePrompt:      cachePrompt,
		SlotID:           slotID,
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
			Reasoning        string        `json:"reasoning,omitempty"`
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

type oaiToolAccum struct {
	id   string
	name string
	args strings.Builder
}

// OpenAIStreamParser incrementally assembles fragmented OpenAI delta.tool_calls
// chunks across SSE frames and deduplicates finish_reason vs [DONE] into a
// single EventDone after trailing usage chunks arrive.
type OpenAIStreamParser struct {
	tools         map[int]*oaiToolAccum
	order         []int
	pendingFinish string
	doneEmitted   bool
}

func NewOpenAIStreamParser() *OpenAIStreamParser {
	return &OpenAIStreamParser{}
}

func (p *OpenAIStreamParser) Feed(data string) ([]ir.StreamEvent, error) {
	trimmed := strings.TrimSpace(data)
	if trimmed == "" {
		return nil, nil
	}
	if trimmed == "[DONE]" {
		events := p.flushTools()
		if !p.doneEmitted {
			reason := p.pendingFinish
			if reason == "" {
				reason = "stop"
			}
			p.doneEmitted = true
			p.pendingFinish = ""
			events = append(events, ir.StreamEvent{Type: ir.EventDone, FinishReason: reason})
		}
		return events, nil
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
		reasoning := ch.Delta.ReasoningContent
		if reasoning == "" {
			reasoning = ch.Delta.Reasoning
		}
		if reasoning != "" {
			events = append(events, ir.StreamEvent{Type: ir.EventThinkingDelta, Text: reasoning})
		}
		if ch.Delta.Content != "" {
			events = append(events, ir.StreamEvent{Type: ir.EventTextDelta, Text: ch.Delta.Content})
		}
		for _, tc := range ch.Delta.ToolCalls {
			idx := 0
			if tc.Index != nil {
				idx = *tc.Index
			}
			if p.tools == nil {
				p.tools = make(map[int]*oaiToolAccum)
			}
			acc, ok := p.tools[idx]
			if !ok {
				acc = &oaiToolAccum{}
				p.tools[idx] = acc
				p.order = append(p.order, idx)
			}
			if tc.ID != "" {
				acc.id = tc.ID
			}
			if tc.Function.Name != "" {
				acc.name = tc.Function.Name
			}
			if tc.Function.Arguments != "" {
				acc.args.WriteString(tc.Function.Arguments)
			}
		}
		if ch.FinishReason != nil && *ch.FinishReason != "" {
			events = append(events, p.flushTools()...)
			p.pendingFinish = *ch.FinishReason
		}
	}
	return events, nil
}

func (p *OpenAIStreamParser) Flush() []ir.StreamEvent {
	hadTools := len(p.order) > 0
	events := p.flushTools()
	if !p.doneEmitted && (p.pendingFinish != "" || hadTools) {
		reason := p.pendingFinish
		if reason == "" {
			reason = "stop"
		}
		p.doneEmitted = true
		p.pendingFinish = ""
		events = append(events, ir.StreamEvent{Type: ir.EventDone, FinishReason: reason})
	}
	return events
}

func (p *OpenAIStreamParser) flushTools() []ir.StreamEvent {
	if len(p.order) == 0 {
		return nil
	}
	events := make([]ir.StreamEvent, 0, len(p.order))
	for _, idx := range p.order {
		acc := p.tools[idx]
		id := acc.id
		if id == "" {
			id = fmt.Sprintf("call_%d", idx)
		}
		args := strings.TrimSpace(acc.args.String())
		if args == "" {
			args = "{}"
		}
		events = append(events, ir.StreamEvent{
			Type: ir.EventToolCall,
			ToolCall: &ir.ToolCall{
				ID:        id,
				Name:      acc.name,
				Arguments: json.RawMessage(args),
			},
		})
	}
	p.tools = nil
	p.order = nil
	return events
}

// OpenAINonStreamResult captures thinking, text, structured tool calls, and
// usage metrics from a non-streaming completion response.
type OpenAINonStreamResult struct {
	Thinking  string
	Text      string
	ToolCalls []ir.ToolCall
	Usage     ir.UsageMetrics
}

// ExtractOpenAINonStream parses reasoning_content (or reasoning), content,
// structured tool_calls, and token usage from an OpenAI-compatible JSON body.
func ExtractOpenAINonStream(raw []byte) OpenAINonStreamResult {
	var r struct {
		Choices []struct {
			Message struct {
				Content          string        `json:"content"`
				ReasoningContent string        `json:"reasoning_content"`
				Reasoning        string        `json:"reasoning"`
				ToolCalls        []oaiToolCall `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
		Usage struct {
			PromptTokens        int64 `json:"prompt_tokens"`
			CompletionTokens    int64 `json:"completion_tokens"`
			PromptTokensDetails struct {
				CachedTokens int64 `json:"cached_tokens"`
			} `json:"prompt_tokens_details"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &r); err != nil || len(r.Choices) == 0 {
		return OpenAINonStreamResult{Text: string(raw)}
	}
	msg := r.Choices[0].Message
	thinking := msg.ReasoningContent
	if thinking == "" {
		thinking = msg.Reasoning
	}
	var calls []ir.ToolCall
	for idx, tc := range msg.ToolCalls {
		id := tc.ID
		if id == "" {
			id = fmt.Sprintf("call_%d", idx)
		}
		args := strings.TrimSpace(tc.Function.Arguments)
		if args == "" {
			args = "{}"
		}
		calls = append(calls, ir.ToolCall{
			ID:        id,
			Name:      tc.Function.Name,
			Arguments: json.RawMessage(args),
		})
	}
	return OpenAINonStreamResult{
		Thinking:  thinking,
		Text:      msg.Content,
		ToolCalls: calls,
		Usage: ir.UsageMetrics{
			InputTokens:       r.Usage.PromptTokens,
			OutputTokens:      r.Usage.CompletionTokens,
			CachedInputTokens: r.Usage.PromptTokensDetails.CachedTokens,
		},
	}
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
		reasoning := ch.Delta.ReasoningContent
		if reasoning == "" {
			reasoning = ch.Delta.Reasoning
		}
		if reasoning != "" {
			events = append(events, ir.StreamEvent{Type: ir.EventThinkingDelta, Text: reasoning})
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
