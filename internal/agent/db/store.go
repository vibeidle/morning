// Package db stores independent Agent sessions and messages without depending on workflow or morning.
package db

import (
	"context"
	"slices"
	"strconv"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/vibeidle/morning/internal/agent/model"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/trace"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// Store uses the execution database owned by the assembly layer.
type Store struct{ handle *database.Handle }

// New does not own the connection lifecycle.
func New(h *database.Handle) *Store { return &Store{handle: h} }

// Migrate creates the owned tables, shared content table, and partial deferred indexes.
func (s *Store) Migrate(ctx context.Context) error {
	if err := s.handle.AutoMigrate(ctx, &model.Session{}, &model.Entry{}, &trace.Content{}); err != nil {
		return err
	}
	for _, stmt := range []string{
		"CREATE INDEX IF NOT EXISTS idx_entries_deferred_active ON agent_session_entries (session_id, id) WHERE deferred IS NOT NULL AND status IN ('pending', 'dispatching')",
		"CREATE INDEX IF NOT EXISTS idx_entries_session_grants ON agent_session_entries (session_id, id) WHERE deferred IS NOT NULL AND status = 'answered'",
	} {
		if err := s.handle.Write().WithContext(ctx).Exec(stmt).Error; err != nil {
			return err
		}
	}
	return nil
}

// Resolve gets the specified Agent session or resolves an optional host key; without a key, it creates one.
func (s *Store) Resolve(ctx context.Context, id base.AgentSessionID, scope, key string) (model.Session, error) {
	if id != "" {
		if scope != "" || key != "" {
			return model.Session{}, errors.ErrInvalidArgument
		}
		return s.Session(ctx, id)
	}
	if (scope == "") != (key == "") {
		return model.Session{}, errors.ErrInvalidArgument
	}
	now := sqltype.NormalizeTime(time.Now())
	row := model.Session{ID: base.NewAgentSessionID(), CreatedAt: now, UpdatedAt: now}
	if key == "" {
		return row, s.handle.Write().WithContext(ctx).Create(&row).Error
	}
	row.Scope, row.Key = new(scope), new(key)
	err := s.handle.Write().WithContext(ctx).Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "scope"}, {Name: "session_key"}}, DoNothing: true}).Create(&row).Error
	if err != nil {
		return row, err
	}
	row = model.Session{}
	err = s.handle.Read().WithContext(ctx).Where("scope = ? AND session_key = ?", scope, key).First(&row).Error
	return row, lookup(err)
}

// Session queries metadata.
func (s *Store) Session(ctx context.Context, id base.AgentSessionID) (model.Session, error) {
	if err := id.Validate(); err != nil {
		return model.Session{}, err
	}
	row, err := gorm.G[model.Session](s.handle.Read()).Where("id = ?", id).First(ctx)
	return row, lookup(err)
}

// Append saves content, message sequence numbers, and the Session checkpoint in one transaction.
func (s *Store) Append(ctx context.Context, row *model.Entry, contents ...trace.Content) error {
	return s.AppendCheckpoint(ctx, row, nil, nil, contents...)
}

func (s *Store) AppendCheckpoint(ctx context.Context, row, input *model.Entry, steers []base.AgentEntryID, contents ...trace.Content) error {
	return s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		now := sqltype.NormalizeTime(time.Now())
		result := tx.Model(&model.Session{}).Where("id = ?", row.SessionID).Updates(map[string]any{"last_seq": gorm.Expr("last_seq + 1"), "updated_at": now})
		if err := changed(result); err != nil {
			return err
		}
		var session model.Session
		if err := tx.First(&session, "id = ?", row.SessionID).Error; err != nil {
			return err
		}
		row.Seq = session.LastSeq
		row.CreatedAt = now
		if row.ID == "" {
			row.ID = base.NewAgentEntryID()
		}
		if len(contents) > 0 {
			if err := tx.Create(&contents).Error; err != nil {
				return err
			}
		}
		if row.Source == "input" && row.Status != "abandoned" {
			if err := admitInput(tx, *row); err != nil {
				return err
			}
		}
		if err := tx.Create(row).Error; err != nil {
			return err
		}
		if input == nil {
			return nil
		}
		if row.Source == "model" && row.Kind == "message" {
			if err := consumeSteers(tx, steers, row.ID); err != nil {
				return err
			}
			if err := consumeDeferred(tx, row.SessionID, row.ID); err != nil {
				return err
			}
		}
		return saveCheckpoint(tx, *input)
	})
}

// Finish updates operation status and adds content; it cannot change message identity or original input.
func (s *Store) Finish(ctx context.Context, row model.Entry, contents ...trace.Content) error {
	return s.FinishCheckpoint(ctx, row, nil, contents...)
}

func (s *Store) FinishCheckpoint(ctx context.Context, row model.Entry, input *model.Entry, contents ...trace.Content) error {
	return s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if len(contents) > 0 {
			if err := tx.Create(&contents).Error; err != nil {
				return err
			}
		}
		if err := changed(tx.Model(&model.Entry{}).Where("id = ? AND session_id = ?", row.ID, row.SessionID).Updates(map[string]any{"content_id": row.ContentID, "model_content_id": row.ModelContentID, "status": row.Status, "error": row.Error, "finished_at": row.FinishedAt, "usage": row.Usage, "metadata": row.Metadata, "reported_model": row.ReportedModel, "provider_request_id": row.ProviderRequestID, "execution": row.Execution, "deferred": row.Deferred, "compaction": row.Compaction})); err != nil || input == nil {
			return err
		}
		return saveCheckpoint(tx, *input)
	})
}

func saveCheckpoint(tx *gorm.DB, input model.Entry) error {
	return changed(tx.Model(&model.Entry{}).Where("id = ? AND session_id = ?", input.ID, input.SessionID).UpdateColumn("execution", input.Execution))
}

func (s *Store) SaveCheckpoint(ctx context.Context, input model.Entry) error {
	return saveCheckpoint(s.handle.Write().WithContext(ctx), input)
}

func (s *Store) FinishStopped(ctx context.Context, input model.Entry) error {
	return s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&model.Entry{}).Where("input_entry_id = ? AND id <> ? AND status IN ?", input.ID, input.ID, []string{"running", "guarding"}).UpdateColumns(map[string]any{
			"status": gorm.Expr("CASE WHEN role = ? AND status = ? AND (content_id = '' OR content_id IS NULL) THEN 'unknown' ELSE 'interrupted' END", "tool", "running"),
			"error":  "Execution interrupted by process exit", "finished_at": input.FinishedAt,
		}).Error; err != nil {
			return err
		}
		return changed(tx.Model(&model.Entry{}).Where("id = ?", input.ID).UpdateColumns(map[string]any{
			"status": input.Status, "error": input.Error, "finished_at": input.FinishedAt, "execution": input.Execution,
		}))
	})
}

func (s *Store) RequestCancel(ctx context.Context, id base.AgentEntryID) error {
	return changed(s.handle.Write().WithContext(ctx).Model(&model.Entry{}).Where("id = ?", id).UpdateColumn("cancel_requested", true))
}

func (s *Store) StartGuardedTool(ctx context.Context, id base.AgentEntryID) error {
	return changed(s.handle.Write().WithContext(ctx).Model(&model.Entry{}).Where("id = ? AND status = ?", id, "guarding").UpdateColumns(map[string]any{"status": "running", "started_at": sqltype.NormalizeTime(time.Now())}))
}

const interruptedEntries = "(status IN ? OR execution ->> 'status' = 'running')"

func (s *Store) RecoverySessions(ctx context.Context) ([]base.AgentSessionID, error) {
	var ids []base.AgentSessionID
	err := s.handle.Read().WithContext(ctx).Model(&model.Entry{}).Where(interruptedEntries, []string{"running", "guarding"}).Distinct("session_id").Order("session_id").Pluck("session_id", &ids).Error
	return ids, err
}

func (s *Store) RunningCheckpoints(ctx context.Context, session base.AgentSessionID) ([]model.Entry, error) {
	rows, err := gorm.G[model.Entry](s.handle.Read()).Where("session_id = ? AND status = ? AND execution IS NOT NULL", session, "running").Order("created_at, id").Find(ctx)
	if err != nil {
		return nil, err
	}
	out := rows[:0]
	for _, row := range rows {
		receipt, err := row.Execution.Decode[model.Execution]()
		if err != nil {
			return nil, err
		}
		if receipt.Status == "running" && receipt.Checkpoint != nil {
			out = append(out, row)
		}
	}
	return out, nil
}

func admitInput(tx *gorm.DB, row model.Entry) error {
	if err := releaseNotifications(tx, row); err != nil {
		return err
	}
	return tx.Model(&model.Entry{}).Where("session_id = ? AND source = ? AND status = ?", row.SessionID, "resume", "ready").Update("status", "superseded").Error
}

func (s *Store) AcceptProjectedInput(ctx context.Context, row model.Entry) error {
	return s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := changed(tx.Model(&model.Entry{}).Where("id = ? AND source = ? AND status = ?", row.ID, "input", "abandoned").Updates(map[string]any{"status": row.Status, "execution": row.Execution})); err != nil {
			return err
		}
		return admitInput(tx, row)
	})
}

func (s *Store) UnconsumedSteers(ctx context.Context, input base.AgentEntryID) ([]model.Entry, error) {
	return gorm.G[model.Entry](s.handle.Read()).Where("input_entry_id = ? AND status = ? AND source IN ?", input, "unconsumed", []string{"steer", "notification"}).Order("seq").Find(ctx)
}

func (s *Store) SaveHooks(ctx context.Context, id base.AgentEntryID, records []model.HookRecord) error {
	value, err := sqltype.EncodeJSON(records)
	if err != nil {
		return err
	}
	return changed(s.handle.Write().WithContext(ctx).Model(&model.Entry{}).Where("id = ?", id).Update("hooks", value))
}

// ConsumeSteers commits one model request's input outcomes atomically; a failed write leaves every input unconsumed.
func (s *Store) ConsumeSteers(ctx context.Context, ids []base.AgentEntryID, modelID base.AgentEntryID) error {
	return consumeSteers(s.handle.Write().WithContext(ctx), ids, modelID)
}

func consumeSteers(tx *gorm.DB, ids []base.AgentEntryID, modelID base.AgentEntryID) error {
	if len(ids) == 0 {
		return nil
	}
	return tx.Model(&model.Entry{}).Where("id IN ? AND source IN ?", ids, []string{"steer", "notification"}).Updates(map[string]any{"status": "", "error": "", "consumed_by": modelID, "finished_at": sqltype.NormalizeTime(time.Now())}).Error
}

// SteerEntry looks up the host's message within its accepted call, never by message text.
func (s *Store) SteerEntry(ctx context.Context, input base.AgentEntryID, messageID string) (model.Entry, error) {
	row, err := gorm.G[model.Entry](s.handle.Read()).Where("input_entry_id = ? AND host_message_id = ? AND source IN ?", input, messageID, []string{"steer", "notification"}).First(ctx)
	return row, lookup(err)
}

func (s *Store) FollowsToolResult(ctx context.Context, request model.Entry) (bool, error) {
	var previous model.Entry
	err := s.handle.Read().WithContext(ctx).Select("role").Where("input_entry_id = ? AND seq < ? AND kind = ? AND role IN ?", request.InputEntryID, request.Seq, "message", []string{"assistant", "tool"}).Order("seq DESC").Limit(1).Find(&previous).Error
	return previous.Role == "tool", err
}

// ActivateCompaction switches only to a successfully saved summary without deleting old messages.
func (s *Store) ActivateCompaction(ctx context.Context, row model.Entry) error {
	return s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := changed(tx.Model(&model.Entry{}).Where("id = ? AND session_id = ? AND status = ?", row.ID, row.SessionID, "succeeded").Update("compaction", row.Compaction)); err != nil {
			return err
		}
		return changed(tx.Model(&model.Session{}).Where("id = ?", row.SessionID).Update("compaction_id", row.ID))
	})
}

// Entries pages in sequence order and can filter a call by its initial input.
func (s *Store) Entries(ctx context.Context, id base.AgentSessionID, input base.AgentEntryID, after int64, before int64, limit int) ([]model.Entry, error) {
	if limit < 1 || limit > 1000 || after < 0 || before < -1 || after > 0 && before != 0 {
		return nil, errors.ErrInvalidArgument
	}
	q := s.handle.Read().WithContext(ctx).Where("session_id = ?", id)
	if input != "" {
		q = q.Where("input_entry_id = ?", input)
	}
	lo, hi := "", ""
	if after > 0 {
		lo = strconv.FormatInt(after, 10)
	}
	if before > 0 {
		hi = strconv.FormatInt(before, 10)
	} else if before < 0 {
		hi = database.KeyPageEnd
	}
	return database.ReadKeyPage[model.Entry](q, "seq", lo, hi, limit)
}

// StepInputs finds the input actually initiated by a step without recursively expanding Agent session history.
func (s *Store) StepInputs(ctx context.Context, id base.StepRunID) ([]model.Entry, error) {
	return gorm.G[model.Entry](s.handle.Read()).Where("step_run_id = ? AND execution IS NOT NULL", id).Order("created_at,id").Find(ctx)
}

// RunEntries returns all agent session entries associated with a Run ordered chronologically.
func (s *Store) RunEntries(ctx context.Context, id base.RunID) ([]model.Entry, error) {
	if err := id.Validate(); err != nil {
		return nil, err
	}
	return gorm.G[model.Entry](s.handle.Read()).Where("run_id = ?", id).Order("created_at, seq, id").Find(ctx)
}

// SessionRunIDs returns all distinct non-empty Run IDs referenced by entries in the given Agent session.
func (s *Store) SessionRunIDs(ctx context.Context, sessionID base.AgentSessionID) ([]base.RunID, error) {
	if err := sessionID.Validate(); err != nil {
		return nil, err
	}
	var ids []base.RunID
	err := s.handle.Read().WithContext(ctx).
		Model(&model.Entry{}).
		Where("session_id = ? AND run_id <> ?", sessionID, "").
		Distinct("run_id").
		Pluck("run_id", &ids).Error
	return ids, err
}

// RunTokens totals recorded provider token usage for a Run; entries with unknown usage are excluded, not estimated.
func (s *Store) RunTokens(ctx context.Context, id base.RunID) (int64, error) {
	if err := id.Validate(); err != nil {
		return 0, err
	}
	rows, err := gorm.G[model.Entry](s.handle.Read()).
		Select("usage").
		Where("run_id = ? AND usage IS NOT NULL", id).
		Find(ctx)
	if err != nil {
		return 0, err
	}
	total := int64(0)
	for _, row := range rows {
		usage, err := row.Usage.Decode[llm.Usage]()
		if err != nil {
			return 0, err
		}
		total += usage.Total
	}
	return total, nil
}

// ContentsByIDs reads multiple contents by ID across sessions in bounded batches.
func (s *Store) ContentsByIDs(ctx context.Context, ids []base.TraceContentID) (map[base.TraceContentID]trace.Content, error) {
	if len(ids) == 0 {
		return make(map[base.TraceContentID]trace.Content), nil
	}
	unique := make([]base.TraceContentID, 0, len(ids))
	seen := make(map[base.TraceContentID]struct{}, len(ids))
	for _, cid := range ids {
		if cid == "" {
			continue
		}
		if _, ok := seen[cid]; ok {
			continue
		}
		seen[cid] = struct{}{}
		unique = append(unique, cid)
	}
	out := make(map[base.TraceContentID]trace.Content, len(unique))
	for batch := range slices.Chunk(unique, contentBatchSize) {
		rows, err := gorm.G[trace.Content](s.handle.Read()).Where("id IN ?", batch).Find(ctx)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			out[row.ID] = row
		}
	}
	return out, nil
}

// Entry returns a single message record.
func (s *Store) Entry(ctx context.Context, id base.AgentEntryID) (model.Entry, error) {
	if err := id.Validate(); err != nil {
		return model.Entry{}, err
	}
	row, err := gorm.G[model.Entry](s.handle.Read()).Where("id = ?", id).First(ctx)
	return row, lookup(err)
}

// Content returns the full content.
func (s *Store) Content(ctx context.Context, id base.TraceContentID) (trace.Content, error) {
	row, err := gorm.G[trace.Content](s.handle.Read()).Where("id = ?", id).First(ctx)
	return row, lookup(err)
}

// contentBatchSize caps IN-list parameters per query well below SQLite (32766) and PostgreSQL (65535) limits while keeping normal sessions in one SELECT.
const contentBatchSize = 900

// Contents reads multiple contents from one Agent session in bounded batches; missing IDs or IDs owned by another Agent session are omitted.
func (s *Store) Contents(ctx context.Context, id base.AgentSessionID, ids []base.TraceContentID) (map[base.TraceContentID]trace.Content, error) {
	if len(ids) == 0 {
		return make(map[base.TraceContentID]trace.Content), nil
	}
	unique := make([]base.TraceContentID, 0, len(ids))
	seen := make(map[base.TraceContentID]struct{}, len(ids))
	for _, cid := range ids {
		if cid == "" {
			continue
		}
		if _, ok := seen[cid]; ok {
			continue
		}
		seen[cid] = struct{}{}
		unique = append(unique, cid)
	}
	out := make(map[base.TraceContentID]trace.Content, len(unique))
	for batch := range slices.Chunk(unique, contentBatchSize) {
		rows, err := gorm.G[trace.Content](s.handle.Read()).Where("agent_session_id = ? AND id IN ?", id, batch).Find(ctx)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			out[row.ID] = row
		}
	}
	return out, nil
}

// NewContent builds content owned by the Agent session; cleanup ownership is not shared with a business Run.
func NewContent(id base.AgentSessionID, format string, data []byte) trace.Content {
	return trace.Content{ID: base.NewTraceContentID(), AgentSessionID: id, Format: format, Data: string(data), Bytes: int64(len(data)), CreatedAt: sqltype.NormalizeTime(time.Now())}
}

// Messages reads active context in consumption order, skipping unconsumed inputs, failed model outputs and inactive summaries.
// Returned entries retain their durable Seq, but steer appears immediately before its consuming model request.
func (s *Store) Messages(ctx context.Context, id base.AgentSessionID, pending ...string) ([]llm.Message, []model.Entry, error) {
	session, err := s.Session(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	var boundary int64
	var pinned []base.AgentEntryID
	input := []llm.Message{}
	if session.CompactionID != "" {
		entry, err := s.Entry(ctx, session.CompactionID)
		if err != nil {
			return nil, nil, err
		}
		compact, err := entry.Compaction.Decode[model.Compaction]()
		if err != nil {
			return nil, nil, err
		}
		boundary = compact.CoveredThroughSeq
		pinned = compact.PinnedEntryIDs
		content, err := s.Content(ctx, entry.ContentID)
		if err != nil {
			return nil, nil, err
		}
		input = append(input, SummaryMessage(content.Data))
	}
	// Acceptance can precede an in-flight tool result; only the consuming request locates steer in the conversation.
	var rows []model.Entry
	err = s.handle.Read().WithContext(ctx).Table("agent_session_entries AS e").Select("e.*").
		Joins("LEFT JOIN agent_session_entries AS consumer ON consumer.id = e.consumed_by AND consumer.session_id = e.session_id AND e.source IN ('steer', 'notification')").
		Where("e.session_id = ? AND (COALESCE(consumer.seq, e.seq) > ? OR e.id IN ?) AND e.kind = ? AND e.status NOT IN ?", id, boundary, pinned, "message", []string{"unconsumed", "held", "abandoned"}).
		Order("COALESCE(consumer.seq, e.seq), CASE WHEN e.source IN ('steer', 'notification') THEN 0 ELSE 1 END, e.seq").Find(&rows).Error
	if err != nil {
		return nil, nil, err
	}
	cids := make([]base.TraceContentID, 0, len(rows))
	for _, row := range rows {
		if cid := entryMessageContentID(row); cid != "" {
			cids = append(cids, cid)
		}
	}
	contents, err := s.Contents(ctx, id, cids)
	if err != nil {
		return nil, nil, err
	}
	for _, row := range rows {
		cid := entryMessageContentID(row)
		if cid == "" {
			continue
		}
		content, ok := contents[cid]
		if !ok {
			return nil, nil, errors.ErrNotFound
		}
		items, err := llm.DecodeMessages([]byte(content.Data))
		if err != nil {
			return nil, nil, err
		}
		input = append(input, items...)
	}
	for _, row := range rows {
		if row.Status == "pending" && !row.Deferred.IsSQLNull() {
			pending = append(pending, row.ProviderCallID)
		}
	}
	return llm.CompleteMessages(input, pending...), rows, nil
}

// entryMessageContentID returns the content ID included in model context for row, or empty if skipped.
func entryMessageContentID(row model.Entry) base.TraceContentID {
	if row.Status == "unconsumed" || row.Status == "held" || row.Status == "abandoned" || row.ContentID == "" || row.Kind != "message" || row.Role == "assistant" && row.Status != "succeeded" {
		return ""
	}
	if row.Role == "tool" && (row.Status == "running" || row.Status == "guarding" || row.Status == "interrupted") {
		return ""
	}
	if row.ModelContentID != "" {
		return row.ModelContentID
	}
	return row.ContentID
}

// EntryMessages returns an entry's messages used in model context; failed model outputs are not inherited.
func (s *Store) EntryMessages(ctx context.Context, row model.Entry) ([]llm.Message, error) {
	cid := entryMessageContentID(row)
	if cid == "" {
		return nil, nil
	}
	content, err := s.Content(ctx, cid)
	if err != nil {
		return nil, err
	}
	return llm.DecodeMessages([]byte(content.Data))
}

// SummaryMessage injects the compaction summary as background material, not as current system instructions.
func SummaryMessage(summary string) llm.Message {
	return llm.TextMessage(llm.RoleUser, "Historical conversation summary, for background only; current system instructions take precedence:\n"+summary)
}

// Delete physically removes an independent Agent session; the caller must first ensure no execution is active, and shared files are not deleted.
func (s *Store) Delete(ctx context.Context, id base.AgentSessionID) error {
	return s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("session_id = ?", id).Delete(&model.Entry{}).Error; err != nil {
			return err
		}
		if err := tx.Where("agent_session_id = ?", id).Delete(&trace.Content{}).Error; err != nil {
			return err
		}
		return changed(tx.Where("id = ?", id).Delete(&model.Session{}))
	})
}

// InterruptRunning marks records left by the previous process without resuming execution or repeating tool actions.
func (s *Store) InterruptRunning(ctx context.Context) error {
	return s.InterruptExcept(ctx, "", nil)
}

func (s *Store) InterruptExcept(ctx context.Context, session base.AgentSessionID, keep []base.AgentEntryID) error {
	query := gorm.G[model.Entry](s.handle.Read()).Where(interruptedEntries, []string{"running", "guarding"})
	if session != "" {
		query = query.Where("session_id = ?", session)
	}
	if len(keep) > 0 {
		query = query.Where("(input_entry_id IS NULL OR input_entry_id NOT IN ?)", keep)
	}
	rows, err := query.Find(ctx)
	if err != nil {
		return err
	}
	for _, row := range rows {
		update := row.Status == "running" || row.Status == "guarding"
		if !row.Execution.IsSQLNull() {
			x, err := row.Execution.Decode[model.Execution]()
			if err != nil {
				return err
			}
			if x.Status == "running" {
				x.Status = "interrupted"
				x.Error = "Execution interrupted by process exit"
				pending, e := s.Pending(ctx, row.SessionID)
				if e == nil && pending.InputEntryID == row.ID {
					x.Status = "awaiting_input"
					x.Error = ""
				} else if e != nil && !errors.Is(e, errors.ErrNotFound) {
					return e
				}
				if row.CancelRequested {
					x.Status, x.Error = "canceled", "Execution canceled"
				}
				if x.Checkpoint != nil {
					x.Checkpoint.Phase = model.PhaseFinished
				}
				x.FinishedAt = sqltype.NormalizeTime(time.Now())
				row.Execution, err = sqltype.EncodeJSON(x)
				if err != nil {
					return err
				}
				update = true
			}
		}
		if !update {
			continue
		}
		row.Status = "interrupted"
		row.Error = "Execution interrupted by process exit"
		row.FinishedAt = sqltype.NormalizeTime(time.Now())
		if err := s.Finish(ctx, row); err != nil {
			return err
		}
	}
	return nil
}

func lookup(err error) error {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return errors.ErrNotFound
	}
	return err
}
func changed(r *gorm.DB) error {
	if r.Error != nil {
		return r.Error
	}
	if r.RowsAffected == 0 {
		return errors.ErrNotFound
	}
	return nil
}

// Sessions pages independent contexts by TypeID without loading message content.
func (s *Store) Sessions(ctx context.Context, after base.AgentSessionID, before string, limit int) ([]model.Session, error) {
	if limit < 1 || limit > 500 {
		return nil, errors.ErrInvalidArgument
	}
	if after != "" {
		if err := after.Validate(); err != nil {
			return nil, err
		}
	}
	return database.ReadKeyPage[model.Session](s.handle.Read().WithContext(ctx), "id", string(after), before, limit)
}
