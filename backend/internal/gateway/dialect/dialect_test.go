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
