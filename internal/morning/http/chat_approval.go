package http

import (
	"encoding/json/jsontext"
	"time"

	"github.com/gin-gonic/gin"

	basehttp "github.com/vibeidle/morning/internal/base/http"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// ChatApprovalResp projects one Chat 4A interactive tool approval card.
type ChatApprovalResp struct {
	// ID is the Agent entry TypeID (ae_ prefix).
	ID string `json:"id" binding:"required"`
	// SessionID is the owning morning chat session ID.
	SessionID string `json:"sessionID" binding:"required"`
	// MessageID is the assistant turn message ID that requested approval.
	MessageID string `json:"messageID" binding:"required"`
	// BotID is the Bot bound to this Chat session, if any.
	BotID string `json:"botID,omitempty"`
	// BotStopEpoch is the frozen Bot stop epoch at approval request time.
	BotStopEpoch int64 `json:"botStopEpoch,omitempty"`
	// ToolID is the canonical tool identifier.
	ToolID string `json:"toolID" binding:"required"`
	// ToolTitle is the human-readable tool title.
	ToolTitle string `json:"toolTitle" binding:"required"`
	// Op is the optional sub-operation verb extracted from arguments.
	Op string `json:"op,omitempty"`
	// Args holds the frozen tool arguments with sensitive fields redacted.
	Args jsontext.Value `json:"args" swaggertype:"object"`
	// ArgsDigest is the canonical SHA-256 digest of frozen arguments.
	ArgsDigest string `json:"argsDigest" binding:"required"`
	// DescriptorDigest hashes the live tool schema and channel account fingerprint.
	DescriptorDigest string `json:"descriptorDigest" binding:"required"`
	// DisableSessionAllow is true when the server forbids session-wide approval for this card.
	DisableSessionAllow bool `json:"disableSessionAllow,omitempty"`
	// ExecWarning is present when a plugin requests local OS process execution (exec: true).
	ExecWarning string `json:"execWarning,omitempty"`
	// Capabilities summarizes the resulting plugin capability inventory when approving plugin changes.
	Capabilities jsontext.Value `json:"capabilities,omitempty" swaggertype:"object"`
	// Findings lists static security scan findings for plugin changes awaiting approval.
	Findings jsontext.Value `json:"findings,omitempty" swaggertype:"object" extensions:"x-json-value"`
	// InUse summarizes active host resources (automations, pinned pages, mounts, own tables) using a plugin before disable or uninstall.
	InUse jsontext.Value `json:"inUse,omitempty" swaggertype:"object"`
	// Status is pending, dispatching, answered, canceled, superseded, or expired.
	Status string `json:"status" binding:"required"`
	// DecisionMode is approve_once, approve_session, or reject once decided.
	DecisionMode string `json:"decisionMode,omitempty"`
	// CancelRequested indicates a dispatching approval was asked to cancel and will not auto-resume.
	CancelRequested bool `json:"cancelRequested,omitempty"`
	// CanDecide reports whether the current administrator may decide this card.
	CanDecide bool `json:"canDecide"`
	// CanResume reports whether a saved result is waiting to resume the turn.
	CanResume bool `json:"canResume"`
	// ResumeError explains why continuation did not start yet, if any.
	ResumeError string `json:"resumeError,omitempty"`
	// Result carries the settled tool execution or rejection payload.
	Result jsontext.Value `json:"result,omitempty" swaggertype:"object"`
	// CreatedAt is the card creation timestamp.
	CreatedAt time.Time `json:"createdAt" binding:"required"`
}

// ChatApprovalsResp lists Chat 4A tool approval cards in a session.
type ChatApprovalsResp struct {
	Items []ChatApprovalResp `json:"items" binding:"required"`
}

// DecideChatApprovalReq submits an administrator decision on a Chat 4A tool approval card.
type DecideChatApprovalReq struct {
	// Decision is approve_once, approve_session, or reject.
	Decision string `json:"decision" binding:"required" enums:"approve_once,approve_session,reject"`
	// RequestID is the caller-supplied idempotency key.
	RequestID string `json:"requestID" binding:"required"`
	// RejectReason optionally explains why the tool call was rejected.
	RejectReason string `json:"rejectReason,omitempty"`
}

func chatApprovalResp(v model.ChatApproval) ChatApprovalResp {
	return ChatApprovalResp{
		ID:                  string(v.ID),
		SessionID:           v.SessionID,
		MessageID:           v.MessageID,
		BotID:               string(v.BotID),
		BotStopEpoch:        v.BotStopEpoch,
		ToolID:              v.ToolID,
		ToolTitle:           v.ToolTitle,
		Op:                  v.Op,
		Args:                v.Args,
		ArgsDigest:          v.ArgsDigest,
		DescriptorDigest:    v.DescriptorDigest,
		DisableSessionAllow: v.DisableSessionAllow,
		ExecWarning:         v.ExecWarning,
		Capabilities:        v.Capabilities,
		Findings:            v.Findings,
		InUse:               v.InUse,
		Status:              v.Status,
		DecisionMode:        v.DecisionMode,
		CancelRequested:     v.CancelRequested,
		CanDecide:           v.CanDecide,
		CanResume:           v.CanResume,
		ResumeError:         v.ResumeError,
		Result:              v.Result,
		CreatedAt:           v.CreatedAt.Local(),
	}
}

type chatApprovalURI struct {
	SessionID string `uri:"sessionID" binding:"required"`
	EntryID   string `uri:"entryID" binding:"required"`
}

// handleChatApprovals lists Chat 4A tool approval cards for a session.
//
//	@Summary		List chat tool approvals
//	@Description	Administrator only. Lists durable interactive tool approval cards (Kind=tool_approval) in a morning chat session. Question cards remain under /questions.
//	@ID				listChatApprovals
//	@Tags			Morning chat
//	@Produce		json
//	@Param			sessionID	path		string	true	"Chat session key"
//	@Success		200			{object}	SuccessResp[ChatApprovalsResp]
//	@Failure		400			{object}	basehttp.Response	"Invalid request"
//	@Failure		401			{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403			{object}	basehttp.Response	"Administrator required"
//	@Failure		404			{object}	basehttp.Response	"Session not found"
//	@Failure		default		{object}	basehttp.Response	"Read failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/chat/sessions/{sessionID}/approvals [get]
func (s *Service) handleChatApprovals(c *gin.Context) {
	u, ok := s.currentPrincipal(c)
	if !ok {
		return
	}
	var uri struct {
		SessionID string `uri:"sessionID" binding:"required"`
	}
	if c.ShouldBindUri(&uri) != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument)
		return
	}
	items, err := s.chat.Approvals(c.Request.Context(), u.Subject, uri.SessionID)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	out := make([]ChatApprovalResp, 0, len(items))
	for _, item := range items {
		out = append(out, chatApprovalResp(item))
	}
	basehttp.Success(c, ChatApprovalsResp{Items: out})
}

// handleDecideChatApproval approves (once or for the session) or rejects a Chat 4A tool approval card.
//
//	@Summary		Decide a chat tool approval
//	@Description	Administrator only. Approves (approve_once or approve_session) or rejects a pending Chat 4A tool approval card with idempotency keyed by requestID. approve_session persists the grant in workflow.db atomically with the dispatch claim.
//	@ID				decideChatApproval
//	@Tags			Morning chat
//	@Accept			json
//	@Produce		json
//	@Param			sessionID	path		string					true	"Chat session key"
//	@Param			entryID		path		string					true	"Deferred Agent entry TypeID (ae_ prefix)"
//	@Param			body		body		DecideChatApprovalReq	true	"Decision payload"
//	@Success		200			{object}	SuccessResp[ChatApprovalResp]
//	@Failure		400			{object}	basehttp.Response	"Invalid decision or entry is not a tool approval"
//	@Failure		401			{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403			{object}	basehttp.Response	"Administrator or principal mismatch, or read_only mode"
//	@Failure		404			{object}	basehttp.Response	"Session or approval entry not found"
//	@Failure		409			{object}	basehttp.Response	"Already decided, dispatching, Bot disabled/epoch mismatch, descriptor changed, or requestID payload mismatch"
//	@Failure		default		{object}	basehttp.Response	"Execution or storage failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/chat/sessions/{sessionID}/approvals/{entryID} [post]
func (s *Service) handleDecideChatApproval(c *gin.Context) {
	u, ok := s.currentPrincipal(c)
	if !ok {
		return
	}
	var uri chatApprovalURI
	if c.ShouldBindUri(&uri) != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument)
		return
	}
	entryID := base.AgentEntryID(uri.EntryID)
	if err := entryID.Validate(); err != nil {
		basehttp.Fail(c, err)
		return
	}
	var req DecideChatApprovalReq
	if !readJSON(c, &req) {
		return
	}
	card, err := s.chat.DecideApproval(c.Request.Context(), u.Subject, uri.SessionID, entryID, model.ChatApprovalDecisionInput{
		Decision:     req.Decision,
		RequestID:    req.RequestID,
		RejectReason: req.RejectReason,
	})
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, chatApprovalResp(card))
}

// handleResumeChatApproval retries continuation for an answered Chat 4A tool approval card without re-executing the tool.
//
//	@Summary		Resume an answered chat tool approval
//	@Description	Only the original currently authorized administrator may resume. Uses the saved approval result and existing reserved resume input without re-executing the tool. Pending, dispatching, or already resumed states return the current card projection idempotently.
//	@ID				resumeChatApproval
//	@Tags			Morning chat
//	@Produce		json
//	@Param			sessionID	path		string	true	"Chat session key"
//	@Param			entryID		path		string	true	"Deferred Agent entry TypeID (ae_ prefix)"
//	@Success		200			{object}	SuccessResp[ChatApprovalResp]
//	@Failure		400			{object}	basehttp.Response	"Invalid identity or entry is not a tool approval"
//	@Failure		401			{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403			{object}	basehttp.Response	"Original caller required"
//	@Failure		404			{object}	basehttp.Response	"Session or approval entry not found"
//	@Failure		default		{object}	basehttp.Response	"Resume failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/chat/sessions/{sessionID}/approvals/{entryID}/resume [post]
func (s *Service) handleResumeChatApproval(c *gin.Context) {
	u, ok := s.currentPrincipal(c)
	if !ok {
		return
	}
	var uri chatApprovalURI
	if c.ShouldBindUri(&uri) != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument)
		return
	}
	entryID := base.AgentEntryID(uri.EntryID)
	if err := entryID.Validate(); err != nil {
		basehttp.Fail(c, err)
		return
	}
	card, err := s.chat.ResumeApproval(c.Request.Context(), u.Subject, uri.SessionID, entryID)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, chatApprovalResp(card))
}
