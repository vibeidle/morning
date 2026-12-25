package query

import (
	"context"
	"database/sql"
	stderrors "errors"
	"strings"
	"time"

	"github.com/vibeidle/morning/internal/morningcli/store"
	"github.com/vibeidle/morning/pkg/channel"
	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// ListMessages returns a page of messages from a session's main timeline or a single subagent subsession.
func (r *Reader) ListMessages(ctx context.Context, sessionID string, opts MessageOptions) (channel.PageResult[channelmodel.Message], error) {
	return r.readWithRefresh(ctx, func(ctx context.Context, tx *sql.Tx) (channel.PageResult[channelmodel.Message], error) {
		return r.listMessages(ctx, tx, sessionID, opts)
	})
}

func (r *Reader) listMessages(ctx context.Context, tx *sql.Tx, sessionID string, opts MessageOptions) (channel.PageResult[channelmodel.Message], error) {
	result := channel.PageResult[channelmodel.Message]{Items: []channelmodel.Message{}}
	pageQuery, err := validatePage(opts.PageOptions)
	if err != nil {
		return result, err
	}
	scope := r.queryScope("message", sessionID, opts.Subsession, opts.Sender, opts.Start, opts.End, opts.Type, opts.Keyword)
	if err := validateCursor(pageQuery.After, scope); err != nil {
		return result, err
	}
	if err := validateCursor(pageQuery.Before, scope); err != nil {
		return result, err
	}
	sess, err := r.requireSession(ctx, tx, sessionID)
	if err != nil {
		return result, err
	}
	if opts.Subsession != "" {
		if err := r.requireSubsession(ctx, tx, sess, opts.Subsession); err != nil {
			return result, err
		}
	}
	start, end, ranged, err := parseMessageRange(opts)
	if err != nil {
		return result, err
	}
	if err := r.checkSourceGate(ctx); err != nil {
		return result, err
	}
	token := pageQuery.After
	if token == "" {
		token = pageQuery.Before
	}
	var anchorTime time.Time
	var anchorID string
	if token != "" && token != "END" {
		position, err := cursorPosition(token)
		if err != nil {
			return result, err
		}
		var ok bool
		anchorTime, anchorID, ok = parseTimePosition(position)
		if !ok {
			return result, ErrInvalidQuery.New("The page cursor is invalid.")
		}
	}

	buildWhere := func() (string, []any) {
		where := `session_pk = ? AND subsession_id = ?`
		args := []any{sess.PK, opts.Subsession}
		if opts.Sender != "" {
			where += ` AND sender_id = ?`
			args = append(args, opts.Sender)
		}
		if opts.Type != "" {
			where += ` AND type = ?`
			args = append(args, opts.Type)
		}
		if ranged {
			where += ` AND source_time > 0`
		}
		if !start.IsZero() {
			where += ` AND source_time >= ?`
			args = append(args, store.TimeToUnixNano(start))
		}
		if !end.IsZero() {
			where += ` AND source_time < ?`
			args = append(args, store.TimeToUnixNano(end))
		}
		return where, args
	}

	var total *int64
	if opts.Sender == "" && opts.Type == "" && opts.Keyword == "" {
		where, args := buildWhere()
		var cnt int64
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM messages WHERE `+where, args...).Scan(&cnt); err != nil {
			return result, errors.ErrInternal.Wrap(err, "Cannot count local messages")
		}
		total = &cnt
	}

	reverse := pageQuery.Before != "" || (pageQuery.After == "" && opts.Start == "")
	if reverse && pageQuery.Before == "" {
		token = "END"
	}
	hasAnchor := token != "" && token != "END"
	collector := &pageCollector[channelmodel.Message]{limit: pageQuery.Limit}
	lowerNS, lowerID := store.TimeToUnixNano(anchorTime), anchorID

	for {
		where, args := buildWhere()
		if hasAnchor {
			if reverse {
				where += ` AND (source_time < ? OR (source_time = ? AND id < ?))`
			} else {
				where += ` AND (source_time > ? OR (source_time = ? AND id > ?))`
			}
			args = append(args, lowerNS, lowerNS, lowerID)
		}
		order := `source_time ASC, id ASC`
		if reverse {
			order = `source_time DESC, id DESC`
		}
		q := `SELECT session_pk, id, subsession_id, source_time, sender_id, sender_name, is_self, type, text_bytes, status, reply_to, submessage_count, content_version, turn_info, media, subsessions, block_refs FROM messages WHERE ` + where + ` ORDER BY ` + order + ` LIMIT ?`
		args = append(args, pageBatch)

		rows, err := queryMessageRows(ctx, tx, sess.ID, q, args...)
		if err != nil {
			return result, errors.ErrInternal.Wrap(err, "Cannot read local messages")
		}
		if len(rows) == 0 {
			break
		}
		items, err := r.sourceMessages(ctx, tx, rows)
		if err != nil {
			return result, err
		}
		for _, item := range items {
			if !messageMatches(item, opts, start, end, ranged) {
				continue
			}
			stop, err := collector.add(item)
			if err != nil {
				if errors.Is(err, ErrRecordTooLarge) {
					return result, r.tooLargeError("message")
				}
				return result, err
			}
			if stop {
				break
			}
		}
		if collector.more || len(rows) < pageBatch {
			break
		}
		last := rows[len(rows)-1]
		lowerNS, lowerID, hasAnchor = store.TimeToUnixNano(last.SourceTime), last.ID, true
	}
	if reverse && pageQuery.Before == "" {
		pageQuery.Before = "END"
	}
	return r.finishPage(collector.items, pageQuery, scope, messagePosition, reverse, collector.more, total)
}

// GetMessage reads a message by owner-scoped visible ID; messages in orphan subsessions return 404.
func (r *Reader) GetMessage(ctx context.Context, sessionID, messageID string) (channelmodel.Message, error) {
	return r.readWithRefresh(ctx, func(ctx context.Context, tx *sql.Tx) (channelmodel.Message, error) {
		return r.getMessage(ctx, tx, sessionID, messageID)
	})
}

func (r *Reader) getMessage(ctx context.Context, tx *sql.Tx, sessionID, messageID string) (channelmodel.Message, error) {
	row, err := r.requireMessage(ctx, tx, sessionID, messageID)
	if err != nil {
		return channelmodel.Message{}, err
	}
	items, err := r.sourceMessages(ctx, tx, []store.MessageRow{row})
	if err != nil {
		return channelmodel.Message{}, err
	}
	message := items[0]
	if err := r.checkItem(message, "message"); err != nil {
		return channelmodel.Message{}, err
	}
	return message, nil
}

func (r *Reader) requireMessage(ctx context.Context, tx *sql.Tx, sessionID, messageID string) (store.MessageRow, error) {
	sess, err := r.requireSession(ctx, tx, sessionID)
	if err != nil {
		return store.MessageRow{}, err
	}
	var row store.MessageRow
	var srcNS int64
	var isSelf int
	err = tx.QueryRowContext(ctx,
		`SELECT session_pk, id, subsession_id, source_time, sender_id, sender_name, is_self, type, text_bytes, status, reply_to, submessage_count, content_version, turn_info, media, subsessions, block_refs FROM messages WHERE session_pk = ? AND id = ?`,
		sess.PK, messageID,
	).Scan(
		&row.SessionPK, &row.ID, &row.SubsessionID, &srcNS,
		&row.SenderID, &row.SenderName, &isSelf, &row.Type, &row.TextBytes,
		&row.Status, &row.ReplyTo, &row.SubmessageCount, &row.ContentVersion,
		&row.TurnInfo, &row.Media, &row.Subsessions, &row.BlockRefs,
	)
	if stderrors.Is(err, sql.ErrNoRows) {
		return store.MessageRow{}, ErrNotFound.New("The message does not exist in the local index.")
	}
	if err != nil {
		return store.MessageRow{}, errors.ErrInternal.Wrap(err, "Cannot read the local message")
	}
	row.OwnerID = sess.ID
	row.SourceTime = store.UnixNanoToTime(srcNS)
	row.IsSelf = isSelf != 0
	if row.SubsessionID != "" {
		if err := r.requireSubsession(ctx, tx, sess, row.SubsessionID); err != nil {
			return store.MessageRow{}, err
		}
	}
	return row, nil
}

func (r *Reader) requireSession(ctx context.Context, tx *sql.Tx, sessionID string) (store.SessionRow, error) {
	if sessionID == "" {
		return store.SessionRow{}, ErrInvalidQuery.New("A session ID is required.")
	}
	row, err := queryOneSession(ctx, tx, r.scope, sessionID)
	if stderrors.Is(err, sql.ErrNoRows) {
		return store.SessionRow{}, ErrNotFound.New("The session does not exist in the local index.")
	}
	if err != nil {
		return store.SessionRow{}, errors.ErrInternal.Wrap(err, "Cannot read the local session")
	}
	if err := r.requireSource(ctx, tx, row); err != nil {
		return store.SessionRow{}, err
	}
	return row, nil
}

func (r *Reader) requireSubsession(ctx context.Context, tx *sql.Tx, sess store.SessionRow, subsessionID string) error {
	if subsessionID == "" {
		return ErrInvalidQuery.New("A subsession ID is required.")
	}
	var row store.SubsessionRow
	var lastNS int64
	err := tx.QueryRowContext(ctx,
		`SELECT session_pk, id, native_id, parent_id, anchor_message_id, name, reply_count, last_reply_time, depth, evidence, orphan_reason, payload, source_refs FROM subsessions WHERE session_pk = ? AND id = ? AND orphan_reason = ''`,
		sess.PK, subsessionID,
	).Scan(
		&row.SessionPK, &row.ID, &row.NativeID, &row.ParentID, &row.AnchorMessageID,
		&row.Name, &row.ReplyCount, &lastNS, &row.Depth, &row.Evidence,
		&row.OrphanReason, &row.Payload, &row.SourceRefs,
	)
	if stderrors.Is(err, sql.ErrNoRows) {
		return ErrNotFound.New("The subsession does not exist or is not attached to a parent call.")
	}
	if err != nil {
		return errors.ErrInternal.Wrap(err, "Cannot read the local subsession")
	}
	row.OwnerID = sess.ID
	row.LastReplyTime = store.UnixNanoToTime(lastNS)
	return r.requireThreadSource(ctx, tx, sess, row)
}

func parseMessageRange(opts MessageOptions) (time.Time, time.Time, bool, error) {
	if opts.Start == "" && opts.End == "" {
		return time.Time{}, time.Time{}, false, nil
	}
	q := channelmodel.MessageQuery{Start: opts.Start, End: opts.End}
	start, end, err := q.TimeRange()
	if err != nil {
		return time.Time{}, time.Time{}, false, ErrInvalidQuery.Wrap(err, "The message time range is invalid.")
	}
	return start, end, true, nil
}

func messageMatches(message channelmodel.Message, opts MessageOptions, start, end time.Time, ranged bool) bool {
	if opts.Sender != "" && message.SenderID != opts.Sender {
		return false
	}
	if opts.Type != "" && message.Type != opts.Type {
		return false
	}
	if opts.Keyword != "" && !strings.Contains(message.Content, opts.Keyword) {
		return false
	}
	if ranged {
		if message.Time.IsZero() {
			return false
		}
		if !start.IsZero() && message.Time.Before(start) {
			return false
		}
		if !end.IsZero() && !message.Time.Before(end) {
			return false
		}
	}
	return true
}

// SearchMessages performs case-sensitive literal substring search in one session OR across all sessions when sessionID is omitted (Section 0.3 #2).
func (r *Reader) SearchMessages(ctx context.Context, sessionID string, opts MessageOptions) (channel.PageResult[channelmodel.Message], error) {
	if opts.Keyword == "" || len(opts.Keyword) > 4096 {
		return channel.PageResult[channelmodel.Message]{Items: []channelmodel.Message{}}, ErrInvalidQuery.New("keyword must be between 1 and 4096 bytes.")
	}
	if sessionID != "" {
		return r.ListMessages(ctx, sessionID, opts)
	}
	if opts.Subsession != "" {
		return channel.PageResult[channelmodel.Message]{Items: []channelmodel.Message{}}, ErrInvalidQuery.New("subsessionID requires sessionID.")
	}
	return r.readWithRefresh(ctx, func(ctx context.Context, tx *sql.Tx) (channel.PageResult[channelmodel.Message], error) {
		return r.searchAllMessages(ctx, tx, opts)
	})
}

func (r *Reader) searchAllMessages(ctx context.Context, tx *sql.Tx, opts MessageOptions) (channel.PageResult[channelmodel.Message], error) {
	result := channel.PageResult[channelmodel.Message]{Items: []channelmodel.Message{}}
	pageQuery, err := validatePage(opts.PageOptions)
	if err != nil {
		return result, err
	}
	scope := r.queryScope("message-search", opts.Sender, opts.Start, opts.End, opts.Type, opts.Keyword)
	if err := validateCursor(pageQuery.After, scope); err != nil {
		return result, err
	}
	if err := validateCursor(pageQuery.Before, scope); err != nil {
		return result, err
	}
	start, end, ranged, err := parseMessageRange(opts)
	if err != nil {
		return result, err
	}
	if err := r.checkSourceGate(ctx); err != nil {
		return result, err
	}
	token := pageQuery.After
	if token == "" {
		token = pageQuery.Before
	}
	var anchorTime time.Time
	var anchorOwner, anchorID string
	if token != "" && token != "END" {
		position, err := cursorPosition(token)
		if err != nil {
			return result, err
		}
		var ok bool
		anchorTime, anchorOwner, anchorID, ok = parseCrossSessionPosition(position)
		if !ok {
			return result, ErrInvalidQuery.New("The page cursor is invalid.")
		}
	}

	reverse := pageQuery.Before != "" || (pageQuery.After == "" && opts.Start == "")
	if reverse && pageQuery.Before == "" {
		token = "END"
	}
	hasAnchor := token != "" && token != "END"
	collector := &pageCollector[channelmodel.Message]{limit: pageQuery.Limit}
	lowerNS, lowerOwner, lowerID := store.TimeToUnixNano(anchorTime), anchorOwner, anchorID

	for {
		where := `s.scope = ? AND m.subsession_id = ''`
		args := []any{r.scope}
		if opts.Sender != "" {
			where += ` AND m.sender_id = ?`
			args = append(args, opts.Sender)
		}
		if opts.Type != "" {
			where += ` AND m.type = ?`
			args = append(args, opts.Type)
		}
		if ranged {
			where += ` AND m.source_time > 0`
		}
		if !start.IsZero() {
			where += ` AND m.source_time >= ?`
			args = append(args, store.TimeToUnixNano(start))
		}
		if !end.IsZero() {
			where += ` AND m.source_time < ?`
			args = append(args, store.TimeToUnixNano(end))
		}
		if hasAnchor {
			if reverse {
				where += ` AND (m.source_time < ? OR (m.source_time = ? AND s.id < ?) OR (m.source_time = ? AND s.id = ? AND m.id < ?))`
			} else {
				where += ` AND (m.source_time > ? OR (m.source_time = ? AND s.id > ?) OR (m.source_time = ? AND s.id = ? AND m.id > ?))`
			}
			args = append(args, lowerNS, lowerNS, lowerOwner, lowerNS, lowerOwner, lowerID)
		}
		order := `m.source_time ASC, s.id ASC, m.id ASC`
		if reverse {
			order = `m.source_time DESC, s.id DESC, m.id DESC`
		}
		q := `SELECT m.session_pk, s.id, m.id, m.subsession_id, m.source_time, m.sender_id, m.sender_name, m.is_self, m.type, m.text_bytes, m.status, m.reply_to, m.submessage_count, m.content_version, m.turn_info, m.media, m.subsessions, m.block_refs
FROM messages m JOIN sessions s ON s.pk = m.session_pk
WHERE ` + where + ` ORDER BY ` + order + ` LIMIT ?`
		args = append(args, pageBatch)

		rows, err := queryCrossMessageRows(ctx, tx, q, args...)
		if err != nil {
			return result, errors.ErrInternal.Wrap(err, "Cannot read local messages")
		}
		if len(rows) == 0 {
			break
		}
		items, err := r.sourceMessagesMixedOwners(ctx, tx, rows)
		if err != nil {
			return result, err
		}
		for _, item := range items {
			if !messageMatches(item, opts, start, end, ranged) {
				continue
			}
			stop, err := collector.add(item)
			if err != nil {
				if errors.Is(err, ErrRecordTooLarge) {
					return result, r.tooLargeError("message")
				}
				return result, err
			}
			if stop {
				break
			}
		}
		if collector.more || len(rows) < pageBatch {
			break
		}
		last := rows[len(rows)-1]
		lowerNS, lowerOwner, lowerID, hasAnchor = store.TimeToUnixNano(last.SourceTime), last.OwnerID, last.ID, true
	}
	if reverse && pageQuery.Before == "" {
		pageQuery.Before = "END"
	}
	return r.finishPage(collector.items, pageQuery, scope, crossSessionMessagePosition, reverse, collector.more, nil)
}

func queryMessageRows(ctx context.Context, tx *sql.Tx, ownerID, q string, args ...any) ([]store.MessageRow, error) {
	rows, err := tx.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.MessageRow
	for rows.Next() {
		var row store.MessageRow
		var srcNS int64
		var isSelf int
		if err := rows.Scan(
			&row.SessionPK, &row.ID, &row.SubsessionID, &srcNS,
			&row.SenderID, &row.SenderName, &isSelf, &row.Type, &row.TextBytes,
			&row.Status, &row.ReplyTo, &row.SubmessageCount, &row.ContentVersion,
			&row.TurnInfo, &row.Media, &row.Subsessions, &row.BlockRefs,
		); err != nil {
			return nil, err
		}
		row.OwnerID = ownerID
		row.SourceTime = store.UnixNanoToTime(srcNS)
		row.IsSelf = isSelf != 0
		out = append(out, row)
	}
	return out, rows.Err()
}

func queryCrossMessageRows(ctx context.Context, tx *sql.Tx, q string, args ...any) ([]store.MessageRow, error) {
	rows, err := tx.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.MessageRow
	for rows.Next() {
		var row store.MessageRow
		var srcNS int64
		var isSelf int
		if err := rows.Scan(
			&row.SessionPK, &row.OwnerID, &row.ID, &row.SubsessionID, &srcNS,
			&row.SenderID, &row.SenderName, &isSelf, &row.Type, &row.TextBytes,
			&row.Status, &row.ReplyTo, &row.SubmessageCount, &row.ContentVersion,
			&row.TurnInfo, &row.Media, &row.Subsessions, &row.BlockRefs,
		); err != nil {
			return nil, err
		}
		row.SourceTime = store.UnixNanoToTime(srcNS)
		row.IsSelf = isSelf != 0
		out = append(out, row)
	}
	return out, rows.Err()
}

func crossSessionMessagePosition(item channelmodel.Message) string {
	return item.Time.UTC().Format(positionTimeLayout) + item.SessionID + "\x00" + item.ID
}

func (r *Reader) sourceMessagesMixedOwners(ctx context.Context, tx *sql.Tx, rows []store.MessageRow) ([]channelmodel.Message, error) {
	items := make([]channelmodel.Message, 0, len(rows))
	for start := 0; start < len(rows); {
		end := start + 1
		for end < len(rows) && rows[end].OwnerID == rows[start].OwnerID {
			end++
		}
		batch, err := r.sourceMessages(ctx, tx, rows[start:end])
		if err != nil {
			return nil, err
		}
		items = append(items, batch...)
		start = end
	}
	return items, nil
}

func parseCrossSessionPosition(position string) (time.Time, string, string, bool) {
	if len(position) < positionTimeLen {
		return time.Time{}, "", "", false
	}
	at, err := time.Parse(positionTimeLayout, position[:positionTimeLen])
	if err != nil {
		return time.Time{}, "", "", false
	}
	owner, id, ok := strings.Cut(position[positionTimeLen:], "\x00")
	if !ok || owner == "" || id == "" {
		return time.Time{}, "", "", false
	}
	return at.UTC(), owner, id, true
}
