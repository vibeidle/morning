package pipeline

import (
	"encoding/json/jsontext"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/event"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	entityservice "github.com/vibeidle/morning/internal/morning/service/entity"
	"github.com/vibeidle/morning/internal/morning/service/events"
	"github.com/vibeidle/morning/pkg/database"
)

func TestWebhookSessionRulesLabelsHotRefresh(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		ch, err := store.EnsureChannel(ctx, "discord", "wh-labels")
		if err != nil {
			t.Fatal(err)
		}

		var delivered atomic.Int32
		deliveredCh := make(chan struct{}, 4)
		receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			delivered.Add(1)
			select {
			case deliveredCh <- struct{}{}:
			default:
			}
			w.WriteHeader(http.StatusOK)
		}))
		defer receiver.Close()

		hub, err := events.New()
		if err != nil {
			t.Fatal(err)
		}
		defer hub.Close()

		svc := New(store, hub)
		if err := svc.Start(ctx); err != nil {
			t.Fatal(err)
		}
		defer svc.Close()

		entSvc := entityservice.New(store)
		entSvc.OnLabelsChanged(svc.InvalidateLabels)

		urlStr := receiver.URL
		evList := []string{"message.created"}
		scope := model.WebhookScope{Channels: []model.SessionRules{{ChannelID: ch.ID, Labels: []string{"售前"}}}}
		if _, err := svc.SaveWebhook(ctx, "", model.WebhookChanges{
			URL:    &urlStr,
			Events: &evList,
			Scope:  &scope,
		}); err != nil {
			t.Fatal(err)
		}

		ev := event.Event{
			ChannelID: string(ch.ID),
			Type:      "message.created",
			Data:      jsontext.Value(`{"sessionID":"sales-grp@group"}`),
			Time:      time.Now().UTC(),
		}

		if _, err := hub.Publish(ctx, ev); err != nil {
			t.Fatal(err)
		}
		time.Sleep(80 * time.Millisecond)
		if got := delivered.Load(); got != 0 {
			t.Fatalf("unlabeled session should not trigger webhook, got %d deliveries", got)
		}

		grpURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindGroup, "sales-grp@group")
		if _, err := entSvc.Annotate(ctx, model.IdentityAnnotateInput{
			URIs:      []string{grpURI},
			AddLabels: []string{"售前"},
		}); err != nil {
			t.Fatal(err)
		}

		if _, err := hub.Publish(ctx, ev); err != nil {
			t.Fatal(err)
		}
		select {
		case <-deliveredCh:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for labeled session webhook delivery")
		}
		if got := delivered.Load(); got != 1 {
			t.Fatalf("labeled session should trigger webhook once, got %d deliveries", got)
		}
	})
}
