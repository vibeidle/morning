package analyze

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// unitStats captures deterministic host-computed statistics over non-system messages in one work unit.
type unitStats struct {
	messageCount      int
	activeSenderCount int
	topSenderID       string
	topSenderName     string
	topSenderURI      string
	topSenders        []MapSenderStat
}

// computeUnitStats calculates messageCount, activeSenderCount, and deterministic topSender (tie-break by earliest message).
func computeUnitStats(channelID base.ChannelID, msgs []model.Message, contacts map[string]contactProfile) unitStats {
	if len(msgs) == 0 {
		return unitStats{}
	}
	counts := map[string]int{}
	firstIdx := map[string]int{}
	fallbackNames := map[string]string{}
	nonSystem := 0
	for i, m := range msgs {
		if strings.EqualFold(m.Type, "system") {
			continue
		}
		nonSystem++
		sid := strings.TrimSpace(m.SenderID)
		if sid == "" {
			continue
		}
		if _, seen := firstIdx[sid]; !seen {
			firstIdx[sid] = i
		}
		counts[sid]++
		if fallbackNames[sid] == "" && strings.TrimSpace(m.SenderName) != "" {
			fallbackNames[sid] = strings.TrimSpace(m.SenderName)
		}
	}
	st := unitStats{
		messageCount:      nonSystem,
		activeSenderCount: len(counts),
	}
	if len(counts) == 0 {
		return st
	}
	type rankedSender struct {
		stat     MapSenderStat
		firstIdx int
	}
	ranked := make([]rankedSender, 0, len(counts))
	for sid, cnt := range counts {
		display := cmp.Or(contacts[sid].preferred, fallbackNames[sid], sid)
		kind := resolveSenderIdentityKind(sid, contacts)
		ranked = append(ranked, rankedSender{
			stat: MapSenderStat{
				SenderID:     sid,
				DisplayName:  display,
				Kind:         kind,
				IdentityURI:  uri.FormatIdentityURI(string(channelID), kind, sid),
				MessageCount: cnt,
			},
			firstIdx: firstIdx[sid],
		})
	}
	slices.SortFunc(ranked, func(a, b rankedSender) int {
		if a.stat.MessageCount != b.stat.MessageCount {
			return cmp.Compare(b.stat.MessageCount, a.stat.MessageCount)
		}
		if a.firstIdx != b.firstIdx {
			return cmp.Compare(a.firstIdx, b.firstIdx)
		}
		return cmp.Compare(a.stat.SenderID, b.stat.SenderID)
	})
	st.topSenderID = ranked[0].stat.SenderID
	st.topSenderName = ranked[0].stat.DisplayName
	st.topSenderURI = ranked[0].stat.IdentityURI
	limit := min(len(ranked), maxTopSenders)
	st.topSenders = make([]MapSenderStat, 0, limit)
	for _, r := range ranked[:limit] {
		st.topSenders = append(st.topSenders, r.stat)
	}
	return st
}

func formatUnitStatsHeader(st unitStats) string {
	if st.messageCount == 0 {
		return ""
	}
	if st.topSenderName != "" && len(st.topSenders) > 0 {
		return fmt.Sprintf("messages=%d active_senders=%d top_sender=%s(%d)",
			st.messageCount, st.activeSenderCount, st.topSenderName, st.topSenders[0].MessageCount)
	}
	return fmt.Sprintf("messages=%d active_senders=%d", st.messageCount, st.activeSenderCount)
}

type bucketRange struct {
	key        string
	start      time.Time
	end        time.Time // exclusive upper bound in loc
	bucketDate string    // YYYY-MM-DD (month uses YYYY-MM-01, ISO week uses Monday)
}

type workUnit struct {
	key          string
	bucketStart  time.Time
	bucketEnd    time.Time
	bucketDate   string
	allMsgs      []model.Message
	filteredMsgs []model.Message
	stats        unitStats
	chunks       []Chunk
}

// unitBucketizer is a pluggable strategy interface for partitioning a session's messages into workUnits.
type unitBucketizer interface {
	Name() string
	// ExpandRange returns the calendar-aligned fetch bounds covering all buckets touched by [start, end] in loc.
	ExpandRange(start, end time.Time, loc *time.Location) (fetchStart, fetchEnd time.Time)
	// Bucketize groups chronologically sorted messages into non-empty workUnits in loc.
	Bucketize(channelID base.ChannelID, start, end time.Time, allMsgs, filteredMsgs []model.Message, loc *time.Location, contacts map[string]contactProfile) []workUnit
}

var unitBucketizers = map[string]unitBucketizer{
	"session": sessionBucketizer{},
	"day":     dayBucketizer{},
	"week":    weekBucketizer{},
	"month":   monthBucketizer{},
}

func resolveUnitBucketizer(grain string) (unitBucketizer, error) {
	g := strings.TrimSpace(grain)
	if g == "" {
		return nil, nil
	}
	b, ok := unitBucketizers[g]
	if !ok {
		return nil, errors.ErrInvalidArgument.Newf("Unsupported grain %q; expected session, day, week, or month", grain)
	}
	return b, nil
}

type sessionBucketizer struct{}

func (sessionBucketizer) Name() string { return "session" }

func (sessionBucketizer) ExpandRange(start, end time.Time, _ *time.Location) (time.Time, time.Time) {
	return start, end
}

func (sessionBucketizer) Bucketize(channelID base.ChannelID, start, end time.Time, allMsgs, filteredMsgs []model.Message, loc *time.Location, contacts map[string]contactProfile) []workUnit {
	if len(filteredMsgs) == 0 {
		return nil
	}
	bStart := start.In(loc)
	if bStart.IsZero() {
		bStart = filteredMsgs[0].Time.In(loc)
	}
	bEnd := end.In(loc)
	if bEnd.IsZero() {
		bEnd = filteredMsgs[len(filteredMsgs)-1].Time.In(loc)
	}
	return []workUnit{{
		key:          "session",
		bucketStart:  bStart,
		bucketEnd:    bEnd,
		bucketDate:   bStart.Format(time.DateOnly),
		allMsgs:      allMsgs,
		filteredMsgs: filteredMsgs,
		stats:        computeUnitStats(channelID, allMsgs, contacts),
	}}
}

type dayBucketizer struct{}

func (dayBucketizer) Name() string { return "day" }

func (dayBucketizer) ExpandRange(start, end time.Time, loc *time.Location) (time.Time, time.Time) {
	sLoc := start.In(loc)
	eLoc := end.In(loc)
	first := time.Date(sLoc.Year(), sLoc.Month(), sLoc.Day(), 0, 0, 0, 0, loc)
	lastNext := time.Date(eLoc.Year(), eLoc.Month(), eLoc.Day()+1, 0, 0, 0, 0, loc)
	return first, lastNext.Add(-time.Nanosecond)
}

func (dayBucketizer) Bucketize(channelID base.ChannelID, _, _ time.Time, allMsgs, filteredMsgs []model.Message, loc *time.Location, contacts map[string]contactProfile) []workUnit {
	return groupMessagesByCalendarBucket(channelID, allMsgs, filteredMsgs, loc, contacts, func(t time.Time) bucketRange {
		lt := t.In(loc)
		s := time.Date(lt.Year(), lt.Month(), lt.Day(), 0, 0, 0, 0, loc)
		e := time.Date(lt.Year(), lt.Month(), lt.Day()+1, 0, 0, 0, 0, loc)
		d := s.Format(time.DateOnly)
		return bucketRange{key: d, start: s, end: e, bucketDate: d}
	})
}

func isoWeekStart(t time.Time, loc *time.Location) time.Time {
	lt := t.In(loc)
	wd := int(lt.Weekday())
	if wd == 0 {
		wd = 7
	}
	return time.Date(lt.Year(), lt.Month(), lt.Day()-(wd-1), 0, 0, 0, 0, loc)
}

type weekBucketizer struct{}

func (weekBucketizer) Name() string { return "week" }

func (weekBucketizer) ExpandRange(start, end time.Time, loc *time.Location) (time.Time, time.Time) {
	first := isoWeekStart(start, loc)
	lastStart := isoWeekStart(end, loc)
	lastNext := time.Date(lastStart.Year(), lastStart.Month(), lastStart.Day()+7, 0, 0, 0, 0, loc)
	return first, lastNext.Add(-time.Nanosecond)
}

func (weekBucketizer) Bucketize(channelID base.ChannelID, _, _ time.Time, allMsgs, filteredMsgs []model.Message, loc *time.Location, contacts map[string]contactProfile) []workUnit {
	return groupMessagesByCalendarBucket(channelID, allMsgs, filteredMsgs, loc, contacts, func(t time.Time) bucketRange {
		s := isoWeekStart(t, loc)
		e := time.Date(s.Year(), s.Month(), s.Day()+7, 0, 0, 0, 0, loc)
		y, w := s.ISOWeek()
		return bucketRange{
			key:        fmt.Sprintf("%04d-W%02d", y, w),
			start:      s,
			end:        e,
			bucketDate: s.Format(time.DateOnly),
		}
	})
}

type monthBucketizer struct{}

func (monthBucketizer) Name() string { return "month" }

func (monthBucketizer) ExpandRange(start, end time.Time, loc *time.Location) (time.Time, time.Time) {
	sLoc := start.In(loc)
	eLoc := end.In(loc)
	first := time.Date(sLoc.Year(), sLoc.Month(), 1, 0, 0, 0, 0, loc)
	lastNext := time.Date(eLoc.Year(), eLoc.Month()+1, 1, 0, 0, 0, 0, loc)
	return first, lastNext.Add(-time.Nanosecond)
}

func (monthBucketizer) Bucketize(channelID base.ChannelID, _, _ time.Time, allMsgs, filteredMsgs []model.Message, loc *time.Location, contacts map[string]contactProfile) []workUnit {
	return groupMessagesByCalendarBucket(channelID, allMsgs, filteredMsgs, loc, contacts, func(t time.Time) bucketRange {
		lt := t.In(loc)
		s := time.Date(lt.Year(), lt.Month(), 1, 0, 0, 0, 0, loc)
		e := time.Date(lt.Year(), lt.Month()+1, 1, 0, 0, 0, 0, loc)
		return bucketRange{
			key:        s.Format("2006-01"),
			start:      s,
			end:        e,
			bucketDate: s.Format(time.DateOnly),
		}
	})
}

func groupMessagesByCalendarBucket(
	channelID base.ChannelID,
	allMsgs, filteredMsgs []model.Message,
	loc *time.Location,
	contacts map[string]contactProfile,
	bucketOf func(time.Time) bucketRange,
) []workUnit {
	if len(filteredMsgs) == 0 {
		return nil
	}
	type acc struct {
		rng      bucketRange
		all      []model.Message
		filtered []model.Message
	}
	byKey := map[string]*acc{}
	var order []string
	ensure := func(m model.Message) *acc {
		rng := bucketOf(m.Time)
		entry, ok := byKey[rng.key]
		if !ok {
			entry = &acc{rng: rng}
			byKey[rng.key] = entry
			order = append(order, rng.key)
		}
		return entry
	}
	for _, m := range allMsgs {
		ensure(m).all = append(ensure(m).all, m)
	}
	for _, m := range filteredMsgs {
		entry := ensure(m)
		entry.filtered = append(entry.filtered, m)
	}
	slices.SortFunc(order, func(a, b string) int {
		ra, rb := byKey[a].rng.start, byKey[b].rng.start
		if !ra.Equal(rb) {
			if ra.Before(rb) {
				return -1
			}
			return 1
		}
		return cmp.Compare(a, b)
	})
	units := make([]workUnit, 0, len(order))
	for _, key := range order {
		entry := byKey[key]
		if len(entry.filtered) == 0 {
			continue
		}
		units = append(units, workUnit{
			key:          entry.rng.key,
			bucketStart:  entry.rng.start,
			bucketEnd:    entry.rng.end.Add(-time.Nanosecond),
			bucketDate:   entry.rng.bucketDate,
			allMsgs:      entry.all,
			filteredMsgs: entry.filtered,
			stats:        computeUnitStats(channelID, entry.all, contacts),
		})
	}
	return units
}

type threadSignal struct {
	rootURI      string
	messageCount int
	senderCount  int
}

// buildThreadIndex computes O(N) reply-graph thread signals over all messages in the fetched window
// (before noise filtering). Cycles are broken deterministically via a visited set.
func buildThreadIndex(channelID base.ChannelID, sessionID string, allMsgs []model.Message) map[string]threadSignal {
	if len(allMsgs) == 0 {
		return nil
	}
	byID := make(map[string]model.Message, len(allMsgs))
	for _, m := range allMsgs {
		if m.ID != "" {
			byID[m.ID] = m
		}
	}
	if len(byID) == 0 {
		return nil
	}
	rootOf := make(map[string]string, len(byID))
	resolveRoot := func(startID string) string {
		if r, ok := rootOf[startID]; ok {
			return r
		}
		visited := map[string]bool{}
		var path []string
		curID := startID
		var rootID string
		for {
			if r, ok := rootOf[curID]; ok {
				rootID = r
				break
			}
			if visited[curID] {
				rootID = curID
				break
			}
			visited[curID] = true
			path = append(path, curID)
			cur, inWindow := byID[curID]
			if !inWindow {
				rootID = curID
				break
			}
			parentID := strings.TrimSpace(cur.ReplyTo)
			if parentID == "" || parentID == curID {
				rootID = curID
				break
			}
			if _, parentInWindow := byID[parentID]; !parentInWindow {
				rootID = parentID
				break
			}
			curID = parentID
		}
		for _, pid := range path {
			rootOf[pid] = rootID
		}
		return rootID
	}

	rootMsgCounts := make(map[string]int)
	rootSenders := make(map[string]map[string]struct{})
	for _, m := range allMsgs {
		if m.ID == "" {
			continue
		}
		r := resolveRoot(m.ID)
		rootMsgCounts[r]++
		if sid := strings.TrimSpace(m.SenderID); sid != "" {
			if rootSenders[r] == nil {
				rootSenders[r] = make(map[string]struct{})
			}
			rootSenders[r][sid] = struct{}{}
		}
	}

	index := make(map[string]threadSignal, len(byID))
	rootURIs := make(map[string]string, len(rootMsgCounts))
	for id, r := range rootOf {
		rootURI, ok := rootURIs[r]
		if !ok {
			rootURI = uri.FormatMessageURI(string(channelID), sessionID, r)
			rootURIs[r] = rootURI
		}
		index[id] = threadSignal{
			rootURI:      rootURI,
			messageCount: rootMsgCounts[r],
			senderCount:  len(rootSenders[r]),
		}
	}
	return index
}

var knownSetPlaceholders = map[string]bool{
	"$unit.messageCount":      true,
	"$unit.activeSenderCount": true,
	"$unit.topSender":         true,
	"$bucket.date":            true,
	"$bucket.start":           true,
	"$session.uri":            true,
	"$session.identityURI":    true,
	"$anchor.date":            true,
	"$thread.root":            true,
	"$thread.messageCount":    true,
	"$thread.senderCount":     true,
	"$row.participantCount":   true,
}

func validateSetPlaceholders(set map[string]any) error {
	for k, v := range set {
		if s, ok := v.(string); ok {
			trimmed := strings.TrimSpace(s)
			if strings.HasPrefix(trimmed, "$unit.") || strings.HasPrefix(trimmed, "$bucket.") || strings.HasPrefix(trimmed, "$session.") || strings.HasPrefix(trimmed, "$anchor.") || strings.HasPrefix(trimmed, "$thread.") || strings.HasPrefix(trimmed, "$row.") {
				if !knownSetPlaceholders[trimmed] {
					return errors.ErrInvalidArgument.Newf("Unknown set placeholder %q for column %q", trimmed, k)
				}
			}
		}
	}
	return nil
}

type setPlaceholderContext struct {
	stats              unitStats
	bucketDate         string
	bucketStart        time.Time
	loc                *time.Location
	sessionURI         string
	sessionIdentityURI string
	anchorDate         string
	threadRoot         string
	threadMessageCount int
	threadSenderCount  int
	hasThread          bool
}

func resolveSetValue(val any, pctx setPlaceholderContext) (any, bool) {
	if val == nil {
		return nil, false
	}
	s, ok := val.(string)
	if !ok {
		return val, true
	}
	switch strings.TrimSpace(s) {
	case "$unit.messageCount":
		return pctx.stats.messageCount, true
	case "$unit.activeSenderCount":
		return pctx.stats.activeSenderCount, true
	case "$unit.topSender":
		if pctx.stats.topSenderURI == "" {
			return nil, false
		}
		return pctx.stats.topSenderURI, true
	case "$bucket.date":
		if pctx.bucketDate == "" {
			return nil, false
		}
		return pctx.bucketDate, true
	case "$bucket.start":
		if pctx.bucketStart.IsZero() {
			return nil, false
		}
		loc := pctx.loc
		if loc == nil {
			loc = time.Local
		}
		return pctx.bucketStart.In(loc).Format(time.RFC3339), true
	case "$session.uri":
		if pctx.sessionURI == "" {
			return nil, false
		}
		return pctx.sessionURI, true
	case "$session.identityURI":
		if pctx.sessionIdentityURI == "" {
			return nil, false
		}
		return pctx.sessionIdentityURI, true
	case "$anchor.date":
		if pctx.anchorDate == "" {
			return nil, false
		}
		return pctx.anchorDate, true
	case "$thread.root":
		if !pctx.hasThread || pctx.threadRoot == "" {
			return nil, false
		}
		return pctx.threadRoot, true
	case "$thread.messageCount":
		if !pctx.hasThread {
			return nil, false
		}
		return pctx.threadMessageCount, true
	case "$thread.senderCount":
		if !pctx.hasThread {
			return nil, false
		}
		return pctx.threadSenderCount, true
	case "$row.participantCount":
		return nil, false
	default:
		return val, true
	}
}
