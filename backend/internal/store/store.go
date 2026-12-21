package store

import (
	"context"
	"errors"
)

var (
	ErrNotFound = errors.New("not found")
)

type SessionRecord struct {
	SessionID     string
	ParentID      *string
	Title         string
	AgentName     string
	WorkspaceRoot string
	PolicyProfile string
	StateJSON     string
	CreatedAtNS   int64
	UpdatedAtNS   int64
}

type CreateSessionParams struct {
	ParentID      *string
	Title         string
	AgentName     string
	WorkspaceRoot string
	PolicyProfile string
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

// Store defines the persistence boundary so SQLite can later be joined by a
// PostgreSQL + pgvector implementation without touching Plane 1 or Plane 2.
type Store interface {
	SchemaVersion(ctx context.Context) (int64, error)
	ListSessions(ctx context.Context) ([]SessionRecord, error)
	CreateSession(ctx context.Context, params CreateSessionParams) (SessionRecord, error)
	RecordProxyTrace(ctx context.Context, rec ProxyTraceRecord) error
	ListProxyTraces(ctx context.Context, filter TraceFilter) ([]ProxyTraceRecord, error)
	GetProxyTrace(ctx context.Context, traceID string) (ProxyTraceRecord, error)
	UpdateTraceCassette(ctx context.Context, traceID, sha256 string) error
	Close() error
}
