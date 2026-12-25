package http

import (
	"encoding/json/jsontext"
	"strings"

	"github.com/gin-gonic/gin"

	basehttp "github.com/vibeidle/morning/internal/base/http"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/id"
)

// PluginConfigResp returns a configurable plugin's masked effective configuration, masked defaults and JSON Schema.
type PluginConfigResp struct {
	// Name is the installed or built-in package's semantic name.
	Name string `json:"name" binding:"required"`
	// Config is the effective merged configuration object with writeOnly string values masked.
	Config jsontext.Value `json:"config" binding:"required" swaggertype:"object"`
	// Defaults is the manifest's default configuration object with writeOnly string values masked.
	Defaults jsontext.Value `json:"defaults" binding:"required" swaggertype:"object"`
	// Schema is the effective JSON Schema object validating the package configuration.
	Schema jsontext.Value `json:"schema" binding:"required" swaggertype:"object"`
	// Overridden reports whether administrator configuration overrides are currently saved.
	Overridden bool `json:"overridden" binding:"required"`
	// ConfigVersion is the optimistic lock token for PATCH /config updates.
	ConfigVersion string `json:"configVersion,omitempty"`
	// NeedsConfig reports whether required configuration keys are missing or invalid.
	NeedsConfig bool `json:"needsConfig,omitempty"`
	// MissingConfig lists configuration keys that require attention.
	MissingConfig []string `json:"missingConfig,omitempty"`
	// ExternalDomains lists external network domains detected by static scanning of the package.
	ExternalDomains []string `json:"externalDomains,omitempty"`
}

// PluginConfigUpdateReq saves or resets administrator configuration overrides for a plugin package.
type PluginConfigUpdateReq struct {
	// Config replaces saved administrator overrides when reset is false; omitted or unchanged masked writeOnly strings keep their stored value.
	Config jsontext.Value `json:"config,omitempty" swaggertype:"object"`
	// Reset clears saved administrator overrides when true and must not be combined with config.
	Reset bool `json:"reset,omitempty"`
}

// PluginConfigPatchReq applies an incremental key-level configuration update.
type PluginConfigPatchReq struct {
	// Config supplies top-level keys to merge into saved user_config overrides.
	Config jsontext.Value `json:"config,omitempty" swaggertype:"object"`
	// Unset lists top-level keys to remove from user_config.
	Unset []string `json:"unset,omitempty"`
	// IfMatchConfigVersion enforces optimistic concurrency against the last observed configVersion.
	IfMatchConfigVersion string `json:"ifMatchConfigVersion,omitempty"`
}

func pluginConfigResp(cfg model.PluginConfig) PluginConfigResp {
	return PluginConfigResp{
		Name:            cfg.Name,
		Config:          cfg.Config,
		Defaults:        cfg.Defaults,
		Schema:          cfg.Schema,
		Overridden:      cfg.Overridden,
		ConfigVersion:   cfg.ConfigVersion,
		NeedsConfig:     cfg.NeedsConfig,
		MissingConfig:   cfg.MissingConfig,
		ExternalDomains: cfg.ExternalDomains,
	}
}

func pluginConfigName(c *gin.Context) (string, bool) {
	var path struct {
		Name string `uri:"name" binding:"required,max=64"`
	}
	if err := c.ShouldBindUri(&path); err != nil || !id.ValidPackageName(path.Name) || strings.Contains(path.Name, "/") {
		basehttp.Fail(c, errors.ErrInvalidArgument)
		return "", false
	}
	return path.Name, true
}

// handleGetPluginConfig returns masked configuration details for a configurable package.
//
//	@Summary		Get plugin configuration
//	@Description	Administrator only. Return the merged effective configuration, manifest defaults, effective JSON Schema and override status for a configurable installed or built-in package. Non-empty string properties marked writeOnly in configSchema are returned masked. Returns 404 when the package does not exist and 400 when the package declares neither config nor configSchema.
//	@ID				getPluginConfig
//	@Tags			Tool
//	@Param			name	path	string	true	"Installed or built-in package name"	maxlength(64)
//	@Produce		json
//	@Success		200		{object}	SuccessResp[PluginConfigResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid package name or package is not configurable"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administrator access required"
//	@Failure		404		{object}	basehttp.Response	"Plugin not found"
//	@Failure		503		{object}	basehttp.Response	"Plugin service unavailable"
//	@Failure		default	{object}	basehttp.Response	"Operation failed"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/plugins/{name}/config [get]
func (s *Service) handleGetPluginConfig(c *gin.Context) {
	if s.plugins == nil {
		basehttp.Fail(c, errors.ErrUnavailable)
		return
	}
	ctx, ok := s.catalogContext(c)
	if !ok {
		return
	}
	name, ok := pluginConfigName(c)
	if !ok {
		return
	}
	cfg, err := s.plugins.GetConfig(ctx, name)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, pluginConfigResp(cfg))
}

// handleUpdatePluginConfig saves or resets administrator configuration overrides for a package.
//
//	@Summary		Update plugin configuration
//	@Description	Administrator only. Save or reset out-of-package configuration overrides for a configurable installed or built-in package. Send config with reset omitted or false to validate and replace overrides (omitted or unchanged masked writeOnly strings retain their stored values), or send reset:true without config to restore manifest defaults. Saved overrides survive plugin updates, reinstalls, toggles and built-in refreshes, and are never persisted in Run config. Cookie writes require same origin.
//	@ID				updatePluginConfig
//	@Tags			Tool
//	@Param			name	path	string	true	"Installed or built-in package name"	maxlength(64)
//	@Accept			json
//	@Produce		json
//	@Param			request	body		PluginConfigUpdateReq	true	"Configuration update or reset"
//	@Success		200		{object}	SuccessResp[PluginConfigResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid package name, request body or schema validation failure"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administrator access required"
//	@Failure		404		{object}	basehttp.Response	"Plugin not found"
//	@Failure		503		{object}	basehttp.Response	"Plugin service unavailable"
//	@Failure		default	{object}	basehttp.Response	"Operation failed"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/plugins/{name}/config [put]
func (s *Service) handleUpdatePluginConfig(c *gin.Context) {
	if s.plugins == nil {
		basehttp.Fail(c, errors.ErrUnavailable)
		return
	}
	ctx, ok := s.catalogContext(c)
	if !ok {
		return
	}
	name, ok := pluginConfigName(c)
	if !ok {
		return
	}
	var req PluginConfigUpdateReq
	if !readJSON(c, &req) {
		return
	}
	cfg, err := s.plugins.SetConfig(ctx, name, req.Config, req.Reset)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, pluginConfigResp(cfg))
}

// handlePatchPluginConfig incrementally merges configuration keys.
//
//	@Summary		Patch plugin configuration
//	@Description	Administrator host UI only. Incrementally merges configuration keys into user_config with optional ifMatchConfigVersion optimistic locking. Cookie writes require same origin.
//	@ID				patchPluginConfig
//	@Tags			Tool
//	@Param			name	path	string	true	"Installed or built-in package name"	maxlength(64)
//	@Accept			json
//	@Produce		json
//	@Param			request	body		PluginConfigPatchReq	true	"Incremental configuration update"
//	@Success		200		{object}	SuccessResp[PluginConfigResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid package name, request body, or schema validation failure"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administrator access required"
//	@Failure		404		{object}	basehttp.Response	"Plugin not found"
//	@Failure		409		{object}	basehttp.Response	"Configuration version conflict"
//	@Failure		503		{object}	basehttp.Response	"Plugin service unavailable"
//	@Failure		default	{object}	basehttp.Response	"Operation failed"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/plugins/{name}/config [patch]
func (s *Service) handlePatchPluginConfig(c *gin.Context) {
	if s.plugins == nil {
		basehttp.Fail(c, errors.ErrUnavailable)
		return
	}
	ctx, ok := s.catalogContext(c)
	if !ok {
		return
	}
	name, ok := pluginConfigName(c)
	if !ok {
		return
	}
	var req PluginConfigPatchReq
	if !readJSON(c, &req) {
		return
	}
	patch := model.PluginConfigPatch{
		Config:               req.Config,
		Unset:                req.Unset,
		IfMatchConfigVersion: req.IfMatchConfigVersion,
	}
	cfg, err := s.plugins.PatchConfig(ctx, name, patch)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, pluginConfigResp(cfg))
}
