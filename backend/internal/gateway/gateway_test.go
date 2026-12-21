package gateway_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ak/aid/backend/internal/config"
	"github.com/ak/aid/backend/internal/gateway"
	"github.com/ak/aid/backend/internal/gateway/ir"
	"github.com/ak/aid/backend/internal/store"
	"github.com/ak/aid/backend/internal/store/sqlite"
)

type spyPublisher struct {
	topics []string
}

func (p *spyPublisher) PublishEvent(topic, _, _, _ string, _ map[string]any) {
	p.topics = append(p.topics, topic)
}

func TestCrossDialectRepairSecretScrubRecordAndReplay(t *testing.T) {
	ctx := context.Background()
	canary := "sk-proj-CANARYSECRET0123456789ABCDEF"

	// Mock llama-swap OpenAI server returning <think> + malformed XML tool call.
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), canary) {
			t.Errorf("canary secret leaked to upstream! body=%s", string(body))
		}
		if !strings.Contains(string(body), `"cache_prompt":true`) {
			t.Errorf("expected llama.cpp cache_prompt hint, got %s", string(body))
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"<think>Inspecting</think>\"}}]}\n\n")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"<tool_call>{'name':'fs.read','arguments':{'path':'main.go',}}</tool_call>\"}}]}\n\n")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer upstream.Close()

	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	defer db.Close()

	cfg := config.DefaultConfig()
	cfg.Lanes = map[string]config.LaneConfig{
		"local-gpu": {
			Driver:        "llamacpp",
			BaseURL:       upstream.URL,
			MaxConcurrent: 1,
			CachePrompt:   true,
			SlotAffinity:  true,
			SlotCount:     4,
			QueueTimeout:  5 * time.Second,
			CircuitBreaker: config.CircuitBreakerConfig{
				FailureThreshold:  3,
				OpenDuration:      10 * time.Second,
				HalfOpenMaxProbes: 1,
			},
			Retries: config.RetryConfig{MaxAttempts: 1},
		},
	}
	pub := &spyPublisher{}
	cassDir := t.TempDir()
	gw, err := gateway.New(gateway.Options{Config: cfg, Store: db, Publisher: pub, CassettesDir: cassDir})
	if err != nil {
		t.Fatalf("gateway.New: %v", err)
	}
	proxy := httptest.NewServer(gw.ProxyHandler())
	defer proxy.Close()

	reqBody := `{
		"model": "local-gpu/qwen3-coder-30b",
		"stream": true,
		"max_tokens": 256,
		"tools": [{"name":"fs.read","input_schema":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}}],
		"messages": [{"role":"user","content":"Read main.go using ` + canary + `"}]
	}`
	req, _ := http.NewRequest(http.MethodPost, proxy.URL+"/v1/messages", strings.NewReader(reqBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Aid-Client", "claude-code")
	req.Header.Set("X-Aid-Mode", "record")
	req.Header.Set("X-Aid-Session", "ses_demo")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST /v1/messages (record): %v", err)
	}
	sseBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	sseStr := string(sseBytes)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d body=%s", resp.StatusCode, sseStr)
	}
	for _, want := range []string{"thinking_delta", "Inspecting", "tool_use", "fs.read", "input_json_delta", "main.go"} {
		if !strings.Contains(sseStr, want) {
			t.Fatalf("missing %q in translated Anthropic SSE:\n%s", want, sseStr)
		}
	}

	traces, err := db.ListProxyTraces(ctx, store.TraceFilter{})
	if err != nil || len(traces) != 1 {
		t.Fatalf("expected 1 persisted trace, got %+v err=%v", traces, err)
	}
	if traces[0].CassetteSHA256 == "" || traces[0].RedactionCount < 1 || !strings.Contains(traces[0].RepairsJSON, "xml_tool_call") {
		t.Fatalf("unexpected trace record: %+v", traces[0])
	}

	// Shut down upstream completely and replay offline!
	upstream.Close()
	replayReq, _ := http.NewRequest(http.MethodPost, proxy.URL+"/v1/messages", strings.NewReader(reqBody))
	replayReq.Header.Set("Content-Type", "application/json")
	replayReq.Header.Set("X-Aid-Mode", "replay")
	rResp, err := http.DefaultClient.Do(replayReq)
	if err != nil {
		t.Fatalf("POST /v1/messages (replay): %v", err)
	}
	rBody, _ := io.ReadAll(rResp.Body)
	_ = rResp.Body.Close()
	if rResp.StatusCode != http.StatusOK || !strings.Contains(string(rBody), "fs.read") {
		t.Fatalf("offline replay failed: status=%d body=%s", rResp.StatusCode, string(rBody))
	}
	if calls.Load() != 1 {
		t.Fatalf("upstream should have been called exactly once, got %d", calls.Load())
	}
}

func TestFailoverAcrossLanesAndModelsProxy(t *testing.T) {
	ctx := context.Background()
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer dead.Close()

	live := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/models" {
			_, _ = io.WriteString(w, `{"data":[{"id":"qwen3-fallback"}]}`)
			return
		}
		_, _ = io.WriteString(w, `{"id":"c1","object":"chat.completion","model":"qwen3-fallback","choices":[{"index":0,"message":{"role":"assistant","content":"ok from fallback"}}]}`)
	}))
	defer live.Close()

	db, _ := sqlite.Open(ctx, filepath.Join(t.TempDir(), "fb.db"))
	defer db.Close()

	cfg := config.DefaultConfig()
	cfg.Lanes = map[string]config.LaneConfig{
		"primary":  {Driver: "llamacpp", BaseURL: dead.URL, MaxConcurrent: 1, QueueTimeout: 2 * time.Second, CircuitBreaker: config.CircuitBreakerConfig{FailureThreshold: 1, OpenDuration: time.Minute, HalfOpenMaxProbes: 1}, Retries: config.RetryConfig{MaxAttempts: 1}},
		"fallback": {Driver: "llamacpp", BaseURL: live.URL, MaxConcurrent: 1, QueueTimeout: 2 * time.Second, CircuitBreaker: config.CircuitBreakerConfig{FailureThreshold: 3, OpenDuration: time.Minute, HalfOpenMaxProbes: 1}, Retries: config.RetryConfig{MaxAttempts: 1}},
	}
	cfg.Routes = []config.RouteConfig{
		{Alias: "code", Primary: "primary/m1", Fallbacks: []string{"fallback/qwen3-fallback"}},
	}
	gw, err := gateway.New(gateway.Options{Config: cfg, Store: db, CassettesDir: t.TempDir()})
	if err != nil {
		t.Fatalf("gateway.New: %v", err)
	}
	proxy := httptest.NewServer(gw.ProxyHandler())
	defer proxy.Close()

	resp, err := http.Post(proxy.URL+"/v1/chat/completions", "application/json", bytes.NewBufferString(`{"model":"code","stream":false,"messages":[{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatalf("POST failover: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "ok from fallback") {
		t.Fatalf("failover unexpected status=%d body=%s", resp.StatusCode, string(body))
	}
	traces, _ := db.ListProxyTraces(ctx, store.TraceFilter{})
	if len(traces) != 1 || traces[0].FallbackHops != 1 || traces[0].Lane != "fallback" {
		t.Fatalf("expected fallback_hops=1 on fallback lane, got %+v", traces)
	}

	// Verify /v1/models proxy works
	mResp, err := http.Get(proxy.URL + "/v1/models")
	if err != nil {
		t.Fatalf("GET /v1/models: %v", err)
	}
	mb, _ := io.ReadAll(mResp.Body)
	_ = mResp.Body.Close()
	if !json.Valid(mb) {
		t.Fatalf("invalid models json: %s", string(mb))
	}
}

func TestExecuteIRWithRepairAndTracePersistence(t *testing.T) {
	ctx := context.Background()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"<think>Plan</think>\"}}]}\n\n")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"<tool_call>{'name':'fs.read','arguments':{'path':'a.go',}}</tool_call>\"}}]}\n\n")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer upstream.Close()

	db, _ := sqlite.Open(ctx, filepath.Join(t.TempDir(), "ir.db"))
	defer db.Close()
	cfg := config.DefaultConfig()
	cfg.Lanes = map[string]config.LaneConfig{
		"local-gpu": {
			Driver: "llamacpp", BaseURL: upstream.URL, MaxConcurrent: 1, QueueTimeout: 2 * time.Second,
			CachePrompt: true, SlotAffinity: true, SlotCount: 4,
			CircuitBreaker: config.CircuitBreakerConfig{FailureThreshold: 3, OpenDuration: time.Second, HalfOpenMaxProbes: 1},
			Retries:        config.RetryConfig{MaxAttempts: 1},
		},
	}
	pub := &spyPublisher{}
	gw, err := gateway.New(gateway.Options{Config: cfg, Store: db, Publisher: pub, CassettesDir: t.TempDir()})
	if err != nil {
		t.Fatalf("gateway.New: %v", err)
	}

	req := &ir.Request{
		SessionID: "ses_ir",
		Model:     "local-gpu/qwen3",
		Stream:    true,
		Tools:     []ir.ToolDef{{Name: "fs.read", SchemaJSON: json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}`)}},
		Messages:  []ir.Message{{Role: "user", Content: []ir.ContentBlock{{Type: "text", Text: "read a.go"}}}},
	}
	var thinking strings.Builder
	var calls []*ir.ToolCall
	for ev, err := range gw.ExecuteIR(ctx, req) {
		if err != nil {
			t.Fatalf("ExecuteIR error: %v", err)
		}
		if ev.Type == ir.EventThinkingDelta {
			thinking.WriteString(ev.Text)
		}
		if ev.Type == ir.EventToolCall {
			calls = append(calls, ev.ToolCall)
		}
	}
	if thinking.String() != "Plan" {
		t.Fatalf("thinking = %q, want Plan", thinking.String())
	}
	if len(calls) != 1 || calls[0].Name != "fs.read" || string(calls[0].Arguments) != `{"path":"a.go"}` {
		t.Fatalf("calls = %+v", calls)
	}
	traces, err := db.ListProxyTraces(ctx, store.TraceFilter{})
	if err != nil || len(traces) != 1 || traces[0].CallerTag != "adk-internal" || traces[0].IngressDialect != "ir" {
		t.Fatalf("traces = %+v err=%v", traces, err)
	}
}
