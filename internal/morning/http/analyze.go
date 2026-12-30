package http

import (
	"strings"

	"github.com/gin-gonic/gin"

	basehttp "github.com/vibeidle/morning/internal/base/http"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

func (s *Service) requireAnalyze(c *gin.Context) {
	if s.analyze == nil {
		basehttp.Fail(c, errors.ErrUnavailable.New("Analyze service is not configured."))
		return
	}
	c.Next()
}

// handleAnalyzeSummarize admits a one-off agent-backed analysis summary Run.
//
//	@Summary		Start one-off session analysis summary
//	@Description	Administrator only. Admits a one-off background agent Run using the editable analyze-summary Skill over the requested session and time window (default last 7 days) and returns the admitted Run immediately.
//	@ID				analyzeSummarize
//	@Tags			Run
//	@Accept			json
//	@Produce		json
//	@Param			body	body		AnalyzeSummarizeReq	true	"Summary target and time window"
//	@Success		200		{object}	SuccessResp[RunResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid channel, session, or time window"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administrator permission required"
//	@Failure		404		{object}	basehttp.Response	"Channel not found"
//	@Failure		default	{object}	basehttp.Response	"Storage or service error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/analyze/summarize [post]
func (s *Service) handleAnalyzeSummarize(c *gin.Context) {
	principal, ok := s.currentPrincipal(c)
	if !ok {
		return
	}
	var req AnalyzeSummarizeReq
	if !readConfigJSON(c, &req) {
		return
	}
	in := req.input()
	if strings.TrimSpace(in.Language) == "" {
		in.Language = parseAcceptLanguagePrimary(c.GetHeader("Accept-Language"))
	}
	origin := model.RunOrigin{
		Kind:      model.RunOriginAPI,
		Subject:   principal.Subject,
		ChannelID: in.ChannelID,
		SessionID: in.SessionID,
	}
	run, err := s.analyze.Summarize(c.Request.Context(), principal.Subject, origin, in)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, runResp(run))
}

func parseAcceptLanguagePrimary(header string) string {
	for part := range strings.SplitSeq(header, ",") {
		tag, _, _ := strings.Cut(part, ";")
		tag = strings.TrimSpace(tag)
		if tag == "" || tag == "*" {
			continue
		}
		return tag
	}
	return ""
}
