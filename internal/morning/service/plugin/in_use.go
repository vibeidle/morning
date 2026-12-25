package plugin

import (
	"context"
	"strings"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/id"
)

// InUse returns active host resources attached to a plugin package so administrators can review
// active automations, bots, user references (rules/chats), sidebar-pinned pages, confirmed slot mounts,
// and own template tables before disabling or uninstalling.
func (s *Service) InUse(ctx context.Context, name string) (model.PluginInUse, error) {
	ctx, err := s.manager(ctx)
	if err != nil {
		return model.PluginInUse{}, err
	}
	if !id.ValidPackageName(name) || strings.Contains(name, "/") {
		return model.PluginInUse{}, errors.ErrInvalidArgument.New("Invalid plugin name")
	}
	row, err := s.packageRow(ctx, name)
	if err != nil {
		return model.PluginInUse{}, err
	}
	manifest, err := row.Manifest.Decode[model.PluginManifest]()
	if err != nil {
		manifest = model.PluginManifest{Name: row.Name}
	}
	if row.Enabled && row.IsLiveDirectory() {
		if _, live, lErr := s.bundleEntry(ctx, row.Name, functionEntry{}); lErr == nil {
			manifest = live.bundle.Manifest
		}
	}
	pinned := filterEffectivePinnedPages(manifest.UI, decodePinnedPages(row.PinnedPagesJSON))
	mounts := filterEffectiveAcceptedMounts(manifest.UI, decodeAcceptedMounts(row.AcceptedMountsJSON))

	usage := model.PluginInUse{
		PinnedPages:    len(pinned),
		AcceptedMounts: len(mounts.Panels) + len(mounts.Actions),
	}
	if s.store != nil {
		var bots []model.Bot
		err = s.store.WorkspaceRead(ctx, func(tx *db.WorkspaceTx) error {
			if row.Enabled {
				autos, aErr := tx.PluginAutomations(row.Name)
				if aErr != nil {
					return aErr
				}
				for _, auto := range autos {
					if auto.Enabled && !auto.Suspended {
						usage.ActiveAutomations++
					}
				}
			}
			var bErr error
			bots, bErr = tx.PluginBotsTx(row.Name)
			if bErr != nil {
				return bErr
			}
			tables, tErr := tx.PluginTemplates(row.Name, "")
			if tErr != nil {
				return tErr
			}
			usage.OwnTables = len(tables)
			return nil
		})
		if err != nil {
			return model.PluginInUse{}, err
		}
		for _, bot := range bots {
			if bot.Enabled && !bot.Suspended {
				usage.ActiveBots++
			}
			if refs, rErr := s.store.BotReferences(ctx, bot.ID); rErr == nil {
				usage.ReferencingChats += len(refs.ChatSessionIDs)
				if botAutos, baErr := s.botUserRuleCount(ctx, bot.ID); baErr == nil {
					usage.ReferencingRules += botAutos
				}
			}
		}
	}
	return usage, nil
}

func (s *Service) botUserRuleCount(ctx context.Context, botID base.BotID) (int, error) {
	if s.store == nil {
		return 0, nil
	}
	var count int
	err := s.store.WorkspaceRead(ctx, func(tx *db.WorkspaceTx) error {
		autos, err := tx.BotAutomationsTx(botID)
		if err != nil {
			return err
		}
		for _, a := range autos {
			if a.OwnerPlugin == "" {
				count++
			}
		}
		return nil
	})
	return count, err
}

func (s *Service) inUseByPackages(
	ctx context.Context,
	rows []model.PluginPackage,
	summaries []model.PluginSummary,
	templatesByPkg map[string][]model.PluginTemplateBinding,
) map[string]model.PluginInUse {
	out := make(map[string]model.PluginInUse, len(rows))
	summaryByName := make(map[string]model.PluginSummary, len(summaries))
	for _, sum := range summaries {
		summaryByName[sum.Name] = sum
	}
	activeAutos := map[string]int{}
	activeBots := map[string]int{}
	refRules := map[string]int{}
	refChats := map[string]int{}
	if s.store != nil {
		botsByPkg := map[string][]model.Bot{}
		_ = s.store.WorkspaceRead(ctx, func(tx *db.WorkspaceTx) error {
			for _, row := range rows {
				if row.Enabled {
					if autos, err := tx.PluginAutomations(row.Name); err == nil {
						for _, auto := range autos {
							if auto.Enabled && !auto.Suspended {
								activeAutos[row.Name]++
							}
						}
					}
				}
				if bots, err := tx.PluginBotsTx(row.Name); err == nil && len(bots) > 0 {
					botsByPkg[row.Name] = bots
					for _, bot := range bots {
						if bot.Enabled && !bot.Suspended {
							activeBots[row.Name]++
						}
						if botAutos, err := tx.BotAutomationsTx(bot.ID); err == nil {
							for _, a := range botAutos {
								if a.OwnerPlugin == "" {
									refRules[row.Name]++
								}
							}
						}
					}
				}
			}
			return nil
		})
		for pkgName, bots := range botsByPkg {
			for _, bot := range bots {
				if refs, err := s.store.BotReferences(ctx, bot.ID); err == nil {
					refChats[pkgName] += len(refs.ChatSessionIDs)
				}
			}
		}
	}
	for _, row := range rows {
		sum := summaryByName[row.Name]
		out[row.Name] = model.PluginInUse{
			ActiveAutomations: activeAutos[row.Name],
			ActiveBots:        activeBots[row.Name],
			ReferencingRules:  refRules[row.Name],
			ReferencingChats:  refChats[row.Name],
			PinnedPages:       len(sum.PinnedPages),
			AcceptedMounts:    len(sum.AcceptedMounts.Panels) + len(sum.AcceptedMounts.Actions),
			OwnTables:         len(templatesByPkg[row.Name]),
		}
	}
	return out
}
