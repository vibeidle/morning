package http

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"

	"github.com/gin-gonic/gin"

	basehttp "github.com/vibeidle/morning/internal/base/http"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// PendingActionService manages background Run write-tool approvals and uncertain resolution.
type PendingActionService interface {
	Get(context.Context, string, base.PendingActionID) (model.PendingAction, error)
	Decide(context.Context, string, base.PendingActionID, model.PendingActionDecisionInput) (model.PendingAction, error)
	Resolve(context.Context, string, base.PendingActionID, model.PendingActionResolveInput) (model.PendingActionResolveResult, error)
}

func (s *Service) initPendingActionRouter(api *gin.RouterGroup) {
	actions := api.Group("/pending-actions", s.requirePendingActions)
	actions.GET("/:actionID", s.requestTimeout, s.handleGetPendingAction)
	actions.POST("/:actionID/decision", s.handleDecidePendingAction)
	actions.POST("/:actionID/resolve", s.requestTimeout, s.handleResolvePendingAction)
}

func (s *Service) requirePendingActions(c *gin.Context) {
	if s.pendingActions == nil {
		basehttp.Fail(c, errors.ErrUnavailable)
		return
	}
	c.Next()
}

type pendingActionURI struct {
	ActionID string `uri:"actionID" binding:"required"`
}

func pendingActionPath(c *gin.Context) (base.PendingActionID, bool) {
	var uri pendingActionURI
	if c.ShouldBindUri(&uri) != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument)
		return "", false
	}
	id := base.PendingActionID(uri.ActionID)
	if err := id.Validate(); err != nil {
		basehttp.Fail(c, err)
		return "", false
	}
	return id, true
}

// handleGetPendingAction reads a single background Run pending action.
//
//	@Summary		Get a pending background action
//	@Description	Administrator only. Returns a single background Run write-tool approval record with sensitive argument fields redacted.
//	@ID				getPendingAction
//	@Tags			Outbox
//	@Produce		json
//	@Param			actionID	path		string	true	"Pending action TypeID (act_ prefix)"
//	@Success		200			{object}	SuccessResp[PendingActionResp]
//	@Failure		400			{object}	basehttp.Response	"Invalid pending action ID"
//	@Failure		401			{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403			{object}	basehttp.Response	"Administrator required"
//	@Failure		404			{object}	basehttp.Response	"Pending action not found"
//	@Failure		default		{object}	basehttp.Response	"Read failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/pending-actions/{actionID} [get]
func (s *Service) handleGetPendingAction(c *gin.Context) {
	u, ok := s.currentPrincipal(c)
	if !ok {
		return
	}
	id, ok := pendingActionPath(c)
	if !ok {
		return
	}
	row, err := s.pendingActions.Get(c.Request.Context(), u.Subject, id)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, pendingActionResp(row))
}

// handleDecidePendingAction approves or rejects a pending background Run write action.
//
//	@Summary		Decide a pending background action
//	@Description	Administrator only. Approves or rejects a pending background Run write action with lock-internal idempotency keyed by requestID. Replaying the same requestID with the same payload returns the committed receipt; a different payload returns 409.
//	@ID				decidePendingAction
//	@Tags			Outbox
//	@Accept			json
//	@Produce		json
//	@Param			actionID	path		string						true	"Pending action TypeID (act_ prefix)"
//	@Param			body		body		PendingActionDecisionReq	true	"Decision request"
//	@Success		200			{object}	SuccessResp[PendingActionResp]
//	@Failure		400			{object}	basehttp.Response	"Invalid decision or editedArgs"
//	@Failure		401			{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403			{object}	basehttp.Response	"Administrator required"
//	@Failure		404			{object}	basehttp.Response	"Pending action not found"
//	@Failure		409			{object}	basehttp.Response	"State, expiration, Bot stopEpoch, descriptor, or idempotency payload conflict"
//	@Failure		503			{object}	basehttp.Response	"Target channel offline or service unavailable"
//	@Failure		default		{object}	basehttp.Response	"Execution or storage failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/pending-actions/{actionID}/decision [post]
func (s *Service) handleDecidePendingAction(c *gin.Context) {
	u, ok := s.currentPrincipal(c)
	if !ok {
		return
	}
	id, ok := pendingActionPath(c)
	if !ok {
		return
	}
	var req PendingActionDecisionReq
	if !readJSON(c, &req) {
		return
	}
	var editedRaw jsontext.Value
	if len(req.EditedArgs) > 0 {
		b, mErr := json.Marshal(req.EditedArgs)
		if mErr != nil {
			basehttp.Fail(c, errors.ErrInvalidArgument.Wrap(mErr, "Invalid editedArgs"))
			return
		}
		editedRaw = jsontext.Value(b)
	}
	row, err := s.pendingActions.Decide(c.Request.Context(), u.Subject, id, model.PendingActionDecisionInput{
		Decision:     req.Decision,
		RequestID:    req.RequestID,
		EditedArgs:   editedRaw,
		RejectReason: req.RejectReason,
	})
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, pendingActionResp(row))
}

// handleResolvePendingAction resolves an uncertain background Run pending action.
//
//	@Summary		Resolve an uncertain pending action
//	@Description	Administrator only. Marks an uncertain action resolved (mark_resolved) or atomically transitions it to resolved and creates a single replacement pending action (resolve_and_recreate). Repeated resolve_and_recreate returns the same successor action.
//	@ID				resolvePendingAction
//	@Tags			Outbox
//	@Accept			json
//	@Produce		json
//	@Param			actionID	path		string					true	"Pending action TypeID (act_ prefix)"
//	@Param			body		body		PendingActionResolveReq	true	"Resolution request"
//	@Success		200			{object}	SuccessResp[PendingActionResolveResp]
//	@Failure		400			{object}	basehttp.Response	"Invalid resolution input"
//	@Failure		401			{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403			{object}	basehttp.Response	"Administrator required"
//	@Failure		404			{object}	basehttp.Response	"Pending action not found"
//	@Failure		409			{object}	basehttp.Response	"Action is not in uncertain state or idempotency conflict"
//	@Failure		default		{object}	basehttp.Response	"Storage failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/pending-actions/{actionID}/resolve [post]
func (s *Service) handleResolvePendingAction(c *gin.Context) {
	u, ok := s.currentPrincipal(c)
	if !ok {
		return
	}
	id, ok := pendingActionPath(c)
	if !ok {
		return
	}
	var req PendingActionResolveReq
	if !readJSON(c, &req) {
		return
	}
	res, err := s.pendingActions.Resolve(c.Request.Context(), u.Subject, id, model.PendingActionResolveInput{
		Action:    req.Action,
		RequestID: req.RequestID,
		Note:      req.Note,
	})
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	resp := PendingActionResolveResp{
		Action: pendingActionResp(res.Action),
	}
	if res.NewAction != nil {
		nr := pendingActionResp(*res.NewAction)
		resp.NewAction = &nr
	}
	basehttp.Success(c, resp)
}
