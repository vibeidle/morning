package http

import (
	"encoding/json/jsontext"

	"github.com/gin-gonic/gin"

	basehttp "github.com/vibeidle/morning/internal/base/http"
	"github.com/vibeidle/morning/internal/morning/model"
)

// handleReportChannelTasks replaces the authenticated connection's task list.
//
//	@Summary		Report Channel tasks
//	@Description	Replace the entire live connection's in-memory list in source order; [] clears it. Identity comes only from the authenticated Channel session or bound tunnel, never the body. At most 64 unique tasks; invalid reports leave the previous list unchanged. Disconnect, heartbeat expiry and server restart discard tasks without replay. No database writes or events. A finished task cannot change while retained; running cannot return to pending. Reports require a ready connection and do not refresh the heartbeat.
//	@ID				reportChannelTasks
//	@Tags			Channel access
//	@Accept			json
//	@Produce		json
//	@Param			body			body		ChannelTasksReq	true	"Complete task list; at most 1 MiB; unknown fields, duplicate keys and extra JSON values are rejected"
//	@Param			X-Channel-ID	header		string			true	"Registered Channel ID; the authenticated tunnel supplies identity without headers"
//	@Param			X-Finger		header		string			true	"Registered client fingerprint; the authenticated tunnel supplies identity without headers"
//	@Success		200				{object}	basehttp.Response
//	@Failure		400				{object}	basehttp.Response	"Invalid arguments, lengths, state or transition; previous list unchanged"
//	@Failure		401				{object}	basehttp.Response	"Missing or invalid Channel session"
//	@Failure		503				{object}	basehttp.Response	"Channel connection is not ready or is offline"
//	@Failure		default			{object}	basehttp.Response	"Service failure"
//	@Security		BearerAuth
//	@Router			/api/channel/tasks [post]
func (s *Service) handleReportChannelTasks(c *gin.Context) {
	var raw jsontext.Value
	if !readJSON(c, &raw) {
		return
	}
	items, err := model.ParseChannelTasksJSON(raw)
	if err == nil {
		err = s.channels.ReportTasks(c.Request.Context(), items)
	}
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, nil)
}

// handleChannelTasks reads transient work under the Channel detail permission.
//
//	@Summary		List Channel tasks
//	@Description	Require Channel read permission; holding only write tools does not grant this view. Return the complete latest list in source order without pagination, at most 64 tasks. Offline or unreported Channels return items: []. Tasks are read-only and never persisted; disconnect, heartbeat expiry and restart clear them. No task events are published; poll while the page is visible.
//	@ID				listChannelTasks
//	@Tags			Channel
//	@Param			channelID	path	string	true	"morning Channel resource ID"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[ChannelTasksResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid Channel ID"
//	@Failure		401		{object}	basehttp.Response	"Missing or invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Principal lacks Channel read permission"
//	@Failure		404		{object}	basehttp.Response	"Channel not found"
//	@Failure		default	{object}	basehttp.Response	"Service failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/channels/{channelID}/tasks [get]
func (s *Service) handleChannelTasks(c *gin.Context) {
	value, ok := s.resource(c)
	if ok {
		basehttp.Success(c, channelTasksResp(s.channels.ListTasks(value.ID)))
	}
}
