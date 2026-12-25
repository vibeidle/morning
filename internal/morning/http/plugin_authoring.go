package http

import (
	"github.com/gin-gonic/gin"

	basehttp "github.com/vibeidle/morning/internal/base/http"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// PluginAcceptedPanelMountResp describes one host-confirmed panel mount.
type PluginAcceptedPanelMountResp struct {
	PanelID      string   `json:"panelID" binding:"required"`
	Slot         string   `json:"slot" binding:"required"`
	ChannelTypes []string `json:"channelTypes,omitempty"`
}

// PluginAcceptedActionMountResp describes one host-confirmed action mount.
type PluginAcceptedActionMountResp struct {
	ActionID     string   `json:"actionID" binding:"required"`
	Placement    string   `json:"placement" binding:"required"`
	ChannelTypes []string `json:"channelTypes,omitempty"`
}

// PluginAcceptedMountsResp describes all host-confirmed panel and action mounts for a plugin.
type PluginAcceptedMountsResp struct {
	Panels  []PluginAcceptedPanelMountResp  `json:"panels,omitempty"`
	Actions []PluginAcceptedActionMountResp `json:"actions,omitempty"`
}

func pluginAcceptedMountsResp(m model.PluginAcceptedMounts) *PluginAcceptedMountsResp {
	if len(m.Panels) == 0 && len(m.Actions) == 0 {
		return nil
	}
	resp := &PluginAcceptedMountsResp{}
	for _, p := range m.Panels {
		resp.Panels = append(resp.Panels, PluginAcceptedPanelMountResp{
			PanelID:      p.PanelID,
			Slot:         p.Slot,
			ChannelTypes: p.ChannelTypes,
		})
	}
	for _, a := range m.Actions {
		resp.Actions = append(resp.Actions, PluginAcceptedActionMountResp{
			ActionID:     a.ActionID,
			Placement:    a.Placement,
			ChannelTypes: a.ChannelTypes,
		})
	}
	return resp
}

// PluginForkReq specifies the target local package name for forking a plugin.
type PluginForkReq struct {
	// NewName is the semantic name for the newly forked local plugin package.
	NewName string `json:"newName" binding:"required,max=64"`
}

// PluginForkResp summarizes a newly forked local plugin package.
type PluginForkResp struct {
	Name             string                  `json:"name" binding:"required"`
	Origin           string                  `json:"origin" binding:"required"`
	Digest           string                  `json:"digest" binding:"required"`
	UIDigest         string                  `json:"uiDigest,omitempty"`
	Enabled          bool                    `json:"enabled" binding:"required"`
	ApprovalRequired bool                    `json:"approvalRequired,omitempty"`
	ForkedFrom       PluginForkedFromResp    `json:"forkedFrom" binding:"required"`
	Warnings         []string                `json:"warnings,omitempty"`
	Findings         []PluginScanFindingResp `json:"findings,omitempty"`
}

// PluginUndoResp summarizes reverting a local git-backed plugin package to the previous commit.
type PluginUndoResp struct {
	Name     string `json:"name" binding:"required"`
	Digest   string `json:"digest" binding:"required"`
	UIDigest string `json:"uiDigest,omitempty"`
	CanUndo  bool   `json:"canUndo" binding:"required"`
}

// PluginPinReq updates the list of sidebar-pinned page IDs for a plugin package.
type PluginPinReq struct {
	// PinnedPages lists declared ui.pages IDs to display in the host sidebar.
	PinnedPages []string `json:"pinnedPages"`
}

// PluginPinResp returns the persisted sidebar-pinned page IDs for a plugin package.
type PluginPinResp struct {
	Name        string   `json:"name" binding:"required"`
	PinnedPages []string `json:"pinnedPages" binding:"required"`
}

// PluginMountsReq updates the host-confirmed panel and action mounts for a plugin package.
type PluginMountsReq struct {
	Panels  []PluginAcceptedPanelMountResp  `json:"panels,omitempty"`
	Actions []PluginAcceptedActionMountResp `json:"actions,omitempty"`
}

// PluginMountsResp returns the persisted host-confirmed panel and action mounts for a plugin package.
type PluginMountsResp struct {
	Name           string                   `json:"name" binding:"required"`
	AcceptedMounts PluginAcceptedMountsResp `json:"acceptedMounts" binding:"required"`
}

// handleForkPlugin forks an installed, local, dev, or built-in plugin into a new origin=local package.
//
//	@Summary		Fork a plugin into a local copy
//	@Description	Administrator host UI only. Copies non-ignored files from the source plugin into a new local package under $MORNING_HOME/plugins/{newName}/, sets origin=local, records forkedFrom, strips source.spec, and clears writeOnly secrets, accepted bindings, pinned pages, and accepted mounts. Cookie writes require same origin.
//	@ID				forkPlugin
//	@Tags			Tool
//	@Param			name	path	string	true	"Source package name"	maxlength(64)
//	@Accept			json
//	@Produce		json
//	@Param			request	body		PluginForkReq	true	"Fork target name"
//	@Success		200		{object}	SuccessResp[PluginForkResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid package name or manifest"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administrator access required"
//	@Failure		404		{object}	basehttp.Response	"Source plugin not found"
//	@Failure		409		{object}	basehttp.Response	"Target plugin or directory already exists"
//	@Failure		503		{object}	basehttp.Response	"Plugin service unavailable"
//	@Failure		default	{object}	basehttp.Response	"Operation failed"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/plugins/{name}/fork [post]
func (s *Service) handleForkPlugin(c *gin.Context) {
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
	var req PluginForkReq
	if !readJSON(c, &req) {
		return
	}
	res, err := s.plugins.ForkPackage(ctx, name, req.NewName)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	resp := PluginForkResp{
		Name:             res.Name,
		Origin:           res.Origin,
		Digest:           res.Digest,
		UIDigest:         res.UIDigest,
		Enabled:          res.Enabled,
		ApprovalRequired: res.ApprovalRequired,
		ForkedFrom: PluginForkedFromResp{
			Name:       res.ForkedFrom.Name,
			SourceSpec: res.ForkedFrom.SourceSpec,
			Revision:   res.ForkedFrom.Revision,
		},
		Warnings: res.Warnings,
	}
	for _, f := range res.Findings {
		resp.Findings = append(resp.Findings, PluginScanFindingResp{
			Severity: f.Severity,
			Category: f.Category,
			File:     f.File,
			Line:     f.Line,
			Snippet:  f.Snippet,
			Message:  f.Message,
		})
	}
	basehttp.Success(c, resp)
}

// handleUndoPlugin reverts a local git-backed plugin's non-ignored files by one commit.
//
//	@Summary		Undo last local plugin edit
//	@Description	Administrator host UI only. Available when origin=local and the package directory is a git repository with at least two commits. Reverts non-ignored files to HEAD~1, enforces capability checks, and emits plugin.changed. Cookie writes require same origin.
//	@ID				undoPlugin
//	@Tags			Tool
//	@Param			name	path	string	true	"Local package name"	maxlength(64)
//	@Produce		json
//	@Success		200		{object}	SuccessResp[PluginUndoResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid package name or no previous commit"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administrator access required, non-local package, or approval required"
//	@Failure		404		{object}	basehttp.Response	"Plugin not found"
//	@Failure		503		{object}	basehttp.Response	"Plugin service or git unavailable"
//	@Failure		default	{object}	basehttp.Response	"Operation failed"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/plugins/{name}/undo [post]
func (s *Service) handleUndoPlugin(c *gin.Context) {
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
	res, err := s.plugins.UndoLocal(ctx, name)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, PluginUndoResp{
		Name:     res.Name,
		Digest:   res.Digest,
		UIDigest: res.UIDigest,
		CanUndo:  res.CanUndo,
	})
}

// handleUpdatePluginPin updates sidebar-pinned page IDs for a plugin package.
//
//	@Summary		Update sidebar-pinned plugin pages
//	@Description	Administrator host UI only. Persists the list of declared ui.pages IDs pinned to the host sidebar in pinned_pages_json. Cookie writes require same origin.
//	@ID				updatePluginPin
//	@Tags			Tool
//	@Param			name	path	string	true	"Package name"	maxlength(64)
//	@Accept			json
//	@Produce		json
//	@Param			request	body		PluginPinReq	true	"Pinned page IDs"
//	@Success		200		{object}	SuccessResp[PluginPinResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid package name or undeclared page ID"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administrator access required"
//	@Failure		404		{object}	basehttp.Response	"Plugin not found"
//	@Failure		503		{object}	basehttp.Response	"Plugin service unavailable"
//	@Failure		default	{object}	basehttp.Response	"Operation failed"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/plugins/{name}/pin [put]
func (s *Service) handleUpdatePluginPin(c *gin.Context) {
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
	var req PluginPinReq
	if !readJSON(c, &req) {
		return
	}
	res, err := s.plugins.SetPinnedPages(ctx, name, req.PinnedPages)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	pages := res.PinnedPages
	if pages == nil {
		pages = []string{}
	}
	basehttp.Success(c, PluginPinResp{
		Name:        res.Name,
		PinnedPages: pages,
	})
}

// handleUpdatePluginMounts updates host-confirmed panel and action slot mounts for a plugin package.
//
//	@Summary		Update confirmed plugin slot mounts
//	@Description	Administrator host UI only. Persists host-confirmed ui.panels (panelID + slot + channelTypes) and ui.actions (actionID + placement) into accepted_mounts_json. Changing a manifest panel slot or action placement automatically invalidates prior confirmations. Cookie writes require same origin.
//	@ID				updatePluginMounts
//	@Tags			Tool
//	@Param			name	path	string	true	"Package name"	maxlength(64)
//	@Accept			json
//	@Produce		json
//	@Param			request	body		PluginMountsReq	true	"Confirmed panel and action mounts"
//	@Success		200		{object}	SuccessResp[PluginMountsResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid package name or undeclared/mismatched mount"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administrator access required"
//	@Failure		404		{object}	basehttp.Response	"Plugin not found"
//	@Failure		503		{object}	basehttp.Response	"Plugin service unavailable"
//	@Failure		default	{object}	basehttp.Response	"Operation failed"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/plugins/{name}/mounts [put]
func (s *Service) handleUpdatePluginMounts(c *gin.Context) {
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
	var req PluginMountsReq
	if !readJSON(c, &req) {
		return
	}
	var mounts model.PluginAcceptedMounts
	for _, p := range req.Panels {
		mounts.Panels = append(mounts.Panels, model.PluginAcceptedPanelMount{
			PanelID:      p.PanelID,
			Slot:         p.Slot,
			ChannelTypes: p.ChannelTypes,
		})
	}
	for _, a := range req.Actions {
		mounts.Actions = append(mounts.Actions, model.PluginAcceptedActionMount{
			ActionID:     a.ActionID,
			Placement:    a.Placement,
			ChannelTypes: a.ChannelTypes,
		})
	}
	res, err := s.plugins.SetAcceptedMounts(ctx, name, mounts)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	respMounts := pluginAcceptedMountsResp(res.AcceptedMounts)
	if respMounts == nil {
		respMounts = &PluginAcceptedMountsResp{}
	}
	basehttp.Success(c, PluginMountsResp{
		Name:           res.Name,
		AcceptedMounts: *respMounts,
	})
}
