package outbox

import (
	"context"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestCreateTaskVerifiesBotStopEpochInTx(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		ch := seedChannel(t, store, "a4-bot-epoch")
		svc := newTestService(t, store, newQueueSource(t, func(_ context.Context, r channelclient.SendReq) (channelclient.SendResp, error) {
			return sentResult(r, "sent"), nil
		}))
		svc.SetAccounts(&automationAccounts{principal: auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin}})

		bot := &model.Bot{
			ID:      base.NewBotID(),
			Name:    "Outbox Epoch Bot",
			Slug:    "outbox-epoch-bot",
			Enabled: true,
		}
		if err := store.CreateBot(ctx, bot); err != nil {
			t.Fatal(err)
		}

		epoch0 := int64(0)
		makeSend := func(epoch *int64) model.OutboxDraft {
			return model.OutboxDraft{
				Targets:      []model.OutboxTarget{{ChannelID: string(ch), SessionID: "room-a4"}},
				Candidates:   []model.OutboxCandidateDraft{{Contents: textContents("hello")}},
				Requested:    model.OutboxRequestedSend,
				Reason:       "auto reply",
				AuthorKind:   model.OutboxAuthorRun,
				AuthorID:     string(base.NewRunID()),
				BotID:        string(bot.ID),
				BotStopEpoch: epoch,
				Authorized:   true,
				Priority:     100,
				Subject:      auth.LocalAdmin,
			}
		}

		created, err := svc.CreateTask(ctx, makeSend(&epoch0))
		if err != nil {
			t.Fatalf("CreateTask with active Bot & epoch=0 failed: %v", err)
		}
		if created.Status != model.OutboxStatusPending {
			t.Fatalf("expected auto-send status=pending, got %q", created.Status)
		}

		if _, err := store.DisableBot(ctx, bot.ID, time.Now()); err != nil {
			t.Fatal(err)
		}

		if _, err := svc.CreateTask(ctx, makeSend(&epoch0)); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("CreateTask after DisableBot = %v, want ErrConflict", err)
		}
	})
}
