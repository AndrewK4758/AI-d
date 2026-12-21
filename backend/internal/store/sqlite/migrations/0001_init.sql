CREATE TABLE IF NOT EXISTS schema_migrations (
    version         INTEGER PRIMARY KEY,
    applied_at_ns   INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS sessions (
    session_id      TEXT PRIMARY KEY,
    parent_id       TEXT REFERENCES sessions(session_id),
    title           TEXT NOT NULL DEFAULT '',
    agent_name      TEXT NOT NULL,
    workspace_root  TEXT NOT NULL,
    policy_profile  TEXT NOT NULL,
    state_json      TEXT NOT NULL DEFAULT '{}',
    created_at_ns   INTEGER NOT NULL,
    updated_at_ns   INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS adk_events (
    event_id        INTEGER PRIMARY KEY AUTOINCREMENT,
    session_id      TEXT NOT NULL REFERENCES sessions(session_id) ON DELETE CASCADE,
    invocation_id   TEXT NOT NULL,
    author          TEXT NOT NULL,
    kind            TEXT NOT NULL,
    payload_json    TEXT NOT NULL,
    token_count     INTEGER NOT NULL DEFAULT 0,
    is_checkpoint   INTEGER NOT NULL DEFAULT 0,
    created_at_ns   INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_adk_events_session ON adk_events(session_id, event_id);

CREATE TABLE IF NOT EXISTS artifacts (
    artifact_id     TEXT PRIMARY KEY,
    session_id      TEXT NOT NULL REFERENCES sessions(session_id) ON DELETE CASCADE,
    sha256          TEXT NOT NULL,
    mime_type       TEXT NOT NULL,
    byte_size       INTEGER NOT NULL,
    storage_path    TEXT NOT NULL,
    summary_text    TEXT NOT NULL,
    created_at_ns   INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS proxy_traces (
    trace_id          TEXT PRIMARY KEY,
    session_id        TEXT,
    caller_tag        TEXT NOT NULL,
    mode              TEXT NOT NULL,
    ingress_dialect   TEXT NOT NULL,
    egress_dialect    TEXT NOT NULL,
    lane              TEXT NOT NULL,
    model_requested   TEXT NOT NULL,
    model_served      TEXT NOT NULL,
    prefix_hash       TEXT NOT NULL,
    kv_prefix_status  TEXT NOT NULL,
    status_code       INTEGER NOT NULL,
    input_tokens      INTEGER NOT NULL DEFAULT 0,
    output_tokens     INTEGER NOT NULL DEFAULT 0,
    cached_tokens     INTEGER NOT NULL DEFAULT 0,
    ttft_ms           REAL NOT NULL DEFAULT 0,
    tokens_per_sec    REAL NOT NULL DEFAULT 0,
    cost_usd          REAL NOT NULL DEFAULT 0,
    repairs_json      TEXT NOT NULL DEFAULT '[]',
    redaction_count   INTEGER NOT NULL DEFAULT 0,
    fallback_hops     INTEGER NOT NULL DEFAULT 0,
    cassette_sha256   TEXT,
    created_at_ns     INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_proxy_traces_time ON proxy_traces(created_at_ns DESC);

CREATE TABLE IF NOT EXISTS budget_ledger (
    ledger_id       INTEGER PRIMARY KEY AUTOINCREMENT,
    scope           TEXT NOT NULL,
    trace_id        TEXT NOT NULL REFERENCES proxy_traces(trace_id),
    tokens_total    INTEGER NOT NULL,
    cost_usd        REAL NOT NULL,
    created_at_ns   INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_budget_scope ON budget_ledger(scope);

CREATE TABLE IF NOT EXISTS memory_entries (
    memory_id       TEXT PRIMARY KEY,
    session_id      TEXT,
    scope           TEXT NOT NULL,
    content         TEXT NOT NULL,
    embedding_blob  BLOB,
    embedding_model TEXT,
    created_at_ns   INTEGER NOT NULL
);

CREATE VIRTUAL TABLE IF NOT EXISTS memory_fts USING fts5(
    memory_id UNINDEXED,
    scope UNINDEXED,
    content,
    tokenize = 'porter unicode61'
);

CREATE TABLE IF NOT EXISTS approvals_audit (
    approval_id     TEXT PRIMARY KEY,
    session_id      TEXT NOT NULL REFERENCES sessions(session_id),
    tool_name       TEXT NOT NULL,
    capability_tier TEXT NOT NULL,
    args_summary    TEXT NOT NULL,
    decision        TEXT NOT NULL,
    decided_by      TEXT NOT NULL,
    reason          TEXT,
    created_at_ns   INTEGER NOT NULL,
    decided_at_ns   INTEGER
);

CREATE TABLE IF NOT EXISTS eval_runs (
    eval_run_id     TEXT PRIMARY KEY,
    suite_name      TEXT NOT NULL,
    mode            TEXT NOT NULL,
    models_json     TEXT NOT NULL,
    summary_json    TEXT NOT NULL,
    created_at_ns   INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS eval_results (
    result_id       INTEGER PRIMARY KEY AUTOINCREMENT,
    eval_run_id     TEXT NOT NULL REFERENCES eval_runs(eval_run_id) ON DELETE CASCADE,
    cassette_sha256 TEXT NOT NULL,
    model           TEXT NOT NULL,
    passed          INTEGER NOT NULL,
    scores_json     TEXT NOT NULL,
    diff_json       TEXT NOT NULL DEFAULT '{}'
);
