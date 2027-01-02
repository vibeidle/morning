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
	"github.com/vibeidle/morning/internal/morning/service/outbox"
	"github.com/vibeidle/morning/internal/morning/service/pendingaction"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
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
	mu            sync.Mutex
	tasks         map[string]*model.Outbox
	drafts        []model.OutboxDraft
	canceledIDs   []string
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

type spyChannelCaller struct {
	mu       sync.Mutex
	online   map[base.ChannelID]bool
	sentMsgs int
}

func (c *spyChannelCaller) IsOnline(id base.ChannelID) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.online[id]
}
func (c *spyChannelCaller) SetOnline(id base.ChannelID, v bool) {
	c.mu.Lock()
	if c.online == nil {
		c.online = map[base.ChannelID]bool{}
	}
	c.online[id] = v
	c.mu.Unlock()
}
func (c *spyChannelCaller) CallTool(_ context.Context, _ model.ToolInvocation, _ func(model.ToolFrame) error) (jsontext.Value, error) {
	c.mu.Lock()
	c.sentMsgs++
	c.mu.Unlock()
	return jsontext.Value(`{"messageIDs":["m1"]}`), nil
}

type flakyCancelOutbox struct {
	inner       notify.Outbox
	mu          sync.Mutex
	failFirst   int
	cancelCalls int
}

func (f *flakyCancelOutbox) CreateTask(ctx context.Context, d model.OutboxDraft) (*model.Outbox, error) {
	return f.inner.CreateTask(ctx, d)
}
func (f *flakyCancelOutbox) GetTask(ctx context.Context, id string) (*model.Outbox, error) {
	return f.inner.GetTask(ctx, id)
}
func (f *flakyCancelOutbox) CancelTask(ctx context.Context, id string) (int64, *model.Outbox, error) {
	f.mu.Lock()
	f.cancelCalls++
	shouldFail := f.cancelCalls <= f.failFirst
	f.mu.Unlock()
	if shouldFail {
		return 0, nil, context.DeadlineExceeded
	}
	return f.inner.CancelTask(ctx, id)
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

func createTestOutbox(t *testing.T, store *db.Store, handle *database.Handle, status string, targets []model.OutboxTarget) *model.Outbox {
	t.Helper()
	ctx := t.Context()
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

func TestChannelOfflineBackoffAckUnackAndRecovery(t *testing.T) {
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
		if ev.count(event.SystemNotificationDesktop) != 1 || ev.count(event.SystemAlert) != 1 {
			t.Fatalf("0h counts: desktop=%d system.alert=%d, want 1/1", ev.count(event.SystemNotificationDesktop), ev.count(event.SystemAlert))
		}
		snap, err := svc.Alerts(ctx)
		if err != nil || snap.ActiveCount != 1 || snap.UnacknowledgedCount != 1 {
			t.Fatalf("alerts = (%+v, %v), want 1/1", snap, err)
		}
		if snap.Items[0].FaultDomain != "channel:"+string(ch.ID) || snap.Items[0].ChannelType != "telegram" {
			t.Fatalf("unexpected fault domain or channelType: %+v", snap.Items[0])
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
		snap, _ = svc.Alerts(ctx)
		if !snap.Items[0].FirstTriggeredAt.Equal(time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC)) {
			t.Fatalf("replay overwrote first_triggered_at: %v", snap.Items[0].FirstTriggeredAt)
		}

		clk.Advance(2 * time.Hour)
		if err := svc.Sweep(ctx); err != nil {
			t.Fatalf("Sweep +3h: %v", err)
		}
		if ev.count(event.SystemNotificationDesktop) != 1 {
			t.Fatalf("+3h resent notification: desktop=%d, want 1", ev.count(event.SystemNotificationDesktop))
		}

		clk.Advance(2 * time.Hour)
		if _, err := svc.Ack(ctx, snap.Items[0].DedupKey, true, nil); err != nil {
			t.Fatalf("Ack: %v", err)
		}
		snap, _ = svc.Alerts(ctx)
		if snap.ActiveCount != 1 || snap.UnacknowledgedCount != 0 || snap.Items[0].AcknowledgedAt == nil {
			t.Fatalf("after ack alerts = %+v, want active=1 unacked=0", snap)
		}

		clk.Advance(time.Hour)
		_ = svc.Sweep(ctx)
		if ev.count(event.SystemNotificationDesktop) != 1 {
			t.Fatalf("acked +6h resent: desktop=%d, want 1", ev.count(event.SystemNotificationDesktop))
		}

		clk.Advance(time.Hour)
		if _, err := svc.Ack(ctx, snap.Items[0].DedupKey, false, nil); err != nil {
			t.Fatalf("Unack: %v", err)
		}
		if ev.count(event.SystemNotificationDesktop) != 1 {
			t.Fatalf("unack must not immediately resend: desktop=%d, want 1", ev.count(event.SystemNotificationDesktop))
		}
		_ = svc.Sweep(ctx)
		if ev.count(event.SystemNotificationDesktop) != 2 {
			t.Fatalf("unacked +7h sweep desktop=%d, want 2", ev.count(event.SystemNotificationDesktop))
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

		if _, err := svc.Clear(ctx, snap.Items[0].DedupKey); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("Clear(channel_offline) err = %v, want ErrInvalidArgument", err)
		}

		svc.HandleEvent(ctx, event.Event{
			Type:      event.ChannelStatus,
			ChannelID: string(ch.ID),
			Data:      mustJSON(t, map[string]any{"online": true}),
		})
		if ev.count(event.SystemNotificationDesktop) != 4 || ev.count(event.SystemAlert) != 4 {
			t.Fatalf("recovery desktop=%d system.alert=%d, want 4/4", ev.count(event.SystemNotificationDesktop), ev.count(event.SystemAlert))
		}
		snap, _ = svc.Alerts(ctx)
		if snap.ActiveCount != 0 {
			t.Fatalf("activeCount after recovery = %d, want 0", snap.ActiveCount)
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
		snap, _ = svc.Alerts(ctx)
		if snap.ActiveCount != 0 {
			t.Fatalf("activeCount after channel.removed = %d, want 0", snap.ActiveCount)
		}
	})
}

func TestProducerConsumerOrthogonalIsolation(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		clk := newFakeClock(time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC))
		ev := &fakeEvents{}
		chSvc := &fakeChannels{}
		obSvc := newFakeOutbox()
		ch := createTestChannel(t, store, "Notify Slack", "slack")
		faultCh := createTestChannel(t, store, "Fault TG", "telegram")
		chSvc.SetOnline(ch.ID, true)

		svc := notify.New(store, ev, notify.Options{Clock: clk.Now, DisableTimers: true})
		svc.SetChannels(chSvc)
		svc.SetOutbox(obSvc)

		cfg := model.DefaultNotificationConfig()
		cfg.Desktop.Enabled = true
		cfg.Desktop.Sources = model.NotificationSourceFilter{Ops: false, Attention: true, Custom: false}
		cfg.IM.Enabled = true
		cfg.IM.Primary = &model.NotificationIMTarget{ChannelID: ch.ID, SessionID: "s_ops"}
		cfg.IM.Sources = model.NotificationSourceFilter{Ops: true, Attention: false, Custom: false}
		chSvc.SetOnline(ch.ID, false)
		if _, err := svc.UpdateConfig(ctx, cfg); err != nil {
			t.Fatalf("UpdateConfig: %v", err)
		}
		chSvc.SetOnline(ch.ID, true)

		svc.HandleEvent(ctx, event.Event{Type: event.ChannelOffline, ChannelID: string(faultCh.ID)})
		if ev.count(event.SystemAlert) != 1 {
			t.Fatalf("system.alert count = %d, want 1", ev.count(event.SystemAlert))
		}
		if ev.count(event.SystemNotificationDesktop) != 0 {
			t.Fatalf("desktop received ops when desktop.sources.ops=false: %d", ev.count(event.SystemNotificationDesktop))
		}
		if len(obSvc.drafts) != 1 {
			t.Fatalf("IM drafts for ops = %d, want 1", len(obSvc.drafts))
		}

		res, err := svc.SendCustom(ctx, "plugin.monitor", model.NotificationSendInput{Title: "Custom ping"})
		if err != nil {
			t.Fatalf("SendCustom: %v", err)
		}
		if ev.count(event.SystemCustomNotification) != 1 {
			t.Fatalf("system.custom_notification count = %d, want 1", ev.count(event.SystemCustomNotification))
		}
		if res.Sent || res.Dispatched != 0 || ev.count(event.SystemNotificationDesktop) != 0 || len(obSvc.drafts) != 1 {
			t.Fatalf("custom should not dispatch to disabled consumers: res=%+v desktop=%d im=%d", res, ev.count(event.SystemNotificationDesktop), len(obSvc.drafts))
		}
	})
}

func TestFaultDomainCascadeSuppressionB2AndB5(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		clk := newFakeClock(time.Date(2027, 1, 2, 9, 0, 0, 0, time.UTC))
		ev := &fakeEvents{}
		svc := notify.New(store, ev, notify.Options{Clock: clk.Now, DisableTimers: true})
		ch := createTestChannel(t, store, "acme_support_bot", "telegram")

		obBefore := createTestOutbox(t, store, handle, model.OutboxStatusFailed, []model.OutboxTarget{
			{Position: 0, ChannelID: string(ch.ID), SessionID: "s1", Status: model.OutboxTargetStatusFailed, Error: "err"},
		})
		svc.HandleEvent(ctx, event.Event{Type: event.OutboxFinished, Data: mustJSON(t, model.OutboxFinished{OutboxID: obBefore.ID, Status: model.OutboxStatusFailed, AuthorID: "admin"})})
		svc.FlushOutboxWindow(ctx)
		snap, _ := svc.Alerts(ctx)
		if snap.ActiveCount != 1 || snap.Items[0].DedupKey != "ops:outbox_failed:"+string(ch.ID) {
			t.Fatalf("pre-offline outbox alert = %+v", snap)
		}

		svc.HandleEvent(ctx, event.Event{Type: event.ChannelOffline, ChannelID: string(ch.ID)})
		snap, _ = svc.Alerts(ctx)
		if snap.ActiveCount != 2 {
			t.Fatalf("B-5: existing outbox_failed must be preserved alongside channel_offline, got %d", snap.ActiveCount)
		}

		ev.reset()
		for range 3 {
			ob := createTestOutbox(t, store, handle, model.OutboxStatusFailed, []model.OutboxTarget{
				{Position: 0, ChannelID: string(ch.ID), SessionID: "s2", Status: model.OutboxTargetStatusFailed, Error: "offline"},
			})
			svc.HandleEvent(ctx, event.Event{Type: event.OutboxFinished, Data: mustJSON(t, model.OutboxFinished{OutboxID: ob.ID, Status: model.OutboxStatusFailed, AuthorID: "admin"})})
		}
		svc.FlushOutboxWindow(ctx)
		if ev.count(event.SystemAlert) != 0 {
			t.Fatalf("suppressed outbox failures emitted system.alert: %d", ev.count(event.SystemAlert))
		}
		snap, _ = svc.Alerts(ctx)
		var offlineAlert *model.NotificationAlert
		for i := range snap.Items {
			if snap.Items[i].Kind == model.NotificationKindChannelOffline {
				offlineAlert = &snap.Items[i]
			}
		}
		if offlineAlert == nil || offlineAlert.SuppressedCount != 3 {
			t.Fatalf("offlineAlert = %+v, want SuppressedCount=3", offlineAlert)
		}

		svc.HandleEvent(ctx, event.Event{
			Type:      event.ChannelStatus,
			ChannelID: string(ch.ID),
			Data:      mustJSON(t, map[string]any{"online": true}),
		})
		alertEvs := ev.ofType(event.SystemAlert)
		if len(alertEvs) != 1 {
			t.Fatalf("B-2 recovery system.alert count = %d, want 1", len(alertEvs))
		}
		var payload model.NotificationEventPayload
		if err := json.Unmarshal(alertEvs[0].Data, &payload); err != nil {
			t.Fatalf("unmarshal recovery: %v", err)
		}
		if !payload.Recovery || payload.SuppressedCount != 3 || payload.Link != "/outbox?status=failed&channelID="+string(ch.ID) {
			t.Fatalf("B-2 recovery payload = %+v", payload)
		}
		if !strings.Contains(payload.Summary, "3") {
			t.Fatalf("B-2 recovery summary = %q, want count 3", payload.Summary)
		}
	})
}

func TestBurstWindowAndSameTickSweepDigest(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		clk := newFakeClock(time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC))
		ev := &fakeEvents{}
		svc := notify.New(store, ev, notify.Options{
			Clock:         clk.Now,
			BurstWindow:   15 * time.Second,
			DisableTimers: true,
		})
		ch1 := createTestChannel(t, store, "ch-1", "telegram")
		ch2 := createTestChannel(t, store, "ch-2", "slack")
		ch3 := createTestChannel(t, store, "ch-3", "feishu")

		svc.HandleEvent(ctx, event.Event{Type: event.ChannelOffline, ChannelID: string(ch1.ID)})
		svc.HandleEvent(ctx, event.Event{Type: event.ChannelOffline, ChannelID: string(ch2.ID)})
		svc.HandleEvent(ctx, event.Event{Type: event.ChannelOffline, ChannelID: string(ch3.ID)})
		if ev.count(event.SystemAlert) != 0 {
			t.Fatalf("expected burst buffered before flush, got %d", ev.count(event.SystemAlert))
		}
		svc.FlushAlertBurst(ctx)
		if ev.count(event.SystemAlert) != 1 || ev.count(event.SystemNotificationDesktop) != 1 {
			t.Fatalf("burst digest counts: alert=%d desktop=%d, want 1/1", ev.count(event.SystemAlert), ev.count(event.SystemNotificationDesktop))
		}
		var digestPayload model.NotificationEventPayload
		if err := json.Unmarshal(ev.ofType(event.SystemAlert)[0].Data, &digestPayload); err != nil {
			t.Fatalf("unmarshal digest: %v", err)
		}
		if digestPayload.AlertEventType != model.NotificationAlertEventDigest || digestPayload.ItemCount != 3 || digestPayload.Link != "/admin/alerts" {
			t.Fatalf("unexpected burst digest payload: %+v", digestPayload)
		}

		ev.reset()
		clk.Advance(6 * time.Hour)
		if err := svc.Sweep(ctx); err != nil {
			t.Fatalf("Sweep +6h: %v", err)
		}
		if ev.count(event.SystemAlert) != 1 || ev.count(event.SystemNotificationDesktop) != 1 {
			t.Fatalf("same-tick sweep digest counts: alert=%d desktop=%d, want 1/1", ev.count(event.SystemAlert), ev.count(event.SystemNotificationDesktop))
		}

		acked, err := svc.AckAll(ctx)
		if err != nil || acked != 3 {
			t.Fatalf("AckAll = (%d, %v), want 3", acked, err)
		}
		ev.reset()
		clk.Advance(24 * time.Hour)
		if err := svc.Sweep(ctx); err != nil {
			t.Fatalf("Sweep +30h after AckAll: %v", err)
		}
		if ev.count(event.SystemAlert) != 0 {
			t.Fatalf("AckAll must stop all reminders, got %d", ev.count(event.SystemAlert))
		}
	})
}

func TestSweepReconcilesSourceDeletionDisabledAndMissedRecoveryAndB1Outbox(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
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
		if h, _ := svc.Alerts(ctx); h.ActiveCount != 0 {
			t.Fatalf("alerts after online sweep = %d, want 0", h.ActiveCount)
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
		if h, _ := svc.Alerts(ctx); h.ActiveCount != 0 {
			t.Fatalf("alerts after disabled sweep = %d, want 0", h.ActiveCount)
		}

		wh := model.Webhook{
			ID:       base.NewWebhookID(),
			Name:     "Bark",
			URL:      "https://example.test/hook",
			Secret:   "whsec_dGVzdA==",
			Scope:    mustSQLJSON(t, `{}`),
			Events:   sqltype.StringList{event.SystemAlert},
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
		if h, _ := svc.Alerts(ctx); h.ActiveCount != 1 {
			t.Fatalf("alerts after drop = %d, want 1", h.ActiveCount)
		}
		if _, err := svc.Clear(ctx, "ops:webhook_drop:"+string(wh.ID)); err != nil {
			t.Fatalf("Clear(webhook_drop): %v", err)
		}
		if h, _ := svc.Alerts(ctx); h.ActiveCount != 0 {
			t.Fatalf("alerts after webhook_drop clear = %d, want 0", h.ActiveCount)
		}
		remainingDrops, err := store.WebhookDrops(ctx, wh.ID, true)
		if err != nil || len(remainingDrops) != 0 {
			t.Fatalf("webhook_drop clear must ack drops, remaining=%d (%v)", len(remainingDrops), err)
		}

		chOB := createTestChannel(t, store, "outbox-ch", "slack")
		ob := createTestOutbox(t, store, handle, model.OutboxStatusFailed, []model.OutboxTarget{
			{Position: 0, ChannelID: string(chOB.ID), SessionID: "s1", Status: model.OutboxTargetStatusFailed, Error: "err"},
		})
		svc.HandleEvent(ctx, event.Event{Type: event.OutboxFinished, Data: mustJSON(t, model.OutboxFinished{OutboxID: ob.ID, Status: model.OutboxStatusFailed, AuthorID: "admin"})})
		svc.FlushOutboxWindow(ctx)
		if h, _ := svc.Alerts(ctx); h.ActiveCount != 1 {
			t.Fatalf("alerts after outbox failed = %d, want 1", h.ActiveCount)
		}
		if err := handle.Write().WithContext(ctx).
			Model(&model.OutboxTarget{}).
			Where("outbox_id = ?", ob.ID).
			Update("status", model.OutboxTargetStatusDone).Error; err != nil {
			t.Fatalf("mark outbox target done: %v", err)
		}
		if err := svc.Sweep(ctx); err != nil {
			t.Fatalf("Sweep B-1: %v", err)
		}
		if h, _ := svc.Alerts(ctx); h.ActiveCount != 0 {
			t.Fatalf("B-1 outbox_failed must auto-resolve once no ordinary failed targets remain, got %d", h.ActiveCount)
		}
	})
}

func TestAutomationConsecutiveFailuresIgnoresCanceledAndClearWatermark(t *testing.T) {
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
			clk.Advance(time.Second)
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
		if h, _ := svc.Alerts(ctx); h.ActiveCount != 0 {
			t.Fatalf("after 2 failed + 1 canceled activeCount = %d, want 0", h.ActiveCount)
		}

		r4 := addRun("failed")
		svc.HandleEvent(ctx, event.Event{Type: event.RunFinished, Data: mustJSON(t, model.RunFinished{RunID: r4, AutomationID: string(auto.ID), Status: "failed"})})
		h, _ := svc.Alerts(ctx)
		if h.ActiveCount != 1 || h.Items[0].OccurrenceCount != 3 {
			t.Fatalf("after 3rd failed alerts = %+v, want activeCount=1 occurrence=3", h)
		}

		if _, err := svc.Clear(ctx, h.Items[0].DedupKey); err != nil {
			t.Fatalf("Clear(automation_failures): %v", err)
		}
		if h, _ = svc.Alerts(ctx); h.ActiveCount != 0 {
			t.Fatalf("after clear activeCount = %d, want 0", h.ActiveCount)
		}

		r5 := addRun("failed")
		svc.HandleEvent(ctx, event.Event{Type: event.RunFinished, Data: mustJSON(t, model.RunFinished{RunID: r5, AutomationID: string(auto.ID), Status: "failed"})})
		r6 := addRun("failed")
		svc.HandleEvent(ctx, event.Event{Type: event.RunFinished, Data: mustJSON(t, model.RunFinished{RunID: r6, AutomationID: string(auto.ID), Status: "failed"})})
		if h, _ = svc.Alerts(ctx); h.ActiveCount != 0 {
			t.Fatalf("2 new failures after clear must not re-alert (watermark), got %d", h.ActiveCount)
		}

		r7 := addRun("failed")
		svc.HandleEvent(ctx, event.Event{Type: event.RunFinished, Data: mustJSON(t, model.RunFinished{RunID: r7, AutomationID: string(auto.ID), Status: "failed"})})
		if h, _ = svc.Alerts(ctx); h.ActiveCount != 1 {
			t.Fatalf("3rd new failure after clear must re-alert, got %d", h.ActiveCount)
		}

		ev.reset()
		r8 := addRun("succeeded")
		svc.HandleEvent(ctx, event.Event{Type: event.RunFinished, Data: mustJSON(t, model.RunFinished{RunID: r8, AutomationID: string(auto.ID), Status: "succeeded"})})
		if h, _ = svc.Alerts(ctx); h.ActiveCount != 0 {
			t.Fatalf("after succeeded activeCount = %d, want 0", h.ActiveCount)
		}
		if ev.count(event.SystemNotificationDesktop) != 1 {
			t.Fatalf("desktop notifications after recovery = %d, want 1", ev.count(event.SystemNotificationDesktop))
		}
	})
}

func TestOutboxFailuresR3AndR6AndAckPreservationAndAntiRecursion(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		clk := newFakeClock(time.Date(2027, 1, 2, 8, 0, 0, 0, time.UTC))
		ev := &fakeEvents{}
		svc := notify.New(store, ev, notify.Options{Clock: clk.Now, DisableTimers: true})
		ch := createTestChannel(t, store, "Acme EU (prod)", "slack")

		obUnknown := createTestOutbox(t, store, handle, model.OutboxStatusFailed, []model.OutboxTarget{
			{Position: 0, ChannelID: string(ch.ID), SessionID: "s1", Status: model.OutboxTargetStatusFailed, OutcomeUnknown: true},
			{Position: 1, ChannelID: string(ch.ID), SessionID: "s2", Status: model.OutboxTargetStatusFailed, MessageIDs: sqltype.StringList{"msg_1"}},
		})
		svc.HandleEvent(ctx, event.Event{Type: event.OutboxFinished, Data: mustJSON(t, model.OutboxFinished{OutboxID: obUnknown.ID, Status: model.OutboxStatusFailed, AuthorID: "admin"})})
		svc.FlushOutboxWindow(ctx)
		if h, _ := svc.Alerts(ctx); h.ActiveCount != 0 {
			t.Fatalf("uncertain-only outbox triggered ops alert: activeCount=%d, want 0", h.ActiveCount)
		}

		obPartial := createTestOutbox(t, store, handle, model.OutboxStatusPartial, []model.OutboxTarget{
			{Position: 0, ChannelID: string(ch.ID), SessionID: "s1", Status: model.OutboxTargetStatusDone},
			{Position: 1, ChannelID: string(ch.ID), SessionID: "s2", Status: model.OutboxTargetStatusFailed, Error: "rate limited"},
		})
		svc.HandleEvent(ctx, event.Event{Type: event.OutboxFinished, Data: mustJSON(t, model.OutboxFinished{OutboxID: obPartial.ID, Status: model.OutboxStatusPartial, AuthorID: "admin"})})
		svc.FlushOutboxWindow(ctx)
		h, _ := svc.Alerts(ctx)
		if h.ActiveCount != 1 || h.Items[0].DedupKey != "ops:outbox_failed:"+string(ch.ID) || h.Items[0].FaultDomain != "channel:"+string(ch.ID) {
			t.Fatalf("partial ordinary failure alerts = %+v", h)
		}
		if ev.count(event.SystemNotificationDesktop) != 1 {
			t.Fatalf("desktop count = %d, want 1", ev.count(event.SystemNotificationDesktop))
		}

		clk.Advance(25 * time.Hour)
		_ = svc.Sweep(ctx)
		if ev.count(event.SystemNotificationDesktop) != 1 {
			t.Fatalf("outbox_failed resent on sweep without new failure: %d", ev.count(event.SystemNotificationDesktop))
		}

		obSecond := createTestOutbox(t, store, handle, model.OutboxStatusFailed, []model.OutboxTarget{
			{Position: 0, ChannelID: string(ch.ID), SessionID: "s3", Status: model.OutboxTargetStatusFailed, Error: "forbidden"},
		})
		svc.HandleEvent(ctx, event.Event{Type: event.OutboxFinished, Data: mustJSON(t, model.OutboxFinished{OutboxID: obSecond.ID, Status: model.OutboxStatusFailed, AuthorID: "admin"})})
		svc.FlushOutboxWindow(ctx)
		if ev.count(event.SystemNotificationDesktop) != 2 {
			t.Fatalf("new failure after 24h desktop count = %d, want 2", ev.count(event.SystemNotificationDesktop))
		}
		h, _ = svc.Alerts(ctx)
		if h.Items[0].OccurrenceCount != 2 {
			t.Fatalf("occurrenceCount = %d, want 2", h.Items[0].OccurrenceCount)
		}

		if _, err := svc.Ack(ctx, h.Items[0].DedupKey, true, nil); err != nil {
			t.Fatalf("Ack: %v", err)
		}
		clk.Advance(10 * time.Minute)
		obThird := createTestOutbox(t, store, handle, model.OutboxStatusFailed, []model.OutboxTarget{
			{Position: 0, ChannelID: string(ch.ID), SessionID: "s4", Status: model.OutboxTargetStatusFailed, Error: "forbidden"},
		})
		svc.HandleEvent(ctx, event.Event{Type: event.OutboxFinished, Data: mustJSON(t, model.OutboxFinished{OutboxID: obThird.ID, Status: model.OutboxStatusFailed, AuthorID: "admin"})})
		svc.FlushOutboxWindow(ctx)
		if ev.count(event.SystemNotificationDesktop) != 2 {
			t.Fatalf("new failure within 24h cooldown must not re-notify immediately: %d", ev.count(event.SystemNotificationDesktop))
		}
		h, _ = svc.Alerts(ctx)
		if h.Items[0].AcknowledgedAt != nil || h.Items[0].OccurrenceCount != 3 || h.UnacknowledgedCount != 1 {
			t.Fatalf("newer failure must clear acknowledged_at and increment occurrenceCount: %+v", h.Items[0])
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
		cfg.IM.Enabled = true
		cfg.IM.Primary = &model.NotificationIMTarget{ChannelID: ch1.ID, SessionID: "s_primary"}
		cfg.IM.Fallback = &model.NotificationIMTarget{ChannelID: ch2.ID, SessionID: "s_fallback"}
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

func TestAttentionShortWindowAndBusEventIsolation(t *testing.T) {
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
		if ev.count(event.SystemAttentionReminder) != 1 {
			t.Fatalf("system.attention_reminder count = %d, want 1", ev.count(event.SystemAttentionReminder))
		}
		if ev.count(event.SystemAlert) != 0 {
			t.Fatalf("system.alert leaked for attention: %d, want 0", ev.count(event.SystemAlert))
		}
		var payload model.NotificationEventPayload
		if err := json.Unmarshal(ev.ofType(event.SystemNotificationDesktop)[0].Data, &payload); err != nil {
			t.Fatalf("unmarshal payload: %v", err)
		}
		if !strings.Contains(payload.Title, "2") || payload.ItemCount != 2 || payload.Link != "/attention" {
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
		if ev.count(event.SystemCustomNotification) != 1 || ev.count(event.SystemAlert) != 0 {
			t.Fatalf("custom event counts: custom=%d alert=%d", ev.count(event.SystemCustomNotification), ev.count(event.SystemAlert))
		}
		if h, _ := svc.Alerts(ctx); h.ActiveCount != 0 {
			t.Fatalf("custom send polluted ops alert states: %d", h.ActiveCount)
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

func TestPendingActionAttentionEndToEnd(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		clk := newFakeClock(time.Date(2027, 1, 2, 11, 30, 0, 0, time.UTC))
		ev := &fakeEvents{}
		paSvc := pendingaction.New(store, nil, nil, ev)
		svc := notify.New(store, ev, notify.Options{Clock: clk.Now, DisableTimers: true})

		_, _, err := paSvc.EnqueuePendingAction(ctx, morningtool.PendingActionEnqueueInput{
			RunID:            base.NewRunID(),
			AutomationID:     base.NewTaskID(),
			ToolID:           "exec.start",
			ToolTitle:        "Backlog tool",
			DescriptorDigest: "d0",
			Args:             jsontext.Value(`{"command":"echo old"}`),
			ArgsDigest:       "a0",
		})
		if err != nil {
			t.Fatalf("enqueue backlog: %v", err)
		}
		ev.reset()

		decided, _, err := paSvc.EnqueuePendingAction(ctx, morningtool.PendingActionEnqueueInput{
			RunID:            base.NewRunID(),
			AutomationID:     base.NewTaskID(),
			ToolID:           "exec.start",
			ToolTitle:        "Already decided",
			DescriptorDigest: "d1",
			Args:             jsontext.Value(`{"command":"echo done"}`),
			ArgsDigest:       "a1",
		})
		if err != nil {
			t.Fatalf("enqueue decided: %v", err)
		}
		if _, _, err := store.RejectPendingAction(ctx, db.PendingActionDecisionTxInput{
			ID:           decided.ID,
			DecidedBy:    "admin",
			RejectReason: "no",
			Now:          clk.Now(),
		}); err != nil {
			t.Fatalf("reject decided: %v", err)
		}

		pendingRow, created, err := paSvc.EnqueuePendingAction(ctx, morningtool.PendingActionEnqueueInput{
			RunID:            base.NewRunID(),
			AutomationID:     base.NewTaskID(),
			ToolID:           "webhook.send",
			ToolTitle:        "Send External Alert",
			DescriptorDigest: "d2",
			Args:             jsontext.Value(`{"token":"super-secret-xyz","body":"private"}`),
			ArgsDigest:       "a2",
		})
		if err != nil || !created {
			t.Fatalf("enqueue pending = (%+v, %v, %v)", pendingRow, created, err)
		}

		paEvents := ev.ofType(event.PendingActionUpdated)
		if len(paEvents) != 2 {
			t.Fatalf("captured pending_action.updated events = %d, want 2", len(paEvents))
		}
		ev.reset()

		for _, e := range paEvents {
			svc.HandleEvent(ctx, e)
		}
		svc.FlushAttentionWindow(ctx)

		desktopEvs := ev.ofType(event.SystemNotificationDesktop)
		if len(desktopEvs) != 1 {
			t.Fatalf("desktop events = %d, want 1", len(desktopEvs))
		}
		var payload model.NotificationEventPayload
		if err := json.Unmarshal(desktopEvs[0].Data, &payload); err != nil {
			t.Fatalf("unmarshal payload: %v", err)
		}
		if payload.Link != "/attention" {
			t.Fatalf("link = %q, want /attention", payload.Link)
		}
		if !strings.Contains(payload.Title, "1") || !strings.Contains(payload.Summary, "Send External Alert") {
			t.Fatalf("unexpected payload title/summary: %+v", payload)
		}
		if strings.Contains(payload.Summary, "super-secret-xyz") {
			t.Fatalf("sensitive argument leaked into summary: %q", payload.Summary)
		}
	})
}

func TestExpiredIMCleanupIndependentOfReceiptCapAndRetriesCancel(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		clk := newFakeClock(time.Now().UTC())
		ev := &fakeEvents{}
		chSvc := &fakeChannels{}
		caller := &spyChannelCaller{}
		realOutbox := outbox.New(store, caller, 5*time.Second, ev)

		ch := createTestChannel(t, store, "Ops IM", "slack")
		chSvc.SetOnline(ch.ID, true)
		caller.SetOnline(ch.ID, false)

		svc := notify.New(store, ev, notify.Options{Clock: clk.Now, DisableTimers: true})
		svc.SetChannels(chSvc)
		svc.SetOutbox(realOutbox)

		cfg := model.DefaultNotificationConfig()
		cfg.IM.Enabled = true
		cfg.IM.Primary = &model.NotificationIMTarget{ChannelID: ch.ID, SessionID: "s_ops"}
		chSvc.SetOnline(ch.ID, false)
		if _, err := svc.UpdateConfig(ctx, cfg); err != nil {
			t.Fatalf("UpdateConfig: %v", err)
		}
		chSvc.SetOnline(ch.ID, true)

		res, err := svc.Test(ctx, model.NotificationChannelIM)
		if err != nil || res.Status != model.NotificationStatusPending || res.OutboxID == "" {
			t.Fatalf("IM test = (%+v, %v), want pending", res, err)
		}

		for range model.NotificationMaxDeliveries + 5 {
			if _, err := svc.Test(ctx, model.NotificationChannelDesktop); err != nil {
				t.Fatalf("flood desktop test: %v", err)
			}
		}
		pendingReceipts, err := store.ListPendingNotificationDeliveries(ctx)
		if err != nil || len(pendingReceipts) != 0 {
			t.Fatalf("expected original IM receipt pruned, got %d (%v)", len(pendingReceipts), err)
		}

		clk.Advance(31 * time.Minute)
		if err := svc.Sweep(ctx); err != nil {
			t.Fatalf("Sweep after receipt prune: %v", err)
		}
		task, err := store.OutboxTask(ctx, res.OutboxID)
		if err != nil || task.Status != model.OutboxStatusCanceled {
			t.Fatalf("pruned-receipt expired task = (%+v, %v), want canceled", task, err)
		}

		caller.SetOnline(ch.ID, true)
		claimed, err := store.ClaimOutboxNext(ctx, string(ch.ID))
		if err != nil || claimed != nil {
			t.Fatalf("ClaimOutboxNext after reconnect = (%+v, %v), want nil", claimed, err)
		}
		if caller.sentMsgs != 0 {
			t.Fatalf("sentMsgs = %d, want 0", caller.sentMsgs)
		}

		flaky := &flakyCancelOutbox{inner: realOutbox, failFirst: 1}
		svc.SetOutbox(flaky)
		caller.SetOnline(ch.ID, false)
		res2, err := svc.Test(ctx, model.NotificationChannelIM)
		if err != nil || res2.Status != model.NotificationStatusPending || res2.OutboxID == "" {
			t.Fatalf("IM test 2 = (%+v, %v), want pending", res2, err)
		}

		clk.Advance(31 * time.Minute)
		if err := svc.Sweep(ctx); err != nil {
			t.Fatalf("Sweep +31m: %v", err)
		}
		task2, _ := store.OutboxTask(ctx, res2.OutboxID)
		if task2.Status != model.OutboxStatusPending {
			t.Fatalf("task2 status after failed cancel = %s, want pending", task2.Status)
		}
		page, _ := svc.Deliveries(ctx, "", 5)
		if page.Items[0].Status != model.NotificationStatusPending {
			t.Fatalf("receipt status after failed cancel = %s, want pending", page.Items[0].Status)
		}

		clk.Advance(15 * time.Minute)
		if err := svc.Sweep(ctx); err != nil {
			t.Fatalf("Sweep +46m: %v", err)
		}
		if flaky.cancelCalls != 2 {
			t.Fatalf("cancelCalls = %d, want 2", flaky.cancelCalls)
		}
		task2, _ = store.OutboxTask(ctx, res2.OutboxID)
		if task2.Status != model.OutboxStatusCanceled {
			t.Fatalf("task2 status after retry cancel = %s, want canceled", task2.Status)
		}
		page, _ = svc.Deliveries(ctx, "", 5)
		if page.Items[0].Status != model.NotificationStatusSkipped || page.Items[0].Error != model.NotificationErrorIMExpired {
			t.Fatalf("receipt after retry cancel = %+v, want skipped/im_expired", page.Items[0])
		}
	})
}

func TestCustomSendLongPackageNamesIsolatedDedupAndRateLimit(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		clk := newFakeClock(time.Date(2027, 1, 2, 15, 0, 0, 0, time.UTC))
		ev := &fakeEvents{}
		svc := notify.New(store, ev, notify.Options{Clock: clk.Now, DisableTimers: true})

		callerA := "plugin." + strings.Repeat("x", 41) + "a"
		callerB := "plugin." + strings.Repeat("x", 41) + "b"

		resA, err := svc.SendCustom(ctx, callerA, model.NotificationSendInput{Title: "From A", DedupKey: "ticket"})
		if err != nil || !resA.Sent || resA.Deduped {
			t.Fatalf("callerA first send = (%+v, %v)", resA, err)
		}
		resB, err := svc.SendCustom(ctx, callerB, model.NotificationSendInput{Title: "From B", DedupKey: "ticket"})
		if err != nil || !resB.Sent || resB.Deduped {
			t.Fatalf("callerB first send = (%+v, %v), must not collide with callerA", resB, err)
		}
		if resA.DedupKey == resB.DedupKey {
			t.Fatalf("dedupKeys collided: %q", resA.DedupKey)
		}
		if !strings.HasPrefix(resA.DedupKey, "custom:"+callerA+":") || !strings.HasPrefix(resB.DedupKey, "custom:"+callerB+":") {
			t.Fatalf("full caller prefix not preserved: A=%q B=%q", resA.DedupKey, resB.DedupKey)
		}

		for i := range 9 {
			if _, err := svc.SendCustom(ctx, callerA, model.NotificationSendInput{
				Title:    "Burst A",
				DedupKey: string(rune('a' + i)),
			}); err != nil {
				t.Fatalf("callerA burst %d: %v", i, err)
			}
		}
		if _, err := svc.SendCustom(ctx, callerA, model.NotificationSendInput{Title: "Over A"}); !errors.Is(err, errors.ErrResourceExhausted) {
			t.Fatalf("callerA 11th call = %v, want ErrResourceExhausted", err)
		}
		if resB2, err := svc.SendCustom(ctx, callerB, model.NotificationSendInput{Title: "Still allowed B", DedupKey: "other"}); err != nil || !resB2.Sent {
			t.Fatalf("callerB should have independent rate quota: (%+v, %v)", resB2, err)
		}
	})
}

func TestSkippedSixHourBackoffDoesNotRetryUntilNextWindow(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		clk := newFakeClock(time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC))
		ev := &fakeEvents{}
		chSvc := &fakeChannels{}
		caller := &spyChannelCaller{}
		realOutbox := outbox.New(store, caller, 5*time.Second, ev)

		faultCh := createTestChannel(t, store, "Fault A", "telegram")
		notifyCh := createTestChannel(t, store, "Notify B", "slack")

		svc := notify.New(store, ev, notify.Options{Clock: clk.Now, DisableTimers: true})
		svc.SetChannels(chSvc)
		svc.SetOutbox(realOutbox)

		cfg := model.DefaultNotificationConfig()
		cfg.Desktop.Enabled = false
		cfg.IM.Enabled = true
		cfg.IM.Primary = &model.NotificationIMTarget{ChannelID: notifyCh.ID, SessionID: "s_ops"}
		if _, err := svc.UpdateConfig(ctx, cfg); err != nil {
			t.Fatalf("UpdateConfig: %v", err)
		}

		chSvc.SetOnline(notifyCh.ID, true)
		caller.SetOnline(notifyCh.ID, true)

		svc.HandleEvent(ctx, event.Event{
			Type:      event.ChannelOffline,
			ChannelID: string(faultCh.ID),
			Data:      mustJSON(t, map[string]any{"since": clk.Now()}),
		})
		claimed0, err := store.ClaimOutboxNext(ctx, string(notifyCh.ID))
		if err != nil || claimed0 == nil {
			t.Fatalf("0h ClaimOutboxNext = (%+v, %v), want initial task", claimed0, err)
		}
		claimed0.Status = model.OutboxTargetStatusDone
		claimed0.MessageIDs = sqltype.StringList{"m0"}
		if _, err := store.FinishOutboxTarget(ctx, *claimed0); err != nil {
			t.Fatalf("FinishOutboxTarget 0h: %v", err)
		}
		svc.HandleEvent(ctx, event.Event{
			Type: event.OutboxFinished,
			Data: mustJSON(t, model.OutboxFinished{
				OutboxID:   claimed0.OutboxID,
				Status:     model.OutboxStatusDone,
				AuthorKind: model.OutboxAuthorPrincipal,
				AuthorID:   model.NotificationOutboxAuthorID,
			}),
		})

		page, _ := svc.Deliveries(ctx, "", 20)
		if len(page.Items) != 1 || page.Items[0].Status != model.NotificationStatusSent {
			t.Fatalf("0h deliveries = %+v, want 1 sent", page.Items)
		}

		chSvc.SetOnline(notifyCh.ID, false)
		caller.SetOnline(notifyCh.ID, false)
		clk.Advance(6 * time.Hour)
		if err := svc.Sweep(ctx); err != nil {
			t.Fatalf("Sweep +6h: %v", err)
		}
		page, _ = svc.Deliveries(ctx, "", 20)
		if len(page.Items) != 2 || page.Items[0].Status != model.NotificationStatusSkipped || page.Items[0].Error != model.NotificationErrorIMTargetOffline {
			t.Fatalf("+6h deliveries = %+v, want 2 with newest skipped/im_target_offline", page.Items)
		}

		clk.Advance(15 * time.Minute)
		if err := svc.Sweep(ctx); err != nil {
			t.Fatalf("Sweep +6h15m: %v", err)
		}
		page, _ = svc.Deliveries(ctx, "", 20)
		if len(page.Items) != 2 {
			t.Fatalf("+6h15m deliveries = %d, want 2", len(page.Items))
		}

		clk.Advance(15 * time.Minute)
		if err := svc.Sweep(ctx); err != nil {
			t.Fatalf("Sweep +6h30m: %v", err)
		}
		page, _ = svc.Deliveries(ctx, "", 20)
		if len(page.Items) != 2 {
			t.Fatalf("+6h30m deliveries = %d, want 2", len(page.Items))
		}

		clk.Advance(15 * time.Minute)
		chSvc.SetOnline(notifyCh.ID, true)
		caller.SetOnline(notifyCh.ID, true)
		if err := svc.Sweep(ctx); err != nil {
			t.Fatalf("Sweep +6h45m: %v", err)
		}
		claimedReconnect, err := store.ClaimOutboxNext(ctx, string(notifyCh.ID))
		if err != nil || claimedReconnect != nil {
			t.Fatalf("+6h45m reconnect claimed = (%+v, %v), want nil", claimedReconnect, err)
		}
		page, _ = svc.Deliveries(ctx, "", 20)
		if len(page.Items) != 2 {
			t.Fatalf("+6h45m deliveries = %d, want 2", len(page.Items))
		}

		clk.Advance(23*time.Hour + 15*time.Minute)
		if err := svc.Sweep(ctx); err != nil {
			t.Fatalf("Sweep +30h: %v", err)
		}
		claimed24h, err := store.ClaimOutboxNext(ctx, string(notifyCh.ID))
		if err != nil || claimed24h == nil {
			t.Fatalf("+30h ClaimOutboxNext = (%+v, %v), want 24h reminder task", claimed24h, err)
		}
		page, _ = svc.Deliveries(ctx, "", 20)
		if len(page.Items) != 3 || page.Items[0].Status != model.NotificationStatusPending {
			t.Fatalf("+30h deliveries = %+v, want 3 with newest pending", page.Items)
		}
	})
}

func TestOfflineIMTargetResolvesSavedGroupName(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		chSvc := &fakeChannels{}
		ch := createTestChannel(t, store, "Ops Slack", "slack")
		if err := store.SaveGroup(ctx, model.Group{
			ID:          "g1",
			ChannelID:   ch.ID,
			Name:        "On-call",
			DisplayName: "On-call",
		}, nil); err != nil {
			t.Fatalf("SaveGroup: %v", err)
		}

		svc := notify.New(store, nil, notify.Options{DisableTimers: true})
		svc.SetChannels(chSvc)

		cfg := model.DefaultNotificationConfig()
		cfg.IM.Enabled = true
		cfg.IM.Primary = &model.NotificationIMTarget{ChannelID: ch.ID, SessionID: "g1"}
		view, err := svc.UpdateConfig(ctx, cfg)
		if err != nil {
			t.Fatalf("UpdateConfig: %v", err)
		}
		if view.IMPrimaryInfo == nil || view.IMPrimaryInfo.SessionName != "On-call" {
			t.Fatalf("offline IMPrimaryInfo = %+v, want SessionName=On-call", view.IMPrimaryInfo)
		}
	})
}

func TestOutboxRetryChainAutoResolvesAndNextIndependentFailureAlerts(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		clk := newFakeClock(time.Date(2027, 1, 2, 9, 0, 0, 0, time.UTC))
		ev := &fakeEvents{}
		svc := notify.New(store, ev, notify.Options{Clock: clk.Now, DisableTimers: true})
		ch := createTestChannel(t, store, "Slack Ops", "slack")

		ob1 := createTestOutbox(t, store, handle, model.OutboxStatusFailed, []model.OutboxTarget{
			{Position: 0, ChannelID: string(ch.ID), SessionID: "s1", Status: model.OutboxTargetStatusFailed, Error: "timeout"},
		})
		svc.HandleEvent(ctx, event.Event{Type: event.OutboxFinished, Data: mustJSON(t, model.OutboxFinished{OutboxID: ob1.ID, Status: model.OutboxStatusFailed, AuthorID: "admin"})})
		svc.FlushOutboxWindow(ctx)
		snap, _ := svc.Alerts(ctx)
		if snap.ActiveCount != 1 {
			t.Fatalf("initial activeCount = %d, want 1", snap.ActiveCount)
		}
		if _, err := svc.Ack(ctx, snap.Items[0].DedupKey, true, nil); err != nil {
			t.Fatalf("Ack: %v", err)
		}

		obOther := createTestOutbox(t, store, handle, model.OutboxStatusFailed, []model.OutboxTarget{
			{Position: 0, ChannelID: string(ch.ID), SessionID: "s_other", Status: model.OutboxTargetStatusFailed, Error: "err"},
		})
		retried, created, err := store.RetryOutbox(ctx, ob1.ID)
		if err != nil || !created || retried == nil {
			t.Fatalf("RetryOutbox(ob1) = (%+v, %v, %v)", retried, created, err)
		}
		claimed, err := store.ClaimOutboxNext(ctx, string(ch.ID))
		if err != nil || claimed == nil || claimed.OutboxID != retried.ID {
			t.Fatalf("ClaimOutboxNext = (%+v, %v), want %s", claimed, err, retried.ID)
		}
		claimed.Status = model.OutboxTargetStatusDone
		claimed.MessageIDs = sqltype.StringList{"m_ok"}
		if _, err := store.FinishOutboxTarget(ctx, *claimed); err != nil {
			t.Fatalf("FinishOutboxTarget: %v", err)
		}

		if err := svc.Sweep(ctx); err != nil {
			t.Fatalf("Sweep with sibling unresolved failure: %v", err)
		}
		if snap, _ = svc.Alerts(ctx); snap.ActiveCount != 1 {
			t.Fatalf("sibling unresolved failure must keep alert active, got %d", snap.ActiveCount)
		}

		retriedOther, createdOther, err := store.RetryOutbox(ctx, obOther.ID)
		if err != nil || !createdOther || retriedOther == nil {
			t.Fatalf("RetryOutbox(obOther) = (%+v, %v, %v)", retriedOther, createdOther, err)
		}
		claimedOther, err := store.ClaimOutboxNext(ctx, string(ch.ID))
		if err != nil || claimedOther == nil || claimedOther.OutboxID != retriedOther.ID {
			t.Fatalf("ClaimOutboxNext(other) = (%+v, %v)", claimedOther, err)
		}
		claimedOther.Status = model.OutboxTargetStatusDone
		claimedOther.MessageIDs = sqltype.StringList{"m_ok2"}
		if _, err := store.FinishOutboxTarget(ctx, *claimedOther); err != nil {
			t.Fatalf("FinishOutboxTarget(other): %v", err)
		}

		if err := svc.Sweep(ctx); err != nil {
			t.Fatalf("Sweep after all retries succeeded: %v", err)
		}
		if snap, _ = svc.Alerts(ctx); snap.ActiveCount != 0 {
			t.Fatalf("all retried targets succeeded: activeCount = %d, want 0", snap.ActiveCount)
		}

		ev.reset()
		clk.Advance(time.Minute)
		obNew := createTestOutbox(t, store, handle, model.OutboxStatusFailed, []model.OutboxTarget{
			{Position: 0, ChannelID: string(ch.ID), SessionID: "s_new", Status: model.OutboxTargetStatusFailed, Error: "rate limited"},
		})
		svc.HandleEvent(ctx, event.Event{Type: event.OutboxFinished, Data: mustJSON(t, model.OutboxFinished{OutboxID: obNew.ID, Status: model.OutboxStatusFailed, AuthorID: "admin"})})
		svc.FlushOutboxWindow(ctx)
		snap, _ = svc.Alerts(ctx)
		if snap.ActiveCount != 1 || snap.UnacknowledgedCount != 1 || snap.Items[0].OccurrenceCount != 1 {
			t.Fatalf("new independent failure after retry resolution = %+v, want active=1 unacked=1 occ=1", snap)
		}
		if ev.count(event.SystemAlert) != 1 {
			t.Fatalf("system.alert for new independent failure = %d, want 1", ev.count(event.SystemAlert))
		}
	})
}

func TestOutboxWindowArrivalBoundaryWithClearAndAck(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		clk := newFakeClock(time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC))
		ev := &fakeEvents{}
		svc := notify.New(store, ev, notify.Options{
			Clock:         clk.Now,
			BurstWindow:   15 * time.Second,
			DisableTimers: true,
		})
		ch := createTestChannel(t, store, "Slack A", "slack")

		ob1 := createTestOutbox(t, store, handle, model.OutboxStatusFailed, []model.OutboxTarget{
			{Position: 0, ChannelID: string(ch.ID), SessionID: "s1", Status: model.OutboxTargetStatusFailed, Error: "e1"},
		})
		svc.HandleEvent(ctx, event.Event{Type: event.OutboxFinished, Data: mustJSON(t, model.OutboxFinished{OutboxID: ob1.ID, Status: model.OutboxStatusFailed, AuthorID: "admin"})})
		svc.FlushOutboxWindow(ctx)
		svc.FlushAlertBurst(ctx)
		ev.reset()

		clk.Advance(10 * time.Second)
		ob2 := createTestOutbox(t, store, handle, model.OutboxStatusFailed, []model.OutboxTarget{
			{Position: 0, ChannelID: string(ch.ID), SessionID: "s2", Status: model.OutboxTargetStatusFailed, Error: "e2"},
		})
		svc.HandleEvent(ctx, event.Event{Type: event.OutboxFinished, Data: mustJSON(t, model.OutboxFinished{OutboxID: ob2.ID, Status: model.OutboxStatusFailed, AuthorID: "admin"})})

		clk.Advance(time.Second)
		key := "ops:outbox_failed:" + string(ch.ID)
		if _, err := svc.Clear(ctx, key); err != nil {
			t.Fatalf("Clear: %v", err)
		}

		clk.Advance(29 * time.Second)
		svc.FlushOutboxWindow(ctx)
		clk.Advance(15 * time.Second)
		svc.FlushAlertBurst(ctx)

		if snap, _ := svc.Alerts(ctx); snap.ActiveCount != 0 {
			t.Fatalf("pre-clear buffered failure resurrected alert: activeCount=%d", snap.ActiveCount)
		}
		if ev.count(event.SystemAlert) != 0 {
			t.Fatalf("pre-clear buffered failure emitted system.alert: %d", ev.count(event.SystemAlert))
		}

		clk.Advance(time.Second)
		ob3 := createTestOutbox(t, store, handle, model.OutboxStatusFailed, []model.OutboxTarget{
			{Position: 0, ChannelID: string(ch.ID), SessionID: "s3", Status: model.OutboxTargetStatusFailed, Error: "e3"},
		})
		svc.HandleEvent(ctx, event.Event{Type: event.OutboxFinished, Data: mustJSON(t, model.OutboxFinished{OutboxID: ob3.ID, Status: model.OutboxStatusFailed, AuthorID: "admin"})})
		svc.FlushOutboxWindow(ctx)
		svc.FlushAlertBurst(ctx)
		if snap, _ := svc.Alerts(ctx); snap.ActiveCount != 1 || ev.count(event.SystemAlert) != 1 {
			t.Fatalf("post-clear new failure must alert: alerts=%+v events=%d", snap, ev.count(event.SystemAlert))
		}

		clk.Advance(10 * time.Second)
		ob4 := createTestOutbox(t, store, handle, model.OutboxStatusFailed, []model.OutboxTarget{
			{Position: 0, ChannelID: string(ch.ID), SessionID: "s4", Status: model.OutboxTargetStatusFailed, Error: "e4"},
		})
		svc.HandleEvent(ctx, event.Event{Type: event.OutboxFinished, Data: mustJSON(t, model.OutboxFinished{OutboxID: ob4.ID, Status: model.OutboxStatusFailed, AuthorID: "admin"})})

		clk.Advance(time.Second)
		acked, err := svc.Ack(ctx, key, true, nil)
		if err != nil || acked.AcknowledgedAt == nil {
			t.Fatalf("Ack: (%+v, %v)", acked, err)
		}

		clk.Advance(29 * time.Second)
		svc.FlushOutboxWindow(ctx)
		snap, _ := svc.Alerts(ctx)
		if snap.ActiveCount != 1 || snap.Items[0].OccurrenceCount != 2 || snap.Items[0].AcknowledgedAt != nil {
			t.Fatalf("after flush of newer failure alerts = %+v, want occurrenceCount=2 and acknowledgedAt cleared", snap)
		}
		if snap.Items[0].LastOccurredAt.After(*acked.AcknowledgedAt) {
			t.Fatalf("pre-ack failure stamped lastOccurredAt (%v) after acknowledgedAt (%v)", snap.Items[0].LastOccurredAt, *acked.AcknowledgedAt)
		}
	})
}

func TestOutboxFlushDoesNotOverwriteConcurrentAck(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		clk := newFakeClock(time.Date(2027, 1, 2, 11, 0, 0, 0, time.UTC))
		ev := &fakeEvents{}
		svc := notify.New(store, ev, notify.Options{Clock: clk.Now, DisableTimers: true})
		ch := createTestChannel(t, store, "Slack Race", "slack")

		ob1 := createTestOutbox(t, store, handle, model.OutboxStatusFailed, []model.OutboxTarget{
			{Position: 0, ChannelID: string(ch.ID), SessionID: "s1", Status: model.OutboxTargetStatusFailed, Error: "e1"},
		})
		svc.HandleEvent(ctx, event.Event{Type: event.OutboxFinished, Data: mustJSON(t, model.OutboxFinished{OutboxID: ob1.ID, Status: model.OutboxStatusFailed, AuthorID: "admin"})})
		svc.FlushOutboxWindow(ctx)
		key := "ops:outbox_failed:" + string(ch.ID)

		for i := range 5 {
			if _, err := svc.Ack(ctx, key, false, nil); err != nil {
				t.Fatalf("reset unack %d: %v", i, err)
			}
			clk.Advance(5 * time.Second)
			ob := createTestOutbox(t, store, handle, model.OutboxStatusFailed, []model.OutboxTarget{
				{Position: 0, ChannelID: string(ch.ID), SessionID: "s_race", Status: model.OutboxTargetStatusFailed, Error: "e"},
			})
			svc.HandleEvent(ctx, event.Event{Type: event.OutboxFinished, Data: mustJSON(t, model.OutboxFinished{OutboxID: ob.ID, Status: model.OutboxStatusFailed, AuthorID: "admin"})})

			start := make(chan struct{})
			var wg sync.WaitGroup
			var ackErr error
			wg.Add(2)
			go func() {
				defer wg.Done()
				<-start
				svc.FlushOutboxWindow(ctx)
			}()
			go func() {
				defer wg.Done()
				<-start
				_, ackErr = svc.Ack(ctx, key, true, nil)
			}()
			close(start)
			wg.Wait()
			if ackErr != nil {
				t.Fatalf("concurrent Ack %d: %v", i, ackErr)
			}

			snap, err := svc.Alerts(ctx)
			if err != nil || snap.ActiveCount != 1 || snap.Items[0].OccurrenceCount != i+2 {
				t.Fatalf("iter %d expected occurrenceCount=%d, got (%+v, %v)", i, i+2, snap, err)
			}
		}
	})
}

func TestConcurrentClearAutomationWatermarksPreserved(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		clk := newFakeClock(time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC))
		ev := &fakeEvents{}
		svc := notify.New(store, ev, notify.Options{Clock: clk.Now, DisableTimers: true})

		mkAuto := func(name string) model.Automation {
			auto := model.Automation{
				ID:             base.NewTaskID(),
				Name:           name,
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
				t.Fatalf("CreateAutomation(%s): %v", name, err)
			}
			return auto
		}

		addFailure := func(autoID base.TaskID) {
			clk.Advance(time.Second)
			row, err := store.AdmitImmediate(ctx, model.RunAssignment{
				ID:           base.NewRunID(),
				AutomationID: autoID,
				Lane:         string(autoID),
				Subject:      "admin",
				OriginKind:   model.RunOriginSchedule,
				RunKind:      model.RunKindAutomation,
				Config:       mustSQLJSON(t, `{}`),
			}, nil)
			if err != nil {
				t.Fatalf("AdmitImmediate: %v", err)
			}
			if err := store.SettleAssignment(ctx, row.ID, "failed", "err", clk.Now(), "", true); err != nil {
				t.Fatalf("SettleAssignment: %v", err)
			}
			svc.HandleEvent(ctx, event.Event{
				Type: event.RunFinished,
				Data: mustJSON(t, model.RunFinished{RunID: row.ID, AutomationID: string(autoID), Status: "failed"}),
			})
		}

		autoA := mkAuto("Rule A")
		autoB := mkAuto("Rule B")
		for range 3 {
			addFailure(autoA.ID)
			addFailure(autoB.ID)
		}
		if snap, _ := svc.Alerts(ctx); snap.ActiveCount != 2 {
			t.Fatalf("initial activeCount = %d, want 2", snap.ActiveCount)
		}

		clk.Advance(time.Second)
		start := make(chan struct{})
		errCh := make(chan error, 2)
		var wg sync.WaitGroup
		for _, id := range []base.TaskID{autoA.ID, autoB.ID} {
			wg.Add(1)
			go func(autoID base.TaskID) {
				defer wg.Done()
				<-start
				_, err := svc.Clear(ctx, "ops:automation_failures:"+string(autoID))
				errCh <- err
			}(id)
		}
		close(start)
		wg.Wait()
		close(errCh)
		for err := range errCh {
			if err != nil {
				t.Fatalf("concurrent Clear error: %v", err)
			}
		}

		if snap, _ := svc.Alerts(ctx); snap.ActiveCount != 0 {
			t.Fatalf("activeCount after concurrent clear = %d, want 0", snap.ActiveCount)
		}

		for i := range 2 {
			addFailure(autoA.ID)
			addFailure(autoB.ID)
			if snap, _ := svc.Alerts(ctx); snap.ActiveCount != 0 {
				t.Fatalf("after %d post-clear failures activeCount = %d, want 0", i+1, snap.ActiveCount)
			}
		}

		addFailure(autoA.ID)
		if snap, _ := svc.Alerts(ctx); snap.ActiveCount != 1 {
			t.Fatalf("after 3rd post-clear failure on A activeCount = %d, want 1", snap.ActiveCount)
		}
		addFailure(autoB.ID)
		if snap, _ := svc.Alerts(ctx); snap.ActiveCount != 2 {
			t.Fatalf("after 3rd post-clear failure on B activeCount = %d, want 2", snap.ActiveCount)
		}
	})
}

func TestFastRecoveryInsideBurstWindowEmitsSuppressedSummary(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		clk := newFakeClock(time.Date(2027, 1, 2, 13, 0, 0, 0, time.UTC))
		ev := &fakeEvents{}
		svc := notify.New(store, ev, notify.Options{
			Clock:         clk.Now,
			BurstWindow:   15 * time.Second,
			DisableTimers: true,
		})
		ch := createTestChannel(t, store, "fast-blip-bot", "telegram")

		svc.HandleEvent(ctx, event.Event{Type: event.ChannelOffline, ChannelID: string(ch.ID)})
		clk.Advance(time.Second)
		ob := createTestOutbox(t, store, handle, model.OutboxStatusFailed, []model.OutboxTarget{
			{Position: 0, ChannelID: string(ch.ID), SessionID: "s1", Status: model.OutboxTargetStatusFailed, Error: "offline"},
		})
		svc.HandleEvent(ctx, event.Event{Type: event.OutboxFinished, Data: mustJSON(t, model.OutboxFinished{OutboxID: ob.ID, Status: model.OutboxStatusFailed, AuthorID: "admin"})})

		snap, _ := svc.Alerts(ctx)
		if snap.ActiveCount != 1 || snap.Items[0].SuppressedCount != 1 {
			t.Fatalf("expected suppressedCount=1 before recovery, got %+v", snap)
		}

		clk.Advance(3 * time.Second)
		svc.HandleEvent(ctx, event.Event{
			Type:      event.ChannelStatus,
			ChannelID: string(ch.ID),
			Data:      mustJSON(t, map[string]any{"online": true}),
		})

		clk.Advance(12 * time.Second)
		svc.FlushAlertBurst(ctx)

		alertEvs := ev.ofType(event.SystemAlert)
		if len(alertEvs) != 1 {
			t.Fatalf("system.alert count = %d, want 1 recovery event", len(alertEvs))
		}
		var payload model.NotificationEventPayload
		if err := json.Unmarshal(alertEvs[0].Data, &payload); err != nil {
			t.Fatalf("unmarshal payload: %v", err)
		}
		if !payload.Recovery || payload.SuppressedCount != 1 || payload.Link != "/outbox?status=failed&channelID="+string(ch.ID) {
			t.Fatalf("unexpected fast-recovery payload: %+v", payload)
		}
	})
}

func TestAutomationConsecutiveFailuresUncappedAboveFifty(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		clk := newFakeClock(time.Date(2027, 1, 2, 14, 0, 0, 0, time.UTC))
		ev := &fakeEvents{}
		svc := notify.New(store, ev, notify.Options{Clock: clk.Now, DisableTimers: true})

		auto := model.Automation{
			ID:             base.NewTaskID(),
			Name:           "High Frequency Rule",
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

		addRun := func(status string) {
			clk.Advance(time.Second)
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
			svc.HandleEvent(ctx, event.Event{
				Type: event.RunFinished,
				Data: mustJSON(t, model.RunFinished{RunID: row.ID, AutomationID: string(auto.ID), Status: status}),
			})
		}

		for range 3 {
			addRun("failed")
		}
		key := "ops:automation_failures:" + string(auto.ID)
		if _, err := svc.Ack(ctx, key, true, nil); err != nil {
			t.Fatalf("Ack: %v", err)
		}

		for range 48 {
			addRun("failed")
		}
		snap, _ := svc.Alerts(ctx)
		if snap.ActiveCount != 1 || snap.Items[0].OccurrenceCount != 51 || snap.Items[0].AcknowledgedAt != nil {
			t.Fatalf("after 51 failures alerts = %+v, want occurrenceCount=51 and acknowledgedAt cleared", snap)
		}

		addRun("succeeded")
		if snap, _ = svc.Alerts(ctx); snap.ActiveCount != 0 {
			t.Fatalf("after succeeded activeCount = %d, want 0", snap.ActiveCount)
		}
	})
}

func TestOutboxPendingRetryPreservesAckThroughSweepAndMultiHopRetry(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		clk := newFakeClock(time.Date(2027, 1, 2, 15, 0, 0, 0, time.UTC))
		ev := &fakeEvents{}
		svc := notify.New(store, ev, notify.Options{
			Clock:         clk.Now,
			BurstWindow:   15 * time.Second,
			DisableTimers: true,
		})
		ch := createTestChannel(t, store, "Slack Pending Retry", "slack")

		ob1 := createTestOutbox(t, store, handle, model.OutboxStatusFailed, []model.OutboxTarget{
			{Position: 0, ChannelID: string(ch.ID), SessionID: "s1", Status: model.OutboxTargetStatusFailed, Error: "timeout"},
		})
		svc.HandleEvent(ctx, event.Event{Type: event.OutboxFinished, Data: mustJSON(t, model.OutboxFinished{OutboxID: ob1.ID, Status: model.OutboxStatusFailed, AuthorID: "admin"})})
		svc.FlushOutboxWindow(ctx)
		svc.FlushAlertBurst(ctx)
		key := "ops:outbox_failed:" + string(ch.ID)
		if _, err := svc.Ack(ctx, key, true, nil); err != nil {
			t.Fatalf("Ack: %v", err)
		}
		ev.reset()

		retry1, created, err := store.RetryOutbox(ctx, ob1.ID)
		if err != nil || !created || retry1 == nil {
			t.Fatalf("RetryOutbox(ob1) = (%+v, %v, %v)", retry1, created, err)
		}

		if err := svc.Sweep(ctx); err != nil {
			t.Fatalf("Sweep while retry pending: %v", err)
		}
		snap, err := svc.Alerts(ctx)
		if err != nil || snap.ActiveCount != 1 || snap.UnacknowledgedCount != 0 || snap.Items[0].AcknowledgedAt == nil {
			t.Fatalf("pending retry must preserve alert and ACK, got (%+v, %v)", snap, err)
		}

		claimed1, err := store.ClaimOutboxNext(ctx, string(ch.ID))
		if err != nil || claimed1 == nil || claimed1.OutboxID != retry1.ID {
			t.Fatalf("ClaimOutboxNext(retry1) = (%+v, %v)", claimed1, err)
		}
		claimed1.Status = model.OutboxTargetStatusFailed
		claimed1.Error = "still failing"
		if _, err := store.FinishOutboxTarget(ctx, *claimed1); err != nil {
			t.Fatalf("FinishOutboxTarget(retry1 failed): %v", err)
		}
		clk.Advance(5 * time.Second)
		svc.HandleEvent(ctx, event.Event{Type: event.OutboxFinished, Data: mustJSON(t, model.OutboxFinished{OutboxID: retry1.ID, Status: model.OutboxStatusFailed, AuthorID: "admin"})})
		clk.Advance(30 * time.Second)
		svc.FlushOutboxWindow(ctx)
		clk.Advance(15 * time.Second)
		svc.FlushAlertBurst(ctx)

		snap, _ = svc.Alerts(ctx)
		if snap.ActiveCount != 1 || snap.UnacknowledgedCount != 1 || snap.Items[0].OccurrenceCount != 2 {
			t.Fatalf("failed retry must reopen alert as unseen with occurrenceCount=2, got %+v", snap)
		}
		if ev.count(event.SystemAlert) != 0 {
			t.Fatalf("failed retry within 24h cooldown re-notified: system.alert=%d, want 0", ev.count(event.SystemAlert))
		}

		retry2, created2, err := store.RetryOutbox(ctx, retry1.ID)
		if err != nil || !created2 || retry2 == nil {
			t.Fatalf("RetryOutbox(retry1) = (%+v, %v, %v)", retry2, created2, err)
		}
		claimed2, err := store.ClaimOutboxNext(ctx, string(ch.ID))
		if err != nil || claimed2 == nil || claimed2.OutboxID != retry2.ID {
			t.Fatalf("ClaimOutboxNext(retry2) = (%+v, %v)", claimed2, err)
		}
		claimed2.Status = model.OutboxTargetStatusDone
		claimed2.MessageIDs = sqltype.StringList{"m_ok_hop2"}
		if _, err := store.FinishOutboxTarget(ctx, *claimed2); err != nil {
			t.Fatalf("FinishOutboxTarget(retry2 done): %v", err)
		}

		if err := svc.Sweep(ctx); err != nil {
			t.Fatalf("Sweep after multi-hop retry done: %v", err)
		}
		if snap, _ = svc.Alerts(ctx); snap.ActiveCount != 0 {
			t.Fatalf("multi-hop retry done must auto-resolve alert, got activeCount=%d", snap.ActiveCount)
		}
	})
}

func TestOutboxConcurrentFlushAndClearDoesNotResurrectAlert(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		clk := newFakeClock(time.Date(2027, 1, 2, 0, 1, 0, 0, time.UTC))
		ev := &fakeEvents{}
		svc := notify.New(store, ev, notify.Options{
			Clock:         clk.Now,
			BurstWindow:   15 * time.Second,
			DisableTimers: true,
		})
		ch := createTestChannel(t, store, "Slack Flush Clear", "slack")
		key := "ops:outbox_failed:" + string(ch.ID)

		for range 5 {
			ob1 := createTestOutbox(t, store, handle, model.OutboxStatusFailed, []model.OutboxTarget{
				{Position: 0, ChannelID: string(ch.ID), SessionID: "s1", Status: model.OutboxTargetStatusFailed, Error: "e1"},
			})
			svc.HandleEvent(ctx, event.Event{Type: event.OutboxFinished, Data: mustJSON(t, model.OutboxFinished{OutboxID: ob1.ID, Status: model.OutboxStatusFailed, AuthorID: "admin"})})
			clk.Advance(30 * time.Second)
			svc.FlushOutboxWindow(ctx)
			clk.Advance(15 * time.Second)
			svc.FlushAlertBurst(ctx)
			ev.reset()

			ob2 := createTestOutbox(t, store, handle, model.OutboxStatusFailed, []model.OutboxTarget{
				{Position: 0, ChannelID: string(ch.ID), SessionID: "s2", Status: model.OutboxTargetStatusFailed, Error: "e2"},
			})
			svc.HandleEvent(ctx, event.Event{Type: event.OutboxFinished, Data: mustJSON(t, model.OutboxFinished{OutboxID: ob2.ID, Status: model.OutboxStatusFailed, AuthorID: "admin"})})

			clk.Advance(30 * time.Second)
			start := make(chan struct{})
			var wg sync.WaitGroup
			var clearErr error
			wg.Add(2)
			go func() {
				defer wg.Done()
				<-start
				svc.FlushOutboxWindow(ctx)
			}()
			go func() {
				defer wg.Done()
				<-start
				clk.Advance(time.Second)
				_, clearErr = svc.Clear(ctx, key)
			}()
			close(start)
			wg.Wait()
			if clearErr != nil {
				t.Fatalf("concurrent Clear error: %v", clearErr)
			}

			clk.Advance(15 * time.Second)
			svc.FlushAlertBurst(ctx)

			if snap, _ := svc.Alerts(ctx); snap.ActiveCount != 0 {
				t.Fatalf("concurrent flush + clear resurrected alert: activeCount=%d", snap.ActiveCount)
			}
			if ev.count(event.SystemAlert) != 0 {
				t.Fatalf("concurrent flush + clear emitted stale alert: count=%d", ev.count(event.SystemAlert))
			}

			clk.Advance(2 * time.Second)
		}
	})
}

func TestOutboxQuickMultiHopRetrySweepBeforeFlushWindow(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		t0 := time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC)
		clk := newFakeClock(t0)
		ev := &fakeEvents{}
		svc := notify.New(store, ev, notify.Options{
			Clock:         clk.Now,
			BurstWindow:   15 * time.Second,
			DisableTimers: true,
		})
		ch := createTestChannel(t, store, "Slack Quick Chain", "slack")
		key := "ops:outbox_failed:" + string(ch.ID)

		ob1 := createTestOutbox(t, store, handle, model.OutboxStatusFailed, []model.OutboxTarget{
			{Position: 0, ChannelID: string(ch.ID), SessionID: "s1", Status: model.OutboxTargetStatusFailed, Error: "timeout"},
		})
		svc.HandleEvent(ctx, event.Event{Type: event.OutboxFinished, Data: mustJSON(t, model.OutboxFinished{OutboxID: ob1.ID, Status: model.OutboxStatusFailed, AuthorID: "admin"})})
		clk.Advance(30 * time.Second)
		svc.FlushOutboxWindow(ctx)
		clk.Advance(15 * time.Second)
		svc.FlushAlertBurst(ctx)
		if _, err := svc.Ack(ctx, key, true, nil); err != nil {
			t.Fatalf("Ack at 00:00:45: %v", err)
		}
		ev.reset()

		clk.Advance(14*time.Minute + 5*time.Second)
		retry1, created1, err := store.RetryOutbox(ctx, ob1.ID)
		if err != nil || !created1 || retry1 == nil {
			t.Fatalf("RetryOutbox(ob1): (%+v, %v, %v)", retry1, created1, err)
		}
		claimed1, err := store.ClaimOutboxNext(ctx, string(ch.ID))
		if err != nil || claimed1 == nil || claimed1.OutboxID != retry1.ID {
			t.Fatalf("ClaimOutboxNext(retry1): (%+v, %v)", claimed1, err)
		}
		claimed1.Status = model.OutboxTargetStatusFailed
		claimed1.Error = "retry1 failed"
		if _, err := store.FinishOutboxTarget(ctx, *claimed1); err != nil {
			t.Fatalf("FinishOutboxTarget(retry1): %v", err)
		}
		svc.HandleEvent(ctx, event.Event{Type: event.OutboxFinished, Data: mustJSON(t, model.OutboxFinished{OutboxID: retry1.ID, Status: model.OutboxStatusFailed, AuthorID: "admin"})})

		clk.Advance(6 * time.Second)
		retry2, created2, err := store.RetryOutbox(ctx, retry1.ID)
		if err != nil || !created2 || retry2 == nil {
			t.Fatalf("RetryOutbox(retry1): (%+v, %v, %v)", retry2, created2, err)
		}
		claimed2, err := store.ClaimOutboxNext(ctx, string(ch.ID))
		if err != nil || claimed2 == nil || claimed2.OutboxID != retry2.ID {
			t.Fatalf("ClaimOutboxNext(retry2): (%+v, %v)", claimed2, err)
		}
		claimed2.Status = model.OutboxTargetStatusDone
		claimed2.MessageIDs = sqltype.StringList{"m_ok_quick"}
		if _, err := store.FinishOutboxTarget(ctx, *claimed2); err != nil {
			t.Fatalf("FinishOutboxTarget(retry2): %v", err)
		}

		clk.Advance(4 * time.Second)
		if err := svc.Sweep(ctx); err != nil {
			t.Fatalf("Sweep at 00:15:00: %v", err)
		}
		if snap, _ := svc.Alerts(ctx); snap.ActiveCount != 0 {
			t.Fatalf("Sweep at 00:15:00 activeCount = %d, want 0", snap.ActiveCount)
		}

		clk.Advance(20 * time.Second)
		svc.FlushOutboxWindow(ctx)
		clk.Advance(15 * time.Second)
		svc.FlushAlertBurst(ctx)

		if snap, _ := svc.Alerts(ctx); snap.ActiveCount != 0 {
			t.Fatalf("00:15:35 stale batch resurrected alert: activeCount=%d (%+v)", snap.ActiveCount, snap)
		}
		if ev.count(event.SystemAlert) != 0 {
			t.Fatalf("00:15:35 stale batch emitted system.alert: %d, want 0", ev.count(event.SystemAlert))
		}

		clk.Advance(5 * time.Second)
		obFast := createTestOutbox(t, store, handle, model.OutboxStatusFailed, []model.OutboxTarget{
			{Position: 0, ChannelID: string(ch.ID), SessionID: "s_fast", Status: model.OutboxTargetStatusFailed, Error: "blip"},
		})
		svc.HandleEvent(ctx, event.Event{Type: event.OutboxFinished, Data: mustJSON(t, model.OutboxFinished{OutboxID: obFast.ID, Status: model.OutboxStatusFailed, AuthorID: "admin"})})
		obFastRetry, _, err := store.RetryOutbox(ctx, obFast.ID)
		if err != nil || obFastRetry == nil {
			t.Fatalf("RetryOutbox(obFast): (%+v, %v)", obFastRetry, err)
		}
		claimedFast, err := store.ClaimOutboxNext(ctx, string(ch.ID))
		if err != nil || claimedFast == nil {
			t.Fatalf("ClaimOutboxNext(obFast): (%+v, %v)", claimedFast, err)
		}
		claimedFast.Status = model.OutboxTargetStatusDone
		claimedFast.MessageIDs = sqltype.StringList{"m_fast"}
		if _, err := store.FinishOutboxTarget(ctx, *claimedFast); err != nil {
			t.Fatalf("FinishOutboxTarget(obFast): %v", err)
		}
		clk.Advance(30 * time.Second)
		svc.FlushOutboxWindow(ctx)
		clk.Advance(15 * time.Second)
		svc.FlushAlertBurst(ctx)
		if snap, _ := svc.Alerts(ctx); snap.ActiveCount != 0 || ev.count(event.SystemAlert) != 0 {
			t.Fatalf("resolved within 30s without Sweep must not alert: snap=%+v alerts=%d", snap, ev.count(event.SystemAlert))
		}

		clk.Advance(5 * time.Second)
		obNew := createTestOutbox(t, store, handle, model.OutboxStatusFailed, []model.OutboxTarget{
			{Position: 0, ChannelID: string(ch.ID), SessionID: "s_new", Status: model.OutboxTargetStatusFailed, Error: "real failure"},
		})
		svc.HandleEvent(ctx, event.Event{Type: event.OutboxFinished, Data: mustJSON(t, model.OutboxFinished{OutboxID: obNew.ID, Status: model.OutboxStatusFailed, AuthorID: "admin"})})
		clk.Advance(30 * time.Second)
		svc.FlushOutboxWindow(ctx)
		clk.Advance(15 * time.Second)
		svc.FlushAlertBurst(ctx)
		snap, _ := svc.Alerts(ctx)
		if snap.ActiveCount != 1 || snap.UnacknowledgedCount != 1 || snap.Items[0].OccurrenceCount != 1 || ev.count(event.SystemAlert) != 1 {
			t.Fatalf("new genuine failure after quick chain resolution must alert: snap=%+v events=%d", snap, ev.count(event.SystemAlert))
		}
	})
}

func TestDeliveriesEnrichChannelType(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		clk := newFakeClock(time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC))
		ev := &fakeEvents{}
		tgCh := createTestChannel(t, store, "acme_support_bot", "telegram")
		slackCh := createTestChannel(t, store, "Acme EU", "slack")

		svc := notify.New(store, ev, notify.Options{Clock: clk.Now, DisableTimers: true})

		if _, err := svc.Test(ctx, model.NotificationChannelDesktop); err != nil {
			t.Fatalf("Test desktop: %v", err)
		}

		clk.Advance(time.Second)
		svc.HandleEvent(ctx, event.Event{
			Type:      event.ChannelOffline,
			ChannelID: string(tgCh.ID),
			Data:      mustJSON(t, map[string]any{"since": clk.Now()}),
		})
		svc.FlushAlertBurst(ctx)

		clk.Advance(time.Minute)
		svc.HandleEvent(ctx, event.Event{
			Type:      event.ChannelStatus,
			ChannelID: string(tgCh.ID),
			Data:      mustJSON(t, map[string]any{"online": true}),
		})

		clk.Advance(time.Minute)
		ob := createTestOutbox(t, store, handle, model.OutboxStatusFailed, []model.OutboxTarget{
			{Position: 0, ChannelID: string(slackCh.ID), SessionID: "s_1", Status: model.OutboxTargetStatusFailed, Error: "rate limit"},
		})
		svc.HandleEvent(ctx, event.Event{
			Type: event.OutboxFinished,
			Data: mustJSON(t, model.OutboxFinished{OutboxID: ob.ID, Status: model.OutboxStatusFailed, AuthorID: "admin"}),
		})
		svc.FlushOutboxWindow(ctx)
		svc.FlushAlertBurst(ctx)

		page, err := svc.Deliveries(ctx, "", 20)
		if err != nil {
			t.Fatalf("Deliveries: %v", err)
		}
		var sawOfflineTriggered, sawOfflineResolved, sawOutboxFailed, sawTest bool
		for _, item := range page.Items {
			switch {
			case item.Kind == model.NotificationKindChannelOffline && item.AlertEventType == model.NotificationAlertEventTriggered:
				sawOfflineTriggered = true
				if item.ChannelType != "telegram" {
					t.Errorf("channel_offline triggered ChannelType = %q, want telegram", item.ChannelType)
				}
			case item.Kind == model.NotificationKindChannelOffline && item.AlertEventType == model.NotificationAlertEventResolved:
				sawOfflineResolved = true
				if item.ChannelType != "telegram" {
					t.Errorf("channel_offline resolved ChannelType = %q, want telegram", item.ChannelType)
				}
			case item.Kind == model.NotificationKindOutboxFailed:
				sawOutboxFailed = true
				if item.ChannelType != "slack" {
					t.Errorf("single-channel outbox_failed ChannelType = %q, want slack", item.ChannelType)
				}
			case item.Category == model.NotificationCategoryTest:
				sawTest = true
				if item.ChannelType != "" {
					t.Errorf("test delivery ChannelType = %q, want empty", item.ChannelType)
				}
			}
		}
		if !sawOfflineTriggered || !sawOfflineResolved || !sawOutboxFailed || !sawTest {
			t.Fatalf("missing expected deliveries: triggered=%v resolved=%v outbox=%v test=%v (items=%+v)",
				sawOfflineTriggered, sawOfflineResolved, sawOutboxFailed, sawTest, page.Items)
		}
	})
}
