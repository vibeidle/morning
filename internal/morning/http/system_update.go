package http

import (
	"cmp"
	"context"
	"net/url"
	"time"

	"github.com/gin-gonic/gin"

	basehttp "github.com/vibeidle/morning/internal/base/http"
	"github.com/vibeidle/morning/internal/update"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/version"
)

// UpdateChecker queries the configured release source for a newer stable version.
type UpdateChecker interface {
	Check(context.Context) (*update.Release, error)
}

// SystemUpdateCheckResp describes the result of checking for a newer Morning release.
type SystemUpdateCheckResp struct {
	// CurrentVersion is the currently running server version.
	CurrentVersion string `json:"currentVersion" binding:"required"`
	// LatestVersion is the newer stable release version when an update is available.
	LatestVersion string `json:"latestVersion,omitempty"`
	// UpdateAvailable indicates whether a strictly newer stable release was found.
	UpdateAvailable bool `json:"updateAvailable" binding:"required"`
	// ReleaseURL points to the release page when an update is available.
	ReleaseURL string `json:"releaseURL,omitempty"`
	// CheckedAt is the timestamp when the check completed.
	CheckedAt time.Time `json:"checkedAt" binding:"required" format:"date-time"`
}

// handleCheckSystemUpdate checks whether a newer stable Morning release is available.
//
//	@Summary		Check for system updates
//	@Description	Administrator only; Cookie writes require same-origin protection. Checks the release source for a strictly newer stable version without downloading binaries.
//	@ID				checkSystemUpdate
//	@Tags			System
//	@Produce		json
//	@Success		200		{object}	SuccessResp[SystemUpdateCheckResp]
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administrator or same-origin request required"
//	@Failure		503		{object}	basehttp.Response	"Release source unavailable"
//	@Failure		default	{object}	basehttp.Response	"Service error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Header			200	{string}	Cache-Control	"no-store"
//	@Router			/api/v1/system/update-check [post]
func (s *Service) handleCheckSystemUpdate(c *gin.Context) {
	if s.updateChecker == nil {
		basehttp.Fail(c, errors.ErrUnavailable.New("Update check is not configured."))
		return
	}
	release, err := s.updateChecker.Check(c.Request.Context())
	if err != nil {
		basehttp.Fail(c, errors.ErrUnavailable.Wrap(err, "Could not check for updates."))
		return
	}
	resp := SystemUpdateCheckResp{
		CurrentVersion: version.Current(),
		CheckedAt:      time.Now().UTC(),
	}
	if release != nil {
		resp.UpdateAvailable = true
		resp.LatestVersion = release.Version
		resp.ReleaseURL = cmp.Or(release.HTMLURL, "https://github.com/vibeidle/morning/releases/tag/"+url.PathEscape(release.Version))
	}
	c.Header("Cache-Control", "no-store")
	basehttp.Success(c, resp)
}
