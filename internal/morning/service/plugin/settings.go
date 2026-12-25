package plugin

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/id"
)

func normalizePluginSettings(raw model.PluginSettings) model.PluginSettings {
	checkUpdates := raw.EffectiveCheckUpdatesEnabled()
	pinDefault := raw.EffectivePinNewPagesDefault()
	out := model.PluginSettings{
		CheckUpdatesEnabled: &checkUpdates,
		DefaultAutoUpdate:   raw.EffectiveDefaultAutoUpdate(),
		PinNewPagesDefault:  &pinDefault,
		SidebarOrder:        slices.Clone(raw.SidebarOrder),
		ReplacementOrder:    maps.Clone(raw.ReplacementOrder),
	}
	if out.SidebarOrder == nil {
		out.SidebarOrder = []string{}
	}
	if out.ReplacementOrder == nil {
		out.ReplacementOrder = map[string][]string{}
	}
	return out
}

func (s *Service) loadPluginSettings(ctx context.Context) model.PluginSettings {
	if s == nil || s.store == nil {
		return normalizePluginSettings(model.PluginSettings{})
	}
	val, err := s.store.Setting(ctx, model.SettingPluginSettings)
	if err != nil || val == nil || strings.TrimSpace(val.Value) == "" {
		return normalizePluginSettings(model.PluginSettings{})
	}
	var decoded model.PluginSettings
	if err := json.Unmarshal([]byte(val.Value), &decoded); err != nil {
		return normalizePluginSettings(model.PluginSettings{})
	}
	return normalizePluginSettings(decoded)
}

// GetPluginSettings returns the global plugin host settings stored in settings["plugin.settings"].
func (s *Service) GetPluginSettings(ctx context.Context) (model.PluginSettings, error) {
	if _, err := s.manager(ctx); err != nil {
		return model.PluginSettings{}, err
	}
	return s.loadPluginSettings(ctx), nil
}

// PatchPluginSettings applies partial updates to settings["plugin.settings"].
// replacementOrder merges per-key; setting a key to null deletes it; every key must pass ValidateUIReplacesTarget.
func (s *Service) PatchPluginSettings(ctx context.Context, rawPatch jsontext.Value) (model.PluginSettings, error) {
	if _, err := s.manager(ctx); err != nil {
		return model.PluginSettings{}, err
	}
	if len(bytes.TrimSpace(rawPatch)) == 0 || !rawPatch.IsValid() || rawPatch.Kind() != '{' {
		return model.PluginSettings{}, errors.ErrInvalidArgument.New("Plugin settings patch must be a JSON object")
	}
	var patch struct {
		CheckUpdatesEnabled *bool                 `json:"checkUpdatesEnabled"`
		DefaultAutoUpdate   *string               `json:"defaultAutoUpdate"`
		PinNewPagesDefault  *bool                 `json:"pinNewPagesDefault"`
		SidebarOrder        *[]string             `json:"sidebarOrder"`
		ReplacementOrder    *map[string]*[]string `json:"replacementOrder"`
	}
	if err := json.Unmarshal(rawPatch, &patch, json.RejectUnknownMembers(true)); err != nil {
		return model.PluginSettings{}, errors.ErrInvalidArgument.Wrap(err, "Invalid plugin settings patch")
	}

	current := s.loadPluginSettings(ctx)
	if patch.CheckUpdatesEnabled != nil {
		v := *patch.CheckUpdatesEnabled
		current.CheckUpdatesEnabled = &v
	}
	if patch.DefaultAutoUpdate != nil {
		mode := strings.TrimSpace(*patch.DefaultAutoUpdate)
		if !slices.Contains([]string{"manual", "auto"}, mode) {
			return model.PluginSettings{}, errors.ErrInvalidArgument.New(`defaultAutoUpdate must be "manual" or "auto"`)
		}
		current.DefaultAutoUpdate = mode
	}
	if patch.PinNewPagesDefault != nil {
		v := *patch.PinNewPagesDefault
		current.PinNewPagesDefault = &v
	}
	if patch.SidebarOrder != nil {
		seen := map[string]bool{}
		clean := make([]string, 0, len(*patch.SidebarOrder))
		for _, item := range *patch.SidebarOrder {
			trimmed := strings.TrimSpace(item)
			if trimmed == "" || len(trimmed) > 128 || seen[trimmed] {
				continue
			}
			seen[trimmed] = true
			clean = append(clean, trimmed)
		}
		current.SidebarOrder = clean
	}
	if patch.ReplacementOrder != nil {
		if current.ReplacementOrder == nil {
			current.ReplacementOrder = map[string][]string{}
		}
		for target, listPtr := range *patch.ReplacementOrder {
			if !ValidateUIReplacesTarget(target) {
				return model.PluginSettings{}, errors.ErrInvalidArgument.New("Invalid replacementOrder target: " + target)
			}
			if listPtr == nil {
				delete(current.ReplacementOrder, target)
				continue
			}
			seen := map[string]bool{}
			clean := make([]string, 0, len(*listPtr))
			for _, pkg := range *listPtr {
				trimmed := strings.TrimSpace(pkg)
				if trimmed != model.PluginReplacementNative && !id.ValidPackageName(trimmed) {
					return model.PluginSettings{}, errors.ErrInvalidArgument.New("Invalid plugin name in replacementOrder: " + pkg)
				}
				if !seen[trimmed] {
					seen[trimmed] = true
					clean = append(clean, trimmed)
				}
			}
			current.ReplacementOrder[target] = clean
		}
	}

	encoded, err := json.Marshal(current, json.Deterministic(true))
	if err != nil {
		return model.PluginSettings{}, err
	}
	if err := s.store.SetSetting(ctx, model.SettingPluginSettings, string(encoded), "Global plugin host preferences"); err != nil {
		return model.PluginSettings{}, err
	}
	return normalizePluginSettings(current), nil
}

// UpdatePluginPreferences updates per-plugin auto_update_policy and visibility_override.
// visibility_override can only tighten visibility (admin <= workspace); widening admin -> workspace is rejected.
func (s *Service) UpdatePluginPreferences(ctx context.Context, name string, in model.PluginPreferencesInput) (model.PluginSummary, error) {
	ctx, err := s.manager(ctx)
	if err != nil {
		return model.PluginSummary{}, err
	}
	if !id.ValidPackageName(name) || strings.Contains(name, "/") {
		return model.PluginSummary{}, errors.ErrInvalidArgument.New("Invalid plugin name: " + name)
	}
	row, manifest, embedded, reserved, err := s.configTarget(ctx, name)
	if err != nil {
		return model.PluginSummary{}, err
	}
	nextAutoUpdate := row.AutoUpdatePolicy
	if in.AutoUpdatePolicy != nil {
		v := strings.TrimSpace(*in.AutoUpdatePolicy)
		if !slices.Contains([]string{"", "manual", "auto"}, v) {
			return model.PluginSummary{}, errors.ErrInvalidArgument.New(`autoUpdatePolicy must be "", "manual", or "auto"`)
		}
		nextAutoUpdate = v
	}
	nextVisOverride := row.VisibilityOverride
	if in.VisibilityOverride != nil {
		v := strings.TrimSpace(*in.VisibilityOverride)
		switch v {
		case "":
			nextVisOverride = ""
		case model.PluginVisibilityAdmin:
			nextVisOverride = model.PluginVisibilityAdmin
		case model.PluginVisibilityWorkspace:
			cleared := row
			cleared.VisibilityOverride = ""
			if cleared.EffectiveVisibility(manifest) != model.PluginVisibilityWorkspace {
				return model.PluginSummary{}, errors.ErrInvalidArgument.New("visibilityOverride can only tighten visibility and cannot widen an admin plugin to workspace")
			}
			nextVisOverride = ""
		default:
			return model.PluginSummary{}, errors.ErrInvalidArgument.New(`visibilityOverride must be "", "admin", or "workspace"`)
		}
	}

	now := sqltype.NormalizeTime(time.Now())
	err = s.store.WorkspaceWrite(ctx, func(tx *db.WorkspaceTx) error {
		if embedded != nil {
			if _, lookupErr := tx.PluginPackage(name); errors.Is(lookupErr, errors.ErrNotFound) {
				merged, mErr := mergeBuiltinTx(tx, embedded.row)
				if mErr != nil {
					return mErr
				}
				if merged.CreatedAt.IsZero() {
					merged.CreatedAt = now
				}
				merged.UpdatedAt = now
				if err := tx.SavePlugin(merged, embedded.bundle, reserved); err != nil {
					return err
				}
			} else if lookupErr != nil {
				return lookupErr
			}
		}
		return tx.SavePluginPreferences(name, &nextAutoUpdate, &nextVisOverride)
	})
	if err != nil {
		return model.PluginSummary{}, err
	}
	row.AutoUpdatePolicy = nextAutoUpdate
	row.VisibilityOverride = nextVisOverride
	s.publishChanged(ctx, model.PluginChanged{Name: row.Name, Enabled: row.Enabled, Digest: row.Digest}, row.EffectiveVisibility(manifest), now)
	return s.buildPluginSummary(ctx, row)
}
