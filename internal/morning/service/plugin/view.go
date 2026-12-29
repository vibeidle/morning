package plugin

import (
	"cmp"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"maps"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/pluginview"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

const (
	viewCacheEntries        = 64
	viewCacheBytes          = 64 << 20
	maxConcurrentViewBuilds = 4
	viewBuildFlightTimeout  = 30 * time.Second
	maxUISnapshotFiles      = 1024
	maxUISnapshotFileBytes  = 8 << 20
	maxUISnapshotBytes      = model.MaxPluginBundleBytes
)

var errViewChanged = errors.Define("plugin.view_changed", errors.Conflict, "Plugin view changed; reload it", "Reload the view to use the installed version.")

type uiPackageSnapshot struct {
	files  map[string][]byte
	digest string
}

func isHiddenOrExcludedUIPath(p string) bool {
	if p == "plugin.json" || strings.HasPrefix(p, "tools/") || strings.HasPrefix(p, "hooks/") {
		return true
	}
	for segment := range strings.SplitSeq(p, "/") {
		if strings.HasPrefix(segment, ".") || segment == "node_modules" {
			return true
		}
	}
	return false
}

var (
	uiHTMLAttrRefPattern  = regexp.MustCompile(`(?i)\b(?:src|href)\s*=\s*["']([^"']+)["']`)
	uiScriptImportPattern = regexp.MustCompile(`(?m)(?:\b(?:import|export)\b[^"'` + "`" + `;]*?\bfrom\s*|\bimport\s*\(\s*|\bimport\s+|\brequire\s*\(\s*)["'](\.\.?/[^"']+)["']`)
	uiCSSRefPattern       = regexp.MustCompile(`(?i)(?:@import\s+(?:url\(\s*)?|url\(\s*)["']?([^"')]+)["']?\s*\)?`)
)

func bundleHasBackendScripts(m model.PluginManifest) bool {
	if len(m.Tools) > 0 || len(m.Hooks) > 0 || m.HasServer() {
		return true
	}
	if m.Automation != nil {
		for _, r := range m.Automation.Rules {
			if r.Action.Kind == "script" && r.Action.Script != "" {
				return true
			}
		}
	}
	return false
}

func resolveBundleRelativeFile(files map[string][]byte, importer, spec string) string {
	trimmed := strings.TrimSpace(spec)
	if trimmed == "" || strings.HasPrefix(trimmed, "http://") || strings.HasPrefix(trimmed, "https://") || strings.HasPrefix(trimmed, "data:") || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "/") {
		return ""
	}
	if idx := strings.IndexAny(trimmed, "?#"); idx >= 0 {
		trimmed = trimmed[:idx]
	}
	if trimmed == "" {
		return ""
	}
	joined := path.Clean(path.Join(path.Dir(importer), trimmed))
	if !validPath(joined) {
		return ""
	}
	for _, candidate := range []string{
		joined,
		joined + ".ts",
		joined + ".tsx",
		joined + ".js",
		joined + ".jsx",
		joined + ".mjs",
		joined + ".mts",
		joined + ".json",
		joined + ".css",
		path.Join(joined, "index.ts"),
		path.Join(joined, "index.tsx"),
		path.Join(joined, "index.js"),
		path.Join(joined, "index.jsx"),
	} {
		if _, ok := files[candidate]; ok {
			return candidate
		}
	}
	return ""
}

func uiDependencyFiles(b model.PluginBundle, explicit map[string]struct{}) map[string]bool {
	visited := make(map[string]bool, len(explicit))
	queue := make([]string, 0, len(explicit))
	enqueue := func(p string) {
		if p == "" || visited[p] {
			return
		}
		if _, ok := b.Files[p]; !ok {
			return
		}
		visited[p] = true
		queue = append(queue, p)
	}
	for name := range explicit {
		enqueue(name)
	}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		raw := string(b.Files[cur])
		switch strings.ToLower(path.Ext(cur)) {
		case ".html", ".htm":
			for _, m := range uiHTMLAttrRefPattern.FindAllStringSubmatch(raw, -1) {
				enqueue(resolveBundleRelativeFile(b.Files, cur, m[1]))
			}
			for _, m := range uiScriptImportPattern.FindAllStringSubmatch(raw, -1) {
				enqueue(resolveBundleRelativeFile(b.Files, cur, m[1]))
			}
		case ".js", ".jsx", ".ts", ".tsx", ".mjs", ".mts", ".cjs":
			for _, m := range uiScriptImportPattern.FindAllStringSubmatch(raw, -1) {
				enqueue(resolveBundleRelativeFile(b.Files, cur, m[1]))
			}
		case ".css":
			for _, m := range uiCSSRefPattern.FindAllStringSubmatch(raw, -1) {
				enqueue(resolveBundleRelativeFile(b.Files, cur, m[1]))
			}
		}
	}
	return visited
}

// uiSnapshot collects all explicit and auto-discovered UI files for the package and computes one whole-package digest,
// excluding files exclusively depended on by backend entries (tools, hooks, ui.server, rule scripts) while retaining
// shared dependencies referenced by UI pages/panels (M8).
func uiSnapshot(b model.PluginBundle) (uiPackageSnapshot, error) {
	var backendDeps map[string]bool
	if bundleHasBackendScripts(b.Manifest) {
		if deps, err := backendDependencyFiles(context.Background(), b); err == nil {
			backendDeps = deps
		}
	}
	return uiSnapshotWithBackendDeps(b, backendDeps)
}

func uiSnapshotWithBackendDeps(b model.PluginBundle, backendDeps map[string]bool) (uiPackageSnapshot, error) {
	ui := b.Manifest.UI
	if !ui.HasViews() {
		return uiPackageSnapshot{}, errors.ErrNotFound.New("Package has no UI views")
	}
	explicit := map[string]struct{}{}
	for _, page := range ui.Pages {
		if target := cmp.Or(page.Entry, page.Board); target != "" {
			explicit[target] = struct{}{}
		}
		for _, asset := range page.Assets {
			explicit[asset] = struct{}{}
		}
	}
	for _, panel := range ui.Panels {
		explicit[panel.Entry] = struct{}{}
		for _, asset := range panel.Assets {
			explicit[asset] = struct{}{}
		}
	}
	uiReferenced := uiDependencyFiles(b, explicit)
	backendFiles := map[string]struct{}{}
	for dep := range backendDeps {
		backendFiles[dep] = struct{}{}
	}
	for _, t := range b.Manifest.Tools {
		backendFiles[t.Script] = struct{}{}
	}
	for _, hook := range b.Manifest.Hooks {
		backendFiles[hook.Script] = struct{}{}
	}
	if b.Manifest.HasServer() {
		backendFiles[b.Manifest.UI.Server.Entry] = struct{}{}
	}
	if b.Manifest.Automation != nil {
		for _, bot := range b.Manifest.Automation.Bots {
			if bot.Soul != "" {
				backendFiles[bot.Soul] = struct{}{}
			}
		}
		for _, rule := range b.Manifest.Automation.Rules {
			if rule.Action.Kind == "script" && rule.Action.Script != "" {
				backendFiles[rule.Action.Script] = struct{}{}
			}
		}
	}
	for _, sk := range b.Manifest.Skills {
		if sk.File != "" {
			backendFiles[sk.File] = struct{}{}
		}
	}
	for _, tpl := range b.Manifest.Templates {
		backendFiles[tpl] = struct{}{}
	}
	for _, doc := range b.EffectiveDocs() {
		backendFiles[doc] = struct{}{}
	}

	files := make(map[string][]byte, len(explicit))
	totalBytes := 0
	addFile := func(name string, data []byte) error {
		if _, exists := files[name]; exists {
			return nil
		}
		if len(files) >= maxUISnapshotFiles {
			return errors.ErrResourceExhausted.New("UI snapshot exceeds maximum file count")
		}
		if len(data) > maxUISnapshotFileBytes {
			return errors.ErrResourceExhausted.New("UI snapshot file exceeds size limit: " + name)
		}
		totalBytes += len(data)
		if totalBytes > maxUISnapshotBytes {
			return errors.ErrResourceExhausted.New("UI snapshot exceeds total size limit")
		}
		files[name] = data
		return nil
	}

	for _, name := range slices.Sorted(maps.Keys(explicit)) {
		data, ok := b.Files[name]
		if !ok {
			return uiPackageSnapshot{}, errors.ErrNotFound.New("Declared view file is missing: " + name)
		}
		if err := addFile(name, data); err != nil {
			return uiPackageSnapshot{}, err
		}
	}

	for _, name := range slices.Sorted(maps.Keys(b.Files)) {
		if _, ok := explicit[name]; ok {
			continue
		}
		if _, isBackend := backendFiles[name]; isBackend && !uiReferenced[name] {
			continue
		}
		if isHiddenOrExcludedUIPath(name) || path.Ext(name) == ".data" {
			continue
		}
		if err := addFile(name, b.Files[name]); err != nil {
			return uiPackageSnapshot{}, err
		}
	}

	sum := sha256.New()
	pages := slices.Clone(ui.Pages)
	slices.SortFunc(pages, func(a, b model.PluginUIPage) int { return cmp.Compare(a.ID, b.ID) })
	for _, page := range pages {
		target := cmp.Or(page.Entry, page.Board)
		fmt.Fprintf(sum, "page:%d:%s:%d:%s\n", len(page.ID), page.ID, len(target), target)
	}
	panels := slices.Clone(ui.Panels)
	slices.SortFunc(panels, func(a, b model.PluginUIPanel) int { return cmp.Compare(a.ID, b.ID) })
	for _, panel := range panels {
		fmt.Fprintf(sum, "panel:%d:%s:%d:%s:%s\n", len(panel.ID), panel.ID, len(panel.Entry), panel.Entry, panel.Slot)
	}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		data := files[name]
		fmt.Fprintf(sum, "file:%d:%s:%d:", len(name), name, len(data))
		sum.Write(data)
	}
	return uiPackageSnapshot{files: files, digest: hex.EncodeToString(sum.Sum(nil))}, nil
}

func (s *Service) viewCallerContext(ctx context.Context) (context.Context, *auth.Principal, error) {
	p := auth.FromContext(ctx)
	if p == nil {
		if s.catalog == nil {
			return ctx, nil, errors.ErrUnauthenticated
		}
		var err error
		ctx, _, err = s.adminContext(ctx)
		if err != nil {
			return ctx, nil, err
		}
		return ctx, auth.FromContext(ctx), nil
	}
	if p.IsAdmin() {
		if s.catalog != nil {
			if nextCtx, _, err := s.adminContext(ctx); err == nil {
				return nextCtx, auth.FromContext(nextCtx), nil
			} else if !errors.Is(err, errors.ErrUnauthenticated) {
				return ctx, nil, err
			}
		}
		return ctx, p, nil
	}
	if !p.CanViewWorkspacePlugins() {
		return ctx, nil, errors.ErrPermissionDenied.New("Workspace view access is required")
	}
	return ctx, p, nil
}

// CheckActive verifies that the named plugin package is installed and enabled.
func (s *Service) CheckActive(ctx context.Context, name string) error {
	_, err := s.ResolveViewPackage(ctx, name)
	return err
}

// ResolveViewPackage verifies that the named plugin package is installed and enabled, and returns
// its live manifest and own template table bindings from plugin_template_bindings (C6).
func (s *Service) ResolveViewPackage(ctx context.Context, name string) (model.PluginViewPackage, error) {
	admitted, err := s.admitCall(ctx, name, false)
	if err != nil {
		return model.PluginViewPackage{}, err
	}
	defer admitted.release()
	row, err := s.packageRow(admitted.ctx, name)
	if err != nil {
		return model.PluginViewPackage{}, admittedCause(admitted.ctx, err)
	}
	if !row.Enabled {
		return model.PluginViewPackage{}, errors.ErrPermissionDenied.New("Plugin is disabled")
	}
	manifest, err := row.Manifest.Decode[model.PluginManifest]()
	if err != nil {
		return model.PluginViewPackage{}, err
	}
	if row.IsLiveDirectory() {
		updatedRow, live, err := s.acceptedBundleEntry(admitted.ctx, row, functionEntry{}, admitted.cached, admitted.gen)
		if err != nil {
			if errors.Is(err, ErrApprovalRequired) {
				return model.PluginViewPackage{}, err
			}
		} else {
			row = updatedRow
			manifest = live.bundle.Manifest
		}
	} else if !row.Builtin && !s.autoApproveEnabled() {
		if diskBundle, diskDigest, err := s.readBundleWithDigest(row); err == nil {
			var handlers map[string]model.PluginUIServerHandler
			if diskBundle.Manifest.HasServer() {
				if res, bErr := bundleBackend(admitted.ctx, diskBundle); bErr == nil {
					handlers = res.serverHandlers
				}
			}
			if err := s.checkCapabilitiesApproved(row, diskBundle, diskDigest, handlers); err != nil {
				return model.PluginViewPackage{}, err
			}
		}
	}
	if row.IsLiveDirectory() {
		s.renewWatch(name)
	}
	tableIDs := map[base.WorkspaceNodeID]bool{}
	if s.store != nil {
		err = s.store.WorkspaceRead(admitted.ctx, func(tx *db.WorkspaceTx) error {
			bindings, err := tx.PluginTemplates(name, "")
			if err != nil {
				return err
			}
			for _, b := range bindings {
				if b.TableNodeID != "" {
					tableIDs[b.TableNodeID] = true
				}
			}
			return nil
		})
		if err != nil {
			return model.PluginViewPackage{}, err
		}
	}
	return model.PluginViewPackage{
		Row:              row,
		Manifest:         manifest,
		Permissions:      manifest.PermissionSet(),
		TemplateTableIDs: tableIDs,
	}, nil
}

// EffectiveVisibility returns the effective visibility ("admin" or "workspace") for an installed or built-in package.
func (s *Service) EffectiveVisibility(ctx context.Context, name string) (string, error) {
	row, err := s.packageRow(ctx, name)
	if err != nil {
		if errors.Is(err, errors.ErrNotFound) {
			return model.PluginVisibilityAdmin, nil
		}
		return "", err
	}
	if !row.Enabled {
		return model.PluginVisibilityAdmin, nil
	}
	manifest, err := row.Manifest.Decode[model.PluginManifest]()
	if err != nil {
		return model.PluginVisibilityAdmin, nil
	}
	return row.EffectiveVisibility(manifest), nil
}

// ListViewCatalog returns minimal UI metadata for enabled packages visible to the caller's principal.
// Non-administrators receive only workspace-visible packages without admin configuration or writeOnly metadata.
func (s *Service) ListViewCatalog(ctx context.Context) ([]model.PluginViewCatalogItem, error) {
	ctx, principal, err := s.viewCallerContext(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := s.packages(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]model.PluginViewCatalogItem, 0, len(rows))
	for _, row := range rows {
		if !row.Enabled {
			continue
		}
		manifest, err := row.Manifest.Decode[model.PluginManifest]()
		if err != nil {
			continue
		}
		var cached *cachedBundle
		fallbackUIDigest := ""
		viewErrMsg := s.getViewError(row.Name)
		if updatedRow, live, err := s.bundleEntry(ctx, row.Name, functionEntry{}); err == nil {
			if row.IsLiveDirectory() && live.bundle.Manifest.UI.HasViews() && viewErrMsg != "" {
				if uiSnap, builtDocs, buildErr := s.validateViewBundle(ctx, live.bundle); buildErr == nil {
					row = updatedRow
					manifest = live.bundle.Manifest
					cached = live
					s.recordLastGoodUI(row.Name, live.bundle, uiSnap, builtDocs)
					s.clearViewError(row.Name)
					viewErrMsg = ""
				} else {
					viewErrMsg = formatWatchError(buildErr)
					s.setViewError(row.Name, viewErrMsg)
					if lastGood, ok := s.getLastGoodUI(row.Name); ok {
						manifest = lastGood.bundle.Manifest
						fallbackUIDigest = lastGood.uiSnap.digest
					}
				}
			} else {
				row = updatedRow
				manifest = live.bundle.Manifest
				cached = live
				if row.IsLiveDirectory() && !live.bundle.Manifest.UI.HasViews() {
					s.clearViewError(row.Name)
					viewErrMsg = ""
				}
			}
		} else if errors.Is(err, ErrApprovalRequired) {
			continue
		} else if row.IsLiveDirectory() {
			viewErrMsg = formatWatchError(err)
			s.setViewError(row.Name, viewErrMsg)
			if lastGood, ok := s.getLastGoodUI(row.Name); ok {
				manifest = lastGood.bundle.Manifest
				fallbackUIDigest = lastGood.uiSnap.digest
			}
		}
		if !manifest.UI.HasUI() {
			continue
		}
		vis := row.EffectiveVisibility(manifest)
		if !principal.IsAdmin() && vis != model.PluginVisibilityWorkspace {
			continue
		}
		summary := projectUISummary(manifest.UI)
		if cached != nil && manifest.UI.HasViews() {
			if snap, err := cached.uiSnapshot(); err == nil {
				summary.Digest = snap.digest
			}
		} else if fallbackUIDigest != "" {
			summary.Digest = fallbackUIDigest
		}
		if !principal.IsAdmin() && len(summary.Actions) > 0 {
			filtered := make([]model.PluginUIActionSummary, 0, len(summary.Actions))
			for _, act := range summary.Actions {
				if act.Run != "" {
					if cached == nil {
						continue
					}
					h, ok := cached.serverHandlers[act.Run]
					if !ok || !h.ViewerCallable {
						continue
					}
				}
				filtered = append(filtered, act)
			}
			summary.Actions = filtered
		}
		out = append(out, model.PluginViewCatalogItem{
			Name:           row.Name,
			Title:          manifest.DisplayTitle(),
			Titles:         maps.Clone(manifest.Titles),
			Icon:           manifest.Icon.Normalized(),
			Description:    manifest.Description,
			Descriptions:   maps.Clone(manifest.Descriptions),
			Version:        manifest.Version,
			Permissions:    manifest.SortedPermissions(),
			RiskLevel:      manifest.RiskLevel(),
			Visibility:     vis,
			Origin:         row.EffectiveOrigin(),
			UI:             summary,
			PinnedPages:    filterEffectivePinnedPages(manifest.UI, decodePinnedPages(row.PinnedPagesJSON)),
			AcceptedMounts: filterEffectiveAcceptedMounts(manifest.UI, decodeAcceptedMounts(row.AcceptedMountsJSON)),
			ViewError:      viewErrMsg,
		})
	}
	return out, nil
}

// ListViewCatalogWithOrder returns the view catalog along with sidebarOrder from plugin.settings.
func (s *Service) ListViewCatalogWithOrder(ctx context.Context) (model.PluginViewCatalogResult, error) {
	items, err := s.ListViewCatalog(ctx)
	if err != nil {
		return model.PluginViewCatalogResult{}, err
	}
	settings := s.loadPluginSettings(ctx)
	return model.PluginViewCatalogResult{
		Items:        items,
		SidebarOrder: settings.SidebarOrder,
	}, nil
}

// viewBundle loads the enabled package under admission tracking so it cannot observe a half-published update.
func (s *Service) viewBundle(ctx context.Context, name string) (model.PluginPackage, *cachedBundle, error) {
	admitted, err := s.admitCall(ctx, name, false)
	if err != nil {
		return model.PluginPackage{}, nil, err
	}
	defer admitted.release()
	row, cached, err := s.loadBundleEntry(admitted.ctx, name, functionEntry{}, admitted.cached, admitted.gen)
	if err == nil && !cached.bundle.Manifest.UI.HasViews() {
		err = errors.ErrNotFound.New("Package has no UI views")
	}
	return row, cached, err
}

func (s *Service) doViewBuild(ctx context.Context, key string, fn func(context.Context) (*pluginview.PreparedDocument, error)) (*pluginview.PreparedDocument, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ch := s.viewFlights.DoChan(key, func() (any, error) {
		flightCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), viewBuildFlightTimeout)
		defer cancel()
		select {
		case s.viewBuildSem <- struct{}{}:
			defer func() { <-s.viewBuildSem }()
		case <-flightCtx.Done():
			return nil, flightCtx.Err()
		}
		return fn(flightCtx)
	})
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case res := <-ch:
		if res.Err != nil {
			return nil, res.Err
		}
		return res.Val.(*pluginview.PreparedDocument), nil
	}
}

// ViewDocument returns the pre-split bundled document of one declared page or panel whose whole-package UI digest is sha.
// Every request rechecks viewer authority, package visibility, and the current package; a changed UI snapshot returns plugin_view_changed.
// Concurrent cold builds are deduplicated per (package, entryID, digest) and bounded by a concurrency semaphore and LRU byte cache.
func (s *Service) ViewDocument(ctx context.Context, name, entryID, sha, reference string) (*pluginview.PreparedDocument, error) {
	ctx, principal, err := s.viewCallerContext(ctx)
	if err != nil {
		return nil, err
	}
	row, cached, err := s.viewBundle(ctx, name)
	if err != nil {
		if !errors.Is(err, ErrApprovalRequired) {
			if liveRow, rowErr := s.packageRow(ctx, name); rowErr == nil && liveRow.Enabled && liveRow.IsLiveDirectory() {
				if lastGood, ok := s.getLastGoodUI(name); ok && subtle.ConstantTimeCompare([]byte(lastGood.uiSnap.digest), []byte(sha)) == 1 && (!errors.Is(err, errors.ErrPermissionDenied) || (len(lastGood.bundle.Manifest.Tools) == 0 && !lastGood.bundle.Manifest.HasServer())) {
					if !principal.IsAdmin() && liveRow.EffectiveVisibility(lastGood.bundle.Manifest) != model.PluginVisibilityWorkspace {
						return nil, errors.ErrPermissionDenied.New("Administrator access is required for this plugin")
					}
					s.setViewError(name, formatWatchError(err))
					if doc, ok := lastGood.docs[entryID]; ok && doc != nil {
						return doc, nil
					}
					if doc, ok := s.documents.Get(name + "\x00" + entryID + "\x00" + lastGood.uiSnap.digest); ok {
						return doc, nil
					}
				}
			}
		}
		if !principal.IsAdmin() && (errors.Is(err, errors.ErrNotFound) || errors.Is(err, errors.ErrUnavailable)) {
			return nil, errors.ErrPermissionDenied.New("Administrator access is required for this plugin")
		}
		return nil, err
	}
	bundle := cached.bundle
	if !principal.IsAdmin() && row.EffectiveVisibility(bundle.Manifest) != model.PluginVisibilityWorkspace {
		return nil, errors.ErrPermissionDenied.New("Administrator access is required for this plugin")
	}
	if row.IsLiveDirectory() {
		s.renewWatch(name)
	}
	entryPath, _, isPage, ok := bundle.Manifest.UI.Entry(entryID)
	if !ok {
		return nil, errors.ErrNotFound.New("Declared UI entry not found: " + entryID)
	}
	if entryPath == "" {
		return nil, errors.ErrInvalidArgument.New("Declarative board page does not serve an HTML view document: " + entryID)
	}
	pkgSnap, err := cached.uiSnapshot()
	if err != nil {
		return nil, err
	}
	if subtle.ConstantTimeCompare([]byte(pkgSnap.digest), []byte(sha)) != 1 {
		if row.IsLiveDirectory() {
			if lastGood, ok := s.getLastGoodUI(name); ok && subtle.ConstantTimeCompare([]byte(lastGood.uiSnap.digest), []byte(sha)) == 1 {
				if doc, ok := lastGood.docs[entryID]; ok && doc != nil && s.getViewError(name) != "" {
					return doc, nil
				}
			}
		}
		return nil, errViewChanged
	}
	if reference != "" {
		if !isPage {
			return nil, errors.ErrInvalidArgument.New("References are supported only on UI pages")
		}
		selection, err := parseViewReference(name, entryID, reference, bundle.Manifest.UI)
		if err == nil {
			err = s.checkViewPool(ctx, row, selection)
		}
		if err != nil {
			return nil, err
		}
	}
	cacheKey := name + "\x00" + entryID + "\x00" + pkgSnap.digest
	if document, ok := s.documents.Get(cacheKey); ok {
		if row.IsLiveDirectory() {
			s.recordLastGoodDoc(name, entryID, bundle, pkgSnap, document)
		}
		return document, nil
	}
	snapshot := pluginview.Snapshot{
		Entry: entryPath,
		Files: pkgSnap.files,
	}
	buildFn := s.viewBundleFn
	if buildFn == nil {
		buildFn = pluginview.BundleWeb
	}
	document, err := s.doViewBuild(ctx, cacheKey, func(buildCtx context.Context) (*pluginview.PreparedDocument, error) {
		if document, ok := s.documents.Get(cacheKey); ok {
			return document, nil
		}
		document, err := buildFn(buildCtx, snapshot)
		if err != nil {
			s.RecordViewLog(name, entryID, "error", "", err.Error())
			return nil, errors.ErrInvalidArgument.Wrap(err, "Cannot bundle Web plugin view: "+err.Error())
		}
		s.documents.Add(cacheKey, document)
		return document, nil
	})
	if err != nil {
		if row.IsLiveDirectory() {
			s.setViewError(name, formatWatchError(err))
			if lastGood, ok := s.getLastGoodUI(name); ok {
				if doc, ok := lastGood.docs[entryID]; ok && doc != nil {
					return doc, nil
				}
			}
		}
		return nil, err
	}
	if row.IsLiveDirectory() {
		s.recordLastGoodDoc(name, entryID, bundle, pkgSnap, document)
	}
	return document, nil
}

func parseViewReference(name, expectedPageID, reference string, ui *model.PluginUI) (*model.PluginViewReference, error) {
	uri, err := url.Parse(reference)
	if err != nil || uri.Scheme != "morning" || uri.Host != "plugins" || uri.User != nil || uri.RawQuery != "" || uri.ForceQuery || strings.Contains(reference, "#") {
		return nil, errors.ErrInvalidArgument.New("Invalid plugin view reference")
	}
	parts := strings.Split(strings.TrimPrefix(uri.EscapedPath(), "/"), "/")
	for index := range parts {
		parts[index], err = url.PathUnescape(parts[index])
		if err != nil {
			return nil, errors.ErrInvalidArgument.New("Invalid plugin view path segment")
		}
	}
	if len(parts) < 4 || parts[0] != name || parts[1] != "pages" || !uiIDPattern.MatchString(parts[2]) || base.WorkspaceNodeID(parts[3]).Validate() != nil {
		return nil, errors.ErrInvalidArgument.New("Invalid plugin, page or pool in view reference")
	}
	pageID := parts[2]
	if expectedPageID != "" && pageID != expectedPageID {
		return nil, errors.ErrInvalidArgument.New("Reference page does not match requested page")
	}
	_, declaration, isPage, ok := ui.Entry(pageID)
	if !ok || !isPage {
		return nil, errors.ErrInvalidArgument.New("Reference page is not declared in plugin ui.pages")
	}
	segments := parts[4:]
	if declaration != nil {
		schema, err := agenttool.CompileSchema(declaration)
		if err != nil {
			return nil, err
		}
		raw, err := json.Marshal(segments)
		if err != nil {
			return nil, err
		}
		if err := agenttool.ValidateJSON(schema, raw); err != nil {
			return nil, err
		}
	} else if len(segments) != 0 {
		return nil, errors.ErrInvalidArgument.New("Package page does not declare a parameterized view reference")
	}
	return &model.PluginViewReference{PageID: pageID, PoolNodeID: base.WorkspaceNodeID(parts[3]), Segments: segments}, nil
}

func (s *Service) checkViewPool(ctx context.Context, row model.PluginPackage, reference *model.PluginViewReference) error {
	return s.store.WorkspaceRead(ctx, func(tx *db.WorkspaceTx) error {
		if row.PoolNodeID == "" {
			return ErrTargetMissing
		}
		node, err := tx.Node(model.WorkspaceTarget{Ref: &model.WorkspaceBinding{NodeID: row.PoolNodeID}})
		if err != nil {
			return missingTarget(err)
		}
		if node.ID != reference.PoolNodeID || node.Kind != "directory" {
			return ErrTargetMissing
		}
		return nil
	})
}

// PluginViewCallTimeout is the default execution budget for plugin view capability calls.
const PluginViewCallTimeout = 185 * time.Second

func serverHandlerTool(entry string, h model.PluginUIServerHandler) model.PluginTool {
	inputSchema := h.InputSchema
	if len(inputSchema) == 0 {
		inputSchema = jsontext.Value(`{"type":"object"}`)
	}
	return model.PluginTool{
		Description:  h.Description,
		Script:       entry,
		InputSchema:  inputSchema,
		OutputSchema: h.OutputSchema,
		ReadOnly:     h.ReadOnly,
		RedactInput:  h.RedactInput,
	}
}

// CallView runs one ui.server handler for an authorized viewer without any view session.
// Non-administrators additionally require a workspace-visible package and explicit viewerCallable: true.
// Each call rechecks the package lifecycle and the optional reference.
func (s *Service) CallView(ctx context.Context, name, operation, reference string, args jsontext.Value) (string, error) {
	viewScope := model.ViewScopeFromContext(ctx)
	ctx, cancelTimeout := context.WithTimeout(ctx, PluginViewCallTimeout)
	defer cancelTimeout()
	ctx, principal, err := s.viewCallerContext(ctx)
	if err != nil {
		return "", err
	}
	if !ValidServerExportName(operation) {
		return "", errors.ErrInvalidArgument.New("Invalid ui.server handler name: " + operation)
	}
	admitted, err := s.admitCall(ctx, name, false)
	if err != nil {
		return "", err
	}
	defer admitted.release()
	ctx = admitted.ctx
	row, cached, err := s.loadBundleEntry(ctx, name, functionEntry{}, admitted.cached, admitted.gen)
	if err == nil && !cached.bundle.Manifest.UI.HasUI() {
		err = errors.ErrNotFound.New("Package has no UI views")
	}
	if err == nil && !principal.IsAdmin() && row.EffectiveVisibility(cached.bundle.Manifest) != model.PluginVisibilityWorkspace {
		err = errors.ErrPermissionDenied.New("Administrator access is required for this plugin")
	}
	var handler model.PluginUIServerHandler
	if err == nil {
		if !cached.bundle.Manifest.HasServer() {
			err = errors.ErrPermissionDenied.New("Plugin does not declare ui.server")
		} else if cached.serverHandlersErr != nil {
			err = cached.serverHandlersErr
		} else {
			var exists bool
			handler, exists = cached.serverHandlers[operation]
			if !exists {
				err = errors.ErrNotFound.New("ui.server handler not found: " + operation)
			} else if !principal.IsAdmin() && !handler.ViewerCallable {
				err = errors.ErrPermissionDenied.New("Non-admin view calls require explicit viewerCallable: true")
			} else if viewScope != nil && !viewScope.SlotWritable() && !handler.ReadOnly {
				err = errors.ErrPermissionDenied.New("Read-only view scope cannot call non-read-only ui.server handler")
			}
		}
	}
	if err != nil {
		if !principal.IsAdmin() && (errors.Is(err, errors.ErrNotFound) || errors.Is(err, errors.ErrUnavailable)) {
			return "", errors.ErrPermissionDenied.New("Administrator access is required for this plugin")
		}
		return "", err
	}
	bundle := cached.bundle
	if !principal.IsAdmin() && viewScope == nil {
		pkg, resolveErr := s.ResolveViewPackage(ctx, name)
		if resolveErr != nil {
			if errors.Is(resolveErr, errors.ErrNotFound) || errors.Is(resolveErr, errors.ErrUnavailable) {
				return "", errors.ErrPermissionDenied.New("Administrator access is required for this plugin")
			}
			return "", resolveErr
		}
		pkgRow := pkg.Row
		pkgManifest := pkg.Manifest
		viewScope = &model.ViewScope{
			Kind:             model.ViewScopeKindPlugin,
			ID:               name,
			Principal:        principal,
			PackageRow:       &pkgRow,
			Manifest:         &pkgManifest,
			Permissions:      pkg.Permissions,
			TemplateTableIDs: pkg.TemplateTableIDs,
		}
		ctx = model.WithViewScope(ctx, viewScope)
	}
	if row.IsLiveDirectory() {
		s.renewWatch(name)
	}
	var selection *model.PluginViewReference
	if reference != "" {
		selection, err = parseViewReference(name, "", reference, bundle.Manifest.UI)
		if err == nil {
			err = s.checkViewPool(ctx, row, selection)
		}
		if err != nil {
			return "", admittedCause(ctx, err)
		}
	}
	snapshot := model.PluginSnapshot{
		Package:       name,
		Epoch:         row.Epoch,
		Name:          functionName(name, operation),
		ServerHandler: operation,
		Surface:       viewSurface,
		Tool:          serverHandlerTool(bundle.Manifest.UI.Server.Entry, handler),
		Config:        jsontext.Value("{}"),
	}
	snapshot.Pool.NodeID = row.PoolNodeID
	accepted, err := s.bind(ctx, snapshot, args, packageRequiresPool(row, bundle.Manifest))
	if err != nil {
		return "", admittedCause(ctx, err)
	}
	if selection != nil && accepted.Pool.NodeID != selection.PoolNodeID {
		return "", ErrTargetMissing
	}
	accepted.View = selection
	result, err := s.Run(ctx, accepted, nil)
	return string(result.Output), err
}
