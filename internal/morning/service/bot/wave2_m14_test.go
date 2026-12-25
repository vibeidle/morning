package bot_test

import (
	"context"
	"encoding/json/v2"
	"sync"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	botservice "github.com/vibeidle/morning/internal/morning/service/bot"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

type captureBotEventPub struct {
	mu     sync.Mutex
	events []event.Event
}

func (p *captureBotEventPub) Publish(_ context.Context, ev event.Event) (event.PublishResult, error) {
	p.mu.Lock()
	p.events = append(p.events, ev)
	p.mu.Unlock()
	var res event.PublishResult
	return res, nil
}

// TestWave2M14DisableBotEmitsAdminPendingActionWSEvent verifies M14 (Bot disable side):
// Disabling a Bot that has pending background pending_actions must emit an admin-only
// pending_action.updated WS event carrying a non-empty origin field.
func TestWave2M14DisableBotEmitsAdminPendingActionWSEvent(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		svc := botservice.New(store, nil, nil, nil)
		pub := &captureBotEventPub{}
		svc.SetEventPublisher(pub)

		now := sqltype.NormalizeTime(time.Now())
		b := model.Bot{
			ID:        base.NewBotID(),
			Slug:      "m14-ws-bot",
			Name:      "M14 WS Bot",
			Enabled:   true,
			StopEpoch: 0,
			CreatedAt: now,
			UpdatedAt: now,
		}
		if err := store.CreateBot(ctx, &b); err != nil {
			t.Fatal(err)
		}

		pa, _, err := store.EnqueuePendingAction(ctx, &model.PendingAction{
			RunID:            base.NewRunID(),
			AutomationID:     base.NewTaskID(),
			BotID:            b.ID,
			BotStopEpoch:     0,
			ToolID:           "webhook.manage",
			ToolTitle:        "Pending Action",
			DescriptorDigest: "d-m14",
			ArgsDigest:       "a-m14",
			CreatedAt:        now,
		})
		if err != nil {
			t.Fatal(err)
		}

		summary, err := svc.Disable(ctx, b.ID)
		if err != nil {
			t.Fatalf("Disable err = %v", err)
		}
		if summary.CanceledPendingActions != 1 {
			t.Fatalf("CanceledPendingActions = %d, want 1", summary.CanceledPendingActions)
		}

		found := false
		for _, ev := range pub.events {
			if ev.Type != event.PendingActionUpdated {
				continue
			}
			if ev.ChannelID != "" {
				t.Fatalf("expected admin-only pending_action.updated (channelID empty), got %+v", ev)
			}
			var payload struct {
				ActionID     string `json:"actionID"`
				AutomationID string `json:"automationID"`
				RunID        string `json:"runID"`
				BotID        string `json:"botID"`
				State        string `json:"state"`
				Origin       string `json:"origin"`
			}
			if err := json.Unmarshal(ev.Data, &payload); err == nil &&
				payload.ActionID == string(pa.ID) &&
				payload.BotID == string(b.ID) &&
				payload.AutomationID == string(pa.AutomationID) &&
				payload.RunID == string(pa.RunID) &&
				payload.State == model.PendingActionStateCanceled &&
				payload.Origin != "" {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("M14 violation: DisableBot did not publish pending_action.updated with origin for canceled action %s; events=%+v", pa.ID, pub.events)
		}
	})
}
