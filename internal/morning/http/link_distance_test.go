package http

import (
	"fmt"
	"strings"
	"testing"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"
)

// TestDistanceLinks1GrantPush gives the periodic scan longer than the readiness deadline so only a triggered push can deliver the grant change.
func TestDistanceLinks1GrantPush(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		a := newLinkInstanceWithScan(t, h, 30*time.Second)
		b := newLinkInstanceWithScan(t, databasetest.Open(t, h.Backend()), 30*time.Second)
		c := newLinkInstanceWithScan(t, databasetest.Open(t, h.Backend()), 30*time.Second)
		trace := &sendTrace{}
		x := linkedWriter(t, a, trace)
		read := fixtureReadKey(t, a, x)
		write := linkWriteKey(t, a, x)
		addHop(t, b, a, read.Key)
		addHop(t, c, a, write.Key)
		addHop(t, b, c, c.admin)
		addHop(t, c, b, b.admin)
		awaitWriteTool(t, b, x, true)
		awaitWriteTool(t, c, x, true)
		requireLinkedSend(t, linkedSend(t.Context(), b, x, base.NewToolCallID(), "before"), 200)
		a.request(t, "PUT", "/api/v1/apikeys/"+string(write.ID), a.admin, `{"channelPermissions":[{"channelID":"`+string(x)+`","readOnly":true}]}`, 200)
		awaitWriteTool(t, b, x, false)
		awaitWriteTool(t, c, x, false)
		requireLinkedSend(t, linkedSend(t.Context(), c, x, base.NewToolCallID(), "denied"), 403)
		for _, f := range []*linkInstance{b, c} {
			f.request(t, "GET", remotePathForTest(x, "contacts"), f.admin, "", 200)
		}
		assertSendOrder(t, trace, "before")
	})
}

func TestDistanceSixInstanceFailover(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		a := newLinkInstanceWithScan(t, h, 30*time.Second)
		nodes := []*linkInstance{a}
		for range 5 {
			nodes = append(nodes, newLinkInstanceWithScan(t, databasetest.Open(t, h.Backend()), 30*time.Second))
		}
		b, c, d, e, f := nodes[1], nodes[2], nodes[3], nodes[4], nodes[5]
		if _, err := a.store.RenameMorning(t.Context(), "owner-A"); err != nil {
			t.Fatal(err)
		}
		trace := &sendTrace{}
		x := linkedWriter(t, a, trace)
		addHop(t, b, a, a.admin)
		addHop(t, c, b, b.admin)
		addHop(t, d, c, c.admin)
		addHop(t, e, d, d.admin)
		fa := addHop(t, f, a, a.admin)
		awaitRemoteChannel(t, f, x, true)
		grant := linkWriteKey(t, f, x)
		addHop(t, e, f, grant.Key)
		awaitLink(t, func() bool {
			for _, row := range e.links.RemoteCatalog() {
				if row.Channel.ID == x {
					return row.Degree == 2
				}
			}
			return false
		})
		first := base.NewToolCallID()
		requireLinkedSend(t, linkedSend(t.Context(), e, x, first, "short"), 200)
		if _, err := f.store.ToolCall(t.Context(), first); err != nil {
			t.Fatalf("short route not used: %v", err)
		}
		if _, err := d.store.ToolCall(t.Context(), first); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("write also crossed D: %v", err)
		}
		f.request(t, "PUT", "/api/v1/apikeys/"+string(grant.ID), f.admin, `{"channelPermissions":[{"channelID":"`+string(x)+`","readOnly":true}]}`, 200)
		awaitLink(t, func() bool {
			for _, row := range e.links.RemoteCatalog() {
				if row.Channel.ID == x {
					return row.Degree == 2 && row.Permission == 1
				}
			}
			return false
		})
		second := base.NewToolCallID()
		requireLinkedSend(t, linkedSend(t.Context(), e, x, second, "long"), 200)
		if _, err := d.store.ToolCall(t.Context(), second); err != nil {
			t.Fatalf("write did not use D: %v", err)
		}
		if _, err := f.store.ToolCall(t.Context(), second); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("write crossed read-only F: %v", err)
		}
		for _, row := range listedChannels(t, e, e.admin) {
			if row.ID == string(x) && (row.MorningName != "owner-A" || row.MorningID == "") {
				t.Fatalf("wrong owner: %+v", row)
			}
		}
		body := e.request(t, "GET", remotePathForTest(x, "contacts"), e.admin, "", 200)
		if strings.Contains(string(body), "X-Morning-Visited") {
			t.Fatalf("private ancestry leaked: %s", body)
		}
		f.request(t, "DELETE", "/api/v1/remotes/"+fa, f.admin, "", 200)
		awaitLink(t, func() bool {
			for _, row := range e.links.RemoteCatalog() {
				if row.Channel.ID == x {
					return row.Degree == 4
				}
			}
			return false
		})
		e.request(t, "GET", remotePathForTest(x, "contacts"), e.admin, "", 200)
		requireLinkedSend(t, linkedSend(t.Context(), e, x, base.NewToolCallID(), "fallback"), 200)
		assertSendOrder(t, trace, "short", "long", "fallback")
	})
}

// TestDistanceVisitedLoopPublicStatus keeps the three links in the loop connected so B must refuse before forwarding back to A.
func TestDistanceVisitedLoopPublicStatus(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		owner := newLinkInstanceWithScan(t, h, 30*time.Second)
		a := newLinkInstanceWithScan(t, databasetest.Open(t, h.Backend()), 30*time.Second)
		b := newLinkInstanceWithScan(t, databasetest.Open(t, h.Backend()), 30*time.Second)
		c := newLinkInstanceWithScan(t, databasetest.Open(t, h.Backend()), 30*time.Second)
		trace := &sendTrace{}
		x := linkedWriter(t, owner, trace)
		addHop(t, a, owner, owner.admin)
		addHop(t, b, a, a.admin)
		addHop(t, c, b, b.admin)
		awaitRemoteChannel(t, c, x, true)
		awaitWriteTool(t, c, x, true)
		addHop(t, a, c, c.admin)
		awaitRemoteChannel(t, a, x, true)
		gate := &gatedAdvertisements{Channels: a.channels}
		a.links.SetChannels(gate, a.api.LinkHandler())
		requireLinkedSend(t, linkedSend(t.Context(), c, x, base.NewToolCallID(), "control"), 200)
		gate.mu.Lock()
		defer gate.mu.Unlock()
		if err := owner.links.Close(); err != nil {
			t.Fatal(err)
		}
		awaitLink(t, func() bool {
			for _, row := range a.links.RemoteCatalog() {
				if row.Channel.ID == x {
					return row.Degree == 4
				}
			}
			return false
		})
		a.request(t, "GET", remotePathForTest(x, "contacts"), a.admin, "", 503)
		for _, path := range []string{"messages", "call"} {
			for _, stream := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/stream=%t", path, stream), func(t *testing.T) {
					got := linkedSendMode(t.Context(), a, x, base.NewToolCallID(), "loop", path, stream)
					assertSendOrder(t, trace, "control")
					requireLinkedSend(t, got, 503)
				})
			}
		}
	})
}
