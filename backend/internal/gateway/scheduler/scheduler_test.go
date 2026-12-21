package scheduler_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/ak/aid/backend/internal/config"
	"github.com/ak/aid/backend/internal/gateway/scheduler"
)

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func TestCircuitBreakerTransitions(t *testing.T) {
	clk := &fakeClock{now: time.Unix(1000, 0)}
	s := scheduler.New(map[string]config.LaneConfig{
		"local": {
			Driver:        "llamacpp",
			MaxConcurrent: 1,
			CircuitBreaker: config.CircuitBreakerConfig{
				FailureThreshold:  2,
				OpenDuration:      10 * time.Second,
				HalfOpenMaxProbes: 1,
			},
		},
	}, clk.Now)

	ctx := context.Background()
	l1, err := s.Acquire(ctx, "local", "m1")
	if err != nil {
		t.Fatalf("acquire 1: %v", err)
	}
	l1.Release(false)

	l2, err := s.Acquire(ctx, "local", "m1")
	if err != nil {
		t.Fatalf("acquire 2: %v", err)
	}
	l2.Release(false)

	if _, err := s.Acquire(ctx, "local", "m1"); !errors.Is(err, scheduler.ErrCircuitOpen) {
		t.Fatalf("expected ErrCircuitOpen, got %v", err)
	}

	clk.Advance(11 * time.Second)
	probe, err := s.Acquire(ctx, "local", "m1")
	if err != nil {
		t.Fatalf("expected half-open probe allowed, got %v", err)
	}
	probe.Release(true)

	snap := s.Snapshot()
	if len(snap) != 1 || snap[0].State != scheduler.CircuitClosed {
		t.Fatalf("expected closed circuit after recovery, got %+v", snap)
	}
}

func TestStickyModelBatchingAndCooldown(t *testing.T) {
	clk := &fakeClock{now: time.Unix(2000, 0)}
	s := scheduler.New(map[string]config.LaneConfig{
		"local-gpu": {
			Driver:            "llamacpp",
			MaxConcurrent:     1,
			StickyModelWindow: 60 * time.Second,
			SwitchCooldown:    50 * time.Millisecond,
			QueueTimeout:      2 * time.Second,
			CircuitBreaker:    config.CircuitBreakerConfig{FailureThreshold: 3, OpenDuration: 10 * time.Second, HalfOpenMaxProbes: 1},
		},
	}, clk.Now)

	ctx := context.Background()
	holder, err := s.Acquire(ctx, "local-gpu", "model-a")
	if err != nil {
		t.Fatalf("holder acquire: %v", err)
	}

	order := make(chan string, 2)
	var wg sync.WaitGroup
	wg.Add(2)

	// Queue model-b first, then model-a; sticky batching should wake model-a first!
	go func() {
		defer wg.Done()
		l, err := s.Acquire(ctx, "local-gpu", "model-b")
		if err != nil {
			t.Errorf("model-b acquire: %v", err)
			return
		}
		order <- "model-b"
		l.Release(true)
	}()
	time.Sleep(15 * time.Millisecond)
	go func() {
		defer wg.Done()
		l, err := s.Acquire(ctx, "local-gpu", "model-a")
		if err != nil {
			t.Errorf("model-a acquire: %v", err)
			return
		}
		order <- "model-a"
		l.Release(true)
	}()
	time.Sleep(15 * time.Millisecond)

	holder.Release(true)

	// First dispatched waiter must be model-a.
	first := <-order
	if first != "model-a" {
		t.Fatalf("sticky batching failed: first = %q, want model-a", first)
	}
	// Advance clock past switch_cooldown so model-b can proceed.
	clk.Advance(60 * time.Millisecond)
	second := <-order
	if second != "model-b" {
		t.Fatalf("second = %q, want model-b", second)
	}
	wg.Wait()
}
