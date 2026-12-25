package gateway_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ak/aid/backend/internal/config"
	"github.com/ak/aid/backend/internal/gateway"
	"github.com/ak/aid/backend/internal/gateway/ir"
)

func boolPtr(b bool) *bool { return &b }

func newRouteMatchTestLane(t *testing.T, label string) (*httptest.Server, *[]string, *sync.Mutex) {
	t.Helper()
	var mu sync.Mutex
	var hits []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		hits = append(hits, label+":"+r.URL.Path+":"+string(body))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/embeddings" {
			_, _ = io.WriteString(w, `{"model":"`+label+`","data":[{"index":0,"embedding":[0.25,0.75]}]}`)
			return
		}
		_, _ = io.WriteString(w, `{"id":"c1","object":"chat.completion","model":"`+label+`","choices":[{"index":0,"message":{"role":"assistant","content":"served by `+label+`"}}]}`)
	}))
	t.Cleanup(srv.Close)
	return srv, &hits, &mu
}

func testLaneCfg(baseURL, driver string) config.LaneConfig {
	return config.LaneConfig{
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
	}
}

func TestRouteMatchRequiresToolsAndMaxContextTokens(t *testing.T) {
	localSrv, localHits, lmu := newRouteMatchTestLane(t, "local-small")
	cloudSrv, cloudHits, cmu := newRouteMatchTestLane(t, "cloud-big")

	cfg := config.DefaultConfig()
	cfg.Lanes = map[string]config.LaneConfig{
		"local-gpu":  testLaneCfg(localSrv.URL, "llamacpp"),
		"cloud-fast": testLaneCfg(cloudSrv.URL, "openai"),
	}
	cfg.Routes = []config.RouteConfig{
		{
			Alias:   "default-code",
			Match:   config.RouteMatchConfig{RequiresTools: boolPtr(true), MaxContextTokens: 100},
			Primary: "local-gpu/small",
		},
		{
			Alias:   "default-code",
			Primary: "cloud-fast/big",
		},
	}

	gw, err := gateway.New(gateway.Options{Config: cfg, CassettesDir: t.TempDir()})
	if err != nil {
		t.Fatalf("gateway.New: %v", err)
	}
	proxy := httptest.NewServer(gw.ProxyHandler())
	defer proxy.Close()

	// 1. Small request WITH tools -> local-small
	resp, err := http.Post(proxy.URL+"/v1/chat/completions", "application/json", strings.NewReader(`{
		"model":"default-code",
		"stream":false,
		"tools":[{"type":"function","function":{"name":"ping","parameters":{"type":"object"}}}],
		"messages":[{"role":"user","content":"hi"}]
	}`))
	if err != nil {
		t.Fatalf("tool+small request: %v", err)
	}
	b, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(b), "served by local-small") {
		t.Fatalf("expected local-small, got status=%d body=%s", resp.StatusCode, string(b))
	}

	// 2. Small request WITHOUT tools -> cloud-big
	resp, err = http.Post(proxy.URL+"/v1/chat/completions", "application/json", strings.NewReader(`{
		"model":"default-code",
		"stream":false,
		"messages":[{"role":"user","content":"hi"}]
	}`))
	if err != nil {
		t.Fatalf("no-tools request: %v", err)
	}
	b, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(b), "served by cloud-big") {
		t.Fatalf("expected cloud-big for no-tools, got status=%d body=%s", resp.StatusCode, string(b))
	}

	// 3. Large request (>100 est tokens) WITH tools -> cloud-big
	bigMsg := strings.Repeat("word ", 120)
	resp, err = http.Post(proxy.URL+"/v1/chat/completions", "application/json", strings.NewReader(`{
		"model":"default-code",
		"stream":false,
		"tools":[{"type":"function","function":{"name":"ping","parameters":{"type":"object"}}}],
		"messages":[{"role":"user","content":"`+bigMsg+`"}]
	}`))
	if err != nil {
		t.Fatalf("tool+large request: %v", err)
	}
	b, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(b), "served by cloud-big") {
		t.Fatalf("expected cloud-big for large context, got status=%d body=%s", resp.StatusCode, string(b))
	}

	lmu.Lock()
	lCount := len(*localHits)
	lmu.Unlock()
	cmu.Lock()
	cCount := len(*cloudHits)
	cmu.Unlock()
	if lCount != 1 || cCount != 2 {
		t.Fatalf("unexpected hit counts local=%d cloud=%d", lCount, cCount)
	}
}

func TestRouteMatchDeclaredAliasMismatchFailsLoud(t *testing.T) {
	localSrv, localHits, lmu := newRouteMatchTestLane(t, "local")
	cfg := config.DefaultConfig()
	cfg.Lanes = map[string]config.LaneConfig{
		"local-gpu": testLaneCfg(localSrv.URL, "llamacpp"),
	}
	cfg.Routes = []config.RouteConfig{
		{
			Alias:   "strict-alias",
			Match:   config.RouteMatchConfig{RequiresTools: boolPtr(true)},
			Primary: "local-gpu/tool-model",
		},
		// Even with a wildcard route present, a declared alias whose predicate failed MUST fail loud.
		{
			Alias:   "*",
			Primary: "local-gpu/wildcard-model",
		},
	}

	gw, err := gateway.New(gateway.Options{Config: cfg, CassettesDir: t.TempDir()})
	if err != nil {
		t.Fatalf("gateway.New: %v", err)
	}
	proxy := httptest.NewServer(gw.ProxyHandler())
	defer proxy.Close()

	resp, err := http.Post(proxy.URL+"/v1/chat/completions", "application/json", strings.NewReader(`{
		"model":"strict-alias",
		"stream":false,
		"messages":[{"role":"user","content":"no tools here"}]
	}`))
	if err != nil {
		t.Fatalf("POST strict-alias: %v", err)
	}
	b, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway || !strings.Contains(string(b), "no_matching_route") {
		t.Fatalf("expected 502 no_matching_route, got status=%d body=%s", resp.StatusCode, string(b))
	}
	lmu.Lock()
	gotHits := len(*localHits)
	lmu.Unlock()
	if gotHits != 0 {
		t.Fatalf("expected 0 upstream hits on declared alias mismatch, got %d", gotHits)
	}
}

func TestRouteMatchEmbeddingsEndpointAndWildcardPrecedence(t *testing.T) {
	chatSrv, chatHits, chmu := newRouteMatchTestLane(t, "chat-lane")
	embedSrv, embedHits, emu := newRouteMatchTestLane(t, "embed-lane")
	directSrv, directHits, dmu := newRouteMatchTestLane(t, "direct-lane")

	cfg := config.DefaultConfig()
	cfg.Lanes = map[string]config.LaneConfig{
		"local-gpu":   testLaneCfg(chatSrv.URL, "llamacpp"),
		"lan-embed":   testLaneCfg(embedSrv.URL, "llamacpp"),
		"direct-lane": testLaneCfg(directSrv.URL, "llamacpp"),
	}
	cfg.Routes = []config.RouteConfig{
		{
			Alias:   "embed-default",
			Match:   config.RouteMatchConfig{Endpoint: "/v1/embeddings"},
			Primary: "lan-embed/bge-m3",
		},
		{
			Alias:   "*",
			Match:   config.RouteMatchConfig{Endpoint: "/v1/embeddings"},
			Primary: "lan-embed/bge-wildcard",
		},
	}

	gw, err := gateway.New(gateway.Options{Config: cfg, CassettesDir: t.TempDir()})
	if err != nil {
		t.Fatalf("gateway.New: %v", err)
	}
	proxy := httptest.NewServer(gw.ProxyHandler())
	defer proxy.Close()

	// 1. Exact alias on /v1/embeddings -> lan-embed/bge-m3
	res, err := gw.Embed(context.Background(), "embed-default", []string{"hello"})
	if err != nil {
		t.Fatalf("Embed(embed-default): %v", err)
	}
	if res.Lane != "lan-embed" || len(res.Vectors) != 1 {
		t.Fatalf("unexpected Embed result: %+v", res)
	}

	// 2. Chat request asking for embed-default on /v1/chat/completions fails loud (declared alias mismatch).
	resp, err := http.Post(proxy.URL+"/v1/chat/completions", "application/json", strings.NewReader(`{
		"model":"embed-default",
		"stream":false,
		"messages":[{"role":"user","content":"oops"}]
	}`))
	if err != nil {
		t.Fatalf("chat embed-default: %v", err)
	}
	b, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway || !strings.Contains(string(b), "no_matching_route") {
		t.Fatalf("expected 502 no_matching_route for embed-default on chat, got status=%d body=%s", resp.StatusCode, string(b))
	}

	// 3. Unknown model name on /v1/embeddings matches wildcard "*" -> lan-embed/bge-wildcard.
	resp, err = http.Post(proxy.URL+"/v1/embeddings", "application/json", strings.NewReader(`{
		"model":"any-embed-model",
		"input":"world"
	}`))
	if err != nil {
		t.Fatalf("POST /v1/embeddings wildcard: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for wildcard embedding, got %d", resp.StatusCode)
	}

	// 4. Direct lane/model MUST beat wildcard "*" (precedence: exact alias -> direct lane/model -> wildcard -> default).
	res, err = gw.Embed(context.Background(), "direct-lane/custom-embed", []string{"direct"})
	if err != nil {
		t.Fatalf("Embed(direct-lane/custom-embed): %v", err)
	}
	if res.Lane != "direct-lane" {
		t.Fatalf("expected direct-lane to beat wildcard *, got lane=%q", res.Lane)
	}

	chmu.Lock()
	cHits := len(*chatHits)
	chmu.Unlock()
	emu.Lock()
	eHits := append([]string(nil), (*embedHits)...)
	emu.Unlock()
	dmu.Lock()
	dHits := len(*directHits)
	dmu.Unlock()
	if cHits != 0 || len(eHits) != 2 || dHits != 1 {
		t.Fatalf("unexpected hits chat=%d embed=%d direct=%d", cHits, len(eHits), dHits)
	}
	if !strings.Contains(eHits[0], `"bge-m3"`) || !strings.Contains(eHits[1], `"bge-wildcard"`) {
		t.Fatalf("unexpected embed models: %v", eHits)
	}
}

func TestRouteMatchExecuteIRPredicates(t *testing.T) {
	smallSrv, smallHits, smu := newRouteMatchTestLane(t, "ir-small")
	bigSrv, bigHits, bmu := newRouteMatchTestLane(t, "ir-big")

	cfg := config.DefaultConfig()
	cfg.Lanes = map[string]config.LaneConfig{
		"local-gpu":  testLaneCfg(smallSrv.URL, "llamacpp"),
		"cloud-fast": testLaneCfg(bigSrv.URL, "openai"),
	}
	cfg.Routes = []config.RouteConfig{
		{
			Alias:   "ir-alias",
			Match:   config.RouteMatchConfig{RequiresTools: boolPtr(true), MaxContextTokens: 120},
			Primary: "local-gpu/small",
		},
		{
			Alias:   "ir-alias",
			Match:   config.RouteMatchConfig{Endpoint: "ir"},
			Primary: "cloud-fast/big",
		},
	}

	gw, err := gateway.New(gateway.Options{Config: cfg, CassettesDir: t.TempDir()})
	if err != nil {
		t.Fatalf("gateway.New: %v", err)
	}

	// With tools and small context -> ir-small.
	for _, err := range gw.ExecuteIR(context.Background(), &ir.Request{
		Model:    "ir-alias",
		Stream:   false,
		Tools:    []ir.ToolDef{{Name: "ping"}},
		Messages: []ir.Message{{Role: "user", Content: []ir.ContentBlock{{Type: "text", Text: "hi"}}}},
	}) {
		if err != nil {
			t.Fatalf("ExecuteIR small+tools: %v", err)
		}
	}

	// Without tools -> falls through to endpoint:"ir" -> ir-big.
	for _, err := range gw.ExecuteIR(context.Background(), &ir.Request{
		Model:    "ir-alias",
		Stream:   false,
		Messages: []ir.Message{{Role: "user", Content: []ir.ContentBlock{{Type: "text", Text: "hi"}}}},
	}) {
		if err != nil {
			t.Fatalf("ExecuteIR no-tools: %v", err)
		}
	}

	// With tools and large context (>120 est tokens) -> falls through to ir-big.
	for _, err := range gw.ExecuteIR(context.Background(), &ir.Request{
		Model:    "ir-alias",
		Stream:   false,
		Tools:    []ir.ToolDef{{Name: "ping"}},
		Messages: []ir.Message{{Role: "user", Content: []ir.ContentBlock{{Type: "text", Text: strings.Repeat("token ", 160)}}}},
	}) {
		if err != nil {
			t.Fatalf("ExecuteIR large+tools: %v", err)
		}
	}

	smu.Lock()
	sCount := len(*smallHits)
	smu.Unlock()
	bmu.Lock()
	bCount := len(*bigHits)
	bmu.Unlock()
	if sCount != 1 || bCount != 2 {
		t.Fatalf("unexpected ExecuteIR route hits small=%d big=%d", sCount, bCount)
	}
}
