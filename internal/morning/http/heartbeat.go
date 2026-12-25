package http

import (
	"net/http"

	"github.com/gin-gonic/gin"

	basehttp "github.com/vibeidle/morning/internal/base/http"
)

// handleHeartbeat refreshes the Channel application heartbeat.
//
//	@Summary		Report a Channel heartbeat
//	@Description	Use the accessing API key, X-Channel-ID and X-Finger; the local socket needs no key. Every request checks active status, channelAccess or administration, and Channel ownership.
//	@ID				heartbeatChannel
//	@Tags			Channel access
//	@Produce		json
//	@Failure		400		{object}	basehttp.Response	"Invalid Channel ID or storage mode"
//	@Failure		401		{object}	basehttp.Response	"Missing, invalid, or expired credentials"
//	@Failure		403		{object}	basehttp.Response	"Source outside the authorized scope"
//	@Failure		404		{object}	basehttp.Response	"Channel not found"
//	@Failure		503		{object}	basehttp.Response	"Service unavailable"
//	@Failure		default	{object}	basehttp.Response	"Heartbeat failure"
//	@Produce		json
//	@Success		200	{object}	SuccessResp[HeartbeatResp]
//	@Router			/api/channel/heartbeat [post]
//
//	@Security		BearerAuth
//	@Param			X-Channel-ID	header	string	true	"Registered Channel ID; the authenticated tunnel supplies identity without headers"
//	@Param			X-Finger		header	string	true	"Registered client fingerprint"
func (s *Service) handleHeartbeat(c *gin.Context) {
	if err := s.channels.HeartbeatContext(c.Request.Context()); err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.JSON(c, http.StatusOK, HeartbeatResp{Alive: true})
}

// HeartbeatResp means the current registration session's heartbeat was accepted, not that sync completed.
type HeartbeatResp struct {
	// Alive indicates whether the server accepted the heartbeat for the current binding.
	Alive bool `json:"alive"`
}
