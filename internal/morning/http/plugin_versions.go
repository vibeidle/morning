package http

import (
	"context"
	"encoding/json/jsontext"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	basehttp "github.com/vibeidle/morning/internal/base/http"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// PluginEnginesResp describes compatibility constraints declared for a plugin release version.
type PluginEnginesResp struct {
	Morning string `json:"morning,omitempty"`
}

// PluginVersionEntryResp describes one available release version from a tracked remote source.
type PluginVersionEntryResp struct {
	Version     string             `json:"version" binding:"required"`
	PublishedAt string             `json:"publishedAt,omitempty"`
	Engines     *PluginEnginesResp `json:"engines,omitempty"`
	Changelog   string             `json:"changelog,omitempty"`
	Channels    []string           `json:"channels,omitempty"`
	Current     bool               `json:"current,omitempty"`
}

// PluginVersionsResp lists available versions, release channels, and current tracking/pinned status for a plugin.
type PluginVersionsResp struct {
	Name             string                   `json:"name" binding:"required"`
	SourceKind       string                   `json:"sourceKind" binding:"required" enums:"http,github,npm"`
	SourceSpec       string                   `json:"sourceSpec" binding:"required"`
	SupportsVersions bool                     `json:"supportsVersions" binding:"required"`
	DirectArchive    bool                     `json:"directArchive,omitempty"`
	CurrentVersion   string                   `json:"currentVersion,omitempty"`
	CurrentRevision  string                   `json:"currentRevision,omitempty"`
	Tracking         string                   `json:"tracking,omitempty"`
	Pinned           bool                     `json:"pinned" binding:"required"`
	Channels         map[string]string        `json:"channels" binding:"required"`
	Versions         []PluginVersionEntryResp `json:"versions" binding:"required"`
	ProbeError       string                   `json:"probeError,omitempty"`
}

// PluginSwitchVersionReq previews (dryRun=true) or switches a source-tracked plugin to a target version or channel.
type PluginSwitchVersionReq struct {
	// Target is a SemVer version (to pin), a release channel name (such as "latest" or "beta"), or a GitHub ref/SHA.
	Target string `json:"target" binding:"required"`
	// DryRun previews permission changes, removed automations/bots, and unknown config keys without mutating state.
	DryRun bool `json:"dryRun,omitempty"`
	// ApprovedDigest pins the reviewed candidate bundle digest when switching requires capability approval.
	ApprovedDigest string `json:"approvedDigest,omitempty"`
}

// PluginSwitchVersionResp reports the dry-run preview or completed result of switching plugin versions.
type PluginSwitchVersionResp struct {
	Name               string             `json:"name" binding:"required"`
	DryRun             bool               `json:"dryRun" binding:"required"`
	Switched           bool               `json:"switched" binding:"required"`
	FromVersion        string             `json:"fromVersion,omitempty"`
	ToVersion          string             `json:"toVersion" binding:"required"`
	Target             string             `json:"target" binding:"required"`
	SourceSpec         string             `json:"sourceSpec" binding:"required"`
	Revision           string             `json:"revision" binding:"required"`
	Digest             string             `json:"digest" binding:"required"`
	ApprovalRequired   bool               `json:"approvalRequired" binding:"required"`
	AddedPermissions   []string           `json:"addedPermissions,omitempty"`
	RemovedPermissions []string           `json:"removedPermissions,omitempty"`
	RemovedAutomations []string           `json:"removedAutomations,omitempty"`
	RemovedBots        []string           `json:"removedBots,omitempty"`
	UnknownConfigKeys  []string           `json:"unknownConfigKeys,omitempty"`
	Preview            *PluginPreviewResp `json:"preview,omitempty"`
}

// PluginRuntimeEventResp represents one recent plugin.<pkg>.* event emitted by the plugin.
type PluginRuntimeEventResp struct {
	Sequence int64          `json:"sequence" binding:"required"`
	Type     string         `json:"type" binding:"required"`
	Data     jsontext.Value `json:"data" binding:"required" swaggertype:"object" extensions:"x-json-value"`
	Depth    int            `json:"depth" binding:"required"`
	Time     time.Time      `json:"time" binding:"required"`
}

// PluginHTTPRecordResp represents one sanitized outbound morning.http.fetch request (no headers, cookies, or body).
type PluginHTTPRecordResp struct {
	Seq            int64     `json:"seq" binding:"required"`
	Timestamp      time.Time `json:"timestamp" binding:"required"`
	Method         string    `json:"method" binding:"required"`
	URL            string    `json:"url" binding:"required"`
	Status         int       `json:"status" binding:"required"`
	OK             bool      `json:"ok" binding:"required"`
	DurationMs     int64     `json:"durationMs" binding:"required"`
	ResponseBytes  int64     `json:"responseBytes" binding:"required"`
	ResponseSHA256 string    `json:"responseSha256,omitempty"`
	ErrorCode      string    `json:"errorCode,omitempty"`
	ErrorMessage   string    `json:"errorMessage,omitempty"`
}

// PluginRuntimeKVEntryResp summarizes one shared KV entry (plugin:<pkg>:shared) for administrator inspection.
type PluginRuntimeKVEntryResp struct {
	Key          string    `json:"key" binding:"required"`
	Revision     int64     `json:"revision" binding:"required"`
	ValuePreview string    `json:"valuePreview" binding:"required"`
	ValueBytes   int       `json:"valueBytes" binding:"required"`
	UpdatedAt    time.Time `json:"updatedAt" binding:"required"`
}

// PluginRuntimeResp returns read-only runtime telemetry (emitted events, sanitized HTTP requests, and shared KV entries).
type PluginRuntimeResp struct {
	Name   string                     `json:"name" binding:"required"`
	Events []PluginRuntimeEventResp   `json:"events" binding:"required"`
	HTTP   []PluginHTTPRecordResp     `json:"http" binding:"required"`
	KV     []PluginRuntimeKVEntryResp `json:"kv" binding:"required"`
}

// handleListPluginVersions queries the tracked remote source for available versions and release channels.
//
//	@Summary		List available plugin versions
//	@Description	Administrator only. Queries the plugin's tracked HTTP(S) Release Manifest, GitHub Releases, or npm registry for available versions, release channels, and current tracking/pinned status.
//	@ID				listPluginVersions
//	@Tags			Tool
//	@Param			name	path	string	true	"Plugin package name"	maxlength(64)
//	@Produce		json
//	@Success		200	{object}	SuccessResp[PluginVersionsResp]
//	@Failure		400	{object}	basehttp.Response	"Invalid plugin name or untracked source"
//	@Failure		401	{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403	{object}	basehttp.Response	"Administrator access required"
//	@Failure		404	{object}	basehttp.Response	"Plugin not found"
//	@Failure		503	{object}	basehttp.Response	"Plugin service or upstream source unavailable"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/plugins/{name}/versions [get]
func (s *Service) handleListPluginVersions(c *gin.Context) {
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
	setPluginSourceWriteDeadline(c)
	ctx, cancel := context.WithTimeout(ctx, pluginSourceOperationTimeout)
	defer cancel()

	res, err := s.plugins.ListPluginVersions(ctx, name)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	channels := res.Channels
	if channels == nil {
		channels = map[string]string{}
	}
	versions := make([]PluginVersionEntryResp, 0, len(res.Versions))
	for _, v := range res.Versions {
		item := PluginVersionEntryResp{
			Version:     v.Version,
			PublishedAt: v.PublishedAt,
			Changelog:   v.Changelog,
			Channels:    v.Channels,
			Current:     v.Current,
		}
		if v.Engines != nil {
			item.Engines = &PluginEnginesResp{Morning: v.Engines.Morning}
		}
		versions = append(versions, item)
	}
	basehttp.Success(c, PluginVersionsResp{
		Name:             res.Name,
		SourceKind:       res.SourceKind,
		SourceSpec:       res.SourceSpec,
		SupportsVersions: res.SupportsVersions,
		DirectArchive:    res.DirectArchive,
		CurrentVersion:   res.CurrentVersion,
		CurrentRevision:  res.CurrentRev,
		Tracking:         res.Tracking,
		Pinned:           res.Pinned,
		Channels:         channels,
		Versions:         versions,
		ProbeError:       res.ProbeError,
	})
}

// handleSwitchPluginVersion previews or switches a source-tracked plugin to a specific version or release channel.
//
//	@Summary		Switch plugin version or channel
//	@Description	Administrator only. With dryRun=true, previews permission changes, removed automations/bots, unknown config keys, and whether capability approval is required without modifying the installation. With dryRun=false, switches the installed version and updates source_spec to pin the chosen version or track the chosen channel. Cookie writes require same origin.
//	@ID				switchPluginVersion
//	@Tags			Tool
//	@Param			name	path	string					true	"Plugin package name"	maxlength(64)
//	@Param			request	body	PluginSwitchVersionReq	true	"Target version/channel and options"
//	@Accept			json
//	@Produce		json
//	@Success		200	{object}	SuccessResp[PluginSwitchVersionResp]
//	@Failure		400	{object}	basehttp.Response	"Invalid plugin name, target, or source"
//	@Failure		401	{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403	{object}	basehttp.Response	"Administrator access required or approval required"
//	@Failure		404	{object}	basehttp.Response	"Plugin or target version not found"
//	@Failure		409	{object}	basehttp.Response	"Source changed or digest mismatch"
//	@Failure		503	{object}	basehttp.Response	"Plugin service or upstream source unavailable"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/plugins/{name}/switch-version [post]
func (s *Service) handleSwitchPluginVersion(c *gin.Context) {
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
	var req PluginSwitchVersionReq
	if !readJSON(c, &req) {
		return
	}
	if strings.TrimSpace(req.Target) == "" {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("target is required"))
		return
	}
	setPluginSourceWriteDeadline(c)
	ctx, cancel := context.WithTimeout(ctx, pluginSourceOperationTimeout)
	defer cancel()

	res, err := s.plugins.SwitchPluginVersion(ctx, name, model.PluginSwitchVersionOptions{
		Target:         req.Target,
		DryRun:         req.DryRun,
		ApprovedDigest: req.ApprovedDigest,
	})
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	resp := PluginSwitchVersionResp{
		Name:               res.Name,
		DryRun:             res.DryRun,
		Switched:           res.Switched,
		FromVersion:        res.FromVersion,
		ToVersion:          res.ToVersion,
		Target:             res.Target,
		SourceSpec:         res.SourceSpec,
		Revision:           res.Revision,
		Digest:             res.Digest,
		ApprovalRequired:   res.ApprovalRequired,
		AddedPermissions:   res.AddedPermissions,
		RemovedPermissions: res.RemovedPermissions,
		RemovedAutomations: res.RemovedAutomations,
		RemovedBots:        res.RemovedBots,
		UnknownConfigKeys:  res.UnknownConfigKeys,
	}
	if res.Preview != nil {
		p := pluginPreviewResp(*res.Preview)
		resp.Preview = &p
	}
	basehttp.Success(c, resp)
}

// handleGetPluginRuntime returns read-only runtime telemetry (emitted events, sanitized HTTP requests, and shared KV entries).
//
//	@Summary		Get plugin runtime telemetry
//	@Description	Administrator only. Returns recent plugin.<pkg>.* events emitted by the package, recent sanitized outbound HTTP request metadata (method, URL, status, duration, size, SHA-256; never bodies or headers), and shared KV entries (plugin:<pkg>:shared).
//	@ID				getPluginRuntime
//	@Tags			Tool
//	@Param			name	path	string	true	"Plugin package name"				maxlength(64)
//	@Param			limit	query	integer	false	"Maximum items per telemetry list"	minimum(1)	maximum(200)
//	@Produce		json
//	@Success		200	{object}	SuccessResp[PluginRuntimeResp]
//	@Failure		400	{object}	basehttp.Response	"Invalid plugin name or limit"
//	@Failure		401	{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403	{object}	basehttp.Response	"Administrator access required"
//	@Failure		404	{object}	basehttp.Response	"Plugin not found"
//	@Failure		503	{object}	basehttp.Response	"Plugin service unavailable"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/plugins/{name}/runtime [get]
func (s *Service) handleGetPluginRuntime(c *gin.Context) {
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
		Limit int `form:"limit" binding:"omitempty,min=1,max=200"`
	}
	if err := c.ShouldBindQuery(&query); err != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("limit must be between 1 and 200"))
		return
	}
	rt, err := s.plugins.GetPluginRuntime(ctx, name, query.Limit)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	eventsOut := make([]PluginRuntimeEventResp, 0, len(rt.Events))
	for _, ev := range rt.Events {
		eventsOut = append(eventsOut, PluginRuntimeEventResp{
			Sequence: ev.Sequence,
			Type:     ev.Type,
			Data:     ev.Data,
			Depth:    ev.Depth,
			Time:     ev.Time,
		})
	}
	httpOut := make([]PluginHTTPRecordResp, 0, len(rt.HTTP))
	for _, rec := range rt.HTTP {
		httpOut = append(httpOut, PluginHTTPRecordResp{
			Seq:            rec.Seq,
			Timestamp:      rec.Timestamp,
			Method:         rec.Method,
			URL:            rec.URL,
			Status:         rec.Status,
			OK:             rec.OK,
			DurationMs:     rec.DurationMs,
			ResponseBytes:  rec.ResponseBytes,
			ResponseSHA256: rec.ResponseSHA256,
			ErrorCode:      rec.ErrorCode,
			ErrorMessage:   rec.ErrorMessage,
		})
	}
	kvOut := make([]PluginRuntimeKVEntryResp, 0, len(rt.KV))
	for _, entry := range rt.KV {
		kvOut = append(kvOut, PluginRuntimeKVEntryResp{
			Key:          entry.Key,
			Revision:     entry.Revision,
			ValuePreview: entry.ValuePreview,
			ValueBytes:   entry.ValueBytes,
			UpdatedAt:    entry.UpdatedAt,
		})
	}
	basehttp.Success(c, PluginRuntimeResp{
		Name:   rt.Name,
		Events: eventsOut,
		HTTP:   httpOut,
		KV:     kvOut,
	})
}
