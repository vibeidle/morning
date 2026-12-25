package script

import "context"

type methodLock struct {
	ready chan struct{}
	users int
}

// Lock serializes a method's read/replay/commit interval until its root call
// ends, without holding a database transaction across model or source reads.
func (e *Engine) Lock(ctx context.Context, state *State, key string) error {
	if err := context.Cause(ctx); err != nil {
		return err
	}
	if state.held[key] {
		return nil
	}
	e.mu.Lock()
	lock := e.locks[key]
	if lock == nil {
		lock = &methodLock{ready: make(chan struct{}, 1)}
		lock.ready <- struct{}{}
		e.locks[key] = lock
	}
	lock.users++
	e.mu.Unlock()
	done := func() {
		e.mu.Lock()
		lock.users--
		if lock.users == 0 {
			delete(e.locks, key)
		}
		e.mu.Unlock()
	}
	select {
	case <-ctx.Done():
		done()
		return context.Cause(ctx)
	case <-lock.ready:
		if err := context.Cause(ctx); err != nil {
			lock.ready <- struct{}{}
			done()
			return err
		}
		if state.held == nil {
			state.held = make(map[string]bool)
		}
		state.held[key] = true
		state.releases = append(state.releases, func() { lock.ready <- struct{}{}; done() })
		return nil
	}
}
