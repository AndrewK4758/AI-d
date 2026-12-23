package sqlite

import (
	"context"
	"crypto/rand"
	"database/sql"
	"embed"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/ak/aid/backend/internal/store"
	_ "modernc.org/sqlite"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

type DB struct {
	db *sql.DB
}

var _ store.Store = (*DB)(nil)

// Open initializes a zero-CGO SQLite database in WAL mode with foreign keys
// enabled and applies embedded migrations idempotently.
func Open(ctx context.Context, path string) (*DB, error) {
	if path == "" {
		return nil, errors.New("sqlite db path is required")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("create sqlite parent dir: %w", err)
	}

	dsn := fmt.Sprintf("file:%s?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=synchronous(NORMAL)", path)
	sqlDB, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite db: %w", err)
	}
	sqlDB.SetMaxOpenConns(1)

	pragmas := []string{
		"PRAGMA journal_mode = WAL;",
		"PRAGMA busy_timeout = 5000;",
		"PRAGMA foreign_keys = ON;",
		"PRAGMA synchronous = NORMAL;",
	}
	for _, p := range pragmas {
		if _, err := sqlDB.ExecContext(ctx, p); err != nil {
			_ = sqlDB.Close()
			return nil, fmt.Errorf("apply pragma %q: %w", p, err)
		}
	}

	s := &DB{db: sqlDB}
	if err := s.migrate(ctx); err != nil {
		_ = sqlDB.Close()
		return nil, err
	}
	return s, nil
}

func (s *DB) SQL() *sql.DB {
	return s.db
}

func (s *DB) Close() error {
	return s.db.Close()
}

func (s *DB) migrate(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS schema_migrations (
			version INTEGER PRIMARY KEY,
			applied_at_ns INTEGER NOT NULL
		);`); err != nil {
		return fmt.Errorf("ensure schema_migrations: %w", err)
	}

	entries, err := fs.ReadDir(migrationsFS, "migrations")
	if err != nil {
		return fmt.Errorf("read embedded migrations: %w", err)
	}

	type migrationFile struct {
		version int64
		name    string
	}
	files := make([]migrationFile, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		prefix, _, ok := strings.Cut(e.Name(), "_")
		if !ok {
			return fmt.Errorf("invalid migration filename %q", e.Name())
		}
		ver, err := strconv.ParseInt(prefix, 10, 64)
		if err != nil {
			return fmt.Errorf("parse migration version %q: %w", e.Name(), err)
		}
		files = append(files, migrationFile{version: ver, name: e.Name()})
	}
	sort.Slice(files, func(i, j int) bool { return files[i].version < files[j].version })

	for _, mf := range files {
		var exists int
		err := s.db.QueryRowContext(ctx, `SELECT 1 FROM schema_migrations WHERE version = ?`, mf.version).Scan(&exists)
		if err == nil {
			continue
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("check migration %d: %w", mf.version, err)
		}

		body, err := migrationsFS.ReadFile("migrations/" + mf.name)
		if err != nil {
			return fmt.Errorf("read migration %s: %w", mf.name, err)
		}

		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("begin migration %d tx: %w", mf.version, err)
		}
		if _, err := tx.ExecContext(ctx, string(body)); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("exec migration %s: %w", mf.name, err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations(version, applied_at_ns) VALUES(?, ?)`, mf.version, time.Now().UnixNano()); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("record migration %d: %w", mf.version, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit migration %d: %w", mf.version, err)
		}
	}
	return nil
}

func (s *DB) SchemaVersion(ctx context.Context) (int64, error) {
	var ver sql.NullInt64
	if err := s.db.QueryRowContext(ctx, `SELECT MAX(version) FROM schema_migrations`).Scan(&ver); err != nil {
		return 0, fmt.Errorf("query schema version: %w", err)
	}
	if !ver.Valid {
		return 0, nil
	}
	return ver.Int64, nil
}

func marshalContextDirs(dirs []store.ContextDir) string {
	if len(dirs) == 0 {
		return "[]"
	}
	b, err := json.Marshal(dirs)
	if err != nil {
		return "[]"
	}
	return string(b)
}

func unmarshalContextDirs(raw string) []store.ContextDir {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "[]" {
		return nil
	}
	var out []store.ContextDir
	if err := json.Unmarshal([]byte(trimmed), &out); err != nil {
		return nil
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (s *DB) ListSessions(ctx context.Context) ([]store.SessionRecord, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT session_id, parent_id, title, agent_name, workspace_root, context_dirs_json, policy_profile, state_json, created_at_ns, updated_at_ns
		FROM sessions
		ORDER BY updated_at_ns DESC, session_id DESC`)
	if err != nil {
		return nil, fmt.Errorf("list sessions: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]store.SessionRecord, 0)
	for rows.Next() {
		var rec store.SessionRecord
		var parent sql.NullString
		var contextDirsJSON string
		if err := rows.Scan(
			&rec.SessionID,
			&parent,
			&rec.Title,
			&rec.AgentName,
			&rec.WorkspaceRoot,
			&contextDirsJSON,
			&rec.PolicyProfile,
			&rec.StateJSON,
			&rec.CreatedAtNS,
			&rec.UpdatedAtNS,
		); err != nil {
			return nil, fmt.Errorf("scan session: %w", err)
		}
		if parent.Valid {
			p := parent.String
			rec.ParentID = &p
		}
		rec.ContextDirs = unmarshalContextDirs(contextDirsJSON)
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate sessions: %w", err)
	}
	return out, nil
}

func (s *DB) CreateSession(ctx context.Context, params store.CreateSessionParams) (store.SessionRecord, error) {
	agentName := strings.TrimSpace(params.AgentName)
	workspaceRoot := strings.TrimSpace(params.WorkspaceRoot)
	if agentName == "" {
		return store.SessionRecord{}, errors.New("agent_name is required")
	}
	if workspaceRoot == "" {
		return store.SessionRecord{}, errors.New("workspace_root is required")
	}
	policyProfile := strings.TrimSpace(params.PolicyProfile)
	if policyProfile == "" {
		policyProfile = "default-strict"
	}

	now := time.Now().UnixNano()
	id := strings.TrimSpace(params.SessionID)
	if id == "" {
		var err error
		id, err = newID("ses")
		if err != nil {
			return store.SessionRecord{}, err
		}
	}
	stateJSON := strings.TrimSpace(params.StateJSON)
	if stateJSON == "" {
		stateJSON = "{}"
	}

	var parentVal any
	var parentPtr *string
	if params.ParentID != nil && strings.TrimSpace(*params.ParentID) != "" {
		p := strings.TrimSpace(*params.ParentID)
		parentVal = p
		parentPtr = &p
	}

	var dirsCopy []store.ContextDir
	if len(params.ContextDirs) > 0 {
		dirsCopy = append([]store.ContextDir{}, params.ContextDirs...)
	}
	rec := store.SessionRecord{
		SessionID:     id,
		ParentID:      parentPtr,
		Title:         strings.TrimSpace(params.Title),
		AgentName:     agentName,
		WorkspaceRoot: workspaceRoot,
		ContextDirs:   dirsCopy,
		PolicyProfile: policyProfile,
		StateJSON:     stateJSON,
		CreatedAtNS:   now,
		UpdatedAtNS:   now,
	}

	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO sessions (session_id, parent_id, title, agent_name, workspace_root, context_dirs_json, policy_profile, state_json, created_at_ns, updated_at_ns)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		rec.SessionID, parentVal, rec.Title, rec.AgentName, rec.WorkspaceRoot, marshalContextDirs(rec.ContextDirs), rec.PolicyProfile, rec.StateJSON, rec.CreatedAtNS, rec.UpdatedAtNS,
	); err != nil {
		return store.SessionRecord{}, fmt.Errorf("insert session: %w", err)
	}
	return rec, nil
}

func (s *DB) GetSession(ctx context.Context, sessionID string) (store.SessionRecord, error) {
	var rec store.SessionRecord
	var parent sql.NullString
	var contextDirsJSON string
	err := s.db.QueryRowContext(ctx, `
		SELECT session_id, parent_id, title, agent_name, workspace_root, context_dirs_json, policy_profile, state_json, created_at_ns, updated_at_ns
		FROM sessions WHERE session_id = ?`, sessionID).Scan(
		&rec.SessionID, &parent, &rec.Title, &rec.AgentName, &rec.WorkspaceRoot, &contextDirsJSON, &rec.PolicyProfile, &rec.StateJSON, &rec.CreatedAtNS, &rec.UpdatedAtNS,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return store.SessionRecord{}, store.ErrNotFound
	}
	if err != nil {
		return store.SessionRecord{}, fmt.Errorf("get session: %w", err)
	}
	if parent.Valid {
		p := parent.String
		rec.ParentID = &p
	}
	rec.ContextDirs = unmarshalContextDirs(contextDirsJSON)
	return rec, nil
}

func (s *DB) UpdateSessionState(ctx context.Context, sessionID, stateJSON string) error {
	if strings.TrimSpace(stateJSON) == "" {
		stateJSON = "{}"
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE sessions SET state_json = ?, updated_at_ns = ? WHERE session_id = ?`,
		stateJSON, time.Now().UnixNano(), sessionID,
	)
	if err != nil {
		return fmt.Errorf("update session state: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return store.ErrNotFound
	}
	return nil
}

func (s *DB) UpdateSessionTitle(ctx context.Context, sessionID, title string) (store.SessionRecord, error) {
	trimmed := strings.TrimSpace(title)
	if trimmed == "" {
		return store.SessionRecord{}, errors.New("session title cannot be empty")
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE sessions SET title = ?, updated_at_ns = ? WHERE session_id = ?`,
		trimmed, time.Now().UnixNano(), sessionID,
	)
	if err != nil {
		return store.SessionRecord{}, fmt.Errorf("update session title: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return store.SessionRecord{}, err
	}
	if n == 0 {
		return store.SessionRecord{}, store.ErrNotFound
	}
	return s.GetSession(ctx, sessionID)
}

func (s *DB) UpdateSessionWorkspace(ctx context.Context, sessionID string, workspaceRoot *string, contextDirs *[]store.ContextDir) (store.SessionRecord, error) {
	cur, err := s.GetSession(ctx, sessionID)
	if err != nil {
		return store.SessionRecord{}, err
	}
	nextWS := cur.WorkspaceRoot
	if workspaceRoot != nil {
		trimmed := strings.TrimSpace(*workspaceRoot)
		if trimmed == "" {
			return store.SessionRecord{}, errors.New("workspace_root cannot be empty")
		}
		nextWS = trimmed
	}
	nextDirs := cur.ContextDirs
	if contextDirs != nil {
		nextDirs = *contextDirs
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE sessions SET workspace_root = ?, context_dirs_json = ?, updated_at_ns = ? WHERE session_id = ?`,
		nextWS, marshalContextDirs(nextDirs), time.Now().UnixNano(), sessionID,
	)
	if err != nil {
		return store.SessionRecord{}, fmt.Errorf("update session workspace: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return store.SessionRecord{}, err
	}
	if n == 0 {
		return store.SessionRecord{}, store.ErrNotFound
	}
	return s.GetSession(ctx, sessionID)
}

func (s *DB) DeleteSession(ctx context.Context, sessionID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin delete session tx: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE sessions SET parent_id = NULL WHERE parent_id = ?`, sessionID); err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("detach forked child sessions: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM approvals_audit WHERE session_id = ?`, sessionID); err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("delete session approvals_audit: %w", err)
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE session_id = ?`, sessionID)
	if err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("delete session: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("delete session rows affected: %w", err)
	}
	if affected == 0 {
		_ = tx.Rollback()
		return store.ErrNotFound
	}
	return tx.Commit()
}

func (s *DB) AppendADKEvent(ctx context.Context, rec store.ADKEventRecord) (int64, error) {
	if rec.CreatedAtNS == 0 {
		rec.CreatedAtNS = time.Now().UnixNano()
	}
	isCP := 0
	if rec.IsCheckpoint {
		isCP = 1
	}
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO adk_events (session_id, invocation_id, author, kind, payload_json, token_count, is_checkpoint, created_at_ns)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		rec.SessionID, rec.InvocationID, rec.Author, rec.Kind, rec.PayloadJSON, rec.TokenCount, isCP, rec.CreatedAtNS,
	)
	if err != nil {
		return 0, fmt.Errorf("insert adk_event: %w", err)
	}
	_, _ = s.db.ExecContext(ctx, `UPDATE sessions SET updated_at_ns = ? WHERE session_id = ?`, rec.CreatedAtNS, rec.SessionID)
	return res.LastInsertId()
}

func (s *DB) ListADKEvents(ctx context.Context, sessionID string) ([]store.ADKEventRecord, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT event_id, session_id, invocation_id, author, kind, payload_json, token_count, is_checkpoint, created_at_ns
		FROM adk_events
		WHERE session_id = ?
		ORDER BY event_id ASC`, sessionID)
	if err != nil {
		return nil, fmt.Errorf("list adk_events: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := make([]store.ADKEventRecord, 0)
	for rows.Next() {
		var rec store.ADKEventRecord
		var isCP int
		if err := rows.Scan(&rec.EventID, &rec.SessionID, &rec.InvocationID, &rec.Author, &rec.Kind, &rec.PayloadJSON, &rec.TokenCount, &isCP, &rec.CreatedAtNS); err != nil {
			return nil, fmt.Errorf("scan adk_event: %w", err)
		}
		rec.IsCheckpoint = isCP != 0
		out = append(out, rec)
	}
	return out, rows.Err()
}

func (s *DB) RecordArtifact(ctx context.Context, rec store.ArtifactRecord) error {
	if rec.CreatedAtNS == 0 {
		rec.CreatedAtNS = time.Now().UnixNano()
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO artifacts (artifact_id, session_id, sha256, mime_type, byte_size, storage_path, summary_text, created_at_ns)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		rec.ArtifactID, rec.SessionID, rec.SHA256, rec.MimeType, rec.ByteSize, rec.StoragePath, rec.SummaryText, rec.CreatedAtNS,
	)
	if err != nil {
		return fmt.Errorf("insert artifact: %w", err)
	}
	return nil
}

func (s *DB) ListArtifacts(ctx context.Context, sessionID string) ([]store.ArtifactRecord, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT artifact_id, session_id, sha256, mime_type, byte_size, storage_path, summary_text, created_at_ns
		FROM artifacts
		WHERE session_id = ?
		ORDER BY created_at_ns ASC, artifact_id ASC`, sessionID)
	if err != nil {
		return nil, fmt.Errorf("list artifacts: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := make([]store.ArtifactRecord, 0)
	for rows.Next() {
		var rec store.ArtifactRecord
		if err := rows.Scan(&rec.ArtifactID, &rec.SessionID, &rec.SHA256, &rec.MimeType, &rec.ByteSize, &rec.StoragePath, &rec.SummaryText, &rec.CreatedAtNS); err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

func (s *DB) GetArtifact(ctx context.Context, artifactID string) (store.ArtifactRecord, error) {
	var rec store.ArtifactRecord
	err := s.db.QueryRowContext(ctx, `
		SELECT artifact_id, session_id, sha256, mime_type, byte_size, storage_path, summary_text, created_at_ns
		FROM artifacts WHERE artifact_id = ?`, artifactID).Scan(
		&rec.ArtifactID, &rec.SessionID, &rec.SHA256, &rec.MimeType, &rec.ByteSize, &rec.StoragePath, &rec.SummaryText, &rec.CreatedAtNS,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return store.ArtifactRecord{}, store.ErrNotFound
	}
	return rec, err
}

func (s *DB) InsertApprovalAudit(ctx context.Context, rec store.ApprovalAuditRecord) error {
	if rec.CreatedAtNS == 0 {
		rec.CreatedAtNS = time.Now().UnixNano()
	}
	var decidedAt any
	if rec.DecidedAtNS != 0 {
		decidedAt = rec.DecidedAtNS
	}
	var reason any
	if rec.Reason != "" {
		reason = rec.Reason
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO approvals_audit (approval_id, session_id, tool_name, capability_tier, args_summary, decision, decided_by, reason, created_at_ns, decided_at_ns)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		rec.ApprovalID, rec.SessionID, rec.ToolName, rec.CapabilityTier, rec.ArgsSummary, rec.Decision, rec.DecidedBy, reason, rec.CreatedAtNS, decidedAt,
	)
	if err != nil {
		return fmt.Errorf("insert approval audit: %w", err)
	}
	return nil
}

func (s *DB) UpdateApprovalAudit(ctx context.Context, approvalID, decision, decidedBy, reason string, decidedAtNS int64) error {
	if decidedAtNS == 0 {
		decidedAtNS = time.Now().UnixNano()
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE approvals_audit SET decision = ?, decided_by = ?, reason = ?, decided_at_ns = ? WHERE approval_id = ?`,
		decision, decidedBy, reason, decidedAtNS, approvalID,
	)
	if err != nil {
		return fmt.Errorf("update approval audit: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return store.ErrNotFound
	}
	return nil
}

func (s *DB) ListApprovalsAudit(ctx context.Context, sessionID string) ([]store.ApprovalAuditRecord, error) {
	query := `
		SELECT approval_id, session_id, tool_name, capability_tier, args_summary, decision, decided_by, COALESCE(reason, ''), created_at_ns, COALESCE(decided_at_ns, 0)
		FROM approvals_audit`
	var args []any
	if sessionID != "" {
		query += " WHERE session_id = ?"
		args = append(args, sessionID)
	}
	query += " ORDER BY created_at_ns DESC"
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list approvals_audit: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := make([]store.ApprovalAuditRecord, 0)
	for rows.Next() {
		var rec store.ApprovalAuditRecord
		if err := rows.Scan(&rec.ApprovalID, &rec.SessionID, &rec.ToolName, &rec.CapabilityTier, &rec.ArgsSummary, &rec.Decision, &rec.DecidedBy, &rec.Reason, &rec.CreatedAtNS, &rec.DecidedAtNS); err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

func (s *DB) RecordProxyTrace(ctx context.Context, rec store.ProxyTraceRecord) error {
	if strings.TrimSpace(rec.TraceID) == "" {
		return errors.New("trace_id is required")
	}
	if rec.RepairsJSON == "" {
		rec.RepairsJSON = "[]"
	}
	if rec.CreatedAtNS == 0 {
		rec.CreatedAtNS = time.Now().UnixNano()
	}
	var sessionVal any
	if rec.SessionID != "" {
		sessionVal = rec.SessionID
	}
	var cassetteVal any
	if rec.CassetteSHA256 != "" {
		cassetteVal = rec.CassetteSHA256
	}
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO proxy_traces (
			trace_id, session_id, caller_tag, mode, ingress_dialect, egress_dialect,
			lane, model_requested, model_served, prefix_hash, kv_prefix_status, status_code,
			input_tokens, output_tokens, cached_tokens, ttft_ms, tokens_per_sec, cost_usd,
			repairs_json, redaction_count, fallback_hops, cassette_sha256, created_at_ns
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		rec.TraceID, sessionVal, rec.CallerTag, rec.Mode, rec.IngressDialect, rec.EgressDialect,
		rec.Lane, rec.ModelRequested, rec.ModelServed, rec.PrefixHash, rec.KVPrefixStatus, rec.StatusCode,
		rec.InputTokens, rec.OutputTokens, rec.CachedTokens, rec.TTFTMS, rec.TokensPerSec, rec.CostUSD,
		rec.RepairsJSON, rec.RedactionCount, rec.FallbackHops, cassetteVal, rec.CreatedAtNS,
	); err != nil {
		return fmt.Errorf("insert proxy_trace: %w", err)
	}
	return nil
}

func (s *DB) ListProxyTraces(ctx context.Context, filter store.TraceFilter) ([]store.ProxyTraceRecord, error) {
	limit := filter.Limit
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	var clauses []string
	var args []any
	if filter.CallerTag != "" {
		clauses = append(clauses, "caller_tag = ?")
		args = append(args, filter.CallerTag)
	}
	if filter.Lane != "" {
		clauses = append(clauses, "lane = ?")
		args = append(args, filter.Lane)
	}
	if filter.RepairedOnly {
		clauses = append(clauses, "repairs_json != '[]'")
	}
	query := `
		SELECT trace_id, COALESCE(session_id, ''), caller_tag, mode, ingress_dialect, egress_dialect,
		       lane, model_requested, model_served, prefix_hash, kv_prefix_status, status_code,
		       input_tokens, output_tokens, cached_tokens, ttft_ms, tokens_per_sec, cost_usd,
		       repairs_json, redaction_count, fallback_hops, COALESCE(cassette_sha256, ''), created_at_ns
		FROM proxy_traces`
	if len(clauses) > 0 {
		query += " WHERE " + strings.Join(clauses, " AND ")
	}
	query += " ORDER BY created_at_ns DESC, trace_id DESC LIMIT ?"
	args = append(args, limit)

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list proxy_traces: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]store.ProxyTraceRecord, 0)
	for rows.Next() {
		rec, err := scanProxyTrace(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate proxy_traces: %w", err)
	}
	return out, nil
}

func (s *DB) GetProxyTrace(ctx context.Context, traceID string) (store.ProxyTraceRecord, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT trace_id, COALESCE(session_id, ''), caller_tag, mode, ingress_dialect, egress_dialect,
		       lane, model_requested, model_served, prefix_hash, kv_prefix_status, status_code,
		       input_tokens, output_tokens, cached_tokens, ttft_ms, tokens_per_sec, cost_usd,
		       repairs_json, redaction_count, fallback_hops, COALESCE(cassette_sha256, ''), created_at_ns
		FROM proxy_traces WHERE trace_id = ?`, traceID)
	rec, err := scanProxyTrace(row)
	if errors.Is(err, sql.ErrNoRows) {
		return store.ProxyTraceRecord{}, store.ErrNotFound
	}
	return rec, err
}

func (s *DB) UpdateTraceCassette(ctx context.Context, traceID, sha256 string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE proxy_traces SET cassette_sha256 = ? WHERE trace_id = ?`, sha256, traceID)
	if err != nil {
		return fmt.Errorf("update trace cassette: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return store.ErrNotFound
	}
	return nil
}

func (s *DB) ForkSession(ctx context.Context, parentSessionID, title string) (store.SessionRecord, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return store.SessionRecord{}, fmt.Errorf("begin fork session tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var parent store.SessionRecord
	var contextDirsJSON string
	err = tx.QueryRowContext(ctx, `
		SELECT session_id, title, agent_name, workspace_root, context_dirs_json, policy_profile, state_json
		FROM sessions WHERE session_id = ?`, parentSessionID).Scan(
		&parent.SessionID, &parent.Title, &parent.AgentName, &parent.WorkspaceRoot, &contextDirsJSON, &parent.PolicyProfile, &parent.StateJSON,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return store.SessionRecord{}, store.ErrNotFound
	}
	if err != nil {
		return store.SessionRecord{}, fmt.Errorf("lookup parent session: %w", err)
	}
	parent.ContextDirs = unmarshalContextDirs(contextDirsJSON)

	newIDStr, err := newID("ses")
	if err != nil {
		return store.SessionRecord{}, err
	}
	forkTitle := strings.TrimSpace(title)
	if forkTitle == "" {
		if parent.Title != "" {
			forkTitle = parent.Title + " (fork)"
		} else {
			forkTitle = "fork of " + parent.SessionID
		}
	}
	now := time.Now().UnixNano()
	pid := parent.SessionID
	rec := store.SessionRecord{
		SessionID:     newIDStr,
		ParentID:      &pid,
		Title:         forkTitle,
		AgentName:     parent.AgentName,
		WorkspaceRoot: parent.WorkspaceRoot,
		ContextDirs:   parent.ContextDirs,
		PolicyProfile: parent.PolicyProfile,
		StateJSON:     parent.StateJSON,
		CreatedAtNS:   now,
		UpdatedAtNS:   now,
	}

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO sessions (session_id, parent_id, title, agent_name, workspace_root, context_dirs_json, policy_profile, state_json, created_at_ns, updated_at_ns)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		rec.SessionID, pid, rec.Title, rec.AgentName, rec.WorkspaceRoot, marshalContextDirs(rec.ContextDirs), rec.PolicyProfile, rec.StateJSON, rec.CreatedAtNS, rec.UpdatedAtNS,
	); err != nil {
		return store.SessionRecord{}, fmt.Errorf("insert forked session: %w", err)
	}

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO adk_events (session_id, invocation_id, author, kind, payload_json, token_count, is_checkpoint, created_at_ns)
		SELECT ?, invocation_id, author, kind, payload_json, token_count, is_checkpoint, created_at_ns
		FROM adk_events WHERE session_id = ? ORDER BY event_id ASC`,
		rec.SessionID, pid,
	); err != nil {
		return store.SessionRecord{}, fmt.Errorf("copy adk_events to fork: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return store.SessionRecord{}, fmt.Errorf("commit fork session: %w", err)
	}
	return rec, nil
}

func (s *DB) PutMemory(ctx context.Context, rec store.MemoryEntryRecord) error {
	if strings.TrimSpace(rec.MemoryID) == "" {
		id, err := newID("mem")
		if err != nil {
			return err
		}
		rec.MemoryID = id
	}
	if strings.TrimSpace(rec.Scope) == "" {
		rec.Scope = "default"
	}
	if rec.CreatedAtNS == 0 {
		rec.CreatedAtNS = time.Now().UnixNano()
	}
	var sessionVal any
	if rec.SessionID != "" {
		sessionVal = rec.SessionID
	}
	var embBlob any
	var embModel any
	if len(rec.Embedding) > 0 {
		embBlob = encodeFloat32s(rec.Embedding)
		embModel = rec.EmbeddingModel
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin put memory tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO memory_entries (memory_id, session_id, scope, content, embedding_blob, embedding_model, created_at_ns)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		rec.MemoryID, sessionVal, rec.Scope, rec.Content, embBlob, embModel, rec.CreatedAtNS,
	); err != nil {
		return fmt.Errorf("insert memory_entries: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO memory_fts (memory_id, scope, content)
		VALUES (?, ?, ?)`,
		rec.MemoryID, rec.Scope, rec.Content,
	); err != nil {
		return fmt.Errorf("insert memory_fts: %w", err)
	}
	return tx.Commit()
}

func (s *DB) SearchMemoryFTS(ctx context.Context, scope, query string, limit int) ([]store.MemoryEntryRecord, error) {
	ftsQuery := sanitizeFTSQuery(query)
	if ftsQuery == "" {
		return nil, nil
	}
	if limit <= 0 || limit > 100 {
		limit = 10
	}
	if strings.TrimSpace(scope) == "" {
		scope = "default"
	}

	rows, err := s.db.QueryContext(ctx, `
		SELECT m.memory_id, COALESCE(m.session_id, ''), m.scope, m.content, m.embedding_blob, COALESCE(m.embedding_model, ''), m.created_at_ns, bm25(memory_fts) AS rank
		FROM memory_fts
		JOIN memory_entries m ON m.memory_id = memory_fts.memory_id
		WHERE memory_fts MATCH ? AND memory_fts.scope = ?
		ORDER BY rank ASC
		LIMIT ?`, ftsQuery, scope, limit)
	if err != nil {
		return nil, fmt.Errorf("search memory_fts: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]store.MemoryEntryRecord, 0)
	for rows.Next() {
		var rec store.MemoryEntryRecord
		var blob []byte
		var rank float64
		if err := rows.Scan(&rec.MemoryID, &rec.SessionID, &rec.Scope, &rec.Content, &blob, &rec.EmbeddingModel, &rec.CreatedAtNS, &rank); err != nil {
			return nil, fmt.Errorf("scan memory_fts row: %w", err)
		}
		if len(blob) > 0 {
			rec.Embedding = decodeFloat32s(blob)
		}
		rec.Score = -rank
		out = append(out, rec)
	}
	return out, rows.Err()
}

func (s *DB) ListMemoryWithEmbeddings(ctx context.Context, scope string, limit int) ([]store.MemoryEntryRecord, error) {
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	if strings.TrimSpace(scope) == "" {
		scope = "default"
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT memory_id, COALESCE(session_id, ''), scope, content, embedding_blob, COALESCE(embedding_model, ''), created_at_ns
		FROM memory_entries
		WHERE scope = ? AND embedding_blob IS NOT NULL
		ORDER BY created_at_ns DESC
		LIMIT ?`, scope, limit)
	if err != nil {
		return nil, fmt.Errorf("list memory embeddings: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]store.MemoryEntryRecord, 0)
	for rows.Next() {
		var rec store.MemoryEntryRecord
		var blob []byte
		if err := rows.Scan(&rec.MemoryID, &rec.SessionID, &rec.Scope, &rec.Content, &blob, &rec.EmbeddingModel, &rec.CreatedAtNS); err != nil {
			return nil, fmt.Errorf("scan memory embedding row: %w", err)
		}
		rec.Embedding = decodeFloat32s(blob)
		out = append(out, rec)
	}
	return out, rows.Err()
}

func (s *DB) RecordBudgetLedger(ctx context.Context, rec store.BudgetEntryRecord) error {
	if strings.TrimSpace(rec.Scope) == "" {
		return errors.New("budget scope is required")
	}
	if rec.CreatedAtNS == 0 {
		rec.CreatedAtNS = time.Now().UnixNano()
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO budget_ledger (scope, trace_id, tokens_total, cost_usd, created_at_ns)
		VALUES (?, ?, ?, ?, ?)`,
		rec.Scope, rec.TraceID, rec.TokensTotal, rec.CostUSD, rec.CreatedAtNS,
	)
	if err != nil {
		return fmt.Errorf("insert budget_ledger: %w", err)
	}
	return nil
}

func (s *DB) QueryBudgetUsage(ctx context.Context, sessionID string, sinceDayNS, sinceMonthNS int64) (store.BudgetUsageSummary, error) {
	var sum store.BudgetUsageSummary
	if sessionID != "" {
		if err := s.db.QueryRowContext(ctx, `
			SELECT COALESCE(SUM(cost_usd), 0), COALESCE(SUM(tokens_total), 0)
			FROM budget_ledger WHERE scope = ?`, "session:"+sessionID).Scan(&sum.SessionUSD, &sum.SessionTokens); err != nil {
			return sum, fmt.Errorf("query session budget: %w", err)
		}
	}
	if err := s.db.QueryRowContext(ctx, `
		SELECT COALESCE(SUM(cost_usd), 0) FROM budget_ledger WHERE scope = 'global' AND created_at_ns >= ?`,
		sinceDayNS).Scan(&sum.DailyUSD); err != nil {
		return sum, fmt.Errorf("query daily budget: %w", err)
	}
	if err := s.db.QueryRowContext(ctx, `
		SELECT COALESCE(SUM(cost_usd), 0) FROM budget_ledger WHERE scope = 'global' AND created_at_ns >= ?`,
		sinceMonthNS).Scan(&sum.MonthlyUSD); err != nil {
		return sum, fmt.Errorf("query monthly budget: %w", err)
	}
	return sum, nil
}

func (s *DB) RecordEvalRun(ctx context.Context, rec store.EvalRunRecord) error {
	if strings.TrimSpace(rec.EvalRunID) == "" {
		return errors.New("eval_run_id is required")
	}
	if rec.ModelsJSON == "" {
		rec.ModelsJSON = "[]"
	}
	if rec.SummaryJSON == "" {
		rec.SummaryJSON = "[]"
	}
	if rec.CreatedAtNS == 0 {
		rec.CreatedAtNS = time.Now().UnixNano()
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO eval_runs (eval_run_id, suite_name, mode, models_json, summary_json, created_at_ns)
		VALUES (?, ?, ?, ?, ?, ?)`,
		rec.EvalRunID, rec.SuiteName, rec.Mode, rec.ModelsJSON, rec.SummaryJSON, rec.CreatedAtNS,
	)
	if err != nil {
		return fmt.Errorf("insert eval_run: %w", err)
	}
	return nil
}

func (s *DB) RecordEvalResult(ctx context.Context, rec store.EvalResultRecord) error {
	passed := 0
	if rec.Passed {
		passed = 1
	}
	if rec.ScoresJSON == "" {
		rec.ScoresJSON = "{}"
	}
	if rec.DiffJSON == "" {
		rec.DiffJSON = "{}"
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO eval_results (eval_run_id, cassette_sha256, model, passed, scores_json, diff_json)
		VALUES (?, ?, ?, ?, ?, ?)`,
		rec.EvalRunID, rec.CassetteSHA256, rec.Model, passed, rec.ScoresJSON, rec.DiffJSON,
	)
	if err != nil {
		return fmt.Errorf("insert eval_result: %w", err)
	}
	return nil
}

func (s *DB) GetEvalRun(ctx context.Context, evalRunID string) (store.EvalRunRecord, error) {
	var rec store.EvalRunRecord
	err := s.db.QueryRowContext(ctx, `
		SELECT eval_run_id, suite_name, mode, models_json, summary_json, created_at_ns
		FROM eval_runs WHERE eval_run_id = ?`, evalRunID).Scan(
		&rec.EvalRunID, &rec.SuiteName, &rec.Mode, &rec.ModelsJSON, &rec.SummaryJSON, &rec.CreatedAtNS,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return store.EvalRunRecord{}, store.ErrNotFound
	}
	if err != nil {
		return store.EvalRunRecord{}, fmt.Errorf("get eval_run: %w", err)
	}
	return rec, nil
}

func (s *DB) ListEvalRuns(ctx context.Context, limit int) ([]store.EvalRunRecord, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT eval_run_id, suite_name, mode, models_json, summary_json, created_at_ns
		FROM eval_runs ORDER BY created_at_ns DESC LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("list eval_runs: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := make([]store.EvalRunRecord, 0)
	for rows.Next() {
		var rec store.EvalRunRecord
		if err := rows.Scan(&rec.EvalRunID, &rec.SuiteName, &rec.Mode, &rec.ModelsJSON, &rec.SummaryJSON, &rec.CreatedAtNS); err != nil {
			return nil, fmt.Errorf("scan eval_run: %w", err)
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

func (s *DB) ListEvalResults(ctx context.Context, evalRunID string) ([]store.EvalResultRecord, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT result_id, eval_run_id, cassette_sha256, model, passed, scores_json, diff_json
		FROM eval_results WHERE eval_run_id = ? ORDER BY result_id ASC`, evalRunID)
	if err != nil {
		return nil, fmt.Errorf("list eval_results: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := make([]store.EvalResultRecord, 0)
	for rows.Next() {
		var rec store.EvalResultRecord
		var passed int
		if err := rows.Scan(&rec.ResultID, &rec.EvalRunID, &rec.CassetteSHA256, &rec.Model, &passed, &rec.ScoresJSON, &rec.DiffJSON); err != nil {
			return nil, fmt.Errorf("scan eval_result: %w", err)
		}
		rec.Passed = passed != 0
		out = append(out, rec)
	}
	return out, rows.Err()
}

func encodeFloat32s(v []float32) []byte {
	b := make([]byte, len(v)*4)
	for i, f := range v {
		binary.LittleEndian.PutUint32(b[i*4:], math.Float32bits(f))
	}
	return b
}

func decodeFloat32s(b []byte) []float32 {
	n := len(b) / 4
	out := make([]float32, n)
	for i := 0; i < n; i++ {
		out[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[i*4:]))
	}
	return out
}

func sanitizeFTSQuery(raw string) string {
	words := strings.FieldsFunc(raw, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_'
	})
	if len(words) == 0 {
		return ""
	}
	quoted := make([]string, 0, len(words))
	seen := make(map[string]bool, len(words))
	for _, w := range words {
		lw := strings.ToLower(w)
		if seen[lw] {
			continue
		}
		seen[lw] = true
		quoted = append(quoted, `"`+lw+`"`)
	}
	return strings.Join(quoted, " OR ")
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanProxyTrace(sc rowScanner) (store.ProxyTraceRecord, error) {
	var rec store.ProxyTraceRecord
	if err := sc.Scan(
		&rec.TraceID, &rec.SessionID, &rec.CallerTag, &rec.Mode, &rec.IngressDialect, &rec.EgressDialect,
		&rec.Lane, &rec.ModelRequested, &rec.ModelServed, &rec.PrefixHash, &rec.KVPrefixStatus, &rec.StatusCode,
		&rec.InputTokens, &rec.OutputTokens, &rec.CachedTokens, &rec.TTFTMS, &rec.TokensPerSec, &rec.CostUSD,
		&rec.RepairsJSON, &rec.RedactionCount, &rec.FallbackHops, &rec.CassetteSHA256, &rec.CreatedAtNS,
	); err != nil {
		return store.ProxyTraceRecord{}, err
	}
	return rec, nil
}

func newID(prefix string) (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate id: %w", err)
	}
	return prefix + "_" + hex.EncodeToString(b[:]), nil
}
