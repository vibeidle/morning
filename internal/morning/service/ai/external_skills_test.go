package ai

import (
	"context"
	"slices"
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestExternalSkillsLifecyclePaginationAndNormalization(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		svc := New(store, nil, nil, nil)
		chID := base.NewChannelID()
		chSkillID := base.SkillID("channel." + string(chID) + ".triage")
		chOnlyID := base.SkillID("channel." + string(chID) + ".discord-only")

		pluginList := []model.Skill{
			{
				ID:          base.SkillID("acme.triage"),
				Name:        "Acme Triage",
				Description: "Plugin triage",
				Content:     "PLUGIN_TRIAGE_BODY",
				Source:      model.SkillSourcePlugin,
				Origin:      "acme",
				OriginID:    "acme",
				ReadOnly:    true,
			},
			{
				ID:          base.SkillID("acme.unique-plugin"),
				Name:        "Acme Unique",
				Description: "Only in acme",
				Content:     "ACME_UNIQUE_BODY",
				Source:      model.SkillSourcePlugin,
				Origin:      "acme",
				OriginID:    "acme",
				ReadOnly:    true,
			},
		}
		channelList := []model.Skill{
			{
				ID:          chSkillID,
				Name:        "Discord Triage",
				Description: "Channel triage",
				Content:     "CHANNEL_TRIAGE_BODY",
				Source:      model.SkillSourceChannel,
				Origin:      "Discord",
				OriginID:    string(chID),
				ReadOnly:    true,
				Offline:     true,
			},
			{
				ID:          chOnlyID,
				Name:        "Discord Only",
				Description: "Only in channel",
				Content:     "CHANNEL_ONLY_BODY",
				Source:      model.SkillSourceChannel,
				Origin:      "Discord",
				OriginID:    string(chID),
				ReadOnly:    true,
				Offline:     false,
			},
		}

		svc.SetExternalSkills(
			func(context.Context) ([]model.Skill, error) { return slices.Clone(pluginList), nil },
			func(context.Context) ([]model.Skill, error) { return slices.Clone(channelList), nil },
		)

		svc.RegisterBuiltinSkill(model.Skill{ID: "builtin-guide", Name: "Builtin", Content: "BUILTIN_BODY"})
		if err := svc.CreateSkill(ctx, &model.Skill{ID: "user-guide", Name: "User", Content: "USER_BODY", Source: model.SkillSourceUser}); err != nil {
			t.Fatal(err)
		}
		if err := svc.CreateSkill(ctx, &model.Skill{ID: "agent-guide", Name: "Agent", Content: "AGENT_BODY", Source: model.SkillSourceAgent}); err != nil {
			t.Fatal(err)
		}

		for _, dotted := range []base.SkillID{"acme.custom", chSkillID} {
			if err := svc.CreateSkill(ctx, &model.Skill{ID: dotted, Name: "X", Content: "Y"}); !errors.Is(err, errors.ErrInvalidArgument) {
				t.Fatalf("CreateSkill(%q) = %v, want ErrInvalidArgument", dotted, err)
			}
		}

		orphanID := base.SkillID("ghost.stale")
		if err := store.CreateSkill(ctx, &model.Skill{ID: orphanID, Source: model.SkillSourcePlugin, Disabled: true}); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.Skill(ctx, orphanID); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("orphan overlay surfaced in Skill(): %v, want ErrNotFound", err)
		}

		var allIDs []base.SkillID
		after := ""
		for {
			page, err := svc.Skills(ctx, model.Page{After: after, Limit: 2})
			if err != nil {
				t.Fatalf("Skills(after=%q): %v", after, err)
			}
			for _, item := range page {
				allIDs = append(allIDs, item.ID)
			}
			if len(page) < 2 {
				break
			}
			after = string(page[len(page)-1].ID)
		}
		wantIDs := []base.SkillID{
			"acme.triage",
			"acme.unique-plugin",
			"agent-guide",
			"builtin-guide",
			chSkillID,
			chOnlyID,
			"user-guide",
		}
		slices.Sort(wantIDs)
		if !slices.Equal(allIDs, wantIDs) {
			t.Fatalf("paginated IDs = %v, want %v", allIDs, wantIDs)
		}

		lastTwo, err := svc.Skills(ctx, model.Page{Before: database.KeyPageEnd, Limit: 2})
		if err != nil {
			t.Fatalf("Skills(before=END): %v", err)
		}
		if len(lastTwo) != 2 || lastTwo[0].ID != wantIDs[len(wantIDs)-2] || lastTwo[1].ID != wantIDs[len(wantIDs)-1] {
			t.Fatalf("before=END got %v, want %v", lastTwo, wantIDs[len(wantIDs)-2:])
		}

		newName := "Hacked"
		if _, err := svc.UpdateSkill(ctx, "acme.triage", &newName, nil, nil, nil); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("UpdateSkill external name = %v, want ErrInvalidArgument", err)
		}
		if err := svc.DeleteSkill(ctx, "acme.triage"); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("DeleteSkill external = %v, want ErrInvalidArgument", err)
		}
		if _, err := svc.ResetSkill(ctx, "acme.triage"); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("ResetSkill external = %v, want ErrInvalidArgument", err)
		}

		disabledTrue := true
		disabledSkill, err := svc.UpdateSkill(ctx, "acme.triage", nil, nil, nil, &disabledTrue)
		if err != nil || !disabledSkill.Disabled || !disabledSkill.ReadOnly || disabledSkill.Content != "PLUGIN_TRIAGE_BODY" || disabledSkill.Origin != "acme" {
			t.Fatalf("disable external skill: got %+v, err=%v", disabledSkill, err)
		}
		overlayRow, err := store.Skill(ctx, "acme.triage")
		if err != nil || !overlayRow.Disabled || overlayRow.Source != model.SkillSourcePlugin || overlayRow.Content != "" || overlayRow.Name != "" {
			t.Fatalf("external overlay row = %+v, err=%v", overlayRow, err)
		}

		resolved, err := svc.ResolveSkills(ctx, []base.SkillID{"acme.triage", chSkillID})
		if err != nil || resolved != "CHANNEL_TRIAGE_BODY" {
			t.Fatalf("ResolveSkills(disabled plugin + channel) = %q, err=%v", resolved, err)
		}
		if _, err := svc.ResolveSkills(ctx, []base.SkillID{"unique-plugin"}); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("ResolveSkills must NOT resolve bare external name, got err=%v", err)
		}

		disabledFalse := false
		reenabled, err := svc.UpdateSkill(ctx, "acme.triage", nil, nil, nil, &disabledFalse)
		if err != nil || reenabled.Disabled || !reenabled.UpdatedAt.IsZero() {
			t.Fatalf("re-enable external skill: got %+v, err=%v", reenabled, err)
		}
		if _, err := store.Skill(ctx, "acme.triage"); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("expected external overlay pruned on re-enable, got err=%v", err)
		}
	})
}
