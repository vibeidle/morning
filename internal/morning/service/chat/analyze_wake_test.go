package chat

import (
	"context"
	"strings"
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/analyze"
	"github.com/vibeidle/morning/internal/morning/service/events"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

type summarizeWakeChannels struct {
	ch   model.Channel
	sess model.Session
}

func (c summarizeWakeChannels) GetChannel(_ context.Context, id string) (model.Channel, error) {
	if string(c.ch.ID) != id {
		return model.Channel{}, errors.ErrNotFound
	}
	return c.ch, nil
}

func (c summarizeWakeChannels) GetSession(_ context.Context, _ base.ChannelID, key string) (model.Session, error) {
	if c.sess.ID == key {
		return c.sess, nil
	}
	return model.Session{}, errors.ErrNotFound
}

func (c summarizeWakeChannels) ListMessages(_ context.Context, _ base.ChannelID, _ model.MessageQuery) (model.MessagePage, error) {
	return model.MessagePage{}, nil
}

type storeOneOffAdmissions struct{ store *db.Store }

func (a storeOneOffAdmissions) AdmitOneOff(ctx context.Context, row model.RunAssignment, bind db.BindDestinations) (model.RunAssignment, error) {
	return a.store.AdmitAssignment(ctx, row, bind)
}

func TestAnalyzeSummarizeChatOriginTriggersDeliverWake(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		var sawWakePrompt bool
		f := newTurnFixture(t, store, h, func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			for _, m := range req.Messages {
				for _, p := range m.Parts {
					if strings.Contains(p.Text, "run_") {
						sawWakePrompt = true
					}
				}
			}
			return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "分析总结已完成，已整理报告。")}, nil
		})
		hub, err := events.New()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = hub.Close() })

		ch, err := store.EnsureChannel(t.Context(), "discord", "wake-acct")
		if err != nil {
			t.Fatal(err)
		}
		svc := analyze.New(
			summarizeWakeChannels{ch: ch, sess: model.Session{ID: "vip_group", ChannelID: ch.ID, Name: "VIP群"}},
			nil,
			nil,
			nil,
			storeOneOffAdmissions{store: store},
			nil,
		)
		origin := model.RunOrigin{Kind: model.RunOriginChat, Subject: f.subject, SessionID: f.ref.SessionID}
		run, err := svc.Summarize(t.Context(), f.subject, origin, analyze.SummarizeInput{
			ChannelID: ch.ID,
			SessionID: "vip_group",
			Focus:     "客户反馈",
		})
		if err != nil {
			t.Fatalf("Summarize: %v", err)
		}

		delivery, err := store.ChatRunDelivery(t.Context(), f.ref.SessionID, run.ID)
		if err != nil || delivery.Status != "pending" {
			t.Fatalf("expected pending chat_run_deliveries row, got %+v (%v)", delivery, err)
		}

		run.Status = "succeeded"
		if err := f.service.Listen(t.Context(), hub, &staticRuns{run: run}); err != nil {
			t.Fatal(err)
		}
		if _, err := hub.Publish(t.Context(), runFinished(t, run.ID, "succeeded", origin)); err != nil {
			t.Fatal(err)
		}

		rows := settled(t, f, 2)
		if !sawWakePrompt {
			t.Fatalf("expected Chat wake turn to see Run ID in prompt, rows=%+v", rows)
		}
		foundReply := false
		for _, r := range rows {
			if strings.Contains(r.Content, "分析总结已完成") {
				foundReply = true
			}
		}
		if !foundReply {
			t.Fatalf("expected Chat wake reply after summarize run finished, rows=%+v", rows)
		}
	})
}
