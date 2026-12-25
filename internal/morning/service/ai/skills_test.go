package ai

import (
	"slices"
	"sync"
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestBuiltinSkillCatalogOverlayLifecycle(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		svc := New(store, nil, nil, nil)
		def := model.Skill{
			ID:          base.SkillID("analyze-summary"),
			Name:        "Analyze Summary",
			Description: "Default analysis guide",
			Content:     "# Default body",
		}
		svc.RegisterBuiltinSkill(def)

		got, err := svc.Skill(ctx, def.ID)
		if err != nil {
			t.Fatalf("Skill builtin default: %v", err)
		}
		if got.Source != model.SkillSourceBuiltin || got.Disabled || got.Overridden || !got.CreatedAt.IsZero() || !got.UpdatedAt.IsZero() {
			t.Fatalf("unmodified builtin mismatch: %+v", got)
		}
		if _, err := store.Skill(ctx, def.ID); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("expected no DB row for unmodified builtin, got err=%v", err)
		}

		err = svc.CreateSkill(ctx, &model.Skill{ID: def.ID, Name: "dup", Content: "body"})
		if !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("CreateSkill with builtin ID = %v, want ErrConflict", err)
		}

		err = svc.DeleteSkill(ctx, def.ID)
		if !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("DeleteSkill builtin = %v, want ErrInvalidArgument", err)
		}

		customContent := "# Customized body"
		updated, err := svc.UpdateSkill(ctx, def.ID, nil, nil, &customContent, nil)
		if err != nil {
			t.Fatalf("UpdateSkill builtin override: %v", err)
		}
		if updated.Source != model.SkillSourceBuiltin || !updated.Overridden || updated.Disabled || updated.Content != customContent || updated.Name != def.Name || updated.Description != def.Description || updated.UpdatedAt.IsZero() {
			t.Fatalf("overridden builtin mismatch: %+v", updated)
		}
		rawOverlay, err := store.Skill(ctx, def.ID)
		if err != nil || rawOverlay.Source != model.SkillSourceBuiltin {
			t.Fatalf("expected DB overlay with source=builtin, row=%+v err=%v", rawOverlay, err)
		}

		restored, err := svc.UpdateSkill(ctx, def.ID, nil, nil, &def.Content, nil)
		if err != nil {
			t.Fatalf("UpdateSkill back to exact default: %v", err)
		}
		if restored.Overridden || restored.Disabled || restored.Source != model.SkillSourceBuiltin || !restored.UpdatedAt.IsZero() {
			t.Fatalf("expected editing back to default to clear overlay, got %+v", restored)
		}
		if _, err := store.Skill(ctx, def.ID); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("expected redundant DB overlay row to be removed, got err=%v", err)
		}

		disabledTrue := true
		updated, err = svc.UpdateSkill(ctx, def.ID, nil, nil, &customContent, &disabledTrue)
		if err != nil {
			t.Fatalf("UpdateSkill custom + disabled: %v", err)
		}
		if !updated.Overridden || !updated.Disabled || updated.Source != model.SkillSourceBuiltin {
			t.Fatalf("expected overridden+disabled builtin, got %+v", updated)
		}

		resetWhileDisabled, err := svc.ResetSkill(ctx, def.ID)
		if err != nil {
			t.Fatalf("ResetSkill while disabled: %v", err)
		}
		if resetWhileDisabled.Overridden || !resetWhileDisabled.Disabled || resetWhileDisabled.Content != def.Content || resetWhileDisabled.Source != model.SkillSourceBuiltin {
			t.Fatalf("ResetSkill must restore defaults while preserving disabled=true: %+v", resetWhileDisabled)
		}

		disabledFalse := false
		reenabled, err := svc.UpdateSkill(ctx, def.ID, nil, nil, nil, &disabledFalse)
		if err != nil {
			t.Fatalf("UpdateSkill re-enable unmodified builtin: %v", err)
		}
		if reenabled.Overridden || reenabled.Disabled || !reenabled.UpdatedAt.IsZero() {
			t.Fatalf("re-enabling unmodified builtin should remove overlay: %+v", reenabled)
		}
		if _, err := store.Skill(ctx, def.ID); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("expected DB row removed after re-enabling unmodified builtin, got %v", err)
		}

		idempotentReset, err := svc.ResetSkill(ctx, def.ID)
		if err != nil || idempotentReset.Overridden || idempotentReset.Disabled || idempotentReset.Source != model.SkillSourceBuiltin {
			t.Fatalf("idempotent ResetSkill mismatch: row=%+v err=%v", idempotentReset, err)
		}

		userSkill := &model.Skill{ID: base.SkillID("reply_style"), Name: "Reply Style", Content: "Keep it brief."}
		if err := svc.CreateSkill(ctx, userSkill); err != nil {
			t.Fatalf("CreateSkill user: %v", err)
		}
		if userSkill.Source != model.SkillSourceUser || userSkill.Overridden {
			t.Fatalf("default user skill source mismatch: %+v", userSkill)
		}

		if err := svc.CreateSkill(ctx, &model.Skill{ID: base.SkillID("bad_src"), Name: "Bad", Content: "x", Source: model.SkillSourceBuiltin}); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("CreateSkill source=builtin = %v, want ErrInvalidArgument", err)
		}
		if err := svc.CreateSkill(ctx, &model.Skill{ID: base.SkillID("unknown_src"), Name: "Bad", Content: "x", Source: "plugin"}); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("CreateSkill unknown source = %v, want ErrInvalidArgument", err)
		}

		if _, err := svc.ResetSkill(ctx, userSkill.ID); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("ResetSkill user skill = %v, want ErrInvalidArgument", err)
		}
		if _, err := svc.ResetSkill(ctx, base.SkillID("does_not_exist")); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("ResetSkill missing skill = %v, want ErrNotFound", err)
		}
	})
}

func TestSkillsPaginationMergesBuiltinAndDBRows(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		svc := New(store, nil, nil, nil)
		svc.RegisterBuiltinSkill(model.Skill{
			ID:      base.SkillID("analyze-summary"),
			Name:    "Analyze Summary",
			Content: "Builtin default",
		})
		for _, row := range []model.Skill{
			{ID: base.SkillID("reply_style"), Name: "Reply", Content: "Brief.", Source: model.SkillSourceUser},
			{ID: base.SkillID("z_style"), Name: "Z Style", Content: "Detailed.", Source: model.SkillSourceAgent},
		} {
			r := row
			if err := svc.CreateSkill(ctx, &r); err != nil {
				t.Fatalf("CreateSkill %s: %v", r.ID, err)
			}
		}

		verifyOrder := func(label string, wantOverridden bool) {
			t.Helper()
			want := []string{"analyze-summary", "reply_style", "z_style"}

			for _, tc := range []struct {
				name string
				page model.Page
			}{
				{name: "default page", page: model.Page{}},
				{name: "limit=100", page: model.Page{Limit: 100}},
			} {
				fullRows, err := svc.Skills(ctx, tc.page)
				if err != nil {
					t.Fatalf("%s %s: %v", label, tc.name, err)
				}
				fullIDs := make([]string, 0, len(fullRows))
				for _, r := range fullRows {
					fullIDs = append(fullIDs, string(r.ID))
				}
				if !slices.Equal(fullIDs, want) {
					t.Fatalf("%s %s IDs = %v, want %v (no duplicates)", label, tc.name, fullIDs, want)
				}
				if fullRows[0].Overridden != wantOverridden {
					t.Fatalf("%s %s analyze-summary Overridden = %v, want %v", label, tc.name, fullRows[0].Overridden, wantOverridden)
				}
			}

			var ids []string
			after := ""
			for range 5 {
				rows, err := svc.Skills(ctx, model.Page{After: after, Limit: 1})
				if err != nil {
					t.Fatalf("%s forward page after=%q: %v", label, after, err)
				}
				if len(rows) == 0 {
					break
				}
				ids = append(ids, string(rows[0].ID))
				after = string(rows[0].ID)
			}
			if !slices.Equal(ids, want) {
				t.Fatalf("%s forward IDs = %v, want %v", label, ids, want)
			}

			lastPage, err := svc.Skills(ctx, model.Page{Before: database.KeyPageEnd, Limit: 2})
			if err != nil {
				t.Fatalf("%s before=END: %v", label, err)
			}
			if len(lastPage) != 2 || lastPage[0].ID != "reply_style" || lastPage[1].ID != "z_style" {
				t.Fatalf("%s before=END limit=2 = %+v", label, lastPage)
			}

			beforeReply, err := svc.Skills(ctx, model.Page{Before: "reply_style", Limit: 1})
			if err != nil {
				t.Fatalf("%s before=reply_style: %v", label, err)
			}
			if len(beforeReply) != 1 || beforeReply[0].ID != "analyze-summary" {
				t.Fatalf("%s before=reply_style = %+v", label, beforeReply)
			}
		}

		verifyOrder("without overlay", false)

		custom := "Overridden content"
		if _, err := svc.UpdateSkill(ctx, base.SkillID("analyze-summary"), nil, nil, &custom, nil); err != nil {
			t.Fatalf("override builtin: %v", err)
		}
		verifyOrder("with overlay", true)
	})
}

func TestSkillsPaginationBeforeUpperBoundExcludesBuiltin(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		svc := New(store, nil, nil, nil)
		svc.RegisterBuiltinSkill(model.Skill{
			ID:      base.SkillID("m_builtin"),
			Name:    "M Builtin",
			Content: "Builtin default",
		})
		for _, row := range []model.Skill{
			{ID: base.SkillID("a_alpha"), Name: "A Alpha", Content: "Alpha.", Source: model.SkillSourceUser},
			{ID: base.SkillID("z_omega"), Name: "Z Omega", Content: "Omega.", Source: model.SkillSourceAgent},
		} {
			r := row
			if err := svc.CreateSkill(ctx, &r); err != nil {
				t.Fatalf("CreateSkill %s: %v", r.ID, err)
			}
		}

		verifyBefore := func(label string, wantOverridden bool) {
			t.Helper()

			beforeBuiltin, err := svc.Skills(ctx, model.Page{Before: "m_builtin", Limit: 10})
			if err != nil {
				t.Fatalf("%s before=m_builtin: %v", label, err)
			}
			if len(beforeBuiltin) != 1 || beforeBuiltin[0].ID != "a_alpha" {
				t.Fatalf("%s before=m_builtin = %+v, want only [a_alpha]", label, beforeBuiltin)
			}

			beforeEarlier, err := svc.Skills(ctx, model.Page{Before: "l_cursor", Limit: 10})
			if err != nil {
				t.Fatalf("%s before=l_cursor: %v", label, err)
			}
			if len(beforeEarlier) != 1 || beforeEarlier[0].ID != "a_alpha" {
				t.Fatalf("%s before=l_cursor = %+v, want only [a_alpha]", label, beforeEarlier)
			}

			beforeOmega, err := svc.Skills(ctx, model.Page{Before: "z_omega", Limit: 10})
			if err != nil {
				t.Fatalf("%s before=z_omega: %v", label, err)
			}
			if len(beforeOmega) != 2 || beforeOmega[0].ID != "a_alpha" || beforeOmega[1].ID != "m_builtin" || beforeOmega[1].Overridden != wantOverridden {
				t.Fatalf("%s before=z_omega limit=10 = %+v, want [a_alpha m_builtin(overridden=%v)]", label, beforeOmega, wantOverridden)
			}

			beforeOmegaOne, err := svc.Skills(ctx, model.Page{Before: "z_omega", Limit: 1})
			if err != nil {
				t.Fatalf("%s before=z_omega limit=1: %v", label, err)
			}
			if len(beforeOmegaOne) != 1 || beforeOmegaOne[0].ID != "m_builtin" || beforeOmegaOne[0].Overridden != wantOverridden {
				t.Fatalf("%s before=z_omega limit=1 = %+v, want [m_builtin(overridden=%v)]", label, beforeOmegaOne, wantOverridden)
			}
		}

		verifyBefore("without overlay", false)

		custom := "Overridden M builtin"
		if _, err := svc.UpdateSkill(ctx, base.SkillID("m_builtin"), nil, nil, &custom, nil); err != nil {
			t.Fatalf("override m_builtin: %v", err)
		}
		verifyBefore("with overlay", true)
	})
}

func TestResolveSkillsSkipsDisabledAndErrorsOnMissing(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		svc := New(store, nil, nil, nil)
		svc.RegisterBuiltinSkill(model.Skill{ID: base.SkillID("b_builtin"), Name: "B", Content: "BUILTIN_BODY"})
		if err := svc.CreateSkill(ctx, &model.Skill{ID: base.SkillID("a_enabled"), Name: "A", Content: "ENABLED_BODY"}); err != nil {
			t.Fatal(err)
		}
		if err := svc.CreateSkill(ctx, &model.Skill{ID: base.SkillID("c_disabled"), Name: "C", Content: "DISABLED_BODY", Disabled: true}); err != nil {
			t.Fatal(err)
		}

		disabledTrue := true
		if _, err := svc.UpdateSkill(ctx, base.SkillID("b_builtin"), nil, nil, nil, &disabledTrue); err != nil {
			t.Fatal(err)
		}

		resolved, err := svc.ResolveSkills(ctx, []base.SkillID{"a_enabled", "b_builtin", "c_disabled"})
		if err != nil {
			t.Fatalf("ResolveSkills with disabled skills should not fail: %v", err)
		}
		if resolved != "ENABLED_BODY" {
			t.Fatalf("ResolveSkills = %q, want %q", resolved, "ENABLED_BODY")
		}

		allDisabled, err := svc.ResolveSkills(ctx, []base.SkillID{"b_builtin", "c_disabled"})
		if err != nil || allDisabled != "" {
			t.Fatalf("ResolveSkills all disabled = %q, err=%v", allDisabled, err)
		}

		if _, err := svc.ResolveSkills(ctx, []base.SkillID{"a_enabled", "deleted_skill"}); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("ResolveSkills missing ID = %v, want ErrNotFound", err)
		}
	})
}

func TestBuiltinSkillCatalogConcurrency(t *testing.T) {
	t.Parallel()
	dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		svc := New(store, nil, nil, nil)
		def := model.Skill{ID: base.SkillID("concurrent_builtin"), Name: "Concurrent", Content: "Default"}
		svc.RegisterBuiltinSkill(def)

		var wg sync.WaitGroup
		for range 4 {
			wg.Go(func() {
				for range 5 {
					_, _ = svc.Skill(ctx, def.ID)
					_, _ = svc.Skills(ctx, model.Page{Limit: 10})
					custom := "Custom"
					_, _ = svc.UpdateSkill(ctx, def.ID, nil, nil, &custom, nil)
					_, _ = svc.ResetSkill(ctx, def.ID)
				}
			})
		}
		wg.Wait()
	})
}
