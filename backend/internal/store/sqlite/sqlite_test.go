package sqlite_test

import (
	"errors"
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ak/aid/backend/internal/store"
	"github.com/ak/aid/backend/internal/store/sqlite"
)

func TestOpenPragmasAndIdempotentReopen(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "state.db")

	db, err := sqlite.Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("Open() failed: %v", err)
	}

	var mode string
	if err := db.SQL().QueryRowContext(ctx, "PRAGMA journal_mode;").Scan(&mode); err != nil {
		t.Fatalf("query journal_mode: %v", err)
	}
	if strings.ToLower(mode) != "wal" {
		t.Fatalf("journal_mode = %q, want wal", mode)
	}

	var fk int
	if err := db.SQL().QueryRowContext(ctx, "PRAGMA foreign_keys;").Scan(&fk); err != nil {
		t.Fatalf("query foreign_keys: %v", err)
	}
	if fk != 1 {
		t.Fatalf("foreign_keys = %d, want 1", fk)
	}

	ver, err := db.SchemaVersion(ctx)
	if err != nil {
		t.Fatalf("SchemaVersion(): %v", err)
	}
	if ver != 2 {
		t.Fatalf("SchemaVersion() = %d, want 2", ver)
	}

	if err := db.Close(); err != nil {
		t.Fatalf("Close(): %v", err)
	}

	// Idempotent reopen must keep schema version 2 without errors.
	db2, err := sqlite.Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("second Open() failed: %v", err)
	}
	defer func() { _ = db2.Close() }()

	ver2, err := db2.SchemaVersion(ctx)
	if err != nil {
		t.Fatalf("second SchemaVersion(): %v", err)
	}
	if ver2 != 2 {
		t.Fatalf("second SchemaVersion() = %d, want 2", ver2)
	}
}

func TestFTS5MemorySearch(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "fts.db"))
	if err != nil {
		t.Fatalf("Open(): %v", err)
	}
	defer func() { _ = db.Close() }()

	if _, err := db.SQL().ExecContext(ctx,
		`INSERT INTO memory_fts(memory_id, scope, content) VALUES (?, ?, ?)`,
		"mem_1", "workspace:test", "bubblewrap namespace sandbox prevents secret leaks",
	); err != nil {
		t.Fatalf("insert memory_fts: %v", err)
	}

	var gotID string
	if err := db.SQL().QueryRowContext(ctx,
		`SELECT memory_id FROM memory_fts WHERE memory_fts MATCH ?`,
		"sandbox AND secret",
	).Scan(&gotID); err != nil {
		t.Fatalf("FTS5 MATCH failed: %v", err)
	}
	if gotID != "mem_1" {
		t.Fatalf("got memory_id = %q, want mem_1", gotID)
	}
}

func TestSessionsCRUDTable(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "sessions.db"))
	if err != nil {
		t.Fatalf("Open(): %v", err)
	}
	defer func() { _ = db.Close() }()

	cases := []struct {
		name    string
		params  store.CreateSessionParams
		wantErr bool
	}{
		{
			name: "missing agent_name",
			params: store.CreateSessionParams{
				WorkspaceRoot: "/tmp/ws",
			},
			wantErr: true,
		},
		{
			name: "missing workspace_root",
			params: store.CreateSessionParams{
				AgentName: "coder",
			},
			wantErr: true,
		},
		{
			name: "valid session with default policy",
			params: store.CreateSessionParams{
				Title:         "First session",
				AgentName:     "coder",
				WorkspaceRoot: "/tmp/ws",
			},
			wantErr: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec, err := db.CreateSession(ctx, tc.params)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got nil")
				}
				return
			}
			if err != nil {
				t.Fatalf("CreateSession() unexpected error: %v", err)
			}
			if !strings.HasPrefix(rec.SessionID, "ses_") {
				t.Fatalf("unexpected session_id %q", rec.SessionID)
			}
			if rec.PolicyProfile != "default-strict" {
				t.Fatalf("policy_profile = %q, want default-strict", rec.PolicyProfile)
			}
		})
	}

	list, err := db.ListSessions(ctx)
	if err != nil {
		t.Fatalf("ListSessions(): %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("len(ListSessions()) = %d, want 1", len(list))
	}
	if list[0].Title != "First session" {
		t.Fatalf("Title = %q, want First session", list[0].Title)
	}
}

func TestProxyTracesPersistenceAndFilters(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "traces.db"))
	if err != nil {
		t.Fatalf("Open(): %v", err)
	}
	defer func() { _ = db.Close() }()

	t1 := store.ProxyTraceRecord{
		TraceID:        "tr_1",
		CallerTag:      "claude-code",
		Mode:           "proxy",
		IngressDialect: "anthropic_messages",
		EgressDialect:  "anthropic_messages",
		Lane:           "cloud-frontier",
		ModelRequested: "claude-sonnet",
		ModelServed:    "claude-sonnet",
		PrefixHash:     "aaaa",
		KVPrefixStatus: "hit",
		StatusCode:     200,
		RepairsJSON:    "[]",
		CreatedAtNS:    100,
	}
	t2 := store.ProxyTraceRecord{
		TraceID:        "tr_2",
		CallerTag:      "opencode",
		Mode:           "record",
		IngressDialect: "openai_chat",
		EgressDialect:  "openai_chat",
		Lane:           "local-gpu",
		ModelRequested: "qwen3",
		ModelServed:    "qwen3",
		PrefixHash:     "bbbb",
		KVPrefixStatus: "partial",
		StatusCode:     200,
		RepairsJSON:    `["xml_tool_call"]`,
		RedactionCount: 1,
		FallbackHops:   1,
		CreatedAtNS:    200,
	}
	if err := db.RecordProxyTrace(ctx, t1); err != nil {
		t.Fatalf("RecordProxyTrace(t1): %v", err)
	}
	if err := db.RecordProxyTrace(ctx, t2); err != nil {
		t.Fatalf("RecordProxyTrace(t2): %v", err)
	}

	all, err := db.ListProxyTraces(ctx, store.TraceFilter{})
	if err != nil || len(all) != 2 || all[0].TraceID != "tr_2" {
		t.Fatalf("ListProxyTraces all = %+v, err=%v", all, err)
	}

	repaired, err := db.ListProxyTraces(ctx, store.TraceFilter{RepairedOnly: true, Lane: "local-gpu"})
	if err != nil || len(repaired) != 1 || repaired[0].TraceID != "tr_2" {
		t.Fatalf("ListProxyTraces repaired = %+v, err=%v", repaired, err)
	}

	if err := db.UpdateTraceCassette(ctx, "tr_2", "sha_xyz"); err != nil {
		t.Fatalf("UpdateTraceCassette: %v", err)
	}
	got, err := db.GetProxyTrace(ctx, "tr_2")
	if err != nil || got.CassetteSHA256 != "sha_xyz" {
		t.Fatalf("GetProxyTrace(tr_2) = %+v, err=%v", got, err)
	}
	if _, err := db.GetProxyTrace(ctx, "missing"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("GetProxyTrace(missing) err = %v, want ErrNotFound", err)
	}
}

func TestADKEventsArtifactsAndApprovalsAudit(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "adk.db"))
	if err != nil {
		t.Fatalf("Open(): %v", err)
	}
	defer func() { _ = db.Close() }()

	ses, err := db.CreateSession(ctx, store.CreateSessionParams{
		SessionID:     "ses_fixed",
		AgentName:     "aid",
		WorkspaceRoot: "/tmp/ws",
	})
	if err != nil || ses.SessionID != "ses_fixed" {
		t.Fatalf("CreateSession fixed id: ses=%+v err=%v", ses, err)
	}
	if err := db.UpdateSessionState(ctx, ses.SessionID, `{"k":"v"}`); err != nil {
		t.Fatalf("UpdateSessionState: %v", err)
	}
	renamed, err := db.UpdateSessionTitle(ctx, ses.SessionID, "  Renamed Session  ")
	if err != nil {
		t.Fatalf("UpdateSessionTitle: %v", err)
	}
	if renamed.Title != "Renamed Session" {
		t.Fatalf("Title = %q, want Renamed Session", renamed.Title)
	}
	if _, err := db.UpdateSessionTitle(ctx, "ses_missing_title", "Nope"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for missing session title update, got %v", err)
	}
	gotSes, err := db.GetSession(ctx, ses.SessionID)
	if err != nil || gotSes.StateJSON != `{"k":"v"}` {
		t.Fatalf("GetSession: got=%+v err=%v", gotSes, err)
	}

	evID, err := db.AppendADKEvent(ctx, store.ADKEventRecord{
		SessionID:    ses.SessionID,
		InvocationID: "inv_1",
		Author:       "user",
		Kind:         "user",
		PayloadJSON:  `{"id":"e1"}`,
	})
	if err != nil || evID <= 0 {
		t.Fatalf("AppendADKEvent: id=%d err=%v", evID, err)
	}
	evs, err := db.ListADKEvents(ctx, ses.SessionID)
	if err != nil || len(evs) != 1 || evs[0].PayloadJSON != `{"id":"e1"}` {
		t.Fatalf("ListADKEvents: evs=%+v err=%v", evs, err)
	}

	if err := db.RecordArtifact(ctx, store.ArtifactRecord{
		ArtifactID:  "art_1",
		SessionID:   ses.SessionID,
		SHA256:      "abc",
		MimeType:    "text/plain",
		ByteSize:    5,
		StoragePath: "/tmp/art/abc",
		SummaryText: "hello",
	}); err != nil {
		t.Fatalf("RecordArtifact: %v", err)
	}
	art, err := db.GetArtifact(ctx, "art_1")
	if err != nil || art.SHA256 != "abc" {
		t.Fatalf("GetArtifact: art=%+v err=%v", art, err)
	}

	if err := db.InsertApprovalAudit(ctx, store.ApprovalAuditRecord{
		ApprovalID:     "apr_1",
		SessionID:      ses.SessionID,
		ToolName:       "fs.edit",
		CapabilityTier: "workspace_write",
		ArgsSummary:    "main.go",
		Decision:       "pending",
		DecidedBy:      "pending",
	}); err != nil {
		t.Fatalf("InsertApprovalAudit: %v", err)
	}
	if err := db.UpdateApprovalAudit(ctx, "apr_1", "approve_once", "tui", "ok", 999); err != nil {
		t.Fatalf("UpdateApprovalAudit: %v", err)
	}
	audits, err := db.ListApprovalsAudit(ctx, ses.SessionID)
	if err != nil || len(audits) != 1 || audits[0].Decision != "approve_once" || audits[0].DecidedAtNS != 999 {
		t.Fatalf("ListApprovalsAudit: audits=%+v err=%v", audits, err)
	}

	if err := db.DeleteSession(ctx, ses.SessionID); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	if _, err := db.GetSession(ctx, ses.SessionID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected ErrNotFound after delete, got %v", err)
	}
	if err := db.DeleteSession(ctx, "ses_does_not_exist"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected ErrNotFound deleting missing session, got %v", err)
	}

	// Deleting a parent session detaches forked children instead of failing FK constraint.
	parent, err := db.CreateSession(ctx, store.CreateSessionParams{
		SessionID:     "ses_del_parent",
		Title:         "Parent",
		AgentName:     "aid",
		WorkspaceRoot: "/tmp/ws",
	})
	if err != nil {
		t.Fatalf("CreateSession parent: %v", err)
	}
	child, err := db.ForkSession(ctx, parent.SessionID, "Child")
	if err != nil {
		t.Fatalf("ForkSession child: %v", err)
	}
	if err := db.DeleteSession(ctx, parent.SessionID); err != nil {
		t.Fatalf("DeleteSession parent with child: %v", err)
	}
	gotChild, err := db.GetSession(ctx, child.SessionID)
	if err != nil {
		t.Fatalf("GetSession child after parent delete: %v", err)
	}
	if gotChild.ParentID != nil && *gotChild.ParentID != "" {
		t.Fatalf("expected detached child parent_id nil/empty, got %v", *gotChild.ParentID)
	}
}

func TestForkMemoryAndBudgetLedger(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "m3.db"))
	if err != nil {
		t.Fatalf("Open(): %v", err)
	}
	defer func() { _ = db.Close() }()

	parent, err := db.CreateSession(ctx, store.CreateSessionParams{
		SessionID:     "ses_parent",
		Title:         "Root Task",
		AgentName:     "aid",
		WorkspaceRoot: "/tmp/ws",
		StateJSON:     `{"goal":"parity"}`,
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if _, err := db.AppendADKEvent(ctx, store.ADKEventRecord{
		SessionID:    parent.SessionID,
		InvocationID: "inv_1",
		Author:       "user",
		Kind:         "user",
		PayloadJSON:  `{"id":"e1"}`,
	}); err != nil {
		t.Fatalf("AppendADKEvent: %v", err)
	}

	forked, err := db.ForkSession(ctx, parent.SessionID, "")
	if err != nil {
		t.Fatalf("ForkSession: %v", err)
	}
	if forked.ParentID == nil || *forked.ParentID != parent.SessionID {
		t.Fatalf("expected parent_id=%q, got %v", parent.SessionID, forked.ParentID)
	}
	if forked.StateJSON != `{"goal":"parity"}` {
		t.Fatalf("unexpected forked state: %s", forked.StateJSON)
	}
	forkEvs, err := db.ListADKEvents(ctx, forked.SessionID)
	if err != nil || len(forkEvs) != 1 || forkEvs[0].PayloadJSON != `{"id":"e1"}` {
		t.Fatalf("forked events mismatch: %+v err=%v", forkEvs, err)
	}
	if _, err := db.ForkSession(ctx, "missing_ses", "x"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for missing parent, got %v", err)
	}

	if err := db.PutMemory(ctx, store.MemoryEntryRecord{
		SessionID:      parent.SessionID,
		Scope:          "aid:local",
		Content:        "Deploy region locked to us-east-4 for llama-swap.",
		Embedding:      []float32{0.5, 0.25, -0.75},
		EmbeddingModel: "embed-test",
	}); err != nil {
		t.Fatalf("PutMemory: %v", err)
	}
	// Punctuation-heavy FTS query must not throw SQLite FTS5 syntax error.
	ftsHits, err := db.SearchMemoryFTS(ctx, "aid:local", "us-east-4: (llama-swap)?", 5)
	if err != nil || len(ftsHits) != 1 {
		t.Fatalf("SearchMemoryFTS: hits=%+v err=%v", ftsHits, err)
	}
	vecRows, err := db.ListMemoryWithEmbeddings(ctx, "aid:local", 10)
	if err != nil || len(vecRows) != 1 || len(vecRows[0].Embedding) != 3 || vecRows[0].Embedding[2] != -0.75 {
		t.Fatalf("ListMemoryWithEmbeddings: rows=%+v err=%v", vecRows, err)
	}

	if err := db.RecordProxyTrace(ctx, store.ProxyTraceRecord{
		TraceID:        "tr_budget",
		CallerTag:      "adk-internal",
		Mode:           "proxy",
		IngressDialect: "ir",
		EgressDialect:  "openai_chat",
		Lane:           "cloud-fast",
		ModelRequested: "gemini-flash",
		ModelServed:    "gemini-flash",
		PrefixHash:     "pf",
		KVPrefixStatus: "hit",
		StatusCode:     200,
	}); err != nil {
		t.Fatalf("RecordProxyTrace: %v", err)
	}
	now := time.Now().UnixNano()
	if err := db.RecordBudgetLedger(ctx, store.BudgetEntryRecord{
		Scope:       "session:" + parent.SessionID,
		TraceID:     "tr_budget",
		TokensTotal: 1200,
		CostUSD:     0.25,
		CreatedAtNS: now,
	}); err != nil {
		t.Fatalf("RecordBudgetLedger session: %v", err)
	}
	if err := db.RecordBudgetLedger(ctx, store.BudgetEntryRecord{
		Scope:       "global",
		TraceID:     "tr_budget",
		TokensTotal: 1200,
		CostUSD:     0.25,
		CreatedAtNS: now,
	}); err != nil {
		t.Fatalf("RecordBudgetLedger global: %v", err)
	}
	usage, err := db.QueryBudgetUsage(ctx, parent.SessionID, now-1000, now-1000)
	if err != nil {
		t.Fatalf("QueryBudgetUsage: %v", err)
	}
	if usage.SessionUSD != 0.25 || usage.SessionTokens != 1200 || usage.DailyUSD != 0.25 || usage.MonthlyUSD != 0.25 {
		t.Fatalf("unexpected budget usage: %+v", usage)
	}
}

func TestEvalRunsAndResults(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "eval.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = db.Close() }()

	if err := db.RecordEvalRun(ctx, store.EvalRunRecord{
		EvalRunID:   "eval_1",
		SuiteName:   "tool-repair-v1",
		Mode:        "replay",
		ModelsJSON:  `["cassette-baseline"]`,
		SummaryJSON: `[{"model":"cassette-baseline","passed":4,"total":4}]`,
	}); err != nil {
		t.Fatalf("RecordEvalRun: %v", err)
	}
	if err := db.RecordEvalResult(ctx, store.EvalResultRecord{
		EvalRunID:      "eval_1",
		CassetteSHA256: "abc123",
		Model:          "cassette-baseline",
		Passed:         true,
		ScoresJSON:     `{"json_schema":1}`,
		DiffJSON:       `{}`,
	}); err != nil {
		t.Fatalf("RecordEvalResult: %v", err)
	}

	got, err := db.GetEvalRun(ctx, "eval_1")
	if err != nil || got.SuiteName != "tool-repair-v1" {
		t.Fatalf("GetEvalRun: %+v err=%v", got, err)
	}
	if _, err := db.GetEvalRun(ctx, "missing"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
	runs, err := db.ListEvalRuns(ctx, 10)
	if err != nil || len(runs) != 1 {
		t.Fatalf("ListEvalRuns: %+v err=%v", runs, err)
	}
	results, err := db.ListEvalResults(ctx, "eval_1")
	if err != nil || len(results) != 1 || !results[0].Passed {
		t.Fatalf("ListEvalResults: %+v err=%v", results, err)
	}
}

func TestSessionContextDirsCreateUpdateAndFork(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "ctxdirs.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = db.Close() }()

	initialDirs := []store.ContextDir{
		{Path: "/tmp/shared-lib", Mode: "rw"},
		{Path: "/tmp/docs", Mode: "ro"},
	}
	ses, err := db.CreateSession(ctx, store.CreateSessionParams{
		SessionID:     "ses_ctx_1",
		Title:         "Multi-dir",
		AgentName:     "aid",
		WorkspaceRoot: "/tmp/proj",
		ContextDirs:   initialDirs,
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if len(ses.ContextDirs) != 2 || ses.ContextDirs[1].Mode != "ro" {
		t.Fatalf("unexpected initial ContextDirs: %+v", ses.ContextDirs)
	}

	got, err := db.GetSession(ctx, ses.SessionID)
	if err != nil || len(got.ContextDirs) != 2 || got.ContextDirs[0].Path != "/tmp/shared-lib" {
		t.Fatalf("GetSession ContextDirs mismatch: %+v err=%v", got.ContextDirs, err)
	}

	newWS := "/tmp/other-proj"
	updatedDirs := []store.ContextDir{{Path: "/tmp/extra", Mode: "rw"}}
	updated, err := db.UpdateSessionWorkspace(ctx, ses.SessionID, &newWS, &updatedDirs)
	if err != nil {
		t.Fatalf("UpdateSessionWorkspace: %v", err)
	}
	if updated.WorkspaceRoot != newWS || len(updated.ContextDirs) != 1 || updated.ContextDirs[0].Path != "/tmp/extra" {
		t.Fatalf("unexpected updated session: %+v", updated)
	}

	blankWS := "   "
	if _, err := db.UpdateSessionWorkspace(ctx, ses.SessionID, &blankWS, nil); err == nil {
		t.Fatalf("expected error for blank workspace_root")
	}
	if _, err := db.UpdateSessionWorkspace(ctx, "ses_missing", &newWS, nil); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for missing session, got %v", err)
	}

	forked, err := db.ForkSession(ctx, ses.SessionID, "Forked multi-dir")
	if err != nil {
		t.Fatalf("ForkSession: %v", err)
	}
	if forked.WorkspaceRoot != newWS || len(forked.ContextDirs) != 1 || forked.ContextDirs[0].Path != "/tmp/extra" {
		t.Fatalf("forked session did not inherit workspace/context_dirs: %+v", forked)
	}
}
