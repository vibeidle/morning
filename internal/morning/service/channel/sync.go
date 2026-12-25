package channel

import (
	"context"

	base "github.com/vibeidle/morning/internal/base/model"
)

type gate struct {
	token chan struct{}
	refs  int
}

// acquire obtains the gate for operations on the same source; nonwaiting mode rejects contention, and release removes empty gates.
func (s *Service) acquire(ctx context.Context, key string, wait bool) (func(), error) {
	s.syncMu.Lock()
	g := s.gates[key]
	if g != nil && !wait {
		s.syncMu.Unlock()
		return nil, base.ErrSyncInvalid
	}
	if g == nil {
		g = &gate{token: make(chan struct{}, 1)}
		s.gates[key] = g
	}
	g.refs++
	s.syncMu.Unlock()
	unref := func() {
		s.syncMu.Lock()
		defer s.syncMu.Unlock()
		g.refs--
		if g.refs == 0 {
			delete(s.gates, key)
		}
	}
	select {
	case g.token <- struct{}{}:
		return func() { <-g.token; unref() }, nil
	case <-ctx.Done():
		unref()
		return nil, ctx.Err()
	}
}

// Invalidate coalesces reconciliation requests without spawning per-event goroutines.
func (s *Service) Invalidate(id string) {
	s.syncMu.Lock()
	defer s.syncMu.Unlock()
	if wake := s.wake[id]; wake != nil {
		select {
		case wake <- struct{}{}:
		default:
		}
	}
}
