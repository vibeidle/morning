package tool

import (
	"encoding/base64"
	"encoding/json/v2"
	"slices"
	"strings"
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestListCursorRejectsInvalidKeys(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"", "\x00", "a\x00b", " "} {
		raw, _ := json.Marshal([3]string{"1", "topics", key})
		cursor := base64.RawURLEncoding.EncodeToString(raw)
		for _, before := range []bool{false, true} {
			after, upper := cursor, ""
			if before {
				after, upper = "", cursor
			}
			_, _, err := discoveryList("topics", after, upper, 1, func(model.Page) ([]string, error) { return nil, nil }, func(v string) string { return v })
			if !errors.Is(err, errors.ErrInvalidArgument) {
				t.Fatal(key, before, err)
			}
		}
	}
}

func TestDiscoveryPaginationDirections(t *testing.T) {
	t.Parallel()
	values := []string{"a", "b", "c"}
	fetch := func(p model.Page) ([]string, error) {
		var rows []string
		for _, v := range values {
			if p.After != "" && v <= p.After || p.Before != "" && p.Before != database.KeyPageEnd && v >= p.Before {
				continue
			}
			rows = append(rows, v)
		}
		n, err := p.PageSize()
		if err != nil {
			return nil, err
		}
		if len(rows) > n {
			if p.Before != "" {
				rows = rows[len(rows)-n:]
			} else {
				rows = rows[:n]
			}
		}
		return rows, nil
	}
	read := func(after, before string, limit int, want []string, moreBefore, moreAfter bool) base.Pagination {
		t.Helper()
		rows, p, err := discoveryList("contacts", after, before, limit, fetch, func(s string) string { return s })
		if err != nil || !slices.Equal(rows, want) || p.HasMoreBefore != moreBefore || p.HasMoreAfter != moreAfter || (p.BeforeCursor != "") != moreBefore || (p.AfterCursor != "") != moreAfter {
			t.Fatalf("rows=%v pagination=%+v error=%v", rows, p, err)
		}
		return p
	}
	first := read("", "", 1, []string{"a"}, false, true)
	middle := read(first.AfterCursor, "", 1, []string{"b"}, true, true)
	last := read(middle.AfterCursor, "", 1, []string{"c"}, true, false)
	read("", middle.BeforeCursor, 1, []string{"a"}, false, true)
	read("", "END", 500, values, false, false)
	read(last.BeforeCursor, "", 1, nil, true, false)
	read("", first.AfterCursor, 1, nil, false, true)
	values = []string{"a", "c"}
	read(middle.AfterCursor, "", 1, []string{"c"}, true, false)
	values = nil
	read("", "END", 1, nil, false, false)
}

func TestDiscoveryCursorLongPosition(t *testing.T) {
	t.Parallel()
	// The fixed v1 cursor's position decodes to ["alpha","alice"].
	const next = "WyJiZXRhIiwiYm9iIl0" // ["beta","bob"]
	rows, _, err := readDiscoveryList("ListContacts", "WyIxIiwiTGlzdENvbnRhY3RzIiwiV3lKaGJIQm9ZU0lzSW1Gc2FXTmxJbDAiXQ", "", 1, func(p model.Page) ([]string, error) {
		if p.After == "WyJhbHBoYSIsImFsaWNlIl0" && p.Before == "" {
			return []string{next}, nil
		}
		return nil, nil
	}, func(v string) string { return v }, model.ValidDirectoryPosition)
	if err != nil || !slices.Equal(rows, []string{next}) {
		t.Fatalf("fixed directory cursor page = %v, err=%v", rows, err)
	}
	for _, row := range []model.Contact{{ID: strings.Repeat("x", 512), SortName: "a"}, {ID: "x", SortName: strings.Repeat("a", 401)}} {
		position := model.DirectoryPosition(row.SortName, row.ID)
		fetch := func(p model.Page) ([]string, error) {
			if p.Before != "" {
				return nil, nil
			}
			return []string{position}, nil
		}
		key := func(v string) string { return v }
		_, meta, err := readDiscoveryList("ListContacts", "", "", 1, fetch, key, model.ValidDirectoryPosition)
		if err != nil || meta.AfterCursor == "" {
			t.Fatal(meta, err)
		}
		if _, _, err := readDiscoveryList("ListContacts", meta.AfterCursor, "", 1, fetch, key, model.ValidDirectoryPosition); err != nil {
			t.Fatal("server rejected its emitted directory position", len(position), err)
		}
	}
}

func TestDiscoveryDirectoryCursorBounds(t *testing.T) {
	t.Parallel()
	position := model.DirectoryPosition(strings.Repeat("a", 5000), "x")
	rows, meta, err := readDiscoveryList("ListContacts", "", "", 1, func(p model.Page) ([]string, error) {
		if p.Before != "" {
			return nil, nil
		}
		return []string{position}, nil
	}, func(v string) string { return v }, model.ValidDirectoryPosition)
	if !errors.Is(err, errors.ErrResourceExhausted) || rows != nil || meta.AfterCursor != "" {
		t.Fatal("emitted an unusable cursor", meta, err)
	}
	for _, position := range []string{model.DirectoryPosition("a", strings.Repeat("x", 513)), model.DirectoryPosition("a\x00b", "x")} {
		raw, _ := json.Marshal([3]string{"1", "ListContacts", position})
		_, _, err := readDiscoveryList("ListContacts", base64.RawURLEncoding.EncodeToString(raw), "", 1, func(model.Page) ([]string, error) { return nil, nil }, func(v string) string { return v }, model.ValidDirectoryPosition)
		if !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatal(err)
		}
	}
}
