package task

import (
	"strings"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestAutomationGovernanceFieldsValidationAndDefaults(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		ch, err := store.EnsureChannel(ctx, "test", "gov-ch")
		if err != nil {
			t.Fatal(err)
		}
		now := sqltype.NormalizeTime(time.Now())
		botRow := model.Bot{
			ID:        base.NewBotID(),
			Slug:      "gov-bot",
			Name:      "Gov Bot",
			Enabled:   true,
			SoulPath:  "/bots/gov-bot/SOUL",
			CreatedAt: now,
			UpdatedAt: now,
		}
		if err := store.CreateBot(ctx, &botRow); err != nil {
			t.Fatal(err)
		}

		svc := New(store, activeHistoryAccounts{}, nil, nil, nil, nil, 0)
		name := "auto-reply"
		triggerMsg := "message"
		triggerCron := "cron"
		cronSpec := "*/5 * * * *"
		permFull := model.ChatPermissionFullAccess
		permRO := model.ChatPermissionReadOnly
		recent := int64(10)
		rules := []model.SessionRules{{ChannelID: ch.ID, SessionIDs: []string{"room-1"}}}
		action := model.AutomationAction{Kind: "script", Code: "export default () => ({})"}

		badMode := "invalid_mode"
		if _, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:           &name,
			PermissionMode: &badMode,
			Action:         &action,
		}); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("invalid permissionMode err = %v, want ErrInvalidArgument", err)
		}

		missingBot := base.NewBotID()
		if _, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:   &name,
			BotID:  &missingBot,
			Action: &action,
		}); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("missing botID err = %v, want ErrNotFound", err)
		}

		defaulted, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:         &name,
			Trigger:      &triggerMsg,
			SessionRules: &rules,
			Action:       &action,
		})
		if err != nil {
			t.Fatalf("Create default permissionMode automation: %v", err)
		}
		if defaulted.PermissionMode != model.ChatPermissionStandard {
			t.Fatalf("default permissionMode = %q, want %q", defaulted.PermissionMode, model.ChatPermissionStandard)
		}

		created, err := svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:           &name,
			BotID:          &botRow.ID,
			Trigger:        &triggerMsg,
			SessionRules:   &rules,
			PermissionMode: &permFull,
			RecentMessages: &recent,
			Action:         &action,
		})
		if err != nil {
			t.Fatalf("Create valid message automation: %v", err)
		}
		if created.BotID != botRow.ID || created.PermissionMode != permFull || created.RecentMessages != 10 {
			t.Fatalf("governance fields not persisted: %+v", created)
		}

		updated, err := svc.Update(ctx, auth.LocalAdmin, created.ID, model.AutomationChanges{
			Trigger:        &triggerCron,
			Cron:           &cronSpec,
			PermissionMode: &permRO,
		})
		if err != nil {
			t.Fatalf("Update to cron+read_only: %v", err)
		}
		if updated.PermissionMode != permRO {
			t.Fatalf("updated permissionMode = %q, want %q", updated.PermissionMode, permRO)
		}

		badSenders := model.SenderSelection{Allow: []string{"uid_invalid_1"}}
		_, err = svc.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:         &name,
			Trigger:      &triggerMsg,
			SessionRules: &rules,
			Senders:      &badSenders,
			Action:       &action,
		})
		if !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("invalid sender URI err = %v, want ErrInvalidArgument", err)
		}
		if !strings.Contains(err.Error(), "uid_invalid_1") || !strings.Contains(err.Error(), "morning://channels/") {
			t.Fatalf("invalid sender URI error = %q, want both invalid value and format hint", err.Error())
		}
	})
}
