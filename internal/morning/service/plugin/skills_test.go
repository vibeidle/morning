package plugin

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestValidatePluginSkills(t *testing.T) {
	t.Parallel()

	validBundle := model.PluginBundle{
		Manifest: model.PluginManifest{
			Name:        "acme",
			Version:     "1.0.0",
			Description: "Acme skills plugin",
			Skills: []model.PluginSkill{
				{ID: "triage", Name: "Triage Messages", Description: "Classify incoming messages", File: "skills/triage.md"},
				{ID: "reply-style", Name: "Reply Style", File: "skills/REPLY.MD"},
			},
		},
		Files: map[string][]byte{
			"skills/triage.md": []byte("# Triage\nCheck urgency first."),
			"skills/REPLY.MD":  []byte("Keep replies brief."),
		},
	}
	if err := Validate(validBundle); err != nil {
		t.Fatalf("skills-only plugin should validate cleanly: %v", err)
	}
	if caps := validBundle.Manifest.Capabilities(); !slices.Equal(caps, []string{"skills"}) {
		t.Fatalf("Capabilities() = %v, want [skills]", caps)
	}

	t.Run("rejects_invalid_skill_id", func(t *testing.T) {
		b := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name: "acme", Description: "Test fixture",
				Version: "1.0.0",
				Skills:  []model.PluginSkill{{ID: "Bad.ID", Name: "Bad", File: "s.md"}},
			},
			Files: map[string][]byte{"s.md": []byte("body")},
		}
		if err := Validate(b); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("invalid skill id: got %v, want ErrInvalidArgument", err)
		}
	})

	t.Run("rejects_duplicate_skill_id", func(t *testing.T) {
		b := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name: "acme", Description: "Test fixture",
				Version: "1.0.0",
				Skills: []model.PluginSkill{
					{ID: "triage", Name: "One", File: "a.md"},
					{ID: "triage", Name: "Two", File: "b.md"},
				},
			},
			Files: map[string][]byte{"a.md": []byte("one"), "b.md": []byte("two")},
		}
		if err := Validate(b); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("duplicate skill id: got %v, want ErrInvalidArgument", err)
		}
	})

	t.Run("rejects_empty_name", func(t *testing.T) {
		b := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name: "acme", Description: "Test fixture",
				Version: "1.0.0",
				Skills:  []model.PluginSkill{{ID: "triage", Name: "   ", File: "s.md"}},
			},
			Files: map[string][]byte{"s.md": []byte("body")},
		}
		if err := Validate(b); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("empty skill name: got %v, want ErrInvalidArgument", err)
		}
	})

	t.Run("rejects_non_md_file", func(t *testing.T) {
		b := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name: "acme", Description: "Test fixture",
				Version: "1.0.0",
				Skills:  []model.PluginSkill{{ID: "triage", Name: "Triage", File: "skills/triage.txt"}},
			},
			Files: map[string][]byte{"skills/triage.txt": []byte("body")},
		}
		if err := Validate(b); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("non-.md file: got %v, want ErrInvalidArgument", err)
		}
	})

	t.Run("rejects_missing_and_empty_and_invalid_utf8_file", func(t *testing.T) {
		missing := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name: "acme", Description: "Test fixture",
				Version: "1.0.0",
				Skills:  []model.PluginSkill{{ID: "triage", Name: "Triage", File: "missing.md"}},
			},
			Files: map[string][]byte{},
		}
		if err := Validate(missing); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("missing file: got %v, want ErrInvalidArgument", err)
		}

		empty := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name: "acme", Description: "Test fixture",
				Version: "1.0.0",
				Skills:  []model.PluginSkill{{ID: "triage", Name: "Triage", File: "empty.md"}},
			},
			Files: map[string][]byte{"empty.md": []byte("   \n\t ")},
		}
		if err := Validate(empty); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("empty file: got %v, want ErrInvalidArgument", err)
		}

		badUTF8 := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name: "acme", Description: "Test fixture",
				Version: "1.0.0",
				Skills:  []model.PluginSkill{{ID: "triage", Name: "Triage", File: "bad.md"}},
			},
			Files: map[string][]byte{"bad.md": {0xff, 0xfe, 'a'}},
		}
		if err := Validate(badUTF8); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("invalid UTF-8 file: got %v, want ErrInvalidArgument", err)
		}
	})

	t.Run("rejects_oversize_file", func(t *testing.T) {
		b := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name: "acme", Description: "Test fixture",
				Version: "1.0.0",
				Skills:  []model.PluginSkill{{ID: "triage", Name: "Triage", File: "big.md"}},
			},
			Files: map[string][]byte{"big.md": []byte(strings.Repeat("x", model.MaxChannelSkillBytes+1))},
		}
		if err := Validate(b); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("oversize skill file: got %v, want ErrInvalidArgument", err)
		}
	})

	t.Run("rejects_more_than_256_skills", func(t *testing.T) {
		skills := make([]model.PluginSkill, model.MaxChannelSkills+1)
		files := make(map[string][]byte, model.MaxChannelSkills+1)
		for i := range skills {
			id := fmt.Sprintf("skill-%03d", i)
			file := id + ".md"
			skills[i] = model.PluginSkill{ID: id, Name: id, File: file}
			files[file] = []byte("body")
		}
		b := model.PluginBundle{
			Manifest: model.PluginManifest{Name: "acme", Description: "Test fixture", Version: "1.0.0", Skills: skills},
			Files:    files,
		}
		if err := Validate(b); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("too many skills: got %v, want ErrInvalidArgument", err)
		}
	})

	t.Run("rejects_unknown_skill_member_in_json", func(t *testing.T) {
		raw := []byte(`{"name":"acme","version":"1.0.0","execution":"privileged","skills":[{"id":"triage","name":"Triage","file":"s.md","extra":true}]}`)
		var m model.PluginManifest
		if err := decodeManifest(raw, &m); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("unknown skill field: got %v, want ErrInvalidArgument", err)
		}
	})
}

func TestPluginEnabledSkillsAndUninstallCleanup(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := setup(t, h)
		acme := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "acme",
				Version:     "1.0.0",
				Description: "Acme skills plugin",
				Skills: []model.PluginSkill{
					{ID: "zebra", Name: "Zebra", Description: "Z desc", File: "skills/z.md"},
					{ID: "alpha", Name: "Alpha", Description: "A desc", File: "skills/a.md"},
				},
			},
			Files: map[string][]byte{
				"skills/z.md": []byte("Z_BODY"),
				"skills/a.md": []byte("A_BODY"),
			},
		}
		acme2 := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name: "acme2", Description: "Test fixture",
				Version: "1.0.0",
				Skills: []model.PluginSkill{
					{ID: "alpha", Name: "Acme2 Alpha", File: "a.md"},
				},
			},
			Files: map[string][]byte{"a.md": []byte("A2_BODY")},
		}
		if _, err := f.service.Install(f.ctx, acme, ""); err != nil {
			t.Fatalf("install acme: %v", err)
		}
		if _, err := f.service.Install(f.ctx, acme2, ""); err != nil {
			t.Fatalf("install acme2: %v", err)
		}

		got, err := f.service.EnabledSkills(t.Context())
		if err != nil {
			t.Fatalf("EnabledSkills: %v", err)
		}
		if len(got) != 3 {
			t.Fatalf("EnabledSkills len = %d, want 3 (%+v)", len(got), got)
		}
		if got[0].ID != "acme.alpha" || got[1].ID != "acme.zebra" || got[2].ID != "acme2.alpha" {
			t.Fatalf("EnabledSkills order = [%s, %s, %s]", got[0].ID, got[1].ID, got[2].ID)
		}
		if got[0].Source != model.SkillSourcePlugin || got[0].Origin != "acme" || got[0].OriginID != "acme" || !got[0].ReadOnly || got[0].Content != "A_BODY" || got[0].Name != "Alpha" || got[0].Description != "A desc" {
			t.Fatalf("acme.alpha mismatch: %+v", got[0])
		}

		if err := f.service.SetEnabled(f.ctx, "acme", false); err != nil {
			t.Fatalf("disable acme: %v", err)
		}
		afterDisable, err := f.service.EnabledSkills(t.Context())
		if err != nil {
			t.Fatalf("EnabledSkills after disable: %v", err)
		}
		if len(afterDisable) != 1 || afterDisable[0].ID != "acme2.alpha" {
			t.Fatalf("after disable = %+v, want only acme2.alpha", afterDisable)
		}

		for _, row := range []model.Skill{
			{ID: base.SkillID("acme.alpha"), Source: model.SkillSourcePlugin, Disabled: true},
			{ID: base.SkillID("acme.zebra"), Source: model.SkillSourcePlugin, Disabled: true},
			{ID: base.SkillID("acme2.alpha"), Source: model.SkillSourcePlugin, Disabled: true},
			{ID: base.SkillID("user_keep"), Name: "Keep", Content: "body", Source: model.SkillSourceUser},
		} {
			r := row
			if err := store.CreateSkill(t.Context(), &r); err != nil {
				t.Fatalf("seed skill %s: %v", r.ID, err)
			}
		}

		if err := f.service.Uninstall(f.ctx, "acme"); err != nil {
			t.Fatalf("uninstall acme: %v", err)
		}
		for _, deletedID := range []base.SkillID{"acme.alpha", "acme.zebra"} {
			if _, err := store.Skill(t.Context(), deletedID); !errors.Is(err, errors.ErrNotFound) {
				t.Fatalf("expected overlay %s deleted after uninstall, got err=%v", deletedID, err)
			}
		}
		for _, keptID := range []base.SkillID{"acme2.alpha", "user_keep"} {
			if _, err := store.Skill(t.Context(), keptID); err != nil {
				t.Fatalf("expected %s preserved after uninstall of acme, got err=%v", keptID, err)
			}
		}
	})
}
