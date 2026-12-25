package model

import (
	"context"
	"strings"
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestDefaultBotSoulPathAndValidBotSlug(t *testing.T) {
	t.Parallel()

	if got := DefaultBotSoulPath("客户支持"); got != "/bots/客户支持/SOUL" {
		t.Fatalf("DefaultBotSoulPath = %q, want /bots/客户支持/SOUL", got)
	}

	valid := []string{
		"客户支持",
		"客户支持-2",
		"Sales-Bot",
		"售后-1-VIP",
		"🤖",
		"bot",
		"a.b",
		strings.Repeat("a", 64),
		strings.Repeat("客", 21),
	}
	for _, s := range valid {
		if !ValidBotSlug(s) {
			t.Errorf("ValidBotSlug(%q) = false, want true", s)
		}
	}

	invalid := []string{
		"",
		".",
		"..",
		"a/b",
		`a\b`,
		"客户#396",
		"a?b",
		"a%20b",
		"a(b)",
		"a[b]",
		"a b",
		"a\tb",
		"a\nb",
		"a\x00b",
		"a\x7fb",
		strings.Repeat("a", 65),
		strings.Repeat("客", 22),
		string([]byte{0xff, 0xfe}),
	}
	for _, s := range invalid {
		if ValidBotSlug(s) {
			t.Errorf("ValidBotSlug(%q) = true, want false", s)
		}
	}

	bot := Bot{Slug: "bad#slug", Name: "Bad"}
	err := ValidateBot(&bot)
	if err == nil {
		t.Fatal("ValidateBot expected error for bad#slug")
	}
	wantMsg := "Bot slug must be a single Library directory name of 1-64 bytes without / \\ # ? % ( ) [ ], whitespace, or control characters."
	if !strings.Contains(err.Error(), wantMsg) {
		t.Fatalf("ValidateBot error = %q, want substring %q", err.Error(), wantMsg)
	}
}

func TestAppendBotPromptSectionsAndResolveInlineSkills(t *testing.T) {
	t.Parallel()

	catalog := map[base.SkillID]Skill{
		"soul-only": {ID: "soul-only", Name: "Soul Only", Content: "SOUL_ONLY_BODY"},
		"shared":    {ID: "shared", Name: "Shared", Content: "SHARED_BODY"},
		"prompt-sk": {ID: "prompt-sk", Name: "Prompt Skill", Content: "PROMPT_BODY"},
		"disabled":  {ID: "disabled", Name: "Disabled", Content: "DISABLED_BODY", Disabled: true},
		"empty":     {ID: "empty", Name: "Empty", Content: "   "},
	}
	lookup := func(_ context.Context, id base.SkillID) (Skill, error) {
		sk, ok := catalog[id]
		if !ok {
			return Skill{}, errors.ErrNotFound
		}
		return sk, nil
	}
	row := Bot{
		ID:          base.NewBotID(),
		Slug:        "reviewer",
		Name:        "Reviewer",
		Description: "Checks tone",
		SoulPath:    "/bots/reviewer/SOUL",
	}
	soul := "Use /soul-only, /shared, /disabled, /empty, and /missing."
	prompt := "Apply /shared and /prompt-sk."

	got, err := AppendBotPromptSections(t.Context(), "BASE_INSTRUCTIONS", &row, soul, lookup, prompt)
	if err != nil {
		t.Fatalf("AppendBotPromptSections: %v", err)
	}
	if !strings.HasPrefix(got, "BASE_INSTRUCTIONS") {
		t.Fatalf("missing base instructions prefix: %q", got)
	}
	if !strings.Contains(got, "[bot SOUL]\n"+soul) {
		t.Fatalf("missing bot SOUL section:\n%s", got)
	}
	if strings.Count(got, "SOUL_ONLY_BODY") != 1 || strings.Count(got, "SHARED_BODY") != 1 || strings.Count(got, "PROMPT_BODY") != 1 {
		t.Fatalf("unexpected skill counts:\n%s", got)
	}
	if strings.Contains(got, "DISABLED_BODY") {
		t.Fatalf("disabled skill leaked into prompt:\n%s", got)
	}
	p1 := strings.Index(got, "SOUL_ONLY_BODY")
	p2 := strings.Index(got, "SHARED_BODY")
	p3 := strings.Index(got, "PROMPT_BODY")
	if !(p1 >= 0 && p1 < p2 && p2 < p3) {
		t.Fatalf("expected SOUL-before-prompt order (%d, %d, %d):\n%s", p1, p2, p3, got)
	}

	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = ResolveInlineSkills(canceled, func(ctx context.Context, _ base.SkillID) (Skill, error) {
		return Skill{}, ctx.Err()
	}, "/soul-only")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled ResolveInlineSkills err = %v, want context.Canceled", err)
	}
}
