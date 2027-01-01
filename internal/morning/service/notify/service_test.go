package notify_test

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/notify"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestMain(m *testing.M) {
	os.Exit(databasetest.Main(m, func(ctx context.Context, handle *database.Handle) error { return db.New(handle).Migrate(ctx) }))
}

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeClock(t time.Time) *fakeClock { return &fakeClock{now: t.UTC()} }
func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}
func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

type fakeEvents struct {
	mu        sync.Mutex
	published []event.Event
}

func (e *fakeEvents) SubscribeAll(string) (*event.Subscription, error) { return nil, nil }
func (e *fakeEvents) Publish(_ context.Context, ev event.Event) (event.PublishResult, error) {
	e.mu.Lock()
	e.published = append(e.published, ev)
	e.mu.Unlock()
	return event.Accepted, nil
}
func (e *fakeEvents) count(evType string) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	n := 0
	for _, ev := range e.published {
		if ev.Type == evType {
			n++
		}
	}
	return n
}
func (e *fakeEvents) ofType(evType string) []event.Event {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []event.Event
	for _, ev := range e.published {
		if ev.Type == evType {
			out = append(out, ev)
		}
	}
	return out
}
func (e *fakeEvents) reset() {
	e.mu.Lock()
	e.published = nil
	e.mu.Unlock()
}

type fakeChannels struct {
	mu     sync.Mutex
	online map[base.ChannelID]bool
}

func (c *fakeChannels) IsOnline(id base.ChannelID) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.online[id]
}
func (c *fakeChannels) SetOnline(id base.ChannelID, v bool) {
	c.mu.Lock()
	if c.online == nil {
		c.online = map[base.ChannelID]bool{}
	}
	c.online[id] = v
	c.mu.Unlock()
}
func (c *fakeChannels) GetSession(context.Context, base.ChannelID, string) (model.Session, error) {
	return model.Session{}, errors.ErrNotFound
}

type fakeOutbox struct {
	mu          sync.Mutex
	tasks       map[string]*model.Outbox
	drafts      []model.OutboxDraft
	canceledIDs []string
	// instantStatus simulates outbox finishing before CreateNotificationDelivery commits.
	instantStatus string
}

func newFakeOutbox() *fakeOutbox { return &fakeOutbox{tasks: map[string]*model.Outbox{}} }

func (o *fakeOutbox) CreateTask(_ context.Context, draft model.OutboxDraft) (*model.Outbox, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	id := string(base.NewOutboxID())
	status := model.OutboxStatusPending
	if o.instantStatus != "" {
		status = o.instantStatus
	}
	task := &model.Outbox{
		ID:         id,
		Name:       draft.Name,
		AuthorKind: draft.AuthorKind,
		AuthorID:   draft.AuthorID,
		Status:     status,
	}
	o.tasks[id] = task
	o.drafts = append(o.drafts, draft)
	return task, nil
}
func (o *fakeOutbox) GetTask(_ context.Context, id string) (*model.Outbox, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	t, ok := o.tasks[id]
	if !ok {
		return nil, errors.ErrNotFound
	}
	cp := *t
	return &cp, nil
}
func (o *fakeOutbox) CancelTask(_ context.Context, id string) (int64, *model.Outbox, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	t, ok := o.tasks[id]
	if !ok {
		return 0, nil, errors.ErrNotFound
	}
	t.Status = model.OutboxStatusCanceled
	o.canceledIDs = append(o.canceledIDs, id)
	cp := *t
	return 1, &cp, nil
}

type fakeDeferred struct {
	mu    sync.Mutex
	cards []model.ActiveDeferredCard
}

func (d *fakeDeferred) ActiveDeferredCards(context.Context) ([]model.ActiveDeferredCard, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]model.ActiveDeferredCard(nil), d.cards...), nil
}

func mustJSON(t *testing.T, v any) jsontext.Value {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return jsontext.Value(b)
}

func mustSQLJSON(t *testing.T, raw string) sqltype.JSON {
	t.Helper()
	v, err := sqltype.ParseJSON([]byte(raw))
	if err != nil {
		t.Fatalf("ParseJSON: %v", err)
	}
	return v
}

func createTestChannel(t *testing.T, store *db.Store, name, chType string) model.Channel {
	t.Helper()
	m, err := store.EnsureMorning(t.Context())
	if err != nil {
		t.Fatalf("EnsureMorning: %v", err)
	}
	ch := model.Channel{
		ID:          base.NewChannelID(),
		MorningID:   m.ID,
		Name:        name,
		ChannelType: chType,
		AccountID:   "acct_" + name,
	}
	saved, err := store.SaveInfo(t.Context(), ch)
	if err != nil {
		t.Fatalf("SaveInfo: %v", err)
	}
	return saved
}

func TestChannelOfflineBackoffIdempotencyAndRecovery(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		clk := newFakeClock(time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC))
		ev := &fakeEvents{}
		chSvc := &fakeChannels{}
		ch := createTestChannel(t, store, "acme_support_bot", "telegram")

		svc := notify.New(store, ev, notify.Options{Clock: clk.Now, DisableTimers: true})
		svc.SetChannels(chSvc)

		svc.HandleEvent(ctx, event.Event{
			Type:      event.ChannelOffline,
			ChannelID: string(ch.ID),
			Data:      mustJSON(t, map[string]any{"since": clk.Now()}),
		})
		if ev.count(event.SystemNotificationDesktop) != 1 || ev.count(event.SystemNotification) != 1 {
			t.Fatalf("0h counts: desktop=%d webhook=%d, want 1/1", ev.count(event.SystemNotificationDesktop), ev.count(event.SystemNotification))
		}
		health, err := svc.Health(ctx)
		if err != nil || health.ActiveCount != 1 {
			t.Fatalf("health = (%+v, %v), want activeCount=1", health, err)
		}

		clk.Advance(time.Hour)
		svc.HandleEvent(ctx, event.Event{
			Type:      event.ChannelOffline,
			ChannelID: string(ch.ID),
			Data:      mustJSON(t, map[string]any{"since": clk.Now()}),
		})
		if ev.count(event.SystemNotificationDesktop) != 1 {
			t.Fatalf("replay resent notification: desktop=%d, want 1", ev.count(event.SystemNotificationDesktop))
		}
		health, _ = svc.Health(ctx)
		if !health.Items[0].FirstTriggeredAt.Equal(time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC)) {
			t.Fatalf("replay overwrote first_triggered_at: %v", health.Items[0].FirstTriggeredAt)
		}

		clk.Advance(2 * time.Hour)
		if err := svc.Sweep(ctx); err != nil {
			t.Fatalf("Sweep +3h: %v", err)
		}
		if ev.count(event.SystemNotificationDesktop) != 1 {
			t.Fatalf("+3h resent notification: desktop=%d, want 1", ev.count(event.SystemNotificationDesktop))
		}

		clk.Advance(2 * time.Hour)
		if _, err := svc.Mute(ctx, health.Items[0].DedupKey, 2); err != nil {
			t.Fatalf("Mute: %v", err)
		}
		clk.Advance(time.Hour)
		_ = svc.Sweep(ctx)
		if ev.count(event.SystemNotificationDesktop) != 1 {
			t.Fatalf("muted +6h resent: desktop=%d, want 1", ev.count(event.SystemNotificationDesktop))
		}

		clk.Advance(time.Hour)
		if _, err := svc.Mute(ctx, health.Items[0].DedupKey, 0); err != nil {
			t.Fatalf("Unmute: %v", err)
		}
		_ = svc.Sweep(ctx)
		if ev.count(event.SystemNotificationDesktop) != 2 {
			t.Fatalf("unmuted +7h desktop=%d, want 2", ev.count(event.SystemNotificationDesktop))
		}

		clk.Advance(23 * time.Hour)
		_ = svc.Sweep(ctx)
		if ev.count(event.SystemNotificationDesktop) != 2 {
			t.Fatalf("+30h desktop=%d, want 2", ev.count(event.SystemNotificationDesktop))
		}
		clk.Advance(time.Hour)
		_ = svc.Sweep(ctx)
		if ev.count(event.SystemNotificationDesktop) != 3 {
			t.Fatalf("+31h desktop=%d, want 3", ev.count(event.SystemNotificationDesktop))
		}

		svc.HandleEvent(ctx, event.Event{
			Type:      event.ChannelStatus,
			ChannelID: string(ch.ID),
			Data:      mustJSON(t, map[string]any{"online": true}),
		})
		if ev.count(event.SystemNotificationDesktop) != 4 {
			t.Fatalf("recovery desktop=%d, want 4", ev.count(event.SystemNotificationDesktop))
		}
		health, _ = svc.Health(ctx)
		if health.ActiveCount != 0 {
			t.Fatalf("activeCount after recovery = %d, want 0", health.ActiveCount)
		}

		ev.reset()
		svc.HandleEvent(ctx, event.Event{Type: event.ChannelOffline, ChannelID: string(ch.ID)})
		if ev.count(event.SystemNotificationDesktop) != 1 {
			t.Fatalf("re-trigger desktop=%d, want 1", ev.count(event.SystemNotificationDesktop))
		}
		svc.HandleEvent(ctx, event.Event{Type: event.ChannelRemoved, ChannelID: string(ch.ID)})
		if ev.count(event.SystemNotificationDesktop) != 1 {
			t.Fatalf("channel.removed sent unexpected recovery: desktop=%d, want 1", ev.count(event.SystemNotificationDesktop))
		}
		health, _ = svc.Health(ctx)
		if health.ActiveCount != 0 {
			t.Fatalf("activeCount after channel.removed = %d, want 0", health.ActiveCount)
		}
	})
}

func TestSweepReconcilesSourceDeletionDisabledAndMissedRecovery(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		clk := newFakeClock(time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC))
		ev := &fakeEvents{}
		chSvc := &fakeChannels{}
		svc := notify.New(store, ev, notify.Options{Clock: clk.Now, DisableTimers: true})
		svc.SetChannels(chSvc)

		chOnline := createTestChannel(t, store, "recovered-ch", "slack")
		svc.HandleEvent(ctx, event.Event{Type: event.ChannelOffline, ChannelID: string(chOnline.ID)})
		ev.reset()
		chSvc.SetOnline(chOnline.ID, true)
		if err := svc.Sweep(ctx); err != nil {
			t.Fatalf("Sweep: %v", err)
		}
		if ev.count(event.SystemNotificationDesktop) != 1 {
			t.Fatalf("missed online recovery desktop=%d, want 1", ev.count(event.SystemNotificationDesktop))
		}
		if h, _ := svc.Health(ctx); h.ActiveCount != 0 {
			t.Fatalf("health after online sweep = %d, want 0", h.ActiveCount)
		}

		chDisabled := createTestChannel(t, store, "disabled-ch", "telegram")
		svc.HandleEvent(ctx, event.Event{Type: event.ChannelOffline, ChannelID: string(chDisabled.ID)})
		ev.reset()
		if err := store.SetChannelEnablement(ctx, chDisabled.ID, model.ChannelEnablementDisabled); err != nil {
			t.Fatalf("SetChannelEnablement: %v", err)
		}
		_ = svc.Sweep(ctx)
		if ev.count(event.SystemNotificationDesktop) != 0 {
			t.Fatalf("disabled channel sent unexpected recovery: %d", ev.count(event.SystemNotificationDesktop))
		}
		if h, _ := svc.Health(ctx); h.ActiveCount != 0 {
			t.Fatalf("health after disabled sweep = %d, want 0", h.ActiveCount)
		}

		wh := model.Webhook{
			ID:       base.NewWebhookID(),
			Name:     "Bark",
			URL:      "https://example.test/hook",
			Secret:   "whsec_dGVzdA==",
			Scope:    mustSQLJSON(t, `{}`),
			Events:   sqltype.StringList{"system.notification"},
			Status:   "enabled",
			Metadata: mustSQLJSON(t, `{}`),
		}
		if err := store.SaveWebhook(ctx, &wh, true); err != nil {
			t.Fatalf("SaveWebhook: %v", err)
		}
		w1 := clk.Now().Add(-2 * time.Minute)
		w2 := clk.Now().Add(-time.Minute)
		if err := store.RecordWebhookDropWindow(ctx, wh.ID, w1, w1.Add(10*time.Second), 3); err != nil {
			t.Fatalf("RecordWebhookDropWindow 1: %v", err)
		}
		if err := store.RecordWebhookDropWindow(ctx, wh.ID, w2, w2.Add(10*time.Second), 2); err != nil {
			t.Fatalf("RecordWebhookDropWindow 2: %v", err)
		}
		svc.OnWebhookDropRecorded(ctx, wh.ID)
		if h, _ := svc.Health(ctx); h.ActiveCount != 1 {
			t.Fatalf("health after drop = %d, want 1", h.ActiveCount)
		}
		if _, err := store.AckWebhookDrops(ctx, wh.ID, w1.Add(10*time.Second)); err != nil {
			t.Fatalf("AckWebhookDrops partial: %v", err)
		}
		svc.OnWebhookDropAcked(ctx, wh.ID)
		if h, _ := svc.Health(ctx); h.ActiveCount != 1 {
			t.Fatalf("health after partial ack = %d, want 1", h.ActiveCount)
		}
		if _, err := store.AckWebhookDrops(ctx, wh.ID, w2.Add(10*time.Second)); err != nil {
			t.Fatalf("AckWebhookDrops full: %v", err)
		}
		svc.OnWebhookDropAcked(ctx, wh.ID)
		if h, _ := svc.Health(ctx); h.ActiveCount != 0 {
			t.Fatalf("health after full ack = %d, want 0", h.ActiveCount)
		}
	})
}

func TestAutomationConsecutiveFailuresIgnoresCanceled(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		clk := newFakeClock(time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC))
		ev := &fakeEvents{}
		svc := notify.New(store, ev, notify.Options{Clock: clk.Now, DisableTimers: true})

		auto := model.Automation{
			ID:             base.NewTaskID(),
			Name:           "Daily Digest",
			Trigger:        "cron",
			Enabled:        true,
			Subject:        "admin",
			Action:         mustSQLJSON(t, `{}`),
			SessionRules:   mustSQLJSON(t, `[]`),
			MessageFilters: mustSQLJSON(t, `[]`),
			Events:         sqltype.StringList{},
			CreatedAt:      clk.Now(),
			UpdatedAt:      clk.Now(),
		}
		if err := store.CreateAutomation(ctx, &auto); err != nil {
			t.Fatalf("CreateAutomation: %v", err)
		}

		addRun := func(status string) base.RunID {
			row, err := store.AdmitImmediate(ctx, model.RunAssignment{
				ID:           base.NewRunID(),
				AutomationID: auto.ID,
				Lane:         string(auto.ID),
				Subject:      "admin",
				OriginKind:   model.RunOriginSchedule,
				RunKind:      model.RunKindAutomation,
				Config:       mustSQLJSON(t, `{}`),
			}, nil)
			if err != nil {
				t.Fatalf("AdmitImmediate: %v", err)
			}
			if err := store.SettleAssignment(ctx, row.ID, status, "err", clk.Now(), "", true); err != nil {
				t.Fatalf("SettleAssignment: %v", err)
			}
			return row.ID
		}

		r1 := addRun("failed")
		svc.HandleEvent(ctx, event.Event{Type: event.RunFinished, Data: mustJSON(t, model.RunFinished{RunID: r1, AutomationID: string(auto.ID), Status: "failed"})})
		r2 := addRun("failed")
		svc.HandleEvent(ctx, event.Event{Type: event.RunFinished, Data: mustJSON(t, model.RunFinished{RunID: r2, AutomationID: string(auto.ID), Status: "failed"})})
		r3 := addRun("canceled")
		svc.HandleEvent(ctx, event.Event{Type: event.RunFinished, Data: mustJSON(t, model.RunFinished{RunID: r3, AutomationID: string(auto.ID), Status: "canceled"})})
		if h, _ := svc.Health(ctx); h.ActiveCount != 0 {
			t.Fatalf("after 2 failed + 1 canceled activeCount = %d, want 0", h.ActiveCount)
		}

		r4 := addRun("failed")
		svc.HandleEvent(ctx, event.Event{Type: event.RunFinished, Data: mustJSON(t, model.RunFinished{RunID: r4, AutomationID: string(auto.ID), Status: "failed"})})
		if h, _ := svc.Health(ctx); h.ActiveCount != 1 {
			t.Fatalf("after 3rd failed activeCount = %d, want 1", h.ActiveCount)
		}
		if ev.count(event.SystemNotificationDesktop) != 1 {
			t.Fatalf("desktop notifications = %d, want 1", ev.count(event.SystemNotificationDesktop))
		}

		r5 := addRun("succeeded")
		svc.HandleEvent(ctx, event.Event{Type: event.RunFinished, Data: mustJSON(t, model.RunFinished{RunID: r5, AutomationID: string(auto.ID), Status: "succeeded"})})
		if h, _ := svc.Health(ctx); h.ActiveCount != 0 {
			t.Fatalf("after succeeded activeCount = %d, want 0", h.ActiveCount)
		}
		if ev.count(event.SystemNotificationDesktop) != 2 {
			t.Fatalf("desktop notifications after recovery = %d, want 2", ev.count(event.SystemNotificationDesktop))
		}
	})
}

func TestOutboxFailuresR3AndR6AndAntiRecursion(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		clk := newFakeClock(time.Date(2027, 1, 2, 8, 0, 0, 0, time.UTC))
		ev := &fakeEvents{}
		svc := notify.New(store, ev, notify.Options{Clock: clk.Now, DisableTimers: true})
		ch := createTestChannel(t, store, "Acme EU (prod)", "slack")

		createOutbox := func(status string, targets []model.OutboxTarget) *model.Outbox {
			task := &model.Outbox{
				Name:       "send",
				Requested:  model.OutboxRequestedSend,
				AuthorKind: model.OutboxAuthorPrincipal,
				AuthorID:   "admin",
				Status:     status,
				Subject:    "admin",
				Revision:   1,
			}
			cands := []model.OutboxCandidate{{Position: 0, Contents: mustSQLJSON(t, `[{"type":"text","content":"hi"}]`)}}
			if _, err := store.CreateOutbox(ctx, task, targets, cands); err != nil {
				t.Fatalf("CreateOutbox: %v", err)
			}
			for _, tgt := range targets {
				if err := handle.Write().WithContext(ctx).
					Model(&model.OutboxTarget{}).
					Where("outbox_id = ? AND position = ?", task.ID, tgt.Position).
					Updates(map[string]any{
						"status":          tgt.Status,
						"outcome_unknown": tgt.OutcomeUnknown,
						"message_ids":     tgt.MessageIDs,
						"error":           tgt.Error,
					}).Error; err != nil {
					t.Fatalf("update outbox target: %v", err)
				}
			}
			return task
		}

		obUnknown := createOutbox(model.OutboxStatusRunning, []model.OutboxTarget{
			{Position: 0, ChannelID: string(ch.ID), SessionID: "s1", Status: model.OutboxTargetStatusFailed, OutcomeUnknown: true},
			{Position: 1, ChannelID: string(ch.ID), SessionID: "s2", Status: model.OutboxTargetStatusFailed, MessageIDs: sqltype.StringList{"msg_1"}},
		})
		svc.HandleEvent(ctx, event.Event{Type: event.OutboxFinished, Data: mustJSON(t, model.OutboxFinished{OutboxID: obUnknown.ID, Status: model.OutboxStatusFailed, AuthorID: "admin"})})
		svc.FlushOutboxWindow(ctx)
		if h, _ := svc.Health(ctx); h.ActiveCount != 0 {
			t.Fatalf("uncertain-only outbox triggered ops alert: activeCount=%d, want 0", h.ActiveCount)
		}

		obPartial := createOutbox(model.OutboxStatusRunning, []model.OutboxTarget{
			{Position: 0, ChannelID: string(ch.ID), SessionID: "s1", Status: model.OutboxTargetStatusDone},
			{Position: 1, ChannelID: string(ch.ID), SessionID: "s2", Status: model.OutboxTargetStatusFailed, Error: "rate limited"},
		})
		svc.HandleEvent(ctx, event.Event{Type: event.OutboxFinished, Data: mustJSON(t, model.OutboxFinished{OutboxID: obPartial.ID, Status: model.OutboxStatusPartial, AuthorID: "admin"})})
		svc.FlushOutboxWindow(ctx)
		h, _ := svc.Health(ctx)
		if h.ActiveCount != 1 || h.Items[0].DedupKey != "ops:outbox_failed" {
			t.Fatalf("partial ordinary failure health = %+v, want ops:outbox_failed", h)
		}
		if ev.count(event.SystemNotificationDesktop) != 1 {
			t.Fatalf("desktop count = %d, want 1", ev.count(event.SystemNotificationDesktop))
		}

		clk.Advance(25 * time.Hour)
		_ = svc.Sweep(ctx)
		if ev.count(event.SystemNotificationDesktop) != 1 {
			t.Fatalf("outbox_failed resent on sweep without new failure: %d", ev.count(event.SystemNotificationDesktop))
		}

		obSecond := createOutbox(model.OutboxStatusRunning, []model.OutboxTarget{
			{Position: 0, ChannelID: string(ch.ID), SessionID: "s3", Status: model.OutboxTargetStatusFailed, Error: "forbidden"},
		})
		svc.HandleEvent(ctx, event.Event{Type: event.OutboxFinished, Data: mustJSON(t, model.OutboxFinished{OutboxID: obSecond.ID, Status: model.OutboxStatusFailed, AuthorID: "admin"})})
		svc.FlushOutboxWindow(ctx)
		if ev.count(event.SystemNotificationDesktop) != 2 {
			t.Fatalf("new failure after 24h desktop count = %d, want 2", ev.count(event.SystemNotificationDesktop))
		}
		h, _ = svc.Health(ctx)
		if !strings.Contains(h.Items[0].Title, "2") {
			t.Fatalf("updated title = %q, want count 2", h.Items[0].Title)
		}

		ev.reset()
		selfOB := string(base.NewOutboxID())
		_, err := store.CreateNotificationDelivery(ctx, model.NotificationDelivery{
			DedupKey:    "test:im",
			Category:    model.NotificationCategoryTest,
			Kind:        model.NotificationKindTest,
			ChannelKind: model.NotificationChannelIM,
			Status:      model.NotificationStatusPending,
			OutboxID:    selfOB,
			Title:       "Test",
			CreatedAt:   clk.Now(),
		})
		if err != nil {
			t.Fatalf("CreateNotificationDelivery: %v", err)
		}
		svc.HandleEvent(ctx, event.Event{
			Type: event.OutboxFinished,
			Data: mustJSON(t, model.OutboxFinished{
				OutboxID:   selfOB,
				Status:     model.OutboxStatusFailed,
				AuthorKind: model.OutboxAuthorPrincipal,
				AuthorID:   model.NotificationOutboxAuthorID,
			}),
		})
		svc.FlushOutboxWindow(ctx)
		if ev.count(event.SystemNotificationDesktop) != 0 {
			t.Fatalf("self outbox failure triggered recursive alert: %d", ev.count(event.SystemNotificationDesktop))
		}
		page, err := svc.Deliveries(ctx, "", 10)
		if err != nil || len(page.Items) == 0 || page.Items[0].Status != model.NotificationStatusFailed {
			t.Fatalf("self outbox delivery not updated to failed: %+v (%v)", page, err)
		}
	})
}

func TestIMDeliveryFallbackRaceRecheckAndExpiry(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		clk := newFakeClock(time.Date(2027, 1, 2, 9, 0, 0, 0, time.UTC))
		ev := &fakeEvents{}
		chSvc := &fakeChannels{}
		obSvc := newFakeOutbox()
		ch1 := createTestChannel(t, store, "Primary", "feishu")
		ch2 := createTestChannel(t, store, "Fallback", "slack")

		svc := notify.New(store, ev, notify.Options{Clock: clk.Now, DisableTimers: true})
		svc.SetChannels(chSvc)
		svc.SetOutbox(obSvc)

		cfg := model.DefaultNotificationConfig()
		cfg.IMEnabled = true
		cfg.IMPrimary = &model.NotificationIMTarget{ChannelID: ch1.ID, SessionID: "s_primary"}
		cfg.IMFallback = &model.NotificationIMTarget{ChannelID: ch2.ID, SessionID: "s_fallback"}
		if _, err := svc.UpdateConfig(ctx, cfg); err != nil {
			t.Fatalf("UpdateConfig: %v", err)
		}

		res, err := svc.Test(ctx, model.NotificationChannelIM)
		if err != nil || res.Status != model.NotificationStatusSkipped || res.Error != model.NotificationErrorIMTargetOffline {
			t.Fatalf("both offline test = (%+v, %v), want skipped/im_target_offline", res, err)
		}
		if len(obSvc.drafts) != 0 {
			t.Fatalf("outbox drafts created while offline = %d, want 0", len(obSvc.drafts))
		}

		chSvc.SetOnline(ch2.ID, true)
		res, err = svc.Test(ctx, model.NotificationChannelIM)
		if err != nil || res.Status != model.NotificationStatusPending || res.OutboxID == "" {
			t.Fatalf("fallback test = (%+v, %v), want pending with outboxID", res, err)
		}
		if obSvc.drafts[0].Targets[0].SessionID != "s_fallback" ||
			obSvc.drafts[0].AuthorKind != model.OutboxAuthorPrincipal ||
			obSvc.drafts[0].AuthorID != model.NotificationOutboxAuthorID {
			t.Fatalf("unexpected outbox draft: %+v", obSvc.drafts[0])
		}

		clk.Advance(31 * time.Minute)
		if err := svc.Sweep(ctx); err != nil {
			t.Fatalf("Sweep expiry: %v", err)
		}
		if len(obSvc.canceledIDs) != 1 || obSvc.canceledIDs[0] != res.OutboxID {
			t.Fatalf("expired outbox not canceled: %+v", obSvc.canceledIDs)
		}
		page, _ := svc.Deliveries(ctx, "", 10)
		if page.Items[0].Status != model.NotificationStatusSkipped || page.Items[0].Error != model.NotificationErrorIMExpired {
			t.Fatalf("expired delivery = %+v, want skipped/im_expired", page.Items[0])
		}

		obSvc.instantStatus = model.OutboxStatusDone
		res2, err := svc.Test(ctx, model.NotificationChannelIM)
		if err != nil || res2.Status != model.NotificationStatusSent {
			t.Fatalf("instant done race test = (%+v, %v), want status=sent", res2, err)
		}
	})
}

func TestAttentionShortWindowAndRouteIsolation(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		clk := newFakeClock(time.Date(2027, 1, 2, 11, 0, 0, 0, time.UTC))
		ev := &fakeEvents{}
		def := &fakeDeferred{}
		svc := notify.New(store, ev, notify.Options{Clock: clk.Now, DisableTimers: true})
		svc.SetDeferredReader(def)
		ch := createTestChannel(t, store, "Bot", "telegram")

		mkDraft := func(status string) *model.Outbox {
			task := &model.Outbox{
				Name:       "draft",
				Requested:  model.OutboxRequestedDraft,
				AuthorKind: model.OutboxAuthorRun,
				AuthorID:   "run_1",
				Reason:     "need review",
				Status:     status,
				Subject:    "admin",
				Revision:   1,
			}
			cands := []model.OutboxCandidate{{Position: 0, Contents: mustSQLJSON(t, `[{"type":"text","content":"secret chat text"}]`)}}
			tgts := []model.OutboxTarget{{Position: 0, ChannelID: string(ch.ID), SessionID: "s1"}}
			if _, err := store.CreateOutbox(ctx, task, tgts, cands); err != nil {
				t.Fatalf("CreateOutbox: %v", err)
			}
			return task
		}

		_ = mkDraft(model.OutboxStatusDraft)

		draftOpen := mkDraft(model.OutboxStatusDraft)
		draftDone := mkDraft(model.OutboxStatusDone)
		qID := base.NewAgentEntryID()
		def.cards = []model.ActiveDeferredCard{
			{Question: &model.ChatQuestion{ID: qID, Status: "pending"}},
		}

		svc.HandleEvent(ctx, event.Event{Type: event.OutboxDrafted, Data: mustJSON(t, model.OutboxDrafted{OutboxID: draftOpen.ID, AuthorID: "run_1"})})
		svc.HandleEvent(ctx, event.Event{Type: event.OutboxDrafted, Data: mustJSON(t, model.OutboxDrafted{OutboxID: draftDone.ID, AuthorID: "run_1"})})
		svc.HandleEvent(ctx, event.Event{Type: event.ChatApprovalUpdated, ChatSessionID: "cs_1", Data: mustJSON(t, map[string]any{
			"entryID": string(qID),
			"kind":    "question",
			"state":   "pending",
		})})

		svc.FlushAttentionWindow(ctx)

		if ev.count(event.SystemNotificationDesktop) != 1 {
			t.Fatalf("desktop count = %d, want 1", ev.count(event.SystemNotificationDesktop))
		}
		if ev.count(event.SystemNotification) != 0 {
			t.Fatalf("webhook event leaked for attention: %d, want 0", ev.count(event.SystemNotification))
		}
		var payload model.NotificationEventPayload
		if err := json.Unmarshal(ev.ofType(event.SystemNotificationDesktop)[0].Data, &payload); err != nil {
			t.Fatalf("unmarshal payload: %v", err)
		}
		if !strings.Contains(payload.Title, "2") || payload.Link != "/attention" {
			t.Fatalf("unexpected coalesced payload: %+v", payload)
		}
		if strings.Contains(payload.Summary, "secret chat text") {
			t.Fatalf("chat content leaked into notification summary: %q", payload.Summary)
		}
	})
}

func TestCustomSendPrefixRateLimitDedupAndLinkValidation(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		clk := newFakeClock(time.Date(2027, 1, 2, 14, 0, 0, 0, time.UTC))
		ev := &fakeEvents{}
		svc := notify.New(store, ev, notify.Options{Clock: clk.Now, DisableTimers: true})

		for _, bad := range []string{"https://evil.com", "//evil.com/x", "javascript:alert(1)", "relative/path"} {
			if _, err := svc.SendCustom(ctx, "sla-plugin", model.NotificationSendInput{Title: "Alert", Link: bad}); err == nil {
				t.Fatalf("expected error for malicious link %q", bad)
			}
		}

		res, err := svc.SendCustom(ctx, "sla-plugin", model.NotificationSendInput{
			Title:    "SLA breach\nwith\tnewlines",
			Summary:  "4 tickets overdue",
			DedupKey: "ops:channel_offline:ch_1",
			Link:     "/plugins/sla-plugin",
		})
		if err != nil || !res.Sent || !strings.HasPrefix(res.DedupKey, "custom:sla-plugin:") {
			t.Fatalf("SendCustom = (%+v, %v)", res, err)
		}
		if h, _ := svc.Health(ctx); h.ActiveCount != 0 {
			t.Fatalf("custom send polluted ops health states: %d", h.ActiveCount)
		}

		res2, err := svc.SendCustom(ctx, "sla-plugin", model.NotificationSendInput{
			Title:    "SLA breach",
			DedupKey: "ops:channel_offline:ch_1",
		})
		if err != nil || !res2.Deduped || res2.Sent {
			t.Fatalf("expected dedup within 5m, got (%+v, %v)", res2, err)
		}

		for i := range 8 {
			if _, err := svc.SendCustom(ctx, "sla-plugin", model.NotificationSendInput{
				Title:    "Msg",
				DedupKey: string(rune('a' + i)),
			}); err != nil {
				t.Fatalf("call %d unexpectedly failed: %v", i, err)
			}
		}
		if _, err := svc.SendCustom(ctx, "sla-plugin", model.NotificationSendInput{Title: "Over limit"}); !errors.Is(err, errors.ErrResourceExhausted) {
			t.Fatalf("11th call err = %v, want ErrResourceExhausted", err)
		}

		clk.Advance(61 * time.Second)
		if _, err := svc.SendCustom(ctx, "sla-plugin", model.NotificationSendInput{Title: "Allowed again"}); err != nil {
			t.Fatalf("after rate window reset: %v", err)
		}
	})
}
