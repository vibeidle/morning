package http

import (
	"encoding/json/jsontext"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/model"
)

// OutboxTaskResp is a task summary; details add candidates/options/targets.
type OutboxTaskResp struct {
	// ID is the local resource identity.
	ID string `json:"id"`

	// Name is the resource's display name.
	Name string `json:"name"`

	// Status is the task's current status.
	Status string `json:"status" enums:"draft,scheduled,pending,running,done,failed,partial,canceled"`

	// Requested is the author's intent: send or draft.
	Requested string `json:"requested" enums:"send,draft"`

	// AuthorKind is the author type.
	AuthorKind string `json:"authorKind" enums:"run,chat_turn,external_agent,principal"`

	// AuthorID is the author identity; for principal authors, it is an administrator kind or API key ID.
	AuthorID string `json:"authorID"`

	// Reason is the reason for authoring; required for non-principal authors.
	Reason string `json:"reason"`

	// AuthorChoice is the author's suggested candidate index; absent if none is supplied.
	AuthorChoice *int64 `json:"authorChoice,omitempty" extensions:"x-nullable"`

	// SelectedCandidate is the candidate index actually sent; absent for drafts and fixed upon approval or automatic sending.
	SelectedCandidate *int64 `json:"selectedCandidate,omitempty" extensions:"x-nullable"`

	// HoldReason is why the task was downgraded to a draft; omitted while running.
	HoldReason string `json:"holdReason,omitempty" enums:"approval_required,not_authorized,needs_selection,policy_draft"`

	// CancelRequested is the cancellation intent; targets already started cannot be undone.
	CancelRequested bool `json:"cancelRequested"`

	// CancelReason is the resource cancellation reason: user, superseded, or bot_disabled; omitted if not canceled.
	CancelReason string `json:"cancelReason,omitempty" enums:"user,superseded,bot_disabled"`

	// Priority ranges from 0 to 100, with higher values first; it does not preempt in-flight calls.
	Priority int `json:"priority"`

	// ScheduledAt is the requested earliest send time.
	ScheduledAt *time.Time `json:"scheduledAt,omitempty"`

	// TotalCount is the total target count fixed at creation.
	TotalCount int64 `json:"totalCount"`

	// DoneCount is the number of successful targets.
	DoneCount int64 `json:"doneCount"`

	// FailedCount is the number of failed targets or targets with unknown results.
	FailedCount int64 `json:"failedCount"`

	// CanceledCount is the number of canceled targets.
	CanceledCount int64 `json:"canceledCount"`

	// Subject is the submitting principal, used only for auditing and filtering.
	Subject string `json:"subject,omitempty"`

	// RunID is the originating Run; empty if there is none.
	RunID string `json:"runID,omitempty"`

	// AutomationID is the originating Automation; empty if there is none.
	AutomationID string `json:"automationID,omitempty"`

	// BotID is the owning Bot; empty if there is none.
	BotID string `json:"botID,omitempty"`

	// BotName is the hydrated display name of the owning Bot.
	BotName string `json:"botName,omitempty"`

	// ContentPreview is a concise single-line preview of the primary candidate content for list display.
	ContentPreview string `json:"contentPreview,omitempty"`

	// Revision increments only when targets, schedule, or status change; candidate edits never increment it.
	Revision int64 `json:"revision"`

	// HasNewerDraft indicates a newer Run reached the candidate cap while a principal edit protected this draft.
	HasNewerDraft bool `json:"hasNewerDraft"`

	// Trigger contains any nonempty channelID, sessionID, or messageID and is omitted when all three are empty.
	Trigger *OutboxTriggerResp `json:"trigger,omitempty" extensions:"x-nullable"`

	// TriggerMessageURI is the canonical plural morning:// URI for the triggering message or session.
	TriggerMessageURI string `json:"triggerMessageURI,omitempty"`

	// TriggerSnapshot contains a redacted display summary of the triggering message.
	TriggerSnapshot *OutboxTriggerSnapshotResp `json:"triggerSnapshot,omitempty" extensions:"x-nullable"`

	// ApprovedBy is the human approver; empty for automatic sending.
	ApprovedBy string `json:"approvedBy,omitempty"`

	// ApprovedAt is the manual approval time; absent means not approved.
	ApprovedAt *time.Time `json:"approvedAt,omitempty" extensions:"x-nullable"`

	// ResolvedAt is when an uncertain or partial delivery was manually resolved.
	ResolvedAt *time.Time `json:"resolvedAt,omitempty" extensions:"x-nullable"`

	// ResolvedBy identifies the actor who manually resolved the task.
	ResolvedBy string `json:"resolvedBy,omitempty"`

	// ResolveAction is the manual resolution action taken.
	ResolveAction string `json:"resolveAction,omitempty" enums:"mark_resolved,create_remaining_draft"`

	// ResolveNote is the optional operator note recorded during resolution.
	ResolveNote string `json:"resolveNote,omitempty"`

	// ResolveDraftID is the replacement draft ID created by create_remaining_draft.
	ResolveDraftID string `json:"resolveDraftID,omitempty"`

	// RetryFromID is the direct retry predecessor; empty for the initial submission.
	RetryFromID *string `json:"retryFromID,omitempty"`

	// RootID is the retry chain's root identity; empty for the initial submission.
	RootID string `json:"rootID,omitempty"`

	// Candidates contains candidate content, returned in details sorted by position ascending.
	Candidates []OutboxCandidateResp `json:"candidates,omitempty"`

	// Options is the JSON object of source send options.
	Options jsontext.Value `json:"options,omitempty" swaggertype:"object"`

	// Targets contains task targets returned in details; a separate endpoint paginates the target list.
	Targets []OutboxTargetDetailResp `json:"targets,omitempty"`

	// CreatedAt is the creation time.
	CreatedAt time.Time `json:"createdAt"`

	// UpdatedAt is the last modification time.
	UpdatedAt time.Time `json:"updatedAt"`
}

// NewOutboxTaskResp converts a task summary; the detail handler adds candidates and targets.
func NewOutboxTaskResp(v model.Outbox) OutboxTaskResp {
	trigger := NewOutboxTriggerResp(v)
	revision := v.Revision
	if revision <= 0 {
		revision = 1
	}
	return OutboxTaskResp{
		ID:                v.ID,
		Name:              v.Name,
		Status:            v.Status,
		Requested:         v.Requested,
		AuthorKind:        v.AuthorKind,
		AuthorID:          v.AuthorID,
		Reason:            v.Reason,
		AuthorChoice:      v.AuthorChoice,
		SelectedCandidate: v.SelectedCandidate,
		HoldReason:        v.HoldReason,
		CancelRequested:   v.CancelRequested,
		CancelReason:      v.CancelReason,
		Priority:          v.Priority,
		ScheduledAt:       v.ScheduledAt,
		TotalCount:        v.TotalCount,
		DoneCount:         v.DoneCount,
		FailedCount:       v.FailedCount,
		CanceledCount:     v.CanceledCount,
		Subject:           v.Subject,
		RunID:             v.RunID,
		AutomationID:      v.AutomationID,
		BotID:             v.BotID,
		Revision:          revision,
		HasNewerDraft:     v.HasNewerDraft,
		Trigger:           trigger,
		TriggerMessageURI: formatOutboxTriggerURI(v),
		TriggerSnapshot:   decodeOutboxTriggerSnapshot(v),
		ApprovedBy:        v.ApprovedBy,
		ApprovedAt:        v.ApprovedAt,
		ResolvedAt:        v.ResolvedAt,
		ResolvedBy:        v.ResolvedBy,
		ResolveAction:     v.ResolveAction,
		ResolveNote:       v.ResolveNote,
		ResolveDraftID:    v.ResolveDraftID,
		RetryFromID:       v.RetryFromID,
		RootID:            v.RootID,
		CreatedAt:         v.CreatedAt,
		UpdatedAt:         v.UpdatedAt,
	}
}

// OutboxTriggerSnapshotResp is the redacted display summary of the triggering message.
type OutboxTriggerSnapshotResp struct {
	// SenderName is the redacted sender display name.
	SenderName string `json:"senderName,omitempty"`

	// Time is the triggering message timestamp.
	Time *time.Time `json:"time,omitempty" extensions:"x-nullable"`

	// Preview is the truncated triggering message preview.
	Preview string `json:"preview,omitempty"`
}

func formatOutboxTriggerURI(v model.Outbox) string {
	if v.TriggerChannelID == "" || v.TriggerSessionID == "" {
		return ""
	}
	if v.TriggerMessageID != "" {
		return uri.FormatMessageURI(v.TriggerChannelID, v.TriggerSessionID, v.TriggerMessageID)
	}
	return uri.FormatSessionURI(v.TriggerChannelID, v.TriggerSessionID)
}

func decodeOutboxTriggerSnapshot(v model.Outbox) *OutboxTriggerSnapshotResp {
	if v.TriggerSnapshot.IsSQLNull() || len(v.TriggerSnapshot.Bytes()) == 0 {
		return nil
	}
	snap, err := v.TriggerSnapshot.Decode[model.OutboxTriggerSnapshot]()
	if err != nil {
		return nil
	}
	if snap.SenderName == "" && snap.Preview == "" && snap.Time.IsZero() {
		return nil
	}
	resp := &OutboxTriggerSnapshotResp{SenderName: snap.SenderName, Preview: snap.Preview}
	if !snap.Time.IsZero() {
		t := snap.Time
		resp.Time = &t
	}
	return resp
}

// applyOutboxHydration attaches Bot display names, content previews, and hydrated targets to a task response.
func applyOutboxHydration(resp *OutboxTaskResp, h model.OutboxHydration) {
	if resp == nil {
		return
	}
	if resp.BotID != "" {
		resp.BotName = h.BotNames[resp.BotID]
	}
	if preview := h.ContentPreviews[resp.ID]; preview != "" {
		resp.ContentPreview = preview
	}
	if targets, ok := h.Targets[resp.ID]; ok {
		resp.Targets = make([]OutboxTargetDetailResp, len(targets))
		for i, target := range targets {
			resp.Targets[i] = NewHydratedOutboxTargetDetailResp(target, h)
		}
	}
}

// OutboxTriggerResp identifies the triggering message.
type OutboxTriggerResp struct {
	// ChannelID is the Channel containing the triggering message.
	ChannelID string `json:"channelID,omitempty"`

	// SessionID is the session containing the triggering message.
	SessionID string `json:"sessionID,omitempty"`

	// MessageID is the triggering message identity.
	MessageID string `json:"messageID,omitempty"`
}

// NewOutboxTriggerResp returns the trigger location, or nil if its Channel, session, and message IDs are all empty.
func NewOutboxTriggerResp(v model.Outbox) *OutboxTriggerResp {
	if v.TriggerChannelID == "" && v.TriggerSessionID == "" && v.TriggerMessageID == "" {
		return nil
	}
	return &OutboxTriggerResp{ChannelID: v.TriggerChannelID, SessionID: v.TriggerSessionID, MessageID: v.TriggerMessageID}
}

// OutboxCandidateResp is candidate content with its scoring context.
type OutboxCandidateResp struct {
	// Position is the zero-based candidate index, also used as candidate during approval.
	Position int64 `json:"position"`

	// Contents contains content to send in order.
	Contents []OutboxContentItemReq `json:"contents"`

	// Rationale is the candidate's authoring explanation; empty if not provided.
	Rationale string `json:"rationale,omitempty"`

	// Assessments contains scoring snapshots; the server neither sorts nor authorizes sending by score.
	Assessments []OutboxAssessmentReq `json:"assessments,omitempty"`

	// AuthorKind is the candidate author's type.
	AuthorKind string `json:"authorKind,omitempty"`

	// AuthorID is the candidate author's identity.
	AuthorID string `json:"authorID,omitempty"`

	// EditVersion increments monotonically on each in-place edit to prevent ABA overwrites.
	EditVersion int64 `json:"editVersion"`

	// CandidateDigest is the canonical digest binding contents, rationale, and editVersion.
	CandidateDigest string `json:"candidateDigest"`

	// CreatedAt is when the candidate was written.
	CreatedAt time.Time `json:"createdAt"`
}

// NewOutboxCandidateResp converts a candidate and returns an error if content or assessments cannot be decoded.
func NewOutboxCandidateResp(v model.OutboxCandidate) (OutboxCandidateResp, error) {
	contents, err := v.Contents.Decode[[]model.OutboxContentItem]()
	if err != nil {
		return OutboxCandidateResp{}, err
	}
	editVersion := v.EditVersion
	if editVersion <= 0 {
		editVersion = 1
	}
	digest := v.ContentDigest
	if digest == "" {
		digest, err = model.ComputeCandidateDigest(contents, v.Rationale, editVersion)
		if err != nil {
			return OutboxCandidateResp{}, err
		}
	}
	resp := OutboxCandidateResp{
		Position:        v.Position,
		Contents:        outgoingResponses(contents),
		Rationale:       v.Rationale,
		AuthorKind:      v.AuthorKind,
		AuthorID:        v.AuthorID,
		EditVersion:     editVersion,
		CandidateDigest: digest,
		CreatedAt:       v.CreatedAt,
	}
	if !v.Assessments.IsSQLNull() {
		assessments, err := v.Assessments.Decode[[]model.OutboxAssessment]()
		if err != nil {
			return OutboxCandidateResp{}, err
		}
		resp.Assessments = outgoingAssessments(assessments)
	}
	return resp, nil
}

// OutboxTargetDetailResp contains execution details for one target.
type OutboxTargetDetailResp struct {
	// Position is the target's zero-based index in the request.
	Position int64 `json:"position"`

	// ChannelID is the source connection identity.
	ChannelID string `json:"channelID"`

	// ChannelName is the hydrated Channel display name.
	ChannelName string `json:"channelName,omitempty"`

	// ChannelType is the hydrated Channel type.
	ChannelType string `json:"channelType,omitempty"`

	// ChannelOnline indicates whether the target Channel is currently connected.
	ChannelOnline bool `json:"channelOnline"`

	// SessionID is the source session ID within its Channel.
	SessionID string `json:"sessionID"`

	// SessionName is the hydrated session display name.
	SessionName string `json:"sessionName,omitempty"`

	// SessionType is the hydrated session type (direct or group).
	SessionType string `json:"sessionType,omitempty"`

	// SubsessionID is the subsession ID; empty means the main timeline.
	SubsessionID string `json:"subsessionID,omitempty"`

	// AnchorMessageID is the subsession's anchor message ID; empty means no anchor.
	AnchorMessageID string `json:"anchorMessageID,omitempty"`

	// Status is the target's current status.
	Status string `json:"status" enums:"pending,running,done,failed,denied_by_plugin,canceled"`

	// CancelReason is the target cancellation reason: user, superseded, or bot_disabled.
	CancelReason string `json:"cancelReason,omitempty" enums:"user,superseded,bot_disabled"`

	// CallID is the call log ID for this message.send.
	CallID string `json:"callID,omitempty"`

	// MessageIDs contains source IDs of sent messages in response order.
	MessageIDs []string `json:"messageIDs,omitempty"`

	// FinalContents is the frozen message contents persisted after message.before_send hooks and before network delivery.
	FinalContents []OutboxContentItemReq `json:"finalContents,omitempty"`

	// HookRevision is the deterministic digest of ordered message.before_send hooks executed for this target; omitted if no hooks ran.
	HookRevision string `json:"hookRevision,omitempty"`

	// ErrorCode is the stable application error code; empty on success.
	ErrorCode string `json:"errorCode,omitempty"`

	// Error is a safe execution error description; empty means no error.
	Error string `json:"error,omitempty"`

	// OutcomeUnknown indicates the remote delivery outcome is uncertain and must not be blindly retried.
	OutcomeUnknown bool `json:"outcomeUnknown"`

	// StartedAt is the execution start time; absent means not started.
	StartedAt *time.Time `json:"startedAt,omitempty"`

	// FinishedAt is when the result was written; absent means not finished.
	FinishedAt *time.Time `json:"finishedAt,omitempty"`
}

// NewOutboxTargetDetailResp converts target details.
func NewOutboxTargetDetailResp(v model.OutboxTarget) OutboxTargetDetailResp {
	var finalContents []OutboxContentItemReq
	if !v.FinalContents.IsSQLNull() && len(v.FinalContents.Bytes()) > 0 {
		if items, err := v.FinalContents.Decode[[]model.OutboxContentItem](); err == nil {
			finalContents = outgoingResponses(items)
		}
	}
	return OutboxTargetDetailResp{
		Position:        v.Position,
		ChannelID:       v.ChannelID,
		SessionID:       v.SessionID,
		SubsessionID:    v.SubsessionID,
		AnchorMessageID: v.AnchorMessageID,
		Status:          v.Status,
		CancelReason:    v.CancelReason,
		CallID:          v.CallID,
		MessageIDs:      v.MessageIDs,
		FinalContents:   finalContents,
		HookRevision:    v.HookRevision,
		ErrorCode:       v.ErrorCode,
		Error:           v.Error,
		OutcomeUnknown:  v.OutcomeUnknown,
		StartedAt:       v.StartedAt,
		FinishedAt:      v.FinishedAt,
	}
}

// NewHydratedOutboxTargetDetailResp converts target details with batch-hydrated Channel and session metadata.
func NewHydratedOutboxTargetDetailResp(v model.OutboxTarget, h model.OutboxHydration) OutboxTargetDetailResp {
	resp := NewOutboxTargetDetailResp(v)
	ref := model.SessionRef{ChannelID: base.ChannelID(v.ChannelID), SessionID: v.SessionID}
	if ui, ok := h.TargetUI[ref]; ok {
		resp.ChannelName = ui.ChannelName
		resp.ChannelType = ui.ChannelType
		resp.ChannelOnline = ui.ChannelOnline
		resp.SessionName = ui.SessionName
		resp.SessionType = ui.SessionType
		return resp
	}
	if ch, ok := h.Channels[v.ChannelID]; ok {
		resp.ChannelName = ch.ChannelName
		resp.ChannelType = ch.ChannelType
		resp.ChannelOnline = ch.ChannelOnline
	}
	return resp
}

// incomingTargets converts target DTOs in request order.
func incomingTargets(values []OutboxTargetReq) []model.OutboxTarget {
	result := make([]model.OutboxTarget, len(values))
	for i, v := range values {
		result[i] = model.OutboxTarget{ChannelID: v.ChannelID, SessionID: v.SessionID, SubsessionID: v.SubsessionID, AnchorMessageID: v.AnchorMessageID}
	}
	return result
}

// incomingTrigger converts the optional triggering message location.
func incomingTrigger(value *OutboxTriggerReq) model.OutboxTrigger {
	if value == nil {
		return model.OutboxTrigger{}
	}
	return model.OutboxTrigger{ChannelID: value.ChannelID, SessionID: value.SessionID, MessageID: value.MessageID}
}

// incomingCandidates converts candidates in request order; the service encodes content and assessments after validation.
func incomingCandidates(values []OutboxCandidateReq) []model.OutboxCandidateDraft {
	result := make([]model.OutboxCandidateDraft, len(values))
	for i, v := range values {
		result[i] = model.OutboxCandidateDraft{Contents: outgoingContents(v.Contents), Rationale: v.Rationale, Assessments: incomingAssessments(v.Assessments)}
	}
	return result
}

// outgoingAssessments converts request scoring snapshots to internal values.
func incomingAssessments(values []OutboxAssessmentReq) []model.OutboxAssessment {
	result := make([]model.OutboxAssessment, len(values))
	for i, v := range values {
		result[i] = model.OutboxAssessment{Scorer: model.OutboxScorer{Kind: v.Scorer.Kind, ID: v.Scorer.ID}, Dimension: v.Dimension, Value: v.Value, Scale: v.Scale, Basis: v.Basis, Inputs: v.Inputs, ProducedAt: v.ProducedAt}
	}
	return result
}

// incomingAssessments converts internal scoring snapshots to response values.
func outgoingAssessments(values []model.OutboxAssessment) []OutboxAssessmentReq {
	result := make([]OutboxAssessmentReq, len(values))
	for i, v := range values {
		result[i] = OutboxAssessmentReq{Scorer: OutboxScorerReq{Kind: v.Scorer.Kind, ID: v.Scorer.ID}, Dimension: v.Dimension, Value: v.Value, Scale: v.Scale, Basis: v.Basis, Inputs: v.Inputs, ProducedAt: v.ProducedAt}
	}
	return result
}

// OutboxListResp uses bidirectional cursor pagination; total is the number of matching records.
type OutboxListResp struct {
	// Pagination describes available paging directions; cursors are omitted for directions with no more records.
	Pagination PaginationResp `json:"pagination" binding:"required"`
	// Items lists this page's tasks.
	Items []OutboxTaskResp `json:"items" binding:"required"`

	// Total is the total number of records matching the filters.
	Total int64 `json:"total"`
}

// CreateOutboxReq creates an outbound task; omitted requested defaults to send, falling back to a draft if governance checks fail.
type CreateOutboxReq struct {

	// Name is the resource's display name.
	Name string `json:"name"`

	// Targets contains up to 10000 send targets.
	Targets []OutboxTargetReq `json:"targets" binding:"required,min=1,max=10000,dive"`

	// Candidates contains 1 to 10 content candidates; sending with multiple candidates requires authorChoice.
	Candidates []OutboxCandidateReq `json:"candidates" binding:"required,min=1,max=10,dive"`

	// AuthorChoice is the suggested candidate index to send; required when multiple candidates and requested=send, otherwise the task becomes a draft.
	AuthorChoice *int64 `json:"authorChoice,omitempty" extensions:"x-nullable"`

	// Requested is the author's intent: send to send directly (still subject to governance checks), or draft to save directly as a draft.
	Requested string `json:"requested" binding:"required,oneof=send draft"`

	// Reason is the reason for authoring; required for non-principal authors.
	Reason string `json:"reason,omitempty"`

	// Trigger identifies the triggering message; when triggerMessageID is present, older drafts by the same author in the same triggering session are superseded.
	Trigger *OutboxTriggerReq `json:"trigger,omitempty" extensions:"x-nullable"`

	// Options is the JSON object of source send options.
	Options jsontext.Value `json:"options,omitempty" swaggertype:"object"`

	// ScheduledAt is the earliest send time. An omitted or already due time queues an authorized send immediately. Drafts retain the requested time.
	ScheduledAt *time.Time `json:"scheduledAt,omitempty" extensions:"x-nullable" format:"date-time"`

	// Priority ranges from 0 to 100, with higher values first; it does not preempt in-flight calls.
	Priority int `json:"priority" binding:"min=0,max=100"`
}

// OutboxCandidateReq is one content candidate.
type OutboxCandidateReq struct {
	// Contents contains up to 100 content items to execute in order.
	Contents []OutboxContentItemReq `json:"contents" binding:"required,min=1,max=100,dive"`

	// Rationale is the candidate's authoring explanation.
	Rationale string `json:"rationale,omitempty"`

	// Assessments contains scoring snapshots; each requires scorer, dimension, scale, basis, inputs, and producedAt.
	Assessments []OutboxAssessmentReq `json:"assessments,omitempty"`
}

// OutboxAssessmentReq is a scoring snapshot that the server only stores, without using it for decisions.
type OutboxAssessmentReq struct {
	// Scorer is the scoring source.
	Scorer OutboxScorerReq `json:"scorer"`

	// Dimension is the name of the dimension being scored.
	Dimension string `json:"dimension"`

	// Value is the numeric value on this dimension.
	Value float64 `json:"value"`

	// Scale describes the numeric scale.
	Scale string `json:"scale"`

	// Basis is the scoring basis.
	Basis string `json:"basis"`

	// Inputs contains message IDs or ranges used in scoring.
	Inputs []string `json:"inputs"`

	// ProducedAt is when the score was produced.
	ProducedAt time.Time `json:"producedAt"`
}

// OutboxScorerReq is a scoring source.
type OutboxScorerReq struct {
	// Kind is the scoring source type.
	Kind string `json:"kind"`

	// ID is the scoring source identity.
	ID string `json:"id"`
}

// OutboxTriggerReq identifies the triggering message.
type OutboxTriggerReq struct {
	// ChannelID is the Channel containing the triggering message.
	ChannelID string `json:"channelID,omitempty"`

	// SessionID is the session containing the triggering message.
	SessionID string `json:"sessionID,omitempty"`

	// MessageID is the triggering message identity.
	MessageID string `json:"messageID,omitempty"`
}

// OutboxTargetReq identifies a source connection and target session.
type OutboxTargetReq struct {
	// ChannelID is the source connection identity.
	ChannelID string `json:"channelID" binding:"required"`

	// SessionID is the source session ID within its Channel.
	SessionID string `json:"sessionID" binding:"required"`

	// SubsessionID is the subsession ID; mutually exclusive with AnchorMessageID.
	SubsessionID string `json:"subsessionID,omitempty"`

	// AnchorMessageID is the subsession's anchor message ID; mutually exclusive with SubsessionID.
	AnchorMessageID string `json:"anchorMessageID,omitempty"`
}

// ApproveOutboxReq approves a draft with optimistic revision, idempotent requestID, and candidate digest verification.
type ApproveOutboxReq struct {
	// ExpectedRevision is the draft revision expected by the caller.
	ExpectedRevision *int64 `json:"expectedRevision" binding:"required,min=1" extensions:"x-nullable"`

	// RequestID is the caller-supplied idempotency key for this approval request.
	RequestID string `json:"requestID" binding:"required"`

	// CandidateIndex is the zero-based candidate index to send.
	CandidateIndex *int64 `json:"candidateIndex" binding:"required,min=0" extensions:"x-nullable"`

	// CandidateDigest is the expected canonical digest of the selected candidate.
	CandidateDigest string `json:"candidateDigest" binding:"required"`

	// ExcludedTargetIDs contains target positions to exclude; omission sends to all.
	ExcludedTargetIDs []int64 `json:"excludedTargetIDs,omitempty"`
}

// AddOutboxCandidateReq creates or returns the current principal's mutable working candidate.
type AddOutboxCandidateReq struct {
	// Contents contains up to 100 content items to execute in order.
	Contents []OutboxContentItemReq `json:"contents" binding:"required,min=1,max=100,dive"`

	// Rationale is the candidate's authoring explanation.
	Rationale string `json:"rationale,omitempty"`
}

// UpdateOutboxCandidateReq updates the current principal's working candidate in place using CAS digest matching.
type UpdateOutboxCandidateReq struct {
	// Contents contains up to 100 content items to execute in order.
	Contents []OutboxContentItemReq `json:"contents" binding:"required,min=1,max=100,dive"`

	// Rationale is the candidate's authoring explanation.
	Rationale string `json:"rationale,omitempty"`

	// ExpectedCandidateDigest must match the candidate's current digest on the server.
	ExpectedCandidateDigest string `json:"expectedCandidateDigest" binding:"required"`

	// ExpectedEditVersion optionally checks the candidate's current editVersion in addition to the digest.
	ExpectedEditVersion *int64 `json:"expectedEditVersion,omitempty" extensions:"x-nullable"`
}

// ResolveOutboxReq resolves an uncertain or partially delivered outbox record.
type ResolveOutboxReq struct {
	// Action is either mark_resolved or create_remaining_draft.
	Action string `json:"action" binding:"required,oneof=mark_resolved create_remaining_draft" enums:"mark_resolved,create_remaining_draft"`

	// RequestID is the idempotency key for this resolution request.
	RequestID string `json:"requestID" binding:"required"`

	// SelectedContentIndexes selects which content items to carry into a new draft when action=create_remaining_draft.
	SelectedContentIndexes []int `json:"selectedContentIndexes,omitempty"`

	// Note is an optional operator note explaining the resolution.
	Note string `json:"note,omitempty"`
}

// OutboxResolveResp returns the resolved task and any newly created remaining draft.
type OutboxResolveResp struct {
	// Task is the updated outbox task.
	Task OutboxTaskResp `json:"task"`

	// Draft is the newly created remaining draft when action=create_remaining_draft.
	Draft *OutboxTaskResp `json:"draft,omitempty" extensions:"x-nullable"`
}

// UpdateOutboxReq only modifies scheduled tasks; omission/null preserves values.
type UpdateOutboxReq struct {
	// Name is the resource's display name.
	Name *string `json:"name" extensions:"x-nullable"`

	// ScheduledAt is the new earliest send time and must be in the future if supplied.
	ScheduledAt *time.Time `json:"scheduledAt" extensions:"x-nullable" format:"date-time"`
}

// OutboxCancelResp returns the task and the number of targets actually canceled by this call.
type OutboxCancelResp struct {
	// Canceled is the number of targets canceled by this call.
	Canceled int64 `json:"canceled"`

	// Task is the task state after cancellation.
	Task OutboxTaskResp `json:"task"`
}

// OutboxTargetListResp paginates targets.
type OutboxTargetListResp struct {
	// Pagination describes available paging directions; cursors are omitted for directions with no more records.
	Pagination PaginationResp `json:"pagination" binding:"required"`
	// Items contains this page's target details.
	Items []OutboxTargetDetailResp `json:"items" binding:"required"`

	// Total is the total number of records matching the filters.
	Total int64 `json:"total"`
}

// OutboxQuery filters instance-wide tasks by subject, status, author kind, Run, triggering session, and target Channel or session.
type OutboxQuery struct {

	// Subject is the submitting principal, used only for auditing and filtering.
	Subject string `form:"subject"`

	// Status is the task's current status, accepting comma-separated values with whitespace trimmed and empty items ignored; empty means no filter.
	Status string `form:"status"`

	// AuthorKind is the author type.
	AuthorKind string `form:"authorKind"`

	// RunID is the originating Run.
	RunID string `form:"runID"`

	// AutomationID is the originating Automation.
	AutomationID string `form:"automationID"`

	// BotID is the owning Bot.
	BotID string `form:"botID"`

	// TriggerSessionID is the session containing the triggering message.
	TriggerSessionID string `form:"triggerSessionID"`

	// ChannelID is the target connection identity.
	ChannelID string `form:"channelID"`

	// SessionID is the target session ID and must be supplied with channelID.
	SessionID string `form:"sessionID"`

	// Requested optionally filters by author intent ("send" or "draft").
	Requested string `form:"requested"`

	// Q optionally filters by case-insensitive substring match against task name, reason, id, target sessionID, or owning Bot name (max 200 bytes).
	Q string `form:"q"`
}

// OutboxTargetQuery filters task targets by status.
type OutboxTargetQuery struct {
	// Status is the target's current status.
	Status string `form:"status"`
}

// OutboxURI is a task path.
type OutboxURI struct {
	// OutboxID is the task identity.
	OutboxID string `uri:"outboxID" binding:"required"`
}

// OutboxCandidateURI identifies a candidate by task ID and zero-based position.
type OutboxCandidateURI struct {
	// OutboxID is the task identity.
	OutboxID string `uri:"outboxID" binding:"required"`

	// Position is the zero-based candidate index.
	Position int64 `uri:"position" binding:"min=0"`
}

// outgoingResponses converts content snapshots to public DTOs in their original order.
func outgoingResponses(values []model.OutboxContentItem) []OutboxContentItemReq {
	result := make([]OutboxContentItemReq, len(values))
	for i, v := range values {
		result[i] = OutboxContentItemReq{Type: v.Type, Content: v.Content, Media: v.Media, Mentions: v.Mentions, ReplyToMessageID: v.ReplyToMessageID}
	}
	return result
}
