package outbox

import (
	"context"
	"sync"
	"time"

	"github.com/rs/zerolog"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/xlog"
)

const (
	schedulerBaseInterval = 2 * time.Second
	schedulerMaxInterval  = 300 * time.Second
	workerIdleTimeout     = 5 * time.Minute
)

// OutboxQueue consumes serially per source, retaining source notifications and discovery with backoff.
type OutboxQueue struct {
	db        *db.Store
	svc       *Service
	mu        sync.Mutex
	consumers map[string]chan struct{}
	stopped   bool
	wg        sync.WaitGroup
	ctx       context.Context
	cancel    context.CancelFunc
	wakeChan  chan struct{}
	stopChan  chan struct{}
	start     sync.Once
	stop      sync.Once
}

// NewQueue creates a queue consumed serially per Channel without starting background tasks.
func NewQueue(db *db.Store, svc *Service) *OutboxQueue {
	return &OutboxQueue{db: db, svc: svc, consumers: map[string]chan struct{}{}, wakeChan: make(chan struct{}, 1), stopChan: make(chan struct{})}
}

// Start starts the persisted-task discovery loop once.
func (q *OutboxQueue) Start(ctx context.Context) {
	q.start.Do(func() {
		q.mu.Lock()
		defer q.mu.Unlock()
		if q.stopped {
			return
		}
		q.ctx, q.cancel = context.WithCancel(ctx)
		q.wg.Go(func() { q.schedulerLoop(q.ctx) })
		q.Wakeup()
	})
}

// Stop stops accepting notifications and waits for consumers to persist results.
func (q *OutboxQueue) Stop() {
	q.stop.Do(func() {
		q.mu.Lock()
		q.stopped = true
		q.mu.Unlock()
		if q.cancel != nil {
			q.cancel()
		}
		close(q.stopChan)
		q.wg.Wait()
	})
}

// Wakeup wakes the scheduler.
func (q *OutboxQueue) Wakeup() {
	select {
	case q.wakeChan <- struct{}{}:
	default:
	}
}

// Notify signals new work for a Channel.
func (q *OutboxQueue) Notify(channelID string) {
	q.mu.Lock()
	if q.stopped || q.ctx == nil {
		q.mu.Unlock()
		return
	}
	ch, exists := q.consumers[channelID]
	if !exists {
		ch = make(chan struct{}, 1)
		q.consumers[channelID] = ch
		q.wg.Add(1)
		go q.channelWorker(channelID, ch)
	}
	q.mu.Unlock()

	select {
	case ch <- struct{}{}:
	default:
	}
}

// schedulerLoop discovers persisted tasks after lost notifications or source reconnection.
func (q *OutboxQueue) schedulerLoop(ctx context.Context) {
	currentInterval := schedulerBaseInterval
	timer := time.NewTimer(currentInterval)
	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-q.stopChan:
			return
		case <-q.wakeChan:
			found := q.discoverAndNotify(ctx)
			if found > 0 {
				currentInterval = schedulerBaseInterval
			}
			timer.Reset(currentInterval)
		case <-timer.C:
			found := q.discoverAndNotify(ctx)
			if found > 0 {
				currentInterval = schedulerBaseInterval
			} else {
				currentInterval = min(currentInterval*2, schedulerMaxInterval)
			}
			timer.Reset(currentInterval)
		}
	}
}

// discoverAndNotify queries Channels with pending sends and notifies their consumers.
func (q *OutboxQueue) discoverAndNotify(ctx context.Context) int {
	channels, err := q.db.PendingOutboxChannels(ctx)
	if err != nil {
		xlog.WithError(zerolog.Ctx(ctx).Error(), err).Msg("outbox: failed to query pending channels")
		return 0
	}
	for _, ch := range channels {
		q.Notify(ch)
	}
	return len(channels)
}

// channelWorker consumes one Channel's tasks serially and exits after five idle minutes.
func (q *OutboxQueue) channelWorker(channelID string, notify <-chan struct{}) {
	defer q.wg.Done()
	defer func() { q.mu.Lock(); delete(q.consumers, channelID); q.mu.Unlock() }()
	idle := time.NewTimer(workerIdleTimeout)
	defer idle.Stop()
	for {
		q.consumeAll(channelID)
		idle.Reset(workerIdleTimeout)
		select {
		case <-q.stopChan:
			return
		case <-q.ctx.Done():
			return
		case <-idle.C:
			return
		case <-notify:
		}
	}
}

// consumeAll claims and executes items while the Channel is online, returning when offline or no tasks are claimable.
func (q *OutboxQueue) consumeAll(channelID string) {
	for {
		select {
		case <-q.stopChan:
			return
		case <-q.ctx.Done():
			return
		default:
		}

		if !q.svc.channels.IsOnline(base.ChannelID(channelID)) {
			return
		}
		item, err := q.db.ClaimOutboxNext(q.ctx, channelID)
		if err != nil || item == nil {
			return
		}
		q.processItem(item)
	}
}

// processItem executes a claimed target, persisting terminal state before claiming the next.
func (q *OutboxQueue) processItem(target *model.OutboxTarget) {
	q.svc.execute(q.ctx, *target)
}

// finishPending retries only local persistence, never replaying a send that already occurred.
func (q *OutboxQueue) finishPending(ctx context.Context, target model.OutboxTarget) {
	for ctx.Err() == nil {
		_, err := q.db.FinishOutboxTarget(ctx, target)
		if err == nil || errors.Is(err, errors.ErrConflict) {
			return
		}
		xlog.WithError(zerolog.Ctx(ctx).Error(), err).Str("outboxID", target.OutboxID).Int64("position", target.Position).Msg("retry completion persistence")
		timer := time.NewTimer(2 * time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}
