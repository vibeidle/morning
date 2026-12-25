package http

import (
	"encoding/base64"
	"encoding/json/v2"
	"fmt"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestListPaginationBoundaries(t *testing.T) {
	t.Parallel()
	values := []string{"1", "2", "3", "4", "5", "6", "7", "8"}
	fetch := func(p model.Page) ([]string, error) {
		out := []string{}
		for _, v := range values {
			if p.After != "" && v <= p.After || p.Before != "" && p.Before != database.KeyPageEnd && v >= p.Before {
				continue
			}
			out = append(out, v)
		}
		n, e := p.PageSize()
		if e != nil {
			return nil, e
		}
		if len(out) > n {
			if p.Before != "" {
				out = out[len(out)-n:]
			} else {
				out = out[:n]
			}
		}
		return out, nil
	}
	read := func(query string, want []string, before, after bool) PaginationResp {
		t.Helper()
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest("GET", "/api/v1/automations?"+query, nil)
		p, ok := listPage(c)
		if !ok {
			t.Fatal(rec.Body.String())
		}
		rows, meta, e := readList(c, p, fetch, func(s string) string { return s })
		if e != nil || !slices.Equal(rows, want) || meta.HasMoreBefore != before || meta.HasMoreAfter != after {
			t.Fatalf("%s: %v %+v %v", query, rows, meta, e)
		}
		if (meta.BeforeCursor != nil) != before || (meta.AfterCursor != nil) != after {
			t.Fatal("cursor availability differs from flags", meta)
		}
		return meta
	}
	first := read("limit=3", []string{"1", "2", "3"}, false, true)
	second := read("limit=3&after="+*first.AfterCursor, []string{"4", "5", "6"}, true, true)
	read("limit=3&before="+*second.BeforeCursor, []string{"1", "2", "3"}, false, true)
	last := read("limit=3&before=END", []string{"6", "7", "8"}, true, false)
	read("limit=2&before="+*last.BeforeCursor, []string{"4", "5"}, true, true)
	edge := read("limit=1&before=END", []string{"8"}, true, false)
	empty := read("after="+*edge.BeforeCursor, nil, true, false)
	if empty.BeforeCursor == nil || *empty.BeforeCursor != *edge.BeforeCursor {
		t.Fatal("lost empty anchor")
	}
	front := read("limit=1", []string{"1"}, false, true)
	empty = read("before="+*front.AfterCursor, nil, false, true)
	if empty.AfterCursor == nil || *empty.AfterCursor != *front.AfterCursor {
		t.Fatal("lost reverse empty anchor")
	}
	read("limit=500", values, false, false)
	values = slices.Delete(values, 2, 3)
	read("after="+*first.AfterCursor+"&limit=3", []string{"4", "5", "6"}, true, true)
	values = []string{"A", "END", "Z"}
	middle := read("limit=1&after="+*keyCursor("/api/v1/automations", "A"), []string{"END"}, true, true)
	read("before="+*middle.BeforeCursor, []string{"A"}, false, true)
	values = nil
	empty = read("before=END", nil, false, false)
	raw, e := json.Marshal(empty)
	if e != nil || string(raw) != `{"has_more_before":false,"has_more_after":false}` {
		t.Fatal(string(raw), e)
	}
	wrongVersion := base64.RawURLEncoding.EncodeToString([]byte(`["2","/api/v1/automations","1"]`))
	for _, q := range []string{"limit=0", "limit=501", "after=END", "after=bad", "after=" + wrongVersion, "before=" + *keyCursor("/api/v1/automations", "\x00"), "after=" + *keyCursor("/api/v1/automations", "a\x00b"), "after=" + url.QueryEscape(*keyCursor("/api/v1/entities", "1")), "after=" + *first.AfterCursor + "&before=END"} {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest("GET", fmt.Sprintf("/api/v1/automations?%s", q), nil)
		if _, ok := listPage(c); ok || rec.Code != 400 {
			t.Fatalf("accepted %s: %d", q, rec.Code)
		}
	}
}

// TestDirectoryCursorLongPosition uses a fixed v1 cursor for the contacts path and ["alpha","alice"], independent of keyCursor.
func TestDirectoryCursorLongPosition(t *testing.T) {
	t.Parallel()
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("GET", "/api/v1/channels/test/contacts?after=WyIxIiwiL2FwaS92MS9jaGFubmVscy90ZXN0L2NvbnRhY3RzIiwiV3lKaGJIQm9ZU0lzSW1Gc2FXTmxJbDAiXQ", nil)
	page, ok := directoryListPage(c)
	if !ok || page.After != "WyJhbHBoYSIsImFsaWNlIl0" {
		t.Fatalf("fixed directory cursor = %+v, ok=%v", page, ok)
	}
	for _, row := range []model.Contact{{ID: strings.Repeat("x", 512), SortName: "a"}, {ID: "x", SortName: strings.Repeat("a", 401)}} {
		scope := "/api/v1/channels/test/contacts"
		position := model.DirectoryPosition(row.SortName, row.ID)
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest("GET", scope, nil)
		_, meta, err := readList(c, model.Page{Limit: 1}, func(p model.Page) ([]string, error) {
			if p.Before != "" {
				return nil, nil
			}
			return []string{position}, nil
		}, func(v string) string { return v })
		if err != nil || meta.AfterCursor == nil {
			t.Fatal(meta, err)
		}
		c.Request = httptest.NewRequest("GET", scope+"?after="+*meta.AfterCursor, nil)
		page, ok := directoryListPage(c)
		if !ok || page.After != position {
			t.Fatal("server rejected its emitted directory position", len(position), ok)
		}
	}
}

func TestDirectoryCursorBounds(t *testing.T) {
	t.Parallel()
	scope := "/api/v1/channels/test/contacts"
	position := model.DirectoryPosition(strings.Repeat("a", 5000), "x")
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("GET", scope, nil)
	rows, meta, err := readList(c, model.Page{Limit: 1}, func(p model.Page) ([]string, error) {
		if p.Before != "" {
			return nil, nil
		}
		return []string{position}, nil
	}, func(v string) string { return v })
	if !errors.Is(err, errors.ErrResourceExhausted) || rows != nil || meta.AfterCursor != nil {
		t.Fatal("emitted an unusable cursor", meta, err)
	}
	for _, position := range []string{model.DirectoryPosition("a", strings.Repeat("x", 513)), model.DirectoryPosition("a\x00b", "x"), position} {
		c.Request = httptest.NewRequest("GET", scope+"?after="+*keyCursor(scope, position), nil)
		if _, ok := directoryListPage(c); ok {
			t.Fatal("accepted invalid or oversized directory cursor")
		}
	}
}
