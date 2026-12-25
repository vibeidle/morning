// Package execution provides execution queries, cancellation, and cleanup without defining Automations, triggers, or recovery policies.
package execution

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"slices"
	"time"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/agent"
	agentmodel "github.com/vibeidle/morning/internal/agent/model"
	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	business "github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	scriptdb "github.com/vibeidle/morning/internal/script/db"
	"github.com/vibeidle/morning/internal/trace"
	"github.com/vibeidle/morning/internal/workflow"
	"github.com/vibeidle/morning/internal/workflow/db"
	workflowmodel "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/xlog"
)

// Publisher publishes persisted run lifecycle events; without injection, execution emits no events.
type Publisher interface {
	Publish(context.Context, event.Event) (event.PublishResult, error)
}

// Service uses application-owned execution storage and engine; entry points authorize the current user.
type Service struct {
	assignments      *business.Store
	store            *db.Store
	engine           *workflow.Engine
	agents           *agent.Service
	scripts          *scriptdb.Store
	publisher        Publisher
	activeRunOutputs func(base.RunID) []model.RunOutput
	workspace        WorkspaceReader
}

// New injects initialized execution resources and the temporary execution acceptor.
func New(assignments *business.Store, store *db.Store, engine *workflow.Engine, agents *agent.Service) *Service {
	return &Service{assignments: assignments, store: store, engine: engine, agents: agents}
}

// SetScriptStore connects script_call_records storage for unified Run trace reads.
func (s *Service) SetScriptStore(scripts *scriptdb.Store) { s.scripts = scripts }

// SetEventPublisher wires the event publisher used to emit run.finished when queued runs are canceled.
func (s *Service) SetEventPublisher(pub Publisher) { s.publisher = pub }

// Run returns configuration and a lightweight execution record; bodies are still read by reference.
func (s *Service) Run(ctx context.Context, id base.RunID) (workflowmodel.Run, error) {
	if err := id.Validate(); err != nil {
		return workflowmodel.Run{}, err
	}
	run, _, err := s.loadRunWithAssignment(ctx, id)
	return run, err
}

func (s *Service) loadRunWithAssignment(ctx context.Context, id base.RunID) (workflowmodel.Run, *model.RunAssignment, error) {
	assignment, err := s.assignments.Assignment(ctx, id)
	if errors.Is(err, errors.ErrNotFound) {
		run, rErr := s.store.Run(ctx, id)
		return run, nil, rErr
	}
	if err != nil {
		return workflowmodel.Run{}, nil, err
	}
	if assignment.Recorded {
		run, rErr := s.store.Run(ctx, id)
		return run, &assignment, rErr
	}
	if assignment.Status == "claimed" {
		run, rErr := s.store.Run(ctx, id)
		if !errors.Is(rErr, errors.ErrNotFound) {
			return run, &assignment, rErr
		}
	}
	return assignment.Run(), &assignment, nil
}

func isLocallyQuietRun(r workflowmodel.Run) bool {
	return r.Status == "succeeded" && !r.HasPrimaryReport && r.InsertedRows == 0 && r.Summary == ""
}

func (s *Service) filterQuietBatch(ctx context.Context, batch []workflowmodel.Run) ([]workflowmodel.Run, error) {
	if len(batch) == 0 {
		return batch, nil
	}
	quietCandidates := make([]base.RunID, 0, len(batch))
	for _, r := range batch {
		if isLocallyQuietRun(r) {
			quietCandidates = append(quietCandidates, r.ID)
		}
	}
	var effectSet map[base.RunID]bool
	if len(quietCandidates) > 0 && s.assignments != nil {
		var err error
		effectSet, err = s.assignments.RunIDsWithProducedEffectsIn(ctx, quietCandidates)
		if err != nil {
			return nil, err
		}
	}
	kept := make([]workflowmodel.Run, 0, len(batch))
	for _, r := range batch {
		if !isLocallyQuietRun(r) || effectSet[r.ID] {
			kept = append(kept, r)
		}
	}
	return kept, nil
}

// Runs queries by Automation, launch origins, source group, statuses, and cursor, excluding large configuration objects from the list.
func (s *Service) Runs(ctx context.Context, filter workflowmodel.RunFilter, after base.RunID, before string, limit int) ([]workflowmodel.Run, error) {
	if after != "" {
		if err := after.Validate(); err != nil {
			return nil, err
		}
	}
	if limit < 1 || limit > 500 {
		return nil, errors.ErrInvalidArgument
	}
	if len(filter.RunKinds) == 0 && len(filter.ExcludeRunKinds) == 0 {
		filter.ExcludeRunKinds = []string{"trial"}
	}
	if filter.BotID != "" {
		if err := base.BotID(filter.BotID).Validate(); err != nil {
			return nil, err
		}
	}
	waiting, err := s.assignments.UnrecordedAssignments(ctx, filter, string(after), before, limit)
	if err != nil {
		return nil, err
	}
	byID := make(map[base.RunID]workflowmodel.Run, len(waiting)+limit)
	for _, row := range waiting {
		byID[row.ID] = row.Run()
	}
	claims, err := s.assignments.ClaimedAssignments(ctx, filter, string(after), before)
	if err != nil {
		return nil, err
	}
	claimIDs := make([]base.RunID, 0, len(claims))
	for _, row := range claims {
		claimIDs = append(claimIDs, row.ID)
		byID[row.ID] = row.Run()
	}

	wfFilter := filter
	wfFilter.HideQuiet = false
	wfFilter.QuietExemptRunIDs = nil

	var recorded []base.RunID
	var firstBatch []workflowmodel.Run
	batchSize := limit
	if filter.HideQuiet {
		batchSize = min(500, max(limit, 100))
	}
	if err := s.store.ReadSnapshot(ctx, func(snap *db.StoreSnapshot) error {
		var sErr error
		if len(claimIDs) > 0 {
			recorded, sErr = snap.RecordedIDs(ctx, claimIDs)
			if sErr != nil {
				return sErr
			}
		}
		firstBatch, sErr = snap.Runs(ctx, wfFilter, after, before, batchSize)
		return sErr
	}); err != nil {
		return nil, err
	}
	for _, id := range recorded {
		delete(byID, id)
	}

	var rows []workflowmodel.Run
	if !filter.HideQuiet {
		rows = firstBatch
	} else {
		filtered, fErr := s.filterQuietBatch(ctx, firstBatch)
		if fErr != nil {
			return nil, fErr
		}
		rows = append(rows, filtered...)
		batch := firstBatch
		for len(rows) < limit && len(batch) == batchSize {
			var curAfter base.RunID
			var curBefore string
			if before != "" {
				curBefore = string(batch[0].ID)
			} else {
				curAfter = batch[len(batch)-1].ID
			}
			batch, err = s.store.Runs(ctx, wfFilter, curAfter, curBefore, batchSize)
			if err != nil {
				return nil, err
			}
			filtered, err = s.filterQuietBatch(ctx, batch)
			if err != nil {
				return nil, err
			}
			if before != "" {
				rows = append(filtered, rows...)
			} else {
				rows = append(rows, filtered...)
			}
		}
	}
	for _, row := range rows {
		byID[row.ID] = row
	}
	result := make([]workflowmodel.Run, 0, len(byID))
	for _, row := range byID {
		result = append(result, row)
	}
	slices.SortFunc(result, func(left, right workflowmodel.Run) int { return cmp.Compare(left.ID, right.ID) })
	if before != "" {
		return result[max(0, len(result)-limit):], nil
	}
	return result[:min(limit, len(result))], nil
}

// RunsWorkbench returns the deduplicated three-segment Run list (top queued/claimed, id DESC workflow.runs page,
// and view=all unrecorded terminal assignments) batch-hydrated with Bot names and produced attention counts.
func (s *Service) RunsWorkbench(ctx context.Context, filter workflowmodel.RunFilter, view string, cursor base.RunID, limit int) (model.RunsWorkbenchPage, error) {
	if cursor != "" {
		if err := cursor.Validate(); err != nil {
			return model.RunsWorkbenchPage{}, err
		}
	}
	if limit < 1 || limit > 500 {
		return model.RunsWorkbenchPage{}, errors.ErrInvalidArgument
	}
	if filter.BotID != "" {
		if err := base.BotID(filter.BotID).Validate(); err != nil {
			return model.RunsWorkbenchPage{}, err
		}
	}
	if len(filter.RunKinds) == 0 && len(filter.ExcludeRunKinds) == 0 {
		filter.ExcludeRunKinds = []string{model.RunKindTrial}
	}

	filter, err := applyRunViewFilter(filter, view)
	if err != nil {
		return model.RunsWorkbenchPage{}, err
	}

	var queuedRows []model.RunAssignment
	var unrecordedRows []model.RunAssignment
	if cursor == "" {
		var err error
		queuedRows, err = s.assignments.QueuedAssignments(ctx, filter, 0)
		if err != nil {
			return model.RunsWorkbenchPage{}, err
		}
		if view == "" || view == "all" {
			unrecordedRows, err = s.assignments.UnrecordedTerminalAssignments(ctx, filter, 0)
			if err != nil {
				return model.RunsWorkbenchPage{}, err
			}
		}
	}

	candidateIDs := make([]base.RunID, 0, len(queuedRows)+len(unrecordedRows))
	for _, q := range queuedRows {
		candidateIDs = append(candidateIDs, q.ID)
	}
	for _, u := range unrecordedRows {
		candidateIDs = append(candidateIDs, u.ID)
	}

	wfFilter := filter
	wfFilter.HideQuiet = false
	wfFilter.QuietExemptRunIDs = nil

	batchSize := limit + 1
	if filter.HideQuiet {
		batchSize = min(500, max(limit+1, 100))
	}

	var recordedIDs []base.RunID
	var firstBatch []workflowmodel.Run
	var runsTotal int64
	if err := s.store.ReadSnapshot(ctx, func(snap *db.StoreSnapshot) error {
		var sErr error
		if len(candidateIDs) > 0 {
			recordedIDs, sErr = snap.RecordedIDs(ctx, candidateIDs)
			if sErr != nil {
				return sErr
			}
		}
		firstBatch, sErr = snap.RunsDesc(ctx, wfFilter, cursor, batchSize)
		if sErr != nil {
			return sErr
		}
		if cursor == "" && len(firstBatch) < batchSize {
			runsTotal = int64(len(firstBatch))
		} else {
			runsTotal, sErr = snap.CountRuns(ctx, wfFilter)
		}
		return sErr
	}); err != nil {
		return model.RunsWorkbenchPage{}, err
	}

	var mainRows []workflowmodel.Run
	if !filter.HideQuiet {
		mainRows = firstBatch
	} else {
		filtered, err := s.filterQuietBatch(ctx, firstBatch)
		if err != nil {
			return model.RunsWorkbenchPage{}, err
		}
		mainRows = append(mainRows, filtered...)
		batch := firstBatch
		for len(mainRows) < limit+1 && len(batch) == batchSize {
			scanCursor := batch[len(batch)-1].ID
			batch, err = s.store.RunsDesc(ctx, wfFilter, scanCursor, batchSize)
			if err != nil {
				return model.RunsWorkbenchPage{}, err
			}
			filtered, err = s.filterQuietBatch(ctx, batch)
			if err != nil {
				return model.RunsWorkbenchPage{}, err
			}
			mainRows = append(mainRows, filtered...)
		}
	}

	var nextCursor string
	if len(mainRows) > limit {
		mainRows = mainRows[:limit]
		nextCursor = string(mainRows[limit-1].ID)
	}

	recordedSet := make(map[base.RunID]struct{}, len(mainRows)+len(recordedIDs))
	for _, id := range recordedIDs {
		recordedSet[id] = struct{}{}
	}
	for _, r := range mainRows {
		recordedSet[r.ID] = struct{}{}
	}

	queued := make([]workflowmodel.Run, 0, len(queuedRows))
	seenQueued := make(map[base.RunID]struct{}, len(queuedRows))
	for _, q := range queuedRows {
		if _, inWF := recordedSet[q.ID]; inWF {
			continue
		}
		if _, dup := seenQueued[q.ID]; dup {
			continue
		}
		seenQueued[q.ID] = struct{}{}
		queued = append(queued, q.Run())
	}

	unrecorded := make([]workflowmodel.Run, 0, len(unrecordedRows))
	seenUnrecorded := make(map[base.RunID]struct{}, len(unrecordedRows))
	for _, u := range unrecordedRows {
		if _, inWF := recordedSet[u.ID]; inWF {
			continue
		}
		if _, inQ := seenQueued[u.ID]; inQ {
			continue
		}
		if _, dup := seenUnrecorded[u.ID]; dup {
			continue
		}
		seenUnrecorded[u.ID] = struct{}{}
		unrecorded = append(unrecorded, u.Run())
	}

	allRuns := make([]workflowmodel.Run, 0, len(queued)+len(mainRows)+len(unrecorded))
	allRuns = append(allRuns, queued...)
	allRuns = append(allRuns, mainRows...)
	allRuns = append(allRuns, unrecorded...)
	botNames, attentionCounts, err := s.hydrateRuns(ctx, allRuns)
	if err != nil {
		return model.RunsWorkbenchPage{}, err
	}

	return model.RunsWorkbenchPage{
		Queued:                   queued,
		Runs:                     mainRows,
		UnrecordedTerminals:      unrecorded,
		QueuedTotal:              int64(len(queued)),
		RunsTotal:                runsTotal,
		UnrecordedTerminalsTotal: int64(len(unrecorded)),
		NextCursor:               nextCursor,
		BotNames:                 botNames,
		ProducedAttentionCounts:  attentionCounts,
	}, nil
}

// LatestRunsByAutomation batch-loads the latest non-trial Run for each Automation ID.
func (s *Service) LatestRunsByAutomation(ctx context.Context, automationIDs []string) (map[string]workflowmodel.Run, error) {
	return s.store.LatestRunsByAutomation(ctx, automationIDs, []string{model.RunKindTrial})
}

func (s *Service) legacyFirstPageFromWorkbench(ctx context.Context, filter workflowmodel.RunFilter, res model.RunsWorkbenchPage, limit int) ([]workflowmodel.Run, bool, error) {
	if limit < 1 || limit > 500 {
		return nil, false, errors.ErrInvalidArgument
	}
	if len(filter.RunKinds) == 0 && len(filter.ExcludeRunKinds) == 0 {
		filter.ExcludeRunKinds = []string{model.RunKindTrial}
	}
	if filter.BotID != "" {
		if err := base.BotID(filter.BotID).Validate(); err != nil {
			return nil, false, err
		}
	}
	waiting, err := s.assignments.UnrecordedAssignments(ctx, filter, "", "", limit+1)
	if err != nil {
		return nil, false, err
	}
	byID := make(map[base.RunID]workflowmodel.Run, len(waiting)+len(res.Queued)+len(res.UnrecordedTerminals)+len(res.Runs))
	for _, row := range waiting {
		byID[row.ID] = row.Run()
	}
	for _, row := range res.UnrecordedTerminals {
		byID[row.ID] = row
	}
	for _, row := range res.Queued {
		byID[row.ID] = row
	}
	for _, row := range res.Runs {
		byID[row.ID] = row
	}
	combined := make([]workflowmodel.Run, 0, len(byID))
	for _, row := range byID {
		combined = append(combined, row)
	}
	slices.SortFunc(combined, func(left, right workflowmodel.Run) int { return cmp.Compare(left.ID, right.ID) })
	hasMoreAfter := len(combined) > limit
	if hasMoreAfter {
		combined = combined[:limit]
	}
	return combined, hasMoreAfter, nil
}

func (s *Service) hydrateRuns(ctx context.Context, runs []workflowmodel.Run) (map[string]string, map[base.RunID]int64, error) {
	botNames := make(map[string]string)
	if s.assignments == nil || len(runs) == 0 {
		return botNames, map[base.RunID]int64{}, nil
	}
	var botIDs []base.BotID
	runIDs := make([]base.RunID, 0, len(runs))
	for _, r := range runs {
		runIDs = append(runIDs, r.ID)
		if r.BotID != "" {
			botIDs = append(botIDs, base.BotID(r.BotID))
		}
	}
	if len(botIDs) > 0 {
		bots, err := s.assignments.BotsByIDs(ctx, botIDs)
		if err != nil {
			return nil, nil, err
		}
		for id, b := range bots {
			botNames[string(id)] = b.Name
		}
	}
	counts, err := s.assignments.ProducedAttentionCountsByRunIDs(ctx, runIDs)
	if err != nil {
		return nil, nil, err
	}
	return botNames, counts, nil
}

func (s *Service) runHydration(ctx context.Context, runID base.RunID, botID string) (model.RunHydration, error) {
	var out model.RunHydration
	if s.assignments == nil {
		return out, nil
	}
	if botID != "" {
		if b, err := s.assignments.Bot(ctx, base.BotID(botID)); err == nil {
			out.BotName = b.Name
		} else if !errors.Is(err, errors.ErrNotFound) {
			return out, err
		}
	}
	items, err := s.assignments.ProducedAttentionForRun(ctx, runID)
	if err != nil {
		return out, err
	}
	out.ProducedAttention = items
	return out, nil
}

// Steps returns steps for the specified execution.
func (s *Service) Steps(ctx context.Context, id base.RunID, after base.StepRunID, before string, limit int) ([]workflowmodel.StepRun, error) {
	if _, err := s.Run(ctx, id); err != nil {
		return nil, err
	}
	if after != "" {
		if err := after.Validate(); err != nil {
			return nil, err
		}
	}
	return s.store.Steps(ctx, id, after, before, limit)
}

// Content checks that the body belongs to the specified execution, excluding other executions.
func (s *Service) Content(ctx context.Context, id base.RunID, contentID base.TraceContentID) (trace.Content, error) {
	if _, err := s.Run(ctx, id); err != nil {
		return trace.Content{}, err
	}
	if err := contentID.Validate(); err != nil {
		return trace.Content{}, err
	}
	content, err := s.store.Content(ctx, contentID)
	if err == nil && content.RunID != id {
		return trace.Content{}, errors.ErrNotFound
	}
	return content, err
}

// Cancel only requests that in-flight execution stop; callers continue querying terminal state, without implying side effects were rolled back.
func (s *Service) Cancel(ctx context.Context, id base.RunID) error {
	if err := id.Validate(); err != nil {
		return err
	}
	if canceled, err := s.assignments.CancelQueuedRun(ctx, id); err != nil || canceled {
		if err == nil && canceled {
			s.publishQueuedRunCanceled(ctx, id)
		}
		return err
	}
	run, err := s.Run(ctx, id)
	if err != nil {
		return err
	}
	if run.Status != "running" && run.Status != "claimed" {
		return errors.ErrConflict.New("Run has already finished")
	}
	return s.engine.Cancel(id)
}

func (s *Service) publishQueuedRunCanceled(ctx context.Context, id base.RunID) {
	if s.publisher == nil {
		return
	}
	assignment, err := s.assignments.Assignment(ctx, id)
	if err != nil {
		xlog.WithError(zerolog.Ctx(ctx).Warn().Str("runID", string(id)), err).Msg("Failed to read canceled queued assignment for run.finished")
		return
	}
	cfg, _ := assignment.Config.Decode[model.RunConfig]()
	botID := base.BotID(assignment.BotID)
	if botID == "" {
		botID = cfg.BotID
	}
	payload := model.RunFinished{
		RunID:        assignment.ID,
		AutomationID: string(assignment.AutomationID),
		BotID:        botID,
		Status:       "canceled",
		Origin:       cfg.Origin,
	}
	if cfg.Origin.ChannelID != "" && cfg.Origin.SessionID != "" {
		payload.SessionRef = &model.SessionRef{ChannelID: cfg.Origin.ChannelID, SessionID: cfg.Origin.SessionID}
	}
	data, err := json.Marshal(payload, base.LocalTimes)
	if err != nil {
		xlog.WithError(zerolog.Ctx(ctx).Warn().Str("runID", string(id)), err).Msg("Queued run cancel event encoding failed")
		return
	}
	finishedAt := assignment.FinishedAt
	if finishedAt.IsZero() {
		finishedAt = time.Now()
	}
	if _, err := s.publisher.Publish(ctx, event.Event{Type: event.RunFinished, Time: finishedAt, Data: jsontext.Value(data)}); err != nil && ctx.Err() == nil {
		xlog.WithError(zerolog.Ctx(ctx).Warn().Str("runID", string(id)), err).Msg("Queued run cancel event publish failed")
	}
}

// LiveRunsByIDs batch-resolves live Runs using the exact same liveness semantics as Service.Run:
// a Run is alive iff it exists in workflow.db.runs OR in run_assignments with Recorded == false.
func (s *Service) LiveRunsByIDs(ctx context.Context, ids []base.RunID) (map[base.RunID]workflowmodel.Run, error) {
	out := make(map[base.RunID]workflowmodel.Run, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	runsByID, err := s.store.RunsByIDs(ctx, ids)
	if err != nil {
		return nil, err
	}
	asgnsByID, err := s.assignments.AssignmentsByIDs(ctx, ids)
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		if run, ok := runsByID[id]; ok {
			out[id] = run
			continue
		}
		if asgn, ok := asgnsByID[id]; ok && !asgn.Recorded {
			out[id] = asgn.Run()
		}
	}
	return out, nil
}

// Delete physically deletes terminal executions, call details, and reports, but not shared files.
// An exclusive Run agent_session (scope="run") is cleaned up only after verifying strictly zero remaining
// references across both workflow.runs and morning.db run_assignments.
func (s *Service) Delete(ctx context.Context, id base.RunID) error {
	if err := id.Validate(); err != nil {
		return err
	}
	if s.engine != nil && s.engine.Active(id) {
		return errors.ErrConflict.New("Run or its completion callbacks are still active")
	}

	candidateSessions := s.collectRunAgentSessions(ctx, id)

	assignment, err := s.assignments.Assignment(ctx, id)
	hasAssignment := err == nil
	if err != nil && !errors.Is(err, errors.ErrNotFound) {
		return err
	}
	if hasAssignment && (assignment.Status == "queued" || assignment.Status == "claimed") {
		return errors.ErrConflict.New("Run is queued or claimed")
	}

	if !hasAssignment || assignment.Recorded {
		if existingRun, runErr := s.store.Run(ctx, id); runErr == nil {
			if existingRun.Status == "running" {
				return errors.ErrConflict.New("Cancel or finish the run before deleting it")
			}
		} else if !errors.Is(runErr, errors.ErrNotFound) {
			return runErr
		}
	}

	if hasAssignment {
		if !assignment.Recorded {
			deleted, delErr := s.assignments.DeleteUnrecordedAssignment(ctx, id)
			if delErr != nil {
				return delErr
			}
			if deleted {
				s.cleanupUnreferencedRunAgentSessions(ctx, candidateSessions)
				return nil
			}
		} else {
			if _, delErr := s.assignments.DeleteAssignment(ctx, id); delErr != nil {
				return delErr
			}
		}
	}
	if err := s.store.DeleteRun(ctx, id); err != nil {
		if errors.Is(err, errors.ErrNotFound) {
			if refErr := s.assignments.DeleteRunContentRefs(ctx, id); refErr != nil {
				return refErr
			}
		}
		return err
	}
	if err := s.assignments.DeleteRunContentRefs(ctx, id); err != nil {
		return err
	}
	s.cleanupUnreferencedRunAgentSessions(ctx, candidateSessions)
	return nil
}

func (s *Service) collectRunAgentSessions(ctx context.Context, id base.RunID) []base.AgentSessionID {
	if s.agents == nil {
		return nil
	}
	seen := make(map[base.AgentSessionID]struct{})
	var out []base.AgentSessionID
	add := func(sid base.AgentSessionID) {
		if sid == "" || sid.Validate() != nil {
			return
		}
		if _, ok := seen[sid]; ok {
			return
		}
		seen[sid] = struct{}{}
		out = append(out, sid)
	}
	if assignment, err := s.assignments.Assignment(ctx, id); err == nil && !assignment.Config.IsSQLNull() {
		if cfg, decErr := assignment.Config.Decode[model.RunConfig](); decErr == nil {
			add(cfg.AgentLoopSessionID)
		} else {
			xlog.WithError(zerolog.Ctx(ctx).Warn().Str("runID", string(id)), decErr).Msg("Failed to decode assignment config while collecting Run agent sessions")
		}
	} else if err != nil && !errors.Is(err, errors.ErrNotFound) {
		xlog.WithError(zerolog.Ctx(ctx).Warn().Str("runID", string(id)), err).Msg("Failed to read assignment while collecting Run agent sessions")
	}
	if run, err := s.store.Run(ctx, id); err == nil && !run.Config.IsSQLNull() {
		if cfg, decErr := run.Config.Decode[model.RunConfig](); decErr == nil {
			add(cfg.AgentLoopSessionID)
		} else {
			xlog.WithError(zerolog.Ctx(ctx).Warn().Str("runID", string(id)), decErr).Msg("Failed to decode workflow run config while collecting Run agent sessions")
		}
	} else if err != nil && !errors.Is(err, errors.ErrNotFound) {
		xlog.WithError(zerolog.Ctx(ctx).Warn().Str("runID", string(id)), err).Msg("Failed to read workflow run while collecting Run agent sessions")
	}
	if factsContent, found, err := s.store.RunFacts(ctx, id); err == nil && found {
		var facts model.RunFacts
		if json.Unmarshal([]byte(factsContent.Data), &facts) == nil && facts.AgentLoopSessionID != "" {
			add(base.AgentSessionID(facts.AgentLoopSessionID))
		}
	} else if err != nil && !errors.Is(err, errors.ErrNotFound) {
		xlog.WithError(zerolog.Ctx(ctx).Warn().Str("runID", string(id)), err).Msg("Failed to read run facts while collecting Run agent sessions")
	}
	if entries, err := s.agents.Store().RunEntries(ctx, id); err == nil {
		for _, entry := range entries {
			add(entry.SessionID)
		}
	} else if !errors.Is(err, errors.ErrNotFound) {
		xlog.WithError(zerolog.Ctx(ctx).Warn().Str("runID", string(id)), err).Msg("Failed to read agent run entries while collecting Run agent sessions")
	}
	return out
}

func (s *Service) cleanupUnreferencedRunAgentSessions(ctx context.Context, sessions []base.AgentSessionID) {
	if s.agents == nil || len(sessions) == 0 {
		return
	}
	for _, sid := range sessions {
		s.cleanupSingleRunAgentSession(ctx, sid)
	}
}

func (s *Service) cleanupSingleRunAgentSession(ctx context.Context, sid base.AgentSessionID) {
	if s.assignments != nil {
		unlock := s.assignments.LockAgentSession(sid)
		defer unlock()
	}
	if s.agents.Active(sid) {
		return
	}
	sess, err := s.agents.Store().Session(ctx, sid)
	if err != nil {
		if !errors.Is(err, errors.ErrNotFound) {
			xlog.WithError(zerolog.Ctx(ctx).Warn().Str("sessionID", string(sid)), err).Msg("Failed to inspect Run agent session during cleanup")
		}
		return
	}
	if sess.Scope == nil || *sess.Scope != "run" {
		return
	}
	referenced, err := s.isAgentSessionReferenced(ctx, sid)
	if err != nil {
		xlog.WithError(zerolog.Ctx(ctx).Warn().Str("sessionID", string(sid)), err).Msg("Failed to check references for Run agent session during cleanup")
		return
	}
	if referenced {
		return
	}
	if s.agents.Active(sid) {
		return
	}
	if err := s.agents.Store().Delete(ctx, sid); err != nil && !errors.Is(err, errors.ErrNotFound) {
		xlog.WithError(zerolog.Ctx(ctx).Warn().Str("sessionID", string(sid)), err).Msg("Failed to delete unreferenced Run agent session")
	}
}

func (s *Service) isAgentSessionReferenced(ctx context.Context, sid base.AgentSessionID) (bool, error) {
	if s.assignments != nil {
		hasAsgn, err := s.assignments.HasAssignmentForAgentSession(ctx, sid)
		if err != nil || hasAsgn {
			return hasAsgn, err
		}
	}
	hasCfg, err := s.store.HasRunWithConfigField(ctx, "agentLoopSessionID", string(sid))
	if err != nil || hasCfg {
		return hasCfg, err
	}
	hasFacts, err := s.store.HasRunFactsContaining(ctx, string(sid))
	if err != nil || hasFacts {
		return hasFacts, err
	}
	entryRunIDs, err := s.agents.Store().SessionRunIDs(ctx, sid)
	if err != nil {
		return true, err
	}
	if len(entryRunIDs) > 0 {
		recorded, err := s.store.RecordedIDs(ctx, entryRunIDs)
		if err != nil {
			return true, err
		}
		if len(recorded) > 0 {
			return true, nil
		}
	}
	return false, nil
}

// AgentSession returns independent Agent context information.
func (s *Service) AgentSession(ctx context.Context, id base.AgentSessionID) (agentmodel.Session, error) {
	return s.agents.Store().Session(ctx, id)
}

// AgentEntries paginates messages by sequence within the Agent session.
func (s *Service) AgentEntries(ctx context.Context, id base.AgentSessionID, input base.AgentEntryID, after int64, before int64, limit int) ([]agentmodel.Entry, error) {
	if _, err := s.AgentSession(ctx, id); err != nil {
		return nil, err
	}
	return s.agents.Store().Entries(ctx, id, input, after, before, limit)
}

// AgentEntry reads a message by global ID, retaining its actual SessionID.
func (s *Service) AgentEntry(ctx context.Context, entryID base.AgentEntryID) (agentmodel.Entry, error) {
	row, err := s.agents.Store().Entry(ctx, entryID)
	return row, err
}

// AgentContent verifies session ownership before assembling the message body.
func (s *Service) AgentContent(ctx context.Context, id base.AgentSessionID, contentID base.TraceContentID) (trace.Content, error) {
	c, err := s.agents.Store().Content(ctx, contentID)
	if err == nil && c.AgentSessionID != id {
		return c, errors.ErrNotFound
	}
	return c, err
}

// AgentContents reads session bodies in bulk, returning only bodies belonging to that session.
func (s *Service) AgentContents(ctx context.Context, id base.AgentSessionID, ids []base.TraceContentID) (map[base.TraceContentID]trace.Content, error) {
	return s.agents.Store().Contents(ctx, id, ids)
}

// AgentSessions paginates independent Agent sessions.
func (s *Service) AgentSessions(ctx context.Context, after base.AgentSessionID, before string, limit int) ([]agentmodel.Session, error) {
	return s.agents.Store().Sessions(ctx, after, before, limit)
}
