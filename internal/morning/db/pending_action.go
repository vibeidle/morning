package db

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	stderrors "errors"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// PendingActionDecisionTxInput carries validated decision parameters for lock-internal CAS transitions.
type PendingActionDecisionTxInput struct {
	ID                   base.PendingActionID
	DecidedBy            string
	RequestID            string
	PayloadDigest        string
	RejectReason         string
	EditedArgs           sqltype.JSON
	LiveDescriptorDigest string
	CallID               base.ToolCallID
	Now                  time.Time
}

// PendingActionClaimResult reports the outcome of Transaction 1 when approving an action.
type PendingActionClaimResult struct {
	Action  model.PendingAction
	Won     bool
	Expired bool
}

// PendingActionResolveTxInput carries validated resolution parameters for an uncertain action.
type PendingActionResolveTxInput struct {
	ID            base.PendingActionID
	Action        string
	DecidedBy     string
	RequestID     string
	PayloadDigest string
	Note          string
	Now           time.Time
}

// EnqueuePendingAction inserts a new pending action or returns the existing active row on (run_id, tool_id, args_digest)
// dedup across pending/dispatching/uncertain. When BotID is non-empty, it acquires bots FOR SHARE first (matching DisableBot's
// lock order) and verifies enabled == true && stop_epoch == row.BotStopEpoch inside the write transaction.
func (s *Store) EnqueuePendingAction(ctx context.Context, row *model.PendingAction) (model.PendingAction, bool, error) {
	return s.EnqueuePendingActionWithSecret(ctx, row, "")
}

// EnqueuePendingActionWithSecret atomically persists an isolated approval secret payload in the same transaction
// when a new pending action row is created.
func (s *Store) EnqueuePendingActionWithSecret(ctx context.Context, row *model.PendingAction, secretPayloadJSON string) (model.PendingAction, bool, error) {
	now := sqltype.NormalizeTime(row.CreatedAt)
	if now.IsZero() {
		now = sqltype.NormalizeTime(time.Now())
	}
	if row.ID == "" {
		row.ID = base.NewPendingActionID()
	}
	if row.State == "" {
		row.State = model.PendingActionStatePending
	}
	if row.ArgsJSON.IsSQLNull() || len(row.ArgsJSON.Bytes()) == 0 {
		row.ArgsJSON, _ = sqltype.ParseJSON([]byte(`{}`))
	}
	row.CreatedAt = now
	row.UpdatedAt = now
	if row.ExpiresAt == nil {
		exp := sqltype.NormalizeTime(now.Add(model.DefaultPendingActionTTL))
		row.ExpiresAt = &exp
	} else {
		exp := sqltype.NormalizeTime(*row.ExpiresAt)
		row.ExpiresAt = &exp
	}

	var saved model.PendingAction
	created := false
	err := s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if row.BotID != "" {
			if err := verifyBotActiveTx(tx, row.BotID, row.BotStopEpoch); err != nil {
				return err
			}
		}
		if row.AutomationID != "" && row.BotID != "" {
			var auto model.Automation
			aErr := tx.Select("id", "bot_id").First(&auto, "id = ?", row.AutomationID).Error
			if aErr != nil && !stderrors.Is(aErr, gorm.ErrRecordNotFound) {
				return aErr
			}
			if aErr == nil && auto.BotID != row.BotID {
				return errors.ErrConflict.New("Automation bot binding changed")
			}
		}
		res := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(row)
		if res.Error != nil && database.Classify(res.Error) != database.Unique {
			return res.Error
		}
		if res.Error == nil && res.RowsAffected == 1 {
			if row.SecretRef != "" && secretPayloadJSON != "" {
				if err := putApprovalSecretTx(tx, row.SecretRef, secretPayloadJSON, now); err != nil {
					return err
				}
			}
			saved = *row
			created = true
			return nil
		}
		var existing model.PendingAction
		err := tx.
			Where("run_id = ? AND tool_id = ? AND args_digest = ? AND state IN ?",
				row.RunID, row.ToolID, row.ArgsDigest,
				[]string{model.PendingActionStatePending, model.PendingActionStateDispatching, model.PendingActionStateUncertain},
			).
			Order("created_at DESC, id DESC").
			First(&existing).Error
		if err != nil {
			return lookupError(err)
		}
		saved = existing
		return nil
	})
	return saved, created, err
}

// PendingAction loads a single pending action by ID.
func (s *Store) PendingAction(ctx context.Context, id base.PendingActionID) (model.PendingAction, error) {
	var row model.PendingAction
	err := s.readDB(ctx).Where("id = ?", id).First(&row).Error
	return row, lookupError(err)
}

// ListPendingActions reads pending actions matching states (optional) and botID (optional), newest first.
func (s *Store) ListPendingActions(ctx context.Context, states []string, botID string, limit int) ([]model.PendingAction, error) {
	q := s.handle.Read().WithContext(ctx).Model(&model.PendingAction{})
	if len(states) > 0 {
		q = q.Where("state IN ?", states)
	}
	if botID != "" {
		q = q.Where("bot_id = ?", botID)
	}
	if limit > 0 {
		q = q.Limit(limit)
	}
	rows := []model.PendingAction{}
	err := q.Order("created_at DESC, id DESC").Find(&rows).Error
	return rows, err
}

// PendingActionsForRun reads all pending actions created by a Run, newest first.
func (s *Store) PendingActionsForRun(ctx context.Context, runID base.RunID) ([]model.PendingAction, error) {
	rows := []model.PendingAction{}
	err := s.handle.Read().WithContext(ctx).
		Where("run_id = ?", runID).
		Order("created_at DESC, id DESC").
		Find(&rows).Error
	return rows, err
}

func checkPendingActionIdempotency(row model.PendingAction, decidedBy, requestID, payloadDigest string) (replay bool, err error) {
	if requestID == "" || row.DecisionRequestID == "" {
		return false, nil
	}
	if row.DecidedBy == decidedBy && row.DecisionRequestID == requestID {
		if row.DecisionPayloadDigest == payloadDigest {
			return true, nil
		}
		return false, errors.ErrConflict.New("Decision requestID was already used with a different payload")
	}
	return false, nil
}

func checkPendingActionResolveIdempotency(row model.PendingAction, resolvedBy, requestID, payloadDigest string) (replay bool, err error) {
	if requestID == "" || row.ResolveRequestID == "" {
		return false, nil
	}
	if row.ResolvedBy == resolvedBy && row.ResolveRequestID == requestID {
		if row.ResolvePayloadDigest == payloadDigest {
			return true, nil
		}
		return false, errors.ErrConflict.New("Resolve requestID was already used with a different payload")
	}
	return false, nil
}

type lockedBotState struct {
	id        base.BotID
	found     bool
	enabled   bool
	stopEpoch int64
}

var errRetryBotLockOrder = stderrors.New("retry pending action transaction with bot lock first")

// withPendingActionLockOrder locks bots (FOR SHARE) BEFORE pending_actions (FOR UPDATE), matching DisableBot's
// strict lock order (bots -> pending_actions) so PostgreSQL 18 never hits SQLSTATE 40P01 deadlocks.
func (s *Store) withPendingActionLockOrder(
	ctx context.Context,
	actionID base.PendingActionID,
	fn func(tx *gorm.DB, row model.PendingAction, botState *lockedBotState) error,
) error {
	var hint struct {
		BotID base.BotID `gorm:"column:bot_id"`
	}
	_ = s.handle.Read().WithContext(ctx).Model(&model.PendingAction{}).Select("bot_id").Where("id = ?", actionID).First(&hint).Error
	hintBotID := hint.BotID

	for range 3 {
		var observedBotID base.BotID
		err := s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			var botState *lockedBotState
			if hintBotID != "" {
				var bot model.Bot
				bErr := tx.Select("id", "enabled", "suspended", "stop_epoch").Clauses(clause.Locking{Strength: "SHARE"}).First(&bot, "id = ?", hintBotID).Error
				if bErr != nil && !stderrors.Is(bErr, gorm.ErrRecordNotFound) {
					return bErr
				}
				botState = &lockedBotState{
					id:        hintBotID,
					found:     bErr == nil,
					enabled:   bot.Enabled && !bot.Suspended,
					stopEpoch: bot.StopEpoch,
				}
			}
			var row model.PendingAction
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&row, "id = ?", actionID).Error; err != nil {
				return lookupError(err)
			}
			if row.BotID != hintBotID {
				observedBotID = row.BotID
				return errRetryBotLockOrder
			}
			return fn(tx, row, botState)
		})
		if stderrors.Is(err, errRetryBotLockOrder) {
			hintBotID = observedBotID
			continue
		}
		return err
	}
	return errors.ErrConflict.New("Pending action bot binding changed concurrently")
}

func validatePendingActionApprovalTx(tx *gorm.DB, row model.PendingAction, liveDescriptorDigest string, botState *lockedBotState) error {
	if row.AutomationID != "" {
		var auto model.Automation
		err := tx.Select("id", "bot_id").First(&auto, "id = ?", row.AutomationID).Error
		if err != nil && !stderrors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		if err == nil && auto.BotID != row.BotID {
			return errors.ErrConflict.New("Automation bot binding changed since action was created")
		}
	}
	if row.BotID != "" {
		if botState != nil && botState.id == row.BotID {
			if !botState.found {
				return errors.ErrConflict.New("Bot is unavailable")
			}
			if !botState.enabled || botState.stopEpoch != row.BotStopEpoch {
				return errors.ErrConflict.New("Bot is disabled or stopped")
			}
		} else if err := verifyBotActiveTx(tx, row.BotID, row.BotStopEpoch); err != nil {
			return err
		}
	}
	if liveDescriptorDigest != "" && row.DescriptorDigest != liveDescriptorDigest {
		return errors.ErrConflict.New("Tool declaration or channel account changed since action was requested")
	}
	return nil
}

// RejectPendingAction atomically transitions a pending action to rejected under an exclusive row lock.
func (s *Store) RejectPendingAction(ctx context.Context, in PendingActionDecisionTxInput) (model.PendingAction, bool, error) {
	now := sqltype.NormalizeTime(in.Now)
	if now.IsZero() {
		now = sqltype.NormalizeTime(time.Now())
	}
	var out model.PendingAction
	won := false
	err := s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var row model.PendingAction
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&row, "id = ?", in.ID).Error; err != nil {
			return lookupError(err)
		}
		if replay, err := checkPendingActionIdempotency(row, in.DecidedBy, in.RequestID, in.PayloadDigest); err != nil {
			return err
		} else if replay {
			out = row
			return nil
		}
		if row.State != model.PendingActionStatePending {
			return errors.ErrConflict.New("Pending action is already " + row.State)
		}
		res := tx.Model(&model.PendingAction{}).
			Where("id = ? AND state = ?", in.ID, model.PendingActionStatePending).
			Updates(map[string]any{
				"state":                   model.PendingActionStateRejected,
				"decided_by":              in.DecidedBy,
				"decision_request_id":     in.RequestID,
				"decision_payload_digest": in.PayloadDigest,
				"reject_reason":           in.RejectReason,
				"updated_at":              now,
			})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return errors.ErrConflict.New("Pending action state changed concurrently")
		}
		if row.SecretRef != "" {
			if err := deleteApprovalSecretTx(tx, row.SecretRef); err != nil {
				return err
			}
		}
		won = true
		return lookupError(tx.First(&out, "id = ?", in.ID).Error)
	})
	return out, won, err
}

// ApprovePendingActionClaim executes Transaction 1 of the two-phase CAS approval:
// verifies idempotency, expiration, Bot/Automation binding, and descriptor digest under an exclusive row lock,
// then pre-allocates call_id and moves state from pending to dispatching.
func (s *Store) ApprovePendingActionClaim(ctx context.Context, in PendingActionDecisionTxInput) (PendingActionClaimResult, error) {
	now := sqltype.NormalizeTime(in.Now)
	if now.IsZero() {
		now = sqltype.NormalizeTime(time.Now())
	}
	var res PendingActionClaimResult
	err := s.withPendingActionLockOrder(ctx, in.ID, func(tx *gorm.DB, row model.PendingAction, botState *lockedBotState) error {
		if replay, err := checkPendingActionIdempotency(row, in.DecidedBy, in.RequestID, in.PayloadDigest); err != nil {
			return err
		} else if replay {
			res.Action = row
			return nil
		}
		if row.State != model.PendingActionStatePending {
			return errors.ErrConflict.New("Pending action is already " + row.State)
		}
		if row.ExpiresAt != nil && !now.Before(*row.ExpiresAt) {
			if err := tx.Model(&model.PendingAction{}).
				Where("id = ? AND state = ?", in.ID, model.PendingActionStatePending).
				Updates(map[string]any{
					"state":         model.PendingActionStateExpired,
					"error_message": "Pending action expired before approval",
					"updated_at":    now,
				}).Error; err != nil {
				return err
			}
			if row.SecretRef != "" {
				if err := deleteApprovalSecretTx(tx, row.SecretRef); err != nil {
					return err
				}
			}
			if err := tx.First(&res.Action, "id = ?", in.ID).Error; err != nil {
				return lookupError(err)
			}
			res.Expired = true
			return nil
		}
		if err := validatePendingActionApprovalTx(tx, row, in.LiveDescriptorDigest, botState); err != nil {
			return err
		}
		callID := in.CallID
		if callID == "" {
			callID = base.NewToolCallID()
		}
		updates := map[string]any{
			"state":                   model.PendingActionStateDispatching,
			"call_id":                 callID,
			"decided_by":              in.DecidedBy,
			"decision_request_id":     in.RequestID,
			"decision_payload_digest": in.PayloadDigest,
			"updated_at":              now,
		}
		if !in.EditedArgs.IsSQLNull() {
			updates["edited_args_json"] = in.EditedArgs
		}
		upd := tx.Model(&model.PendingAction{}).
			Where("id = ? AND state = ?", in.ID, model.PendingActionStatePending).
			Updates(updates)
		if upd.Error != nil {
			return upd.Error
		}
		if upd.RowsAffected != 1 {
			return errors.ErrConflict.New("Pending action state changed concurrently")
		}
		res.Won = true
		return lookupError(tx.First(&res.Action, "id = ?", in.ID).Error)
	})
	return res, err
}

// ApprovePendingActionAtomic executes a built-in morning.db write tool in the exact same database transaction
// as the pending_actions state transition, achieving exactly-once commit semantics without external dispatch.
func (s *Store) ApprovePendingActionAtomic(
	ctx context.Context,
	in PendingActionDecisionTxInput,
	execInTx func(txCtx context.Context, row model.PendingAction, effectiveArgs jsontext.Value) (sqltype.JSON, error),
) (PendingActionClaimResult, error) {
	now := sqltype.NormalizeTime(in.Now)
	if now.IsZero() {
		now = sqltype.NormalizeTime(time.Now())
	}
	var res PendingActionClaimResult
	afterCommit := &txAfterCommit{}
	err := s.withPendingActionLockOrder(ctx, in.ID, func(tx *gorm.DB, row model.PendingAction, botState *lockedBotState) error {
		afterCommit.reset()
		if replay, err := checkPendingActionIdempotency(row, in.DecidedBy, in.RequestID, in.PayloadDigest); err != nil {
			return err
		} else if replay {
			res.Action = row
			return nil
		}
		if row.State != model.PendingActionStatePending {
			return errors.ErrConflict.New("Pending action is already " + row.State)
		}
		if row.ExpiresAt != nil && !now.Before(*row.ExpiresAt) {
			if err := tx.Model(&model.PendingAction{}).
				Where("id = ? AND state = ?", in.ID, model.PendingActionStatePending).
				Updates(map[string]any{
					"state":         model.PendingActionStateExpired,
					"error_message": "Pending action expired before approval",
					"updated_at":    now,
				}).Error; err != nil {
				return err
			}
			if row.SecretRef != "" {
				if err := deleteApprovalSecretTx(tx, row.SecretRef); err != nil {
					return err
				}
			}
			if err := tx.First(&res.Action, "id = ?", in.ID).Error; err != nil {
				return lookupError(err)
			}
			res.Expired = true
			return nil
		}
		if err := validatePendingActionApprovalTx(tx, row, in.LiveDescriptorDigest, botState); err != nil {
			return err
		}
		if !in.EditedArgs.IsSQLNull() {
			row.EditedArgsJSON = in.EditedArgs
		}
		effectiveArgs := row.EffectiveArgs()
		var resultJSON sqltype.JSON
		var execErr error
		_ = tx.Transaction(func(subTx *gorm.DB) error {
			subCtx := withAfterCommit(withTx(ctx, subTx), afterCommit)
			resultJSON, execErr = execInTx(subCtx, row, effectiveArgs)
			if execErr != nil {
				afterCommit.reset()
			}
			return execErr
		})
		updates := map[string]any{
			"decided_by":              in.DecidedBy,
			"decision_request_id":     in.RequestID,
			"decision_payload_digest": in.PayloadDigest,
			"updated_at":              now,
		}
		if !in.EditedArgs.IsSQLNull() {
			updates["edited_args_json"] = in.EditedArgs
		}
		if execErr != nil {
			updates["state"] = model.PendingActionStateFailedNoEffect
			updates["error_message"] = errors.Describe(execErr).Message
		} else {
			updates["state"] = model.PendingActionStateSucceeded
			updates["error_message"] = ""
			if !resultJSON.IsSQLNull() {
				updates["result_json"] = resultJSON
			}
		}
		upd := tx.Model(&model.PendingAction{}).
			Where("id = ? AND state = ?", in.ID, model.PendingActionStatePending).
			Updates(updates)
		if upd.Error != nil {
			return upd.Error
		}
		if upd.RowsAffected != 1 {
			return errors.ErrConflict.New("Pending action state changed concurrently")
		}
		if row.SecretRef != "" {
			if err := deleteApprovalSecretTx(tx, row.SecretRef); err != nil {
				return err
			}
		}
		res.Won = true
		return lookupError(tx.First(&res.Action, "id = ?", in.ID).Error)
	})
	if err == nil {
		afterCommit.flushInLock()
		afterCommit.flushPostUnlock(ctx)
	}
	return res, err
}

// CompleteDispatchedPendingAction executes Transaction 2 of two-phase CAS approval, matching both state='dispatching' and call_id.
func (s *Store) CompleteDispatchedPendingAction(
	ctx context.Context,
	id base.PendingActionID,
	callID base.ToolCallID,
	finalState string,
	resultJSON sqltype.JSON,
	errMsg string,
	now time.Time,
) (model.PendingAction, bool, error) {
	now = sqltype.NormalizeTime(now)
	if now.IsZero() {
		now = sqltype.NormalizeTime(time.Now())
	}
	var out model.PendingAction
	won := false
	err := s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		updates := map[string]any{
			"state":         finalState,
			"error_message": errMsg,
			"updated_at":    now,
		}
		if !resultJSON.IsSQLNull() {
			updates["result_json"] = resultJSON
		}
		res := tx.Model(&model.PendingAction{}).
			Where("id = ? AND state = ? AND call_id = ?", id, model.PendingActionStateDispatching, callID).
			Updates(updates)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 1 {
			won = true
		}
		if err := tx.First(&out, "id = ?", id).Error; err != nil {
			return lookupError(err)
		}
		if won && finalState != model.PendingActionStateUncertain && out.SecretRef != "" {
			if err := deleteApprovalSecretTx(tx, out.SecretRef); err != nil {
				return err
			}
		}
		return nil
	})
	return out, won, err
}

// RecoverToolCallResult converts a persisted succeeded tool_calls record into valid JSON,
// falling back to a structured truncation receipt when the 64KiB log was cut mid-JSON.
func RecoverToolCallResult(callID base.ToolCallID, tc model.ToolCall) (sqltype.JSON, jsontext.Value) {
	trimmed := strings.TrimSpace(tc.Result)
	if trimmed != "" && int64(len(tc.Result)) >= tc.ResultSize && jsontext.Value(trimmed).IsValid() {
		if parsed, err := sqltype.ParseJSON(jsontext.Value(trimmed)); err == nil {
			return parsed, jsontext.Value(parsed.Bytes())
		}
	}
	if trimmed == "" && tc.ResultSize == 0 {
		raw, _ := json.Marshal(map[string]any{
			"status":     "succeeded",
			"toolCallID": string(callID),
		})
		parsed, _ := sqltype.ParseJSON(raw)
		return parsed, jsontext.Value(parsed.Bytes())
	}
	fallback, _ := json.Marshal(map[string]any{
		"status":     "succeeded",
		"truncated":  true,
		"toolCallID": string(callID),
	})
	parsed, _ := sqltype.ParseJSON(fallback)
	return parsed, jsontext.Value(parsed.Bytes())
}

// RecoverDispatchingPendingActions reconciles pending_actions left in dispatching after process exit.
// Only a matching tool_calls row with status='succeeded' settles to succeeded (with 64KiB truncation fallback);
// all other cases (failed, missing, empty call_id) settle to uncertain without retrying.
func (s *Store) RecoverDispatchingPendingActions(ctx context.Context, now time.Time) (int, error) {
	now = sqltype.NormalizeTime(now)
	if now.IsZero() {
		now = sqltype.NormalizeTime(time.Now())
	}
	var rows []model.PendingAction
	if err := s.handle.Read().WithContext(ctx).
		Where("state = ?", model.PendingActionStateDispatching).
		Order("created_at ASC, id ASC").
		Find(&rows).Error; err != nil {
		return 0, err
	}
	repaired := 0
	for _, row := range rows {
		finalState := model.PendingActionStateUncertain
		var resultJSON sqltype.JSON
		errMsg := "Execution interrupted during restart; remote effect is unknown"
		if row.CallID != "" {
			tc, err := s.ToolCall(ctx, row.CallID)
			if err == nil && tc.Status == "succeeded" {
				finalState = model.PendingActionStateSucceeded
				resultJSON, _ = RecoverToolCallResult(row.CallID, tc)
				errMsg = ""
			} else if err != nil && !stderrors.Is(err, errors.ErrNotFound) {
				return repaired, err
			}
		}
		_, won, err := s.CompleteDispatchedPendingAction(ctx, row.ID, row.CallID, finalState, resultJSON, errMsg, now)
		if err != nil {
			return repaired, err
		}
		if won {
			repaired++
		}
	}
	return repaired, nil
}

// ResolvePendingAction resolves an uncertain pending action either by marking it resolved
// or by atomically transitioning it out of the uncertain unique index and recreating a fresh pending row.
// resolve_and_recreate acquires bots FOR SHARE before pending_actions FOR UPDATE (matching DisableBot's lock order)
// and rejects recreating a successor when the bound Bot is disabled or its stop_epoch has advanced.
func (s *Store) ResolvePendingAction(ctx context.Context, in PendingActionResolveTxInput) (model.PendingActionResolveResult, bool, error) {
	now := sqltype.NormalizeTime(in.Now)
	if now.IsZero() {
		now = sqltype.NormalizeTime(time.Now())
	}
	var out model.PendingActionResolveResult
	won := false
	switch in.Action {
	case model.PendingActionResolveMark:
		err := s.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			var row model.PendingAction
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&row, "id = ?", in.ID).Error; err != nil {
				return lookupError(err)
			}
			if replay, err := checkPendingActionResolveIdempotency(row, in.DecidedBy, in.RequestID, in.PayloadDigest); err != nil {
				return err
			} else if replay {
				out.Action = row
				return nil
			}
			if row.State != model.PendingActionStateUncertain {
				return errors.ErrConflict.New("Pending action is not in uncertain state")
			}
			updates := map[string]any{
				"state":                  model.PendingActionStateResolved,
				"resolved_by":            in.DecidedBy,
				"resolve_request_id":     in.RequestID,
				"resolve_payload_digest": in.PayloadDigest,
				"resolve_note":           in.Note,
				"updated_at":             now,
			}
			res := tx.Model(&model.PendingAction{}).
				Where("id = ? AND state = ?", in.ID, model.PendingActionStateUncertain).
				Updates(updates)
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected != 1 {
				return errors.ErrConflict.New("Pending action state changed concurrently")
			}
			if row.SecretRef != "" {
				if err := deleteApprovalSecretTx(tx, row.SecretRef); err != nil {
					return err
				}
			}
			won = true
			return lookupError(tx.First(&out.Action, "id = ?", in.ID).Error)
		})
		return out, won, err

	case model.PendingActionResolveAndRecreate:
		err := s.withPendingActionLockOrder(ctx, in.ID, func(tx *gorm.DB, row model.PendingAction, botState *lockedBotState) error {
			if replay, err := checkPendingActionResolveIdempotency(row, in.DecidedBy, in.RequestID, in.PayloadDigest); err != nil {
				return err
			} else if replay && row.ReplacedByActionID != "" {
				var successor model.PendingAction
				if err := tx.First(&successor, "id = ?", row.ReplacedByActionID).Error; err != nil {
					return lookupError(err)
				}
				out.Action = row
				out.NewAction = &successor
				return nil
			}
			if row.State == model.PendingActionStateResolved && row.ReplacedByActionID != "" {
				var successor model.PendingAction
				if err := tx.First(&successor, "id = ?", row.ReplacedByActionID).Error; err != nil {
					return lookupError(err)
				}
				out.Action = row
				out.NewAction = &successor
				return nil
			}
			if row.State != model.PendingActionStateUncertain || row.ReplacedByActionID != "" {
				return errors.ErrConflict.New("Pending action is not in uncertain state")
			}
			if err := validatePendingActionApprovalTx(tx, row, "", botState); err != nil {
				return err
			}
			newID := base.NewPendingActionID()
			updates := map[string]any{
				"state":                  model.PendingActionStateResolved,
				"replaced_by_action_id":  newID,
				"resolved_by":            in.DecidedBy,
				"resolve_request_id":     in.RequestID,
				"resolve_payload_digest": in.PayloadDigest,
				"resolve_note":           in.Note,
				"updated_at":             now,
			}
			res := tx.Model(&model.PendingAction{}).
				Where("id = ? AND state = ? AND replaced_by_action_id = ''", in.ID, model.PendingActionStateUncertain).
				Updates(updates)
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected != 1 {
				return errors.ErrConflict.New("Pending action state changed concurrently")
			}
			exp := sqltype.NormalizeTime(now.Add(model.DefaultPendingActionTTL))
			newSecretRef := ""
			if row.SecretRef != "" {
				var cErr error
				newSecretRef, cErr = cloneApprovalSecretTx(tx, row.SecretRef, now)
				if cErr != nil && !stderrors.Is(cErr, errors.ErrNotFound) {
					return cErr
				}
				if err := deleteApprovalSecretTx(tx, row.SecretRef); err != nil {
					return err
				}
			}
			newRow := model.PendingAction{
				ID:               newID,
				RunID:            row.RunID,
				AutomationID:     row.AutomationID,
				BotID:            row.BotID,
				BotStopEpoch:     row.BotStopEpoch,
				ToolID:           row.ToolID,
				ToolTitle:        row.ToolTitle,
				DescriptorDigest: row.DescriptorDigest,
				GovernanceJSON:   row.GovernanceJSON,
				ArgsJSON:         row.ArgsJSON,
				SecretRef:        newSecretRef,
				ArgsDigest:       row.ArgsDigest,
				EditedArgsJSON:   row.EditedArgsJSON,
				State:            model.PendingActionStatePending,
				ExpiresAt:        &exp,
				CreatedAt:        now,
				UpdatedAt:        now,
			}
			if err := tx.Create(&newRow).Error; err != nil {
				return err
			}
			if err := tx.First(&out.Action, "id = ?", in.ID).Error; err != nil {
				return lookupError(err)
			}
			out.NewAction = &newRow
			won = true
			return nil
		})
		return out, won, err

	default:
		return out, false, errors.ErrInvalidArgument.New("action must be mark_resolved or resolve_and_recreate")
	}
}
