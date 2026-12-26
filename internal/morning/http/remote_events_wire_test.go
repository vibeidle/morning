package http

import (
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/service/link"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/tunnel"
)

// The peer records every /events request without applying a receiving route or permission check.
type linkEventPeer struct {
	session *tunnel.Session
	events  chan event.Event
}

func connectLinkEventPeer(t *testing.T, a *linkInstance, key string, share bool) (*linkEventPeer, string) {
	t.Helper()
	identity := link.Identity{ID: base.NewMorningID(), Name: "event-peer", Version: link.Version}
	var session *tunnel.Session
	if share {
		accepted := make(chan *tunnel.Session, 1)
		endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != link.Path || r.Header.Get("Authorization") != "Bearer "+key {
				http.Error(w, "Invalid link request", http.StatusForbidden)
				return
			}
			w.Header().Set(link.IdentityHeader, link.EncodeIdentity(identity))
			s, err := tunnel.Upgrade(w, r)
			if err != nil {
				t.Errorf("accept event peer: %v", err)
				return
			}
			accepted <- s
		}))
		t.Cleanup(endpoint.Close)
		if _, err := a.links.Add(t.Context(), endpoint.URL, key, nil); err != nil {
			t.Fatal(err)
		}
		select {
		case session = <-accepted:
		case <-time.After(5 * time.Second):
			t.Fatal("event peer did not accept the link")
		}
	} else {
		var err error
		session, err = tunnel.Dial(t.Context(), a.server.URL+link.Path, http.Header{
			"Authorization":     {"Bearer " + key},
			link.IdentityHeader: {link.EncodeIdentity(identity)},
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	peer := &linkEventPeer{session: session, events: make(chan event.Event, 16)}
	ready := make(chan struct{}, 1)
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/events":
			var value event.Event
			if err := json.UnmarshalRead(r.Body, &value); err != nil {
				t.Errorf("decode peer event: %v", err)
				http.Error(w, "Invalid event", http.StatusBadRequest)
				return
			}
			select {
			case peer.events <- value:
			case <-t.Context().Done():
				return
			}
		case "/channels", "/identity":
			if _, err := io.Copy(io.Discard, r.Body); err != nil {
				t.Errorf("read peer %s: %v", r.URL.Path, err)
				return
			}
			if r.URL.Path == "/channels" {
				select {
				case ready <- struct{}{}:
				default:
				}
			}
		default:
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})}
	done := make(chan struct{})
	go func() { defer close(done); _ = session.Serve(server) }()
	t.Cleanup(func() { _ = server.Close(); _ = session.Close(); <-done })
	select {
	case <-ready:
	case <-time.After(5 * time.Second):
		t.Fatal("event peer did not receive the initial advertisement")
	}
	return peer, string(identity.ID)
}

func (p *linkEventPeer) expect(t *testing.T, channel base.ChannelID, data string) {
	t.Helper()
	select {
	case value := <-p.events:
		if value.ChannelID != string(channel) || value.Type != "message.created" || string(value.Data) != data {
			t.Fatalf("peer event = %+v, want message.created %s %s", value, channel, data)
		}
	case <-p.session.Done():
		t.Fatal("event peer disconnected")
	case <-time.After(5 * time.Second):
		t.Fatal("peer did not receive the allowed control event")
	}
}

func (p *linkEventPeer) quiet(t *testing.T) {
	t.Helper()
	select {
	case value := <-p.events:
		t.Fatalf("peer received unauthorized event: channelID=%s type=%s data=%s", value.ChannelID, value.Type, value.Data)
	case <-p.session.Done():
		t.Fatal("event peer disconnected during the observation window")
	case <-time.After(6 * linkScan):
	}
}

func TestRemoteEventsWireVisibility(t *testing.T) {
	t.Parallel()
	for _, direction := range []string{"key", "share"} {
		t.Run(direction, func(t *testing.T) {
			t.Parallel()
			databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
				a := newLinkInstance(t, h)
				x, y := attachLinkedSource(t, a, "visible"), attachLinkedSource(t, a, "hidden")
				key := fixtureReadKey(t, a, x.ID)
				peer, ref := connectLinkEventPeer(t, a, key.Key, direction == "share")
				if direction == "share" {
					shareChannels(t, a, ref, x.ID)
				}
				const allowed = `{"sessionID":"s1","id":"allowed","type":"text"}`
				reportLinkEvent(t, a, x.ID, "message.created", allowed)
				peer.expect(t, x.ID, allowed)
				t.Run("unselected", func(t *testing.T) {
					reportLinkEvent(t, a, y.ID, "message.created", `{"sessionID":"s1","id":"hidden","type":"text"}`)
					peer.quiet(t)
				})
				t.Run("revoked", func(t *testing.T) {
					if direction == "share" {
						shareChannels(t, a, ref)
					} else {
						a.request(t, "PUT", "/api/v1/apikeys/"+string(key.ID), a.admin, `{"allChannels":false,"allChannelsReadOnly":false,"channelPermissions":[]}`, 200)
					}
					reportLinkEvent(t, a, x.ID, "message.created", `{"sessionID":"s1","id":"revoked","type":"text"}`)
					peer.quiet(t)
				})
			})
		})
	}
}
