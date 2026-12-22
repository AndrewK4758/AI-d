package adkstore

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"strings"
	"sync"
	"time"

	"github.com/ak/aid/backend/internal/gateway/guard"
	"github.com/ak/aid/backend/internal/store"
	"google.golang.org/adk/v2/session"
)

// SessionService adapts store.Store to google.golang.org/adk/v2/session.Service
// backed by SQLite sessions + adk_events tables with pre-write secret scrubbing.
type SessionService struct {
	store   store.Store
	scanner *guard.Scanner
}

var _ session.Service = (*SessionService)(nil)

func NewSessionService(st store.Store, scanner *guard.Scanner) *SessionService {
	return &SessionService{store: st, scanner: scanner}
}

func (s *SessionService) Create(ctx context.Context, req *session.CreateRequest) (*session.CreateResponse, error) {
	if req == nil {
		return nil, errors.New("create session request is nil")
	}
	stateMap := make(map[string]any, len(req.State))
	for k, v := range req.State {
		stateMap[k] = v
	}
	stateJSON, err := json.Marshal(stateMap)
	if err != nil {
		return nil, fmt.Errorf("marshal initial state: %w", err)
	}
	workspace := "."
	if ws, ok := stateMap["workspace_root"].(string); ok && ws != "" {
		workspace = ws
	}
	policyProfile := "default-strict"
	if pp, ok := stateMap["policy_profile"].(string); ok && pp != "" {
		policyProfile = pp
	}
	title := ""
	if t, ok := stateMap["title"].(string); ok && strings.TrimSpace(t) != "" {
		title = strings.TrimSpace(t)
	}
	rec, err := s.store.CreateSession(ctx, store.CreateSessionParams{
		SessionID:     req.SessionID,
		Title:         title,
		AgentName:     defaultIfEmpty(req.AppName, "aid"),
		WorkspaceRoot: workspace,
		PolicyProfile: policyProfile,
		StateJSON:     string(stateJSON),
	})
	if err != nil {
		return nil, err
	}
	return &session.CreateResponse{
		Session: &sqliteSession{
			id:         rec.SessionID,
			appName:    req.AppName,
			userID:     req.UserID,
			state:      &mapState{data: stateMap},
			events:     &sliceEvents{},
			lastUpdate: time.Unix(0, rec.UpdatedAtNS),
		},
	}, nil
}

func (s *SessionService) Get(ctx context.Context, req *session.GetRequest) (*session.GetResponse, error) {
	rec, err := s.store.GetSession(ctx, req.SessionID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, fmt.Errorf("%w: %s", session.ErrNotFound, req.SessionID)
	}
	if err != nil {
		return nil, err
	}
	stateMap := make(map[string]any)
	_ = json.Unmarshal([]byte(rec.StateJSON), &stateMap)

	var evs []*session.Event
	if !req.ExcludeEvents {
		rows, err := s.store.ListADKEvents(ctx, rec.SessionID)
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			var ev session.Event
			if err := json.Unmarshal([]byte(r.PayloadJSON), &ev); err != nil {
				continue
			}
			if !req.After.IsZero() && ev.Timestamp.Before(req.After) {
				continue
			}
			evs = append(evs, &ev)
		}
		if req.NumRecentEvents > 0 && len(evs) > req.NumRecentEvents {
			evs = evs[len(evs)-req.NumRecentEvents:]
		}
	}

	return &session.GetResponse{
		Session: &sqliteSession{
			id:         rec.SessionID,
			appName:    req.AppName,
			userID:     req.UserID,
			state:      &mapState{data: stateMap},
			events:     &sliceEvents{items: evs},
			lastUpdate: time.Unix(0, rec.UpdatedAtNS),
		},
	}, nil
}

func (s *SessionService) List(ctx context.Context, req *session.ListRequest) (*session.ListResponse, error) {
	recs, err := s.store.ListSessions(ctx)
	if err != nil {
		return nil, err
	}
	// ADK List expects ascending by last update time (most recent last).
	out := make([]session.Session, 0, len(recs))
	for i := len(recs) - 1; i >= 0; i-- {
		r := recs[i]
		stateMap := make(map[string]any)
		_ = json.Unmarshal([]byte(r.StateJSON), &stateMap)
		out = append(out, &sqliteSession{
			id:         r.SessionID,
			appName:    defaultIfEmpty(req.AppName, r.AgentName),
			userID:     req.UserID,
			state:      &mapState{data: stateMap},
			events:     &sliceEvents{},
			lastUpdate: time.Unix(0, r.UpdatedAtNS),
		})
	}
	return &session.ListResponse{Sessions: out}, nil
}

func (s *SessionService) Delete(ctx context.Context, req *session.DeleteRequest) error {
	return s.store.DeleteSession(ctx, req.SessionID)
}

func (s *SessionService) AppendEvent(ctx context.Context, ses session.Session, ev *session.Event) error {
	if ses == nil || ev == nil {
		return errors.New("session and event are required")
	}
	// Verify session exists (required by ADK session.Service contract).
	rec, err := s.store.GetSession(ctx, ses.ID())
	if errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("%w: %s", session.ErrNotFound, ses.ID())
	}
	if err != nil {
		return err
	}

	// Required by ADK v2 contract: assign event ID in place when missing.
	if ev.ID == "" {
		ev.ID = newEventID()
	}
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now()
	}

	// Strip temporary keys and persist durable StateDelta into sessions.state_json.
	stateMap := make(map[string]any)
	_ = json.Unmarshal([]byte(rec.StateJSON), &stateMap)
	stateDirty := false
	for k, v := range ev.Actions.StateDelta {
		if strings.HasPrefix(k, "temp:") {
			delete(ev.Actions.StateDelta, k)
			continue
		}
		stateMap[k] = v
		_ = ses.State().Set(k, v)
		stateDirty = true
	}
	if stateDirty {
		sb, err := json.Marshal(stateMap)
		if err != nil {
			return err
		}
		if s.scanner != nil {
			if scrubbed, _, err := s.scanner.ScrubBytes(sb); err == nil {
				sb = scrubbed
			} else {
				return fmt.Errorf("scrub session state (fail closed): %w", err)
			}
		}
		if err := s.store.UpdateSessionState(ctx, ses.ID(), string(sb)); err != nil {
			return err
		}
	}

	raw, err := json.Marshal(ev)
	if err != nil {
		return fmt.Errorf("marshal adk event: %w", err)
	}
	if s.scanner != nil {
		raw, _, err = s.scanner.ScrubBytes(raw)
		if err != nil {
			return fmt.Errorf("scrub adk event (fail closed): %w", err)
		}
	}

	kind := classifyEventKind(ev)
	isCP := ev.Actions.Compaction != nil
	tokCount := int64(len(raw) / 4)
	if ev.UsageMetadata != nil && ev.UsageMetadata.TotalTokenCount > 0 {
		tokCount = int64(ev.UsageMetadata.TotalTokenCount)
	}
	if _, err := s.store.AppendADKEvent(ctx, store.ADKEventRecord{
		SessionID:    ses.ID(),
		InvocationID: ev.InvocationID,
		Author:       ev.Author,
		Kind:         kind,
		PayloadJSON:  string(raw),
		TokenCount:   tokCount,
		IsCheckpoint: isCP,
		CreatedAtNS:  ev.Timestamp.UnixNano(),
	}); err != nil {
		return err
	}
	if ss, ok := ses.(*sqliteSession); ok {
		ss.events.append(ev)
		ss.lastUpdate = ev.Timestamp
	}
	return nil
}

func classifyEventKind(ev *session.Event) string {
	if ev.Actions.Compaction != nil {
		return "compaction"
	}
	if ev.Author == "user" {
		return "user"
	}
	if ev.Content != nil {
		for _, p := range ev.Content.Parts {
			if p.FunctionCall != nil {
				return "tool_call"
			}
			if p.FunctionResponse != nil {
				return "tool_result"
			}
			if p.Thought {
				return "thinking"
			}
		}
	}
	return "model"
}

type sqliteSession struct {
	id         string
	appName    string
	userID     string
	state      *mapState
	events     *sliceEvents
	lastUpdate time.Time
}

func (s *sqliteSession) ID() string                { return s.id }
func (s *sqliteSession) AppName() string           { return s.appName }
func (s *sqliteSession) UserID() string            { return s.userID }
func (s *sqliteSession) State() session.State      { return s.state }
func (s *sqliteSession) Events() session.Events    { return s.events }
func (s *sqliteSession) LastUpdateTime() time.Time { return s.lastUpdate }

type mapState struct {
	mu   sync.RWMutex
	data map[string]any
}

func (m *mapState) Get(k string) (any, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	v, ok := m.data[k]
	if !ok {
		return nil, session.ErrStateKeyNotExist
	}
	return v, nil
}

func (m *mapState) Set(k string, v any) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.data == nil {
		m.data = make(map[string]any)
	}
	m.data[k] = v
	return nil
}

func (m *mapState) All() iter.Seq2[string, any] {
	return func(yield func(string, any) bool) {
		m.mu.RLock()
		cp := make(map[string]any, len(m.data))
		for k, v := range m.data {
			cp[k] = v
		}
		m.mu.RUnlock()
		for k, v := range cp {
			if !yield(k, v) {
				return
			}
		}
	}
}

type sliceEvents struct {
	mu    sync.RWMutex
	items []*session.Event
}

func (e *sliceEvents) append(ev *session.Event) {
	e.mu.Lock()
	e.items = append(e.items, ev)
	e.mu.Unlock()
}

func (e *sliceEvents) All() iter.Seq[*session.Event] {
	return func(yield func(*session.Event) bool) {
		e.mu.RLock()
		cp := make([]*session.Event, len(e.items))
		copy(cp, e.items)
		e.mu.RUnlock()
		for _, ev := range cp {
			if !yield(ev) {
				return
			}
		}
	}
}

func (e *sliceEvents) Len() int {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return len(e.items)
}

func (e *sliceEvents) At(i int) *session.Event {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.items[i]
}

func newEventID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "evt_" + hex.EncodeToString(b[:])
}

func defaultIfEmpty(v, fallback string) string {
	if strings.TrimSpace(v) == "" {
		return fallback
	}
	return v
}
