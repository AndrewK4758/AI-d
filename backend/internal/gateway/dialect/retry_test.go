package dialect_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ak/aid/backend/internal/gateway/dialect"
	"github.com/ak/aid/backend/internal/gateway/ir"
)

func TestBuildConstrainedRetryBodyPreservesPrefixAndConstrains(t *testing.T) {
	tools := []ir.ToolDef{
		{
			Name:       "fs.read",
			SchemaJSON: json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}`),
		},
	}
	req := &ir.Request{Model: "m1", Tools: tools}

	// OpenAI Chat on llamacpp with text-embedded failure -> attaches GBNF grammar, strict:true, tool_choice:required, temp:0, tail reminder.
	rawOAI := []byte(`{"model":"m1","temperature":0.7,"messages":[{"role":"system","content":"sys prompt"},{"role":"user","content":"read a.go"}],"tools":[{"type":"function","function":{"name":"fs.read","parameters":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}}}]}`)
	retryOAI, err := dialect.BuildConstrainedRetryBody(rawOAI, req, ir.DialectOpenAIChat, "llamacpp", true)
	if err != nil {
		t.Fatalf("BuildConstrainedRetryBody openai llamacpp: %v", err)
	}
	var parsedOAI struct {
		Temperature float64           `json:"temperature"`
		ToolChoice  string            `json:"tool_choice"`
		Grammar     string            `json:"grammar"`
		Messages    []json.RawMessage `json:"messages"`
		Tools       []struct {
			Function struct {
				Strict bool `json:"strict"`
			} `json:"function"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(retryOAI, &parsedOAI); err != nil {
		t.Fatalf("unmarshal retryOAI: %v", err)
	}
	if parsedOAI.ToolChoice != "required" || parsedOAI.Temperature != 0 || !parsedOAI.Tools[0].Function.Strict {
		t.Fatalf("unexpected retryOAI constraints: %+v", parsedOAI)
	}
	if !strings.Contains(parsedOAI.Grammar, "root ::=") || !strings.Contains(parsedOAI.Grammar, "fs.read") {
		t.Fatalf("expected deterministic GBNF grammar, got %q", parsedOAI.Grammar)
	}
	if len(parsedOAI.Messages) != 3 || string(parsedOAI.Messages[0]) != `{"role":"system","content":"sys prompt"}` || string(parsedOAI.Messages[1]) != `{"role":"user","content":"read a.go"}` {
		t.Fatalf("prefix messages mutated: %v", parsedOAI.Messages)
	}
	if !strings.Contains(string(parsedOAI.Messages[2]), "malformed JSON") {
		t.Fatalf("expected tail reminder, got %s", string(parsedOAI.Messages[2]))
	}

	// Structured failure (attachGBNF=false) MUST NOT attach grammar on llamacpp.
	retryNoGBNF, err := dialect.BuildConstrainedRetryBody(rawOAI, req, ir.DialectOpenAIChat, "llamacpp", false)
	if err != nil {
		t.Fatalf("BuildConstrainedRetryBody no GBNF: %v", err)
	}
	if strings.Contains(string(retryNoGBNF), `"grammar"`) {
		t.Fatalf("must not attach grammar on structured failure: %s", string(retryNoGBNF))
	}

	// Caller-supplied grammar MUST be preserved.
	rawWithGrammar := []byte(`{"model":"m1","grammar":"root ::= \"ok\"","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"fs.read","parameters":{"type":"object"}}}]}`)
	retryKeep, err := dialect.BuildConstrainedRetryBody(rawWithGrammar, req, ir.DialectOpenAIChat, "llamacpp", true)
	if err != nil {
		t.Fatalf("BuildConstrainedRetryBody keep grammar: %v", err)
	}
	if !strings.Contains(string(retryKeep), `root ::= \"ok\"`) {
		t.Fatalf("caller grammar overwritten: %s", string(retryKeep))
	}

	// Anthropic -> tool_choice:{"type":"any"} and tail user message.
	rawAnth := []byte(`{"model":"claude","system":"sys","messages":[{"role":"user","content":"hi"}],"tools":[{"name":"fs.read","input_schema":{"type":"object"}}]}`)
	retryAnth, err := dialect.BuildConstrainedRetryBody(rawAnth, req, ir.DialectAnthropic, "anthropic", false)
	if err != nil {
		t.Fatalf("BuildConstrainedRetryBody anthropic: %v", err)
	}
	if !strings.Contains(string(retryAnth), `"tool_choice":{"type":"any"}`) || !strings.Contains(string(retryAnth), "malformed JSON") {
		t.Fatalf("unexpected retryAnth: %s", string(retryAnth))
	}

	// Gemini -> toolConfig.functionCallingConfig.mode:"ANY" and temperature:0.
	rawGem := []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"tools":[{"functionDeclarations":[{"name":"fs.read","parameters":{"type":"object"}}]}]}`)
	retryGem, err := dialect.BuildConstrainedRetryBody(rawGem, req, ir.DialectGemini, "gemini", false)
	if err != nil {
		t.Fatalf("BuildConstrainedRetryBody gemini: %v", err)
	}
	if !strings.Contains(string(retryGem), `"mode":"ANY"`) || !strings.Contains(string(retryGem), `"temperature":0`) || !strings.Contains(string(retryGem), "malformed JSON") {
		t.Fatalf("unexpected retryGem: %s", string(retryGem))
	}
}

func TestExtractNonStreamMultiDialect(t *testing.T) {
	// Anthropic tool_use + thinking + usage
	anthRaw := []byte(`{"content":[{"type":"thinking","thinking":"hmm"},{"type":"text","text":"ok"},{"type":"tool_use","id":"tu1","name":"fs.read","input":{"path":"a.go"}}],"usage":{"input_tokens":10,"output_tokens":5,"cache_read_input_tokens":3}}`)
	ar := dialect.ExtractAnthropicNonStream(anthRaw)
	if ar.Thinking != "hmm" || ar.Text != "ok" || len(ar.ToolCalls) != 1 || ar.ToolCalls[0].ID != "tu1" || string(ar.ToolCalls[0].Arguments) != `{"path":"a.go"}` || ar.Usage.CachedInputTokens != 3 {
		t.Fatalf("unexpected ExtractAnthropicNonStream: %+v", ar)
	}

	// OpenAI Responses reasoning + text + function_call + usage
	respRaw := []byte(`{"output":[{"type":"reasoning","summary":[{"type":"summary_text","text":"plan"}]},{"type":"message","content":[{"type":"output_text","text":"done"}]},{"type":"function_call","call_id":"fc1","name":"fs.read","arguments":"{\"path\":\"b.go\"}"}],"usage":{"input_tokens":12,"output_tokens":6,"input_tokens_details":{"cached_tokens":4}}}`)
	rr := dialect.ExtractOpenAIResponsesNonStream(respRaw)
	if rr.Thinking != "plan" || rr.Text != "done" || len(rr.ToolCalls) != 1 || rr.ToolCalls[0].ID != "fc1" || string(rr.ToolCalls[0].Arguments) != `{"path":"b.go"}` || rr.Usage.CachedInputTokens != 4 {
		t.Fatalf("unexpected ExtractOpenAIResponsesNonStream: %+v", rr)
	}

	// Gemini thought + text + functionCall + usage
	gemRaw := []byte(`{"candidates":[{"content":{"parts":[{"text":"think","thought":true},{"text":"say"},{"functionCall":{"id":"g1","name":"fs.read","args":{"path":"c.go"}}}]}}],"usageMetadata":{"promptTokenCount":8,"candidatesTokenCount":7,"cachedContentTokenCount":2}}`)
	gr := dialect.ExtractGeminiNonStream(gemRaw)
	if gr.Thinking != "think" || gr.Text != "say" || len(gr.ToolCalls) != 1 || gr.ToolCalls[0].ID != "g1" || string(gr.ToolCalls[0].Arguments) != `{"path":"c.go"}` || gr.Usage.CachedInputTokens != 2 {
		t.Fatalf("unexpected ExtractGeminiNonStream: %+v", gr)
	}
}
