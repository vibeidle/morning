package outbox

import (
	"context"
	"runtime/debug"
	"sync"
	"time"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/pkg/xlog"

	"github.com/vibeidle/morning/internal/morning/db"
)

const (
	schedBaseInterval  = 10 * time.Second
	schedMaxInterval   = 5 * time.Minute
	materializeLimit   = 50
	materializeTimeout = 30 * time.Second
)

// OutboxScheduler schedules timed batches.
type OutboxScheduler struct {
	db  *db.Store
	svc *Service

	ctx    context.Context
	cancel context.CancelFunc

	wakeChan chan struct{}
	wg       sync.WaitGroup
	// scan replaces tick in tests.
	scan func() int
}

// NewScheduler creates a timed batch scheduler without starting it.
func NewScheduler(db *db.Store, svc *Service) *OutboxScheduler {
	return &OutboxScheduler{
		db:       db,
		svc:      svc,
		wakeChan: make(chan struct{}, 1),
	}
}

// Start scans due work until Stop. A panicking scan is logged and retried after a backoff that doubles up to
// schedMaxInterval; the scheduler never exits on its own, so scheduled sends cannot stop silently.
func (s *OutboxScheduler) Start(ctx context.Context) {
	s.ctx, s.cancel = context.WithCancel(ctx)
	s.wg.Go(func() {
		backoff := 5 * time.Second
		for {
			if s.ctx.Err() != nil {
				return
			}
			panicked := func() (panicked bool) {
				defer func() {
					if r := recover(); r != nil {
						panicked = true
						zerolog.Ctx(s.ctx).Error().Msgf("PANIC in OutboxScheduler, retrying in %s: %v\n%s", backoff, r, debug.Stack())
					}
				}()
				s.loop()
				return false
			}()
			if !panicked {
				backoff = 5 * time.Second
			}
			select {
			case <-s.ctx.Done():
				return
			case <-time.After(backoff):
			}
			if panicked {
				backoff = min(backoff*2, schedMaxInterval)
			}
		}
	})
}

// Stop cancels scanning and waits for the current materialization to return.
func (s *OutboxScheduler) Stop() {
	if s.cancel != nil {
		s.cancel()
	}
	s.wg.Wait()
}

// Wakeup wakes the scheduler without blocking.
func (s *OutboxScheduler) Wakeup() {
	select {
	case s.wakeChan <- struct{}{}:
	default:
	}
}

// loop handles wake-ups and scans with backoff, restoring the base scan interval when work exists.
func (s *OutboxScheduler) loop() {
	interval := schedBaseInterval
	timer := time.NewTimer(interval)
	defer timer.Stop()

	for {
		wakeup := false
		select {
		case <-s.ctx.Done():
			return
		case <-s.wakeChan:
			wakeup = true
		case <-timer.C:
		}

		scan := s.tick
		if s.scan != nil {
			scan = s.scan
		}
		processed := scan()
		if processed > 0 || wakeup {
			interval = schedBaseInterval
		} else {
			interval = min(interval*2, schedMaxInterval)
		}
		timer.Reset(interval)
	}
}

// tick queries due tasks in batches, changes state within each task's timeout, and wakes workers.
func (s *OutboxScheduler) tick() int {
	ids, err := s.db.DueOutboxTaskIDs(s.ctx, time.Now(), materializeLimit)
	if err != nil {
		xlog.WithError(zerolog.Ctx(s.ctx).Warn(), err).Msg("outbox scheduler: list due scheduled tasks")
		return 0
	}

	processed := 0
	for _, id := range ids {
		select {
		case <-s.ctx.Done():
			return processed
		default:
		}

		ctx, cancel := context.WithTimeout(s.ctx, materializeTimeout)
		if err := s.db.MaterializeOutboxTask(ctx, id, time.Now()); err != nil {
			xlog.WithError(zerolog.Ctx(s.ctx).Warn(), err).Str("outboxID", id).Msg("outbox scheduler: materialize task")
		} else {
			s.svc.queue.Wakeup()
			processed++
		}
		cancel()
	}
	return processed
}
