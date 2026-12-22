package dialect_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ak/aid/backend/internal/gateway/dialect"
	"github.com/ak/aid/backend/internal/gateway/ir"
)

func TestAnthropicLosslessPassthroughPreservesVendorFields(t *testing.T) {
	raw := []byte(`{
		"model": "claude-alias",
		"max_tokens": 1024,
		"system": [{"type":"text","text":"sys","cache_control":{"type":"ephemeral"}}],
		"messages": [{"role":"assistant","content":[{"type":"thinking","thinking":"h","signature":"SIG_EXACT_12345"}]}],
		"anthropic_beta": "interleaved-thinking"
	}`)
	patched, err := dialect.PatchPassthroughJSON(raw, "claude-sonnet-4", nil, nil)
	if err != nil {
		t.Fatalf("PatchPassthroughJSON: %v", err)
	}
	s := string(patched)
	for _, needle := range []string{`"model":"claude-sonnet-4"`, `"cache_control":{"type":"ephemeral"}`, `"signature":"SIG_EXACT_12345"`, `"anthropic_beta":"interleaved-thinking"`} {
		if !strings.Contains(s, needle) {
			t.Fatalf("lost vendor field %q in %s", needle, s)
		}
	}
}

func TestAnthropicToOpenAIRoundTrip(t *testing.T) {
	anthRaw := []byte(`{
		"model": "default-code",
		"stream": true,
		"max_tokens": 512,
		"system": [{"type":"text","text":"Be concise."}],
		"tools": [{"name":"fs.read","description":"Read file","input_schema":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}}],
		"messages": [{"role":"user","content":"Read main.go"}]
	}`)

	req, err := dialect.ParseAnthropicRequest(anthRaw)
	if err != nil {
		t.Fatalf("ParseAnthropicRequest: %v", err)
	}
	cp := true
	slot := 2
	oaiBytes, err := dialect.EncodeOpenAIChatRequest(req, &cp, &slot)
	if err != nil {
		t.Fatalf("EncodeOpenAIChatRequest: %v", err)
	}
	if !strings.Contains(string(oaiBytes), `"cache_prompt":true`) || !strings.Contains(string(oaiBytes), `"slot_id":2`) || !strings.Contains(string(oaiBytes), `"fs.read"`) {
		t.Fatalf("unexpected encoded openai request: %s", string(oaiBytes))
	}

	enc := dialect.NewAnthropicStreamEncoder("msg_1", "qwen3")
	var stream strings.Builder
	stream.WriteString(enc.Encode(ir.StreamEvent{Type: ir.EventThinkingDelta, Text: "Checking"}))
	stream.WriteString(enc.Encode(ir.StreamEvent{Type: ir.EventToolCall, ToolCall: &ir.ToolCall{ID: "call_0", Name: "fs.read", Arguments: json.RawMessage(`{"path":"main.go"}`)}}))
	stream.WriteString(enc.Encode(ir.StreamEvent{Type: ir.EventDone, FinishReason: "stop"}))

	out := stream.String()
	for _, want := range []string{"message_start", "thinking_delta", "tool_use", "input_json_delta", `"stop_reason":"tool_use"`, "message_stop"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in anthropic SSE:\n%s", want, out)
		}
	}
}

func TestOpenAIResponsesDialectRoundTripAndSSE(t *testing.T) {
	raw := []byte(`{
		"model": "gpt-5",
		"instructions": "Be terse.",
		"previous_response_id": "resp_prev_9",
		"stream": true,
		"tools": [{"type":"function","name":"fs_read","parameters":{"type":"object","properties":{"path":{"type":"string"}}}}],
		"input": [
			{"role":"user","content":"Check main.go"},
			{"type":"function_call","call_id":"c1","name":"fs_read","arguments":"{\"path\":\"main.go\"}"},
			{"type":"function_call_output","call_id":"c1","output":"package main"}
		]
	}`)
	req, err := dialect.ParseOpenAIResponsesRequest(raw)
	if err != nil {
		t.Fatalf("ParseOpenAIResponsesRequest: %v", err)
	}
	if len(req.System) != 1 || len(req.Tools) != 1 || len(req.Messages) != 3 {
		t.Fatalf("unexpected parsed responses req: %+v", req)
	}
	if !strings.Contains(string(req.VendorExtensions["previous_response_id"]), "resp_prev_9") {
		t.Fatalf("missing previous_response_id extension: %+v", req.VendorExtensions)
	}
	encReq, err := dialect.EncodeOpenAIResponsesRequest(req)
	if err != nil || !strings.Contains(string(encReq), `"function_call_output"`) {
		t.Fatalf("EncodeOpenAIResponsesRequest: %s err=%v", string(encReq), err)
	}

	sseEnc := dialect.NewOpenAIResponsesStreamEncoder("resp_1", "gpt-5")
	sse := sseEnc.Encode(ir.StreamEvent{Type: ir.EventThinkingDelta, Text: "hm"}) +
		sseEnc.Encode(ir.StreamEvent{Type: ir.EventTextDelta, Text: "ok"}) +
		sseEnc.Encode(ir.StreamEvent{Type: ir.EventToolCall, ToolCall: &ir.ToolCall{ID: "c2", Name: "fs_read", Arguments: json.RawMessage(`{"path":"a.go"}`)}}) +
		sseEnc.Encode(ir.StreamEvent{Type: ir.EventUsage, Usage: &ir.UsageMetrics{InputTokens: 10, OutputTokens: 5}}) +
		sseEnc.Encode(ir.StreamEvent{Type: ir.EventDone, FinishReason: "stop"})

	for _, want := range []string{"response.reasoning_summary_text.delta", "response.output_text.delta", "response.output_item.done", "response.completed"} {
		if !strings.Contains(sse, want) {
			t.Fatalf("missing %q in responses SSE:\n%s", want, sse)
		}
	}
	evs, err := dialect.ParseOpenAIResponsesSSEEvent("response.output_text.delta", `{"delta":"hello"}`)
	if err != nil || len(evs) != 1 || evs[0].Text != "hello" {
		t.Fatalf("ParseOpenAIResponsesSSEEvent: %+v err=%v", evs, err)
	}
}

func TestGeminiDialectRoundTripAndSSE(t *testing.T) {
	raw := []byte(`{
		"systemInstruction": {"parts":[{"text":"Stay grounded."}]},
		"tools": [{"functionDeclarations":[{"name":"fs_read","description":"read","parameters":{"type":"object"}}]}],
		"contents": [
			{"role":"user","parts":[{"text":"Read foo.go"}]},
			{"role":"model","parts":[{"thought":true,"text":"plan"},{"functionCall":{"id":"g1","name":"fs_read","args":{"path":"foo.go"}}}]},
			{"role":"user","parts":[{"functionResponse":{"id":"g1","name":"fs_read","response":{"content":"ok"}}}]}
		]
	}`)
	req, err := dialect.ParseGeminiRequest("gemini-2.5-flash", raw)
	if err != nil {
		t.Fatalf("ParseGeminiRequest: %v", err)
	}
	if len(req.System) != 1 || len(req.Tools) != 1 || len(req.Messages) != 3 {
		t.Fatalf("unexpected parsed gemini req: %+v", req)
	}
	enc, err := dialect.EncodeGeminiRequest(req)
	if err != nil || !strings.Contains(string(enc), `"functionResponse"`) {
		t.Fatalf("EncodeGeminiRequest: %s err=%v", string(enc), err)
	}
	chunk := dialect.EncodeGeminiSSEChunk("gemini-2.5-flash", ir.StreamEvent{Type: ir.EventTextDelta, Text: "done"})
	evs, err := dialect.ParseGeminiSSEData(strings.TrimPrefix(strings.TrimSpace(chunk), "data: "))
	if err != nil || len(evs) != 1 || evs[0].Text != "done" {
		t.Fatalf("ParseGeminiSSEData: %+v err=%v", evs, err)
	}
}

func TestOpenAIStreamParserAssemblesToolCallsAndUsage(t *testing.T) {
	parser := dialect.NewOpenAIStreamParser()
	chunks := []string{
		`{"choices":[{"index":0,"delta":{"reasoning":"plan step"}}]}`,
		`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_abc","type":"function","function":{"name":"fs_read","arguments":"{\"path\":"}}]}}]}`,
		`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"main."}}]}}]}`,
		`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"go\"}"}}]}}]}`,
		`{"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
		`{"choices":[],"usage":{"prompt_tokens":12,"completion_tokens":8,"prompt_tokens_details":{"cached_tokens":4}}}`,
		`[DONE]`,
	}
	var got []ir.StreamEvent
	for _, ch := range chunks {
		evs, err := parser.Feed(ch)
		if err != nil {
			t.Fatalf("Feed(%s): %v", ch, err)
		}
		got = append(got, evs...)
	}
	got = append(got, parser.Flush()...)

	var thinking, toolCount, usageCount, doneCount int
	var tc *ir.ToolCall
	var usage *ir.UsageMetrics
	var doneReason string
	for _, ev := range got {
		switch ev.Type {
		case ir.EventThinkingDelta:
			thinking++
		case ir.EventToolCall:
			toolCount++
			tc = ev.ToolCall
		case ir.EventUsage:
			usageCount++
			usage = ev.Usage
		case ir.EventDone:
			doneCount++
			doneReason = ev.FinishReason
		}
	}
	if thinking != 1 || toolCount != 1 || usageCount != 1 || doneCount != 1 {
		t.Fatalf("unexpected counts thinking=%d tool=%d usage=%d done=%d events=%+v", thinking, toolCount, usageCount, doneCount, got)
	}
	if tc == nil || tc.ID != "call_abc" || tc.Name != "fs_read" || string(tc.Arguments) != `{"path":"main.go"}` {
		t.Fatalf("unexpected assembled tool call: %+v", tc)
	}
	if usage == nil || usage.InputTokens != 12 || usage.OutputTokens != 8 || usage.CachedInputTokens != 4 {
		t.Fatalf("unexpected usage: %+v", usage)
	}
	if doneReason != "tool_calls" {
		t.Fatalf("expected finish_reason tool_calls, got %q", doneReason)
	}
}

func TestExtractOpenAINonStreamPreservesReasoningAndToolCalls(t *testing.T) {
	raw := []byte(`{
		"choices": [{
			"message": {
				"role": "assistant",
				"reasoning_content": "Need to inspect main.go",
				"content": "Calling fs_read.",
				"tool_calls": [{
					"id": "call_1",
					"type": "function",
					"function": {"name": "fs_read", "arguments": "{\"path\":\"main.go\"}"}
				}]
			}
		}],
		"usage": {"prompt_tokens": 20, "completion_tokens": 10, "prompt_tokens_details": {"cached_tokens": 5}}
	}`)
	res := dialect.ExtractOpenAINonStream(raw)
	if res.Thinking != "Need to inspect main.go" {
		t.Fatalf("unexpected thinking: %q", res.Thinking)
	}
	if res.Text != "Calling fs_read." {
		t.Fatalf("unexpected text: %q", res.Text)
	}
	if len(res.ToolCalls) != 1 || res.ToolCalls[0].ID != "call_1" || res.ToolCalls[0].Name != "fs_read" || string(res.ToolCalls[0].Arguments) != `{"path":"main.go"}` {
		t.Fatalf("unexpected tool calls: %+v", res.ToolCalls)
	}
	if res.Usage.InputTokens != 20 || res.Usage.OutputTokens != 10 || res.Usage.CachedInputTokens != 5 {
		t.Fatalf("unexpected usage: %+v", res.Usage)
	}
}

func TestGenerationParamsRoundTripAndOmitNil(t *testing.T) {
	oaiRaw := []byte(`{
		"model": "qwen3.5",
		"messages": [{"role":"user","content":"hi"}],
		"temperature": 0.3,
		"top_p": 0.9,
		"top_k": 40,
		"min_p": 0.05,
		"repeat_penalty": 1.1,
		"presence_penalty": 0.2,
		"frequency_penalty": 0.15,
		"max_tokens": 256,
		"seed": 42
	}`)
	oaiReq, err := dialect.ParseOpenAIChatRequest(oaiRaw)
	if err != nil {
		t.Fatalf("ParseOpenAIChatRequest: %v", err)
	}
	if oaiReq.Params.TopK == nil || *oaiReq.Params.TopK != 40 ||
		oaiReq.Params.MinP == nil || *oaiReq.Params.MinP != 0.05 ||
		oaiReq.Params.RepeatPenalty == nil || *oaiReq.Params.RepeatPenalty != 1.1 ||
		oaiReq.Params.PresencePenalty == nil || *oaiReq.Params.PresencePenalty != 0.2 ||
		oaiReq.Params.FrequencyPenalty == nil || *oaiReq.Params.FrequencyPenalty != 0.15 ||
		oaiReq.Params.Seed == nil || *oaiReq.Params.Seed != 42 {
		t.Fatalf("unexpected openai parsed params: %+v", oaiReq.Params)
	}
	oaiEnc, err := dialect.EncodeOpenAIChatRequest(oaiReq, nil, nil)
	if err != nil {
		t.Fatalf("EncodeOpenAIChatRequest: %v", err)
	}
	for _, want := range []string{`"top_k":40`, `"min_p":0.05`, `"repeat_penalty":1.1`, `"presence_penalty":0.2`, `"frequency_penalty":0.15`, `"seed":42`} {
		if !strings.Contains(string(oaiEnc), want) {
			t.Fatalf("missing %s in %s", want, string(oaiEnc))
		}
	}

	minimalOAI, err := dialect.EncodeOpenAIChatRequest(&ir.Request{
		Model:    "qwen3.5",
		Messages: []ir.Message{{Role: "user", Content: []ir.ContentBlock{{Type: "text", Text: "hi"}}}},
	}, nil, nil)
	if err != nil {
		t.Fatalf("EncodeOpenAIChatRequest minimal: %v", err)
	}
	for _, forbid := range []string{`"top_k"`, `"min_p"`, `"repeat_penalty"`, `"presence_penalty"`, `"frequency_penalty"`, `"seed"`} {
		if strings.Contains(string(minimalOAI), forbid) {
			t.Fatalf("expected nil field %s omitted in %s", forbid, string(minimalOAI))
		}
	}

	anthReq, err := dialect.ParseAnthropicRequest([]byte(`{"model":"claude","max_tokens":128,"top_k":32,"messages":[{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatalf("ParseAnthropicRequest: %v", err)
	}
	if anthReq.Params.TopK == nil || *anthReq.Params.TopK != 32 {
		t.Fatalf("expected anthropic top_k=32, got %+v", anthReq.Params.TopK)
	}
	anthEnc, err := dialect.EncodeAnthropicRequest(anthReq)
	if err != nil || !strings.Contains(string(anthEnc), `"top_k":32`) {
		t.Fatalf("EncodeAnthropicRequest: %s err=%v", string(anthEnc), err)
	}
	anthMin, err := dialect.EncodeAnthropicRequest(&ir.Request{Model: "claude"})
	if err != nil || strings.Contains(string(anthMin), `"top_k"`) {
		t.Fatalf("expected anthropic top_k omitted: %s err=%v", string(anthMin), err)
	}

	gemReq, err := dialect.ParseGeminiRequest("gemini-2.5", []byte(`{
		"contents": [{"role":"user","parts":[{"text":"hi"}]}],
		"generationConfig": {"topK": 24, "presencePenalty": 0.4, "frequencyPenalty": 0.25, "seed": 7}
	}`))
	if err != nil {
		t.Fatalf("ParseGeminiRequest: %v", err)
	}
	if gemReq.Params.TopK == nil || *gemReq.Params.TopK != 24 ||
		gemReq.Params.PresencePenalty == nil || *gemReq.Params.PresencePenalty != 0.4 ||
		gemReq.Params.FrequencyPenalty == nil || *gemReq.Params.FrequencyPenalty != 0.25 ||
		gemReq.Params.Seed == nil || *gemReq.Params.Seed != 7 {
		t.Fatalf("unexpected gemini parsed params: %+v", gemReq.Params)
	}
	gemEnc, err := dialect.EncodeGeminiRequest(gemReq)
	if err != nil {
		t.Fatalf("EncodeGeminiRequest: %v", err)
	}
	for _, want := range []string{`"topK":24`, `"presencePenalty":0.4`, `"frequencyPenalty":0.25`, `"seed":7`} {
		if !strings.Contains(string(gemEnc), want) {
			t.Fatalf("missing %s in %s", want, string(gemEnc))
		}
	}
	gemMin, err := dialect.EncodeGeminiRequest(&ir.Request{
		Model:    "gemini-2.5",
		Messages: []ir.Message{{Role: "user", Content: []ir.ContentBlock{{Type: "text", Text: "hi"}}}},
	})
	if err != nil || strings.Contains(string(gemMin), `"generationConfig"`) {
		t.Fatalf("expected gemini generationConfig omitted: %s err=%v", string(gemMin), err)
	}
}
