package adkstore_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ak/aid/backend/internal/gateway/guard"
	"github.com/ak/aid/backend/internal/runtime/adkstore"
	"github.com/ak/aid/backend/internal/store/sqlite"
	"google.golang.org/adk/v2/artifact"
	"google.golang.org/adk/v2/memory"
	"google.golang.org/adk/v2/session"
	"google.golang.org/genai"
)

func TestSessionServicePersistenceAndSecretScrubbing(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "state.db")
	db, err := sqlite.Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	sc, _ := guard.NewScanner(guard.ModeRedact, nil)
	svc := adkstore.NewSessionService(db, sc)

	created, err := svc.Create(ctx, &session.CreateRequest{
		AppName:   "aid",
		UserID:    "local",
		SessionID: "ses_adk_1",
		State:     map[string]any{"workspace_root": "/tmp/ws"},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	canary := "sk-proj-ADKSECRET0123456789ABCDEF"
	ev := &session.Event{
		InvocationID: "inv_1",
		Author:       "user",
		Actions:      session.EventActions{StateDelta: map[string]any{"goal": "fix bug", "temp:ephemeral": "drop"}},
	}
	ev.Content = &genai.Content{Role: genai.RoleUser, Parts: []*genai.Part{{Text: "token=" + canary}}}
	if err := svc.AppendEvent(ctx, created.Session, ev); err != nil {
		t.Fatalf("AppendEvent: %v", err)
	}
	if ev.ID == "" {
		t.Fatalf("expected AppendEvent to assign event ID in place")
	}
	_ = db.Close()

	// Reopen DB and verify persistence + secret scrub + temp key stripped.
	db2, err := sqlite.Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("reopen sqlite: %v", err)
	}
	defer func() { _ = db2.Close() }()
	svc2 := adkstore.NewSessionService(db2, sc)
	got, err := svc2.Get(ctx, &session.GetRequest{AppName: "aid", UserID: "local", SessionID: "ses_adk_1"})
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Session.Events().Len() != 1 {
		t.Fatalf("expected 1 persisted event, got %d", got.Session.Events().Len())
	}
	txt := got.Session.Events().At(0).Content.Parts[0].Text
	if strings.Contains(txt, canary) {
		t.Fatalf("secret leaked into persisted adk_events: %s", txt)
	}
	if goal, err := got.Session.State().Get("goal"); err != nil || goal != "fix bug" {
		t.Fatalf("expected durable state goal=fix bug, got %v err=%v", goal, err)
	}
	if _, err := got.Session.State().Get("temp:ephemeral"); err == nil {
		t.Fatalf("expected temp:ephemeral stripped from durable state")
	}
}

func TestArtifactServiceVersioning(t *testing.T) {
	ctx := context.Background()
	db, _ := sqlite.Open(ctx, filepath.Join(t.TempDir(), "art.db"))
	defer func() { _ = db.Close() }()
	sc, _ := guard.NewScanner(guard.ModeRedact, nil)
	sesSvc := adkstore.NewSessionService(db, sc)
	_, err := sesSvc.Create(ctx, &session.CreateRequest{AppName: "aid", UserID: "local", SessionID: "ses_art"})
	if err != nil {
		t.Fatalf("Create session: %v", err)
	}

	artSvc := adkstore.NewArtifactService(t.TempDir(), db)
	s0, err := artSvc.Save(ctx, &artifact.SaveRequest{
		AppName: "aid", UserID: "local", SessionID: "ses_art", FileName: "out.txt",
		Part: &genai.Part{Text: "version zero"},
	})
	if err != nil || s0.Version != 0 {
		t.Fatalf("Save v0: %+v err=%v", s0, err)
	}
	s1, err := artSvc.Save(ctx, &artifact.SaveRequest{
		AppName: "aid", UserID: "local", SessionID: "ses_art", FileName: "out.txt",
		Part: &genai.Part{Text: "version one"},
	})
	if err != nil || s1.Version != 1 {
		t.Fatalf("Save v1: %+v err=%v", s1, err)
	}

	latest, err := artSvc.Load(ctx, &artifact.LoadRequest{AppName: "aid", UserID: "local", SessionID: "ses_art", FileName: "out.txt"})
	if err != nil || latest.Part.Text != "version one" {
		t.Fatalf("Load latest: %+v err=%v", latest, err)
	}
	v0 := int64(0)
	first, err := artSvc.Load(ctx, &artifact.LoadRequest{AppName: "aid", UserID: "local", SessionID: "ses_art", FileName: "out.txt", Version: &v0})
	if err != nil || first.Part.Text != "version zero" {
		t.Fatalf("Load v0: %+v err=%v", first, err)
	}
}

type fakeEmbedder struct{}

func (fakeEmbedder) Embed(_ context.Context, inputs []string) ([][]float32, string, error) {
	vecs := make([][]float32, len(inputs))
	for i, s := range inputs {
		ls := strings.ToLower(s)
		switch {
		case strings.Contains(ls, "region") || strings.Contains(ls, "us-east-4") || strings.Contains(ls, "deploy"):
			vecs[i] = []float32{1, 0, 0}
		case strings.Contains(ls, "sqlite") || strings.Contains(ls, "wal"):
			vecs[i] = []float32{0, 1, 0}
		default:
			vecs[i] = []float32{0, 0, 1}
		}
	}
	return vecs, "fake-embed", nil
}

func TestMemoryServiceHybridSearchAndSecretScrubbing(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "mem.db"))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	defer func() { _ = db.Close() }()

	sc, _ := guard.NewScanner(guard.ModeRedact, nil)
	memSvc := adkstore.NewMemoryService(db, sc, fakeEmbedder{})
	sesSvc := adkstore.NewSessionService(db, sc)
	sesResp, err := sesSvc.Create(ctx, &session.CreateRequest{AppName: "aid", UserID: "local", SessionID: "ses_m"})
	if err != nil {
		t.Fatalf("Create session: %v", err)
	}

	canary := "sk-proj-MEMSECRET0123456789ABCDEF"
	ev1 := &session.Event{InvocationID: "i1", Author: "user"}
	ev1.Content = &genai.Content{Role: genai.RoleUser, Parts: []*genai.Part{{Text: "We locked us-east-4 for prod with token " + canary}}}
	ev2 := &session.Event{InvocationID: "i2", Author: "user"}
	ev2.Content = &genai.Content{Role: genai.RoleUser, Parts: []*genai.Part{{Text: "Database uses SQLite WAL pragmas."}}}

	if err := memSvc.AddEventsToMemory(ctx, &memory.AddEventsRequest{
		AppName: "aid", UserID: "local", SessionID: sesResp.Session.ID(), Events: []*session.Event{ev1, ev2},
	}); err != nil {
		t.Fatalf("AddEventsToMemory: %v", err)
	}

	// Query matching semantically via embedding ("deploy region") even without exact keyword "us-east-4".
	res, err := memSvc.SearchMemory(ctx, &memory.SearchRequest{AppName: "aid", UserID: "local", Query: "deploy region"})
	if err != nil || len(res.Memories) == 0 {
		t.Fatalf("SearchMemory semantic: res=%+v err=%v", res, err)
	}
	topText := res.Memories[0].Content.Parts[0].Text
	if !strings.Contains(topText, "us-east-4") {
		t.Fatalf("expected us-east-4 memory at top, got %q", topText)
	}
	if strings.Contains(topText, canary) {
		t.Fatalf("secret leaked into memory store: %s", topText)
	}

	// Pure FTS5 query (no embedder) still works.
	ftsOnly := adkstore.NewMemoryService(db, sc, nil)
	res2, err := ftsOnly.SearchMemory(ctx, &memory.SearchRequest{AppName: "aid", UserID: "local", Query: "WAL pragmas"})
	if err != nil || len(res2.Memories) != 1 || !strings.Contains(res2.Memories[0].Content.Parts[0].Text, "SQLite") {
		t.Fatalf("SearchMemory FTS-only: res=%+v err=%v", res2, err)
	}
}
