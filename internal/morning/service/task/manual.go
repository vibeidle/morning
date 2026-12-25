package task

import (
	"cmp"
	"context"
	"time"

	"github.com/rs/zerolog"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/workflow"
	workflowdb "github.com/vibeidle/morning/internal/workflow/db"
	execution "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/xlog"
)

func (s *Service) admitManual(ctx context.Context, rule model.Automation) (execution.Run, error) {
	cfg, err := s.snapshot(ctx, rule, sqltype.NormalizeTime(time.Now()), nil)
	if err != nil {
		return execution.Run{}, err
	}
	if rule.BotID != "" && cfg.BotID != rule.BotID {
		return execution.Run{}, errors.ErrConflict.New("Bot is unavailable")
	}
	cfg.Origin = startOrigin(ctx, rule, false)
	raw, err := sqltype.EncodeJSON(cfg)
	if err != nil {
		return execution.Run{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return execution.Run{}, errors.ErrUnavailable.New("Automation service is closed")
	}
	row, err := s.store.AdmitAssignment(ctx, model.RunAssignment{ID: base.NewRunID(), AutomationID: rule.ID, BotID: string(cfg.BotID), BotStopEpoch: cfg.BotStopEpoch, PriorityClass: model.PriorityForeground, Lane: string(rule.ID), Subject: cfg.Subject, OriginKind: cfg.Origin.Kind, Config: raw}, s.bindDestinations)
	if err != nil {
		return execution.Run{}, err
	}
	s.syncForegroundPendingLocked(ctx)
	run, err := s.dispatchLane(ctx, string(rule.ID))
	if err != nil {
		xlog.WithError(zerolog.Ctx(ctx).Error(), err).Str("runID", string(row.ID)).Msg("Dispatch of admitted work failed")
	}
	s.syncForegroundPendingLocked(ctx)
	if run.ID == row.ID {
		return run, nil
	}
	return row.Run(), nil
}

func (s *Service) bindDestinations(ctx context.Context, tx *db.WorkspaceTx, cfg *model.RunConfig) error {
	if cfg.Plugin == nil || s.installed == nil {
		return nil
	}
	return s.installed.BindDestinations(s.installedContext(ctx, cfg.Subject, ""), tx, cfg)
}

func (s *Service) AdmitOneOff(ctx context.Context, row model.RunAssignment, bind db.BindDestinations) (model.RunAssignment, error) {
	return s.admitOneOff(ctx, row, bind, false)
}

// AdmitOneOffExclusive admits a one-off assignment only when its lane has no active (queued/claimed/running) assignment.
func (s *Service) AdmitOneOffExclusive(ctx context.Context, row model.RunAssignment, bind db.BindDestinations) (model.RunAssignment, error) {
	return s.admitOneOff(ctx, row, bind, true)
}

func (s *Service) admitOneOff(ctx context.Context, row model.RunAssignment, bind db.BindDestinations, exclusive bool) (model.RunAssignment, error) {
	if row.PriorityClass == "" {
		row.PriorityClass = model.PriorityForeground
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return row, errors.ErrUnavailable.New("Automation service is closed")
	}
	var err error
	if exclusive {
		row, err = s.store.AdmitExclusiveAssignment(ctx, row, bind)
	} else {
		row, err = s.store.AdmitAssignment(ctx, row, bind)
	}
	if err == nil {
		s.syncForegroundPendingLocked(ctx)
		if _, dispatchErr := s.dispatchLane(ctx, row.Lane); dispatchErr != nil {
			xlog.WithError(zerolog.Ctx(ctx).Error(), dispatchErr).Str("runID", string(row.ID)).Msg("Dispatch of admitted work failed")
		}
		s.syncForegroundPendingLocked(ctx)
	}
	return row, err
}

func (s *Service) groupLimitsFor(_ context.Context, automationID base.TaskID, singlePerRule bool) map[string]int {
	if automationID != "" && singlePerRule {
		return map[string]int{"rule:" + string(automationID): 1}
	}
	return nil
}

func (s *Service) syncForegroundPendingLocked(ctx context.Context) {
	if s.engine == nil || s.store == nil {
		return
	}
	if hasFG, err := s.store.HasQueuedForeground(ctx); err == nil {
		s.engine.SetForegroundPending(hasFG)
	}
}

func (s *Service) startImmediate(ctx context.Context, rule model.Automation, cfg model.RunConfig, run execution.Run, work workflow.Work, onFinished func(context.Context, execution.Run) error, background bool, hooks ...db.ImmediateHook) (execution.Run, bool, error) {
	raw, err := sqltype.EncodeJSON(cfg)
	if err != nil {
		return execution.Run{}, false, err
	}
	priorityClass := model.PriorityForeground
	if background {
		priorityClass = model.PriorityBackground
	}
	singlePerRule := rule.Trigger != "message" && rule.Trigger != "event"
	opts := workflow.StartOptions{
		Background:  background,
		GroupLimits: s.groupLimitsFor(ctx, rule.ID, singlePerRule),
	}
	attempted := false
	started, err := s.engine.ClaimWithOptions(ctx, opts, func() (execution.Run, error) {
		attempted = true
		row, err := s.store.AdmitImmediate(ctx, model.RunAssignment{ID: base.NewRunID(), AutomationID: rule.ID, BotID: string(cfg.BotID), BotStopEpoch: cfg.BotStopEpoch, PriorityClass: priorityClass, Lane: string(rule.ID), Subject: cfg.Subject, OriginKind: cfg.Origin.Kind, Config: raw}, s.bindDestinations, hooks...)
		if err != nil {
			return execution.Run{}, err
		}
		run.ID, run.Config, run.AutomationID, run.BotID, run.OriginKind, run.RunKind, run.Title, run.SearchText = row.ID, row.Config, string(rule.ID), row.BotID, row.OriginKind, row.RunKind, row.Title, row.SearchText
		return run, nil
	}, work, func(ctx context.Context, finished execution.Run) error {
		var postErr error
		if onFinished != nil {
			postErr = onFinished(ctx, finished)
		}
		return errors.Join(postErr, s.store.SettleAssignment(ctx, finished.ID, finished.Status, finished.Error, finished.FinishedAt, finished.ResultContentID, true), s.notify(ctx, finished))
	})
	if err != nil {
		return run, !attempted && errors.Is(err, errors.ErrUnavailable), err
	}
	return started, false, nil
}

// ReconcileUnsettledWatermarksForAutomation atomically advances all frozen source watermarks and sets
// run_assignments.watermark_settled_at for succeeded scheduled assignments of one Automation where
// watermark_settled_at IS NULL.
func ReconcileUnsettledWatermarksForAutomation(ctx context.Context, store *db.Store, automationID base.TaskID) (int, error) {
	if store == nil || automationID == "" {
		return 0, nil
	}
	rows, err := store.UnsettledWatermarkAssignmentsForAutomation(ctx, automationID)
	if err != nil {
		return 0, err
	}
	count := 0
	for _, row := range rows {
		settled, wmErr := commitAssignmentScanWindow(ctx, store, row)
		if wmErr != nil {
			return count, wmErr
		}
		if settled {
			count++
		}
	}
	return count, nil
}

func (s *Service) reconcileAutomationWatermarks(ctx context.Context, automationID base.TaskID) error {
	if s == nil || s.store == nil || automationID == "" {
		return nil
	}
	_, err := ReconcileUnsettledWatermarksForAutomation(ctx, s.store, automationID)
	return err
}

// resolveDeferredScan probes a queued deferred-scan scheduled assignment completely outside s.mu
// using the latest committed watermarks. Empty zero-error probes remove the placeholder with 0 Runs;
// confirmed new messages materialize config and scan_window_json in place before claiming.
func (s *Service) resolveDeferredScan(ctx context.Context, head model.RunAssignment) (resolved bool, skipped bool, err error) {
	if err := s.reconcileAutomationWatermarks(ctx, head.AutomationID); err != nil {
		return false, false, err
	}
	assign, err := s.store.Assignment(ctx, head.ID)
	if errors.Is(err, errors.ErrNotFound) {
		return false, true, nil
	}
	if err != nil {
		return false, false, err
	}
	if assign.Status != "queued" || !assign.DeferredScan {
		return false, false, nil
	}
	ruleRow, err := s.store.Automation(ctx, assign.AutomationID)
	if errors.Is(err, errors.ErrNotFound) {
		_, cErr := s.store.CancelDeferredAssignment(ctx, assign.ID, "Automation deleted")
		return false, true, cErr
	}
	if err != nil {
		return false, false, err
	}
	effective, stopEpoch, effErr := s.store.AutomationEffectiveState(ctx, ruleRow)
	if effErr != nil {
		return false, false, effErr
	}
	if !effective || (ruleRow.BotID != "" && (string(ruleRow.BotID) != assign.BotID || stopEpoch != assign.BotStopEpoch)) {
		_, cErr := s.store.CancelDeferredAssignment(ctx, assign.ID, "Automation or Bot is disabled")
		return false, true, cErr
	}

	cutoff := assign.AdmittedAt
	var scheduledAt time.Time
	if !assign.Config.IsSQLNull() {
		if storedCfg, decErr := assign.Config.Decode[model.RunConfig](); decErr == nil {
			if !storedCfg.EndAt.IsZero() {
				cutoff = storedCfg.EndAt
			}
			if storedCfg.Invocation != nil {
				scheduledAt = storedCfg.Invocation.ScheduledAt
			}
		}
	}
	if cutoff.IsZero() {
		cutoff = sqltype.NormalizeTime(time.Now())
	}

	decision, err := s.evaluateScheduleProbe(ctx, ruleRow, scheduledAt, cutoff, stopEpoch, true)
	if err != nil {
		return false, false, err
	}
	switch decision.outcome {
	case scheduleProbeSkipEmpty:
		deleted, delErr := s.store.DeleteDeferredEmptyAssignment(ctx, assign.ID)
		if delErr != nil {
			return false, false, delErr
		}
		if deleted {
			s.clearPendingWindowStarts(ctx, ruleRow.ID, decision.clearedPending)
			if ruleRow.ScheduleError != "" {
				_ = s.store.UpdateAutomation(ctx, ruleRow.ID, map[string]any{"schedule_error": ""})
			}
			s.recordSkippedEmptyPoll(ruleRow.ID)
		}
		return false, true, nil
	case scheduleProbeSkipConfig:
		_, cErr := s.store.CancelDeferredAssignment(ctx, assign.ID, decision.skipReason)
		if cErr != nil {
			return false, false, cErr
		}
		_ = s.store.UpdateAutomation(ctx, ruleRow.ID, map[string]any{"schedule_error": decision.skipReason})
		return false, true, nil
	case scheduleProbeStop:
		_, cErr := s.store.CancelDeferredAssignment(ctx, assign.ID, "Plugin automation changed or removed")
		return false, true, cErr
	case scheduleProbeRetryError:
		reason := cmp.Or(errors.Describe(decision.err).Detail, errors.Describe(decision.err).Message)
		_ = s.store.UpdateAutomation(ctx, ruleRow.ID, map[string]any{"schedule_error": reason})
		xlog.WithError(zerolog.Ctx(ctx).Warn().Str("automationID", string(ruleRow.ID)).Str("runID", string(assign.ID)), decision.err).Msg("Deferred scheduled probe failed; keeping assignment queued for retry")
		return false, false, nil
	}
	materialized, err := s.store.MaterializeDeferredAssignment(ctx, assign.ID, decision.rawCfg, decision.scanWindowRaw, s.bindDestinations, decision.pendingWindowStarts...)
	if err != nil {
		return false, false, err
	}
	if materialized {
		s.clearPendingWindowStarts(ctx, ruleRow.ID, decision.clearedPending)
		if ruleRow.ScheduleError != "" {
			_ = s.store.UpdateAutomation(ctx, ruleRow.ID, map[string]any{"schedule_error": ""})
		}
	}
	return materialized, false, nil
}

func (s *Service) dispatchLane(ctx context.Context, lane string) (execution.Run, error) {
	rule := base.TaskID(lane)
	if _, busy := s.active[rule]; busy || s.closed || s.messageBusy(rule) {
		return execution.Run{}, nil
	}
	if rule.Validate() == nil {
		running, err := s.records.HasRunningRun(ctx, lane)
		if err != nil || running {
			return execution.Run{}, err
		}
	}
	var head model.RunAssignment
	for {
		var err error
		head, err = s.store.NextQueuedAssignment(ctx, lane)
		if errors.Is(err, errors.ErrNotFound) {
			return execution.Run{}, nil
		}
		if err != nil {
			return execution.Run{}, err
		}
		if !head.DeferredScan {
			break
		}
		if rule.Validate() == nil {
			s.active[rule] = activeRun{}
		}
		s.mu.Unlock()
		resolved, skipped, resolveErr := s.resolveDeferredScan(ctx, head)
		s.mu.Lock()
		if rule.Validate() == nil {
			delete(s.active, rule)
		}
		if s.closed {
			return execution.Run{}, nil
		}
		if resolveErr != nil {
			return execution.Run{}, resolveErr
		}
		if skipped {
			continue
		}
		if !resolved {
			return execution.Run{}, nil
		}
	}
	background := head.PriorityClass == model.PriorityBackground
	singlePerRule := head.Lane == string(head.AutomationID)
	opts := workflow.StartOptions{
		Background:  background,
		GroupLimits: s.groupLimitsFor(ctx, head.AutomationID, singlePerRule),
	}
	var claimErr error
	run, err := s.engine.ClaimWithOptions(ctx, opts, func() (execution.Run, error) {
		row, err := s.store.ClaimRun(ctx, lane)
		if err != nil {
			claimErr = err
			return execution.Run{}, err
		}
		run := row.Run()
		if s.runTimeoutSeconds > 0 {
			run.DeadlineAt = row.ClaimedAt.Add(time.Duration(s.runTimeoutSeconds) * time.Second)
		}
		return run, nil
	}, s.execute, func(ctx context.Context, finished execution.Run) error {
		if finished.Status == "succeeded" {
			writeCtx, cancel := context.WithTimeout(ctx, messageFinishTimeout)
			defer cancel()
			if wmErr := s.commitRunWatermarks(writeCtx, finished); wmErr != nil {
				xlog.WithError(zerolog.Ctx(ctx).Warn().Str("runID", string(finished.ID)), wmErr).Msg("Scheduled automation watermark could not be advanced")
			}
		}
		s.mu.Lock()
		delete(s.active, rule)
		err := s.store.SettleAssignment(ctx, finished.ID, finished.Status, finished.Error, finished.FinishedAt, finished.ResultContentID, true)
		s.syncForegroundPendingLocked(ctx)
		if err == nil {
			_, err = s.dispatchLane(ctx, lane)
		}
		s.syncForegroundPendingLocked(ctx)
		s.mu.Unlock()
		return errors.Join(err, s.notify(ctx, finished))
	})
	if claimErr != nil {
		if errors.Is(claimErr, errors.ErrNotFound) || errors.Is(claimErr, errors.ErrConflict) || errors.Is(claimErr, errors.ErrResourceExhausted) {
			return execution.Run{}, nil
		}
		return execution.Run{}, claimErr
	}
	if errors.Is(err, errors.ErrUnavailable) || errors.Is(err, errors.ErrNotFound) || errors.Is(err, errors.ErrConflict) || errors.Is(err, errors.ErrResourceExhausted) {
		return execution.Run{}, nil
	}
	if err == nil && rule.Validate() == nil {
		s.active[rule] = activeRun{runID: run.ID}
	}
	if err == nil {
		s.syncForegroundPendingLocked(ctx)
	}
	return run, err
}

// ReconcileClaims runs before admitting executions in a new process, reconciling both stale claimed
// assignments and any succeeded scheduled assignments whose watermarks did not yet settle atomically.
func ReconcileClaims(ctx context.Context, store *db.Store, records *workflowdb.Store) error {
	rows, err := store.ClaimedRuns(ctx)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if err := reconcileClaim(ctx, store, records, row.ID); err != nil {
			return err
		}
	}
	if _, err := ReconcileUnsettledWatermarks(ctx, store); err != nil {
		return err
	}
	return nil
}

// ReconcileUnsettledWatermarks atomically advances all frozen source watermarks and sets
// run_assignments.watermark_settled_at for succeeded scheduled assignments where watermark_settled_at IS NULL.
// Safe and idempotent to call repeatedly without re-executing any scripts or workflows.
func ReconcileUnsettledWatermarks(ctx context.Context, store *db.Store) (int, error) {
	if store == nil {
		return 0, nil
	}
	const batchSize = 500
	count := 0
	var afterSeq int64
	for {
		rows, err := store.UnsettledWatermarkAssignmentsAfter(ctx, afterSeq, batchSize)
		if err != nil {
			return count, err
		}
		if len(rows) == 0 {
			return count, nil
		}
		for _, row := range rows {
			settled, wmErr := commitAssignmentScanWindow(ctx, store, row)
			if wmErr != nil {
				xlog.WithError(zerolog.Ctx(ctx).Warn().Str("runID", string(row.ID)), wmErr).Msg("Failed to reconcile unsettled run watermarks")
				return count, wmErr
			}
			if settled {
				count++
			}
			if row.Sequence > afterSeq {
				afterSeq = row.Sequence
			}
		}
		if len(rows) < batchSize {
			return count, nil
		}
	}
}

func reconcileClaim(ctx context.Context, store *db.Store, records *workflowdb.Store, id base.RunID) error {
	const reason = "Execution interrupted; outcome unknown"
	run, err := records.Run(ctx, id)
	if errors.Is(err, errors.ErrNotFound) {
		return store.SettleAssignment(ctx, id, "interrupted", reason, sqltype.NormalizeTime(time.Now()), "", false)
	}
	if err != nil {
		return err
	}
	if run.Status == "running" {
		if err := records.FinishRun(ctx, id, "interrupted", reason, nil); err != nil {
			return err
		}
		run, err = records.Run(ctx, id)
		if err != nil {
			return err
		}
	}
	if run.Status == "succeeded" {
		assignment, aErr := store.Assignment(ctx, id)
		if aErr != nil {
			return aErr
		}
		if _, wmErr := commitAssignmentScanWindow(ctx, store, assignment); wmErr != nil {
			return wmErr
		}
	}
	return store.SettleAssignment(ctx, id, run.Status, run.Error, run.FinishedAt, run.ResultContentID, true)
}

func (s *Service) dispatchManual(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	claims, err := s.store.ClaimedRuns(ctx)
	if err != nil {
		return err
	}
	for _, row := range claims {
		if !s.engine.Active(row.ID) {
			if err := reconcileClaim(ctx, s.store, s.records, row.ID); err != nil {
				return err
			}
			if s.active[row.AutomationID].runID == row.ID {
				delete(s.active, row.AutomationID)
			}
		}
	}
	if _, err := ReconcileUnsettledWatermarks(ctx, s.store); err != nil {
		return err
	}
	s.syncForegroundPendingLocked(ctx)
	lanes, err := s.store.QueuedLanes(ctx)
	if err != nil {
		return err
	}
	for _, lane := range lanes {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if _, err := s.dispatchLane(ctx, lane); err != nil {
			xlog.WithError(zerolog.Ctx(ctx).Warn().Str("lane", lane), err).Msg("Dispatch of queued lane failed; continuing with remaining lanes")
		}
	}
	s.syncForegroundPendingLocked(ctx)
	return nil
}
