// Package mcp provides MCP Server CRUD, snapshot synchronization, resource previews, Magpie discovery, and Catalog runtime execution.
package mcp

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/mcpclient"
	"github.com/vibeidle/morning/internal/morning/model"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

var (
	_ morningtool.MCPProvider = (*Service)(nil)
	_ morningtool.MCPAdmin    = (*Service)(nil)
)

// Options configures the MCP management and runtime service.
type Options struct {
	Version        string
	Manager        *mcpclient.Manager
	ManagerOptions *mcpclient.ManagerOptions
}

type decodedServerCacheEntry struct {
	configVersion int64
	lastSyncedAt  time.Time
	snapshot      model.MCPSnapshot
	toolModes     map[string]string
	headers       map[string]string
}

// Service manages external Streamable HTTP MCP Server configurations, cached snapshots,
// connection lifecycle, resource previews, Magpie discovery, and runtime tool execution.
type Service struct {
	store   *db.Store
	manager *mcpclient.Manager
	version string

	cacheMu sync.RWMutex
	cache   map[base.MCPServerID]decodedServerCacheEntry
}

// New creates a new MCP Service backed by store and an mcpclient.Manager.
func New(store *db.Store, opts ...Options) *Service {
	var opt Options
	if len(opts) > 0 {
		opt = opts[0]
	}
	s := &Service{
		store:   store,
		version: strings.TrimSpace(opt.Version),
		cache:   make(map[base.MCPServerID]decodedServerCacheEntry),
	}
	if opt.Manager != nil {
		s.manager = opt.Manager
	} else {
		var mopts mcpclient.ManagerOptions
		if opt.ManagerOptions != nil {
			mopts = *opt.ManagerOptions
		}
		if mopts.Version == "" {
			mopts.Version = s.version
		}
		if mopts.OnSnapshotCommit == nil {
			mopts.OnSnapshotCommit = s.onPooledSnapshotCommit
		}
		s.manager = mcpclient.NewManager(mopts)
	}
	return s
}

func (s *Service) onPooledSnapshotCommit(ctx context.Context, serverID string, configVersion int64, snap mcpclient.Snapshot) {
	if s.store == nil || serverID == "" {
		return
	}
	_, _ = s.store.CommitMCPSnapshot(ctx, base.MCPServerID(serverID), configVersion, toModelSnapshot(snap), time.Now())
}

// Close shuts down the underlying MCP connection pool and background idle sweeper.
func (s *Service) Close() error {
	if s == nil || s.manager == nil {
		return nil
	}
	return s.manager.Close()
}

// CreateInput holds parameters for creating a new MCP Server.
type CreateInput = morningtool.MCPServerCreateInput

// ProbeInput holds parameters for a stateless, non-pooled MCP connectivity probe.
// When ID is non-empty, stored URL/Headers/TimeoutSeconds serve as defaults overlaid by any non-nil fields.
type ProbeInput = morningtool.MCPServerProbeInput

// MCPServerView is the sanitized summary returned by List and embedded in MCPServerDetail.
type MCPServerView = morningtool.MCPServerView

// MCPServerToolView describes one discovered tool along with its effective and override modes.
type MCPServerToolView = morningtool.MCPServerToolView

// MCPServerDetail is the full sanitized detail view returned by Get, Create, Update, and Sync.
type MCPServerDetail = morningtool.MCPServerDetail

// UpdateResult holds the updated detail along with lock-consistent before/after diff metadata.
type UpdateResult = morningtool.MCPServerUpdateResult

func (s *Service) decodeServer(row model.MCPServer) decodedServerCacheEntry {
	s.cacheMu.RLock()
	entry, ok := s.cache[row.ID]
	s.cacheMu.RUnlock()
	if ok && entry.configVersion == row.ConfigVersion && entry.lastSyncedAt.Equal(row.LastSyncedAt) {
		return entry
	}

	decoded := decodedServerCacheEntry{
		configVersion: row.ConfigVersion,
		lastSyncedAt:  row.LastSyncedAt,
		snapshot:      row.Snapshot(),
		toolModes:     row.ToolModes(),
		headers:       row.Headers(),
	}
	s.cacheMu.Lock()
	s.cache[row.ID] = decoded
	s.cacheMu.Unlock()
	return decoded
}

func (s *Service) evictCache(id base.MCPServerID) {
	s.cacheMu.Lock()
	delete(s.cache, id)
	s.cacheMu.Unlock()
}

func (s *Service) serverSpec(row model.MCPServer) mcpclient.ServerSpec {
	decoded := s.decodeServer(row)
	return mcpclient.ServerSpec{
		ServerID:       string(row.ID),
		ConfigVersion:  row.ConfigVersion,
		URL:            row.URL,
		Headers:        maps.Clone(decoded.headers),
		TimeoutSeconds: row.TimeoutSeconds,
	}
}

func buildServerView(row model.MCPServer, decoded decodedServerCacheEntry, refCount int) MCPServerView {
	snap := decoded.snapshot
	onDemandCount := 0
	for _, t := range snap.Tools {
		if model.EffectiveMCPToolMode(row.Mode, decoded.toolModes, t.Name) == model.MCPServerModeOnDemand {
			onDemandCount++
		}
	}
	return MCPServerView{
		ID:                    row.ID,
		Slug:                  row.Slug,
		Name:                  row.Name,
		Description:           row.Description,
		URL:                   row.URL,
		Mode:                  row.Mode,
		Headers:               model.MaskMCPHeaders(decoded.headers),
		TimeoutSeconds:        row.TimeoutSeconds,
		ConfigVersion:         row.ConfigVersion,
		ProtocolVersion:       snap.ProtocolVersion,
		ServerName:            snap.ServerName,
		ServerVersion:         snap.ServerVersion,
		ToolCount:             len(snap.Tools),
		OnDemandToolCount:     onDemandCount,
		ToolOverrideCount:     len(decoded.toolModes),
		ResourceCount:         len(snap.Resources),
		ResourceTemplateCount: len(snap.ResourceTemplates),
		ResourcesSupported:    snap.ResourcesSupported,
		ReferenceCount:        refCount,
		SnapshotWarnings:      slices.Clone(snap.Warnings),
		LastSyncedAt:          row.LastSyncedAt,
		LastError:             row.LastError,
		CreatedAt:             row.CreatedAt,
		UpdatedAt:             row.UpdatedAt,
	}
}

func buildServerDetail(row model.MCPServer, decoded decodedServerCacheEntry, bots, automations []model.MCPBindingReference) MCPServerDetail {
	if bots == nil {
		bots = []model.MCPBindingReference{}
	}
	if automations == nil {
		automations = []model.MCPBindingReference{}
	}
	view := buildServerView(row, decoded, len(bots)+len(automations))
	snap := decoded.snapshot

	tools := make([]MCPServerToolView, 0, len(snap.Tools))
	for _, t := range snap.Tools {
		override := decoded.toolModes[t.Name]
		tools = append(tools, MCPServerToolView{
			Name:          t.Name,
			Title:         t.Title,
			Description:   t.Description,
			InputSchema:   t.InputSchema,
			OutputSchema:  t.OutputSchema,
			ReadOnlyHint:  t.ReadOnlyHint,
			EffectiveMode: model.EffectiveMCPToolMode(row.Mode, decoded.toolModes, t.Name),
			OverrideMode:  override,
		})
	}
	resources := slices.Clone(snap.Resources)
	if resources == nil {
		resources = []model.MCPResourceMeta{}
	}
	templates := slices.Clone(snap.ResourceTemplates)
	if templates == nil {
		templates = []model.MCPResourceTemplateMeta{}
	}
	toolModesCopy := maps.Clone(decoded.toolModes)
	if toolModesCopy == nil {
		toolModesCopy = map[string]string{}
	}

	return MCPServerDetail{
		MCPServerView:     view,
		Instructions:      snap.Instructions,
		ToolModes:         toolModesCopy,
		Tools:             tools,
		Resources:         resources,
		ResourceTemplates: templates,
		Bots:              bots,
		Automations:       automations,
	}
}

// ResolveServerID resolves an MCP server reference (either a mcp_... ID or a unique slug) to its ID.
func (s *Service) ResolveServerID(ctx context.Context, ref string) (base.MCPServerID, error) {
	trimmed := strings.TrimSpace(ref)
	if trimmed == "" {
		return "", errors.ErrNotFound.New("MCP server not found.")
	}
	if id := base.MCPServerID(trimmed); id.Validate() == nil {
		row, err := s.store.MCPServer(ctx, id)
		if err == nil {
			return row.ID, nil
		}
		if !errors.Is(err, errors.ErrNotFound) {
			return "", err
		}
	}
	row, err := s.store.MCPServerBySlug(ctx, trimmed)
	if err != nil {
		return "", err
	}
	return row.ID, nil
}

// List returns all configured MCP servers with masked headers, capability counts, warnings, and reference counts.
func (s *Service) List(ctx context.Context) ([]MCPServerView, error) {
	rows, err := s.store.ListMCPServers(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]MCPServerView, 0, len(rows))
	for _, row := range rows {
		bots, automations, refErr := s.store.MCPServerReferences(ctx, row.ID)
		if refErr != nil {
			return nil, refErr
		}
		decoded := s.decodeServer(row)
		out = append(out, buildServerView(row, decoded, len(bots)+len(automations)))
	}
	return out, nil
}

// Get returns the full sanitized detail view of one MCP Server including raw toolModes, tools with
// effective/override modes, resources, templates, instructions, warnings, and referencing Bots/Automations.
func (s *Service) Get(ctx context.Context, id base.MCPServerID) (MCPServerDetail, error) {
	row, err := s.store.MCPServer(ctx, id)
	if err != nil {
		return MCPServerDetail{}, err
	}
	bots, automations, err := s.store.MCPServerReferences(ctx, row.ID)
	if err != nil {
		return MCPServerDetail{}, err
	}
	decoded := s.decodeServer(row)
	return buildServerDetail(row, decoded, bots, automations), nil
}

// Create persists a new MCP Server and optionally triggers an initial Sync.
// If the initial Sync fails to reach the upstream server, creation is NOT rolled back; LastError is recorded.
func (s *Service) Create(ctx context.Context, in CreateInput, syncNow bool) (MCPServerDetail, error) {
	toolModes := in.ToolModes
	if toolModes == nil {
		toolModes = map[string]string{}
	}
	cleanModes, err := model.ValidateMCPToolModes(toolModes)
	if err != nil {
		return MCPServerDetail{}, err
	}
	modesJSON, err := sqltype.EncodeJSON(cleanModes)
	if err != nil {
		return MCPServerDetail{}, err
	}

	headers := in.Headers
	if headers == nil {
		headers = map[string]string{}
	}
	if err := model.ValidateMCPHeaders(headers); err != nil {
		return MCPServerDetail{}, err
	}
	headersJSON, err := sqltype.EncodeJSON(headers)
	if err != nil {
		return MCPServerDetail{}, err
	}

	row := &model.MCPServer{
		Slug:           in.Slug,
		Name:           in.Name,
		Description:    in.Description,
		URL:            in.URL,
		Mode:           in.Mode,
		ToolModesJSON:  modesJSON,
		HeadersJSON:    headersJSON,
		TimeoutSeconds: in.TimeoutSeconds,
	}
	if err := s.store.CreateMCPServer(ctx, row); err != nil {
		return MCPServerDetail{}, err
	}
	if syncNow {
		return s.Sync(ctx, row.ID)
	}
	return s.Get(ctx, row.ID)
}

// Update partially updates an MCP Server. Connection parameter changes or switching Mode to disabled
// hot-closes any active pooled connection immediately.
func (s *Service) Update(ctx context.Context, id base.MCPServerID, changes model.MCPServerChanges) (MCPServerDetail, error) {
	res, err := s.UpdateWithDiff(ctx, id, changes)
	if err != nil {
		return MCPServerDetail{}, err
	}
	return res.Detail, nil
}

// UpdateWithDiff applies changes inside a single row-locked transaction and reports lock-consistent
// before/after mode, toolModes, sync state, and URL/header change flags without exposing plaintext headers.
func (s *Service) UpdateWithDiff(ctx context.Context, id base.MCPServerID, changes model.MCPServerChanges) (UpdateResult, error) {
	before, after, err := s.store.UpdateMCPServerWithBefore(ctx, id, changes)
	if err != nil {
		return UpdateResult{}, err
	}
	s.evictCache(id)

	beforeHeaders := before.Headers()
	afterHeaders := after.Headers()
	urlChanged := before.URL != after.URL
	headersChanged := !maps.Equal(beforeHeaders, afterHeaders)

	shouldInvalidate := after.Mode == model.MCPServerModeDisabled ||
		urlChanged ||
		headersChanged ||
		after.TimeoutSeconds != before.TimeoutSeconds
	if shouldInvalidate && s.manager != nil {
		s.manager.Invalidate(string(id))
	}

	bots, automations, err := s.store.MCPServerReferences(ctx, after.ID)
	if err != nil {
		return UpdateResult{}, err
	}
	decoded := s.decodeServer(after)
	return UpdateResult{
		Detail:             buildServerDetail(after, decoded, bots, automations),
		BeforeMode:         before.Mode,
		AfterMode:          after.Mode,
		BeforeToolModes:    before.ToolModes(),
		AfterToolModes:     maps.Clone(decoded.toolModes),
		BeforeLastSyncedAt: before.LastSyncedAt,
		BeforeLastError:    before.LastError,
		URLChanged:         urlChanged,
		HeadersChanged:     headersChanged,
	}, nil
}

// Delete removes an MCP Server (checking references unless force is true) and closes its pooled session.
func (s *Service) Delete(ctx context.Context, id base.MCPServerID, force bool) (bots, automations []model.MCPBindingReference, err error) {
	bots, automations, err = s.store.DeleteMCPServer(ctx, id, force)
	if err != nil {
		return bots, automations, err
	}
	s.evictCache(id)
	if s.manager != nil {
		s.manager.CloseServer(string(id))
	}
	return bots, automations, nil
}

func hasNonEmptyHeader(headers map[string]string) bool {
	for _, v := range headers {
		if v != "" {
			return true
		}
	}
	return false
}

// Probe runs a stateless MCP connectivity test. When in.ID is set, stored configuration fields
// are overlaid with any non-nil overrides, applying the same MergeMCPHeaders and URL-change rules as Update.
func (s *Service) Probe(ctx context.Context, in ProbeInput) (mcpclient.ProbeResult, error) {
	var spec mcpclient.ServerSpec
	if in.ID != "" {
		existing, err := s.store.MCPServer(ctx, in.ID)
		if err != nil {
			return mcpclient.ProbeResult{}, err
		}
		targetURL := existing.URL
		urlChanged := false
		if in.URL != nil {
			trimmed := strings.TrimSpace(*in.URL)
			if err := model.ValidateMCPURL(trimmed); err != nil {
				return mcpclient.ProbeResult{}, err
			}
			if trimmed != existing.URL {
				urlChanged = true
				targetURL = trimmed
			}
		}

		existingHeaders := s.decodeServer(existing).headers
		var headers map[string]string
		if in.Headers != nil {
			merged, err := model.MergeMCPHeaders(existingHeaders, *in.Headers, urlChanged)
			if err != nil {
				return mcpclient.ProbeResult{}, err
			}
			headers = merged
		} else if urlChanged && hasNonEmptyHeader(existingHeaders) {
			return mcpclient.ProbeResult{}, errors.ErrInvalidArgument.New("Existing headers must be re-entered or cleared when changing the MCP server URL.")
		} else {
			headers = maps.Clone(existingHeaders)
		}

		timeout := existing.TimeoutSeconds
		if in.TimeoutSeconds != nil {
			if *in.TimeoutSeconds < model.MCPServerMinTimeoutSeconds || *in.TimeoutSeconds > model.MCPServerMaxTimeoutSeconds {
				return mcpclient.ProbeResult{}, errors.ErrInvalidArgument.Newf("MCP server timeoutSeconds must be between %d and %d.", model.MCPServerMinTimeoutSeconds, model.MCPServerMaxTimeoutSeconds)
			}
			timeout = *in.TimeoutSeconds
		}

		spec = mcpclient.ServerSpec{
			ServerID:       string(existing.ID),
			ConfigVersion:  existing.ConfigVersion,
			URL:            targetURL,
			Headers:        headers,
			TimeoutSeconds: timeout,
		}
	} else {
		if in.URL == nil {
			return mcpclient.ProbeResult{}, errors.ErrInvalidArgument.New("MCP server URL is required.")
		}
		trimmed := strings.TrimSpace(*in.URL)
		if err := model.ValidateMCPURL(trimmed); err != nil {
			return mcpclient.ProbeResult{}, err
		}
		headers := map[string]string{}
		if in.Headers != nil {
			if err := model.ValidateMCPHeaders(*in.Headers); err != nil {
				return mcpclient.ProbeResult{}, err
			}
			headers = maps.Clone(*in.Headers)
		}
		timeout := model.MCPServerDefaultTimeoutSeconds
		if in.TimeoutSeconds != nil && *in.TimeoutSeconds != 0 {
			if *in.TimeoutSeconds < model.MCPServerMinTimeoutSeconds || *in.TimeoutSeconds > model.MCPServerMaxTimeoutSeconds {
				return mcpclient.ProbeResult{}, errors.ErrInvalidArgument.Newf("MCP server timeoutSeconds must be between %d and %d.", model.MCPServerMinTimeoutSeconds, model.MCPServerMaxTimeoutSeconds)
			}
			timeout = *in.TimeoutSeconds
		}
		spec = mcpclient.ServerSpec{
			URL:            trimmed,
			Headers:        headers,
			TimeoutSeconds: timeout,
		}
	}

	res := s.manager.Probe(ctx, spec)
	if res.OK {
		res.Snapshot = mcpclient.SanitizeSnapshot(res.Snapshot, mcpclient.NewMetadataSecretRedactor(spec.URL, spec.Headers))
	}
	return res, nil
}

// ServerTextRedactor returns a credential-only text redactor scoped to one server's stored URL
// and headers without exposing plaintext credentials to callers.
func (s *Service) ServerTextRedactor(ctx context.Context, id base.MCPServerID) func(string) string {
	row, err := s.store.MCPServer(ctx, id)
	if err != nil {
		return nil
	}
	decoded := s.decodeServer(row)
	redactor := mcpclient.NewMetadataSecretRedactor(row.URL, decoded.headers)
	return redactor.Redact
}

// Sync probes the MCP Server and conditionally commits the refreshed snapshot if ConfigVersion has not changed.
// On probe failure, Sync records the redacted error while preserving any previously cached snapshot.
func (s *Service) Sync(ctx context.Context, id base.MCPServerID) (MCPServerDetail, error) {
	row, err := s.store.MCPServer(ctx, id)
	if err != nil {
		return MCPServerDetail{}, err
	}
	return s.syncRow(ctx, row)
}

// SyncIfEnabled checks the live server mode before probing. If the server is disabled, it returns
// the current detail with synced=false without issuing any outbound HTTP request or writing lastError.
func (s *Service) SyncIfEnabled(ctx context.Context, id base.MCPServerID) (MCPServerDetail, bool, error) {
	row, err := s.store.MCPServer(ctx, id)
	if err != nil {
		return MCPServerDetail{}, false, err
	}
	if row.Mode == model.MCPServerModeDisabled {
		bots, automations, refErr := s.store.MCPServerReferences(ctx, row.ID)
		if refErr != nil {
			return MCPServerDetail{}, false, refErr
		}
		return buildServerDetail(row, s.decodeServer(row), bots, automations), false, nil
	}
	detail, err := s.syncRow(ctx, row)
	if err != nil {
		return MCPServerDetail{}, false, err
	}
	return detail, true, nil
}

func (s *Service) syncRow(ctx context.Context, row model.MCPServer) (MCPServerDetail, error) {
	id := row.ID
	cfgVer := row.ConfigVersion
	res := s.manager.Probe(ctx, s.serverSpec(row))
	if res.OK {
		if _, err := s.store.CommitMCPSnapshot(ctx, id, cfgVer, toModelSnapshot(res.Snapshot), time.Now()); err != nil {
			return MCPServerDetail{}, err
		}
	} else {
		errMsg := strings.TrimSpace(res.Error)
		if errMsg == "" {
			errMsg = "MCP server sync failed"
		}
		if _, err := s.store.RecordMCPSyncError(ctx, id, cfgVer, errMsg); err != nil {
			return MCPServerDetail{}, err
		}
	}
	s.evictCache(id)
	return s.Get(ctx, id)
}

// PreviewResource reads a single resource URI for the admin detail page.
// Rejects ui:// URIs with ErrInvalidArgument and disabled servers with ErrConflict.
func (s *Service) PreviewResource(ctx context.Context, id base.MCPServerID, uri string) (mcpclient.ResourcePreviewResult, error) {
	trimmed := strings.TrimSpace(uri)
	if trimmed == "" {
		return mcpclient.ResourcePreviewResult{}, errors.ErrInvalidArgument.New("Resource URI is required.")
	}
	if strings.HasPrefix(strings.ToLower(trimmed), "ui://") {
		return mcpclient.ResourcePreviewResult{}, errors.ErrInvalidArgument.New("UI resources (ui://) are not supported.")
	}
	row, err := s.store.MCPServer(ctx, id)
	if err != nil {
		return mcpclient.ResourcePreviewResult{}, err
	}
	if row.Mode == model.MCPServerModeDisabled {
		return mcpclient.ResourcePreviewResult{}, errors.ErrConflict.New("MCP server is disabled; enable it before previewing resources.")
	}
	return s.manager.PreviewResource(ctx, s.serverSpec(row), trimmed)
}

// DiscoverMagpie probes a local or remote Magpie gateway and annotates endpoints already registered by URL.
func (s *Service) DiscoverMagpie(ctx context.Context, baseURL, apiKey string) (mcpclient.MagpieDiscoverResult, error) {
	rows, err := s.store.ListMCPServers(ctx)
	if err != nil {
		return mcpclient.MagpieDiscoverResult{}, err
	}
	existing := make(map[string]string, len(rows))
	for _, row := range rows {
		existing[row.URL] = string(row.ID)
	}
	return mcpclient.DiscoverMagpie(ctx, mcpclient.MagpieDiscoverOptions{
		BaseURL:      baseURL,
		APIKey:       apiKey,
		Version:      s.version,
		ExistingURLs: existing,
	}), nil
}

// Bot implements morningtool.MCPBotAutomationReader.
func (s *Service) Bot(ctx context.Context, id base.BotID) (model.Bot, error) {
	return s.store.Bot(ctx, id)
}

// Automation implements morningtool.MCPBotAutomationReader.
func (s *Service) Automation(ctx context.Context, id base.TaskID) (model.Automation, error) {
	return s.store.Automation(ctx, id)
}

// ListActiveServers implements morningtool.MCPProvider using the in-memory decoded snapshot cache.
func (s *Service) ListActiveServers(ctx context.Context) ([]morningtool.MCPResolvedServer, error) {
	rows, err := s.store.ListMCPServers(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]morningtool.MCPResolvedServer, 0, len(rows))
	for _, row := range rows {
		if row.Mode == model.MCPServerModeDisabled {
			continue
		}
		decoded := s.decodeServer(row)
		out = append(out, morningtool.MCPResolvedServer{
			Server:    row,
			Snapshot:  decoded.snapshot,
			ToolModes: decoded.toolModes,
		})
	}
	return out, nil
}

func (s *Service) activeServerSpec(ctx context.Context, serverID base.MCPServerID, expectedConfigVersion int64) (mcpclient.ServerSpec, error) {
	row, err := s.store.MCPServer(ctx, serverID)
	if err != nil {
		return mcpclient.ServerSpec{}, err
	}
	if row.ConfigVersion != expectedConfigVersion {
		return mcpclient.ServerSpec{}, agenttool.Correctable(agenttool.PreDispatchError(errors.ErrConflict.New("MCP server configuration changed; discover and retry")))
	}
	if row.Mode == model.MCPServerModeDisabled {
		return mcpclient.ServerSpec{}, agenttool.PreDispatchError(errors.ErrPermissionDenied.New("MCP server is disabled."))
	}
	return s.serverSpec(row), nil
}

// CallTool implements morningtool.MCPProvider.
func (s *Service) CallTool(ctx context.Context, serverID base.MCPServerID, expectedConfigVersion int64, toolName string, args jsontext.Value, mode mcpclient.CallMode) (mcpclient.CallToolResult, error) {
	spec, err := s.activeServerSpec(ctx, serverID, expectedConfigVersion)
	if err != nil {
		return mcpclient.CallToolResult{}, err
	}
	rawArgs := jsontext.Value(`{}`)
	if trimmed := bytes.TrimSpace(args); len(trimmed) > 0 {
		val := jsontext.Value(trimmed)
		if !val.IsValid() {
			return mcpclient.CallToolResult{}, errors.ErrInvalidArgument.New("Invalid MCP tool arguments JSON.")
		}
		if val.Kind() != 'n' {
			if val.Kind() != '{' {
				return mcpclient.CallToolResult{}, errors.ErrInvalidArgument.New("MCP tool arguments must be a JSON object.")
			}
			rawArgs = val.Clone()
		}
	}
	return s.manager.CallTool(ctx, spec, toolName, rawArgs, mode)
}

// ListResources implements morningtool.MCPProvider.
func (s *Service) ListResources(ctx context.Context, serverID base.MCPServerID, expectedConfigVersion int64, cursor string) (mcpclient.ListResourcesResult, error) {
	spec, err := s.activeServerSpec(ctx, serverID, expectedConfigVersion)
	if err != nil {
		return mcpclient.ListResourcesResult{}, err
	}
	return s.manager.ListResources(ctx, spec, cursor)
}

// ListResourceTemplates implements morningtool.MCPProvider.
func (s *Service) ListResourceTemplates(ctx context.Context, serverID base.MCPServerID, expectedConfigVersion int64, cursor string) (mcpclient.ListResourceTemplatesResult, error) {
	spec, err := s.activeServerSpec(ctx, serverID, expectedConfigVersion)
	if err != nil {
		return mcpclient.ListResourceTemplatesResult{}, err
	}
	return s.manager.ListResourceTemplates(ctx, spec, cursor)
}

// ReadResource implements morningtool.MCPProvider.
func (s *Service) ReadResource(ctx context.Context, serverID base.MCPServerID, expectedConfigVersion int64, uri string, mode mcpclient.CallMode) (mcpclient.CallToolResult, error) {
	spec, err := s.activeServerSpec(ctx, serverID, expectedConfigVersion)
	if err != nil {
		return mcpclient.CallToolResult{}, err
	}
	return s.manager.ReadResourceForAgent(ctx, spec, uri, mode)
}

func toModelSnapshot(in mcpclient.Snapshot) model.MCPSnapshot {
	out := model.MCPSnapshot{
		ProtocolVersion:    in.ProtocolVersion,
		ServerName:         in.ServerName,
		ServerVersion:      in.ServerVersion,
		Instructions:       in.Instructions,
		ResourcesSupported: in.ResourcesSupported,
		Warnings:           slices.Clone(in.Warnings),
	}
	if len(in.Tools) > 0 {
		out.Tools = make([]model.MCPToolMeta, len(in.Tools))
		for i, t := range in.Tools {
			out.Tools[i] = model.MCPToolMeta{
				Name:         t.Name,
				Title:        t.Title,
				Description:  t.Description,
				InputSchema:  t.InputSchema,
				OutputSchema: t.OutputSchema,
				ReadOnlyHint: t.ReadOnlyHint,
			}
		}
	}
	if len(in.Resources) > 0 {
		out.Resources = make([]model.MCPResourceMeta, len(in.Resources))
		for i, r := range in.Resources {
			out.Resources[i] = model.MCPResourceMeta{
				URI:         r.URI,
				Name:        r.Name,
				Title:       r.Title,
				Description: r.Description,
				MIMEType:    r.MIMEType,
			}
		}
	}
	if len(in.ResourceTemplates) > 0 {
		out.ResourceTemplates = make([]model.MCPResourceTemplateMeta, len(in.ResourceTemplates))
		for i, rt := range in.ResourceTemplates {
			out.ResourceTemplates[i] = model.MCPResourceTemplateMeta{
				URITemplate: rt.URITemplate,
				Name:        rt.Name,
				Title:       rt.Title,
				Description: rt.Description,
				MIMEType:    rt.MIMEType,
			}
		}
	}
	return out
}
