package mention

import (
	"slices"
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
)

func TestSkillIDs(t *testing.T) {
	t.Parallel()
	chID := string(base.NewChannelID())
	chSkill := base.SkillID("channel." + chID + ".reply")

	cases := []struct {
		name  string
		texts []string
		want  []base.SkillID
	}{
		{
			name:  "bare_at_start",
			texts: []string{"/analyze-summary please"},
			want:  []base.SkillID{"analyze-summary"},
		},
		{
			name:  "mid_sentence_and_cjk_punct",
			texts: []string{"请用 /analyze-summary，再跑 /acme.triage。"},
			want:  []base.SkillID{"analyze-summary", "acme.triage"},
		},
		{
			name:  "plugin_and_channel_with_trailing_period",
			texts: []string{"Run /acme.triage. and /" + string(chSkill) + "!"},
			want:  []base.SkillID{"acme.triage", chSkill},
		},
		{
			name:  "punctuation_boundaries",
			texts: []string{"/a, /b; /c) /d] /e: /f? /g! /h； /i） /j： /k？ /l！"},
			want:  []base.SkillID{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k", "l"},
		},
		{
			name:  "deduplicates_preserving_first_seen_order",
			texts: []string{"/second /first /second /third /first"},
			want:  []base.SkillID{"second", "first", "third"},
		},
		{
			name:  "deduplicates_across_multiple_segments_preserving_order",
			texts: []string{"SOUL uses /soul-only and /shared", "Prompt uses /shared and /prompt-only and /acme.triage"},
			want:  []base.SkillID{"soul-only", "shared", "prompt-only", "acme.triage"},
		},
		{
			name:  "ignores_urls_paths_and_slash_words",
			texts: []string{"See https://a.com/analyze-summary, /analyze-summary/report, /Reports/weekly, /Users/dev, A/B, and / alone."},
			want:  nil,
		},
		{
			name:  "ignores_fenced_and_inline_code",
			texts: []string{"Inline `/inline-skill` and ``/double-tick``\n```sh\n/fenced-backtick\n```\n~~~\n/fenced-tilde\n~~~\nReal /outside-skill"},
			want:  []base.SkillID{"outside-skill"},
		},
		{
			name:  "ignores_blockquote_prefixed_code_fences",
			texts: []string{"> ```\n> /bare-guide now\n> ```\n> > ~~~\n> > /nested-quote\n> > ~~~\n> Real /quoted-real\nOutside /after-quote"},
			want:  []base.SkillID{"quoted-real", "after-quote"},
		},
		{
			name:  "unclosed_blockquote_fence_ends_with_blockquote",
			texts: []string{"> ```\n> /inside-quote\n\nReal /after-unclosed-quote"},
			want:  []base.SkillID{"after-unclosed-quote"},
		},
		{
			name:  "ignores_multiline_inline_code_spans",
			texts: []string{"Example `for\n /bare-guide here` and ``multi\n/double-span\nwith `tick` `` plus\n> `quoted\n> /quoted-span`\nReal /after-span"},
			want:  []base.SkillID{"after-span"},
		},
		{
			name:  "unmatched_backtick_does_not_swallow_real_mention",
			texts: []string{"Stray ` tick\nUse /real-skill\n\nAnother /second-skill"},
			want:  []base.SkillID{"real-skill", "second-skill"},
		},
		{
			name:  "rejects_trailing_dot_before_slash",
			texts: []string{"/foo./bar"},
			want:  nil,
		},
		{
			name:  "empty_or_no_slash",
			texts: []string{"", "hello world"},
			want:  nil,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := SkillIDs(tc.texts...)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("SkillIDs(%q) = %v, want %v", tc.texts, got, tc.want)
			}
		})
	}
}
