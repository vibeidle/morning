package db

import (
	"cmp"
	"slices"
	"time"

	"gorm.io/gorm"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

type sizedRecord interface {
	Size() int
}

type timeIDCursor struct {
	Time time.Time
	ID   string
}

type cursorPageSpec[T sizedRecord, C any] struct {
	query      *gorm.DB
	limit      int
	anchor     C
	hasAnchor  bool
	reverse    bool
	order      string
	applyBound func(*gorm.DB, C) *gorm.DB
	cursorOf   func(T) C
}

func collatedIDColumn(q *gorm.DB) string {
	if q.Dialector.Name() == "postgres" {
		return `id COLLATE "C"`
	}
	return "id COLLATE BINARY"
}

// collectCursorPage reads bounded batches under model.MaxPageBytes, always keeping at least one record when matches exist.
func collectCursorPage[T sizedRecord, C any](spec cursorPageSpec[T, C]) ([]T, error) {
	rows := []T{}
	position, active := spec.anchor, spec.hasAnchor
	used := 2
	for len(rows) < spec.limit {
		size := min(20, spec.limit-len(rows))
		batch := make([]T, 0, size)
		read := spec.query.Session(&gorm.Session{})
		if active {
			read = spec.applyBound(read, position)
		}
		if err := read.Order(spec.order).Limit(size).Find(&batch).Error; err != nil {
			return nil, err
		}
		if len(batch) == 0 {
			break
		}
		stopped := false
		for _, row := range batch {
			cost := row.Size()
			if len(rows) > 0 {
				cost++
			}
			if len(rows) > 0 && used+cost > model.MaxPageBytes {
				stopped = true
				break
			}
			used += cost
			rows = append(rows, row)
			position, active = spec.cursorOf(row), true
			if len(rows) >= spec.limit {
				break
			}
		}
		if stopped || len(rows) >= spec.limit || len(batch) < size {
			break
		}
	}
	if spec.reverse {
		slices.Reverse(rows)
	}
	return rows, nil
}

// resolveCursorPagination probes both directions around the returned page (or the supplied anchor when empty) and encodes active cursors.
func resolveCursorPagination[T any, C any](
	query *gorm.DB,
	items []T,
	anchor C,
	hasAnchor bool,
	cursorOf func(T) C,
	boundBefore func(*gorm.DB, C) *gorm.DB,
	boundAfter func(*gorm.DB, C) *gorm.DB,
	encode func(C) string,
) (base.Pagination, error) {
	var pagination base.Pagination
	first, last := anchor, anchor
	active := hasAnchor
	if len(items) > 0 {
		first, last = cursorOf(items[0]), cursorOf(items[len(items)-1])
		active = true
	}
	if !active {
		return pagination, nil
	}
	var beforeRows []T
	if err := boundBefore(query.Session(&gorm.Session{}), first).Select("id").Limit(1).Find(&beforeRows).Error; err != nil {
		return pagination, err
	}
	pagination.HasMoreBefore = len(beforeRows) > 0
	var afterRows []T
	if err := boundAfter(query.Session(&gorm.Session{}), last).Select("id").Limit(1).Find(&afterRows).Error; err != nil {
		return pagination, err
	}
	pagination.HasMoreAfter = len(afterRows) > 0
	if pagination.HasMoreBefore {
		pagination.BeforeCursor = encode(first)
	}
	if pagination.HasMoreAfter {
		pagination.AfterCursor = encode(last)
	}
	return pagination, nil
}

// readMessageTimelinePage shares bidirectional time-and-ID message pagination across archived Channel messages and morning chat messages.
func readMessageTimelinePage[T sizedRecord](
	baseQuery *gorm.DB,
	backend database.Backend,
	q model.MessageQuery,
	decode func(string) (timeIDCursor, error),
	encode func(timeIDCursor) string,
	cursorOf func(T) timeIDCursor,
) ([]T, base.Pagination, error) {
	items := []T{}
	limit := cmp.Or(q.Limit, 100)
	if q.After == "END" || limit < 1 || limit > 500 || q.After != "" && q.Before != "" || !base.ValidKey(q.SessionID) || q.SubsessionID != "" && !base.ValidKey(q.SubsessionID) {
		return items, base.Pagination{}, errors.ErrInvalidArgument
	}
	query := baseQuery
	for _, bound := range []struct{ raw, op string }{{q.Start, ">="}, {q.End, "<"}} {
		if bound.raw == "" {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, bound.raw)
		if err != nil {
			return items, base.Pagination{}, errors.ErrInvalidArgument
		}
		query = query.Where("time "+bound.op+" ? AND time <> ?", sqltype.NormalizeTime(at), time.Time{})
	}
	if q.Type != "" {
		query = query.Where("type = ?", q.Type)
	}
	if q.SenderID != "" {
		query = query.Where("sender_id = ?", q.SenderID)
	}
	if q.Keyword != "" {
		if backend == database.PostgreSQL {
			query = query.Where("strpos(content, ?) > 0", q.Keyword)
		} else {
			query = query.Where("instr(content, ?) > 0", q.Keyword)
		}
	}
	reverse := q.Before != "" || q.After == "" && q.Start == ""
	token := cmp.Or(q.Before, q.After)
	var anchor timeIDCursor
	hasAnchor := false
	if token != "" && token != "END" {
		var err error
		anchor, err = decode(token)
		if err != nil {
			return items, base.Pagination{}, err
		}
		hasAnchor = true
	}
	idColumn := collatedIDColumn(query)
	bound := func(q *gorm.DB, c timeIDCursor, op string) *gorm.DB {
		at := sqltype.NormalizeTime(c.Time)
		return q.Where("(time "+op+" ? OR (time = ? AND "+idColumn+" "+op+" ?))", at, at, c.ID)
	}
	order, op := "time ASC, "+idColumn+" ASC", ">"
	if reverse {
		order, op = "time DESC, "+idColumn+" DESC", "<"
	}
	rows, err := collectCursorPage(cursorPageSpec[T, timeIDCursor]{
		query:      query,
		limit:      limit,
		anchor:     anchor,
		hasAnchor:  hasAnchor,
		reverse:    reverse,
		order:      order,
		applyBound: func(q *gorm.DB, c timeIDCursor) *gorm.DB { return bound(q, c, op) },
		cursorOf:   cursorOf,
	})
	if err != nil {
		return items, base.Pagination{}, err
	}
	pagination, err := resolveCursorPagination(
		query,
		rows,
		anchor,
		hasAnchor,
		cursorOf,
		func(q *gorm.DB, c timeIDCursor) *gorm.DB { return bound(q, c, "<") },
		func(q *gorm.DB, c timeIDCursor) *gorm.DB { return bound(q, c, ">") },
		encode,
	)
	if err != nil {
		return items, base.Pagination{}, err
	}
	return rows, pagination, nil
}

func parseSessionCursor(position string) (timeIDCursor, error) {
	stamp, id, err := model.ParseDirectoryPosition(position)
	if err != nil {
		return timeIDCursor{}, err
	}
	at, err := time.Parse(time.RFC3339Nano, stamp)
	if err != nil {
		return timeIDCursor{}, errors.ErrInvalidArgument
	}
	return timeIDCursor{Time: at, ID: id}, nil
}

// readSessionListPage shares bidirectional session pagination (last_message_time DESC, id ASC) across Channel and Chat sessions.
func readSessionListPage[T sizedRecord](
	query *gorm.DB,
	after, before string,
	limit int,
	decodePosition func(string) (string, error),
	encodePosition func(string) string,
	cursorOf func(T) timeIDCursor,
) ([]T, base.Pagination, error) {
	items := []T{}
	limit = cmp.Or(limit, 100)
	if after == "END" || len(after) > 8192 || len(before) > 8192 || limit < 1 || limit > 500 || after != "" && before != "" {
		return items, base.Pagination{}, errors.ErrInvalidArgument
	}
	reverse := before != ""
	token := cmp.Or(before, after)
	var anchor timeIDCursor
	hasAnchor := false
	if token != "" && token != "END" {
		pos, err := decodePosition(token)
		if err != nil {
			return items, base.Pagination{}, err
		}
		anchor, err = parseSessionCursor(pos)
		if err != nil {
			return items, base.Pagination{}, err
		}
		hasAnchor = true
	}
	idColumn := collatedIDColumn(query)
	bound := func(q *gorm.DB, c timeIDCursor, timeOp, idOp string) *gorm.DB {
		return q.Where("(last_message_time "+timeOp+" ? OR (last_message_time = ? AND "+idColumn+" "+idOp+" ?))", c.Time, c.Time, c.ID)
	}
	order, timeOp, idOp := "last_message_time DESC, "+idColumn+" ASC", "<", ">"
	if reverse {
		order, timeOp, idOp = "last_message_time ASC, "+idColumn+" DESC", ">", "<"
	}
	rows, err := collectCursorPage(cursorPageSpec[T, timeIDCursor]{
		query:      query,
		limit:      limit,
		anchor:     anchor,
		hasAnchor:  hasAnchor,
		reverse:    reverse,
		order:      order,
		applyBound: func(q *gorm.DB, c timeIDCursor) *gorm.DB { return bound(q, c, timeOp, idOp) },
		cursorOf:   cursorOf,
	})
	if err != nil {
		return items, base.Pagination{}, err
	}
	encode := func(c timeIDCursor) string {
		return encodePosition(model.DirectoryPosition(c.Time.Format(time.RFC3339Nano), c.ID))
	}
	pagination, err := resolveCursorPagination(
		query,
		rows,
		anchor,
		hasAnchor,
		cursorOf,
		func(q *gorm.DB, c timeIDCursor) *gorm.DB { return bound(q, c, ">", "<") },
		func(q *gorm.DB, c timeIDCursor) *gorm.DB { return bound(q, c, "<", ">") },
		encode,
	)
	if err != nil {
		return items, base.Pagination{}, err
	}
	return rows, pagination, nil
}
