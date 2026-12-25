package codex

import (
	"cmp"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"maps"
	"strconv"
	"strings"
	"time"

	"github.com/vibeidle/morning/internal/morningcli/provider"
	"github.com/vibeidle/morning/internal/morningcli/store"
)

type codexItem struct {
	Type             string         `json:"type"`
	ID               string         `json:"id"`
	Role             string         `json:"role"`
	Model            string         `json:"model"`
	Text             string         `json:"text"`
	Content          []codexContent `json:"content"`
	Summary          []codexContent `json:"summary"`
	EncryptedContent string         `json:"encrypted_content"`
	CallID           string         `json:"call_id"`
	Name             string         `json:"name"`
	Arguments        jsontext.Value `json:"arguments"`
	Input            jsontext.Value `json:"input"`
	Command          string         `json:"command"`
	CWD              string         `json:"cwd"`
	AggregatedOutput string         `json:"aggregatedOutput"`
	FormattedOutput  string         `json:"formatted_output"`
	Stdout           string         `json:"stdout"`
	Status           string         `json:"status"`
	ExitCode         *int64         `json:"exitCode"`
	DurationMS       int64          `json:"durationMs"`
	Changes          jsontext.Value `json:"changes"`
	Server           string         `json:"server"`
	Tool             string         `json:"tool"`
	Output           string         `json:"output"`
	Error            string         `json:"error"`
	ReceiverIDs      []string       `json:"receiverThreadIds"`
	AgentThreadID    string         `json:"agentThreadId"`
	AgentThreadIDAlt string         `json:"agent_thread_id"`
	Kind             string         `json:"kind"`
	Query            string         `json:"query"`
	Action           jsontext.Value `json:"action"`
	Message          string         `json:"message"`
	SummaryText      string         `json:"summary_text"`
	Images           []string       `json:"images"`
}

type codexContent struct {
	Type     string `json:"type"`
	Text     string `json:"text"`
	ImageURL string `json:"image_url"`
	URL      string `json:"url"`
}

// UnmarshalJSON accepts observed alternate shapes only for their owning item types.
// Function output arrays retain their JSON text so outputText handles them like string-encoded content parts.
func (value *codexItem) UnmarshalJSON(raw []byte) error {
	type plain codexItem
	wire := struct {
		*plain
		Content     jsontext.Value `json:"content"`
		Summary     jsontext.Value `json:"summary"`
		Error       jsontext.Value `json:"error"`
		Command     jsontext.Value `json:"command"`
		SummaryText jsontext.Value `json:"summary_text"`
		Output      jsontext.Value `json:"output"`
	}{plain: (*plain)(value)}
	if err := json.Unmarshal(raw, &wire); err != nil {
		return err
	}
	if len(wire.Command) > 0 {
		if strings.EqualFold(value.Type, "commandExecution") && wire.Command.Kind() == '[' {
			args, err := stringArray(wire.Command)
			if err != nil {
				return err
			}
			for i, arg := range args {
				if arg == "" || strings.ContainsFunc(arg, func(r rune) bool {
					return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("_@%+=:,./-", r))
				}) {
					args[i] = "'" + strings.ReplaceAll(arg, "'", `'\''`) + "'"
				}
			}
			value.Command = strings.Join(args, " ")
		} else if err := json.Unmarshal(wire.Command, &value.Command); err != nil {
			return err
		}
	}
	if len(wire.Error) > 0 {
		if strings.EqualFold(value.Type, "mcpToolCall") && wire.Error.Kind() == '{' {
			var failure struct {
				Message *string `json:"message"`
			}
			if err := json.Unmarshal(wire.Error, &failure); err != nil {
				return err
			}
			if failure.Message == nil {
				return provider.ErrSourceDecode.New("A Codex tool error has no message")
			}
			value.Error = *failure.Message
		} else if err := json.Unmarshal(wire.Error, &value.Error); err != nil {
			return err
		}
	}
	if len(wire.Output) > 0 {
		if (strings.EqualFold(value.Type, "function_call_output") || strings.EqualFold(value.Type, "custom_tool_call_output")) && wire.Output.Kind() == '[' {
			var parts []*codexContent
			if err := json.Unmarshal(wire.Output, &parts); err != nil {
				return err
			}
			for _, part := range parts {
				if part == nil {
					return provider.ErrSourceDecode.New("A Codex output array contains a non-object value")
				}
			}
			value.Output = string(wire.Output)
		} else if err := json.Unmarshal(wire.Output, &value.Output); err != nil {
			return err
		}
	}
	if len(wire.SummaryText) > 0 {
		if strings.EqualFold(value.Type, "reasoning") && wire.SummaryText.Kind() == '[' {
			texts, err := stringArray(wire.SummaryText)
			if err != nil {
				return err
			}
			parts := make([]codexContent, len(texts))
			for i, text := range texts {
				parts[i].Text = text
			}
			value.SummaryText = contentText(parts)
		} else if err := json.Unmarshal(wire.SummaryText, &value.SummaryText); err != nil {
			return err
		}
	}
	for _, field := range []struct {
		raw jsontext.Value
		out *[]codexContent
	}{{wire.Content, &value.Content}, {wire.Summary, &value.Summary}} {
		if len(field.raw) == 0 {
			continue
		}
		if err := json.Unmarshal(field.raw, field.out); err != nil {
			if !strings.EqualFold(value.Type, "reasoning") {
				return err
			}
			texts, err := stringArray(field.raw)
			if err != nil {
				return err
			}
			*field.out = make([]codexContent, len(texts))
			for i, text := range texts {
				(*field.out)[i].Text = text
			}
		}
	}
	return nil
}

func stringArray(raw jsontext.Value) ([]string, error) {
	var values []*string
	if err := json.Unmarshal(raw, &values); err != nil {
		return nil, err
	}
	texts := make([]string, len(values))
	for i, value := range values {
		if value == nil {
			return nil, provider.ErrSourceDecode.New("A Codex text array contains a non-string value")
		}
		texts[i] = *value
	}
	return texts, nil
}

type itemEntry struct {
	ID, Typ, Step, CallID string
	Ordinal               int64
	Position              int
	Time                  time.Time
	User, Input           bool
	Ref, Anchor           store.SourceRef
	Payload               *codexItem
}

type outputMaps struct {
	formatted, outputs        map[string]string
	formattedRefs, outputRefs map[string]store.SourceRef
}

func newOutputMaps() *outputMaps {
	return &outputMaps{
		formatted: make(map[string]string), outputs: make(map[string]string),
		formattedRefs: make(map[string]store.SourceRef), outputRefs: make(map[string]store.SourceRef),
	}
}

func (m *outputMaps) clone() *outputMaps {
	return &outputMaps{
		formatted: maps.Clone(m.formatted), outputs: maps.Clone(m.outputs),
		formattedRefs: maps.Clone(m.formattedRefs), outputRefs: maps.Clone(m.outputRefs),
	}
}

func collectOutput(out *outputMaps, entry itemEntry) {
	p := entry.Payload
	if p == nil {
		return
	}
	switch strings.ToLower(p.Type) {
	case "function_call_output", "custom_tool_call_output":
		if p.CallID != "" {
			out.outputs[p.CallID], out.outputRefs[p.CallID] = outputText(p.Output), entry.Ref
		}
	case "commandexecution":
		if p.FormattedOutput != "" {
			out.formatted[entry.ID], out.formattedRefs[entry.ID] = p.FormattedOutput, entry.Ref
		}
	}
}

func isUserItem(entry itemEntry) bool {
	if entry.Typ == "userMessage" {
		return true
	}
	return entry.Typ == "message" && entry.Payload != nil && strings.EqualFold(entry.Payload.Role, "user")
}

func hasUserInput(p *codexItem) bool {
	if p == nil {
		return false
	}
	if userTextValue(p) != "" || len(p.Images) > 0 {
		return true
	}
	for _, b := range p.Content {
		if (strings.EqualFold(b.Type, "input_image") || strings.EqualFold(b.Type, "image")) && cmp.Or(b.ImageURL, b.URL) != "" {
			return true
		}
	}
	return false
}

func userTextValue(p *codexItem) string {
	if p == nil {
		return ""
	}
	if text := contentText(p.Content); text != "" {
		return text
	}
	return p.Text
}

func userMediaValue(p *codexItem, prefix string) []provider.Media {
	if p == nil {
		return nil
	}
	var result []provider.Media
	index := 0
	appendRef := func(ref string) {
		if ref == "" {
			return
		}
		native := prefix + ".image." + strconv.Itoa(index)
		index++
		if media, ok := provider.DataURLMedia(native, "", ref); ok {
			result = append(result, media)
		} else if media, ok := provider.FileMedia(native, "", ref); ok {
			result = append(result, media)
		}
	}
	for _, b := range p.Content {
		if strings.EqualFold(b.Type, "input_image") || strings.EqualFold(b.Type, "image") {
			appendRef(cmp.Or(b.ImageURL, b.URL))
		}
	}
	for _, ref := range p.Images {
		appendRef(ref)
	}
	return result
}

func convertItem(out *outputMaps, entry itemEntry) (provider.Block, bool) {
	p := entry.Payload
	if p == nil {
		return provider.Block{}, false
	}
	toolNative := entry.ID
	if p.CallID != "" {
		toolNative = provider.NativeKey(p.CallID)
	}
	anchorCopy := entry.Anchor
	block := provider.Block{
		SourceRefs: []store.SourceRef{entry.Ref}, IdentityRef: &anchorCopy,
		NativeID: provider.ContentKey(entry.ID, 0), Step: cmp.Or(entry.Step, entry.ID), Time: entry.Time,
	}
	if out != nil {
		if ref, ok := out.formattedRefs[entry.ID]; ok {
			block.SourceRefs = append(block.SourceRefs, ref)
		}
		if ref, ok := out.outputRefs[p.CallID]; ok {
			block.SourceRefs = append(block.SourceRefs, ref)
		}
	}
	makeTool := func(name, kind, args, output, title string, dur int64, exitCode *int64) (provider.Block, bool) {
		tool := &provider.Tool{
			CallID: cmp.Or(p.CallID, p.ID, entry.Step, entry.ID), Name: name, Kind: kind,
			Arguments: args, Output: output, Status: toolStatus(p.Status), Title: title,
			DurationMS: dur, ExitCode: exitCode,
		}
		if p.Error != "" || (p.ExitCode != nil && *p.ExitCode != 0) {
			tool.Failed, tool.Status, tool.Error = true, "failed", "The tool reported an error"
		}
		block.Type, block.Tool, block.NativeID = "tool", tool, toolNative
		return block, true
	}

	switch strings.ToLower(entry.Typ) {
	case "message":
		if strings.ToLower(p.Role) != "assistant" {
			return provider.Block{}, false
		}
		if text := cmp.Or(p.Text, contentText(p.Content)); text != "" {
			block.Type, block.Text = "text", text
			return block, true
		}
	case "agentmessage":
		if text := cmp.Or(p.Text, contentText(p.Content)); text != "" {
			block.Type, block.Text = "text", text
			return block, true
		}
	case "reasoning":
		if text := cmp.Or(contentText(p.Summary), contentText(p.Content), p.SummaryText); text != "" {
			block.Type, block.Text = "reasoning", text
			return block, true
		}
	case "commandexecution":
		var formatted, output string
		if out != nil {
			formatted, output = out.formatted[entry.ID], out.outputs[p.CallID]
		}
		return makeTool("exec_command", "command",
			marshalArguments(map[string]string{"command": p.Command, "cwd": p.CWD}),
			cmp.Or(p.FormattedOutput, formatted, output, p.AggregatedOutput),
			provider.LiteralFirstLine(p.Command), p.DurationMS, p.ExitCode)
	case "function_call", "custom_tool_call":
		var output string
		if out != nil {
			output = out.outputs[p.CallID]
		}
		return makeTool(p.Name, provider.KindForTool(p.Name), argumentsValue(p.Arguments), output, "", 0, nil)
	case "mcptoolcall":
		name := cmp.Or(strings.Trim(strings.Join([]string{p.Server, p.Tool}, "/"), "/"), p.Name, "mcp")
		return makeTool(name, provider.KindForTool(name), argumentsValue(p.Arguments), cmp.Or(p.Output, contentText(p.Content)), "", 0, nil)
	case "filechange":
		return makeTool("apply_patch", "edit", stringOrRaw(p.Changes), cmp.Or(p.Stdout, p.Output), "", 0, nil)
	case "collabagenttoolcall":
		return makeTool(cmp.Or(p.Tool, "collab"), "other",
			marshalArguments(map[string]any{"tool": p.Tool, "receiverThreadIds": p.ReceiverIDs}), p.Output, "", 0, nil)
	case "websearch":
		return makeTool("web_search", "web",
			marshalArguments(map[string]string{"query": p.Query, "action": stringOrRaw(p.Action)}), p.Output, "", 0, nil)
	case "contextcompaction":
		block.Type, block.Text = "compaction", cmp.Or(p.Message, p.SummaryText, p.Text, "Context compacted")
		return block, true
	}
	return provider.Block{}, false
}

func contentText(blocks []codexContent) string {
	var parts []string
	for _, b := range blocks {
		if b.Text != "" {
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, "\n\n")
}

func outputText(raw string) string {
	if raw == "" {
		return ""
	}
	if value := jsontext.Value(raw); value.IsValid() {
		var text string
		if json.Unmarshal(value, &text) == nil {
			return text
		}
		var content []codexContent
		if json.Unmarshal(value, &content) == nil {
			var parts []string
			for _, b := range content {
				if b.Text != "" {
					parts = append(parts, b.Text)
				}
			}
			return strings.Join(parts, "")
		}
	}
	return raw
}

func toolStatus(status string) string {
	switch strings.ToLower(status) {
	case "completed", "complete", "succeeded":
		return "completed"
	case "failed", "error":
		return "failed"
	case "running", "in_progress", "started":
		return "running"
	default:
		return "completed"
	}
}

func argumentsValue(raw jsontext.Value) string {
	if len(raw) == 0 {
		return ""
	}
	if raw.Kind() == '"' {
		var text string
		if json.Unmarshal(raw, &text) == nil && strings.TrimSpace(text) != "" {
			if jsontext.Value(text).IsValid() {
				return text
			}
			encoded, _ := json.Marshal(text)
			return string(encoded)
		}
	}
	return string(raw)
}

func stringOrRaw(raw jsontext.Value) string {
	if len(raw) == 0 {
		return ""
	}
	if raw.Kind() == '"' {
		var text string
		if json.Unmarshal(raw, &text) == nil {
			return text
		}
	}
	return string(raw)
}

func marshalArguments(value any) string {
	raw, err := json.Marshal(value, json.Deterministic(true))
	if err != nil {
		return ""
	}
	return string(raw)
}

func agentIDFromOutput(raw string) string {
	var value struct {
		AgentID string `json:"agent_id"`
	}
	if json.Unmarshal(jsontext.Value(raw), &value) != nil {
		return ""
	}
	return value.AgentID
}
