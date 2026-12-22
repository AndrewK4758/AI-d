package runtime_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/ak/aid/backend/internal/config"
	"github.com/ak/aid/backend/internal/gateway"
	"github.com/ak/aid/backend/internal/runtime"
	"github.com/ak/aid/backend/internal/store/sqlite"
)

func TestA2AAgentCardAndSendMessage(t *testing.T) {
	ctx := context.Background()
	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"a2a1","object":"chat.completion","model":"qwen3","choices":[{"index":0,"message":{"role":"assistant","content":"hello from aid via a2a"}}],"usage":{"prompt_tokens":12,"completion_tokens":6}}`)
	}))
	defer mockLLM.Close()

	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "a2a.db"))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	defer func() { _ = db.Close() }()

	cfg := config.DefaultConfig()
	cfg.Sandbox.Mode = "policy-only"
	cfg.Lanes = map[string]config.LaneConfig{
		"local-gpu": {
			Driver: "llamacpp", BaseURL: mockLLM.URL, MaxConcurrent: 2, QueueTimeout: 2 * time.Second,
			CircuitBreaker: config.CircuitBreakerConfig{FailureThreshold: 3, OpenDuration: time.Second, HalfOpenMaxProbes: 1},
			Retries:        config.RetryConfig{MaxAttempts: 1},
		},
	}
	cfg.Routes = []config.RouteConfig{{Alias: "code", Primary: "local-gpu/qwen3"}}

	gw, err := gateway.New(gateway.Options{Config: cfg, Store: db, CassettesDir: t.TempDir()})
	if err != nil {
		t.Fatalf("gateway.New: %v", err)
	}
	mgr, err := runtime.NewManager(runtime.ManagerOptions{
		Config:       cfg,
		Store:        db,
		Gateway:      gw,
		ArtifactsDir: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}

	ws := t.TempDir()
	var a2aSrv *httptest.Server
	handler, card, err := mgr.A2AHandler("http://127.0.0.1:0", ws, "aid/code")
	if err != nil {
		t.Fatalf("A2AHandler: %v", err)
	}
	if card.Name != "aid" || !card.Capabilities.Streaming {
		t.Fatalf("unexpected AgentCard: %+v", card)
	}
	a2aSrv = httptest.NewServer(handler)
	defer a2aSrv.Close()

	// 1. Fetch /.well-known/agent-card.json
	cardResp, err := http.Get(a2aSrv.URL + "/.well-known/agent-card.json")
	if err != nil {
		t.Fatalf("GET agent card: %v", err)
	}
	cardBody, _ := io.ReadAll(cardResp.Body)
	_ = cardResp.Body.Close()
	if cardResp.StatusCode != http.StatusOK || !strings.Contains(string(cardBody), `"streaming":true`) {
		t.Fatalf("unexpected agent card response: status=%d body=%s", cardResp.StatusCode, string(cardBody))
	}

	// 2. Invoke JSON-RPC SendMessage through GatewayLLM
	sendParams := a2a.SendMessageRequest{
		Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart("say hello")),
	}
	rpcPayload, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "SendMessage",
		"params":  sendParams,
	})
	if err != nil {
		t.Fatalf("marshal rpc: %v", err)
	}
	rpcReq, _ := http.NewRequest(http.MethodPost, a2aSrv.URL+"/a2a", bytes.NewReader(rpcPayload))
	rpcReq.Header.Set("Content-Type", "application/json")
	rpcReq.Header.Set("A2A-Version", string(a2a.Version))
	rpcResp, err := http.DefaultClient.Do(rpcReq)
	if err != nil {
		t.Fatalf("POST /a2a: %v", err)
	}
	rpcBody, _ := io.ReadAll(rpcResp.Body)
	_ = rpcResp.Body.Close()
	if rpcResp.StatusCode != http.StatusOK || !strings.Contains(string(rpcBody), "hello from aid via a2a") {
		t.Fatalf("unexpected A2A SendMessage response: status=%d body=%s", rpcResp.StatusCode, string(rpcBody))
	}
}
