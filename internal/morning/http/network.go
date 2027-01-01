package http

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strings"

	"github.com/gin-gonic/gin"

	basehttp "github.com/vibeidle/morning/internal/base/http"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// LANSharingService applies the same administrator operation used by the desktop app.
type LANSharingService interface {
	State() model.LANSharing
	SetEnabled(context.Context, bool) error
	SetConfig(context.Context, model.NetworkPatch) error
}

// LANSharingResp describes the current HTTP gateway state, port, and address for other devices.
type LANSharingResp struct {
	// Enabled indicates that the listener accepts non-loopback connections.
	Enabled bool `json:"enabled" binding:"required"`
	// HTTPEnabled indicates whether the TCP HTTP gateway listener is enabled.
	HTTPEnabled bool `json:"httpEnabled" binding:"required"`
	// CanToggleHTTP indicates whether the HTTP gateway can be turned off (desktop mode only, when not fixed by environment).
	CanToggleHTTP bool `json:"canToggleHTTP" binding:"required"`
	// Port is the effective TCP port for the HTTP listener.
	Port int `json:"port" binding:"required" minimum:"1" maximum:"65535"`
	// ReadOnly indicates that deployment configuration owns the listener.
	ReadOnly bool `json:"readOnly" binding:"required"`
	// Reason explains why the switch cannot be changed.
	Reason string `json:"reason,omitempty"`
	// PublicURL is the effective origin for newly generated file and console links.
	PublicURL string `json:"publicURL" binding:"required"`
	// PublicURLExplicit is true when MORNING_PUBLIC_URL was explicitly configured rather than derived from host interfaces.
	PublicURLExplicit bool `json:"publicURLExplicit"`
	// LANURLs lists currently reachable LAN access origins when HTTP gateway and LAN sharing are enabled.
	LANURLs []string `json:"lanURLs,omitempty"`
	// LocalURL is the bound IPv4 loopback origin without trailing slash when reachable on loopback.
	LocalURL string `json:"localURL"`
	// Listening reports whether an active TCP HTTP listener is currently bound without a bind error.
	Listening bool `json:"listening"`
}

// UpdateLANSharingReq updates one or more HTTP gateway fields; null values and empty objects are rejected.
type UpdateLANSharingReq struct {
	// Enabled controls local (false) vs LAN (true) listen scope and persists across restarts.
	Enabled *bool `json:"enabled"`
	// HTTPEnabled enables or disables the TCP HTTP listener in desktop mode.
	HTTPEnabled *bool `json:"httpEnabled"`
	// Port sets the TCP listen port (1 to 65535) and persists across restarts.
	Port *int `json:"port" minimum:"1" maximum:"65535"`
}

// UnmarshalJSON rejects null bodies, null field values, and unsupported fields.
func (r *UpdateLANSharingReq) UnmarshalJSON(data []byte) error {
	if jsontext.Value(data).Kind() != '{' {
		return errors.ErrInvalidArgument.New("LAN sharing update must be an object.")
	}
	var raw map[string]jsontext.Value
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	for _, value := range raw {
		if value.Kind() == 'n' {
			return errors.ErrInvalidArgument.New("LAN sharing fields cannot be null.")
		}
	}
	type fields UpdateLANSharingReq
	return json.Unmarshal(data, (*fields)(r), json.RejectUnknownMembers(true))
}

func (s *Service) lanSharingResp(state model.LANSharing) LANSharingResp {
	var localURL string
	if u, err := s.LoopbackURL(); err == nil {
		localURL = strings.TrimRight(u, "/")
	}
	return LANSharingResp{
		Enabled:           state.Enabled,
		HTTPEnabled:       state.HTTPEnabled,
		CanToggleHTTP:     state.CanToggleHTTP,
		Port:              state.Port,
		ReadOnly:          state.ReadOnly,
		Reason:            state.Reason,
		PublicURL:         state.PublicURL,
		PublicURLExplicit: state.PublicURLExplicit,
		LANURLs:           state.LANURLs,
		LocalURL:          localURL,
		Listening:         s.Listening(),
	}
}

// handleLANSharing reads effective gateway and sharing state.
//
//	@Summary		Get LAN sharing
//	@Description	Administrator only. Returns the current HTTP gateway state, listen port, local/LAN scope, effective public URL and deployment override reason. Read after a failed or timed-out update before retrying.
//	@ID				getLANSharing
//	@Tags			System
//	@Produce		json
//	@Success		200		{object}	SuccessResp[LANSharingResp]
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administrator required"
//	@Failure		default	{object}	basehttp.Response	"Service error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/lan-sharing [get]
func (s *Service) handleLANSharing(c *gin.Context) {
	if s.network == nil {
		basehttp.Fail(c, errors.ErrUnavailable.New("LAN sharing is not configured."))
		return
	}
	basehttp.Success(c, s.lanSharingResp(s.network.State()))
}

// handleUpdateLANSharing applies and persists HTTP gateway and sharing settings.
//
//	@Summary		Update LAN sharing
//	@Description	Administrator only; Cookie writes require same-origin protection. Accepts any non-empty combination of enabled (local vs LAN), httpEnabled (desktop mode only), and port (1 to 65535), rebinding or stopping TCP without restarting while draining existing requests. Repeated values are no-ops. MORNING_HTTP_ADDR makes gateway settings read-only (409), and disabling HTTP in server mode returns 409. Failed binds preserve the prior listener and settings. MORNING_PUBLIC_URL wins; otherwise enabling LAN listens on all interfaces and lists currently reachable LAN addresses in lanURLs.
//	@ID				updateLANSharing
//	@Tags			System
//	@Accept			json
//	@Produce		json
//	@Param			body	body		UpdateLANSharingReq	true	"Desired HTTP gateway settings"
//	@Success		200		{object}	SuccessResp[LANSharingResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid field, port, or empty body"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administrator or same-origin request required"
//	@Failure		409		{object}	basehttp.Response	"Listener fixed by MORNING_HTTP_ADDR or HTTP gateway cannot be disabled in server mode"
//	@Failure		503		{object}	basehttp.Response	"Bind failed; previous state retained"
//	@Failure		default	{object}	basehttp.Response	"Service error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/lan-sharing [put]
func (s *Service) handleUpdateLANSharing(c *gin.Context) {
	var req UpdateLANSharingReq
	if !readJSON(c, &req) {
		return
	}
	if req.Enabled == nil && req.HTTPEnabled == nil && req.Port == nil {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("At least one gateway field is required."))
		return
	}
	if req.Port != nil && (*req.Port < 1 || *req.Port > 65535) {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("Port must be between 1 and 65535."))
		return
	}
	if s.network == nil {
		basehttp.Fail(c, errors.ErrUnavailable.New("LAN sharing is not configured."))
		return
	}
	if err := s.network.SetConfig(c.Request.Context(), model.NetworkPatch{
		Enabled:     req.Enabled,
		HTTPEnabled: req.HTTPEnabled,
		Port:        req.Port,
	}); err != nil {
		basehttp.Fail(c, err)
		return
	}
	s.handleLANSharing(c)
}
