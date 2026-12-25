package http

import (
	"github.com/gin-gonic/gin"

	basehttp "github.com/vibeidle/morning/internal/base/http"
	"github.com/vibeidle/morning/pkg/errors"
)

// SessionsQuery contains source session list pagination and filters; filter is the raw text of a single JSON object.
type SessionsQuery struct {
	// After is the lower-bound cursor returned by the source, not a sync checkpoint.
	After string `form:"after" binding:"max=8192" maxLength:"8192"`
	// Before is the exclusive upper bound, mutually exclusive with after; END locates the last page without changing order.
	Before string `form:"before" binding:"max=8192" maxLength:"8192"`
	// Limit is the per-page limit; zero defaults to 100, with a maximum of 500.
	Limit int `form:"limit,default=100" binding:"min=1,max=500"`
	// Filter is the source-declared filter object as URL-encoded JSON; omission equals an empty object.
	Filter string `form:"filter"`
}

// sessionsQuery binds and validates source session list parameters; repeated filter parameters return 400.
func sessionsQuery(c *gin.Context) (SessionsQuery, bool) {
	if len(c.Request.URL.Query()["filter"]) > 1 {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("filter must be supplied once."))
		return SessionsQuery{}, false
	}
	var query SessionsQuery
	if c.ShouldBindQuery(&query) != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("Invalid source pagination."))
		return SessionsQuery{}, false
	}
	if err := validateHistoryQuery(query.After, query.Before, query.Limit); err != nil {
		basehttp.Fail(c, err)
		return query, false
	}
	return query, true
}

// ListQuery defines pagination for server-synced information, separate from source cursors and sync Seq values.
type ListQuery struct {
	// After is the exclusive lower bound, mutually exclusive with before.
	After string `form:"after" binding:"max=8192" maxLength:"8192"`
	// Before is the exclusive upper bound; END locates the last page.
	Before string `form:"before" binding:"max=8192" maxLength:"8192"`
	// Limit defaults to 100, with a maximum of 500.
	Limit int `form:"limit,default=100" binding:"min=1,max=500"`
}

// HistoryQuery passes the source's continuation position and per-page limit.
type HistoryQuery struct {
	// After is the lower-bound cursor returned by the source, not a sync checkpoint.
	After string `form:"after" binding:"max=8192" maxLength:"8192"`
	// Before is the exclusive upper bound, mutually exclusive with after; END locates the last page without changing order.
	Before string `form:"before" binding:"max=8192" maxLength:"8192"`

	// Limit is the per-page limit; zero defaults to 100, with a maximum of 500.
	Limit int `form:"limit,default=100" binding:"min=1,max=500"`
}

// Validate checks source pagination boundaries; a zero limit uses the source default.
func (q HistoryQuery) Validate() error {
	return validateHistoryQuery(q.After, q.Before, q.Limit)
}

func validateHistoryQuery(after, before string, limit int) error {
	if after == "END" || limit < 0 || limit > 500 || len(after) > 8192 || len(before) > 8192 || after != "" && before != "" {
		return errors.ErrInvalidArgument
	}
	return nil
}
