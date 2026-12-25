package query

import (
	"context"
	"database/sql"
	json "encoding/json/v2"
	stderrors "errors"
	"time"

	"github.com/vibeidle/morning/internal/morningcli/store"
	"github.com/vibeidle/morning/pkg/channel"
	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/errors"
)

type sessionPayload struct {
	Agent           string `json:"agent"`
	NativeSessionID string `json:"nativeSessionID"`
	CWD             string `json:"cwd"`
	Title           string `json:"title"`
	CreatedAt       string `json:"createdAt"`
	UpdatedAt       string `json:"updatedAt"`
	ParentSession   string `json:"parentSession"`
	Fork            bool   `json:"fork"`
}

// ListSessions returns a session page in the current Channel scope, ordered by last_message_time DESC, id ASC.
func (r *Reader) ListSessions(ctx context.Context, opts SessionOptions) (channel.PageResult[channelmodel.Session], error) {
	return r.readWithRefresh(ctx, func(ctx context.Context, tx *sql.Tx) (channel.PageResult[channelmodel.Session], error) {
		return r.listSessions(ctx, tx, opts)
	})
}

func (r *Reader) listSessions(ctx context.Context, tx *sql.Tx, opts SessionOptions) (channel.PageResult[channelmodel.Session], error) {
	result := channel.PageResult[channelmodel.Session]{Items: []channelmodel.Session{}}
	cwd, filterHash, err := parseSessionFilter(opts.Filter)
	if err != nil {
		return result, err
	}
	pageQuery, err := validatePage(opts.PageOptions)
	if err != nil {
		return result, err
	}
	scope := r.queryScope("session", filterHash)
	if err := validateCursor(pageQuery.After, scope); err != nil {
		return result, err
	}
	if err := validateCursor(pageQuery.Before, scope); err != nil {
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
		anchorTime, anchorID, ok = parseSessionPosition(position)
		if !ok {
			return result, ErrInvalidQuery.New("The page cursor is invalid.")
		}
	}

	var total int64
	if cwd != "" {
		err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM sessions WHERE scope = ? AND cwd = ?`, r.scope, cwd).Scan(&total)
	} else {
		err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM sessions WHERE scope = ?`, r.scope).Scan(&total)
	}
	if err != nil {
		return result, errors.ErrInternal.Wrap(err, "Cannot count local sessions")
	}

	reverse := pageQuery.Before != ""
	hasAnchor := token != "" && token != "END"
	collector := &pageCollector[channelmodel.Session]{limit: pageQuery.Limit}
	lowerNS, lowerID := store.TimeToUnixNano(anchorTime), anchorID

	for {
		var queryStr string
		args := []any{r.scope}
		where := `scope = ?`
		if cwd != "" {
			where += ` AND cwd = ?`
			args = append(args, cwd)
		}
		if hasAnchor {
			if reverse {
				where += ` AND (last_message_time > ? OR (last_message_time = ? AND id < ?))`
			} else {
				where += ` AND (last_message_time < ? OR (last_message_time = ? AND id > ?))`
			}
			args = append(args, lowerNS, lowerNS, lowerID)
		}
		order := `last_message_time DESC, id ASC`
		if reverse {
			order = `last_message_time ASC, id DESC`
		}
		queryStr = `SELECT pk, scope, id, native_id, cwd, indexing_state, last_message_time, content, payload, source_refs FROM sessions WHERE ` + where + ` ORDER BY ` + order + ` LIMIT ?`
		args = append(args, pageBatch)

		rows, err := querySessionRows(ctx, tx, queryStr, args...)
		if err != nil {
			return result, errors.ErrInternal.Wrap(err, "Cannot read local sessions")
		}
		if len(rows) == 0 {
			break
		}
		for _, row := range rows {
			item, err := convertSession(row)
			if err != nil {
				return result, err
			}
			stop, err := collector.add(item)
			if err != nil {
				if errors.Is(err, ErrRecordTooLarge) {
					return result, r.tooLargeError("session")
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
		lowerNS, lowerID = store.TimeToUnixNano(last.LastMessageTime), last.ID
		hasAnchor = true
	}
	return r.finishPage(collector.items, pageQuery, scope, sessionPosition, reverse, collector.more, &total)
}

// GetSession reads a session by visible ID, confirming source presence and cleaning up missing sources lazily.
func (r *Reader) GetSession(ctx context.Context, sessionID string) (channelmodel.Session, error) {
	return r.readWithRefresh(ctx, func(ctx context.Context, tx *sql.Tx) (channelmodel.Session, error) {
		return r.getSession(ctx, tx, sessionID)
	})
}

func (r *Reader) getSession(ctx context.Context, tx *sql.Tx, sessionID string) (channelmodel.Session, error) {
	row, err := queryOneSession(ctx, tx, r.scope, sessionID)
	if stderrors.Is(err, sql.ErrNoRows) {
		return channelmodel.Session{}, ErrNotFound.New("The session does not exist in the local index.")
	}
	if err != nil {
		return channelmodel.Session{}, errors.ErrInternal.Wrap(err, "Cannot read the local session")
	}
	if err := r.requireSource(ctx, tx, row); err != nil {
		return channelmodel.Session{}, err
	}
	session, err := convertSession(row)
	if err != nil {
		return channelmodel.Session{}, err
	}
	if err := r.checkItem(session, "session"); err != nil {
		return channelmodel.Session{}, err
	}
	return session, nil
}

func queryOneSession(ctx context.Context, tx *sql.Tx, scope, sessionID string) (store.SessionRow, error) {
	var row store.SessionRow
	var lastNS int64
	err := tx.QueryRowContext(ctx,
		`SELECT pk, scope, id, native_id, cwd, indexing_state, last_message_time, content, payload, source_refs FROM sessions WHERE scope = ? AND id = ?`,
		scope, sessionID,
	).Scan(&row.PK, &row.Scope, &row.ID, &row.NativeID, &row.CWD, &row.IndexingState, &lastNS, &row.Content, &row.Payload, &row.SourceRefs)
	row.LastMessageTime = store.UnixNanoToTime(lastNS)
	return row, err
}

func querySessionRows(ctx context.Context, tx *sql.Tx, q string, args ...any) ([]store.SessionRow, error) {
	rows, err := tx.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.SessionRow
	for rows.Next() {
		var row store.SessionRow
		var lastNS int64
		if err := rows.Scan(&row.PK, &row.Scope, &row.ID, &row.NativeID, &row.CWD, &row.IndexingState, &lastNS, &row.Content, &row.Payload, &row.SourceRefs); err != nil {
			return nil, err
		}
		row.LastMessageTime = store.UnixNanoToTime(lastNS)
		out = append(out, row)
	}
	return out, rows.Err()
}

func convertSession(row store.SessionRow) (channelmodel.Session, error) {
	var payload sessionPayload
	if len(row.Payload) > 0 {
		if err := json.Unmarshal(row.Payload, &payload); err != nil {
			return channelmodel.Session{}, errors.ErrInternal.Wrap(err, "The indexed session payload is invalid")
		}
	}
	last := row.LastMessageTime.UTC()
	if last.IsZero() {
		last = parseTime(payload.UpdatedAt)
	}
	return channelmodel.Session{
		IndexingState:   row.IndexingState,
		ID:              row.ID,
		Name:            payload.Title,
		LastMessageTime: localTime(last),
		Content:         row.Content,
		Payload:         localSessionPayload(marshalPayload(row.Payload)),
	}, nil
}
