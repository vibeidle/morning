package query

import (
	"context"
	"database/sql"
	stderrors "errors"
	"slices"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morningcli/store"
	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/errors"
)

const (
	maxEstimateHourDays = 366
	maxEstimateDayDays  = 3660
)

// EstimateMessages aggregates indexed top-level message counts and text bytes into source-local hour or day buckets.
func (r *Reader) EstimateMessages(ctx context.Context, q channelmodel.MessageEstimateQuery) (channelmodel.MessageEstimate, error) {
	return r.readWithRefresh(ctx, func(ctx context.Context, tx *sql.Tx) (channelmodel.MessageEstimate, error) {
		return r.estimateMessages(ctx, tx, q)
	})
}

func (r *Reader) estimateMessages(ctx context.Context, tx *sql.Tx, q channelmodel.MessageEstimateQuery) (channelmodel.MessageEstimate, error) {
	if q.SessionID == "" {
		return channelmodel.MessageEstimate{}, ErrInvalidQuery.New("A session ID is required.")
	}
	if q.G != "" && q.G != "hour" && q.G != "day" {
		return channelmodel.MessageEstimate{}, ErrInvalidQuery.New("g must be hour or day.")
	}
	sess, err := r.requireSession(ctx, tx, q.SessionID)
	if err != nil {
		return channelmodel.MessageEstimate{}, err
	}
	if q.SubsessionID != "" {
		if err := r.requireSubsession(ctx, tx, sess, q.SubsessionID); err != nil {
			return channelmodel.MessageEstimate{}, err
		}
	}
	now := time.Now().In(time.Local)
	if r.now != nil {
		now = r.now().In(time.Local)
	}
	loc := now.Location()
	parsedStart, hasStart, err := parseEstimateBound(q.Start, loc)
	if err != nil {
		return channelmodel.MessageEstimate{}, err
	}
	parsedEnd, hasEnd, err := parseEstimateBound(q.End, loc)
	if err != nil {
		return channelmodel.MessageEstimate{}, err
	}
	if hasStart && hasEnd && !parsedStart.Before(parsedEnd) {
		return channelmodel.MessageEstimate{}, ErrInvalidQuery.New("start must precede end.")
	}
	maxEnd := time.Date(now.Year(), now.Month(), now.Day(), now.Hour()+1, 0, 0, 0, loc)
	rawEnd := maxEnd
	if hasEnd && parsedEnd.Before(maxEnd) {
		rawEnd = parsedEnd
	}
	g := q.G
	if g == "" {
		if !hasStart {
			g = "day"
		} else {
			hStart := floorHour(parsedStart, loc)
			hEnd := ceilHour(rawEnd, loc)
			if hEnd.After(maxEnd) {
				hEnd = maxEnd
			}
			if hEnd.Sub(hStart) < 24*time.Hour {
				g = "hour"
			} else {
				g = "day"
			}
		}
	}
	var rawStart time.Time
	if hasStart {
		rawStart = parsedStart
	} else {
		var firstNS int64
		if hasEnd {
			err = tx.QueryRowContext(ctx,
				`SELECT source_time FROM messages WHERE session_pk = ? AND subsession_id = ? AND source_time > 0 AND source_time < ? ORDER BY source_time ASC LIMIT 1`,
				sess.PK, q.SubsessionID, store.TimeToUnixNano(rawEnd),
			).Scan(&firstNS)
		} else {
			err = tx.QueryRowContext(ctx,
				`SELECT source_time FROM messages WHERE session_pk = ? AND subsession_id = ? AND source_time > 0 ORDER BY source_time ASC LIMIT 1`,
				sess.PK, q.SubsessionID,
			).Scan(&firstNS)
		}
		if stderrors.Is(err, sql.ErrNoRows) {
			effEnd := alignCeil(rawEnd, g, loc)
			if effEnd.After(maxEnd) {
				effEnd = maxEnd
			}
			effStart := stepBack(effEnd, g)
			return emptyEstimate(g, effStart, effEnd), nil
		}
		if err != nil {
			return channelmodel.MessageEstimate{}, errors.ErrInternal.Wrap(err, "Cannot read local message bounds")
		}
		rawStart = store.UnixNanoToTime(firstNS).In(loc)
	}
	effStart := alignFloor(rawStart, g, loc)
	effEnd := alignCeil(rawEnd, g, loc)
	if effEnd.After(maxEnd) {
		effEnd = maxEnd
	}
	if !effStart.Before(effEnd) {
		if hasStart && !parsedStart.Before(maxEnd) {
			return emptyEstimate(g, effStart, stepForward(effStart, g)), nil
		}
		effEnd = stepForward(effStart, g)
		if effEnd.After(maxEnd) {
			effEnd = maxEnd
		}
		if !effStart.Before(effEnd) {
			effStart = stepBack(effEnd, g)
		}
	}
	if err := validateEstimateSpan(g, effStart, effEnd); err != nil {
		return channelmodel.MessageEstimate{}, err
	}

	rows, err := tx.QueryContext(ctx,
		`SELECT source_time, type, text_bytes FROM messages WHERE session_pk = ? AND subsession_id = ? AND source_time >= ? AND source_time < ? ORDER BY source_time ASC`,
		sess.PK, q.SubsessionID, store.TimeToUnixNano(effStart), store.TimeToUnixNano(effEnd),
	)
	if err != nil {
		return channelmodel.MessageEstimate{}, errors.ErrInternal.Wrap(err, "Cannot aggregate local messages")
	}
	defer rows.Close()

	buckets := make(map[int64]*channelmodel.MessageEstimateItem)
	keys := make([]int64, 0)
	total := channelmodel.MessageEstimateCounts{Types: map[string]int64{}}
	rowCount := 0
	for rows.Next() {
		var srcNS int64
		var msgType string
		var textBytes int64
		if err := rows.Scan(&srcNS, &msgType, &textBytes); err != nil {
			return channelmodel.MessageEstimate{}, errors.ErrInternal.Wrap(err, "Cannot scan local message estimate")
		}
		if srcNS == 0 {
			continue
		}
		rowCount++
		bucketStart := alignFloor(store.UnixNanoToTime(srcNS).In(loc), g, loc)
		key := store.TimeToUnixNano(bucketStart)
		item := buckets[key]
		if item == nil {
			bucketEnd := stepForward(bucketStart, g)
			if bucketEnd.After(effEnd) {
				bucketEnd = effEnd
			}
			item = &channelmodel.MessageEstimateItem{
				Start: bucketStart,
				End:   bucketEnd,
				Types: map[string]int64{},
			}
			buckets[key] = item
			keys = append(keys, key)
		}
		kind := normalizeEstimateType(msgType)
		item.Messages++
		item.Types[kind]++
		total.Messages++
		total.Types[kind]++
		if kind == channelmodel.MessageTypeText && textBytes > 0 {
			item.TextBytes += textBytes
			total.TextBytes += textBytes
		}
	}
	if err := rows.Err(); err != nil {
		return channelmodel.MessageEstimate{}, errors.ErrInternal.Wrap(err, "Cannot read local message estimate")
	}
	if rowCount == 0 {
		return emptyEstimate(g, effStart, effEnd), nil
	}
	slices.Sort(keys)
	items := make([]channelmodel.MessageEstimateItem, 0, len(keys))
	for _, key := range keys {
		items = append(items, *buckets[key])
	}
	return channelmodel.MessageEstimate{
		G:     g,
		Start: effStart,
		End:   effEnd,
		Total: total,
		Items: items,
	}, nil
}

func emptyEstimate(g string, start, end time.Time) channelmodel.MessageEstimate {
	return channelmodel.MessageEstimate{
		G:     g,
		Start: start,
		End:   end,
		Total: channelmodel.MessageEstimateCounts{Types: map[string]int64{}},
		Items: []channelmodel.MessageEstimateItem{},
	}
}

func parseEstimateBound(raw string, loc *time.Location) (time.Time, bool, error) {
	if raw == "" {
		return time.Time{}, false, nil
	}
	if parsed, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return parsed.In(loc), true, nil
	}
	if parsed, err := time.ParseInLocation(time.DateOnly, raw, loc); err == nil {
		return parsed, true, nil
	}
	return time.Time{}, false, ErrInvalidQuery.New("Invalid estimate time bound.")
}

func floorHour(t time.Time, loc *time.Location) time.Time {
	t = t.In(loc)
	return time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), 0, 0, 0, loc)
}

func ceilHour(t time.Time, loc *time.Location) time.Time {
	f := floorHour(t, loc)
	if f.Equal(t) {
		return f
	}
	return f.Add(time.Hour)
}

func floorDay(t time.Time, loc *time.Location) time.Time {
	t = t.In(loc)
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, loc)
}

func ceilDay(t time.Time, loc *time.Location) time.Time {
	f := floorDay(t, loc)
	if f.Equal(t) {
		return f
	}
	return f.AddDate(0, 0, 1)
}

func alignFloor(t time.Time, g string, loc *time.Location) time.Time {
	if g == "hour" {
		return floorHour(t, loc)
	}
	return floorDay(t, loc)
}

func alignCeil(t time.Time, g string, loc *time.Location) time.Time {
	if g == "hour" {
		return ceilHour(t, loc)
	}
	return ceilDay(t, loc)
}

func stepForward(t time.Time, g string) time.Time {
	if g == "hour" {
		return t.Add(time.Hour)
	}
	return t.AddDate(0, 0, 1)
}

func stepBack(t time.Time, g string) time.Time {
	if g == "hour" {
		return t.Add(-time.Hour)
	}
	return t.AddDate(0, 0, -1)
}

func validateEstimateSpan(g string, start, end time.Time) error {
	if g == "hour" {
		if end.Sub(start) > maxEstimateHourDays*24*time.Hour {
			return ErrInvalidQuery.New("Hour estimate range exceeds 366 days.")
		}
		return nil
	}
	if start.AddDate(0, 0, maxEstimateDayDays).Before(end) {
		return ErrInvalidQuery.New("Day estimate range exceeds 3660 days.")
	}
	return nil
}

func normalizeEstimateType(kind string) string {
	if base.ValidateContent(kind, "", nil, nil) == nil {
		return kind
	}
	return channelmodel.MessageTypeOther
}
