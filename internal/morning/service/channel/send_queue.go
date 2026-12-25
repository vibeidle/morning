package channel

import (
	"context"
	"slices"

	base "github.com/vibeidle/morning/internal/base/model"
)

type sendWaiter struct {
	ready chan struct{}
}

// enqueueSend reserves arrival order before call-log I/O. The first entry owns the slot;
// release removes even an unstarted caller and hands the slot to the next entry in arrival order,
// so no caller kind can starve another.
func (s *Service) enqueueSend(id base.ChannelID) (<-chan struct{}, func()) {
	waiter := &sendWaiter{ready: make(chan struct{})}
	s.mu.Lock()
	if s.sends == nil {
		s.sends = make(map[base.ChannelID][]*sendWaiter)
	}
	if len(s.sends[id]) == 0 {
		close(waiter.ready)
	}
	s.sends[id] = append(s.sends[id], waiter)
	s.mu.Unlock()
	return waiter.ready, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		queue := s.sends[id]
		index := slices.Index(queue, waiter)
		queue = slices.Delete(queue, index, index+1)
		if len(queue) == 0 {
			delete(s.sends, id)
			return
		}
		if index == 0 {
			close(queue[0].ready)
		}
		s.sends[id] = queue
	}
}

// waitSend retains caller cancellation while waiting, including for sends with a detached stream lifetime.
func waitSend(ctx, caller context.Context, ready <-chan struct{}) error {
	waiting, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(caller, cancel)
	defer stop()
	defer cancel()
	select {
	case <-ready:
	case <-waiting.Done():
	}
	if err := caller.Err(); err != nil {
		return err
	}
	return waiting.Err()
}
