package http

import (
	"encoding/json/jsontext"
	"fmt"
	"testing"

	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

// A key that reads only ch_1 keeps its global event stream through a burst on a Channel it cannot read.
func TestEventsUnreadableBurstKeepsKeyConnected(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := newLinkInstance(t, h)
		readableChannel, err := f.store.EnsureChannel(t.Context(), "mock", "flood-readable")
		if err != nil {
			t.Fatal(err)
		}
		otherChannel, err := f.store.EnsureChannel(t.Context(), "mock", "flood-other")
		if err != nil {
			t.Fatal(err)
		}
		key := fixtureReadKey(t, f, readableChannel.ID)
		stream := subscribeLinkEvents(t, f, key.Key)
		for i := range 100 {
			if _, err := f.events.Publish(t.Context(), event.Event{ChannelID: string(otherChannel.ID), Type: "custom.flood", Data: jsontext.Value(fmt.Sprintf(`{"n":%d}`, i))}); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := f.events.Publish(t.Context(), event.Event{ChannelID: string(readableChannel.ID), Type: "custom.flood", Data: jsontext.Value(`{"n":"readable"}`)}); err != nil {
			t.Fatal(err)
		}
		stream.expect(t, base.ChannelID(readableChannel.ID), "custom.flood", `{"n":"readable"}`)
	})
}

func TestWebSocketInstantRevocationAndEventID(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := newLinkInstance(t, h)
		ch, err := f.store.EnsureChannel(t.Context(), "mock", "ws-revoke")
		if err != nil {
			t.Fatal(err)
		}
		key := fixtureReadKey(t, f, ch.ID)
		stream := subscribeLinkEvents(t, f, key.Key)

		if _, err := f.events.Publish(t.Context(), event.Event{
			ChannelID: string(ch.ID),
			Type:      "custom.before",
			Data:      jsontext.Value(`{"ok":true}`),
		}); err != nil {
			t.Fatal(err)
		}
		select {
		case got := <-stream.frames:
			if got.Type != "custom.before" || got.Source != "/channels/"+string(ch.ID) || string(got.Data) != `{"ok":true}` {
				t.Fatalf("unexpected frame: %+v", got)
			}
			if len(got.ID) < 4 || got.ID[:4] != "evt_" {
				t.Fatalf("CloudEvent ID = %q, want evt_ prefix", got.ID)
			}
		case err := <-stream.failures:
			t.Fatal(err)
		}

		if err := f.keys.Delete(t.Context(), key.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := f.events.Publish(t.Context(), event.Event{
			ChannelID: string(ch.ID),
			Type:      "custom.after",
			Data:      jsontext.Value(`{"secret":true}`),
		}); err != nil {
			t.Fatal(err)
		}
		select {
		case leaked := <-stream.frames:
			t.Fatalf("revoked key received post-revocation event: %+v", leaked)
		case <-stream.failures:
		}
	})
}

func TestWebSocketDowngradeRevokesAdminOnlyEvent(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := newLinkInstance(t, h)
		ch, err := f.store.EnsureChannel(t.Context(), "mock", "ws-downgrade")
		if err != nil {
			t.Fatal(err)
		}
		adminKey, err := f.keys.Create(t.Context(), &model.APIKey{
			Name:  "downgrade-admin",
			Admin: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		stream := subscribeLinkEvents(t, f, adminKey.Key)

		if _, err := f.events.Publish(t.Context(), event.Event{
			Type: event.EventOutcomeUpdated,
			Data: jsontext.Value(`{"eventIDs":["evt_before"]}`),
		}); err != nil {
			t.Fatal(err)
		}
		select {
		case got := <-stream.frames:
			if got.Type != event.EventOutcomeUpdated {
				t.Fatalf("unexpected frame before downgrade: %+v", got)
			}
		case err := <-stream.failures:
			t.Fatal(err)
		}

		updatedKey := *adminKey
		updatedKey.Admin = false
		updatedKey.AllChannels = false
		updatedKey.ChannelPermissions = permissionJSON(t, true, string(ch.ID))
		if _, err := f.keys.Update(t.Context(), &updatedKey); err != nil {
			t.Fatal(err)
		}

		if _, err := f.events.Publish(t.Context(), event.Event{
			Type: event.EventOutcomeUpdated,
			Data: jsontext.Value(`{"eventIDs":["evt_after_downgrade"]}`),
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := f.events.Publish(t.Context(), event.Event{
			ChannelID: string(ch.ID),
			Type:      "custom.visible",
			Data:      jsontext.Value(`{"ok":true}`),
		}); err != nil {
			t.Fatal(err)
		}
		stream.expect(t, ch.ID, "custom.visible", `{"ok":true}`)
	})
}
