package store

import (
	"context"
	"errors"
)

var (
	ErrNotFound = errors.New("not found")
)

type ContextDir struct {
	Path string `json:"path"`
	Mode string `json:"mode"` // rw | ro
}

type SessionRecord struct {
	SessionID     string
	ParentID      *string
	Title         string
	AgentName     string
	WorkspaceRoot string
	ContextDirs   []ContextDir
	PolicyProfile string
	StateJSON     string
	CreatedAtNS   int64
	UpdatedAtNS   int64
}

type CreateSessionParams struct {
	SessionID     string
	ParentID      *string
	Title         string
	AgentName     string
	WorkspaceRoot string
	ContextDirs   []ContextDir
	PolicyProfile string
	StateJSON     string
}

type ADKEventRecord struct {
	EventID      int64
	SessionID    string
	InvocationID string
	Author       string
	Kind         string
	PayloadJSON  string
	TokenCount   int64
	IsCheckpoint bool
	CreatedAtNS  int64
}

type ArtifactRecord struct {
	ArtifactID  string
	SessionID   string
	SHA256      string
	MimeType    string
	ByteSize    int64
	StoragePath string
	SummaryText string
	CreatedAtNS int64
}

type ApprovalAuditRecord struct {
	ApprovalID     string
	SessionID      string
	ToolName       string
	CapabilityTier string
	ArgsSummary    string
	Decision       string
	DecidedBy      string
	Reason         string
	CreatedAtNS    int64
	DecidedAtNS    int64
}

type ProxyTraceRecord struct {
	TraceID        string
	SessionID      string
	CallerTag      string
	Mode           string
	IngressDialect string
	EgressDialect  string
	Lane           string
	ModelRequested string
	ModelServed    string
	PrefixHash     string
	KVPrefixStatus string
	StatusCode     int64
	InputTokens    int64
	OutputTokens   int64
	CachedTokens   int64
	TTFTMS         float64
	TokensPerSec   float64
	CostUSD        float64
	RepairsJSON    string
	RedactionCount int64
	FallbackHops   int64
	CassetteSHA256 string
	CreatedAtNS    int64
}

type TraceFilter struct {
	Limit        int
	CallerTag    string
	Lane         string
	RepairedOnly bool
}

type MemoryEntryRecord struct {
	MemoryID       string
	SessionID      string
	Scope          string
	Content        string
	Embedding      []float32
	EmbeddingModel string
	CreatedAtNS    int64
	Score          float64
}

type BudgetEntryRecord struct {
	LedgerID    int64
	Scope       string
	TraceID     string
	TokensTotal int64
	CostUSD     float64
	CreatedAtNS int64
}

type BudgetUsageSummary struct {
	SessionUSD    float64
	SessionTokens int64
	DailyUSD      float64
	MonthlyUSD    float64
}

type EvalRunRecord struct {
	EvalRunID   string
	SuiteName   string
	Mode        string
	ModelsJSON  string
	SummaryJSON string
	CreatedAtNS int64
}

type EvalResultRecord struct {
	ResultID       int64
	EvalRunID      string
	CassetteSHA256 string
	Model          string
	Passed         bool
	ScoresJSON     string
	DiffJSON       string
}

// Store defines the persistence boundary so SQLite can later be joined by a
// PostgreSQL + pgvector implementation without touching Plane 1 or Plane 2.
type Store interface {
	SchemaVersion(ctx context.Context) (int64, error)
	ListSessions(ctx context.Context) ([]SessionRecord, error)
	CreateSession(ctx context.Context, params CreateSessionParams) (SessionRecord, error)
	GetSession(ctx context.Context, sessionID string) (SessionRecord, error)
	UpdateSessionState(ctx context.Context, sessionID, stateJSON string) error
	UpdateSessionTitle(ctx context.Context, sessionID, title string) (SessionRecord, error)
	UpdateSessionWorkspace(ctx context.Context, sessionID string, workspaceRoot *string, contextDirs *[]ContextDir) (SessionRecord, error)
	DeleteSession(ctx context.Context, sessionID string) error
	ForkSession(ctx context.Context, parentSessionID, title string) (SessionRecord, error)
	AppendADKEvent(ctx context.Context, rec ADKEventRecord) (int64, error)
	ListADKEvents(ctx context.Context, sessionID string) ([]ADKEventRecord, error)
	RecordArtifact(ctx context.Context, rec ArtifactRecord) error
	ListArtifacts(ctx context.Context, sessionID string) ([]ArtifactRecord, error)
	GetArtifact(ctx context.Context, artifactID string) (ArtifactRecord, error)
	InsertApprovalAudit(ctx context.Context, rec ApprovalAuditRecord) error
	UpdateApprovalAudit(ctx context.Context, approvalID, decision, decidedBy, reason string, decidedAtNS int64) error
	ListApprovalsAudit(ctx context.Context, sessionID string) ([]ApprovalAuditRecord, error)
	RecordProxyTrace(ctx context.Context, rec ProxyTraceRecord) error
	ListProxyTraces(ctx context.Context, filter TraceFilter) ([]ProxyTraceRecord, error)
	GetProxyTrace(ctx context.Context, traceID string) (ProxyTraceRecord, error)
	UpdateTraceCassette(ctx context.Context, traceID, sha256 string) error
	PutMemory(ctx context.Context, rec MemoryEntryRecord) error
	SearchMemoryFTS(ctx context.Context, scope, query string, limit int) ([]MemoryEntryRecord, error)
	ListMemoryWithEmbeddings(ctx context.Context, scope string, limit int) ([]MemoryEntryRecord, error)
	RecordBudgetLedger(ctx context.Context, rec BudgetEntryRecord) error
	QueryBudgetUsage(ctx context.Context, sessionID string, sinceDayNS, sinceMonthNS int64) (BudgetUsageSummary, error)
	RecordEvalRun(ctx context.Context, rec EvalRunRecord) error
	RecordEvalResult(ctx context.Context, rec EvalResultRecord) error
	GetEvalRun(ctx context.Context, evalRunID string) (EvalRunRecord, error)
	ListEvalRuns(ctx context.Context, limit int) ([]EvalRunRecord, error)
	ListEvalResults(ctx context.Context, evalRunID string) ([]EvalResultRecord, error)
	Close() error
}
