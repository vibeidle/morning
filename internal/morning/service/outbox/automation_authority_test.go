package outbox

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"

	"gorm.io/gorm"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
)

type automationAccounts struct{ principal auth.Principal }

func (a *automationAccounts) Get(context.Context, string) (*auth.Principal, error) {
	return &a.principal, nil
}

// Current grants are checked at send time; a sent target without a committed result is never replayed.
func TestAutomationDeliveryRevocationAndUnknownOutcome(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		ch := seedChannel(t, store, "authority")
		var sent atomic.Int64
		source := newQueueSource(t, func(_ context.Context, r channelclient.SendReq) (channelclient.SendResp, error) {
			sent.Add(1)
			return sentResult(r, "sent"), nil
		})
		accounts := &automationAccounts{principal: auth.Principal{Kind: auth.APIKey, APIKeyID: "key", ChannelPermissions: []base.ChannelPermission{{ChannelID: string(ch)}}}}
		service := newTestService(t, store, source)
		service.SetAccounts(accounts)
		enqueue := func() model.OutboxTarget {
			t.Helper()
			draft := draftInput([]model.OutboxTarget{{ChannelID: string(ch), SessionID: "X"}}, "reply")
			draft.Requested, draft.AuthorKind, draft.AutomationID, draft.Authorized, draft.Reason = model.OutboxRequestedSend, model.OutboxAuthorRun, "automation", true, "reply"
			if _, err := service.CreateTask(ctx, draft); err != nil {
				t.Fatal(err)
			}
			target, err := store.ClaimOutboxNext(ctx, string(ch))
			if err != nil || target == nil {
				t.Fatalf("claim = %+v %v", target, err)
			}
			return *target
		}
		allowed := enqueue()
		service.execute(ctx, allowed)
		if detail, err := store.OutboxTaskWithTargets(ctx, allowed.OutboxID); err != nil || detail.Targets[0].Status != model.OutboxTargetStatusDone || sent.Load() != 1 {
			t.Fatalf("allowed delivery = %+v %v sends=%d", detail, err, sent.Load())
		}
		uncertain := enqueue()
		attempt, cancel := context.WithCancel(ctx)
		defer cancel()
		hook := "uncertain_automation_result"
		if err := handle.Write().Callback().Update().Before("gorm:update").Register(hook, func(tx *gorm.DB) {
			if tx.Statement.Table == "outbox_targets" {
				cancel()
				tx.AddError(fmt.Errorf("synthetic lost completion"))
			}
		}); err != nil {
			t.Fatal(err)
		}
		service.execute(attempt, uncertain)
		if err := handle.Write().Callback().Update().Remove(hook); err != nil {
			t.Fatal(err)
		}
		if sent.Load() != 2 {
			t.Fatalf("uncertain send did not reach source: %d", sent.Load())
		}
		restarted := newTestService(t, store, source)
		restarted.SetAccounts(accounts)
		if err := restarted.Initialize(ctx); err != nil {
			t.Fatal(err)
		}
		if target, err := store.ClaimOutboxNext(ctx, string(ch)); err != nil || target != nil {
			t.Fatalf("uncertain send was offered for replay: %+v %v", target, err)
		}
		detail, err := store.OutboxTaskWithTargets(ctx, uncertain.OutboxID)
		if err != nil || detail.Targets[0].Status != model.OutboxTargetStatusFailed {
			t.Fatalf("unknown outcome not interrupted: %+v %v", detail, err)
		}
		revoked := enqueue()
		accounts.principal.ChannelPermissions = nil
		service.execute(ctx, revoked)
		detail, err = store.OutboxTaskWithTargets(ctx, revoked.OutboxID)
		if err != nil || detail.Targets[0].Status != model.OutboxTargetStatusFailed || sent.Load() != 2 {
			t.Fatalf("revoked delivery reached source: %+v %v sends=%d", detail, err, sent.Load())
		}
	})
}
