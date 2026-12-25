package db

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"time"

	"gorm.io/gorm"

	"github.com/vibeidle/morning/internal/agent/model"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// ClaimDeferredDispatchInput carries validated approval parameters for the pending -> dispatching CAS in workflow.db.
type ClaimDeferredDispatchInput struct {
	EntryID              base.AgentEntryID
	Principal            string
	DecidedBy            string
	RequestID            string
	PayloadDigest        string
	DecisionMode         string
	CallID               base.ToolCallID
	LiveDescriptorDigest string
}

// RejectDeferredApprovalInput carries validated rejection parameters for a pending tool_approval Deferred entry.
type RejectDeferredApprovalInput struct {
	EntryID       base.AgentEntryID
	Principal     string
	DecidedBy     string
	RequestID     string
	PayloadDigest string
	Result        jsontext.Value
}

// Pending returns the host-confirmed pending tool, or NotFound.
func (s *Store) Pending(ctx context.Context, id base.AgentSessionID) (model.Entry, error) {
	row, err := gorm.G[model.Entry](s.handle.Read()).Where("session_id = ? AND status = ? AND deferred IS NOT NULL", id, model.DeferredStatePending).First(ctx)
	return row, lookup(err)
}

// Blocking returns the active deferred tool in either pending or dispatching state, or NotFound.
func (s *Store) Blocking(ctx context.Context, id base.AgentSessionID) (model.Entry, error) {
	row, err := gorm.G[model.Entry](s.handle.Read()).Where("session_id = ? AND deferred IS NOT NULL AND status IN ?", id, []string{model.DeferredStatePending, model.DeferredStateDispatching}).Order("id ASC").First(ctx)
	return row, lookup(err)
}

// ActiveDeferredAll returns all pending or dispatching deferred entries across sessions.
func (s *Store) ActiveDeferredAll(ctx context.Context) ([]model.Entry, error) {
	return gorm.G[model.Entry](s.handle.Read()).Where("deferred IS NOT NULL AND status IN ?", []string{model.DeferredStatePending, model.DeferredStateDispatching}).Order("created_at DESC, id DESC").Find(ctx)
}

// DispatchingDeferredAll returns all deferred entries currently stuck in dispatching state for startup recovery.
func (s *Store) DispatchingDeferredAll(ctx context.Context) ([]model.Entry, error) {
	return gorm.G[model.Entry](s.handle.Read()).Where("deferred IS NOT NULL AND status = ?", model.DeferredStateDispatching).Order("id ASC").Find(ctx)
}

// SessionGrants returns answered deferred entries in a session (backed by idx_entries_session_grants)
// for authoritative same-DB session-level tool approval checks.
func (s *Store) SessionGrants(ctx context.Context, id base.AgentSessionID) ([]model.Entry, error) {
	return gorm.G[model.Entry](s.handle.Read()).Where("session_id = ? AND deferred IS NOT NULL AND status = ?", id, model.DeferredStateAnswered).Order("id ASC").Find(ctx)
}

// Questions returns deferred calls in durable conversation order.
func (s *Store) Questions(ctx context.Context, id base.AgentSessionID) ([]model.Entry, error) {
	return gorm.G[model.Entry](s.handle.Read()).Where("session_id = ? AND deferred IS NOT NULL", id).Order("seq").Find(ctx)
}

// SettleDeferred commits the only result and reserves one resume input atomically.
// A write locks the entry before the state check on both SQLite and PostgreSQL.
// Repeated terminal submissions return the existing receipt without creating work.
func (s *Store) SettleDeferred(ctx context.Context, id base.AgentEntryID, principal, state string, result jsontext.Value) (model.Entry, bool, error) {
	var row model.Entry
	won := false
	err := s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := changed(tx.Model(&model.Entry{}).Where("id = ? AND deferred IS NOT NULL", id).UpdateColumn("status", gorm.Expr("status"))); err != nil {
			return err
		}
		if err := tx.First(&row, "id = ?", id).Error; err != nil {
			return err
		}
		d, err := row.Deferred.Decode[model.Deferred]()
		if err != nil {
			return err
		}
		if principal != "" && principal != d.Principal {
			return errors.ErrPermissionDenied
		}
		if d.State != model.DeferredStatePending {
			return nil
		}
		switch state {
		case model.DeferredStateAnswered, model.DeferredStateCanceled, model.DeferredStateSuperseded, model.DeferredStateExpired:
		default:
			return errors.ErrInvalidArgument
		}
		d.State, d.Result = state, result
		data, err := json.Marshal([]llm.Message{llm.ToolMessage(d.Call, string(result), nil)})
		if err != nil {
			return err
		}
		content := NewContent(row.SessionID, "json", data)
		if err := tx.Create(&content).Error; err != nil {
			return err
		}
		row.Status, row.ContentID, row.ModelContentID = state, content.ID, ""
		row.FinishedAt = sqltype.NormalizeTime(time.Now())
		if state == model.DeferredStateAnswered {
			if err := reserveResumeEntryTx(tx, &row, &d); err != nil {
				return err
			}
		}
		row.Deferred, err = sqltype.EncodeJSON(d)
		if err != nil {
			return err
		}
		if err := tx.Model(&model.Entry{}).Where("id = ?", row.ID).Updates(map[string]any{"status": row.Status, "content_id": row.ContentID, "model_content_id": "", "finished_at": row.FinishedAt, "deferred": row.Deferred}).Error; err != nil {
			return err
		}
		won = true
		return nil
	})
	return row, won, err
}

func reserveResumeEntryTx(tx *gorm.DB, row *model.Entry, d *model.Deferred) error {
	d.ResumeEntryID = base.NewAgentEntryID()
	if err := changed(tx.Model(&model.Session{}).Where("id = ?", row.SessionID).UpdateColumn("last_seq", gorm.Expr("last_seq + 1"))); err != nil {
		return err
	}
	var session model.Session
	if err := tx.First(&session, "id = ?", row.SessionID).Error; err != nil {
		return err
	}
	resume := model.Entry{
		ID:           d.ResumeEntryID,
		SessionID:    row.SessionID,
		InputEntryID: d.ResumeEntryID,
		Seq:          session.LastSeq,
		Kind:         "message",
		Role:         "user",
		Source:       "resume",
		Status:       "ready",
		CreatedAt:    row.FinishedAt,
	}
	return tx.Create(&resume).Error
}

func checkDeferredIdempotency(d model.Deferred, decidedBy, requestID, payloadDigest string) (bool, error) {
	if requestID == "" || d.DecisionRequestID == "" {
		return false, nil
	}
	if d.DecidedBy == decidedBy && d.DecisionRequestID == requestID {
		if d.DecisionPayloadDigest == payloadDigest {
			return true, nil
		}
		return false, errors.ErrConflict.New("Approval requestID was already used with a different payload")
	}
	return false, nil
}

// ClaimDeferredDispatch atomically transitions a pending tool_approval entry to dispatching,
// persisting call_id, decision_mode, decided_by, and tool/account fingerprints in the same workflow.db transaction.
func (s *Store) ClaimDeferredDispatch(ctx context.Context, in ClaimDeferredDispatchInput) (model.Entry, bool, error) {
	var row model.Entry
	won := false
	err := s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := changed(tx.Model(&model.Entry{}).Where("id = ? AND deferred IS NOT NULL", in.EntryID).UpdateColumn("status", gorm.Expr("status"))); err != nil {
			return err
		}
		if err := tx.First(&row, "id = ?", in.EntryID).Error; err != nil {
			return err
		}
		d, err := row.Deferred.Decode[model.Deferred]()
		if err != nil {
			return err
		}
		if !d.IsToolApproval() {
			return errors.ErrNotFound
		}
		if in.Principal != "" && in.Principal != d.Principal {
			return errors.ErrPermissionDenied
		}
		if replay, err := checkDeferredIdempotency(d, in.DecidedBy, in.RequestID, in.PayloadDigest); err != nil {
			return err
		} else if replay {
			return nil
		}
		if d.State != model.DeferredStatePending {
			return errors.ErrConflict.New("Tool approval is already " + d.State)
		}
		if in.LiveDescriptorDigest != "" && d.DescriptorDigest != "" && d.DescriptorDigest != in.LiveDescriptorDigest {
			return errors.ErrConflict.New("Tool declaration or channel account changed since approval was requested")
		}
		callID := in.CallID
		if callID == "" {
			callID = base.NewToolCallID()
		}
		d.State = model.DeferredStateDispatching
		d.CallID = callID
		d.DecisionMode = in.DecisionMode
		d.DecidedBy = in.DecidedBy
		d.DecisionRequestID = in.RequestID
		d.DecisionPayloadDigest = in.PayloadDigest
		raw, err := sqltype.EncodeJSON(d)
		if err != nil {
			return err
		}
		res := tx.Model(&model.Entry{}).
			Where("id = ? AND status = ?", row.ID, model.DeferredStatePending).
			Updates(map[string]any{"status": model.DeferredStateDispatching, "deferred": raw})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return errors.ErrConflict.New("Tool approval state changed concurrently")
		}
		row.Status = model.DeferredStateDispatching
		row.Deferred = raw
		won = true
		return nil
	})
	return row, won, err
}

// RejectDeferredApproval atomically rejects a pending tool_approval entry, persists the idempotency receipt,
// and reserves a single ready resume entry so the model is notified of the rejection.
func (s *Store) RejectDeferredApproval(ctx context.Context, in RejectDeferredApprovalInput) (model.Entry, bool, error) {
	var row model.Entry
	won := false
	err := s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := changed(tx.Model(&model.Entry{}).Where("id = ? AND deferred IS NOT NULL", in.EntryID).UpdateColumn("status", gorm.Expr("status"))); err != nil {
			return err
		}
		if err := tx.First(&row, "id = ?", in.EntryID).Error; err != nil {
			return err
		}
		d, err := row.Deferred.Decode[model.Deferred]()
		if err != nil {
			return err
		}
		if !d.IsToolApproval() {
			return errors.ErrNotFound
		}
		if in.Principal != "" && in.Principal != d.Principal {
			return errors.ErrPermissionDenied
		}
		if replay, err := checkDeferredIdempotency(d, in.DecidedBy, in.RequestID, in.PayloadDigest); err != nil {
			return err
		} else if replay {
			return nil
		}
		if d.State != model.DeferredStatePending {
			return errors.ErrConflict.New("Tool approval is already " + d.State)
		}
		d.State = model.DeferredStateAnswered
		d.DecisionMode = model.DeferredDecisionReject
		d.DecidedBy = in.DecidedBy
		d.DecisionRequestID = in.RequestID
		d.DecisionPayloadDigest = in.PayloadDigest
		d.Result = in.Result
		data, err := json.Marshal([]llm.Message{llm.ToolMessage(d.Call, string(in.Result), nil)})
		if err != nil {
			return err
		}
		content := NewContent(row.SessionID, "json", data)
		if err := tx.Create(&content).Error; err != nil {
			return err
		}
		row.Status, row.ContentID, row.ModelContentID = model.DeferredStateAnswered, content.ID, ""
		row.FinishedAt = sqltype.NormalizeTime(time.Now())
		if err := reserveResumeEntryTx(tx, &row, &d); err != nil {
			return err
		}
		row.Deferred, err = sqltype.EncodeJSON(d)
		if err != nil {
			return err
		}
		res := tx.Model(&model.Entry{}).
			Where("id = ? AND status = ?", row.ID, model.DeferredStatePending).
			Updates(map[string]any{"status": row.Status, "content_id": row.ContentID, "model_content_id": "", "finished_at": row.FinishedAt, "deferred": row.Deferred})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return errors.ErrConflict.New("Tool approval state changed concurrently")
		}
		won = true
		return nil
	})
	return row, won, err
}

// SettleDispatched completes a dispatching tool_approval entry matching callID, writing its tool result.
// When cancel_requested is true, the result is persisted without reserving a ready resume entry.
func (s *Store) SettleDispatched(ctx context.Context, id base.AgentEntryID, callID base.ToolCallID, result jsontext.Value) (model.Entry, bool, error) {
	var row model.Entry
	won := false
	err := s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := changed(tx.Model(&model.Entry{}).Where("id = ? AND deferred IS NOT NULL", id).UpdateColumn("status", gorm.Expr("status"))); err != nil {
			return err
		}
		if err := tx.First(&row, "id = ?", id).Error; err != nil {
			return err
		}
		d, err := row.Deferred.Decode[model.Deferred]()
		if err != nil {
			return err
		}
		if d.State != model.DeferredStateDispatching || d.CallID != callID {
			return nil
		}
		d.State = model.DeferredStateAnswered
		d.Result = result
		data, err := json.Marshal([]llm.Message{llm.ToolMessage(d.Call, string(result), nil)})
		if err != nil {
			return err
		}
		content := NewContent(row.SessionID, "json", data)
		if err := tx.Create(&content).Error; err != nil {
			return err
		}
		row.Status, row.ContentID, row.ModelContentID = model.DeferredStateAnswered, content.ID, ""
		row.FinishedAt = sqltype.NormalizeTime(time.Now())
		if !d.CancelRequested && !row.CancelRequested {
			if err := reserveResumeEntryTx(tx, &row, &d); err != nil {
				return err
			}
		}
		row.Deferred, err = sqltype.EncodeJSON(d)
		if err != nil {
			return err
		}
		res := tx.Model(&model.Entry{}).
			Where("id = ? AND status = ?", row.ID, model.DeferredStateDispatching).
			Updates(map[string]any{"status": row.Status, "content_id": row.ContentID, "model_content_id": "", "finished_at": row.FinishedAt, "deferred": row.Deferred})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 1 {
			won = true
		}
		return nil
	})
	return row, won, err
}

// RequestCancelDispatching marks an in-flight dispatching deferred entry cancel_requested=true so that
// once execution completes, SettleDispatched records its outcome without auto-resuming the session.
func (s *Store) RequestCancelDispatching(ctx context.Context, id base.AgentEntryID, principal string) (model.Entry, bool, error) {
	var row model.Entry
	marked := false
	err := s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := changed(tx.Model(&model.Entry{}).Where("id = ? AND deferred IS NOT NULL", id).UpdateColumn("status", gorm.Expr("status"))); err != nil {
			return err
		}
		if err := tx.First(&row, "id = ?", id).Error; err != nil {
			return err
		}
		d, err := row.Deferred.Decode[model.Deferred]()
		if err != nil {
			return err
		}
		if principal != "" && principal != d.Principal {
			return errors.ErrPermissionDenied
		}
		if d.State != model.DeferredStateDispatching {
			return nil
		}
		d.CancelRequested = true
		row.CancelRequested = true
		raw, err := sqltype.EncodeJSON(d)
		if err != nil {
			return err
		}
		if err := tx.Model(&model.Entry{}).Where("id = ? AND status = ?", row.ID, model.DeferredStateDispatching).Updates(map[string]any{
			"cancel_requested": true,
			"deferred":         raw,
		}).Error; err != nil {
			return err
		}
		row.Deferred = raw
		marked = true
		return nil
	})
	return row, marked, err
}

// ClaimResume fills a reserved input once; a failed transaction leaves it ready.
func (s *Store) ClaimResume(ctx context.Context, row *model.Entry, contentID base.TraceContentID, data []byte) error {
	return s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		content := NewContent(row.SessionID, "json", data)
		content.ID = contentID
		if err := tx.Create(&content).Error; err != nil {
			return err
		}
		result := tx.Model(&model.Entry{}).Where("id = ? AND session_id = ? AND source = ? AND status = ?", row.ID, row.SessionID, "resume", "ready").Updates(map[string]any{"status": row.Status, "content_id": contentID, "execution": row.Execution})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return errors.ErrConflict.New("Resume input has already been admitted")
		}
		if err := releaseNotifications(tx, *row); err != nil {
			return err
		}
		return tx.First(row, "id = ?", row.ID).Error
	})
}

// DeferTool atomically pauses the tool and holds notifications accepted during the model call.
func (s *Store) DeferTool(ctx context.Context, row model.Entry, ids []base.AgentEntryID, input *model.Entry) error {
	return s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := changed(tx.Model(&model.Entry{}).Where("id = ? AND status = ?", row.ID, "running").Updates(map[string]any{"status": "pending", "deferred": row.Deferred})); err != nil {
			return err
		}
		if len(ids) > 0 {
			if err := tx.Model(&model.Entry{}).Where("id IN ? AND status = ?", ids, "unconsumed").Updates(map[string]any{"status": "held", "error": ""}).Error; err != nil {
				return err
			}
		}
		if input != nil {
			return saveCheckpoint(tx, *input)
		}
		return nil
	})
}

// releaseNotifications orders held input immediately before the newly admitted input.
func releaseNotifications(tx *gorm.DB, row model.Entry) error {
	return tx.Model(&model.Entry{}).Where("session_id = ? AND status = ?", row.SessionID, "held").Updates(map[string]any{"status": "", "consumed_by": row.ID}).Error
}

func (s *Store) ReleasedNotifications(ctx context.Context, session base.AgentSessionID, input base.AgentEntryID) ([]model.Entry, error) {
	return gorm.G[model.Entry](s.handle.Read()).Where("session_id = ? AND consumed_by = ? AND source = ? AND host_message_id <> ''", session, input, "notification").Order("seq").Find(ctx)
}

// HasHostInput prevents a saved notification from also entering as recent source material.
func (s *Store) HasHostInput(ctx context.Context, id base.AgentSessionID, messageID string) (bool, error) {
	entry, err := s.HostInput(ctx, id, messageID)
	return entry.ID != "", err
}

func (s *Store) HostInput(ctx context.Context, id base.AgentSessionID, messageID string) (model.Entry, error) {
	var row model.Entry
	err := s.handle.Read().WithContext(ctx).Where("session_id = ? AND host_message_id = ? AND status <> ?", id, messageID, "abandoned").Order("seq DESC").Limit(1).Find(&row).Error
	return row, err
}

// FindSession reads an existing host binding without creating a context.
func (s *Store) FindSession(ctx context.Context, scope, key string) (model.Session, error) {
	row, err := gorm.G[model.Session](s.handle.Read()).Where("scope = ? AND session_key = ?", scope, key).First(ctx)
	return row, lookup(err)
}

// ConsumeDeferred marks complete exchanges included in the next model request.
func (s *Store) ConsumeDeferred(ctx context.Context, sessionID base.AgentSessionID, consumer base.AgentEntryID) error {
	return s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error { return consumeDeferred(tx, sessionID, consumer) })
}

func consumeDeferred(tx *gorm.DB, sessionID base.AgentSessionID, consumer base.AgentEntryID) error {
	var rows []model.Entry
	if err := tx.Where("session_id = ? AND deferred IS NOT NULL AND status NOT IN ? AND (consumed_by IS NULL OR consumed_by = '')", sessionID, []string{model.DeferredStatePending, model.DeferredStateDispatching}).Find(&rows).Error; err != nil {
		return err
	}
	for _, row := range rows {
		d, err := row.Deferred.Decode[model.Deferred]()
		if err != nil {
			return err
		}
		d.ResumeError = ""
		raw, err := sqltype.EncodeJSON(d)
		if err != nil {
			return err
		}
		if err := tx.Model(&model.Entry{}).Where("id = ?", row.ID).Updates(map[string]any{"consumed_by": consumer, "deferred": raw}).Error; err != nil {
			return err
		}
	}
	return nil
}
