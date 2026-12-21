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

// Store defines the persistence boundary so SQLite can later be joined by a
// PostgreSQL + pgvector implementation without touching Plane 1 or Plane 2.
type Store interface {
	SchemaVersion(ctx context.Context) (int64, error)
	ListSessions(ctx context.Context) ([]SessionRecord, error)
	CreateSession(ctx context.Context, params CreateSessionParams) (SessionRecord, error)
	Close() error
}
