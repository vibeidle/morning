package desktop

import (
	"context"
	"encoding/json/v2"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/egoist/mygo"
	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/base/event"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/xlog"
)

const (
	desktopNotificationQueueSize  = 32
	desktopNotificationShowBudget = 15 * time.Second
	desktopTestDedupeWindow       = 5 * time.Second
)

// DesktopNotificationTestResult reports the native OS result of a desktop test notification.
type DesktopNotificationTestResult struct {
	Status string `json:"status"`
	Error  string `json:"error,omitempty"`
}

type desktopEventEnvelope struct {
	Type string                         `json:"type"`
	Data model.NotificationEventPayload `json:"data"`
}

type desktopNotificationRunner struct {
	dial       func(context.Context) (*websocket.Conn, *http.Response, error)
	show       func(context.Context, model.NotificationEventPayload, func(string)) error
	onClick    func(string)
	logger     zerolog.Logger
	minWait    time.Duration
	maxWait    time.Duration
	queueSize  int
	skipRecent func(model.NotificationEventPayload) bool
}

func (r *desktopNotificationRunner) run(ctx context.Context) {
	qSize := r.queueSize
	if qSize <= 0 {
		qSize = desktopNotificationQueueSize
	}
	minWait := r.minWait
	if minWait <= 0 {
		minWait = 500 * time.Millisecond
	}
	maxWait := r.maxWait
	if maxWait <= 0 {
		maxWait = 2 * time.Second
	}

	queue := make(chan model.NotificationEventPayload, qSize)
	var workerWG sync.WaitGroup
	workerWG.Go(func() {
		for {
			select {
			case <-ctx.Done():
				return
			case payload, ok := <-queue:
				if !ok {
					return
				}
				showCtx, cancel := context.WithTimeout(ctx, desktopNotificationShowBudget)
				err := r.show(showCtx, payload, r.onClick)
				cancel()
				if err != nil && ctx.Err() == nil {
					xlog.WithError(r.logger.Warn().Str("notificationID", payload.ID), err).Msg("Desktop notification display failed")
				}
			}
		}
	})
	defer func() {
		close(queue)
		workerWG.Wait()
	}()

	wait := minWait
	for ctx.Err() == nil {
		conn, resp, err := r.dial(ctx)
		if resp != nil && resp.Body != nil {
			resp.Body.Close()
		}
		if err != nil {
			if !sleepContext(ctx, wait) {
				return
			}
			wait = min(wait*2, maxWait)
			continue
		}
		wait = minWait
		conn.SetReadLimit(4 << 20)
		for ctx.Err() == nil {
			_, raw, readErr := conn.Read(ctx)
			if readErr != nil {
				break
			}
			var env desktopEventEnvelope
			if json.Unmarshal(raw, &env) != nil || env.Type != event.SystemNotificationDesktop {
				continue
			}
			if r.skipRecent != nil && r.skipRecent(env.Data) {
				continue
			}
			select {
			case queue <- env.Data:
			default:
				r.logger.Warn().Str("notificationID", env.Data.ID).Msg("Dropped desktop notification because display queue is full")
			}
		}
		_ = conn.CloseNow()
		if ctx.Err() != nil {
			return
		}
		if !sleepContext(ctx, wait) {
			return
		}
		wait = min(wait*2, maxWait)
	}
}

func sleepContext(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func showMygoNotification(ctx context.Context, payload model.NotificationEventPayload, onClick func(string)) error {
	title := model.SanitizeNotificationText(payload.Title, model.NotificationMaxTitleRunes)
	body := model.SanitizeNotificationText(payload.Summary, model.NotificationMaxSummaryRunes)
	n := mygo.NewNotification(mygo.NotificationOptions{
		ID:     payload.ID,
		Title:  title,
		Body:   body,
		Silent: payload.Silent,
	})
	if onClick != nil {
		link := payload.Link
		n.OnClick(func() {
			onClick(link)
		})
	}
	return n.ShowContext(ctx)
}

func navigateFromNotificationClick(
	ctx context.Context,
	link string,
	showWindow func(),
	allowLeave func(context.Context) bool,
	navigate func(string),
) {
	if showWindow != nil {
		showWindow()
	}
	validLink, err := model.ValidateNotificationLink(link)
	if err != nil || validLink == "" {
		return
	}
	if allowLeave != nil && !allowLeave(ctx) {
		return
	}
	if navigate != nil {
		navigate(validLink)
	}
}

type desktopTestTracker struct {
	mu     sync.Mutex
	lastAt time.Time
}

func (t *desktopTestTracker) mark(now time.Time) {
	t.mu.Lock()
	t.lastAt = now
	t.mu.Unlock()
}

func (t *desktopTestTracker) shouldSkip(payload model.NotificationEventPayload, now time.Time) bool {
	if payload.Category != model.NotificationCategoryTest {
		return false
	}
	t.mu.Lock()
	last := t.lastAt
	t.mu.Unlock()
	return !last.IsZero() && now.Sub(last) < desktopTestDedupeWindow
}

func classifyDesktopNotificationError(err error) DesktopNotificationTestResult {
	if err == nil {
		return DesktopNotificationTestResult{Status: "sent"}
	}
	if errors.Is(err, mygo.ErrNotificationsDenied) {
		return DesktopNotificationTestResult{Status: "denied", Error: "notifications_denied"}
	}
	return DesktopNotificationTestResult{Status: "failed", Error: err.Error()}
}
