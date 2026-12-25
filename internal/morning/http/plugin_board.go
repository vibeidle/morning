package http

import (
	"encoding/json/jsontext"
	"strings"

	"github.com/gin-gonic/gin"

	basehttp "github.com/vibeidle/morning/internal/base/http"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/id"
)

// PluginBoardResp returns the declarative board JSON, resolved widget table IDs, and live digest for a plugin page.
type PluginBoardResp struct {
	Name            string         `json:"name" binding:"required"`
	PageID          string         `json:"pageID" binding:"required"`
	BoardPath       string         `json:"boardPath" binding:"required"`
	Origin          string         `json:"origin" binding:"required"`
	Editable        bool           `json:"editable" binding:"required"`
	Digest          string         `json:"digest" binding:"required"`
	UIDigest        string         `json:"uiDigest,omitempty"`
	Board           jsontext.Value `json:"board" binding:"required" swaggertype:"object" extensions:"x-json-value"`
	ResolvedBoard   jsontext.Value `json:"resolvedBoard" binding:"required" swaggertype:"object" extensions:"x-json-value"`
	BindingRequired bool           `json:"bindingRequired,omitempty"`
	ErrorCode       string         `json:"errorCode,omitempty"`
	MissingBindings []string       `json:"missingBindings,omitempty"`
}

// PluginBoardWriteReq updates a local or dev plugin page's declarative board.json guarded by ifMatchDigest.
type PluginBoardWriteReq struct {
	IfMatchDigest string         `json:"ifMatchDigest" binding:"required"`
	Board         jsontext.Value `json:"board" binding:"required" swaggertype:"object" extensions:"x-json-value"`
}

// PluginBoardWriteResp returns the updated board JSON and live package digest after saving board.json.
type PluginBoardWriteResp struct {
	Name     string         `json:"name" binding:"required"`
	PageID   string         `json:"pageID" binding:"required"`
	Digest   string         `json:"digest" binding:"required"`
	UIDigest string         `json:"uiDigest,omitempty"`
	Board    jsontext.Value `json:"board" binding:"required" swaggertype:"object" extensions:"x-json-value"`
}

// PluginBoardConvertResp summarizes compiling a local declarative board page into an editable HTML entry.
type PluginBoardConvertResp struct {
	Name      string `json:"name" binding:"required"`
	PageID    string `json:"pageID" binding:"required"`
	Entry     string `json:"entry" binding:"required"`
	RiskLevel string `json:"riskLevel" binding:"required" enums:"declarative,sandboxed,standard,elevated"`
	Digest    string `json:"digest" binding:"required"`
	UIDigest  string `json:"uiDigest,omitempty"`
}

// PluginMigrateDashboardReq selects a legacy workspace dashboard node to migrate into a local board plugin.
type PluginMigrateDashboardReq struct {
	NodeID string `json:"nodeID" binding:"required"`
	Name   string `json:"name,omitempty" maxLength:"64"`
}

// PluginMigrateDashboardResp summarizes the newly created local board plugin migrated from a legacy dashboard node.
type PluginMigrateDashboardResp struct {
	Name         string `json:"name" binding:"required"`
	PageID       string `json:"pageID" binding:"required"`
	PageURL      string `json:"pageURL" binding:"required"`
	SourceNodeID string `json:"sourceNodeID" binding:"required"`
	Digest       string `json:"digest" binding:"required"`
	UIDigest     string `json:"uiDigest,omitempty"`
	NeedsConfig  bool   `json:"needsConfig,omitempty"`
}

type pluginBoardURI struct {
	Name   string `uri:"name" binding:"required,max=64"`
	PageID string `uri:"pageID" binding:"required,max=64"`
}

func bindPluginBoardURI(c *gin.Context) (string, string, bool) {
	var uri pluginBoardURI
	if err := c.ShouldBindUri(&uri); err != nil || !id.ValidPackageName(uri.Name) || strings.Contains(uri.Name, "/") || strings.TrimSpace(uri.PageID) == "" {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("Invalid plugin name or page ID"))
		return "", "", false
	}
	return uri.Name, uri.PageID, true
}

// handleGetPluginBoard returns a plugin page's declarative board.json and resolved widget table bindings.
//
//	@Summary		Get declarative plugin board
//	@Description	Returns the board.json definition, live digest, and caller-resolved $config/$template table references for a declarative plugin page. Enforces package visibility and caller principal access. Returns bindingRequired=true and errorCode=binding_required when symbolic references are unbound.
//	@ID				getPluginBoard
//	@Tags			Tool
//	@Param			name	path	string	true	"Plugin package name"		maxlength(64)
//	@Param			pageID	path	string	true	"Declared board page ID"	maxlength(64)
//	@Produce		json
//	@Success		200	{object}	SuccessResp[PluginBoardResp]
//	@Failure		400	{object}	basehttp.Response	"Invalid plugin or page ID"
//	@Failure		401	{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403	{object}	basehttp.Response	"Access denied"
//	@Failure		404	{object}	basehttp.Response	"Plugin or board page not found"
//	@Failure		503	{object}	basehttp.Response	"Plugin service unavailable"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/plugins/{name}/board/{pageID} [get]
func (s *Service) handleGetPluginBoard(c *gin.Context) {
	if s.pluginViews == nil {
		basehttp.Fail(c, errors.ErrUnavailable)
		return
	}
	ctx, ok := s.pluginViewContext(c)
	if !ok {
		return
	}
	name, pageID, ok := bindPluginBoardURI(c)
	if !ok {
		return
	}
	res, err := s.pluginViews.GetBoard(ctx, name, pageID)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	errCode := ""
	if res.BindingRequired {
		errCode = "binding_required"
	}
	basehttp.Success(c, PluginBoardResp{
		Name:            res.Name,
		PageID:          res.PageID,
		BoardPath:       res.BoardPath,
		Origin:          res.Origin,
		Editable:        res.Editable,
		Digest:          res.Digest,
		UIDigest:        res.UIDigest,
		Board:           res.Board,
		ResolvedBoard:   res.ResolvedBoard,
		BindingRequired: res.BindingRequired,
		ErrorCode:       errCode,
		MissingBindings: res.MissingBindings,
	})
}

// handlePutPluginBoard atomically saves board.json for a local or dev plugin page.
//
//	@Summary		Update declarative plugin board
//	@Description	Administrator host UI only. Atomically updates board.json guarded by ifMatchDigest. Only origin=local and dev plugins can be modified; installed and built-in packages must be forked first. Cookie writes require same origin.
//	@ID				putPluginBoard
//	@Tags			Tool
//	@Param			name	path	string				true	"Plugin package name"		maxlength(64)
//	@Param			pageID	path	string				true	"Declared board page ID"	maxlength(64)
//	@Param			request	body	PluginBoardWriteReq	true	"Updated board payload and ifMatchDigest"
//	@Accept			json
//	@Produce		json
//	@Success		200	{object}	SuccessResp[PluginBoardWriteResp]
//	@Failure		400	{object}	basehttp.Response	"Invalid request or board JSON"
//	@Failure		401	{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403	{object}	basehttp.Response	"Administrator access required or immutable plugin origin"
//	@Failure		404	{object}	basehttp.Response	"Plugin or board page not found"
//	@Failure		409	{object}	basehttp.Response	"Board digest conflict"
//	@Failure		503	{object}	basehttp.Response	"Plugin service unavailable"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/plugins/{name}/board/{pageID} [put]
func (s *Service) handlePutPluginBoard(c *gin.Context) {
	if s.plugins == nil {
		basehttp.Fail(c, errors.ErrUnavailable)
		return
	}
	ctx, ok := s.catalogContext(c)
	if !ok {
		return
	}
	name, pageID, ok := bindPluginBoardURI(c)
	if !ok {
		return
	}
	var req PluginBoardWriteReq
	if !readJSON(c, &req) {
		return
	}
	res, err := s.plugins.PutBoard(ctx, name, pageID, model.PluginBoardWriteInput{
		IfMatchDigest: req.IfMatchDigest,
		Board:         req.Board,
	})
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, PluginBoardWriteResp{
		Name:     res.Name,
		PageID:   res.PageID,
		Digest:   res.Digest,
		UIDigest: res.UIDigest,
		Board:    res.Board,
	})
}

// handleConvertPluginBoardToCode compiles a local declarative board page into editable HTML code.
//
//	@Summary		Convert plugin board page to code
//	@Description	Administrator host UI only. Available for origin=local plugins only. Compiles board.json widgets into editable HTML using morningKit.chart() and .mk-table, switches the page from board to entry, upgrades declarative execution to sandboxed-ui if needed, writes atomically, and commits to git if present. Cookie writes require same origin.
//	@ID				convertPluginBoardToCode
//	@Tags			Tool
//	@Param			name	path	string	true	"Local plugin package name"	maxlength(64)
//	@Param			pageID	path	string	true	"Declared board page ID"	maxlength(64)
//	@Produce		json
//	@Success		200	{object}	SuccessResp[PluginBoardConvertResp]
//	@Failure		400	{object}	basehttp.Response	"Invalid plugin or non-board page"
//	@Failure		401	{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403	{object}	basehttp.Response	"Administrator access required or non-local plugin"
//	@Failure		404	{object}	basehttp.Response	"Plugin or board page not found"
//	@Failure		503	{object}	basehttp.Response	"Plugin service unavailable"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/plugins/{name}/board/{pageID}/convert-to-code [post]
func (s *Service) handleConvertPluginBoardToCode(c *gin.Context) {
	if s.plugins == nil {
		basehttp.Fail(c, errors.ErrUnavailable)
		return
	}
	ctx, ok := s.catalogContext(c)
	if !ok {
		return
	}
	name, pageID, ok := bindPluginBoardURI(c)
	if !ok {
		return
	}
	res, err := s.plugins.ConvertBoardToCode(ctx, name, pageID)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, PluginBoardConvertResp{
		Name:      res.Name,
		PageID:    res.PageID,
		Entry:     res.Entry,
		RiskLevel: res.RiskLevel,
		Digest:    res.Digest,
		UIDigest:  res.UIDigest,
	})
}

// handleMigrateLegacyDashboard creates a local board plugin from an existing workspace dashboard node.
//
//	@Summary		Migrate legacy dashboard to local plugin
//	@Description	Administrator host UI only. Creates a new origin=local declarative board plugin from an existing workspace_nodes(kind=dashboard) node while keeping the legacy dashboard node and morning://files/{id} links intact. Cookie writes require same origin.
//	@ID				migrateLegacyDashboard
//	@Tags			Tool
//	@Param			request	body	PluginMigrateDashboardReq	true	"Legacy dashboard node ID and optional target plugin name"
//	@Accept			json
//	@Produce		json
//	@Success		200	{object}	SuccessResp[PluginMigrateDashboardResp]
//	@Failure		400	{object}	basehttp.Response	"Invalid dashboard node ID or plugin name"
//	@Failure		401	{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403	{object}	basehttp.Response	"Administrator access required"
//	@Failure		404	{object}	basehttp.Response	"Dashboard node not found"
//	@Failure		409	{object}	basehttp.Response	"Target plugin already exists"
//	@Failure		503	{object}	basehttp.Response	"Plugin service unavailable"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/plugins/migrate-dashboard [post]
func (s *Service) handleMigrateLegacyDashboard(c *gin.Context) {
	if s.plugins == nil {
		basehttp.Fail(c, errors.ErrUnavailable)
		return
	}
	ctx, ok := s.catalogContext(c)
	if !ok {
		return
	}
	var req PluginMigrateDashboardReq
	if !readJSON(c, &req) {
		return
	}
	nodeID := base.WorkspaceNodeID(strings.TrimSpace(req.NodeID))
	res, err := s.plugins.MigrateLegacyDashboard(ctx, nodeID, req.Name)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, PluginMigrateDashboardResp{
		Name:         res.Name,
		PageID:       res.PageID,
		PageURL:      res.PageURL,
		SourceNodeID: res.SourceNodeID,
		Digest:       res.Digest,
		UIDigest:     res.UIDigest,
		NeedsConfig:  res.NeedsConfig,
	})
}
