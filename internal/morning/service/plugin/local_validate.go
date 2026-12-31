package plugin

import (
	"context"
	"encoding/json/jsontext"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/vibeidle/morning/internal/base/pluginview"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/plugin/scan"
	"github.com/vibeidle/morning/pkg/errors"
)

// LocalUIEntryValidation reports the dry-run Web bundle check for one declared UI page or panel entry.
type LocalUIEntryValidation struct {
	ID          string `json:"id"`
	Kind        string `json:"kind"`
	Slot        string `json:"slot,omitempty"`
	Entry       string `json:"entry"`
	BundleBytes int    `json:"bundleBytes"`
}

// LocalValidationResult summarizes an offline plugin package validation run.
type LocalValidationResult struct {
	Valid        bool                     `json:"valid"`
	Name         string                   `json:"name"`
	Version      string                   `json:"version,omitempty"`
	Permissions  []string                 `json:"permissions,omitempty"`
	RiskLevel    string                   `json:"riskLevel,omitempty"`
	Capabilities []string                 `json:"capabilities,omitempty"`
	UIDigest     string                   `json:"uiDigest,omitempty"`
	Tools        []string                 `json:"tools,omitempty"`
	Hooks        []string                 `json:"hooks,omitempty"`
	Pages        []string                 `json:"pages,omitempty"`
	Panels       []string                 `json:"panels,omitempty"`
	Actions      []string                 `json:"actions,omitempty"`
	UIEntries    []LocalUIEntryValidation `json:"uiEntries,omitempty"`
}

// ValidateLocalPackage reads a local plugin directory safely without following symlinks, validates its
// manifest and backend scripts, and dry-runs Web bundling for every declared UI page and panel.
func ValidateLocalPackage(ctx context.Context, directory string) (LocalValidationResult, error) {
	bundle, err := ReadDirectory(directory)
	if err != nil {
		return LocalValidationResult{}, err
	}
	return ValidateLocalBundle(ctx, bundle)
}

// InspectLocalPackage validates a local plugin directory offline and returns its full capability preview.
func InspectLocalPackage(ctx context.Context, directory string) (model.PluginPreview, error) {
	bundle, ignored, err := ReadDirectoryWithStats(directory)
	if err != nil {
		return model.PluginPreview{}, err
	}
	res, err := ValidateLocalBundle(ctx, bundle)
	if err != nil {
		return model.PluginPreview{}, err
	}
	return buildPluginPreview(bundle, bundleDigest(bundle), nil, res.UIDigest, ignored, scanBundle(bundle)), nil
}

const maxPreviewDocBytes = 256 << 10

func extractPreviewDocText(bundle model.PluginBundle, target string) string {
	if len(bundle.Files) == 0 {
		return ""
	}
	raw, ok := bundle.Files[target]
	if !ok {
		lowerTarget := strings.ToLower(target)
		for _, name := range slices.Sorted(maps.Keys(bundle.Files)) {
			if !strings.Contains(name, "/") && strings.ToLower(name) == lowerTarget {
				raw = bundle.Files[name]
				ok = true
				break
			}
		}
	}
	if !ok || len(raw) == 0 || len(raw) > maxPreviewDocBytes || !utf8.Valid(raw) {
		return ""
	}
	return string(raw)
}

func extractPreviewLocalizedReadmes(bundle model.PluginBundle) map[string]string {
	paths := bundle.LocalizedReadmePaths()
	if len(paths) == 0 {
		return nil
	}
	out := make(map[string]string, len(paths))
	for _, p := range paths {
		locale, ok := model.ParseLocalizedReadmeLocale(p)
		if !ok {
			continue
		}
		raw := bundle.Files[p]
		if len(raw) == 0 || len(raw) > maxPreviewDocBytes || !utf8.Valid(raw) {
			continue
		}
		out[locale] = string(raw)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func buildPluginPreview(bundle model.PluginBundle, digest string, source *model.PluginSource, uiDigest string, ignoredCount int, scanRes scan.Result) model.PluginPreview {
	manifest := bundle.Manifest
	approvedCaps := ExtractCapabilities(bundle, digest, scanRes, nil)
	var engines *model.PluginEngines
	if manifest.Engines != nil && strings.TrimSpace(manifest.Engines.Morning) != "" {
		engines = &model.PluginEngines{Morning: strings.TrimSpace(manifest.Engines.Morning)}
	}
	preview := model.PluginPreview{
		Name:                 manifest.Name,
		Version:              manifest.Version,
		Title:                manifest.DisplayTitle(),
		Titles:               maps.Clone(manifest.Titles),
		Digest:               digest,
		Engines:              engines,
		Permissions:          manifest.SortedPermissions(),
		RiskLevel:            manifest.RiskLevel(),
		Visibility:           manifest.EffectiveVisibility(),
		Description:          manifest.Description,
		Descriptions:         maps.Clone(manifest.Descriptions),
		Icon:                 manifest.Icon.Normalized(),
		Readme:               extractPreviewDocText(bundle, "README.md"),
		Readmes:              extractPreviewLocalizedReadmes(bundle),
		Changelog:            extractPreviewDocText(bundle, "CHANGELOG.md"),
		Capabilities:         manifest.Capabilities(),
		ApprovedCapabilities: &approvedCaps,
		Templates:            slices.Clone(manifest.Templates),
		UIDigest:             uiDigest,
		IgnoredFileCount:     ignoredCount,
		Domains:              slices.Clone(scanRes.Domains),
		Findings:             slices.Clone(scanRes.Findings),
	}
	if manifest.HasPermission(model.PluginPermExec) {
		preview.ExecWarning = model.PluginExecWarningMessage
	}
	if source != nil && source.Spec != "" {
		preview.Source = &model.PluginPreviewSource{
			Spec:      source.Spec,
			Revision:  source.Revision,
			Integrity: source.Integrity,
		}
	}
	for _, point := range slices.Sorted(maps.Keys(manifest.Hooks)) {
		h := manifest.Hooks[point]
		preview.Hooks = append(preview.Hooks, model.PluginPreviewHook{
			Point:   point,
			Order:   h.Order,
			OnError: h.OnError,
		})
	}
	for _, sk := range manifest.Skills {
		preview.Skills = append(preview.Skills, sk.ID)
	}
	if manifest.Automation != nil {
		for _, bot := range manifest.Automation.Bots {
			preview.Bots = append(preview.Bots, bot.Key)
		}
		for _, rule := range manifest.Automation.Rules {
			preview.Rules = append(preview.Rules, rule.Key)
		}
	}
	for _, toolName := range slices.Sorted(maps.Keys(manifest.Tools)) {
		t := manifest.Tools[toolName]
		preview.Tools = append(preview.Tools, model.PluginPreviewTool{
			Name:         toolName,
			ReadOnly:     t.ReadOnly,
			AgentVisible: t.IsAgentVisible(),
		})
	}
	if manifest.UI != nil {
		for _, page := range manifest.UI.Pages {
			preview.Pages = append(preview.Pages, model.PluginPreviewPage{
				ID:       page.ID,
				Title:    page.Title,
				Replaces: page.Replaces,
			})
		}
		for _, panel := range manifest.UI.Panels {
			preview.Panels = append(preview.Panels, model.PluginPreviewPanel{
				ID:           panel.ID,
				Slot:         panel.Slot,
				Title:        panel.Title,
				ChannelTypes: slices.Clone(panel.ChannelTypes),
			})
		}
		for _, action := range manifest.UI.Actions {
			preview.Actions = append(preview.Actions, model.PluginPreviewAction{
				ID:           action.ID,
				Placement:    action.Placement,
				Title:        action.Title,
				ChannelTypes: slices.Clone(action.ChannelTypes),
				Open:         action.Open,
				Run:          action.Run,
			})
		}
	}
	return preview
}

// ValidateLocalBundle validates a plugin bundle offline, including manifest rules, backend script bundling,
// template JSON shape, and dry-run Web bundling for every declared UI page and panel.
func ValidateLocalBundle(ctx context.Context, bundle model.PluginBundle) (LocalValidationResult, error) {
	if err := Validate(bundle); err != nil {
		return LocalValidationResult{}, err
	}
	if err := validateBoardFiles(bundle); err != nil {
		return LocalValidationResult{}, err
	}
	if _, err := bundleFunctions(ctx, bundle); err != nil {
		return LocalValidationResult{}, err
	}
	for _, tpl := range bundle.Manifest.Templates {
		raw := jsontext.Value(bundle.Files[tpl])
		if !raw.IsValid() || raw.Kind() != '{' {
			return LocalValidationResult{}, errors.ErrInvalidArgument.New("Template must be a valid JSON object: " + tpl)
		}
	}

	result := LocalValidationResult{
		Valid:        true,
		Name:         bundle.Manifest.Name,
		Version:      bundle.Manifest.Version,
		Permissions:  bundle.Manifest.SortedPermissions(),
		RiskLevel:    bundle.Manifest.RiskLevel(),
		Capabilities: bundle.Manifest.Capabilities(),
		Tools:        slices.Sorted(maps.Keys(bundle.Manifest.Tools)),
		Hooks:        slices.Sorted(maps.Keys(bundle.Manifest.Hooks)),
	}
	ui := bundle.Manifest.UI
	if ui == nil {
		return result, nil
	}
	for _, page := range ui.Pages {
		result.Pages = append(result.Pages, page.ID)
	}
	for _, panel := range ui.Panels {
		result.Panels = append(result.Panels, panel.ID)
	}
	for _, action := range ui.Actions {
		result.Actions = append(result.Actions, action.ID)
	}
	if !ui.HasViews() {
		return result, nil
	}

	pkgSnap, err := uiSnapshot(bundle)
	if err != nil {
		return LocalValidationResult{}, err
	}
	result.UIDigest = pkgSnap.digest

	for _, page := range ui.Pages {
		if page.Board != "" {
			result.UIEntries = append(result.UIEntries, LocalUIEntryValidation{
				ID:          page.ID,
				Kind:        "page",
				Entry:       page.Board,
				BundleBytes: len(pkgSnap.files[page.Board]),
			})
			continue
		}
		doc, err := pluginview.BundleWeb(ctx, pluginview.Snapshot{
			Entry: page.Entry,
			Files: pkgSnap.files,
		})
		if err != nil {
			return LocalValidationResult{}, errors.ErrInvalidArgument.Wrap(err, fmt.Sprintf("Cannot bundle ui.pages/%s (%s): %s", page.ID, page.Entry, err.Error()))
		}
		result.UIEntries = append(result.UIEntries, LocalUIEntryValidation{
			ID:          page.ID,
			Kind:        "page",
			Entry:       page.Entry,
			BundleBytes: doc.ByteSize(),
		})
	}
	for _, panel := range ui.Panels {
		doc, err := pluginview.BundleWeb(ctx, pluginview.Snapshot{
			Entry: panel.Entry,
			Files: pkgSnap.files,
		})
		if err != nil {
			return LocalValidationResult{}, errors.ErrInvalidArgument.Wrap(err, fmt.Sprintf("Cannot bundle ui.panels/%s (%s): %s", panel.ID, panel.Entry, err.Error()))
		}
		result.UIEntries = append(result.UIEntries, LocalUIEntryValidation{
			ID:          panel.ID,
			Kind:        "panel",
			Slot:        panel.Slot,
			Entry:       panel.Entry,
			BundleBytes: doc.ByteSize(),
		})
	}
	return result, nil
}
