package mention

import (
	"encoding/json/v2"
	"os"
	"path/filepath"
	"slices"
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
)

type goldenPromptMentionExpected struct {
	Label     string `json:"label"`
	Kind      string `json:"kind"`
	ChannelID string `json:"channelID"`
	SourceID  string `json:"sourceID"`
	TargetURI string `json:"targetURI"`
}

type goldenPromptMentionCase struct {
	Name     string                        `json:"name"`
	Text     string                        `json:"text"`
	Expected []goldenPromptMentionExpected `json:"expected"`
}

type goldenExtractCase struct {
	Name     string   `json:"name"`
	Text     string   `json:"text"`
	Expected []string `json:"expected"`
}

type goldenSuite struct {
	PromptMentions []goldenPromptMentionCase `json:"promptMentions"`
	ExtractTargets []goldenExtractCase       `json:"extractTargets"`
}

func TestGoldenMentionFixtures(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("testdata", "golden_mentions.json"))
	if err != nil {
		t.Fatal(err)
	}
	var suite goldenSuite
	if err := json.Unmarshal(raw, &suite); err != nil {
		t.Fatal(err)
	}
	for _, tc := range suite.PromptMentions {
		t.Run("prompt/"+tc.Name, func(t *testing.T) {
			tokens := ParsePromptMentions(tc.Text)
			if len(tokens) != len(tc.Expected) {
				t.Fatalf("got %d tokens (%+v), want %d", len(tokens), tokens, len(tc.Expected))
			}
			for i, want := range tc.Expected {
				got := tokens[i]
				if got.Label != want.Label || got.Kind != want.Kind || got.TargetURI != want.TargetURI {
					t.Fatalf("token[%d] = %+v, want %+v", i, got, want)
				}
			}
		})
	}
	for _, tc := range suite.ExtractTargets {
		t.Run("extract/"+tc.Name, func(t *testing.T) {
			got := ExtractTargetURIs(tc.Text)
			if !slices.Equal(got, tc.Expected) {
				t.Fatalf("ExtractTargetURIs = %v, want %v", got, tc.Expected)
			}
			gotDoc := ExtractDocumentTargetURIs(tc.Text)
			if !slices.Equal(gotDoc, tc.Expected) {
				t.Fatalf("ExtractDocumentTargetURIs = %v, want %v", gotDoc, tc.Expected)
			}
		})
	}
}

func TestParsePromptMentionsGoldenParity(t *testing.T) {
	t.Parallel()
	ch1 := base.NewChannelID()
	ch2 := base.NewChannelID()

	contactURI := uri.FormatIdentityURI(string(ch1), "contact", "org/alice")
	groupURI := uri.FormatIdentityURI(string(ch1), "group", "room@group")
	parensContactURI := uri.FormatIdentityURI(string(ch2), "contact", "u(vip)")
	sessURI := uri.FormatSessionURI(string(ch1), "dm/sess-1")
	msgURI := uri.FormatMessageURI(string(ch1), "dm/sess-1", "m/99")

	t.Run("structured mentions with encoded slash and balanced parens", func(t *testing.T) {
		rawParens := "morning://channels/" + string(ch2) + "/contacts/u(vip)"
		text := "Ask @[Alice](" + contactURI + ") and @[Core Group](" + groupURI + ") plus @[VIP](" + rawParens + ")."
		tokens := ParsePromptMentions(text)
		if len(tokens) != 3 {
			t.Fatalf("got %d tokens (%+v), want 3", len(tokens), tokens)
		}
		if tokens[0].Label != "Alice" || tokens[0].TargetURI != contactURI || tokens[0].Kind != "contact" {
			t.Fatalf("token[0] = %+v", tokens[0])
		}
		if tokens[1].Label != "Core Group" || tokens[1].TargetURI != groupURI || tokens[1].Kind != "group" {
			t.Fatalf("token[1] = %+v", tokens[1])
		}
		if tokens[2].Label != "VIP" || tokens[2].TargetURI != parensContactURI || tokens[2].Kind != "contact" {
			t.Fatalf("token[2] = %+v, want target %s", tokens[2], parensContactURI)
		}
	})

	t.Run("markdown link and bare URIs with trailing punctuation", func(t *testing.T) {
		text := "Linked [Alice](" + contactURI + ") and bare " + groupURI + ".,;!? and " + msgURI + "。"
		got := ExtractTargetURIs(text)
		want := []string{contactURI, groupURI, sessURI}
		if !slices.Equal(got, want) {
			t.Fatalf("ExtractTargetURIs = %v, want %v", got, want)
		}
	})

	t.Run("invalid URIs and non-channel URIs ignored", func(t *testing.T) {
		text := "@[Bad](morning://channels/not-a-valid-channel/contacts/u1) " +
			"@[Doc](library:///notes/a.md) " +
			"@[Space](morning://channels/" + string(ch1) + "/contacts/u 1)"
		if got := ParsePromptMentions(text); len(got) != 0 {
			t.Fatalf("expected 0 prompt mentions, got %+v", got)
		}
		if got := ExtractTargetURIs("morning://channels/bad/contacts/u1 morning://files/node_1"); len(got) != 0 {
			t.Fatalf("expected 0 target URIs, got %v", got)
		}
	})
}

func TestFormatPlainText(t *testing.T) {
	t.Parallel()
	ch1 := base.NewChannelID()
	contactURI := uri.FormatIdentityURI(string(ch1), "contact", "c_alice")

	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "library bot and channel mentions",
			in:   "参考 @[客户手册](library://topic/客户手册) 并咨询 @[客服华东](morning://bots/bot_east) 与 @[Alice](" + contactURI + ")",
			want: "参考 @客户手册 并咨询 @客服华东 与 @Alice",
		},
		{
			name: "legacy workspace mention fallback",
			in:   "参考 @[旧手册](workspace://topic/旧手册)",
			want: "参考 @旧手册",
		},
		{
			name: "balanced parens in library uri",
			in:   "读取 @[产品规格](library://docs/产品(二期).md) 后回复",
			want: "读取 @产品规格 后回复",
		},
		{
			name: "non-mention links and invalid uris preserved",
			in:   "查看 [官网](https://example.invalid) 或 @[外链](https://example.invalid) 与 @[坏](morning://bots/a/b)",
			want: "查看 [官网](https://example.invalid) 或 @[外链](https://example.invalid) 与 @[坏](morning://bots/a/b)",
		},
		{
			name: "nested opener recovers following mention",
			in:   "@[残缺 @[客户手册](library://topic/客户手册)",
			want: "@[残缺 @客户手册",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := FormatPlainText(tc.in); got != tc.want {
				t.Fatalf("FormatPlainText(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestParseMarkdownHrefsPreservesAmpersandInURI(t *testing.T) {
	t.Parallel()
	const content = "[内联](/R&D.md) [引用][k] [转义](/R&amp;D.md)\n\n[k]: /R&D.md\n"
	spans, _, err := ParseMarkdownHrefs(content, false)
	if err != nil {
		t.Fatalf("ParseMarkdownHrefs() error = %v", err)
	}
	if len(spans) != 3 {
		t.Fatalf("len(spans) = %d, want 3: %+v", len(spans), spans)
	}
	for i, sp := range spans {
		if sp.Value != "/R&D.md" {
			t.Errorf("spans[%d].Value = %q, want %q", i, sp.Value, "/R&D.md")
		}
	}

	const chID = "ch_01mb8vfrgmf0g9r15yxyymeemf"
	wantTarget := uri.FormatIdentityURI(chID, "contact", "a&b")
	raw := "morning://channels/" + chID + "/contacts/a&b"
	encoded := "morning://channels/" + chID + "/contacts/a%26b"
	for _, tc := range []struct {
		name string
		doc  string
	}{
		{"autolink", "<" + raw + ">"},
		{"inline", "[label](" + raw + ")"},
		{"reference", "[label][k]\n\n[k]: " + raw},
		{"percent_encoded_autolink", "<" + encoded + ">"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ExtractDocumentTargetURIs(tc.doc)
			if !slices.Equal(got, []string{wantTarget}) {
				t.Fatalf("ExtractDocumentTargetURIs(%q) = %v, want [%q]", tc.doc, got, wantTarget)
			}
		})
	}
}
