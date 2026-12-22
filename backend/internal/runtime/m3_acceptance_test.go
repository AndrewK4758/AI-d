package runtime_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ak/aid/backend/internal/config"
	"github.com/ak/aid/backend/internal/gateway"
	"github.com/ak/aid/backend/internal/runtime"
	"github.com/ak/aid/backend/internal/store/sqlite"
	"google.golang.org/adk/v2/artifact"
	"google.golang.org/adk/v2/memory"
)

type eventRecorder struct {
	mu     sync.Mutex
	topics []string
}

func (r *eventRecorder) PublishEvent(topic, _, _, _ string, _ map[string]any) {
	r.mu.Lock()
	r.topics = append(r.topics, topic)
	r.mu.Unlock()
}

func (r *eventRecorder) has(topic string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, t := range r.topics {
		if t == topic {
			return true
		}
	}
	return false
}

func TestM3CompactionOffloadMemoryAndZeroSecretLeak(t *testing.T) {
	ctx := context.Background()
	canary := "sk-proj-SUPERSECRET1234567890ABCDEFGH"
	ws := t.TempDir()
	dbPath := filepath.Join(t.TempDir(), "m3_state.db")
	cassDir := t.TempDir()
	artDir := t.TempDir()

	// Seed a >8 KiB file inside workspace containing the secret canary.
	bigContent := "BIG_FILE_HEAD\n" + strings.Repeat("telemetry line abcdefghijklmnopqrstuvwxyz\n", 260) + "secret=" + canary + "\nBIG_FILE_TAIL\n"
	if err := os.WriteFile(filepath.Join(ws, "huge.log"), []byte(bigContent), 0o600); err != nil {
		t.Fatalf("write huge.log: %v", err)
	}

	var callNum atomic.Int32
	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/embeddings" {
			body, _ := io.ReadAll(r.Body)
			if strings.Contains(string(body), canary) {
				t.Errorf("secret leaked to /v1/embeddings")
			}
			var req struct {
				Input []string `json:"input"`
			}
			_ = json.Unmarshal(body, &req)
			data := make([]map[string]any, 0, len(req.Input))
			for i, s := range req.Input {
				vec := []float32{0.1, 0.9}
				if strings.Contains(strings.ToLower(s), "us-east-4") || strings.Contains(strings.ToLower(s), "region") {
					vec = []float32{0.99, 0.01}
				}
				data = append(data, map[string]any{"index": i, "embedding": vec})
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"model": "mock-embed", "data": data})
			return
		}

		body, _ := io.ReadAll(r.Body)
		bodyStr := string(body)
		if strings.Contains(bodyStr, canary) {
			t.Errorf("secret leaked to upstream LLM")
		}
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(bodyStr, "Summarize the conversation history below") {
			_, _ = io.WriteString(w, `{"id":"sum1","object":"chat.completion","model":"qwen3","choices":[{"index":0,"message":{"role":"assistant","content":"## Task Goal\nFix huge.log\n## Verbatim Decisions & Facts\ndeploy-region=us-east-4"}}],"usage":{"prompt_tokens":120,"completion_tokens":40}}`)
			return
		}
		n := callNum.Add(1)
		switch n {
		case 1:
			// Turn 1: call fs_read on >8 KiB huge.log to verify artifact offloading.
			_, _ = io.WriteString(w, `{"id":"c1","object":"chat.completion","model":"qwen3","choices":[{"index":0,"message":{"role":"assistant","content":"<tool_call>{\"name\":\"fs_read\",\"arguments\":{\"path\":\"huge.log\"}}</tool_call>"}}],"usage":{"prompt_tokens":120,"completion_tokens":20}}`)
		case 2:
			// Return large prompt_tokens above 75% of OverrideNCtx=400 (threshold=300).
			_, _ = io.WriteString(w, `{"id":"c2","object":"chat.completion","model":"qwen3","choices":[{"index":0,"message":{"role":"assistant","content":"Decision locked: deploy-region=us-east-4."}}],"usage":{"prompt_tokens":360,"completion_tokens":30}}`)
		default:
			_, _ = io.WriteString(w, `{"id":"c3","object":"chat.completion","model":"qwen3","choices":[{"index":0,"message":{"role":"assistant","content":"Confirmed deploy-region=us-east-4 after compaction."}}],"usage":{"prompt_tokens":180,"completion_tokens":20}}`)
		}
	}))
	defer mockLLM.Close()

	db, err := sqlite.Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	defer func() { _ = db.Close() }()

	cfg := config.DefaultConfig()
	cfg.Sandbox.Mode = "policy-only"
	cfg.Lanes = map[string]config.LaneConfig{
		"local-gpu": {
			Driver: "llamacpp", BaseURL: mockLLM.URL, MaxConcurrent: 2, QueueTimeout: 5 * time.Second,
			CachePrompt: true, SlotAffinity: true, SlotCount: 4,
			CircuitBreaker: config.CircuitBreakerConfig{FailureThreshold: 3, OpenDuration: time.Second, HalfOpenMaxProbes: 1},
			Retries:        config.RetryConfig{MaxAttempts: 1},
		},
	}
	cfg.Routes = []config.RouteConfig{
		{Alias: "code", Primary: "local-gpu/qwen3"},
		{Alias: "embed-default", Primary: "local-gpu/mock-embed"},
	}

	pub := &eventRecorder{}
	gw, err := gateway.New(gateway.Options{Config: cfg, Store: db, Publisher: pub, CassettesDir: cassDir})
	if err != nil {
		t.Fatalf("gateway.New: %v", err)
	}

	mgr, err := runtime.NewManager(runtime.ManagerOptions{
		Config:                 cfg,
		Store:                  db,
		Gateway:                gw,
		Publisher:              pub,
		ArtifactsDir:           artDir,
		CompactionNCtxOverride: 400, // 75% watermark = 300 tokens
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}

	waitRun := func(runID string) runtime.RunRecord {
		t.Helper()
		deadline := time.Now().Add(8 * time.Second)
		for time.Now().Before(deadline) {
			rec, _ := mgr.GetRun(runID)
			if rec.Status == runtime.RunStatusCompleted || rec.Status == runtime.RunStatusFailed {
				if rec.Status == runtime.RunStatusFailed {
					t.Fatalf("run %s failed: %s", runID, rec.Error)
				}
				return rec
			}
			time.Sleep(15 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for run %s", runID)
		return runtime.RunRecord{}
	}

	// Run 1: reads huge.log (>8 KiB -> offloaded), logs secret canary in prompt, crosses 75% watermark.
	r1, err := mgr.StartRun(ctx, runtime.StartRunParams{
		AgentName:     "aid",
		WorkspaceRoot: ws,
		Model:         "aid/code",
		Prompt:        "Inspect huge.log and record deploy-region=us-east-4 token=" + canary,
	})
	if err != nil {
		t.Fatalf("StartRun 1: %v", err)
	}
	waitRun(r1.RunID)

	// Run 2 on same session triggers tail compaction checkpoint with >2 events accumulated and prompt_tokens=360.
	r2, err := mgr.StartRun(ctx, runtime.StartRunParams{
		SessionID:     r1.SessionID,
		AgentName:     "aid",
		WorkspaceRoot: ws,
		Model:         "aid/code",
		Prompt:        "What is the locked deploy region?",
	})
	if err != nil {
		t.Fatalf("StartRun 2: %v", err)
	}
	res2 := waitRun(r2.RunID)
	if !strings.Contains(res2.ResponseText, "us-east-4") {
		t.Fatalf("expected us-east-4 retained in run 2, got %q", res2.ResponseText)
	}

	// Verify >8 KiB artifact was persisted on disk and contains BIG_FILE_TAIL without canary.
	arts, err := db.ListArtifacts(ctx, r1.SessionID)
	if err != nil || len(arts) == 0 {
		t.Fatalf("expected offloaded artifact for huge.log, got %+v err=%v", arts, err)
	}
	parts := strings.Split(arts[0].ArtifactID, "::")
	if len(parts) < 2 {
		t.Fatalf("unexpected artifact id format: %s", arts[0].ArtifactID)
	}
	loadedArt, err := mgr.ArtifactService().Load(ctx, &artifact.LoadRequest{
		AppName: "aid", UserID: "local", SessionID: r1.SessionID, FileName: parts[1],
	})
	if err != nil {
		t.Fatalf("Load offloaded artifact %s: %v", arts[0].ArtifactID, err)
	}
	if !strings.Contains(loadedArt.Part.Text, "BIG_FILE_TAIL") {
		t.Fatalf("offloaded artifact missing tail marker")
	}

	// Verify hybrid memory recalls deploy-region=us-east-4.
	memRes, err := mgr.MemoryService().SearchMemory(ctx, &memory.SearchRequest{
		AppName: "aid", UserID: "local", Query: "deploy region",
	})
	if err != nil || len(memRes.Memories) == 0 {
		t.Fatalf("expected memory recall hit, got %+v err=%v", memRes, err)
	}
	foundRegion := false
	for _, m := range memRes.Memories {
		if m.Content != nil && len(m.Content.Parts) > 0 && strings.Contains(m.Content.Parts[0].Text, "us-east-4") {
			foundRegion = true
		}
	}
	if !foundRegion {
		t.Fatalf("expected us-east-4 in recalled memories: %+v", memRes.Memories)
	}

	// Verify compaction checkpoint event persisted in SQLite.
	evs, err := db.ListADKEvents(ctx, r1.SessionID)
	if err != nil {
		t.Fatalf("ListADKEvents: %v", err)
	}
	hasCheckpoint := false
	for _, e := range evs {
		if e.IsCheckpoint && e.Kind == "compaction" {
			hasCheckpoint = true
		}
	}
	if !hasCheckpoint {
		t.Fatalf("expected compaction checkpoint event (topics=%v, events=%d)", pub.topics, len(evs))
	}

	// Close DB to flush WAL and scan EVERY byte on disk (SQLite, cassettes, artifacts) for the raw secret canary.
	_ = db.Close()
	for _, root := range []string{filepath.Dir(dbPath), cassDir, artDir} {
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, werr error) error {
			if werr != nil || d.IsDir() {
				return nil
			}
			raw, rerr := os.ReadFile(p)
			if rerr != nil {
				return nil
			}
			if bytes.Contains(raw, []byte(canary)) {
				return fmt.Errorf("RAW SECRET CANARY LEAKED in %s", p)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
