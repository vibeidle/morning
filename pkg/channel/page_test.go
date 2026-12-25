package channel

import (
	"encoding/json/v2"
	"strings"
	"testing"

	"github.com/vibeidle/morning/pkg/channel/model"
)

func TestPage(t *testing.T) {
	t.Parallel()
	items := []string{"a", "b", "c", "d"}
	pos := func(v string) string { return v }
	first, err := Page(items, model.PageQuery{Limit: 2}, "scope", pos, 9)
	if err != nil || len(first.Items) != 2 || first.Items[0] != "a" || !first.Pagination.HasMoreAfter || first.Pagination.HasMoreBefore {
		t.Fatal(first, err)
	}
	second, err := Page(items, model.PageQuery{After: first.Pagination.AfterCursor, Limit: 2}, "scope", pos, 0)
	if err != nil || len(second.Items) != 2 || second.Items[0] != "c" || second.Pagination.HasMoreAfter || !second.Pagination.HasMoreBefore {
		t.Fatal(second, err)
	}
	reverse, err := Page(items, model.PageQuery{Before: "END", Limit: 3}, "scope", pos, 9)
	if err != nil || len(reverse.Items) != 2 || reverse.Items[0] != "c" || !reverse.Pagination.HasMoreBefore {
		t.Fatal(reverse, err)
	}
	back, err := Page(items, model.PageQuery{Before: reverse.Pagination.BeforeCursor}, "scope", pos, 0)
	if err != nil || len(back.Items) != 2 || back.Items[1] != "b" {
		t.Fatal(back, err)
	}
	removed, err := Page([]string{"a", "c", "d"}, model.PageQuery{After: first.Pagination.AfterCursor}, "scope", pos, 0)
	if err != nil || len(removed.Items) != 2 || removed.Items[0] != "c" {
		t.Fatal(removed, err)
	}
	for _, q := range []model.PageQuery{{After: "invalid"}, {After: "END"}, {After: "a", Before: "b"}, {Limit: 501}, {After: first.Pagination.AfterCursor}} {
		if _, err := Page(items, q, "other-scope", pos, 0); err == nil {
			t.Fatal("invalid query accepted", q)
		}
	}
	raw, _ := json.Marshal(first.Items)
	if len(raw) > 9 {
		t.Fatal("budget exceeded", string(raw))
	}
	if _, err := Page(items, model.PageQuery{}, "scope", pos, 2); err == nil {
		t.Fatal("oversized item accepted")
	}
	empty, err := Page([]string{}, model.PageQuery{}, "scope", pos, 0)
	if err != nil || empty.Items == nil || empty.Pagination.HasMoreAfter {
		t.Fatal(empty, err)
	}
	if _, err := Page([]string{}, model.PageQuery{}, "scope", pos, 1); err == nil {
		t.Fatal("budget smaller than an empty array accepted")
	}
}

func TestPageEmptyContinuation(t *testing.T) {
	t.Parallel()
	pos := func(v string) string { return v }
	for _, test := range []struct {
		name, anchor string
		items        []string
		before       bool
		moreBefore   bool
		moreAfter    bool
	}{
		{"past-end", "c", []string{"a", "c"}, false, true, false},
		{"before-start", "a", []string{"a", "c"}, true, false, true},
		{"deleted-end", "d", []string{"a", "c"}, false, true, false},
		{"deleted-start", "0", []string{"a", "c"}, true, false, true},
		{"all-deleted", "a", nil, false, false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			token, err := EncodeCursor(pageCursor{Version: 1, Scope: "scope", Position: test.anchor})
			if err != nil {
				t.Fatal(err)
			}
			q := model.PageQuery{After: token}
			if test.before {
				q = model.PageQuery{Before: token}
			}
			page, err := Page(test.items, q, "scope", pos, 0)
			if err != nil || len(page.Items) != 0 || page.Pagination.HasMoreBefore != test.moreBefore || page.Pagination.HasMoreAfter != test.moreAfter {
				t.Fatal(page, err)
			}
			if (page.Pagination.BeforeCursor == token) != test.moreBefore || (page.Pagination.AfterCursor == token) != test.moreAfter {
				t.Fatal("empty continuation lost anchor", page)
			}
		})
	}
	if _, err := EncodeCursor(strings.Repeat("a", 4096)); err == nil {
		t.Fatal("oversized cursor accepted")
	}
}

func TestPageLargeItemBudget(t *testing.T) {
	t.Parallel()
	pos := func(v string) string { return v }
	for _, test := range []struct {
		name string
		size int
		ok   bool
	}{
		{"P04-SI-minus-1", MaxItemBytes - 3, true},
		{"P04-SI", MaxItemBytes - 2, true},
		{"P05-SI-plus-1", MaxItemBytes - 1, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			item := strings.Repeat("a", test.size)
			page, err := Page([]string{item}, model.PageQuery{}, "scope", pos, 0)
			if test.ok {
				if err != nil || len(page.Items) != 1 || page.Pagination.HasMoreAfter || page.Pagination.HasMoreBefore {
					t.Fatalf("large item page = %d %+v %v", len(page.Items), page.Pagination, err)
				}
				return
			}
			if err == nil || len(page.Items) != 0 {
				t.Fatal("P10/P05: oversized item produced a successful page", page, err)
			}
		})
	}
}
