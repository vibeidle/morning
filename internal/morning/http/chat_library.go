package http

import (
	"github.com/gin-gonic/gin"

	basehttp "github.com/vibeidle/morning/internal/base/http"
	"github.com/vibeidle/morning/internal/morning/model"
)

// handleUpdateChatSession updates conversation title and per-session model/reasoning/fast preferences without executing a Chat turn.
//
//	@Summary		Update a morning chat session
//	@Description	Administrator only. Update the conversation name and/or per-session modelID, reasoning, and fastMode preferences. Omitted fields are preserved; null is rejected. Updates do not answer or supersede pending questions, wake the model, create directories, advance lastMessageTime, change source access, or retarget accepted calls.
//	@ID				updateChatSession
//	@Tags			Morning chat
//	@Produce		json
//	@Accept			json
//	@Param			sessionID	path		string					true	"Management Chat ID; percent-encode as one path segment"
//	@Param			body		body		UpdateChatSessionReq	true	"Session fields; at most 1 MiB; unknown fields and extra JSON values are rejected"
//	@Success		200			{object}	SuccessResp[ChatSessionResp]
//	@Failure		400			{object}	basehttp.Response	"Invalid session update"
//	@Failure		401			{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403			{object}	basehttp.Response	"Administrator required"
//	@Failure		404			{object}	basehttp.Response	"Chat session not found"
//	@Failure		default		{object}	basehttp.Response	"Operation failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/chat/sessions/{sessionID} [put]
func (s *Service) handleUpdateChatSession(c *gin.Context) {
	u, ok := s.currentPrincipal(c)
	if !ok {
		return
	}
	id, ok := sourceKey(c, "sessionID")
	if !ok {
		return
	}
	var req UpdateChatSessionReq
	if !readConfigJSON(c, &req) {
		return
	}
	row, err := s.chat.UpdateSession(c.Request.Context(), u.Subject, id, model.ChatSessionUpdate{Name: req.Name, ModelID: req.ModelID, Reasoning: req.Reasoning, FastMode: req.FastMode})
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, chatSessionResp(row))
}
