package task

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/vibeidle/morning/internal/base/channelclient"
	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	adminservice "github.com/vibeidle/morning/internal/morning/service/admin"
	apikeyservice "github.com/vibeidle/morning/internal/morning/service/apikey"
	channelservice "github.com/vibeidle/morning/internal/morning/service/channel"
	eventservice "github.com/vibeidle/morning/internal/morning/service/events"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// admissionSource uses the real Channel discovery/call transport for assignment reads.
type admissionSource struct{ messages []channelclient.MessageResp }

func (admissionSource) Info(context.Context) (model.Channel, error) {
	return model.Channel{ChannelType: "test", AccountID: "admission-source", SelfID: "self"}, nil
}
func (s admissionSource) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	name, q := channeltest.Call(r)
	var data any
	switch name {
	case channelclient.ToolMessageGet:
		for _, m := range s.messages {
			if m.ID == q.Get("messageID") && m.SessionID == q.Get("sessionID") {
				data = m
				break
			}
		}
		if data == nil {
			w.WriteHeader(404)
			fmt.Fprint(w, `{"code":"common.not_found"}`)
			return
		}
	case channelclient.ToolSessionGet:
		data = channelclient.SessionResp{ID: q.Get("sessionID"), Name: "Fixture"}
	case channelclient.ToolMessageList:
		data = channelclient.MessagePage{Items: []channelclient.MessageResp{}}
	default:
		w.WriteHeader(404)
		fmt.Fprint(w, `{"code":"channel.tool_not_found"}`)
		return
	}
	raw, err := json.Marshal(struct {
		Code string `json:"code"`
		Data any    `json:"data"`
	}{Code: "ok", Data: data})
	if err != nil {
		http.Error(w, "encoding failed", 500)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(raw)
}

type messageDelivery struct {
	id       base.ChannelID
	store    *db.Store
	channels *channelservice.Service
	hub      *eventservice.Hub
}

func newMessageDelivery(t *testing.T, store *db.Store, messages ...channelclient.MessageResp) messageDelivery {
	t.Helper()
	return newDelivery(t, store, admissionSource{messages: messages})
}

// newDelivery connects source through the real Channel transport with durable admission enabled.
func newDelivery(t *testing.T, store *db.Store, source channeltest.InfoReader) messageDelivery {
	t.Helper()
	hub, err := eventservice.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := hub.Close(); err != nil {
			t.Error(err)
		}
	})
	hub.SetAdmission(store, channelservice.MessageValue)
	channels, err := channelservice.New(4, channelservice.ToolConfig{Timeout: time.Second, TimeoutMax: time.Minute, RetentionDays: 7, RetentionCount: 1000}, store, nil, hub)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := channels.Close(); err != nil {
			t.Error(err)
		}
	})
	channeltest.Connect(t, channels, source, nil)
	list, err := channels.ListChannels(t.Context(), model.Page{})
	if err != nil || len(list) != 1 {
		t.Fatal(list, err)
	}
	return messageDelivery{id: list[0].ID, store: store, channels: channels, hub: hub}
}

func sourceMessages(ids ...string) []channelclient.MessageResp {
	messages := make([]channelclient.MessageResp, len(ids))
	for index, id := range ids {
		messages[index] = channelclient.MessageResp{ID: id, SessionID: "room", SenderID: "alice", Type: "text", Content: id, Time: time.Date(2026, 10, 21, 9, index, 0, 0, time.UTC)}
	}
	return messages
}

func (d messageDelivery) listen(t *testing.T, service *Service) {
	t.Helper()
	if err := service.Listen(t.Context(), d.hub); err != nil {
		t.Fatal(err)
	}
}

func (d messageDelivery) report(ctx context.Context, data jsontext.Value) error {
	return d.channels.WithSession(ctx, d.id, "fixture", func(bound context.Context, channel model.Channel) error {
		result, err := d.channels.ReportEvent(bound, base.ChannelEvent{ChannelType: channel.ChannelType, AccountID: channel.AccountID, Type: "message.created", Data: data})
		if err == nil && result != event.Accepted {
			return fmt.Errorf("delivery was not accepted: %s", result)
		}
		return err
	})
}

func (d messageDelivery) outcomes(ctx context.Context, sequence int64) ([]model.EventExecution, error) {
	rows, err := d.store.EventExecutionResults(ctx, d.id, sequence)
	if err != nil || len(rows) > 0 {
		return rows, err
	}
	floor, consumerSeq, err := d.store.EventDiagnosticState(ctx, "tasks")
	if err != nil {
		return nil, err
	}
	emptyAttempts, _ := sqltype.EncodeJSON([]model.EventAttempt{})
	if floor > 0 && sequence <= floor {
		return []model.EventExecution{{Sequence: sequence, ChannelID: d.id, Status: "retention_gap", Reason: "event_pruned_below_retention_floor", Attempts: emptyAttempts}}, nil
	}
	if consumerSeq >= sequence {
		return []model.EventExecution{{Sequence: sequence, ChannelID: d.id, Status: "not_recorded", Reason: "not_matched_or_not_evaluated", Attempts: emptyAttempts}}, nil
	}
	return nil, nil
}

func (d messageDelivery) deliver(t *testing.T, body any) int64 {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.report(t.Context(), data); err != nil {
		t.Fatal(err)
	}
	rows, err := d.store.ListEventAdmissions(t.Context(), d.id, model.Page{Before: database.KeyPageEnd, Limit: 1})
	if err != nil || len(rows) != 1 {
		t.Fatalf("missing committed reference: %+v, %v", rows, err)
	}
	return rows[0].Sequence
}

func (d messageDelivery) waitOutcome(t *testing.T, sequence int64, statuses ...string) model.EventExecution {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		rows, err := d.outcomes(ctx, sequence)
		if err != nil || len(rows) > 1 {
			t.Fatalf("sequence %d outcomes = %+v, %v", sequence, rows, err)
		}
		last := "unassigned"
		if len(rows) == 1 {
			if slices.Contains(statuses, rows[0].Status) {
				return rows[0]
			}
			last = fmt.Sprintf("%s: %s (%s)", rows[0].MessageID, rows[0].Status, rows[0].Reason)
		}
		select {
		case <-ctx.Done():
			t.Fatalf("sequence %d: %s, want %v", sequence, last, statuses)
		case <-tick.C:
		}
	}
}

func requireMessageRun(t *testing.T, service *Service, automationID base.TaskID, channelID base.ChannelID, message channelclient.MessageResp) base.RunID {
	t.Helper()
	var found base.RunID
	for _, run := range messageRuns(t, service, automationID) {
		trigger := runConfig(t, service, run).TriggerMessage
		if trigger == nil || trigger.ChannelID != channelID || trigger.SessionID != message.SessionID || trigger.ID != message.ID {
			continue
		}
		if found != "" || run.Status != "succeeded" {
			t.Fatalf("%s/%s: expected one successful Run, got %s (%s), previous %s", message.SessionID, message.ID, run.ID, run.Status, found)
		}
		found = run.ID
	}
	if found == "" {
		t.Fatalf("%s/%s: no successful Run with this frozen trigger", message.SessionID, message.ID)
	}
	return found
}

func TestCommittedAppendWithoutWakeRecoversExactlyOnce(t *testing.T) {
	t.Parallel()
	dbtest.RunEmpty(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		messages := sourceMessages("committed", "m2", "offline")
		messages[0].Content = "frozen source"
		delivery := newMessageDelivery(t, store, messages...)
		row := windowAutomation(t, store, delivery.id, 0)
		function := &fixtureFunctions{}
		publisher := &recordingPublisher{recorded: make(chan event.Event, 32)}
		waitFinished := func(runID base.RunID, messageID string) {
			t.Helper()
			deadline := time.After(3 * time.Second)
			for {
				select {
				case notice := <-publisher.recorded:
					if notice.Type == event.EventOutcomeUpdated {
						continue
					}
					var finished model.RunFinished
					if err := json.Unmarshal(notice.Data, &finished); err != nil {
						t.Fatal(err)
					}
					if notice.Type != event.RunFinished || finished.RunID != runID || finished.Origin.MessageID != messageID || finished.Status != "succeeded" {
						t.Fatalf("wrong terminal notification for %s (%s): %+v", messageID, runID, finished)
					}
					return
				case <-deadline:
					t.Fatalf("no run.finished notification for %s (%s)", messageID, runID)
				}
			}
		}
		first := windowFixture(t, h, store, delivery.channels, function, publisher)
		delivery.listen(t, first)
		first.Close()
		sequence := delivery.deliver(t, messages[0])
		rows, err := store.EventExecutionResults(t.Context(), delivery.id, sequence)
		if err != nil || len(rows) != 0 {
			t.Fatalf("shutdown listener assigned the new reference: %+v, %v", rows, err)
		}
		restarted := windowFixture(t, h, db.New(h), delivery.channels, function, publisher)
		delivery.listen(t, restarted)
		outcome := delivery.waitOutcome(t, sequence, "succeeded")
		frozen, err := outcome.Input.Decode[model.MessageInput]()
		if err != nil || frozen.ID != "committed" || frozen.Content != "frozen source" || function.calls.Load() != 1 {
			t.Fatalf("missed wake: input=%+v, invocations=%d, err=%v", frozen, function.calls.Load(), err)
		}
		waitFinished(requireMessageRun(t, restarted, row.ID, delivery.id, messages[0]), messages[0].ID)
		fresh := delivery.waitOutcome(t, delivery.deliver(t, messages[1]), "succeeded")
		if fresh.MessageID != "m2" || function.calls.Load() != 2 || len(messageRuns(t, restarted, row.ID)) != 2 {
			t.Fatalf("fresh delivery lost, duplicated, or backfilled offline history: %+v, invocations=%d", fresh, function.calls.Load())
		}
		waitFinished(requireMessageRun(t, restarted, row.ID, delivery.id, messages[1]), messages[1].ID)
		runFinishedCount := 0
		for _, notice := range publisher.published() {
			if notice.Type == event.RunFinished {
				runFinishedCount++
			}
		}
		if runFinishedCount != 2 {
			t.Fatalf("expected two run.finished notifications, got %d", runFinishedCount)
		}
	})
}

func TestQueuedEventRechecksRealChannelGrant(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		messages := sourceMessages("m1", "m2")
		delivery := newMessageDelivery(t, store, messages...)
		keys := apikeyservice.New(store)
		accounts, err := adminservice.New(ctx, store, nil, keys, "", "")
		if err != nil {
			t.Fatal(err)
		}
		key, err := keys.Create(ctx, &model.APIKey{Name: "automation owner", Admin: true})
		if err != nil {
			t.Fatal(err)
		}
		function := blockingFunction()
		service := windowFixture(t, h, store, delivery.channels, function, nil)
		service.accounts = accounts
		row, err := service.Create(ctx, string(key.ID), model.AutomationChanges{Name: new("Message grant"), Trigger: new("message"), SessionRules: new([]model.SessionRules{{ChannelID: delivery.id, SessionIDs: []string{"room"}}}), Action: testFunctionAction()})
		if err != nil {
			t.Fatal(err)
		}
		delivery.listen(t, service)
		release := sync.OnceFunc(func() { close(function.release) })
		defer release()
		first := delivery.deliver(t, messages[0])
		select {
		case <-function.reached:
		case <-time.After(3 * time.Second):
			t.Fatal("allowed invocation did not reach the function")
		}
		second := delivery.deliver(t, messages[1])
		delivery.waitOutcome(t, second, "queued")
		key.Admin = false
		key.ChannelPermissions, err = sqltype.EncodeJSON([]base.ChannelPermission{{ChannelID: string(delivery.id)}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := keys.Update(ctx, key); err != nil {
			t.Fatal(err)
		}
		principal, err := accounts.Get(ctx, string(key.ID))
		if err != nil {
			t.Fatal(err)
		}
		if principal.IsAdmin() || !principal.CanReadChannel(string(delivery.id)) {
			t.Fatalf("Channel reader before revocation: %+v", principal)
		}
		if rows, err := store.ListEventAdmissions(ctx, delivery.id, model.Page{}); err != nil || len(rows) != 2 || rows[0].Sequence != first || rows[1].Sequence != second {
			t.Fatalf("event admissions: %+v %v", rows, err)
		}
		key.ChannelPermissions, err = sqltype.EncodeJSON([]base.ChannelPermission{})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := keys.Update(ctx, key); err != nil {
			t.Fatal(err)
		}
		release()
		delivery.waitOutcome(t, first, "succeeded")
		failed := delivery.waitOutcome(t, second, "failed")
		if failed.MessageID != "m2" || function.calls.Load() != 1 || len(messageRuns(t, service, row.ID)) != 1 {
			t.Fatalf("revoked queued invocation: %+v, invocations=%d", failed, function.calls.Load())
		}
		principal, err = accounts.Get(ctx, string(key.ID))
		if err != nil {
			t.Fatal(err)
		}
		if principal.CanReadChannel(string(delivery.id)) {
			t.Fatalf("revoked key still reads channel: %+v", principal)
		}
	})
}

func TestStartedUnknownEventIsNotInvokedOnRestart(t *testing.T) {
	t.Parallel()
	dbtest.RunEmpty(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		lost := make(chan struct{})
		var injected atomic.Bool
		const hook = "lose_terminal_event_receipt"
		if err := h.Write().Callback().Update().After("gorm:update").Register(hook, func(tx *gorm.DB) {
			if fields, ok := tx.Statement.Dest.(map[string]any); ok && tx.Statement.Table == "event_executions" && fields["status"] == "succeeded" && injected.CompareAndSwap(false, true) {
				tx.AddError(errors.ErrUnavailable)
				close(lost)
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := h.Write().Callback().Update().Remove(hook); err != nil {
				t.Error(err)
			}
		})
		messages := sourceMessages("m1", "m2")
		delivery := newMessageDelivery(t, store, messages...)
		windowAutomation(t, store, delivery.id, 0)
		function := &fixtureFunctions{}
		first := windowFixture(t, h, store, delivery.channels, function, nil)
		delivery.listen(t, first)
		sequence := delivery.deliver(t, messages[0])
		select {
		case <-lost:
		case <-time.After(3 * time.Second):
			t.Fatal("invocation did not reach the terminal receipt write")
		}
		first.Close()
		started := delivery.waitOutcome(t, sequence, "running")
		attempts, err := started.Attempts.Decode[[]model.EventAttempt]()
		if err != nil || len(attempts) != 1 || attempts[0].StartedAt.IsZero() || !attempts[0].FinishedAt.IsZero() || attempts[0].Outcome != "" || function.calls.Load() != 1 {
			t.Fatalf("missing unknown-result precondition: %+v, invocations=%d, %v", attempts, function.calls.Load(), err)
		}
		restarted := windowFixture(t, h, db.New(h), delivery.channels, function, nil)
		delivery.listen(t, restarted)
		interrupted := delivery.waitOutcome(t, sequence, "interrupted")
		if interrupted.MessageID != "m1" || interrupted.Reason != "unknown_outcome" || function.calls.Load() != 1 {
			t.Fatalf("unknown side effect replayed: %+v, invocations=%d", interrupted, function.calls.Load())
		}
		fresh := delivery.waitOutcome(t, delivery.deliver(t, messages[1]), "succeeded")
		if fresh.MessageID != "m2" || function.calls.Load() != 2 {
			t.Fatalf("new input after interruption: %+v, invocations=%d", fresh, function.calls.Load())
		}
	})
}

func TestFiveAdmissionsCoalesceWithoutBlockingOtherSession(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		messages := sourceMessages("x0", "x1", "x2", "x3", "x4", "x5", "y0", "y1")
		messages[6].SessionID, messages[7].SessionID = "other", "other"
		delivery := newMessageDelivery(t, store, messages...)
		generator := blockingFunction()
		service := windowFixture(t, h, store, delivery.channels, generator, nil)
		row := windowAutomation(t, store, delivery.id, 0)
		rules, err := sqltype.EncodeJSON([]model.SessionRules{{ChannelID: delivery.id}})
		if err != nil {
			t.Fatal(err)
		}
		if err := store.UpdateAutomation(ctx, row.ID, map[string]any{"session_rules": rules}); err != nil {
			t.Fatal(err)
		}
		delivery.listen(t, service)
		release := sync.OnceFunc(func() { close(generator.release) })
		defer release()
		first := delivery.deliver(t, messages[0])
		select {
		case <-generator.reached:
		case <-time.After(3 * time.Second):
			t.Fatal("x0 did not reach the function")
		}
		var pending []int64
		for _, message := range messages[1:6] {
			pending = append(pending, delivery.deliver(t, message))
		}
		delivery.waitOutcome(t, pending[4], "queued")
		for index, sequence := range pending[:4] {
			outcome := delivery.waitOutcome(t, sequence, "coalesced")
			if outcome.MessageID != messages[index+1].ID {
				t.Fatalf("wrong coalesced message: %+v", outcome)
			}
		}
		for _, message := range messages[6:] {
			outcome := delivery.waitOutcome(t, delivery.deliver(t, message), "succeeded")
			if outcome.MessageID != message.ID || outcome.SessionID != "other" {
				t.Fatalf("wrong independent session outcome: %+v", outcome)
			}
			requireMessageRun(t, service, row.ID, delivery.id, message)
		}
		release()
		delivery.waitOutcome(t, first, "succeeded")
		delivery.waitOutcome(t, pending[4], "succeeded")
		var xTriggers []string
		for _, run := range messageRuns(t, service, row.ID) {
			cfg := runConfig(t, service, run)
			if cfg.TriggerMessage != nil && cfg.TriggerMessage.SessionID == "room" {
				xTriggers = append(xTriggers, cfg.TriggerMessage.ID)
			}
		}
		if !slices.Equal(xTriggers, []string{"x0", "x5"}) {
			t.Fatalf("latest pending lost or duplicated: %v", xTriggers)
		}
	})
}
