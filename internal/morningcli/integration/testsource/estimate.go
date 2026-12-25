package testsource

import (
	"context"
	"slices"
	"time"

	"github.com/vibeidle/morning/pkg/channel"
	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// AppendMessages writes in-memory messages directly for integration tests to construct historical ranges, without advancing revision or reporting events.
func (s *Source) AppendMessages(messages ...channelmodel.Message) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, message := range messages {
		if message.SessionID == "" {
			message.SessionID = SessionID
		}
		if message.SessionName == "" {
			message.SessionName = s.groups[message.SessionID].Name
		}
		s.messages = append(s.messages, message)
	}
}

// RemoveMessage simulates source deletion without reporting an event.
func (s *Source) RemoveMessage(sessionID, messageID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.messages = slices.DeleteFunc(s.messages, func(m channelmodel.Message) bool {
		return m.SessionID == sessionID && m.ID == messageID
	})
}

// messageEstimate aggregates in-memory messages into source-local hour or calendar-day buckets.
// The tokens field is deliberately omitted: morning must convert textBytes using its local factor, exercising the fallback conversion path.
func (s *Source) messageEstimate(_ context.Context, call *channel.Call) error {
	var in channelmodel.MessageEstimateQuery
	if err := decode(call, &in); err != nil {
		return err
	}
	value, err := s.estimate(in)
	if err != nil {
		return err
	}
	return call.JSON(value)
}

// estimate counts a text fixture's own Content, not the quotes stored in its Submessages.
func (s *Source) estimate(in channelmodel.MessageEstimateQuery) (channelmodel.MessageEstimate, error) {
	result := channelmodel.MessageEstimate{Items: []channelmodel.MessageEstimateItem{}, Total: channelmodel.MessageEstimateCounts{Types: map[string]int64{}}}
	if _, ok := s.session(in.SessionID); !ok {
		return result, errors.ErrNotFound
	}
	if in.G != "" && in.G != "hour" && in.G != "day" {
		return result, errors.ErrInvalidArgument.New("g must be hour or day.")
	}
	start, end, err := messageRange(in.Start, in.End)
	if err != nil {
		return result, errors.ErrInvalidArgument.New("Invalid message time range.")
	}
	s.mu.Lock()
	messages := slices.Clone(s.messages)
	s.mu.Unlock()
	now := time.Now()
	if end.IsZero() || end.After(now) {
		end = now
	}
	start, end = start.In(time.Local), end.In(time.Local)
	g := in.G
	if g == "" {
		g = "day"
		if !start.IsZero() && estimateCeil(end, "hour").Sub(estimateFloor(start, "hour")) < 24*time.Hour {
			g = "hour"
		}
	}
	earliest := time.Time{}
	subsessionFound := in.SubsessionID == ""
	for _, message := range messages {
		if message.SessionID != in.SessionID || message.SubsessionID != in.SubsessionID {
			continue
		}
		subsessionFound = true
		if !message.Time.IsZero() && (earliest.IsZero() || message.Time.Before(earliest)) {
			earliest = message.Time
		}
	}
	if !subsessionFound {
		return result, errors.ErrNotFound
	}
	if start.IsZero() {
		start = earliest
		if start.IsZero() {
			start = estimateFloor(end, g)
		}
	}
	if !start.Before(end) {
		return result, errors.ErrInvalidArgument.New("Estimate start must precede end.")
	}
	start = estimateFloor(start, g)
	end = estimateCeil(end, g)
	if ceiling := estimateCeil(now, "hour"); end.After(ceiling) {
		end = ceiling
	}
	days := 3660
	if g == "hour" {
		days = 366
	}
	if end.After(start.AddDate(0, 0, days)) {
		return result, errors.ErrInvalidArgument.New("Estimate range exceeds the granularity limit.")
	}
	result.G, result.Start, result.End = g, start, end
	byStart := map[time.Time]*channelmodel.MessageEstimateItem{}
	for _, message := range messages {
		if message.SessionID != in.SessionID || message.SubsessionID != in.SubsessionID || message.Time.IsZero() || message.Time.Before(start) || !message.Time.Before(end) || message.Time.After(now) {
			continue
		}
		begin := estimateFloor(message.Time, g)
		finish := estimateNext(begin, g)
		if finish.After(end) {
			finish = end
		}
		item := byStart[begin]
		if item == nil {
			item = &channelmodel.MessageEstimateItem{Start: begin, End: finish, Types: map[string]int64{}}
			byStart[begin] = item
		}
		item.Messages++
		item.Types[message.Type]++
		if message.Type == channelmodel.MessageTypeText {
			item.TextBytes += int64(len(message.Content))
		}
	}
	for _, item := range byStart {
		result.Items = append(result.Items, *item)
		result.Total.Messages += item.Messages
		result.Total.TextBytes += item.TextBytes
		for kind, count := range item.Types {
			result.Total.Types[kind] += count
		}
	}
	slices.SortFunc(result.Items, func(a, b channelmodel.MessageEstimateItem) int { return a.Start.Compare(b.Start) })
	return result, nil
}

func estimateFloor(t time.Time, g string) time.Time {
	t = t.In(time.Local)
	if g == "hour" {
		return time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), 0, 0, 0, time.Local)
	}
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.Local)
}

func estimateNext(t time.Time, g string) time.Time {
	if g == "hour" {
		return t.Add(time.Hour)
	}
	return t.AddDate(0, 0, 1)
}

func estimateCeil(t time.Time, g string) time.Time {
	floor := estimateFloor(t, g)
	if floor.Before(t) {
		return estimateNext(floor, g)
	}
	return floor
}
