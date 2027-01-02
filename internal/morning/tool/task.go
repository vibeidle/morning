package tool

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vibeidle/morning/internal/agent"
	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/trace"
	execution "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// Automations provides domain operations for management tools, sharing the HTTP implementation.
type Automations interface {
	Create(context.Context, string, model.AutomationChanges) (model.Automation, error)
	Upsert(context.Context, string, model.AutomationChanges) (model.Automation, error)
	Get(context.Context, string, base.TaskID) (model.Automation, error)
	List(context.Context, string, model.Page) ([]model.Automation, error)
	Update(context.Context, string, base.TaskID, model.AutomationChanges) (model.Automation, error)
	Delete(context.Context, string, base.TaskID) error
	Sessions(context.Context, string, base.TaskID) ([]model.AutomationSessionState, error)
	Start(context.Context, string, base.TaskID) (execution.Run, error)
	Trial(context.Context, string, base.TaskID, model.TrialInput) (model.TrialResult, error)
	ContinueRun(context.Context, string, model.RunOrigin, base.RunID, model.ContinueRunInput) (execution.Run, error)
}

// stepReader reads a Run's step records and their stored outputs.
type stepReader interface {
	Steps(context.Context, base.RunID, base.StepRunID, string, int) ([]execution.StepRun, error)
	Content(context.Context, base.RunID, base.TraceContentID) (trace.Content, error)
}

// Executions queries background executions and results without exposing full Runs containing configuration to models.
type Executions interface {
	Runs(context.Context, execution.RunFilter, base.RunID, string, int) ([]execution.Run, error)
	Steps(context.Context, base.RunID, base.StepRunID, string, int) ([]execution.StepRun, error)
	Run(context.Context, base.RunID) (execution.Run, error)
	Content(context.Context, base.RunID, base.TraceContentID) (trace.Content, error)
	Cancel(context.Context, base.RunID) error
	Delete(context.Context, base.RunID) error
}

// automationSaveSchema leaves the root open; strict decoding still rejects unknown members.
const automationSaveSchema = `{"type":"object","required":["op"],"properties":{"op":{"enum":["create","update","upsert","delete","trigger"]},"automationID":{"type":"string"},"botID":{"type":"string"},"permissionMode":{"type":"string","enum":["read_only","standard","full_access"]},"recentMessages":{"type":"integer"},"dedupKey":{"type":"string"},"debounceSeconds":{"type":"integer"},"senders":{"type":"object","description":"Who may trigger a message rule, as identity URIs morning://channels/{channelID}/(contacts|groups)/{sourceID}. Bare IDs such as usr_... are rejected by the server. For one person's private chat use sessionRules; senders is usually unnecessary.","properties":{"allow":{"type":["array","null"],"items":{"type":"string"}},"deny":{"type":["array","null"],"items":{"type":"string"}}},"additionalProperties":false},"messageFilters":{"type":"array","maxItems":20,"description":"Two-stage message filters (OR across entries, AND within each entry; empty array matches all). Stage 1 metadata: mentionSelf (requires @mention), directOnly (confirmed direct chats only). Stage 2 content (zero LLM cost): contains (case-insensitive substrings, max 20x128), prefixes (leading-space-trimmed case-insensitive prefixes preserving trailing spaces e.g. \"/ask \", max 10x64), ignorePrefixes (excluded prefixes, max 10x64).","items":{"type":"object","additionalProperties":false,"properties":{"mentionSelf":{"type":"boolean"},"directOnly":{"type":"boolean"},"contains":{"type":"array","maxItems":20,"items":{"type":"string","minLength":1,"maxLength":128}},"prefixes":{"type":"array","maxItems":10,"items":{"type":"string","minLength":1,"maxLength":64}},"ignorePrefixes":{"type":"array","maxItems":10,"items":{"type":"string","minLength":1,"maxLength":64}}}}},"mcpBindings":{"type":"array","items":{"type":"object","properties":{"serverID":{"type":"string"},"allTools":{"type":"boolean"},"tools":{"type":"array","items":{"type":"string"}}},"required":["serverID"],"additionalProperties":false}},"name":{"type":"string"},"action":{"type":"object"},"trigger":{"type":"string"},"events":{"type":"array"},"at":{"type":"string"},"everySeconds":{"type":"integer"},"cron":{"type":"string"},"sessionRules":{"type":"array"},"enabled":{"type":"boolean","description":"Defaults to true on create and upsert; omit unless the user wants the rule off."}}}`

// AutomationEntries registers Automation and Run management; all require a trusted management entry and a current admin.
func AutomationEntries(accounts Accounts, automations Automations, executions Executions) []agenttool.Entry {
	return []agenttool.Entry{
		entry(accounts, builtin("automation.list", "List Automations", "Page saved Automations in ascending ID order (optionally filtered by botID); with automationID read one current configuration (not historical Run configuration), and sessions:true adds the sessions its rules currently match.", true, true, 15, object(`"automationID":{"type":"string"},"botID":{"type":"string"},"sessions":{"type":"boolean"},`+page), "tasks", "jobs", "schedules", "triggers", "workflows", "cron"), func(ctx context.Context, a Access, in taskInput) (any, error) {
			if in.TaskID != "" {
				if in.BotID != nil && *in.BotID != "" {
					return nil, agenttool.ArgumentFailure("automationID reads one Automation and cannot be combined with botID")
				}
				row, err := automations.Get(ctx, a.Subject, in.TaskID)
				if err != nil {
					return nil, err
				}
				out, err := taskValue(row)
				if err != nil || !in.Sessions {
					return out, err
				}
				out.MatchedSessions, err = automations.Sessions(ctx, a.Subject, in.TaskID)
				return out, err
			}
			if in.Sessions {
				return nil, agenttool.ArgumentFailure("sessions requires automationID")
			}
			var filterBotID base.BotID
			if in.BotID != nil && *in.BotID != "" {
				if err := in.BotID.Validate(); err != nil {
					return nil, agenttool.Correctable(err)
				}
				filterBotID = *in.BotID
			}
			rows, pagination, err := discoveryList("task", in.Cursor, "", in.Limit, func(p model.Page) ([]model.Automation, error) {
				if filterBotID == "" {
					return automations.List(ctx, a.Subject, p)
				}
				want, pageErr := p.PageSize()
				if pageErr != nil {
					return nil, pageErr
				}
				var matched []model.Automation
				scan := model.Page{After: p.After, Before: p.Before, Limit: 200}
				for len(matched) < want {
					batch, listErr := automations.List(ctx, a.Subject, scan)
					if listErr != nil {
						return nil, listErr
					}
					if scan.Before != "" {
						for _, b := range slices.Backward(batch) {
							if b.BotID == filterBotID {
								matched = append(matched, b)
								if len(matched) >= want {
									break
								}
							}
						}
						if len(batch) < scan.Limit {
							break
						}
						scan.Before = string(batch[0].ID)
					} else {
						for _, row := range batch {
							if row.BotID == filterBotID {
								matched = append(matched, row)
								if len(matched) >= want {
									break
								}
							}
						}
						if len(batch) < scan.Limit {
							break
						}
						scan.After = string(batch[len(batch)-1].ID)
					}
				}
				if p.Before != "" {
					slices.Reverse(matched)
				}
				return matched, nil
			}, func(v model.Automation) string { return string(v.ID) })
			if err != nil {
				return nil, err
			}
			items := make([]taskOutput, 0, len(rows))
			for _, row := range rows {
				item, err := taskValue(row)
				if err != nil {
					return nil, err
				}
				items = append(items, item)
			}
			return map[string]any{"items": items, "pagination": pagination}, nil
		}),
		withAtomicLock(entry(accounts, builtin("automation.save", "Save or start Automation", "op create saves ongoing work with name and action: {kind:\"script\", code|scriptPath, input?, coalesce?:\"latest\"|\"none\"} | {kind:\"agent\", prompt, model?, reasoning?, maxSteps?} | {kind:\"tool\", tool, input, arguments}; reference skills inline in prompt as /<skillID> (a bound Bot's SOUL may also reference skills the same way), Library nodes as @[name](library://path), and other Bots as @[name](morning://bots/{botID}); sources (sessionRules [{channelID, sessionIDs, self: \"\"|\"exclude\"|\"include\"|\"only\"}]), senders {allow, deny} of identity URIs morning://channels/{channelID}/(contacts|groups)/{sourceID} (not bare IDs; to target one person's private chat use sessionRules with that session instead), messageFilters ([{mentionSelf?, directOnly?, contains?, prefixes?, ignorePrefixes?}]; OR across entries, AND within each entry; avoid combining directOnly and mentionSelf in one entry unless intended—use two OR entries for direct chats or mentions), mcpBindings, debounceSeconds (message trigger), dedupKey, and trigger (manual, message, event with events, once with at, interval with everySeconds, cron) stay independent. Permissions: permissionMode (read_only|standard|full_access, default standard) governs all background tool execution (read_only denies writes and sends; standard allows library writes and drafts, downgrades outbox.send to draft, queues other non-host writes for approval, denies host writes; full_access executes all non-forbidden tools). op create defaults enabled=true. op upsert finds by non-empty dedupKey (regardless of enabled), updates fields in place, defaults enabled=true unless explicitly false, and recalculates nextRunAt (or creates if absent). op update replaces supplied fields of automationID without changing accepted Runs. op delete stops future triggers without canceling started Runs. op trigger starts a background Run and returns its ID; the chat wakes when it finishes, so do not poll.", false, true, 15, automationSaveSchema, "create", "upsert", "schedule", "start", "run", "trigger", "task", "job"), func(ctx context.Context, a Access, in taskInput) (any, error) {
			if in.MCPBindings != nil {
				if err := CanWriteMCPBindings(ctx); err != nil {
					return nil, err
				}
			}
			if in.Op != "create" && in.Op != "upsert" && in.TaskID == "" {
				return nil, agenttool.ArgumentFailure(in.Op + " requires automationID")
			}
			bare := in.changes() == (model.AutomationChanges{})
			switch in.Op {
			case "create":
				if in.TaskID != "" || in.Name == nil {
					return nil, agenttool.ArgumentFailure("create takes a name and no automationID")
				}
				row, err := automations.Create(ctx, a.Subject, in.changes())
				if err != nil {
					return nil, err
				}
				return taskValue(row)
			case "upsert":
				if in.TaskID != "" || in.DedupKey == nil || strings.TrimSpace(*in.DedupKey) == "" {
					return nil, agenttool.ArgumentFailure("upsert takes a non-empty dedupKey and no automationID")
				}
				row, err := automations.Upsert(ctx, a.Subject, in.changes())
				if err != nil {
					return nil, err
				}
				return taskValue(row)
			case "update":
				row, err := automations.Update(ctx, a.Subject, in.TaskID, in.changes())
				if err != nil {
					return nil, err
				}
				return taskValue(row)
			case "delete":
				if !bare {
					return nil, agenttool.ArgumentFailure("delete takes automationID only")
				}
				return map[string]any{"automationID": in.TaskID, "deleted": true}, automations.Delete(ctx, a.Subject, in.TaskID)
			case "trigger":
				if !bare {
					return nil, agenttool.ArgumentFailure("trigger takes automationID only")
				}
				if err := checkCall(ctx, TriggerOperation, false); err != nil {
					return nil, err
				}
				origin := chatOrigin(a)
				origin.ToolEntryID = agent.EntryIDFrom(ctx)
				run, err := automations.Start(model.WithRunOrigin(ctx, origin), a.Subject, in.TaskID)
				return runValue(run), err
			}
			return nil, invalidOp(in.Op)
		}), automations, "create", "upsert", "update", "delete"),
		entry(accounts, builtin("automation.trial", "Preview Automation", "Simulate automationID with zero business side effects (no outbox sends, pending actions, or watermarks). For message triggers supply channelID, sessionID and message; for event triggers supply channelID, eventType (and optional sessionID, eventData). Returns match/permission decision steps and simulated proposedReplies/proposedActions.", false, true, 120, object(`"automationID":{"type":"string"},"message":{"type":"string"},"eventType":{"type":"string"},"eventData":{"type":"object"},"sessionID":{"type":"string"},"channelID":{"type":"string"}`, "automationID"), "trial", "dry_run", "test", "simulate", "preview"), func(ctx context.Context, a Access, in automationTrialInput) (any, error) {
			if automations == nil {
				return nil, errors.ErrUnavailable.New("Automation service is unavailable.")
			}
			if in.AutomationID == "" {
				return nil, agenttool.ArgumentFailure("automationID is required")
			}
			if in.Message != nil && in.EventType != "" {
				return nil, agenttool.ArgumentFailure("Supply either message or eventType, not both")
			}
			var trialIn model.TrialInput
			if in.Message != nil {
				trialIn.Message = &model.TrialMessageInput{
					ChannelID: in.ChannelID,
					SessionID: in.SessionID,
					Content:   *in.Message,
				}
			} else if in.EventType != "" {
				trialIn.Event = &model.TrialEventInput{
					ChannelID: in.ChannelID,
					SessionID: in.SessionID,
					Type:      in.EventType,
					Data:      in.EventData,
				}
			}
			return automations.Trial(ctx, a.Subject, in.AutomationID, trialIn)
		}),
		entry(accounts, builtin("run.list", "Read Run results", "With runID, read one execution: status, stage, progress, per-stage succeeded/failed step counts, messages read, error and saved result; steps:true adds a page of step records. Without runID, page Runs newest-first filtered by automationID, botID, originKind, status, and hideQuiet. A stage failure does not roll back earlier work; step counts are not resource or record counts, so verify persistence with the owning query tools. Missing step details may have been cleared. Does not wait for completion.", true, true, 15, object(`"runID":{"type":"string"},"automationID":{"type":"string"},"botID":{"type":"string"},"originKind":{"type":"string"},"status":{"type":"string"},"hideQuiet":{"type":"boolean"},"steps":{"type":"boolean"},`+page), "execution", "result", "status", "progress", "history", "outcome"), func(ctx context.Context, a Access, in runInput) (any, error) {
			if in.RunID == "" {
				if in.Steps {
					return nil, agenttool.ArgumentFailure("steps requires runID")
				}
				if in.BotID != "" {
					if err := base.BotID(in.BotID).Validate(); err != nil {
						return nil, agenttool.Correctable(err)
					}
				}
				filter := execution.RunFilter{
					AutomationID: in.AutomationID,
					BotID:        in.BotID,
					HideQuiet:    in.HideQuiet,
				}
				if in.OriginKind != "" {
					filter.OriginKinds = []string{in.OriginKind}
				}
				if in.Status != "" {
					filter.Statuses = []string{in.Status}
				}
				rows, err := executions.Runs(ctx, filter, base.RunID(in.Cursor), "", cmp.Or(in.Limit, 50))
				if err != nil {
					return nil, err
				}
				items := make([]runOutput, 0, len(rows))
				for _, row := range rows {
					items = append(items, runValue(row))
				}
				next := ""
				if len(rows) == cmp.Or(in.Limit, 50) {
					next = string(rows[len(rows)-1].ID)
				}
				return map[string]any{"items": items, "nextCursor": next}, nil
			}
			if in.AutomationID != "" || in.BotID != "" || in.OriginKind != "" || in.Status != "" || in.HideQuiet {
				return nil, agenttool.ArgumentFailure("runID reads one Run")
			}
			run, err := executions.Run(ctx, in.RunID)
			if err != nil {
				return nil, err
			}
			result := runValue(run)
			if !run.Config.IsSQLNull() {
				if cfg, decErr := run.Config.Decode[model.RunConfig](); decErr == nil {
					if cfg.ScriptReceiptID != "" {
						result.ScriptReceiptID = cfg.ScriptReceiptID
					}
					if cfg.AgentLoopSessionID != "" {
						result.AgentLoopSessionID = string(cfg.AgentLoopSessionID)
					}
					if cfg.Origin.ContinuesRunID != "" {
						result.ContinuesRunID = string(cfg.Origin.ContinuesRunID)
					}
				}
			}
			result.Targets, err = model.RunExecutionTargets(run.Config)
			if err != nil {
				return nil, err
			}
			if err := result.loadStages(ctx, executions); err != nil {
				return nil, err
			}
			if run.ResultContentID != "" {
				content, err := executions.Content(ctx, run.ID, run.ResultContentID)
				if err != nil {
					return nil, err
				}
				result.Result = jsontext.Value(content.Data)
			}
			if in.Steps {
				steps, err := executions.Steps(ctx, in.RunID, base.StepRunID(in.Cursor), "", cmp.Or(in.Limit, 50))
				if err != nil {
					return nil, err
				}
				for _, step := range steps {
					result.Steps = append(result.Steps, runStepOutput{ID: step.ID, Name: step.Name, Status: step.Status, Error: step.Error, StartedAt: step.StartedAt.Local(), FinishedAt: step.FinishedAt.Local()})
				}
			}
			return result, nil
		}),
		entry(accounts, builtin("run.manage", "Cancel, delete, or continue Run", "op cancel requests a running execution to stop without undoing sent messages or completed actions; read run.list afterwards for the actual terminal state. op delete removes a finished Run's records. op continue starts a follow-up Run reusing a terminal Agent Run's exact session (requires prompt; optional model and maxSteps <= 256); the chat wakes when it finishes, so do not poll.", false, true, 15, object(`"op":`+enum("cancel", "delete", "continue")+`,"runID":{"type":"string"},"prompt":{"type":"string"},"model":{"type":"string"},"maxSteps":{"type":"integer","minimum":0,"maximum":256}`, "op", "runID"), "stop", "abort", "kill", "remove", "continue", "resume", "retry", "job"), func(ctx context.Context, a Access, in runInput) (any, error) {
			switch in.Op {
			case "cancel":
				if in.Prompt != "" || in.Model != "" || in.MaxSteps != 0 {
					return nil, agenttool.ArgumentFailure("cancel takes runID only")
				}
				if _, err := executions.Run(ctx, in.RunID); err != nil {
					return nil, err
				}
				return map[string]any{"runID": in.RunID, "canceled": true}, executions.Cancel(ctx, in.RunID)
			case "delete":
				if in.Prompt != "" || in.Model != "" || in.MaxSteps != 0 {
					return nil, agenttool.ArgumentFailure("delete takes runID only")
				}
				if _, err := executions.Run(ctx, in.RunID); err != nil {
					return nil, err
				}
				return map[string]any{"runID": in.RunID, "deleted": true}, executions.Delete(ctx, in.RunID)
			case "continue":
				if strings.TrimSpace(in.Prompt) == "" {
					return nil, agenttool.ArgumentFailure("continue requires a non-empty prompt")
				}
				if in.MaxSteps < 0 || in.MaxSteps > 256 {
					return nil, agenttool.ArgumentFailure("maxSteps must be between 0 and 256")
				}
				origin := chatOrigin(a)
				origin.ToolEntryID = agent.EntryIDFrom(ctx)
				run, err := automations.ContinueRun(ctx, a.Subject, origin, in.RunID, model.ContinueRunInput{
					Prompt:   in.Prompt,
					Model:    in.Model,
					MaxSteps: in.MaxSteps,
				})
				if err != nil {
					return nil, err
				}
				return runValue(run), nil
			}
			return nil, invalidOp(in.Op)
		}),
	}
}

type automationTrialInput struct {
	AutomationID base.TaskID    `json:"automationID"`
	Message      *string        `json:"message"`
	EventType    string         `json:"eventType"`
	EventData    jsontext.Value `json:"eventData,omitzero"`
	SessionID    string         `json:"sessionID"`
	ChannelID    base.ChannelID `json:"channelID"`
}

type runInput struct {
	// RunID identifies one actual execution.
	RunID base.RunID `json:"runID"`
	// Op selects the run.manage action.
	Op string `json:"op"`
	// AutomationID filters Runs by originating Automation.
	AutomationID string `json:"automationID"`
	// BotID filters Runs by owning Bot.
	BotID string `json:"botID"`
	// OriginKind filters Runs by origin kind.
	OriginKind string `json:"originKind"`
	// Status filters Runs by lifecycle status.
	Status string `json:"status"`
	// HideQuiet omits quiet succeeded Runs without outputs or summaries.
	HideQuiet bool `json:"hideQuiet"`
	// Steps adds a page of step records to a Run read.
	Steps bool `json:"steps"`
	// Cursor continues a page.
	Cursor string `json:"cursor"`
	// Limit bounds a page.
	Limit int `json:"limit"`
	// Prompt is the follow-up instruction for run.manage op="continue".
	Prompt string `json:"prompt"`
	// Model optionally overrides the model logical ID for run.manage op="continue".
	Model string `json:"model"`
	// MaxSteps optionally overrides maxSteps (<= 256) for run.manage op="continue".
	MaxSteps int64 `json:"maxSteps"`
}

type runStepOutput struct {
	ID         base.StepRunID `json:"id"`
	Name       string         `json:"name"`
	Status     string         `json:"status"`
	Error      string         `json:"error,omitempty"`
	StartedAt  time.Time      `json:"startedAt,omitzero"`
	FinishedAt time.Time      `json:"finishedAt,omitzero"`
}

// chatOrigin freezes the origin of this management Chat launch, using the current Chat session or a Chat origin without a session when absent.
func chatOrigin(a Access) model.RunOrigin {
	ref := a.ReplyTo
	if ref == (model.SessionRef{}) && len(a.Sessions) > 0 {
		ref = a.Sessions[0]
	}
	return model.RunOrigin{Kind: model.RunOriginChat, Subject: a.Subject, ChannelID: ref.ChannelID, SessionID: ref.SessionID, AgentSessionID: base.AgentSessionID(a.ExecutionID)}
}

// taskInput creation/update fields are constrained by each tool's schema; execution identities are not accepted.
type taskInput struct {
	BotID           *base.BotID             `json:"botID"`
	PermissionMode  *string                 `json:"permissionMode"`
	RecentMessages  *int64                  `json:"recentMessages"`
	DedupKey        *string                 `json:"dedupKey"`
	DebounceSeconds *int64                  `json:"debounceSeconds"`
	Action          *model.AutomationAction `json:"action"`
	Senders         *model.SenderSelection  `json:"senders"`
	// Op selects the automation.save action.
	Op string `json:"op"`
	// TaskID identifies a saved Automation; the server assigns it on creation.
	TaskID base.TaskID `json:"automationID"`
	// Sessions adds currently matched sessions to an automation.list read.
	Sessions bool `json:"sessions"`
	// Cursor continues a list.
	Cursor string `json:"cursor"`
	// Limit bounds a list page.
	Limit int `json:"limit"`
	// Name is the Automation name, preserved when omitted on update.
	Name *string `json:"name"`

	// Trigger is manual, message, event, once, interval, or cron.
	Trigger *string `json:"trigger"`
	// Events contains exact names for event triggers; empty for other trigger types.
	Events *[]string `json:"events"`

	// At is the once execution time; zero for other trigger types.
	At *time.Time `json:"at" format:"date-time"`

	// EverySeconds is the positive interval in seconds; zero for other trigger types.
	EverySeconds *int64 `json:"everySeconds"`

	// Cron is standard five-field cron in the service TZ; empty for other trigger types.
	Cron *string `json:"cron"`

	// SessionRules contains exact session rules; an empty array clears them.
	SessionRules *[]model.SessionRules `json:"sessionRules"`
	// Enabled indicates whether automatic triggers are accepted.
	Enabled *bool `json:"enabled"`
	// MessageFilters uses OR between items and AND within each item; an empty array clears them.
	MessageFilters *[]model.MessageFilter `json:"messageFilters"`
	// MCPBindings replaces all MCP bindings; an empty array clears them.
	MCPBindings *[]model.MCPBinding `json:"mcpBindings"`
}

func (in taskInput) changes() model.AutomationChanges {
	return model.AutomationChanges{BotID: in.BotID, PermissionMode: in.PermissionMode, RecentMessages: in.RecentMessages, DedupKey: in.DedupKey, DebounceSeconds: in.DebounceSeconds, Action: in.Action, Senders: in.Senders, Name: in.Name, Trigger: in.Trigger, Events: in.Events, At: in.At, EverySeconds: in.EverySeconds, Cron: in.Cron, SessionRules: in.SessionRules, Enabled: in.Enabled, MessageFilters: in.MessageFilters, MCPBindings: in.MCPBindings}
}

type taskOutput struct {
	// MatchedSessions are the sessions the rules currently match, present only when requested.
	MatchedSessions []model.AutomationSessionState `json:"matchedSessions,omitempty"`
	BotID           base.BotID                     `json:"botID,omitempty"`
	OwnerPlugin     string                         `json:"ownerPlugin,omitempty"`
	PermissionMode  string                         `json:"permissionMode"`
	RecentMessages  int64                          `json:"recentMessages"`
	DedupKey        string                         `json:"dedupKey,omitempty"`
	DebounceSeconds int64                          `json:"debounceSeconds,omitempty"`
	ArgumentPaths   model.AutomationArgumentPaths  `json:"argumentPaths"`
	Action          *model.AutomationAction        `json:"action"`
	Senders         jsontext.Value                 `json:"senders"`
	// ID identifies the saved Automation.
	ID base.TaskID `json:"id"`
	// Subject is the creator account represented by execution.
	Subject string `json:"subject"`
	// Name is the saved name.
	Name string `json:"name"`

	// Trigger is manual, message, event, once, interval, or cron.
	Trigger string `json:"trigger"`
	// Events contains exact names for event triggers; empty for other trigger types.
	Events []string `json:"events"`

	// At is the once execution time; zero for other trigger types.
	At time.Time `json:"at,omitzero"`

	// EverySeconds is the positive interval in seconds; zero for other trigger types.
	EverySeconds int64 `json:"everySeconds"`

	// Cron is standard five-field cron in the service TZ; empty for other trigger types.
	Cron string `json:"cron"`

	// NextRunAt is the server-maintained next scheduled time; zero when disabled or unscheduled.
	NextRunAt time.Time `json:"nextRunAt,omitzero"`
	// OnceConsumedAt records when a once trigger ran and automatically disabled itself.
	OnceConsumedAt *time.Time `json:"onceConsumedAt,omitempty"`

	// ScheduleError is the latest missed schedule or acceptance failure reason; execution failures are in Run and are not retried automatically.
	ScheduleError string `json:"scheduleError"`

	// SessionRules is the complete session configuration array.
	SessionRules jsontext.Value `json:"sessionRules"`
	// Enabled indicates whether automatic triggering is enabled.
	Enabled bool `json:"enabled"`
	// MessageFilters is the complete filter configuration array.
	MessageFilters jsontext.Value `json:"messageFilters"`
	// MCPBindings lists on_demand MCP tool bindings attached to this Automation.
	MCPBindings []model.MCPBinding `json:"mcpBindings,omitempty"`

	// CreatedAt is in service local time.
	CreatedAt time.Time `json:"createdAt"`
	// UpdatedAt is in service local time.
	UpdatedAt time.Time `json:"updatedAt"`
}

func taskValue(v model.Automation) (taskOutput, error) {
	var action *model.AutomationAction
	var err error
	if !v.Action.IsSQLNull() {
		action, err = v.Action.Decode[*model.AutomationAction]()
		if err != nil {
			return taskOutput{}, err
		}
	}
	bindings := v.DecodeMCPBindings()
	if len(bindings) == 0 {
		bindings = nil
	}
	return taskOutput{BotID: v.BotID, OwnerPlugin: v.OwnerPlugin, PermissionMode: cmp.Or(v.PermissionMode, model.ChatPermissionStandard), RecentMessages: v.RecentMessages, DedupKey: v.DedupKey, DebounceSeconds: v.DebounceSeconds, ArgumentPaths: v.ArgumentPaths, Action: action, Senders: v.Senders.Bytes(), ID: v.ID, Subject: v.Subject, Name: v.Name, Trigger: v.Trigger, Events: []string(v.Events), At: v.At.Local(), EverySeconds: v.EverySeconds, Cron: v.Cron, NextRunAt: v.NextRunAt.Local(), OnceConsumedAt: v.OnceConsumedAt, ScheduleError: v.ScheduleError, SessionRules: v.SessionRules.Bytes(), Enabled: v.Enabled, MessageFilters: v.MessageFilters.Bytes(), MCPBindings: bindings, CreatedAt: v.CreatedAt.Local(), UpdatedAt: v.UpdatedAt.Local()}, nil
}

// runStageOutput distinguishes failures within one stage from earlier successful work.
type runStageOutput struct {
	// Name Execution stage, retaining the merge level.
	Name string `json:"name"`
	// Succeeded Completed successful steps; not a message count.
	Succeeded int `json:"succeeded"`
	// Failed Failed steps.
	Failed int `json:"failed"`
	// Running In-flight steps.
	Running int `json:"running"`
	// Canceled Interrupted steps.
	Canceled int `json:"canceled"`
}

type runOutput struct {
	model.ExecutionFacts
	// ReadMessages Successfully recorded source count; omitted when not available.
	ReadMessages *int64 `json:"readMessages,omitempty"`
	// Stages Recorded step outcomes; an empty list may mean traces were cleared.
	Stages []runStageOutput `json:"stages,omitempty"`
	// Steps is a page of step records, present only when requested.
	Steps []runStepOutput `json:"steps,omitempty"`
	// ID identifies this execution.
	ID base.RunID `json:"id"`
	// AutomationID identifies the originating Automation configuration; empty for executions started directly by API or Chat.
	AutomationID string `json:"automationID"`
	// BotID identifies the owning Bot; empty when not bound to a Bot.
	BotID string `json:"botID,omitempty"`
	// OriginKind identifies the launch source (automation, chat, api, message, event, schedule).
	OriginKind string `json:"originKind,omitempty"`
	// Title is the human-readable run title.
	Title string `json:"title,omitempty"`
	// AgentLoopSessionID identifies the underlying Agent loop session for continuable Agent Runs.
	AgentLoopSessionID string `json:"agentLoopSessionID,omitempty"`
	// ContinuesRunID identifies the parent terminal Run continued by this Run.
	ContinuesRunID string `json:"continuesRunID,omitempty"`

	// Status is the current lifecycle status.
	Status string `json:"status"`
	// Stage is the current stage.
	Stage string `json:"stage"`
	// CompletedSteps counts completed steps in this stage, including failures.
	CompletedSteps int64 `json:"completedSteps"`
	// TotalSteps is this stage's total step count; -1 means unknown.
	TotalSteps int64 `json:"totalSteps"`
	// Result is the original JSON value, omitted when the Run has not produced a result.
	Result jsontext.Value `json:"result,omitzero"`
	// Error is the actual failure reason.
	Error string `json:"error,omitempty"`
	// StartedAt is the local start time.
	StartedAt time.Time `json:"startedAt,omitzero"`
	// FinishedAt is the local end time, omitted while running.
	FinishedAt time.Time `json:"finishedAt,omitzero"`
}

func runValue(v execution.Run) runOutput {
	out := runOutput{ID: v.ID, AutomationID: v.AutomationID, BotID: v.BotID, OriginKind: v.OriginKind, Title: v.Title, Status: v.Status, Stage: v.Stage, CompletedSteps: v.CompletedSteps, TotalSteps: v.TotalSteps, Error: v.Error, StartedAt: v.StartedAt.Local(), FinishedAt: v.FinishedAt.Local()}
	if !v.Config.IsSQLNull() {
		if cfg, err := v.Config.Decode[model.RunConfig](); err == nil {
			if cfg.AgentLoopSessionID != "" {
				out.AgentLoopSessionID = string(cfg.AgentLoopSessionID)
			}
			if cfg.Origin.ContinuesRunID != "" {
				out.ContinuesRunID = string(cfg.Origin.ContinuesRunID)
			}
		}
	}
	return out
}

// loadStages groups host step names without part, candidate or merge-round numbers. It sums segmented reads,
// using read_messages only as a fallback when they contribute no messages, never adding the summary twice.
func (r *runOutput) loadStages(ctx context.Context, executions stepReader) error {
	var after base.StepRunID
	segmented, aggregated, hasAggregate := int64(0), int64(0), false
	for {
		steps, err := executions.Steps(ctx, r.ID, after, "", 200)
		if err != nil {
			return err
		}
		for _, step := range steps {
			if r.ScriptReceiptID == "" && step.Name == "installed_function" && step.OutputContentID != "" {
				content, err := executions.Content(ctx, r.ID, step.OutputContentID)
				if err != nil {
					return err
				}
				r.ScriptReceiptID, err = model.StepScriptReceipt(content.Data)
				if err != nil {
					return err
				}
			}
			parts := slices.DeleteFunc(strings.Split(step.Name, "_"), func(part string) bool {
				_, err := strconv.Atoi(part)
				return err == nil
			})
			name := strings.Join(parts, "_")
			i := slices.IndexFunc(r.Stages, func(s runStageOutput) bool { return s.Name == name })
			if i < 0 {
				i = len(r.Stages)
				r.Stages = append(r.Stages, runStageOutput{Name: name})
			}
			switch step.Status {
			case "succeeded":
				r.Stages[i].Succeeded++
			case "failed":
				r.Stages[i].Failed++
			case "running":
				r.Stages[i].Running++
			case "canceled":
				r.Stages[i].Canceled++
			}
			segmentedStep := model.IsSegmentedReadStep(step.Name)
			if !model.IsReadMessagesStep(step.Name) {
				continue
			}
			if step.Status != "succeeded" || step.OutputContentID == "" {
				continue
			}
			content, err := executions.Content(ctx, r.ID, step.OutputContentID)
			if err != nil {
				return err
			}
			var material struct {
				Messages int64 `json:"messages"`
			}
			if err := json.Unmarshal([]byte(content.Data), &material); err != nil {
				return err
			}
			if segmentedStep {
				segmented += material.Messages
			} else {
				aggregated = material.Messages
				hasAggregate = true
			}
		}
		if len(steps) < 200 {
			break
		}
		after = steps[len(steps)-1].ID
	}
	switch {
	case segmented > 0:
		r.ReadMessages = new(segmented)
	case hasAggregate:
		r.ReadMessages = new(aggregated)
	}
	return nil
}
