package plugin

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/vibeidle/morning/pkg/errors"
)

func TestExecJobWaitDeadlineAndRetention(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		service := New(nil, nil, nil, nil, "")
		const pkg, id = "local.exec", "job"
		_, stop := context.WithCancel(t.Context())
		job := &execJob{ID: id, Package: pkg, Status: jobRunning, stop: stop, done: make(chan struct{})}
		service.jobs[pkg] = map[string]*execJob{id: job}
		ctx, cancel := context.WithTimeout(t.Context(), time.Millisecond)
		defer cancel()
		if _, err := service.waitJob(ctx, pkg, id, time.After(time.Hour)); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("wait did not honor caller deadline: %v", err)
		}
		service.mu.Lock()
		service.finishJob(job, jobExited, nil)
		service.mu.Unlock()
		time.Sleep(10*time.Minute - time.Second)
		if state, err := service.waitJob(t.Context(), pkg, id, nil); err != nil || state.Status != "exited" {
			t.Fatalf("job expired prematurely: %+v, %v", state, err)
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if _, err := service.waitJob(t.Context(), pkg, id, nil); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("expired job did not disappear: %v", err)
		}
	})
}
