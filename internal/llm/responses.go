package llm

import (
	"bytes"
	"cmp"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/vibeidle/morning/pkg/errors"
)

// responsesProtocol implements the OpenAI Responses wire protocol; Compat expresses differences in compatible implementations such as Ark.
type responsesProtocol struct{}

func (responsesProtocol) conversation() string { return "input" }
func (responsesProtocol) path(Request) string  { return "/responses" }
func (responsesProtocol) headers(h http.Header, key string) {
	if key != "" {
		h.Set("Authorization", "Bearer "+key)
	}
}

// body maps Ark's reasoning level to thinking.type and reasoning.effort. Prompt schema mode requests plain text explicitly and leaves validation to the Agent.
func (responsesProtocol) body(r Request, choice toolChoice, budget bool) (map[string]any, error) {
	input, err := responsesInput(r, budget)
	if err != nil {
		return nil, err
	}
	body := map[string]any{
		"model": r.Model.ForwardID, "input": input, "instructions": r.Instructions,
		"store": false, "stream": r.Model.Info.Streaming,
		"include": []string{"reasoning.encrypted_content"},
	}
	if r.CacheKey != "" && !r.Model.Compat.DisablePromptCacheKey && r.Model.Compat.ThinkingFormat != "thinking-type" {
		body["prompt_cache_key"] = r.CacheKey
	}
	for name, value := range parameterMap(r.Model) {
		body[name] = value
	}
	if r.MaxOutputTokens > 0 {
		body["max_output_tokens"] = r.MaxOutputTokens
	}
	switch level := r.Model.Reasoning; {
	case level == "":
	case r.Model.Compat.ThinkingFormat == "thinking-type":
		if level == "off" {
			body["thinking"] = map[string]string{"type": "disabled"}
		} else {
			body["thinking"] = map[string]string{"type": "enabled"}
			body["reasoning"] = map[string]string{"effort": level}
		}
	default:
		effort := level
		if effort == "off" {
			effort = "none"
		}
		body["reasoning"] = map[string]string{"effort": effort}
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
				format, err := customFormat(t.Format, false)
				if err != nil {
					return nil, err
				}
				tools = append(tools, map[string]any{"type": "custom", "name": t.Name, "description": t.Description, "format": format})
				continue
			}
			if !validName(t.Name) || !t.Parameters.IsValid() {
				return nil, errors.ErrInvalidArgument.New("Invalid model tool definition")
			}
			parameters, strict := t.Parameters, false
			if isSchemaTool(r, t) {
				parameters, strict = strictOutput(r)
			}
			tools = append(tools, map[string]any{"type": "function", "name": t.Name, "description": t.Description, "parameters": parameters, "strict": strict})
		}
		body["tools"] = tools
	}
	if choice.none {
		body["tool_choice"] = "none"
	} else if choice.name != "" {
		body["tool_choice"] = map[string]string{"type": "function", "name": choice.name}
	}
	if len(r.OutputSchema) > 0 && r.Model.SchemaMode != "tool" {
		if !r.OutputSchema.IsValid() {
			return nil, errors.ErrInvalidArgument.New("Invalid output schema")
		}
		text := map[string]any{}
		if parameter, ok := body["text"].(jsontext.Value); ok {
			if err := json.Unmarshal(parameter, &text); err != nil || text == nil {
				return nil, errors.ErrInvalidArgument.New("Model text parameter must be an object")
			}
		}
		switch r.Model.SchemaMode {
		case "", "native":
			schema, strict := strictOutput(r)
			text["format"] = map[string]any{"type": "json_schema", "name": "result", "schema": schema, "strict": strict}
		case "prompt":
			text["format"] = map[string]any{"type": "text"}
		default:
			return nil, errors.ErrInvalidArgument.New("Model schemaMode must be native or prompt")
		}
		body["text"] = text
	}
	return body, nil
}

// responsesInput encodes conversations; same-model items replay unchanged, preserving signatures, encrypted reasoning, and item order.
// Cross-model replay omits reasoning. Media must be prepared before sending because stable references are internal addresses.
func responsesInput(r Request, budget bool) ([]any, error) {
	input := make([]any, 0, len(r.Messages))
	for _, m := range r.Messages {
		switch m.Role {
		case RoleUser:
			content, err := responsesContent(m.Parts, r.Model.Info, budget)
			if err != nil {
				return nil, err
			}
			input = append(input, map[string]any{"role": "user", "content": content})
		case RoleTool:
			output, err := responsesContent(m.Parts, r.Model.Info, budget)
			if err != nil {
				return nil, err
			}
			kind := "function_call_output"
			if m.ToolKind == ToolCustom {
				kind = "custom_tool_call_output"
			}
			input = append(input, map[string]any{"type": kind, "call_id": m.ToolCallID, "output": output})
		case RoleAssistant:
			same := sameOrigin(m, r.Model)
			var text strings.Builder
			flush := func() {
				if text.Len() > 0 {
					input = append(input, map[string]any{"role": "assistant", "content": text.String()})
					text.Reset()
				}
			}
			for _, part := range m.Parts {
				if same && len(part.Native) > 0 {
					flush()
					input = append(input, part.Native)
					continue
				}
				switch part.Type {
				case PartText:
					text.WriteString(part.Text)
				case PartToolCall:
					flush()
					if part.ToolCall == nil {
						return nil, errors.ErrInvalidArgument.New("Incomplete tool call cannot be replayed")
					}
					if part.ToolCall.Kind == ToolCustom {
						input = append(input, map[string]any{"type": "custom_tool_call", "call_id": part.ToolCall.ID, "name": part.ToolCall.Name, "input": part.ToolCall.Input})
					} else {
						input = append(input, map[string]any{"type": "function_call", "call_id": part.ToolCall.ID, "name": part.ToolCall.Name, "arguments": string(part.ToolCall.Arguments)})
					}
				}
			}
			flush()
		default:
			return nil, errors.ErrInvalidArgument.New("Unsupported message role")
		}
	}
	return input, nil
}

// responsesContent encodes user or tool result content; a single text block uses string form.
func responsesContent(parts []Part, info ModelInfo, budget bool) (any, error) {
	if len(parts) == 1 && parts[0].Type == PartText {
		return parts[0].Text, nil
	}
	blocks := make([]any, 0, len(parts))
	for _, part := range parts {
		switch part.Type {
		case PartText:
			blocks = append(blocks, map[string]string{"type": "input_text", "text": part.Text})
		case PartMedia:
			if part.Media == nil {
				return nil, errors.ErrInvalidArgument.New("Media part requires a media reference")
			}
			block, err := responsesMedia(part, info, budget)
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

// responsesMedia encodes a media block; unresolved references retain stable addresses, while budgets retain only categories.
func responsesMedia(part Part, info ModelInfo, budget bool) (any, error) {
	ref := *part.Media
	if note := unreadText(part, info); note != "" {
		return map[string]string{"type": "input_text", "text": note}, nil
	}
	kind := info.mediaBlockType(ref)
	if budget {
		return map[string]string{"type": kind}, nil
	}
	data, err := mediaPayload(part)
	if err != nil {
		return nil, err
	}
	target := cmp.Or(data.URL, data.Data)
	typeName, field := mediaBlockField(ref.Media.Type, target)
	body := map[string]string{"type": typeName, field: target}
	if typeName == mediaKindFile && field == "file_data" {
		body["filename"] = ref.Media.Name
	}
	return body, nil
}

// decode keeps terminal and usage metadata for the call record. Request content echoed by Responses belongs in the request trace.
func (responsesProtocol) decode(raw jsontext.Value) (Response, error) {
	var wire struct {
		ID     string           `json:"id"`
		Model  string           `json:"model"`
		Status string           `json:"status"`
		Output []jsontext.Value `json:"output"`
		Usage  jsontext.Value   `json:"usage"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		return Response{}, ErrResponse.New("Invalid model response")
	}
	r := Response{ID: wire.ID, Model: wire.Model, Status: wire.Status, Usage: responsesUsage(wire.Usage), Message: Message{Role: RoleAssistant, Parts: []Part{}}}
	var metadata map[string]jsontext.Value
	if err := json.Unmarshal(raw, &metadata); err != nil {
		return r, ErrResponse.New("Invalid model response metadata")
	}
	kept := map[string]any{}
	for _, k := range []string{"id", "model", "status", "incomplete_details", "error", "usage", "service_tier"} {
		if v, ok := metadata[k]; ok {
			if k == "error" {
				if safe := sanitizeResponseErrorMetadata(v); len(safe) > 0 {
					kept[k] = safe
				}
				continue
			}
			kept[k] = v
		}
	}
	r.Metadata = metadataOf(kept)
	for _, item := range wire.Output {
		if err := appendItem(&r, item, true); err != nil {
			return r, err
		}
	}
	if r.Status != "completed" {
		outerReqID := extractJSONRequestID(raw)
		var details struct {
			Reason string `json:"reason"`
		}
		if len(metadata["incomplete_details"]) > 0 {
			_ = json.Unmarshal(metadata["incomplete_details"], &details)
		}
		if details.Reason != "" {
			return r, withErrorRequestID(terminalError(details.Reason), outerReqID)
		}
		if len(metadata["error"]) > 0 && string(metadata["error"]) != "null" {
			return r, withErrorRequestID(providerError(metadata["error"]), outerReqID)
		}
		return r, withErrorRequestID(ErrResponse.New("Model response did not complete"), outerReqID)
	}
	return r, nil
}

// responsesUsage normalizes Responses usage; input_tokens already includes cache hits.
func responsesUsage(raw jsontext.Value) *Usage {
	if len(raw) == 0 || raw.Kind() != '{' {
		return nil
	}
	var u struct {
		Input   int64 `json:"input_tokens"`
		Output  int64 `json:"output_tokens"`
		Total   int64 `json:"total_tokens"`
		Details struct {
			Cached int64 `json:"cached_tokens"`
		} `json:"input_tokens_details"`
		OutputDetails struct {
			Reasoning int64 `json:"reasoning_tokens"`
		} `json:"output_tokens_details"`
	}
	if json.Unmarshal(raw, &u) != nil {
		return nil
	}
	return &Usage{Input: u.Input, Output: u.Output, CacheRead: u.Details.Cached, Reasoning: u.OutputDetails.Reasoning, Total: cmp.Or(u.Total, u.Input+u.Output)}
}

// appendItem converts output items to content blocks while preserving raw items; incomplete calls are errors when complete is true.
func appendItem(r *Response, raw jsontext.Value, complete bool) error {
	var item struct {
		Type      string  `json:"type"`
		CallID    string  `json:"call_id"`
		Name      string  `json:"name"`
		Arguments string  `json:"arguments"`
		Input     *string `json:"input"`
		Content   []struct {
			Type    string `json:"type"`
			Text    string `json:"text"`
			Refusal string `json:"refusal"`
		} `json:"content"`
		Summary []struct {
			Text string `json:"text"`
		} `json:"summary"`
	}
	if err := json.Unmarshal(raw, &item); err != nil && complete {
		return ErrResponse.New("Invalid model output item")
	}
	part := Part{Type: PartReasoning, Native: bytes.Clone(raw)}
	switch item.Type {
	case "message":
		part.Type = PartText
		for _, content := range item.Content {
			if content.Type == "output_text" {
				part.Text += content.Text
			}
			if content.Type == "refusal" {
				part.Text += content.Refusal
			}
		}
		r.Text += part.Text
	case "custom_tool_call":
		part.Type = PartToolCall
		if complete && item.CallID != "" && item.Name != "" && item.Input != nil {
			call := ToolCall{ID: item.CallID, Name: item.Name, Kind: ToolCustom, Input: *item.Input, Transport: ProtocolResponses}
			part.ToolCall = &call
			r.ToolCalls = append(r.ToolCalls, call)
		} else if complete {
			return ErrResponse.New("Model returned incomplete custom input")
		}
	case "function_call":
		part.Type = PartToolCall
		args := jsontext.Value(item.Arguments)
		if item.CallID != "" && item.Name != "" && isObject(args) {
			call := ToolCall{ID: item.CallID, Name: item.Name, Arguments: args}
			part.ToolCall = &call
			if complete {
				r.ToolCalls = append(r.ToolCalls, call)
			}
		} else if complete {
			return ErrResponse.New("Model returned incomplete tool arguments")
		}
	case "reasoning":
		for _, s := range item.Summary {
			part.Text += s.Text
		}
	}
	r.Message.Parts = append(r.Message.Parts, part)
	return nil
}

func (responsesProtocol) stream(reader io.Reader, emit func(Event) error) (Response, error) {
	return readStream(reader, emit)
}

func readStream(reader io.Reader, emit func(Event) error) (r Response, err error) {
	r = Response{Status: "interrupted"}
	items := make(map[int]*streamItem)
	events := 0
	projected := map[int]int{}
	eventIndex := func(index int) int {
		if value, ok := projected[index]; ok {
			return value
		}
		projected[index] = events
		events++
		return projected[index]
	}
	var text strings.Builder
	defer func() {
		if r.Status != "interrupted" {
			return
		}
		r.Message = Message{Role: RoleAssistant, Parts: []Part{}}
		for _, index := range slices.Sorted(maps.Keys(items)) {
			item, encodeErr := items[index].value()
			if encodeErr != nil {
				err = errors.Join(err, encodeErr)
				item = items[index].raw
			}
			_ = appendItem(&r, item, false)
		}
		r.Text = text.String()
		if len(r.Message.Parts) == 0 && r.Text != "" {
			item, encodeErr := json.Marshal(map[string]any{"type": "message", "role": "assistant", "status": "incomplete", "content": []any{map[string]any{"type": "output_text", "text": r.Text}}})
			if encodeErr != nil {
				err = errors.Join(err, encodeErr)
			} else {
				r.Message.Parts = append(r.Message.Parts, Part{Type: PartText, Text: r.Text, Native: item})
			}
		}
	}()
	err = readSSE(reader, func(e sseEvent) (bool, error) {
		var event struct {
			Type         string         `json:"type"`
			Delta        string         `json:"delta"`
			OutputIndex  int            `json:"output_index"`
			ContentIndex int            `json:"content_index"`
			Item         jsontext.Value `json:"item"`
			Response     jsontext.Value `json:"response"`
		}
		if err := json.Unmarshal(e.data, &event); err != nil {
			return false, ErrResponse.New("Invalid model stream event")
		}
		kind := cmp.Or(event.Type, e.name)
		switch kind {
		case "response.output_item.added":
			items[event.OutputIndex] = &streamItem{raw: bytes.Clone(event.Item)}
			var item struct {
				Type string `json:"type"`
			}
			_ = json.Unmarshal(event.Item, &item)
			if (item.Type == "function_call" || item.Type == "custom_tool_call") && emit != nil {
				return false, emit(Event{Type: EventToolCall, Index: eventIndex(event.OutputIndex), Kind: PartToolCall})
			}
		case "response.output_item.done":
			items[event.OutputIndex] = &streamItem{raw: bytes.Clone(event.Item)}
		case "response.output_text.delta", "response.refusal.delta":
			text.WriteString(event.Delta)
			if item, ok := items[event.OutputIndex]; ok {
				if err := item.append(kind, event.ContentIndex, event.Delta); err != nil {
					return false, err
				}
			}
			if emit != nil && event.Delta != "" {
				return false, emit(Event{Type: EventTextDelta, Index: eventIndex(event.OutputIndex), Kind: PartText, Delta: event.Delta})
			}
		case "response.reasoning_summary_text.delta":
			if emit != nil && event.Delta != "" {
				return false, emit(Event{Type: EventReasoningDelta, Index: eventIndex(event.OutputIndex), Kind: PartReasoning, Delta: event.Delta})
			}
		case "response.function_call_arguments.delta", "response.custom_tool_call_input.delta":
			if item, ok := items[event.OutputIndex]; ok {
				if err := item.append(kind, 0, event.Delta); err != nil {
					return false, err
				}
			}
		case "response.completed", "response.incomplete", "response.failed":
			final, decodeErr := responsesProtocol{}.decode(event.Response)
			if final.ID != "" {
				r = final
			}
			if decodeErr != nil {
				decodeErr = withErrorRequestID(decodeErr, extractJSONRequestID(jsontext.Value(e.data)))
			}
			return true, decodeErr
		case "error":
			return false, providerError(e.data)
		}
		return false, nil
	})
	return r, err
}

// streamItem accumulates deltas without re-encoding an ever-growing message.
// The provider's done item replaces it; interrupted output is encoded once.
type streamItem struct {
	raw      jsontext.Value
	object   map[string]jsontext.Value
	contents []map[string]jsontext.Value
	fields   map[streamField]*strings.Builder
}

type streamField struct {
	index int
	name  string
}

func (s *streamItem) append(kind string, index int, delta string) error {
	if s.object == nil {
		if err := json.Unmarshal(s.raw, &s.object); err != nil || s.object == nil {
			return ErrResponse.New("Invalid partial model output")
		}
	}
	key := streamField{index: -1, name: "arguments"}
	target := s.object
	if kind == "response.custom_tool_call_input.delta" {
		key.name = "input"
	}
	if kind != "response.function_call_arguments.delta" && kind != "response.custom_tool_call_input.delta" {
		if s.contents == nil && len(s.object["content"]) > 0 {
			if err := json.Unmarshal(s.object["content"], &s.contents); err != nil {
				return ErrResponse.New("Invalid partial message content")
			}
		}
		if index < 0 || index > len(s.contents) {
			return ErrResponse.New("Out-of-order model content index")
		}
		if index == len(s.contents) {
			s.contents = append(s.contents, make(map[string]jsontext.Value))
		}
		target = s.contents[index]
		if target == nil {
			return ErrResponse.New("Invalid partial message content")
		}
		key = streamField{index: index, name: "text"}
		contentType := jsontext.Value(`"output_text"`)
		if kind == "response.refusal.delta" {
			key.name = "refusal"
			contentType = jsontext.Value(`"refusal"`)
		}
		target["type"] = contentType
	}
	if s.fields == nil {
		s.fields = make(map[streamField]*strings.Builder)
	}
	buffer := s.fields[key]
	if buffer == nil {
		var initial string
		if len(target[key.name]) > 0 {
			if err := json.Unmarshal(target[key.name], &initial); err != nil {
				return ErrResponse.New("Invalid partial model text or tool arguments")
			}
		}
		buffer = new(strings.Builder)
		buffer.WriteString(initial)
		s.fields[key] = buffer
	}
	buffer.WriteString(delta)
	return nil
}

func (s *streamItem) value() (jsontext.Value, error) {
	if len(s.fields) == 0 {
		return s.raw, nil
	}
	for key, buffer := range s.fields {
		encoded, err := json.Marshal(buffer.String())
		if err != nil {
			return nil, err
		}
		if key.index < 0 {
			s.object[key.name] = encoded
		} else {
			s.contents[key.index][key.name] = encoded
		}
	}
	if s.contents != nil {
		encoded, err := json.Marshal(s.contents)
		if err != nil {
			return nil, err
		}
		s.object["content"] = encoded
	}
	return json.Marshal(s.object)
}
