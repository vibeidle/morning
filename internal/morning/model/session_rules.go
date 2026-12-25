package model

import (
	"slices"

	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
)

// SessionRules selects only message sources; it does not also configure person filtering or data read implementations.
type SessionRules struct {
	// Self controls message triggers on this binding only: exclude (default), include, or only.
	Self string `json:"self,omitempty"`
	// ChannelID is the required local Channel ID.
	ChannelID base.ChannelID `json:"channelID"`

	// SessionIDs lists exact session IDs; empty means all available sessions in the Channel. Wildcards and name matching are not supported.
	SessionIDs []string `json:"sessionIDs"`

	// Labels optionally narrows sessions within ChannelID to identities carrying all specified organizational labels (AND semantics).
	Labels []string `json:"labels,omitempty"`
}

// SessionLabelLookup reports whether a canonical identity URI carries all required labels.
// Hot-path implementations must serve this purely from an in-memory snapshot with zero database queries.
type SessionLabelLookup func(identityURI string, required []string) bool

// EmptyRulePolicy controls how an empty SessionRules slice is evaluated.
type EmptyRulePolicy int

const (
	// EmptyDeny rejects when no rules are configured (used by message triggers).
	EmptyDeny EmptyRulePolicy = iota
	// EmptyAllowAll matches any source when no rules are configured (used by event triggers).
	EmptyAllowAll
)

// SessionMatchOptions configures MatchSessionRules.
type SessionMatchOptions struct {
	EmptyPolicy EmptyRulePolicy
	CheckSelf   bool
	IsSelf      bool
}

// MatchSessionRules evaluates rules against (channelID, sessionID) using arbitrated live SessionTargets and zero-DB labels.
func MatchSessionRules(rules []SessionRules, channelID base.ChannelID, sessionID string, lookup SessionLabelLookup, targets *SessionTargets, opts SessionMatchOptions) bool {
	if len(rules) == 0 {
		return opts.EmptyPolicy == EmptyAllowAll
	}
	for _, rule := range rules {
		if !targets.MatchesRule(rule, channelID, sessionID, lookup) {
			continue
		}
		if opts.CheckSelf {
			if !opts.IsSelf && rule.Self == "only" {
				continue
			}
			if opts.IsSelf && rule.Self != "include" && rule.Self != "only" {
				continue
			}
		}
		return true
	}
	return false
}

// MatchEventSessionRules applies unified channel-event session-scope semantics shared by Event Automations and Webhooks:
//   - Content-carrying events (message.*, subsession.updated) require a non-empty sessionID.
//   - Session-level events (sessionID != "") match strictly against sessionIDs and labels.
//   - Channel-level events (sessionID == "") match by channelID only, even when a rule narrows sessionIDs or labels.
func MatchEventSessionRules(rules []SessionRules, eventType string, channelID base.ChannelID, sessionID string, lookup SessionLabelLookup, targets *SessionTargets, emptyPolicy EmptyRulePolicy) bool {
	if event.CarriesContent(eventType) && sessionID == "" {
		return false
	}
	if len(rules) == 0 {
		return emptyPolicy == EmptyAllowAll
	}
	if sessionID == "" {
		for _, rule := range rules {
			if rule.ChannelID == channelID {
				return true
			}
		}
		return false
	}
	return MatchSessionRules(rules, channelID, sessionID, lookup, targets, SessionMatchOptions{
		EmptyPolicy: emptyPolicy,
	})
}

// Matches reports whether a rule covers a session by ChannelID and SessionIDs.
// Callers supporting SessionRules.Labels should use MatchesWithLabels.
func (r SessionRules) Matches(ref SessionRef) bool {
	if r.ChannelID != ref.ChannelID {
		return false
	}
	return len(r.SessionIDs) == 0 || (ref.SessionID != "" && slices.Contains(r.SessionIDs, ref.SessionID))
}

// MatchesWithLabels reports whether a rule covers a session by ChannelID, SessionIDs, and Labels.
// This is the sole rule matching semantics, shared by Automation message admission, scheduled session expansion, and webhook source selection.
func (r SessionRules) MatchesWithLabels(ref SessionRef, groupID, contactID string, hasLabels SessionLabelLookup) bool {
	if !r.Matches(ref) {
		return false
	}
	if len(r.Labels) == 0 {
		return true
	}
	if hasLabels == nil || ref.SessionID == "" {
		return false
	}
	if groupID != "" {
		return hasLabels(uri.FormatIdentityURI(string(ref.ChannelID), IdentityKindGroup, groupID), r.Labels)
	}
	if contactID != "" {
		return hasLabels(uri.FormatIdentityURI(string(ref.ChannelID), IdentityKindContact, contactID), r.Labels)
	}
	return hasLabels(uri.FormatIdentityURI(string(ref.ChannelID), IdentityKindGroup, ref.SessionID), r.Labels) ||
		hasLabels(uri.FormatIdentityURI(string(ref.ChannelID), IdentityKindContact, ref.SessionID), r.Labels)
}

// MatchLabelSnapshot returns a pure in-memory SessionLabelLookup over an identityURI -> label-set snapshot.
func MatchLabelSnapshot(snapshot map[string]map[string]struct{}) SessionLabelLookup {
	return func(identityURI string, required []string) bool {
		if len(required) == 0 {
			return true
		}
		if len(snapshot) == 0 || identityURI == "" {
			return false
		}
		set := snapshot[identityURI]
		if len(set) == 0 {
			return false
		}
		for _, label := range required {
			if _, ok := set[label]; !ok {
				return false
			}
		}
		return true
	}
}
