package http

import (
	"encoding/json/jsontext"
	"encoding/json/v2"

	"github.com/gin-gonic/gin"

	basehttp "github.com/vibeidle/morning/internal/base/http"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// PluginExportReq configures the output format for exporting a clean shareable plugin package.
type PluginExportReq struct {
	Format string `json:"format,omitempty" enums:"json,zip,tar.gz"`
}

// PluginExportResp returns a sanitized, portable plugin package bundle with export warnings.
type PluginExportResp struct {
	Name                 string         `json:"name" binding:"required"`
	Version              string         `json:"version"`
	Filename             string         `json:"filename" binding:"required"`
	Format               string         `json:"format" binding:"required" enums:"json,zip,tar.gz"`
	Bundle               jsontext.Value `json:"bundle" binding:"required" swaggertype:"object" extensions:"x-json-value"`
	ZipBase64            string         `json:"zipBase64,omitempty"`
	ArchiveBase64        string         `json:"archiveBase64,omitempty"`
	RegeneratedTemplates []string       `json:"regeneratedTemplates,omitempty"`
	Warnings             []string       `json:"warnings,omitempty"`
}

// PluginInUseResp reports active host resources currently attached to a plugin package.
type PluginInUseResp struct {
	ActiveAutomations int `json:"activeAutomations" binding:"required"`
	ActiveBots        int `json:"activeBots,omitempty"`
	ReferencingRules  int `json:"referencingRules,omitempty"`
	ReferencingChats  int `json:"referencingChats,omitempty"`
	PinnedPages       int `json:"pinnedPages" binding:"required"`
	AcceptedMounts    int `json:"acceptedMounts" binding:"required"`
	OwnTables         int `json:"ownTables" binding:"required"`
}

// PluginCatalogEntryResp describes one validated community plugin from the morning-plugin catalog.
type PluginCatalogEntryResp struct {
	Name         string             `json:"name" binding:"required"`
	Repo         string             `json:"repo,omitempty"`
	Spec         string             `json:"spec" binding:"required"`
	Title        string             `json:"title,omitempty"`
	Titles       map[string]string  `json:"titles,omitempty"`
	Description  string             `json:"description,omitempty"`
	Descriptions map[string]string  `json:"descriptions,omitempty"`
	Icon         *PluginIconResp    `json:"icon,omitempty"`
	Author       string             `json:"author,omitempty"`
	Official     bool               `json:"official,omitempty"`
	Version      string             `json:"version,omitempty"`
	Category     string             `json:"category,omitempty"`
	Keywords     []string           `json:"keywords,omitempty"`
	UpdatedAt    string             `json:"updatedAt,omitempty"`
	Engines      *PluginEnginesResp `json:"engines,omitempty"`
	Stars        int                `json:"stars,omitempty"`
	Changelog    string             `json:"changelog,omitempty"`
}

// PluginCatalogResp returns the validated lightweight community plugin catalog.
type PluginCatalogResp struct {
	Version   int                      `json:"version" binding:"required"`
	Generated string                   `json:"generated,omitempty"`
	Disabled  bool                     `json:"disabled,omitempty"`
	Plugins   []PluginCatalogEntryResp `json:"plugins" binding:"required"`
}

func pluginInUseResp(u *model.PluginInUse) *PluginInUseResp {
	if u == nil {
		return nil
	}
	return &PluginInUseResp{
		ActiveAutomations: u.ActiveAutomations,
		ActiveBots:        u.ActiveBots,
		ReferencingRules:  u.ReferencingRules,
		ReferencingChats:  u.ReferencingChats,
		PinnedPages:       u.PinnedPages,
		AcceptedMounts:    u.AcceptedMounts,
		OwnTables:         u.OwnTables,
	}
}

// handleExportPlugin exports a sanitized, portable plugin package stripped of user config, secrets, bindings, pins, mounts, and business rows.
//
//	@Summary		Export a clean plugin package
//	@Description	Administrator host UI only. Exports non-ignored plugin files and plugin.json without user_config, writeOnly secrets, accepted bindings, pinned pages, accepted mounts, or business table rows. Regenerates live .data table templates (column schemas only, zero rows), generalizes board.json table references to $config/$template where possible, and fills engines.morning. Cookie writes require same origin.
//	@ID				exportPlugin
//	@Tags			Tool
//	@Param			name	path	string			false	"Plugin package name"	maxlength(64)
//	@Param			request	body	PluginExportReq	false	"Export options (json, zip, or tar.gz)"
//	@Accept			json
//	@Produce		json
//	@Success		200	{object}	SuccessResp[PluginExportResp]
//	@Failure		400	{object}	basehttp.Response	"Invalid plugin name or format"
//	@Failure		401	{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403	{object}	basehttp.Response	"Administrator access required"
//	@Failure		404	{object}	basehttp.Response	"Plugin not found"
//	@Failure		503	{object}	basehttp.Response	"Plugin service unavailable"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/plugins/{name}/export [post]
func (s *Service) handleExportPlugin(c *gin.Context) {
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
	var req PluginExportReq
	if c.Request.ContentLength != 0 {
		if !readJSON(c, &req) {
			return
		}
	}
	res, err := s.plugins.ExportPackage(ctx, name, req.Format)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	bundleRaw, err := json.Marshal(res.Bundle, json.Deterministic(true))
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, PluginExportResp{
		Name:                 res.Name,
		Version:              res.Version,
		Filename:             res.Filename,
		Format:               res.Format,
		Bundle:               jsontext.Value(bundleRaw),
		ZipBase64:            res.ZipBase64,
		ArchiveBase64:        res.ArchiveBase64,
		RegeneratedTemplates: res.RegeneratedTemplates,
		Warnings:             res.Warnings,
	})
}

// handleGetPluginInUse returns active host resources attached to a plugin package.
//
//	@Summary		Get plugin in-use resource counts
//	@Description	Administrator only. Returns counts of active automations, pinned sidebar pages, confirmed slot mounts, and own template tables for the named plugin package so administrators can avoid accidentally disabling or uninstalling active resources.
//	@ID				getPluginInUse
//	@Tags			Tool
//	@Param			name	path	string	true	"Plugin package name"	maxlength(64)
//	@Produce		json
//	@Success		200	{object}	SuccessResp[PluginInUseResp]
//	@Failure		400	{object}	basehttp.Response	"Invalid plugin name"
//	@Failure		401	{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403	{object}	basehttp.Response	"Administrator access required"
//	@Failure		404	{object}	basehttp.Response	"Plugin not found"
//	@Failure		503	{object}	basehttp.Response	"Plugin service unavailable"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/plugins/{name}/in-use [get]
func (s *Service) handleGetPluginInUse(c *gin.Context) {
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
	usage, err := s.plugins.InUse(ctx, name)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, *pluginInUseResp(&usage))
}

// handleListPluginCatalog returns validated community plugins from the morning-plugin topic catalog.
//
//	@Summary		List community plugin catalog
//	@Description	Administrator only. Fetches and validates the lightweight morning-plugin community catalog from the official catalog by default or from MORNING_PLUGIN_CATALOG (or returns disabled=true when set to "off"). Valid owner/repo (default GitHub), http(s)://, github:owner/repo, and npm: specs are returned; unsupported schemes, bare npm names, and local paths are filtered out.
//	@ID				listPluginCatalog
//	@Tags			Tool
//	@Produce		json
//	@Success		200	{object}	SuccessResp[PluginCatalogResp]
//	@Failure		401	{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403	{object}	basehttp.Response	"Administrator access required"
//	@Failure		503	{object}	basehttp.Response	"Plugin service or catalog unavailable"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/plugins/catalog [get]
func (s *Service) handleListPluginCatalog(c *gin.Context) {
	if s.plugins == nil {
		basehttp.Fail(c, errors.ErrUnavailable)
		return
	}
	ctx, ok := s.catalogContext(c)
	if !ok {
		return
	}
	cat, err := s.plugins.ListCommunityCatalog(ctx)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	entries := make([]PluginCatalogEntryResp, 0, len(cat.Plugins))
	for _, entry := range cat.Plugins {
		var engines *PluginEnginesResp
		if entry.Engines != nil && entry.Engines.Morning != "" {
			engines = &PluginEnginesResp{Morning: entry.Engines.Morning}
		}
		entries = append(entries, PluginCatalogEntryResp{
			Name:         entry.Name,
			Repo:         entry.Repo,
			Spec:         entry.Spec,
			Title:        entry.Title,
			Titles:       entry.Titles,
			Description:  entry.Description,
			Descriptions: entry.Descriptions,
			Icon:         pluginIconResp(entry.Icon),
			Author:       entry.Author,
			Official:     entry.Official,
			Version:      entry.Version,
			Category:     entry.Category,
			Keywords:     entry.Keywords,
			UpdatedAt:    entry.UpdatedAt,
			Engines:      engines,
			Stars:        entry.Stars,
			Changelog:    entry.Changelog,
		})
	}
	basehttp.Success(c, PluginCatalogResp{
		Version:   cat.Version,
		Generated: cat.Generated,
		Disabled:  cat.Disabled,
		Plugins:   entries,
	})
}
