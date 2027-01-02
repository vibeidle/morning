package task

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"strings"

	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// RuleEvalReason enumerates deterministic read-only evaluation outcomes (all backed by real matcher capabilities).
type RuleEvalReason string

const (
	EvalMatched           RuleEvalReason = "matched"
	EvalDisabled          RuleEvalReason = "disabled"
	EvalBotDisabled       RuleEvalReason = "bot_disabled"
	EvalTriggerMismatch   RuleEvalReason = "trigger_mismatch"
	EvalEventTypeMismatch RuleEvalReason = "event_type_mismatch"
	EvalSourcePermission  RuleEvalReason = "source_permission"
	EvalSessionMismatch   RuleEvalReason = "session_mismatch"
	EvalSenderUnresolved  RuleEvalReason = "sender_unresolved"
	EvalSenderMismatch    RuleEvalReason = "sender_mismatch"
	EvalFilterMismatch    RuleEvalReason = "filter_mismatch"
	EvalPluginSkipped     RuleEvalReason = "plugin_skipped"
	EvalPluginMissing     RuleEvalReason = "plugin_missing"
	EvalInvalidRules      RuleEvalReason = "invalid_rules"
)

// Diagnostic detail messages for read-only evaluation and event diagnosis.
const (
	DetailDirectStateUnresolved = "Session type is not cached; cannot confirm direct chat."
)

// RuleEvalResult reports the strictly read-only evaluation outcome of a single Automation against one EventLog entry.
type RuleEvalResult struct {
	Matched           bool
	NeedsContentCheck bool
	Reason            RuleEvalReason
	Detail            string
	ResolvedRule      model.Automation
	ResolvedCoalesce  string
	BotStopEpoch      int64
	DirectState       model.DirectState
	Filters           []model.MessageFilter
}

type directStateResolver func(ctx context.Context, automation model.Automation, channelID base.ChannelID, sessionID string) (model.DirectState, error)

// resolveSessionDirectState classifies (channelID, sessionID) from in-memory SessionTargets without issuing RPCs.
// queryable is true only when no authoritative observation exists in the current connection epoch.
func resolveSessionDirectState(targets *model.SessionTargets, channelID base.ChannelID, sessionID string) (state model.DirectState, queryable bool) {
	if channelID == "" || sessionID == "" {
		return model.DirectStateUnresolved, false
	}
	if targets == nil {
		return model.DirectStateUnresolved, true
	}
	snap := targets.Lookup(channelID, sessionID)
	switch snap.State {
	case model.SessionTargetResolved:
		if snap.GroupID == "" && snap.ContactID != "" {
			return model.DirectStateDirect, false
		}
		if snap.GroupID != "" {
			return model.DirectStateNotDirect, false
		}
		return model.DirectStateUnresolved, false
	case model.SessionTargetAuthoritativeUnknown:
		return model.DirectStateUnresolved, false
	default:
		return model.DirectStateUnresolved, true
	}
}

func summarizeContentFilters(filters []model.MessageFilter) string {
	var contains, prefixes, ignore []string
	seenC, seenP, seenI := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, f := range filters {
		for _, v := range f.Contains {
			k := strings.ToLower(v)
			if !seenC[k] {
				seenC[k] = true
				contains = append(contains, v)
			}
		}
		for _, v := range f.Prefixes {
			k := strings.ToLower(v)
			if !seenP[k] {
				seenP[k] = true
				prefixes = append(prefixes, v)
			}
		}
		for _, v := range f.IgnorePrefixes {
			k := strings.ToLower(v)
			if !seenI[k] {
				seenI[k] = true
				ignore = append(ignore, v)
			}
		}
	}
	var parts []string
	if len(contains) > 0 {
		parts = append(parts, "contains: "+strings.Join(contains, ", "))
	}
	if len(prefixes) > 0 {
		parts = append(parts, "prefixes: "+strings.Join(prefixes, ", "))
	}
	if len(ignore) > 0 {
		parts = append(parts, "ignorePrefixes: "+strings.Join(ignore, ", "))
	}
	return strings.Join(parts, "; ")
}

// EvaluateRule performs a strictly read-only evaluation of automation against ev without mutating storage
// (never writes schedule_error, never triggers live dev-plugin reload writes, never issues upstream RPCs).
// When botState is provided, it avoids redundant bot queries; otherwise EvaluateRule reads bot state directly.
func (s *Service) EvaluateRule(ctx context.Context, automation model.Automation, ev model.EventLog, baseMsg *model.MessageInput, senderErr error, botState *botEffectiveCache) (RuleEvalResult, error) {
	return s.evaluateRule(ctx, automation, ev, baseMsg, senderErr, botState, true, nil)
}

func (s *Service) evaluateRule(ctx context.Context, automation model.Automation, ev model.EventLog, baseMsg *model.MessageInput, senderErr error, botState *botEffectiveCache, readOnly bool, resolveDirect directStateResolver) (RuleEvalResult, error) {
	res := RuleEvalResult{ResolvedRule: automation}
	if !automation.Enabled || automation.Suspended {
		res.Reason = EvalDisabled
		return res, nil
	}

	isMessage := ev.Type == model.MessageCreated
	wantTrigger := "event"
	if isMessage {
		wantTrigger = "message"
	}
	if automation.Trigger != wantTrigger {
		res.Reason = EvalTriggerMismatch
		return res, nil
	}
	if !isMessage && automation.OwnerPlugin == "" && !matchesAnyEventPattern(automation.Events, ev.Type) {
		res.Reason = EvalEventTypeMismatch
		return res, nil
	}

	if automation.BotID != "" {
		effective, stopEpoch, err := s.lookupBotState(ctx, automation, botState)
		if err != nil {
			return res, err
		}
		if !effective {
			res.Reason = EvalBotDisabled
			return res, nil
		}
		res.BotStopEpoch = stopEpoch
	}

	if automation.OwnerPlugin != "" {
		resolved, resolvedCoalesce, resolveErr := s.resolvePluginAutomationWithMeta(ctx, automation, readOnly)
		if resolveErr != nil {
			if errors.Is(resolveErr, errors.ErrNotFound) {
				res.Reason = EvalPluginMissing
				return res, nil
			}
			if errors.Is(resolveErr, model.ErrPluginAutomationSkipped) {
				res.Reason = EvalPluginSkipped
				res.Detail = cmp.Or(errors.Describe(resolveErr).Detail, errors.Describe(resolveErr).Message)
				return res, nil
			}
			return res, resolveErr
		}
		if !resolved.Enabled || resolved.Suspended {
			res.Reason = EvalDisabled
			return res, nil
		}
		if resolved.Trigger != wantTrigger {
			res.Reason = EvalTriggerMismatch
			return res, nil
		}
		if !isMessage && !matchesAnyEventPattern(resolved.Events, ev.Type) {
			res.Reason = EvalEventTypeMismatch
			return res, nil
		}
		automation = resolved
		res.ResolvedRule = resolved
		res.ResolvedCoalesce = resolvedCoalesce
	}

	if ev.ChannelID != "" {
		if err := s.sourceGrant(ctx, automation.Subject, ev.ChannelID); err != nil {
			res.Reason = EvalSourcePermission
			return res, nil
		}
	}

	if isMessage {
		if senderErr != nil {
			res.Reason = EvalSenderUnresolved
			return res, nil
		}
		msg := ev.MatchingInput()
		if baseMsg != nil {
			msg = *baseMsg
		}
		rules, err := automation.SessionRules.Decode[[]model.SessionRules]()
		if err != nil {
			res.Reason = EvalInvalidRules
			return res, nil
		}
		if !model.MatchSessionRules(rules, msg.ChannelID, msg.SessionID, s.labelLookup(), s.sessionTargets, model.SessionMatchOptions{
			EmptyPolicy: model.EmptyDeny,
			CheckSelf:   true,
			IsSelf:      msg.IsSelf,
		}) {
			res.Reason = EvalSessionMismatch
			return res, nil
		}
		if msg.SenderID == "" {
			res.Reason = EvalSenderMismatch
			return res, nil
		}
		if !automation.Senders.IsSQLNull() {
			selection, err := automation.Senders.Decode[model.SenderSelection]()
			if err != nil {
				res.Reason = EvalInvalidRules
				return res, nil
			}
			if len(selection.Allow) > 0 || len(selection.Deny) > 0 {
				if matchesSenderSelection(selection.Deny, msg.ChannelID, msg.SenderID) {
					res.Reason = EvalSenderMismatch
					return res, nil
				}
				if len(selection.Allow) > 0 && !matchesSenderSelection(selection.Allow, msg.ChannelID, msg.SenderID) {
					res.Reason = EvalSenderMismatch
					return res, nil
				}
			}
		}
		filters, err := automation.MessageFilters.Decode[[]model.MessageFilter]()
		if err != nil {
			res.Reason = EvalInvalidRules
			return res, nil
		}
		res.Filters = filters
		directState := model.DirectStateUnresolved
		if model.NeedsDirectCheck(filters) {
			state, queryable := resolveSessionDirectState(s.sessionTargets, msg.ChannelID, msg.SessionID)
			if queryable && resolveDirect != nil {
				resolvedState, resolveErr := resolveDirect(ctx, automation, msg.ChannelID, msg.SessionID)
				if resolveErr != nil {
					return res, resolveErr
				}
				state = resolvedState
			}
			directState = state
		}
		res.DirectState = directState
		if !model.MatchesMessageMetadataFilters(filters, msg, directState) {
			res.Reason = EvalFilterMismatch
			if model.NeedsDirectCheck(filters) && directState == model.DirectStateUnresolved && model.MatchesMessageMetadataFilters(filters, msg, model.DirectStateDirect) {
				res.Detail = DetailDirectStateUnresolved
			}
			return res, nil
		}
		res.Matched = true
		res.Reason = EvalMatched
		if model.HasContentConditions(filters) {
			res.NeedsContentCheck = true
			summary := summarizeContentFilters(filters)
			if summary != "" {
				res.Detail = "Session and trigger matched; content conditions (" + summary + ") require reading the original message."
			} else {
				res.Detail = "Session and trigger matched; content conditions require reading the original message."
			}
		}
		return res, nil
	}

	rules, err := automation.SessionRules.Decode[[]model.SessionRules]()
	if err != nil {
		res.Reason = EvalInvalidRules
		return res, nil
	}
	if len(rules) == 0 && !event.CarriesContent(ev.Type) {
		res.Matched = true
		res.Reason = EvalMatched
		return res, nil
	}
	sessionID := ev.SessionID
	if sessionID == "" && len(ev.Data.Bytes()) > 0 {
		var scope struct {
			SessionID string `json:"sessionID"`
		}
		if err := json.Unmarshal(ev.Data.Bytes(), &scope); err != nil {
			res.Reason = EvalInvalidRules
			return res, nil
		}
		sessionID = scope.SessionID
	}
	if !model.MatchEventSessionRules(rules, ev.Type, ev.ChannelID, sessionID, s.labelLookup(), s.sessionTargets, model.EmptyAllowAll) {
		res.Reason = EvalSessionMismatch
		return res, nil
	}
	res.Matched = true
	res.Reason = EvalMatched
	return res, nil
}

type botEffectiveState struct {
	effective bool
	stopEpoch int64
}

type botEffectiveCache struct {
	states map[base.BotID]botEffectiveState
}

func (s *Service) lookupBotState(ctx context.Context, automation model.Automation, cache *botEffectiveCache) (bool, int64, error) {
	if automation.BotID == "" {
		return automation.Enabled, 0, nil
	}
	if cache != nil {
		if st, ok := cache.states[automation.BotID]; ok {
			return automation.Enabled && st.effective, st.stopEpoch, nil
		}
	}
	effective, stopEpoch, err := s.store.AutomationEffectiveState(ctx, automation)
	if err != nil {
		return false, 0, err
	}
	if cache != nil {
		if cache.states == nil {
			cache.states = make(map[base.BotID]botEffectiveState)
		}
		cache.states[automation.BotID] = botEffectiveState{effective: effective, stopEpoch: stopEpoch}
	}
	return effective, stopEpoch, nil
}

// DiagnoseEvent evaluates all Automations of the matching trigger type against ev strictly read-only
// (never mutates DB, never triggers dev plugin reloads, never fetches upstream message bodies or session metadata, never invokes LLMs).
func (s *Service) DiagnoseEvent(ctx context.Context, ev model.EventLog) ([]model.EventRuleDiagnostic, error) {
	trigger := "event"
	if ev.Type == model.MessageCreated {
		trigger = "message"
	}
	rules, err := s.store.AllAutomationsByTrigger(ctx, trigger)
	if err != nil {
		return nil, err
	}
	cache := newBatchEvalCache(nil, 0)
	var baseMsg *model.MessageInput
	var senderErr error
	if ev.Type == model.MessageCreated {
		msg := ev.MatchingInput()
		senderErr = s.identifySenderCached(ctx, &msg, cache)
		baseMsg = &msg
	}
	eventRefTime := ev.AdmittedAt
	if eventRefTime.IsZero() {
		eventRefTime = ev.Time
	}
	items := make([]model.EventRuleDiagnostic, 0, len(rules))
	for _, rule := range rules {
		res, evalErr := s.EvaluateRule(ctx, rule, ev, baseMsg, senderErr, &cache.bots)
		if evalErr != nil {
			return nil, evalErr
		}
		items = append(items, model.EventRuleDiagnostic{
			AutomationID:          rule.ID,
			Name:                  rule.Name,
			Enabled:               rule.Enabled,
			RuleUpdatedAt:         rule.UpdatedAt,
			RuleUpdatedAfterEvent: !eventRefTime.IsZero() && rule.UpdatedAt.After(eventRefTime),
			Matched:               res.Matched,
			NeedsContentCheck:     res.NeedsContentCheck,
			Reason:                string(res.Reason),
			Detail:                res.Detail,
		})
	}
	return items, nil
}
