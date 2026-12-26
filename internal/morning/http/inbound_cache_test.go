package http

import (
	"encoding/json/v2"
	"fmt"
	"strings"
	"testing"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

func TestInboundShareOfflineTools(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		a, b, c := linkTriple(t, h)
		x := linkedWriter(t, a, &sendTrace{})
		key, err := b.keys.Create(t.Context(), &model.APIKey{Name: "share", MorningAccess: true})
		if err != nil {
			t.Fatal(err)
		}
		remote := addHop(t, a, b, key.Key)
		shareChannels(t, a, remote, x)
		awaitRemoteChannel(t, b, x, true)
		addHop(t, c, b, b.admin)
		awaitRemoteChannel(t, c, x, true)
		awaitWriteTool(t, c, x, true)
		requireLinkedSend(t, linkedSend(t.Context(), c, x, base.NewToolCallID(), "allowed"), 200)

		b.request(t, "PUT", "/api/v1/apikeys/"+string(key.ID), b.admin, `{"morningAccess":false}`, 200)
		awaitLink(t, func() bool { return len(b.links.RemoteCatalog()) == 0 })
		awaitRemoteChannel(t, c, x, false)
		b.request(t, "PUT", "/api/v1/apikeys/"+string(key.ID), b.admin, `{"morningAccess":true}`, 200)
		awaitRemoteChannel(t, b, x, true)
		awaitRemoteChannel(t, c, x, true)
		awaitWriteTool(t, c, x, true)

		if err := a.links.Close(); err != nil {
			t.Fatal(err)
		}
		awaitRemoteChannel(t, b, x, false)
		awaitRemoteChannel(t, c, x, false)
		var tools struct {
			Data ChannelToolSpecsResp `json:"data"`
		}
		raw := b.request(t, "GET", remotePathForTest(x, "tools"), b.admin, "", 200)
		if err := json.Unmarshal(raw, &tools); err != nil {
			t.Fatal(err)
		}
		if tools.Data.Online || len(tools.Data.Items) != 2 {
			t.Fatalf("offline shared tools: %s", raw)
		}
		for _, tool := range tools.Data.Items {
			if tool.Name != "channel.info" && tool.Name != "message.send" {
				t.Fatalf("offline declaration: %+v", tool)
			}
		}
		requireLinkedSend(t, linkedSend(t.Context(), b, x, base.NewToolCallID(), "offline"), 503)
		raw = c.request(t, "GET", remotePathForTest(x, "tools"), c.admin, "", 200)
		if strings.Contains(string(raw), `"message.send"`) {
			t.Fatalf("disconnected write re-advertised downstream: %s", raw)
		}
		requireLinkedSend(t, linkedSend(t.Context(), c, x, base.NewToolCallID(), "downstream-offline"), 503)
		b.request(t, "PUT", "/api/v1/apikeys/"+string(key.ID), b.admin, `{"morningAccess":false}`, 200)
		deadline := time.NewTimer(5 * time.Second)
		defer deadline.Stop()
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		for {
			raw = b.request(t, "GET", remotePathForTest(x, "tools"), b.admin, "", 200)
			if err := json.Unmarshal(raw, &tools); err != nil {
				t.Fatal(err)
			}
			if len(tools.Data.Items) == 0 {
				break
			}
			select {
			case <-deadline.C:
				t.Fatalf("morningAccess revoked after disconnect: declarations must be withdrawn, got %s", raw)
			case <-ticker.C:
			}
		}
		b.request(t, "DELETE", fmt.Sprintf("/api/v1/channels/%s", x), b.admin, "", 200)
		if rows := b.links.RemoteCatalog(); len(rows) != 0 {
			t.Fatalf("deleted shared declarations remain: %+v", rows)
		}
	})
}
