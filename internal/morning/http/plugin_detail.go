package http

import (
	"encoding/json/jsontext"
	"strings"

	"github.com/gin-gonic/gin"

	basehttp "github.com/vibeidle/morning/internal/base/http"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// PluginAutomationRuleSummaryResp describes one plugin-owned automation rule in the plugin detail view.
type PluginAutomationRuleSummaryResp struct {
	ID                            string   `json:"id" binding:"required"`
	Key                           string   `json:"key,omitempty"`
	Name                          string   `json:"name" binding:"required"`
	BotID                         string   `json:"botID,omitempty"`
	Trigger                       string   `json:"trigger" binding:"required"`
	Cron                          string   `json:"cron,omitempty"`
	EverySeconds                  int64    `json:"everySeconds,omitempty"`
	Events                        []string `json:"events,omitempty"`
	ActionKind                    string   `json:"actionKind,omitempty"`
	ActionScript                  string   `json:"actionScript,omitempty"`
	ActionTool                    string   `json:"actionTool,omitempty"`
	PermissionMode                string   `json:"permissionMode,omitempty"`
	Enabled                       bool     `json:"enabled" binding:"required"`
	Suspended                     bool     `json:"suspended,omitempty"`
	InCurrentManifest             bool     `json:"inCurrentManifest" binding:"required"`
	ScheduleError                 string   `json:"scheduleError,omitempty"`
	EventSourceUnavailableReason  string   `json:"eventSourceUnavailableReason,omitempty" enums:"not_installed,disabled,not_emitted"`
	EventSourceUnavailablePartial bool     `json:"eventSourceUnavailablePartial,omitempty"`
}

// PluginAutomationGroupResp groups a plugin-owned Bot with its bound plugin automation rules.
type PluginAutomationGroupResp struct {
	Bot                      BotResp                           `json:"bot" binding:"required"`
	Rules                    []PluginAutomationRuleSummaryResp `json:"rules" binding:"required"`
	EnabledRuleCount         int                               `json:"enabledRuleCount" binding:"required"`
	TotalRuleCount           int                               `json:"totalRuleCount" binding:"required"`
	HasScriptRules           bool                              `json:"hasScriptRules" binding:"required"`
	InCurrentManifest        bool                              `json:"inCurrentManifest" binding:"required"`
	ReferencingUserRuleCount int                               `json:"referencingUserRuleCount" binding:"required"`
	ReferencingChatCount     int                               `json:"referencingChatCount" binding:"required"`
}

// PluginSkillSummaryResp describes one plugin-owned Skill in the plugin detail view.
type PluginSkillSummaryResp struct {
	ID                   string `json:"id" binding:"required"`
	Name                 string `json:"name" binding:"required"`
	Description          string `json:"description"`
	File                 string `json:"file,omitempty"`
	Disabled             bool   `json:"disabled" binding:"required"`
	PluginReferenceCount int    `json:"pluginReferenceCount" binding:"required"`
}

// PluginDetailResp is the complete detail view for a single plugin package.
type PluginDetailResp struct {
	Name               string                            `json:"name" binding:"required"`
	Title              string                            `json:"title,omitempty"`
	Titles             map[string]string                 `json:"titles,omitempty"`
	Icon               *PluginIconResp                   `json:"icon,omitempty"`
	Author             string                            `json:"author,omitempty"`
	Homepage           string                            `json:"homepage,omitempty"`
	Repository         string                            `json:"repository,omitempty"`
	License            string                            `json:"license,omitempty"`
	Keywords           []string                          `json:"keywords,omitempty"`
	Engines            *PluginEnginesResp                `json:"engines,omitempty"`
	Epoch              string                            `json:"epoch,omitempty"`
	Digest             string                            `json:"digest,omitempty"`
	Description        string                            `json:"description" binding:"required"`
	Descriptions       map[string]string                 `json:"descriptions,omitempty"`
	Version            string                            `json:"version"`
	Permissions        []string                          `json:"permissions,omitempty"`
	RiskLevel          string                            `json:"riskLevel,omitempty" enums:"declarative,sandboxed,standard,elevated"`
	Visibility         string                            `json:"visibility,omitempty" enums:"admin,workspace"`
	VisibilityOverride string                            `json:"visibilityOverride,omitempty" enums:",admin"`
	AutoUpdatePolicy   string                            `json:"autoUpdatePolicy,omitempty" enums:",manual,auto"`
	Origin             string                            `json:"origin,omitempty" enums:"local,installed,dev,builtin"`
	DevDirectory       string                            `json:"devDirectory,omitempty"`
	Enabled            bool                              `json:"enabled" binding:"required"`
	ApprovalRequired   bool                              `json:"approvalRequired,omitempty"`
	ApprovedBy         string                            `json:"approvedBy,omitempty"`
	NeedsConfig        bool                              `json:"needsConfig,omitempty"`
	Builtin            bool                              `json:"builtin" binding:"required"`
	Configurable       bool                              `json:"configurable,omitempty"`
	Capabilities       []string                          `json:"capabilities,omitempty"`
	Documents          []string                          `json:"documents" binding:"required"`
	UI                 *PluginUISummaryResp              `json:"ui,omitzero"`
	Tables             []string                          `json:"tables,omitempty"`
	TemplateBindings   []PluginTemplateResp              `json:"templateBindings,omitempty"`
	Source             *PluginSourceResp                 `json:"source,omitempty"`
	Update             *PluginUpdateResp                 `json:"update,omitempty"`
	ForkedFrom         *PluginForkedFromResp             `json:"forkedFrom,omitempty"`
	PinnedPages        []string                          `json:"pinnedPages,omitempty"`
	AcceptedMounts     *PluginAcceptedMountsResp         `json:"acceptedMounts,omitempty"`
	CanUndo            bool                              `json:"canUndo,omitempty"`
	ViewError          string                            `json:"viewError,omitempty"`
	LoadError          string                            `json:"loadError,omitempty"`
	DirMissing         bool                              `json:"dirMissing,omitempty"`
	HasGit             bool                              `json:"hasGit,omitempty"`
	InUse              *PluginInUseResp                  `json:"inUse,omitempty"`
	Tools              []PluginToolResp                  `json:"tools" binding:"required"`
	Hooks              []PluginHookResp                  `json:"hooks,omitempty"`
	ScanFindings       []PluginScanFindingResp           `json:"scanFindings,omitzero"`
	AutomationGroups   []PluginAutomationGroupResp       `json:"automationGroups" binding:"required"`
	StandaloneRules    []PluginAutomationRuleSummaryResp `json:"standaloneRules" binding:"required"`
	Skills             []PluginSkillSummaryResp          `json:"skills" binding:"required"`
}

// PluginDocumentResp represents one declared or auto-recognized documentation file in a plugin package.
type PluginDocumentResp struct {
	Package     string `json:"package" binding:"required"`
	Path        string `json:"path" binding:"required"`
	Name        string `json:"name" binding:"required"`
	Description string `json:"description"`
	Content     string `json:"content"`
}

// PluginDocsResp returns all documentation files for one plugin package.
type PluginDocsResp struct {
	Name      string               `json:"name" binding:"required"`
	Documents []PluginDocumentResp `json:"documents" binding:"required"`
}

// PluginFileEntryResp describes one non-ignored file in a plugin directory.
type PluginFileEntryResp struct {
	Path        string `json:"path" binding:"required"`
	Size        int64  `json:"size" binding:"required"`
	Previewable bool   `json:"previewable" binding:"required"`
}

// PluginFilesResp returns either the non-ignored file list (when path is omitted)
// or a single file's UTF-8 content / previewable=false reason (when path is provided).
type PluginFilesResp struct {
	Name        string                `json:"name" binding:"required"`
	Files       []PluginFileEntryResp `json:"files,omitzero"`
	Path        string                `json:"path,omitempty"`
	Size        *int64                `json:"size,omitempty"`
	Previewable *bool                 `json:"previewable,omitempty"`
	Reason      string                `json:"reason,omitempty" enums:"too_large,binary"`
	Content     string                `json:"content,omitempty"`
}

// PluginSettingsResp exposes global plugin host preferences stored in settings["plugin.settings"].
type PluginSettingsResp struct {
	CheckUpdatesEnabled bool                `json:"checkUpdatesEnabled" binding:"required"`
	DefaultAutoUpdate   string              `json:"defaultAutoUpdate" binding:"required" enums:"manual,auto"`
	PinNewPagesDefault  bool                `json:"pinNewPagesDefault" binding:"required"`
	SidebarOrder        []string            `json:"sidebarOrder" binding:"required"`
	ReplacementOrder    map[string][]string `json:"replacementOrder" binding:"required"`
}

// PluginPreferencesReq updates per-plugin host preferences.
type PluginPreferencesReq struct {
	AutoUpdatePolicy   *string `json:"autoUpdatePolicy,omitempty" enums:",manual,auto"`
	VisibilityOverride *string `json:"visibilityOverride,omitempty" enums:",admin,workspace"`
}

func pluginSettingsResp(v model.PluginSettings) PluginSettingsResp {
	sidebar := v.SidebarOrder
	if sidebar == nil {
		sidebar = []string{}
	}
	repl := v.ReplacementOrder
	if repl == nil {
		repl = map[string][]string{}
	}
	return PluginSettingsResp{
		CheckUpdatesEnabled: v.EffectiveCheckUpdatesEnabled(),
		DefaultAutoUpdate:   v.EffectiveDefaultAutoUpdate(),
		PinNewPagesDefault:  v.EffectivePinNewPagesDefault(),
		SidebarOrder:        sidebar,
		ReplacementOrder:    repl,
	}
}

func pluginAutomationRuleSummaryResp(r model.PluginAutomationRuleSummary) PluginAutomationRuleSummaryResp {
	return PluginAutomationRuleSummaryResp{
		ID:                            string(r.ID),
		Key:                           r.Key,
		Name:                          r.Name,
		BotID:                         string(r.BotID),
		Trigger:                       r.Trigger,
		Cron:                          r.Cron,
		EverySeconds:                  r.EverySeconds,
		Events:                        r.Events,
		ActionKind:                    r.ActionKind,
		ActionScript:                  r.ActionScript,
		ActionTool:                    r.ActionTool,
		PermissionMode:                r.PermissionMode,
		Enabled:                       r.Enabled,
		Suspended:                     r.Suspended,
		InCurrentManifest:             r.InCurrentManifest,
		ScheduleError:                 r.ScheduleError,
		EventSourceUnavailableReason:  r.EventSourceUnavailableReason,
		EventSourceUnavailablePartial: r.EventSourceUnavailablePartial,
	}
}

// handleGetPluginDetail returns rich detail for a single plugin package.
//
//	@Summary		Get plugin detail
//	@Description	Administrator only. Returns plugin metadata, capabilities, hooks (with runtime metrics), automation groups (Bot + rules + detach readiness indicators), standalone rules, skills (with plugin reference counts), and loadError/dirMissing/hasGit diagnostics.
//	@ID				getPluginDetail
//	@Tags			Tool
//	@Param			name	path	string	true	"Package name"	maxlength(64)
//	@Produce		json
//	@Success		200	{object}	SuccessResp[PluginDetailResp]
//	@Failure		400	{object}	basehttp.Response	"Invalid package name"
//	@Failure		401	{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403	{object}	basehttp.Response	"Administrator access required"
//	@Failure		404	{object}	basehttp.Response	"Plugin not found"
//	@Failure		503	{object}	basehttp.Response	"Plugin service unavailable"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/plugins/{name} [get]
func (s *Service) handleGetPluginDetail(c *gin.Context) {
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
	detail, err := s.plugins.GetPluginDetail(ctx, name)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	groups := make([]PluginAutomationGroupResp, 0, len(detail.AutomationGroups))
	for _, g := range detail.AutomationGroups {
		rules := make([]PluginAutomationRuleSummaryResp, 0, len(g.Rules))
		for _, r := range g.Rules {
			rules = append(rules, pluginAutomationRuleSummaryResp(r))
		}
		groups = append(groups, PluginAutomationGroupResp{
			Bot:                      botResp(g.Bot, int64(g.TotalRuleCount)),
			Rules:                    rules,
			EnabledRuleCount:         g.EnabledRuleCount,
			TotalRuleCount:           g.TotalRuleCount,
			HasScriptRules:           g.HasScriptRules,
			InCurrentManifest:        g.InCurrentManifest,
			ReferencingUserRuleCount: g.ReferencingUserRuleCount,
			ReferencingChatCount:     g.ReferencingChatCount,
		})
	}
	standalone := make([]PluginAutomationRuleSummaryResp, 0, len(detail.StandaloneRules))
	for _, r := range detail.StandaloneRules {
		standalone = append(standalone, pluginAutomationRuleSummaryResp(r))
	}
	skills := make([]PluginSkillSummaryResp, 0, len(detail.Skills))
	for _, sk := range detail.Skills {
		skills = append(skills, PluginSkillSummaryResp{
			ID:                   string(sk.ID),
			Name:                 sk.Name,
			Description:          sk.Description,
			File:                 sk.File,
			Disabled:             sk.Disabled,
			PluginReferenceCount: sk.PluginReferenceCount,
		})
	}
	var scanFindings []PluginScanFindingResp
	if detail.ScanFindings != nil {
		scanFindings = make([]PluginScanFindingResp, 0, len(detail.ScanFindings))
		for _, f := range detail.ScanFindings {
			scanFindings = append(scanFindings, PluginScanFindingResp{
				Severity: f.Severity,
				Category: f.Category,
				File:     f.File,
				Line:     f.Line,
				Snippet:  f.Snippet,
				Message:  f.Message,
			})
		}
	}
	summary := pluginSummaryToResp(detail.Summary)
	basehttp.Success(c, PluginDetailResp{
		Name:               summary.Name,
		Title:              summary.Title,
		Titles:             summary.Titles,
		Icon:               summary.Icon,
		Author:             summary.Author,
		Homepage:           summary.Homepage,
		Repository:         summary.Repository,
		License:            summary.License,
		Keywords:           summary.Keywords,
		Engines:            summary.Engines,
		Epoch:              summary.Epoch,
		Digest:             summary.Digest,
		Description:        summary.Description,
		Descriptions:       summary.Descriptions,
		Version:            summary.Version,
		Permissions:        summary.Permissions,
		RiskLevel:          summary.RiskLevel,
		Visibility:         summary.Visibility,
		VisibilityOverride: summary.VisibilityOverride,
		AutoUpdatePolicy:   summary.AutoUpdatePolicy,
		Origin:             summary.Origin,
		DevDirectory:       summary.DevDirectory,
		Enabled:            summary.Enabled,
		ApprovalRequired:   summary.ApprovalRequired,
		ApprovedBy:         summary.ApprovedBy,
		NeedsConfig:        summary.NeedsConfig,
		Builtin:            summary.Builtin,
		Configurable:       summary.Configurable,
		Capabilities:       summary.Capabilities,
		Documents:          summary.Documents,
		UI:                 summary.UI,
		Tables:             summary.Tables,
		TemplateBindings:   summary.TemplateBindings,
		Source:             summary.Source,
		Update:             summary.Update,
		ForkedFrom:         summary.ForkedFrom,
		PinnedPages:        summary.PinnedPages,
		AcceptedMounts:     summary.AcceptedMounts,
		CanUndo:            summary.CanUndo,
		ViewError:          summary.ViewError,
		LoadError:          summary.LoadError,
		DirMissing:         summary.DirMissing,
		HasGit:             summary.HasGit,
		InUse:              summary.InUse,
		Tools:              summary.Tools,
		Hooks:              summary.Hooks,
		ScanFindings:       scanFindings,
		AutomationGroups:   groups,
		StandaloneRules:    standalone,
		Skills:             skills,
	})
}

// handleGetPluginDocs returns declared and auto-recognized documentation files for a plugin package.
//
//	@Summary		Get plugin documentation
//	@Description	Administrator only. Returns declared docs plus auto-recognized root README.md, README.<locale>.md, and CHANGELOG.md for the named plugin package.
//	@ID				getPluginDocs
//	@Tags			Tool
//	@Param			name	path	string	true	"Package name"	maxlength(64)
//	@Produce		json
//	@Success		200	{object}	SuccessResp[PluginDocsResp]
//	@Failure		400	{object}	basehttp.Response	"Invalid package name"
//	@Failure		401	{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403	{object}	basehttp.Response	"Administrator access required"
//	@Failure		404	{object}	basehttp.Response	"Plugin not found"
//	@Failure		503	{object}	basehttp.Response	"Plugin service unavailable"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/plugins/{name}/docs [get]
func (s *Service) handleGetPluginDocs(c *gin.Context) {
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
	docs, err := s.plugins.DisplayDocuments(ctx, name)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	items := make([]PluginDocumentResp, 0, len(docs))
	for _, d := range docs {
		items = append(items, PluginDocumentResp{
			Package:     d.Package,
			Path:        d.Path,
			Name:        d.Name,
			Description: d.Description,
			Content:     d.Content,
		})
	}
	basehttp.Success(c, PluginDocsResp{Name: name, Documents: items})
}

// handleGetPluginFiles lists non-ignored files or reads one source file (<=256 KiB UTF-8) for administrator review.
//
//	@Summary		List or inspect plugin files
//	@Description	Administrator only. Works even when the plugin is disabled, pending approval, or has a loadError. Without path query parameter returns the non-ignored file list; with path returns UTF-8 source up to 256 KiB or previewable=false with reason (too_large or binary).
//	@ID				getPluginFiles
//	@Tags			Tool
//	@Param			name	path	string	true	"Package name"	maxlength(64)
//	@Param			path	query	string	false	"Relative file path inside the plugin directory"
//	@Produce		json
//	@Success		200	{object}	SuccessResp[PluginFilesResp]
//	@Failure		400	{object}	basehttp.Response	"Invalid package name or path"
//	@Failure		401	{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403	{object}	basehttp.Response	"Administrator access required"
//	@Failure		404	{object}	basehttp.Response	"Plugin or file not found"
//	@Failure		503	{object}	basehttp.Response	"Plugin service unavailable"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/plugins/{name}/files [get]
func (s *Service) handleGetPluginFiles(c *gin.Context) {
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
	relPath := strings.TrimSpace(c.Query("path"))
	if relPath == "" {
		list, err := s.plugins.ListPluginFiles(ctx, name)
		if err != nil {
			basehttp.Fail(c, err)
			return
		}
		files := make([]PluginFileEntryResp, 0, len(list.Files))
		for _, f := range list.Files {
			files = append(files, PluginFileEntryResp{
				Path:        f.Path,
				Size:        f.Size,
				Previewable: f.Previewable,
			})
		}
		basehttp.Success(c, PluginFilesResp{Name: list.Name, Files: files})
		return
	}
	content, err := s.plugins.ReadPluginFile(ctx, name, relPath)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	size := content.Size
	previewable := content.Previewable
	basehttp.Success(c, PluginFilesResp{
		Name:        content.Name,
		Path:        content.Path,
		Size:        &size,
		Previewable: &previewable,
		Reason:      content.Reason,
		Content:     content.Content,
	})
}

// handleGetPluginSettings returns global plugin host settings.
//
//	@Summary		Get global plugin settings
//	@Description	Administrator only. Returns global plugin host preferences stored in settings["plugin.settings"].
//	@ID				getPluginSettings
//	@Tags			Tool
//	@Produce		json
//	@Success		200	{object}	SuccessResp[PluginSettingsResp]
//	@Failure		401	{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403	{object}	basehttp.Response	"Administrator access required"
//	@Failure		503	{object}	basehttp.Response	"Plugin service unavailable"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/plugin-settings [get]
func (s *Service) handleGetPluginSettings(c *gin.Context) {
	if s.plugins == nil {
		basehttp.Fail(c, errors.ErrUnavailable)
		return
	}
	ctx, ok := s.catalogContext(c)
	if !ok {
		return
	}
	settings, err := s.plugins.GetPluginSettings(ctx)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, pluginSettingsResp(settings))
}

// handlePatchPluginSettings updates global plugin host settings.
//
//	@Summary		Patch global plugin settings
//	@Description	Administrator host UI only. Partially updates settings["plugin.settings"]. replacementOrder merges per-key; setting a key to ["native"] explicitly selects the native Morning page, while null removes the key to restore default ordering. Cookie writes require same origin.
//	@ID				patchPluginSettings
//	@Tags			Tool
//	@Accept			json
//	@Produce		json
//	@Param			request	body		object	true	"Partial plugin settings JSON object"
//	@Success		200		{object}	SuccessResp[PluginSettingsResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid settings patch"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administrator access required"
//	@Failure		503		{object}	basehttp.Response	"Plugin service unavailable"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/plugin-settings [patch]
func (s *Service) handlePatchPluginSettings(c *gin.Context) {
	if s.plugins == nil {
		basehttp.Fail(c, errors.ErrUnavailable)
		return
	}
	ctx, ok := s.catalogContext(c)
	if !ok {
		return
	}
	var raw jsontext.Value
	if !readJSON(c, &raw) {
		return
	}
	settings, err := s.plugins.PatchPluginSettings(ctx, raw)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, pluginSettingsResp(settings))
}

// handleUpdatePluginPreferences updates per-plugin host preferences.
//
//	@Summary		Update plugin preferences
//	@Description	Administrator host UI only. Updates autoUpdatePolicy and visibilityOverride (can only tighten visibility from workspace to admin, never widen). Cookie writes require same origin.
//	@ID				updatePluginPreferences
//	@Tags			Tool
//	@Param			name	path	string					true	"Package name"	maxlength(64)
//	@Param			request	body	PluginPreferencesReq	true	"Per-plugin preference overrides"
//	@Accept			json
//	@Produce		json
//	@Success		200	{object}	SuccessResp[PluginResp]
//	@Failure		400	{object}	basehttp.Response	"Invalid package name or preference value"
//	@Failure		401	{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403	{object}	basehttp.Response	"Administrator access required"
//	@Failure		404	{object}	basehttp.Response	"Plugin not found"
//	@Failure		503	{object}	basehttp.Response	"Plugin service unavailable"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/plugins/{name}/preferences [put]
func (s *Service) handleUpdatePluginPreferences(c *gin.Context) {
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
	var req PluginPreferencesReq
	if !readJSON(c, &req) {
		return
	}
	summary, err := s.plugins.UpdatePluginPreferences(ctx, name, model.PluginPreferencesInput{
		AutoUpdatePolicy:   req.AutoUpdatePolicy,
		VisibilityOverride: req.VisibilityOverride,
	})
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, pluginSummaryToResp(summary))
}
