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

type syncWake struct {
	ch chan struct{}

	toolsChanged          bool
	conflict              bool
	conflictUnconditional bool
	conflictSeq           int64
}

type syncWakeEvent struct {
	toolsChanged          bool
	conflict              bool
	conflictUnconditional bool
	conflictSeq           int64
}

func newSyncWake() *syncWake {
	return &syncWake{ch: make(chan struct{}, 1)}
}

func (w *syncWake) signal() {
	select {
	case w.ch <- struct{}{}:
	default:
	}
}

// Invalidate coalesces tool-declaration reconciliation requests without spawning per-event goroutines.
func (s *Service) Invalidate(id string) {
	s.syncMu.Lock()
	defer s.syncMu.Unlock()
	if wake := s.wake[id]; wake != nil {
		wake.toolsChanged = true
		wake.signal()
	}
}

// invalidateDeltaConflict coalesces sync.delta conflict wakeups while preserving pending tool changes and the highest conflict sequence.
func (s *Service) invalidateDeltaConflict(id string, seq int64) {
	s.syncMu.Lock()
	defer s.syncMu.Unlock()
	if wake := s.wake[id]; wake != nil {
		wake.conflict = true
		if seq <= 0 {
			wake.conflictUnconditional = true
		} else if seq > wake.conflictSeq {
			wake.conflictSeq = seq
		}
		wake.signal()
	}
}

func (s *Service) takeWake(wake *syncWake) syncWakeEvent {
	s.syncMu.Lock()
	defer s.syncMu.Unlock()
	select {
	case <-wake.ch:
	default:
	}
	ev := syncWakeEvent{
		toolsChanged:          wake.toolsChanged,
		conflict:              wake.conflict,
		conflictUnconditional: wake.conflictUnconditional,
		conflictSeq:           wake.conflictSeq,
	}
	wake.toolsChanged = false
	wake.conflict = false
	wake.conflictUnconditional = false
	wake.conflictSeq = 0
	return ev
}
