package evals_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ak/aid/backend/internal/gateway/cassette"
	"github.com/ak/aid/backend/internal/gateway/dialect"
	"github.com/ak/aid/backend/internal/gateway/ir"
	"github.com/ak/aid/backend/internal/gateway/repair"
)

func cassettesDir(t *testing.T) string {
	t.Helper()
	candidates := []string{
		filepath.Join("..", "..", "evals", "cassettes"),
		filepath.Join("evals", "cassettes"),
	}
	if rf := os.Getenv("RUNFILES_DIR"); rf != "" {
		candidates = append([]string{filepath.Join(rf, "_main", "evals", "cassettes")}, candidates...)
	}
	for _, c := range candidates {
		if info, err := os.Stat(c); err == nil && info.IsDir() {
			return c
		}
	}
	t.Fatalf("could not locate evals/cassettes directory; tried %v", candidates)
	return ""
}

func TestHermeticCassetteReplaySuite(t *testing.T) {
	dir := cassettesDir(t)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir %s: %v", dir, err)
	}
	var jsonlCount int
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".jsonl") {
			continue
		}
		jsonlCount++
		t.Run(e.Name(), func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join(dir, e.Name()))
			if err != nil {
				t.Fatalf("ReadFile: %v", err)
			}
			c, err := cassette.ParseJSONL(raw)
			if err != nil {
				t.Fatalf("ParseJSONL: %v", err)
			}

			var parsedReq *ir.Request
			if ir.Dialect(c.Header.IngressDialect) == ir.DialectAnthropic {
				parsedReq, err = dialect.ParseAnthropicRequest(c.Request.Body)
			} else {
				parsedReq, err = dialect.ParseOpenAIChatRequest(c.Request.Body)
			}
			if err != nil {
				t.Fatalf("parse cassette request: %v", err)
			}

			fsm := repair.NewFSM(repair.Options{DeclaredTools: parsedReq.Tools})
			var thinking, text strings.Builder
			var calls []ir.ToolCall
			collect := func(ev ir.StreamEvent) {
				switch ev.Type {
				case ir.EventThinkingDelta:
					thinking.WriteString(ev.Text)
				case ir.EventTextDelta:
					text.WriteString(ev.Text)
				case ir.EventToolCall:
					if ev.ToolCall != nil {
						calls = append(calls, *ev.ToolCall)
					}
				}
			}

			for _, ch := range c.Chunks {
				data := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(ch.Raw), "data: "))
				var evs []ir.StreamEvent
				if ir.Dialect(c.Header.EgressDialect) == ir.DialectAnthropic {
					evs, err = dialect.ParseAnthropicSSEEvent("", data)
				} else {
					evs, err = dialect.ParseOpenAISSEData(data)
				}
				if err != nil {
					t.Fatalf("parse chunk %d: %v", ch.Seq, err)
				}
				for _, ev := range evs {
					if ev.Type == ir.EventTextDelta {
						for _, pe := range fsm.Feed(ev.Text) {
							collect(pe)
						}
					} else {
						collect(ev)
					}
				}
			}
			for _, pe := range fsm.Flush() {
				collect(pe)
			}

			for _, wantRepair := range c.RepairedOutput.RepairsApplied {
				if !slices.Contains(fsm.Repairs(), wantRepair) {
					t.Fatalf("missing expected repair %q; got %v", wantRepair, fsm.Repairs())
				}
			}
			if c.RepairedOutput.Thinking != "" && thinking.String() != c.RepairedOutput.Thinking {
				t.Fatalf("thinking = %q, want %q", thinking.String(), c.RepairedOutput.Thinking)
			}
			if c.RepairedOutput.Text != "" && text.String() != c.RepairedOutput.Text {
				t.Fatalf("text = %q, want %q", text.String(), c.RepairedOutput.Text)
			}
			if len(c.RepairedOutput.ToolCalls) > 0 {
				var wantCalls []ir.ToolCall
				if err := json.Unmarshal(c.RepairedOutput.ToolCalls, &wantCalls); err != nil {
					t.Fatalf("unmarshal want tool_calls: %v", err)
				}
				if len(calls) != len(wantCalls) {
					t.Fatalf("got %d tool calls, want %d: %+v", len(calls), len(wantCalls), calls)
				}
				for i := range wantCalls {
					if calls[i].Name != wantCalls[i].Name || string(calls[i].Arguments) != string(wantCalls[i].Arguments) {
						t.Fatalf("call[%d] = (%s, %s), want (%s, %s)", i, calls[i].Name, calls[i].Arguments, wantCalls[i].Name, wantCalls[i].Arguments)
					}
				}
			}
		})
	}
	if jsonlCount < 3 {
		t.Fatalf("expected >= 3 checked-in cassettes, got %d", jsonlCount)
	}
}
