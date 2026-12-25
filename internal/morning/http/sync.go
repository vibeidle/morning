package http

import (
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	basehttp "github.com/vibeidle/morning/internal/base/http"
)

// handleSync syncs source information.
// The domain service owns the three-minute round timeout, not the ordinary source-call middleware. The write deadline also allows time to encode the result.
//
//	@Summary		Sync source information
//	@Description	Administrator only. Pull the full sync.pull SSE stream, validate starting/ending Seq values and counts, then commit the batch transactionally. A full snapshot from the currently valid connection is authoritative and can reestablish a baseline with a smaller positive Seq. refresh controls source refresh; truncation or failure neither deletes information nor changes the committed Seq. At most one million items and 1 GiB.
//	@ID				syncChannel
//	@Tags			Channel
//	@Param			channelID	path	string	true	"morning Channel resource ID"
//	@Accept			json
//	@Param			body	body	SyncReq	true	"Operation request; at most 1 MiB; reject unknown fields and extra JSON values"
//	@Produce		json
//	@Failure		400		{object}	basehttp.Response	"Input or capabilities violate the contract"
//	@Failure		401		{object}	basehttp.Response	"Missing or invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Principal lacks resource permission"
//	@Failure		404		{object}	basehttp.Response	"Resource not found"
//	@Failure		409		{object}	basehttp.Response	"Binding or sync baseline conflict"
//	@Failure		503		{object}	basehttp.Response	"Source offline, timeout, or service unavailable"
//	@Failure		default	{object}	basehttp.Response	"Business or storage failure; do not blindly retry writes"
//	@Produce		json
//	@Success		200	{object}	SuccessResp[SyncResp]
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/channels/{channelID}/sync [post]
func (s *Service) handleSync(c *gin.Context) {
	resource, ok := s.resource(c)
	if !ok {
		return
	}
	var request SyncReq
	if !readJSON(c, &request) {
		return
	}
	if err := http.NewResponseController(c.Writer).SetWriteDeadline(time.Now().Add(3*time.Minute + 5*time.Second)); err != nil {
		basehttp.Fail(c, err)
		return
	}
	count, err := s.channels.Sync(c.Request.Context(), string(resource.ID), request.Refresh)

	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.JSON(c, http.StatusOK, SyncResp{Kind: "sync", Mode: "full", Complete: true, Items: count})
}
