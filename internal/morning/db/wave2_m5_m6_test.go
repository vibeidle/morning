package db_test

import (
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// TestWave2M5ApproveClaimAndDisableBotNoDeadlock verifies M5:
// Concurrent ApprovePendingActionClaim and DisableBot must lock in the same order (bots first, then pending_actions)
// so PostgreSQL 18 never hits SQLSTATE 40P01 deadlock.
func TestWave2M5ApproveClaimAndDisableBotNoDeadlock(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		now := sqltype.NormalizeTime(time.Now())
		bot := model.Bot{
			ID:        base.NewBotID(),
			Name:      "M5 Lock Bot",
			Enabled:   true,
			StopEpoch: 0,
			CreatedAt: now,
			UpdatedAt: now,
		}
		if err := store.CreateBot(ctx, &bot); err != nil {
			t.Fatal(err)
		}
		argsJSON, _ := sqltype.ParseJSON([]byte(`{"emoji":"ok"}`))
		pa := model.PendingAction{
			ID:               base.NewPendingActionID(),
			RunID:            base.NewRunID(),
			AutomationID:     base.NewTaskID(),
			BotID:            bot.ID,
			BotStopEpoch:     0,
			ToolID:           "channel.ch_test.react",
			ToolTitle:        "React",
			DescriptorDigest: "desc-m5",
			ArgsJSON:         argsJSON,
			ArgsDigest:       "args-m5",
			State:            model.PendingActionStatePending,
			CreatedAt:        now,
			UpdatedAt:        now,
		}
		if _, _, err := store.EnqueuePendingAction(ctx, &pa); err != nil {
			t.Fatal(err)
		}

		paLocked := make(chan struct{})
		releaseClaim := make(chan struct{})
		var paLockedOnce sync.Once
		var releaseOnce sync.Once
		defer releaseOnce.Do(func() { close(releaseClaim) })

		const cbName = "test:m5_pause_after_pa_lock"
		if err := h.Write().Callback().Query().After("gorm:query").Register(cbName, func(tx *gorm.DB) {
			if tx.Statement == nil || tx.Statement.Table != "pending_actions" {
				return
			}
			if _, ok := tx.Statement.Clauses["FOR"]; !ok {
				return
			}
			paLockedOnce.Do(func() {
				close(paLocked)
				<-releaseClaim
			})
		}); err != nil {
			t.Fatal(err)
		}
		defer func() {
			_ = h.Write().Callback().Query().Remove(cbName)
		}()

		botUpdated := make(chan struct{})
		var botUpdatedOnce sync.Once
		const cbBot = "test:m5_signal_bot_updated"
		if err := h.Write().Callback().Update().After("gorm:update").Register(cbBot, func(tx *gorm.DB) {
			if tx.Statement == nil || tx.Statement.Table != "bots" {
				return
			}
			botUpdatedOnce.Do(func() { close(botUpdated) })
		}); err != nil {
			t.Fatal(err)
		}
		defer func() {
			_ = h.Write().Callback().Update().Remove(cbBot)
		}()

		claimDone := make(chan error, 1)
		disableDone := make(chan error, 1)

		go func() {
			_, err := store.ApprovePendingActionClaim(ctx, db.PendingActionDecisionTxInput{
				ID:                   pa.ID,
				DecidedBy:            "admin",
				RequestID:            "m5-req-1",
				PayloadDigest:        "m5-dig-1",
				LiveDescriptorDigest: "desc-m5",
				CallID:               base.NewToolCallID(),
				Now:                  time.Now(),
			})
			claimDone <- err
		}()

		select {
		case <-paLocked:
			go func() {
				_, err := store.DisableBot(ctx, bot.ID, time.Now())
				disableDone <- err
			}()
			select {
			case <-botUpdated:
			case <-time.After(150 * time.Millisecond):
			}
			releaseOnce.Do(func() { close(releaseClaim) })
		case <-time.After(200 * time.Millisecond):
			go func() {
				_, err := store.DisableBot(ctx, bot.ID, time.Now())
				disableDone <- err
			}()
			releaseOnce.Do(func() { close(releaseClaim) })
		}

		claimErr := <-claimDone
		disableErr := <-disableDone

		if disableErr != nil {
			if strings.Contains(disableErr.Error(), "40P01") || strings.Contains(strings.ToLower(disableErr.Error()), "deadlock") {
				t.Fatalf("M5 violation: DisableBot hit deadlock: %v", disableErr)
			}
			t.Fatalf("DisableBot unexpected err = %v", disableErr)
		}
		if claimErr != nil && (strings.Contains(claimErr.Error(), "40P01") || strings.Contains(strings.ToLower(claimErr.Error()), "deadlock")) {
			t.Fatalf("M5 violation: ApprovePendingActionClaim hit deadlock: %v (disableErr=%v)", claimErr, disableErr)
		}
		if claimErr != nil && !errors.Is(claimErr, errors.ErrConflict) {
			t.Fatalf("ApprovePendingActionClaim err = %v, want nil or ErrConflict", claimErr)
		}
	})
}

// TestWave2M6EnqueueAfterDisableBotRejected verifies M6:
// If DisableBot commits (epoch 0 -> 1, enabled=false) after a Run passed earlier policy checks
// and before EnqueuePendingAction runs, EnqueuePendingAction must verify Bot enabled & stop_epoch
// inside its write transaction (same lock order as DisableBot) and reject the stale-epoch enqueue.
func TestWave2M6EnqueueAfterDisableBotRejected(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		now := sqltype.NormalizeTime(time.Now())
		bot := model.Bot{
			ID:        base.NewBotID(),
			Name:      "M6 Enqueue Bot",
			Enabled:   true,
			StopEpoch: 0,
			CreatedAt: now,
			UpdatedAt: now,
		}
		if err := store.CreateBot(ctx, &bot); err != nil {
			t.Fatal(err)
		}

		disRes, err := store.DisableBot(ctx, bot.ID, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if disRes.StopEpoch != 1 {
			t.Fatalf("expected stop_epoch 1 after DisableBot, got %d", disRes.StopEpoch)
		}

		argsJSON, _ := sqltype.ParseJSON([]byte(`{"emoji":"late"}`))
		stale := model.PendingAction{
			ID:               base.NewPendingActionID(),
			RunID:            base.NewRunID(),
			AutomationID:     base.NewTaskID(),
			BotID:            bot.ID,
			BotStopEpoch:     0,
			ToolID:           "channel.ch_test.react",
			ToolTitle:        "React",
			DescriptorDigest: "desc-m6",
			ArgsJSON:         argsJSON,
			ArgsDigest:       "args-m6",
			State:            model.PendingActionStatePending,
			CreatedAt:        now,
			UpdatedAt:        now,
		}
		saved, created, err := store.EnqueuePendingAction(ctx, &stale)
		if err == nil {
			t.Fatalf("M6 violation: stale epoch=0 enqueue succeeded after DisableBot (epoch=1)! created=%v saved=%+v", created, saved)
		}
		if !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("M6 enqueue err = %v, want ErrConflict", err)
		}

		rows, err := store.ListPendingActions(ctx, []string{model.PendingActionStatePending}, string(bot.ID), 50)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 0 {
			t.Fatalf("M6 violation: stale pending actions count = %d, want 0", len(rows))
		}
	})
}
