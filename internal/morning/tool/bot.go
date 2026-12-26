package tool

import (
	"context"
	stderrors "errors"
	"strings"
	"time"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// Bots provides Bot management operations for the morning management chat.
type Bots interface {
	List(context.Context, *bool) ([]model.Bot, error)
	Get(context.Context, base.BotID) (model.Bot, error)
	AutomationCount(context.Context, base.BotID) (int64, error)
	AutomationCounts(context.Context, []base.BotID) (map[base.BotID]int64, error)
	References(context.Context, base.BotID) (model.BotReferences, error)
	Create(context.Context, model.BotChanges) (model.Bot, error)
	Update(context.Context, base.BotID, model.BotChanges) (model.Bot, error)
	Delete(context.Context, base.BotID) error
	Disable(context.Context, base.BotID) (model.BotDisableSummary, error)
	Enable(context.Context, base.BotID) (model.BotEnableSummary, error)
	Ask(context.Context, base.BotID, string) (model.BotAnswer, error)
}

// botSaveSchema enforces op-specific parameter contracts at JSON Schema validation time
// so invalid create/update/delete requests fail before Chat standard-mode approval cards are created.
const botSaveSchema = `{` +
	`"type":"object",` +
	`"properties":{` +
	`"op":{"enum":["create","update","delete"]},` +
	`"botID":{"type":"string"},` +
	`"name":{"type":"string"},` +
	`"description":{"type":"string"},` +
	`"model":{"type":"string"},` +
	`"soul":{"type":"string"},` +
	`"mcpBindings":{"type":"array","items":{"type":"object","properties":{"serverID":{"type":"string"},"allTools":{"type":"boolean"},"tools":{"type":"array","items":{"type":"string"}}},"required":["serverID"],"additionalProperties":false}}` +
	`},` +
	`"required":["op"],` +
	`"additionalProperties":false,` +
	`"allOf":[` +
	`{"if":{"properties":{"op":{"const":"create"}},"required":["op"]},"then":{"required":["name"],"properties":{"name":{"type":"string","minLength":1,"pattern":"\\S"}},"not":{"required":["botID"]}}},` +
	`{"if":{"properties":{"op":{"const":"update"}},"required":["op"]},"then":{"required":["botID"],"properties":{"botID":{"type":"string","minLength":1,"pattern":"\\S"}},"not":{"required":["soul"]},"minProperties":3}},` +
	`{"if":{"properties":{"op":{"const":"delete"}},"required":["op"]},"then":{"required":["botID"],"properties":{"botID":{"type":"string","minLength":1,"pattern":"\\S"}},"maxProperties":2}}` +
	`]` +
	`}`

// BotEntries registers Bot query, mutation, consultation, and lifecycle management tools.
// Note: bot.save and bot.lifecycle are intentionally excluded from standardWriteAllowlist
// (requiring Chat 4A approval in standard mode) and from Catalog.IsMorningDBAtomic (using two-phase CAS dispatch).
func BotEntries(accounts Accounts, bots Bots) []agenttool.Entry {
	return []agenttool.Entry{
		entry(accounts, builtin("bot.list", "List or inspect bots", "List Bots (optionally filtered by enabled) with automationCount and soulPath; with botID, read one Bot's full identity configuration plus boundAutomationIDs and boundChatSessionIDs. To read or edit a Bot's SOUL document, use doc.read, doc.write, or doc.edit on its soulPath (default /bots/<dir>/SOUL). Skills are set inline as /<skillID>, either in a Bot's SOUL (loaded whenever the Bot runs, chats or is consulted) or in the prompt field of an Automation's agent action.", true, true, 15, object(`"botID":{"type":"string"},"enabled":{"type":"boolean"}`), "bots", "personas", "agents", "soul"), func(ctx context.Context, _ Access, in botInput) (any, error) {
			if bots == nil {
				return nil, errors.ErrUnavailable.New("Bot service is unavailable.")
			}
			if in.BotID != "" {
				if in.Enabled != nil {
					return nil, agenttool.ArgumentFailure("botID reads one Bot and cannot be combined with enabled")
				}
				row, err := bots.Get(ctx, in.BotID)
				if err != nil {
					return nil, err
				}
				refs, err := bots.References(ctx, row.ID)
				if err != nil {
					return nil, err
				}
				autoIDs := refs.AutomationIDs
				if autoIDs == nil {
					autoIDs = []string{}
				}
				chatIDs := refs.ChatSessionIDs
				if chatIDs == nil {
					chatIDs = []string{}
				}
				return botDetailOutput{
					botOutput:           botValue(row, int64(len(autoIDs))),
					BoundAutomationIDs:  autoIDs,
					BoundChatSessionIDs: chatIDs,
				}, nil
			}
			rows, err := bots.List(ctx, in.Enabled)
			if err != nil {
				return nil, err
			}
			ids := make([]base.BotID, 0, len(rows))
			for _, row := range rows {
				ids = append(ids, row.ID)
			}
			counts, err := bots.AutomationCounts(ctx, ids)
			if err != nil {
				return nil, err
			}
			items := make([]botOutput, 0, len(rows))
			for _, row := range rows {
				items = append(items, botValue(row, counts[row.ID]))
			}
			return map[string]any{"items": items}, nil
		}),
		entry(accounts, builtin("bot.save", "Create, update or delete bot", "op create creates an enabled Bot (requires name; optional description, model, soul, mcpBindings; slug is generated server-side and immutable). A Bot does nothing until an automation binds it with automation.save botID. op update partially updates botID (name, description, model, mcpBindings); op delete removes an unreferenced botID (returns referencing automationIDs and chatSessionIDs on 409 conflict). Read or edit the Bot's SOUL document via doc.read, doc.write, or doc.edit at its soulPath (default /bots/<dir>/SOUL). Skills are set inline as /<skillID>, either in a Bot's SOUL (loaded whenever the Bot runs, chats or is consulted) or in the prompt field of an Automation's agent action.", false, true, 15, botSaveSchema, "bot", "create", "update", "delete", "persona", "soul"), func(ctx context.Context, _ Access, in botInput) (any, error) {
			if in.MCPBindings != nil {
				if err := CanWriteMCPBindings(ctx); err != nil {
					return nil, err
				}
			}
			if bots == nil {
				return nil, errors.ErrUnavailable.New("Bot service is unavailable.")
			}
			changes := in.changes()
			bare := changes == (model.BotChanges{})
			switch in.Op {
			case "create":
				if in.BotID != "" || in.Name == nil || strings.TrimSpace(*in.Name) == "" {
					return nil, agenttool.ArgumentFailure("create requires name and takes no botID")
				}
				row, err := bots.Create(ctx, changes)
				if err != nil {
					return nil, err
				}
				return botValue(row, 0), nil
			case "update":
				if in.BotID == "" {
					return nil, agenttool.ArgumentFailure("update requires botID")
				}
				if in.Soul != nil {
					return nil, agenttool.ArgumentFailure("soul is only supported on create; edit the SOUL document directly via doc.write or doc.edit")
				}
				if bare {
					return nil, agenttool.ArgumentFailure("update requires at least one Bot field")
				}
				row, err := bots.Update(ctx, in.BotID, changes)
				if err != nil {
					return nil, err
				}
				count, _ := bots.AutomationCount(ctx, row.ID)
				return botValue(row, count), nil
			case "delete":
				if in.BotID == "" || !bare {
					return nil, agenttool.ArgumentFailure("delete takes botID only")
				}
				if err := bots.Delete(ctx, in.BotID); err != nil {
					if conflict, ok := stderrors.AsType[*model.BotReferenceConflictError](err); ok {
						return nil, agenttool.WithData(err, map[string]any{
							"botID":          conflict.BotID,
							"automationIDs":  conflict.References.AutomationIDs,
							"chatSessionIDs": conflict.References.ChatSessionIDs,
						})
					}
					return nil, err
				}
				return map[string]any{"botID": in.BotID, "deleted": true}, nil
			}
			return nil, invalidOp(in.Op)
		}),
		entry(accounts, builtin("bot.lifecycle", "Enable or disable bot", "op disable atomically disables botID and cancels its queued/active runs, events, pending outbox targets, pending actions, and chat approvals; op enable re-enables botID and reports any expired once schedules.", false, true, 15, object(`"op":`+enum("disable", "enable")+`,"botID":{"type":"string"}`, "op", "botID"), "bot", "disable", "enable", "pause", "stop", "resume"), func(ctx context.Context, _ Access, in botInput) (any, error) {
			if bots == nil {
				return nil, errors.ErrUnavailable.New("Bot service is unavailable.")
			}
			if in.BotID == "" {
				return nil, agenttool.ArgumentFailure(in.Op + " requires botID")
			}
			switch in.Op {
			case "disable":
				summary, err := bots.Disable(ctx, in.BotID)
				if err != nil {
					return nil, err
				}
				count, _ := bots.AutomationCount(ctx, summary.Bot.ID)
				return botDisableOutput{
					Bot:                    botValue(summary.Bot, count),
					CanceledRuns:           summary.CanceledRuns,
					CanceledQueuedRuns:     summary.CanceledQueuedRuns,
					CanceledEvents:         summary.CanceledEvents,
					CanceledOutboxTargets:  summary.CanceledOutboxTargets,
					CanceledPendingActions: summary.CanceledPendingActions,
					CanceledChatApprovals:  summary.CanceledChatApprovals,
				}, nil
			case "enable":
				summary, err := bots.Enable(ctx, in.BotID)
				if err != nil {
					return nil, err
				}
				count, _ := bots.AutomationCount(ctx, summary.Bot.ID)
				return botEnableOutput{
					Bot:                  botValue(summary.Bot, count),
					ExpiredOnceSchedules: summary.ExpiredOnceSchedules,
				}, nil
			}
			return nil, invalidOp(in.Op)
		}),
		entry(accounts, builtin("bot.ask", "Ask another bot", "Consult another Bot once: runs a single model call with that Bot's identity, SOUL, SOUL skills and default model, without tools, and returns its text. Use it when the task mentions @[name](morning://bots/{botID}) for analysis or review; pass all material the Bot needs inside prompt.", true, true, 600, object(`"botID":{"type":"string","minLength":1,"pattern":"\\S"},"prompt":{"type":"string","minLength":1,"pattern":"\\S"}`, "botID", "prompt"), "bot", "ask", "consult", "review", "persona"), func(ctx context.Context, _ Access, in botAskInput) (any, error) {
			if bots == nil {
				return nil, errors.ErrUnavailable.New("Bot service is unavailable.")
			}
			if in.BotID == "" {
				return nil, agenttool.ArgumentFailure("botID is required")
			}
			if strings.TrimSpace(in.Prompt) == "" {
				return nil, agenttool.ArgumentFailure("prompt is required")
			}
			return bots.Ask(ctx, in.BotID, in.Prompt)
		}),
	}
}

type botAskInput struct {
	BotID  base.BotID `json:"botID"`
	Prompt string     `json:"prompt"`
}

type botInput struct {
	Op          string              `json:"op"`
	BotID       base.BotID          `json:"botID"`
	Enabled     *bool               `json:"enabled"`
	Name        *string             `json:"name"`
	Description *string             `json:"description"`
	Model       *string             `json:"model"`
	Soul        *string             `json:"soul"`
	MCPBindings *[]model.MCPBinding `json:"mcpBindings"`
}

func (in botInput) changes() model.BotChanges {
	return model.BotChanges{
		Name:        in.Name,
		Description: in.Description,
		Model:       in.Model,
		Soul:        in.Soul,
		MCPBindings: in.MCPBindings,
	}
}

type botOutput struct {
	ID              base.BotID         `json:"id"`
	Slug            string             `json:"slug"`
	Name            string             `json:"name"`
	Description     string             `json:"description,omitempty"`
	Avatar          string             `json:"avatar,omitempty"`
	Model           string             `json:"model,omitempty"`
	SoulPath        string             `json:"soulPath"`
	Enabled         bool               `json:"enabled"`
	AutomationCount int64              `json:"automationCount"`
	MCPBindings     []model.MCPBinding `json:"mcpBindings,omitempty"`
	CreatedAt       time.Time          `json:"createdAt"`
	UpdatedAt       time.Time          `json:"updatedAt"`
}

type botDetailOutput struct {
	botOutput
	BoundAutomationIDs  []string `json:"boundAutomationIDs"`
	BoundChatSessionIDs []string `json:"boundChatSessionIDs"`
}

type botDisableOutput struct {
	Bot                    botOutput `json:"bot"`
	CanceledRuns           int64     `json:"canceledRuns"`
	CanceledQueuedRuns     int64     `json:"canceledQueuedRuns"`
	CanceledEvents         int64     `json:"canceledEvents"`
	CanceledOutboxTargets  int64     `json:"canceledOutboxTargets"`
	CanceledPendingActions int64     `json:"canceledPendingActions"`
	CanceledChatApprovals  int64     `json:"canceledChatApprovals"`
}

type botEnableOutput struct {
	Bot                  botOutput `json:"bot"`
	ExpiredOnceSchedules int64     `json:"expiredOnceSchedules"`
}

func botValue(row model.Bot, automationCount int64) botOutput {
	bindings := row.DecodeMCPBindings()
	if len(bindings) == 0 {
		bindings = nil
	}
	return botOutput{
		ID:              row.ID,
		Slug:            row.Slug,
		Name:            row.Name,
		Description:     row.Description,
		Avatar:          row.Avatar,
		Model:           row.Model,
		SoulPath:        row.SoulPath,
		Enabled:         row.Enabled,
		AutomationCount: automationCount,
		MCPBindings:     bindings,
		CreatedAt:       row.CreatedAt.Local(),
		UpdatedAt:       row.UpdatedAt.Local(),
	}
}
