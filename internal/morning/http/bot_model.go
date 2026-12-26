package http

import (
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
)

// MCPBindingDTO binds on_demand MCP tools (and resources when allTools is true) from one MCP server.
type MCPBindingDTO struct {
	// ServerID is the MCP server TypeID with the mcp_ prefix.
	ServerID string `json:"serverID" binding:"required"`
	// AllTools grants access to all on_demand tools and resources on this MCP server when true.
	AllTools bool `json:"allTools,omitempty"`
	// Tools lists exact upstream raw tool names when allTools is false.
	Tools []string `json:"tools,omitempty"`
}

// BotResp represents a Bot identity aggregate and its lifecycle state.
type BotResp struct {
	// ID is the server-generated Bot TypeID with the bot_ prefix.
	ID string `json:"id" binding:"required"`
	// Slug is the Library directory name under /bots/, server-generated at creation and immutable.
	Slug string `json:"slug" binding:"required"`
	// Name is the human-readable Bot display name.
	Name string `json:"name" binding:"required"`
	// Description summarizes the Bot's responsibilities.
	Description string `json:"description"`
	// Avatar stores the avatar URL or palette identifier.
	Avatar string `json:"avatar"`
	// Enabled reports whether automatic triggers and Bot-bound Chat turns are enabled by the user.
	Enabled bool `json:"enabled" binding:"required"`
	// Suspended reports whether this plugin-owned Bot is currently suspended because its owning plugin is disabled.
	Suspended bool `json:"suspended,omitempty"`
	// OwnerPlugin identifies the owning plugin package when this Bot is plugin-managed.
	OwnerPlugin string `json:"ownerPlugin,omitempty"`
	// OwnerKey identifies the manifest-local bot key within OwnerPlugin.
	OwnerKey string `json:"ownerKey,omitempty"`
	// Model optionally overrides the default model for this Bot.
	Model string `json:"model"`
	// SoulPath is the shared Library path to this Bot's SOUL document (empty for plugin-owned Bots).
	SoulPath string `json:"soulPath"`
	// Soul holds the inline read-only SOUL markdown for plugin-owned Bots.
	Soul string `json:"soul,omitempty"`
	// AutomationCount is the number of Automations currently bound to this Bot.
	AutomationCount int64 `json:"automationCount"`
	// MCPBindings grants this Bot access to on_demand MCP tools (and resources when allTools is true).
	MCPBindings []MCPBindingDTO `json:"mcpBindings"`
	// CreatedAt is the creation time in the server timezone.
	CreatedAt time.Time `json:"createdAt" binding:"required" format:"date-time"`
	// UpdatedAt is the latest modification time in the server timezone.
	UpdatedAt time.Time `json:"updatedAt" binding:"required" format:"date-time"`
}

// BotsResp lists Bots.
type BotsResp struct {
	// Items contains matching Bots ordered by ascending ID.
	Items []BotResp `json:"items" binding:"required"`
}

// BotQuery filters Bot listings by enabled state.
type BotQuery struct {
	// Enabled filters by enabled state when supplied.
	Enabled *bool `form:"enabled"`
}

// BotURI identifies a Bot resource in the request path.
type BotURI struct {
	// BotID is the Bot TypeID with the bot_ prefix.
	BotID string `uri:"botID" binding:"required"`
}

// CreateBotReq creates a new Bot; slug is generated server-side and cannot be supplied.
type CreateBotReq struct {
	// Name is the required human-readable display name.
	Name *string `json:"name" binding:"required"`
	// Description optionally describes the Bot (derived from soul when omitted).
	Description *string `json:"description"`
	// Avatar optionally sets the avatar URL or palette identifier.
	Avatar *string `json:"avatar"`
	// Model optionally overrides the default model.
	Model *string `json:"model"`
	// Soul optionally provides initial Markdown content written to /bots/<dir>/SOUL via ifNoneMatch:*.
	Soul *string `json:"soul"`
	// SoulPath optionally overrides the default /bots/<dir>/SOUL path.
	SoulPath *string `json:"soulPath"`
	// MCPBindings optionally binds on_demand MCP tools to this Bot.
	MCPBindings *[]MCPBindingDTO `json:"mcpBindings"`
}

// UpdateBotReq partially updates a Bot; omitted fields are preserved and slug is immutable.
type UpdateBotReq struct {
	// Name optionally updates the display name.
	Name *string `json:"name"`
	// Description optionally updates the description.
	Description *string `json:"description"`
	// Avatar optionally updates the avatar URL or palette identifier.
	Avatar *string `json:"avatar"`
	// Model optionally updates the model override.
	Model *string `json:"model"`
	// SoulPath optionally updates the Library SOUL path.
	SoulPath *string `json:"soulPath"`
	// MCPBindings optionally replaces all MCP bindings; omission preserves them and an empty array clears them.
	MCPBindings *[]MCPBindingDTO `json:"mcpBindings"`
}

// BotDisableResp reports the disabled Bot and counts of canceled work.
type BotDisableResp struct {
	// Bot is the updated Bot record.
	Bot BotResp `json:"bot" binding:"required"`
	// CanceledRuns is the number of in-flight workflow Runs canceled after commit.
	CanceledRuns int64 `json:"canceledRuns"`
	// CanceledQueuedRuns is the number of queued run assignments canceled in the transaction.
	CanceledQueuedRuns int64 `json:"canceledQueuedRuns"`
	// CanceledEvents is the number of unstarted event executions canceled in the transaction.
	CanceledEvents int64 `json:"canceledEvents"`
	// CanceledOutboxTargets is the number of automatic pending outbox targets canceled in the transaction.
	CanceledOutboxTargets int64 `json:"canceledOutboxTargets"`
	// CanceledPendingActions is the number of pending background Run actions canceled in the transaction.
	CanceledPendingActions int64 `json:"canceledPendingActions"`
	// CanceledChatApprovals is the number of pending or dispatching Chat 4A approvals canceled after commit.
	CanceledChatApprovals int64 `json:"canceledChatApprovals"`
}

// BotEnableResp reports the re-enabled Bot and any expired once schedules disabled on re-enable.
type BotEnableResp struct {
	// Bot is the updated Bot record.
	Bot BotResp `json:"bot" binding:"required"`
	// ExpiredOnceSchedules counts once Automations that expired while disabled and were turned off.
	ExpiredOnceSchedules int64 `json:"expiredOnceSchedules"`
}

// BotReferenceConflictResp lists Automations and Chat sessions preventing Bot deletion.
type BotReferenceConflictResp struct {
	// AutomationIDs lists referencing Automation IDs.
	AutomationIDs []string `json:"automationIDs" binding:"required"`
	// ChatSessionIDs lists referencing Chat session IDs.
	ChatSessionIDs []string `json:"chatSessionIDs" binding:"required"`
}

// BotDetachResp reports the detached editable Bot copy, copied Automations, and reference counts.
type BotDetachResp struct {
	Bot                      BotResp          `json:"bot" binding:"required"`
	Automations              []AutomationResp `json:"automations" binding:"required"`
	ReferencingUserRuleCount int              `json:"referencingUserRuleCount" binding:"required"`
	ReferencingChatCount     int              `json:"referencingChatCount" binding:"required"`
	HasAgentRules            bool             `json:"hasAgentRules" binding:"required"`
	PluginDependencies       []string         `json:"pluginDependencies,omitempty"`
}

func mcpBindingDTOs(bindings []model.MCPBinding) []MCPBindingDTO {
	out := make([]MCPBindingDTO, 0, len(bindings))
	for _, b := range bindings {
		var tools []string
		if len(b.Tools) > 0 {
			tools = append([]string(nil), b.Tools...)
		}
		out = append(out, MCPBindingDTO{
			ServerID: string(b.ServerID),
			AllTools: b.AllTools,
			Tools:    tools,
		})
	}
	return out
}

func mcpBindingsFromDTO(in *[]MCPBindingDTO) *[]model.MCPBinding {
	if in == nil {
		return nil
	}
	out := make([]model.MCPBinding, 0, len(*in))
	for _, b := range *in {
		var tools []string
		if len(b.Tools) > 0 {
			tools = append([]string(nil), b.Tools...)
		}
		out = append(out, model.MCPBinding{
			ServerID: base.MCPServerID(b.ServerID),
			AllTools: b.AllTools,
			Tools:    tools,
		})
	}
	return &out
}

func botResp(v model.Bot, automationCount int64) BotResp {
	return BotResp{
		ID:              string(v.ID),
		Slug:            v.Slug,
		Name:            v.Name,
		Description:     v.Description,
		Avatar:          v.Avatar,
		Enabled:         v.RawEnabled(),
		Suspended:       v.Suspended,
		OwnerPlugin:     v.OwnerPlugin,
		OwnerKey:        v.OwnerKey,
		Model:           v.Model,
		SoulPath:        v.SoulPath,
		Soul:            v.Soul,
		AutomationCount: automationCount,
		MCPBindings:     mcpBindingDTOs(v.DecodeMCPBindings()),
		CreatedAt:       v.CreatedAt.Local(),
		UpdatedAt:       v.UpdatedAt.Local(),
	}
}

func (r CreateBotReq) changes() model.BotChanges {
	return model.BotChanges{
		Name:        r.Name,
		Description: r.Description,
		Avatar:      r.Avatar,
		Model:       r.Model,
		Soul:        r.Soul,
		SoulPath:    r.SoulPath,
		MCPBindings: mcpBindingsFromDTO(r.MCPBindings),
	}
}

func (r UpdateBotReq) changes() model.BotChanges {
	return model.BotChanges{
		Name:        r.Name,
		Description: r.Description,
		Avatar:      r.Avatar,
		Model:       r.Model,
		SoulPath:    r.SoulPath,
		MCPBindings: mcpBindingsFromDTO(r.MCPBindings),
	}
}
