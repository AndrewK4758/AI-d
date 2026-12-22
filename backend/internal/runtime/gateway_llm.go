package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"sync"

	"github.com/ak/aid/backend/internal/gateway"
	"github.com/ak/aid/backend/internal/gateway/ir"
	"google.golang.org/adk/v2/model"
	"google.golang.org/genai"
)

var (
	defaultGWmu sync.RWMutex
	defaultGW   *gateway.Service
)

// SetDefaultGateway registers the process-wide gateway used by model.Register("aid/*").
func SetDefaultGateway(gw *gateway.Service) {
	defaultGWmu.Lock()
	defaultGW = gw
	defaultGWmu.Unlock()
}

func init() {
	model.Register("^(?i)aid/.*", func(_ context.Context, name string) (model.LLM, error) {
		defaultGWmu.RLock()
		gw := defaultGW
		defaultGWmu.RUnlock()
		if gw == nil {
			return nil, fmt.Errorf("aid gateway not initialized for model %q", name)
		}
		return NewGatewayLLM(gw, name, ""), nil
	})
}

// GenerationOptions carries optional per-run sampling overrides applied to
// outbound Plane 1 IR requests without mutating shared gateway config.
type GenerationOptions struct {
	Temperature      *float64
	TopP             *float64
	TopK             *int
	MinP             *float64
	RepeatPenalty    *float64
	PresencePenalty  *float64
	FrequencyPenalty *float64
	MaxTokens        *int
	Seed             *int
}

// GatewayLLM bridges Google ADK v2 directly into Plane 1's in-process
// ExecuteIR pipeline so every agent turn inherits guardrails, prefix hashing,
// sticky VRAM queueing, local-model tool repair, and live Proxy Inspector traces.
type GatewayLLM struct {
	gw        *gateway.Service
	alias     string
	sessionID string
	mu        sync.RWMutex
	opts      GenerationOptions
}

var _ model.LLM = (*GatewayLLM)(nil)

func NewGatewayLLM(gw *gateway.Service, alias, sessionID string) *GatewayLLM {
	return &GatewayLLM{
		gw:        gw,
		alias:     alias,
		sessionID: sessionID,
	}
}

func NewGatewayLLMWithOptions(gw *gateway.Service, alias, sessionID string, opts GenerationOptions) *GatewayLLM {
	return &GatewayLLM{
		gw:        gw,
		alias:     alias,
		sessionID: sessionID,
		opts:      opts,
	}
}

func (g *GatewayLLM) SetOptions(opts GenerationOptions) {
	g.mu.Lock()
	g.opts = opts
	g.mu.Unlock()
}

func (g *GatewayLLM) Name() string { return g.alias }

func (g *GatewayLLM) Capabilities() model.Capabilities {
	return model.Capabilities{AcceptsOutputSchemaAndTools: true}
}

func (g *GatewayLLM) GenerateContent(
	ctx context.Context,
	req *model.LLMRequest,
	stream bool,
) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		g.mu.RLock()
		opts := g.opts
		g.mu.RUnlock()
		irReq, err := translateADKRequest(req, g.alias, g.sessionID, stream, opts)
		if err != nil {
			yield(nil, err)
			return
		}

		var finalParts []*genai.Part
		var usage *genai.GenerateContentResponseUsageMetadata
		var finishReason genai.FinishReason

		for ev, err := range g.gw.ExecuteIR(ctx, irReq) {
			if err != nil {
				yield(nil, err)
				return
			}
			switch ev.Type {
			case ir.EventThinkingDelta:
				if stream {
					if !yield(&model.LLMResponse{
						Content: &genai.Content{
							Role:  genai.RoleModel,
							Parts: []*genai.Part{{Text: ev.Text, Thought: true}},
						},
						Partial: true,
					}, nil) {
						return
					}
				}
				finalParts = appendMergedTextPart(finalParts, ev.Text, true)
			case ir.EventTextDelta:
				if stream {
					if !yield(&model.LLMResponse{
						Content: &genai.Content{
							Role:  genai.RoleModel,
							Parts: []*genai.Part{{Text: ev.Text}},
						},
						Partial: true,
					}, nil) {
						return
					}
				}
				finalParts = appendMergedTextPart(finalParts, ev.Text, false)
			case ir.EventToolCall:
				if ev.ToolCall != nil {
					var args map[string]any
					if len(ev.ToolCall.Arguments) > 0 {
						_ = json.Unmarshal(ev.ToolCall.Arguments, &args)
					}
					if args == nil {
						args = map[string]any{}
					}
					finalParts = append(finalParts, &genai.Part{
						FunctionCall: &genai.FunctionCall{
							ID:   ev.ToolCall.ID,
							Name: ev.ToolCall.Name,
							Args: args,
						},
					})
				}
			case ir.EventUsage:
				if ev.Usage != nil {
					usage = &genai.GenerateContentResponseUsageMetadata{
						PromptTokenCount:     int32(ev.Usage.InputTokens),
						CandidatesTokenCount: int32(ev.Usage.OutputTokens),
						TotalTokenCount:      int32(ev.Usage.InputTokens + ev.Usage.OutputTokens),
					}
				}
			case ir.EventDone:
				finishReason = genai.FinishReasonStop
			}
		}

		if usage == nil {
			est := estimateIRTokens(irReq)
			usage = &genai.GenerateContentResponseUsageMetadata{
				PromptTokenCount: int32(est),
				TotalTokenCount:  int32(est),
			}
		}

		yield(&model.LLMResponse{
			Content: &genai.Content{
				Role:  genai.RoleModel,
				Parts: finalParts,
			},
			UsageMetadata: usage,
			FinishReason:  finishReason,
			TurnComplete:  true,
		}, nil)
	}
}

func estimateIRTokens(req *ir.Request) int {
	if req == nil {
		return 1
	}
	raw, err := json.Marshal(req)
	if err != nil {
		return 1
	}
	est := len(raw) / 4
	if est < 1 {
		est = 1
	}
	return est
}

func appendMergedTextPart(parts []*genai.Part, text string, thought bool) []*genai.Part {
	if text == "" {
		return parts
	}
	if n := len(parts); n > 0 && parts[n-1].FunctionCall == nil && parts[n-1].Thought == thought {
		parts[n-1].Text += text
		return parts
	}
	return append(parts, &genai.Part{Text: text, Thought: thought})
}

func translateADKRequest(req *model.LLMRequest, alias, sessionID string, stream bool, opts GenerationOptions) (*ir.Request, error) {
	modelName := alias
	if len(modelName) > 4 && (modelName[:4] == "aid/" || modelName[:4] == "AID/") {
		modelName = modelName[4:]
	}
	if modelName == "" {
		modelName = req.Model
	}

	out := &ir.Request{
		CallerTag: "adk-internal",
		SessionID: sessionID,
		Model:     modelName,
		Stream:    stream,
	}

	if req.Config != nil {
		if req.Config.SystemInstruction != nil {
			for _, p := range req.Config.SystemInstruction.Parts {
				if p.Text != "" {
					out.System = append(out.System, ir.ContentBlock{Type: "text", Text: p.Text})
				}
			}
		}
		if req.Config.Temperature != nil {
			t := float64(*req.Config.Temperature)
			out.Params.Temperature = &t
		}
		if req.Config.TopP != nil {
			tp := float64(*req.Config.TopP)
			out.Params.TopP = &tp
		}
		if req.Config.MaxOutputTokens > 0 {
			m := int(req.Config.MaxOutputTokens)
			out.Params.MaxTokens = &m
		}
		for _, t := range req.Config.Tools {
			for _, fd := range t.FunctionDeclarations {
				schema := fd.ParametersJsonSchema
				if schema == nil && fd.Parameters != nil {
					schema = fd.Parameters
				}
				var raw json.RawMessage
				if schema != nil {
					b, err := json.Marshal(schema)
					if err != nil {
						return nil, fmt.Errorf("marshal schema for tool %s: %w", fd.Name, err)
					}
					raw = b
				} else {
					raw = json.RawMessage(`{"type":"object","properties":{}}`)
				}
				out.Tools = append(out.Tools, ir.ToolDef{
					Name:        fd.Name,
					Description: fd.Description,
					SchemaJSON:  raw,
				})
			}
		}
	}

	if out.Params.Temperature == nil && opts.Temperature != nil {
		v := *opts.Temperature
		out.Params.Temperature = &v
	}
	if out.Params.TopP == nil && opts.TopP != nil {
		v := *opts.TopP
		out.Params.TopP = &v
	}
	if out.Params.MaxTokens == nil && opts.MaxTokens != nil {
		v := *opts.MaxTokens
		out.Params.MaxTokens = &v
	}
	if opts.TopK != nil {
		v := *opts.TopK
		out.Params.TopK = &v
	}
	if opts.MinP != nil {
		v := *opts.MinP
		out.Params.MinP = &v
	}
	if opts.RepeatPenalty != nil {
		v := *opts.RepeatPenalty
		out.Params.RepeatPenalty = &v
	}
	if opts.PresencePenalty != nil {
		v := *opts.PresencePenalty
		out.Params.PresencePenalty = &v
	}
	if opts.FrequencyPenalty != nil {
		v := *opts.FrequencyPenalty
		out.Params.FrequencyPenalty = &v
	}
	if opts.Seed != nil {
		v := *opts.Seed
		out.Params.Seed = &v
	}

	for _, c := range req.Contents {
		if c == nil {
			continue
		}
		role := "user"
		if c.Role == genai.RoleModel {
			role = "assistant"
		}
		var blocks []ir.ContentBlock
		var toolResults []ir.ContentBlock
		for _, p := range c.Parts {
			if p == nil {
				continue
			}
			switch {
			case p.FunctionCall != nil:
				argsBytes, _ := json.Marshal(p.FunctionCall.Args)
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
				// Thinking parts are omitted from outgoing history to keep prompts compact.
			case p.Text != "":
				blocks = append(blocks, ir.ContentBlock{Type: "text", Text: p.Text})
			}
		}
		if len(blocks) > 0 {
			out.Messages = append(out.Messages, ir.Message{Role: role, Content: blocks})
		}
		if len(toolResults) > 0 {
			out.Messages = append(out.Messages, ir.Message{Role: "tool", Content: toolResults})
		}
	}
	return out, nil
}
