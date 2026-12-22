package dialect

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/ak/aid/backend/internal/gateway/ir"
)

type geminiPart struct {
	Text             string              `json:"text,omitempty"`
	Thought          bool                `json:"thought,omitempty"`
	FunctionCall     *geminiFuncCall     `json:"functionCall,omitempty"`
	FunctionResponse *geminiFuncResponse `json:"functionResponse,omitempty"`
}

type geminiFuncCall struct {
	ID   string         `json:"id,omitempty"`
	Name string         `json:"name"`
	Args map[string]any `json:"args,omitempty"`
}

type geminiFuncResponse struct {
	ID       string         `json:"id,omitempty"`
	Name     string         `json:"name"`
	Response map[string]any `json:"response,omitempty"`
}

type geminiContent struct {
	Role  string       `json:"role,omitempty"`
	Parts []geminiPart `json:"parts"`
}

type geminiToolDecl struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
}

type geminiGenerationConfig struct {
	Temperature      *float64 `json:"temperature,omitempty"`
	TopP             *float64 `json:"topP,omitempty"`
	TopK             *int     `json:"topK,omitempty"`
	PresencePenalty  *float64 `json:"presencePenalty,omitempty"`
	FrequencyPenalty *float64 `json:"frequencyPenalty,omitempty"`
	MaxOutputTokens  *int     `json:"maxOutputTokens,omitempty"`
	Seed             *int     `json:"seed,omitempty"`
	StopSequences    []string `json:"stopSequences,omitempty"`
}

type geminiRequest struct {
	SystemInstruction *geminiContent `json:"systemInstruction,omitempty"`
	Contents          []geminiContent `json:"contents"`
	Tools             []struct {
		FunctionDeclarations []geminiToolDecl `json:"functionDeclarations,omitempty"`
	} `json:"tools,omitempty"`
	GenerationConfig *geminiGenerationConfig `json:"generationConfig,omitempty"`
}

// ParseGeminiRequest parses a Gemini :generateContent / :streamGenerateContent JSON body.
func ParseGeminiRequest(model string, raw []byte) (*ir.Request, error) {
	var in geminiRequest
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, fmt.Errorf("parse gemini request: %w", err)
	}
	req := &ir.Request{Model: model}
	if in.GenerationConfig != nil {
		req.Params = ir.GenerationParams{
			Temperature:      in.GenerationConfig.Temperature,
			TopP:             in.GenerationConfig.TopP,
			TopK:             in.GenerationConfig.TopK,
			PresencePenalty:  in.GenerationConfig.PresencePenalty,
			FrequencyPenalty: in.GenerationConfig.FrequencyPenalty,
			MaxTokens:        in.GenerationConfig.MaxOutputTokens,
			Seed:             in.GenerationConfig.Seed,
			Stop:             in.GenerationConfig.StopSequences,
		}
	}
	if in.SystemInstruction != nil {
		for _, p := range in.SystemInstruction.Parts {
			if p.Text != "" {
				req.System = append(req.System, ir.ContentBlock{Type: "text", Text: p.Text})
			}
		}
	}
	for _, t := range in.Tools {
		for _, fd := range t.FunctionDeclarations {
			req.Tools = append(req.Tools, ir.ToolDef{
				Name:        fd.Name,
				Description: fd.Description,
				SchemaJSON:  fd.Parameters,
			})
		}
	}
	for _, c := range in.Contents {
		role := "user"
		if c.Role == "model" || c.Role == "assistant" {
			role = "assistant"
		}
		var blocks []ir.ContentBlock
		var toolResults []ir.ContentBlock
		for _, p := range c.Parts {
			switch {
			case p.FunctionCall != nil:
				argsBytes, _ := json.Marshal(p.FunctionCall.Args)
				if len(argsBytes) == 0 || string(argsBytes) == "null" {
					argsBytes = []byte("{}")
				}
				blocks = append(blocks, ir.ContentBlock{
					Type:     "tool_use",
					ToolID:   p.FunctionCall.ID,
					ToolName: p.FunctionCall.Name,
					ArgsJSON: argsBytes,
				})
			case p.FunctionResponse != nil:
				respBytes, _ := json.Marshal(p.FunctionResponse.Response)
				toolResults = append(toolResults, ir.ContentBlock{
					Type:     "tool_result",
					ToolID:   p.FunctionResponse.ID,
					ToolName: p.FunctionResponse.Name,
					Text:     string(respBytes),
				})
			case p.Thought:
				blocks = append(blocks, ir.ContentBlock{Type: "thinking", Text: p.Text})
			case p.Text != "":
				blocks = append(blocks, ir.ContentBlock{Type: "text", Text: p.Text})
			}
		}
		if len(blocks) > 0 {
			req.Messages = append(req.Messages, ir.Message{Role: role, Content: blocks})
		}
		if len(toolResults) > 0 {
			req.Messages = append(req.Messages, ir.Message{Role: "tool", Content: toolResults})
		}
	}
	req.PrefixHash, req.SystemToolsHash = ir.ComputePrefixHashes(req.System, req.Tools, req.Messages)
	return req, nil
}

func EncodeGeminiRequest(req *ir.Request) ([]byte, error) {
	out := geminiRequest{}
	if len(req.System) > 0 {
		var parts []geminiPart
		for _, b := range req.System {
			if b.Text != "" {
				parts = append(parts, geminiPart{Text: b.Text})
			}
		}
		out.SystemInstruction = &geminiContent{Parts: parts}
	}
	if len(req.Tools) > 0 {
		var decls []geminiToolDecl
		for _, t := range req.Tools {
			decls = append(decls, geminiToolDecl{
				Name:        t.Name,
				Description: t.Description,
				Parameters:  t.SchemaJSON,
			})
		}
		out.Tools = append(out.Tools, struct {
			FunctionDeclarations []geminiToolDecl `json:"functionDeclarations,omitempty"`
		}{FunctionDeclarations: decls})
	}
	if req.Params.Temperature != nil ||
		req.Params.TopP != nil ||
		req.Params.TopK != nil ||
		req.Params.PresencePenalty != nil ||
		req.Params.FrequencyPenalty != nil ||
		req.Params.MaxTokens != nil ||
		req.Params.Seed != nil ||
		len(req.Params.Stop) > 0 {
		out.GenerationConfig = &geminiGenerationConfig{
			Temperature:      req.Params.Temperature,
			TopP:             req.Params.TopP,
			TopK:             req.Params.TopK,
			PresencePenalty:  req.Params.PresencePenalty,
			FrequencyPenalty: req.Params.FrequencyPenalty,
			MaxOutputTokens:  req.Params.MaxTokens,
			Seed:             req.Params.Seed,
			StopSequences:    req.Params.Stop,
		}
	}
	for _, m := range req.Messages {
		role := "user"
		if m.Role == "assistant" {
			role = "model"
		}
		var parts []geminiPart
		for _, b := range m.Content {
			switch b.Type {
			case "text":
				if b.Text != "" {
					parts = append(parts, geminiPart{Text: b.Text})
				}
			case "thinking":
				parts = append(parts, geminiPart{Text: b.Text, Thought: true})
			case "tool_use":
				args := map[string]any{}
				_ = json.Unmarshal(b.ArgsJSON, &args)
				parts = append(parts, geminiPart{FunctionCall: &geminiFuncCall{ID: b.ToolID, Name: b.ToolName, Args: args}})
			case "tool_result":
				var resp map[string]any
				if err := json.Unmarshal([]byte(b.Text), &resp); err != nil || resp == nil {
					resp = map[string]any{"output": b.Text}
				}
				parts = append(parts, geminiPart{FunctionResponse: &geminiFuncResponse{ID: b.ToolID, Name: b.ToolName, Response: resp}})
			}
		}
		if len(parts) > 0 {
			out.Contents = append(out.Contents, geminiContent{Role: role, Parts: parts})
		}
	}
	return json.Marshal(out)
}

func EncodeGeminiJSON(model, thinking, text string, calls []ir.ToolCall, usage ir.UsageMetrics) []byte {
	var parts []geminiPart
	if thinking != "" {
		parts = append(parts, geminiPart{Text: thinking, Thought: true})
	}
	if text != "" {
		parts = append(parts, geminiPart{Text: text})
	}
	for _, tc := range calls {
		args := map[string]any{}
		_ = json.Unmarshal(tc.Arguments, &args)
		parts = append(parts, geminiPart{FunctionCall: &geminiFuncCall{ID: tc.ID, Name: tc.Name, Args: args}})
	}
	if len(parts) == 0 {
		parts = []geminiPart{{Text: ""}}
	}
	b, _ := json.Marshal(map[string]any{
		"modelVersion": model,
		"candidates": []map[string]any{{
			"index":        0,
			"finishReason": "STOP",
			"content":      map[string]any{"role": "model", "parts": parts},
		}},
		"usageMetadata": map[string]any{
			"promptTokenCount":        usage.InputTokens,
			"candidatesTokenCount":    usage.OutputTokens,
			"cachedContentTokenCount": usage.CachedInputTokens,
			"totalTokenCount":         usage.InputTokens + usage.OutputTokens,
		},
	})
	return b
}

func ParseGeminiSSEData(data string) ([]ir.StreamEvent, error) {
	trimmed := strings.TrimSpace(data)
	if trimmed == "" || trimmed == "[DONE]" {
		if trimmed == "[DONE]" {
			return []ir.StreamEvent{{Type: ir.EventDone, FinishReason: "stop"}}, nil
		}
		return nil, nil
	}
	var chunk struct {
		Candidates []struct {
			Content      geminiContent `json:"content"`
			FinishReason string        `json:"finishReason"`
		} `json:"candidates"`
		UsageMetadata *struct {
			PromptTokenCount        int64 `json:"promptTokenCount"`
			CandidatesTokenCount    int64 `json:"candidatesTokenCount"`
			CachedContentTokenCount int64 `json:"cachedContentTokenCount"`
		} `json:"usageMetadata"`
	}
	if err := json.Unmarshal([]byte(trimmed), &chunk); err != nil {
		return nil, err
	}
	var out []ir.StreamEvent
	if chunk.UsageMetadata != nil {
		out = append(out, ir.StreamEvent{
			Type: ir.EventUsage,
			Usage: &ir.UsageMetrics{
				InputTokens:       chunk.UsageMetadata.PromptTokenCount,
				OutputTokens:      chunk.UsageMetadata.CandidatesTokenCount,
				CachedInputTokens: chunk.UsageMetadata.CachedContentTokenCount,
			},
		})
	}
	if len(chunk.Candidates) > 0 {
		cand := chunk.Candidates[0]
		for _, p := range cand.Content.Parts {
			switch {
			case p.FunctionCall != nil:
				argsBytes, _ := json.Marshal(p.FunctionCall.Args)
				if len(argsBytes) == 0 || string(argsBytes) == "null" {
					argsBytes = []byte("{}")
				}
				id := p.FunctionCall.ID
				if id == "" {
					id = "call_gemini_" + p.FunctionCall.Name
				}
				out = append(out, ir.StreamEvent{
					Type: ir.EventToolCall,
					ToolCall: &ir.ToolCall{
						ID:        id,
						Name:      p.FunctionCall.Name,
						Arguments: argsBytes,
					},
				})
			case p.Thought && p.Text != "":
				out = append(out, ir.StreamEvent{Type: ir.EventThinkingDelta, Text: p.Text})
			case p.Text != "":
				out = append(out, ir.StreamEvent{Type: ir.EventTextDelta, Text: p.Text})
			}
		}
		if cand.FinishReason != "" {
			out = append(out, ir.StreamEvent{Type: ir.EventDone, FinishReason: strings.ToLower(cand.FinishReason)})
		}
	}
	return out, nil
}

func EncodeGeminiSSEChunk(model string, ev ir.StreamEvent) string {
	var parts []geminiPart
	finish := ""
	switch ev.Type {
	case ir.EventThinkingDelta:
		parts = []geminiPart{{Text: ev.Text, Thought: true}}
	case ir.EventTextDelta:
		parts = []geminiPart{{Text: ev.Text}}
	case ir.EventToolCall:
		if ev.ToolCall == nil {
			return ""
		}
		args := map[string]any{}
		_ = json.Unmarshal(ev.ToolCall.Arguments, &args)
		parts = []geminiPart{{FunctionCall: &geminiFuncCall{ID: ev.ToolCall.ID, Name: ev.ToolCall.Name, Args: args}}}
	case ir.EventDone:
		finish = "STOP"
	default:
		return ""
	}
	cand := map[string]any{"index": 0, "content": map[string]any{"role": "model", "parts": parts}}
	if finish != "" {
		cand["finishReason"] = finish
	}
	b, _ := json.Marshal(map[string]any{"modelVersion": model, "candidates": []map[string]any{cand}})
	return "data: " + string(b) + "\n\n"
}
