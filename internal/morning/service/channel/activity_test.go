package channel

import (
	"context"
	"testing"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
)

func TestRecordSessionAndMessageEventActivityWithoutBackup(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		ch, err := store.EnsureChannel(ctx, "discord", "activity-ch")
		if err != nil {
			t.Fatal(err)
		}
		if err := store.SaveContact(ctx, model.Contact{ChannelID: ch.ID, ID: "u_dm", DisplayName: "DM Peer", IsContact: true}); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveContact(ctx, model.Contact{ChannelID: ch.ID, ID: "u_member", DisplayName: "Member", IsContact: true}); err != nil {
			t.Fatal(err)
		}
		if err := store.SaveGroup(ctx, model.Group{ChannelID: ch.ID, ID: "g_work", DisplayName: "Work Group"}, []model.GroupMember{
			{ChannelID: ch.ID, GroupID: "g_work", ContactID: "u_member", DisplayName: "Member"},
		}); err != nil {
			t.Fatal(err)
		}
		svc := &Service{store: store}
		now := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)

		svc.recordSessionActivities(ctx, ch.ID, []model.Session{
			{ID: "s_dm", ChannelID: ch.ID, ContactID: "u_dm", Name: "DM Peer", LastMessageTime: now},
			{ID: "s_grp", ChannelID: ch.ID, GroupID: "g_work", Name: "Work Group", LastMessageTime: now},
		})

		rows, err := store.SearchDirectory(ctx, model.DirectoryFilter{
			LocalChannelIDs:  []base.ChannelID{ch.ID},
			OrphanChannelIDs: []base.ChannelID{ch.ID},
			MatchNote:        true,
		}, model.Page{Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		var dmTier, grpTier int = -1, -1
		for _, r := range rows {
			if r.SourceID == "u_dm" {
				dmTier = r.Tier
			}
			if r.SourceID == "g_work" {
				grpTier = r.Tier
			}
		}
		if dmTier != 0 {
			t.Fatalf("direct-session peer tier = %d, want 0 (active)", dmTier)
		}
		if grpTier < 0 {
			t.Fatalf("group missing from directory: %+v", rows)
		}

		later := now.Add(2 * time.Minute)
		svc.recordMessageEventActivity(ctx, ch, []byte(`{"sessionID":"s_grp","groupID":"g_work","senderID":"u_member","senderName":"Member"}`), &later)
		memberURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, "u_member")
		member, err := store.Identity(ctx, memberURI)
		if err != nil {
			t.Fatalf("Identity(u_member): %v", err)
		}
		if member.LastActivityAt == nil || !member.LastActivityAt.Equal(later) {
			t.Fatalf("expected LastActivityAt %v for existing group member, got %+v", later, member)
		}

		bystanderTime := later.Add(2 * time.Minute)
		svc.recordMessageEventActivity(ctx, ch, []byte(`{"sessionID":"s_grp","groupID":"g_work","senderID":"u_bystander","senderName":"Bystander"}`), &bystanderTime)
		var bystanderRows int64
		if err := handle.Read().Model(&model.Identity{}).Where("channel_id = ? AND source_id = ?", ch.ID, "u_bystander").Count(&bystanderRows).Error; err != nil {
			t.Fatal(err)
		}
		if bystanderRows != 0 {
			t.Fatalf("expected 0 identity rows for unknown bystander, got %d", bystanderRows)
		}

		dirless, err := store.EnsureChannel(ctx, "custom-pipe", "no-dir-ch")
		if err != nil {
			t.Fatal(err)
		}
		svc.recordMessageEventActivity(ctx, dirless, []byte(`{"sessionID":"workspace-1","senderID":"assistant","senderName":"Assistant"}`), &bystanderTime)
		var dirlessRows int64
		if err := handle.Read().Model(&model.Identity{}).Where("channel_id = ?", dirless.ID).Count(&dirlessRows).Error; err != nil {
			t.Fatal(err)
		}
		if dirlessRows != 0 {
			t.Fatalf("expected 0 identity rows for directoryless channel, got %d", dirlessRows)
		}
	})
}

func TestActivityFlushOnlyAdvancesThrottleAfterDBSuccess(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		ch, err := store.EnsureChannel(ctx, "discord", "activity-retry-ch")
		if err != nil {
			t.Fatal(err)
		}
		if err := store.SaveContact(ctx, model.Contact{ChannelID: ch.ID, ID: "u_retry", DisplayName: "Retry Peer", IsContact: true}); err != nil {
			t.Fatal(err)
		}
		svc := &Service{store: store}
		ts := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

		canceled, cancel := context.WithCancel(ctx)
		cancel()
		svc.recordMessageEventActivity(canceled, ch, []byte(`{"sessionID":"s_dm","contactID":"u_retry","senderID":"u_retry","senderName":"Retry Peer"}`), &ts)

		uURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, "u_retry")
		idRow, err := store.Identity(ctx, uURI)
		if err != nil {
			t.Fatal(err)
		}
		if idRow.LastActivityAt != nil {
			t.Fatalf("failed DB update should not write LastActivityAt, got %v", idRow.LastActivityAt)
		}

		svc.recordMessageEventActivity(ctx, ch, []byte(`{"sessionID":"s_dm","contactID":"u_retry","senderID":"u_retry","senderName":"Retry Peer"}`), &ts)
		idRow, err = store.Identity(ctx, uURI)
		if err != nil {
			t.Fatal(err)
		}
		if idRow.LastActivityAt == nil || !idRow.LastActivityAt.Equal(ts) {
			t.Fatalf("retry after failed activity write should persist LastActivityAt=%v, got %+v", ts, idRow.LastActivityAt)
		}
	})
}
