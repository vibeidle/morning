package task

import (
	"context"
	"encoding/json/jsontext"
	"sync"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/channelclient"
	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

// requireSourceAutomation returns a message Automation requiring sender alice and an explicit self mention.
func requireSourceAutomation(t *testing.T, store *db.Store, channelID base.ChannelID) model.Automation {
	t.Helper()
	row := windowAutomation(t, store, channelID, 0)
	filters, err := sqltype.EncodeJSON([]model.MessageFilter{{MentionSelf: true}})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateAutomation(t.Context(), row.ID, map[string]any{"message_filters": filters, "senders": onlySender(t, store, channelID, "alice")}); err != nil {
		t.Fatal(err)
	}
	return row
}

func TestMessageDeliveryFreezesTrustedSource(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		at := time.Date(2026, 10, 21, 9, 0, 0, 0, time.UTC)
		source := channelclient.MessageResp{ID: "m1", SessionID: "room", SenderID: "alice", SenderName: "Alice", Type: base.MessageTypeText, Content: "hello", Time: at, Mentions: []base.Mention{{ContactID: "self", Name: "self"}}}
		delivery := newMessageDelivery(t, store, source)
		row := requireSourceAutomation(t, store, delivery.id)
		service := windowFixture(t, handle, store, delivery.channels, nil, nil)
		delivery.listen(t, service)
		announced := source
		announced.Content, announced.Time = "event body, not source text", at.Add(time.Minute)
		sequence := delivery.deliver(t, struct {
			channelclient.MessageResp
			ChannelID string `json:"channelID"`
		}{announced, string(base.NewChannelID())})
		delivery.waitOutcome(t, sequence, "succeeded")
		announced.ID = "withdrawn"
		missing := delivery.waitOutcome(t, delivery.deliver(t, announced), "not_admitted")
		if missing.MessageID != "withdrawn" || missing.Reason != "source_unreadable" {
			t.Fatalf("unreadable reference = %+v", missing)
		}
		runs := messageRuns(t, service, row.ID)
		if len(runs) != 1 {
			t.Fatalf("valid source message started %d runs, want 1", len(runs))
		}
		trigger := runConfig(t, service, runs[0]).TriggerMessage
		if trigger == nil {
			t.Fatal("run config has no trigger message")
		}
		if trigger.ID != "m1" || trigger.ChannelID != delivery.id || trigger.SessionID != "room" || trigger.SenderID != "alice" || trigger.SenderName != "Alice" {
			t.Fatalf("trusted envelope lost: %+v", trigger)
		}
		if !trigger.Time.Equal(at) || trigger.Type != base.MessageTypeText || trigger.Content != "hello" {
			t.Fatalf("source values lost: %+v", trigger)
		}
		if !trigger.IsMentionSelf || trigger.IsSelf {
			t.Fatalf("self flags wrong: %+v", trigger)
		}
	})
}

func TestInvalidMessageDeliveryDoesNotReachPending(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		valid := sourceMessages("m1")[0]
		delivery := newMessageDelivery(t, store, valid)
		row := windowAutomation(t, store, delivery.id, 0)
		function := blockingFunction()
		service := windowFixture(t, handle, store, delivery.channels, function, nil)
		delivery.listen(t, service)
		release := sync.OnceFunc(func() { close(function.release) })
		defer release()
		const fields = `"sessionID":"room","senderID":"alice","type":"text","content":"hello"`
		cases := []struct {
			name string
			data string
		}{
			{"invalid key", `{"id":"",` + fields + `}`},
			{"invalid utf8", `{"id":"m1","sessionID":"room","senderID":"alice","type":"text","content":"` + "\xff\xfe" + `"}`},
			{"invalid status", `{"id":"m1",` + fields + `,"status":"bogus"}`},
			{"submessage graph", `{"id":"m1",` + fields + `,"subsessions":[{"id":"a"},{"id":"a"}]}`},
			{"invalid payload", `{"id":"m1",` + fields + `,"payload":[]}`},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				if err := delivery.channels.WithSession(ctx, delivery.id, "fixture", func(bound context.Context, channel model.Channel) error {
					res, err := delivery.channels.ReportEventBatch(bound, []base.ChannelEvent{{
						ChannelType: channel.ChannelType,
						AccountID:   channel.AccountID,
						Type:        "message.created",
						Data:        jsontext.Value(tc.data),
					}})
					if err != nil || len(res) != 1 || res[0].Notification != event.Rejected || res[0].Reason == "" {
						t.Fatalf("invalid source message result = (%+v, %v), want rejected with reason", res, err)
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			})
		}
		rows, err := store.ListEventAdmissions(ctx, delivery.id, model.Page{Limit: 1})
		if err != nil || len(rows) != 0 {
			t.Fatalf("invalid delivery committed: %+v, %v", rows, err)
		}
		state, err := store.AutomationSessionState(ctx, row.ID, delivery.id, "room")
		if err != nil || state.PendingMessageID != "" {
			t.Fatalf("invalid delivery reached pending: %+v, %v", state, err)
		}
		sequence := delivery.deliver(t, valid)
		delivery.waitOutcome(t, sequence, "running")
		state, err = store.AutomationSessionState(ctx, row.ID, delivery.id, "room")
		if err != nil || state.PendingMessageID != "m1" {
			t.Fatalf("valid delivery pending = %+v, %v", state, err)
		}
		release()
		delivery.waitOutcome(t, sequence, "succeeded")
	})
}
