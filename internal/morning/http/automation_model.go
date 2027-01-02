package http

import (
	"cmp"
	"encoding/json/jsontext"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// AutomationSessionRef identifies a single target session.
type AutomationSessionRef struct {
	// ChannelID is the local Channel TypeID.
	ChannelID string `json:"channelID" binding:"required"`
	// SessionID is the source session key within the Channel.
	SessionID string `json:"sessionID" binding:"required"`
}

// AutomationLastRunResp summarizes the latest non-trial Run for an Automation.
type AutomationLastRunResp struct {
	// ID is the Run TypeID.
	ID string `json:"id" binding:"required"`
	// Status is the latest Run lifecycle status.
	Status string `json:"status" binding:"required"`
	// StartedAt is the Run start time in the server timezone.
	StartedAt time.Time `json:"startedAt" binding:"required" format:"date-time"`
}

// AutomationResp is the current Automation configuration, not an execution snapshot.
type AutomationResp struct {
	// BotID optionally identifies the owning Bot; empty means a standalone rule.
	BotID string `json:"botID,omitempty"`
	// OwnerPlugin optionally identifies the owning plugin package; empty means a user or Bot rule.
	OwnerPlugin string `json:"ownerPlugin,omitempty"`
	// PermissionMode governs background tool execution: read_only, standard (default), or full_access.
	PermissionMode string `json:"permissionMode" binding:"required" enums:"read_only,standard,full_access"`
	// RecentMessages controls recent context messages loaded per session; 0 disables recent preloading.
	RecentMessages int64 `json:"recentMessages" minimum:"0"`

	// DedupKey is the optional idempotent upsert key for deduplicated rules and timers.
	DedupKey string `json:"dedupKey,omitempty"`
	// DebounceSeconds delays message-triggered runs to batch rapid consecutive messages; 0 disables debouncing.
	DebounceSeconds int64 `json:"debounceSeconds,omitempty" minimum:"0"`
	// ArgumentPaths displays current paths; an absent path with a saved ref is broken.
	ArgumentPaths AutomationArgumentPaths `json:"argumentPaths"`
	Action        AutomationAction        `json:"action" binding:"required"`
	Senders       AutomationSenders       `json:"senders" binding:"required"`
	// ID is the server-generated Automation TypeID with the task_ prefix.
	ID string `json:"id" binding:"required"`

	// Subject is the creator recorded by the server; current principal permissions are still checked during execution.
	Subject string `json:"subject" binding:"required"`

	// Name is the required user-readable name.
	Name string `json:"name" binding:"required" example:"Weekly group chat summary"`

	// Trigger is manual, message, event, once, interval, or cron; omission uses manual.
	Trigger string `json:"trigger" binding:"required" enums:"manual,message,event,once,interval,cron" example:"manual"`

	// Events contains exact event names for the event trigger; empty for other trigger types.
	Events []string `json:"events"`

	// At is the execution time for once; zero for other trigger types.
	At time.Time `json:"at,omitzero" format:"date-time"`

	// EverySeconds is the positive integer interval in seconds for interval; 0 for other trigger types.
	EverySeconds int64 `json:"everySeconds" minimum:"0"`

	// Cron is standard five-field cron interpreted in the server's TZ time zone; empty for other types.
	Cron string `json:"cron"`

	// NextRunAt is the next scheduled time maintained by the server; zero if disabled or unscheduled.
	NextRunAt time.Time `json:"nextRunAt,omitzero" format:"date-time"`

	// OnceConsumedAt records when a once schedule was actually consumed by a scheduled Run; omitted if never fired or rescheduled.
	OnceConsumedAt *time.Time `json:"onceConsumedAt,omitempty" extensions:"x-nullable" format:"date-time"`

	// ScheduleError is the reason for the latest missed schedule or acceptance failure; see Run for execution failures, which are not retried automatically.
	ScheduleError string `json:"scheduleError"`

	// SessionRules contains exact session rules; an empty array preloads no messages (must be nonempty for a message trigger).
	SessionRules []SessionRule `json:"sessionRules" binding:"required"`

	// Enabled controls acceptance of automatic triggers; defaults to true, and disabling does not cancel in-flight Runs.
	Enabled bool `json:"enabled" binding:"required"`

	// Suspended reports whether this plugin-owned Automation is suspended because its owning plugin is disabled.
	Suspended bool `json:"suspended,omitempty"`

	// EventSourceUnavailableReason reports why a plugin.* event source cannot currently fire (not_installed > disabled > not_emitted).
	EventSourceUnavailableReason string `json:"eventSourceUnavailableReason,omitempty" enums:"not_installed,disabled,not_emitted"`

	// EventSourceUnavailablePartial reports whether some listened event sources remain available while others are unavailable.
	EventSourceUnavailablePartial bool `json:"eventSourceUnavailablePartial,omitempty"`

	// MessageFilters uses OR across items and AND within each item; an empty array adds no conditions.
	MessageFilters []MessageFilterReq `json:"messageFilters" binding:"required"`

	// MCPBindings grants this Automation access to on_demand MCP tools (and resources when allTools is true).
	MCPBindings []MCPBindingDTO `json:"mcpBindings"`

	// LastRun summarizes the latest non-trial Run for this Automation, omitted when it has never run.
	LastRun *AutomationLastRunResp `json:"lastRun,omitempty"`

	// CreatedAt is the creation time, returned with an offset in the server's TZ time zone.
	CreatedAt time.Time `json:"createdAt" binding:"required" format:"date-time"`

	// UpdatedAt is the latest configuration modification time in the server's TZ time zone; not used for version comparison.
	UpdatedAt time.Time `json:"updatedAt" binding:"required" format:"date-time"`

	// PersonAccountAdvisories warns when Senders references a Person who also has linked channel accounts not yet listed in allow/deny.
	PersonAccountAdvisories []PersonAccountAdvisoryResp `json:"personAccountAdvisories,omitempty"`
}

// CreateAutomationReq creates an Automation with a script, agent, or installed function action.
type CreateAutomationReq struct {
	BotID           *string            `json:"botID"`
	PermissionMode  *string            `json:"permissionMode" enums:"read_only,standard,full_access"`
	RecentMessages  *int64             `json:"recentMessages" minimum:"0" maximum:"10000"`
	DedupKey        *string            `json:"dedupKey"`
	DebounceSeconds *int64             `json:"debounceSeconds" minimum:"0"`
	Action          *AutomationAction  `json:"action"`
	Senders         *AutomationSenders `json:"senders"`

	// Name is the required user-readable name.
	Name *string `json:"name" binding:"required" example:"Weekly group chat summary"`

	// Trigger is manual, message, event, once, interval, or cron; omission uses manual.
	Trigger *string `json:"trigger" enums:"manual,message,event,once,interval,cron" example:"manual"`

	// Events contains exact event names for the event trigger; empty for other trigger types.
	Events *[]string `json:"events"`

	// At is the execution time for once; zero for other trigger types.
	At *time.Time `json:"at" format:"date-time"`

	// EverySeconds is the positive integer interval in seconds for interval; 0 for other trigger types.
	EverySeconds *int64 `json:"everySeconds" minimum:"0"`

	// Cron is standard five-field cron interpreted in the server's TZ time zone; empty for other types.
	Cron *string `json:"cron"`

	// SessionRules contains exact session rules; an empty array preloads no messages (must be nonempty for a message trigger).
	SessionRules *[]SessionRule `json:"sessionRules"`

	// Enabled controls acceptance of automatic triggers; omission on creation uses true, and disabling does not cancel in-flight Runs.
	Enabled *bool `json:"enabled"`

	// MessageFilters uses OR across items and AND within each item; an empty array clears additional conditions.
	MessageFilters *[]MessageFilterReq `json:"messageFilters"`

	// MCPBindings optionally binds on_demand MCP tools to this Automation.
	MCPBindings *[]MCPBindingDTO `json:"mcpBindings"`
}

// UpdateAutomationReq replaces only explicitly supplied top-level fields without affecting in-flight executions.
type UpdateAutomationReq struct {
	BotID           *string            `json:"botID"`
	PermissionMode  *string            `json:"permissionMode" enums:"read_only,standard,full_access"`
	RecentMessages  *int64             `json:"recentMessages" minimum:"0" maximum:"10000"`
	DedupKey        *string            `json:"dedupKey"`
	DebounceSeconds *int64             `json:"debounceSeconds" minimum:"0"`
	Action          *AutomationAction  `json:"action"`
	Senders         *AutomationSenders `json:"senders"`
	// Name is the new name; omission preserves it, and a supplied value must not be empty.
	Name *string `json:"name" example:"Weekly group chat summary"`

	// Trigger is the new trigger type; omission preserves it. Switching requires clearing the old type's parameters at the same time.
	Trigger *string `json:"trigger" enums:"manual,message,event,once,interval,cron" example:"manual"`

	// Events contains exact event names for the event trigger; empty for other trigger types.
	Events *[]string `json:"events"`

	// At is the execution time for once; zero for other trigger types.
	At *time.Time `json:"at" format:"date-time"`

	// EverySeconds is the positive integer interval in seconds for interval; 0 for other trigger types.
	EverySeconds *int64 `json:"everySeconds" minimum:"0"`

	// Cron is standard five-field cron interpreted in the server's TZ time zone; empty for other types.
	Cron *string `json:"cron"`

	// SessionRules contains exact session rules; omission preserves them, and an empty array preloads no messages (must be nonempty for a message trigger).
	SessionRules *[]SessionRule `json:"sessionRules"`

	// Enabled controls acceptance of automatic triggers; omission preserves it, and disabling does not cancel in-flight Runs.
	Enabled *bool `json:"enabled"`

	// MessageFilters uses OR across items and AND within each item; an empty array clears additional conditions.
	MessageFilters *[]MessageFilterReq `json:"messageFilters"`

	// MCPBindings replaces all MCP bindings; omission preserves them and an empty array clears them.
	MCPBindings *[]MCPBindingDTO `json:"mcpBindings"`
}

func (r CreateAutomationReq) changes() model.AutomationChanges {
	c := model.AutomationChanges{
		PermissionMode:  r.PermissionMode,
		RecentMessages:  r.RecentMessages,
		DedupKey:        r.DedupKey,
		DebounceSeconds: r.DebounceSeconds,
		Action:          r.Action.value(),
		Senders:         r.Senders.value(),
		Name:            r.Name,
		Trigger:         r.Trigger,
		Events:          r.Events,
		At:              r.At,
		EverySeconds:    r.EverySeconds,
		Cron:            r.Cron,
		Enabled:         r.Enabled,
		MCPBindings:     mcpBindingsFromDTO(r.MCPBindings),
	}
	if r.BotID != nil {
		id := base.BotID(*r.BotID)
		c.BotID = &id
	}
	if r.SessionRules != nil {
		rules := make([]model.SessionRules, 0, len(*r.SessionRules))
		for _, rule := range *r.SessionRules {
			rules = append(rules, model.SessionRules{ChannelID: base.ChannelID(rule.ChannelID), SessionIDs: rule.SessionIDs, Labels: rule.Labels, Self: rule.Self})
		}
		c.SessionRules = &rules
	}
	if r.MessageFilters != nil {
		filters := make([]model.MessageFilter, 0, len(*r.MessageFilters))
		for _, f := range *r.MessageFilters {
			filters = append(filters, f.domain())
		}
		c.MessageFilters = &filters
	}
	return c
}

func (r UpdateAutomationReq) changes() model.AutomationChanges {
	c := model.AutomationChanges{
		PermissionMode:  r.PermissionMode,
		RecentMessages:  r.RecentMessages,
		DedupKey:        r.DedupKey,
		DebounceSeconds: r.DebounceSeconds,
		Action:          r.Action.value(),
		Senders:         r.Senders.value(),
		Name:            r.Name,
		Trigger:         r.Trigger,
		Events:          r.Events,
		At:              r.At,
		EverySeconds:    r.EverySeconds,
		Cron:            r.Cron,
		Enabled:         r.Enabled,
		MCPBindings:     mcpBindingsFromDTO(r.MCPBindings),
	}
	if r.BotID != nil {
		id := base.BotID(*r.BotID)
		c.BotID = &id
	}
	if r.SessionRules != nil {
		rules := make([]model.SessionRules, 0, len(*r.SessionRules))
		for _, rule := range *r.SessionRules {
			rules = append(rules, model.SessionRules{ChannelID: base.ChannelID(rule.ChannelID), SessionIDs: rule.SessionIDs, Labels: rule.Labels, Self: rule.Self})
		}
		c.SessionRules = &rules
	}
	if r.MessageFilters != nil {
		filters := make([]model.MessageFilter, 0, len(*r.MessageFilters))
		for _, f := range *r.MessageFilters {
			filters = append(filters, f.domain())
		}
		c.MessageFilters = &filters
	}
	return c
}

// AutomationURI identifies a saved Automation configuration.
type AutomationURI struct {
	// AutomationID is the local Automation TypeID with the task_ prefix.
	AutomationID string `uri:"automationID" binding:"required"`
}

// AutomationsResp lists Automations without mixing in execution records.
type AutomationsResp struct {
	// Pagination describes available paging directions; cursors are omitted for directions with no more records.
	Pagination PaginationResp `json:"pagination" binding:"required"`
	// Items contains this page's configurations; pagination indicates whether more records remain.
	Items []AutomationResp `json:"items" binding:"required"`
}

// AutomationSessionsResp lists recorded session states for an Automation.
type AutomationSessionsResp struct {
	// Items contains recorded session cursors and skip counts; sessions never triggered are absent.
	Items []AutomationSessionStateResp `json:"items" binding:"required"`
}

// AutomationSessionStateResp describes pending messages and skip counts for a (channel, session) pair.
type AutomationSessionStateResp struct {
	// ChannelID is the source Channel ID.
	ChannelID string `json:"channelID" binding:"required"`

	// SessionID is the source session ID.
	SessionID string `json:"sessionID" binding:"required"`

	// PendingMessageID is the latest accepted eligible message not yet completed; empty means caught up.
	PendingMessageID string `json:"pendingMessageID"`

	// SkippedCount counts windows skipped due to exhausted preparation retries.
	SkippedCount int64 `json:"skippedCount"`

	// LastSkipReason is run_failed; omitted if nothing has been skipped.
	LastSkipReason string `json:"lastSkipReason,omitempty" enums:"run_failed"`

	// LastSkipAt is the latest skip time, returned in the server's TZ time zone.
	LastSkipAt *time.Time `json:"lastSkipAt,omitempty" format:"date-time"`

	// LastProcessedAt is the monotonic watermark timestamp of the latest succeeded automatic Run for this session, returned in the server's TZ time zone.
	LastProcessedAt *time.Time `json:"lastProcessedAt,omitempty" format:"date-time"`

	// LastProcessedMsgID is the latest processed message ID at LastProcessedAt; omitted if unset.
	LastProcessedMsgID string `json:"lastProcessedMsgID,omitempty"`

	// UpdatedAt is the last write time, returned in the server's TZ time zone.
	UpdatedAt time.Time `json:"updatedAt" binding:"required" format:"date-time"`
}

func automationResp(v model.Automation) (AutomationResp, error) {
	rules, err := v.SessionRules.Decode[[]SessionRule]()
	if err != nil {
		return AutomationResp{}, errors.ErrInternal.New("Stored automation session rules are invalid")
	}
	filters, err := v.MessageFilters.Decode[[]MessageFilterReq]()
	if err != nil {
		return AutomationResp{}, errors.ErrInternal.New("Stored automation filters are invalid")
	}
	action, err := v.Action.Decode[AutomationAction]()
	if err != nil {
		return AutomationResp{}, err
	}
	if v.OwnerPlugin != "" && !v.TemplateSpecJSON.IsSQLNull() {
		if spec, decErr := v.TemplateSpecJSON.Decode[model.AutomationTemplateSpec](); decErr == nil && spec.Action.Kind == "script" {
			action.Kind = "script"
			action.Tool = ""
			action.ScriptPath = spec.Action.Script
		}
	}
	senders, err := v.Senders.Decode[AutomationSenders]()
	if err != nil {
		return AutomationResp{}, err
	}
	var onceConsumedAt *time.Time
	if v.OnceConsumedAt != nil {
		at := v.OnceConsumedAt.Local()
		onceConsumedAt = &at
	}
	return AutomationResp{
		BotID:           string(v.BotID),
		OwnerPlugin:     v.OwnerPlugin,
		PermissionMode:  cmp.Or(v.PermissionMode, model.ChatPermissionStandard),
		RecentMessages:  v.RecentMessages,
		DedupKey:        v.DedupKey,
		DebounceSeconds: v.DebounceSeconds,
		ArgumentPaths:   AutomationArgumentPaths{File: v.ArgumentPaths.File, OutputDir: v.ArgumentPaths.OutputDir, Table: v.ArgumentPaths.Table},
		Action:          action,
		Senders:         senders,
		Enabled:         v.Enabled,
		Suspended:       v.Suspended,
		MessageFilters:  filters,
		MCPBindings:     mcpBindingDTOs(v.DecodeMCPBindings()),
		ID:              string(v.ID),
		Subject:         string(v.Subject),
		Name:            v.Name,
		Trigger:         v.Trigger,
		Events:          []string(v.Events),
		At:              v.At.Local(),
		EverySeconds:    v.EverySeconds,
		Cron:            v.Cron,
		NextRunAt:       v.NextRunAt.Local(),
		OnceConsumedAt:  onceConsumedAt,
		ScheduleError:   v.ScheduleError,
		SessionRules:    rules,
		CreatedAt:       v.CreatedAt.Local(),
		UpdatedAt:       v.UpdatedAt.Local(),
	}, nil
}

// MessageFilterReq is a positive trigger condition, with OR across list items and AND across fields.
type MessageFilterReq struct {
	// MentionSelf requires a mention of the current account when true; false imposes no restriction.
	MentionSelf bool `json:"mentionSelf,omitempty"`
	// DirectOnly restricts matching to confirmed direct chats (GroupID empty, ContactID non-empty).
	DirectOnly bool `json:"directOnly,omitempty"`
	// Contains matches when message body contains any term (case-insensitive substring, up to 20 terms x 128 chars).
	Contains []string `json:"contains,omitempty"`
	// Prefixes matches when message body (ignoring leading whitespace) starts with any prefix (case-insensitive, trailing spaces preserved, up to 10 x 64 chars).
	Prefixes []string `json:"prefixes,omitempty"`
	// IgnorePrefixes excludes messages starting with any prefix (ignoring leading whitespace, case-insensitive, up to 10 x 64 chars).
	IgnorePrefixes []string `json:"ignorePrefixes,omitempty"`
}

func (f MessageFilterReq) domain() model.MessageFilter {
	return model.MessageFilter{
		MentionSelf:    f.MentionSelf,
		DirectOnly:     f.DirectOnly,
		Contains:       f.Contains,
		Prefixes:       f.Prefixes,
		IgnorePrefixes: f.IgnorePrefixes,
	}
}

// AutomationAction selects a script, an agent, or an installed plugin tool action.
type AutomationAction struct {
	Kind       string              `json:"kind" enums:"script,agent,tool"`
	Tool       string              `json:"tool,omitempty"`
	Input      jsontext.Value      `json:"input,omitempty" swaggertype:"object"`
	Arguments  AutomationArguments `json:"arguments,omitzero"`
	Code       string              `json:"code,omitempty"`
	ScriptPath string              `json:"scriptPath,omitempty"`
	Coalesce   string              `json:"coalesce,omitempty" enums:"latest,none"`
	Prompt     string              `json:"prompt,omitempty"`
	Model      string              `json:"model,omitempty"`
	Reasoning  string              `json:"reasoning,omitempty" enums:",off,minimal,low,medium,high,xhigh,max"`
	MaxSteps   int64               `json:"maxSteps,omitempty" minimum:"0"`
}

// AutomationArguments selects existing library nodes; paths bind identity when saved.
type AutomationArguments struct {
	File      *LibraryTargetReq `json:"file,omitempty"`
	OutputDir *LibraryTargetReq `json:"outputDir,omitempty"`
	Table     *LibraryTargetReq `json:"table,omitempty"`
}

// AutomationSenders filters trigger identities only. Deny wins; unresolved identities never pass.
type AutomationSenders struct {
	Allow []string `json:"allow"`
	Deny  []string `json:"deny"`
}

func (r *AutomationSenders) value() *model.SenderSelection {
	if r == nil {
		return nil
	}
	v := &model.SenderSelection{Allow: []string{}, Deny: []string{}}
	v.Allow = append(v.Allow, r.Allow...)
	v.Deny = append(v.Deny, r.Deny...)
	return v
}
func (r *AutomationAction) value() *model.AutomationAction {
	if r == nil {
		return nil
	}
	v := &model.AutomationAction{
		Kind:       r.Kind,
		Tool:       r.Tool,
		Input:      r.Input,
		Code:       r.Code,
		ScriptPath: r.ScriptPath,
		Coalesce:   r.Coalesce,
		Prompt:     r.Prompt,
		Model:      r.Model,
		Reasoning:  r.Reasoning,
		MaxSteps:   r.MaxSteps,
	}
	if r.Arguments.File != nil {
		target := automationTarget(*r.Arguments.File)
		v.Arguments.File = &target
	}
	if r.Arguments.OutputDir != nil {
		target := automationTarget(*r.Arguments.OutputDir)
		v.Arguments.OutputDir = &target
	}
	if r.Arguments.Table != nil {
		target := automationTarget(*r.Arguments.Table)
		v.Arguments.Table = &target
	}
	return v
}

func automationTarget(v LibraryTargetReq) model.LibraryTarget {
	out := model.LibraryTarget{Path: v.Path}
	if v.Ref != nil {
		out.Ref = new(libraryinLibraryBinding(*v.Ref))
	}
	return out
}

// AutomationArgumentPaths presents current paths independently of accepted binding identity.
type AutomationArgumentPaths struct {
	File      string `json:"file,omitempty"`
	OutputDir string `json:"outputDir,omitempty"`
	Table     string `json:"table,omitempty"`
}

// AutomationFailureResp identifies a rejected accepted library target.
type AutomationFailureResp struct {
	Reason string `json:"reason" enums:"target_missing"`
}

// AutomationDetachResp reports the detached standalone editable user Automation copy.
type AutomationDetachResp struct {
	Automation         AutomationResp `json:"automation" binding:"required"`
	PermissionMode     string         `json:"permissionMode" binding:"required"`
	PluginDependencies []string       `json:"pluginDependencies,omitempty"`
}

// AutomationTrialMessageReq is an optional synthetic message input for Automation trial runs.
type AutomationTrialMessageReq struct {
	ChannelID     string `json:"channelID" binding:"required"`
	SessionID     string `json:"sessionID" binding:"required"`
	MessageID     string `json:"messageID,omitempty"`
	SenderID      string `json:"senderID,omitempty"`
	SenderName    string `json:"senderName,omitempty"`
	Content       string `json:"content,omitempty"`
	IsSelf        bool   `json:"isSelf,omitempty"`
	IsMentionSelf bool   `json:"isMentionSelf,omitempty"`
}

// AutomationTrialEventReq is an optional synthetic Channel event input for Automation trial runs.
type AutomationTrialEventReq struct {
	ChannelID string         `json:"channelID" binding:"required"`
	SessionID string         `json:"sessionID,omitempty"`
	Type      string         `json:"type" binding:"required"`
	Data      jsontext.Value `json:"data,omitempty" swaggertype:"object"`
}

// AutomationTrialReq carries optional synthetic message or event input for POST /api/v1/automations/{automationID}/trial.
type AutomationTrialReq struct {
	Message *AutomationTrialMessageReq `json:"message,omitempty"`
	Event   *AutomationTrialEventReq   `json:"event,omitempty"`
}

func (r AutomationTrialReq) domain() model.TrialInput {
	var out model.TrialInput
	if r.Message != nil {
		out.Message = &model.TrialMessageInput{
			ChannelID:     base.ChannelID(r.Message.ChannelID),
			SessionID:     r.Message.SessionID,
			MessageID:     r.Message.MessageID,
			SenderID:      r.Message.SenderID,
			SenderName:    r.Message.SenderName,
			Content:       r.Message.Content,
			IsSelf:        r.Message.IsSelf,
			IsMentionSelf: r.Message.IsMentionSelf,
		}
	}
	if r.Event != nil {
		out.Event = &model.TrialEventInput{
			ChannelID: base.ChannelID(r.Event.ChannelID),
			SessionID: r.Event.SessionID,
			Type:      r.Event.Type,
			Data:      r.Event.Data,
		}
	}
	return out
}

// AutomationTrialStepResp describes one step in the trial decision chain.
type AutomationTrialStepResp struct {
	Step   string `json:"step" binding:"required"`
	Passed bool   `json:"passed"`
	Detail string `json:"detail"`
}

// AutomationTrialReplyResp describes a simulated outbound reply collected during dry-run trial.
type AutomationTrialReplyResp struct {
	Tool       string                 `json:"tool" binding:"required"`
	Mode       string                 `json:"mode" binding:"required" enums:"send,draft"`
	HoldReason string                 `json:"holdReason,omitempty"`
	Targets    []AutomationSessionRef `json:"targets"`
	Contents   []OutboxContentItemReq `json:"contents"`
	Reason     string                 `json:"reason,omitempty"`
}

// AutomationTrialActionResp describes a simulated non-outbound write action collected during dry-run trial.
type AutomationTrialActionResp struct {
	Tool       string         `json:"tool" binding:"required"`
	Args       jsontext.Value `json:"args" swaggertype:"object"`
	ArgsDigest string         `json:"argsDigest"`
}

// AutomationTrialResp is the zero-side-effect dry-run result for POST /api/v1/automations/{automationID}/trial.
type AutomationTrialResp struct {
	AutomationID    string                      `json:"automationID" binding:"required"`
	ActionKind      string                      `json:"actionKind" binding:"required"`
	Matched         bool                        `json:"matched"`
	Executed        bool                        `json:"executed"`
	RunID           string                      `json:"runID,omitempty"`
	Steps           []AutomationTrialStepResp   `json:"steps"`
	Summary         string                      `json:"summary,omitempty"`
	ProposedReplies []AutomationTrialReplyResp  `json:"proposedReplies"`
	ProposedActions []AutomationTrialActionResp `json:"proposedActions"`
}

func automationTrialResp(v model.TrialResult) AutomationTrialResp {
	steps := make([]AutomationTrialStepResp, 0, len(v.Steps))
	for _, st := range v.Steps {
		steps = append(steps, AutomationTrialStepResp{Step: st.Step, Passed: st.Passed, Detail: st.Detail})
	}
	replies := make([]AutomationTrialReplyResp, 0, len(v.ProposedReplies))
	for _, r := range v.ProposedReplies {
		targets := make([]AutomationSessionRef, 0, len(r.Targets))
		for _, t := range r.Targets {
			targets = append(targets, AutomationSessionRef{ChannelID: string(t.ChannelID), SessionID: t.SessionID})
		}
		replies = append(replies, AutomationTrialReplyResp{
			Tool:       r.Tool,
			Mode:       r.Mode,
			HoldReason: r.HoldReason,
			Targets:    targets,
			Contents:   outgoingResponses(r.Contents),
			Reason:     r.Reason,
		})
	}
	actions := make([]AutomationTrialActionResp, 0, len(v.ProposedActions))
	for _, a := range v.ProposedActions {
		actions = append(actions, AutomationTrialActionResp{
			Tool:       a.Tool,
			Args:       a.Args,
			ArgsDigest: a.ArgsDigest,
		})
	}
	return AutomationTrialResp{
		AutomationID:    string(v.AutomationID),
		ActionKind:      v.ActionKind,
		Matched:         v.Matched,
		Executed:        v.Executed,
		RunID:           string(v.RunID),
		Steps:           steps,
		Summary:         v.Summary,
		ProposedReplies: replies,
		ProposedActions: actions,
	}
}

// PreviewAutomationHistoryReq carries draft matching criteria for POST /api/v1/automations/preview-history.
type PreviewAutomationHistoryReq struct {
	AutomationID   string             `json:"automationID,omitempty"`
	BotID          string             `json:"botID,omitempty"`
	Trigger        string             `json:"trigger" binding:"required" enums:"message"`
	SessionRules   []SessionRule      `json:"sessionRules" binding:"required"`
	Senders        *AutomationSenders `json:"senders,omitempty"`
	MessageFilters []MessageFilterReq `json:"messageFilters"`
	LookbackHours  int                `json:"lookbackHours,omitempty" minimum:"1" maximum:"168"`
	ScanLimit      int                `json:"scanLimit,omitempty" minimum:"1" maximum:"1000"`
}

func (r PreviewAutomationHistoryReq) domain() model.AutomationHistoryPreviewInput {
	rules := make([]model.SessionRules, 0, len(r.SessionRules))
	for _, sr := range r.SessionRules {
		rules = append(rules, model.SessionRules{
			ChannelID:  base.ChannelID(sr.ChannelID),
			SessionIDs: sr.SessionIDs,
			Labels:     sr.Labels,
			Self:       sr.Self,
		})
	}
	var senders model.SenderSelection
	if s := r.Senders.value(); s != nil {
		senders = *s
	}
	filters := make([]model.MessageFilter, 0, len(r.MessageFilters))
	for _, f := range r.MessageFilters {
		filters = append(filters, f.domain())
	}
	return model.AutomationHistoryPreviewInput{
		AutomationID:   base.TaskID(r.AutomationID),
		BotID:          base.BotID(r.BotID),
		Trigger:        r.Trigger,
		SessionRules:   rules,
		Senders:        senders,
		MessageFilters: filters,
		LookbackHours:  r.LookbackHours,
		ScanLimit:      r.ScanLimit,
	}
}

// PreviewAutomationHistoryCountsResp summarizes aggregate baseline vs proposed metadata hit counts.
type PreviewAutomationHistoryCountsResp struct {
	Baseline   int `json:"baseline" binding:"required"`
	Proposed   int `json:"proposed" binding:"required"`
	Added      int `json:"added" binding:"required"`
	Removed    int `json:"removed" binding:"required"`
	Unchanged  int `json:"unchanged" binding:"required"`
	Overlapped int `json:"overlapped" binding:"required"`
}

// PreviewAutomationHistorySessionResp summarizes impact for a single (channelID, sessionID) pair.
type PreviewAutomationHistorySessionResp struct {
	ChannelID        string `json:"channelID" binding:"required"`
	ChannelName      string `json:"channelName" binding:"required"`
	SessionID        string `json:"sessionID" binding:"required"`
	SessionName      string `json:"sessionName" binding:"required"`
	Baseline         int    `json:"baseline" binding:"required"`
	Proposed         int    `json:"proposed" binding:"required"`
	Added            int    `json:"added" binding:"required"`
	Removed          int    `json:"removed" binding:"required"`
	Overlapped       int    `json:"overlapped" binding:"required"`
	DirectUnresolved bool   `json:"directUnresolved" binding:"required"`
}

// PreviewAutomationHistoryRefResp identifies an overlapping enabled Automation.
type PreviewAutomationHistoryRefResp struct {
	ID   string `json:"id" binding:"required"`
	Name string `json:"name" binding:"required"`
}

// PreviewAutomationHistorySampleResp holds metadata (never message bodies) for one representative event sample.
type PreviewAutomationHistorySampleResp struct {
	Sequence               int64                             `json:"sequence" binding:"required"`
	EventID                string                            `json:"eventID" binding:"required"`
	MessageID              string                            `json:"messageID" binding:"required"`
	Time                   time.Time                         `json:"time" binding:"required" format:"date-time"`
	ChannelID              string                            `json:"channelID" binding:"required"`
	ChannelName            string                            `json:"channelName" binding:"required"`
	SessionID              string                            `json:"sessionID" binding:"required"`
	SessionName            string                            `json:"sessionName" binding:"required"`
	SenderID               string                            `json:"senderID" binding:"required"`
	SenderName             string                            `json:"senderName" binding:"required"`
	IsSelf                 bool                              `json:"isSelf" binding:"required"`
	IsMentionSelf          bool                              `json:"isMentionSelf" binding:"required"`
	OverlappingAutomations []PreviewAutomationHistoryRefResp `json:"overlappingAutomations" binding:"required"`
}

// PreviewAutomationHistorySamplesResp groups bounded representative samples by impact category.
type PreviewAutomationHistorySamplesResp struct {
	Added      []PreviewAutomationHistorySampleResp `json:"added" binding:"required"`
	Removed    []PreviewAutomationHistorySampleResp `json:"removed" binding:"required"`
	Overlapped []PreviewAutomationHistorySampleResp `json:"overlapped" binding:"required"`
}

// PreviewAutomationHistoryResp is the response payload for POST /api/v1/automations/preview-history.
type PreviewAutomationHistoryResp struct {
	ScannedCount          int                                   `json:"scannedCount" binding:"required"`
	Truncated             bool                                  `json:"truncated" binding:"required"`
	OldestTime            *time.Time                            `json:"oldestTime,omitempty" format:"date-time"`
	NewestTime            *time.Time                            `json:"newestTime,omitempty" format:"date-time"`
	EvaluatedAsEnabled    bool                                  `json:"evaluatedAsEnabled" binding:"required"`
	BaselineEnabled       bool                                  `json:"baselineEnabled" binding:"required"`
	BotDisabled           bool                                  `json:"botDisabled" binding:"required"`
	HasContentFilters     bool                                  `json:"hasContentFilters" binding:"required"`
	DirectUnresolvedCount int                                   `json:"directUnresolvedCount" binding:"required"`
	Counts                PreviewAutomationHistoryCountsResp    `json:"counts" binding:"required"`
	TotalAffectedSessions int                                   `json:"totalAffectedSessions" binding:"required"`
	BySession             []PreviewAutomationHistorySessionResp `json:"bySession" binding:"required"`
	Samples               PreviewAutomationHistorySamplesResp   `json:"samples" binding:"required"`
}

func previewAutomationHistoryResp(v model.AutomationHistoryPreviewResult) PreviewAutomationHistoryResp {
	toSamples := func(list []model.AutomationHistoryPreviewSample) []PreviewAutomationHistorySampleResp {
		out := make([]PreviewAutomationHistorySampleResp, 0, len(list))
		for _, item := range list {
			refs := make([]PreviewAutomationHistoryRefResp, 0, len(item.OverlappingAutomations))
			for _, ref := range item.OverlappingAutomations {
				refs = append(refs, PreviewAutomationHistoryRefResp{
					ID:   string(ref.ID),
					Name: ref.Name,
				})
			}
			out = append(out, PreviewAutomationHistorySampleResp{
				Sequence:               item.Sequence,
				EventID:                item.EventID,
				MessageID:              item.MessageID,
				Time:                   item.Time.Local(),
				ChannelID:              string(item.ChannelID),
				ChannelName:            item.ChannelName,
				SessionID:              item.SessionID,
				SessionName:            item.SessionName,
				SenderID:               item.SenderID,
				SenderName:             item.SenderName,
				IsSelf:                 item.IsSelf,
				IsMentionSelf:          item.IsMentionSelf,
				OverlappingAutomations: refs,
			})
		}
		return out
	}
	bySession := make([]PreviewAutomationHistorySessionResp, 0, len(v.BySession))
	for _, s := range v.BySession {
		bySession = append(bySession, PreviewAutomationHistorySessionResp{
			ChannelID:        string(s.ChannelID),
			ChannelName:      s.ChannelName,
			SessionID:        s.SessionID,
			SessionName:      s.SessionName,
			Baseline:         s.Baseline,
			Proposed:         s.Proposed,
			Added:            s.Added,
			Removed:          s.Removed,
			Overlapped:       s.Overlapped,
			DirectUnresolved: s.DirectUnresolved,
		})
	}
	var oldest, newest *time.Time
	if v.OldestTime != nil {
		t := v.OldestTime.Local()
		oldest = &t
	}
	if v.NewestTime != nil {
		t := v.NewestTime.Local()
		newest = &t
	}
	return PreviewAutomationHistoryResp{
		ScannedCount:          v.ScannedCount,
		Truncated:             v.Truncated,
		OldestTime:            oldest,
		NewestTime:            newest,
		EvaluatedAsEnabled:    v.EvaluatedAsEnabled,
		BaselineEnabled:       v.BaselineEnabled,
		BotDisabled:           v.BotDisabled,
		HasContentFilters:     v.HasContentFilters,
		DirectUnresolvedCount: v.DirectUnresolvedCount,
		Counts: PreviewAutomationHistoryCountsResp{
			Baseline:   v.Counts.Baseline,
			Proposed:   v.Counts.Proposed,
			Added:      v.Counts.Added,
			Removed:    v.Counts.Removed,
			Unchanged:  v.Counts.Unchanged,
			Overlapped: v.Counts.Overlapped,
		},
		TotalAffectedSessions: v.TotalAffectedSessions,
		BySession:             bySession,
		Samples: PreviewAutomationHistorySamplesResp{
			Added:      toSamples(v.Samples.Added),
			Removed:    toSamples(v.Samples.Removed),
			Overlapped: toSamples(v.Samples.Overlapped),
		},
	}
}
