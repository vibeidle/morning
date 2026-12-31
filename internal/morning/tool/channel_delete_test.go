package tool

import (
	"encoding/json/jsontext"
	"testing"
	"time"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	channelservice "github.com/vibeidle/morning/internal/morning/service/channel"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestChannelManageDeleteOfflineChannel(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		channels, err := channelservice.New(4, channelservice.ToolConfig{Timeout: time.Second}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := channels.Close(); err != nil {
				t.Error(err)
			}
		})

		ch, err := store.EnsureChannel(ctx, "wechat", "tool_delete_acct")
		if err != nil {
			t.Fatal(err)
		}
		if err := h.Write().WithContext(ctx).Create(&model.Identity{
			IdentityURI: uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, "c1"),
			ChannelID:   ch.ID,
			Kind:        model.IdentityKindContact,
			SourceID:    "c1",
			LastName:    "Alice",
		}).Error; err != nil {
			t.Fatal(err)
		}

		accounts := WithChannelResolver(&testAccounts{user: auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin}}, channels)
		registry, err := agenttool.NewRegistry(ChannelEntries(accounts, channels, &Late[LocalAgents]{}))
		if err != nil {
			t.Fatal(err)
		}
		callCtx := WithAccess(ctx, Access{Management: true, Subject: auth.LocalAdmin, ExecutionID: "delete-test"})
		resolved, err := registry.Resolve("channel.manage", "channel.manage", "", "", nil)
		if err != nil {
			t.Fatal(err)
		}
		raw := jsontext.Value(`{"op":"delete","channelID":"` + string(ch.ID) + `","deleteEntities":true}`)
		out, err := registry.Execute(callCtx, resolved, raw, true, false)
		if err != nil {
			t.Fatalf("channel.manage delete failed: %v", err)
		}
		if out == "" {
			t.Fatalf("expected non-empty output")
		}
		if _, err := store.Channel(ctx, string(ch.ID)); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("expected channel deleted, err=%v", err)
		}
		var cnt int64
		if err := h.Read().WithContext(ctx).Model(&model.Identity{}).Where("channel_id = ?", ch.ID).Count(&cnt).Error; err != nil {
			t.Fatal(err)
		}
		if cnt != 0 {
			t.Fatalf("expected identities purged, got %d", cnt)
		}
	})
}
