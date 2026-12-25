package query

import (
	"cmp"
	"context"
	"database/sql"
	stderrors "errors"
	"slices"

	"github.com/vibeidle/morning/internal/morningcli/store"
	"github.com/vibeidle/morning/pkg/channel"
	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// ListSubmessages decodes messages.block_refs, binary searches the (position, id) cursor,
// and reads from source disk ONLY the page hits (M10 + M11).
func (r *Reader) ListSubmessages(ctx context.Context, sessionID, messageID string, opts PageOptions) (channel.PageResult[channelmodel.Submessage], error) {
	return r.readWithRefresh(ctx, func(ctx context.Context, tx *sql.Tx) (channel.PageResult[channelmodel.Submessage], error) {
		return r.listSubmessages(ctx, tx, sessionID, messageID, opts)
	})
}

func (r *Reader) listSubmessages(ctx context.Context, tx *sql.Tx, sessionID, messageID string, opts PageOptions) (channel.PageResult[channelmodel.Submessage], error) {
	result := channel.PageResult[channelmodel.Submessage]{Items: []channelmodel.Submessage{}}
	pageQuery, err := validatePage(opts)
	if err != nil {
		return result, err
	}
	scope := r.queryScope("submessage", sessionID, messageID)
	if err := validateCursor(pageQuery.After, scope); err != nil {
		return result, err
	}
	if err := validateCursor(pageQuery.Before, scope); err != nil {
		return result, err
	}
	message, err := r.requireMessage(ctx, tx, sessionID, messageID)
	if err != nil {
		return result, err
	}
	token := pageQuery.After
	if token == "" {
		token = pageQuery.Before
	}
	var anchorPosition int64
	var anchorID string
	if token != "" && token != "END" {
		position, err := cursorPosition(token)
		if err != nil {
			return result, err
		}
		var ok bool
		anchorPosition, anchorID, ok = parseSubmessagePosition(position)
		if !ok {
			return result, ErrInvalidQuery.New("The page cursor is invalid.")
		}
	}

	decoded, err := store.DecodeBlockRefs(message.BlockRefs, message.ID, message.SenderID, message.SenderName)
	if err != nil {
		if stderrors.Is(err, store.ErrUnknownBlobVersion) {
			return result, err
		}
		return result, errors.ErrInternal.Wrap(err, "Cannot decode message block references")
	}
	blocks := decoded.Blocks
	total := int64(len(blocks))

	reverse := pageQuery.Before != ""
	hasAnchor := token != "" && token != "END"

	// Select limit + 1 candidates in the requested direction via binary search on pre-sorted (position ASC, id ASC).
	var candidates []store.BlockRef
	if reverse {
		endIdx := len(blocks)
		if hasAnchor {
			idx, _ := slices.BinarySearchFunc(blocks, store.BlockRef{Position: anchorPosition, ID: anchorID}, compareBlockPos)
			endIdx = idx
		}
		startIdx := max(0, endIdx-(pageQuery.Limit+1))
		candidates = make([]store.BlockRef, 0, endIdx-startIdx)
		for i := endIdx - 1; i >= startIdx; i-- {
			candidates = append(candidates, blocks[i])
		}
	} else {
		startIdx := 0
		if hasAnchor {
			idx, exact := slices.BinarySearchFunc(blocks, store.BlockRef{Position: anchorPosition, ID: anchorID}, compareBlockPos)
			if exact {
				startIdx = idx + 1
			} else {
				startIdx = idx
			}
		}
		endIdx := min(len(blocks), startIdx+pageQuery.Limit+1)
		candidates = blocks[startIdx:endIdx]
	}

	var fileIDs []string
	for _, b := range candidates {
		for _, ref := range b.SourceRefs {
			fileIDs = append(fileIDs, ref.FileID)
		}
	}
	ctx, err = r.sourceSnapshot(ctx, tx, fileIDs)
	if err != nil {
		return result, err
	}
	items, err := r.sourceSubmessages(ctx, sessionID, candidates)
	if err != nil {
		return result, err
	}
	if r.isStaleRunningMessage(ctx, tx, message, fileIDs) {
		normalizeStaleSubmessages(items)
	}

	collector := &pageCollector[channelmodel.Submessage]{limit: pageQuery.Limit}
	for _, item := range items {
		stop, err := collector.add(item)
		if err != nil {
			if errors.Is(err, ErrRecordTooLarge) {
				return result, r.tooLargeError("submessage")
			}
			return result, err
		}
		if stop {
			break
		}
	}
	return r.finishPage(collector.items, pageQuery, scope, submessagePosition, reverse, collector.more, &total)
}

func compareBlockPos(a, b store.BlockRef) int {
	if c := cmp.Compare(a.Position, b.Position); c != 0 {
		return c
	}
	return cmp.Compare(a.ID, b.ID)
}
