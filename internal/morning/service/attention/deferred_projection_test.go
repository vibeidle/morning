package attention_test

import (
	"context"
	"encoding/json/jsontext"
	"sync/atomic"
	"testing"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/attention"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

type stubDeferredCardReader struct {
	cards []model.ActiveDeferredCard
	calls atomic.Int64
}

func (r *stubDeferredCardReader) ActiveDeferredCards(context.Context) ([]model.ActiveDeferredCard, error) {
	r.calls.Add(1)
	return r.cards, nil
}

// TestDeferredCardCallerPermissionsAndReadOnlyBoundary verifies:
//  1. Originating principal sees CanDecide=true / CanAnswer=true on pending cards,
//     while another administrator sees CanDecide=false / CanAnswer=false on the exact same cards.
//  2. Dispatching approval cards always report CanDecide=false for every administrator.
//  3. sessionBotID fallback and questionCreatedAt propagate onto AttentionItem.
//  4. bucket=resolved makes zero calls to ActiveDeferredCards.
func TestDeferredCardCallerPermissionsAndReadOnlyBoundary(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		now := sqltype.NormalizeTime(time.Now().Add(-1 * time.Minute))

		bot := model.Bot{
			ID: base.NewBotID(), Slug: "perm-bot", Name: "Perm Bot", Enabled: true,
			SoulPath: "/bots/perm-bot/SOUL", CreatedAt: now, UpdatedAt: now,
		}
		if err := store.CreateBot(ctx, &bot); err != nil {
			t.Fatal(err)
		}
		sess := model.ChatSession{
			ID: "chat_perm_1", Name: "Perm Chat", BotID: string(bot.ID),
			LastMessageTime: now,
		}
		if err := store.CreateChatSession(ctx, sess); err != nil {
			t.Fatal(err)
		}

		qCreated := sqltype.NormalizeTime(now.Add(10 * time.Second))
		aPendingID := base.NewAgentEntryID()
		aDispID := base.NewAgentEntryID()
		qPendingID := base.NewAgentEntryID()

		reader := &stubDeferredCardReader{
			cards: []model.ActiveDeferredCard{
				{
					SessionID: sess.ID,
					Subject:   "admin_owner",
					CreatedAt: now,
					Approval: &model.ChatApproval{
						ID:        aPendingID,
						SessionID: sess.ID,
						MessageID: "msg_a1",
						ToolID:    "webhook.manage",
						ToolTitle: "Pending Webhook",
						Args:      jsontext.Value(`{"url":"https://example.invalid"}`),
						Status:    model.ChatDeferredStatusPending,
						CreatedAt: now,
					},
				},
				{
					SessionID: sess.ID,
					BotID:     bot.ID,
					Subject:   "admin_owner",
					CreatedAt: now,
					Approval: &model.ChatApproval{
						ID:        aDispID,
						SessionID: sess.ID,
						MessageID: "msg_a2",
						BotID:     bot.ID,
						ToolID:    "webhook.manage",
						ToolTitle: "Dispatching Webhook",
						Args:      jsontext.Value(`{"url":"https://example.invalid"}`),
						Status:    model.ChatDeferredStatusDispatching,
						CreatedAt: now,
					},
				},
				{
					SessionID: sess.ID,
					Subject:   "admin_owner",
					CreatedAt: qCreated,
					Question: &model.ChatQuestion{
						ID:        qPendingID,
						SessionID: sess.ID,
						MessageID: "msg_q1",
						Questions: []model.Question{{
							ID:       "q1",
							Header:   "Choose",
							Question: "Continue?",
							Type:     "single",
							Options:  []model.QuestionOption{{ID: "y", Label: "Yes"}, {ID: "n", Label: "No"}},
						}},
						Status: model.ChatDeferredStatusPending,
					},
				},
			},
		}

		attSvc := attention.New(store, attTestAccounts{}, nil, reader)

		if _, err := attSvc.List(ctx, "admin_owner", attention.Query{Bucket: attention.BucketResolved}); err != nil {
			t.Fatal(err)
		}
		if got := reader.calls.Load(); got != 0 {
			t.Fatalf("bucket=resolved called ActiveDeferredCards %d times, want 0", got)
		}

		ownerRes, err := attSvc.List(ctx, "admin_owner", attention.Query{Bucket: attention.BucketAll})
		if err != nil {
			t.Fatal(err)
		}
		if ownerRes.Counts.Action != 2 || ownerRes.Counts.Question != 1 {
			t.Fatalf("owner counts = %+v, want action=2 question=1", ownerRes.Counts)
		}
		byID := map[string]attention.Item{}
		for _, it := range ownerRes.Items {
			byID[it.ID] = it
		}
		if p := byID[string(aPendingID)]; p.ChatApproval == nil || !p.ChatApproval.CanDecide || p.BotID != string(bot.ID) || p.ChatApproval.BotID != bot.ID {
			t.Fatalf("owner pending approval = %+v, want CanDecide=true & fallback BotID=%s", p, bot.ID)
		}
		if d := byID[string(aDispID)]; d.ChatApproval == nil || d.ChatApproval.CanDecide {
			t.Fatalf("owner dispatching approval = %+v, want CanDecide=false", d)
		}
		if q := byID[string(qPendingID)]; q.ChatQuestion == nil || !q.ChatQuestion.CanAnswer || q.BotID != string(bot.ID) || !q.CreatedAt.Equal(qCreated) {
			t.Fatalf("owner pending question = %+v, want CanAnswer=true, BotID=%s, CreatedAt=%v", q, bot.ID, qCreated)
		}

		otherRes, err := attSvc.List(ctx, "admin_other", attention.Query{Bucket: attention.BucketAll})
		if err != nil {
			t.Fatal(err)
		}
		otherByID := map[string]attention.Item{}
		for _, it := range otherRes.Items {
			otherByID[it.ID] = it
		}
		if p := otherByID[string(aPendingID)]; p.ChatApproval == nil || p.ChatApproval.CanDecide {
			t.Fatalf("other admin pending approval = %+v, want CanDecide=false", p)
		}
		if d := otherByID[string(aDispID)]; d.ChatApproval == nil || d.ChatApproval.CanDecide {
			t.Fatalf("other admin dispatching approval = %+v, want CanDecide=false", d)
		}
		if q := otherByID[string(qPendingID)]; q.ChatQuestion == nil || q.ChatQuestion.CanAnswer {
			t.Fatalf("other admin pending question = %+v, want CanAnswer=false", q)
		}
	})
}
