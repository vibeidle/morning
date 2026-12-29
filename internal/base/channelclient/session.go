package channelclient

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// SessionPage is a source session list, not a projection of the server message store.
type SessionPage struct {
	// Items contains complete records for the current page; empty pages use an empty array.
	Items []SessionResp `json:"items"`

	// Pagination is the current page's position in both directions.
	Pagination base.Pagination `json:"pagination"`

	// Total is the exact total under the current filter, unaffected by cursors; omitted when counting is expensive.
	Total *int64 `json:"total,omitempty"`
}

// GetSession makes one call through the fixed account's reverse connection; the result does not trigger message archiving or automatic resending.
func (c *Client) GetSession(ctx context.Context, sessionID string) (SessionResp, error) {
	if !base.ValidKey(sessionID) {
		return SessionResp{}, errors.ErrInvalidArgument
	}
	result, err := c.standard[SessionResp](ctx, ToolSessionGet, map[string]string{"sessionID": sessionID})
	if err == nil {
		if result.ID != sessionID {
			return SessionResp{}, errors.ErrUpstream.New("Channel returned a different or invalid source entity.")
		}
		if err = validateRecordSize(result); err != nil {
			return result, err
		}
	}
	if err != nil {
		return SessionResp{}, err
	}
	return result, nil
}

// ListSessions makes one call through the fixed account's reverse connection; empty filter is omitted, otherwise it is passed through unchanged.
func (c *Client) ListSessions(ctx context.Context, after, before string, filter SessionFilter, limit int) (SessionPage, error) {
	if !validPageBounds(after, before) {
		return SessionPage{}, errors.ErrInvalidArgument
	}
	limit, err := normalizeLimit(limit)
	if err != nil {
		return SessionPage{}, err
	}
	arguments := PageQuery{After: after, Before: before, Limit: limit}
	if filter.raw != "" {
		arguments.Filter = jsontext.Value(filter.raw)
	}
	result, err := c.callPage[SessionPage](ctx, ToolSessionList, arguments)
	if err == nil {
		if err := validatePage(result.Pagination, result.Total, len(result.Items), limit, after, before, currentDirection(result.Pagination, after, before, true)); err != nil {
			return result, err
		}
		for _, item := range result.Items {
			if !base.ValidKey(item.ID) {
				return result, errors.ErrUpstream.New("Channel returned an invalid session ID.")
			}
			if err = validateRecordSize(item); err != nil {
				return result, err
			}
		}
	}
	return result, err
}

func normalizeLimit(limit int) (int, error) {
	if limit < 0 || limit > 500 {
		return 0, errors.ErrInvalidArgument.New("limit must be zero or between 1 and 500")
	}
	if limit == 0 {
		return 100, nil
	}
	return limit, nil
}

func validatePage(p base.Pagination, total *int64, count, limit int, after, before string, currentMore bool) error {
	return validatePageWithOptions(p, total, count, limit, after, before, currentMore, false)
}

func validatePageWithOptions(p base.Pagination, total *int64, count, limit int, after, before string, currentMore, allowEmptyBeforeAdvance bool) error {
	emptyBeforeAdvance := allowEmptyBeforeAdvance && before != "" && p.HasMoreBefore && p.BeforeCursor != "" && p.BeforeCursor != "END" && p.BeforeCursor != before
	if p.HasMoreBefore != (p.BeforeCursor != "") || p.HasMoreAfter != (p.AfterCursor != "") || p.BeforeCursor == "END" || p.AfterCursor == "END" || len(p.BeforeCursor) > 4096 || len(p.AfterCursor) > 4096 || total != nil && (*total < 0 || *total < int64(count)) || count > cmp.Or(limit, 100) || count == 0 && currentMore && !emptyBeforeAdvance || after != "" && p.AfterCursor == after || before != "" && p.BeforeCursor == before {
		return InvalidPagination(errors.ErrUpstream.New("Channel returned invalid page metadata."))
	}
	return nil
}

// currentDirection reports whether the current read direction still claims more items; without an explicit cursor, it uses the resource's default direction.
func currentDirection(p base.Pagination, after, before string, forwardDefault bool) bool {
	switch {
	case after != "":
		return p.HasMoreAfter
	case before != "":
		return p.HasMoreBefore
	case forwardDefault:
		return p.HasMoreAfter
	default:
		return p.HasMoreBefore
	}
}

func validPageBounds(after, before string) bool {
	return after != "END" && (after == "" || before == "") && len(after) <= 4096 && len(before) <= 4096
}

// callPage requires the source to explicitly report both directions so missing metadata is not mistaken for completed history reading.
func (c *Client) callPage[T any](ctx context.Context, name string, arguments any) (T, error) {
	var result T
	raw, err := c.standard[jsontext.Value](ctx, name, arguments)
	if err != nil {
		return result, err
	}
	seen := false
	pagination := json.UnmarshalFunc(func(data []byte, p *base.Pagination) error {
		var wire struct {
			Before       *bool          `json:"has_more_before"`
			After        *bool          `json:"has_more_after"`
			BeforeCursor jsontext.Value `json:"before_cursor"`
			AfterCursor  jsontext.Value `json:"after_cursor"`
		}
		if err := json.Unmarshal(data, &wire); err != nil {
			return err
		}
		if wire.Before == nil || wire.After == nil {
			return errors.ErrUpstream
		}
		p.HasMoreBefore, p.HasMoreAfter = *wire.Before, *wire.After
		for _, direction := range []struct {
			more   bool
			raw    jsontext.Value
			cursor *string
		}{
			{p.HasMoreBefore, wire.BeforeCursor, &p.BeforeCursor},
			{p.HasMoreAfter, wire.AfterCursor, &p.AfterCursor},
		} {
			if !direction.more {
				if len(direction.raw) != 0 {
					return errors.ErrUpstream
				}
			} else if direction.raw.Kind() != '"' || json.Unmarshal(direction.raw, direction.cursor) != nil || *direction.cursor == "" {
				return errors.ErrUpstream
			}
		}
		seen = true
		return nil
	})
	if err := json.Unmarshal(raw, &result, json.WithUnmarshalers(pagination)); err != nil || !seen {
		return result, InvalidPagination(errors.ErrUpstream.New("Channel returned missing or invalid page metadata."))
	}
	return result, nil
}

// CreateSession creates a source session without precreating local business records.
func (c *Client) CreateSession(ctx context.Context, name string, options jsontext.Value) (SessionResp, error) {
	result, err := c.standard[SessionResp](ctx, ToolSessionCreate, struct {
		Name    string         `json:"name,omitempty"`
		Options jsontext.Value `json:"options,omitzero"`
	}{name, options})
	if err == nil && !base.ValidKey(result.ID) {
		err = errors.ErrUpstream.New("Channel returned an invalid session ID.")
	}
	return result, err
}

// CancelSession asks the source to cancel the current session's Run.
func (c *Client) CancelSession(ctx context.Context, sessionID string) (CancelSessionResp, error) {
	if !base.ValidKey(sessionID) {
		return CancelSessionResp{}, errors.ErrInvalidArgument
	}
	return c.standard[CancelSessionResp](ctx, ToolSessionCancel, map[string]string{"sessionID": sessionID})
}
