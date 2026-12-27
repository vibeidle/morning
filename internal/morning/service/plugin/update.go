package plugin

import (
	"context"
	"time"
	"uuid"

	"github.com/vibeidle/morning/pkg/errors"
)

// UpdateWait bounds cancellation and admission waits; timeout never publishes files.
const UpdateWait = 30 * time.Second

var errUpdated = errors.Define("plugin.updated", errors.Canceled, "Canceled because the plugin was updated; outcome unknown; no retry", "Inspect the original receipt; existing writes are retained.")

var errAutoUpdateDeferred = errors.Define("plugin.auto_update_deferred", errors.Conflict, "Automatic plugin update deferred because calls or jobs are active", "")

type deferIfBusyKey struct{}

func withDeferIfBusy(ctx context.Context) context.Context {
	return context.WithValue(ctx, deferIfBusyKey{}, true)
}

func isDeferIfBusy(ctx context.Context) bool {
	v, _ := ctx.Value(deferIfBusyKey{}).(bool)
	return v
}

type activeCall struct {
	cancel        context.CancelCauseFunc
	done          chan struct{}
	hook          bool
	persistCancel func(context.Context) error
}

type admittedCall struct {
	ctx     context.Context
	call    *activeCall
	cached  *cachedBundle
	gen     uint64
	release func()
}

// admittedCause preserves the admission cancellation cause (such as errUpdated) when downstream I/O returns context.Canceled.
func admittedCause(ctx context.Context, err error) error {
	if cause := context.Cause(ctx); cause != nil && !errors.Is(err, cause) {
		if err == nil || errors.Is(err, context.Canceled) {
			return cause
		}
		return errors.Join(cause, err)
	}
	return err
}

// admitCall checks updating[name], registers an admitting activeCall, and reads the cached bundle pointer under s.mu
// before releasing s.mu, so publication can never pass an admitted call while all I/O runs lock-free.
func (s *Service) admitCall(ctx context.Context, name string, hook bool) (admittedCall, error) {
	wait, cancelWait := context.WithTimeout(ctx, UpdateWait)
	defer cancelWait()
	for {
		if err := context.Cause(ctx); err != nil {
			return admittedCall{}, err
		}
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			return admittedCall{}, errors.ErrUnavailable.New("Plugin service is closed")
		}
		gate := s.updating[name]
		if gate == nil {
			callID := uuid.NewV7().String()
			callCtx, cancelCall := context.WithCancelCause(ctx)
			call := &activeCall{cancel: cancelCall, done: make(chan struct{}), hook: hook}
			if s.active == nil {
				s.active = map[string]map[string]*activeCall{}
			}
			if s.active[name] == nil {
				s.active[name] = map[string]*activeCall{}
			}
			s.active[name][callID] = call
			cached := s.bundles[name]
			gen := s.cacheGen
			s.mu.Unlock()
			released := false
			release := func() {
				if released {
					return
				}
				released = true
				cancelCall(nil)
				s.mu.Lock()
				delete(s.active[name], callID)
				if len(s.active[name]) == 0 {
					delete(s.active, name)
				}
				close(call.done)
				s.mu.Unlock()
			}
			return admittedCall{
				ctx:     callCtx,
				call:    call,
				cached:  cached,
				gen:     gen,
				release: release,
			}, nil
		}
		s.mu.Unlock()
		select {
		case <-gate:
		case <-wait.Done():
			return admittedCall{}, errors.ErrUnavailable.Wrap(context.Cause(wait), "Plugin update admission wait exceeded 30 seconds")
		}
	}
}

func (s *Service) stopForUpdate(ctx context.Context, name string) (func(), error) {
	finish, _, err := s.stopForUpdateWithServices(ctx, name)
	return finish, err
}

func (s *Service) stopForUpdateWithServices(ctx context.Context, name string) (func(), []string, error) {
	type callSnapshot struct {
		call          *activeCall
		persistCancel func(context.Context) error
	}
	s.mu.Lock()
	gate := make(chan struct{})
	if s.updating == nil {
		s.updating = map[string]chan struct{}{}
	}
	s.updating[name] = gate
	s.evictBundleLocked(name)
	snapshots := make([]callSnapshot, 0, len(s.active[name]))
	for _, call := range s.active[name] {
		snapshots = append(snapshots, callSnapshot{call: call, persistCancel: call.persistCancel})
	}
	s.mu.Unlock()

	for _, snap := range snapshots {
		if snap.persistCancel != nil {
			write, release := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			err := snap.persistCancel(write)
			release()
			if err != nil {
				s.mu.Lock()
				delete(s.updating, name)
				close(gate)
				s.mu.Unlock()
				return func() {}, nil, err
			}
		}
	}
	for _, snap := range snapshots {
		snap.call.cancel(errUpdated)
	}
	s.mu.Lock()
	jobs := s.stopJobs(name)
	stoppedServices, svcDones := s.stopPackageServicesLocked(name, false)
	s.mu.Unlock()

	finish := func() {
		s.mu.Lock()
		s.evictBundleLocked(name)
		delete(s.updating, name)
		close(gate)
		s.mu.Unlock()
	}
	wait, cancel := context.WithTimeout(ctx, UpdateWait)
	defer cancel()
	for _, snap := range snapshots {
		select {
		case <-snap.call.done:
		case <-wait.Done():
			return finish, stoppedServices, errors.ErrUnavailable.Wrap(context.Cause(wait), "Plugin update canceled calls but they did not stop within 30 seconds; old version retained")
		}
	}
	for _, done := range jobs {
		select {
		case <-done:
		case <-wait.Done():
			return finish, stoppedServices, errors.ErrUnavailable.Wrap(context.Cause(wait), "Plugin update canceled jobs but they did not stop within 30 seconds; old version retained")
		}
	}
	for _, done := range svcDones {
		select {
		case <-done:
		case <-wait.Done():
			return finish, stoppedServices, errors.ErrUnavailable.Wrap(context.Cause(wait), "Plugin update stopped services but they did not exit within 30 seconds; old version retained")
		}
	}
	return finish, stoppedServices, nil
}

// stopForAutoUpdateIfIdle atomically checks that no calls or running short jobs are active
// and installs the update admission gate under the same s.mu critical section.
// Managed services do not count as busy: they are gracefully stopped before update and restored afterward.
func (s *Service) stopForAutoUpdateIfIdle(ctx context.Context, name string) (func(), []string, bool) {
	s.mu.Lock()
	if s.closed || s.updating[name] != nil || len(s.active[name]) > 0 {
		s.mu.Unlock()
		return nil, nil, false
	}
	for _, job := range s.jobs[name] {
		if job != nil && job.Status == "running" {
			s.mu.Unlock()
			return nil, nil, false
		}
	}
	gate := make(chan struct{})
	if s.updating == nil {
		s.updating = map[string]chan struct{}{}
	}
	s.updating[name] = gate
	s.evictBundleLocked(name)
	stoppedServices, svcDones := s.stopPackageServicesLocked(name, false)
	s.mu.Unlock()

	finish := func() {
		s.mu.Lock()
		s.evictBundleLocked(name)
		delete(s.updating, name)
		close(gate)
		s.mu.Unlock()
	}
	wait, cancel := context.WithTimeout(ctx, UpdateWait)
	defer cancel()
	for _, done := range svcDones {
		select {
		case <-done:
		case <-wait.Done():
			finish()
			s.restoreManagedServicesAfterRollback(context.WithoutCancel(ctx), name, stoppedServices)
			return nil, nil, false
		}
	}
	return finish, stoppedServices, true
}
