package http

import (
	"encoding/base64"
	"encoding/json/v2"

	"github.com/gin-gonic/gin"

	basehttp "github.com/vibeidle/morning/internal/base/http"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

// PaginationResp describes available pagination directions in filtered results; each resource owns its cursor format.
// @Description has_more_before/after are always returned; when true, the corresponding cursor is a nonempty string; when false, it is omitted. Empty pages evaluate both sides independently from the input anchor; no cross-request snapshot is guaranteed.
type PaginationResp struct {
	// HasMoreBefore indicates whether records exist before the first item on the page.
	HasMoreBefore bool `json:"has_more_before" binding:"required"`
	// HasMoreAfter indicates whether records exist after the last item on the page.
	HasMoreAfter bool `json:"has_more_after" binding:"required"`
	// BeforeCursor is the cursor for earlier pages; omitted when has_more_before=false and nonempty when true.
	BeforeCursor *string `json:"before_cursor,omitempty" minLength:"1" maxLength:"8192"`
	// AfterCursor is the cursor for later pages; omitted when has_more_after=false and nonempty when true.
	AfterCursor *string `json:"after_cursor,omitempty" minLength:"1" maxLength:"8192"`
}

// ID lists use a compact version, resource path, and business key; other resources need not use this payload.
func keyCursor(scope, key string) *string {
	if key == "" {
		return nil
	}
	raw, _ := json.Marshal([3]string{"1", scope, key})
	return new(base64.RawURLEncoding.EncodeToString(raw))
}
func parseKeyCursor(scope, token string, valid func(string) bool) (string, error) {
	if len(token) > 8192 {
		return "", errors.ErrInvalidArgument.New("List cursor exceeds size limit")
	}
	if token == "" {
		return "", nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(token)
	var value []string
	if err != nil || json.Unmarshal(raw, &value) != nil || len(value) != 3 || value[0] != "1" || value[1] != scope || !valid(value[2]) {
		return "", errors.ErrInvalidArgument.New("Invalid list cursor")
	}
	return value[2], nil
}

// listPage parses only ID-list boundaries; messages and Agent sequences define their own cursors.
func listPage(c *gin.Context) (model.Page, bool) {
	return parseListPage(c, base.ValidKey)
}

func directoryListPage(c *gin.Context) (model.Page, bool) {
	return parseListPage(c, model.ValidDirectoryPosition)
}

func parseListPage(c *gin.Context, valid func(string) bool) (model.Page, bool) {
	var q ListQuery
	if c.ShouldBindQuery(&q) != nil || q.After != "" && q.Before != "" || c.Query("cursor") != "" || c.Query("page") != "" || c.Query("pageSize") != "" {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("Use mutually exclusive after/before and limit"))
		return model.Page{}, false
	}
	p := model.Page{Limit: q.Limit}
	var err error
	p.After, err = parseKeyCursor(c.Request.URL.Path, q.After, valid)
	if err == nil && q.Before == "END" {
		p.Before = database.KeyPageEnd
	} else if err == nil {
		p.Before, err = parseKeyCursor(c.Request.URL.Path, q.Before, valid)
	}
	if err != nil {
		basehttp.Fail(c, err)
		return p, false
	}
	return p, true
}

// readList keeps filtering and permissions consistent, probes one item on each side, and preserves the resource's total-count semantics.
func readList[T any](c *gin.Context, p model.Page, fetch func(model.Page) ([]T, error), key func(T) string) ([]T, PaginationResp, error) {
	rows, err := fetch(p)
	meta := PaginationResp{}
	if err != nil {
		return nil, meta, err
	}
	first, last := p.After, p.After
	if p.Before != "" && p.Before != database.KeyPageEnd {
		first, last = p.Before, p.Before
	}
	if len(rows) > 0 {
		first, last = key(rows[0]), key(rows[len(rows)-1])
	}
	if first != "" {
		more, e := fetch(model.Page{Before: first, Limit: 1})
		if e != nil {
			return nil, meta, e
		}
		meta.HasMoreBefore = len(more) > 0
	}
	if last != "" {
		more, e := fetch(model.Page{After: last, Limit: 1})
		if e != nil {
			return nil, meta, e
		}
		meta.HasMoreAfter = len(more) > 0
	}
	if meta.HasMoreBefore {
		meta.BeforeCursor = keyCursor(c.Request.URL.Path, first)
	}
	if meta.HasMoreAfter {
		meta.AfterCursor = keyCursor(c.Request.URL.Path, last)
	}
	for _, cursor := range []*string{meta.BeforeCursor, meta.AfterCursor} {
		if cursor != nil && len(*cursor) > 8192 {
			return nil, PaginationResp{}, errors.ErrResourceExhausted.New("List cursor exceeds size limit")
		}
	}
	return rows, meta, nil
}

func paginationResp(p base.Pagination) PaginationResp {
	r := PaginationResp{HasMoreBefore: p.HasMoreBefore, HasMoreAfter: p.HasMoreAfter}
	if p.BeforeCursor != "" {
		r.BeforeCursor = new(p.BeforeCursor)
	}
	if p.AfterCursor != "" {
		r.AfterCursor = new(p.AfterCursor)
	}
	return r
}
