package gateway_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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
	defer func() { _ = db.Close() }()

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
	defer func() { _ = db.Close() }()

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
	defer func() { _ = db.Close() }()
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

func TestResponsesGeminiEmbeddingsPropsBudgetAndShadow(t *testing.T) {
	ctx := context.Background()
	var shadowHits atomic.Int32
	primarySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/props":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"default_generation_settings":{"n_ctx":65536}}`)
		case "/v1/embeddings":
			body, _ := io.ReadAll(r.Body)
			if strings.Contains(string(body), "sk-proj-EMBEDSECRET") {
				t.Errorf("secret leaked to embedding upstream: %s", string(body))
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"model":"embed-m","data":[{"index":0,"embedding":[0.1,0.2,0.3]}]}`)
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"c1","object":"chat.completion","model":"qwen3","choices":[{"index":0,"message":{"role":"assistant","content":"primary reply"}}],"usage":{"prompt_tokens":100,"completion_tokens":20}}`)
		}
	}))
	defer primarySrv.Close()

	shadowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		shadowHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"s1","object":"chat.completion","model":"shadow-m","choices":[{"index":0,"message":{"role":"assistant","content":"shadow reply"}}],"usage":{"prompt_tokens":100,"completion_tokens":25}}`)
	}))
	defer shadowSrv.Close()

	db, _ := sqlite.Open(ctx, filepath.Join(t.TempDir(), "m3gw.db"))
	defer func() { _ = db.Close() }()

	cfg := config.DefaultConfig()
	cfg.Budgets = config.BudgetsConfig{PerSessionUSD: 0.0001, OnExceed: "deny_cloud_allow_local"}
	cfg.Lanes = map[string]config.LaneConfig{
		"local-gpu": {
			Driver: "llamacpp", BaseURL: primarySrv.URL, MaxConcurrent: 2, QueueTimeout: 2 * time.Second,
			CircuitBreaker: config.CircuitBreakerConfig{FailureThreshold: 3, OpenDuration: time.Second, HalfOpenMaxProbes: 1},
			Retries:        config.RetryConfig{MaxAttempts: 1},
		},
		"cloud-fast": {
			Driver: "openai", BaseURL: shadowSrv.URL, MaxConcurrent: 2, QueueTimeout: 2 * time.Second,
			CircuitBreaker: config.CircuitBreakerConfig{FailureThreshold: 3, OpenDuration: time.Second, HalfOpenMaxProbes: 1},
			Retries:        config.RetryConfig{MaxAttempts: 1},
		},
	}
	cfg.Routes = []config.RouteConfig{
		{Alias: "dual", Primary: "local-gpu/qwen3", Fallbacks: []string{"cloud-fast/gpt-4o"}},
		{Alias: "embed-default", Primary: "local-gpu/embed-m"},
	}

	pub := &spyPublisher{}
	gw, err := gateway.New(gateway.Options{Config: cfg, Store: db, Publisher: pub, CassettesDir: t.TempDir()})
	if err != nil {
		t.Fatalf("gateway.New: %v", err)
	}
	proxy := httptest.NewServer(gw.ProxyHandler())
	defer proxy.Close()

	// 1. Dynamic /props n_ctx discovery
	if got := gw.ContextWindowFor(ctx, "dual"); got != 65536 {
		t.Fatalf("ContextWindowFor = %d, want 65536", got)
	}

	// 2. /v1/embeddings scrubs secrets
	embResp, err := http.Post(proxy.URL+"/v1/embeddings", "application/json", strings.NewReader(`{"model":"embed-default","input":"token sk-proj-EMBEDSECRET0123456789ABCDEF"}`))
	if err != nil {
		t.Fatalf("POST /v1/embeddings: %v", err)
	}
	eb, _ := io.ReadAll(embResp.Body)
	_ = embResp.Body.Close()
	if embResp.StatusCode != http.StatusOK || !strings.Contains(string(eb), "0.2") {
		t.Fatalf("embeddings failed: status=%d body=%s", embResp.StatusCode, string(eb))
	}

	// 3. /v1/messages/count_tokens
	ctResp, err := http.Post(proxy.URL+"/v1/messages/count_tokens", "application/json", strings.NewReader(`{"messages":[{"role":"user","content":"hello world"}]}`))
	if err != nil {
		t.Fatalf("POST count_tokens: %v", err)
	}
	cb, _ := io.ReadAll(ctResp.Body)
	_ = ctResp.Body.Close()
	if ctResp.StatusCode != http.StatusOK || !strings.Contains(string(cb), `"input_tokens"`) {
		t.Fatalf("count_tokens failed: status=%d body=%s", ctResp.StatusCode, string(cb))
	}

	// 4. OpenAI /v1/responses + shadow mode teeing
	respReq, _ := http.NewRequest(http.MethodPost, proxy.URL+"/v1/responses", strings.NewReader(`{"model":"dual","input":"hi"}`))
	respReq.Header.Set("Content-Type", "application/json")
	respReq.Header.Set("X-Aid-Mode", "shadow")
	rResp, err := http.DefaultClient.Do(respReq)
	if err != nil {
		t.Fatalf("POST /v1/responses: %v", err)
	}
	rb, _ := io.ReadAll(rResp.Body)
	_ = rResp.Body.Close()
	if rResp.StatusCode != http.StatusOK || !strings.Contains(string(rb), `"object":"response"`) || !strings.Contains(string(rb), "primary reply") {
		t.Fatalf("/v1/responses unexpected: status=%d body=%s", rResp.StatusCode, string(rb))
	}

	// Wait briefly for async shadow goroutine.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && shadowHits.Load() == 0 {
		time.Sleep(15 * time.Millisecond)
	}
	if shadowHits.Load() != 1 {
		t.Fatalf("expected 1 async shadow call, got %d", shadowHits.Load())
	}

	// 5. Gemini :generateContent
	gResp, err := http.Post(proxy.URL+"/v1beta/models/dual:generateContent", "application/json", strings.NewReader(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`))
	if err != nil {
		t.Fatalf("POST gemini: %v", err)
	}
	gb, _ := io.ReadAll(gResp.Body)
	_ = gResp.Body.Close()
	if gResp.StatusCode != http.StatusOK || !strings.Contains(string(gb), `"candidates"`) || !strings.Contains(string(gb), "primary reply") {
		t.Fatalf("gemini unexpected: status=%d body=%s", gResp.StatusCode, string(gb))
	}

	// 6. Budget enforcement (deny_cloud_allow_local blocks cloud-only request once over cap)
	_ = db.RecordProxyTrace(ctx, store.ProxyTraceRecord{
		TraceID: "tr_seed_budget", CallerTag: "t", Mode: "proxy", IngressDialect: "openai_chat", EgressDialect: "openai_chat",
		Lane: "cloud-fast", ModelRequested: "gpt-4o", ModelServed: "gpt-4o", PrefixHash: "p", KVPrefixStatus: "hit", StatusCode: 200,
	})
	_ = db.RecordBudgetLedger(ctx, store.BudgetEntryRecord{
		Scope: "session:ses_broke", TraceID: "tr_seed_budget", TokensTotal: 50000, CostUSD: 1.50, CreatedAtNS: time.Now().UnixNano(),
	})
	bReq, _ := http.NewRequest(http.MethodPost, proxy.URL+"/v1/chat/completions", strings.NewReader(`{"model":"cloud-fast/gpt-4o","messages":[{"role":"user","content":"expensive"}]}`))
	bReq.Header.Set("Content-Type", "application/json")
	bReq.Header.Set("X-Aid-Session", "ses_broke")
	bResp, err := http.DefaultClient.Do(bReq)
	if err != nil {
		t.Fatalf("POST budget check: %v", err)
	}
	_ = bResp.Body.Close()
	if bResp.StatusCode != http.StatusPaymentRequired {
		t.Fatalf("expected 402 Payment Required when cloud budget exceeded, got %d", bResp.StatusCode)
	}
}

func TestExecuteIRStreamedAndNonStreamToolCallsAndReasoning(t *testing.T) {
	ctx := context.Background()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Stream bool `json:"stream"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			frames := []string{
				`data: {"choices":[{"index":0,"delta":{"reasoning_content":"Checking file"}}]}`,
				`data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_s1","type":"function","function":{"name":"fs_read","arguments":"{\"path\":"}}]}}]}`,
				`data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"a.go\"}"}}]}}]}`,
				`data: {"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
				`data: {"choices":[],"usage":{"prompt_tokens":11,"completion_tokens":7}}`,
				`data: [DONE]`,
			}
			for _, f := range frames {
				_, _ = io.WriteString(w, f+"\n\n")
				if flusher != nil {
					flusher.Flush()
				}
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{
			"choices":[{"message":{
				"role":"assistant",
				"reasoning_content":"Non-stream plan",
				"content":"Calling tool.",
				"tool_calls":[{"id":"call_n1","type":"function","function":{"name":"fs_read","arguments":"{\"path\":\"b.go\"}"}}]
			}}],
			"usage":{"prompt_tokens":9,"completion_tokens":5}
		}`)
	}))
	defer upstream.Close()

	cfg := config.DefaultConfig()
	cfg.Lanes["local-gpu"] = config.LaneConfig{
		Driver:        "llamacpp",
		BaseURL:       upstream.URL,
		MaxConcurrent: 1,
		Retries:       config.RetryConfig{MaxAttempts: 1},
		CircuitBreaker: config.CircuitBreakerConfig{
			FailureThreshold:  3,
			OpenDuration:      time.Second,
			HalfOpenMaxProbes: 1,
		},
	}
	gw, err := gateway.New(gateway.Options{Config: cfg, CassettesDir: t.TempDir()})
	if err != nil {
		t.Fatalf("gateway.New: %v", err)
	}

	// Streamed fragmented delta.tool_calls.
	var sThink, sCalls, sDone int
	var sCall *ir.ToolCall
	for ev, err := range gw.ExecuteIR(ctx, &ir.Request{
		Model:  "local-gpu/auto",
		Stream: true,
		Messages: []ir.Message{{
			Role:    "user",
			Content: []ir.ContentBlock{{Type: "text", Text: "read a.go"}},
		}},
	}) {
		if err != nil {
			t.Fatalf("ExecuteIR stream: %v", err)
		}
		switch ev.Type {
		case ir.EventThinkingDelta:
			sThink++
		case ir.EventToolCall:
			sCalls++
			sCall = ev.ToolCall
		case ir.EventDone:
			sDone++
		}
	}
	if sThink != 1 || sCalls != 1 || sDone != 1 || sCall == nil || sCall.ID != "call_s1" || string(sCall.Arguments) != `{"path":"a.go"}` {
		t.Fatalf("unexpected stream outcome think=%d calls=%d done=%d call=%+v", sThink, sCalls, sDone, sCall)
	}

	// Non-streaming message.tool_calls + reasoning_content.
	var nThink, nText string
	var nCalls []ir.ToolCall
	for ev, err := range gw.ExecuteIR(ctx, &ir.Request{
		Model:  "local-gpu/auto",
		Stream: false,
		Messages: []ir.Message{{
			Role:    "user",
			Content: []ir.ContentBlock{{Type: "text", Text: "read b.go"}},
		}},
	}) {
		if err != nil {
			t.Fatalf("ExecuteIR non-stream: %v", err)
		}
		switch ev.Type {
		case ir.EventThinkingDelta:
			nThink += ev.Text
		case ir.EventTextDelta:
			nText += ev.Text
		case ir.EventToolCall:
			if ev.ToolCall != nil {
				nCalls = append(nCalls, *ev.ToolCall)
			}
		}
	}
	if nThink != "Non-stream plan" || nText != "Calling tool." || len(nCalls) != 1 || nCalls[0].ID != "call_n1" || string(nCalls[0].Arguments) != `{"path":"b.go"}` {
		t.Fatalf("unexpected non-stream outcome think=%q text=%q calls=%+v", nThink, nText, nCalls)
	}
}

func TestContextWindowForLlamaSwapModelsFallback(t *testing.T) {
	var upstreamHits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/props":
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"error":{"message":"no model id could be identified"}}`)
		case "/v1/models":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"data":[{"id":"auto","context_window":163840,"context_length":163840,"meta":{"llamaswap":{"n_ctx":163840}}}]}`)
		default:
			upstreamHits.Add(1)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer upstream.Close()

	cfg := config.DefaultConfig()
	cfg.Lanes["local-gpu"] = config.LaneConfig{
		Driver:        "llamacpp",
		BaseURL:       upstream.URL,
		MaxConcurrent: 1,
		Retries:       config.RetryConfig{MaxAttempts: 1},
		CircuitBreaker: config.CircuitBreakerConfig{
			FailureThreshold:  3,
			OpenDuration:      time.Second,
			HalfOpenMaxProbes: 1,
		},
	}
	gw, err := gateway.New(gateway.Options{Config: cfg, CassettesDir: t.TempDir()})
	if err != nil {
		t.Fatalf("gateway.New: %v", err)
	}

	got := gw.ContextWindowFor(context.Background(), "local-gpu/auto")
	if got != 163840 {
		t.Fatalf("expected n_ctx 163840 from /v1/models fallback, got %d", got)
	}
	if upstreamHits.Load() != 0 {
		t.Fatalf("must not probe /upstream/* endpoints, got %d hits", upstreamHits.Load())
	}
}

func TestNonStreamSameDialectPassthroughRecordsUsage(t *testing.T) {
	ctx := context.Background()
	rawUpstream := `{"id":"chatcmpl-pt-1","object":"chat.completion","model":"auto","choices":[{"index":0,"message":{"role":"assistant","content":"OK"},"finish_reason":"stop"}],"usage":{"prompt_tokens":42,"completion_tokens":18,"total_tokens":60,"prompt_tokens_details":{"cached_tokens":12}}}`
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, rawUpstream)
	}))
	defer upstream.Close()

	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "pt-usage.db"))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	defer func() { _ = db.Close() }()

	cfg := config.DefaultConfig()
	cfg.Lanes["local-gpu"] = config.LaneConfig{
		Driver:        "llamacpp",
		BaseURL:       upstream.URL,
		MaxConcurrent: 1,
		Retries:       config.RetryConfig{MaxAttempts: 1},
		CircuitBreaker: config.CircuitBreakerConfig{
			FailureThreshold:  3,
			OpenDuration:      time.Second,
			HalfOpenMaxProbes: 1,
		},
	}
	gw, err := gateway.New(gateway.Options{Config: cfg, Store: db, CassettesDir: t.TempDir()})
	if err != nil {
		t.Fatalf("gateway.New: %v", err)
	}
	proxy := httptest.NewServer(gw.ProxyHandler())
	defer proxy.Close()

	resp, err := http.Post(
		proxy.URL+"/v1/chat/completions",
		"application/json",
		strings.NewReader(`{"model":"local-gpu/auto","stream":false,"messages":[{"role":"user","content":"ping"}]}`),
	)
	if err != nil {
		t.Fatalf("POST /v1/chat/completions: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	gotBody, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d body=%s", resp.StatusCode, string(gotBody))
	}
	if string(gotBody) != rawUpstream {
		t.Fatalf("expected lossless passthrough body:\n got: %s\nwant: %s", string(gotBody), rawUpstream)
	}

	traces, err := db.ListProxyTraces(ctx, store.TraceFilter{})
	if err != nil || len(traces) != 1 {
		t.Fatalf("expected 1 persisted trace, got %d err=%v", len(traces), err)
	}
	tr := traces[0]
	if tr.InputTokens != 42 || tr.OutputTokens != 18 || tr.CachedTokens != 12 {
		t.Fatalf("expected usage (in=42, out=18, cached=12), got (%d, %d, %d)", tr.InputTokens, tr.OutputTokens, tr.CachedTokens)
	}
}

func TestExecuteIRAbortsImmediatelyOnCancel(t *testing.T) {
	var hits atomic.Int32
	started := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			close(started)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		<-r.Context().Done()
	}))
	defer upstream.Close()

	db, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "cancel.db"))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	defer func() { _ = db.Close() }()

	cfg := config.DefaultConfig()
	cfg.Lanes["local-gpu"] = config.LaneConfig{
		Driver:        "llamacpp",
		BaseURL:       upstream.URL,
		MaxConcurrent: 1,
		Retries:       config.RetryConfig{MaxAttempts: 3, BackoffBase: 250 * time.Millisecond},
		CircuitBreaker: config.CircuitBreakerConfig{
			FailureThreshold:  1,
			OpenDuration:      time.Second,
			HalfOpenMaxProbes: 1,
		},
	}
	gw, err := gateway.New(gateway.Options{Config: cfg, Store: db, CassettesDir: t.TempDir()})
	if err != nil {
		t.Fatalf("gateway.New: %v", err)
	}

	reqCtx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		var lastErr error
		for _, err := range gw.ExecuteIR(reqCtx, &ir.Request{
			Model:  "local-gpu/auto",
			Stream: true,
			Messages: []ir.Message{{
				Role:    "user",
				Content: []ir.ContentBlock{{Type: "text", Text: "stream forever"}},
			}},
		}) {
			if err != nil {
				lastErr = err
				break
			}
		}
		done <- lastErr
	}()

	<-started
	cancelAt := time.Now()
	cancel()

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
		if elapsed := time.Since(cancelAt); elapsed > 2*time.Second {
			t.Fatalf("ExecuteIR took too long to abort: %v", elapsed)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("ExecuteIR did not abort after cancel")
	}

	if got := hits.Load(); got != 1 {
		t.Fatalf("expected 1 upstream attempt (no retry on cancel), got %d", got)
	}
}
