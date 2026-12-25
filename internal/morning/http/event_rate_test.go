package http

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	channelservice "github.com/vibeidle/morning/internal/morning/service/channel"
	eventservice "github.com/vibeidle/morning/internal/morning/service/events"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/tunnel"
)

type rateSource struct{ account string }

func (s rateSource) Info(context.Context) (model.Channel, error) {
	return model.Channel{ChannelType: "rpa", AccountID: s.account}, nil
}

// TestChannelEventBatchRateLimit checks the per-Channel whole-batch limit: a Channel over its rate receives 429 and
// none of that batch commits, while another Channel's batches are unaffected.
func TestChannelEventBatchRateLimit(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		hub, err := eventservice.New()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = hub.Close() })
		hub.SetAdmission(store, channelservice.MessageValue)
		channels, err := channelservice.New(4, channelservice.ToolConfig{Timeout: 2 * time.Second, TimeoutMax: time.Minute, RetentionDays: 7, RetentionCount: 1000}, store, nil, hub)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = channels.Close() })
		fixed := time.Now()
		channels.SetEventBatchLimit(1, 2, func() time.Time { return fixed })
		service := &Service{channels: channels}
		router := gin.New()
		router.POST("/api/channel/events", service.channelSession, service.handleReportEvent)
		channels.SetHandler(router)
		connect := func(account string) (base.ChannelID, *tunnel.Session) {
			var id base.ChannelID
			wire := channeltest.Connect(t, channels, rateSource{account: account}, func(_ context.Context, ch model.Channel) (model.Channel, error) { id = ch.ID; return ch, nil })
			return id, wire
		}
		first, firstWire := connect("rpa-1")
		second, secondWire := connect("rpa-2")
		post := func(wire *tunnel.Session, batch int) (int, string) {
			t.Helper()
			body := fmt.Sprintf(`{"events":[{"type":"rpa.tick","data":{"batch":%d,"n":1}},{"type":"rpa.tick","data":{"batch":%d,"n":2}}]}`, batch, batch)
			request, err := http.NewRequestWithContext(ctx, "POST", "http://morning.internal/api/channel/events", bytes.NewReader([]byte(body)))
			if err != nil {
				t.Fatal(err)
			}
			request.Header.Set("Content-Type", "application/json")
			response, err := (&http.Client{Transport: wire.Transport(), Timeout: 2 * time.Second}).Do(request)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			var envelope struct {
				Code string `json:"code"`
			}
			if err := json.UnmarshalRead(response.Body, &envelope); err != nil {
				t.Fatal(err)
			}
			return response.StatusCode, envelope.Code
		}
		committed := func(id base.ChannelID) int64 {
			t.Helper()
			total, err := store.CountEventAdmissions(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			return total
		}
		for batch := range 2 {
			if status, code := post(firstWire, batch); status != http.StatusOK || code != "ok" {
				t.Fatalf("batch %d within the limit = %d %q", batch, status, code)
			}
		}
		if status, code := post(firstWire, 2); status != http.StatusTooManyRequests || code != "common.resource_exhausted" {
			t.Fatalf("over-limit batch = %d %q, want 429 common.resource_exhausted", status, code)
		}
		if got := committed(first); got != 4 {
			t.Fatalf("over-limit batch committed events: %d, want 4", got)
		}
		for batch := range 2 {
			if status, code := post(secondWire, batch); status != http.StatusOK || code != "ok" {
				t.Fatalf("other Channel batch %d = %d %q", batch, status, code)
			}
		}
		if got := committed(second); got != 4 {
			t.Fatalf("other Channel committed %d events, want 4", got)
		}
		fixed = fixed.Add(time.Second)
		if status, code := post(firstWire, 3); status != http.StatusOK || code != "ok" {
			t.Fatalf("batch after refill = %d %q", status, code)
		}
	})
}
