// Package outbox manages bulk and scheduled sends, candidate content snapshots, draft governance, and explicit retries.
package outbox

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/channelclient"
	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

const (
	// maxCandidates is the maximum number of candidates per task.
	maxCandidates = 10
)

// ChannelCaller provides Channel availability and calls without owning the send queue.
type ChannelCaller interface {
	IsOnline(base.ChannelID) bool
	CallTool(context.Context, model.ToolInvocation, func(model.ToolFrame) error) (jsontext.Value, error)
}

// Publisher publishes only persisted facts; no injection means no events.
type Publisher interface {
	Publish(context.Context, event.Event) (event.PublishResult, error)
}

// Service delegates database transactions, execution queues, and timed scheduling to explicit owners.
type Service struct {
	accounts Accounts
	start    sync.Once
	close    sync.Once
	store    *db.Store
	channels ChannelCaller

	publisher Publisher
	timeout   time.Duration
	queue     *OutboxQueue
	scheduler *OutboxScheduler
}

// Accounts rechecks an automatic sender's real principal immediately before external delivery.
type Accounts interface {
	Get(context.Context, string) (*auth.Principal, error)
}

// SetAccounts supplies current credentials before dispatch starts.
func (s *Service) SetAccounts(accounts Accounts) { s.accounts = accounts }

// New assembles the send service, persistent queue, and timed scheduler; no background work starts before Start.
func New(store *db.Store, channels ChannelCaller, timeout time.Duration, publisher Publisher) *Service {
	s := &Service{store: store, channels: channels, timeout: timeout, publisher: publisher}
	s.queue = NewQueue(store, s)
	s.scheduler = NewScheduler(store, s)
	return s
}

// Initialize marks previously interrupted in-flight targets failed, retaining known results without automatic replay.
func (s *Service) Initialize(ctx context.Context) error { return s.store.InterruptOutbox(ctx) }

// Start starts the send queue and timed task scheduler once.
func (s *Service) Start(ctx context.Context) {
	s.start.Do(func() { s.queue.Start(ctx); s.scheduler.Start(ctx) })
}

// Close stops scheduling and waits for in-flight sends to save results.
func (s *Service) Close() error {
	s.close.Do(func() { s.scheduler.Stop(); s.queue.Stop() })
	return nil
}

// CreateTask validates input, applies governance, and atomically commits the task, candidates, and targets.
func (s *Service) CreateTask(ctx context.Context, draft model.OutboxDraft) (*model.Outbox, error) {
	if len(draft.Targets) < 1 || len(draft.Targets) > 10000 || len(draft.Candidates) < 1 || len(draft.Candidates) > maxCandidates {
		return nil, errors.ErrInvalidArgument
	}
	if draft.Priority < 0 || draft.Priority > 100 {
		return nil, errors.ErrInvalidArgument
	}
	if draft.Requested != model.OutboxRequestedSend && draft.Requested != model.OutboxRequestedDraft {
		return nil, errors.ErrInvalidArgument.New("requested must be send or draft.")
	}
	if !model.IsValidOutboxAuthorKind(draft.AuthorKind) {
		return nil, errors.ErrInvalidArgument.New("authorKind is invalid.")
	}
	if draft.AuthorKind != model.OutboxAuthorPrincipal && strings.TrimSpace(draft.Reason) == "" {
		return nil, errors.ErrInvalidArgument.New("reason is required for non-principal authors.")
	}
	if draft.AuthorChoice != nil && (*draft.AuthorChoice < 0 || *draft.AuthorChoice >= int64(len(draft.Candidates))) {
		return nil, errors.ErrInvalidArgument.New("authorChoice is out of range.")
	}
	opts, err := model.ParsePayload(draft.Options)
	if err != nil {
		return nil, errors.ErrInvalidArgument.New(err.Error())
	}
	var firstContents []channelclient.SendContent
	for i, candidate := range draft.Candidates {
		if len(draft.Targets) > 1 && model.HasMultiTargetForbiddenFields(candidate.Contents) {
			return nil, errors.ErrInvalidArgument.New("Multi-target sends cannot include replyToMessageID or mentions.")
		}
		sendContents, err := validateCandidate(candidate.Contents, opts.Bytes())
		if err != nil {
			return nil, err
		}
		if i == 0 {
			firstContents = sendContents[:1]
		}
		if err := validateAssessments(candidate.Assessments); err != nil {
			return nil, err
		}
	}
	channels := map[string]bool{}
	for _, t := range draft.Targets {
		if err := channelclient.ValidateSendRequest(channelclient.SendReq{
			SessionID:       t.SessionID,
			SubsessionID:    t.SubsessionID,
			AnchorMessageID: t.AnchorMessageID,
			Contents:        firstContents,
			Options:         opts.Bytes(),
		}); err != nil {
			return nil, err
		}
		if !channels[t.ChannelID] {
			if err := s.externalChannel(ctx, t.ChannelID); err != nil {
				return nil, err
			}
			channels[t.ChannelID] = true
		}
	}
	candidates, err := encodeCandidates(draft.Candidates)
	if err != nil {
		return nil, err
	}
	var triggerSnap sqltype.JSON
	if draft.TriggerSnapshot != nil {
		triggerSnap, err = sqltype.EncodeJSON(draft.TriggerSnapshot)
		if err != nil {
			return nil, errors.ErrInvalidArgument.Wrap(err, "Invalid trigger snapshot.")
		}
	}
	task := &model.Outbox{
		Name:                 draft.Name,
		Requested:            draft.Requested,
		AuthorKind:           draft.AuthorKind,
		AuthorID:             draft.AuthorID,
		Reason:               draft.Reason,
		AuthorChoice:         draft.AuthorChoice,
		Options:              opts,
		Priority:             draft.Priority,
		ScheduledAt:          draft.ScheduledAt,
		Subject:              draft.Subject,
		RunID:                draft.RunID,
		AutomationID:         draft.AutomationID,
		BotID:                draft.BotID,
		ExpectedBotStopEpoch: draft.BotStopEpoch,
		Revision:             1,
		TriggerChannelID:     draft.Trigger.ChannelID,
		TriggerSessionID:     draft.Trigger.SessionID,
		TriggerMessageID:     draft.Trigger.MessageID,
		TriggerSnapshot:      triggerSnap,
	}
	for i := range candidates {
		candidates[i].AuthorKind = draft.AuthorKind
		candidates[i].AuthorID = draft.AuthorID
	}
	task.Status, task.HoldReason, task.SelectedCandidate, err = s.evaluate(ctx, draft)
	if err != nil {
		return nil, err
	}
	superseded, err := s.store.CreateOutbox(ctx, task, draft.Targets, candidates)
	if err != nil {
		return nil, err
	}
	if task.Status == model.OutboxStatusDraft {
		s.publishDrafted(ctx, *task)
	}
	for _, old := range superseded {
		s.publishFinished(ctx, old)
	}
	switch task.Status {
	case model.OutboxStatusScheduled:
		s.scheduler.Wakeup()
	case model.OutboxStatusPending:
		for channel := range channels {
			s.queue.Notify(channel)
		}
	}
	return task, nil
}

// evaluate applies governance to outbox drafts and sends; requested=draft or policy_draft always yields a draft.
func (s *Service) evaluate(_ context.Context, draft model.OutboxDraft) (string, string, *int64, error) {
	if draft.Requested == model.OutboxRequestedDraft || draft.HoldReason == model.OutboxHoldPolicyDraft {
		return model.OutboxStatusDraft, cmp.Or(draft.HoldReason, model.OutboxHoldApprovalRequired), nil, nil
	}
	if !draft.Authorized && draft.AuthorKind != model.OutboxAuthorPrincipal {
		return model.OutboxStatusDraft, model.OutboxHoldNotAuthorized, nil, nil
	}
	if len(draft.Candidates) > 1 && draft.AuthorChoice == nil {
		return model.OutboxStatusDraft, model.OutboxHoldNeedsSelection, nil, nil
	}
	selected := int64(0)
	if draft.AuthorChoice != nil {
		selected = *draft.AuthorChoice
	}
	return model.OutboxSendStatus(draft.ScheduledAt, time.Now()), "", &selected, nil
}

// encodeCandidates encodes input candidates as persisted rows; empty assessment snapshots become SQL NULL.
func encodeCandidates(values []model.OutboxCandidateDraft) ([]model.OutboxCandidate, error) {
	rows := make([]model.OutboxCandidate, len(values))
	for i, value := range values {
		contents, err := sqltype.EncodeJSON(value.Contents)
		if err != nil {
			return nil, err
		}
		digest, err := model.ComputeCandidateDigest(value.Contents, value.Rationale, 1)
		if err != nil {
			return nil, err
		}
		row := model.OutboxCandidate{Contents: contents, Rationale: value.Rationale, EditVersion: 1, ContentDigest: digest}
		if len(value.Assessments) > 0 {
			assessments, err := sqltype.EncodeJSON(value.Assessments)
			if err != nil {
				return nil, err
			}
			row.Assessments = assessments
		}
		rows[i] = row
	}
	return rows, nil
}

// validateAssessments requires every assessment to include its source, dimension, scale, basis, input scope, and output time.
func validateAssessments(values []model.OutboxAssessment) error {
	for _, value := range values {
		if strings.TrimSpace(value.Scorer.Kind) == "" || strings.TrimSpace(value.Scorer.ID) == "" ||
			strings.TrimSpace(value.Dimension) == "" || strings.TrimSpace(value.Scale) == "" ||
			strings.TrimSpace(value.Basis) == "" || len(value.Inputs) == 0 || value.ProducedAt.IsZero() {
			return errors.ErrInvalidArgument.New("Each assessment needs scorer, dimension, scale, basis, inputs and producedAt.")
		}
	}
	return nil
}

// GetTask validates the ID and reads the task without loading candidates or targets.
func (s *Service) GetTask(ctx context.Context, id string) (*model.Outbox, error) {
	if err := base.OutboxID(id).Validate(); err != nil {
		return nil, err
	}
	return s.store.OutboxTask(ctx, id)
}

// GetTaskWithTargets reads the task, candidates, and all targets in ascending position order.
func (s *Service) GetTaskWithTargets(ctx context.Context, id string) (model.OutboxDetail, error) {
	if err := base.OutboxID(id).Validate(); err != nil {
		return model.OutboxDetail{}, err
	}
	return s.store.OutboxTaskWithTargets(ctx, id)
}

// ListTasks validates pagination and status filters and queries globally shared tasks.
func (s *Service) ListTasks(ctx context.Context, f model.OutboxFilter) ([]model.Outbox, int64, error) {
	if err := validateFilter(f); err != nil {
		return nil, 0, err
	}
	return s.store.ListOutbox(ctx, f)
}

// ListTargets validates the task ID and paginates targets.
func (s *Service) ListTargets(ctx context.Context, outboxID, status string, page model.Page) ([]model.OutboxTarget, int64, error) {
	if _, err := s.GetTask(ctx, outboxID); err != nil {
		return nil, 0, err
	}
	if status != "" && !isValidTargetStatus(status) {
		return nil, 0, errors.ErrInvalidArgument
	}
	return s.store.ListOutboxTargets(ctx, outboxID, status, page)
}

// ApproveTask approves a draft using optimistic revision, idempotent requestID, and candidate digest verification, then wakes the queue or scheduler.
func (s *Service) ApproveTask(ctx context.Context, id string, in model.OutboxApproveInput) (*model.Outbox, error) {
	if err := base.OutboxID(id).Validate(); err != nil {
		return nil, err
	}
	task, changed, err := s.store.ApproveOutbox(ctx, id, in)
	if err != nil {
		return nil, err
	}
	if !changed {
		return &task, nil
	}
	s.publishUpdated(ctx, task)
	if task.Status == model.OutboxStatusScheduled {
		s.scheduler.Wakeup()
		return &task, nil
	}
	pending, err := s.store.OutboxTargetsByStatus(ctx, id, model.OutboxTargetStatusPending)
	if err != nil {
		return &task, nil
	}
	for _, target := range pending {
		s.queue.Notify(target.ChannelID)
	}
	s.queue.Wakeup()
	return &task, nil
}

// DiscardTask discards a draft, returns the canceled task, and publishes a terminal event.
func (s *Service) DiscardTask(ctx context.Context, id string) (*model.Outbox, error) {
	if err := base.OutboxID(id).Validate(); err != nil {
		return nil, err
	}
	commit, err := s.store.DiscardOutbox(ctx, id)
	if err != nil {
		return nil, err
	}
	if commit.Terminal {
		s.publishFinished(ctx, commit.Task)
	}
	return &commit.Task, nil
}

// UpdateCandidate updates a principal's working candidate in place using expectedCandidateDigest (and optional expectedEditVersion) CAS.
func (s *Service) UpdateCandidate(ctx context.Context, id string, position int64, actorID string, contents []model.OutboxContentItem, rationale, expectedDigest string, expectedEditVersion *int64) (*model.OutboxCandidate, error) {
	task, err := s.GetTask(ctx, id)
	if err != nil {
		return nil, err
	}
	if task.TotalCount > 1 && model.HasMultiTargetForbiddenFields(contents) {
		return nil, errors.ErrInvalidArgument.New("Multi-target sends cannot include replyToMessageID or mentions.")
	}
	if _, err := validateCandidate(contents, task.Options.Bytes()); err != nil {
		return nil, err
	}
	encoded, err := sqltype.EncodeJSON(contents)
	if err != nil {
		return nil, err
	}
	updated, err := s.store.UpdateOutboxCandidate(ctx, task.ID, position, actorID, encoded, rationale, expectedDigest, expectedEditVersion)
	if err != nil {
		return nil, err
	}
	snapshot := *task
	snapshot.UpdatedAt = time.Now()
	s.publishUpdated(ctx, snapshot)
	return updated, nil
}

// ResolveTask manually resolves an uncertain or partially delivered outbox task.
func (s *Service) ResolveTask(ctx context.Context, id string, in model.OutboxResolveInput) (model.OutboxResolveResult, error) {
	if err := base.OutboxID(id).Validate(); err != nil {
		return model.OutboxResolveResult{}, err
	}
	res, err := s.store.ResolveOutbox(ctx, id, in)
	if err != nil {
		return model.OutboxResolveResult{}, err
	}
	if res.Draft != nil {
		s.publishDrafted(ctx, *res.Draft)
	}
	return res, nil
}

// HydrateTasks batch-loads targets, Bot names, Channel names/types/online status, Session names/types, and content previews for list and detail responses.
func (s *Service) HydrateTasks(ctx context.Context, tasks []model.Outbox, preloadedTargets map[string][]model.OutboxTarget) (model.OutboxHydration, error) {
	out := model.OutboxHydration{
		BotNames:        map[string]string{},
		Targets:         map[string][]model.OutboxTarget{},
		TargetUI:        map[model.SessionRef]model.OutboxTargetHydration{},
		Channels:        map[string]model.OutboxTargetHydration{},
		ContentPreviews: map[string]string{},
	}
	if len(tasks) == 0 {
		return out, nil
	}
	var missingTargetIDs []string
	var taskIDs []string
	var botIDs []base.BotID
	for _, t := range tasks {
		if t.ID != "" {
			taskIDs = append(taskIDs, t.ID)
		}
		if t.BotID != "" {
			botIDs = append(botIDs, base.BotID(t.BotID))
		}
		if targets, ok := preloadedTargets[t.ID]; ok {
			out.Targets[t.ID] = targets
		} else {
			missingTargetIDs = append(missingTargetIDs, t.ID)
		}
	}
	if len(missingTargetIDs) > 0 {
		loaded, err := s.store.OutboxTargetsByOutboxIDs(ctx, missingTargetIDs)
		if err != nil {
			return out, err
		}
		maps.Copy(out.Targets, loaded)
	}
	if len(taskIDs) > 0 {
		candidatesByTask, err := s.store.OutboxCandidatesByOutboxIDs(ctx, taskIDs)
		if err != nil {
			return out, err
		}
		for _, t := range tasks {
			if preview := pickOutboxContentPreview(t, candidatesByTask[t.ID]); preview != "" {
				out.ContentPreviews[t.ID] = preview
			}
		}
	}
	if len(botIDs) > 0 {
		bots, err := s.store.BotsByIDs(ctx, botIDs)
		if err != nil {
			return out, err
		}
		for id, b := range bots {
			out.BotNames[string(id)] = b.Name
		}
	}
	var channelIDs []base.ChannelID
	var sessionRefs []model.SessionRef
	for _, targets := range out.Targets {
		for _, target := range targets {
			chID := base.ChannelID(target.ChannelID)
			channelIDs = append(channelIDs, chID)
			sessionRefs = append(sessionRefs, model.SessionRef{ChannelID: chID, SessionID: target.SessionID})
		}
	}
	channels, err := s.store.ChannelsByIDs(ctx, channelIDs)
	if err != nil {
		return out, err
	}
	displays, err := s.store.ResolveOutboxSessionDisplays(ctx, sessionRefs)
	if err != nil {
		return out, err
	}
	for chID, ch := range channels {
		online := s.channels != nil && s.channels.IsOnline(chID)
		out.Channels[string(chID)] = model.OutboxTargetHydration{
			ChannelName:   cmp.Or(ch.Name, ch.DisplayName, ch.AccountID),
			ChannelType:   ch.ChannelType,
			ChannelOnline: online,
		}
	}
	for _, ref := range sessionRefs {
		h := out.Channels[string(ref.ChannelID)]
		if disp, ok := displays[ref]; ok {
			h.SessionName = disp.Name
			h.SessionType = disp.Type
		}
		out.TargetUI[ref] = h
	}
	return out, nil
}

func pickOutboxContentPreview(task model.Outbox, candidates []model.OutboxCandidate) string {
	if len(candidates) == 0 {
		return ""
	}
	chosen := candidates[0]
	var preferred *int64
	if task.SelectedCandidate != nil {
		preferred = task.SelectedCandidate
	} else if task.AuthorChoice != nil {
		preferred = task.AuthorChoice
	}
	if preferred != nil {
		for _, c := range candidates {
			if c.Position == *preferred {
				chosen = c
				break
			}
		}
	}
	items, err := chosen.Contents.Decode[[]model.OutboxContentItem]()
	if err != nil {
		return ""
	}
	return model.BuildOutboxContentPreview(items)
}

// AddCandidate appends a candidate from a user edit without changing old candidates.
func (s *Service) AddCandidate(ctx context.Context, id string, contents []model.OutboxContentItem, rationale, authorKind, authorID string) (*model.OutboxCandidate, error) {
	task, err := s.GetTask(ctx, id)
	if err != nil {
		return nil, err
	}
	if task.TotalCount > 1 && model.HasMultiTargetForbiddenFields(contents) {
		return nil, errors.ErrInvalidArgument.New("Multi-target sends cannot include replyToMessageID or mentions.")
	}
	if _, err := validateCandidate(contents, task.Options.Bytes()); err != nil {
		return nil, err
	}
	encoded, err := sqltype.EncodeJSON(contents)
	if err != nil {
		return nil, err
	}
	digest, err := model.ComputeCandidateDigest(contents, rationale, 1)
	if err != nil {
		return nil, err
	}
	candidate := &model.OutboxCandidate{OutboxID: task.ID, Contents: encoded, Rationale: rationale, AuthorKind: authorKind, AuthorID: authorID, EditVersion: 1, ContentDigest: digest}
	if err := s.store.AddOutboxCandidate(ctx, candidate); err != nil {
		return nil, err
	}
	snapshot := *task
	snapshot.UpdatedAt = time.Now()
	s.publishUpdated(ctx, snapshot)
	return candidate, nil
}

// CancelTask cancels a task, returning the actual canceled target count and resulting task.
func (s *Service) CancelTask(ctx context.Context, id string) (int64, *model.Outbox, error) {
	if err := base.OutboxID(id).Validate(); err != nil {
		return 0, nil, err
	}
	count, commit, err := s.store.CancelOutbox(ctx, id)
	if err != nil {
		return 0, nil, err
	}
	if commit.Terminal {
		s.publishFinished(ctx, commit.Task)
	}
	return count, &commit.Task, nil
}

// RetryTask creates and returns a new task from failed targets; repeated requests return the same successor.
func (s *Service) RetryTask(ctx context.Context, id string) (*model.Outbox, error) {
	if err := base.OutboxID(id).Validate(); err != nil {
		return nil, err
	}
	next, created, err := s.store.RetryOutbox(ctx, id)
	if err == nil && created {
		s.publishUpdated(ctx, *next)
		s.queue.Wakeup()
	}
	return next, err
}

// UpdateScheduledTask allows name or execution time changes only for scheduled tasks and wakes the scheduler.
func (s *Service) UpdateScheduledTask(ctx context.Context, id string, at *time.Time, name *string) error {
	if _, err := s.GetTask(ctx, id); err != nil {
		return err
	}
	if at != nil && !at.After(time.Now()) {
		return errors.ErrInvalidArgument.New("Schedule must be in the future.")
	}
	if err := s.store.UpdateOutboxSchedule(ctx, id, at, name); err != nil {
		return err
	}
	if updated, err := s.GetTask(ctx, id); err == nil && updated != nil {
		s.publishUpdated(ctx, *updated)
	}
	s.scheduler.Wakeup()
	return nil
}

// externalChannel requires an existing Channel for each send target.
func (s *Service) externalChannel(ctx context.Context, id string) error {
	_, err := s.store.Channel(ctx, id)
	if err != nil {
		return err
	}

	return nil
}

// publishDrafted publishes outbox.drafted after persistence; failures are logged without affecting state.
func (s *Service) publishDrafted(ctx context.Context, task model.Outbox) {
	payload := model.OutboxDrafted{OutboxID: task.ID, AuthorKind: task.AuthorKind, AuthorID: task.AuthorID, AutomationID: task.AutomationID, BotID: task.BotID, HoldReason: task.HoldReason, SessionRef: s.sessionRef(ctx, task)}
	s.publish(ctx, event.OutboxDrafted, task, payload)
}

// publishUpdated publishes outbox.updated after intermediate state or candidate mutations; failures are logged without affecting state.
func (s *Service) publishUpdated(ctx context.Context, task model.Outbox) {
	payload := model.OutboxUpdated{
		OutboxID:     task.ID,
		Status:       task.Status,
		Revision:     task.Revision,
		AuthorKind:   task.AuthorKind,
		AuthorID:     task.AuthorID,
		RunID:        task.RunID,
		AutomationID: task.AutomationID,
		BotID:        task.BotID,
		HoldReason:   task.HoldReason,
		SessionRef:   s.sessionRef(ctx, task),
	}
	s.publish(ctx, event.OutboxUpdated, task, payload)
}

// publishFinished publishes outbox.finished after terminal state; failures are logged without affecting state.
func (s *Service) publishFinished(ctx context.Context, task model.Outbox) {
	if !model.IsTerminalOutboxStatus(task.Status) {
		return
	}
	payload := model.OutboxFinished{OutboxID: task.ID, Status: task.Status, AuthorKind: task.AuthorKind, AuthorID: task.AuthorID, RunID: task.RunID, AutomationID: task.AutomationID, BotID: task.BotID, SessionRef: s.sessionRef(ctx, task)}
	s.publish(ctx, event.OutboxFinished, task, payload)
}

// publish sends a notification without a ChannelID after the Outbox state is saved.
func (s *Service) publish(ctx context.Context, name string, task model.Outbox, payload any) {
	if s.publisher == nil {
		return
	}
	data, err := json.Marshal(payload, base.LocalTimes)
	if err != nil {
		zerolog.Ctx(ctx).Warn().Str("outboxID", task.ID).Str("type", name).Msg("Outbox event encoding failed")
		return
	}
	if _, err := s.publisher.Publish(ctx, event.Event{Type: name, Time: task.UpdatedAt, Data: jsontext.Value(data)}); err != nil {
		zerolog.Ctx(ctx).Warn().Str("outboxID", task.ID).Str("type", name).Msg("Outbox event publish failed")
	}
}

// sessionRef prefers the trigger session, falling back to the first target session; it serves routing only, never authorization.
func (s *Service) sessionRef(ctx context.Context, task model.Outbox) *model.SessionRef {
	if task.TriggerChannelID != "" && task.TriggerSessionID != "" {
		return &model.SessionRef{ChannelID: base.ChannelID(task.TriggerChannelID), SessionID: task.TriggerSessionID}
	}
	target, err := s.store.FirstOutboxTarget(ctx, task.ID)
	if err != nil || target == nil {
		return nil
	}
	return &model.SessionRef{ChannelID: base.ChannelID(target.ChannelID), SessionID: target.SessionID}
}

// validateFilter checks pagination, task statuses, author kind, and the Channel required for a target session.
func validateFilter(f model.OutboxFilter) error {
	if _, err := f.Page.PageSize(); err != nil {
		return err
	}
	if len(f.Statuses) > 0 {
		for _, status := range f.Statuses {
			if !model.IsValidOutboxStatus(status) {
				return errors.ErrInvalidArgument
			}
		}
	}
	if f.AuthorKind != "" && !model.IsValidOutboxAuthorKind(f.AuthorKind) {
		return errors.ErrInvalidArgument
	}
	if f.Requested != "" && f.Requested != model.OutboxRequestedSend && f.Requested != model.OutboxRequestedDraft {
		return errors.ErrInvalidArgument.New("requested must be send or draft.")
	}
	if len(f.Q) > 200 {
		return errors.ErrInvalidArgument.New("q must be at most 200 bytes.")
	}
	if f.SessionID != "" && f.ChannelID == "" {
		return errors.ErrInvalidArgument.New("sessionID requires channelID.")
	}
	return nil
}

// isValidTargetStatus validates target status filters.
func isValidTargetStatus(status string) bool {
	switch status {
	case model.OutboxTargetStatusPending, model.OutboxTargetStatusRunning, model.OutboxTargetStatusDone, model.OutboxTargetStatusFailed, model.OutboxTargetStatusDeniedByPlugin, model.OutboxTargetStatusCanceled:
		return true
	}
	return false
}

// resolveMedia assembles the request at send time, passing media references unchanged and retaining body, mention, and reply fields.
func (s *Service) resolveMedia(ctx context.Context, c model.OutboxContentItem) (channelclient.SendContent, error) {
	req := channelclient.SendContent{Type: c.Type, Content: c.Content, Mentions: c.Mentions, ReplyToMessageID: c.ReplyToMessageID}
	if slices.Contains([]string{base.MessageTypeImage, base.MessageTypeVoice, base.MessageTypeVideo, base.MessageTypeFile, base.MessageTypeSticker}, c.Type) && strings.HasPrefix(c.Content, "media://") {
		u, err := s.sendURL(ctx, c.Content)
		if err != nil {
			return req, err
		}
		req.Content = u
	}
	for _, m := range c.Media {
		u, err := s.sendURL(ctx, m.URL)
		if err != nil {
			return req, err
		}
		req.Media = append(req.Media, channelclient.SendMedia{URL: u, Type: m.Type, Name: m.Name, MIMEType: m.MIMEType, Size: m.Size})
	}
	return req, nil
}

// sendURL passes media:// references and public http(s) URLs unchanged without issuing download URLs; the target Channel reads them with SDK OpenFile.
// Execution checks syntax only, keeping expiring signatures out of scheduling snapshots.
func (s *Service) sendURL(_ context.Context, raw string) (string, error) {
	if base.ValidateMediaURL(raw) != nil {
		return "", errors.ErrInvalidArgument
	}
	return raw, nil
}

func toSendContents(items []model.OutboxContentItem) []channelclient.SendContent {
	contents := make([]channelclient.SendContent, len(items))
	for i, c := range items {
		var media []channelclient.SendMedia
		if len(c.Media) > 0 {
			media = make([]channelclient.SendMedia, len(c.Media))
			for j, m := range c.Media {
				media[j] = channelclient.SendMedia{URL: m.URL, Type: m.Type, Name: m.Name, MIMEType: m.MIMEType, Size: m.Size}
			}
		}
		contents[i] = channelclient.SendContent{
			Type:             c.Type,
			Content:          c.Content,
			Media:            media,
			Mentions:         c.Mentions,
			ReplyToMessageID: c.ReplyToMessageID,
		}
	}
	return contents
}

// validateCandidate delegates content and options validation to channelclient.ValidateSendRequest
// and enforces a target-independent 1 MiB candidate size limit shared by CreateTask and AddCandidate.
func validateCandidate(contents []model.OutboxContentItem, options jsontext.Value) ([]channelclient.SendContent, error) {
	sendContents := toSendContents(contents)
	req := channelclient.SendReq{
		SessionID: "candidate",
		Contents:  sendContents,
		Options:   options,
	}
	if err := channelclient.ValidateSendRequest(req); err != nil {
		return nil, err
	}
	encoded, err := sqltype.EncodeJSON(map[string]any{"contents": contents, "options": options})
	if err != nil {
		return nil, errors.ErrInvalidArgument.Wrap(err, "Invalid message JSON.")
	}
	if len(encoded.Bytes()) > 1<<20 {
		return nil, errors.ErrInvalidArgument.New("Message contents exceed 1 MiB.")
	}
	return sendContents, nil
}
