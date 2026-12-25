package channel_test

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strings"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/channelclient"
	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/channel"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
	"github.com/vibeidle/morning/pkg/database"
)

func TestBackupAdmissionMatchesConsumerValidation(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := model.WithToolCaller(t.Context(), "user", "backup-admission")
		service, err := channel.New(4, channel.ToolConfig{Timeout: 2 * time.Second, TimeoutMax: 600 * time.Second, RetentionDays: 7, RetentionCount: 100000}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer service.Close()
		home := t.TempDir()
		if err = service.StartBackups(ctx, home, nil); err != nil {
			t.Fatal(err)
		}
		registration, err := service.Register(ctx, "", true, model.Channel{ChannelType: "mock", AccountID: "backup-val", SelfID: "self", Finger: "fixture"})
		if err != nil {
			t.Fatal(err)
		}
		id := base.ChannelID(registration.ChannelID)
		source := &backupSource{}
		channeltest.Connect(t, service, source, nil)
		if _, err = service.UpdateMessageBackup(ctx, id, true); err != nil {
			t.Fatal(err)
		}
		report := func(kind string, raw jsontext.Value) event.PublishResult {
			t.Helper()
			var got event.PublishResult
			err := service.WithSession(ctx, id, "fixture", func(ctx context.Context, _ model.Channel) error {
				var reportErr error
				got, reportErr = service.ReportEvent(ctx, base.ChannelEvent{ChannelType: "mock", AccountID: "backup-val", Type: kind, Data: raw})
				return reportErr
			})
			if err != nil {
				t.Fatalf("ReportEvent(%s) err = %v", kind, err)
			}
			return got
		}
		at := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
		invalidCases := []struct {
			name string
			kind string
			raw  jsontext.Value
		}{
			{name: "message invalid type", kind: "message.created", raw: jsontext.Value(`{"id":"bad-type","sessionID":"s","type":"unsupported_type","content":"hello"}`)},
			{name: "message nul content", kind: "message.created", raw: jsontext.Value(`{"id":"bad-nul","sessionID":"s","type":"text","content":"a\u0000b"}`)},
			{name: "message non-object payload", kind: "message.updated", raw: jsontext.Value(`{"id":"bad-payload","sessionID":"s","type":"text","content":"ok","payload":[1,2,3]}`)},
			{name: "message negative submessageCount", kind: "message.created", raw: jsontext.Value(`{"id":"bad-count","sessionID":"s","type":"text","content":"ok","submessageCount":-1}`)},
			{name: "subsession oversized name", kind: event.SubsessionUpdated, raw: jsontext.Value(`{"id":"t-long","sessionID":"s","anchorMessageID":"anchor","name":"` + strings.Repeat("a", model.MaxSubsessionNameBytes+1) + `"}`)},
			{name: "subsession negative replyCount", kind: event.SubsessionUpdated, raw: jsontext.Value(`{"id":"t-neg","sessionID":"s","anchorMessageID":"anchor","name":"ok","replyCount":-1}`)},
			{name: "subsession nul content", kind: event.SubsessionUpdated, raw: jsontext.Value(`{"id":"t-nul","sessionID":"s","anchorMessageID":"anchor","name":"ok","content":"bad\u0000"}`)},
		}
		for _, tc := range invalidCases {
			if got := report(tc.kind, tc.raw); got != event.Rejected {
				t.Errorf("%s: admission returned %q, want %q", tc.name, got, event.Rejected)
			}
		}
		anchor := channelclient.MessageResp{ID: "anchor", SessionID: "s", Type: "text", Content: "hello", Time: at}
		anchorRaw, err := json.Marshal(anchor)
		if err != nil {
			t.Fatal(err)
		}
		if got := report("message.created", anchorRaw); got != event.Accepted {
			t.Fatalf("valid message.created returned %q, want %q", got, event.Accepted)
		}
		sub := channelclient.SubsessionResp{ID: "t1", SessionID: "s", AnchorMessageID: "anchor", Name: "Thread", ReplyCount: 1, LastReplyTime: at.Add(time.Second), Content: "reply", Payload: jsontext.Value(`{"ok":true}`)}
		subRaw, err := json.Marshal(sub)
		if err != nil {
			t.Fatal(err)
		}
		if got := report(event.SubsessionUpdated, subRaw); got != event.Accepted {
			t.Fatalf("valid subsession.updated returned %q, want %q", got, event.Accepted)
		}
		backup := backupHandle(t, home, id)
		waitBackup(t, func() bool {
			msg, err := db.New(backup).Message(ctx, id, "s", "anchor")
			if err != nil || msg.Content != "hello" {
				return false
			}
			saved, err := db.ReadBackupSubsession(ctx, backup, id, "s", "t1")
			return err == nil && saved.Name == "Thread" && saved.Content == "reply"
		})
	})
}
