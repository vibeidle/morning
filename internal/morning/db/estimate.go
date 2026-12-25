package db

import (
	"context"
	stderrors "errors"
	"slices"
	"time"

	"gorm.io/gorm"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

const (
	maxBackupEstimateHourDays = 366
	maxBackupEstimateDayDays  = 3660
)

// StoredMessageEstimate aggregates locally backed-up top-level messages into local hour or day buckets.
func (s *Store) StoredMessageEstimate(ctx context.Context, channelID base.ChannelID, q model.MessageEstimateQuery) (model.MessageEstimate, error) {
	if !base.ValidKey(q.SessionID) || q.SubsessionID != "" && !base.ValidKey(q.SubsessionID) {
		return model.MessageEstimate{}, errors.ErrInvalidArgument
	}
	if q.G != "" && q.G != "hour" && q.G != "day" {
		return model.MessageEstimate{}, errors.ErrInvalidArgument.New("g must be hour or day.")
	}
	now := time.Now().In(time.Local)
	loc := now.Location()
	parsedStart, hasStart, err := parseBackupEstimateBound(q.Start, loc)
	if err != nil {
		return model.MessageEstimate{}, err
	}
	parsedEnd, hasEnd, err := parseBackupEstimateBound(q.End, loc)
	if err != nil {
		return model.MessageEstimate{}, err
	}
	if hasStart && hasEnd && !parsedStart.Before(parsedEnd) {
		return model.MessageEstimate{}, errors.ErrInvalidArgument.New("start must precede end.")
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
			hStart := floorEstimateHour(parsedStart, loc)
			hEnd := ceilEstimateHour(rawEnd, loc)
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
		var first struct {
			Time time.Time `gorm:"column:time"`
		}
		stmt := s.handle.Read().WithContext(ctx).Model(&model.Message{}).
			Select("time").
			Where("channel_id = ? AND session_id = ? AND subsession_id = ? AND time > ?", channelID, q.SessionID, q.SubsessionID, time.Time{})
		if hasEnd {
			stmt = stmt.Where("time < ?", sqltype.NormalizeTime(rawEnd))
		}
		err := stmt.Order("time ASC").Take(&first).Error
		if stderrors.Is(err, gorm.ErrRecordNotFound) {
			effEnd := alignEstimateCeil(rawEnd, g, loc)
			if effEnd.After(maxEnd) {
				effEnd = maxEnd
			}
			return emptyBackupEstimate(g, stepEstimateBack(effEnd, g), effEnd), nil
		}
		if err != nil {
			return model.MessageEstimate{}, err
		}
		rawStart = first.Time.In(loc)
	}
	effStart := alignEstimateFloor(rawStart, g, loc)
	effEnd := alignEstimateCeil(rawEnd, g, loc)
	if effEnd.After(maxEnd) {
		effEnd = maxEnd
	}
	if !effStart.Before(effEnd) {
		if hasStart && !parsedStart.Before(maxEnd) {
			return emptyBackupEstimate(g, effStart, stepEstimateForward(effStart, g)), nil
		}
		effEnd = stepEstimateForward(effStart, g)
		if effEnd.After(maxEnd) {
			effEnd = maxEnd
		}
		if !effStart.Before(effEnd) {
			effStart = stepEstimateBack(effEnd, g)
		}
	}
	if err := validateBackupEstimateSpan(g, effStart, effEnd); err != nil {
		return model.MessageEstimate{}, err
	}
	byteExpr := "CASE WHEN type = 'text' THEN length(CAST(content AS BLOB)) ELSE 0 END AS text_bytes"
	if s.handle.Backend() == database.PostgreSQL {
		byteExpr = "CASE WHEN type = 'text' THEN octet_length(content) ELSE 0 END AS text_bytes"
	}
	var rows []struct {
		Time      time.Time `gorm:"column:time"`
		Type      string    `gorm:"column:type"`
		TextBytes int64     `gorm:"column:text_bytes"`
	}
	if err := s.handle.Read().WithContext(ctx).Model(&model.Message{}).
		Select("time, type, "+byteExpr).
		Where("channel_id = ? AND session_id = ? AND subsession_id = ? AND time >= ? AND time < ? AND time <> ?", channelID, q.SessionID, q.SubsessionID, sqltype.NormalizeTime(effStart), sqltype.NormalizeTime(effEnd), time.Time{}).
		Order("time ASC").
		Find(&rows).Error; err != nil {
		return model.MessageEstimate{}, err
	}
	if len(rows) == 0 {
		return emptyBackupEstimate(g, effStart, effEnd), nil
	}
	buckets := make(map[int64]*model.MessageEstimateItem)
	keys := make([]int64, 0)
	total := model.MessageEstimateCounts{Types: map[string]int64{}}
	for _, row := range rows {
		if row.Time.IsZero() {
			continue
		}
		bucketStart := alignEstimateFloor(row.Time.In(loc), g, loc)
		key := bucketStart.UnixNano()
		item := buckets[key]
		if item == nil {
			bucketEnd := stepEstimateForward(bucketStart, g)
			if bucketEnd.After(effEnd) {
				bucketEnd = effEnd
			}
			item = &model.MessageEstimateItem{
				Start: bucketStart,
				End:   bucketEnd,
				Types: map[string]int64{},
			}
			buckets[key] = item
			keys = append(keys, key)
		}
		kind := normalizeBackupEstimateType(row.Type)
		item.Messages++
		item.Types[kind]++
		total.Messages++
		total.Types[kind]++
		if kind == base.MessageTypeText && row.TextBytes > 0 {
			item.TextBytes += row.TextBytes
			total.TextBytes += row.TextBytes
		}
	}
	slices.Sort(keys)
	items := make([]model.MessageEstimateItem, 0, len(keys))
	for _, key := range keys {
		items = append(items, *buckets[key])
	}
	return model.MessageEstimate{
		G:     g,
		Start: effStart,
		End:   effEnd,
		Total: total,
		Items: items,
	}, nil
}

func emptyBackupEstimate(g string, start, end time.Time) model.MessageEstimate {
	return model.MessageEstimate{
		G:     g,
		Start: start,
		End:   end,
		Total: model.MessageEstimateCounts{Types: map[string]int64{}},
		Items: []model.MessageEstimateItem{},
	}
}

func parseBackupEstimateBound(raw string, loc *time.Location) (time.Time, bool, error) {
	if raw == "" {
		return time.Time{}, false, nil
	}
	if parsed, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return parsed.In(loc), true, nil
	}
	if parsed, err := time.ParseInLocation(time.DateOnly, raw, loc); err == nil {
		return parsed, true, nil
	}
	return time.Time{}, false, errors.ErrInvalidArgument.New("Invalid estimate time bound.")
}

func floorEstimateHour(t time.Time, loc *time.Location) time.Time {
	t = t.In(loc)
	return time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), 0, 0, 0, loc)
}

func ceilEstimateHour(t time.Time, loc *time.Location) time.Time {
	f := floorEstimateHour(t, loc)
	if f.Equal(t) {
		return f
	}
	return f.Add(time.Hour)
}

func floorEstimateDay(t time.Time, loc *time.Location) time.Time {
	t = t.In(loc)
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, loc)
}

func ceilEstimateDay(t time.Time, loc *time.Location) time.Time {
	f := floorEstimateDay(t, loc)
	if f.Equal(t) {
		return f
	}
	return f.AddDate(0, 0, 1)
}

func alignEstimateFloor(t time.Time, g string, loc *time.Location) time.Time {
	if g == "hour" {
		return floorEstimateHour(t, loc)
	}
	return floorEstimateDay(t, loc)
}

func alignEstimateCeil(t time.Time, g string, loc *time.Location) time.Time {
	if g == "hour" {
		return ceilEstimateHour(t, loc)
	}
	return ceilEstimateDay(t, loc)
}

func stepEstimateForward(t time.Time, g string) time.Time {
	if g == "hour" {
		return t.Add(time.Hour)
	}
	return t.AddDate(0, 0, 1)
}

func stepEstimateBack(t time.Time, g string) time.Time {
	if g == "hour" {
		return t.Add(-time.Hour)
	}
	return t.AddDate(0, 0, -1)
}

func validateBackupEstimateSpan(g string, start, end time.Time) error {
	if g == "hour" {
		if end.Sub(start) > maxBackupEstimateHourDays*24*time.Hour {
			return errors.ErrInvalidArgument.New("Hour estimate range exceeds 366 days.")
		}
		return nil
	}
	if start.AddDate(0, 0, maxBackupEstimateDayDays).Before(end) {
		return errors.ErrInvalidArgument.New("Day estimate range exceeds 3660 days.")
	}
	return nil
}

func normalizeBackupEstimateType(kind string) string {
	if base.ValidateContent(kind, "", nil, nil) == nil {
		return kind
	}
	return base.MessageTypeOther
}
