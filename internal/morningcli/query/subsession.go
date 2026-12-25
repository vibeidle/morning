package query

import (
	"context"
	"database/sql"
	stderrors "errors"

	"github.com/vibeidle/morning/internal/morningcli/store"
	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// GetSubsession reads a subagent subsession summary under a root session; orphans return 404.
func (r *Reader) GetSubsession(ctx context.Context, sessionID, subsessionID string) (channelmodel.Subsession, error) {
	return r.readWithRefresh(ctx, func(ctx context.Context, tx *sql.Tx) (channelmodel.Subsession, error) {
		return r.getSubsession(ctx, tx, sessionID, subsessionID)
	})
}

func (r *Reader) getSubsession(ctx context.Context, tx *sql.Tx, sessionID, subsessionID string) (channelmodel.Subsession, error) {
	sess, err := r.requireSession(ctx, tx, sessionID)
	if err != nil {
		return channelmodel.Subsession{}, err
	}
	if subsessionID == "" {
		return channelmodel.Subsession{}, ErrInvalidQuery.New("A subsession ID is required.")
	}
	var row store.SubsessionRow
	var lastNS int64
	err = tx.QueryRowContext(ctx,
		`SELECT session_pk, id, native_id, parent_id, anchor_message_id, name, reply_count, last_reply_time, depth, evidence, orphan_reason, payload, source_refs FROM subsessions WHERE session_pk = ? AND id = ? AND orphan_reason = ''`,
		sess.PK, subsessionID,
	).Scan(
		&row.SessionPK, &row.ID, &row.NativeID, &row.ParentID, &row.AnchorMessageID,
		&row.Name, &row.ReplyCount, &lastNS, &row.Depth, &row.Evidence,
		&row.OrphanReason, &row.Payload, &row.SourceRefs,
	)
	if stderrors.Is(err, sql.ErrNoRows) {
		return channelmodel.Subsession{}, ErrNotFound.New("The subsession does not exist or is not attached to a parent call.")
	}
	if err != nil {
		return channelmodel.Subsession{}, errors.ErrInternal.Wrap(err, "Cannot read the local subsession")
	}
	row.OwnerID = sess.ID
	row.LastReplyTime = store.UnixNanoToTime(lastNS)
	if err := r.requireThreadSource(ctx, tx, sess, row); err != nil {
		return channelmodel.Subsession{}, err
	}
	content, err := r.latestThreadContent(ctx, tx, sess, subsessionID)
	if err != nil {
		return channelmodel.Subsession{}, err
	}
	subsession := channelmodel.Subsession{
		ID:              row.ID,
		SessionID:       row.OwnerID,
		AnchorMessageID: row.AnchorMessageID,
		Name:            row.Name,
		ReplyCount:      row.ReplyCount,
		LastReplyTime:   localTime(row.LastReplyTime),
		Content:         content,
		Payload:         marshalPayload(row.Payload),
	}
	if err := r.checkItem(subsession, "subsession"); err != nil {
		return channelmodel.Subsession{}, err
	}
	return subsession, nil
}

func (r *Reader) latestThreadContent(ctx context.Context, tx *sql.Tx, sess store.SessionRow, subsessionID string) (string, error) {
	rows, err := queryMessageRows(ctx, tx, sess.ID,
		`SELECT session_pk, id, subsession_id, source_time, sender_id, sender_name, is_self, type, text_bytes, status, reply_to, submessage_count, content_version, turn_info, media, subsessions, block_refs FROM messages WHERE session_pk = ? AND subsession_id = ? ORDER BY source_time DESC, id DESC LIMIT 1`,
		sess.PK, subsessionID,
	)
	if err != nil {
		return "", errors.ErrInternal.Wrap(err, "Cannot read the latest thread message")
	}
	if len(rows) == 0 {
		return "", nil
	}
	messages, err := r.sourceMessages(ctx, tx, rows)
	if err != nil {
		return "", err
	}
	return messages[0].Content, nil
}
