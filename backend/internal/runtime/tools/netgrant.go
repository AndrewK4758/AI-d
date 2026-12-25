package tools

import (
	"strings"
	"sync"
)

// NetworkGrantStore tracks single-use, call-scoped permissions allowing
// shell_exec to request ExecRequest.AllowNetwork == true.
type NetworkGrantStore struct {
	mu     sync.Mutex
	grants map[string]bool
}

// NewNetworkGrantStore creates an empty fail-closed NetworkGrantStore.
func NewNetworkGrantStore() *NetworkGrantStore {
	return &NetworkGrantStore{grants: make(map[string]bool)}
}

// Grant authorizes a single network-enabled tool execution for callID.
// Empty or whitespace-only callIDs are rejected (fail closed).
func (s *NetworkGrantStore) Grant(callID string) bool {
	if s == nil {
		return false
	}
	id := strings.TrimSpace(callID)
	if id == "" {
		return false
	}
	s.mu.Lock()
	s.grants[id] = true
	s.mu.Unlock()
	return true
}

// Consume atomically verifies and removes the network grant for callID.
// Returns false for empty, missing, or already-consumed callIDs.
func (s *NetworkGrantStore) Consume(callID string) bool {
	if s == nil {
		return false
	}
	id := strings.TrimSpace(callID)
	if id == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.grants[id] {
		return false
	}
	delete(s.grants, id)
	return true
}

// Revoke removes any unused network grant associated with callID.
func (s *NetworkGrantStore) Revoke(callID string) {
	if s == nil {
		return
	}
	id := strings.TrimSpace(callID)
	if id == "" {
		return
	}
	s.mu.Lock()
	delete(s.grants, id)
	s.mu.Unlock()
}
