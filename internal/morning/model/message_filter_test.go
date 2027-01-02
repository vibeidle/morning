package model

import (
	"slices"
	"strings"
	"testing"

	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestNormalizeMessageFilters(t *testing.T) {
	t.Parallel()

	t.Run("nil and empty return non-nil empty slice encoding as []", func(t *testing.T) {
		for _, in := range [][]MessageFilter{nil, {}, {{}}, {{MentionSelf: false}}} {
			got, err := NormalizeMessageFilters(in)
			if err != nil {
				t.Fatalf("NormalizeMessageFilters(%+v) error: %v", in, err)
			}
			if got == nil || len(got) != 0 {
				t.Fatalf("NormalizeMessageFilters(%+v) = %#v, want non-nil empty slice", in, got)
			}
			encoded, encErr := sqltype.EncodeJSON(got)
			if encErr != nil {
				t.Fatalf("EncodeJSON error: %v", encErr)
			}
			if string(encoded.Bytes()) != "[]" {
				t.Fatalf("encoded JSON = %s, want []", string(encoded.Bytes()))
			}
		}
	})

	t.Run("R2 blank contains/prefixes/ignorePrefixes return ErrInvalidArgument", func(t *testing.T) {
		cases := []MessageFilter{
			{Contains: []string{"  "}},
			{Contains: []string{"ok", ""}},
			{Prefixes: []string{"   "}},
			{Prefixes: []string{"\t\n"}},
			{IgnorePrefixes: []string{"  "}},
		}
		for _, f := range cases {
			_, err := NormalizeMessageFilters([]MessageFilter{f})
			if !errors.Is(err, errors.ErrInvalidArgument) {
				t.Fatalf("NormalizeMessageFilters(%+v) err = %v, want ErrInvalidArgument", f, err)
			}
		}
		_, err := NormalizeMessageFilters([]MessageFilter{{}, {Contains: []string{"  "}}})
		if !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("expected ErrInvalidArgument when mixed with empty group, got %v", err)
		}
	})

	t.Run("dedup preserves order, trims contains both ends, keeps trailing space on prefixes", func(t *testing.T) {
		got, err := NormalizeMessageFilters([]MessageFilter{
			{
				MentionSelf:    true,
				Contains:       []string{" 退款 ", "Refund", "refund", "故障"},
				Prefixes:       []string{"  /ask ", "/ASK ", "/工单 "},
				IgnorePrefixes: []string{"  # ", "# ", "//"},
			},
		})
		if err != nil {
			t.Fatalf("NormalizeMessageFilters error: %v", err)
		}
		if len(got) != 1 {
			t.Fatalf("len = %d, want 1", len(got))
		}
		wantContains := []string{"退款", "Refund", "故障"}
		if !slices.Equal(got[0].Contains, wantContains) {
			t.Fatalf("Contains = %#v, want %#v", got[0].Contains, wantContains)
		}
		wantPrefixes := []string{"/ask ", "/工单 "}
		if !slices.Equal(got[0].Prefixes, wantPrefixes) {
			t.Fatalf("Prefixes = %#v, want %#v", got[0].Prefixes, wantPrefixes)
		}
		wantIgnore := []string{"# ", "//"}
		if !slices.Equal(got[0].IgnorePrefixes, wantIgnore) {
			t.Fatalf("IgnorePrefixes = %#v, want %#v", got[0].IgnorePrefixes, wantIgnore)
		}
	})

	t.Run("limits enforced", func(t *testing.T) {
		tooManyGroups := make([]MessageFilter, MaxMessageFilterGroups+1)
		for i := range tooManyGroups {
			tooManyGroups[i] = MessageFilter{MentionSelf: true}
		}
		if _, err := NormalizeMessageFilters(tooManyGroups); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("expected group limit error, got %v", err)
		}

		tooManyContains := make([]string, MaxMessageFilterContains+1)
		for i := range tooManyContains {
			tooManyContains[i] = "k" + strings.Repeat("a", i)
		}
		if _, err := NormalizeMessageFilters([]MessageFilter{{Contains: tooManyContains}}); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("expected contains limit error, got %v", err)
		}

		longContains := strings.Repeat("中", MaxMessageFilterContainsRunes+1)
		if _, err := NormalizeMessageFilters([]MessageFilter{{Contains: []string{longContains}}}); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("expected contains rune length error, got %v", err)
		}

		tooManyPrefixes := make([]string, MaxMessageFilterPrefixes+1)
		for i := range tooManyPrefixes {
			tooManyPrefixes[i] = "/" + strings.Repeat("p", i+1)
		}
		if _, err := NormalizeMessageFilters([]MessageFilter{{Prefixes: tooManyPrefixes}}); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("expected prefixes limit error, got %v", err)
		}

		longPrefix := strings.Repeat("x", MaxMessageFilterPrefixRunes+1)
		if _, err := NormalizeMessageFilters([]MessageFilter{{IgnorePrefixes: []string{longPrefix}}}); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("expected ignorePrefixes rune length error, got %v", err)
		}
	})
}

func TestMatchMessageFilters(t *testing.T) {
	t.Parallel()

	t.Run("DirectState three-state matching", func(t *testing.T) {
		filters := []MessageFilter{{DirectOnly: true}}
		if !NeedsDirectCheck(filters) {
			t.Fatal("NeedsDirectCheck = false, want true")
		}
		if HasContentConditions(filters) {
			t.Fatal("HasContentConditions = true, want false")
		}
		if !MatchesMessageMetadataFilters(filters, MessageInput{}, DirectStateDirect) {
			t.Fatal("DirectStateDirect should match DirectOnly")
		}
		if MatchesMessageMetadataFilters(filters, MessageInput{}, DirectStateNotDirect) {
			t.Fatal("DirectStateNotDirect should not match DirectOnly")
		}
		if MatchesMessageMetadataFilters(filters, MessageInput{}, DirectStateUnresolved) {
			t.Fatal("DirectStateUnresolved should not match DirectOnly")
		}
	})

	t.Run("OR directOnly or mentionSelf", func(t *testing.T) {
		filters := []MessageFilter{{DirectOnly: true}, {MentionSelf: true}}
		if !MatchesMessageMetadataFilters(filters, MessageInput{IsMentionSelf: true}, DirectStateNotDirect) {
			t.Fatal("mention in group should match OR")
		}
		if !MatchesMessageMetadataFilters(filters, MessageInput{IsMentionSelf: false}, DirectStateDirect) {
			t.Fatal("direct without mention should match OR")
		}
		if MatchesMessageMetadataFilters(filters, MessageInput{IsMentionSelf: false}, DirectStateNotDirect) {
			t.Fatal("non-mention in group should not match")
		}
	})

	t.Run("contains, prefixes with leading whitespace and trailing space, longest prefix wins, ignorePrefixes overrides", func(t *testing.T) {
		filters := []MessageFilter{
			{
				Contains:       []string{"退款", "Refund"},
				Prefixes:       []string{"/ask", "/ask-all ", "/ask "},
				IgnorePrefixes: []string{"#"},
			},
		}
		if !HasContentConditions(filters) {
			t.Fatal("HasContentConditions = false, want true")
		}

		idx, prefix := MatchMessageFilters(filters, MessageInput{Content: "   /ASK-ALL 申请退款"}, DirectStateNotDirect)
		if !slices.Equal(idx, []int{0}) || prefix != "/ask-all " {
			t.Fatalf("got idx=%v prefix=%q, want [0] and \"/ask-all \"", idx, prefix)
		}

		idx, prefix = MatchMessageFilters(filters, MessageInput{Content: "/ask REFUND please"}, DirectStateNotDirect)
		if !slices.Equal(idx, []int{0}) || prefix != "/ask " {
			t.Fatalf("got idx=%v prefix=%q, want [0] and \"/ask \"", idx, prefix)
		}

		idx, prefix = MatchMessageFilters(filters, MessageInput{Content: "/ask hello"}, DirectStateNotDirect)
		if len(idx) != 0 || prefix != "" {
			t.Fatalf("expected miss when contains absent, got idx=%v prefix=%q", idx, prefix)
		}

		ignoreOnly := []MessageFilter{{Contains: []string{"退款"}, IgnorePrefixes: []string{"#"}}}
		idx, _ = MatchMessageFilters(ignoreOnly, MessageInput{Content: "  #内部讨论 退款"}, DirectStateNotDirect)
		if len(idx) != 0 {
			t.Fatalf("expected ignorePrefixes to block match, got %v", idx)
		}

		idx, _ = MatchMessageFilters([]MessageFilter{{IgnorePrefixes: []string{"#"}}}, MessageInput{Content: "normal"}, DirectStateNotDirect)
		if !slices.Equal(idx, []int{0}) {
			t.Fatalf("expected ignore-only filter to match normal msg, got %v", idx)
		}
	})

	t.Run("M8 longest matched prefix compares lowercased rune count rather than UTF-8 byte length", func(t *testing.T) {
		sameGroup, err := NormalizeMessageFilters([]MessageFilter{{Prefixes: []string{"\u212a", "ka"}}})
		if err != nil {
			t.Fatalf("NormalizeMessageFilters error: %v", err)
		}
		idx, prefix := MatchMessageFilters(sameGroup, MessageInput{Content: "ka test"}, DirectStateNotDirect)
		if !slices.Equal(idx, []int{0}) || prefix != "ka" {
			t.Fatalf("same-group got idx=%v prefix=%q, want [0] and \"ka\"", idx, prefix)
		}

		crossGroups, err := NormalizeMessageFilters([]MessageFilter{
			{Prefixes: []string{"\u212a"}},
			{Prefixes: []string{"ka"}},
		})
		if err != nil {
			t.Fatalf("NormalizeMessageFilters error: %v", err)
		}
		idx, prefix = MatchMessageFilters(crossGroups, MessageInput{Content: "ka test"}, DirectStateNotDirect)
		if !slices.Equal(idx, []int{0, 1}) || prefix != "ka" {
			t.Fatalf("cross-group got idx=%v prefix=%q, want [0 1] and \"ka\"", idx, prefix)
		}
	})
}
