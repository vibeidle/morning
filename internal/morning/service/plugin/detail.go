package plugin

import (
	"cmp"
	"context"
	"regexp"
	"slices"
	"strings"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/plugin/scan"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/id"
)

var skillSlashRefPattern = regexp.MustCompile(`(?:^|[^a-zA-Z0-9_.-])/([a-z0-9][a-z0-9_-]*\.[a-z0-9][a-z0-9_-]*)(?:$|[^a-zA-Z0-9_.-])`)

// PackageSnapshotMap returns a map of all registered + built-in packages read once per request.
func (s *Service) PackageSnapshotMap(ctx context.Context) (map[string]model.PluginPackage, error) {
	rows, err := s.packages(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string]model.PluginPackage, len(rows))
	for _, row := range rows {
		out[row.Name] = row
	}
	return out, nil
}

// ComputeEventSourceUnavailable delegates to model.ComputeEventSourceUnavailable.
func ComputeEventSourceUnavailable(events []string, pkgMap map[string]model.PluginPackage) (string, bool) {
	return model.ComputeEventSourceUnavailable(events, pkgMap)
}

// SkillPluginReferenceCounts counts how many enabled plugin bots (SOUL) and rules (agent prompts)
// reference each plugin skill via /<pkg>.<skillID>.
func (s *Service) SkillPluginReferenceCounts(ctx context.Context) map[base.SkillID]int {
	counts := map[base.SkillID]int{}
	if s == nil || s.store == nil {
		return counts
	}
	rows, err := s.packages(ctx)
	if err != nil {
		return counts
	}
	enabledPkgs := map[string]bool{}
	for _, r := range rows {
		if r.Enabled {
			enabledPkgs[r.Name] = true
		}
	}
	if len(enabledPkgs) == 0 {
		return counts
	}
	scanText := func(text string) {
		if text == "" {
			return
		}
		seen := map[base.SkillID]bool{}
		for _, m := range skillSlashRefPattern.FindAllStringSubmatch(text, -1) {
			if len(m) < 2 {
				continue
			}
			sid := base.SkillID(m[1])
			if !seen[sid] {
				seen[sid] = true
				counts[sid]++
			}
		}
	}
	_ = s.store.WorkspaceRead(ctx, func(tx *db.WorkspaceTx) error {
		for pkgName := range enabledPkgs {
			if bots, err := tx.PluginBotsTx(pkgName); err == nil {
				for _, bot := range bots {
					if bot.Enabled && !bot.Suspended {
						scanText(bot.Soul)
					}
				}
			}
			if autos, err := tx.PluginAutomations(pkgName); err == nil {
				for _, a := range autos {
					if !a.Enabled || a.Suspended {
						continue
					}
					if spec, err := a.TemplateSpecJSON.Decode[model.AutomationTemplateSpec](); err == nil && spec.Action.Kind == "agent" {
						scanText(spec.Action.Prompt)
					}
				}
			}
		}
		return nil
	})
	return counts
}

func summarizePluginAutomationRule(a model.Automation, pkgMap map[string]model.PluginPackage) model.PluginAutomationRuleSummary {
	summary := model.PluginAutomationRuleSummary{
		ID:             a.ID,
		Name:           a.Name,
		BotID:          a.BotID,
		Trigger:        a.Trigger,
		Cron:           a.Cron,
		EverySeconds:   a.EverySeconds,
		Events:         slices.Clone([]string(a.Events)),
		PermissionMode: a.PermissionMode,
		Enabled:        a.Enabled,
		Suspended:      a.Suspended,
		ScheduleError:  a.ScheduleError,
	}
	if !a.TemplateSpecJSON.IsSQLNull() {
		if spec, err := a.TemplateSpecJSON.Decode[model.AutomationTemplateSpec](); err == nil {
			summary.Key = spec.Key
			summary.ActionKind = spec.Action.Kind
			summary.ActionScript = spec.Action.Script
			if spec.Action.Kind == "tool" && spec.Action.Tool != "" {
				summary.ActionTool = functionName(a.OwnerPlugin, spec.Action.Tool)
			}
		}
	}
	if summary.ActionKind == "" {
		if act, err := a.Action.Decode[model.BoundAutomationAction](); err == nil {
			summary.ActionKind = act.Kind
			summary.ActionTool = act.Tool
		}
	}
	if a.Trigger == "event" && len(a.Events) > 0 {
		summary.EventSourceUnavailableReason, summary.EventSourceUnavailablePartial = ComputeEventSourceUnavailable(a.Events, pkgMap)
	}
	return summary
}

// GetPluginDetail returns the rich detail projection for GET /api/v1/plugins/:name.
func (s *Service) GetPluginDetail(ctx context.Context, name string) (model.PluginDetail, error) {
	ctx, err := s.manager(ctx)
	if err != nil {
		return model.PluginDetail{}, err
	}
	if !id.ValidPackageName(name) || strings.Contains(name, "/") {
		return model.PluginDetail{}, errors.ErrInvalidArgument.New("Invalid plugin name: " + name)
	}
	_ = s.reconcileDiskPackages(ctx, true)

	pkgMap, err := s.PackageSnapshotMap(ctx)
	if err != nil {
		return model.PluginDetail{}, err
	}
	row, ok := pkgMap[name]
	if !ok {
		return model.PluginDetail{}, errors.ErrNotFound.New("Plugin not found: " + name)
	}
	summary, err := s.buildPluginSummary(ctx, row)
	if err != nil {
		return model.PluginDetail{}, err
	}

	var templates []model.PluginTemplateBinding
	var pluginBots []model.Bot
	var pluginAutos []model.Automation
	userRuleCountByBot := map[base.BotID]int{}
	err = s.store.WorkspaceRead(ctx, func(tx *db.WorkspaceTx) error {
		var tErr error
		templates, tErr = tx.PluginTemplates(name, "")
		if tErr != nil {
			return tErr
		}
		pluginBots, tErr = tx.PluginBotsTx(name)
		if tErr != nil {
			return tErr
		}
		pluginAutos, tErr = tx.PluginAutomations(name)
		if tErr != nil {
			return tErr
		}
		for _, bot := range pluginBots {
			if botAutos, bErr := tx.BotAutomationsTx(bot.ID); bErr == nil {
				for _, ba := range botAutos {
					if ba.OwnerPlugin == "" {
						userRuleCountByBot[bot.ID]++
					}
				}
			}
		}
		return nil
	})
	if err != nil {
		return model.PluginDetail{}, err
	}
	summary.TemplateBindings = templates
	if usage, uErr := s.InUse(ctx, name); uErr == nil {
		summary.InUse = &usage
	}

	manifest, _ := row.Manifest.Decode[model.PluginManifest]()
	var scanFindings []scan.Finding
	if !summary.DirMissing {
		if b, bErr := s.readBundleRaw(row); bErr == nil && b.Manifest.Name == row.Name {
			manifest = b.Manifest
			scanRes := scanBundle(b)
			if scanRes.Findings == nil {
				scanFindings = []scan.Finding{}
			} else {
				scanFindings = slices.Clone(scanRes.Findings)
			}
		}
	}

	includedBots := make(map[base.BotID]bool, len(pluginBots))
	for _, bot := range pluginBots {
		if manifest.HasAutomationBotKey(bot.OwnerKey) || bot.Suspended {
			includedBots[bot.ID] = true
		}
	}

	rulesByBot := map[base.BotID][]model.PluginAutomationRuleSummary{}
	standalone := []model.PluginAutomationRuleSummary{}
	for _, a := range pluginAutos {
		inManifest := manifest.AutomationBelongsToManifest(a)
		if !inManifest && !a.Suspended {
			continue
		}
		rs := summarizePluginAutomationRule(a, pkgMap)
		rs.InCurrentManifest = inManifest
		if !inManifest {
			rs.Suspended = true
		}
		if a.BotID != "" && includedBots[a.BotID] {
			rulesByBot[a.BotID] = append(rulesByBot[a.BotID], rs)
		} else {
			standalone = append(standalone, rs)
		}
	}
	slices.SortFunc(standalone, func(a, b model.PluginAutomationRuleSummary) int {
		return cmp.Or(cmp.Compare(a.Key, b.Key), cmp.Compare(a.ID, b.ID))
	})

	groups := make([]model.PluginAutomationGroup, 0, len(pluginBots))
	for _, bot := range pluginBots {
		inManifest := manifest.HasAutomationBotKey(bot.OwnerKey)
		if !inManifest && !bot.Suspended {
			continue
		}
		bot.ApplyEffectiveState()
		rules := rulesByBot[bot.ID]
		slices.SortFunc(rules, func(a, b model.PluginAutomationRuleSummary) int {
			return cmp.Or(cmp.Compare(a.Key, b.Key), cmp.Compare(a.ID, b.ID))
		})
		enabledCount := 0
		totalCount := 0
		hasScript := false
		for _, r := range rules {
			if !r.InCurrentManifest {
				continue
			}
			totalCount++
			if r.Enabled && !r.Suspended {
				enabledCount++
			}
			if r.ActionKind == "script" {
				hasScript = true
			}
		}
		refChats := 0
		if refs, rErr := s.store.BotReferences(ctx, bot.ID); rErr == nil {
			refChats = len(refs.ChatSessionIDs)
		}
		groups = append(groups, model.PluginAutomationGroup{
			Bot:                      bot,
			Rules:                    rules,
			EnabledRuleCount:         enabledCount,
			TotalRuleCount:           totalCount,
			HasScriptRules:           hasScript,
			InCurrentManifest:        inManifest,
			ReferencingUserRuleCount: userRuleCountByBot[bot.ID],
			ReferencingChatCount:     refChats,
		})
	}
	slices.SortFunc(groups, func(a, b model.PluginAutomationGroup) int {
		return cmp.Or(cmp.Compare(a.Bot.OwnerKey, b.Bot.OwnerKey), cmp.Compare(a.Bot.ID, b.Bot.ID))
	})

	refCounts := s.SkillPluginReferenceCounts(ctx)
	disabledOverlays := map[base.SkillID]bool{}
	if dbSkills, sErr := s.store.AllSkills(ctx); sErr == nil {
		for _, sk := range dbSkills {
			if sk.Source == model.SkillSourcePlugin && sk.Disabled {
				disabledOverlays[sk.ID] = true
			}
		}
	}
	skillSummaries := make([]model.PluginSkillSummary, 0, len(manifest.Skills))
	for _, sk := range manifest.Skills {
		sid := base.SkillID(row.Name + "." + sk.ID)
		skillSummaries = append(skillSummaries, model.PluginSkillSummary{
			ID:                   sid,
			Name:                 sk.Name,
			Description:          sk.Description,
			File:                 sk.File,
			Disabled:             disabledOverlays[sid],
			PluginReferenceCount: refCounts[sid],
		})
	}
	slices.SortFunc(skillSummaries, func(a, b model.PluginSkillSummary) int {
		return cmp.Compare(a.ID, b.ID)
	})

	return model.PluginDetail{
		Summary:          summary,
		ScanFindings:     scanFindings,
		AutomationGroups: groups,
		StandaloneRules:  standalone,
		Skills:           skillSummaries,
	}, nil
}

// CheckDetachReady verifies that pkgName is enabled, approved, and has no loadError before Detach (M3).
// Returns the admitted epoch, digest, and current manifest, or ErrConflict (HTTP 409) when not ready.
func (s *Service) CheckDetachReady(ctx context.Context, pkgName string) (string, string, model.PluginManifest, error) {
	row, err := s.packageRow(ctx, pkgName)
	if err != nil {
		if errors.Is(err, errors.ErrNotFound) {
			return "", "", model.PluginManifest{}, errors.ErrConflict.Newf("Plugin %q is not installed", pkgName)
		}
		return "", "", model.PluginManifest{}, err
	}
	if !row.Enabled {
		return "", "", model.PluginManifest{}, errors.ErrConflict.Newf("Plugin %q is disabled; enable it before detaching", pkgName)
	}
	updatedRow, cached, err := s.bundleEntry(ctx, pkgName, functionEntry{surface: actionSurface})
	if err != nil {
		if errors.Is(err, ErrApprovalRequired) {
			return "", "", model.PluginManifest{}, errors.ErrConflict.Newf("Plugin %q requires capability approval before detaching", pkgName)
		}
		return "", "", model.PluginManifest{}, errors.ErrConflict.Wrap(err, "Plugin "+pkgName+" has load errors and cannot be detached")
	}
	return updatedRow.Epoch, cmp.Or(cached.digest, updatedRow.Digest), cached.bundle.Manifest, nil
}
