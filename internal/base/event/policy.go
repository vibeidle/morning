package event

import (
	"path"
	"strings"
	"unicode"
	"unicode/utf8"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// MaxEventNameBytes is the maximum UTF-8 byte length of a standard or channel event name or subscription pattern.
const MaxEventNameBytes = 128

// MaxPluginEventNameBytes is the maximum UTF-8 byte length of a plugin-emitted event name (plugin.<64B-pkg>.<64B-name>).
const MaxPluginEventNameBytes = len("plugin.") + 64 + 1 + 64

// Domain classifies an event's source domain purely from its name prefix.
type Domain string

const (
	// DomainChannel covers channel, message, directory, and custom channel/plugin source events.
	DomainChannel Domain = "channel"
	// DomainAutomation covers run, outbox, pending action, and automation events.
	DomainAutomation Domain = "automation"
	// DomainSystem covers bot, plugin, and system events.
	DomainSystem Domain = "system"
)

// PatternTarget selects validation rules for an event subscription pattern.
type PatternTarget string

const (
	// PatternTargetWebhook allows arbitrary valid non-excluded Glob patterns.
	PatternTargetWebhook PatternTarget = "webhook"
	// PatternTargetAutomation requires a literal prefix before the first dot and forbids automation-excluded prefixes.
	PatternTargetAutomation PatternTarget = "automation"
)

// BuiltinEvent describes a built-in Morning or standard Channel event in the single authoritative catalog.
type BuiltinEvent struct {
	Type               string
	Domain             Domain
	Durable            bool
	WebhookEligible    bool
	AutomationEligible bool
}

type prefixRule struct {
	prefix             string
	domain             Domain
	reserved           bool
	closedStandard     bool
	webhookExcluded    bool
	automationExcluded bool
}

// prefixRules is the single authoritative prefix policy table. DomainOf, IsReservedPrefix,
// closed-standard checks, WebhookExcludedName, AutomationExcluded, ValidatePattern, and
// PatternDomains are all derived from this table.
var prefixRules = [...]prefixRule{
	{prefix: "run.", domain: DomainAutomation, reserved: true, automationExcluded: true},
	{prefix: "outbox.", domain: DomainAutomation, reserved: true, automationExcluded: true},
	{prefix: "pending_action.", domain: DomainAutomation, reserved: true, automationExcluded: true},
	{prefix: "automation.", domain: DomainAutomation, reserved: true, automationExcluded: true},
	{prefix: "bot.", domain: DomainSystem, reserved: true, automationExcluded: true},
	{prefix: "plugin.", domain: DomainSystem, reserved: true, automationExcluded: true},
	{prefix: "system.", domain: DomainSystem, reserved: true, automationExcluded: true},
	{prefix: "chat.", domain: DomainSystem, reserved: true, webhookExcluded: true, automationExcluded: true},
	{prefix: "view.", domain: DomainSystem, reserved: true, webhookExcluded: true, automationExcluded: true},
	{prefix: "event.", domain: DomainSystem, reserved: true, webhookExcluded: true, automationExcluded: true},
	{prefix: "morning.", domain: DomainSystem, reserved: true, webhookExcluded: true, automationExcluded: true},
	{prefix: "webhook.", domain: DomainSystem, reserved: true, webhookExcluded: true, automationExcluded: true},
	{prefix: "remote.", domain: DomainSystem, reserved: true, webhookExcluded: true, automationExcluded: true},
	{prefix: "directory.", domain: DomainChannel, reserved: true, automationExcluded: true},
	{prefix: "message.", domain: DomainChannel, closedStandard: true, automationExcluded: true},
	{prefix: "subsession.", domain: DomainChannel, closedStandard: true},
	{prefix: "channel.", domain: DomainChannel, closedStandard: true},
	{prefix: "sync.", domain: DomainChannel, closedStandard: true, webhookExcluded: true, automationExcluded: true},
	{prefix: "tools.", domain: DomainChannel, closedStandard: true, webhookExcluded: true, automationExcluded: true},
	{prefix: "resources.", domain: DomainChannel, closedStandard: true, webhookExcluded: true, automationExcluded: true},
	{prefix: "contact.", domain: DomainChannel, closedStandard: true, webhookExcluded: true, automationExcluded: true},
	{prefix: "group.", domain: DomainChannel, closedStandard: true, webhookExcluded: true, automationExcluded: true},
	{prefix: "session.", domain: DomainChannel, closedStandard: true, webhookExcluded: true, automationExcluded: true},
	{prefix: "submessage.", domain: DomainChannel, closedStandard: true, webhookExcluded: true, automationExcluded: true},
}

// channelStandardEvents is the exact closed set of 8 standard names external channels and remote links may emit.
var channelStandardEvents = map[string]bool{
	MessageCreated:    true,
	MessageUpdated:    true,
	MessageRemoved:    true,
	SubsessionUpdated: true,
	ChannelUpdated:    true,
	SyncDelta:         true,
	ToolsChanged:      true,
	ResourcesChanged:  true,
}

// knownStandardEvents adds Morning-emitted standard names under closed prefixes (channel.status, channel.offline).
var knownStandardEvents = map[string]bool{
	MessageCreated:    true,
	MessageUpdated:    true,
	MessageRemoved:    true,
	SubsessionUpdated: true,
	ChannelUpdated:    true,
	ChannelStatus:     true,
	ChannelOffline:    true,
	SyncDelta:         true,
	ToolsChanged:      true,
	ResourcesChanged:  true,
}

var webhookExcludedExact = map[string]bool{
	PluginViewEvent:           true,
	ChannelDirectoryUpdated:   true,
	ChannelRemoved:            true,
	SystemNotificationDesktop: true,
	SystemNotificationHealth:  true,
}

var builtinEventOrder = [...]string{
	MessageCreated,
	MessageUpdated,
	MessageRemoved,
	SubsessionUpdated,
	ChannelUpdated,
	ChannelStatus,
	ChannelOffline,
	DirectoryUpdated,
	RunFinished,
	PendingActionUpdated,
	OutboxDrafted,
	OutboxUpdated,
	OutboxFinished,
	BotUpdated,
	PluginChanged,
	PluginConfigChanged,
	PluginViewEvent,
	SystemAlert,
	SystemAttentionReminder,
	SystemCustomNotification,
}

var (
	webhookExcludedPrefixes       = collectExcludedPrefixes(func(r prefixRule) bool { return r.webhookExcluded })
	automationExcludedPrefixes    = collectExcludedPrefixes(func(r prefixRule) bool { return r.automationExcluded })
	closedStandardPrefixes        = collectExcludedPrefixes(func(r prefixRule) bool { return r.closedStandard })
	deliverableAutomationPrefixes = collectExcludedPrefixes(func(r prefixRule) bool { return !r.webhookExcluded && r.domain == DomainAutomation })
	deliverableSystemPrefixes     = collectExcludedPrefixes(func(r prefixRule) bool { return !r.webhookExcluded && r.domain == DomainSystem })
	webhookClosedStandardAllowed  = []string{MessageCreated, MessageUpdated, MessageRemoved, SubsessionUpdated, ChannelUpdated, ChannelStatus, ChannelOffline}
	autoClosedStandardAllowed     = []string{SubsessionUpdated, ChannelUpdated, ChannelOffline}
	builtinCatalog                = buildBuiltinCatalog()
	builtinCatalogSet             = buildBuiltinCatalogSet(builtinCatalog)
)

func collectExcludedPrefixes(pred func(prefixRule) bool) []string {
	var out []string
	for _, r := range prefixRules {
		if pred(r) {
			out = append(out, r.prefix)
		}
	}
	return out
}

func buildBuiltinCatalog() []BuiltinEvent {
	out := make([]BuiltinEvent, 0, len(builtinEventOrder))
	for _, name := range builtinEventOrder {
		out = append(out, BuiltinEvent{
			Type:               name,
			Domain:             DomainOf(name),
			Durable:            DurableEventType(name),
			WebhookEligible:    !WebhookExcludedName(name),
			AutomationEligible: !AutomationExcluded(name),
		})
	}
	return out
}

func buildBuiltinCatalogSet(items []BuiltinEvent) map[string]bool {
	set := make(map[string]bool, len(items))
	for _, item := range items {
		set[item.Type] = true
	}
	return set
}

// BuiltinEvents returns a fresh copy of the single authoritative built-in event catalog in display order.
func BuiltinEvents() []BuiltinEvent {
	out := make([]BuiltinEvent, len(builtinCatalog))
	copy(out, builtinCatalog)
	return out
}

// IsBuiltinEvent reports whether name is in the authoritative built-in event catalog.
func IsBuiltinEvent(name string) bool {
	return builtinCatalogSet[name]
}

func lookupPrefixRule(name string) (prefixRule, bool) {
	for _, r := range prefixRules {
		if strings.HasPrefix(name, r.prefix) {
			return r, true
		}
	}
	return prefixRule{}, false
}

func validSegment(seg string) bool {
	if len(seg) == 0 {
		return false
	}
	first := seg[0]
	if first < 'a' || first > 'z' {
		return false
	}
	for i := 1; i < len(seg); i++ {
		c := seg[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' {
			return false
		}
	}
	return true
}

// ValidEventName checks the strict event name grammar:
// 2 to 4 dot-separated segments, total UTF-8 length <= 128 bytes, each segment matching ^[a-z][a-z0-9_]*$.
func ValidEventName(name string) bool {
	if len(name) == 0 || len(name) > MaxEventNameBytes {
		return false
	}
	segments := 0
	rest := name
	for {
		seg, after, found := strings.Cut(rest, ".")
		if !validSegment(seg) {
			return false
		}
		segments++
		if !found {
			break
		}
		if segments >= 4 {
			return false
		}
		rest = after
	}
	return segments >= 2 && segments <= 4
}

// DomainOf derives an event's source domain strictly from its name prefix.
func DomainOf(name string) Domain {
	if r, ok := lookupPrefixRule(name); ok {
		return r.domain
	}
	return DomainChannel
}

// IsPluginEmittedEvent reports whether name is a plugin-emitted custom event of the form plugin.<pkg>.<name>
// (excluding the 2-segment Morning-owned lifecycle events plugin.changed, plugin.config_changed, and plugin.view_event).
func IsPluginEmittedEvent(name string) bool {
	if len(name) == 0 || len(name) > MaxPluginEventNameBytes {
		return false
	}
	if name == PluginChanged || name == PluginConfigChanged || name == PluginViewEvent {
		return false
	}
	rest, ok := strings.CutPrefix(name, "plugin.")
	if !ok {
		return false
	}
	pkg, evName, hasDot := strings.Cut(rest, ".")
	if !hasDot || len(pkg) == 0 || len(evName) == 0 || len(evName) > 64 {
		return false
	}
	if !validPluginPkgSegment(pkg) || !validPluginEventTail(evName) {
		return false
	}
	return true
}

func validPluginPkgSegment(seg string) bool {
	if len(seg) == 0 || len(seg) > 64 {
		return false
	}
	if seg[0] < 'a' || seg[0] > 'z' {
		return false
	}
	for i := 1; i < len(seg); i++ {
		c := seg[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

func validPluginEventTail(s string) bool {
	if len(s) == 0 || len(s) > 64 {
		return false
	}
	if (s[0] < 'a' || s[0] > 'z') && (s[0] < '0' || s[0] > '9') {
		return false
	}
	for i := 1; i < len(s); i++ {
		c := s[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '.' && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

// IsReservedPrefix reports whether name uses a morning-owned prefix or is a Morning-owned channel lifecycle event.
// External channels and remote links must reject any event matching this check.
func IsReservedPrefix(name string) bool {
	if name == ChannelStatus || name == ChannelOffline || name == ChannelDirectoryUpdated || name == ChannelRemoved {
		return true
	}
	if r, ok := lookupPrefixRule(name); ok {
		return r.reserved
	}
	return false
}

// ChannelEventRejectionReason validates whether an external channel or remote link may emit name.
// It returns an empty string when allowed, or a concise rejection reason.
func ChannelEventRejectionReason(name string) string {
	if name == "" {
		return "Event type is required."
	}
	if !ValidEventName(name) {
		return "Invalid event type."
	}
	if IsReservedPrefix(name) {
		return "Event type is reserved for morning."
	}
	if r, ok := lookupPrefixRule(name); ok && r.closedStandard && !channelStandardEvents[name] {
		return "Event type is not allowed under a closed standard prefix."
	}
	return ""
}

// IsAllowedChannelEvent reports whether an external channel or remote link may emit name.
func IsAllowedChannelEvent(name string) bool {
	return ChannelEventRejectionReason(name) == ""
}

// isReachableExactName reports whether an exact event name is syntactically valid and not rejected by a closed standard prefix.
func isReachableExactName(name string) bool {
	if IsPluginEmittedEvent(name) {
		return true
	}
	if !ValidEventName(name) {
		return false
	}
	if r, ok := lookupPrefixRule(name); ok && r.closedStandard {
		return knownStandardEvents[name]
	}
	return true
}

// HasGlobMeta reports whether pattern contains any Go path.Match wildcard metacharacters.
func HasGlobMeta(pattern string) bool {
	return strings.ContainsAny(pattern, "*?[\\")
}

// WebhookExcludedName reports whether an event name is unconditionally excluded from webhooks.
func WebhookExcludedName(name string) bool {
	if webhookExcludedExact[name] {
		return true
	}
	if r, ok := lookupPrefixRule(name); ok {
		return r.webhookExcluded
	}
	return false
}

// WebhookExcluded reports whether an event instance is unconditionally excluded from webhooks.
// Any event carrying a ChatSessionID is excluded regardless of its Type.
func WebhookExcluded(ev Event) bool {
	return ev.ChatSessionID != "" || WebhookExcludedName(ev.Type)
}

// AutomationExcluded reports whether an event name can never trigger an event-type automation.
func AutomationExcluded(name string) bool {
	if IsPluginEmittedEvent(name) {
		return false
	}
	if name == ChannelStatus || WebhookExcludedName(name) {
		return true
	}
	if r, ok := lookupPrefixRule(name); ok {
		return r.automationExcluded
	}
	return false
}

// CarriesContent reports whether an event type carries user chat content, previews, or attachments (L1 privacy).
// L1 events must never store bodies/previews in event_log or expose them through Events Hub inspection.
func CarriesContent(eventType string) bool {
	return strings.HasPrefix(eventType, "message.") || eventType == SubsessionUpdated
}

// DurableEventType reports whether an event commits to event_log before acceptance.
func DurableEventType(name string) bool {
	if name == MessageCreated || name == ChannelOffline || IsPluginEmittedEvent(name) {
		return true
	}
	return IsAllowedChannelEvent(name) && !AutomationExcluded(name)
}

// MatchPattern matches an event name against a Go path.Match pattern (case-sensitive).
func MatchPattern(pattern, name string) bool {
	if !HasGlobMeta(pattern) {
		return pattern == name
	}
	ok, err := path.Match(pattern, name)
	return err == nil && ok
}

func literalPrefix(pattern string) string {
	idx := strings.IndexAny(pattern, "*?[\\")
	if idx < 0 {
		return pattern
	}
	return pattern[:idx]
}

// expandFinitePattern returns all strings matched by a pattern that has no '*' or '?' wildcards,
// up to maxResults. If the pattern can match more than maxResults strings (or contains '*'/'?'), ok is false.
func expandFinitePattern(pattern string, maxResults int) ([]string, bool) {
	results := []string{""}
	for i := 0; i < len(pattern); {
		ch := pattern[i]
		switch ch {
		case '*', '?':
			return nil, false
		case '\\':
			if i+1 >= len(pattern) {
				return nil, false
			}
			lit := string(pattern[i+1])
			for j := range results {
				results[j] += lit
			}
			i += 2
		case '[':
			end := i + 1
			if end < len(pattern) && (pattern[end] == '^' || pattern[end] == '!') {
				return nil, false
			}
			if end < len(pattern) && pattern[end] == ']' {
				end++
			}
			for end < len(pattern) && pattern[end] != ']' {
				if pattern[end] == '\\' && end+1 < len(pattern) {
					end += 2
					continue
				}
				end++
			}
			if end >= len(pattern) {
				return nil, false
			}
			var chars []byte
			for k := i + 1; k < end; {
				c1 := pattern[k]
				if c1 == '\\' && k+1 < end {
					c1 = pattern[k+1]
					k += 2
				} else {
					k++
				}
				if k+1 < end && pattern[k] == '-' {
					k++
					c2 := pattern[k]
					if c2 == '\\' && k+1 < end {
						c2 = pattern[k+1]
						k += 2
					} else {
						k++
					}
					if c1 > c2 || int(c2-c1)+1 > maxResults {
						return nil, false
					}
					for c := c1; c <= c2; c++ {
						chars = append(chars, c)
						if len(chars) > maxResults {
							return nil, false
						}
					}
				} else {
					chars = append(chars, c1)
					if len(chars) > maxResults {
						return nil, false
					}
				}
			}
			if len(chars) == 0 || len(results)*len(chars) > maxResults {
				return nil, false
			}
			next := make([]string, 0, len(results)*len(chars))
			for _, prefix := range results {
				for _, c := range chars {
					next = append(next, prefix+string(c))
				}
			}
			results = next
			i = end + 1
		default:
			for j := range results {
				results[j] += string(ch)
			}
			i++
		}
	}
	return results, true
}

func allStringsMatchPrefix(items, prefixes []string) bool {
	if len(items) == 0 {
		return false
	}
	for _, s := range items {
		matched := false
		for _, p := range prefixes {
			if strings.HasPrefix(s, p) {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	return true
}

func patternOnlyMatchesPrefix(pattern string, prefixes []string) bool {
	lit := literalPrefix(pattern)
	for _, p := range prefixes {
		if strings.HasPrefix(lit, p) {
			return true
		}
	}
	atoms, ok := parseGlobAtoms(pattern)
	if !ok {
		return false
	}
	const maxExpanded = 64
	expanded := []string{""}
	for _, atom := range atoms {
		if allStringsMatchPrefix(expanded, prefixes) {
			return true
		}
		switch atom.kind {
		case globAtomStar, globAtomAny:
			return false
		case globAtomLiteral:
			litStr := string(atom.lit)
			for i := range expanded {
				expanded[i] += litStr
			}
		case globAtomClass:
			if atom.negated {
				return false
			}
			var chars []rune
			for _, r := range atom.ranges {
				if r[0] > r[1] || int(r[1]-r[0])+1 > maxExpanded {
					return false
				}
				for ch := r[0]; ch <= r[1]; ch++ {
					chars = append(chars, ch)
					if len(chars) > maxExpanded {
						return false
					}
				}
			}
			if len(chars) == 0 || len(expanded)*len(chars) > maxExpanded {
				return false
			}
			next := make([]string, 0, len(expanded)*len(chars))
			for _, prefix := range expanded {
				for _, ch := range chars {
					next = append(next, prefix+string(ch))
				}
			}
			expanded = next
		}
	}
	return allStringsMatchPrefix(expanded, prefixes)
}

func maxPatternBytes(pattern string) int {
	if strings.HasPrefix(pattern, "plugin.") && strings.Count(pattern, ".") >= 2 {
		return MaxPluginEventNameBytes
	}
	return MaxEventNameBytes
}

// ValidatePattern validates an event subscription pattern for the given target.
// Patterns must be <= 128 UTF-8 bytes (or <= 136 bytes for plugin.<pkg>.<name> patterns), use valid path.Match syntax,
// contain no whitespace or '/', and must not exclusively match excluded or unreachable events.
func ValidatePattern(pattern string, target PatternTarget) error {
	if len(pattern) == 0 || len(pattern) > maxPatternBytes(pattern) || !base.ValidKey(pattern) || strings.ContainsFunc(pattern, unicode.IsSpace) || strings.ContainsRune(pattern, '/') {
		return errors.ErrInvalidArgument.Newf("Invalid event pattern %q", pattern)
	}
	if _, err := path.Match(pattern, ""); err != nil {
		return errors.ErrInvalidArgument.Newf("Invalid event pattern %q", pattern)
	}
	hasMeta := HasGlobMeta(pattern)

	switch target {
	case PatternTargetWebhook:
		if !hasMeta {
			if WebhookExcludedName(pattern) {
				return errors.ErrInvalidArgument.Newf("Event %q cannot be subscribed by webhooks", pattern)
			}
			if !isReachableExactName(pattern) {
				return errors.ErrInvalidArgument.Newf("Invalid event name %q", pattern)
			}
			return nil
		}
		if patternOnlyMatchesPrefix(pattern, webhookExcludedPrefixes) {
			return errors.ErrInvalidArgument.Newf("Event pattern %q matches only excluded events", pattern)
		}
		if patternOnlyMatchesPrefix(pattern, closedStandardPrefixes) && !patternMatchesAny(pattern, webhookClosedStandardAllowed) {
			return errors.ErrInvalidArgument.Newf("Event pattern %q matches no valid standard events", pattern)
		}
		if expanded, ok := expandFinitePattern(pattern, 64); ok && len(expanded) > 0 {
			allExcluded := true
			for _, s := range expanded {
				if isReachableExactName(s) && !WebhookExcludedName(s) {
					allExcluded = false
					break
				}
			}
			if allExcluded {
				return errors.ErrInvalidArgument.Newf("Event pattern %q matches only excluded events", pattern)
			}
		}
		return nil

	case PatternTargetAutomation:
		before, _, hasDot := strings.Cut(pattern, ".")
		if !hasDot || !validSegment(before) {
			if hasMeta {
				return errors.ErrInvalidArgument.Newf("Automation event pattern %q requires a literal prefix before the first dot", pattern)
			}
			return errors.ErrInvalidArgument.Newf("Invalid event name %q", pattern)
		}
		if !hasMeta {
			if AutomationExcluded(pattern) {
				return errors.ErrInvalidArgument.Newf("Event %q cannot trigger an event automation", pattern)
			}
			if !isReachableExactName(pattern) {
				return errors.ErrInvalidArgument.Newf("Event %q cannot trigger an event automation", pattern)
			}
			return nil
		}
		if patternOnlyMatchesPrefix(pattern, automationExcludedPrefixes) {
			return errors.ErrInvalidArgument.Newf("Event pattern %q matches only excluded automation events", pattern)
		}
		if patternOnlyMatchesPrefix(pattern, closedStandardPrefixes) && !patternMatchesAny(pattern, autoClosedStandardAllowed) {
			return errors.ErrInvalidArgument.Newf("Event pattern %q matches no valid standard automation events", pattern)
		}
		if expanded, ok := expandFinitePattern(pattern, 64); ok && len(expanded) > 0 {
			allExcluded := true
			for _, s := range expanded {
				if isReachableExactName(s) && !AutomationExcluded(s) {
					allExcluded = false
					break
				}
			}
			if allExcluded {
				return errors.ErrInvalidArgument.Newf("Event pattern %q matches only excluded automation events", pattern)
			}
		}
		return nil

	default:
		return errors.ErrInvalidArgument.Newf("Unknown event pattern target %q", target)
	}
}

func patternMatchesAny(pattern string, candidates []string) bool {
	for _, name := range candidates {
		if MatchPattern(pattern, name) {
			return true
		}
	}
	return false
}

type globAtomKind int

const (
	globAtomStar globAtomKind = iota
	globAtomAny
	globAtomLiteral
	globAtomClass
)

type globAtom struct {
	kind    globAtomKind
	lit     rune
	negated bool
	ranges  [][2]rune
}

func (a globAtom) matchesRune(ch rune) bool {
	switch a.kind {
	case globAtomStar, globAtomAny:
		return ch != '/'
	case globAtomLiteral:
		return a.lit == ch
	case globAtomClass:
		in := false
		for _, r := range a.ranges {
			if ch >= r[0] && ch <= r[1] {
				in = true
				break
			}
		}
		if a.negated {
			return ch != '/' && !in
		}
		return in
	default:
		return false
	}
}

func readPatternRune(pattern string, i int) (rune, int, bool) {
	if i >= len(pattern) {
		return 0, i, false
	}
	r, w := utf8.DecodeRuneInString(pattern[i:])
	return r, i + w, true
}

func parseGlobAtoms(pattern string) ([]globAtom, bool) {
	atoms := make([]globAtom, 0, len(pattern))
	for i := 0; i < len(pattern); {
		r, next, ok := readPatternRune(pattern, i)
		if !ok {
			return nil, false
		}
		switch r {
		case '*':
			atoms = append(atoms, globAtom{kind: globAtomStar})
			i = next
		case '?':
			atoms = append(atoms, globAtom{kind: globAtomAny})
			i = next
		case '\\':
			lit, afterEsc, escOK := readPatternRune(pattern, next)
			if !escOK {
				return nil, false
			}
			atoms = append(atoms, globAtom{kind: globAtomLiteral, lit: lit})
			i = afterEsc
		case '[':
			end := next
			negated := false
			if end < len(pattern) && pattern[end] == '^' {
				negated = true
				end++
			}
			var ranges [][2]rune
			count := 0
			for end < len(pattern) {
				if pattern[end] == ']' && count > 0 {
					break
				}
				c1, after1, ok1 := readPatternRune(pattern, end)
				if !ok1 {
					return nil, false
				}
				end = after1
				if c1 == '\\' {
					esc, afterEsc, escOK := readPatternRune(pattern, end)
					if !escOK {
						return nil, false
					}
					c1 = esc
					end = afterEsc
				}
				if end < len(pattern) && pattern[end] == '-' && end+1 < len(pattern) && pattern[end+1] != ']' {
					end++
					c2, after2, ok2 := readPatternRune(pattern, end)
					if !ok2 {
						return nil, false
					}
					end = after2
					if c2 == '\\' {
						esc, afterEsc, escOK := readPatternRune(pattern, end)
						if !escOK {
							return nil, false
						}
						c2 = esc
						end = afterEsc
					}
					if c1 > c2 {
						return nil, false
					}
					ranges = append(ranges, [2]rune{c1, c2})
				} else {
					ranges = append(ranges, [2]rune{c1, c1})
				}
				count++
			}
			if end >= len(pattern) || pattern[end] != ']' || count == 0 {
				return nil, false
			}
			atoms = append(atoms, globAtom{kind: globAtomClass, negated: negated, ranges: ranges})
			i = end + 1
		default:
			atoms = append(atoms, globAtom{kind: globAtomLiteral, lit: r})
			i = next
		}
	}
	return atoms, true
}

func (a globAtom) matchesAnySegStart() bool {
	for ch := 'a'; ch <= 'z'; ch++ {
		if a.matchesRune(ch) {
			return true
		}
	}
	return false
}

func (a globAtom) matchesAnySegBody() bool {
	if a.matchesAnySegStart() || a.matchesRune('_') {
		return true
	}
	for ch := '0'; ch <= '9'; ch++ {
		if a.matchesRune(ch) {
			return true
		}
	}
	return false
}

func patternCanMatchPrefix(pattern, prefix string) bool {
	atoms, ok := parseGlobAtoms(pattern)
	if !ok {
		return false
	}
	n := len(atoms)
	dp := make([]bool, n+1)
	dp[0] = true
	for j := range n {
		if dp[j] && atoms[j].kind == globAtomStar {
			dp[j+1] = true
		}
	}
	for _, ch := range prefix {
		next := make([]bool, n+1)
		for j := range n {
			if !dp[j] {
				continue
			}
			if atoms[j].matchesRune(ch) {
				if atoms[j].kind == globAtomStar {
					next[j] = true
					next[j+1] = true
				} else {
					next[j+1] = true
				}
			}
		}
		for j := range n {
			if next[j] && atoms[j].kind == globAtomStar {
				next[j+1] = true
			}
		}
		dp = next
	}
	type state struct {
		idx   int
		inSeg bool
	}
	visited := make([]bool, (n+1)*2)
	queue := make([]state, 0, n+1)
	enqueue := func(idx int, inSeg bool) {
		key := idx * 2
		if inSeg {
			key++
		}
		if !visited[key] {
			visited[key] = true
			queue = append(queue, state{idx: idx, inSeg: inSeg})
		}
	}
	for j := range n + 1 {
		if dp[j] {
			enqueue(j, false)
		}
	}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if cur.idx == n {
			if cur.inSeg {
				return true
			}
			continue
		}
		atom := atoms[cur.idx]
		if atom.kind == globAtomStar {
			enqueue(cur.idx+1, cur.inSeg)
			if !cur.inSeg {
				enqueue(cur.idx, true)
			} else {
				enqueue(cur.idx, false)
			}
			continue
		}
		if !cur.inSeg {
			if atom.matchesAnySegStart() {
				enqueue(cur.idx+1, true)
			}
			continue
		}
		if atom.matchesAnySegBody() {
			enqueue(cur.idx+1, true)
		}
		if atom.matchesRune('.') {
			enqueue(cur.idx+1, false)
		}
	}
	return false
}

// PatternDomains returns the set of deliverable event domains reachable by pattern in canonical order (channel, automation, system).
// Excluded prefixes (such as chat., view., event., morning., webhook.) are ignored, and glob character classes (e.g. [cw]*)
// are matched against deliverable prefixes so they never falsely include unreachable domains.
func PatternDomains(pattern string) []Domain {
	if !HasGlobMeta(pattern) {
		return []Domain{DomainOf(pattern)}
	}
	lit := literalPrefix(pattern)
	if strings.ContainsRune(lit, '.') {
		return []Domain{DomainOf(lit)}
	}
	if patternOnlyMatchesPrefix(pattern, deliverableAutomationPrefixes) {
		return []Domain{DomainAutomation}
	}
	if patternOnlyMatchesPrefix(pattern, deliverableSystemPrefixes) {
		return []Domain{DomainSystem}
	}
	out := []Domain{DomainChannel}
	for _, p := range deliverableAutomationPrefixes {
		if patternCanMatchPrefix(pattern, p) {
			out = append(out, DomainAutomation)
			break
		}
	}
	for _, p := range deliverableSystemPrefixes {
		if patternCanMatchPrefix(pattern, p) {
			out = append(out, DomainSystem)
			break
		}
	}
	return out
}
