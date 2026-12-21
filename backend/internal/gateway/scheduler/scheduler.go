package scheduler

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/ak/aid/backend/internal/config"
)

var (
	ErrCircuitOpen  = errors.New("lane circuit breaker open")
	ErrLaneNotFound = errors.New("lane not found")
	ErrQueueTimeout = errors.New("lane queue timeout")
)

type CircuitState string

const (
	CircuitClosed   CircuitState = "closed"
	CircuitOpen     CircuitState = "open"
	CircuitHalfOpen CircuitState = "half_open"
)

type LaneStatus struct {
	Name           string       `json:"name"`
	Driver         string       `json:"driver"`
	State          CircuitState `json:"state"`
	ActiveModel    string       `json:"active_model,omitempty"`
	ActiveRequests int64        `json:"active_requests"`
	QueuedRequests int64        `json:"queued_requests"`
}

type Lease struct {
	lane  *laneState
	model string
	once  sync.Once
}

func (l *Lease) Release(success bool) {
	l.once.Do(func() {
		l.lane.release(l.model, success)
	})
}

type waiter struct {
	model   string
	readyCh chan struct{}
}

type laneState struct {
	name string
	cfg  config.LaneConfig
	now  func() time.Time

	mu                  sync.Mutex
	active              int
	activeModel         string
	lastModelActivity   time.Time
	consecutiveFailures int
	cbState             CircuitState
	cbOpenedAt          time.Time
	halfOpenInFlight    int
	waiters             []*waiter
	timer               *time.Timer
}

type Scheduler struct {
	mu    sync.RWMutex
	lanes map[string]*laneState
	now   func() time.Time
}

func New(cfgs map[string]config.LaneConfig, nowFn func() time.Time) *Scheduler {
	if nowFn == nil {
		nowFn = time.Now
	}
	s := &Scheduler{
		lanes: make(map[string]*laneState, len(cfgs)),
		now:   nowFn,
	}
	for name, cfg := range cfgs {
		maxConc := cfg.MaxConcurrent
		if maxConc < 1 {
			maxConc = 1
		}
		cfg.MaxConcurrent = maxConc
		s.lanes[name] = &laneState{
			name:    name,
			cfg:     cfg,
			now:     nowFn,
			cbState: CircuitClosed,
		}
	}
	return s
}

func (s *Scheduler) LaneConfig(name string) (config.LaneConfig, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	ls, ok := s.lanes[name]
	if !ok {
		return config.LaneConfig{}, false
	}
	return ls.cfg, true
}

func (s *Scheduler) Snapshot() []LaneStatus {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]LaneStatus, 0, len(s.lanes))
	for _, ls := range s.lanes {
		ls.mu.Lock()
		st := ls.effectiveStateLocked(s.now())
		out = append(out, LaneStatus{
			Name:           ls.name,
			Driver:         ls.cfg.Driver,
			State:          st,
			ActiveModel:    ls.activeModel,
			ActiveRequests: int64(ls.active),
			QueuedRequests: int64(len(ls.waiters)),
		})
		ls.mu.Unlock()
	}
	return out
}

func (s *Scheduler) Acquire(ctx context.Context, laneName, model string) (*Lease, error) {
	s.mu.RLock()
	ls, ok := s.lanes[laneName]
	s.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrLaneNotFound, laneName)
	}

	timeout := ls.cfg.QueueTimeout
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	ls.mu.Lock()
	now := ls.now()
	if err := ls.checkCircuitLocked(now); err != nil {
		ls.mu.Unlock()
		return nil, err
	}

	if len(ls.waiters) == 0 && ls.canStartLocked(model, now) {
		ls.startLocked(model, now)
		ls.mu.Unlock()
		return &Lease{lane: ls, model: model}, nil
	}

	w := &waiter{model: model, readyCh: make(chan struct{})}
	ls.waiters = append(ls.waiters, w)
	ls.scheduleWakeLocked(now)
	ls.mu.Unlock()

	select {
	case <-w.readyCh:
		return &Lease{lane: ls, model: model}, nil
	case <-ctx.Done():
		ls.mu.Lock()
		ls.removeWaiterLocked(w)
		ls.mu.Unlock()
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, fmt.Errorf("%w: %s", ErrQueueTimeout, laneName)
		}
		return nil, ctx.Err()
	}
}

func (ls *laneState) effectiveStateLocked(now time.Time) CircuitState {
	if ls.cbState == CircuitOpen && now.Sub(ls.cbOpenedAt) >= ls.cfg.CircuitBreaker.OpenDuration {
		return CircuitHalfOpen
	}
	return ls.cbState
}

func (ls *laneState) checkCircuitLocked(now time.Time) error {
	switch ls.cbState {
	case CircuitClosed:
		return nil
	case CircuitOpen:
		if now.Sub(ls.cbOpenedAt) >= ls.cfg.CircuitBreaker.OpenDuration {
			ls.cbState = CircuitHalfOpen
			ls.halfOpenInFlight = 0
			return nil
		}
		return fmt.Errorf("%w: %s", ErrCircuitOpen, ls.name)
	case CircuitHalfOpen:
		maxProbes := ls.cfg.CircuitBreaker.HalfOpenMaxProbes
		if maxProbes < 1 {
			maxProbes = 1
		}
		if ls.halfOpenInFlight >= maxProbes {
			return fmt.Errorf("%w: %s (half-open probe busy)", ErrCircuitOpen, ls.name)
		}
		return nil
	default:
		return nil
	}
}

func (ls *laneState) canStartLocked(model string, now time.Time) bool {
	if ls.active >= ls.cfg.MaxConcurrent {
		return false
	}
	if ls.activeModel != "" && ls.activeModel != model && ls.cfg.SwitchCooldown > 0 {
		if now.Sub(ls.lastModelActivity) < ls.cfg.SwitchCooldown {
			return false
		}
	}
	return true
}

func (ls *laneState) startLocked(model string, now time.Time) {
	ls.active++
	ls.activeModel = model
	ls.lastModelActivity = now
	if ls.cbState == CircuitHalfOpen {
		ls.halfOpenInFlight++
	}
}

func (ls *laneState) release(model string, success bool) {
	ls.mu.Lock()
	defer ls.mu.Unlock()

	now := ls.now()
	if ls.active > 0 {
		ls.active--
	}
	if ls.activeModel == model {
		ls.lastModelActivity = now
	}
	if ls.cbState == CircuitHalfOpen {
		if ls.halfOpenInFlight > 0 {
			ls.halfOpenInFlight--
		}
		if success {
			ls.cbState = CircuitClosed
			ls.consecutiveFailures = 0
		} else {
			ls.cbState = CircuitOpen
			ls.cbOpenedAt = now
		}
	} else if success {
		ls.consecutiveFailures = 0
	} else {
		ls.consecutiveFailures++
		threshold := ls.cfg.CircuitBreaker.FailureThreshold
		if threshold < 1 {
			threshold = 1
		}
		if ls.consecutiveFailures >= threshold {
			ls.cbState = CircuitOpen
			ls.cbOpenedAt = now
		}
	}

	ls.dispatchLocked(now)
}

func (ls *laneState) dispatchLocked(now time.Time) {
	if ls.active >= ls.cfg.MaxConcurrent || len(ls.waiters) == 0 {
		return
	}

	// Sticky-model priority: within sticky_model_window, serve queued requests
	// targeting activeModel before switching VRAM weights.
	idx := -1
	stickyActive := ls.activeModel != "" && ls.cfg.StickyModelWindow > 0 && now.Sub(ls.lastModelActivity) <= ls.cfg.StickyModelWindow
	if stickyActive {
		for i, w := range ls.waiters {
			if w.model == ls.activeModel {
				idx = i
				break
			}
		}
	}
	if idx == -1 {
		for i, w := range ls.waiters {
			if ls.canStartLocked(w.model, now) {
				idx = i
				break
			}
		}
	}
	if idx == -1 {
		ls.scheduleWakeLocked(now)
		return
	}
	w := ls.waiters[idx]
	ls.waiters = append(ls.waiters[:idx], ls.waiters[idx+1:]...)
	ls.startLocked(w.model, now)
	close(w.readyCh)
}

func (ls *laneState) scheduleWakeLocked(now time.Time) {
	if ls.activeModel == "" || ls.cfg.SwitchCooldown <= 0 || ls.active > 0 {
		return
	}
	wait := ls.cfg.SwitchCooldown - now.Sub(ls.lastModelActivity)
	if wait <= 0 {
		return
	}
	if ls.timer != nil {
		ls.timer.Stop()
	}
	ls.timer = time.AfterFunc(wait, func() {
		ls.mu.Lock()
		defer ls.mu.Unlock()
		ls.dispatchLocked(ls.now())
	})
}

func (ls *laneState) removeWaiterLocked(target *waiter) {
	for i, w := range ls.waiters {
		if w == target {
			ls.waiters = append(ls.waiters[:i], ls.waiters[i+1:]...)
			return
		}
	}
}
