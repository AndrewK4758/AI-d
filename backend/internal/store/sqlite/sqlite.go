package sqlite

import (
	"context"
	"crypto/rand"
	"database/sql"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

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

func (s *DB) ListSessions(ctx context.Context) ([]store.SessionRecord, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT session_id, parent_id, title, agent_name, workspace_root, policy_profile, state_json, created_at_ns, updated_at_ns
		FROM sessions
		ORDER BY updated_at_ns DESC, session_id DESC`)
	if err != nil {
		return nil, fmt.Errorf("list sessions: %w", err)
	}
	defer rows.Close()

	out := make([]store.SessionRecord, 0)
	for rows.Next() {
		var rec store.SessionRecord
		var parent sql.NullString
		if err := rows.Scan(
			&rec.SessionID,
			&parent,
			&rec.Title,
			&rec.AgentName,
			&rec.WorkspaceRoot,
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
	id, err := newID("ses")
	if err != nil {
		return store.SessionRecord{}, err
	}

	var parentVal any
	var parentPtr *string
	if params.ParentID != nil && strings.TrimSpace(*params.ParentID) != "" {
		p := strings.TrimSpace(*params.ParentID)
		parentVal = p
		parentPtr = &p
	}

	rec := store.SessionRecord{
		SessionID:     id,
		ParentID:      parentPtr,
		Title:         strings.TrimSpace(params.Title),
		AgentName:     agentName,
		WorkspaceRoot: workspaceRoot,
		PolicyProfile: policyProfile,
		StateJSON:     "{}",
		CreatedAtNS:   now,
		UpdatedAtNS:   now,
	}

	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO sessions (session_id, parent_id, title, agent_name, workspace_root, policy_profile, state_json, created_at_ns, updated_at_ns)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		rec.SessionID, parentVal, rec.Title, rec.AgentName, rec.WorkspaceRoot, rec.PolicyProfile, rec.StateJSON, rec.CreatedAtNS, rec.UpdatedAtNS,
	); err != nil {
		return store.SessionRecord{}, fmt.Errorf("insert session: %w", err)
	}
	return rec, nil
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
	defer rows.Close()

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
