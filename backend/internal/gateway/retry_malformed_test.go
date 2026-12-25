package gateway_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ak/aid/backend/internal/config"
	"github.com/ak/aid/backend/internal/gateway"
	"github.com/ak/aid/backend/internal/gateway/ir"
	"github.com/ak/aid/backend/internal/store"
	"github.com/ak/aid/backend/internal/store/sqlite"
)

type retrySpyEvent struct {
	topic   string
	payload map[string]any
}

type retrySpyPublisher struct {
	mu     sync.Mutex
	events []retrySpyEvent
}

func (p *retrySpyPublisher) PublishEvent(topic, _, _, _ string, payload map[string]any) {
	cp := make(map[string]any, len(payload))
	for k, v := range payload {
		cp[k] = v
	}
	p.mu.Lock()
	p.events = append(p.events, retrySpyEvent{topic: topic, payload: cp})
	p.mu.Unlock()
}

func (p *retrySpyPublisher) retryEvents() []retrySpyEvent {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []retrySpyEvent
	for _, ev := range p.events {
		if ev.topic == "proxy.tool.retry" {
			out = append(out, ev)
		}
	}
	return out
}

func newRetryGateway(t *testing.T, baseURL, driver string, retryEnabled bool) (*gateway.Service, store.Store, *retrySpyPublisher) {
	t.Helper()
	db, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "retry.db"))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	cfg := config.DefaultConfig()
	cfg.Guardrails.RetryOnMalformedTool = retryEnabled
	cfg.Lanes = map[string]config.LaneConfig{
		"local-gpu": {
			Driver:        driver,
			BaseURL:       baseURL,
			MaxConcurrent: 2,
			QueueTimeout:  2 * time.Second,
			CircuitBreaker: config.CircuitBreakerConfig{
				FailureThreshold:  3,
				OpenDuration:      time.Second,
				HalfOpenMaxProbes: 1,
			},
			Retries: config.RetryConfig{MaxAttempts: 1},
		},
	}
	pub := &retrySpyPublisher{}
	gw, err := gateway.New(gateway.Options{Config: cfg, Store: db, Publisher: pub, CassettesDir: t.TempDir()})
	if err != nil {
		t.Fatalf("gateway.New: %v", err)
	}
	return gw, db, pub
}

func TestRetryOnMalformedToolStreamSucceedsAtZeroFlush(t *testing.T) {
	var calls atomic.Int32
	var mu sync.Mutex
	var bodies []string

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(b))
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		if n == 1 {
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"<tool_call>{bad\"}}]}\n\n")
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
			return
		}
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_ok\",\"type\":\"function\",\"function\":{\"name\":\"fs.read\",\"arguments\":\"{\\\"path\\\":\\\"main.go\\\"}\"}}]}}]}\n\n")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer upstream.Close()

	gw, db, pub := newRetryGateway(t, upstream.URL, "llamacpp", true)
	proxy := httptest.NewServer(gw.ProxyHandler())
	defer proxy.Close()

	reqBody := `{
		"model":"local-gpu/qwen3",
		"stream":true,
		"tools":[{"type":"function","function":{"name":"fs.read","parameters":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}}}],
		"messages":[{"role":"user","content":"read main.go"}]
	}`
	resp, err := http.Post(proxy.URL+"/v1/chat/completions", "application/json", strings.NewReader(reqBody))
	if err != nil {
		t.Fatalf("POST /v1/chat/completions: %v", err)
	}
	outBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	outStr := string(outBytes)

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", resp.StatusCode, outStr)
	}
	if calls.Load() != 2 {
		t.Fatalf("expected 2 upstream calls (attempt 0 + 1 retry), got %d", calls.Load())
	}
	if strings.Contains(outStr, "{bad") || !strings.Contains(outStr, "call_ok") || !strings.Contains(outStr, "main.go") {
		t.Fatalf("unexpected SSE output:\n%s", outStr)
	}

	mu.Lock()
	retryBody := bodies[1]
	mu.Unlock()
	for _, want := range []string{`"tool_choice":"required"`, `"strict":true`, `"grammar"`, "malformed JSON", `"temperature":0`} {
		if !strings.Contains(retryBody, want) {
			t.Fatalf("retry body missing %q:\n%s", want, retryBody)
		}
	}

	traces, err := db.ListProxyTraces(context.Background(), store.TraceFilter{})
	if err != nil || len(traces) != 1 || !strings.Contains(traces[0].RepairsJSON, "malformed_tool_retry") {
		t.Fatalf("expected malformed_tool_retry in trace, got %+v err=%v", traces, err)
	}
	detail, err := gw.GetTraceDetail(context.Background(), traces[0].TraceID)
	if err != nil || !strings.Contains(detail.RawToolPreview, "{bad") || !strings.Contains(detail.RepairedToolPreview, "fs.read") {
		t.Fatalf("expected raw & repaired previews on trace detail, got %+v err=%v", detail, err)
	}
	evs := pub.retryEvents()
	if len(evs) != 1 || evs[0].payload["outcome"] != "succeeded" {
		t.Fatalf("expected single proxy.tool.retry succeeded event, got %+v", evs)
	}
}

func TestRetrySkippedAfterFlushedUserBytes(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Checking file... \"}}]}\n\n")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"<tool_call>{bad</tool_call>\"}}]}\n\n")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer upstream.Close()

	gw, db, pub := newRetryGateway(t, upstream.URL, "llamacpp", true)
	proxy := httptest.NewServer(gw.ProxyHandler())
	defer proxy.Close()

	reqBody := `{
		"model":"local-gpu/qwen3",
		"stream":true,
		"tools":[{"type":"function","function":{"name":"fs.read","parameters":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}}}],
		"messages":[{"role":"user","content":"read main.go"}]
	}`
	resp, err := http.Post(proxy.URL+"/v1/chat/completions", "application/json", strings.NewReader(reqBody))
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	outBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", resp.StatusCode, string(outBytes))
	}
	if calls.Load() != 1 {
		t.Fatalf("must NOT retry after user bytes flushed; got %d upstream calls", calls.Load())
	}
	if !strings.Contains(string(outBytes), "Checking file...") || !strings.Contains(string(outBytes), "{bad") {
		t.Fatalf("expected flushed prose and raw fallback text, got:\n%s", string(outBytes))
	}
	traces, _ := db.ListProxyTraces(context.Background(), store.TraceFilter{})
	if len(traces) != 1 || !strings.Contains(traces[0].RepairsJSON, "malformed_tool_unretryable") {
		t.Fatalf("expected malformed_tool_unretryable tag, got %+v", traces)
	}
	evs := pub.retryEvents()
	if len(evs) != 1 || evs[0].payload["outcome"] != "skipped_emitted_output" {
		t.Fatalf("expected skipped_emitted_output event, got %+v", evs)
	}
}

func TestRetryDoubleFailureReturns502AndRecordsTelemetry(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"<tool_call>{still_bad</tool_call>\"}}]}\n\n")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer upstream.Close()

	gw, db, pub := newRetryGateway(t, upstream.URL, "llamacpp", true)
	proxy := httptest.NewServer(gw.ProxyHandler())
	defer proxy.Close()

	reqBody := `{
		"model":"local-gpu/qwen3",
		"stream":true,
		"tools":[{"type":"function","function":{"name":"fs.read","parameters":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}}}],
		"messages":[{"role":"user","content":"read main.go"}]
	}`
	resp, err := http.Post(proxy.URL+"/v1/chat/completions", "application/json", strings.NewReader(reqBody))
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	b, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()

	if calls.Load() != 2 {
		t.Fatalf("expected exactly 2 upstream calls (never 3), got %d", calls.Load())
	}
	if resp.StatusCode != http.StatusBadGateway || !strings.Contains(string(b), "malformed_tool_retry_failed") {
		t.Fatalf("expected 502 malformed_tool_retry_failed, got status=%d body=%s", resp.StatusCode, string(b))
	}
	traces, _ := db.ListProxyTraces(context.Background(), store.TraceFilter{})
	if len(traces) != 1 || traces[0].StatusCode != http.StatusBadGateway || !strings.Contains(traces[0].RepairsJSON, "malformed_tool_retry_failed") {
		t.Fatalf("unexpected double-failure trace: %+v", traces)
	}
	evs := pub.retryEvents()
	if len(evs) != 1 || evs[0].payload["outcome"] != "failed" {
		t.Fatalf("expected failed retry event, got %+v", evs)
	}
}

func TestRetryDisabledDoesNotRetry(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"<tool_call>{bad</tool_call>\"}}]}\n\n")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer upstream.Close()

	gw, _, pub := newRetryGateway(t, upstream.URL, "llamacpp", false)
	proxy := httptest.NewServer(gw.ProxyHandler())
	defer proxy.Close()

	reqBody := `{
		"model":"local-gpu/qwen3",
		"stream":true,
		"tools":[{"type":"function","function":{"name":"fs.read","parameters":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}}}],
		"messages":[{"role":"user","content":"read main.go"}]
	}`
	resp, err := http.Post(proxy.URL+"/v1/chat/completions", "application/json", strings.NewReader(reqBody))
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	_, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if calls.Load() != 1 || len(pub.retryEvents()) != 0 {
		t.Fatalf("expected 1 call and 0 retry events when disabled, calls=%d events=%+v", calls.Load(), pub.retryEvents())
	}
}

func TestRetryStructuredMalformedToolOmitsGrammarOnLlamaCpp(t *testing.T) {
	var calls atomic.Int32
	var mu sync.Mutex
	var bodies []string

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(b))
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		if n == 1 {
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"bad_1\",\"type\":\"function\",\"function\":{\"name\":\"fs.read\",\"arguments\":\"{not_json\"}}]}}]}\n\n")
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n")
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
			return
		}
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"good_1\",\"type\":\"function\",\"function\":{\"name\":\"fs.read\",\"arguments\":\"{\\\"path\\\":\\\"ok.go\\\"}\"}}]}}]}\n\n")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer upstream.Close()

	gw, _, _ := newRetryGateway(t, upstream.URL, "llamacpp", true)
	proxy := httptest.NewServer(gw.ProxyHandler())
	defer proxy.Close()

	reqBody := `{
		"model":"local-gpu/qwen3",
		"stream":true,
		"tools":[{"type":"function","function":{"name":"fs.read","parameters":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}}}],
		"messages":[{"role":"user","content":"read ok.go"}]
	}`
	resp, err := http.Post(proxy.URL+"/v1/chat/completions", "application/json", strings.NewReader(reqBody))
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	outBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || calls.Load() != 2 || !strings.Contains(string(outBytes), "good_1") {
		t.Fatalf("unexpected structured retry result status=%d calls=%d body=%s", resp.StatusCode, calls.Load(), string(outBytes))
	}
	mu.Lock()
	retryBody := bodies[1]
	mu.Unlock()
	if strings.Contains(retryBody, `"grammar"`) {
		t.Fatalf("structured failure retry must NOT attach grammar on llamacpp: %s", retryBody)
	}
}

func TestRetrySkippedAfterValidToolCallEmitted(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		// Valid tool_call #0 emitted BEFORE malformed tool_call #1.
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"ok_0\",\"type\":\"function\",\"function\":{\"name\":\"fs.read\",\"arguments\":\"{\\\"path\\\":\\\"first.go\\\"}\"}}]}}]}\n\n")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":1,\"id\":\"bad_1\",\"type\":\"function\",\"function\":{\"name\":\"fs.read\",\"arguments\":\"{broken\"}}]}}]}\n\n")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer upstream.Close()

	gw, db, pub := newRetryGateway(t, upstream.URL, "llamacpp", true)
	proxy := httptest.NewServer(gw.ProxyHandler())
	defer proxy.Close()

	reqBody := `{
		"model":"local-gpu/qwen3",
		"stream":true,
		"tools":[{"type":"function","function":{"name":"fs.read","parameters":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}}}],
		"messages":[{"role":"user","content":"read files"}]
	}`
	resp, err := http.Post(proxy.URL+"/v1/chat/completions", "application/json", strings.NewReader(reqBody))
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	outBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	outStr := string(outBytes)
	if calls.Load() != 1 {
		t.Fatalf("must NOT retry after valid tool_call #0 was emitted; got %d calls", calls.Load())
	}
	if strings.Contains(outStr, `"id":"bad_1"`) {
		t.Fatalf("must NOT emit invalid structured tool_call #1 as tool_calls frame:\n%s", outStr)
	}
	if !strings.Contains(outStr, `"finish_reason":"tool_calls"`) || !strings.Contains(outStr, "data: [DONE]") || !strings.Contains(outStr, "{broken") {
		t.Fatalf("expected fallback text + preserved finish_reason/[DONE]:\n%s", outStr)
	}
	traces, _ := db.ListProxyTraces(context.Background(), store.TraceFilter{})
	if len(traces) != 1 || !strings.Contains(traces[0].RepairsJSON, "malformed_tool_unretryable") {
		t.Fatalf("expected malformed_tool_unretryable tag, got %+v", traces)
	}
	evs := pub.retryEvents()
	if len(evs) != 1 || evs[0].payload["outcome"] != "skipped_emitted_output" {
		t.Fatalf("expected skipped_emitted_output event, got %+v", evs)
	}
}

func TestRetryAfterLiveThinkingReusesEncoderAndEmitsDialectErrorOnDoubleFail(t *testing.T) {
	for _, tc := range []struct {
		name           string
		path           string
		reqBody        string
		doubleFail     bool
		startEventName string
		wantErrSubstr  string
	}{
		{
			name:           "anthropic retry succeeds with single message_start",
			path:           "/v1/messages",
			reqBody:        `{"model":"local-gpu/qwen3","stream":true,"max_tokens":128,"tools":[{"name":"fs.read","input_schema":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}}],"messages":[{"role":"user","content":"read"}]}`,
			doubleFail:     false,
			startEventName: "event: message_start",
		},
		{
			name:           "anthropic double fail emits sse error frame",
			path:           "/v1/messages",
			reqBody:        `{"model":"local-gpu/qwen3","stream":true,"max_tokens":128,"tools":[{"name":"fs.read","input_schema":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}}],"messages":[{"role":"user","content":"read"}]}`,
			doubleFail:     true,
			startEventName: "event: message_start",
			wantErrSubstr:  "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"malformed_tool_retry_failed\"",
		},
		{
			name:           "responses retry succeeds with single response.created",
			path:           "/v1/responses",
			reqBody:        `{"model":"local-gpu/qwen3","stream":true,"tools":[{"type":"function","name":"fs.read","parameters":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}}],"input":"read"}`,
			doubleFail:     false,
			startEventName: "event: response.created",
		},
		{
			name:           "responses double fail emits sse error frame",
			path:           "/v1/responses",
			reqBody:        `{"model":"local-gpu/qwen3","stream":true,"tools":[{"type":"function","name":"fs.read","parameters":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}}],"input":"read"}`,
			doubleFail:     true,
			startEventName: "event: response.created",
			wantErrSubstr:  "event: error\ndata: {\"type\":\"error\",\"code\":\"malformed_tool_retry_failed\"",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				n := calls.Add(1)
				w.Header().Set("Content-Type", "text/event-stream")
				flusher, _ := w.(http.Flusher)
				if n == 1 {
					_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"<think>Planning</think>\"}}]}\n\n")
					if flusher != nil {
						flusher.Flush()
					}
					_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"<tool_call>{bad</tool_call>\"}}]}\n\n")
					_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
					_, _ = io.WriteString(w, "data: [DONE]\n\n")
					return
				}
				if tc.doubleFail {
					_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"<tool_call>{still_bad</tool_call>\"}}]}\n\n")
					_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
					_, _ = io.WriteString(w, "data: [DONE]\n\n")
					return
				}
				_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_ok\",\"type\":\"function\",\"function\":{\"name\":\"fs.read\",\"arguments\":\"{\\\"path\\\":\\\"live.go\\\"}\"}}]}}]}\n\n")
				_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n")
				_, _ = io.WriteString(w, "data: [DONE]\n\n")
			}))
			defer upstream.Close()

			gw, _, _ := newRetryGateway(t, upstream.URL, "llamacpp", true)
			proxy := httptest.NewServer(gw.ProxyHandler())
			defer proxy.Close()

			resp, err := http.Post(proxy.URL+tc.path, "application/json", strings.NewReader(tc.reqBody))
			if err != nil {
				t.Fatalf("POST %s: %v", tc.path, err)
			}
			outBytes, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			outStr := string(outBytes)

			if calls.Load() != 2 {
				t.Fatalf("expected 2 upstream calls, got %d", calls.Load())
			}
			if got := strings.Count(outStr, tc.startEventName); got != 1 {
				t.Fatalf("expected exactly 1 %q, got %d in:\n%s", tc.startEventName, got, outStr)
			}
			if tc.doubleFail {
				if !strings.Contains(outStr, "event: error\n") {
					t.Fatalf("missing event: error frame in:\n%s", outStr)
				}
				idx := strings.Index(outStr, "event: error\ndata: ")
				if idx < 0 {
					t.Fatalf("missing error data line in:\n%s", outStr)
				}
				line := outStr[idx+len("event: error\ndata: "):]
				if nl := strings.IndexByte(line, '\n'); nl >= 0 {
					line = line[:nl]
				}
				var env map[string]any
				if err := json.Unmarshal([]byte(line), &env); err != nil {
					t.Fatalf("invalid error json %q: %v", line, err)
				}
				if env["type"] != "error" || !strings.Contains(tc.wantErrSubstr, "malformed_tool_retry_failed") {
					t.Fatalf("unexpected error envelope: %+v", env)
				}
				if strings.HasPrefix(tc.path, "/v1/messages") {
					errObj, _ := env["error"].(map[string]any)
					if errObj["type"] != "malformed_tool_retry_failed" {
						t.Fatalf("expected anthropic error.type=malformed_tool_retry_failed, got %+v", env)
					}
				} else if env["code"] != "malformed_tool_retry_failed" {
					t.Fatalf("expected responses code=malformed_tool_retry_failed, got %+v", env)
				}
			} else if !strings.Contains(outStr, "live.go") {
				t.Fatalf("expected retried tool call in output:\n%s", outStr)
			}
		})
	}
}

func TestExecuteIRRetryParity(t *testing.T) {
	tools := []ir.ToolDef{{Name: "fs.read", SchemaJSON: json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}`)}}

	// 1. Success on retry
	t.Run("success", func(t *testing.T) {
		var calls atomic.Int32
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			n := calls.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			if n == 1 {
				_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"<tool_call>{bad</tool_call>\"}}]}\n\n")
				_, _ = io.WriteString(w, "data: [DONE]\n\n")
				return
			}
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"ir_ok\",\"type\":\"function\",\"function\":{\"name\":\"fs.read\",\"arguments\":\"{\\\"path\\\":\\\"ir.go\\\"}\"}}]}}]}\n\n")
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n")
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
		}))
		defer upstream.Close()
		gw, db, pub := newRetryGateway(t, upstream.URL, "llamacpp", true)
		var gotCalls []*ir.ToolCall
		for ev, err := range gw.ExecuteIR(context.Background(), &ir.Request{
			Model: "local-gpu/qwen3", Stream: true, Tools: tools,
			Messages: []ir.Message{{Role: "user", Content: []ir.ContentBlock{{Type: "text", Text: "read"}}}},
		}) {
			if err != nil {
				t.Fatalf("ExecuteIR retry success err: %v", err)
			}
			if ev.Type == ir.EventToolCall {
				gotCalls = append(gotCalls, ev.ToolCall)
			}
		}
		if calls.Load() != 2 || len(gotCalls) != 1 || gotCalls[0].ID != "ir_ok" {
			t.Fatalf("calls=%d gotCalls=%+v", calls.Load(), gotCalls)
		}
		traces, _ := db.ListProxyTraces(context.Background(), store.TraceFilter{})
		if len(traces) != 1 || !strings.Contains(traces[0].RepairsJSON, "malformed_tool_retry") {
			t.Fatalf("unexpected traces: %+v", traces)
		}
		if evs := pub.retryEvents(); len(evs) != 1 || evs[0].payload["outcome"] != "succeeded" {
			t.Fatalf("unexpected retry events: %+v", evs)
		}
	})

	// 2. Double failure yields explicit error
	t.Run("double_failure", func(t *testing.T) {
		var calls atomic.Int32
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"<tool_call>{bad</tool_call>\"}}]}\n\n")
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
		}))
		defer upstream.Close()
		gw, _, _ := newRetryGateway(t, upstream.URL, "llamacpp", true)
		var gotErr error
		for _, err := range gw.ExecuteIR(context.Background(), &ir.Request{
			Model: "local-gpu/qwen3", Stream: true, Tools: tools,
			Messages: []ir.Message{{Role: "user", Content: []ir.ContentBlock{{Type: "text", Text: "read"}}}},
		}) {
			if err != nil {
				gotErr = err
				break
			}
		}
		if calls.Load() != 2 || gotErr == nil || !strings.Contains(gotErr.Error(), "malformed_tool_retry_failed") {
			t.Fatalf("calls=%d gotErr=%v", calls.Load(), gotErr)
		}
	})

	// 3. Post-flush does not retry
	t.Run("post_flush_no_retry", func(t *testing.T) {
		var calls atomic.Int32
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Hello \"}}]}\n\n")
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"<tool_call>{bad</tool_call>\"}}]}\n\n")
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
		}))
		defer upstream.Close()
		gw, db, _ := newRetryGateway(t, upstream.URL, "llamacpp", true)
		for _, err := range gw.ExecuteIR(context.Background(), &ir.Request{
			Model: "local-gpu/qwen3", Stream: true, Tools: tools,
			Messages: []ir.Message{{Role: "user", Content: []ir.ContentBlock{{Type: "text", Text: "read"}}}},
		}) {
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		}
		if calls.Load() != 1 {
			t.Fatalf("expected 1 call post-flush, got %d", calls.Load())
		}
		traces, _ := db.ListProxyTraces(context.Background(), store.TraceFilter{})
		if len(traces) != 1 || !strings.Contains(traces[0].RepairsJSON, "malformed_tool_unretryable") {
			t.Fatalf("expected malformed_tool_unretryable, got %+v", traces)
		}
	})
}

func TestRetryNonStreamSameDialectRetryAndHealthyPassthrough(t *testing.T) {
	reqBody := `{
		"model":"local-gpu/qwen3",
		"stream":false,
		"tools":[{"type":"function","function":{"name":"fs.read","parameters":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}}}],
		"messages":[{"role":"user","content":"read a.go"}]
	}`

	t.Run("malformed_triggers_retry", func(t *testing.T) {
		var calls atomic.Int32
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			n := calls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			if n == 1 {
				_, _ = io.WriteString(w, `{"id":"c1","object":"chat.completion","model":"qwen3","choices":[{"index":0,"message":{"role":"assistant","tool_calls":[{"id":"bad","type":"function","function":{"name":"fs.read","arguments":"{broken"}}]}}],"usage":{"prompt_tokens":5,"completion_tokens":5}}`)
				return
			}
			_, _ = io.WriteString(w, `{"id":"c2","object":"chat.completion","model":"qwen3","choices":[{"index":0,"message":{"role":"assistant","tool_calls":[{"id":"good","type":"function","function":{"name":"fs.read","arguments":"{\"path\":\"a.go\"}"}}]}}],"usage":{"prompt_tokens":6,"completion_tokens":6}}`)
		}))
		defer upstream.Close()
		gw, db, pub := newRetryGateway(t, upstream.URL, "llamacpp", true)
		proxy := httptest.NewServer(gw.ProxyHandler())
		defer proxy.Close()

		resp, err := http.Post(proxy.URL+"/v1/chat/completions", "application/json", strings.NewReader(reqBody))
		if err != nil {
			t.Fatalf("POST: %v", err)
		}
		b, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK || calls.Load() != 2 || !strings.Contains(string(b), `"good"`) {
			t.Fatalf("status=%d calls=%d body=%s", resp.StatusCode, calls.Load(), string(b))
		}
		traces, _ := db.ListProxyTraces(context.Background(), store.TraceFilter{})
		if len(traces) != 1 || !strings.Contains(traces[0].RepairsJSON, "malformed_tool_retry") {
			t.Fatalf("unexpected trace: %+v", traces)
		}
		if evs := pub.retryEvents(); len(evs) != 1 || evs[0].payload["outcome"] != "succeeded" {
			t.Fatalf("unexpected events: %+v", evs)
		}
	})

	t.Run("healthy_preserves_bytes", func(t *testing.T) {
		rawOK := `{"id":"exact-1","object":"chat.completion","model":"qwen3","custom_vendor_field":"preserve-me","choices":[{"index":0,"message":{"role":"assistant","tool_calls":[{"id":"ok1","type":"function","function":{"name":"fs.read","arguments":"{\"path\":\"a.go\"}"}}]}}]}`
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, rawOK)
		}))
		defer upstream.Close()
		gw, _, _ := newRetryGateway(t, upstream.URL, "llamacpp", true)
		proxy := httptest.NewServer(gw.ProxyHandler())
		defer proxy.Close()

		resp, err := http.Post(proxy.URL+"/v1/chat/completions", "application/json", strings.NewReader(reqBody))
		if err != nil {
			t.Fatalf("POST: %v", err)
		}
		b, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK || string(b) != rawOK {
			t.Fatalf("expected verbatim passthrough:\n got: %s\nwant: %s", string(b), rawOK)
		}
	})

	t.Run("same_dialect_repairable_structured_reencodes", func(t *testing.T) {
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"rep-1","object":"chat.completion","model":"qwen3","choices":[{"index":0,"message":{"role":"assistant","tool_calls":[{"id":"r1","type":"function","function":{"name":"fs.read","arguments":"{'path':'fixed.go',}"}}]}}],"usage":{"prompt_tokens":4,"completion_tokens":4}}`)
		}))
		defer upstream.Close()
		gw, db, _ := newRetryGateway(t, upstream.URL, "llamacpp", true)
		proxy := httptest.NewServer(gw.ProxyHandler())
		defer proxy.Close()

		resp, err := http.Post(proxy.URL+"/v1/chat/completions", "application/json", strings.NewReader(reqBody))
		if err != nil {
			t.Fatalf("POST: %v", err)
		}
		b, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status=%d body=%s", resp.StatusCode, string(b))
		}
		var parsed struct {
			Choices []struct {
				Message struct {
					ToolCalls []struct {
						Function struct {
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"message"`
			} `json:"choices"`
		}
		if err := json.Unmarshal(b, &parsed); err != nil || len(parsed.Choices) != 1 || len(parsed.Choices[0].Message.ToolCalls) != 1 {
			t.Fatalf("unexpected response json %s err=%v", string(b), err)
		}
		gotArgs := parsed.Choices[0].Message.ToolCalls[0].Function.Arguments
		if gotArgs != `{"path":"fixed.go"}` {
			t.Fatalf("expected repaired JSON args, got %q (raw=%s)", gotArgs, string(b))
		}
		traces, _ := db.ListProxyTraces(context.Background(), store.TraceFilter{})
		if len(traces) != 1 || !strings.Contains(traces[0].RepairsJSON, "trailing_comma_quotes") {
			t.Fatalf("expected trailing_comma_quotes repair tag, got %+v", traces)
		}
	})
}

func TestRetryOneProsePlusMalformedFailsDouble(t *testing.T) {
	reqBody := `{
		"model":"local-gpu/qwen3",
		"stream":true,
		"tools":[{"type":"function","function":{"name":"fs.read","parameters":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}}}],
		"messages":[{"role":"user","content":"read a.go"}]
	}`
	t.Run("stream_proxy", func(t *testing.T) {
		var calls atomic.Int32
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			n := calls.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			if n == 1 {
				_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"<tool_call>{bad</tool_call>\"}}]}\n\n")
				_, _ = io.WriteString(w, "data: [DONE]\n\n")
				return
			}
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Sure! <tool_call>{still_bad</tool_call>\"}}]}\n\n")
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
		}))
		defer upstream.Close()
		gw, db, pub := newRetryGateway(t, upstream.URL, "llamacpp", true)
		proxy := httptest.NewServer(gw.ProxyHandler())
		defer proxy.Close()

		resp, err := http.Post(proxy.URL+"/v1/chat/completions", "application/json", strings.NewReader(reqBody))
		if err != nil {
			t.Fatalf("POST: %v", err)
		}
		b, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if calls.Load() != 2 || !strings.Contains(string(b), "malformed_tool_retry_failed") {
			t.Fatalf("expected double-fail error on retry 1 prose+malformed, calls=%d body=%s", calls.Load(), string(b))
		}
		traces, _ := db.ListProxyTraces(context.Background(), store.TraceFilter{})
		if len(traces) != 1 || traces[0].StatusCode != http.StatusBadGateway || !strings.Contains(traces[0].RepairsJSON, "malformed_tool_retry_failed") {
			t.Fatalf("expected 502 malformed_tool_retry_failed trace, got %+v", traces)
		}
		evs := pub.retryEvents()
		if len(evs) != 1 || evs[0].payload["outcome"] != "failed" {
			t.Fatalf("expected single outcome=failed event, got %+v", evs)
		}
	})

	t.Run("execute_ir_stream", func(t *testing.T) {
		var calls atomic.Int32
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			n := calls.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			if n == 1 {
				_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"<tool_call>{bad</tool_call>\"}}]}\n\n")
				_, _ = io.WriteString(w, "data: [DONE]\n\n")
				return
			}
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Sure! <tool_call>{still_bad</tool_call>\"}}]}\n\n")
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
		}))
		defer upstream.Close()
		gw, _, pub := newRetryGateway(t, upstream.URL, "llamacpp", true)
		var gotErr error
		for _, err := range gw.ExecuteIR(context.Background(), &ir.Request{
			Model: "local-gpu/qwen3", Stream: true,
			Tools:    []ir.ToolDef{{Name: "fs.read", SchemaJSON: json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}`)}},
			Messages: []ir.Message{{Role: "user", Content: []ir.ContentBlock{{Type: "text", Text: "read"}}}},
		}) {
			if err != nil {
				gotErr = err
				break
			}
		}
		if calls.Load() != 2 || gotErr == nil || !strings.Contains(gotErr.Error(), "malformed_tool_retry_failed") {
			t.Fatalf("expected ExecuteIR double-fail error, calls=%d err=%v", calls.Load(), gotErr)
		}
		if evs := pub.retryEvents(); len(evs) != 1 || evs[0].payload["outcome"] != "failed" {
			t.Fatalf("expected single outcome=failed event, got %+v", evs)
		}
	})
}

func TestStreamValidTextToolFollowedByMalformedDrainsDone(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"<tool_call>{\\\"name\\\":\\\"fs.read\\\",\\\"arguments\\\":{\\\"path\\\":\\\"first.go\\\"}}</tool_call>\"}}]}\n\n")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"<tool_call>{broken</tool_call>\"}}]}\n\n")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer upstream.Close()
	gw, db, pub := newRetryGateway(t, upstream.URL, "llamacpp", true)
	proxy := httptest.NewServer(gw.ProxyHandler())
	defer proxy.Close()

	resp, err := http.Post(proxy.URL+"/v1/messages", "application/json", strings.NewReader(`{
		"model":"local-gpu/qwen3",
		"stream":true,
		"max_tokens":128,
		"tools":[{"name":"fs.read","input_schema":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}}],
		"messages":[{"role":"user","content":"read"}]
	}`))
	if err != nil {
		t.Fatalf("POST /v1/messages: %v", err)
	}
	b, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	out := string(b)
	if calls.Load() != 1 || !strings.Contains(out, "first.go") || !strings.Contains(out, "{broken") || !strings.Contains(out, "event: message_stop") {
		t.Fatalf("expected single call with valid tool + broken text + message_stop, calls=%d out:\n%s", calls.Load(), out)
	}
	traces, _ := db.ListProxyTraces(context.Background(), store.TraceFilter{})
	if len(traces) != 1 || !strings.Contains(traces[0].RepairsJSON, "malformed_tool_unretryable") {
		t.Fatalf("expected malformed_tool_unretryable, got %+v", traces)
	}
	if evs := pub.retryEvents(); len(evs) != 1 || evs[0].payload["outcome"] != "skipped_emitted_output" {
		t.Fatalf("expected skipped_emitted_output, got %+v", evs)
	}
}
