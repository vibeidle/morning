package model

import (
	"encoding/json/jsontext"
	"slices"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

// PendingAction lifecycle states (background Run write-tool approval track).
const (
	PendingActionStatePending        = "pending"
	PendingActionStateDispatching    = "dispatching"
	PendingActionStateSucceeded      = "succeeded"
	PendingActionStateFailedNoEffect = "failed_no_effect"
	PendingActionStateUncertain      = "uncertain"
	PendingActionStateRejected       = "rejected"
	PendingActionStateExpired        = "expired"
	PendingActionStateCanceled       = "canceled"
	PendingActionStateResolved       = "resolved"

	PendingActionDecisionApprove = "approve"
	PendingActionDecisionReject  = "reject"

	PendingActionResolveMark        = "mark_resolved"
	PendingActionResolveAndRecreate = "resolve_and_recreate"

	DefaultPendingActionTTL = 24 * time.Hour
)

// ValidPendingActionState reports whether state is a recognized pending_actions state.
func ValidPendingActionState(state string) bool {
	return slices.Contains([]string{
		PendingActionStatePending,
		PendingActionStateDispatching,
		PendingActionStateSucceeded,
		PendingActionStateFailedNoEffect,
		PendingActionStateUncertain,
		PendingActionStateRejected,
		PendingActionStateExpired,
		PendingActionStateCanceled,
		PendingActionStateResolved,
	}, state)
}

// PendingAction records a background Run non-outbound write-tool call awaiting administrator approval.
type PendingAction struct {
	ID                    base.PendingActionID `json:"id" gorm:"column:id;type:text;primaryKey"`
	RunID                 base.RunID           `json:"runID" gorm:"column:run_id;type:text;not null"`
	AutomationID          base.TaskID          `json:"automationID" gorm:"column:automation_id;type:text;not null"`
	BotID                 base.BotID           `json:"botID" gorm:"column:bot_id;type:text;not null;default:''"`
	BotStopEpoch          int64                `json:"botStopEpoch" gorm:"column:bot_stop_epoch;type:bigint;not null;default:0"`
	ToolID                string               `json:"toolID" gorm:"column:tool_id;type:text;not null"`
	ToolTitle             string               `json:"toolTitle" gorm:"column:tool_title;type:text;not null;default:''"`
	DescriptorDigest      string               `json:"descriptorDigest" gorm:"column:descriptor_digest;type:text;not null"`
	GovernanceJSON        sqltype.JSON         `json:"governanceJSON" gorm:"column:governance_json;type:json"`
	ArgsJSON              sqltype.JSON         `json:"argsJSON" gorm:"column:args_json;type:json;not null"`
	SecretRef             string               `json:"-" gorm:"column:secret_ref;type:text;not null;default:''"`
	ArgsDigest            string               `json:"argsDigest" gorm:"column:args_digest;type:text;not null"`
	EditedArgsJSON        sqltype.JSON         `json:"editedArgsJSON" gorm:"column:edited_args_json;type:json"`
	State                 string               `json:"state" gorm:"column:state;type:text;not null;default:'pending'"`
	CallID                base.ToolCallID      `json:"callID" gorm:"column:call_id;type:text;not null;default:''"`
	DecisionRequestID     string               `json:"decisionRequestID" gorm:"column:decision_request_id;type:text;not null;default:''"`
	DecisionPayloadDigest string               `json:"decisionPayloadDigest" gorm:"column:decision_payload_digest;type:text;not null;default:''"`
	DecidedBy             string               `json:"decidedBy" gorm:"column:decided_by;type:text;not null;default:''"`
	ResolvedBy            string               `json:"resolvedBy,omitempty" gorm:"column:resolved_by;type:text;not null;default:''"`
	ResolveRequestID      string               `json:"resolveRequestID,omitempty" gorm:"column:resolve_request_id;type:text;not null;default:''"`
	ResolvePayloadDigest  string               `json:"resolvePayloadDigest,omitempty" gorm:"column:resolve_payload_digest;type:text;not null;default:''"`
	ResolveNote           string               `json:"resolveNote,omitempty" gorm:"column:resolve_note;type:text;not null;default:''"`
	RejectReason          string               `json:"rejectReason" gorm:"column:reject_reason;type:text;not null;default:''"`
	ReplacedByActionID    base.PendingActionID `json:"replacedByActionID" gorm:"column:replaced_by_action_id;type:text;not null;default:''"`
	ResultJSON            sqltype.JSON         `json:"resultJSON" gorm:"column:result_json;type:json"`
	ErrorMessage          string               `json:"errorMessage" gorm:"column:error_message;type:text;not null;default:''"`
	ExpiresAt             *time.Time           `json:"expiresAt,omitempty" gorm:"column:expires_at;type:time"`
	CreatedAt             time.Time            `json:"createdAt" gorm:"column:created_at;type:time;not null"`
	UpdatedAt             time.Time            `json:"updatedAt" gorm:"column:updated_at;type:time;not null"`
}

// TableName fixes the physical table name.
func (PendingAction) TableName() string { return "pending_actions" }

// ApprovalSecret isolates sensitive argument field values away from pending_actions.args_json
// and agent_session_entries.deferred until authorized execution.
type ApprovalSecret struct {
	ID          string    `json:"id" gorm:"column:id;type:text;primaryKey"`
	PayloadJSON string    `json:"-" gorm:"column:payload_json;type:text;not null"`
	CreatedAt   time.Time `json:"createdAt" gorm:"column:created_at;type:time;not null"`
}

// TableName fixes the physical table name.
func (ApprovalSecret) TableName() string { return "approval_secrets" }

// EffectiveArgs returns EditedArgsJSON when present, otherwise ArgsJSON.
func (p PendingAction) EffectiveArgs() jsontext.Value {
	if !p.EditedArgsJSON.IsSQLNull() && len(p.EditedArgsJSON.Bytes()) > 0 {
		return jsontext.Value(p.EditedArgsJSON.Bytes())
	}
	if !p.ArgsJSON.IsSQLNull() && len(p.ArgsJSON.Bytes()) > 0 {
		return jsontext.Value(p.ArgsJSON.Bytes())
	}
	return jsontext.Value(`{}`)
}

// PendingActionDecisionInput carries an administrator approve/reject decision with idempotency key.
type PendingActionDecisionInput struct {
	Decision     string
	RequestID    string
	EditedArgs   jsontext.Value
	RejectReason string
}

// PendingActionResolveInput carries an administrator resolution for an uncertain pending action.
type PendingActionResolveInput struct {
	Action    string
	RequestID string
	Note      string
}

// PendingActionResolveResult reports the resolved uncertain action and any recreated successor action.
type PendingActionResolveResult struct {
	Action    PendingAction  `json:"action"`
	NewAction *PendingAction `json:"newAction,omitempty"`
}
