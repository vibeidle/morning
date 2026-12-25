package tool

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strings"
	"time"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// Outbox owns outbound drafts, approval and receipts; tools never recompute its governance.
type Outbox interface {
	CreateTask(context.Context, model.OutboxDraft) (*model.Outbox, error)
	GetTaskWithTargets(context.Context, string) (model.OutboxDetail, error)
	ListTasks(context.Context, model.OutboxFilter) ([]model.Outbox, int64, error)
	ApproveTask(context.Context, string, model.OutboxApproveInput) (*model.Outbox, error)
	DiscardTask(context.Context, string) (*model.Outbox, error)
	CancelTask(context.Context, string) (int64, *model.Outbox, error)
	RetryTask(context.Context, string) (*model.Outbox, error)
	AddCandidate(context.Context, string, []model.OutboxContentItem, string, string, string) (*model.OutboxCandidate, error)
	UpdateScheduledTask(context.Context, string, *time.Time, *string) error
	ResolveTask(context.Context, string, model.OutboxResolveInput) (model.OutboxResolveResult, error)
}

// ChannelTools reuses source tool queries and calls without generating RPC mirrors from declarations.
type ChannelTools interface {
	GetChannel(context.Context, string) (model.Channel, error)
	SearchTools(context.Context, base.ChannelID, string) ([]model.ChannelTool, error)
	CallTool(context.Context, model.ToolInvocation, func(model.ToolFrame) error) (jsontext.Value, error)
	ToolTimeoutMax() time.Duration
}

// OutboxChannels supplies Channel metadata and tool lookups for the outbox domain.
type OutboxChannels interface {
	ChannelTools
}

const contentsSchema = `{"type":"array","minItems":1,"items":{"type":"object","required":["type"]}}`

// outboxInput holds the members of the outbox tools; each schema admits its own subset.
type outboxInput struct {
	OutboxID               string                    `json:"outboxID"`
	Op                     string                    `json:"op"`
	Status                 string                    `json:"status"`
	BotID                  string                    `json:"botID"`
	AutomationID           string                    `json:"automationID"`
	RunID                  string                    `json:"runID"`
	AuthorKind             string                    `json:"authorKind"`
	Requested              string                    `json:"requested"`
	Q                      string                    `json:"q"`
	ChannelID              base.ChannelID            `json:"channelID"`
	SessionID              string                    `json:"sessionID"`
	SubsessionID           string                    `json:"subsessionID"`
	AnchorID               string                    `json:"anchorMessageID"`
	To                     []jsontext.Value          `json:"to"`
	Text                   *string                   `json:"text"`
	Contents               []model.OutboxContentItem `json:"contents"`
	Candidates             []outboxCandidateInput    `json:"candidates"`
	AuthorChoice           *int64                    `json:"authorChoice"`
	Reason                 string                    `json:"reason"`
	ScheduledAt            *time.Time                `json:"scheduledAt"`
	Candidate              int64                     `json:"candidate"`
	ExcludeTargets         []int64                   `json:"excludeTargets"`
	Action                 string                    `json:"action"`
	SelectedContentIndexes []int                     `json:"selectedContentIndexes"`
	Note                   string                    `json:"note"`
	RequestID              string                    `json:"requestID"`
	Options                jsontext.Value            `json:"options,omitzero"`
	Cursor                 string                    `json:"cursor"`
	Limit                  int                       `json:"limit"`
}

// outboxCandidateInput is one content candidate with optional authoring notes.
type outboxCandidateInput struct {
	// Contents contains content to send in order.
	Contents []model.OutboxContentItem `json:"contents"`
	// Rationale explains the candidate's authoring.
	Rationale string `json:"rationale"`
}

// OutboxEntries exposes queue reads, drafting, draft transitions, and queued outbound sends.
func OutboxEntries(accounts Accounts, outbox Outbox, channels OutboxChannels) []agenttool.Entry {
	sendTimeout := int64(channels.ToolTimeoutMax()/time.Second) + 5
	act := builtin("outbox.act", "Approve, discard, cancel, retry or resolve outbound task", "Move one outbound record: op approve sends the chosen candidate index (excludeTargets lists target indexes to skip) and takes effect once, a repeat is a conflict; op discard drops a draft; op cancel stops not-yet-sent targets; op retry resends failed targets; op resolve manually settles an uncertain/partial outbox task (action: mark_resolved or create_remaining_draft; create_remaining_draft requires selectedContentIndexes; optional note and requestID). Approve or resolve when the user decides; unavailable for approve/retry/resolve in background runs.", false, true, sendTimeout, object(`"op":`+enum("approve", "discard", "cancel", "retry", "resolve")+`,"outboxID":{"type":"string"},"candidate":{"type":"integer","minimum":0},"excludeTargets":{"type":"array","items":{"type":"integer","minimum":0}},"action":`+enum(model.OutboxResolveMarkResolved, model.OutboxResolveCreateRemainingDraft)+`,"selectedContentIndexes":{"type":"array","items":{"type":"integer","minimum":0}},"note":{"type":"string"},"requestID":{"type":"string"}`, "op", "outboxID"), "approve", "confirm", "discard", "cancel", "retry", "resolve", "send")
	send := builtin("outbox.send", "Send outbound message", "Queue an outbound message to one explicit external session through the Outbox pipeline, returning {outboxID, status, holdReason}. Under background standard permissionMode it is held as a draft (holdReason=policy_draft); under read_only it is denied; under full_access it queues directly for delivery. Give text or ordered contents [{type, content, media, mentions, replyToMessageID}]; attachments must be resolved media://file references. subsessionID replies in a subsession; anchorMessageID opens or replies in the subsession of that message.", false, true, sendTimeout, object(`"channelID":{"type":"string"},"sessionID":{"type":"string"},"text":{"type":"string"},"contents":`+contentsSchema+`,"subsessionID":{"type":"string"},"anchorMessageID":{"type":"string"},"options":{"type":"object"}`, "channelID", "sessionID"), "reply", "message", "deliver", "post", "dm", "immediately")
	return []agenttool.Entry{
		entry(accounts, builtin("outbox.list", "Read outbound queue", "With outboxID, read one outbound record: status and every target's status and source message references; draft/pending targets are not sent, failed/running may have unknown effects, so never resend from this read. Every target needs current source-session read authority. In the management chat it also returns candidates, and without outboxID it pages records filtered by status (supports comma-separated values such as scheduled,pending,running), botID, automationID, runID, authorKind, requested (send|draft), q, channelID and sessionID.", true, false, 15, object(`"outboxID":{"type":"string"},"status":{"type":"string"},"botID":{"type":"string"},"automationID":{"type":"string"},"runID":{"type":"string"},"authorKind":{"type":"string"},"requested":`+enum("send", "draft")+`,"q":{"type":"string"},"channelID":{"type":"string"},"sessionID":{"type":"string"},`+page), "drafts", "pending", "receipt", "delivery", "sent", "queue", "outgoing"), func(ctx context.Context, a Access, in outboxInput) (any, error) {
			if in.OutboxID != "" {
				if in.Status != "" || in.BotID != "" || in.AutomationID != "" || in.RunID != "" || in.AuthorKind != "" || in.Requested != "" || in.Q != "" || in.ChannelID != "" || in.SessionID != "" || in.Cursor != "" {
					return nil, agenttool.ArgumentFailure("outboxID reads one record")
				}
				return outboxDetail(ctx, accounts, outbox, channels, in.OutboxID)
			}
			if err := requireGlobal(a); err != nil {
				return nil, err
			}
			filter := model.OutboxFilter{
				ChannelID:    string(in.ChannelID),
				SessionID:    in.SessionID,
				BotID:        in.BotID,
				AutomationID: in.AutomationID,
				RunID:        in.RunID,
				AuthorKind:   in.AuthorKind,
				Requested:    in.Requested,
				Q:            in.Q,
			}
			if in.Status != "" {
				var statuses []string
				for part := range strings.SplitSeq(in.Status, ",") {
					s := strings.TrimSpace(part)
					if s == "" {
						continue
					}
					if !model.IsValidOutboxStatus(s) {
						return nil, agenttool.ArgumentFailure("Unsupported outbox status " + s)
					}
					statuses = append(statuses, s)
				}
				filter.Statuses = statuses
			}
			var total int64
			rows, pagination, err := discoveryList("outbox", in.Cursor, "", in.Limit, func(p model.Page) ([]model.Outbox, error) {
				filter.Page = p
				v, n, err := outbox.ListTasks(ctx, filter)
				total = n
				return v, err
			}, func(v model.Outbox) string { return v.ID })
			if err != nil {
				return nil, err
			}
			items := make([]outboxSummary, 0, len(rows))
			for _, row := range rows {
				items = append(items, outboxSummaryFor(row))
			}
			return discoveryPage[outboxSummary]{Items: items, Pagination: pagination, Total: new(total)}, nil
		}),
		entry(accounts, builtin("outbox.draft", "Draft outbound message", "Prepare an outbound draft for the user to review. Create: to lists target sessions as \"channel/sessionID\" strings (channel is an ID or alias) or {channelID, sessionID} objects, plus text or 1 to 5 candidates [{contents, rationale}], and a reason; scheduledAt records a desired send time on the draft. With outboxID, pass text or contents to add a candidate to an existing draft, or pass scheduledAt on an already-scheduled task (status=scheduled) to reschedule it. Built-in Chat is not a target. Send it with outbox.act op approve when the user approves.", false, true, 15, object(`"outboxID":{"type":"string"},"to":{"type":"array","maxItems":10,"items":{"type":["string","object"]}},"text":{"type":"string"},"contents":`+contentsSchema+`,"candidates":{"type":"array","maxItems":5,"items":{"type":"object"}},"authorChoice":{"type":"integer","minimum":0},"reason":{"type":"string"},"scheduledAt":{"type":"string"}`), "compose", "write", "propose", "reply", "message", "schedule"), func(ctx context.Context, a Access, in outboxInput) (any, error) {
			candidates, err := in.candidates()
			if err != nil {
				return nil, err
			}
			if in.OutboxID != "" {
				if in.To != nil || in.AuthorChoice != nil || in.Reason != "" || len(candidates) > 1 || len(candidates) == 0 && in.ScheduledAt == nil {
					return nil, agenttool.ArgumentFailure("Editing a draft adds one candidate (text or contents) and/or sets scheduledAt")
				}
				prov := outboxAuthorFromAccess(a)
				if len(candidates) == 1 {
					if _, err := outbox.AddCandidate(ctx, in.OutboxID, candidates[0].Contents, candidates[0].Rationale, prov.authorKind, prov.authorID); err != nil {
						return nil, err
					}
				}
				if in.ScheduledAt != nil {
					if err := outbox.UpdateScheduledTask(ctx, in.OutboxID, in.ScheduledAt, nil); err != nil {
						return nil, err
					}
				}
				detail, err := outbox.GetTaskWithTargets(ctx, in.OutboxID)
				if err != nil {
					return nil, err
				}
				return outboxViewFor(&detail.Task), nil
			}
			if len(in.To) == 0 || len(candidates) == 0 || in.Reason == "" {
				return nil, agenttool.ArgumentFailure("A new draft needs to, text or candidates, and reason")
			}
			targets, err := outboxTargets(ctx, accounts, a, in.To)
			if err != nil {
				return nil, err
			}
			prov := outboxAuthorFromAccess(a)
			task, err := outbox.CreateTask(ctx, model.OutboxDraft{
				Targets:         targets,
				Candidates:      candidates,
				AuthorChoice:    in.AuthorChoice,
				Requested:       model.OutboxRequestedDraft,
				Reason:          in.Reason,
				AuthorKind:      prov.authorKind,
				AuthorID:        prov.authorID,
				RunID:           prov.runID,
				AutomationID:    prov.automationID,
				BotID:           prov.botID,
				BotStopEpoch:    botStopEpochFromPolicy(ctx, prov.botID),
				Trigger:         prov.trigger,
				TriggerSnapshot: prov.triggerSnapshot,
				Authorized:      true,
				Priority:        100,
				Subject:         a.Subject,
				ScheduledAt:     in.ScheduledAt,
			})
			if err != nil {
				return nil, err
			}
			return outboxViewFor(task), nil
		}),
		entry(accounts, act, func(ctx context.Context, a Access, in outboxInput) (any, error) {
			if in.Op != "approve" && (in.Candidate != 0 || in.ExcludeTargets != nil) {
				return nil, agenttool.ArgumentFailure("candidate and excludeTargets apply to approve")
			}
			if in.Op != "resolve" && (in.Action != "" || in.Note != "" || in.RequestID != "" || len(in.SelectedContentIndexes) > 0) {
				return nil, agenttool.ArgumentFailure("action, selectedContentIndexes, note, and requestID apply only to resolve")
			}
			isBackgroundRun := a.RunID != "" || a.ParentRunID != "" || a.AutomationID != ""
			if isBackgroundRun && (in.Op == "approve" || in.Op == "retry" || in.Op == "resolve") {
				return nil, errors.ErrPermissionDenied.New("Background runs cannot approve, retry, or resolve outbox tasks.")
			}
			var task *model.Outbox
			var err error
			switch in.Op {
			case "approve":
				approveIn := model.OutboxApproveInput{
					RequestID:         string(base.NewToolCallID()),
					CandidateIndex:    in.Candidate,
					ExcludedTargetIDs: in.ExcludeTargets,
					Approver:          a.Subject,
				}
				if detail, detailErr := outbox.GetTaskWithTargets(ctx, in.OutboxID); detailErr == nil {
					approveIn.ExpectedRevision = detail.Task.Revision
					for _, c := range detail.Candidates {
						if c.Position == in.Candidate {
							approveIn.CandidateDigest = c.ContentDigest
							break
						}
					}
				}
				task, err = outbox.ApproveTask(ctx, in.OutboxID, approveIn)
			case "discard":
				task, err = outbox.DiscardTask(ctx, in.OutboxID)
			case "cancel":
				_, task, err = outbox.CancelTask(ctx, in.OutboxID)
			case "retry":
				task, err = outbox.RetryTask(ctx, in.OutboxID)
			case "resolve":
				res, resErr := outbox.ResolveTask(ctx, in.OutboxID, model.OutboxResolveInput{
					Action:                 cmp.Or(in.Action, model.OutboxResolveMarkResolved),
					RequestID:              cmp.Or(in.RequestID, string(base.NewToolCallID())),
					SelectedContentIndexes: in.SelectedContentIndexes,
					Note:                   in.Note,
					Actor:                  a.Subject,
					Subject:                a.Subject,
				})
				if resErr != nil {
					return nil, resErr
				}
				out := map[string]any{"task": outboxViewFor(&res.Task)}
				if res.Draft != nil {
					out["draft"] = outboxViewFor(res.Draft)
				}
				return out, nil
			default:
				return nil, invalidOp(in.Op)
			}
			if err != nil {
				return nil, err
			}
			return outboxViewFor(task), nil
		}),
		entry(accounts, send, func(ctx context.Context, a Access, in outboxInput) (any, error) {
			if outbox == nil {
				return nil, errors.ErrUnavailable.New("Outbox service is unavailable.")
			}
			if err := in.ChannelID.Validate(); err != nil {
				return nil, err
			}
			if (in.Text == nil) == (in.Contents == nil) {
				return nil, agenttool.ArgumentFailure("Give exactly one of text or contents")
			}
			contents := in.Contents
			if in.Text != nil {
				contents = []model.OutboxContentItem{{Type: base.MessageTypeText, Content: *in.Text}}
			}
			if _, err := channels.GetChannel(ctx, string(in.ChannelID)); err != nil {
				return nil, err
			}
			if err := a.session(ctx, channels, model.SessionRef{ChannelID: in.ChannelID, SessionID: in.SessionID}); err != nil {
				return nil, err
			}
			prov := outboxAuthorFromAccess(a)
			authorized := a.principal != nil && a.principal.CanWriteChannel(string(in.ChannelID))
			reason := strings.TrimSpace(in.Reason)
			if reason == "" {
				reason = "Queued send request"
			}
			requested := model.OutboxRequestedSend
			holdReason := ""
			if downgrade := outboundDowngradeFrom(ctx); downgrade != "" {
				requested = model.OutboxRequestedDraft
				holdReason = downgrade
			}
			task, err := outbox.CreateTask(ctx, model.OutboxDraft{
				Targets: []model.OutboxTarget{{
					ChannelID:       string(in.ChannelID),
					SessionID:       in.SessionID,
					SubsessionID:    in.SubsessionID,
					AnchorMessageID: in.AnchorID,
				}},
				Candidates:      []model.OutboxCandidateDraft{{Contents: contents}},
				Requested:       requested,
				HoldReason:      holdReason,
				Reason:          reason,
				AuthorKind:      prov.authorKind,
				AuthorID:        prov.authorID,
				RunID:           prov.runID,
				AutomationID:    prov.automationID,
				BotID:           prov.botID,
				BotStopEpoch:    botStopEpochFromPolicy(ctx, prov.botID),
				Trigger:         prov.trigger,
				TriggerSnapshot: prov.triggerSnapshot,
				Authorized:      authorized,
				Options:         in.Options,
				Priority:        100,
				Subject:         a.Subject,
			})
			if err != nil {
				return nil, err
			}
			return outboxViewFor(task), nil
		}),
	}
}

// candidates normalizes the text shorthand, single contents or full candidate list into draft candidates.
func (in outboxInput) candidates() ([]model.OutboxCandidateDraft, error) {
	forms := 0
	for _, present := range []bool{in.Text != nil, in.Contents != nil, in.Candidates != nil} {
		if present {
			forms++
		}
	}
	if forms > 1 {
		return nil, agenttool.ArgumentFailure("Give one of text, contents or candidates")
	}
	switch {
	case in.Text != nil:
		return []model.OutboxCandidateDraft{{Contents: []model.OutboxContentItem{{Type: base.MessageTypeText, Content: *in.Text}}}}, nil
	case in.Contents != nil:
		return []model.OutboxCandidateDraft{{Contents: in.Contents}}, nil
	}
	out := make([]model.OutboxCandidateDraft, 0, len(in.Candidates))
	for _, candidate := range in.Candidates {
		out = append(out, model.OutboxCandidateDraft{Contents: candidate.Contents, Rationale: candidate.Rationale})
	}
	return out, nil
}

// outboxTargets parses flat "channel/sessionID" or {channelID, sessionID} targets through the shared Channel resolver.
func outboxTargets(ctx context.Context, accounts Accounts, a Access, raw []jsontext.Value) ([]model.OutboxTarget, error) {
	out := make([]model.OutboxTarget, 0, len(raw))
	for _, item := range raw {
		var ref struct {
			ChannelID string `json:"channelID"`
			SessionID string `json:"sessionID"`
		}
		var flat string
		switch {
		case json.Unmarshal(item, &flat) == nil:
			channel, session, ok := strings.Cut(flat, "/")
			if !ok || channel == "" || session == "" {
				return nil, agenttool.ArgumentFailure("A target string is \"channel/sessionID\"")
			}
			ref.ChannelID, ref.SessionID = channel, session
		case json.Unmarshal(item, &ref, json.RejectUnknownMembers(true)) == nil && ref.ChannelID != "" && ref.SessionID != "":
		default:
			return nil, agenttool.ArgumentFailure("A target is \"channel/sessionID\" or {channelID, sessionID}")
		}
		if resolver, ok := accounts.(resolvingAccounts); ok {
			row, err := resolver.resolver.ResolveChannel(ctx, ref.ChannelID, a.principal)
			if err != nil {
				return nil, agenttool.Correctable(err)
			}
			ref.ChannelID = string(row.ID)
		}
		out = append(out, model.OutboxTarget{ChannelID: ref.ChannelID, SessionID: ref.SessionID})
	}
	return out, nil
}

// outboxDetail projects one record only after every target, including canceled ones, passes current read authority.
func outboxDetail(ctx context.Context, accounts Accounts, outbox Outbox, channels interface {
	GetChannel(context.Context, string) (model.Channel, error)
}, id string) (any, error) {
	if !base.ValidKey(id) || len(id) > 256 {
		return nil, errors.ErrInvalidArgument
	}
	detail, err := outbox.GetTaskWithTargets(ctx, id)
	if err != nil {
		return nil, err
	}
	var current Access
	for _, target := range detail.Targets {
		current, err = authorize(ctx, accounts, false)
		if err != nil {
			return nil, err
		}
		ref := model.SessionRef{ChannelID: base.ChannelID(target.ChannelID), SessionID: target.SessionID}
		if err := current.readSession(ctx, channels, ref); err != nil {
			return nil, err
		}
		if len(current.Sessions) > 0 {
			if err := current.session(ctx, channels, ref); err != nil {
				return nil, err
			}
		}
	}
	type targetReceipt struct {
		ChannelID   string   `json:"channelID"`
		SessionID   string   `json:"sessionID"`
		Status      string   `json:"status"`
		MessageRefs []string `json:"messageRefs"`
		Unknown     bool     `json:"unknown"`
	}
	targets := make([]targetReceipt, 0, len(detail.Targets))
	for _, target := range detail.Targets {
		refs := []string{}
		for _, id := range target.MessageIDs {
			if id != "" {
				refs = append(refs, uri.FormatMessageURI(target.ChannelID, target.SessionID, id))
			}
		}
		targets = append(targets, targetReceipt{target.ChannelID, target.SessionID, target.Status, refs, target.Status == model.OutboxTargetStatusRunning || target.Status == model.OutboxTargetStatusFailed})
	}
	out := struct {
		OutboxID   string          `json:"outboxID"`
		Status     string          `json:"status"`
		HoldReason string          `json:"holdReason,omitempty"`
		Targets    []targetReceipt `json:"targets"`
		Candidates []any           `json:"candidates,omitempty"`
	}{OutboxID: detail.Task.ID, Status: detail.Task.Status, HoldReason: detail.Task.HoldReason, Targets: targets}
	if global, err := authorize(ctx, accounts, false); err == nil && global.global {
		for _, candidate := range detail.Candidates {
			out.Candidates = append(out.Candidates, map[string]any{"position": candidate.Position, "contents": candidate.Contents.Bytes(), "rationale": candidate.Rationale})
		}
	}
	return out, nil
}

// outboxView returns only identity and status without copying candidate bodies.
type outboxView struct {
	// OutboxID identifies the outbound record.
	OutboxID string `json:"outboxID"`
	// Status is the current status; draft means not yet sent.
	Status string `json:"status"`
	// HoldReason explains downgrading to a draft; empty during execution.
	HoldReason string `json:"holdReason"`
}

func outboxViewFor(task *model.Outbox) outboxView {
	return outboxView{OutboxID: task.ID, Status: task.Status, HoldReason: task.HoldReason}
}

// outboxSummary is one queue row without candidate bodies.
type outboxSummary struct {
	OutboxID      string     `json:"outboxID"`
	Name          string     `json:"name,omitempty"`
	BotID         string     `json:"botID,omitempty"`
	Requested     string     `json:"requested,omitempty"`
	Status        string     `json:"status"`
	HoldReason    string     `json:"holdReason,omitempty"`
	Reason        string     `json:"reason,omitempty"`
	AuthorKind    string     `json:"authorKind,omitempty"`
	ScheduledAt   *time.Time `json:"scheduledAt,omitempty"`
	TotalCount    int64      `json:"totalCount"`
	DoneCount     int64      `json:"doneCount"`
	FailedCount   int64      `json:"failedCount"`
	CanceledCount int64      `json:"canceledCount"`
	ResolvedAt    *time.Time `json:"resolvedAt,omitempty"`
}

func outboxSummaryFor(task model.Outbox) outboxSummary {
	return outboxSummary{
		OutboxID:      task.ID,
		Name:          task.Name,
		BotID:         task.BotID,
		Requested:     task.Requested,
		Status:        task.Status,
		HoldReason:    task.HoldReason,
		Reason:        task.Reason,
		AuthorKind:    task.AuthorKind,
		ScheduledAt:   task.ScheduledAt,
		TotalCount:    task.TotalCount,
		DoneCount:     task.DoneCount,
		FailedCount:   task.FailedCount,
		CanceledCount: task.CanceledCount,
		ResolvedAt:    task.ResolvedAt,
	}
}

type outboxAuthorProvenance struct {
	authorKind      string
	authorID        string
	runID           string
	automationID    string
	botID           string
	trigger         model.OutboxTrigger
	triggerSnapshot *model.OutboxTriggerSnapshot
}

func botStopEpochFromPolicy(ctx context.Context, botID string) *int64 {
	if botID == "" {
		return nil
	}
	policy := RunPolicyFrom(ctx)
	if policy == nil {
		return nil
	}
	target := base.BotID(botID)
	for _, p := range policy.chain() {
		if p.BotID == target {
			epoch := p.BotStopEpoch
			return &epoch
		}
	}
	return nil
}

func outboxAuthorFromAccess(a Access) outboxAuthorProvenance {
	if a.RunID != "" || a.ParentRunID != "" || a.AutomationID != "" {
		runID := cmp.Or(string(a.RunID), string(a.ParentRunID), a.ExecutionID)
		return outboxAuthorProvenance{
			authorKind:      model.OutboxAuthorRun,
			authorID:        runID,
			runID:           runID,
			automationID:    string(a.AutomationID),
			botID:           string(a.BotID),
			trigger:         a.Trigger,
			triggerSnapshot: a.TriggerSnapshot,
		}
	}
	return outboxAuthorProvenance{
		authorKind: model.OutboxAuthorChatTurn,
		authorID:   cmp.Or(a.ExecutionID, a.ChatSessionID),
	}
}
