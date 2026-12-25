package db

import (
	"context"
	"slices"
	"time"

	"github.com/rs/zerolog"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/mention"
	"github.com/vibeidle/morning/internal/morning/model"
	workflowdb "github.com/vibeidle/morning/internal/workflow/db"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/xlog"
)

const settingChatContentRefsV1 = "people_groups_chat_refs_v1"

// ExtractRunConfigTargetURIs extracts deduplicated canonical identity and session URIs from a frozen RunConfig.
func ExtractRunConfigTargetURIs(cfg model.RunConfig) []string {
	seen := make(map[string]bool)
	var out []string
	addTarget := func(raw string) {
		if target, _, ok := mention.NormalizeTargetURI(raw); ok && !seen[target] {
			seen[target] = true
			out = append(out, target)
		}
	}
	addSession := func(chID base.ChannelID, sessionID string) {
		if chID.Validate() == nil && sessionID != "" {
			addTarget(uri.FormatSessionURI(string(chID), sessionID))
		}
	}
	for _, ref := range cfg.Sessions {
		addSession(ref.ChannelID, ref.SessionID)
	}
	addSession(cfg.Origin.ChannelID, cfg.Origin.SessionID)
	if cfg.TriggerMessage != nil {
		addSession(cfg.TriggerMessage.ChannelID, cfg.TriggerMessage.SessionID)
		if cfg.TriggerMessage.SenderIdentityURI != "" {
			addTarget(cfg.TriggerMessage.SenderIdentityURI)
		}
	}
	if cfg.Invocation != nil {
		if cfg.Invocation.Source != nil {
			addSession(cfg.Invocation.Source.ChannelID, cfg.Invocation.Source.SessionID)
		}
		for _, src := range cfg.Invocation.Sources {
			addSession(src.ChannelID, src.SessionID)
		}
		if cfg.Invocation.Sender != nil {
			if cfg.Invocation.Sender.IdentityURI != "" {
				addTarget(cfg.Invocation.Sender.IdentityURI)
			} else if cfg.Invocation.Sender.ChannelID.Validate() == nil && cfg.Invocation.Sender.SourceID != "" {
				addTarget(uri.FormatIdentityURI(string(cfg.Invocation.Sender.ChannelID), model.IdentityKindContact, cfg.Invocation.Sender.SourceID))
			}
		}
		if cfg.Invocation.MessageRef != nil {
			addSession(cfg.Invocation.MessageRef.ChannelID, cfg.Invocation.MessageRef.SessionID)
		}
	}
	for _, target := range mention.ExtractTargetURIs(cfg.Prompt) {
		if !seen[target] {
			seen[target] = true
			out = append(out, target)
		}
	}
	return out
}

func insertChatMessageContentRefsTx(tx *gorm.DB, sessionID, messageID, content string, at time.Time) error {
	targets := mention.ExtractTargetURIs(content)
	if len(targets) == 0 {
		return nil
	}
	normAt := sqltype.NormalizeTime(at)
	rows := make([]model.ContentRef, 0, len(targets))
	for _, target := range targets {
		rows = append(rows, model.ContentRef{
			Kind:      model.ContentRefKindChat,
			SourceID:  sessionID,
			ItemID:    messageID,
			TargetURI: target,
			At:        normAt,
		})
	}
	return tx.Clauses(clause.OnConflict{DoNothing: true}).CreateInBatches(rows, 100).Error
}

func replaceChatMessageContentRefsTx(tx *gorm.DB, sessionID, messageID, content string, at time.Time) error {
	if err := tx.Where("kind = ? AND source_id = ? AND item_id = ?", model.ContentRefKindChat, sessionID, messageID).Delete(&model.ContentRef{}).Error; err != nil {
		return err
	}
	return insertChatMessageContentRefsTx(tx, sessionID, messageID, content, at)
}

func deleteChatSessionContentRefsTx(tx *gorm.DB, sessionID string) error {
	return tx.Where("kind = ? AND source_id = ?", model.ContentRefKindChat, sessionID).Delete(&model.ContentRef{}).Error
}

func deleteChatMessageContentRefsTx(tx *gorm.DB, sessionID, messageID string) error {
	return tx.Where("kind = ? AND source_id = ? AND item_id = ?", model.ContentRefKindChat, sessionID, messageID).Delete(&model.ContentRef{}).Error
}

func upsertRunContentRefsTx(tx *gorm.DB, runID base.RunID, cfg model.RunConfig, at time.Time) error {
	targets := ExtractRunConfigTargetURIs(cfg)
	if len(targets) == 0 {
		return nil
	}
	if at.IsZero() {
		at = time.Now()
	}
	normAt := sqltype.NormalizeTime(at)
	rows := make([]model.ContentRef, 0, len(targets))
	for _, target := range targets {
		rows = append(rows, model.ContentRef{
			Kind:      model.ContentRefKindRun,
			SourceID:  string(runID),
			ItemID:    "",
			TargetURI: target,
			At:        normAt,
		})
	}
	return tx.Clauses(clause.OnConflict{DoNothing: true}).CreateInBatches(rows, 100).Error
}

// DeleteRunContentRefs deletes all content_refs rows owned by runID.
func (s *Store) DeleteRunContentRefs(ctx context.Context, runID base.RunID) error {
	return s.handle.Write().WithContext(ctx).
		Where("kind = ? AND source_id = ?", model.ContentRefKindRun, string(runID)).
		Delete(&model.ContentRef{}).Error
}

// ContentRefsByTargets fetches all content_refs rows of the given kind matching any URI in targetURIs,
// chunking IN clauses by 200 and preserving every matched target_uri for accurate viaAccountURIs attribution.
func (s *Store) ContentRefsByTargets(ctx context.Context, kind string, targetURIs []string) ([]model.ContentRef, error) {
	if len(targetURIs) == 0 {
		return nil, nil
	}
	unique := slices.Clone(targetURIs)
	slices.Sort(unique)
	unique = slices.Compact(unique)
	var out []model.ContentRef
	for chunk := range slices.Chunk(unique, 200) {
		var batch []model.ContentRef
		if err := s.handle.Read().WithContext(ctx).
			Where("kind = ? AND target_uri IN ?", kind, chunk).
			Find(&batch).Error; err != nil {
			return nil, err
		}
		out = append(out, batch...)
	}
	return out, nil
}

// ChatSessionsByIDs batch-reads built-in ChatSession metadata for the requested session IDs.
func (s *Store) ChatSessionsByIDs(ctx context.Context, ids []string) (map[string]model.ChatSession, error) {
	out := make(map[string]model.ChatSession, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	unique := slices.Clone(ids)
	slices.Sort(unique)
	unique = slices.Compact(unique)
	for chunk := range slices.Chunk(unique, 200) {
		var rows []model.ChatSession
		if err := s.handle.Read().WithContext(ctx).Where("id IN ?", chunk).Find(&rows).Error; err != nil {
			return nil, err
		}
		for _, r := range rows {
			out[r.ID] = r
		}
	}
	return out, nil
}

// ListAllAutomations returns all persisted Automations in ascending ID order for in-memory matching.
func (s *Store) ListAllAutomations(ctx context.Context) ([]model.Automation, error) {
	var rows []model.Automation
	err := s.handle.Read().WithContext(ctx).Order("id ASC").Find(&rows).Error
	return rows, err
}

func (s *Store) backfillChatContentRefs(ctx context.Context) error {
	if err := s.handle.Write().WithContext(ctx).
		Where("kind = ? AND NOT EXISTS (SELECT 1 FROM chat_sessions WHERE chat_sessions.id = content_refs.source_id)", model.ContentRefKindChat).
		Delete(&model.ContentRef{}).Error; err != nil {
		return err
	}
	done, err := s.migrationDone(ctx, settingChatContentRefsV1)
	if err != nil {
		return err
	}
	if done {
		return nil
	}
	const batchSize = 500
	var lastSession, lastID string
	for {
		q := s.handle.Read().WithContext(ctx).
			Model(&model.ChatMessage{}).
			Select("chat_messages.session_id, chat_messages.id, chat_messages.content, chat_messages.time").
			Joins("JOIN chat_sessions ON chat_sessions.id = chat_messages.session_id").
			Order("chat_messages.session_id ASC, chat_messages.id ASC").
			Limit(batchSize)
		if lastSession != "" || lastID != "" {
			q = q.Where("(chat_messages.session_id > ? OR (chat_messages.session_id = ? AND chat_messages.id > ?))", lastSession, lastSession, lastID)
		}
		var msgs []model.ChatMessage
		if err := q.Find(&msgs).Error; err != nil {
			return err
		}
		if len(msgs) == 0 {
			break
		}
		var refs []model.ContentRef
		for _, m := range msgs {
			lastSession = m.SessionID
			lastID = m.ID
			targets := mention.ExtractTargetURIs(m.Content)
			if len(targets) == 0 {
				continue
			}
			at := sqltype.NormalizeTime(m.Time)
			for _, t := range targets {
				refs = append(refs, model.ContentRef{
					Kind:      model.ContentRefKindChat,
					SourceID:  m.SessionID,
					ItemID:    m.ID,
					TargetURI: t,
					At:        at,
				})
			}
		}
		if len(refs) > 0 {
			if err := s.handle.Write().WithContext(ctx).
				Clauses(clause.OnConflict{DoNothing: true}).
				CreateInBatches(refs, 200).Error; err != nil {
				return err
			}
		}
		if len(msgs) < batchSize {
			break
		}
	}
	return s.markMigrationDone(ctx, settingChatContentRefsV1)
}

// ReconcileRunContentRefs idempotently backfills content_refs(kind='run') from all live Runs across
// workflow.db.runs and unrecorded run_assignments (matching execution.Service.Run liveness semantics),
// then removes orphan content_refs rows whose Run is no longer alive.
// If reading either store fails, reconciliation aborts with an error without deleting any existing refs.
func (s *Store) ReconcileRunContentRefs(ctx context.Context, runStore *workflowdb.Store) error {
	if runStore == nil {
		return nil
	}
	alive := make(map[string]struct{})
	const batchSize = 200
	var lastRunID base.RunID
	for {
		runs, err := runStore.RunsWithConfigBatch(ctx, lastRunID, batchSize)
		if err != nil {
			return err
		}
		if len(runs) == 0 {
			break
		}
		var refs []model.ContentRef
		for _, r := range runs {
			lastRunID = r.ID
			alive[string(r.ID)] = struct{}{}
			if r.Config.IsSQLNull() {
				continue
			}
			cfg, decErr := r.Config.Decode[model.RunConfig]()
			if decErr != nil {
				xlog.WithError(zerolog.Ctx(ctx).Warn(), decErr).Str("runID", string(r.ID)).Msg("Skipping malformed run config during content_refs reconciliation")
				continue
			}
			at := r.StartedAt
			if at.IsZero() {
				at = r.FinishedAt
			}
			if at.IsZero() {
				at = time.Now()
			}
			normAt := sqltype.NormalizeTime(at)
			for _, target := range ExtractRunConfigTargetURIs(cfg) {
				refs = append(refs, model.ContentRef{
					Kind:      model.ContentRefKindRun,
					SourceID:  string(r.ID),
					ItemID:    "",
					TargetURI: target,
					At:        normAt,
				})
			}
		}
		if len(refs) > 0 {
			if err := s.handle.Write().WithContext(ctx).
				Clauses(clause.OnConflict{DoNothing: true}).
				CreateInBatches(refs, 200).Error; err != nil {
				return err
			}
		}
		if len(runs) < batchSize {
			break
		}
	}

	var lastAsgnID base.RunID
	for {
		asgns, err := s.UnrecordedAssignmentsWithConfigBatch(ctx, lastAsgnID, batchSize)
		if err != nil {
			return err
		}
		if len(asgns) == 0 {
			break
		}
		var refs []model.ContentRef
		for _, a := range asgns {
			lastAsgnID = a.ID
			if _, seen := alive[string(a.ID)]; seen {
				continue
			}
			alive[string(a.ID)] = struct{}{}
			if a.Config.IsSQLNull() {
				continue
			}
			cfg, decErr := a.Config.Decode[model.RunConfig]()
			if decErr != nil {
				xlog.WithError(zerolog.Ctx(ctx).Warn(), decErr).Str("runID", string(a.ID)).Msg("Skipping malformed unrecorded assignment config during content_refs reconciliation")
				continue
			}
			at := a.AdmittedAt
			if at.IsZero() {
				at = time.Now()
			}
			normAt := sqltype.NormalizeTime(at)
			for _, target := range ExtractRunConfigTargetURIs(cfg) {
				refs = append(refs, model.ContentRef{
					Kind:      model.ContentRefKindRun,
					SourceID:  string(a.ID),
					ItemID:    "",
					TargetURI: target,
					At:        normAt,
				})
			}
		}
		if len(refs) > 0 {
			if err := s.handle.Write().WithContext(ctx).
				Clauses(clause.OnConflict{DoNothing: true}).
				CreateInBatches(refs, 200).Error; err != nil {
				return err
			}
		}
		if len(asgns) < batchSize {
			break
		}
	}

	const orphanBatch = 500
	var lastSourceID string
	for {
		q := s.handle.Read().WithContext(ctx).
			Model(&model.ContentRef{}).
			Distinct("source_id").
			Where("kind = ?", model.ContentRefKindRun).
			Order("source_id ASC").
			Limit(orphanBatch)
		if lastSourceID != "" {
			q = q.Where("source_id > ?", lastSourceID)
		}
		var sourceIDs []string
		if err := q.Pluck("source_id", &sourceIDs).Error; err != nil {
			return err
		}
		if len(sourceIDs) == 0 {
			break
		}
		lastSourceID = sourceIDs[len(sourceIDs)-1]
		var dead []string
		for _, sid := range sourceIDs {
			if _, ok := alive[sid]; !ok {
				dead = append(dead, sid)
			}
		}
		if len(dead) > 0 {
			if err := s.handle.Write().WithContext(ctx).
				Where("kind = ? AND source_id IN ?", model.ContentRefKindRun, dead).
				Delete(&model.ContentRef{}).Error; err != nil {
				return err
			}
		}
		if len(sourceIDs) < orphanBatch {
			break
		}
	}
	return nil
}
