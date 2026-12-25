package bot_test

import (
	"context"
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	botservice "github.com/vibeidle/morning/internal/morning/service/bot"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestSlugBaseAndDescriptionExtraction(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		want string
	}{
		{"客户支持", "客户支持"},
		{"Sales Bot", "Sales-Bot"},
		{"Customer Support", "Customer-Support"},
		{"  ＦｕｌｌＷｉｄｔｈ  Ops!!  ", "FullWidth-Ops!!"},
		{"售后 #1 (VIP)", "售后-1-VIP"},
		{"🤖", "🤖"},
		{"###", "bot"},
		{"...", "bot"},
		{"---", "bot"},
		{"  .foo.  ", "foo"},
		{"A", "A"},
		{"a/b\\c#d?e%f(g)[h]\ti\nj", "a-b-c-d-e-f-g-h-i-j"},
		{strings.Repeat("客", 21), strings.Repeat("客", 21)},
		{strings.Repeat("客", 22), strings.Repeat("客", 21)},
	}
	for _, tc := range cases {
		got := botservice.SlugBase(tc.name)
		if got != tc.want {
			t.Fatalf("SlugBase(%q) = %q, want %q", tc.name, got, tc.want)
		}
		if !model.ValidBotSlug(got) {
			t.Fatalf("SlugBase(%q) = %q is not a valid Bot slug", tc.name, got)
		}
		if strings.ContainsAny(got, "/\\#?%()[] \t\r\n") {
			t.Fatalf("SlugBase(%q) = %q contains forbidden characters", tc.name, got)
		}
	}

	longName := strings.Repeat("abcdef", 15)
	if got := botservice.SlugBase(longName); len(got) != 64 || !model.ValidBotSlug(got) {
		t.Fatalf("SlugBase(long) = %q (len=%d), want 64-byte valid slug", got, len(got))
	}

	soul := "# 客户支持\n\n  负责跟进客户咨询与回复起草  \n\n## 工作方式\n- 简洁礼貌"
	if got := botservice.ExtractDescriptionFromSoul(soul); got != "负责跟进客户咨询与回复起草" {
		t.Fatalf("ExtractDescriptionFromSoul = %q", got)
	}
	longLine := strings.Repeat("字", 150)
	if got := botservice.ExtractDescriptionFromSoul("# 标题\n" + longLine); len([]rune(got)) != 120 {
		t.Fatalf("ExtractDescriptionFromSoul rune len = %d, want 120", len([]rune(got)))
	}

	mentionSoul := "# 客服\n\n依据 @[客户手册](workspace://topic/客户手册) 答疑，复杂单转 @[客服华东](morning://bots/bot_east)。"
	wantMentionDesc := "依据 @客户手册 答疑，复杂单转 @客服华东。"
	if got := botservice.ExtractDescriptionFromSoul(mentionSoul); got != wantMentionDesc {
		t.Fatalf("ExtractDescriptionFromSoul(mentions) = %q, want %q", got, wantMentionDesc)
	}

	prefix110 := strings.Repeat("规", 110)
	nearBoundarySoul := "# 客服\n" + prefix110 + "@[客户手册](workspace://topic/客户手册)完"
	gotNearBoundary := botservice.ExtractDescriptionFromSoul(nearBoundarySoul)
	wantNearBoundary := prefix110 + "@客户手册完"
	if gotNearBoundary != wantNearBoundary {
		t.Fatalf("ExtractDescriptionFromSoul(near boundary) = %q, want %q", gotNearBoundary, wantNearBoundary)
	}
	if strings.Contains(gotNearBoundary, "workspace://") {
		t.Fatalf("ExtractDescriptionFromSoul leaked raw workspace URI: %q", gotNearBoundary)
	}

	prefix118 := strings.Repeat("规", 118)
	overBoundarySoul := "# 客服\n" + prefix118 + "@[客户手册](workspace://topic/客户手册)"
	gotOverBoundary := botservice.ExtractDescriptionFromSoul(overBoundarySoul)
	wantOverBoundary := prefix118 + "@客"
	if gotOverBoundary != wantOverBoundary || len([]rune(gotOverBoundary)) != 120 {
		t.Fatalf("ExtractDescriptionFromSoul(over boundary) = %q (runes=%d), want %q (runes=120)", gotOverBoundary, len([]rune(gotOverBoundary)), wantOverBoundary)
	}
}

func TestNextSlugCandidateCollisionsAndLongNames(t *testing.T) {
	t.Parallel()

	takenZh := map[string]bool{"客户支持": true}
	gotZh, err := botservice.NextSlugCandidate(botservice.SlugBase("客户支持"), func(s string) (bool, error) {
		return takenZh[s], nil
	})
	if err != nil {
		t.Fatalf("NextSlugCandidate(客户支持): %v", err)
	}
	if gotZh != "客户支持-2" || !model.ValidBotSlug(gotZh) {
		t.Fatalf("NextSlugCandidate(客户支持) = %q, want 客户支持-2", gotZh)
	}

	base21 := botservice.SlugBase(strings.Repeat("客", 21))
	taken21 := map[string]bool{}
	first21, err := botservice.NextSlugCandidate(base21, func(s string) (bool, error) { return taken21[s], nil })
	if err != nil {
		t.Fatalf("first 21-ke allocation: %v", err)
	}
	if first21 != strings.Repeat("客", 21) || len(first21) != 63 || !model.ValidBotSlug(first21) {
		t.Fatalf("first21 = %q (len=%d)", first21, len(first21))
	}
	taken21[first21] = true
	second21, err := botservice.NextSlugCandidate(base21, func(s string) (bool, error) { return taken21[s], nil })
	if err != nil {
		t.Fatalf("second 21-ke allocation: %v", err)
	}
	wantSecond21 := strings.Repeat("客", 20) + "-2"
	if second21 != wantSecond21 || len(second21) != 62 || !model.ValidBotSlug(second21) {
		t.Fatalf("second21 = %q (len=%d), want %q (len=62)", second21, len(second21), wantSecond21)
	}

	base64 := botservice.SlugBase(strings.Repeat("a", 64))
	taken64 := map[string]bool{}
	seen := map[string]bool{}
	var allocated []string
	for i := range 101 {
		cand, err := botservice.NextSlugCandidate(base64, func(s string) (bool, error) { return taken64[s], nil })
		if err != nil {
			t.Fatalf("allocation %d failed: %v", i, err)
		}
		if len(cand) > 64 || !model.ValidBotSlug(cand) {
			t.Fatalf("allocation %d = %q (len=%d) invalid", i, cand, len(cand))
		}
		if seen[cand] {
			t.Fatalf("allocation %d produced duplicate %q", i, cand)
		}
		seen[cand] = true
		taken64[cand] = true
		allocated = append(allocated, cand)
	}
	if allocated[0] != strings.Repeat("a", 64) {
		t.Fatalf("allocated[0] = %q, want 64 x a", allocated[0])
	}
	if allocated[1] != strings.Repeat("a", 62)+"-2" {
		t.Fatalf("allocated[1] = %q, want 62 x a + -2", allocated[1])
	}
	if allocated[98] != strings.Repeat("a", 61)+"-99" {
		t.Fatalf("allocated[98] = %q, want 61 x a + -99", allocated[98])
	}
	if !strings.HasPrefix(allocated[99], strings.Repeat("a", 59)+"-") || len(allocated[99]) != 64 {
		t.Fatalf("allocated[99] = %q (len=%d), want 59 x a + -<4 chars>", allocated[99], len(allocated[99]))
	}
	if !strings.HasPrefix(allocated[100], strings.Repeat("a", 59)+"-") || len(allocated[100]) != 64 {
		t.Fatalf("allocated[100] = %q (len=%d), want 59 x a + -<4 chars>", allocated[100], len(allocated[100]))
	}

	for _, suffix := range []string{".xy", "-xy"} {
		baseSep := botservice.SlugBase(strings.Repeat("a", 61) + suffix)
		wantFirst := strings.Repeat("a", 61) + suffix
		if baseSep != wantFirst {
			t.Fatalf("SlugBase(61*a+%q) = %q, want %q", suffix, baseSep, wantFirst)
		}
		takenSep := map[string]bool{baseSep: true}
		secondSep, err := botservice.NextSlugCandidate(baseSep, func(s string) (bool, error) {
			return takenSep[s], nil
		})
		if err != nil {
			t.Fatalf("NextSlugCandidate(61*a+%q) failed: %v", suffix, err)
		}
		wantSecond := strings.Repeat("a", 61) + "-2"
		if secondSep != wantSecond {
			t.Fatalf("NextSlugCandidate(61*a+%q) = %q, want %q", suffix, secondSep, wantSecond)
		}
	}
}

type stubWorkspaceWriter struct {
	fn func(ctx context.Context, in model.WorkspaceFileWrite) (model.WorkspaceWriteResult, error)
}

func (s stubWorkspaceWriter) WriteFile(ctx context.Context, in model.WorkspaceFileWrite) (model.WorkspaceWriteResult, error) {
	return s.fn(ctx, in)
}

func TestBotCreateSlugAllocationAndSoulCommittedChecks(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		svc := botservice.New(store, nil, nil, nil)

		svc.SetWorkspace(stubWorkspaceWriter{fn: func(_ context.Context, in model.WorkspaceFileWrite) (model.WorkspaceWriteResult, error) {
			if in.IfNoneMatch != "*" {
				t.Errorf("expected ifNoneMatch=*, got %q", in.IfNoneMatch)
			}
			committed := false
			return model.WorkspaceWriteResult{
				Status:    "failed",
				Committed: &committed,
				Error:     model.WorkspaceFailure("invalid_field", "synthetic workspace business error"),
			}, nil
		}})
		name := "Ops"
		soul := "# Ops\n\nHandles alerts"
		if _, err := svc.Create(ctx, model.BotChanges{Name: &name, Soul: &soul}); err == nil {
			t.Fatal("expected error when workspace Committed=false")
		}
		if rows, err := svc.List(ctx, nil); err != nil || len(rows) != 0 {
			t.Fatalf("Bot row created despite Committed=false: rows=%+v err=%v", rows, err)
		}

		var triedPaths []string
		svc.SetWorkspace(stubWorkspaceWriter{fn: func(_ context.Context, in model.WorkspaceFileWrite) (model.WorkspaceWriteResult, error) {
			triedPaths = append(triedPaths, in.Path)
			if len(triedPaths) == 1 {
				committed := false
				return model.WorkspaceWriteResult{
					Status:    "failed",
					Committed: &committed,
					Error:     model.WorkspaceFailure("key_conflict", "Destination already exists"),
				}, nil
			}
			committed := true
			return model.WorkspaceWriteResult{Status: "committed", Committed: &committed}, nil
		}})
		bot1, err := svc.Create(ctx, model.BotChanges{Name: &name, Soul: &soul})
		if err != nil {
			t.Fatalf("Create with key_conflict retry failed: %v", err)
		}
		if bot1.Slug != "Ops-2" || bot1.SoulPath != "/bots/Ops-2/SOUL" || bot1.Description != "Handles alerts" {
			t.Fatalf("unexpected bot1: %+v", bot1)
		}
		if len(triedPaths) != 2 || triedPaths[0] != "/bots/Ops/SOUL" || triedPaths[1] != "/bots/Ops-2/SOUL" {
			t.Fatalf("triedPaths = %v", triedPaths)
		}

		svc.SetWorkspace(stubWorkspaceWriter{fn: func(_ context.Context, _ model.WorkspaceFileWrite) (model.WorkspaceWriteResult, error) {
			committed := true
			return model.WorkspaceWriteResult{Status: "committed", Committed: &committed}, nil
		}})
		bot2, err := svc.Create(ctx, model.BotChanges{Name: &name})
		if err != nil {
			t.Fatalf("Create bot2: %v", err)
		}
		if bot2.Slug != "Ops" {
			t.Fatalf("bot2.Slug = %q, want Ops", bot2.Slug)
		}
		bot3, err := svc.Create(ctx, model.BotChanges{Name: &name})
		if err != nil {
			t.Fatalf("Create bot3: %v", err)
		}
		if bot3.Slug != "Ops-3" {
			t.Fatalf("bot3.Slug = %q, want Ops-3", bot3.Slug)
		}

		legacyAvatar := "https://example.invalid/avatar.png"
		customPath := "/custom/legacy-soul.md"
		legacyName := "Legacy Bot"
		legacyBot, err := svc.Create(ctx, model.BotChanges{Name: &legacyName, Avatar: &legacyAvatar, SoulPath: &customPath})
		if err != nil {
			t.Fatalf("Create legacyBot: %v", err)
		}
		newModel := "openai/gpt-5"
		updated, err := svc.Update(ctx, legacyBot.ID, model.BotChanges{Model: &newModel})
		if err != nil {
			t.Fatalf("Update model on legacy bot: %v", err)
		}
		if updated.Avatar != legacyAvatar || updated.SoulPath != customPath || updated.Model != newModel {
			t.Fatalf("legacy fields drifted on model-only update: %+v", updated)
		}
		if _, err := svc.Update(ctx, legacyBot.ID, model.BotChanges{Soul: &soul}); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("expected ErrInvalidArgument for soul in Update, got %v", err)
		}
	})
}
