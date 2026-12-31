package http

import (
	"context"
	"encoding/json/jsontext"
	"strings"
	"time"
	"uuid"

	"github.com/gin-gonic/gin"

	basehttp "github.com/vibeidle/morning/internal/base/http"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/id"
)

// PluginService projects the installed catalog under the caller's execution authority.
type PluginService interface {
	List(context.Context) ([]model.PluginSummary, error)
	ManagementList(context.Context) ([]model.PluginSummary, error)
	GetPluginDetail(context.Context, string) (model.PluginDetail, error)
	Documents(context.Context, string) ([]model.PluginDocument, error)
	DisplayDocuments(context.Context, string) ([]model.PluginDocument, error)
	ListPluginFiles(context.Context, string) (model.PluginFileList, error)
	ReadPluginFile(context.Context, string, string) (model.PluginFileContent, error)
	GetPluginSettings(context.Context) (model.PluginSettings, error)
	PatchPluginSettings(context.Context, jsontext.Value) (model.PluginSettings, error)
	UpdatePluginPreferences(context.Context, string, model.PluginPreferencesInput) (model.PluginSummary, error)
	PackageSnapshotMap(context.Context) (map[string]model.PluginPackage, error)
	SkillPluginReferenceCounts(context.Context) map[base.SkillID]int
	ListJobs(context.Context) ([]model.PluginJob, error)
	KillJob(context.Context, string, string) (model.PluginJob, error)
	ListServices(context.Context) ([]model.PluginServiceStatus, error)
	StopService(context.Context, string, string) (model.PluginServiceStatus, error)
	RestartService(context.Context, string, string) (model.PluginServiceStatus, error)
	InstallSource(context.Context, string) (model.PluginManifest, error)
	InstallSourceWithOptions(context.Context, string, model.PluginInstallSourceOptions) (model.PluginManifest, error)
	PreviewSource(context.Context, string) (model.PluginPreview, error)
	PreviewSourceForPlugin(context.Context, string, string) (model.PluginPreview, error)
	ResolveSource(context.Context, string, string) (model.PluginResolveSourceResult, error)
	PreviewBundleJSON(context.Context, jsontext.Value) (model.PluginPreview, error)
	CheckUpdates(context.Context) (map[string]model.PluginUpdate, error)
	ApplyUpdates(context.Context, []string) error
	ApplyUpdatesWithApprovals(context.Context, []string, map[string]string) error
	GetConfig(context.Context, string) (model.PluginConfig, error)
	SetConfig(context.Context, string, jsontext.Value, bool) (model.PluginConfig, error)
	PatchConfig(context.Context, string, model.PluginConfigPatch) (model.PluginConfig, error)
	Approve(context.Context, string, string, bool) (model.PluginApprovalResult, error)
	ApproveWithOptions(context.Context, string, model.PluginApproveOptions) (model.PluginApprovalResult, error)
	UninstallWithOptions(context.Context, string, model.PluginUninstallOptions) error
	ListLogs(context.Context, string, int64, int) ([]model.PluginLogEntry, error)
	RecordViewLog(pkg, frame, level, location, message string)
	ForkPackage(context.Context, string, string) (model.PluginForkResult, error)
	UndoLocal(context.Context, string) (model.PluginUndoResult, error)
	SetPinnedPages(context.Context, string, []string) (model.PluginPinResult, error)
	SetAcceptedMounts(context.Context, string, model.PluginAcceptedMounts) (model.PluginMountsResult, error)
	PutBoard(context.Context, string, string, model.PluginBoardWriteInput) (model.PluginBoardWriteResult, error)
	ConvertBoardToCode(context.Context, string, string) (model.PluginBoardConvertResult, error)
	MigrateLegacyDashboard(context.Context, base.LibraryNodeID, string) (model.PluginMigrateDashboardResult, error)
	ExportPackage(context.Context, string, string) (model.PluginExportResult, error)
	InUse(context.Context, string) (model.PluginInUse, error)
	ListCommunityCatalog(context.Context) (model.PluginCatalog, error)
	ListPluginVersions(context.Context, string) (model.PluginVersionsResult, error)
	SwitchPluginVersion(context.Context, string, model.PluginSwitchVersionOptions) (model.PluginSwitchVersionResult, error)
	GetPluginRuntime(context.Context, string, int) (model.PluginRuntimeOverview, error)
}

// SetPlugins injects the installed-package catalog before serving requests.
func (s *Service) SetPlugins(v PluginService) { s.plugins = v }

// PluginForkedFromResp reports read-only fork provenance for a local plugin copy.
type PluginForkedFromResp struct {
	Name       string `json:"name" binding:"required"`
	SourceSpec string `json:"sourceSpec,omitempty"`
	Revision   string `json:"revision,omitempty"`
}

// PluginResp contains public package metadata, documents and authorized tool declarations.
type PluginResp struct {
	// Name is the installed package's semantic name.
	Name string `json:"name" binding:"required"`
	// Title is the optional human-readable plugin display title.
	Title string `json:"title,omitempty"`
	// Titles maps locale tags to localized display titles.
	Titles map[string]string `json:"titles,omitempty"`
	// Icon is the optional Lucide icon name or single-path SVG icon.
	Icon *PluginIconResp `json:"icon,omitempty"`
	// Author is the optional plugin author.
	Author string `json:"author,omitempty"`
	// Homepage is the optional plugin homepage URL.
	Homepage string `json:"homepage,omitempty"`
	// Repository is the optional source repository URL.
	Repository string `json:"repository,omitempty"`
	// License is the optional SPDX license identifier.
	License string `json:"license,omitempty"`
	// Keywords are optional discovery keywords.
	Keywords []string `json:"keywords,omitempty"`
	// Engines declares minimum compatible Morning host version constraints.
	Engines *PluginEnginesResp `json:"engines,omitempty"`
	// Epoch identifies the current installation/lifecycle instance of this package.
	Epoch string `json:"epoch,omitempty"`
	// Digest is the SHA-256 package bundle digest for management listings, used to pin host approvals.
	Digest string `json:"digest,omitempty"`
	// Description is the package's public description.
	Description string `json:"description" binding:"required"`
	// Descriptions maps locale tags to localized package descriptions.
	Descriptions map[string]string `json:"descriptions,omitempty"`
	// Version is the current installed manifest version (may be empty for local plugins).
	Version string `json:"version"`
	// Permissions lists the declared atomic permission keys in sorted order.
	Permissions []string `json:"permissions,omitempty"`
	// RiskLevel is the read-only derived risk tier (declarative, sandboxed, standard, or elevated).
	RiskLevel string `json:"riskLevel,omitempty" enums:"declarative,sandboxed,standard,elevated"`
	// Visibility is the effective runtime visibility tier (admin or all).
	Visibility string `json:"visibility,omitempty" enums:"admin,all"`
	// VisibilityOverride is the optional host visibility tightening override ("admin" or "").
	VisibilityOverride string `json:"visibilityOverride,omitempty" enums:",admin"`
	// AutoUpdatePolicy controls automatic update eligibility ("", "manual", or "auto").
	AutoUpdatePolicy string `json:"autoUpdatePolicy,omitempty" enums:",manual,auto"`
	// Origin is the host-managed package origin (local, installed, dev, or builtin).
	Origin string `json:"origin,omitempty" enums:"local,installed,dev,builtin"`
	// DevDirectory is the host directory mounted in dev mode; present only in management listings for origin=dev.
	DevDirectory string `json:"devDirectory,omitempty"`
	// Enabled reports lifecycle state; disabled packages appear only in management listings.
	Enabled bool `json:"enabled" binding:"required"`
	// ApprovalRequired reports whether capability escalation or initial confirmation is pending.
	ApprovalRequired bool `json:"approvalRequired,omitempty"`
	// ApprovedBy records the administrator subject who last confirmed package capabilities.
	ApprovedBy string `json:"approvedBy,omitempty"`
	// NeedsConfig reports whether required configuration keys are missing or invalid.
	NeedsConfig bool `json:"needsConfig,omitempty"`
	// Builtin marks binary-shipped packages that cannot be uninstalled.
	Builtin bool `json:"builtin" binding:"required"`
	// Configurable reports whether the package declares configuration defaults or a configuration schema; present only in management listings.
	Configurable bool `json:"configurable,omitempty"`
	// Capabilities lists derived manifest capabilities in sorted order.
	Capabilities []string `json:"capabilities,omitempty"`
	// Documents lists declared and auto-recognized public doc paths.
	Documents []string `json:"documents" binding:"required"`
	// UI is present only for packages declaring UI pages, panels, or actions.
	UI *PluginUISummaryResp `json:"ui,omitzero"`
	// Tables lists initial template paths; use templateBindings for stable identities in management listings.
	Tables           []string             `json:"tables,omitempty"`
	TemplateBindings []PluginTemplateResp `json:"templateBindings,omitempty"`
	// Source is present only in management listings for source installations.
	Source *PluginSourceResp `json:"source,omitempty"`
	// Update is the last check state for a source installation.
	Update *PluginUpdateResp `json:"update,omitempty"`
	// ForkedFrom records read-only fork provenance for local copies.
	ForkedFrom *PluginForkedFromResp `json:"forkedFrom,omitempty"`
	// PinnedPages lists sidebar-pinned page IDs confirmed by the administrator.
	PinnedPages []string `json:"pinnedPages,omitempty"`
	// AcceptedMounts lists confirmed panel and action slot mounts matching the current manifest.
	AcceptedMounts *PluginAcceptedMountsResp `json:"acceptedMounts,omitempty"`
	// CanUndo reports whether a local git-backed plugin can revert to the previous commit.
	CanUndo bool `json:"canUndo,omitempty"`
	// ViewError carries the latest live build/validation error when Keep Last Good Render is active.
	ViewError string `json:"viewError,omitempty"`
	// LoadError carries the latest disk load or manifest validation error for local/dev plugins.
	LoadError string `json:"loadError,omitempty"`
	// DirMissing reports whether a registered local/dev plugin directory is currently missing on disk.
	DirMissing bool `json:"dirMissing,omitempty"`
	// HasGit reports whether the plugin directory contains a .git repository.
	HasGit bool `json:"hasGit,omitempty"`
	// InUse summarizes active automations, bots, pinned pages, slot mounts, and own template tables for this plugin.
	InUse *PluginInUseResp `json:"inUse,omitempty"`
	// Tools contains authorized tools ordered by name.
	Tools []PluginToolResp `json:"tools" binding:"required"`
	Hooks []PluginHookResp `json:"hooks,omitempty"`
}

type PluginTemplateResp struct {
	Package     string                       `json:"package" binding:"required"`
	PoolNodeID  string                       `json:"poolNodeID" binding:"required"`
	Template    string                       `json:"template" binding:"required"`
	TableNodeID string                       `json:"tableNodeID" binding:"required"`
	Fields      map[string]string            `json:"fields" binding:"required"`
	Options     map[string]map[string]string `json:"options" binding:"required"`
}

type PluginHookResp struct {
	Point     string   `json:"point" binding:"required" enums:"agent.prepare,tool.before,tool.after,message.before_send"`
	Script    string   `json:"script" binding:"required"`
	Order     int      `json:"order,omitempty"`
	TimeoutMs int      `json:"timeoutMs" binding:"required"`
	Tools     []string `json:"tools,omitempty"`
	OnError   string   `json:"onError,omitempty" enums:"allow,deny"`
	Calls     int64    `json:"calls" binding:"required"`
	AvgMs     int64    `json:"avgMs" binding:"required"`
	MaxMs     int64    `json:"maxMs" binding:"required"`
	Failures  int      `json:"failures" binding:"required"`
	LastError string   `json:"lastError,omitempty"`
}

// PluginIconResp represents either an allowlisted Lucide icon name or a validated single-path SVG icon.
type PluginIconResp struct {
	Name    string `json:"name,omitempty"`
	Path    string `json:"path,omitempty"`
	ViewBox string `json:"viewBox,omitempty"`
	Mode    string `json:"mode,omitempty" enums:"stroke,fill"`
}

// PluginUIPageResp describes a declared standalone plugin page.
type PluginUIPageResp struct {
	ID        string            `json:"id" binding:"required"`
	Title     string            `json:"title" binding:"required"`
	Titles    map[string]string `json:"titles,omitempty"`
	Icon      *PluginIconResp   `json:"icon,omitempty"`
	KeepAlive bool              `json:"keepAlive,omitempty"`
	Replaces  string            `json:"replaces,omitempty"`
	Board     string            `json:"board,omitempty"`
}

// PluginUIPanelResp describes a declared embedded plugin panel.
type PluginUIPanelResp struct {
	ID           string            `json:"id" binding:"required"`
	Slot         string            `json:"slot" binding:"required" enums:"channel.aside,entity.detail,table.view,dashboard.widget,record.detail"`
	Title        string            `json:"title" binding:"required"`
	Titles       map[string]string `json:"titles,omitempty"`
	Icon         *PluginIconResp   `json:"icon,omitempty"`
	ChannelTypes []string          `json:"channelTypes,omitempty"`
	KeepAlive    bool              `json:"keepAlive,omitempty"`
}

// PluginUIActionResp describes a declared host action that opens a plugin page/panel or runs a view-surface function.
type PluginUIActionResp struct {
	ID           string            `json:"id" binding:"required"`
	Placement    string            `json:"placement" binding:"required" enums:"channel.header,session.menu,message.menu,table.toolbar,row.menu,record.header"`
	Title        string            `json:"title" binding:"required"`
	Titles       map[string]string `json:"titles,omitempty"`
	Icon         *PluginIconResp   `json:"icon,omitempty"`
	ChannelTypes []string          `json:"channelTypes,omitempty"`
	Open         string            `json:"open,omitempty"`
	Run          string            `json:"run,omitempty"`
}

// PluginUISummaryResp exposes the whole-package UI snapshot digest and declared pages, panels, and actions.
type PluginUISummaryResp struct {
	// Digest is the lowercase hex SHA-256 of the whole-package UI snapshot, used as {sha} in GET /api/v1/views/plugin/{name}/{entryID}/{sha}. Present only in management listings of enabled, loadable packages.
	Digest  string               `json:"digest,omitempty" minLength:"64" maxLength:"64"`
	Pages   []PluginUIPageResp   `json:"pages,omitempty"`
	Panels  []PluginUIPanelResp  `json:"panels,omitempty"`
	Actions []PluginUIActionResp `json:"actions,omitempty"`
}

func pluginIconResp(icon *model.PluginIcon) *PluginIconResp {
	if icon == nil {
		return nil
	}
	return &PluginIconResp{Name: icon.Name, Path: icon.Path, ViewBox: icon.ViewBox, Mode: icon.Mode}
}

func pluginUISummaryResp(ui *model.PluginUISummary) *PluginUISummaryResp {
	if ui == nil {
		return nil
	}
	resp := &PluginUISummaryResp{Digest: ui.Digest}
	for _, page := range ui.Pages {
		resp.Pages = append(resp.Pages, PluginUIPageResp{
			ID:        page.ID,
			Title:     page.Title,
			Titles:    page.Titles,
			Icon:      pluginIconResp(page.Icon),
			KeepAlive: page.KeepAlive,
			Replaces:  page.Replaces,
			Board:     page.Board,
		})
	}
	for _, panel := range ui.Panels {
		resp.Panels = append(resp.Panels, PluginUIPanelResp{
			ID:           panel.ID,
			Slot:         panel.Slot,
			Title:        panel.Title,
			Titles:       panel.Titles,
			Icon:         pluginIconResp(panel.Icon),
			ChannelTypes: panel.ChannelTypes,
			KeepAlive:    panel.KeepAlive,
		})
	}
	for _, action := range ui.Actions {
		resp.Actions = append(resp.Actions, PluginUIActionResp{
			ID:           action.ID,
			Placement:    action.Placement,
			Title:        action.Title,
			Titles:       action.Titles,
			Icon:         pluginIconResp(action.Icon),
			ChannelTypes: action.ChannelTypes,
			Open:         action.Open,
			Run:          action.Run,
		})
	}
	return resp
}

// PluginToolResp is an authorized tool exposed by a plugin package.
type PluginToolResp struct {
	Name        string         `json:"name" binding:"required"`
	Description string         `json:"description" binding:"required"`
	Script      string         `json:"script,omitempty"`
	InputSchema jsontext.Value `json:"inputSchema" binding:"required" swaggertype:"object" extensions:"x-json-value"`
	// Parameters names the tool input properties that bind library nodes.
	Parameters   map[string]string `json:"parameters,omitempty"`
	ReadOnly     bool              `json:"readOnly,omitempty"`
	AgentVisible bool              `json:"agentVisible"`
	RedactInput  bool              `json:"redactInput"`
}

func normalizeVisibilityOverrideResp(override string) string {
	if override == model.PluginVisibilityAdmin {
		return model.PluginVisibilityAdmin
	}
	return ""
}

func pluginSummaryToResp(row model.PluginSummary) PluginResp {
	tools := make([]PluginToolResp, 0, len(row.Tools))
	for _, t := range row.Tools {
		tools = append(tools, PluginToolResp{
			Name:         t.Name,
			Description:  t.Description,
			Script:       t.Script,
			InputSchema:  t.InputSchema,
			Parameters:   t.Parameters,
			ReadOnly:     t.ReadOnly,
			AgentVisible: t.AgentVisible,
			RedactInput:  t.RedactInput,
		})
	}
	docs := row.Documents
	if docs == nil {
		docs = []string{}
	}
	var engines *PluginEnginesResp
	if row.Engines != nil && strings.TrimSpace(row.Engines.Morning) != "" {
		engines = &PluginEnginesResp{Morning: strings.TrimSpace(row.Engines.Morning)}
	}
	item := PluginResp{
		Name:               row.Name,
		Title:              row.Title,
		Titles:             row.Titles,
		Icon:               pluginIconResp(row.Icon),
		Author:             row.Author,
		Homepage:           row.Homepage,
		Repository:         row.Repository,
		License:            row.License,
		Keywords:           row.Keywords,
		Engines:            engines,
		Epoch:              row.Epoch,
		Digest:             row.Digest,
		Description:        row.Description,
		Descriptions:       row.Descriptions,
		Version:            row.Version,
		Permissions:        row.Permissions,
		RiskLevel:          row.RiskLevel,
		Visibility:         row.Visibility,
		VisibilityOverride: normalizeVisibilityOverrideResp(row.VisibilityOverride),
		AutoUpdatePolicy:   row.AutoUpdatePolicy,
		Origin:             row.Origin,
		DevDirectory:       row.DevDirectory,
		Enabled:            row.Enabled,
		ApprovalRequired:   row.ApprovalRequired,
		ApprovedBy:         row.ApprovedBy,
		NeedsConfig:        row.NeedsConfig,
		Builtin:            row.Builtin,
		Configurable:       row.Configurable,
		Capabilities:       row.Capabilities,
		Documents:          docs,
		Tools:              tools,
		UI:                 pluginUISummaryResp(row.UI),
		Tables:             row.Tables,
		Source:             (*PluginSourceResp)(row.Source),
		Update:             (*PluginUpdateResp)(row.Update),
		PinnedPages:        row.PinnedPages,
		AcceptedMounts:     pluginAcceptedMountsResp(row.AcceptedMounts),
		CanUndo:            row.CanUndo,
		ViewError:          row.ViewError,
		LoadError:          row.LoadError,
		DirMissing:         row.DirMissing,
		HasGit:             row.HasGit,
		InUse:              pluginInUseResp(row.InUse),
	}
	if row.ForkedFrom != nil {
		item.ForkedFrom = &PluginForkedFromResp{
			Name:       row.ForkedFrom.Name,
			SourceSpec: row.ForkedFrom.SourceSpec,
			Revision:   row.ForkedFrom.Revision,
		}
	}
	for _, b := range row.TemplateBindings {
		item.TemplateBindings = append(item.TemplateBindings, PluginTemplateResp{
			Package:     b.Package,
			PoolNodeID:  string(b.PoolNodeID),
			Template:    b.Template,
			TableNodeID: string(b.TableNodeID),
		})
	}
	for _, hook := range row.Hooks {
		item.Hooks = append(item.Hooks, PluginHookResp{
			Point:     hook.Point,
			Script:    hook.Script,
			Order:     hook.Order,
			TimeoutMs: hook.TimeoutMs,
			Tools:     hook.Tools,
			OnError:   hook.OnError,
			Calls:     hook.Calls,
			AvgMs:     hook.AvgMs,
			MaxMs:     hook.MaxMs,
			Failures:  hook.Failures,
			LastError: hook.LastError,
		})
	}
	return item
}

// PluginListResp is the complete executable or administrator management catalog.
type PluginListResp struct {
	// Items is ordered by package name; an empty catalog is an empty array.
	Items []PluginResp `json:"items" binding:"required"`
}

// handleListPlugins lists installed packages visible under execution authority.
//
//	@Summary		List plugin packages
//	@Description	Both projections require administrator authority. The default list contains authorized Automation actions with object input, ordered by package and tool name, without pagination. With management=true, return all installed packages, including disabled ones, their declared tools, documents, hooks, views and template tables. Neither listing grants execution rights or exposes private files or configuration. Non-administrators receive 403.
//	@Param			management	query		bool				false	"Administrator-only complete installed catalog, including disabled packages and declared tools"
//	@Failure		403			{object}	basehttp.Response	"Administrator access required"
//	@ID				listPlugins
//	@Tags			Tool
//	@Produce		json
//	@Success		200		{object}	SuccessResp[PluginListResp]
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		503		{object}	basehttp.Response	"Plugin catalog unavailable"
//	@Failure		default	{object}	basehttp.Response	"Operation failed"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/plugins [get]
func (s *Service) handleListPlugins(c *gin.Context) {
	if s.plugins == nil {
		basehttp.Fail(c, errors.ErrUnavailable)
		return
	}
	ctx, ok := s.catalogContext(c)
	if !ok {
		return
	}
	var query struct {
		Management bool `form:"management"`
	}
	if err := c.ShouldBindQuery(&query); err != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument)
		return
	}
	var rows []model.PluginSummary
	var err error
	if query.Management {
		rows, err = s.plugins.ManagementList(ctx)
	} else {
		rows, err = s.plugins.List(ctx)
	}
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	out := PluginListResp{Items: make([]PluginResp, 0, len(rows))}
	for _, row := range rows {
		out.Items = append(out.Items, pluginSummaryToResp(row))
	}
	basehttp.Success(c, out)
}

type PluginJobResp struct {
	JobID     string    `json:"jobID" binding:"required" format:"uuid"`
	Package   string    `json:"package" binding:"required"`
	Argv      []string  `json:"argv" binding:"required"`
	StartedAt time.Time `json:"startedAt" binding:"required"`
	Status    string    `json:"status" binding:"required" enums:"running,exited,killed,failed_to_start"`
}

type PluginJobsResp struct {
	Items []PluginJobResp `json:"items" binding:"required"`
}

func pluginJobResp(job model.PluginJob) PluginJobResp {
	return PluginJobResp{JobID: job.ID, Package: job.Package, Argv: job.Argv, StartedAt: job.StartedAt, Status: job.Status}
}

// handleListPluginJobs returns the live job metadata for every installed package.
//
//	@Summary		List running plugin jobs
//	@Description	Administrator only. Return running jobs across all packages, newest start first, without pagination. Includes argv and the start time in the service's local timezone, not the environment, input or output.
//	@ID				listPluginJobs
//	@Tags			Tool
//	@Produce		json
//	@Success		200	{object}	SuccessResp[PluginJobsResp]
//	@Failure		401	{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403	{object}	basehttp.Response	"Administrator access required"
//	@Failure		503	{object}	basehttp.Response	"Plugin service unavailable"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/plugins/jobs [get]
func (s *Service) handleListPluginJobs(c *gin.Context) {
	if s.plugins == nil {
		basehttp.Fail(c, errors.ErrUnavailable)
		return
	}
	ctx, ok := s.catalogContext(c)
	if !ok {
		return
	}
	jobs, err := s.plugins.ListJobs(ctx)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	items := make([]PluginJobResp, 0, len(jobs))
	for _, job := range jobs {
		items = append(items, pluginJobResp(job))
	}
	basehttp.Success(c, PluginJobsResp{Items: items})
}

// handleKillPluginJob stops a job belonging to the named package.
//
//	@Summary		Kill a plugin job
//	@Description	Administrator only. Request termination and return after the job finishes, or return its existing terminal state if already finished and retained. The operation has its own deadline for the grace period and process cleanup, independent of the Channel call timeout. A canceled request does not undo a stop already requested. Cookie writes require same origin.
//	@ID				killPluginJob
//	@Tags			Tool
//	@Param			name	path	string	true	"Installed package name"			maxlength(64)
//	@Param			jobID	path	string	true	"Job UUID from the plugin job list"	format(uuid)	minlength(36)	maxlength(36)
//	@Produce		json
//	@Success		200		{object}	SuccessResp[PluginJobResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid package name or job ID"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administrator access required"
//	@Failure		404		{object}	basehttp.Response	"Job not found in this package"
//	@Failure		503		{object}	basehttp.Response	"Plugin service unavailable"
//	@Failure		default	{object}	basehttp.Response	"Operation failed"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/plugins/{name}/jobs/{jobID}/kill [post]
func (s *Service) handleKillPluginJob(c *gin.Context) {
	if s.plugins == nil {
		basehttp.Fail(c, errors.ErrUnavailable)
		return
	}
	ctx, ok := s.catalogContext(c)
	if !ok {
		return
	}
	var path struct {
		Name  string `uri:"name" binding:"required,max=64"`
		JobID string `uri:"jobID" binding:"required,len=36"`
	}
	if err := c.ShouldBindUri(&path); err != nil || !id.ValidPackageName(path.Name) || strings.Contains(path.Name, "/") {
		basehttp.Fail(c, errors.ErrInvalidArgument)
		return
	}
	jobID, err := uuid.Parse(path.JobID)
	if err != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument)
		return
	}
	job, err := s.plugins.KillJob(ctx, path.Name, jobID.String())
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, pluginJobResp(job))
}

// PluginServiceResp describes one persisted or live plugin-managed service without exposing env.
type PluginServiceResp struct {
	Package        string     `json:"package" binding:"required"`
	Name           string     `json:"name" binding:"required"`
	Argv           []string   `json:"argv" binding:"required"`
	Cwd            string     `json:"cwd,omitempty"`
	DesiredState   string     `json:"desiredState" binding:"required" enums:"running,stopped"`
	Phase          string     `json:"phase" binding:"required" enums:"starting,running,restarting,stopped,failed"`
	Failure        string     `json:"failure,omitempty"`
	RestartCount   int        `json:"restartCount" binding:"required"`
	StartedAt      *time.Time `json:"startedAt,omitempty"`
	UpdatedAt      time.Time  `json:"updatedAt" binding:"required"`
	DigestMismatch bool       `json:"digestMismatch,omitempty"`
}

// PluginServicesResp lists plugin-managed services across all installed packages.
type PluginServicesResp struct {
	Items []PluginServiceResp `json:"items" binding:"required"`
}

func pluginServiceResp(svc model.PluginServiceStatus) PluginServiceResp {
	argv := svc.Argv
	if argv == nil {
		argv = []string{}
	}
	return PluginServiceResp{
		Package:        svc.Package,
		Name:           svc.Name,
		Argv:           argv,
		Cwd:            svc.Cwd,
		DesiredState:   svc.DesiredState,
		Phase:          svc.Phase,
		Failure:        svc.Failure,
		RestartCount:   svc.RestartCount,
		StartedAt:      svc.StartedAt,
		UpdatedAt:      svc.UpdatedAt,
		DigestMismatch: svc.DigestMismatch,
	}
}

// handleListPluginServices returns managed services across all installed packages.
//
//	@Summary		List plugin managed services
//	@Description	Administrator only. Return managed services across all packages ordered by package and service name without pagination. Includes argv, cwd, phase, desired state, restart count, timestamps, failure diagnostic, and digest mismatch state, without exposing environment variables.
//	@ID				listPluginServices
//	@Tags			Tool
//	@Produce		json
//	@Success		200	{object}	SuccessResp[PluginServicesResp]
//	@Failure		401	{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403	{object}	basehttp.Response	"Administrator access required"
//	@Failure		503	{object}	basehttp.Response	"Plugin service unavailable"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/plugin-services [get]
func (s *Service) handleListPluginServices(c *gin.Context) {
	if s.plugins == nil {
		basehttp.Fail(c, errors.ErrUnavailable)
		return
	}
	ctx, ok := s.catalogContext(c)
	if !ok {
		return
	}
	services, err := s.plugins.ListServices(ctx)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	items := make([]PluginServiceResp, 0, len(services))
	for _, svc := range services {
		items = append(items, pluginServiceResp(svc))
	}
	basehttp.Success(c, PluginServicesResp{Items: items})
}

// handleStopPluginService stops one managed service and persists desired_state = "stopped".
//
//	@Summary		Stop a plugin managed service
//	@Description	Administrator only. Gracefully stop a managed service belonging to the named package and persist desired_state as stopped. Uses an independent deadline for graceful shutdown and process cleanup. Cookie writes require same origin.
//	@ID				stopPluginService
//	@Tags			Tool
//	@Param			name	path	string	true	"Installed package name"	maxlength(64)
//	@Param			service	path	string	true	"Managed service name"		maxlength(64)
//	@Produce		json
//	@Success		200		{object}	SuccessResp[PluginServiceResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid package name or service name"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administrator access required"
//	@Failure		404		{object}	basehttp.Response	"Service not found in this package"
//	@Failure		503		{object}	basehttp.Response	"Plugin service unavailable"
//	@Failure		default	{object}	basehttp.Response	"Operation failed"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/plugins/{name}/services/{service}/stop [post]
func (s *Service) handleStopPluginService(c *gin.Context) {
	if s.plugins == nil {
		basehttp.Fail(c, errors.ErrUnavailable)
		return
	}
	ctx, ok := s.catalogContext(c)
	if !ok {
		return
	}
	var path struct {
		Name    string `uri:"name" binding:"required,max=64"`
		Service string `uri:"service" binding:"required,max=64"`
	}
	if err := c.ShouldBindUri(&path); err != nil || !id.ValidPackageName(path.Name) || strings.Contains(path.Name, "/") || !id.ValidSemantic(path.Service) {
		basehttp.Fail(c, errors.ErrInvalidArgument)
		return
	}
	svc, err := s.plugins.StopService(ctx, path.Name, path.Service)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, pluginServiceResp(svc))
}

// handleRestartPluginService validates approval, refreshes approved_digest, resets crash counts, and restarts one managed service.
//
//	@Summary		Restart a plugin managed service
//	@Description	Administrator only. Verify the package is enabled, declares exec permission, and is approved, refresh approved_digest, set desired_state to running, reset crash counters, and restart the managed service. Uses an independent deadline for graceful stop and restart. Cookie writes require same origin.
//	@ID				restartPluginService
//	@Tags			Tool
//	@Param			name	path	string	true	"Installed package name"	maxlength(64)
//	@Param			service	path	string	true	"Managed service name"		maxlength(64)
//	@Produce		json
//	@Success		200		{object}	SuccessResp[PluginServiceResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid package name or service name"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administrator access required or approval required"
//	@Failure		404		{object}	basehttp.Response	"Package or service not found"
//	@Failure		503		{object}	basehttp.Response	"Plugin service unavailable or plugin disabled"
//	@Failure		default	{object}	basehttp.Response	"Operation failed"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/plugins/{name}/services/{service}/restart [post]
func (s *Service) handleRestartPluginService(c *gin.Context) {
	if s.plugins == nil {
		basehttp.Fail(c, errors.ErrUnavailable)
		return
	}
	ctx, ok := s.catalogContext(c)
	if !ok {
		return
	}
	var path struct {
		Name    string `uri:"name" binding:"required,max=64"`
		Service string `uri:"service" binding:"required,max=64"`
	}
	if err := c.ShouldBindUri(&path); err != nil || !id.ValidPackageName(path.Name) || strings.Contains(path.Name, "/") || !id.ValidSemantic(path.Service) {
		basehttp.Fail(c, errors.ErrInvalidArgument)
		return
	}
	svc, err := s.plugins.RestartService(ctx, path.Name, path.Service)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, pluginServiceResp(svc))
}

// PluginLogEntryResp represents one recent runtime, hook, or view console diagnostic for a plugin package.
type PluginLogEntryResp struct {
	Seq       int64     `json:"seq" binding:"required"`
	Timestamp time.Time `json:"timestamp" binding:"required"`
	Source    string    `json:"source" binding:"required"`
	Level     string    `json:"level" binding:"required" enums:"info,warn,error"`
	Frame     string    `json:"frame,omitempty"`
	Location  string    `json:"location,omitempty"`
	Message   string    `json:"message" binding:"required"`
}

// PluginLogsResp returns recent bounded runtime and view logs for one plugin package.
type PluginLogsResp struct {
	Name  string               `json:"name" binding:"required"`
	Items []PluginLogEntryResp `json:"items" binding:"required"`
}

// handleListPluginLogs returns recent runtime logs and iframe console errors for one plugin package.
//
//	@Summary		List recent plugin logs
//	@Description	Administrator only. Return recent bounded in-memory runtime logs, hook diagnostics, and view console errors for the named plugin package in chronological order.
//	@ID				listPluginLogs
//	@Tags			Tool
//	@Param			name	path	string	true	"Plugin package name"				maxlength(64)
//	@Param			since	query	integer	false	"Return entries with seq > since"	minimum(0)
//	@Param			limit	query	integer	false	"Maximum number of entries"			minimum(1)	maximum(200)
//	@Produce		json
//	@Success		200	{object}	SuccessResp[PluginLogsResp]
//	@Failure		400	{object}	basehttp.Response	"Invalid package name or query"
//	@Failure		401	{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403	{object}	basehttp.Response	"Administrator access required"
//	@Failure		503	{object}	basehttp.Response	"Plugin service unavailable"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/plugins/{name}/logs [get]
func (s *Service) handleListPluginLogs(c *gin.Context) {
	if s.plugins == nil {
		basehttp.Fail(c, errors.ErrUnavailable)
		return
	}
	ctx, ok := s.catalogContext(c)
	if !ok {
		return
	}
	var path struct {
		Name string `uri:"name" binding:"required,max=64"`
	}
	if err := c.ShouldBindUri(&path); err != nil || !id.ValidPackageName(path.Name) || strings.Contains(path.Name, "/") {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("Invalid plugin package name"))
		return
	}
	var query struct {
		Since int64 `form:"since" binding:"min=0"`
		Limit int   `form:"limit" binding:"omitempty,min=1,max=200"`
	}
	if err := c.ShouldBindQuery(&query); err != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("Invalid logs query parameters"))
		return
	}
	entries, err := s.plugins.ListLogs(ctx, path.Name, query.Since, query.Limit)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	items := make([]PluginLogEntryResp, 0, len(entries))
	for _, entry := range entries {
		items = append(items, PluginLogEntryResp{
			Seq:       entry.Seq,
			Timestamp: entry.Timestamp,
			Source:    entry.Source,
			Level:     entry.Level,
			Frame:     entry.Frame,
			Location:  entry.Location,
			Message:   entry.Message,
		})
	}
	basehttp.Success(c, PluginLogsResp{Name: path.Name, Items: items})
}

// RecordPluginLogReq captures one host-forwarded iframe console error or diagnostic for a plugin package.
type RecordPluginLogReq struct {
	Level    string `json:"level,omitempty" enums:"info,warn,error"`
	Frame    string `json:"frame,omitempty" maxLength:"128"`
	Location string `json:"location,omitempty" maxLength:"512"`
	Message  string `json:"message" binding:"required" maxLength:"4096"`
}

// handleRecordPluginLog appends one host-forwarded view console or error diagnostic to the plugin log ring buffer.
//
//	@Summary		Record a plugin view log entry
//	@Description	Administrator only. Append a host-bridge forwarded iframe console error or diagnostic into the plugin's bounded in-memory log ring buffer.
//	@ID				recordPluginLog
//	@Tags			Tool
//	@Param			name	path	string				true	"Plugin package name"	maxlength(64)
//	@Param			body	body	RecordPluginLogReq	true	"View diagnostic payload"
//	@Accept			json
//	@Produce		json
//	@Success		200	{object}	basehttp.Response
//	@Failure		400	{object}	basehttp.Response	"Invalid package name or payload"
//	@Failure		401	{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403	{object}	basehttp.Response	"Administrator access required"
//	@Failure		503	{object}	basehttp.Response	"Plugin service unavailable"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/plugins/{name}/logs [post]
func (s *Service) handleRecordPluginLog(c *gin.Context) {
	if s.plugins == nil {
		basehttp.Fail(c, errors.ErrUnavailable)
		return
	}
	if _, ok := s.catalogContext(c); !ok {
		return
	}
	var path struct {
		Name string `uri:"name" binding:"required,max=64"`
	}
	if err := c.ShouldBindUri(&path); err != nil || !id.ValidPackageName(path.Name) || strings.Contains(path.Name, "/") {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("Invalid plugin package name"))
		return
	}
	var in RecordPluginLogReq
	if !readJSONLimit(c, &in, 16*1024) {
		return
	}
	if strings.TrimSpace(in.Message) == "" {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("Log message is required"))
		return
	}
	s.plugins.RecordViewLog(path.Name, in.Frame, in.Level, in.Location, in.Message)
	basehttp.Success(c, nil)
}
