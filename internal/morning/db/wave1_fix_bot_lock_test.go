package db_test

import (
	"errors"
	"sync"
	"testing"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

// TestM3BotDeleteAndBindingTransactionIsolation verifies M3:
// Binding a ChatSession or Automation (create or update/rebind) to a Bot MUST re-verify the Bot
// inside the write transaction under lock so concurrent DeleteBot can NEVER leave dangling references.
func TestM3BotDeleteAndBindingTransactionIsolation(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()

		bot1 := seedBot(t, store, "m3-deleted-1", "M3 Deleted 1")
		if err := store.DeleteBot(ctx, bot1.ID); err != nil {
			t.Fatal(err)
		}
		sessErr := store.CreateChatSession(ctx, model.ChatSession{
			ID:    string(base.NewBuiltinSessionID()),
			BotID: string(bot1.ID),
			Name:  "dangling-session",
		})
		if sessErr == nil {
			t.Fatalf("M3 violation: CreateChatSession succeeded for deleted bot %s", bot1.ID)
		}

		now := sqltype.NormalizeTime(time.Now())
		autoRow := model.Automation{
			ID:             base.NewTaskID(),
			BotID:          bot1.ID,
			Subject:        "local_admin",
			Name:           "dangling-auto",
			Trigger:        "manual",
			Events:         sqltype.StringList{},
			SessionRules:   encodeTestJSON(t, []model.SessionRules{}),
			MessageFilters: encodeTestJSON(t, []model.MessageFilter{}),
			Senders:        encodeTestJSON(t, model.SenderSelection{}),
			Action:         encodeTestJSON(t, model.AutomationAction{Kind: "script", Code: "export default () => ({})"}),
			Enabled:        true,
			CreatedAt:      now,
			UpdatedAt:      now,
		}
		if autoErr := store.CreateAutomation(ctx, &autoRow); autoErr == nil {
			t.Fatalf("M3 violation: CreateAutomation succeeded for deleted bot %s", bot1.ID)
		}

		unboundAuto := seedAutomationForBot(t, store, "", "manual", true, time.Time{})
		if rebindErr := store.UpdateAutomation(ctx, unboundAuto.ID, map[string]any{"bot_id": bot1.ID}); rebindErr == nil {
			t.Fatalf("M3 violation: UpdateAutomation rebind succeeded for deleted bot %s", bot1.ID)
		}

		for i := range 6 {
			bot := seedBot(t, store, "m3-race-"+string(rune('a'+i)), "M3 Race")
			var wg sync.WaitGroup
			start := make(chan struct{})
			var delErr, bindErr error
			sessID := string(base.NewBuiltinSessionID())
			autoID := base.NewTaskID()
			var rebindTarget base.TaskID
			if i%3 == 2 {
				rebindTarget = seedAutomationForBot(t, store, "", "manual", true, time.Time{}).ID
			}

			wg.Add(2)
			go func() {
				defer wg.Done()
				<-start
				delErr = store.DeleteBot(ctx, bot.ID)
			}()
			go func() {
				defer wg.Done()
				<-start
				switch i % 3 {
				case 0:
					bindErr = store.CreateChatSession(ctx, model.ChatSession{
						ID:    sessID,
						BotID: string(bot.ID),
						Name:  "race-sess",
					})
				case 1:
					row := model.Automation{
						ID:             autoID,
						BotID:          bot.ID,
						Subject:        "local_admin",
						Name:           "race-auto",
						Trigger:        "manual",
						Events:         sqltype.StringList{},
						SessionRules:   encodeTestJSON(t, []model.SessionRules{}),
						MessageFilters: encodeTestJSON(t, []model.MessageFilter{}),
						Senders:        encodeTestJSON(t, model.SenderSelection{}),
						Action:         encodeTestJSON(t, model.AutomationAction{Kind: "script", Code: "export default () => ({})"}),
						Enabled:        true,
						CreatedAt:      now,
						UpdatedAt:      now,
					}
					bindErr = store.CreateAutomation(ctx, &row)
				case 2:
					bindErr = store.UpdateAutomation(ctx, rebindTarget, map[string]any{"bot_id": bot.ID})
				}
			}()
			close(start)
			wg.Wait()

			if delErr == nil && bindErr == nil {
				t.Fatalf("M3 violation (iter %d): BOTH DeleteBot and binding succeeded, leaving dangling reference!", i)
			}
			if delErr != nil {
				if _, ok := errors.AsType[*model.BotReferenceConflictError](delErr); !ok {
					t.Fatalf("DeleteBot failed with unexpected error: %v", delErr)
				}
			}
		}
	})
}
