package http

import (
	"cmp"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strings"
	"time"

	"github.com/vibeidle/morning/internal/morning/model"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
)

// PendingActionEditableFieldResp describes one whitelisted non-identity argument field editable during approval.
type PendingActionEditableFieldResp struct {
	// Name is the argument property key allowed to be edited.
	Name string `json:"name" binding:"required"`
	// Type is string, array, number, or boolean.
	Type string `json:"type" binding:"required"`
	// Title is a human-readable label for the field.
	Title string `json:"title,omitempty"`
	// Value is the current effective value of the field.
	Value any `json:"value,omitempty"`
}

// PendingActionResp represents a background Run write-tool approval card with secret-redacted arguments.
type PendingActionResp struct {
	// ID is the pending action TypeID (act_ prefix).
	ID string `json:"id" binding:"required"`
	// RunID is the originating background Run ID.
	RunID string `json:"runID" binding:"required"`
	// AutomationID is the originating Automation ID.
	AutomationID string `json:"automationID" binding:"required"`
	// BotID is the owning Bot ID, if any.
	BotID string `json:"botID,omitempty"`
	// BotStopEpoch is the Bot stop epoch frozen at action creation.
	BotStopEpoch int64 `json:"botStopEpoch"`
	// ToolID is the canonical tool identifier.
	ToolID string `json:"toolID" binding:"required"`
	// ToolTitle is the human-readable tool title.
	ToolTitle string `json:"toolTitle" binding:"required"`
	// DescriptorDigest hashes the tool declaration and channel account fingerprint frozen at creation.
	DescriptorDigest string `json:"descriptorDigest" binding:"required"`
	// Args is the frozen tool argument payload with sensitive fields masked.
	Args map[string]any `json:"args,omitempty"`
	// ArgsDigest is the canonical SHA-256 digest of the original arguments.
	ArgsDigest string `json:"argsDigest" binding:"required"`
	// EditedArgs holds whitelisted administrator edits with sensitive fields masked, when present.
	EditedArgs map[string]any `json:"editedArgs,omitempty"`
	// EditableFields enumerates whitelisted non-identity fields that may be adjusted before approval.
	EditableFields []PendingActionEditableFieldResp `json:"editableFields,omitempty"`
	// State is pending, dispatching, succeeded, failed_no_effect, uncertain, rejected, expired, canceled, or resolved.
	State string `json:"state" binding:"required"`
	// CallID is the host-allocated execution call ID once dispatched.
	CallID string `json:"callID,omitempty"`
	// DecidedBy is the administrator subject that decided or resolved the action.
	DecidedBy string `json:"decidedBy,omitempty"`
	// RejectReason carries an optional rejection or resolution note.
	RejectReason string `json:"rejectReason,omitempty"`
	// ReplacedByActionID links an uncertain action resolved via resolve_and_recreate to its successor.
	ReplacedByActionID string `json:"replacedByActionID,omitempty"`
	// Result carries the structured execution result once succeeded (any JSON value, with sensitive fields masked).
	Result *jsontext.Value `json:"result,omitzero" swaggertype:"object" extensions:"x-json-value"`
	// ErrorMessage explains why an action failed, expired, was canceled, or became uncertain.
	ErrorMessage string `json:"errorMessage,omitempty"`
	// ExpiresAt is the approval deadline in UTC.
	ExpiresAt *time.Time `json:"expiresAt,omitempty"`
	// CreatedAt is the creation timestamp.
	CreatedAt time.Time `json:"createdAt" binding:"required"`
	// UpdatedAt is the last state update timestamp.
	UpdatedAt time.Time `json:"updatedAt" binding:"required"`
}

// PendingActionDecisionReq approves or rejects a pending background Run action.
type PendingActionDecisionReq struct {
	// Decision is approve or reject.
	Decision string `json:"decision" binding:"required" enums:"approve,reject"`
	// RequestID is the caller-supplied idempotency key for this decision.
	RequestID string `json:"requestID" binding:"required"`
	// EditedArgs optionally overrides whitelisted non-identity fields when approving.
	EditedArgs map[string]any `json:"editedArgs,omitempty"`
	// RejectReason optionally explains why the action was rejected.
	RejectReason string `json:"rejectReason,omitempty"`
}

// PendingActionResolveReq resolves an uncertain pending action.
type PendingActionResolveReq struct {
	// Action is mark_resolved or resolve_and_recreate.
	Action string `json:"action" binding:"required" enums:"mark_resolved,resolve_and_recreate"`
	// RequestID is the caller-supplied idempotency key for this resolution.
	RequestID string `json:"requestID" binding:"required"`
	// Note optionally records manual verification context.
	Note string `json:"note,omitempty"`
}

// PendingActionResolveResp reports the resolved uncertain action and any newly recreated pending action.
type PendingActionResolveResp struct {
	// Action is the updated resolved action.
	Action PendingActionResp `json:"action" binding:"required"`
	// NewAction is populated only for resolve_and_recreate.
	NewAction *PendingActionResp `json:"newAction,omitempty"`
}

func decodeRedactedObjectMap(raw jsontext.Value) map[string]any {
	redacted := morningtool.RedactSensitiveJSON(raw)
	var m map[string]any
	if err := json.Unmarshal(redacted, &m); err != nil || m == nil {
		return map[string]any{}
	}
	return m
}

func redactedJSONValuePtr(raw jsontext.Value) *jsontext.Value {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return nil
	}
	redacted := morningtool.RedactSensitiveJSON(jsontext.Value(trimmed))
	if !redacted.IsValid() {
		return nil
	}
	return &redacted
}

func pendingActionResp(v model.PendingAction) PendingActionResp {
	resp := PendingActionResp{
		ID:                 string(v.ID),
		RunID:              string(v.RunID),
		AutomationID:       string(v.AutomationID),
		BotID:              string(v.BotID),
		BotStopEpoch:       v.BotStopEpoch,
		ToolID:             v.ToolID,
		ToolTitle:          v.ToolTitle,
		DescriptorDigest:   v.DescriptorDigest,
		Args:               decodeRedactedObjectMap(jsontext.Value(v.ArgsJSON.Bytes())),
		ArgsDigest:         v.ArgsDigest,
		State:              v.State,
		CallID:             string(v.CallID),
		DecidedBy:          v.DecidedBy,
		RejectReason:       cmp.Or(v.RejectReason, v.ResolveNote),
		ReplacedByActionID: string(v.ReplacedByActionID),
		ErrorMessage:       v.ErrorMessage,
		CreatedAt:          v.CreatedAt.Local(),
		UpdatedAt:          v.UpdatedAt.Local(),
	}
	if !v.EditedArgsJSON.IsSQLNull() && len(v.EditedArgsJSON.Bytes()) > 0 {
		resp.EditedArgs = decodeRedactedObjectMap(jsontext.Value(v.EditedArgsJSON.Bytes()))
	}
	if fields := morningtool.ExtractEditableFields(morningtool.RedactSensitiveJSON(v.EffectiveArgs())); len(fields) > 0 {
		resp.EditableFields = make([]PendingActionEditableFieldResp, len(fields))
		for i, f := range fields {
			resp.EditableFields[i] = PendingActionEditableFieldResp{
				Name:  f.Name,
				Type:  f.Type,
				Title: f.Title,
				Value: f.Value,
			}
		}
	}
	if !v.ResultJSON.IsSQLNull() && len(v.ResultJSON.Bytes()) > 0 {
		resp.Result = redactedJSONValuePtr(jsontext.Value(v.ResultJSON.Bytes()))
	}
	if v.ExpiresAt != nil && !v.ExpiresAt.IsZero() {
		t := v.ExpiresAt.Local()
		resp.ExpiresAt = &t
	}
	return resp
}
