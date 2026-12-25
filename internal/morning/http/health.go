package http

import (
	"net/http"

	"github.com/gin-gonic/gin"

	basehttp "github.com/vibeidle/morning/internal/base/http"
)

// handleHealth returns liveness status.
//
//	@Summary		Check HTTP service liveness
//	@Description	Indicates only that the HTTP process can respond, not that the database or message connections are ready.
//	@ID				getHealth
//	@Tags			General
//	@Produce		json
//	@Success		200	{object}	SuccessResp[HealthResp]
//	@Router			/health [get]
func (s *Service) handleHealth(c *gin.Context) {
	basehttp.JSON(c, http.StatusOK, HealthResp{Status: "ok"})
}

// handleHealthHead returns liveness status without a body.
//
//	@Summary		Check HTTP service liveness (headers only)
//
//	@Description	Same liveness semantics as GET /health, returning only headers without a body.
//
//	@ID				headHealth
//	@Tags			General
//	@Success		200	"HTTP process can respond; no body"
//	@Router			/health [head]
func (s *Service) handleHealthHead(c *gin.Context) { s.handleHealth(c) }

// HealthResp describes only HTTP process liveness, not business dependency readiness.
//
//	@Description	HTTP process liveness; does not indicate database or message connection readiness.
type HealthResp struct {
	// Status is always ok, indicating this liveness check succeeded.
	Status string `json:"status" binding:"required" enums:"ok" example:"ok"`
}
