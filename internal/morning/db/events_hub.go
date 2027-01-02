package db

import (
	"context"
	"slices"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// DistinctEventLogTypes returns all distinct event types currently present in event_log.
func (s *Store) DistinctEventLogTypes(ctx context.Context) ([]string, error) {
	var types []string
	err := s.handle.Read().WithContext(ctx).
		Model(&model.EventLog{}).
		Distinct("type").
		Pluck("type", &types).Error
	return types, err
}

// ReferencedEventTypes returns all event patterns/names currently configured on Webhooks and event Automations.
func (s *Store) ReferencedEventTypes(ctx context.Context) ([]string, error) {
	seen := make(map[string]struct{})
	var out []string
	add := func(list sqltype.StringList) {
		for _, name := range list {
			if name == "" {
				continue
			}
			if _, ok := seen[name]; !ok {
				seen[name] = struct{}{}
				out = append(out, name)
			}
		}
	}
	var webhooks []model.Webhook
	if err := s.handle.Read().WithContext(ctx).Select("events").Find(&webhooks).Error; err != nil {
		return nil, err
	}
	for _, wh := range webhooks {
		add(wh.Events)
	}
	var autos []model.Automation
	if err := s.handle.Read().WithContext(ctx).Select("events").Where("trigger = ?", "event").Find(&autos).Error; err != nil {
		return nil, err
	}
	for _, a := range autos {
		add(a.Events)
	}
	return out, nil
}

// EventLogCoverageFrom returns the oldest admitted_at currently retained in event_log (uses idx_event_admitted).
func (s *Store) EventLogCoverageFrom(ctx context.Context) (*time.Time, error) {
	var row model.EventLog
	err := s.handle.Read().WithContext(ctx).
		Select("admitted_at").
		Order("admitted_at ASC, sequence ASC").
		Limit(1).
		Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	t := row.AdmittedAt
	return &t, nil
}

// EventLogByEventID retrieves a single durable event by its unique evt_ ID.
func (s *Store) EventLogByEventID(ctx context.Context, eventID string) (model.EventLog, error) {
	var row model.EventLog
	err := s.handle.Read().WithContext(ctx).Where("event_id = ?", eventID).First(&row).Error
	return row, lookupError(err)
}

// ListRecentMessageEventsForPreview reads up to limit+1 recent message.created events strictly read-only,
// bypassing QueryEventLog's 200-row cap and without filtering by automationID or acted status.
func (s *Store) ListRecentMessageEventsForPreview(ctx context.Context, since time.Time, limit int) ([]model.EventLog, bool, error) {
	if limit <= 0 {
		limit = 500
	}
	if limit > 1000 {
		limit = 1000
	}
	var rows []model.EventLog
	err := s.handle.Read().WithContext(ctx).
		Model(&model.EventLog{}).
		Where("type = ? AND admitted_at >= ?", model.MessageCreated, sqltype.NormalizeTime(since.UTC())).
		Order("sequence DESC").
		Limit(limit + 1).
		Find(&rows).Error
	if err != nil {
		return nil, false, err
	}
	truncated := len(rows) > limit
	if truncated {
		rows = rows[:limit]
	}
	return rows, truncated, nil
}

// globToLikeSuperset converts a Go path.Match pattern into a conservative SQL LIKE pattern
// using '!' as the ESCAPE character. Every name matched by path.Match is guaranteed to match
// the resulting LIKE pattern on both SQLite and PostgreSQL; Go event.MatchPattern performs
// exact case-sensitive post-filtering.
func globToLikeSuperset(pattern string) string {
	var b strings.Builder
	b.Grow(len(pattern) + 4)
	writeLiteral := func(ch byte) {
		switch ch {
		case '!', '%', '_':
			b.WriteByte('!')
			b.WriteByte(ch)
		default:
			b.WriteByte(ch)
		}
	}
	for i := 0; i < len(pattern); {
		switch pattern[i] {
		case '*':
			b.WriteByte('%')
			i++
		case '?':
			b.WriteByte('_')
			i++
		case '\\':
			if i+1 < len(pattern) {
				writeLiteral(pattern[i+1])
				i += 2
			} else {
				writeLiteral('\\')
				i++
			}
		case '[':
			end := i + 1
			if end < len(pattern) && (pattern[end] == '^' || pattern[end] == '!') {
				end++
			}
			if end < len(pattern) && pattern[end] == ']' {
				end++
			}
			for end < len(pattern) && pattern[end] != ']' {
				if pattern[end] == '\\' && end+1 < len(pattern) {
					end += 2
					continue
				}
				end++
			}
			if end < len(pattern) {
				b.WriteByte('_')
				i = end + 1
			} else {
				writeLiteral('[')
				i++
			}
		default:
			writeLiteral(pattern[i])
			i++
		}
	}
	return b.String()
}

func escapeLikeLiteral(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 4)
	for i := range len(s) {
		ch := s[i]
		if ch == '!' || ch == '%' || ch == '_' {
			b.WriteByte('!')
		}
		b.WriteByte(ch)
	}
	return b.String()
}

func matchesAnyTypePattern(patterns []string, name string) bool {
	for _, p := range patterns {
		if event.MatchPattern(p, name) {
			return true
		}
	}
	return false
}

// QueryEventLog executes a descending-sequence filtered read on event_log (returning up to Limit+1 rows to detect hasMore).
func (s *Store) QueryEventLog(ctx context.Context, f model.EventLogFilter) ([]model.EventLog, bool, error) {
	limit := f.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	q := s.handle.Read().WithContext(ctx).Model(&model.EventLog{})
	if f.ChannelID != "" {
		q = q.Where("channel_id = ?", f.ChannelID)
	}
	if len(f.TypePatterns) > 0 {
		conds := make([]string, len(f.TypePatterns))
		args := make([]any, len(f.TypePatterns))
		for i, p := range f.TypePatterns {
			if event.HasGlobMeta(p) {
				conds[i] = "type LIKE ? ESCAPE '!'"
				args[i] = globToLikeSuperset(p)
			} else {
				conds[i] = "type = ?"
				args[i] = p
			}
		}
		q = q.Where("("+strings.Join(conds, " OR ")+")", args...)
	} else if len(f.Types) > 0 {
		if len(f.Types) == 1 {
			q = q.Where("type = ?", f.Types[0])
		} else {
			q = q.Where("type IN ?", f.Types)
		}
	}
	if len(f.EventIDs) > 0 {
		q = q.Where("event_id IN ?", f.EventIDs)
	}
	if f.SessionID != "" {
		q = q.Where("session_id = ?", f.SessionID)
	}
	if f.MessageID != "" {
		q = q.Where("message_id = ?", f.MessageID)
	}
	if f.Query != "" {
		pattern := "%" + escapeLikeLiteral(strings.ToLower(f.Query)) + "%"
		if s.handle.Backend() == database.PostgreSQL {
			q = q.Where(
				"(LOWER(event_id) LIKE ? ESCAPE '!' OR LOWER(session_id) LIKE ? ESCAPE '!' OR LOWER(session_name) LIKE ? ESCAPE '!' OR LOWER(message_id) LIKE ? ESCAPE '!' OR LOWER(sender_id) LIKE ? ESCAPE '!' OR LOWER(sender_name) LIKE ? ESCAPE '!')",
				pattern, pattern, pattern, pattern, pattern, pattern,
			)
		} else {
			q = q.Where(
				"(unicode_lower(event_id) LIKE ? ESCAPE '!' OR unicode_lower(session_id) LIKE ? ESCAPE '!' OR unicode_lower(session_name) LIKE ? ESCAPE '!' OR unicode_lower(message_id) LIKE ? ESCAPE '!' OR unicode_lower(sender_id) LIKE ? ESCAPE '!' OR unicode_lower(sender_name) LIKE ? ESCAPE '!')",
				pattern, pattern, pattern, pattern, pattern, pattern,
			)
		}
	}
	if f.From != nil {
		q = q.Where("admitted_at >= ?", sqltype.NormalizeTime(f.From.UTC()))
	}
	if f.To != nil {
		q = q.Where("admitted_at < ?", sqltype.NormalizeTime(f.To.UTC()))
	}
	if f.AutomationID != "" {
		q = q.Where("EXISTS (SELECT 1 FROM event_executions ee WHERE ee.sequence = event_log.sequence AND ee.automation_id = ?)", f.AutomationID)
	}
	switch f.Outcome {
	case "", "any":
	case "acted":
		q = q.Where("(EXISTS (SELECT 1 FROM event_executions ee WHERE ee.sequence = event_log.sequence) OR EXISTS (SELECT 1 FROM webhook_calls wc WHERE wc.event_id = event_log.event_id))")
	case "triggered":
		q = q.Where("EXISTS (SELECT 1 FROM event_executions ee WHERE ee.sequence = event_log.sequence AND ee.status IN ?)", []string{"queued", "running", "succeeded", "deferred", "retrying"})
	case "failed":
		q = q.Where("EXISTS (SELECT 1 FROM event_executions ee WHERE ee.sequence = event_log.sequence AND ee.status IN ?)", []string{"failed", "run_failed", "rejected", "not_admitted", "interrupted"})
	case "coalesced":
		q = q.Where("EXISTS (SELECT 1 FROM event_executions ee WHERE ee.sequence = event_log.sequence AND ee.status = ?)", "coalesced")
	case "webhook_error":
		q = q.Where("EXISTS (SELECT 1 FROM webhook_calls wc WHERE wc.event_id = event_log.event_id AND wc.status = ?)", "failed")
	case "no_action":
		q = q.Where("NOT EXISTS (SELECT 1 FROM event_executions ee WHERE ee.sequence = event_log.sequence) AND NOT EXISTS (SELECT 1 FROM webhook_calls wc WHERE wc.event_id = event_log.event_id)")
	}

	if len(f.TypePatterns) > 0 {
		chunkSize := max(limit*2, 200)
		matched := make([]model.EventLog, 0, limit+1)
		if f.BeforeSeq > 0 {
			curBefore := f.BeforeSeq
			for len(matched) <= limit {
				var batch []model.EventLog
				if err := q.Session(&gorm.Session{}).
					Where("sequence > ?", curBefore).
					Order("sequence ASC").
					Limit(chunkSize).
					Find(&batch).Error; err != nil {
					return nil, false, err
				}
				for _, row := range batch {
					if matchesAnyTypePattern(f.TypePatterns, row.Type) {
						matched = append(matched, row)
						if len(matched) > limit {
							break
						}
					}
				}
				if len(batch) < chunkSize {
					break
				}
				curBefore = batch[len(batch)-1].Sequence
			}
			hasMore := len(matched) > limit
			if hasMore {
				matched = matched[:limit]
			}
			slices.Reverse(matched)
			return matched, hasMore, nil
		}
		curAfter := f.AfterSeq
		for len(matched) <= limit {
			cq := q.Session(&gorm.Session{})
			if curAfter > 0 {
				cq = cq.Where("sequence < ?", curAfter)
			}
			var batch []model.EventLog
			if err := cq.Order("sequence DESC").Limit(chunkSize).Find(&batch).Error; err != nil {
				return nil, false, err
			}
			for _, row := range batch {
				if matchesAnyTypePattern(f.TypePatterns, row.Type) {
					matched = append(matched, row)
					if len(matched) > limit {
						break
					}
				}
			}
			if len(batch) < chunkSize {
				break
			}
			curAfter = batch[len(batch)-1].Sequence
		}
		hasMore := len(matched) > limit
		if hasMore {
			matched = matched[:limit]
		}
		return matched, hasMore, nil
	}

	var rows []model.EventLog
	if f.BeforeSeq > 0 {
		q = q.Where("sequence > ?", f.BeforeSeq).Order("sequence ASC").Limit(limit + 1)
		if err := q.Find(&rows).Error; err != nil {
			return nil, false, err
		}
		hasMore := len(rows) > limit
		if hasMore {
			rows = rows[:limit]
		}
		slices.Reverse(rows)
		return rows, hasMore, nil
	}
	if f.AfterSeq > 0 {
		q = q.Where("sequence < ?", f.AfterSeq)
	}
	if err := q.Order("sequence DESC").Limit(limit + 1).Find(&rows).Error; err != nil {
		return nil, false, err
	}
	hasMore := len(rows) > limit
	if hasMore {
		rows = rows[:limit]
	}
	return rows, hasMore, nil
}

// EventExecutionSummariesBySequences batch loads only the lightweight metadata columns of event_executions
// needed for GET /api/v1/events/log (never reading the potentially large input JSON blob).
func (s *Store) EventExecutionSummariesBySequences(ctx context.Context, seqs []int64) ([]model.EventExecution, error) {
	if len(seqs) == 0 {
		return nil, nil
	}
	var rows []model.EventExecution
	err := s.handle.Read().WithContext(ctx).
		Select("sequence", "automation_id", "status", "reason", "coalesced_to_seq", "attempts").
		Where("sequence IN ?", seqs).
		Order("sequence DESC, automation_id ASC").
		Find(&rows).Error
	return rows, err
}

// EventExecutionsBySequences batch loads event_executions metadata (excluding input payload) for event detail views.
func (s *Store) EventExecutionsBySequences(ctx context.Context, seqs []int64) ([]model.EventExecution, error) {
	if len(seqs) == 0 {
		return nil, nil
	}
	var rows []model.EventExecution
	err := s.handle.Read().WithContext(ctx).
		Select("sequence", "automation_id", "event_id", "channel_id", "session_id", "type", "message_id", "coalesce", "coalesced_to_seq", "window_start", "status", "reason", "attempts", "updated_at").
		Where("sequence IN ?", seqs).
		Order("sequence DESC, automation_id ASC").
		Find(&rows).Error
	return rows, err
}

// EventExecutionsByEventID loads all event_executions metadata (excluding input payload) for eventID (works even after event_log pruning).
func (s *Store) EventExecutionsByEventID(ctx context.Context, eventID string) ([]model.EventExecution, error) {
	var rows []model.EventExecution
	err := s.handle.Read().WithContext(ctx).
		Select("sequence", "automation_id", "event_id", "channel_id", "session_id", "type", "message_id", "coalesce", "coalesced_to_seq", "window_start", "status", "reason", "attempts", "updated_at").
		Where("event_id = ?", eventID).
		Order("sequence ASC, automation_id ASC").
		Find(&rows).Error
	return rows, err
}

// EventExecutionByKey retrieves a single EventExecution metadata row (excluding input payload) by composite primary key (sequence, automation_id).
func (s *Store) EventExecutionByKey(ctx context.Context, seq int64, automationID base.TaskID) (model.EventExecution, error) {
	var row model.EventExecution
	err := s.handle.Read().WithContext(ctx).
		Select("sequence", "automation_id", "event_id", "channel_id", "session_id", "type", "message_id", "coalesce", "coalesced_to_seq", "window_start", "status", "reason", "attempts", "updated_at").
		Where("sequence = ? AND automation_id = ?", seq, automationID).
		First(&row).Error
	return row, lookupError(err)
}

// WebhookCallSummariesByEventIDs batch loads only the lightweight metadata columns of webhook_calls
// needed for GET /api/v1/events/log (never reading event JSON or response_body).
func (s *Store) WebhookCallSummariesByEventIDs(ctx context.Context, eventIDs []string) ([]model.WebhookCall, error) {
	if len(eventIDs) == 0 {
		return nil, nil
	}
	var rows []model.WebhookCall
	err := s.handle.Read().WithContext(ctx).
		Select("id", "attempt_no", "webhook_id", "event_id", "status", "status_code").
		Where("event_id IN ?", eventIDs).
		Order("id ASC").
		Find(&rows).Error
	return rows, err
}

// WebhookCallsByEventIDs batch loads full webhook_calls for the given event IDs (used by event detail views).
func (s *Store) WebhookCallsByEventIDs(ctx context.Context, eventIDs []string) ([]model.WebhookCall, error) {
	if len(eventIDs) == 0 {
		return nil, nil
	}
	var rows []model.WebhookCall
	err := s.handle.Read().WithContext(ctx).
		Where("event_id IN ?", eventIDs).
		Order("id ASC").
		Find(&rows).Error
	return rows, err
}

// WebhookDropsOverlappingWindow returns all webhook_drops overlapping [start, end].
func (s *Store) WebhookDropsOverlappingWindow(ctx context.Context, start, end time.Time) ([]model.WebhookDrop, error) {
	start = sqltype.NormalizeTime(start.UTC())
	end = sqltype.NormalizeTime(end.UTC())
	var rows []model.WebhookDrop
	err := s.handle.Read().WithContext(ctx).
		Where("ended_at >= ? AND started_at <= ?", start, end).
		Order("ended_at DESC, id DESC").
		Find(&rows).Error
	return rows, err
}

// AutomationNamesByIDs resolves display names for a batch of automation IDs.
func (s *Store) AutomationNamesByIDs(ctx context.Context, ids []base.TaskID) (map[base.TaskID]string, error) {
	out := make(map[base.TaskID]string, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	var rows []model.Automation
	if err := s.handle.Read().WithContext(ctx).Select("id", "name").Where("id IN ?", ids).Find(&rows).Error; err != nil {
		return nil, err
	}
	for _, r := range rows {
		out[r.ID] = r.Name
	}
	return out, nil
}

// AllAutomationsByTrigger returns all Automations (both enabled and disabled) matching trigger, strictly read-only.
func (s *Store) AllAutomationsByTrigger(ctx context.Context, trigger string) ([]model.Automation, error) {
	var rows []model.Automation
	err := s.handle.Read().WithContext(ctx).
		Where("trigger = ?", trigger).
		Order("id ASC").
		Find(&rows).Error
	return rows, err
}

// RunSummariesByIDs batch loads lightweight Run and Outbox summaries for event detail views.
func (s *Store) RunSummariesByIDs(ctx context.Context, runIDs []base.RunID) (map[base.RunID]model.EventRunSummary, error) {
	out := make(map[base.RunID]model.EventRunSummary, len(runIDs))
	if len(runIDs) == 0 {
		return out, nil
	}
	var assignments []model.RunAssignment
	if err := s.handle.Read().WithContext(ctx).
		Select("id", "status", "title", "admitted_at", "finished_at").
		Where("id IN ?", runIDs).
		Find(&assignments).Error; err != nil {
		return nil, err
	}
	runStrs := make([]string, 0, len(runIDs))
	for _, id := range runIDs {
		runStrs = append(runStrs, string(id))
	}
	for _, a := range assignments {
		var fin *time.Time
		if !a.FinishedAt.IsZero() {
			t := a.FinishedAt
			fin = &t
		}
		out[a.ID] = model.EventRunSummary{
			RunID:      a.ID,
			Status:     a.Status,
			Title:      a.Title,
			CreatedAt:  a.AdmittedAt,
			FinishedAt: fin,
		}
	}
	var obCounts []struct {
		RunID  string `gorm:"column:run_id"`
		Status string `gorm:"column:status"`
		Cnt    int64  `gorm:"column:cnt"`
	}
	if err := s.handle.Read().WithContext(ctx).
		Model(&model.Outbox{}).
		Select("run_id, status, COUNT(*) AS cnt").
		Where("run_id IN ?", runStrs).
		Group("run_id, status").
		Find(&obCounts).Error; err != nil {
		return nil, err
	}
	for _, c := range obCounts {
		rid := base.RunID(c.RunID)
		sum, ok := out[rid]
		if !ok {
			sum = model.EventRunSummary{RunID: rid}
		}
		sum.OutboxTotal += c.Cnt
		switch c.Status {
		case model.OutboxStatusDone:
			sum.OutboxDone += c.Cnt
		case model.OutboxStatusFailed, model.OutboxStatusPartial:
			sum.OutboxFailed += c.Cnt
		}
		out[rid] = sum
	}
	return out, nil
}

// EventHealthReadSnapshot gathers all DB-backed metrics for GET /api/v1/events/health strictly via the read pool.
type EventHealthReadSnapshot struct {
	CoverageFrom        *time.Time
	State               model.EventState
	GapsCount           int64
	Channels            []model.Channel
	LastEventByChannel  map[base.ChannelID]time.Time
	WebhookUnackedDrops int64
}

// EventHealthRead loads all DB metrics for the health endpoint strictly on the read connection.
func (s *Store) EventHealthRead(ctx context.Context) (EventHealthReadSnapshot, error) {
	var snap EventHealthReadSnapshot
	var err error
	if snap.CoverageFrom, err = s.EventLogCoverageFrom(ctx); err != nil {
		return snap, err
	}
	if err := s.handle.Read().WithContext(ctx).First(&snap.State, "id = ?", 1).Error; err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return snap, err
	}
	if err := s.handle.Read().WithContext(ctx).Model(&model.EventGap{}).Where("consumer = ?", "tasks").Count(&snap.GapsCount).Error; err != nil {
		return snap, err
	}
	if err := s.handle.Read().WithContext(ctx).Select("id", "type", "name").Order("id ASC").Find(&snap.Channels).Error; err != nil {
		return snap, err
	}
	snap.LastEventByChannel = make(map[base.ChannelID]time.Time, len(snap.Channels))
	for _, ch := range snap.Channels {
		var latest model.EventLog
		err := s.handle.Read().WithContext(ctx).
			Select("admitted_at").
			Where("channel_id = ?", ch.ID).
			Order("sequence DESC").
			Limit(1).
			Take(&latest).Error
		if err == nil && !latest.AdmittedAt.IsZero() {
			snap.LastEventByChannel[ch.ID] = latest.AdmittedAt
		} else if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return snap, err
		}
	}
	if snap.WebhookUnackedDrops, err = s.TotalUnackedWebhookDrops(ctx); err != nil {
		return snap, err
	}
	return snap, nil
}
