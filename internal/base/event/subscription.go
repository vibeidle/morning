package event

import (
	"sync"
	"sync/atomic"
)

// Subscription is a bounded, non-blocking live event consumer.
// Its data channel is never closed so lock-free concurrent publishers cannot panic;
// consumers exit when Done() closes.
type Subscription struct {
	events   chan Event
	overflow chan struct{}
	done     chan struct{}
	stopOnce sync.Once
	onStop   func()
	dropped  atomic.Uint64
}

// NewSubscription constructs a bounded Subscription. onStop runs once when Stop or Close is invoked.
func NewSubscription(capacity int, onStop func()) *Subscription {
	if capacity <= 0 {
		capacity = 256
	}
	return &Subscription{
		events:   make(chan Event, capacity),
		overflow: make(chan struct{}, 1),
		done:     make(chan struct{}),
		onStop:   onStop,
	}
}

// Events returns the buffered channel receiving published events; it is never closed.
func (s *Subscription) Events() <-chan Event { return s.events }

// Overflow returns a 1-slot coalesced signal sent whenever an event is dropped for this subscription.
func (s *Subscription) Overflow() <-chan struct{} { return s.overflow }

// Done closes when the subscription is stopped or the owning hub closes.
func (s *Subscription) Done() <-chan struct{} { return s.done }

// Dropped returns the cumulative count of events dropped due to a full queue.
func (s *Subscription) Dropped() uint64 { return s.dropped.Load() }

// TrySend attempts a non-blocking delivery. On overflow it records the drop and signals Overflow.
func (s *Subscription) TrySend(ev Event) bool {
	select {
	case s.events <- ev:
		return true
	default:
		s.dropped.Add(1)
		select {
		case s.overflow <- struct{}{}:
		default:
		}
		return false
	}
}

// Stop unregisters the subscription and closes Done. Safe to call multiple times or concurrently.
func (s *Subscription) Stop() {
	s.stopOnce.Do(func() {
		if s.onStop != nil {
			s.onStop()
		}
		close(s.done)
	})
}

// MarkDone closes Done without re-invoking onStop (used when the hub closes all subscriptions).
func (s *Subscription) MarkDone() {
	s.stopOnce.Do(func() {
		close(s.done)
	})
}
