package db_test

import (
	"testing"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestCreateOutboxVerifiesBotActiveAndEpochInTx(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		ch, err := store.EnsureChannel(ctx, "mock", "outbox-bot-epoch")
		if err != nil {
			t.Fatal(err)
		}
		bot := &model.Bot{
			ID:      base.NewBotID(),
			Name:    "Epoch Guard Bot",
			Slug:    "epoch-guard-bot",
			Enabled: true,
		}
		if err := store.CreateBot(ctx, bot); err != nil {
			t.Fatal(err)
		}

		epoch0 := int64(0)
		okTask := &model.Outbox{
			Requested:            model.OutboxRequestedSend,
			AuthorKind:           model.OutboxAuthorRun,
			AuthorID:             string(base.NewRunID()),
			Reason:               "active bot send",
			BotID:                string(bot.ID),
			ExpectedBotStopEpoch: &epoch0,
		}
		if _, err := store.CreateOutbox(ctx, okTask, []model.OutboxTarget{{ChannelID: string(ch.ID), SessionID: "s1"}}, []model.OutboxCandidate{outboxCandidate(t)}); err != nil {
			t.Fatalf("CreateOutbox with active bot & matching epoch failed: %v", err)
		}

		disableRes, err := store.DisableBot(ctx, bot.ID, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if disableRes.Bot.Enabled || disableRes.Bot.StopEpoch != 1 {
			t.Fatalf("unexpected disable result: %+v", disableRes.Bot)
		}

		staleID := string(base.NewOutboxID())
		staleTask := &model.Outbox{
			ID:                   staleID,
			Requested:            model.OutboxRequestedSend,
			AuthorKind:           model.OutboxAuthorRun,
			AuthorID:             string(base.NewRunID()),
			Reason:               "racing stale send",
			BotID:                string(bot.ID),
			ExpectedBotStopEpoch: &epoch0,
		}
		if _, err := store.CreateOutbox(ctx, staleTask, []model.OutboxTarget{{ChannelID: string(ch.ID), SessionID: "s1"}}, []model.OutboxCandidate{outboxCandidate(t)}); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("CreateOutbox after DisableBot = %v, want ErrConflict", err)
		}
		if _, err := store.OutboxTaskWithTargets(ctx, staleID); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("rejected stale Outbox should not exist, got err=%v", err)
		}

		if _, err := store.EnableBot(ctx, bot.ID, time.Now(), nil); err != nil {
			t.Fatal(err)
		}
		staleAfterReenable := &model.Outbox{
			ID:                   string(base.NewOutboxID()),
			Requested:            model.OutboxRequestedSend,
			AuthorKind:           model.OutboxAuthorRun,
			AuthorID:             string(base.NewRunID()),
			Reason:               "stale epoch after re-enable",
			BotID:                string(bot.ID),
			ExpectedBotStopEpoch: &epoch0,
		}
		if _, err := store.CreateOutbox(ctx, staleAfterReenable, []model.OutboxTarget{{ChannelID: string(ch.ID), SessionID: "s1"}}, []model.OutboxCandidate{outboxCandidate(t)}); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("CreateOutbox with stale epoch after re-enable = %v, want ErrConflict", err)
		}
		epoch1 := int64(1)
		freshTask := &model.Outbox{
			Requested:            model.OutboxRequestedSend,
			AuthorKind:           model.OutboxAuthorRun,
			AuthorID:             string(base.NewRunID()),
			Reason:               "fresh epoch send",
			BotID:                string(bot.ID),
			ExpectedBotStopEpoch: &epoch1,
		}
		if _, err := store.CreateOutbox(ctx, freshTask, []model.OutboxTarget{{ChannelID: string(ch.ID), SessionID: "s1"}}, []model.OutboxCandidate{outboxCandidate(t)}); err != nil {
			t.Fatalf("CreateOutbox with fresh epoch=1 failed: %v", err)
		}
	})
}
