package ir_test

import (
	"encoding/json"
	"testing"

	"github.com/ak/aid/backend/internal/gateway/ir"
)

func TestComputePrefixHashesStableUnderToolReorder(t *testing.T) {
	sys := []ir.ContentBlock{{Type: "text", Text: "You are helpful."}}
	toolsA := []ir.ToolDef{
		{Name: "b_tool", SchemaJSON: json.RawMessage(`{"type":"object","properties":{"x":{"type":"string"},"a":{"type":"number"}}}`)},
		{Name: "a_tool", SchemaJSON: json.RawMessage(`{"properties":{"p":{"type":"boolean"}},"type":"object"}`)},
	}
	toolsB := []ir.ToolDef{
		{Name: "a_tool", SchemaJSON: json.RawMessage(`{"type":"object","properties":{"p":{"type":"boolean"}}}`)},
		{Name: "b_tool", SchemaJSON: json.RawMessage(`{"properties":{"a":{"type":"number"},"x":{"type":"string"}},"type":"object"}`)},
	}
	msgs := []ir.Message{
		{Role: "user", Content: []ir.ContentBlock{{Type: "text", Text: "hi"}}},
		{Role: "assistant", Content: []ir.ContentBlock{{Type: "text", Text: "hello"}}},
		{Role: "user", Content: []ir.ContentBlock{{Type: "text", Text: "tail question 1"}}},
	}
	msgsTailChanged := []ir.Message{
		msgs[0],
		msgs[1],
		{Role: "user", Content: []ir.ContentBlock{{Type: "text", Text: "tail question 2"}}},
	}

	fullA, stA := ir.ComputePrefixHashes(sys, toolsA, msgs)
	fullB, stB := ir.ComputePrefixHashes(sys, toolsB, msgsTailChanged)
	if fullA != fullB || stA != stB {
		t.Fatalf("expected identical prefix hashes: (%s,%s) vs (%s,%s)", fullA, stA, fullB, stB)
	}
}

func TestPrefixTrackerClassification(t *testing.T) {
	tr := ir.NewPrefixTracker()
	if got := tr.Classify("ses1", "f1", "st1"); got != "unknown" {
		t.Fatalf("turn 1 = %q, want unknown", got)
	}
	if got := tr.Classify("ses1", "f1", "st1"); got != "hit" {
		t.Fatalf("turn 2 exact = %q, want hit", got)
	}
	if got := tr.Classify("ses1", "f2", "st1"); got != "partial" {
		t.Fatalf("turn 3 diverged history = %q, want partial", got)
	}
	if got := tr.Classify("ses1", "f3", "st2"); got != "miss" {
		t.Fatalf("turn 4 changed system/tools = %q, want miss", got)
	}
}

func TestSlotAffinityDeterministic(t *testing.T) {
	a := ir.SlotAffinityID("ses_alpha", 4)
	b := ir.SlotAffinityID("ses_alpha", 4)
	if a != b || a < 0 || a >= 4 {
		t.Fatalf("SlotAffinityID = %d, %d (want deterministic in [0,4))", a, b)
	}
}
