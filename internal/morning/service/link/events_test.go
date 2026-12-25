package link

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

func TestLinkEventsRejectReservedAndSyncDelta(t *testing.T) {
	t.Parallel()
	channelID := string(base.NewChannelID())
	reserved := event.ReservedSystemEvents()
	if len(reserved) == 0 {
		t.Fatal("ReservedSystemEvents returned empty list")
	}
	rejected := append(append([]string{}, reserved...), event.SyncDelta, "outbox.custom", "bot.anything", "run.anything", "plugin.anything", "plugin.spoof.test", "system.anything", "automation.anything", "event.anything", "chat.anything", "view.anything", "morning.anything", "slack.*", "bad/name", "bad name")
	for _, name := range rejected {
		ev := event.Event{ChannelID: channelID, Type: name, Data: jsontext.Value(`{}`)}
		if forwardedEvent(ev) {
			t.Errorf("forwardedEvent(%q) = true, want false", name)
		}
	}
	if !forwardedEvent(event.Event{ChannelID: channelID, Type: "message.created", Data: jsontext.Value(`{}`)}) {
		t.Fatal("forwardedEvent(message.created) = false, want true")
	}
	if forwardedEvent(event.Event{ChannelID: channelID, ChatSessionID: "chat-1", Type: "message.created", Data: jsontext.Value(`{}`)}) {
		t.Fatal("forwardedEvent with ChatSessionID = true, want false")
	}

	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		var elapsed time.Duration
		s := admissionService(t, h, &elapsed)
		neighbour := base.NewMorningID()
		if err := s.store.SaveRemote(t.Context(), model.Morning{ID: neighbour, Name: "peer"}, false); err != nil {
			t.Fatal(err)
		}
		var calls atomic.Int64
		c := routingPeer(t, s, neighbour, false, "peer", &calls)
		ch := base.NewChannelID()
		admitWire(t, s, c, http.MethodPut, wireSnapshot(t, advertisement{
			ID:             ch,
			MorningID:      neighbour,
			MorningName:    "peer",
			Name:           "X",
			Type:           "fixture",
			AccountID:      "X",
			Online:         true,
			Permission:     permissionRead,
			OwnerTimestamp: time.Now().UTC(),
		}))
		visitedRaw, err := json.Marshal([]base.MorningID{neighbour})
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range rejected {
			raw, err := json.Marshal(event.Event{ChannelID: string(ch), Type: name, Data: jsontext.Value(`{}`)})
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "http://link/events", bytes.NewReader(raw))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set(visitedHeader, string(visitedRaw))
			w := httptest.NewRecorder()
			s.receiveEvent(w, req, c, false)
			if w.Code != http.StatusBadRequest {
				t.Errorf("receiveEvent(%q) status = %d, want 400", name, w.Code)
			}
		}
		raw, err := json.Marshal(event.Event{ChannelID: string(ch), Type: "message.created", Data: jsontext.Value(`{}`)})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "http://link/events", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(visitedHeader, string(visitedRaw))
		w := httptest.NewRecorder()
		s.receiveEvent(w, req, c, false)
		if w.Code != http.StatusNoContent {
			t.Fatalf("receiveEvent(message.created) status = %d (%s), want 204", w.Code, w.Body.String())
		}
	})
}
