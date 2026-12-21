package control

import (
	"context"
	"sync"
	"time"
)

// Event represents a monotonic typed envelope matching contracts/events.schema.json.
type Event struct {
	Seq       uint64         `json:"seq"`
	TsNS      int64          `json:"ts_ns"`
	Topic     string         `json:"topic"`
	TraceID   string         `json:"trace_id,omitempty"`
	SessionID string         `json:"session_id,omitempty"`
	RunID     string         `json:"run_id,omitempty"`
	Payload   map[string]any `json:"payload"`
}

type subscriber struct {
	ch     chan Event
	topics map[string]bool
}

// EventBroker assigns monotonic sequence numbers, retains a bounded ring buffer
// for after_seq replay across TUI detach/reattach, and fans out live events.
type EventBroker struct {
	mu      sync.Mutex
	nextSeq uint64
	cap     int
	ring    []Event
	subs    map[*subscriber]struct{}
}

func NewEventBroker(bufferCap int) *EventBroker {
	if bufferCap <= 0 {
		bufferCap = 1024
	}
	return &EventBroker{
		nextSeq: 1,
		cap:     bufferCap,
		ring:    make([]Event, 0, bufferCap),
		subs:    make(map[*subscriber]struct{}),
	}
}

func (b *EventBroker) Publish(topic, traceID, sessionID, runID string, payload map[string]any) Event {
	if payload == nil {
		payload = map[string]any{}
	}

	b.mu.Lock()
	ev := Event{
		Seq:       b.nextSeq,
		TsNS:      time.Now().UnixNano(),
		Topic:     topic,
		TraceID:   traceID,
		SessionID: sessionID,
		RunID:     runID,
		Payload:   payload,
	}
	b.nextSeq++

	if len(b.ring) == b.cap {
		copy(b.ring, b.ring[1:])
		b.ring[b.cap-1] = ev
	} else {
		b.ring = append(b.ring, ev)
	}

	targets := make([]*subscriber, 0, len(b.subs))
	for s := range b.subs {
		if matchesTopic(s.topics, ev.Topic) {
			targets = append(targets, s)
		}
	}
	b.mu.Unlock()

	for _, s := range targets {
		select {
		case s.ch <- ev:
		default:
			// Drop live event rather than stalling publishers; subscriber can recover via after_seq.
		}
	}
	return ev
}

// PublishEvent implements gateway.EventPublisher without creating a package cycle.
func (b *EventBroker) PublishEvent(topic, traceID, sessionID, runID string, payload map[string]any) {
	b.Publish(topic, traceID, sessionID, runID, payload)
}

// Subscribe replays buffered events with Seq > afterSeq, then streams live events
// until ctx is cancelled.
func (b *EventBroker) Subscribe(ctx context.Context, afterSeq uint64, topics map[string]bool) <-chan Event {
	b.mu.Lock()
	backlog := make([]Event, 0)
	for _, ev := range b.ring {
		if ev.Seq > afterSeq && matchesTopic(topics, ev.Topic) {
			backlog = append(backlog, ev)
		}
	}
	ch := make(chan Event, 256+len(backlog))
	sub := &subscriber{ch: ch, topics: topics}
	b.subs[sub] = struct{}{}
	for _, ev := range backlog {
		ch <- ev
	}
	b.mu.Unlock()

	go func() {
		<-ctx.Done()
		b.mu.Lock()
		delete(b.subs, sub)
		close(ch)
		b.mu.Unlock()
	}()

	return ch
}

func matchesTopic(filter map[string]bool, topic string) bool {
	if len(filter) == 0 {
		return true
	}
	return filter[topic]
}
