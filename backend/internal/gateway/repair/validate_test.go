package repair_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/ak/aid/backend/internal/gateway/ir"
	"github.com/ak/aid/backend/internal/gateway/repair"
)

func TestCaptureMalformedOnZeroFlush(t *testing.T) {
	// Byte-0 malformed tool call captured without flushing user bytes.
	fsm := repair.NewFSM(repair.Options{
		DeclaredTools:               declaredTools(),
		CaptureMalformedOnZeroFlush: true,
	})
	evs := feedChunked(fsm, `<tool_call>{not valid json at all</tool_call>`, 5)
	if len(evs) != 0 {
		t.Fatalf("expected 0 flushed events on zero-flush malformed tool, got %+v", evs)
	}
	if fsm.FlushedUserBytes() != 0 {
		t.Fatalf("expected FlushedUserBytes() == 0, got %d", fsm.FlushedUserBytes())
	}
	mt, ok := fsm.MalformedTool()
	if !ok || mt.SourceKind != "xml_tool_call" || !strings.Contains(mt.Raw, "not valid json") || mt.Reason == "" {
		t.Fatalf("unexpected MalformedTool: ok=%v mt=%+v", ok, mt)
	}

	// Leading prose flushed before malformed tool -> NOT captured as retryable, emits raw text + tag.
	fsm2 := repair.NewFSM(repair.Options{
		DeclaredTools:               declaredTools(),
		CaptureMalformedOnZeroFlush: true,
	})
	evs2 := feedChunked(fsm2, `Checking... <tool_call>{not valid</tool_call>`, 5)
	if fsm2.FlushedUserBytes() == 0 {
		t.Fatalf("expected FlushedUserBytes() > 0 after leading prose")
	}
	if _, ok := fsm2.MalformedTool(); ok {
		t.Fatalf("must not capture malformed tool after user bytes flushed")
	}
	if !slices.Contains(fsm2.Repairs(), "malformed_tool_unretryable") {
		t.Fatalf("expected malformed_tool_unretryable tag, got %v", fsm2.Repairs())
	}
	if len(evs2) == 0 {
		t.Fatalf("expected raw text flushed after prose")
	}

	// Gemma 4 malformed tool at byte 0 captured cleanly.
	fsm3 := repair.NewFSM(repair.Options{
		DeclaredTools:               declaredTools(),
		CaptureMalformedOnZeroFlush: true,
	})
	evs3 := feedChunked(fsm3, `<|tool_call>call:fs.read{other:<|"|>x<|"|>}<tool_call|>`, 4)
	if len(evs3) != 0 || fsm3.FlushedUserBytes() != 0 {
		t.Fatalf("expected zero flush on malformed gemma4 tool, evs=%+v flushed=%d", evs3, fsm3.FlushedUserBytes())
	}
	mt3, ok3 := fsm3.MalformedTool()
	if !ok3 || mt3.SourceKind != "gemma4_tool_call" || mt3.Reason == "" {
		t.Fatalf("unexpected gemma4 MalformedTool: ok=%v mt=%+v", ok3, mt3)
	}

	// Valid tool_call #0 followed by malformed tool_call #1 and trailing prose must NOT capture or halt Feed.
	fsm4 := repair.NewFSM(repair.Options{
		DeclaredTools:               declaredTools(),
		CaptureMalformedOnZeroFlush: true,
	})
	evs4 := feedChunked(fsm4, `<tool_call>{"name":"fs.read","arguments":{"path":"ok.go"}}</tool_call><tool_call>{broken</tool_call>TAIL`, 11)
	if _, ok := fsm4.MalformedTool(); ok {
		t.Fatalf("must not capture malformed tool after valid tool call #0")
	}
	if !slices.Contains(fsm4.Repairs(), "malformed_tool_unretryable") {
		t.Fatalf("expected malformed_tool_unretryable tag, got %v", fsm4.Repairs())
	}
	var sawTool, sawBroken, sawTail bool
	for _, ev := range evs4 {
		if ev.Type == ir.EventToolCall && ev.ToolCall != nil && ev.ToolCall.Name == "fs.read" {
			sawTool = true
		}
		if ev.Type == ir.EventTextDelta && strings.Contains(ev.Text, "{broken") {
			sawBroken = true
		}
		if ev.Type == ir.EventTextDelta && strings.Contains(ev.Text, "TAIL") {
			sawTail = true
		}
	}
	if !sawTool || !sawBroken || !sawTail {
		t.Fatalf("expected valid tool + broken fallback + trailing text, got tool=%v broken=%v tail=%v evs=%+v", sawTool, sawBroken, sawTail, evs4)
	}
}

func TestValidateToolCallRepairsAndRejects(t *testing.T) {
	tools := declaredTools()

	// Valid call passes cleanly.
	tc, applied, err := repair.ValidateToolCall(ir.ToolCall{
		ID:        "c1",
		Name:      "fs.read",
		Arguments: json.RawMessage(`{"path":"a.go"}`),
	}, tools)
	if err != nil || len(applied) != 0 || string(tc.Arguments) != `{"path":"a.go"}` {
		t.Fatalf("valid call failed: tc=%+v applied=%v err=%v", tc, applied, err)
	}

	// Repairable malformed JSON (single quotes + trailing comma) succeeds with repair tags.
	tc2, applied2, err := repair.ValidateToolCall(ir.ToolCall{
		ID:        "c2",
		Name:      "fs.read",
		Arguments: json.RawMessage(`{'path':'b.go',}`),
	}, tools)
	if err != nil || string(tc2.Arguments) != `{"path":"b.go"}` || len(applied2) == 0 {
		t.Fatalf("repairable call failed: tc=%+v applied=%v err=%v", tc2, applied2, err)
	}

	// Unrepairable JSON, missing required field, non-object JSON, and undeclared tool fail loud.
	badCases := []struct {
		name string
		tc   ir.ToolCall
	}{
		{"syntax garbage", ir.ToolCall{ID: "b1", Name: "fs.read", Arguments: json.RawMessage(`{path:::`)}},
		{"missing required", ir.ToolCall{ID: "b2", Name: "fs.read", Arguments: json.RawMessage(`{"other":"x"}`)}},
		{"array not object", ir.ToolCall{ID: "b3", Name: "fs.read", Arguments: json.RawMessage(`["a.go"]`)}},
		{"undeclared tool", ir.ToolCall{ID: "b4", Name: "evil.exec", Arguments: json.RawMessage(`{"cmd":"id"}`)}},
		{"empty name", ir.ToolCall{ID: "b5", Name: "", Arguments: json.RawMessage(`{}`)}},
	}
	for _, bc := range badCases {
		t.Run(bc.name, func(t *testing.T) {
			if _, _, err := repair.ValidateToolCall(bc.tc, tools); err == nil {
				t.Fatalf("expected error for %s, got nil", bc.name)
			}
		})
	}
}
