package channelclient

import (
	"context"
	"encoding/json/v2"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// SyncRecord is a parsed source record; exactly one of Contact and Group is non-nil.
// Group member counting and domain conversion reuse the same decoding, without passing raw JSON further.
type SyncRecord struct {
	// Contact is the parsed contact; nil for group records.
	Contact *ContactResp
	// Group is the parsed group with complete members; nil for contact records.
	Group *GroupResp
}

// Sync validates sync.pull SSE; records are staged without committing the database before a complete terminal state.
func (c *Client) Sync(ctx context.Context, refresh bool, emit func(SyncRecord) error) (SyncResult, error) {
	var result SyncResult
	header, trailer := false, false
	var size int64
	arguments, _ := json.Marshal(struct {
		Refresh bool `json:"refresh"`
	}{refresh})
	_, err := c.standardCall(ctx, ToolSyncPull, arguments, true, func(frame ToolFrame) error {
		if frame.ID == 0 {
			return nil
		}
		size += int64(len(frame.Data))
		if size > 1<<30 {
			return errors.ErrResourceExhausted
		}
		if frame.Event == "error" {
			return nil
		}
		if frame.Event == "done" {
			var done map[string]any
			if !trailer || json.Unmarshal(frame.Data, &done) != nil || len(done) != 0 {
				return base.ErrSyncInvalid
			}
			return nil
		}
		if trailer {
			return base.ErrSyncInvalid
		}
		switch frame.Event {
		case "sync.header":
			var first struct {
				Seq int64 `json:"seq"`
			}
			if header || json.Unmarshal(frame.Data, &first) != nil || first.Seq < 1 || frame.ID != 1 {
				return base.ErrSyncInvalid
			}
			result.Seq = first.Seq
			header = true
		case "sync.contact":
			var value ContactResp
			if !header || json.Unmarshal(frame.Data, &value) != nil {
				return base.ErrSyncInvalid
			}
			result.Contacts++
			if err := emit(SyncRecord{Contact: &value}); err != nil {
				return err
			}
		case "sync.group":
			var value GroupResp
			if !header || json.Unmarshal(frame.Data, &value) != nil {
				return base.ErrSyncInvalid
			}
			result.Groups++
			result.MemberRefs += len(value.Members)
			if err := emit(SyncRecord{Group: &value}); err != nil {
				return err
			}
		case "sync.trailer":
			var counts SyncResult
			if !header || json.Unmarshal(frame.Data, &counts) != nil || counts != result {
				return base.ErrSyncInvalid
			}
			trailer = true
		default:
			return base.ErrSyncInvalid
		}
		if result.Contacts+result.Groups+result.MemberRefs > 1000000 {
			return errors.ErrResourceExhausted
		}
		return nil
	})
	if err == nil && !trailer {
		err = errors.ErrUpstream.New("Sync stream was truncated.")
	}
	return result, err
}
