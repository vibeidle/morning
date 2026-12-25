package provider_test

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/vibeidle/morning/internal/morningcli/provider"
)

func TestFitTextPreservesDisplayBoundaries(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, input, want string
		limit             int
	}{
		{"short", "plain", "plain", 10},
		{"exact", "plain", "plain", 5},
		{"clipped", "plain text", "plain", 5},
		{"unicode", "a界z", "a", 3},
		{"unicode boundary", "a界z", "a界", 4},
		{"invalid", "a\xffb", "a�", 4},
		{"nul", "a\x00b", "a�b", 5},
		{"empty limit", "plain", "", 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := provider.FitText(test.input, test.limit); got != test.want {
				t.Fatalf("display text = %q, want %q", got, test.want)
			}
		})
	}
}

func TestPreviewBuilderPreservesJoinedUTF8Boundaries(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		parts []string
	}{
		{"empty", nil},
		{"skip empty segments", []string{"", "first", "", "second"}},
		{"short multiple", []string{strings.Repeat("a", 2043), "after", "later"}},
		{"one-byte-left", []string{strings.Repeat("a", provider.SessionContentBytes-1), "after", "later"}},
		{"exact", []string{strings.Repeat("a", provider.SessionContentBytes), "after"}},
		{"separator-fits", []string{strings.Repeat("a", provider.SessionContentBytes-2), "after"}},
		{"text-fits", []string{strings.Repeat("a", provider.SessionContentBytes-3), "after"}},
		{"clipped-cjk-3byte", []string{strings.Repeat("a", provider.SessionContentBytes-1) + "界", "after"}},
		{"clipped-cjk-2byte-left", []string{strings.Repeat("a", provider.SessionContentBytes-2) + "界", "after"}},
		{"clipped-emoji-4byte-1left", []string{strings.Repeat("a", provider.SessionContentBytes-1) + "😀", "after"}},
		{"clipped-emoji-4byte-3left", []string{strings.Repeat("a", provider.SessionContentBytes-3) + "😀", "after"}},
		{"exact-emoji-4byte", []string{strings.Repeat("a", provider.SessionContentBytes-4) + "😀", "after"}},
		{"second-block-emoji-crosses-boundary", []string{strings.Repeat("a", provider.SessionContentBytes-3), "😀", "later"}},
		{"invalid-utf8-and-nul", []string{strings.Repeat("a", provider.SessionContentBytes-2) + "\xff\x00", "after"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var b provider.PreviewBuilder
			var nonEmpty []string
			for _, part := range tc.parts {
				b.Add(part)
				if part != "" {
					nonEmpty = append(nonEmpty, part)
				}
			}
			if b.Empty() != (len(nonEmpty) == 0) {
				t.Fatalf("Empty() = %v, want %v", b.Empty(), len(nonEmpty) == 0)
			}
			got := b.String()
			want := provider.FitText(strings.Join(nonEmpty, "\n\n"), provider.SessionContentBytes)
			if !utf8.ValidString(got) {
				t.Fatalf("preview is not valid UTF-8")
			}
			if len(got) > provider.SessionContentBytes {
				t.Fatalf("preview length = %d > %d", len(got), provider.SessionContentBytes)
			}
			if got != want {
				t.Fatalf("preview = %d bytes ending %q, want %d bytes ending %q", len(got), got[max(0, len(got)-12):], len(want), want[max(0, len(want)-12):])
			}
		})
	}
}

func TestPreviewBuilderAddBlockFiltersNonText(t *testing.T) {
	t.Parallel()
	var b provider.PreviewBuilder
	b.AddBlock(provider.Block{Type: "reasoning", Text: "hidden"})
	b.AddBlock(provider.Block{Type: "text", Text: ""})
	if !b.Empty() {
		t.Fatalf("non-text or empty blocks should keep builder empty")
	}
	b.AddBlock(provider.Block{Type: "text", Text: "visible"})
	b.AddBlock(provider.Block{Type: "tool", Text: "ignored"})
	b.AddBlock(provider.Block{Type: "text", Text: "second"})
	if got, want := b.String(), "visible\n\nsecond"; got != want {
		t.Fatalf("preview = %q, want %q", got, want)
	}
}

func TestFirstLine(t *testing.T) {
	t.Parallel()
	if got := provider.FirstLine("  hello world \r\nsecond line"); got != "hello world" {
		t.Fatalf("FirstLine = %q, want %q", got, "hello world")
	}
	long := strings.Repeat("界", 30) + "\nsecond"
	if got := provider.FirstLine(long); len(got) > 80 || !utf8.ValidString(got) || got != strings.Repeat("界", 26) {
		t.Fatalf("FirstLine multibyte = %q (len %d)", got, len(got))
	}
}

func TestFirstLineSkipsHarnessAndStructuredTaskPreambles(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		text string
		want string
	}{
		{
			name: "empty XML environment block",
			text: "<environment_context></environment_context>\n# Fix channel titles",
			want: "Fix channel titles",
		},
		{
			name: "XML environment block",
			text: "<environment_context>\n/Users/example/project\n</environment_context>\n\n# Fix channel titles",
			want: "Fix channel titles",
		},
		{
			name: "unclosed XML environment block",
			text: "<environment_context>\n/Users/example/project\n# Fix channel titles",
			want: "<environment_context>",
		},
		{
			name: "unclosed XML environment block before a task",
			text: "<environment_context>\n/Users/example/project\n=== TASK ===\n# Fix channel titles",
			want: "Fix channel titles",
		},
		{
			name: "unclosed XML environment block before a user request",
			text: "<environment_context>\n/Users/example/project\n<USER_REQUEST>\n# Fix channel titles\n</USER_REQUEST>",
			want: "Fix channel titles",
		},
		{
			name: "single line unclosed block",
			text: "<environment_context>",
			want: "<environment_context>",
		},
		{
			name: "last worker task delimiter",
			text: "You are working inside Orca with an agent.\n---\n<permissions>write</permissions>\n=== TASK ===\n# Fix CORS boundary\nDetails",
			want: "Fix CORS boundary",
		},
		{
			name: "user request block",
			text: "<USER_REQUEST>\n\n## Preserve the channel route\n</USER_REQUEST>",
			want: "Preserve the channel route",
		},
		{
			name: "ordinary text retains first line",
			text: "  hello world \nsecond line",
			want: "hello world",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if got := provider.FirstLine(test.text); got != test.want {
				t.Fatalf("FirstLine = %q, want %q", got, test.want)
			}
		})
	}
}
