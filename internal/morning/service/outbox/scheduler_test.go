package outbox

import (
	"testing"
	"testing/synctest"
	"time"
)

// A scan that keeps panicking is logged and retried with backoff; the scheduler never stops for the instance's lifetime.
func TestSchedulerSurvivesRepeatedPanics(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		scans := 0
		s := NewScheduler(nil, nil)
		s.scan = func() int {
			scans++
			if scans <= 5 {
				panic("synthetic scan failure")
			}
			return 0
		}
		s.Start(t.Context())
		time.Sleep(time.Hour)
		synctest.Wait()
		s.Stop()
		if scans <= 5 {
			t.Fatalf("scheduler stopped scanning after %d panics", scans)
		}
	})
}
