package http

import (
	"context"
	"encoding/json/jsontext"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	basehttp "github.com/vibeidle/morning/internal/base/http"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/plugin/scan"
	"github.com/vibeidle/morning/pkg/errors"
)

const pluginSourceOperationTimeout = 2 * time.Minute

func setPluginSourceWriteDeadline(c *gin.Context) {
	_ = http.NewResponseController(c.Writer).SetWriteDeadline(time.Now().Add(pluginSourceOperationTimeout + 5*time.Second))
}

type PluginSourceResp struct {
	Spec        string    `json:"spec" binding:"required"`
	Revision    string    `json:"revision" binding:"required"`
	Integrity   string    `json:"integrity,omitempty"`
	InstalledAt time.Time `json:"installedAt" binding:"required"`
}

type PluginUpdateResp struct {
	State            string `json:"state" binding:"required" enums:"pinned,unchecked,current,available,error"`
	Current          string `json:"current" binding:"required"`
	Revision         string `json:"revision,omitempty"`
	CandidateDigest  string `json:"candidateDigest,omitempty"`
	ApprovalRequired bool   `json:"approvalRequired,omitempty"`
	DirectArchive    bool   `json:"directArchive,omitempty"`
	Message          string `json:"message,omitempty"`
}

type PluginInstallSourceReq struct {
	Source         string `json:"source" binding:"required"`
	Mode           string `json:"mode,omitempty" enums:"install,dev"`
	Overwrite      bool   `json:"overwrite,omitempty"`
	ApprovedDigest string `json:"approvedDigest,omitempty"`
}

// PluginInstallConflictResp describes an existing database registration or occupied disk path colliding with a candidate package.
type PluginInstallConflictResp struct {
	Kind               string `json:"kind" binding:"required" enums:"registered,disk_conflict"`
	ExistingOrigin     string `json:"existingOrigin,omitempty" enums:"local,installed,dev,builtin"`
	ExistingVersion    string `json:"existingVersion,omitempty"`
	ExistingPath       string `json:"existingPath,omitempty"`
	ExistingSourceSpec string `json:"existingSourceSpec,omitempty"`
	SameSource         bool   `json:"sameSource,omitempty"`
	HasGit             bool   `json:"hasGit,omitempty"`
	IsSymlink          bool   `json:"isSymlink,omitempty"`
	ExistingError      string `json:"existingError,omitempty"`
	OverwriteBlocked   bool   `json:"overwriteBlocked,omitempty"`
}

// PluginValidateReq validates a plugin source or inline bundle without installing it.
type PluginValidateReq struct {
	// Source is a public GitHub or npm source or an absolute server directory; mutually exclusive with bundle.
	Source string `json:"source,omitempty"`
	// Bundle is an inline plugin bundle object containing manifest and base64-encoded files; mutually exclusive with source.
	Bundle jsontext.Value `json:"bundle,omitempty" swaggertype:"object"`
	// PluginName optionally identifies the installed plugin being updated so multi-plugin evolution and release fallback constraints apply.
	PluginName string `json:"pluginName,omitempty"`
}

// PluginResolveSourceReq resolves a plugin source into either a single validated plugin preview or a multi-plugin collection preview.
type PluginResolveSourceReq struct {
	// Source is an HTTP(S), GitHub, npm, or absolute server directory plugin source.
	Source string `json:"source" binding:"required"`
	// PluginName optionally identifies an installed plugin name for disambiguation and update constraints.
	PluginName string `json:"pluginName,omitempty"`
}

// PluginPreviewHookResp describes a hook declared in a validated plugin package.
type PluginPreviewHookResp struct {
	// Point is the hook point name.
	Point string `json:"point" binding:"required" enums:"agent.prepare,tool.before,tool.after,message.before_send"`
	// Order controls sequential hook execution order.
	Order int `json:"order,omitempty"`
	// OnError is the explicit failure policy on before hooks.
	OnError string `json:"onError,omitempty" enums:"allow,deny"`
}

// PluginPreviewPageResp describes a standalone page declared in a validated plugin package.
type PluginPreviewPageResp struct {
	// ID is the page identifier within the package.
	ID string `json:"id" binding:"required"`
	// Title is the default page title.
	Title string `json:"title" binding:"required"`
	// Replaces is the optional host index route replaced by this page.
	Replaces string `json:"replaces,omitempty"`
}

// PluginPreviewPanelResp describes an embedded panel declared in a validated plugin package.
type PluginPreviewPanelResp struct {
	// ID is the panel identifier within the package.
	ID string `json:"id" binding:"required"`
	// Slot is the host slot where this panel mounts.
	Slot string `json:"slot" binding:"required" enums:"channel.aside,entity.detail,table.view,dashboard.widget,record.detail"`
	// Title is the default panel title.
	Title string `json:"title" binding:"required"`
	// ChannelTypes optionally restricts which Channel types display this panel.
	ChannelTypes []string `json:"channelTypes,omitempty"`
}

// PluginPreviewActionResp describes a host action declared in a validated plugin package.
type PluginPreviewActionResp struct {
	// ID is the action identifier within the package.
	ID string `json:"id" binding:"required"`
	// Placement is the host placement where this action appears.
	Placement string `json:"placement" binding:"required" enums:"channel.header,session.menu,message.menu,table.toolbar,row.menu,record.header"`
	// Title is the default action label.
	Title string `json:"title" binding:"required"`
	// ChannelTypes optionally restricts which Channel types display this action.
	ChannelTypes []string `json:"channelTypes,omitempty"`
	// Open is the target page or panel ID opened by this action (mutually exclusive with run).
	Open string `json:"open,omitempty"`
	// Run is the ui.server handler name invoked by this action (mutually exclusive with open).
	Run string `json:"run,omitempty"`
}

// PluginPreviewToolResp describes a tool declared in a validated plugin package.
type PluginPreviewToolResp struct {
	// Name is the manifest-local tool name.
	Name string `json:"name" binding:"required"`
	// ReadOnly reports whether the tool is declared read-only.
	ReadOnly bool `json:"readOnly"`
	// AgentVisible reports whether the tool is visible to Agent search/call.
	AgentVisible bool `json:"agentVisible"`
}

// PluginPreviewSourceResp describes the resolved source revision and integrity for a validated source.
type PluginPreviewSourceResp struct {
	// Spec is the original source specification string.
	Spec string `json:"spec" binding:"required"`
	// Revision is the resolved release tag, commit SHA, npm version, or directory digest.
	Revision string `json:"revision" binding:"required"`
	// Integrity is the archive SRI integrity digest when applicable.
	Integrity string `json:"integrity,omitempty"`
	// Subdir is the user-specified GitHub package subdirectory when applicable (including slash-branch tree URLs).
	Subdir string `json:"subdir,omitempty"`
	// DiscoveredSubdir is the automatically discovered subdirectory for a bare GitHub repository when applicable.
	DiscoveredSubdir string `json:"discoveredSubdir,omitempty"`
	// ResolvedFrom indicates whether a GitHub release came from a prebuilt release asset, source archive, or rate-limited source fallback.
	ResolvedFrom string `json:"resolvedFrom,omitempty" enums:"release_asset,source_archive,source_archive_fallback"`
}

// PluginScanFindingLocationResp represents one file/line occurrence of an aggregated security scan finding.
type PluginScanFindingLocationResp struct {
	// File is the package-relative path of the occurrence.
	File string `json:"file" binding:"required"`
	// Line is the 1-indexed line number when applicable.
	Line int `json:"line,omitempty"`
	// Snippet is a bounded excerpt of the matched line.
	Snippet string `json:"snippet,omitempty"`
}

// PluginScanFindingResp represents one deterministic static security scan finding.
type PluginScanFindingResp struct {
	// Severity is warn or note.
	Severity string `json:"severity" binding:"required" enums:"warn,note"`
	// Category classifies the static finding type.
	Category string `json:"category" binding:"required"`
	// File is the package-relative path of the first occurrence.
	File string `json:"file" binding:"required"`
	// Line is the 1-indexed line number of the first occurrence when applicable.
	Line int `json:"line,omitempty"`
	// Snippet is a bounded excerpt of the first matched line.
	Snippet string `json:"snippet,omitempty"`
	// Message describes the finding.
	Message string `json:"message" binding:"required"`
	// Count is the total deduplicated occurrence count for this finding.
	Count int `json:"count,omitempty"`
	// Target is the normalized aggregation key (for example an external hostname or binary path).
	Target string `json:"target,omitempty"`
	// Locations lists sorted, deduplicated file/line occurrences.
	Locations []PluginScanFindingLocationResp `json:"locations,omitempty"`
}

func pluginScanFindingsResp(src []scan.Finding) []PluginScanFindingResp {
	if src == nil {
		return nil
	}
	out := make([]PluginScanFindingResp, 0, len(src))
	for _, f := range src {
		var locs []PluginScanFindingLocationResp
		if len(f.Locations) > 0 {
			locs = make([]PluginScanFindingLocationResp, 0, len(f.Locations))
			for _, loc := range f.Locations {
				locs = append(locs, PluginScanFindingLocationResp{
					File:    loc.File,
					Line:    loc.Line,
					Snippet: loc.Snippet,
				})
			}
		}
		out = append(out, PluginScanFindingResp{
			Severity:  f.Severity,
			Category:  f.Category,
			File:      f.File,
			Line:      f.Line,
			Snippet:   f.Snippet,
			Message:   f.Message,
			Count:     f.Count,
			Target:    f.Target,
			Locations: locs,
		})
	}
	return out
}

// PluginPreviewResp describes the validated metadata and declared capabilities of a plugin package prior to installation.
type PluginPreviewResp struct {
	// Name is the package's semantic name.
	Name string `json:"name" binding:"required"`
	// Version is the declared manifest version (may be empty for local plugins).
	Version string `json:"version"`
	// Title is the optional human-readable plugin display title.
	Title string `json:"title,omitempty"`
	// Titles maps locale tags to localized display titles.
	Titles map[string]string `json:"titles,omitempty"`
	// Digest is the SHA-256 package bundle digest used to pin host approvals.
	Digest string `json:"digest,omitempty"`
	// Engines declares minimum compatible Morning host version constraints.
	Engines *PluginEnginesResp `json:"engines,omitempty"`
	// Permissions lists declared atomic permission keys in sorted order.
	Permissions []string `json:"permissions,omitempty"`
	// RiskLevel is the derived read-only risk tier.
	RiskLevel string `json:"riskLevel,omitempty" enums:"declarative,sandboxed,standard,elevated"`
	// Visibility is the effective visibility tier.
	Visibility string `json:"visibility,omitempty" enums:"admin,workspace"`
	// Description is the package's public description.
	Description string `json:"description" binding:"required"`
	// Descriptions maps locale tags to localized package descriptions.
	Descriptions map[string]string `json:"descriptions,omitempty"`
	// Icon is the optional plugin icon declared in plugin.json.
	Icon *PluginIconResp `json:"icon,omitempty"`
	// Readme contains the candidate package's root README.md text when available.
	Readme string `json:"readme,omitempty"`
	// Readmes maps locale tags to localized root README.<locale>.md contents when available.
	Readmes map[string]string `json:"readmes,omitempty"`
	// Changelog contains the candidate package's CHANGELOG.md or release notes text when available.
	Changelog string `json:"changelog,omitempty"`
	// AvailableVersions lists available versions from a tracked multi-version remote source when applicable.
	AvailableVersions []PluginVersionEntryResp `json:"availableVersions,omitempty"`
	// Channels maps release channel names (such as latest or beta) to version strings when applicable.
	Channels map[string]string `json:"channels,omitempty"`
	// Capabilities lists derived manifest capabilities in sorted order.
	Capabilities []string `json:"capabilities,omitempty"`
	// ApprovedCapabilities contains the full deterministic capability inventory that host approval pins.
	ApprovedCapabilities *PluginApprovedCapabilitiesResp `json:"approvedCapabilities,omitempty"`
	// ExecWarning is present when exec permission is declared.
	ExecWarning string `json:"execWarning,omitempty"`
	// Hooks lists declared Agent and outbound message hooks.
	Hooks []PluginPreviewHookResp `json:"hooks,omitempty"`
	// Skills lists declared plugin skill IDs.
	Skills []string `json:"skills,omitempty"`
	// Bots lists declared plugin bot keys.
	Bots []string `json:"bots,omitempty"`
	// Rules lists declared plugin automation rule keys.
	Rules []string `json:"rules,omitempty"`
	// Pages lists declared standalone UI pages and any host routes they replace.
	Pages []PluginPreviewPageResp `json:"pages,omitempty"`
	// Panels lists declared embedded UI panels.
	Panels []PluginPreviewPanelResp `json:"panels,omitempty"`
	// Actions lists declared host UI actions.
	Actions []PluginPreviewActionResp `json:"actions,omitempty"`
	// Tools lists declared tools.
	Tools []PluginPreviewToolResp `json:"tools,omitempty"`
	// Templates lists declared workspace table template files.
	Templates []string `json:"templates,omitempty"`
	// Source contains resolved source metadata when validated from a source specifier.
	Source *PluginPreviewSourceResp `json:"source,omitempty"`
	// UIDigest is the whole-package SHA-256 UI snapshot digest when views are declared.
	UIDigest string `json:"uiDigest,omitempty"`
	// IgnoredFileCount reports how many ignored files or directories (.git, node_modules, etc.) were skipped.
	IgnoredFileCount int `json:"ignoredFileCount,omitempty"`
	// Domains lists sorted external network hostnames detected by static scanning.
	Domains []string `json:"domains,omitempty"`
	// Findings lists deterministic static security scan findings across non-ignored files.
	Findings []PluginScanFindingResp `json:"findings,omitempty"`
	// Conflict describes an existing registered plugin with the same name.
	Conflict *PluginInstallConflictResp `json:"conflict,omitempty"`
}

// PluginCollectionItemPreviewResp summarizes one discovered plugin inside a multi-plugin collection repository.
type PluginCollectionItemPreviewResp struct {
	Subdir        string             `json:"subdir" binding:"required"`
	Spec          string             `json:"spec" binding:"required"`
	Name          string             `json:"name,omitempty"`
	Version       string             `json:"version,omitempty"`
	Title         string             `json:"title,omitempty"`
	Titles        map[string]string  `json:"titles,omitempty"`
	Description   string             `json:"description,omitempty"`
	Descriptions  map[string]string  `json:"descriptions,omitempty"`
	Icon          *PluginIconResp    `json:"icon,omitempty"`
	Permissions   []string           `json:"permissions,omitempty"`
	RiskLevel     string             `json:"riskLevel,omitempty" enums:"declarative,sandboxed,standard,elevated"`
	Capabilities  []string           `json:"capabilities,omitempty"`
	Engines       *PluginEnginesResp `json:"engines,omitempty"`
	DuplicateName bool               `json:"duplicateName,omitempty"`
	InvalidError  string             `json:"invalidError,omitempty"`
}

// PluginCollectionPreviewResp summarizes a multi-plugin repository discovered from a remote source.
type PluginCollectionPreviewResp struct {
	Source    PluginPreviewSourceResp           `json:"source" binding:"required"`
	Items     []PluginCollectionItemPreviewResp `json:"items" binding:"required"`
	Truncated bool                              `json:"truncated,omitempty"`
}

// PluginResolveSourceResp returns either a single plugin preview or a multi-plugin collection preview.
type PluginResolveSourceResp struct {
	Kind       string                       `json:"kind" binding:"required" enums:"plugin,collection"`
	Plugin     *PluginPreviewResp           `json:"plugin,omitempty"`
	Collection *PluginCollectionPreviewResp `json:"collection,omitempty"`
}

func pluginApprovedCapabilitiesResp(v model.PluginApprovedCapabilities) PluginApprovedCapabilitiesResp {
	caps := PluginApprovedCapabilitiesResp{
		Permissions:      v.Permissions,
		ExecBundleDigest: v.ExecBundleDigest,
		Visibility:       v.Visibility,
		Hooks:            v.Hooks,
		Skills:           v.Skills,
		Bots:             v.Bots,
		Replaces:         v.Replaces,
		Domains:          v.Domains,
	}
	for _, m := range v.Mounts {
		caps.Mounts = append(caps.Mounts, PluginApprovedMountResp{
			Kind:         m.Kind,
			ID:           m.ID,
			Slot:         m.Slot,
			Placement:    m.Placement,
			ChannelTypes: m.ChannelTypes,
		})
	}
	for _, t := range v.Tools {
		caps.Tools = append(caps.Tools, PluginApprovedToolResp{
			Name:         t.Name,
			ReadOnly:     t.ReadOnly,
			AgentVisible: t.AgentVisible,
		})
	}
	for _, h := range v.ServerHandlers {
		caps.ServerHandlers = append(caps.ServerHandlers, PluginApprovedServerHandlerResp{
			Name:           h.Name,
			ReadOnly:       h.ReadOnly,
			ViewerCallable: h.ViewerCallable,
		})
	}
	for _, r := range v.Rules {
		caps.Rules = append(caps.Rules, PluginApprovedRuleResp{
			Key:            r.Key,
			Trigger:        r.Trigger,
			ActionKind:     r.ActionKind,
			PermissionMode: r.PermissionMode,
		})
	}
	return caps
}

func pluginPreviewResp(v model.PluginPreview) PluginPreviewResp {
	resp := PluginPreviewResp{
		Name:             v.Name,
		Version:          v.Version,
		Title:            v.Title,
		Titles:           v.Titles,
		Digest:           v.Digest,
		Permissions:      v.Permissions,
		RiskLevel:        v.RiskLevel,
		Visibility:       v.Visibility,
		Description:      v.Description,
		Descriptions:     v.Descriptions,
		Icon:             pluginIconResp(v.Icon),
		Readme:           v.Readme,
		Readmes:          v.Readmes,
		Changelog:        v.Changelog,
		Channels:         v.Channels,
		Capabilities:     v.Capabilities,
		ExecWarning:      v.ExecWarning,
		Skills:           v.Skills,
		Bots:             v.Bots,
		Rules:            v.Rules,
		Templates:        v.Templates,
		UIDigest:         v.UIDigest,
		IgnoredFileCount: v.IgnoredFileCount,
		Domains:          v.Domains,
	}
	if v.Engines != nil && strings.TrimSpace(v.Engines.Morning) != "" {
		resp.Engines = &PluginEnginesResp{Morning: strings.TrimSpace(v.Engines.Morning)}
	}
	for _, ver := range v.AvailableVersions {
		item := PluginVersionEntryResp{
			Version:     ver.Version,
			PublishedAt: ver.PublishedAt,
			Changelog:   ver.Changelog,
			Channels:    ver.Channels,
			Current:     ver.Current,
		}
		if ver.Engines != nil && strings.TrimSpace(ver.Engines.Morning) != "" {
			item.Engines = &PluginEnginesResp{Morning: strings.TrimSpace(ver.Engines.Morning)}
		}
		resp.AvailableVersions = append(resp.AvailableVersions, item)
	}
	if v.ApprovedCapabilities != nil {
		caps := pluginApprovedCapabilitiesResp(*v.ApprovedCapabilities)
		resp.ApprovedCapabilities = &caps
	}
	if v.Conflict != nil {
		resp.Conflict = &PluginInstallConflictResp{
			Kind:               v.Conflict.Kind,
			ExistingOrigin:     v.Conflict.ExistingOrigin,
			ExistingVersion:    v.Conflict.ExistingVersion,
			ExistingPath:       v.Conflict.ExistingPath,
			ExistingSourceSpec: v.Conflict.ExistingSourceSpec,
			SameSource:         v.Conflict.SameSource,
			HasGit:             v.Conflict.HasGit,
			IsSymlink:          v.Conflict.IsSymlink,
			ExistingError:      v.Conflict.ExistingError,
			OverwriteBlocked:   v.Conflict.OverwriteBlocked,
		}
	}
	if v.Source != nil {
		resp.Source = &PluginPreviewSourceResp{
			Spec:             v.Source.Spec,
			Revision:         v.Source.Revision,
			Integrity:        v.Source.Integrity,
			Subdir:           v.Source.Subdir,
			DiscoveredSubdir: v.Source.DiscoveredSubdir,
			ResolvedFrom:     v.Source.ResolvedFrom,
		}
	}
	for _, h := range v.Hooks {
		resp.Hooks = append(resp.Hooks, PluginPreviewHookResp{Point: h.Point, Order: h.Order, OnError: h.OnError})
	}
	for _, p := range v.Pages {
		resp.Pages = append(resp.Pages, PluginPreviewPageResp{ID: p.ID, Title: p.Title, Replaces: p.Replaces})
	}
	for _, p := range v.Panels {
		resp.Panels = append(resp.Panels, PluginPreviewPanelResp{ID: p.ID, Slot: p.Slot, Title: p.Title, ChannelTypes: p.ChannelTypes})
	}
	for _, a := range v.Actions {
		resp.Actions = append(resp.Actions, PluginPreviewActionResp{ID: a.ID, Placement: a.Placement, Title: a.Title, ChannelTypes: a.ChannelTypes, Open: a.Open, Run: a.Run})
	}
	for _, t := range v.Tools {
		resp.Tools = append(resp.Tools, PluginPreviewToolResp{Name: t.Name, ReadOnly: t.ReadOnly, AgentVisible: t.AgentVisible})
	}
	resp.Findings = pluginScanFindingsResp(v.Findings)
	return resp
}

// handleValidatePlugin validates a plugin source or inline bundle and returns its capability preview without installing.
//
//	@Summary		Validate and preview a plugin package
//	@Description	Administrator only. Resolve and validate a public GitHub or npm source, an absolute server directory, or an inline plugin bundle without mutating the database or filesystem. Returns manifest metadata, derived capability badges, and declared hooks, pages, panels, actions, functions, and templates so administrators can inspect capabilities before installing. Cookie requests require same origin.
//	@ID				validatePlugin
//	@Tags			Tool
//	@Accept			json
//	@Produce		json
//	@Param			request	body		PluginValidateReq	true	"Plugin source or inline bundle"
//	@Success		200		{object}	SuccessResp[PluginPreviewResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid source, bundle, or manifest"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administrator access required"
//	@Failure		503		{object}	basehttp.Response	"Plugin service or source unavailable"
//	@Failure		default	{object}	basehttp.Response	"Operation failed"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/plugins/validate [post]
func (s *Service) handleValidatePlugin(c *gin.Context) {
	if s.plugins == nil {
		basehttp.Fail(c, errors.ErrUnavailable)
		return
	}
	ctx, ok := s.catalogContext(c)
	if !ok {
		return
	}
	var req PluginValidateReq
	if !readJSON(c, &req) {
		return
	}
	hasSource := strings.TrimSpace(req.Source) != ""
	hasBundle := len(req.Bundle) > 0 && string(req.Bundle) != "null"
	if hasSource == hasBundle {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("Specify exactly one of source or bundle."))
		return
	}
	setPluginSourceWriteDeadline(c)
	ctx, cancel := context.WithTimeout(ctx, pluginSourceOperationTimeout)
	defer cancel()
	var preview model.PluginPreview
	var err error
	if hasSource {
		preview, err = s.plugins.PreviewSourceForPlugin(ctx, req.Source, req.PluginName)
	} else {
		preview, err = s.plugins.PreviewBundleJSON(ctx, req.Bundle)
	}
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, pluginPreviewResp(preview))
}

func pluginCollectionPreviewResp(v model.PluginCollectionPreview) PluginCollectionPreviewResp {
	items := make([]PluginCollectionItemPreviewResp, 0, len(v.Items))
	for _, item := range v.Items {
		var engines *PluginEnginesResp
		if item.Engines != nil && strings.TrimSpace(item.Engines.Morning) != "" {
			engines = &PluginEnginesResp{Morning: strings.TrimSpace(item.Engines.Morning)}
		}
		items = append(items, PluginCollectionItemPreviewResp{
			Subdir:        item.Subdir,
			Spec:          item.Spec,
			Name:          item.Name,
			Version:       item.Version,
			Title:         item.Title,
			Titles:        item.Titles,
			Description:   item.Description,
			Descriptions:  item.Descriptions,
			Icon:          pluginIconResp(item.Icon),
			Permissions:   item.Permissions,
			RiskLevel:     item.RiskLevel,
			Capabilities:  item.Capabilities,
			Engines:       engines,
			DuplicateName: item.DuplicateName,
			InvalidError:  item.InvalidError,
		})
	}
	return PluginCollectionPreviewResp{
		Source: PluginPreviewSourceResp{
			Spec:             v.Source.Spec,
			Revision:         v.Source.Revision,
			Integrity:        v.Source.Integrity,
			Subdir:           v.Source.Subdir,
			DiscoveredSubdir: v.Source.DiscoveredSubdir,
			ResolvedFrom:     v.Source.ResolvedFrom,
		},
		Items:     items,
		Truncated: v.Truncated,
	}
}

// handleResolvePluginSource resolves a plugin source into either a single validated plugin preview or a multi-plugin collection preview.
//
//	@Summary		Resolve a plugin source or collection repository
//	@Description	Administrator only. Resolve a remote or local plugin source without installing it. Returns kind="plugin" with a validated PluginPreviewResp for a single plugin, or kind="collection" with a PluginCollectionPreviewResp listing discovered plugins for multi-plugin repositories. Cookie requests require same origin.
//	@ID				resolvePluginSource
//	@Tags			Tool
//	@Accept			json
//	@Produce		json
//	@Param			request	body		PluginResolveSourceReq	true	"Plugin source"
//	@Success		200		{object}	SuccessResp[PluginResolveSourceResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid source or manifest"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administrator access required"
//	@Failure		503		{object}	basehttp.Response	"Plugin service or source unavailable"
//	@Failure		default	{object}	basehttp.Response	"Operation failed"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/plugins/resolve-source [post]
func (s *Service) handleResolvePluginSource(c *gin.Context) {
	if s.plugins == nil {
		basehttp.Fail(c, errors.ErrUnavailable)
		return
	}
	ctx, ok := s.catalogContext(c)
	if !ok {
		return
	}
	var req PluginResolveSourceReq
	if !readJSON(c, &req) {
		return
	}
	if strings.TrimSpace(req.Source) == "" {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("source is required"))
		return
	}
	setPluginSourceWriteDeadline(c)
	ctx, cancel := context.WithTimeout(ctx, pluginSourceOperationTimeout)
	defer cancel()
	resolved, err := s.plugins.ResolveSource(ctx, req.Source, req.PluginName)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	resp := PluginResolveSourceResp{Kind: resolved.Kind}
	if resolved.Plugin != nil {
		p := pluginPreviewResp(*resolved.Plugin)
		resp.Plugin = &p
	}
	if resolved.Collection != nil {
		col := pluginCollectionPreviewResp(*resolved.Collection)
		resp.Collection = &col
	}
	basehttp.Success(c, resp)
}

type PluginInstalledResp struct {
	Name string `json:"name" binding:"required"`
}

type PluginUpdatesResp struct {
	Items map[string]PluginUpdateResp `json:"items" binding:"required"`
}

type PluginApplyUpdatesReq struct {
	// Names selects source-installed packages to update, applied in order.
	Names []string `json:"names" binding:"required,min=1,dive,required,max=128"`
	// ApprovedDigests optionally pins administrator-reviewed candidate bundle digests for escalated updates.
	ApprovedDigests map[string]string `json:"approvedDigests,omitempty"`
}

type PluginAppliedResp struct {
	Updated bool `json:"updated" binding:"required"`
}

// handleInstallPluginSource installs a snapshot of a trusted source.
//
//	@Summary		Install a plugin from a source
//	@Description	Administrator only. Resolve a public GitHub or npm source or an absolute server directory, validate its package and publish it. Reinstall replaces code and preserves business data. Plugins run with full administrator authority. Cookie writes require same origin.
//	@ID				installPluginSource
//	@Tags			Tool
//	@Accept			json
//	@Produce		json
//	@Param			request	body		PluginInstallSourceReq	true	"Plugin source"
//	@Success		200		{object}	SuccessResp[PluginInstalledResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid source or package"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administrator access required"
//	@Failure		503		{object}	basehttp.Response	"Plugin service or source unavailable"
//	@Failure		default	{object}	basehttp.Response	"Operation failed"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/plugins/install [post]
func (s *Service) handleInstallPluginSource(c *gin.Context) {
	if s.plugins == nil {
		basehttp.Fail(c, errors.ErrUnavailable)
		return
	}
	ctx, ok := s.catalogContext(c)
	if !ok {
		return
	}
	var req PluginInstallSourceReq
	if !readJSON(c, &req) {
		return
	}
	setPluginSourceWriteDeadline(c)
	ctx, cancel := context.WithTimeout(ctx, pluginSourceOperationTimeout)
	defer cancel()
	manifest, err := s.plugins.InstallSourceWithOptions(ctx, req.Source, model.PluginInstallSourceOptions{
		Mode:           req.Mode,
		Overwrite:      req.Overwrite,
		ApprovedDigest: req.ApprovedDigest,
	})
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, PluginInstalledResp{Name: manifest.Name})
}

// handleCheckPluginUpdates checks sources without publishing code.
//
//	@Summary		Check for plugin updates
//	@Description	Administrator only. Check tracked sources and report their current and offered revisions by package name. Pinned sources are not fetched; source-less packages are not included. A failed check reports an error on the affected package. This operation never installs code. Cookie requests require same origin.
//	@ID				checkPluginUpdates
//	@Tags			Tool
//	@Produce		json
//	@Success		200		{object}	SuccessResp[PluginUpdatesResp]
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administrator access required"
//	@Failure		503		{object}	basehttp.Response	"Plugin service unavailable"
//	@Failure		default	{object}	basehttp.Response	"Operation failed"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/plugins/check-updates [post]
func (s *Service) handleCheckPluginUpdates(c *gin.Context) {
	if s.plugins == nil {
		basehttp.Fail(c, errors.ErrUnavailable)
		return
	}
	ctx, ok := s.catalogContext(c)
	if !ok {
		return
	}
	setPluginSourceWriteDeadline(c)
	ctx, cancel := context.WithTimeout(ctx, pluginSourceOperationTimeout)
	defer cancel()
	updates, err := s.plugins.CheckUpdates(ctx)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	items := make(map[string]PluginUpdateResp, len(updates))
	for name, update := range updates {
		items[name] = PluginUpdateResp(update)
	}
	basehttp.Success(c, PluginUpdatesResp{Items: items})
}

// handleApplyPluginUpdates reinstalls the selected packages from their tracked sources.
//
//	@Summary		Apply plugin updates
//	@Description	Administrator only. Submit the package names to update. Each tracked source is fetched again and must still provide the same package name; a package already at the offered revision is unchanged. Packages without a tracked source or with a pinned source return 400. Updates reinstall in the submitted order; earlier successes remain if a later update fails. Cookie writes require same origin.
//	@ID				applyPluginUpdates
//	@Tags			Tool
//	@Accept			json
//	@Produce		json
//	@Param			request	body		PluginApplyUpdatesReq	true	"Packages to update"
//	@Success		200		{object}	SuccessResp[PluginAppliedResp]
//	@Failure		400		{object}	basehttp.Response	"Missing selection, untracked or pinned source"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administrator access required"
//	@Failure		409		{object}	basehttp.Response	"Source now provides a different package"
//	@Failure		503		{object}	basehttp.Response	"Plugin service or source unavailable"
//	@Failure		default	{object}	basehttp.Response	"Operation failed"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/plugins/update [post]
func (s *Service) handleApplyPluginUpdates(c *gin.Context) {
	if s.plugins == nil {
		basehttp.Fail(c, errors.ErrUnavailable)
		return
	}
	ctx, ok := s.catalogContext(c)
	if !ok {
		return
	}
	var req PluginApplyUpdatesReq
	if !readJSON(c, &req) {
		return
	}
	setPluginSourceWriteDeadline(c)
	ctx, cancel := context.WithTimeout(ctx, pluginSourceOperationTimeout)
	defer cancel()
	if err := s.plugins.ApplyUpdatesWithApprovals(ctx, req.Names, req.ApprovedDigests); err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, PluginAppliedResp{Updated: true})
}

// PluginApproveReq confirms a plugin package's capabilities from the host UI.
type PluginApproveReq struct {
	// ExpectedDigest optionally pins the exact package digest reviewed by the administrator.
	ExpectedDigest string `json:"expectedDigest,omitempty"`
	// Enable controls whether the package is enabled after approval (defaults to true for installed packages, or preserves current state during source updates when omitted).
	Enable *bool `json:"enable,omitempty"`
	// ApplySourceUpdate resolves and publishes the reviewed candidate update from the plugin's tracked source.
	ApplySourceUpdate bool `json:"applySourceUpdate,omitempty"`
}

// PluginApprovedToolResp summarizes one approved tool signature.
type PluginApprovedToolResp struct {
	Name         string `json:"name" binding:"required"`
	ReadOnly     bool   `json:"readOnly"`
	AgentVisible bool   `json:"agentVisible"`
}

// PluginApprovedServerHandlerResp summarizes one approved ui.server handler signature.
type PluginApprovedServerHandlerResp struct {
	Name           string `json:"name" binding:"required"`
	ReadOnly       bool   `json:"readOnly"`
	ViewerCallable bool   `json:"viewerCallable,omitempty"`
}

// PluginApprovedRuleResp summarizes one approved automation rule signature.
type PluginApprovedRuleResp struct {
	Key            string `json:"key" binding:"required"`
	Trigger        string `json:"trigger" binding:"required"`
	ActionKind     string `json:"actionKind" binding:"required"`
	PermissionMode string `json:"permissionMode,omitempty"`
}

// PluginApprovedMountResp summarizes one approved panel or action mount.
type PluginApprovedMountResp struct {
	Kind         string   `json:"kind" binding:"required"`
	ID           string   `json:"id" binding:"required"`
	Slot         string   `json:"slot,omitempty"`
	Placement    string   `json:"placement,omitempty"`
	ChannelTypes []string `json:"channelTypes,omitempty"`
}

// PluginApprovedCapabilitiesResp exposes the approved capability inventory persisted for a package.
type PluginApprovedCapabilitiesResp struct {
	Permissions      []string                          `json:"permissions,omitempty"`
	ExecBundleDigest string                            `json:"execBundleDigest,omitempty"`
	Visibility       string                            `json:"visibility,omitempty"`
	Tools            []PluginApprovedToolResp          `json:"tools,omitempty"`
	ServerHandlers   []PluginApprovedServerHandlerResp `json:"serverHandlers,omitempty"`
	Hooks            []string                          `json:"hooks,omitempty"`
	Skills           []string                          `json:"skills,omitempty"`
	Bots             []string                          `json:"bots,omitempty"`
	Rules            []PluginApprovedRuleResp          `json:"rules,omitempty"`
	Replaces         []string                          `json:"replaces,omitempty"`
	Mounts           []PluginApprovedMountResp         `json:"mounts,omitempty"`
	Domains          []string                          `json:"domains,omitempty"`
}

// PluginApprovalResp returns the result of host capability approval or local directory adoption.
type PluginApprovalResp struct {
	Name             string                         `json:"name" binding:"required"`
	Origin           string                         `json:"origin" binding:"required"`
	Digest           string                         `json:"digest" binding:"required"`
	Enabled          bool                           `json:"enabled" binding:"required"`
	ApprovalRequired bool                           `json:"approvalRequired,omitempty"`
	ApprovedBy       string                         `json:"approvedBy,omitempty"`
	ExecWarning      string                         `json:"execWarning,omitempty"`
	Capabilities     PluginApprovedCapabilitiesResp `json:"capabilities" binding:"required"`
	Findings         []PluginScanFindingResp        `json:"findings,omitempty"`
}

func pluginApprovalResp(v model.PluginApprovalResult) PluginApprovalResp {
	resp := PluginApprovalResp{
		Name:             v.Name,
		Origin:           v.Origin,
		Digest:           v.Digest,
		Enabled:          v.Enabled,
		ApprovalRequired: v.ApprovalRequired,
		ApprovedBy:       v.ApprovedBy,
		ExecWarning:      v.ExecWarning,
		Capabilities:     pluginApprovedCapabilitiesResp(v.Capabilities),
	}
	resp.Findings = pluginScanFindingsResp(v.Findings)
	return resp
}

// handleApprovePlugin confirms a plugin package's capabilities in the host UI and optionally enables it.
//
//	@Summary		Approve plugin capabilities
//	@Description	Administrator host UI only. Persists the package's current validated capability inventory into approved_capabilities_json, records approved_by, and enables the package (unless enable=false). Cookie writes require same origin.
//	@ID				approvePlugin
//	@Tags			Tool
//	@Param			name	path	string	true	"Installed, local, or dev package name"	maxlength(64)
//	@Accept			json
//	@Produce		json
//	@Param			request	body		PluginApproveReq	false	"Optional expectedDigest pin and enable toggle"
//	@Success		200		{object}	SuccessResp[PluginApprovalResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid package name or manifest"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administrator access required"
//	@Failure		404		{object}	basehttp.Response	"Plugin not found"
//	@Failure		409		{object}	basehttp.Response	"Expected digest mismatch"
//	@Failure		503		{object}	basehttp.Response	"Plugin service unavailable"
//	@Failure		default	{object}	basehttp.Response	"Operation failed"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/plugins/{name}/approve [post]
func (s *Service) handleApprovePlugin(c *gin.Context) {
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
	var req PluginApproveReq
	if c.Request.ContentLength != 0 {
		if !readJSON(c, &req) {
			return
		}
	}
	setPluginSourceWriteDeadline(c)
	ctx, cancel := context.WithTimeout(ctx, pluginSourceOperationTimeout)
	defer cancel()
	result, err := s.plugins.ApproveWithOptions(ctx, name, model.PluginApproveOptions{
		ExpectedDigest:    req.ExpectedDigest,
		Enable:            req.Enable,
		ApplySourceUpdate: req.ApplySourceUpdate,
	})
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, pluginApprovalResp(result))
}

// PluginUninstalledResp confirms plugin uninstallation.
type PluginUninstalledResp struct {
	Name        string `json:"name" binding:"required"`
	Uninstalled bool   `json:"uninstalled" binding:"required"`
}

// handleUninstallPlugin removes a plugin package with optional workspace pool cleanup.
//
//	@Summary		Delete a plugin package
//	@Description	Administrator host UI only. Unregisters a plugin package and removes managed files under $MORNING_HOME/plugins/{name}/ (dev directories are never deleted). Pass deleteData=true to remove the plugin's /Plugins/{name} pool data and template bindings in the same DB transaction so reinstall succeeds cleanly. Cookie writes require same origin.
//	@ID				deletePlugin
//	@Tags			Tool
//	@Param			name		path	string	true	"Package name"	maxlength(64)
//	@Param			deleteData	query	bool	false	"Delete workspace pool data and template bindings in same tx"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[PluginUninstalledResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid package name or query"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administrator access required or built-in package"
//	@Failure		404		{object}	basehttp.Response	"Plugin not found"
//	@Failure		503		{object}	basehttp.Response	"Plugin service unavailable"
//	@Failure		default	{object}	basehttp.Response	"Operation failed"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/plugins/{name} [delete]
func (s *Service) handleUninstallPlugin(c *gin.Context) {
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
	var query struct {
		DeleteData bool `form:"deleteData"`
	}
	if err := c.ShouldBindQuery(&query); err != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument)
		return
	}
	if err := s.plugins.UninstallWithOptions(ctx, name, model.PluginUninstallOptions{
		DeleteData: query.DeleteData,
	}); err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, PluginUninstalledResp{Name: name, Uninstalled: true})
}
