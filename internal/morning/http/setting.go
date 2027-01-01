package http

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"

	"github.com/vibeidle/morning/internal/base/auth"

	"github.com/gin-gonic/gin"

	basehttp "github.com/vibeidle/morning/internal/base/http"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/version"
)

// settingsUser checks the verified principal and domain service; routes require an administrator centrally.
func (s *Service) settingsUser(c *gin.Context) (*auth.Principal, bool) {
	u, ok := s.currentPrincipal(c)
	if !ok {
		return nil, false
	}
	if s.settings == nil {
		basehttp.Fail(c, errors.ErrUnavailable.New("Settings service is not configured."))
		return nil, false
	}
	return u, true
}

// writeSettings outputs current persisted settings and restart state; only administrators may read settings.
func (s *Service) writeSettings(c *gin.Context) {
	value, err := s.settings.System(c.Request.Context())
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	resp := SettingsResp{Version: version.Current(), JWTConfigured: value.JWTPrivateKey != "", RestartRequired: s.settings.RestartRequired(value)}
	if s.network != nil {
		resp.LANSharing = s.lanSharingResp(s.network.State())
	}
	basehttp.Success(c, resp)
}

// handleSettings reads administrator settings.
//
//	@Summary		Get system settings
//	@Description	Only administrators can read status; no caller receives raw signing keys.
//
//	@Failure		403	{object}	basehttp.Response	"Admin required"
//
//	@ID				getSettings
//	@Tags			System
//	@Produce		json
//	@Success		200		{object}	SuccessResp[SettingsResp]
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		default	{object}	basehttp.Response	"Service error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Header			200	{string}	Cache-Control	"no-store"
//	@Router			/api/v1/system-settings [get]
func (s *Service) handleSettings(c *gin.Context) {
	if _, ok := s.settingsUser(c); ok {
		s.writeSettings(c)
	}
}

// handleSetting returns one named setting without allowing raw signing key reads.
//
//	@Summary		Get a system setting
//	@Description	Raw signing keys are unreadable; unknown settings return 404.
//	@ID				getSetting
//	@Tags			System
//	@Produce		json
//	@Param			key		path		string	true	"Setting field name"	Enums(jwtPrivateKey)
//	@Success		200		{object}	basehttp.Response
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Setting is not readable"
//	@Failure		404		{object}	basehttp.Response	"Setting not found"
//	@Failure		default	{object}	basehttp.Response	"Service error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Header			200	{string}	Cache-Control	"no-store"
//	@Router			/api/v1/system-settings/{key} [get]
func (s *Service) handleSetting(c *gin.Context) {
	_, ok := s.settingsUser(c)
	if !ok {
		return
	}
	var uri SettingURI
	if c.ShouldBindUri(&uri) != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("Invalid setting name."))
		return
	}
	switch uri.Key {
	case model.SettingJWTPrivateKey:
		basehttp.Fail(c, errors.ErrPermissionDenied)
	default:
		basehttp.Fail(c, errors.ErrNotFound)
	}
}

// handleUpdateSettings partially updates system settings after checking operation permission.
//
//	@Summary		Update system settings
//	@Description	Admin only; omitted fields retain their values; null and unknown fields are rejected. Save atomically after validating all fields. Signing keys take effect after restart. Cookie requests require same-origin Origin. Repeating the same values does not generate new keys.
//	@ID				updateSettings
//	@Tags			System
//	@Accept			json
//	@Produce		json
//	@Param			body	body		UpdateSettingsReq	true	"Fields to partially update; an empty object changes no settings"
//	@Success		200		{object}	SuccessResp[SettingsResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid field or key format"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Admin or same-origin request required"
//	@Failure		default	{object}	basehttp.Response	"Service error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Header			200	{string}	Cache-Control	"no-store"
//	@Router			/api/v1/system-settings [put]
func (s *Service) handleUpdateSettings(c *gin.Context) {
	if _, ok := s.settingsUser(c); !ok {
		return
	}
	var req UpdateSettingsReq
	if !readJSON(c, &req) {
		return
	}
	values := make(map[string]string)
	for key, raw := range map[string]jsontext.Value{model.SettingJWTPrivateKey: req.JWTPrivateKey} {
		if len(raw) == 0 {
			continue
		}
		var value string
		if raw.Kind() != '"' || json.Unmarshal(raw, &value) != nil {
			basehttp.Fail(c, errors.ErrInvalidArgument.New("Settings values must be strings."))
			return
		}
		values[key] = value
	}
	if err := s.settings.UpdateSystem(c.Request.Context(), values); err != nil {
		basehttp.Fail(c, err)
		return
	}
	s.writeSettings(c)
}

// handleResetSetting regenerates the specified key after validating the administrator principal.
//
//	@Summary		Reset a system setting
//	@Description	Admin only; support only jwtPrivateKey and  regenerating signing keys that take effect after restart. Cookie requests require same-origin Origin; read status after a timeout instead of blindly retrying.
//	@ID				resetSetting
//	@Tags			System
//	@Produce		json
//	@Param			key		path		string	true	"Setting field name"	Enums(jwtPrivateKey)
//	@Success		200		{object}	SuccessResp[SettingsResp]
//	@Failure		404		{object}	basehttp.Response	"Setting not found or reset unsupported"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Admin or same-origin request required"
//	@Failure		default	{object}	basehttp.Response	"Service error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Header			200	{string}	Cache-Control	"no-store"
//	@Router			/api/v1/system-settings/{key}/reset [post]
func (s *Service) handleResetSetting(c *gin.Context) {
	if _, ok := s.settingsUser(c); !ok {
		return
	}
	var uri SettingURI
	if c.ShouldBindUri(&uri) != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("Unsupported system setting."))
		return
	}
	if err := s.settings.ResetSystem(c.Request.Context(), uri.Key); err != nil {
		basehttp.Fail(c, err)
		return
	}
	s.writeSettings(c)
}
