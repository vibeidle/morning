package task

import (
	"cmp"
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// ErrPluginGroupHasScript is returned (HTTP 409) when attempting to detach a plugin Bot group
// that contains at least one action.kind="script" rule (M3).
var ErrPluginGroupHasScript = errors.Define(
	"plugin_group_has_script",
	errors.Conflict,
	"Plugin Bot group contains script rules and cannot be detached",
	"Fork the plugin to customize script rules.",
)

var detachSlugNonAlnum = regexp.MustCompile(`[^a-z0-9]+`)

func detachSlugBase(raw string) string {
	s := detachSlugNonAlnum.ReplaceAllString(strings.ToLower(strings.TrimSpace(raw)), "-")
	s = strings.Trim(s, "-")
	if s == "" {
		s = "bot"
	}
	if len(s) > 48 {
		s = strings.TrimRight(s[:48], "-")
		if s == "" {
			s = "bot"
		}
	}
	return s
}

func allocateDetachedBotSlugTx(tx *db.WorkspaceTx, desiredBase string) (string, error) {
	baseSlug := detachSlugBase(desiredBase)
	for i := range 1000 {
		candidate := baseSlug
		if i > 0 {
			suffix := fmt.Sprintf("-%d", i+1)
			maxPrefix := 64 - len(suffix)
			prefix := baseSlug
			if len(prefix) > maxPrefix {
				prefix = strings.TrimRight(prefix[:maxPrefix], "-")
			}
			candidate = prefix + suffix
		}
		exists, err := tx.BotSlugExistsTx(candidate)
		if err != nil {
			return "", err
		}
		if exists {
			continue
		}
		if _, nodeErr := tx.Node(model.WorkspaceTarget{Path: "/bots/" + candidate}); nodeErr == nil {
			continue
		}
		return candidate, nil
	}
	return "", errors.ErrConflict.New("Unable to allocate unique detached Bot slug")
}

func ensureWorkspaceDirTx(tx *db.WorkspaceTx, dirPath string) error {
	node, err := tx.Node(model.WorkspaceTarget{Path: dirPath})
	if err == nil {
		if node.Kind != "directory" {
			return errors.ErrConflict.New("Workspace path is occupied by a non-directory: " + dirPath)
		}
		return nil
	}
	if failure, ok := err.(*model.WorkspaceError); ok && failure.Code == "not_found" {
		_, err = tx.CreateNode(dirPath, "directory", "")
		return err
	}
	return err
}

func sortedUniqueStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := slices.Clone(in)
	slices.Sort(out)
	return slices.Compact(out)
}

func bakeAgentPluginConfig(prompt, sanitizedCfg string) string {
	if strings.TrimSpace(sanitizedCfg) == "" || sanitizedCfg == "{}" {
		return prompt
	}
	return prompt + "\n\n[plugin config]\n" + sanitizedCfg
}

// DetachBot detaches a plugin-owned Bot together with all of its plugin-owned rules into editable
// user copies in a single WorkspaceWrite transaction, writing the copied SOUL to Library /bots/<newSlug>/SOUL
// and disabling the original plugin Bot (with post-commit stop cascade) (M3).
func (s *Service) DetachBot(ctx context.Context, subject string, botID base.BotID) (model.PluginBotDetachResult, error) {
	if err := s.authorize(ctx, subject); err != nil {
		return model.PluginBotDetachResult{}, err
	}
	if err := botID.Validate(); err != nil {
		return model.PluginBotDetachResult{}, err
	}
	detachResolver, ok := s.installed.(PluginDetachResolver)
	if !ok || detachResolver == nil {
		return model.PluginBotDetachResult{}, errors.ErrUnavailable.New("Plugin detach resolver is unavailable")
	}

	origBot, err := s.store.Bot(ctx, botID)
	if err != nil {
		return model.PluginBotDetachResult{}, err
	}
	if origBot.OwnerPlugin == "" {
		return model.PluginBotDetachResult{}, errors.ErrInvalidArgument.New("Bot is not owned by a plugin")
	}
	pkgName := origBot.OwnerPlugin

	expectedEpoch, expectedDigest, currentManifest, err := detachResolver.CheckDetachReady(s.installedContext(ctx, auth.LocalAdmin, ""), pkgName)
	if err != nil {
		return model.PluginBotDetachResult{}, err
	}
	if !currentManifest.HasAutomationBotKey(origBot.OwnerKey) {
		return model.PluginBotDetachResult{}, errors.ErrConflict.New("Plugin Bot is no longer declared in the current plugin version")
	}

	var allBotRules []model.Automation
	if err := s.store.WorkspaceRead(ctx, func(tx *db.WorkspaceTx) error {
		var rErr error
		allBotRules, rErr = tx.BotAutomationsTx(botID)
		return rErr
	}); err != nil {
		return model.PluginBotDetachResult{}, err
	}

	pluginRules := make([]model.Automation, 0, len(allBotRules))
	referencingUserRuleCount := 0
	for _, r := range allBotRules {
		if r.OwnerPlugin == pkgName {
			if currentManifest.AutomationBelongsToManifest(r) {
				pluginRules = append(pluginRules, r)
			}
		} else {
			referencingUserRuleCount++
		}
	}
	referencingChatCount := 0
	if refs, rErr := s.store.BotReferences(ctx, botID); rErr == nil {
		referencingChatCount = len(refs.ChatSessionIDs)
	}

	for _, r := range pluginRules {
		if !r.TemplateSpecJSON.IsSQLNull() {
			if spec, decErr := r.TemplateSpecJSON.Decode[model.AutomationTemplateSpec](); decErr == nil && spec.Action.Kind == "script" {
				return model.PluginBotDetachResult{}, ErrPluginGroupHasScript
			}
		}
	}

	now := sqltype.NormalizeTime(time.Now())
	preparedRules := make([]model.Automation, 0, len(pluginRules))
	expectedRuleIDs := make([]base.TaskID, 0, len(pluginRules))
	hasAgentRules := false
	var pluginDeps []string

	for _, r := range pluginRules {
		expectedRuleIDs = append(expectedRuleIDs, r.ID)
		var spec model.AutomationTemplateSpec
		if !r.TemplateSpecJSON.IsSQLNull() {
			var decErr error
			spec, decErr = r.TemplateSpecJSON.Decode[model.AutomationTemplateSpec]()
			if decErr != nil {
				return model.PluginBotDetachResult{}, errors.ErrConflict.Wrap(decErr, "Invalid plugin automation template_spec_json")
			}
		}
		resolved, rErr := detachResolver.ResolvePluginAutomationIgnoreEnabled(s.installedContext(ctx, auth.LocalAdmin, ""), pkgName, r.ID, spec)
		if rErr != nil {
			return model.PluginBotDetachResult{}, errors.ErrConflict.Wrap(rErr, "Cannot resolve plugin rule for detach")
		}
		if resolved.Epoch != expectedEpoch || resolved.Digest != expectedDigest {
			return model.PluginBotDetachResult{}, errors.ErrConflict.New("Plugin state changed during detach; retry")
		}
		boundAct := resolved.Action
		if boundAct.Kind == "agent" {
			hasAgentRules = true
			boundAct.Prompt = bakeAgentPluginConfig(boundAct.Prompt, resolved.SanitizedConfigJSON)
		} else if boundAct.Kind == "tool" && boundAct.Tool != "" {
			pluginDeps = append(pluginDeps, boundAct.Tool)
		}

		actionJSON, encErr := sqltype.EncodeJSON(boundAct)
		if encErr != nil {
			return model.PluginBotDetachResult{}, encErr
		}
		rules := resolved.SessionRules
		if rules == nil {
			rules = []model.SessionRules{}
		}
		rulesJSON, encErr := sqltype.EncodeJSON(rules)
		if encErr != nil {
			return model.PluginBotDetachResult{}, encErr
		}

		candidate := model.Automation{
			ID:              base.NewTaskID(),
			OwnerPlugin:     "",
			DedupKey:        "",
			Subject:         subject,
			Name:            r.Name,
			Trigger:         r.Trigger,
			Events:          sqltype.StringList(slices.Clone([]string(r.Events))),
			At:              r.At,
			EverySeconds:    r.EverySeconds,
			Cron:            r.Cron,
			SessionRules:    rulesJSON,
			Enabled:         r.Enabled,
			Suspended:       false,
			MessageFilters:  r.MessageFilters,
			Senders:         r.Senders,
			Action:          actionJSON,
			PermissionMode:  cmp.Or(r.PermissionMode, model.ChatPermissionStandard),
			RecentMessages:  r.RecentMessages,
			DebounceSeconds: r.DebounceSeconds,
			CreatedAt:       now,
			UpdatedAt:       now,
		}
		if err := s.bindAction(ctx, &candidate, nil); err != nil {
			return model.PluginBotDetachResult{}, err
		}
		if err := resetSchedule(&candidate, now); err != nil {
			return model.PluginBotDetachResult{}, err
		}
		preparedRules = append(preparedRules, candidate)
	}
	slices.Sort(expectedRuleIDs)

	// Single WorkspaceWrite transaction: verify epoch/digest/rule set, write SOUL to Library, create Bot + rules, disable orig Bot.
	var newBot model.Bot
	var disableRes db.BotDisableTxResult
	err = s.store.WorkspaceWrite(ctx, func(tx *db.WorkspaceTx) error {
		pkgRow, pErr := tx.PluginPackage(pkgName)
		if pErr != nil {
			return errors.ErrConflict.Wrap(pErr, "Plugin is no longer installed")
		}
		if !pkgRow.Enabled || pkgRow.Epoch != expectedEpoch || (pkgRow.Digest != "" && pkgRow.Digest != expectedDigest) {
			return errors.ErrConflict.New("Plugin state changed concurrently during detach; retry")
		}
		curBotRules, bErr := tx.BotAutomationsTx(botID)
		if bErr != nil {
			return bErr
		}
		curPluginRuleIDs := make([]base.TaskID, 0, len(expectedRuleIDs))
		for _, cr := range curBotRules {
			if cr.OwnerPlugin == pkgName && currentManifest.AutomationBelongsToManifest(cr) {
				curPluginRuleIDs = append(curPluginRuleIDs, cr.ID)
			}
		}
		slices.Sort(curPluginRuleIDs)
		if !slices.Equal(curPluginRuleIDs, expectedRuleIDs) {
			return errors.ErrConflict.New("Plugin Bot group rules changed concurrently during detach; retry")
		}

		newSlug, slugErr := allocateDetachedBotSlugTx(tx, cmp.Or(origBot.Slug, origBot.Name))
		if slugErr != nil {
			return slugErr
		}
		if err := ensureWorkspaceDirTx(tx, "/bots"); err != nil {
			return err
		}
		botDir := "/bots/" + newSlug
		if err := ensureWorkspaceDirTx(tx, botDir); err != nil {
			return err
		}
		soulPath := model.DefaultBotSoulPath(newSlug)
		if _, err := tx.CreateNode(soulPath, "document", origBot.Soul); err != nil {
			return err
		}

		newBot = model.Bot{
			ID:          base.NewBotID(),
			Slug:        newSlug,
			Name:        origBot.Name,
			Description: origBot.Description,
			Avatar:      origBot.Avatar,
			Model:       origBot.Model,
			SoulPath:    soulPath,
			Soul:        "",
			Enabled:     origBot.RawEnabled(),
			Suspended:   false,
			OwnerPlugin: "",
			OwnerKey:    "",
			CreatedAt:   now,
			UpdatedAt:   now,
		}
		if err := tx.CreateBotTx(&newBot); err != nil {
			return err
		}
		newBot.ApplyEffectiveState()

		for i := range preparedRules {
			preparedRules[i].BotID = newBot.ID
			if err := tx.CreateAutomationTx(&preparedRules[i]); err != nil {
				return err
			}
		}

		var dErr error
		disableRes, dErr = tx.DisableBotTx(origBot.ID, now)
		return dErr
	})
	if err != nil {
		return model.PluginBotDetachResult{}, err
	}

	if s.botStopCascade != nil {
		s.botStopCascade(ctx, disableRes)
	}

	return model.PluginBotDetachResult{
		Bot:                      newBot,
		Automations:              preparedRules,
		ReferencingUserRuleCount: referencingUserRuleCount,
		ReferencingChatCount:     referencingChatCount,
		HasAgentRules:            hasAgentRules,
		PluginDependencies:       sortedUniqueStrings(pluginDeps),
	}, nil
}

// DetachAutomation detaches a standalone plugin-owned automation rule (not bound to a plugin Bot, not kind="script")
// into an editable user rule and disables the original plugin rule in one WorkspaceWrite transaction (M3).
func (s *Service) DetachAutomation(ctx context.Context, subject string, automationID base.TaskID) (model.PluginAutomationDetachResult, error) {
	if err := s.authorize(ctx, subject); err != nil {
		return model.PluginAutomationDetachResult{}, err
	}
	if err := automationID.Validate(); err != nil {
		return model.PluginAutomationDetachResult{}, err
	}
	detachResolver, ok := s.installed.(PluginDetachResolver)
	if !ok || detachResolver == nil {
		return model.PluginAutomationDetachResult{}, errors.ErrUnavailable.New("Plugin detach resolver is unavailable")
	}

	orig, err := s.store.Automation(ctx, automationID)
	if err != nil {
		return model.PluginAutomationDetachResult{}, err
	}
	if orig.OwnerPlugin == "" {
		return model.PluginAutomationDetachResult{}, errors.ErrInvalidArgument.New("Automation is not owned by a plugin")
	}
	if orig.BotID != "" {
		return model.PluginAutomationDetachResult{}, errors.ErrConflict.New("Automation belongs to a plugin Bot group; detach the Bot group via POST /api/v1/bots/" + string(orig.BotID) + "/detach")
	}

	var spec model.AutomationTemplateSpec
	if !orig.TemplateSpecJSON.IsSQLNull() {
		var decErr error
		spec, decErr = orig.TemplateSpecJSON.Decode[model.AutomationTemplateSpec]()
		if decErr != nil {
			return model.PluginAutomationDetachResult{}, errors.ErrConflict.Wrap(decErr, "Invalid plugin automation template_spec_json")
		}
		if spec.Action.Kind == "script" {
			return model.PluginAutomationDetachResult{}, errors.ErrConflict.New("Script plugin rules cannot be detached individually; fork the plugin instead")
		}
	}

	pkgName := orig.OwnerPlugin
	expectedEpoch, expectedDigest, currentManifest, err := detachResolver.CheckDetachReady(s.installedContext(ctx, auth.LocalAdmin, ""), pkgName)
	if err != nil {
		return model.PluginAutomationDetachResult{}, err
	}
	if !currentManifest.AutomationBelongsToManifest(orig) {
		return model.PluginAutomationDetachResult{}, errors.ErrConflict.New("Plugin rule is no longer declared in the current plugin version")
	}

	resolved, err := detachResolver.ResolvePluginAutomationIgnoreEnabled(s.installedContext(ctx, auth.LocalAdmin, ""), pkgName, orig.ID, spec)
	if err != nil {
		return model.PluginAutomationDetachResult{}, errors.ErrConflict.Wrap(err, "Cannot resolve plugin rule for detach")
	}
	if resolved.Epoch != expectedEpoch || resolved.Digest != expectedDigest {
		return model.PluginAutomationDetachResult{}, errors.ErrConflict.New("Plugin state changed during detach; retry")
	}

	boundAct := resolved.Action
	var pluginDeps []string
	if boundAct.Kind == "agent" {
		boundAct.Prompt = bakeAgentPluginConfig(boundAct.Prompt, resolved.SanitizedConfigJSON)
	} else if boundAct.Kind == "tool" && boundAct.Tool != "" {
		pluginDeps = append(pluginDeps, boundAct.Tool)
	}

	actionJSON, err := sqltype.EncodeJSON(boundAct)
	if err != nil {
		return model.PluginAutomationDetachResult{}, err
	}
	rules := resolved.SessionRules
	if rules == nil {
		rules = []model.SessionRules{}
	}
	rulesJSON, err := sqltype.EncodeJSON(rules)
	if err != nil {
		return model.PluginAutomationDetachResult{}, err
	}

	now := sqltype.NormalizeTime(time.Now())
	detached := model.Automation{
		ID:              base.NewTaskID(),
		OwnerPlugin:     "",
		BotID:           "",
		DedupKey:        "",
		Subject:         subject,
		Name:            orig.Name,
		Trigger:         orig.Trigger,
		Events:          sqltype.StringList(slices.Clone([]string(orig.Events))),
		At:              orig.At,
		EverySeconds:    orig.EverySeconds,
		Cron:            orig.Cron,
		SessionRules:    rulesJSON,
		Enabled:         orig.Enabled,
		Suspended:       false,
		MessageFilters:  orig.MessageFilters,
		Senders:         orig.Senders,
		Action:          actionJSON,
		PermissionMode:  cmp.Or(orig.PermissionMode, model.ChatPermissionStandard),
		RecentMessages:  orig.RecentMessages,
		DebounceSeconds: orig.DebounceSeconds,
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	if err := s.bindAction(ctx, &detached, nil); err != nil {
		return model.PluginAutomationDetachResult{}, err
	}
	if err := resetSchedule(&detached, now); err != nil {
		return model.PluginAutomationDetachResult{}, err
	}

	err = s.store.WorkspaceWrite(ctx, func(tx *db.WorkspaceTx) error {
		pkgRow, pErr := tx.PluginPackage(pkgName)
		if pErr != nil {
			return errors.ErrConflict.Wrap(pErr, "Plugin is no longer installed")
		}
		if !pkgRow.Enabled || pkgRow.Epoch != expectedEpoch || (pkgRow.Digest != "" && pkgRow.Digest != expectedDigest) {
			return errors.ErrConflict.New("Plugin state changed concurrently during detach; retry")
		}
		curRule, rErr := tx.AutomationTx(orig.ID)
		if rErr != nil {
			return errors.ErrConflict.Wrap(rErr, "Plugin automation no longer exists")
		}
		if curRule.OwnerPlugin != pkgName || curRule.BotID != "" {
			return errors.ErrConflict.New("Plugin automation changed concurrently during detach; retry")
		}
		if err := tx.CreateAutomationTx(&detached); err != nil {
			return err
		}
		return tx.UpdatePluginAutomation(orig.ID, map[string]any{
			"enabled":     false,
			"next_run_at": time.Time{},
			"updated_at":  now,
		})
	})
	if err != nil {
		return model.PluginAutomationDetachResult{}, err
	}

	return model.PluginAutomationDetachResult{
		Automation:         detached,
		PermissionMode:     detached.PermissionMode,
		PluginDependencies: sortedUniqueStrings(pluginDeps),
	}, nil
}
