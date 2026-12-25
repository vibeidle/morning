package llm

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"slices"
	"strings"

	"github.com/vibeidle/morning/pkg/errors"
)

// Message roles. System instructions live in Request.Instructions, not the message array.
const (
	RoleUser      = "user"
	RoleAssistant = "assistant"
	RoleTool      = "tool"
	// RoleHost is host validation feedback, projected as user text only at the provider boundary.
	RoleHost = "host"
)

// Content block categories.
const (
	// PartText is public text.
	PartText = "text"
	// PartMedia is a stable media reference resolved into protocol media blocks at output.
	PartMedia = "media"
	// PartReasoning is model reasoning or another non-user-facing protocol item, replayed only to the same model that produced it.
	PartReasoning = "reasoning"
	// PartToolCall is a function call requested by the model.
	PartToolCall = "tool_call"
)

// missingToolResult is a synthetic result for an unfinished tool call, preventing incomplete protocol replay when continuing a conversation.
const missingToolResult = "[This tool has no completed execution record; do not assume success or retry automatically.]"

// Message is a protocol-neutral conversation item; Agent history, budgets, and business input depend only on it.
type Message struct {
	// Role is user, assistant, tool, or host validation feedback.
	Role string `json:"role"`
	// Parts contains ordered content blocks, preserving upstream interleaving of text, reasoning, and tool calls.
	Parts []Part `json:"parts"`
	// Origin applies only to assistant messages: the producing protocol, provider, and upstream model; empty for manually constructed assistant messages.
	Origin *Origin `json:"origin,omitempty"`
	// ToolCallID applies only to tool messages and is the corresponding model call identity.
	ToolCallID string `json:"toolCallID,omitempty"`
	// ToolKind distinguishes custom results from JSON function results.
	ToolKind string `json:"toolKind,omitempty"`
	// ToolTransport retains the actual call transport for replay.
	ToolTransport string `json:"toolTransport,omitempty"`
	// ToolName applies only to tool messages and is the corresponding tool name; synthetic results also populate it.
	ToolName string `json:"toolName,omitempty"`
	// IsError applies only to tool messages and indicates an unfinished tool or missing execution record.
	IsError bool `json:"isError,omitempty"`
}

// Part is a content block within a message.
type Part struct {
	// Type is text, media, reasoning, or tool_call.
	Type string `json:"type"`
	// Text is the visible text for text and reasoning parts; it may be empty.
	Text string `json:"text,omitempty"`
	// Media is the stable reference for media parts, without base64 or temporary URLs.
	Media *MediaRef `json:"media,omitempty"`
	// ToolCall is the call for tool_call parts; calls with incomplete arguments from interrupted streams have empty arguments and cannot execute or replay.
	ToolCall *ToolCall `json:"toolCall,omitempty"`
	// Native is the originating protocol's raw item, such as signatures, encrypted reasoning, or item id; replayed unchanged only when Origin matches the target model.
	Native jsontext.Value `json:"native,omitzero"`
	// Unread is the reason media was not read; when nonempty, this explanation replaces media. Output preparation populates it and retains it in request records.
	Unread string `json:"unread,omitempty"`

	// data is media content resolved at output, used only for this send; it is neither serialized nor used for record deduplication.
	data *MediaData
}

// WithMediaData returns a copy of p carrying resolved transport media data for a single send.
func (p Part) WithMediaData(data MediaData) Part {
	cp := data
	p.data = &cp
	return p
}

// Origin identifies an assistant message's producer; all three fields must match to be considered the same model.
type Origin struct {
	// Protocol is the wire protocol adapter.
	Protocol string `json:"protocol"`
	// ProviderID is the provider reference name.
	ProviderID string `json:"providerID"`
	// Model is the upstream model name actually sent.
	Model string `json:"model"`
}

// OriginOf returns the message origin for a resolved model.
func OriginOf(m ResolvedModel) Origin {
	return Origin{Protocol: m.Protocol, ProviderID: m.ProviderID, Model: m.ForwardID}
}

// TextMessage constructs a user or assistant message with a single text block.
func TextMessage(role, text string) Message {
	return Message{Role: role, Parts: []Part{{Type: PartText, Text: text}}}
}

// UserMessage constructs a user message with attachments; attachments retain only stable references, resolved at model output.
func UserMessage(text string, refs []MediaRef) Message {
	m := Message{Role: RoleUser, Parts: []Part{}}
	if text != "" {
		m.Parts = append(m.Parts, Part{Type: PartText, Text: text})
	}
	for _, ref := range refs {
		m.Parts = append(m.Parts, Part{Type: PartMedia, Media: &ref})
	}
	return m
}

// ToolMessage constructs a tool result; empty parts uses text.
func ToolMessage(call ToolCall, text string, parts []Part) Message {
	m := Message{Role: RoleTool, ToolCallID: call.ID, ToolName: call.Name, ToolKind: call.Kind, ToolTransport: call.Transport, Parts: slices.Clone(parts)}
	if len(m.Parts) == 0 {
		m.Parts = []Part{{Type: PartText, Text: text}}
	}
	return m
}

// Text concatenates all message text blocks, excluding reasoning and tool arguments.
func (m Message) Text() string {
	var b strings.Builder
	for _, p := range m.Parts {
		if p.Type == PartText {
			b.WriteString(p.Text)
		}
	}
	return b.String()
}

// Validate checks that role, content blocks, and tool call fields match; persisted content must be validated after decoding.
func (m Message) Validate() error {
	if len(m.Parts) == 0 {
		return errors.ErrInvalidArgument.New("Message parts are required")
	}
	allowed := map[string]bool{}
	switch m.Role {
	case RoleUser, RoleHost:
		allowed[PartText], allowed[PartMedia] = true, true
	case RoleAssistant:
		allowed[PartText], allowed[PartReasoning], allowed[PartToolCall] = true, true, true
	case RoleTool:
		if m.ToolCallID == "" {
			return errors.ErrInvalidArgument.New("Tool message requires toolCallID")
		}
		allowed[PartText], allowed[PartMedia] = true, true
	default:
		return errors.ErrInvalidArgument.New("Message role must be user, assistant, tool or host")
	}
	if m.Role != RoleTool && (m.ToolCallID != "" || m.ToolName != "" || m.ToolKind != "" || m.ToolTransport != "" || m.IsError) {
		return errors.ErrInvalidArgument.New("Only tool messages carry tool result fields")
	}
	if m.Origin != nil && m.Role != RoleAssistant {
		return errors.ErrInvalidArgument.New("Only assistant messages carry an origin")
	}
	for _, p := range m.Parts {
		if !allowed[p.Type] {
			return errors.ErrInvalidArgument.New("Message part type is not allowed for this role")
		}
		switch p.Type {
		case PartMedia:
			if p.Media == nil || p.ToolCall != nil {
				return errors.ErrInvalidArgument.New("Media part requires a media reference")
			}
		case PartToolCall:
			if p.ToolCall == nil || p.ToolCall.ID == "" || p.ToolCall.Name == "" || !p.ToolCall.ValidInput() {
				return errors.ErrInvalidArgument.New("Tool call part requires a complete call")
			}
		default:
			if p.Media != nil || p.ToolCall != nil || p.Unread != "" {
				return errors.ErrInvalidArgument.New("Text part cannot carry media or tool calls")
			}
		}
	}
	return nil
}

// DecodeMessages reads a persisted message array and validates each message; old protocol item formats explicitly fail rather than being silently sent to the model.
func DecodeMessages(data []byte) ([]Message, error) {
	var messages []Message
	if err := json.Unmarshal(data, &messages, json.RejectUnknownMembers(true)); err != nil {
		return nil, errors.ErrInvalidArgument.New("Stored content is not a neutral message array; reset agent and execution data created before the message format change")
	}
	for _, m := range messages {
		if err := m.Validate(); err != nil {
			return nil, err
		}
	}
	return messages, nil
}

// DecodeMessage reads and validates one persisted message.
func DecodeMessage(data []byte) (Message, error) {
	var m Message
	if err := json.Unmarshal(data, &m, json.RejectUnknownMembers(true)); err != nil {
		return m, errors.ErrInvalidArgument.New("Stored content is not a neutral message; reset execution data created before the message format change")
	}
	return m, m.Validate()
}

// CompleteMessages leaves host-confirmed pending IDs in the final assistant batch unanswered.
// Earlier batches still repair missing results even when a provider reuses the same call ID.
// Incomplete calls and orphaned results are dropped to prevent invalid protocol replay.
func CompleteMessages(input []Message, deferred ...string) []Message {
	out := make([]Message, 0, len(input))
	var pending []ToolCall
	flush := func(final bool) {
		for _, call := range pending {
			if final && slices.Contains(deferred, call.ID) {
				continue
			}
			m := ToolMessage(call, missingToolResult, nil)
			m.IsError = true
			out = append(out, m)
		}
		pending = nil
	}
	for _, m := range input {
		if m.Role == RoleTool {
			i := slices.IndexFunc(pending, func(c ToolCall) bool { return c.ID == m.ToolCallID })
			if i < 0 {
				continue
			}
			pending = slices.Delete(pending, i, i+1)
			out = append(out, m)
			continue
		}
		flush(false)
		if slices.ContainsFunc(m.Parts, func(p Part) bool { return p.Type == PartToolCall && p.ToolCall == nil }) {
			m.Parts = slices.DeleteFunc(slices.Clone(m.Parts), func(p Part) bool { return p.Type == PartToolCall && p.ToolCall == nil })
			if len(m.Parts) == 0 {
				continue
			}
		}
		out = append(out, m)
		for _, p := range m.Parts {
			if p.Type == PartToolCall {
				pending = append(pending, *p.ToolCall)
			}
		}
	}
	flush(true)
	return out
}

func isObject(v jsontext.Value) bool {
	v = bytes.TrimSpace(v)
	return len(v) > 0 && v[0] == '{' && jsontext.Value(v).IsValid()
}
