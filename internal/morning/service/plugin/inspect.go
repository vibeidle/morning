package plugin

import (
	"context"
	"slices"
	"strings"

	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/id"
)

const (
	pluginBridgeAPIVersion = "1.0"
	maxInspectTables       = 200
)

var hostBridgePrimitives = []string{
	"morning.table.getSchema",
	"morning.table.queryWindow",
	"morning.table.queryStats",
	"morning.table.mutateRows",
	"morning.table.openRecord",
	"morning.api.get",
	"morning.api.post",
	"morning.call",
	"morning.kv.get",
	"morning.kv.list",
	"morning.kv.set",
	"morning.kv.patch",
	"morning.kv.delete",
	"morning.files.url",
	"morning.files.get",
	"morning.files.choose",
	"morning.files.upload",
	"morning.files.save",
	"morning.ui.setHeader",
	"morning.ui.onAction",
	"morning.ui.setHeight",
	"morning.ui.setRoute",
	"morning.ui.openPage",
	"morning.ui.askAssistant",
	"morning.ui.toast",
	"morning.ui.copyText",
	"morning.onEvent",
	"morning.onContext",
	"morning.onTheme",
	"morningKit.chart",
	".mk-table",
}

var hostBackendRuntimePrimitives = []string{
	"morning.call",
	"morning.http.fetch",
	"morning.kv.get",
	"morning.kv.list",
	"morning.kv.set",
	"morning.kv.patch",
	"morning.kv.delete",
	"morning.events.emit",
	"morning.events.list",
	"morning.notify.send",
	"morning.llm.generate",
	"morning.agent.run",
	"morning.exec.start",
	"morning.exec.wait",
	"morning.exec.kill",
	"morning.exec.list",
	"morning.exec.startService",
	"morning.exec.stopService",
	"morning.exec.listServices",
	"morning.views.post",
}

var hostThemeCSSVariables = []string{
	"--morning-background",
	"--morning-card",
	"--morning-muted",
	"--morning-hover",
	"--morning-popover",
	"--morning-foreground",
	"--morning-muted-foreground",
	"--morning-faint",
	"--morning-border",
	"--morning-border-subtle",
	"--morning-input",
	"--morning-ring",
	"--morning-primary",
	"--morning-primary-foreground",
	"--morning-success",
	"--morning-warning",
	"--morning-destructive",
	"--morning-radius-card",
	"--morning-radius-control",
}

// InspectRuntime returns a read-only summary of host slots, theme CSS variables, readable tables,
// bridge API version, and plugins scoped strictly to the caller's principal visibility.
func (s *Service) InspectRuntime(ctx context.Context) (model.PluginInspectResult, error) {
	ctx, principal, err := s.viewCallerContext(ctx)
	if err != nil {
		return model.PluginInspectResult{}, err
	}

	res := model.PluginInspectResult{
		BridgeAPIVersion:     pluginBridgeAPIVersion,
		BridgePrimitives:     slices.Clone(hostBridgePrimitives),
		BackendPrimitives:    slices.Clone(hostBackendRuntimePrimitives),
		AvailablePermissions: slices.Clone(model.AllPluginPermissions),
		Slots: model.PluginInspectSlots{
			PanelSlots:       slices.Clone(allowedPanelSlots),
			ActionPlacements: slices.Clone(allowedActionPlacements),
			ReplacesTargets:  []string{"channel:<type>", "entities", "library"},
		},
		ThemeCSSVariables: slices.Clone(hostThemeCSSVariables),
		ReadableTables:    []model.PluginInspectTable{},
		VisiblePlugins:    []model.PluginInspectPlugin{},
	}

	if s.store != nil && (principal.IsAdmin() || principal.CanReadLibrary()) {
		err = s.store.LibraryRead(ctx, func(tx *db.LibraryTx) error {
			matches, fErr := tx.FindNodesByKind("table", "", maxInspectTables)
			if fErr != nil {
				return fErr
			}
			for _, m := range matches {
				tbl := model.PluginInspectTable{
					ID:     string(m.NodeID),
					Path:   m.Path,
					Name:   strings.TrimSuffix(m.Name, ".data"),
					Fields: []model.PluginInspectTableField{},
				}
				if defRow, dErr := tx.Definition(m.NodeID); dErr == nil {
					if def, decErr := defRow.Definition.Decode[model.TableDefinition](); decErr == nil {
						if def.Name != "" {
							tbl.Name = def.Name
						}
						for _, f := range def.Fields {
							tbl.Fields = append(tbl.Fields, model.PluginInspectTableField{
								ID:      string(f.ID),
								Name:    f.Name,
								Kind:    f.Kind,
								Primary: f.Primary,
							})
						}
					}
				}
				res.ReadableTables = append(res.ReadableTables, tbl)
			}
			return nil
		})
		if err != nil {
			return model.PluginInspectResult{}, err
		}
	}

	rows, err := s.packages(ctx)
	if err != nil {
		return model.PluginInspectResult{}, err
	}
	for _, row := range rows {
		if !principal.IsAdmin() && !row.Enabled {
			continue
		}
		manifest, err := row.Manifest.Decode[model.PluginManifest]()
		if err != nil {
			continue
		}
		if row.Enabled && row.IsLiveDirectory() {
			if updatedRow, live, lErr := s.bundleEntry(ctx, row.Name, functionEntry{}); lErr == nil {
				row = updatedRow
				manifest = live.bundle.Manifest
			}
		}
		vis := row.EffectiveVisibility(manifest)
		if !principal.IsAdmin() && vis != model.PluginVisibilityAll {
			continue
		}
		item := model.PluginInspectPlugin{
			Name:        row.Name,
			Title:       manifest.DisplayTitle(),
			Description: manifest.Description,
			Version:     manifest.Version,
			Origin:      row.EffectiveOrigin(),
			Permissions: manifest.SortedPermissions(),
			RiskLevel:   manifest.RiskLevel(),
			Visibility:  vis,
			Enabled:     row.Enabled,
			ViewError:   s.getViewError(row.Name),
		}
		if principal.IsAdmin() {
			needsConfig, _ := s.evaluateConfigState(ctx, row, manifest)
			item.NeedsConfig = needsConfig
		}
		if manifest.UI != nil {
			for _, page := range manifest.UI.Pages {
				item.Pages = append(item.Pages, model.PluginInspectPage{
					ID:    page.ID,
					Title: page.Title,
					Board: page.Board != "",
				})
			}
		}
		res.VisiblePlugins = append(res.VisiblePlugins, item)
	}
	return res, nil
}

// MentionContext returns compact metadata and recent error diagnostics for a single plugin
// mentioned via @[name](morning://plugins/<name>) in Morning Chat, respecting caller visibility.
func (s *Service) MentionContext(ctx context.Context, name string) (model.PluginMentionContext, bool, error) {
	if !id.ValidPackageName(name) || strings.Contains(name, "/") {
		return model.PluginMentionContext{}, false, nil
	}
	ctx, principal, err := s.viewCallerContext(ctx)
	if err != nil {
		return model.PluginMentionContext{}, false, err
	}
	row, err := s.packageRow(ctx, name)
	if err != nil {
		if errors.Is(err, errors.ErrNotFound) {
			return model.PluginMentionContext{}, false, nil
		}
		return model.PluginMentionContext{}, false, err
	}
	if !principal.IsAdmin() && !row.Enabled {
		return model.PluginMentionContext{}, false, nil
	}
	manifest, err := row.Manifest.Decode[model.PluginManifest]()
	if err != nil {
		return model.PluginMentionContext{}, false, nil
	}
	digest := row.Digest
	if row.Enabled && row.IsLiveDirectory() {
		if updatedRow, live, lErr := s.bundleEntry(ctx, row.Name, functionEntry{}); lErr == nil {
			row = updatedRow
			manifest = live.bundle.Manifest
			digest = live.digest
		}
	}
	if !principal.IsAdmin() && row.EffectiveVisibility(manifest) != model.PluginVisibilityAll {
		return model.PluginMentionContext{}, false, nil
	}
	var pages []string
	if manifest.UI != nil {
		for _, page := range manifest.UI.Pages {
			pages = append(pages, page.ID)
		}
	}
	var recentErrors []string
	if principal.IsAdmin() {
		if entries, lErr := s.ListLogs(ctx, row.Name, 0, 50); lErr == nil {
			for i := len(entries) - 1; i >= 0 && len(recentErrors) < 5; i-- {
				if entries[i].Level == "error" {
					msg := entries[i].Message
					if entries[i].Location != "" {
						msg = entries[i].Location + ": " + msg
					}
					recentErrors = append(recentErrors, msg)
				}
			}
			slices.Reverse(recentErrors)
		}
	}
	return model.PluginMentionContext{
		Name:         row.Name,
		Origin:       row.EffectiveOrigin(),
		Version:      manifest.Version,
		Permissions:  manifest.SortedPermissions(),
		RiskLevel:    manifest.RiskLevel(),
		Enabled:      row.Enabled,
		Digest:       digest,
		Description:  manifest.Description,
		Pages:        pages,
		ViewError:    s.getViewError(row.Name),
		RecentErrors: recentErrors,
	}, true, nil
}
