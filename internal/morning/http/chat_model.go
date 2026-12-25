package http

import (
	"encoding/json/jsontext"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// ChatConfigResp contains current defaults for morning chat; zero budgets use program defaults.
type ChatConfigResp struct {
	// ModelID is the main logical model ID; empty uses the instance default.
	ModelID string `json:"modelID" binding:"required"`
	// Reasoning is the explicit reasoning effort override; empty uses the model or provider default.
	Reasoning string `json:"reasoning" enums:",off,minimal,low,medium,high,xhigh,max"`
	// FastMode requests priority-speed mode by default for new sessions when supported.
	FastMode bool `json:"fastMode" binding:"required"`
	// PermissionMode governs which operations Chat may execute: read_only, standard, or full_access.
	PermissionMode string `json:"permissionMode" binding:"required" enums:"read_only,standard,full_access"`
	// RecentMessages is the number of recent conversation messages used as supplementary material (including the current input); 0 uses 20, without truncating Agent session history.
	RecentMessages int64 `json:"recentMessages" binding:"required"`
	// MaxSteps is the maximum number of model rounds; 0 uses 32.
	MaxSteps int64 `json:"maxSteps" binding:"required"`
	// TimeoutSeconds is the time limit for the entire round; 0 uses 1800 seconds.
	TimeoutSeconds int64 `json:"timeoutSeconds" binding:"required"`
}

// UpdateChatConfigReq updates only supplied top-level fields; null is rejected.
type UpdateChatConfigReq struct {
	// ModelID is the main model; empty restores the instance default.
	ModelID *string `json:"modelID"`
	// Reasoning overrides the reasoning effort level; empty restores the model or provider default.
	Reasoning *string `json:"reasoning,omitempty" enums:",off,minimal,low,medium,high,xhigh,max"`
	// FastMode updates the default priority-speed mode for new sessions.
	FastMode *bool `json:"fastMode,omitempty"`
	// PermissionMode updates the instance Chat permission tier (read_only, standard, or full_access).
	PermissionMode *string `json:"permissionMode,omitempty" enums:"read_only,standard,full_access"`
	// RecentMessages is the number of recent conversation messages used as supplementary material (including the current input); 0 uses 20, without truncating Agent session history.
	RecentMessages *int64 `json:"recentMessages" minimum:"0" maximum:"10000"`
	// MaxSteps is the maximum number of rounds; 0 uses 32.
	MaxSteps *int64 `json:"maxSteps" minimum:"0" maximum:"100"`
	// TimeoutSeconds is the time limit for the entire round; 0 uses 1800 seconds.
	TimeoutSeconds *int64 `json:"timeoutSeconds" minimum:"0" maximum:"86400"`
}

// ChatSendReq requests sending a morning chat message with an optional per-message permissionMode override.
type ChatSendReq struct {
	// SessionID is the morning chat session ID; omitting it creates a new session.
	SessionID string `json:"sessionID"`

	// SubsessionID is rejected for morning chat (retained for wire parity with SendReq).
	SubsessionID string `json:"subsessionID,omitempty"`

	// AnchorMessageID is rejected for morning chat (retained for wire parity with SendReq).
	AnchorMessageID string `json:"anchorMessageID,omitempty"`

	// Contents contains 1 message to send.
	Contents []OutboxContentItemReq `json:"contents" binding:"required,min=1,max=100,dive"`

	// Options is rejected for morning chat (retained for wire parity with SendReq).
	Options jsontext.Value `json:"options,omitempty" swaggertype:"object"`

	// Stream requests SSE frames to be forwarded individually; it is the only streaming switch, independent of the client's Accept.
	Stream bool `json:"stream"`

	// PermissionMode optionally overrides the permission tier for this turn (read_only, standard, or full_access); empty falls back to instance ChatConfig.
	PermissionMode string `json:"permissionMode,omitempty" enums:"read_only,standard,full_access"`
}

// ContentItems converts to internal send content and rejects incomplete input.
func (r ChatSendReq) ContentItems() ([]model.OutboxContentItem, error) {
	if len(r.Contents) == 0 {
		return nil, errors.ErrInvalidArgument.New("At least one content is required.")
	}
	return outgoingContents(r.Contents), nil
}

// ChatSendResp is the morning chat message.send completion result, with the same shape as sent frame data.
type ChatSendResp struct {
	// Messages contains input messages actually produced by this call; always one for the morning chat.
	Messages []SendDirectMessageResp `json:"messages" binding:"required"`

	// Data identifies this execution so the console can cancel it or inspect its progress.
	Data *ChatSendDataResp `json:"data,omitempty"`
}

// ChatSendDataResp identifies the execution in the morning chat sent frame and JSON result.
type ChatSendDataResp struct {
	// AgentSessionID is the Agent session whose execution details can be queried.
	AgentSessionID string `json:"agentSessionID"`
	// InputEntryID is this input and its processing receipt.
	InputEntryID string `json:"inputEntryID"`
	// SessionID is the IM session; omitting it when sending creates a new session.
	SessionID string `json:"sessionID"`
}

// nonNilMedia serializes empty attachments as an array instead of null.
func nonNilMedia(value []base.Media) []base.Media {
	if value == nil {
		return []base.Media{}
	}
	return value
}

// chatSendResp assembles the morning chat common completion result.
func chatSendResp(run model.ChatExecution, subject string, content model.OutboxContentItem) ChatSendResp {
	data := &ChatSendDataResp{AgentSessionID: string(run.AgentSessionID), InputEntryID: string(run.InputEntryID), SessionID: run.SessionID}
	return ChatSendResp{
		Messages: []SendDirectMessageResp{{ID: run.InputMessageID, SessionID: run.SessionID, SenderID: string(subject), IsSelf: true, Time: run.InputTime, Type: content.Type, Content: content.Content, Media: nonNilMedia(run.InputMedia), Mentions: []base.Mention{}}},
		Data:     data,
	}
}

func chatConfigResp(c model.ChatConfig) ChatConfigResp {
	return ChatConfigResp{ModelID: c.ModelID, Reasoning: c.Reasoning, FastMode: c.FastMode, PermissionMode: c.PermissionMode, RecentMessages: c.RecentMessages, MaxSteps: c.MaxSteps, TimeoutSeconds: c.TimeoutSeconds}
}

func (r UpdateChatConfigReq) changes() model.ChatChanges {
	return model.ChatChanges{ModelID: r.ModelID, Reasoning: r.Reasoning, FastMode: r.FastMode, PermissionMode: r.PermissionMode, RecentMessages: r.RecentMessages, MaxSteps: r.MaxSteps, TimeoutSeconds: r.TimeoutSeconds}
}
