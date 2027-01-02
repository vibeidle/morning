package plugin

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	stderrors "errors"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/robfig/cron/v3"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

type symbolicRef struct {
	Template string
	Config   string
}

func parseSymbolicRef(raw jsontext.Value) (symbolicRef, bool, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return symbolicRef{}, false, nil
	}
	var obj map[string]jsontext.Value
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return symbolicRef{}, false, nil
	}
	_, hasTpl := obj["$template"]
	_, hasCfg := obj["$config"]
	if !hasTpl && !hasCfg {
		return symbolicRef{}, false, nil
	}
	if len(obj) != 1 {
		return symbolicRef{}, true, errors.ErrInvalidArgument.New("Symbolic reference object must contain only $template or $config")
	}
	if hasTpl {
		var tpl string
		if err := json.Unmarshal(obj["$template"], &tpl); err != nil || strings.TrimSpace(tpl) == "" {
			return symbolicRef{}, true, errors.ErrInvalidArgument.New("$template reference must be a non-empty string")
		}
		return symbolicRef{Template: tpl}, true, nil
	}
	var cfgKey string
	if err := json.Unmarshal(obj["$config"], &cfgKey); err != nil || strings.TrimSpace(cfgKey) == "" {
		return symbolicRef{}, true, errors.ErrInvalidArgument.New("$config reference must be a non-empty string")
	}
	return symbolicRef{Config: cfgKey}, true, nil
}

func parsePluginCron(spec string) (cron.Schedule, error) {
	if len(strings.Fields(spec)) != 5 {
		return nil, errors.ErrInvalidArgument.New("Cron requires five fields in the service timezone")
	}
	parsed, err := cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow).Parse(spec)
	if err != nil {
		return nil, errors.ErrInvalidArgument.New("Invalid five-field cron expression")
	}
	return parsed, nil
}

func nextPluginCron(spec string, after time.Time) (time.Time, error) {
	parsed, err := parsePluginCron(spec)
	if err != nil {
		return time.Time{}, err
	}
	next := parsed.Next(after.Local())
	if next.IsZero() {
		return time.Time{}, errors.ErrInvalidArgument.New("Cron has no future occurrence")
	}
	return sqltype.NormalizeTime(next), nil
}

func configSchemaPropertySet(m model.PluginManifest) map[string]bool {
	out := map[string]bool{}
	if len(bytes.TrimSpace(m.ConfigSchema)) > 0 {
		var doc struct {
			Properties map[string]jsontext.Value `json:"properties"`
		}
		if json.Unmarshal(m.ConfigSchema, &doc) == nil {
			for key := range doc.Properties {
				out[key] = true
			}
		}
	}
	if len(bytes.TrimSpace(m.Config)) > 0 {
		if defaults, err := decodeConfigObject(m.Config); err == nil {
			for key := range defaults {
				out[key] = true
			}
		}
	}
	return out
}

func validateSymbolicInputRefs(raw jsontext.Value, templates map[string]bool, configKeys map[string]bool, sensitive map[string]bool) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil
	}
	if ref, isRef, err := parseSymbolicRef(trimmed); err != nil {
		return err
	} else if isRef {
		if ref.Template != "" {
			if !templates[ref.Template] {
				return errors.ErrInvalidArgument.New("Automation $template references undeclared template: " + ref.Template)
			}
			return nil
		}
		if sensitive[ref.Config] {
			return errors.ErrInvalidArgument.New("Automation $config cannot reference writeOnly key: " + ref.Config)
		}
		if !configKeys[ref.Config] {
			return errors.ErrInvalidArgument.New("Automation $config references undeclared config key: " + ref.Config)
		}
		return nil
	}
	switch trimmed[0] {
	case '{':
		var obj map[string]jsontext.Value
		if err := json.Unmarshal(trimmed, &obj); err != nil {
			return errors.ErrInvalidArgument.New("Automation action.input must be valid JSON")
		}
		for _, val := range obj {
			if err := validateSymbolicInputRefs(val, templates, configKeys, sensitive); err != nil {
				return err
			}
		}
	case '[':
		var arr []jsontext.Value
		if err := json.Unmarshal(trimmed, &arr); err != nil {
			return errors.ErrInvalidArgument.New("Automation action.input must be valid JSON")
		}
		for _, item := range arr {
			if err := validateSymbolicInputRefs(item, templates, configKeys, sensitive); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateAutomationBundle(m model.PluginManifest) error {
	if m.Automation == nil {
		return nil
	}
	perms := m.PermissionSet()
	seenBots := make(map[string]struct{}, len(m.Automation.Bots))
	for _, b := range m.Automation.Bots {
		if !uiIDPattern.MatchString(b.Key) {
			return errors.ErrInvalidArgument.New("Invalid automation bot key: " + b.Key)
		}
		if _, dup := seenBots[b.Key]; dup {
			return errors.ErrInvalidArgument.New("Duplicate automation bot key: " + b.Key)
		}
		seenBots[b.Key] = struct{}{}
		name := strings.TrimSpace(b.Name)
		if name == "" || strings.ContainsRune(b.Name, 0) || utf8.RuneCountInString(name) > 64 {
			return errors.ErrInvalidArgument.New("Automation bot name is required (<=64 runes): " + b.Key)
		}
		if strings.ContainsRune(b.Description, 0) || utf8.RuneCountInString(b.Description) > 200 {
			return errors.ErrInvalidArgument.New("Automation bot description invalid (<=200 runes): " + b.Key)
		}
		if strings.ContainsRune(b.Avatar, 0) {
			return errors.ErrInvalidArgument.New("Automation bot avatar cannot contain NUL: " + b.Key)
		}
		if !validPath(b.Soul) || !strings.HasSuffix(strings.ToLower(b.Soul), ".md") {
			return errors.ErrInvalidArgument.New("Automation bot soul must be a relative .md path: " + b.Key)
		}
	}

	templates := make(map[string]bool, len(m.Templates))
	for _, tpl := range m.Templates {
		templates[tpl] = true
	}
	configKeys := configSchemaPropertySet(m)
	sensitive := sensitiveConfigKeys(m.ConfigSchema)
	bindingSpecs, err := parseConfigBindingSpecs(m.ConfigSchema)
	if err != nil {
		return err
	}
	seenKeys := make(map[string]struct{}, len(m.Automation.Rules))
	for _, r := range m.Automation.Rules {
		if !uiIDPattern.MatchString(r.Key) {
			return errors.ErrInvalidArgument.New("Invalid automation rule key: " + r.Key)
		}
		if _, dup := seenKeys[r.Key]; dup {
			return errors.ErrInvalidArgument.New("Duplicate automation rule key: " + r.Key)
		}
		seenKeys[r.Key] = struct{}{}
		if strings.TrimSpace(r.Name) == "" || strings.ContainsRune(r.Name, 0) {
			return errors.ErrInvalidArgument.New("Automation rule name is required: " + r.Key)
		}
		if r.Bot != "" {
			if _, exists := seenBots[r.Bot]; !exists {
				return errors.ErrInvalidArgument.New("Automation rule references undeclared bot: " + r.Bot)
			}
		}
		if !slices.Contains([]string{"manual", "cron", "interval", "message", "event"}, r.Trigger) {
			return errors.ErrInvalidArgument.New("Unsupported automation rule trigger: " + r.Trigger)
		}
		if r.Trigger != "cron" && r.Cron != "" || r.Trigger != "interval" && r.IntervalSeconds != 0 || r.Trigger != "event" && len(r.Events) > 0 {
			return errors.ErrInvalidArgument.New("Automation rule trigger parameters must match trigger type: " + r.Key)
		}
		switch r.Trigger {
		case "manual":
		case "cron":
			if _, err := nextPluginCron(r.Cron, time.Now()); err != nil {
				return errors.ErrInvalidArgument.Wrap(err, "automation/rules/"+r.Key)
			}
		case "interval":
			if r.IntervalSeconds <= 0 || r.IntervalSeconds > math.MaxInt64/int64(time.Second) {
				return errors.ErrInvalidArgument.New("Automation rule intervalSeconds must be positive: " + r.Key)
			}
		case "event":
			if len(r.Events) == 0 {
				return errors.ErrInvalidArgument.New("Event automation rule requires non-empty events: " + r.Key)
			}
			if !perms.Has(model.PluginPermEventsRead) {
				return errors.ErrInvalidArgument.New("Event automation rule requires events.read permission: " + r.Key)
			}
			needsChannelsRead := false
			for _, evType := range r.Events {
				if !base.ValidKey(evType) || strings.ContainsAny(evType, " \t\r\n*") || !model.EventTriggerType(evType) {
					return errors.ErrInvalidArgument.New("Invalid automation rule event type: " + evType)
				}
				if !strings.HasPrefix(evType, "plugin.") {
					needsChannelsRead = true
				}
			}
			if needsChannelsRead && !perms.Has(model.PluginPermChannelsRead) {
				return errors.ErrInvalidArgument.New("Non-plugin event automation rule requires channels.read permission: " + r.Key)
			}
		case "message":
			if !perms.Has(model.PluginPermChannelsRead) {
				return errors.ErrInvalidArgument.New("Message automation rule requires channels.read permission: " + r.Key)
			}
			if len(r.SessionRules) == 0 {
				return errors.ErrInvalidArgument.New("Message automation rule requires sessionRules: " + r.Key)
			}
		}
		if r.DebounceSeconds < 0 {
			return errors.ErrInvalidArgument.New("Automation rule debounceSeconds cannot be negative: " + r.Key)
		}
		if r.Trigger != "message" && (r.DebounceSeconds > 0 || len(r.MessageFilters) > 0) {
			return errors.ErrInvalidArgument.New("Automation rule debounceSeconds and messageFilters require trigger \"message\": " + r.Key)
		}
		if r.Trigger == "message" && len(r.MessageFilters) > 0 {
			if _, err := model.NormalizeMessageFilters(r.MessageFilters); err != nil {
				return err
			}
		}
		if r.Coalesce != "" && r.Coalesce != "latest" && r.Coalesce != "none" {
			return errors.ErrInvalidArgument.New("Automation rule coalesce must be latest or none: " + r.Key)
		}
		if r.RecentMessages < 0 || r.RecentMessages > 10000 {
			return errors.ErrInvalidArgument.New("Automation rule recentMessages must be between 0 and 10000: " + r.Key)
		}
		if r.RecentMessages > 0 && r.Action.Kind != "agent" {
			return errors.ErrInvalidArgument.New("Automation rule recentMessages is only allowed for action.kind=\"agent\": " + r.Key)
		}
		if r.PermissionMode != "" {
			if _, err := model.NormalizeChatPermissionMode(r.PermissionMode); err != nil {
				return err
			}
		}
		for _, sr := range r.SessionRules {
			if !slices.Contains([]string{"", "exclude", "include", "only"}, sr.Self) {
				return errors.ErrInvalidArgument.New("Automation sessionRules self must be exclude, include, or only")
			}
			if (sr.Self == "include" || sr.Self == "only") && len(sr.SessionIDs) == 0 {
				return errors.ErrInvalidArgument.New("Automation sessionRules including self requires explicit sessionIDs")
			}
			for _, sid := range sr.SessionIDs {
				if !base.ValidKey(sid) {
					return errors.ErrInvalidArgument.New("Automation sessionRules sessionIDs must be non-empty identifiers")
				}
			}
			if len(sr.Labels) > 0 {
				if _, err := model.NormalizeIdentityLabels(sr.Labels); err != nil {
					return err
				}
			}
			trimmedCh := bytes.TrimSpace(sr.ChannelID)
			if len(trimmedCh) == 0 {
				return errors.ErrInvalidArgument.New("Automation sessionRules channelID is required")
			}
			if trimmedCh[0] == '"' {
				var chID string
				if err := json.Unmarshal(trimmedCh, &chID); err != nil || base.ChannelID(chID).Validate() != nil {
					return errors.ErrInvalidArgument.New("Invalid automation sessionRules channelID")
				}
			} else if ref, isRef, err := parseSymbolicRef(trimmedCh); err != nil {
				return err
			} else if !isRef || ref.Config == "" {
				return errors.ErrInvalidArgument.New("Automation sessionRules channelID must be a channelID string or {\"$config\":\"<key>\"}")
			} else {
				spec, ok := bindingSpecs[ref.Config]
				if !ok || spec.Kind != bindingFormatChannel {
					return errors.ErrInvalidArgument.New("Automation sessionRules $config must reference a morning-channel configSchema key: " + ref.Config)
				}
			}
		}
		if err := validateAutomationRuleAction(m, r, perms, templates, configKeys, sensitive); err != nil {
			return err
		}
	}
	return nil
}

func validateAutomationRuleAction(m model.PluginManifest, r model.PluginAutomationRule, perms model.PluginPermissionSet, templates, configKeys, sensitive map[string]bool) error {
	act := r.Action
	switch act.Kind {
	case "tool":
		if strings.TrimSpace(act.Tool) == "" {
			return errors.ErrInvalidArgument.New("Automation tool action requires action.tool: " + r.Key)
		}
		if strings.Contains(act.Tool, ".") {
			return errors.ErrInvalidArgument.New("Automation action.tool must be a package-local short name without package prefix: " + act.Tool)
		}
		if _, exists := m.Tools[act.Tool]; !exists {
			return errors.ErrInvalidArgument.New("Automation action.tool not found in manifest.tools: " + act.Tool)
		}
		if act.Script != "" || act.Prompt != "" || act.Reasoning != "" || act.MaxSteps != 0 {
			return errors.ErrInvalidArgument.New("Automation tool action cannot include script or agent fields: " + r.Key)
		}
		if len(bytes.TrimSpace(act.Input)) > 0 {
			if !act.Input.IsValid() || act.Input.Kind() != '{' {
				return errors.ErrInvalidArgument.New("Automation action.input must be a JSON object: " + r.Key)
			}
			if ref, isRef, err := parseSymbolicRef(act.Input); err != nil {
				return err
			} else if isRef && ref.Template != "" {
				return errors.ErrInvalidArgument.New("Automation action.input root cannot be a $template reference: " + r.Key)
			}
			if err := validateSymbolicInputRefs(act.Input, templates, configKeys, sensitive); err != nil {
				return err
			}
		}
	case "script":
		if !validPath(act.Script) || (!strings.HasSuffix(act.Script, ".js") && !strings.HasSuffix(act.Script, ".ts")) {
			return errors.ErrInvalidArgument.New("Automation script action requires a relative .js or .ts script path: " + r.Key)
		}
		if act.Tool != "" || act.Prompt != "" || act.Reasoning != "" || act.MaxSteps != 0 {
			return errors.ErrInvalidArgument.New("Automation script action cannot include tool or agent fields: " + r.Key)
		}
		if len(bytes.TrimSpace(act.Input)) > 0 {
			if !act.Input.IsValid() || act.Input.Kind() != '{' {
				return errors.ErrInvalidArgument.New("Automation action.input must be a JSON object: " + r.Key)
			}
			if ref, isRef, err := parseSymbolicRef(act.Input); err != nil {
				return err
			} else if isRef && ref.Template != "" {
				return errors.ErrInvalidArgument.New("Automation action.input root cannot be a $template reference: " + r.Key)
			}
			if err := validateSymbolicInputRefs(act.Input, templates, configKeys, sensitive); err != nil {
				return err
			}
		}
	case "agent":
		if !perms.Has(model.PluginPermLLM) {
			return errors.ErrInvalidArgument.New("Automation agent rule requires llm permission: " + r.Key)
		}
		if strings.TrimSpace(act.Prompt) == "" || strings.ContainsRune(act.Prompt, 0) {
			return errors.ErrInvalidArgument.New("Automation agent action requires a non-empty prompt: " + r.Key)
		}
		if !llm.ValidReasoning(strings.TrimSpace(act.Reasoning)) {
			return errors.ErrInvalidArgument.New("Automation agent reasoning must be off, minimal, low, medium, high, xhigh, or max: " + r.Key)
		}
		if act.MaxSteps < 0 || act.MaxSteps > 256 {
			return errors.ErrInvalidArgument.New("Automation agent maxSteps must be between 0 and 256: " + r.Key)
		}
		if act.Tool != "" || act.Script != "" || len(bytes.TrimSpace(act.Input)) > 0 {
			return errors.ErrInvalidArgument.New("Automation agent action cannot include tool or script fields: " + r.Key)
		}
	default:
		return errors.ErrInvalidArgument.New("Automation action kind must be tool, script, or agent: " + r.Key)
	}
	return nil
}

func concreteSessionRulesFromSpec(specs []model.PluginAutomationSessionRule) []model.SessionRules {
	rules := make([]model.SessionRules, 0, len(specs))
	for _, spec := range specs {
		trimmed := bytes.TrimSpace(spec.ChannelID)
		if len(trimmed) == 0 || trimmed[0] != '"' {
			continue
		}
		var chID string
		if err := json.Unmarshal(trimmed, &chID); err != nil || base.ChannelID(chID).Validate() != nil {
			continue
		}
		sessionIDs := slices.Clone(spec.SessionIDs)
		if sessionIDs == nil {
			sessionIDs = []string{}
		}
		var labels []string
		if len(spec.Labels) > 0 {
			if norm, err := model.NormalizeIdentityLabels(spec.Labels); err == nil {
				labels = norm
			}
		}
		rules = append(rules, model.SessionRules{
			ChannelID:  base.ChannelID(chID),
			SessionIDs: sessionIDs,
			Labels:     labels,
			Self:       spec.Self,
		})
	}
	return rules
}

// buildBoundActionFromManifest builds the persisted automations.action payload.
// A2: plugin "script" rules are stored internally as {kind: "tool", tool: "<pkg>.rule:<key>"}
// while template_spec_json preserves kind="script" and script path for UI/API display.
func buildBoundActionFromManifest(pkgName, ruleKey string, act model.PluginAutomationAction) model.BoundAutomationAction {
	input := jsontext.Value(bytes.TrimSpace(act.Input))
	switch act.Kind {
	case "tool":
		if len(input) == 0 {
			input = jsontext.Value(`{}`)
		}
		return model.BoundAutomationAction{
			Kind:  "tool",
			Tool:  functionName(pkgName, act.Tool),
			Input: input,
		}
	case "script":
		if len(input) == 0 {
			input = jsontext.Value(`{}`)
		}
		return model.BoundAutomationAction{
			Kind:  "tool",
			Tool:  ruleToolName(pkgName, ruleKey),
			Input: input,
		}
	default:
		return model.BoundAutomationAction{
			Kind:      "agent",
			Prompt:    act.Prompt,
			Reasoning: strings.TrimSpace(act.Reasoning),
			MaxSteps:  act.MaxSteps,
		}
	}
}

func ruleToolName(pkgName, ruleKey string) string {
	return pkgName + ".rule:" + ruleKey
}

func sessionRulesSpecSignature(rules []model.PluginAutomationSessionRule) ([]byte, error) {
	if len(rules) == 0 {
		return []byte("[]"), nil
	}
	return json.Marshal(rules, json.Deterministic(true))
}

func initialNextRunAt(trigger, cronSpec string, everySeconds int64, enabled bool, now time.Time) (time.Time, error) {
	if !enabled {
		return time.Time{}, nil
	}
	switch trigger {
	case "interval":
		return sqltype.NormalizeTime(now.Add(time.Duration(everySeconds) * time.Second)), nil
	case "cron":
		return nextPluginCron(cronSpec, now)
	default:
		return time.Time{}, nil
	}
}

func reconcileReenabledNextRun(trigger, cronSpec string, everySeconds int64, currentNext time.Time, now time.Time) (time.Time, bool, error) {
	now = sqltype.NormalizeTime(now)
	switch trigger {
	case "interval":
		if currentNext.IsZero() {
			return sqltype.NormalizeTime(now.Add(time.Duration(everySeconds) * time.Second)), true, nil
		}
		if !currentNext.After(now) {
			d := time.Duration(everySeconds) * time.Second
			return sqltype.NormalizeTime(now.Add(d - now.Sub(currentNext)%d)), true, nil
		}
		return currentNext, false, nil
	case "cron":
		if currentNext.IsZero() || !currentNext.After(now) {
			next, err := nextPluginCron(cronSpec, now)
			return next, true, err
		}
		return currentNext, false, nil
	default:
		return currentNext, false, nil
	}
}

func normalizeSlugBase(raw string) string {
	s := slugNonAlnumPattern.ReplaceAllString(strings.ToLower(strings.TrimSpace(raw)), "-")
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

func allocateUniqueBotSlugTx(tx *db.LibraryTx, desiredBase string) (string, error) {
	baseSlug := normalizeSlugBase(desiredBase)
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
		if _, nodeErr := tx.Node(model.LibraryTarget{Path: "/bots/" + candidate}); nodeErr == nil {
			continue
		}
		return candidate, nil
	}
	return "", errors.ErrConflict.New("Unable to allocate unique bot slug")
}

// syncPluginAutomationBundleTx synchronizes manifest.Automation.{Bots, Rules} inside the caller's LibraryTx.
// - Never overwrites user-controlled bots.model, bots.enabled, or automations.enabled.
// - When pkgActive is false (plugin disabled or awaiting approval), synced bots/rules are kept suspended=true.
// - Disappeared bots/rules during upgrade or rollback are marked suspended=true (never deleted, so re-upgrade restores user state).
// - Returns BotDisableTxResults for any newly suspended bots so the caller runs finishBotStopCascade after commit.
func syncPluginAutomationBundleTx(tx *db.LibraryTx, pkgName string, b model.PluginBundle, now time.Time, pkgActive bool, reconcileReenable bool) ([]db.BotDisableTxResult, error) {
	now = sqltype.NormalizeTime(now)
	var botStops []db.BotDisableTxResult

	existingBots, err := tx.PluginBotsTx(pkgName)
	if err != nil {
		return nil, err
	}
	existingBotByKey := make(map[string]model.Bot, len(existingBots))
	for _, bot := range existingBots {
		existingBotByKey[bot.OwnerKey] = bot
	}
	desiredBotKeys := map[string]struct{}{}
	syncedBotIDByKey := map[string]base.BotID{}

	var declaredBots []model.PluginBot
	var declaredRules []model.PluginAutomationRule
	if b.Manifest.Automation != nil {
		declaredBots = b.Manifest.Automation.Bots
		declaredRules = b.Manifest.Automation.Rules
	}

	for _, decl := range declaredBots {
		desiredBotKeys[decl.Key] = struct{}{}
		soulBytes, ok := b.Files[decl.Soul]
		if !ok {
			return nil, errors.ErrInvalidArgument.New("Automation bot soul file missing: " + decl.Soul)
		}
		if len(soulBytes) > model.BotSoulSectionMaxBytes {
			return nil, errors.ErrContentTooLarge.New("Automation bot soul exceeds 32 KiB: " + decl.Soul)
		}
		soul := string(soulBytes)

		existing, found := existingBotByKey[decl.Key]
		if !found {
			slug, slugErr := allocateUniqueBotSlugTx(tx, pkgName+"-"+decl.Key)
			if slugErr != nil {
				return nil, slugErr
			}
			newBot := model.Bot{
				ID:          base.NewBotID(),
				Slug:        slug,
				Name:        strings.TrimSpace(decl.Name),
				Description: decl.Description,
				Avatar:      decl.Avatar,
				SoulPath:    "",
				Soul:        soul,
				Model:       "",
				Enabled:     true,
				Suspended:   !pkgActive,
				OwnerPlugin: pkgName,
				OwnerKey:    decl.Key,
				CreatedAt:   now,
				UpdatedAt:   now,
			}
			if err := tx.CreateBotTx(&newBot); err != nil {
				return nil, err
			}
			syncedBotIDByKey[decl.Key] = newBot.ID
			continue
		}

		syncedBotIDByKey[decl.Key] = existing.ID
		updates := map[string]any{}
		trimmedName := strings.TrimSpace(decl.Name)
		if existing.Name != trimmedName {
			updates["name"] = trimmedName
		}
		if existing.Description != decl.Description {
			updates["description"] = decl.Description
		}
		if existing.Avatar != decl.Avatar {
			updates["avatar"] = decl.Avatar
		}
		if existing.Soul != soul {
			updates["soul"] = soul
		}
		if existing.SoulPath != "" {
			updates["soul_path"] = ""
		}
		if pkgActive {
			if existing.Suspended {
				updates["suspended"] = false
			}
		} else if !existing.Suspended {
			res, sErr := tx.SuspendBotTx(existing.ID, now)
			if sErr != nil {
				return nil, sErr
			}
			botStops = append(botStops, res)
		}
		if len(updates) > 0 {
			updates["updated_at"] = now
			if err := tx.UpdatePluginBotTx(existing.ID, updates); err != nil {
				return nil, err
			}
		}
	}

	for key, existing := range existingBotByKey {
		if _, keep := desiredBotKeys[key]; !keep {
			if !existing.Suspended {
				res, sErr := tx.SuspendBotTx(existing.ID, now)
				if sErr != nil {
					return nil, sErr
				}
				botStops = append(botStops, res)
			}
		}
	}

	existingRows, err := tx.PluginAutomations(pkgName)
	if err != nil {
		return nil, err
	}
	existingByKey := make(map[string]model.Automation, len(existingRows))
	for _, row := range existingRows {
		existingByKey[row.DedupKey] = row
	}
	desiredRuleKeys := make(map[string]struct{}, len(declaredRules))
	sendersJSON, err := sqltype.EncodeJSON(model.SenderSelection{Allow: []string{}, Deny: []string{}})
	if err != nil {
		return nil, err
	}

	for _, decl := range declaredRules {
		dedupKey := model.PluginAutomationDedupKey(pkgName, decl.Key)
		desiredRuleKeys[dedupKey] = struct{}{}

		permMode := cmp.Or(decl.PermissionMode, model.ChatPermissionStandard)
		cronSpec := ""
		everySeconds := int64(0)
		events := sqltype.StringList{}
		debounceSeconds := int64(0)
		switch decl.Trigger {
		case "cron":
			cronSpec = decl.Cron
		case "interval":
			everySeconds = decl.IntervalSeconds
		case "event":
			events = sqltype.StringList(slices.Clone(decl.Events))
		case "message":
			debounceSeconds = decl.DebounceSeconds
		}

		var botID base.BotID
		if decl.Bot != "" {
			botID = syncedBotIDByKey[decl.Bot]
		}

		var filters []model.MessageFilter
		if decl.Trigger == "message" {
			var normErr error
			filters, normErr = model.NormalizeMessageFilters(decl.MessageFilters)
			if normErr != nil {
				return nil, normErr
			}
		} else {
			filters = []model.MessageFilter{}
		}
		filtersJSON, err := sqltype.EncodeJSON(filters)
		if err != nil {
			return nil, err
		}
		concreteRules := concreteSessionRulesFromSpec(decl.SessionRules)
		rulesJSON, err := sqltype.EncodeJSON(concreteRules)
		if err != nil {
			return nil, err
		}
		boundAction := buildBoundActionFromManifest(pkgName, decl.Key, decl.Action)
		actionJSON, err := sqltype.EncodeJSON(boundAction)
		if err != nil {
			return nil, err
		}
		templateSpec := model.AutomationTemplateSpec{
			Package:      pkgName,
			Key:          decl.Key,
			Bot:          decl.Bot,
			Action:       decl.Action,
			SessionRules: decl.SessionRules,
			Coalesce:     decl.Coalesce,
		}
		templateSpecBytes, err := json.Marshal(templateSpec, json.Deterministic(true))
		if err != nil {
			return nil, err
		}
		templateSpecJSON, err := sqltype.ParseJSON(templateSpecBytes)
		if err != nil {
			return nil, err
		}

		existing, found := existingByKey[dedupKey]
		if !found {
			nextRunAt, err := initialNextRunAt(decl.Trigger, cronSpec, everySeconds, true, now)
			if err != nil {
				return nil, err
			}
			row := model.Automation{
				ID:               base.NewTaskID(),
				OwnerPlugin:      pkgName,
				BotID:            botID,
				TemplateSpecJSON: templateSpecJSON,
				DedupKey:         dedupKey,
				Subject:          auth.LocalAdmin,
				Name:             decl.Name,
				Trigger:          decl.Trigger,
				Events:           events,
				EverySeconds:     everySeconds,
				Cron:             cronSpec,
				NextRunAt:        nextRunAt,
				SessionRules:     rulesJSON,
				Enabled:          true,
				Suspended:        !pkgActive,
				MessageFilters:   filtersJSON,
				Senders:          sendersJSON,
				Action:           actionJSON,
				PermissionMode:   permMode,
				RecentMessages:   decl.RecentMessages,
				DebounceSeconds:  debounceSeconds,
				CreatedAt:        now,
				UpdatedAt:        now,
			}
			if err := tx.CreatePluginAutomation(&row); err != nil {
				return nil, err
			}
			continue
		}

		var prevRulesSig []byte
		if !existing.TemplateSpecJSON.IsSQLNull() {
			if prevSpec, decErr := existing.TemplateSpecJSON.Decode[model.AutomationTemplateSpec](); decErr == nil {
				prevRulesSig, _ = sessionRulesSpecSignature(prevSpec.SessionRules)
			}
		}
		nextRulesSig, err := sessionRulesSpecSignature(decl.SessionRules)
		if err != nil {
			return nil, err
		}
		scheduleChanged := existing.Trigger != decl.Trigger ||
			existing.Cron != cronSpec ||
			existing.EverySeconds != everySeconds ||
			!slices.Equal([]string(existing.Events), []string(events)) ||
			!bytes.Equal(prevRulesSig, nextRulesSig)

		updates := map[string]any{}
		if existing.OwnerPlugin != pkgName {
			updates["owner_plugin"] = pkgName
		}
		if existing.BotID != botID {
			updates["bot_id"] = string(botID)
		}
		if existing.Subject != auth.LocalAdmin {
			updates["principal_id"] = auth.LocalAdmin
		}
		if existing.Name != decl.Name {
			updates["name"] = decl.Name
		}
		if existing.PermissionMode != permMode {
			updates["permission_mode"] = permMode
		}
		if existing.RecentMessages != decl.RecentMessages {
			updates["recent_messages"] = decl.RecentMessages
		}
		if existing.DebounceSeconds != debounceSeconds {
			updates["debounce_seconds"] = debounceSeconds
		}
		if existing.Trigger != decl.Trigger {
			updates["trigger"] = decl.Trigger
		}
		if existing.Cron != cronSpec {
			updates["cron"] = cronSpec
		}
		if existing.EverySeconds != everySeconds {
			updates["every_seconds"] = everySeconds
		}
		if !slices.Equal([]string(existing.Events), []string(events)) {
			updates["events"] = events
		}
		if !bytes.Equal(bytes.TrimSpace(existing.Action.Bytes()), bytes.TrimSpace(actionJSON.Bytes())) {
			updates["action"] = actionJSON
		}
		if !bytes.Equal(bytes.TrimSpace(existing.SessionRules.Bytes()), bytes.TrimSpace(rulesJSON.Bytes())) {
			updates["session_rules"] = rulesJSON
		}
		if !bytes.Equal(bytes.TrimSpace(existing.MessageFilters.Bytes()), bytes.TrimSpace(filtersJSON.Bytes())) {
			updates["message_filters"] = filtersJSON
		}
		if !bytes.Equal(bytes.TrimSpace(existing.TemplateSpecJSON.Bytes()), bytes.TrimSpace(templateSpecJSON.Bytes())) {
			updates["template_spec_json"] = templateSpecJSON
		}
		wasSuspended := existing.Suspended
		if pkgActive {
			if existing.Suspended {
				updates["suspended"] = false
			}
		} else if !existing.Suspended {
			updates["suspended"] = true
		}

		if scheduleChanged {
			nextRunAt, err := initialNextRunAt(decl.Trigger, cronSpec, everySeconds, existing.Enabled && pkgActive, now)
			if err != nil {
				return nil, err
			}
			updates["next_run_at"] = nextRunAt
			updates["schedule_error"] = ""
			updates["once_consumed_at"] = nil
		} else if pkgActive && existing.Enabled && (decl.Trigger == "cron" || decl.Trigger == "interval") {
			if existing.NextRunAt.IsZero() || reconcileReenable || wasSuspended {
				nextRunAt, changed, err := reconcileReenabledNextRun(decl.Trigger, cronSpec, everySeconds, existing.NextRunAt, now)
				if err != nil {
					return nil, err
				}
				if changed {
					updates["next_run_at"] = nextRunAt
					updates["schedule_error"] = ""
				}
			}
		}

		if len(updates) > 0 {
			updates["updated_at"] = now
			if err := tx.UpdatePluginAutomation(existing.ID, updates); err != nil {
				return nil, err
			}
		}
	}

	for dedupKey, existing := range existingByKey {
		if _, keep := desiredRuleKeys[dedupKey]; !keep {
			if !existing.Suspended {
				if err := tx.UpdatePluginAutomation(existing.ID, map[string]any{
					"suspended":  true,
					"updated_at": now,
				}); err != nil {
					return nil, err
				}
			}
		}
	}
	return botStops, nil
}

func isPackageAdmissionError(err error) bool {
	if err == nil {
		return false
	}
	if _, isPathErr := stderrors.AsType[*fs.PathError](err); isPathErr {
		return true
	}
	return errors.Is(err, errReadPackage) ||
		errors.Is(err, ErrApprovalRequired) ||
		errors.Is(err, errBundleDigestMismatch) ||
		errors.Is(err, errors.ErrUnavailable) ||
		errors.Is(err, errors.ErrNotFound) ||
		errors.Is(err, errors.ErrPermissionDenied) ||
		invalidDeclaration(err) ||
		errors.Is(err, fs.ErrNotExist) ||
		errors.Is(err, fs.ErrPermission) ||
		errors.Is(err, fs.ErrInvalid)
}

func findManifestAutomationRule(m model.PluginManifest, key string) (model.PluginAutomationRule, bool) {
	if m.Automation == nil || key == "" {
		return model.PluginAutomationRule{}, false
	}
	for _, r := range m.Automation.Rules {
		if r.Key == key {
			return r, true
		}
	}
	return model.PluginAutomationRule{}, false
}

// ResolvePluginAutomation dynamically verifies package readiness (!NeedsConfig, approved, enabled),
// refreshes the automation row after any live-directory reload, checks that spec.Key still exists
// in the current manifest, and resolves $template and $config symbolic references at admission time.
func (s *Service) ResolvePluginAutomation(ctx context.Context, ownerPlugin string, automationID base.TaskID, spec model.AutomationTemplateSpec) (model.ResolvedPluginAutomation, error) {
	return s.resolvePluginAutomation(ctx, ownerPlugin, automationID, spec, false, false)
}

// ResolvePluginAutomationReadOnly resolves symbolic references strictly from persisted DB/builtin state
// without triggering live dev-directory reloads, disk reads, or any database/library writes.
func (s *Service) ResolvePluginAutomationReadOnly(ctx context.Context, ownerPlugin string, automationID base.TaskID, spec model.AutomationTemplateSpec) (model.ResolvedPluginAutomation, error) {
	return s.resolvePluginAutomation(ctx, ownerPlugin, automationID, spec, false, true)
}

// ResolvePluginAutomationIgnoreEnabled resolves a plugin automation rule even when automation.enabled=false
// (used by M3 Bot group Detach and standalone rule Detach). The plugin itself must still be enabled, approved, and error-free.
func (s *Service) ResolvePluginAutomationIgnoreEnabled(ctx context.Context, ownerPlugin string, automationID base.TaskID, spec model.AutomationTemplateSpec) (model.ResolvedPluginAutomation, error) {
	return s.resolvePluginAutomation(ctx, ownerPlugin, automationID, spec, true, false)
}

func (s *Service) resolvePluginAutomation(ctx context.Context, ownerPlugin string, automationID base.TaskID, spec model.AutomationTemplateSpec, ignoreRuleEnabled, readOnly bool) (model.ResolvedPluginAutomation, error) {
	if ownerPlugin == "" || (spec.Package != "" && spec.Package != ownerPlugin) {
		return model.ResolvedPluginAutomation{}, model.ErrPluginAutomationSkipped.New("Plugin automation owner mismatch")
	}
	ctx, _, err := s.adminContext(ctx)
	if err != nil {
		return model.ResolvedPluginAutomation{}, err
	}
	var (
		row      model.PluginPackage
		manifest model.PluginManifest
		digest   string
	)
	if readOnly {
		row, manifest, err = s.bundleEntryReadOnly(ctx, ownerPlugin)
		digest = row.Digest
	} else {
		var cached *cachedBundle
		row, cached, err = s.bundleEntry(ctx, ownerPlugin, functionEntry{surface: actionSurface})
		if err == nil {
			manifest = cached.bundle.Manifest
			digest = cmp.Or(cached.digest, row.Digest)
		}
	}
	if err != nil {
		if ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return model.ResolvedPluginAutomation{}, err
		}
		if errors.Is(err, ErrApprovalRequired) {
			return model.ResolvedPluginAutomation{}, model.ErrPluginAutomationSkipped.Newf("Plugin %q requires administrator capability approval", ownerPlugin)
		}
		if errors.Is(err, errors.ErrUnavailable) || errors.Is(err, errors.ErrNotFound) {
			return model.ResolvedPluginAutomation{}, model.ErrPluginAutomationSkipped.Newf("Plugin %q is disabled or unavailable", ownerPlugin)
		}
		if isPackageAdmissionError(err) {
			detail := cmp.Or(errors.Describe(err).Detail, errors.Describe(err).Message, err.Error())
			return model.ResolvedPluginAutomation{}, model.ErrPluginAutomationSkipped.Wrap(err, "Plugin "+ownerPlugin+" package invalid: "+detail)
		}
		return model.ResolvedPluginAutomation{}, err
	}
	var refreshedAutomation *model.Automation
	if automationID != "" {
		fresh, loadErr := s.store.Automation(ctx, automationID)
		if loadErr != nil {
			return model.ResolvedPluginAutomation{}, loadErr
		}
		if fresh.OwnerPlugin != ownerPlugin {
			return model.ResolvedPluginAutomation{}, model.ErrPluginAutomationSkipped.New("Plugin automation owner mismatch")
		}
		if fresh.Suspended {
			return model.ResolvedPluginAutomation{}, model.ErrPluginAutomationSkipped.Newf("Plugin %q automation is suspended", ownerPlugin)
		}
		if !ignoreRuleEnabled && !fresh.Enabled {
			return model.ResolvedPluginAutomation{}, model.ErrPluginAutomationSkipped.Newf("Plugin %q automation is disabled", ownerPlugin)
		}
		if !fresh.TemplateSpecJSON.IsSQLNull() {
			freshSpec, decErr := fresh.TemplateSpecJSON.Decode[model.AutomationTemplateSpec]()
			if decErr != nil {
				return model.ResolvedPluginAutomation{}, model.ErrPluginAutomationSkipped.Wrap(decErr, "Invalid plugin automation template_spec_json")
			}
			spec = freshSpec
		}
		freshCopy := fresh
		refreshedAutomation = &freshCopy
	}
	manifestRule, existsInManifest := findManifestAutomationRule(manifest, spec.Key)
	if !existsInManifest {
		return model.ResolvedPluginAutomation{}, model.ErrPluginAutomationSkipped.Newf("Plugin %q automation rule %q is no longer declared", ownerPlugin, spec.Key)
	}
	needsConfig, missing := s.evaluateConfigState(ctx, row, manifest)
	if needsConfig {
		detail := strings.Join(missing, ", ")
		if detail == "" {
			detail = "incomplete configuration"
		}
		return model.ResolvedPluginAutomation{}, model.ErrPluginAutomationSkipped.Newf("Plugin %q requires configuration (%s)", ownerPlugin, detail)
	}

	bindingSpecs, err := parseConfigBindingSpecs(manifest.ConfigSchema)
	if err != nil {
		return model.ResolvedPluginAutomation{}, model.ErrPluginAutomationSkipped.Wrap(err, "Invalid plugin configSchema")
	}
	overrides, err := decodeConfigObject(row.UserConfig.Bytes())
	if err != nil {
		return model.ResolvedPluginAutomation{}, model.ErrPluginAutomationSkipped.Wrap(err, "Invalid plugin user config")
	}
	sensitive := mergedSensitiveKeys(row, manifest.ConfigSchema)
	effectiveRaw, err := effectiveConfigProjected(manifest.ConfigSchema, manifest.Config, row.UserConfig, sensitive)
	if err != nil {
		return model.ResolvedPluginAutomation{}, model.ErrPluginAutomationSkipped.Wrap(err, "Invalid plugin effective config")
	}
	effectiveMap, err := decodeConfigObject(effectiveRaw)
	if err != nil {
		return model.ResolvedPluginAutomation{}, model.ErrPluginAutomationSkipped.Wrap(err, "Invalid plugin effective config")
	}
	publicAgentCfg, err := stripSensitiveConfigKeys(effectiveRaw, sensitive)
	if err != nil {
		return model.ResolvedPluginAutomation{}, model.ErrPluginAutomationSkipped.Wrap(err, "Invalid plugin effective config")
	}
	sanitizedCfgText := ""
	if len(publicAgentCfg) > 0 && string(publicAgentCfg) != "{}" {
		sanitizedCfgText = string(publicAgentCfg)
	}

	var templateBindings map[string]model.PluginTemplateBinding
	templatePaths := map[string]string{}
	if len(manifest.Templates) > 0 || row.PoolNodeID != "" {
		err = s.store.LibraryRead(ctx, func(tx *db.LibraryTx) error {
			var tErr error
			templateBindings, tErr = installedTemplates(tx, ownerPlugin, row.PoolNodeID)
			if tErr != nil {
				return tErr
			}
			for tplName, binding := range templateBindings {
				node, nErr := tx.Node(model.LibraryTarget{Ref: &model.LibraryBinding{NodeID: binding.TableNodeID}})
				if nErr != nil || node.Kind != "table" {
					continue
				}
				if p, pErr := tx.Path(node); pErr == nil {
					templatePaths[tplName] = p
				}
			}
			return nil
		})
		if err != nil {
			if errors.Is(err, ErrTargetMissing) {
				return model.ResolvedPluginAutomation{}, model.ErrPluginAutomationSkipped.Newf("Plugin %q template bindings are missing", ownerPlugin)
			}
			return model.ResolvedPluginAutomation{}, err
		}
	}

	resolvedRules, err := s.resolveSymbolicSessionRules(ctx, ownerPlugin, spec.SessionRules, bindingSpecs, overrides)
	if err != nil {
		return model.ResolvedPluginAutomation{}, err
	}

	resolver := symbolicValueResolver{
		service:          s,
		ctx:              ctx,
		ownerPlugin:      ownerPlugin,
		bindingSpecs:     bindingSpecs,
		overrides:        overrides,
		effectiveMap:     effectiveMap,
		sensitive:        sensitive,
		templateBindings: templateBindings,
		templatePaths:    templatePaths,
	}

	var boundAction model.BoundAutomationAction
	coalesce := cmp.Or(manifestRule.Coalesce, spec.Coalesce)
	switch spec.Action.Kind {
	case "tool":
		toolDecl, exists := manifest.Tools[spec.Action.Tool]
		if !exists {
			return model.ResolvedPluginAutomation{}, model.ErrPluginAutomationSkipped.Newf("Plugin %q tool %q is unavailable", ownerPlugin, spec.Action.Tool)
		}
		if coalesce == "" {
			coalesce = toolDecl.Coalesce
		}
		resolvedInput, err := resolver.resolveActionInput(spec.Action.Input, toolDecl.Parameters)
		if err != nil {
			return model.ResolvedPluginAutomation{}, err
		}
		boundAction = model.BoundAutomationAction{
			Kind:  "tool",
			Tool:  functionName(ownerPlugin, spec.Action.Tool),
			Input: resolvedInput,
		}
	case "script":
		var resolvedInput jsontext.Value
		if len(bytes.TrimSpace(spec.Action.Input)) > 0 {
			resolvedInput, err = resolver.resolveActionInput(spec.Action.Input, nil)
			if err != nil {
				return model.ResolvedPluginAutomation{}, err
			}
		} else {
			resolvedInput = jsontext.Value(`{}`)
		}
		boundAction = model.BoundAutomationAction{
			Kind:  "tool",
			Tool:  ruleToolName(ownerPlugin, spec.Key),
			Input: resolvedInput,
		}
	case "agent":
		boundAction = model.BoundAutomationAction{
			Kind:      "agent",
			Prompt:    spec.Action.Prompt,
			Reasoning: strings.TrimSpace(spec.Action.Reasoning),
			MaxSteps:  spec.Action.MaxSteps,
		}
	default:
		return model.ResolvedPluginAutomation{}, model.ErrPluginAutomationSkipped.New("Unsupported plugin automation action kind")
	}

	return model.ResolvedPluginAutomation{
		Automation:          refreshedAutomation,
		Action:              boundAction,
		SessionRules:        resolvedRules,
		Coalesce:            coalesce,
		Epoch:               row.Epoch,
		Digest:              digest,
		SanitizedConfigJSON: sanitizedCfgText,
	}, nil
}

func (s *Service) resolveSymbolicSessionRules(
	ctx context.Context,
	ownerPlugin string,
	specs []model.PluginAutomationSessionRule,
	bindingSpecs map[string]configBindingSpec,
	overrides map[string]jsontext.Value,
) ([]model.SessionRules, error) {
	resolved := make([]model.SessionRules, 0, len(specs))
	for _, rule := range specs {
		sessionIDs := slices.Clone(rule.SessionIDs)
		if sessionIDs == nil {
			sessionIDs = []string{}
		}
		var labels []string
		if len(rule.Labels) > 0 {
			norm, err := model.NormalizeIdentityLabels(rule.Labels)
			if err != nil {
				return nil, model.ErrPluginAutomationSkipped.Wrap(err, "Invalid automation sessionRule labels")
			}
			labels = norm
		}
		trimmedCh := bytes.TrimSpace(rule.ChannelID)
		if len(trimmedCh) == 0 {
			return nil, model.ErrPluginAutomationSkipped.New("Automation sessionRule channelID is empty")
		}
		if trimmedCh[0] == '"' {
			var chID string
			if err := json.Unmarshal(trimmedCh, &chID); err != nil || base.ChannelID(chID).Validate() != nil {
				return nil, model.ErrPluginAutomationSkipped.New("Invalid automation sessionRule channelID")
			}
			if _, err := s.store.Channel(ctx, chID); err != nil {
				return nil, model.ErrPluginAutomationSkipped.Newf("Configured channel %q for plugin %q is missing", chID, ownerPlugin)
			}
			resolved = append(resolved, model.SessionRules{
				ChannelID:  base.ChannelID(chID),
				SessionIDs: sessionIDs,
				Labels:     labels,
				Self:       rule.Self,
			})
			continue
		}
		ref, isRef, err := parseSymbolicRef(trimmedCh)
		if err != nil || !isRef || ref.Config == "" {
			return nil, model.ErrPluginAutomationSkipped.New("Invalid symbolic channelID in automation sessionRule")
		}
		bSpec, ok := bindingSpecs[ref.Config]
		if !ok || bSpec.Kind != bindingFormatChannel {
			return nil, model.ErrPluginAutomationSkipped.Newf("Channel config %q is not declared in configSchema", ref.Config)
		}
		eval := s.evaluateBindingKey(ctx, ref.Config, bSpec, bindingSpecs, overrides)
		if eval.missing || len(eval.bindings) == 0 {
			return nil, model.ErrPluginAutomationSkipped.Newf("Channel config %q for plugin %q is missing or invalid", ref.Config, ownerPlugin)
		}
		for _, grant := range eval.bindings {
			if _, err := s.store.Channel(ctx, grant.ResourceID); err != nil {
				return nil, model.ErrPluginAutomationSkipped.Newf("Configured channel %q for plugin %q is missing", grant.ResourceID, ownerPlugin)
			}
			resolved = append(resolved, model.SessionRules{
				ChannelID:  base.ChannelID(grant.ResourceID),
				SessionIDs: slices.Clone(sessionIDs),
				Labels:     slices.Clone(labels),
				Self:       rule.Self,
			})
		}
	}
	return resolved, nil
}

type symbolicValueResolver struct {
	service          *Service
	ctx              context.Context
	ownerPlugin      string
	bindingSpecs     map[string]configBindingSpec
	overrides        map[string]jsontext.Value
	effectiveMap     map[string]jsontext.Value
	sensitive        map[string]bool
	templateBindings map[string]model.PluginTemplateBinding
	templatePaths    map[string]string
}

func (r symbolicValueResolver) resolveActionInput(raw jsontext.Value, parameters map[string]string) (jsontext.Value, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return jsontext.Value(`{}`), nil
	}
	if ref, isRef, err := parseSymbolicRef(trimmed); err != nil {
		return nil, model.ErrPluginAutomationSkipped.Wrap(err, "Invalid symbolic reference in automation action.input")
	} else if isRef {
		if ref.Template != "" {
			return nil, model.ErrPluginAutomationSkipped.New("Automation action.input root cannot be a $template reference")
		}
		resolved, err := r.resolveConfigRef(ref.Config, "")
		if err != nil {
			return nil, err
		}
		resolved = bytes.TrimSpace(resolved)
		if len(resolved) == 0 || resolved[0] != '{' {
			return nil, model.ErrPluginAutomationSkipped.Newf("Automation action.input $config %q must resolve to a JSON object", ref.Config)
		}
		var rootObj map[string]jsontext.Value
		if err := json.Unmarshal(resolved, &rootObj); err != nil || rootObj == nil {
			return nil, model.ErrPluginAutomationSkipped.Newf("Automation action.input $config %q must resolve to a JSON object", ref.Config)
		}
		encoded, err := json.Marshal(rootObj, json.Deterministic(true))
		if err != nil {
			return nil, err
		}
		return jsontext.Value(encoded), nil
	}
	var obj map[string]jsontext.Value
	if err := json.Unmarshal(trimmed, &obj); err != nil || obj == nil {
		return nil, model.ErrPluginAutomationSkipped.New("Automation action.input must be a JSON object")
	}
	out := make(map[string]jsontext.Value, len(obj))
	for _, key := range slices.Sorted(maps.Keys(obj)) {
		paramKind := parameters[key]
		val, err := r.resolveValue(obj[key], paramKind)
		if err != nil {
			return nil, err
		}
		out[key] = val
	}
	encoded, err := json.Marshal(out, json.Deterministic(true))
	if err != nil {
		return nil, err
	}
	return jsontext.Value(encoded), nil
}

func (r symbolicValueResolver) resolveValue(raw jsontext.Value, paramKind string) (jsontext.Value, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return trimmed, nil
	}
	if ref, isRef, err := parseSymbolicRef(trimmed); err != nil {
		return nil, model.ErrPluginAutomationSkipped.Wrap(err, "Invalid symbolic reference")
	} else if isRef {
		if ref.Template != "" {
			return r.resolveTemplateRef(ref.Template, paramKind)
		}
		return r.resolveConfigRef(ref.Config, paramKind)
	}
	switch trimmed[0] {
	case '{':
		var obj map[string]jsontext.Value
		if err := json.Unmarshal(trimmed, &obj); err != nil {
			return nil, model.ErrPluginAutomationSkipped.Wrap(err, "Invalid JSON object in automation input")
		}
		out := make(map[string]jsontext.Value, len(obj))
		for _, k := range slices.Sorted(maps.Keys(obj)) {
			v, err := r.resolveValue(obj[k], "")
			if err != nil {
				return nil, err
			}
			out[k] = v
		}
		encoded, err := json.Marshal(out, json.Deterministic(true))
		if err != nil {
			return nil, err
		}
		return jsontext.Value(encoded), nil
	case '[':
		var arr []jsontext.Value
		if err := json.Unmarshal(trimmed, &arr); err != nil {
			return nil, model.ErrPluginAutomationSkipped.Wrap(err, "Invalid JSON array in automation input")
		}
		out := make([]jsontext.Value, len(arr))
		for i, item := range arr {
			v, err := r.resolveValue(item, "")
			if err != nil {
				return nil, err
			}
			out[i] = v
		}
		encoded, err := json.Marshal(out, json.Deterministic(true))
		if err != nil {
			return nil, err
		}
		return jsontext.Value(encoded), nil
	default:
		return slices.Clone(trimmed), nil
	}
}

func (r symbolicValueResolver) resolveTemplateRef(tplName, paramKind string) (jsontext.Value, error) {
	binding, ok := r.templateBindings[tplName]
	if !ok || binding.TableNodeID == "" {
		return nil, model.ErrPluginAutomationSkipped.Newf("Template binding %q for plugin %q is missing", tplName, r.ownerPlugin)
	}
	admissionPath, exists := r.templatePaths[tplName]
	if !exists {
		return nil, model.ErrPluginAutomationSkipped.Newf("Template table %q for plugin %q no longer exists", tplName, r.ownerPlugin)
	}
	if paramKind == "table" {
		target := model.LibraryTarget{
			Ref: &model.LibraryBinding{
				NodeID:        binding.TableNodeID,
				AdmissionPath: admissionPath,
			},
		}
		encoded, err := json.Marshal(target, json.Deterministic(true))
		if err != nil {
			return nil, err
		}
		return jsontext.Value(encoded), nil
	}
	encoded, err := json.Marshal(string(binding.TableNodeID))
	if err != nil {
		return nil, err
	}
	return jsontext.Value(encoded), nil
}

func (r symbolicValueResolver) resolveConfigRef(key, paramKind string) (jsontext.Value, error) {
	if r.sensitive[key] {
		return nil, model.ErrPluginAutomationSkipped.Newf("Config key %q is writeOnly and cannot be interpolated into automation input", key)
	}
	if bSpec, isBinding := r.bindingSpecs[key]; isBinding {
		eval := r.service.evaluateBindingKey(r.ctx, key, bSpec, r.bindingSpecs, r.overrides)
		if eval.missing || len(eval.bindings) == 0 {
			return nil, model.ErrPluginAutomationSkipped.Newf("Config resource %q for plugin %q is missing or invalid", key, r.ownerPlugin)
		}
		if paramKind == "table" && bSpec.Kind == bindingFormatTable {
			nodeID := base.LibraryNodeID(eval.bindings[0].ResourceID)
			var tablePath string
			err := r.service.store.LibraryRead(r.ctx, func(tx *db.LibraryTx) error {
				node, err := tx.Node(model.LibraryTarget{Ref: &model.LibraryBinding{NodeID: nodeID}})
				if err != nil {
					return missingTarget(err)
				}
				if node.Kind != "table" {
					return ErrTargetMissing
				}
				tablePath, err = tx.Path(node)
				return err
			})
			if err != nil {
				return nil, model.ErrPluginAutomationSkipped.Newf("Configured table for config %q no longer exists", key)
			}
			encoded, err := json.Marshal(model.LibraryTarget{
				Ref: &model.LibraryBinding{NodeID: nodeID, AdmissionPath: tablePath},
			}, json.Deterministic(true))
			if err != nil {
				return nil, err
			}
			return jsontext.Value(encoded), nil
		}
		val, ok := r.overrides[key]
		if !ok || len(bytes.TrimSpace(val)) == 0 {
			return nil, model.ErrPluginAutomationSkipped.Newf("Config resource %q for plugin %q is missing", key, r.ownerPlugin)
		}
		return slices.Clone(val), nil
	}
	val, ok := r.effectiveMap[key]
	if !ok || len(bytes.TrimSpace(val)) == 0 {
		return nil, model.ErrPluginAutomationSkipped.Newf("Config key %q for plugin %q is missing", key, r.ownerPlugin)
	}
	return slices.Clone(val), nil
}
