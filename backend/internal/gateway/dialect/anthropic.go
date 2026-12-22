package dialect

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/ak/aid/backend/internal/gateway/ir"
)

type anthTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"input_schema,omitempty"`
}

type anthBlock struct {
	Type         string          `json:"type"`
	Text         string          `json:"text,omitempty"`
	Thinking     string          `json:"thinking,omitempty"`
	Signature    string          `json:"signature,omitempty"`
	ID           string          `json:"id,omitempty"`
	Name         string          `json:"name,omitempty"`
	Input        json.RawMessage `json:"input,omitempty"`
	ToolUseID    string          `json:"tool_use_id,omitempty"`
	Content      json.RawMessage `json:"content,omitempty"`
	IsError      bool            `json:"is_error,omitempty"`
	CacheControl json.RawMessage `json:"cache_control,omitempty"`
}

type anthMessage struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

type anthRequest struct {
	Model       string          `json:"model"`
	System      json.RawMessage `json:"system,omitempty"`
	Messages    []anthMessage   `json:"messages"`
	Tools       []anthTool      `json:"tools,omitempty"`
	MaxTokens   *int            `json:"max_tokens,omitempty"`
	Temperature *float64        `json:"temperature,omitempty"`
	TopP        *float64        `json:"top_p,omitempty"`
	TopK        *int            `json:"top_k,omitempty"`
	StopSeqs    []string        `json:"stop_sequences,omitempty"`
	Stream      bool            `json:"stream,omitempty"`
}

func ParseAnthropicRequest(raw []byte) (*ir.Request, error) {
	var in anthRequest
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, fmt.Errorf("parse anthropic request: %w", err)
	}
	req := &ir.Request{
		Model:  in.Model,
		Stream: in.Stream,
		Params: ir.GenerationParams{
			MaxTokens:   in.MaxTokens,
			Temperature: in.Temperature,
			TopP:        in.TopP,
			TopK:        in.TopK,
			Stop:        in.StopSeqs,
		},
	}

	if len(in.System) > 0 {
		var sysStr string
		if err := json.Unmarshal(in.System, &sysStr); err == nil {
			req.System = []ir.ContentBlock{{Type: "text", Text: sysStr}}
		} else {
			var sysBlocks []anthBlock
			if err := json.Unmarshal(in.System, &sysBlocks); err == nil {
				for _, b := range sysBlocks {
					req.System = append(req.System, ir.ContentBlock{
						Type:      b.Type,
						Text:      b.Text,
						CacheCtrl: b.CacheControl,
					})
				}
			}
		}
	}

	for _, t := range in.Tools {
		req.Tools = append(req.Tools, ir.ToolDef{
			Name:        t.Name,
			Description: t.Description,
			SchemaJSON:  t.InputSchema,
		})
	}

	for _, m := range in.Messages {
		var str string
		if err := json.Unmarshal(m.Content, &str); err == nil {
			req.Messages = append(req.Messages, ir.Message{
				Role:    m.Role,
				Content: []ir.ContentBlock{{Type: "text", Text: str}},
			})
			continue
		}
		var blocks []anthBlock
		if err := json.Unmarshal(m.Content, &blocks); err != nil {
			continue
		}
		var irBlocks []ir.ContentBlock
		for _, b := range blocks {
			switch b.Type {
			case "text":
				irBlocks = append(irBlocks, ir.ContentBlock{Type: "text", Text: b.Text, CacheCtrl: b.CacheControl})
			case "thinking":
				irBlocks = append(irBlocks, ir.ContentBlock{Type: "thinking", Text: b.Thinking, Signature: b.Signature})
			case "tool_use":
				irBlocks = append(irBlocks, ir.ContentBlock{Type: "tool_use", ToolID: b.ID, ToolName: b.Name, ArgsJSON: b.Input})
			case "tool_result":
				txt := extractAnthToolResultText(b.Content)
				irBlocks = append(irBlocks, ir.ContentBlock{Type: "tool_result", ToolID: b.ToolUseID, Text: txt, IsError: b.IsError})
			}
		}
		req.Messages = append(req.Messages, ir.Message{Role: m.Role, Content: irBlocks})
	}

	req.PrefixHash, req.SystemToolsHash = ir.ComputePrefixHashes(req.System, req.Tools, req.Messages)
	return req, nil
}

func EncodeAnthropicRequest(req *ir.Request) ([]byte, error) {
	maxTokens := 4096
	if req.Params.MaxTokens != nil && *req.Params.MaxTokens > 0 {
		maxTokens = *req.Params.MaxTokens
	}
	out := map[string]any{
		"model":      req.Model,
		"max_tokens": maxTokens,
		"stream":     req.Stream,
	}
	if req.Params.Temperature != nil {
		out["temperature"] = *req.Params.Temperature
	}
	if req.Params.TopP != nil {
		out["top_p"] = *req.Params.TopP
	}
	if req.Params.TopK != nil {
		out["top_k"] = *req.Params.TopK
	}
	if len(req.Params.Stop) > 0 {
		out["stop_sequences"] = req.Params.Stop
	}
	if len(req.System) > 0 {
		sysBlocks := make([]anthBlock, 0, len(req.System))
		for _, b := range req.System {
			sysBlocks = append(sysBlocks, anthBlock{Type: "text", Text: b.Text, CacheControl: b.CacheCtrl})
		}
		out["system"] = sysBlocks
	}
	if len(req.Tools) > 0 {
		tools := make([]anthTool, 0, len(req.Tools))
		for _, t := range req.Tools {
			tools = append(tools, anthTool{Name: t.Name, Description: t.Description, InputSchema: t.SchemaJSON})
		}
		out["tools"] = tools
	}
	msgs := make([]map[string]any, 0, len(req.Messages))
	for _, m := range req.Messages {
		role := m.Role
		if role == "tool" {
			role = "user"
		}
		blocks := make([]anthBlock, 0, len(m.Content))
		for _, b := range m.Content {
			switch b.Type {
			case "text":
				blocks = append(blocks, anthBlock{Type: "text", Text: b.Text, CacheControl: b.CacheCtrl})
			case "thinking":
				blocks = append(blocks, anthBlock{Type: "thinking", Thinking: b.Text, Signature: b.Signature})
			case "tool_use":
				in := b.ArgsJSON
				if len(in) == 0 {
					in = json.RawMessage(`{}`)
				}
				blocks = append(blocks, anthBlock{Type: "tool_use", ID: b.ToolID, Name: b.ToolName, Input: in})
			case "tool_result":
				rawText, _ := json.Marshal(b.Text)
				blocks = append(blocks, anthBlock{Type: "tool_result", ToolUseID: b.ToolID, Content: rawText, IsError: b.IsError})
			}
		}
		msgs = append(msgs, map[string]any{"role": role, "content": blocks})
	}
	out["messages"] = msgs
	return json.Marshal(out)
}

func ParseAnthropicSSEEvent(eventName, data string) ([]ir.StreamEvent, error) {
	trimmed := strings.TrimSpace(data)
	if trimmed == "" {
		return nil, nil
	}
	var env struct {
		Type         string `json:"type"`
		ContentBlock *struct {
			Type  string          `json:"type"`
			ID    string          `json:"id"`
			Name  string          `json:"name"`
			Input json.RawMessage `json:"input"`
		} `json:"content_block"`
		Delta *struct {
			Type        string `json:"type"`
			Text        string `json:"text"`
			Thinking    string `json:"thinking"`
			Signature   string `json:"signature"`
			PartialJSON string `json:"partial_json"`
			StopReason  string `json:"stop_reason"`
		} `json:"delta"`
		Usage *struct {
			InputTokens          int64 `json:"input_tokens"`
			OutputTokens         int64 `json:"output_tokens"`
			CacheReadInputTokens int64 `json:"cache_read_input_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal([]byte(trimmed), &env); err != nil {
		return nil, err
	}
	t := env.Type
	if t == "" {
		t = eventName
	}
	var out []ir.StreamEvent
	switch t {
	case "content_block_start":
		if env.ContentBlock != nil && env.ContentBlock.Type == "tool_use" {
			out = append(out, ir.StreamEvent{
				Type: ir.EventToolCall,
				ToolCall: &ir.ToolCall{
					ID:        env.ContentBlock.ID,
					Name:      env.ContentBlock.Name,
					Arguments: env.ContentBlock.Input,
				},
			})
		}
	case "content_block_delta":
		if env.Delta != nil {
			switch env.Delta.Type {
			case "text_delta":
				if env.Delta.Text != "" {
					out = append(out, ir.StreamEvent{Type: ir.EventTextDelta, Text: env.Delta.Text})
				}
			case "thinking_delta":
				if env.Delta.Thinking != "" {
					out = append(out, ir.StreamEvent{Type: ir.EventThinkingDelta, Text: env.Delta.Thinking, Signature: env.Delta.Signature})
				}
			}
		}
	case "message_delta":
		if env.Usage != nil {
			out = append(out, ir.StreamEvent{
				Type: ir.EventUsage,
				Usage: &ir.UsageMetrics{
					InputTokens:       env.Usage.InputTokens,
					OutputTokens:      env.Usage.OutputTokens,
					CachedInputTokens: env.Usage.CacheReadInputTokens,
				},
			})
		}
		if env.Delta != nil && env.Delta.StopReason != "" {
			out = append(out, ir.StreamEvent{Type: ir.EventDone, FinishReason: env.Delta.StopReason})
		}
	case "message_stop":
		out = append(out, ir.StreamEvent{Type: ir.EventDone, FinishReason: "end_turn"})
	}
	return out, nil
}

// AnthropicStreamEncoder translates IR stream events into compliant Anthropic SSE frames.
type AnthropicStreamEncoder struct {
	msgID        string
	model        string
	started      bool
	activeIdx    int
	activeType   string // "" | "thinking" | "text"
	sawToolCall  bool
	stopped      bool
	outputTokens int64
}

func NewAnthropicStreamEncoder(msgID, model string) *AnthropicStreamEncoder {
	return &AnthropicStreamEncoder{msgID: msgID, model: model}
}

func (e *AnthropicStreamEncoder) Encode(ev ir.StreamEvent) string {
	var sb strings.Builder
	if !e.started {
		e.started = true
		sb.WriteString(formatAnthSSE("message_start", map[string]any{
			"type": "message_start",
			"message": map[string]any{
				"id":      e.msgID,
				"type":    "message",
				"role":    "assistant",
				"model":   e.model,
				"content": []any{},
			},
		}))
	}

	closeActive := func() {
		if e.activeType != "" {
			sb.WriteString(formatAnthSSE("content_block_stop", map[string]any{
				"type":  "content_block_stop",
				"index": e.activeIdx,
			}))
			e.activeIdx++
			e.activeType = ""
		}
	}

	switch ev.Type {
	case ir.EventThinkingDelta:
		if e.activeType != "thinking" {
			closeActive()
			e.activeType = "thinking"
			sb.WriteString(formatAnthSSE("content_block_start", map[string]any{
				"type":          "content_block_start",
				"index":         e.activeIdx,
				"content_block": map[string]any{"type": "thinking", "thinking": ""},
			}))
		}
		sb.WriteString(formatAnthSSE("content_block_delta", map[string]any{
			"type":  "content_block_delta",
			"index": e.activeIdx,
			"delta": map[string]any{"type": "thinking_delta", "thinking": ev.Text},
		}))
	case ir.EventTextDelta:
		if e.activeType != "text" {
			closeActive()
			e.activeType = "text"
			sb.WriteString(formatAnthSSE("content_block_start", map[string]any{
				"type":          "content_block_start",
				"index":         e.activeIdx,
				"content_block": map[string]any{"type": "text", "text": ""},
			}))
		}
		sb.WriteString(formatAnthSSE("content_block_delta", map[string]any{
			"type":  "content_block_delta",
			"index": e.activeIdx,
			"delta": map[string]any{"type": "text_delta", "text": ev.Text},
		}))
	case ir.EventToolCall:
		if ev.ToolCall == nil {
			return sb.String()
		}
		closeActive()
		e.sawToolCall = true
		argsStr := string(ev.ToolCall.Arguments)
		if argsStr == "" {
			argsStr = "{}"
		}
		sb.WriteString(formatAnthSSE("content_block_start", map[string]any{
			"type":  "content_block_start",
			"index": e.activeIdx,
			"content_block": map[string]any{
				"type":  "tool_use",
				"id":    ev.ToolCall.ID,
				"name":  ev.ToolCall.Name,
				"input": map[string]any{},
			},
		}))
		sb.WriteString(formatAnthSSE("content_block_delta", map[string]any{
			"type":  "content_block_delta",
			"index": e.activeIdx,
			"delta": map[string]any{"type": "input_json_delta", "partial_json": argsStr},
		}))
		sb.WriteString(formatAnthSSE("content_block_stop", map[string]any{
			"type":  "content_block_stop",
			"index": e.activeIdx,
		}))
		e.activeIdx++
	case ir.EventUsage:
		if ev.Usage != nil {
			e.outputTokens = ev.Usage.OutputTokens
		}
	case ir.EventDone:
		if e.stopped {
			return sb.String()
		}
		e.stopped = true
		closeActive()
		stopReason := "end_turn"
		if e.sawToolCall {
			stopReason = "tool_use"
		}
		sb.WriteString(formatAnthSSE("message_delta", map[string]any{
			"type":  "message_delta",
			"delta": map[string]any{"stop_reason": stopReason},
			"usage": map[string]any{"output_tokens": e.outputTokens},
		}))
		sb.WriteString(formatAnthSSE("message_stop", map[string]any{"type": "message_stop"}))
	}
	return sb.String()
}

func EncodeAnthropicJSON(msgID, model, thinking, text string, calls []ir.ToolCall, usage ir.UsageMetrics) []byte {
	content := make([]map[string]any, 0, 2+len(calls))
	if thinking != "" {
		content = append(content, map[string]any{"type": "thinking", "thinking": thinking})
	}
	if text != "" {
		content = append(content, map[string]any{"type": "text", "text": text})
	}
	stopReason := "end_turn"
	for _, tc := range calls {
		stopReason = "tool_use"
		var parsed any
		if err := json.Unmarshal(tc.Arguments, &parsed); err != nil {
			parsed = map[string]any{}
		}
		content = append(content, map[string]any{
			"type":  "tool_use",
			"id":    tc.ID,
			"name":  tc.Name,
			"input": parsed,
		})
	}
	b, _ := json.Marshal(map[string]any{
		"id":          msgID,
		"type":        "message",
		"role":        "assistant",
		"model":       model,
		"content":     content,
		"stop_reason": stopReason,
		"usage": map[string]any{
			"input_tokens":  usage.InputTokens,
			"output_tokens": usage.OutputTokens,
		},
	})
	return b
}

func formatAnthSSE(event string, payload any) string {
	b, _ := json.Marshal(payload)
	return "event: " + event + "\ndata: " + string(b) + "\n\n"
}

func extractAnthToolResultText(raw json.RawMessage) string {
	var str string
	if err := json.Unmarshal(raw, &str); err == nil {
		return str
	}
	var blocks []anthBlock
	if err := json.Unmarshal(raw, &blocks); err == nil {
		var sb strings.Builder
		for _, b := range blocks {
			sb.WriteString(b.Text)
		}
		return sb.String()
	}
	return ""
}
