package llm

import (
	"bytes"
	"cmp"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"net/http"
	"slices"
	"strings"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// completionsProtocol implements OpenAI Chat Completions and compatible implementations; Compat explicitly declares differences.
type completionsProtocol struct{}

func (completionsProtocol) conversation() string { return "messages" }
func (completionsProtocol) path(Request) string  { return "/chat/completions" }
func (completionsProtocol) headers(h http.Header, key string) {
	if key != "" {
		h.Set("Authorization", "Bearer "+key)
	}
}

// body leaves ordinary tools at the provider's strictness default. Only the synthetic result tool declares strictness.
func (completionsProtocol) body(r Request, choice toolChoice, budget bool) (map[string]any, error) {
	messages, err := completionsMessages(r, budget)
	if err != nil {
		return nil, err
	}
	if r.Instructions != "" {
		messages = append([]any{map[string]any{"role": "system", "content": r.Instructions}}, messages...)
	}
	body := map[string]any{"model": r.Model.ForwardID, "messages": messages, "stream": r.Model.Info.Streaming}
	if r.Model.Info.Streaming {
		body["stream_options"] = map[string]bool{"include_usage": true}
	}
	for name, value := range parameterMap(r.Model) {
		body[name] = value
	}
	if r.MaxOutputTokens > 0 {
		body["max_tokens"] = r.MaxOutputTokens
		if _, hasCompletion := body["max_completion_tokens"]; hasCompletion {
			body["max_completion_tokens"] = r.MaxOutputTokens
		}
	}
	if err := completionsReasoning(body, r.Model); err != nil {
		return nil, err
	}
	if r.Model.Fast {
		if _, hasExplicit := body["service_tier"]; !hasExplicit {
			body["service_tier"] = "priority"
		}
	}
	if len(r.Tools) > 0 {
		tools := make([]any, 0, len(r.Tools))
		for _, t := range r.Tools {
			if t.Kind == ToolCustom {
				format, err := customFormat(t.Format, true)
				if err != nil {
					return nil, err
				}
				tools = append(tools, map[string]any{"type": "custom", "custom": map[string]any{"name": t.Name, "description": t.Description, "format": format}})
				continue
			}
			if !validName(t.Name) || !t.Parameters.IsValid() {
				return nil, errors.ErrInvalidArgument.New("Invalid model tool definition")
			}
			function := map[string]any{"name": t.Name, "description": t.Description, "parameters": t.Parameters}
			if isSchemaTool(r, t) {
				function["parameters"], function["strict"] = strictOutput(r)
			}
			tools = append(tools, map[string]any{"type": "function", "function": function})
		}
		body["tools"] = tools
		if choice.none {
			body["tool_choice"] = "none"
		} else if choice.name != "" {
			body["tool_choice"] = map[string]any{"type": "function", "function": map[string]string{"name": choice.name}}
		}
	}
	if len(r.OutputSchema) > 0 && r.Model.SchemaMode == "native" {
		if !r.OutputSchema.IsValid() {
			return nil, errors.ErrInvalidArgument.New("Invalid output schema")
		}
		schema, strict := strictOutput(r)
		body["response_format"] = map[string]any{"type": "json_schema", "json_schema": map[string]any{"name": "result", "schema": schema, "strict": strict}}
	}
	return body, nil
}

// completionsReasoning maps unified reasoning levels to compatible implementation parameters; an empty level retains the provider default.
func completionsReasoning(body map[string]any, m ResolvedModel) error {
	level := m.Reasoning
	if level == "" {
		return nil
	}
	switch m.Compat.ThinkingFormat {
	case "":
		effort := level
		if effort == "off" {
			effort = "none"
		}
		body["reasoning_effort"] = effort
	case "thinking-type":
		kind := "enabled"
		if level == "off" {
			kind = "disabled"
		}
		body["thinking"] = map[string]string{"type": kind}
	case "enable-thinking":
		body["enable_thinking"] = level != "off"
		if level != "off" {
			body["thinking_budget"] = reasoningBudget(level, m.Info.MaxOutputTokens)
		}
	case "openrouter":
		if level == "off" {
			body["reasoning"] = map[string]any{"enabled": false}
		} else {
			body["reasoning"] = map[string]string{"effort": level}
		}
	default:
		return errors.ErrInvalidArgument.New("Unsupported thinkingFormat")
	}
	return nil
}

// completionsMessages encodes conversations. Tool results must be text; attachments go in an immediately following user message.
func completionsMessages(r Request, budget bool) ([]any, error) {
	out := make([]any, 0, len(r.Messages))
	var pending []Part
	flushMedia := func() error {
		if len(pending) == 0 {
			return nil
		}
		content, err := completionsContent(append([]Part{{Type: PartText, Text: "Attachments from the tool results above:"}}, pending...), r.Model.Info, budget)
		if err != nil {
			return err
		}
		out = append(out, map[string]any{"role": "user", "content": content})
		pending = nil
		return nil
	}
	for _, m := range r.Messages {
		if m.Role != RoleTool {
			if err := flushMedia(); err != nil {
				return nil, err
			}
		}
		switch m.Role {
		case RoleUser:
			content, err := completionsContent(m.Parts, r.Model.Info, budget)
			if err != nil {
				return nil, err
			}
			out = append(out, map[string]any{"role": "user", "content": content})
		case RoleTool:
			var text strings.Builder
			for _, p := range m.Parts {
				switch p.Type {
				case PartText:
					text.WriteString(p.Text)
				case PartMedia:
					pending = append(pending, p)
				}
			}
			out = append(out, map[string]any{"role": "tool", "tool_call_id": m.ToolCallID, "content": text.String()})
		case RoleAssistant:
			item, ok, err := completionsAssistant(m, r.Model)
			if err != nil {
				return nil, err
			}
			if ok {
				out = append(out, item)
			}
		default:
			return nil, errors.ErrInvalidArgument.New("Unsupported message role")
		}
	}
	if err := flushMedia(); err != nil {
		return nil, err
	}
	return out, nil
}

// completionsAssistant merges an assistant message, including raw reasoning when replay is declared for the same model.
func completionsAssistant(m Message, model ResolvedModel) (map[string]any, bool, error) {
	same := sameOrigin(m, model)
	var text, reasoning strings.Builder
	var details []jsontext.Value
	calls := []any{}
	for _, p := range m.Parts {
		switch p.Type {
		case PartText:
			text.WriteString(p.Text)
		case PartReasoning:
			if same {
				reasoning.WriteString(p.Text)
				if len(p.Native) > 0 {
					details = append(details, p.Native)
				}
			}
		case PartToolCall:
			if p.ToolCall == nil {
				return nil, false, errors.ErrInvalidArgument.New("Incomplete tool call cannot be replayed")
			}
			if p.ToolCall.Kind == ToolCustom {
				calls = append(calls, map[string]any{"id": p.ToolCall.ID, "type": "custom", "custom": map[string]string{"name": p.ToolCall.Name, "input": p.ToolCall.Input}})
			} else {
				calls = append(calls, map[string]any{"id": p.ToolCall.ID, "type": "function", "function": map[string]string{"name": p.ToolCall.Name, "arguments": string(p.ToolCall.Arguments)}})
			}
		}
	}
	if text.Len() == 0 && len(calls) == 0 {
		return nil, false, nil
	}
	item := map[string]any{"role": "assistant", "content": text.String()}
	if len(calls) > 0 {
		item["tool_calls"] = calls
		if text.Len() == 0 {
			item["content"] = nil
		}
	}
	if same && model.Compat.ReplayReasoning && reasoning.Len() > 0 {
		item["reasoning_content"] = reasoning.String()
	}
	if same && model.Compat.ThinkingFormat == "openrouter" && len(details) > 0 {
		item["reasoning_details"] = details
	}
	return item, true, nil
}

// completionsContent encodes user content; a single text block uses string form.
func completionsContent(parts []Part, info ModelInfo, budget bool) (any, error) {
	if len(parts) == 1 && parts[0].Type == PartText {
		return parts[0].Text, nil
	}
	blocks := make([]any, 0, len(parts))
	for _, part := range parts {
		switch part.Type {
		case PartText:
			blocks = append(blocks, map[string]string{"type": "text", "text": part.Text})
		case PartMedia:
			block, err := completionsMedia(part, info, budget)
			if err != nil {
				return nil, err
			}
			blocks = append(blocks, block)
		default:
			return nil, errors.ErrInvalidArgument.New("Unsupported input part")
		}
	}
	return blocks, nil
}

// completionsMedia encodes a media block. Files and audio accept only inline data; URL-only media is explicitly reported as unread.
func completionsMedia(part Part, info ModelInfo, budget bool) (any, error) {
	ref := *part.Media
	if note := unreadText(part, info); note != "" {
		return map[string]string{"type": "text", "text": note}, nil
	}
	if budget {
		return map[string]string{"type": info.mediaBlockType(ref)}, nil
	}
	data, err := mediaPayload(part)
	if err != nil {
		return nil, err
	}
	target := cmp.Or(data.URL, data.Data)
	switch ref.Media.Type {
	case base.MediaTypeFile:
		if data.Data == "" {
			return map[string]string{"type": "text", "text": transportUnreadText + " " + ref.Media.URL}, nil
		}
		return map[string]any{"type": "file", "file": map[string]string{"filename": ref.Media.Name, "file_data": data.Data}}, nil
	case base.MediaTypeVoice:
		mime, payload, ok := dataURI(data.Data)
		if !ok {
			return map[string]string{"type": "text", "text": transportUnreadText + " " + ref.Media.URL}, nil
		}
		return map[string]any{"type": "input_audio", "input_audio": map[string]string{"data": payload, "format": audioFormat(mime)}}, nil
	case base.MediaTypeVideo:
		return map[string]any{"type": "video_url", "video_url": map[string]string{"url": target}}, nil
	default:
		return map[string]any{"type": "image_url", "image_url": map[string]string{"url": target}}, nil
	}
}

// transportUnreadText explains that the protocol cannot read an attachment using the current transport method.
const transportUnreadText = "[Attachment unread: the current protocol does not support reading this attachment type by URL.]"

// unreadText returns an explanation when an attachment is not sent to the model; empty means send the media.
func unreadText(part Part, info ModelInfo) string {
	if part.Unread != "" {
		return part.Unread + " " + part.Media.Media.URL
	}
	if _, note := mediaCapabilityFailure(info, *part.Media); note != "" {
		return note + " " + part.Media.Media.URL
	}
	return ""
}

// audioFormat maps MIME types to input_audio format names.
func audioFormat(mime string) string {
	switch strings.TrimPrefix(mime, "audio/") {
	case "mpeg", "mp3":
		return "mp3"
	}
	return "wav"
}

func (completionsProtocol) decode(raw jsontext.Value) (Response, error) {
	var wire struct {
		ID      string         `json:"id"`
		Model   string         `json:"model"`
		Usage   jsontext.Value `json:"usage"`
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Content          *string          `json:"content"`
				Refusal          string           `json:"refusal"`
				ReasoningContent string           `json:"reasoning_content"`
				Reasoning        string           `json:"reasoning"`
				ReasoningDetails []jsontext.Value `json:"reasoning_details"`
				ToolCalls        []struct {
					ID     string `json:"id"`
					Type   string `json:"type"`
					Custom *struct {
						Name  string  `json:"name"`
						Input *string `json:"input"`
					} `json:"custom"`
					Function struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil || len(wire.Choices) == 0 {
		return Response{}, ErrResponse.New("Invalid model response")
	}
	choice := wire.Choices[0]
	acc := completionsAccumulator{reasoning: cmp.Or(choice.Message.ReasoningContent, choice.Message.Reasoning), details: choice.Message.ReasoningDetails, finish: choice.FinishReason, reasoningBlock: -1, textBlock: -1, reasoningEvent: -1, textEvent: -1}
	if choice.Message.Content != nil {
		acc.text.WriteString(*choice.Message.Content)
	}
	acc.text.WriteString(choice.Message.Refusal)
	for i, call := range choice.Message.ToolCalls {
		acc.calls = append(acc.calls, &completionsCall{index: i, id: call.ID, name: call.Function.Name})
		acc.calls[i].arguments.WriteString(call.Function.Arguments)
		acc.calls[i].kind = call.Type
		if call.Type == ToolCustom && call.Custom != nil {
			acc.calls[i].name = call.Custom.Name
			if call.Custom.Input != nil {
				acc.calls[i].input.WriteString(*call.Custom.Input)
				acc.calls[i].hasInput = true
			}
		}
	}
	r, err := acc.response(wire.ID, wire.Model, wire.Usage, true)
	if err == nil && r.Status != "completed" {
		err = terminalError(acc.finish)
	}
	return r, err
}

// completionsCall accumulates a streaming tool call.
type completionsCall struct {
	index     int
	id, name  string
	arguments strings.Builder
	kind      string
	input     strings.Builder
	hasInput  bool
	// block is the index in final Parts; event is the projected block index; -1 means not yet seen.
	block, event int
}

// completionsBlock records first appearance order; final Parts follow this order.
type completionsBlock struct {
	kind string
	call *completionsCall
}

// completionsAccumulator assembles reasoning, text, and tool calls in output order.
type completionsAccumulator struct {
	text      strings.Builder
	reasoning string
	details   []jsontext.Value
	calls     []*completionsCall
	parts     []completionsBlock
	// events counts assigned projected block indexes; only event blocks with deltas receive an index.
	events int
	// reasoningBlock/textBlock are Parts indexes; reasoningEvent/textEvent are projected block indexes. -1 means not yet seen.
	reasoningBlock, textBlock int
	reasoningEvent, textEvent int
	finish                    string
}

// part appends a final output block and returns its Parts index.
func (a *completionsAccumulator) part(kind string, call *completionsCall) int {
	a.parts = append(a.parts, completionsBlock{kind: kind, call: call})
	return len(a.parts) - 1
}

// event allocates the next projected block index; skipped blocks receive no index.
func (a *completionsAccumulator) event() int {
	index := a.events
	a.events++
	return index
}

func (a *completionsAccumulator) call(index int) *completionsCall {
	for _, c := range a.calls {
		if c.index == index {
			return c
		}
	}
	c := &completionsCall{index: index, block: -1, event: -1}
	a.calls = append(a.calls, c)
	return c
}

// response assembles the result; when complete is false, incomplete calls retain raw text but cannot execute.
// Without stream order, parts appear as reasoning, text, then calls in index order.
func (a *completionsAccumulator) response(id, model string, usage jsontext.Value, complete bool) (Response, error) {
	r := Response{ID: id, Model: model, Status: completionsStatus(a.finish), Usage: completionsUsage(usage), Message: Message{Role: RoleAssistant, Parts: []Part{}}}
	if !complete {
		r.Status = "interrupted"
	}
	r.Metadata = metadataOf(map[string]any{"id": id, "model": model, "finish_reason": a.finish, "usage": usage})
	r.Text = a.text.String()
	if len(a.parts) == 0 {
		if a.reasoning != "" || len(a.details) > 0 {
			a.parts = append(a.parts, completionsBlock{kind: PartReasoning})
		}
		if a.text.Len() > 0 {
			a.parts = append(a.parts, completionsBlock{kind: PartText})
		}
		slices.SortFunc(a.calls, func(x, y *completionsCall) int { return x.index - y.index })
		for _, c := range a.calls {
			a.parts = append(a.parts, completionsBlock{kind: PartToolCall, call: c})
		}
	}
	for _, block := range a.parts {
		switch block.kind {
		case PartReasoning:
			var native jsontext.Value
			if len(a.details) > 0 {
				native, _ = json.Marshal(a.details)
			}
			r.Message.Parts = append(r.Message.Parts, Part{Type: PartReasoning, Text: a.reasoning, Native: native})
		case PartText:
			r.Message.Parts = append(r.Message.Parts, Part{Type: PartText, Text: r.Text})
		case PartToolCall:
			c := block.call
			args, ok := toolArguments(c.arguments.String())
			native, _ := json.Marshal(map[string]string{"id": c.id, "name": c.name, "arguments": c.arguments.String()})
			part := Part{Type: PartToolCall, Native: native}
			if c.kind == ToolCustom {
				native, _ = json.Marshal(map[string]any{"id": c.id, "type": "custom", "custom": map[string]string{"name": c.name, "input": c.input.String()}})
				part.Native = native
				if complete && c.id != "" && c.name != "" && c.hasInput {
					call := ToolCall{ID: c.id, Name: c.name, Kind: ToolCustom, Input: c.input.String(), Transport: ProtocolCompletions}
					part.ToolCall = &call
					r.ToolCalls = append(r.ToolCalls, call)
				} else if complete {
					return r, ErrResponse.New("Model returned incomplete custom input")
				}
			} else if (c.kind == "" || c.kind == ToolFunction) && c.id != "" && c.name != "" && ok {
				call := ToolCall{ID: c.id, Name: c.name, Arguments: args}
				part.ToolCall = &call
				if complete {
					r.ToolCalls = append(r.ToolCalls, call)
				}
			} else if complete {
				return r, ErrResponse.New("Model returned incomplete tool arguments")
			}
			r.Message.Parts = append(r.Message.Parts, part)
		}
	}
	return r, nil
}

// completionsStatus maps finish reasons to unified statuses.
func completionsStatus(reason string) string {
	switch reason {
	case "stop", "tool_calls", "function_call":
		return "completed"
	case "length":
		return "incomplete"
	case "":
		return "interrupted"
	}
	return "failed"
}

// completionsUsage normalizes usage; prompt_tokens already includes cache hits.
func completionsUsage(raw jsontext.Value) *Usage {
	if len(raw) == 0 || raw.Kind() != '{' {
		return nil
	}
	var u struct {
		Prompt     int64 `json:"prompt_tokens"`
		Completion int64 `json:"completion_tokens"`
		Total      int64 `json:"total_tokens"`
		Prompts    struct {
			Cached int64 `json:"cached_tokens"`
		} `json:"prompt_tokens_details"`
		Completions struct {
			Reasoning int64 `json:"reasoning_tokens"`
		} `json:"completion_tokens_details"`
		CacheHit int64 `json:"prompt_cache_hit_tokens"`
	}
	if json.Unmarshal(raw, &u) != nil {
		return nil
	}
	return &Usage{Input: u.Prompt, Output: u.Completion, CacheRead: cmp.Or(u.Prompts.Cached, u.CacheHit), Reasoning: u.Completions.Reasoning, Total: cmp.Or(u.Total, u.Prompt+u.Completion)}
}

func (completionsProtocol) stream(reader io.Reader, emit func(Event) error) (Response, error) {
	return readCompletionsStream(reader, emit)
}

// readCompletionsStream keeps signed reasoning for replay even when it emits no readable delta.
// Providers may close without [DONE] if they have already sent a finish reason.
func readCompletionsStream(reader io.Reader, emit func(Event) error) (Response, error) {
	acc := completionsAccumulator{reasoningBlock: -1, textBlock: -1, reasoningEvent: -1, textEvent: -1}
	var reasoning strings.Builder
	var id, model string
	var usage jsontext.Value
	done := false
	err := readSSE(reader, func(e sseEvent) (bool, error) {
		if bytes.Equal(bytes.TrimSpace(e.data), []byte("[DONE]")) {
			done = acc.finish != ""
			return true, nil
		}
		var chunk struct {
			ID      string         `json:"id"`
			Model   string         `json:"model"`
			Usage   jsontext.Value `json:"usage"`
			Error   jsontext.Value `json:"error"`
			Choices []struct {
				FinishReason string `json:"finish_reason"`
				Delta        struct {
					Content          string           `json:"content"`
					Refusal          string           `json:"refusal"`
					ReasoningContent string           `json:"reasoning_content"`
					Reasoning        string           `json:"reasoning"`
					ReasoningDetails []jsontext.Value `json:"reasoning_details"`
					ToolCalls        []struct {
						Index  int    `json:"index"`
						ID     string `json:"id"`
						Type   string `json:"type"`
						Custom *struct {
							Name  string  `json:"name"`
							Input *string `json:"input"`
						} `json:"custom"`
						Function struct {
							Name      string `json:"name"`
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"delta"`
			} `json:"choices"`
		}
		if err := json.Unmarshal(e.data, &chunk); err != nil {
			return false, ErrResponse.New("Invalid model stream event")
		}
		if len(chunk.Error) > 0 && string(chunk.Error) != "null" {
			return false, providerError(e.data)
		}
		id, model = cmp.Or(id, chunk.ID), cmp.Or(model, chunk.Model)
		if len(chunk.Usage) > 0 && string(chunk.Usage) != "null" {
			usage = chunk.Usage
		}
		for _, choice := range chunk.Choices {
			if choice.FinishReason != "" {
				acc.finish = choice.FinishReason
			}
			if delta := cmp.Or(choice.Delta.ReasoningContent, choice.Delta.Reasoning); delta != "" {
				reasoning.WriteString(delta)
				if acc.reasoningBlock < 0 {
					acc.reasoningBlock = acc.part(PartReasoning, nil)
				}
				if acc.reasoningEvent < 0 {
					acc.reasoningEvent = acc.event()
				}
				if emit != nil {
					if err := emit(Event{Type: EventReasoningDelta, Index: acc.reasoningEvent, Kind: PartReasoning, Delta: delta}); err != nil {
						return false, err
					}
				}
			}
			if len(choice.Delta.ReasoningDetails) > 0 && acc.reasoningBlock < 0 {
				acc.reasoningBlock = acc.part(PartReasoning, nil)
			}
			acc.details = append(acc.details, choice.Delta.ReasoningDetails...)
			for _, call := range choice.Delta.ToolCalls {
				c := acc.call(call.Index)
				c.id, c.name = cmp.Or(c.id, call.ID), cmp.Or(c.name, call.Function.Name)
				c.arguments.WriteString(call.Function.Arguments)
				c.kind = cmp.Or(c.kind, call.Type)
				if call.Custom != nil {
					c.name = cmp.Or(c.name, call.Custom.Name)
					if call.Custom.Input != nil {
						c.input.WriteString(*call.Custom.Input)
						c.hasInput = true
					}
				}
				if c.block < 0 {
					c.block = acc.part(PartToolCall, c)
					c.event = acc.event()
					if emit != nil {
						if err := emit(Event{Type: EventToolCall, Index: c.event, Kind: PartToolCall}); err != nil {
							return false, err
						}
					}
				}
			}
			delta := choice.Delta.Content + choice.Delta.Refusal
			if delta != "" {
				acc.text.WriteString(delta)
				if acc.textBlock < 0 {
					acc.textBlock = acc.part(PartText, nil)
					acc.textEvent = acc.event()
				}
				if emit != nil {
					if err := emit(Event{Type: EventTextDelta, Index: acc.textEvent, Kind: PartText, Delta: delta}); err != nil {
						return false, err
					}
				}
			}
		}
		return false, nil
	})
	acc.reasoning = reasoning.String()
	if errors.Is(err, errStreamEnd) && acc.finish != "" {
		err, done = nil, true
	}
	if err != nil && !done {
		r, _ := acc.response(id, model, usage, false)
		return r, err
	}
	r, buildErr := acc.response(id, model, usage, true)
	if buildErr != nil {
		return r, buildErr
	}
	if !done {
		r.Status = "interrupted"
		return r, ErrTransient.New("Model stream ended without a terminal response")
	}
	if r.Status != "completed" {
		return r, terminalError(acc.finish)
	}
	return r, nil
}
