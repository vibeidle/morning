package events

import (
	"encoding/json/jsontext"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	channelservice "github.com/vibeidle/morning/internal/morning/service/channel"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestMessageAdmissionCommitAndReadAuthority(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		channel, err := store.EnsureChannel(ctx, "test", "event-admission")
		if err != nil {
			t.Fatal(err)
		}
		hub := testHub(t)
		hub.SetAdmission(store, channelservice.MessageValue)
		ev := event.Event{ChannelID: string(channel.ID), Type: "message.created", Data: []byte(`{"id":"message-1","sessionID":"room","senderID":"sender","type":"text","content":"/todo secret body"}`)}
		if result, err := hub.Publish(ctx, ev); err != nil || result != event.Accepted {
			t.Fatalf("commit without listener = %s %v", result, err)
		}
		rows, err := store.ListEventAdmissions(ctx, channel.ID, model.Page{})
		total, countErr := store.CountEventAdmissions(ctx, channel.ID)
		if err != nil || countErr != nil || total != 1 || len(rows) != 1 || rows[0].MessageID != "message-1" || rows[0].EventID == "" {
			t.Fatal(rows, total, err, countErr)
		}
		hook := "fail_event_append"
		if err := h.Write().Callback().Create().After("gorm:create").Register(hook, func(tx *gorm.DB) {
			if tx.Statement.Table == "event_log" {
				tx.AddError(errors.ErrUnavailable)
			}
		}); err != nil {
			t.Fatal(err)
		}
		result, err := hub.Publish(ctx, ev)
		if err == nil || result == event.Accepted {
			t.Fatalf("failed append accepted: %s %v", result, err)
		}
		if err := h.Write().Callback().Create().Remove(hook); err != nil {
			t.Fatal(err)
		}
		rows, err = store.ListEventAdmissions(ctx, channel.ID, model.Page{})
		total, countErr = store.CountEventAdmissions(ctx, channel.ID)
		if err != nil || countErr != nil || total != 1 || len(rows) != 1 {
			t.Fatalf("failed append leaked: %+v %d %v %v", rows, total, err, countErr)
		}
		if result, err := hub.Publish(ctx, ev); err != nil || result != event.Accepted {
			t.Fatal(result, err)
		}
		rows, err = store.ListEventAdmissions(ctx, channel.ID, model.Page{})
		total, countErr = store.CountEventAdmissions(ctx, channel.ID)
		if err != nil || countErr != nil || total != 2 || rows[1].Sequence != 2 {
			t.Fatalf("rollback did not retain sequence: %+v %d %v %v", rows, total, err, countErr)
		}
	})
}

func TestPublishChannelStatusNotBlockedBySlowDurableAppend(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		channel, err := store.EnsureChannel(ctx, "test", "nonblocking-status")
		if err != nil {
			t.Fatal(err)
		}
		hub := testHub(t)
		hub.SetAdmission(store, channelservice.MessageValue)
		statusSub, err := hub.Subscribe(event.ChannelStatus, "status-order")
		if err != nil {
			t.Fatal(err)
		}
		defer statusSub.Stop()
		channelMsgSub, err := hub.Subscribe("message.created", "channel-messages")
		if err != nil {
			t.Fatal(err)
		}
		defer channelMsgSub.Stop()
		chatObs, err := hub.Observe()
		if err != nil {
			t.Fatal(err)
		}
		defer chatObs.Stop()

		entered, release := make(chan struct{}), make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		t.Cleanup(unblock)
		var once sync.Once
		hook := "test:block_event_append"
		if err := h.Write().Callback().Create().Before("gorm:create").Register(hook, func(tx *gorm.DB) {
			if tx.Statement.Table == "event_log" {
				once.Do(func() { close(entered) })
				<-release
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = h.Write().Callback().Create().Remove(hook) })

		durableDone := make(chan error, 1)
		go func() {
			_, pubErr := hub.Publish(ctx, event.Event{
				ChannelID: string(channel.ID),
				Type:      "message.created",
				Data:      jsontext.Value(`{"id":"m1","sessionID":"room","senderID":"sender","type":"text","content":"hello"}`),
			})
			durableDone <- pubErr
		}()
		select {
		case <-entered:
		case <-time.After(3 * time.Second):
			t.Fatal("durable message.created did not reach AppendEvent")
		}

		statusDone := make(chan error, 1)
		go func() {
			for _, payload := range []string{`{"online":true}`, `{"online":false}`} {
				if _, pubErr := hub.Publish(ctx, event.Event{
					ChannelID: string(channel.ID),
					Type:      event.ChannelStatus,
					Data:      jsontext.Value(payload),
				}); pubErr != nil {
					statusDone <- pubErr
					return
				}
			}
			if _, pubErr := hub.Publish(ctx, event.Event{
				ChatSessionID: "chat-1",
				Type:          "message.created",
				Data:          jsontext.Value(`{"id":"c1"}`),
			}); pubErr != nil {
				statusDone <- pubErr
				return
			}
			statusDone <- nil
		}()
		select {
		case err := <-statusDone:
			if err != nil {
				t.Fatalf("status/chat publish failed: %v", err)
			}
		case <-time.After(500 * time.Millisecond):
			t.Fatal("channel.status was blocked by concurrent slow AppendEvent")
		}

		for _, want := range []string{`{"online":true}`, `{"online":false}`} {
			select {
			case got := <-statusSub.Events():
				if string(got.Data) != want {
					t.Fatalf("status event = %s, want %s", got.Data, want)
				}
			case <-time.After(time.Second):
				t.Fatalf("missing status event %s", want)
			}
		}
		gotChat := false
		deadline := time.After(time.Second)
		for !gotChat {
			select {
			case got := <-chatObs.Events():
				if got.ChatSessionID == "chat-1" {
					gotChat = true
				}
			case <-deadline:
				t.Fatal("observer did not receive chat message")
			}
		}
		select {
		case got := <-channelMsgSub.Events():
			t.Fatalf("chat message leaked into channel topic: %+v", got)
		default:
		}

		unblock()
		select {
		case err := <-durableDone:
			if err != nil {
				t.Fatalf("durable publish failed: %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("durable publish did not finish after unblock")
		}
		select {
		case got := <-channelMsgSub.Events():
			if got.ChannelID != string(channel.ID) {
				t.Fatalf("channel message = %+v", got)
			}
		case <-time.After(time.Second):
			t.Fatal("channel message subscriber did not receive message.created")
		}
	})
}

// TestChannelEventsCommitBeforeAcceptance checks that every local non-message Channel event an Automation can subscribe to commits
// with its data before acceptance, while message bodies, morning's own facts and link-received events stay out of the log.
func TestChannelEventsCommitBeforeAcceptance(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		channel, err := store.EnsureChannel(ctx, "test", "custom-admission")
		if err != nil {
			t.Fatal(err)
		}
		hub := testHub(t)
		hub.SetAdmission(store, channelservice.MessageValue)
		at := time.Date(2026, 12, 1, 8, 30, 0, 0, time.UTC)
		for _, ev := range []event.Event{
			{ChannelID: string(channel.ID), Type: "rpa.failed", Time: at, Data: jsontext.Value(`{"sessionID":"room","step":3,"status":"ok"}`)},
			{ChannelID: string(channel.ID), Type: "rpa.screen_changed", Data: jsontext.Value(`{"step":4}`)},
		} {
			if result, err := hub.Publish(ctx, ev); err != nil || result != event.Accepted {
				t.Fatalf("%s without listener = %s %v", ev.Type, result, err)
			}
		}
		select {
		case <-hub.Appended():
		default:
			t.Fatal("a committed event did not wake the log consumer")
		}
		for _, ev := range []event.Event{
			{ChannelID: string(channel.ID), Type: "message.updated", Data: jsontext.Value(`{"id":"m1","content":"secret body"}`)},
			{ChannelID: string(channel.ID), Type: event.ChannelStatus, Data: jsontext.Value(`{"online":true}`)},
			{ChannelID: string(channel.ID), Type: "rpa.failed", Data: jsontext.Value(`{"step":5}`), Visited: []base.MorningID{base.NewMorningID()}},
			{ChatSessionID: "chat-1", Type: "rpa.failed", Data: jsontext.Value(`{"step":6}`)},
		} {
			if _, err := hub.Publish(ctx, ev); err != nil {
				t.Fatalf("%s: %v", ev.Type, err)
			}
		}
		rows, err := store.ListEventAdmissions(ctx, channel.ID, model.Page{})
		total, countErr := store.CountEventAdmissions(ctx, channel.ID)
		if err != nil || countErr != nil || total != 2 || len(rows) != 2 {
			t.Fatalf("durable Channel events = %+v %d %v %v", rows, total, err, countErr)
		}
		if rows[0].Type != "rpa.failed" || rows[0].SessionID != "room" || !rows[0].Time.Equal(at) || string(rows[0].Data.Bytes()) != `{"sessionID":"room","status":"ok","step":3}` || rows[0].MessageID != "" {
			t.Fatalf("session event reference = %+v data %s", rows[0], rows[0].Data.Bytes())
		}
		if rows[1].Type != "rpa.screen_changed" || rows[1].SessionID != "" || string(rows[1].Data.Bytes()) != `{"step":4}` {
			t.Fatalf("Channel-level event reference = %+v data %s", rows[1], rows[1].Data.Bytes())
		}
		hook := "fail_custom_event_append"
		if err := h.Write().Callback().Create().After("gorm:create").Register(hook, func(tx *gorm.DB) {
			if tx.Statement.Table == "event_log" {
				tx.AddError(errors.ErrUnavailable)
			}
		}); err != nil {
			t.Fatal(err)
		}
		result, err := hub.Publish(ctx, event.Event{ChannelID: string(channel.ID), Type: "rpa.failed", Data: jsontext.Value(`{"step":7}`)})
		if removeErr := h.Write().Callback().Create().Remove(hook); removeErr != nil {
			t.Fatal(removeErr)
		}
		if err == nil || result == event.Accepted {
			t.Fatalf("failed custom append accepted: %s %v", result, err)
		}
		if total, err := store.CountEventAdmissions(ctx, channel.ID); err != nil || total != 2 {
			t.Fatalf("failed append leaked: %d %v", total, err)
		}
	})
}

func TestPublishRemotePersistsOnlyMessageCreatedAndRegeneratesID(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		ch, err := store.SaveInfo(ctx, model.Channel{ChannelType: "mock", AccountID: "remote-acct", SelfID: "remote-self"})
		if err != nil {
			t.Fatal(err)
		}
		hub := testHub(t)
		hub.SetAdmission(store, channelservice.MessageValue)
		obs, err := hub.Observe()
		if err != nil {
			t.Fatal(err)
		}
		defer obs.Stop()

		res, err := hub.PublishRemote(ctx, event.Event{
			ID:        "evt_foreign_should_be_ignored",
			ChannelID: string(ch.ID),
			Type:      "message.created",
			Data:      jsontext.Value(`{"id":"rm1","sessionID":"room","senderID":"remote-self","type":"text","content":"hi"}`),
			Visited:   []base.MorningID{base.NewMorningID()},
		})
		if err != nil || res != event.Accepted {
			t.Fatalf("PublishRemote(message.created) = %s %v", res, err)
		}
		got := <-obs.Events()
		if got.ID == "" || got.ID == "evt_foreign_should_be_ignored" {
			t.Fatalf("PublishRemote did not regenerate local evt_ ID: %q", got.ID)
		}

		if _, err := hub.PublishRemote(ctx, event.Event{
			ChannelID: string(ch.ID),
			Type:      "rpa.failed",
			Data:      jsontext.Value(`{"step":1}`),
			Visited:   []base.MorningID{base.NewMorningID()},
		}); err != nil {
			t.Fatal(err)
		}
		rows, err := store.ListEventAdmissions(ctx, ch.ID, model.Page{Limit: 10})
		if err != nil || len(rows) != 1 || rows[0].MessageID != "rm1" || !rows[0].IsSelf || rows[0].EventID != got.ID {
			t.Fatalf("remote event_log rows = %+v (err=%v), want 1 message.created with IsSelf=true and EventID=%s", rows, err, got.ID)
		}
	})
}
