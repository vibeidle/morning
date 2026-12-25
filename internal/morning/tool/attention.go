package tool

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"strings"
	"time"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// Attention projects the unified pending-confirmation and alert queue across tracks.
type Attention interface {
	List(context.Context, string, model.AttentionQuery) (model.AttentionResult, error)
}

// PendingActions manages decisions and manual resolutions on background Run pending actions.
type PendingActions interface {
	Decide(context.Context, string, base.PendingActionID, model.PendingActionDecisionInput) (model.PendingAction, error)
	Resolve(context.Context, string, base.PendingActionID, model.PendingActionResolveInput) (model.PendingActionResolveResult, error)
}

// AttentionEntries exposes the read-only unified attention queue to the management chat.
func AttentionEntries(accounts Accounts, attention Attention) []agenttool.Entry {
	return []agenttool.Entry{
		entry(accounts, builtin("attention.list", "List pending confirmations and alerts", "Read the unified Needs You / Attention queue across outbox drafts, background pending actions, Chat approvals, Chat questions, uncertain/expired alerts, and resolved history. Filter by bucket (all|outbox|action|question|attention|resolved), botID, q, limit, and cursor.", true, true, 15, object(`"bucket":`+enum("all", "outbox", "action", "question", "attention", "resolved")+`,"botID":{"type":"string"},"q":{"type":"string"},"limit":{"type":"integer"},"cursor":{"type":"string"}`), "needs_you", "approvals", "pending", "alerts", "drafts", "questions", "inbox"), func(ctx context.Context, a Access, in attentionListInput) (any, error) {
			if attention == nil {
				return nil, errors.ErrUnavailable.New("Attention service is unavailable.")
			}
			res, err := attention.List(ctx, a.Subject, model.AttentionQuery{
				Bucket: in.Bucket,
				BotID:  in.BotID,
				Q:      in.Q,
				Limit:  in.Limit,
				Cursor: in.Cursor,
			})
			if err != nil {
				return nil, err
			}
			items := make([]attentionItemOutput, 0, len(res.Items))
			for _, it := range res.Items {
				items = append(items, attentionItemValue(it))
			}
			return map[string]any{
				"counts":     res.Counts,
				"truncated":  res.Truncated,
				"items":      items,
				"nextCursor": res.NextCursor,
			}, nil
		}),
	}
}

// PendingActionEntries exposes human-authorized approval, rejection, and resolution of background pending actions.
// Background Runs are strictly forbidden from calling pending_action.act (enforced here and in RunPolicy).
func PendingActionEntries(accounts Accounts, actions PendingActions) []agenttool.Entry {
	return []agenttool.Entry{
		entry(accounts, builtin("pending_action.act", "Approve, reject or resolve pending action", "Act on one background Run pending_action: op approve executes the queued write action (optionally with editedArgs); op reject denies it (optional reason); op resolve manually settles an uncertain action (action: mark_resolved or resolve_and_recreate, optional note). Call when the user decides; unavailable in background runs.", false, true, 30, object(`"op":`+enum("approve", "reject", "resolve")+`,"actionID":{"type":"string"},"requestID":{"type":"string"},"editedArgs":{"type":"object"},"reason":{"type":"string"},"action":`+enum(model.PendingActionResolveMark, model.PendingActionResolveAndRecreate)+`,"note":{"type":"string"}`, "op", "actionID"), "approve", "reject", "resolve", "pending_action", "confirmation"), func(ctx context.Context, a Access, in pendingActionActInput) (any, error) {
			if actions == nil {
				return nil, errors.ErrUnavailable.New("Pending action service is unavailable.")
			}
			if a.RunID != "" || a.ParentRunID != "" || a.AutomationID != "" {
				return nil, errors.ErrPermissionDenied.New("Background runs cannot act on pending actions.")
			}
			reqID := cmp.Or(in.RequestID, string(base.NewToolCallID()))
			switch in.Op {
			case "approve":
				if in.Note != "" || in.Action != "" {
					return nil, agenttool.ArgumentFailure("note and action apply only to resolve")
				}
				row, err := actions.Decide(ctx, a.Subject, in.ActionID, model.PendingActionDecisionInput{
					Decision:     model.PendingActionDecisionApprove,
					RequestID:    reqID,
					EditedArgs:   in.EditedArgs,
					RejectReason: in.Reason,
				})
				if err != nil {
					return nil, err
				}
				return pendingActionValue(row), nil
			case "reject":
				if in.Note != "" || in.Action != "" || len(in.EditedArgs) > 0 {
					return nil, agenttool.ArgumentFailure("reject takes actionID and optional requestID/reason")
				}
				row, err := actions.Decide(ctx, a.Subject, in.ActionID, model.PendingActionDecisionInput{
					Decision:     model.PendingActionDecisionReject,
					RequestID:    reqID,
					RejectReason: in.Reason,
				})
				if err != nil {
					return nil, err
				}
				return pendingActionValue(row), nil
			case "resolve":
				if len(in.EditedArgs) > 0 || in.Reason != "" {
					return nil, agenttool.ArgumentFailure("resolve takes actionID and optional action/note/requestID")
				}
				res, err := actions.Resolve(ctx, a.Subject, in.ActionID, model.PendingActionResolveInput{
					Action:    cmp.Or(in.Action, model.PendingActionResolveMark),
					RequestID: reqID,
					Note:      in.Note,
				})
				if err != nil {
					return nil, err
				}
				out := map[string]any{"action": pendingActionValue(res.Action)}
				if res.NewAction != nil {
					out["newAction"] = pendingActionValue(*res.NewAction)
				}
				return out, nil
			}
			return nil, invalidOp(in.Op)
		}),
	}
}

type attentionListInput struct {
	Bucket string `json:"bucket"`
	BotID  string `json:"botID"`
	Q      string `json:"q"`
	Limit  int    `json:"limit"`
	Cursor string `json:"cursor"`
}

type pendingActionActInput struct {
	Op         string               `json:"op"`
	ActionID   base.PendingActionID `json:"actionID"`
	RequestID  string               `json:"requestID"`
	EditedArgs jsontext.Value       `json:"editedArgs,omitzero"`
	Reason     string               `json:"reason"`
	Action     string               `json:"action"`
	Note       string               `json:"note"`
}

type pendingActionOutput struct {
	ID                 base.PendingActionID `json:"id"`
	RunID              base.RunID           `json:"runID"`
	AutomationID       base.TaskID          `json:"automationID"`
	BotID              base.BotID           `json:"botID,omitempty"`
	BotStopEpoch       int64                `json:"botStopEpoch"`
	ToolID             string               `json:"toolID"`
	ToolTitle          string               `json:"toolTitle"`
	Args               jsontext.Value       `json:"args,omitzero"`
	EditedArgs         jsontext.Value       `json:"editedArgs,omitzero"`
	State              string               `json:"state"`
	CallID             base.ToolCallID      `json:"callID,omitempty"`
	DecidedBy          string               `json:"decidedBy,omitempty"`
	RejectReason       string               `json:"rejectReason,omitempty"`
	ReplacedByActionID base.PendingActionID `json:"replacedByActionID,omitempty"`
	Result             jsontext.Value       `json:"result,omitzero"`
	ErrorMessage       string               `json:"errorMessage,omitempty"`
	ExpiresAt          *time.Time           `json:"expiresAt,omitempty"`
	CreatedAt          time.Time            `json:"createdAt"`
	UpdatedAt          time.Time            `json:"updatedAt"`
}

func sqlJSONValue(v sqltype.JSON) jsontext.Value {
	if v.IsSQLNull() {
		return nil
	}
	trimmed := strings.TrimSpace(string(v.Bytes()))
	if trimmed == "" {
		return nil
	}
	val := jsontext.Value(trimmed)
	if !val.IsValid() {
		return nil
	}
	return val
}

func pendingActionValue(row model.PendingAction) pendingActionOutput {
	row = RedactPendingAction(row)
	return pendingActionOutput{
		ID:                 row.ID,
		RunID:              row.RunID,
		AutomationID:       row.AutomationID,
		BotID:              row.BotID,
		BotStopEpoch:       row.BotStopEpoch,
		ToolID:             row.ToolID,
		ToolTitle:          row.ToolTitle,
		Args:               sqlJSONValue(row.ArgsJSON),
		EditedArgs:         sqlJSONValue(row.EditedArgsJSON),
		State:              row.State,
		CallID:             row.CallID,
		DecidedBy:          row.DecidedBy,
		RejectReason:       row.RejectReason,
		ReplacedByActionID: row.ReplacedByActionID,
		Result:             sqlJSONValue(row.ResultJSON),
		ErrorMessage:       row.ErrorMessage,
		ExpiresAt:          row.ExpiresAt,
		CreatedAt:          row.CreatedAt.Local(),
		UpdatedAt:          row.UpdatedAt.Local(),
	}
}

type attentionItemOutput struct {
	ID              string                 `json:"id"`
	Bucket          string                 `json:"bucket"`
	Kind            string                 `json:"kind"`
	Title           string                 `json:"title"`
	Summary         string                 `json:"summary,omitempty"`
	Status          string                 `json:"status"`
	BotID           string                 `json:"botID,omitempty"`
	BotName         string                 `json:"botName,omitempty"`
	AutomationID    string                 `json:"automationID,omitempty"`
	AutomationName  string                 `json:"automationName,omitempty"`
	RunID           string                 `json:"runID,omitempty"`
	SessionID       string                 `json:"sessionID,omitempty"`
	CreatedAt       time.Time              `json:"createdAt"`
	UpdatedAt       time.Time              `json:"updatedAt"`
	Outbox          *outboxSummary         `json:"outbox,omitempty"`
	PendingAction   *pendingActionOutput   `json:"pendingAction,omitempty"`
	ChatApproval    *model.ChatApproval    `json:"chatApproval,omitempty"`
	ChatQuestion    *model.ChatQuestion    `json:"chatQuestion,omitempty"`
	AutomationAlert *model.AutomationAlert `json:"automationAlert,omitempty"`
}

func attentionItemValue(it model.AttentionItem) attentionItemOutput {
	out := attentionItemOutput{
		ID:              it.ID,
		Bucket:          it.Bucket,
		Kind:            it.Kind,
		Title:           it.Title,
		Summary:         it.Summary,
		Status:          it.Status,
		BotID:           it.BotID,
		BotName:         it.BotName,
		AutomationID:    it.AutomationID,
		AutomationName:  it.AutomationName,
		RunID:           it.RunID,
		SessionID:       it.SessionID,
		CreatedAt:       it.CreatedAt.Local(),
		UpdatedAt:       it.UpdatedAt.Local(),
		ChatApproval:    it.ChatApproval,
		ChatQuestion:    it.ChatQuestion,
		AutomationAlert: it.AutomationAlert,
	}
	if it.Outbox != nil {
		ob := outboxSummaryFor(*it.Outbox)
		out.Outbox = &ob
	}
	if it.PendingAction != nil {
		pa := pendingActionValue(*it.PendingAction)
		out.PendingAction = &pa
	}
	return out
}
