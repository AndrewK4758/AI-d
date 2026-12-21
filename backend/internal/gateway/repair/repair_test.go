package repair_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/ak/aid/backend/internal/gateway/ir"
	"github.com/ak/aid/backend/internal/gateway/repair"
)

func declaredTools() []ir.ToolDef {
	return []ir.ToolDef{
		{
			Name:       "fs.read",
			SchemaJSON: json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}`),
		},
	}
}

func feedChunked(f *repair.FSM, input string, chunkSize int) []ir.StreamEvent {
	var out []ir.StreamEvent
	for i := 0; i < len(input); i += chunkSize {
		end := i + chunkSize
		if end > len(input) {
			end = len(input)
		}
		out = append(out, f.Feed(input[i:end])...)
	}
	out = append(out, f.Flush()...)
	return out
}

func TestThinkingAndXMLToolCallChunkInvariance(t *testing.T) {
	input := "<think>Inspect file</think>Working.<tool_call>{'name':'fs.read','arguments':{'path':'main.go',}}</tool_call>"
	for _, size := range []int{1, 3, len(input)} {
		fsm := repair.NewFSM(repair.Options{DeclaredTools: declaredTools()})
		evs := feedChunked(fsm, input, size)

		var thinking, text strings.Builder
		var calls []*ir.ToolCall
		for _, ev := range evs {
			switch ev.Type {
			case ir.EventThinkingDelta:
				thinking.WriteString(ev.Text)
			case ir.EventTextDelta:
				text.WriteString(ev.Text)
			case ir.EventToolCall:
				calls = append(calls, ev.ToolCall)
			}
		}
		if thinking.String() != "Inspect file" {
			t.Fatalf("chunk=%d thinking=%q", size, thinking.String())
		}
		if text.String() != "Working." {
			t.Fatalf("chunk=%d text=%q", size, text.String())
		}
		if len(calls) != 1 || calls[0].Name != "fs.read" || string(calls[0].Arguments) != `{"path":"main.go"}` {
			t.Fatalf("chunk=%d calls=%+v", size, calls)
		}
		repairs := fsm.Repairs()
		for _, want := range []string{"reasoning_tag_split", "xml_tool_call", "trailing_comma_quotes"} {
			if !slices.Contains(repairs, want) {
				t.Fatalf("chunk=%d missing repair %q in %v", size, want, repairs)
			}
		}
	}
}

func TestRepairCatalogDefects(t *testing.T) {
	cases := []struct {
		name       string
		input      string
		wantTool   bool
		wantArgs   string
		wantRepair string
	}{
		{
			name:       "fenced json with trailing comma",
			input:      "```json\n{\"name\":\"fs.read\",\"args\":{\"path\":\"a.go\",}}\n```",
			wantTool:   true,
			wantArgs:   `{"path":"a.go"}`,
			wantRepair: "fenced_json_tool",
		},
		{
			name:       "bare json stringified args",
			input:      `{"name":"fs.read","arguments":"{\"path\":\"b.go\"}"}`,
			wantTool:   true,
			wantArgs:   `{"path":"b.go"}`,
			wantRepair: "stringified_args",
		},
		{
			name:       "unescaped newline in string",
			input:      "<tool_call>{\"name\":\"fs.read\",\"arguments\":{\"path\":\"a\nb.go\"}}</tool_call>",
			wantTool:   true,
			wantArgs:   `{"path":"a\nb.go"}`,
			wantRepair: "unescaped_newlines",
		},
		{
			name:       "missing closing brace with required field valid",
			input:      `<tool_call>{"name":"fs.read","arguments":{"path":"c.go"`,
			wantTool:   true,
			wantArgs:   `{"path":"c.go"}`,
			wantRepair: "missing_close_brace",
		},
		{
			name:     "missing required field rejected to plain text",
			input:    `<tool_call>{"name":"fs.read","arguments":{"other":"x"`,
			wantTool: false,
		},
		{
			name:     "undeclared tool rejected to plain text",
			input:    `<tool_call>{"name":"evil.exec","arguments":{"cmd":"id"}}</tool_call>`,
			wantTool: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fsm := repair.NewFSM(repair.Options{DeclaredTools: declaredTools()})
			evs := feedChunked(fsm, tc.input, 7)
			var calls []*ir.ToolCall
			for _, ev := range evs {
				if ev.Type == ir.EventToolCall {
					calls = append(calls, ev.ToolCall)
				}
			}
			if tc.wantTool {
				if len(calls) != 1 || string(calls[0].Arguments) != tc.wantArgs {
					t.Fatalf("got calls=%+v, want args=%s", calls, tc.wantArgs)
				}
				if !slices.Contains(fsm.Repairs(), tc.wantRepair) {
					t.Fatalf("missing repair %q in %v", tc.wantRepair, fsm.Repairs())
				}
			} else if len(calls) != 0 {
				t.Fatalf("expected no tool call, got %+v", calls)
			}
		})
	}
}

func TestImmediateProseFlushAndBufferOverflowCap(t *testing.T) {
	fsm := repair.NewFSM(repair.Options{
		MaxRepairBufferBytes: 1024,
		TagLookaheadBytes:    32,
		DeclaredTools:        declaredTools(),
	})

	// Immediate prose flush before any tool tag.
	evs := fsm.Feed("Hello world! ")
	if len(evs) != 1 || evs[0].Text != "Hello world! " || fsm.FlushedUserBytes() != len("Hello world! ") {
		t.Fatalf("prose not flushed immediately: evs=%+v flushed=%d", evs, fsm.FlushedUserBytes())
	}

	// Unclosed 1 MiB tool call must trigger repair_overflow without unbounded buffering.
	big := "<tool_call>" + strings.Repeat("x", 1<<20)
	_ = fsm.Feed(big)
	_ = fsm.Flush()
	if !fsm.Overflowed() || !slices.Contains(fsm.Repairs(), "repair_overflow") {
		t.Fatalf("expected overflow flag, repairs=%v", fsm.Repairs())
	}
}

func gemma4Tools() []ir.ToolDef {
	return []ir.ToolDef{
		{
			Name:       "fs.read",
			SchemaJSON: json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}`),
		},
		{
			Name:       "fs.edit",
			SchemaJSON: json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"},"content":{"type":"string"},"meta":{"type":"object"},"tags":{"type":"array"},"dry_run":{"type":"boolean"},"line":{"type":"integer"},"note":{"type":"string"}},"required":["path","content"]}`),
		},
	}
}

func TestGemma4ChannelThoughtAndToolCallChunkInvariance(t *testing.T) {
	input := "<|channel>thought\nNeed to edit main.go\n<channel|>Working.<|tool_call>call:fs.edit{content:<|\"|>fmt.Println(\"hi\")\nreturn 0<|\"|>,dry_run:true,line:42,meta:{enabled:false,ratio:0.5},note:null,path:<|\"|>main.go<|\"|>,tags:[<|\"|>go<|\"|>,<|\"|>fix<|\"|>]}<tool_call|>"
	for _, size := range []int{1, 3, 7, len(input)} {
		fsm := repair.NewFSM(repair.Options{DeclaredTools: gemma4Tools()})
		evs := feedChunked(fsm, input, size)

		var thinking, text strings.Builder
		var calls []*ir.ToolCall
		for _, ev := range evs {
			switch ev.Type {
			case ir.EventThinkingDelta:
				thinking.WriteString(ev.Text)
			case ir.EventTextDelta:
				text.WriteString(ev.Text)
			case ir.EventToolCall:
				calls = append(calls, ev.ToolCall)
			}
		}
		if thinking.String() != "Need to edit main.go\n" {
			t.Fatalf("chunk=%d thinking=%q", size, thinking.String())
		}
		if text.String() != "Working." {
			t.Fatalf("chunk=%d text=%q", size, text.String())
		}
		if len(calls) != 1 || calls[0].Name != "fs.edit" {
			t.Fatalf("chunk=%d calls=%+v", size, calls)
		}
		var args map[string]any
		if err := json.Unmarshal(calls[0].Arguments, &args); err != nil {
			t.Fatalf("chunk=%d invalid args json %s: %v", size, calls[0].Arguments, err)
		}
		if args["path"] != "main.go" || args["content"] != "fmt.Println(\"hi\")\nreturn 0" || args["dry_run"] != true || args["line"] != float64(42) || args["note"] != nil {
			t.Fatalf("chunk=%d unexpected args=%+v", size, args)
		}
		meta, ok := args["meta"].(map[string]any)
		if !ok || meta["enabled"] != false || meta["ratio"] != 0.5 {
			t.Fatalf("chunk=%d unexpected meta=%+v", size, args["meta"])
		}
		tags, ok := args["tags"].([]any)
		if !ok || len(tags) != 2 || tags[0] != "go" || tags[1] != "fix" {
			t.Fatalf("chunk=%d unexpected tags=%+v", size, args["tags"])
		}
		for _, want := range []string{"reasoning_tag_split", "gemma4_channel_thought", "gemma4_tool_call"} {
			if !slices.Contains(fsm.Repairs(), want) {
				t.Fatalf("chunk=%d missing repair %q in %v", size, want, fsm.Repairs())
			}
		}
	}
}

func TestGemma4MixedJSONDoubleBraceAndFailureGuards(t *testing.T) {
	cases := []struct {
		name       string
		input      string
		wantTool   bool
		wantName   string
		wantArgs   string
		wantRepair string
	}{
		{
			name:       "mixed JSON arguments",
			input:      `<|tool_call>call:fs.read{"path":"a.go"}<tool_call|>`,
			wantTool:   true,
			wantName:   "fs.read",
			wantArgs:   `{"path":"a.go"}`,
			wantRepair: "gemma4_tool_call",
		},
		{
			name:       "double-braced 12b template bug",
			input:      `<|tool_call>call:fs.read{{"path":"b.go"}}<tool_call|>`,
			wantTool:   true,
			wantName:   "fs.read",
			wantArgs:   `{"path":"b.go"}`,
			wantRepair: "gemma4_double_brace",
		},
		{
			name:       "missing closing brace with required field valid",
			input:      `<|tool_call>call:fs.read{path:<|"|>c.go<|"|>`,
			wantTool:   true,
			wantName:   "fs.read",
			wantArgs:   `{"path":"c.go"}`,
			wantRepair: "missing_close_brace",
		},
		{
			name:     "missing required field rejected to plain text",
			input:    `<|tool_call>call:fs.edit{path:<|"|>c.go<|"|>}<tool_call|>`,
			wantTool: false,
		},
		{
			name:     "undeclared tool rejected to plain text",
			input:    `<|tool_call>call:evil.exec{cmd:<|"|>id<|"|>}<tool_call|>`,
			wantTool: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fsm := repair.NewFSM(repair.Options{DeclaredTools: gemma4Tools()})
			evs := feedChunked(fsm, tc.input, 5)
			var calls []*ir.ToolCall
			for _, ev := range evs {
				if ev.Type == ir.EventToolCall {
					calls = append(calls, ev.ToolCall)
				}
			}
			if tc.wantTool {
				if len(calls) != 1 || calls[0].Name != tc.wantName || string(calls[0].Arguments) != tc.wantArgs {
					t.Fatalf("got calls=%+v, want (%s, %s)", calls, tc.wantName, tc.wantArgs)
				}
				if !slices.Contains(fsm.Repairs(), tc.wantRepair) {
					t.Fatalf("missing repair %q in %v", tc.wantRepair, fsm.Repairs())
				}
			} else if len(calls) != 0 {
				t.Fatalf("expected no tool call, got %+v", calls)
			}
		})
	}

	// Unclosed Gemma 4 tool call exceeding max buffer must trigger repair_overflow.
	fsm := repair.NewFSM(repair.Options{MaxRepairBufferBytes: 1024, TagLookaheadBytes: 32, DeclaredTools: gemma4Tools()})
	_ = fsm.Feed("<|tool_call>call:fs.read{path:<|\"|>" + strings.Repeat("a", 4096))
	_ = fsm.Flush()
	if !fsm.Overflowed() || !slices.Contains(fsm.Repairs(), "repair_overflow") {
		t.Fatalf("expected gemma4 overflow flag, repairs=%v", fsm.Repairs())
	}
}
