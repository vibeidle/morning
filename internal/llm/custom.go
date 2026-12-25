package llm

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"slices"
	"strings"
	"uuid"

	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/id"
)

// Tool kinds and the host-only assistant text transport.
const (
	ToolFunction  = "function"
	ToolCustom    = "custom"
	TransportText = "assistant_text"
)

// ToolFormat is a protocol-neutral custom input format, independent of each API's grammar wrapper.
type ToolFormat struct {
	// Type is text or grammar.
	Type string `json:"type"`
	// Syntax is lark or regex for grammar, empty for text.
	Syntax string `json:"syntax,omitempty"`
	// Definition is the grammar source, empty for text.
	Definition string `json:"definition,omitempty"`
}

// SupportsCustomTools never infers native custom support from a compatible address or generic tool capability.
func (m ResolvedModel) SupportsCustomTools() bool {
	return m.CustomTools && (m.Protocol == ProtocolResponses || m.Protocol == ProtocolCompletions)
}

// CallArguments encodes custom input as a JSON string only at the programmatic executor boundary.
func (c ToolCall) CallArguments() jsontext.Value {
	if c.Kind == ToolCustom {
		raw, _ := json.Marshal(c.Input)
		return raw
	}
	return c.Arguments
}

func customFormat(format *ToolFormat, completions bool) (any, error) {
	if format == nil || format.Type == "text" && format.Syntax == "" && format.Definition == "" {
		return map[string]string{"type": "text"}, nil
	}
	if format.Type != "grammar" || format.Syntax != "lark" && format.Syntax != "regex" || format.Definition == "" {
		return nil, errors.ErrInvalidArgument.New("Invalid custom tool format")
	}
	grammar := map[string]string{"syntax": format.Syntax, "definition": format.Definition}
	if completions {
		return map[string]any{"type": "grammar", "grammar": grammar}, nil
	}
	grammar["type"] = "grammar"
	return grammar, nil
}

// prepareTools advertises text-mode editing only for the single editor granted by the host for this request.
func prepareTools(r Request) (Request, error) {
	tools := make([]Tool, 0, len(r.Tools))
	for _, t := range r.Tools {
		if t.Kind != "" && t.Kind != ToolFunction && t.Kind != ToolCustom {
			return r, errors.ErrInvalidArgument.New("Unknown tool kind")
		}
		if !id.ValidTool(t.Name) {
			return r, errors.ErrInvalidArgument.New("Invalid tool declaration: " + t.Name)
		}
		if t.Kind == ToolCustom && !r.Model.SupportsCustomTools() {
			if t.Name == r.TextTool && r.TextToolEnabled() && !r.TextToolAmbiguous {
				r.Instructions += "\nThe selected raw editor is " + t.Name + ". " + t.Description + "\nTo call it, emit only a complete patch, without fences or commentary: *** Begin Patch, then a *** Request ID: header, patch content, and *** End Patch on its own final line. Use actual newlines. The host will return its identified result."
			}
			continue
		}
		tools = append(tools, t)
	}
	if r.TextToolEnabled() && r.TextToolAmbiguous {
		r.Instructions += "\nMultiple raw editors are active: text-mode editing is ambiguous and will not execute. Use native custom mode or start a new Run with a single editor."
	}
	r.Tools = tools
	r.Messages = slices.Clone(r.Messages)
	textResults := map[string]bool{}
	for i, m := range r.Messages {
		m.Parts = slices.Clone(m.Parts)
		parts := m.Parts[:0:0]
		for _, p := range m.Parts {
			if p.ToolCall != nil {
				call := p.ToolCall
				if call.Kind == ToolCustom && (call.Transport == TransportText || !r.Model.SupportsCustomTools()) {
					textResults[call.ID] = true
					if call.Transport != TransportText {
						parts = append(parts, Part{Type: PartText, Text: "[Recorded custom tool call " + call.ID + ": " + call.Name + "]\n" + call.Input})
					}
					continue
				}
			}
			parts = append(parts, p)
		}
		m.Parts = parts
		if m.Role == RoleHost {
			m.Role = RoleUser
		}
		if m.Role == RoleTool {
			if textResults[m.ToolCallID] || m.ToolTransport == TransportText || m.ToolKind == ToolCustom && !r.Model.SupportsCustomTools() {
				m.Parts = append([]Part{{Type: PartText, Text: "[Host tool result for " + m.ToolName + "; call " + m.ToolCallID + "]\n"}}, m.Parts...)
				m.Role, m.ToolCallID, m.ToolName, m.ToolKind, m.ToolTransport, m.IsError = RoleUser, "", "", "", "", false
			}
		}
		r.Messages[i] = m
	}
	return r, nil
}

// ValidInput distinguishes complete raw input from complete JSON function arguments.
func (c ToolCall) ValidInput() bool {
	switch c.Kind {
	case ToolCustom:
		return c.Arguments == nil
	case "", ToolFunction:
		return isObject(c.Arguments)
	}
	return false
}

// TextToolEnabled requires an explicit selected editor on a request that allows calls.
func (r Request) TextToolEnabled() bool {
	return r.TextTool != "" && !r.DisableTools && !r.Model.SupportsCustomTools() && slices.ContainsFunc(r.Tools, func(t Tool) bool { return t.Name == r.TextTool && t.Kind == ToolCustom })
}

// textToolResponse recognizes only newly completed assistant output, never historical text.
func textToolResponse(req Request, response Response) Response {
	if !req.TextToolEnabled() || response.Status != "completed" || response.Message.Role != RoleAssistant || len(response.ToolCalls) != 0 {
		return response
	}
	for _, part := range response.Message.Parts {
		if part.Type != PartText && part.Type != PartReasoning {
			return response
		}
	}
	body := response.Message.Text()
	lines := strings.Split(strings.TrimSpace(body), "\n")
	if len(lines) == 0 || strings.TrimSuffix(lines[0], "\r") != "*** Begin Patch" {
		return response
	}
	if req.TextToolAmbiguous {
		response.HostFeedback = "[Host raw-tool validation feedback: no tool was called and no write was attempted.] Text-mode editing is ambiguous because multiple raw editors are active. Use native custom mode or start a new Run with a single editor."
		return response
	}
	requestID := ""
	if len(lines) > 1 {
		if value, ok := strings.CutPrefix(strings.TrimSuffix(lines[1], "\r"), "*** Request ID: "); ok {
			requestID = value
		}
	}
	if len(lines) < 3 || strings.TrimSuffix(lines[len(lines)-1], "\r") != "*** End Patch" || strings.TrimSpace(requestID) == "" {
		response.HostFeedback = "[Host raw-tool validation feedback: no tool was called and no write was attempted.] The patch envelope requires a Request ID header after *** Begin Patch and a final *** End Patch line. Return a complete corrected patch; no missing markers were inferred."
		return response
	}
	call := ToolCall{ID: "host_" + uuid.NewV7().String(), Name: req.TextTool, Kind: ToolCustom, Input: body, Transport: TransportText}
	response.ToolCalls = []ToolCall{call}
	response.Message.Parts = append(slices.Clone(response.Message.Parts), Part{Type: PartToolCall, ToolCall: &call})
	return response
}
