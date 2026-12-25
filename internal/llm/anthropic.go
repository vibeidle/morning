package llm

import (
	"cmp"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// anthropicProtocol implements Anthropic Messages; signed reasoning is replayed only to the same model.
type anthropicProtocol struct{}

// anthropicDefaultMaxTokens is the output limit when model data is missing; Messages requires explicit max_tokens.
const anthropicDefaultMaxTokens = 8192

// maxAnthropicCacheBreakpoints is Anthropic's hard limit on cache_control breakpoints per request.
const maxAnthropicCacheBreakpoints = 4

func ephemeralCacheControl() map[string]string {
	return map[string]string{"type": "ephemeral"}
}

// anthropicFastBeta is the beta header token required by Anthropic's fast speed mode.
const anthropicFastBeta = "fast-mode-2026-02-01"

func (anthropicProtocol) conversation() string { return "messages" }
func (anthropicProtocol) path(Request) string  { return "/messages" }
func (anthropicProtocol) headers(h http.Header, key string) {
	h.Set("anthropic-version", "2023-06-01")
	if key != "" {
		h.Set("x-api-key", key)
	}
}

func (anthropicProtocol) applyRequestHeaders(h http.Header, r Request) {
	if !r.Model.Fast {
		return
	}
	if _, hasExplicit := parameterMap(r.Model)["speed"]; hasExplicit {
		return
	}
	appendAnthropicBeta(h, anthropicFastBeta)
}

func appendAnthropicBeta(h http.Header, beta string) {
	var tokens []string
	for _, raw := range h.Values("anthropic-beta") {
		for part := range strings.SplitSeq(raw, ",") {
			token := strings.TrimSpace(part)
			if token != "" && !slices.Contains(tokens, token) {
				tokens = append(tokens, token)
			}
		}
	}
	if !slices.Contains(tokens, beta) {
		tokens = append(tokens, beta)
	}
	h.Set("anthropic-beta", strings.Join(tokens, ","))
}

// body reserves at least 1024 output tokens for the final answer when mapping a reasoning level to a thinking budget.
func (anthropicProtocol) body(r Request, choice toolChoice, budget bool) (map[string]any, error) {
	turns, existingBreakpoints, err := anthropicTurns(r, budget)
	if err != nil {
		return nil, err
	}
	breakpointsRemaining := max(0, maxAnthropicCacheBreakpoints-existingBreakpoints)
	maxTokens := r.Model.OutputLimit()
	if r.MaxOutputTokens > 0 && (maxTokens <= 0 || r.MaxOutputTokens < maxTokens) {
		maxTokens = r.MaxOutputTokens
	}
	body := map[string]any{"model": r.Model.ForwardID, "max_tokens": maxTokens, "stream": r.Model.Info.Streaming}
	if r.Instructions != "" {
		sysBlock := map[string]any{"type": "text", "text": r.Instructions}
		if strings.TrimSpace(r.Instructions) != "" && breakpointsRemaining > 0 {
			sysBlock["cache_control"] = ephemeralCacheControl()
			breakpointsRemaining--
		}
		body["system"] = []any{sysBlock}
	}
	for name, value := range parameterMap(r.Model) {
		body[name] = value
	}
	if r.MaxOutputTokens > 0 {
		body["max_tokens"] = maxTokens
	}
	if _, hasExplicitThinking := body["thinking"]; !hasExplicitThinking && r.Model.Reasoning != "" && r.Model.Reasoning != "off" {
		if claudeUsesAdaptiveThinking(r.Model.ForwardID) {
			if effort := anthropicAdaptiveEffort(r.Model.ForwardID, r.Model.Reasoning); effort != "" {
				body["thinking"] = map[string]any{"type": "adaptive", "display": "summarized"}
				setAnthropicOutputEffort(body, effort)
			}
		} else if budget := reasoningBudget(r.Model.Reasoning, maxTokens); budget > 0 {
			budget = min(budget, maxTokens-1024)
			if budget < 1024 {
				if r.MaxOutputTokens <= 0 {
					return nil, errors.ErrInvalidArgument.New("Model maxOutputTokens is too small for reasoning")
				}
			} else {
				body["thinking"] = map[string]any{"type": "enabled", "budget_tokens": budget}
			}
		}
	}
	if r.Model.Fast {
		if _, hasExplicit := body["speed"]; !hasExplicit {
			body["speed"] = "fast"
		}
	}
	if len(r.Tools) > 0 {
		tools := make([]map[string]any, 0, len(r.Tools))
		for _, t := range r.Tools {
			if !validName(t.Name) || !t.Parameters.IsValid() {
				return nil, errors.ErrInvalidArgument.New("Invalid model tool definition")
			}
			tools = append(tools, map[string]any{"name": t.Name, "description": t.Description, "input_schema": t.Parameters})
		}
		if breakpointsRemaining > 0 {
			tools[len(tools)-1]["cache_control"] = ephemeralCacheControl()
			breakpointsRemaining--
		}
		body["tools"] = tools
		if choice.none {
			body["tool_choice"] = map[string]string{"type": "none"}
		} else if choice.name != "" {
			body["tool_choice"] = map[string]string{"type": "tool", "name": choice.name}
		}
	}
	applyAnthropicMessageCacheBreakpoints(turns, breakpointsRemaining)
	messages := make([]any, len(turns))
	for i, t := range turns {
		messages[i] = map[string]any{"role": t.role, "content": t.blocks}
	}
	body["messages"] = messages
	return body, nil
}

// claudeVersion extracts the major/minor version of a Claude model ID across direct, dated, Bedrock, and slash-prefixed forms.
var claudeVersion = regexp.MustCompile(`(?:^|[^a-z0-9])(?:claude-)?(?:opus|sonnet|haiku|fable|mythos)-(\d{1,2})(?:[-.](\d{1,2}))?(?:[^0-9]|$)|claude-(\d+)(?:[-.](\d))?-(?:opus|sonnet|haiku)`)

// claudeVersionOf parses a Claude model's major and minor version; ok is false for unrecognized IDs.
func claudeVersionOf(modelID string) (major, minor int, ok bool) {
	m := claudeVersion.FindStringSubmatch(strings.ToLower(modelID))
	if m == nil {
		return 0, 0, false
	}
	v := m[1:3]
	if m[3] != "" {
		v = m[3:5]
	}
	major, _ = strconv.Atoi(v[0])
	minor, _ = strconv.Atoi(v[1])
	return major, minor, true
}

// claudeUsesAdaptiveThinking reports whether the Claude model requires adaptive thinking (Claude 4.6 and later).
func claudeUsesAdaptiveThinking(modelID string) bool {
	major, minor, ok := claudeVersionOf(modelID)
	return ok && (major > 4 || major == 4 && minor >= 6)
}

// claudeNoXhigh reports whether an adaptive Claude model lacks xhigh effort (Claude 4.6), which maps to max.
func claudeNoXhigh(modelID string) bool {
	major, minor, ok := claudeVersionOf(modelID)
	return ok && major == 4 && minor == 6
}

// anthropicAdaptiveEffort maps a unified reasoning level to Anthropic's output_config.effort value.
func anthropicAdaptiveEffort(modelID, level string) string {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "minimal", "low":
		return "low"
	case "medium":
		return "medium"
	case "high":
		return "high"
	case "xhigh":
		if claudeNoXhigh(modelID) {
			return "max"
		}
		return "xhigh"
	case "max":
		return "max"
	}
	return ""
}

// setAnthropicOutputEffort sets output_config.effort on body while preserving any existing output_config keys.
func setAnthropicOutputEffort(body map[string]any, effort string) {
	var oc map[string]any
	switch existing := body["output_config"].(type) {
	case map[string]any:
		oc = maps.Clone(existing)
	case jsontext.Value:
		var parsed map[string]any
		if json.Unmarshal(existing, &parsed) == nil && parsed != nil {
			oc = parsed
		}
	}
	if oc == nil {
		oc = map[string]any{}
	}
	oc["effort"] = effort
	body["output_config"] = oc
}

// anthropicToolID is a call identity accepted by Messages; identities from other protocols are normalized as needed.
var anthropicToolID = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

func anthropicID(id string) string {
	if anthropicToolID.MatchString(id) {
		return id
	}
	var b strings.Builder
	for _, r := range id {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	out := b.String()
	if len(out) > 64 {
		out = out[len(out)-64:]
	}
	if out == "" {
		out = "call"
	}
	return out
}

type anthropicTurn struct {
	role   string
	blocks []any
}

// applyAnthropicMessageCacheBreakpoints places ephemeral cache breakpoints on up to two trailing
// user/tool-result turns without exceeding maxBreakpoints, skipping thinking and empty blocks.
func applyAnthropicMessageCacheBreakpoints(turns []anthropicTurn, maxBreakpoints int) {
	limit := min(maxBreakpoints, 2)
	for i := len(turns) - 1; i >= 0 && limit > 0; i-- {
		if turns[i].role != "user" {
			continue
		}
		for j := len(turns[i].blocks) - 1; j >= 0; j-- {
			if updated, ok := attachAnthropicCacheControl(turns[i].blocks[j]); ok {
				turns[i].blocks[j] = updated
				limit--
				break
			}
		}
	}
}

func attachAnthropicCacheControl(block any) (any, bool) {
	switch b := block.(type) {
	case map[string]string:
		if !anthropicBlockCacheable(b["type"], b["text"]) {
			return block, false
		}
		out := make(map[string]any, len(b)+1)
		for k, v := range b {
			out[k] = v
		}
		out["cache_control"] = ephemeralCacheControl()
		return out, true
	case map[string]any:
		kind, _ := b["type"].(string)
		text, _ := b["text"].(string)
		if !anthropicBlockCacheable(kind, text) {
			return block, false
		}
		out := maps.Clone(b)
		out["cache_control"] = ephemeralCacheControl()
		return out, true
	default:
		return block, false
	}
}

func anthropicBlockCacheable(kind, text string) bool {
	switch kind {
	case "thinking", "redacted_thinking", "":
		return false
	case "text":
		return strings.TrimSpace(text) != ""
	case "tool_result", "image", "document", "tool_use":
		return true
	default:
		return false
	}
}

// anthropicNativeBlock prepares a same-origin native assistant block for replay without mutating raw.
// Stale top-level cache_control markers on non-signed blocks are stripped on a clone so they do not
// consume the 4-breakpoint budget; signed thinking blocks are returned byte-for-byte intact and
// any pre-existing top-level cache_control on them is counted against the remaining budget.
func anthropicNativeBlock(raw jsontext.Value) (any, int) {
	var obj map[string]jsontext.Value
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return raw, 0
	}
	if _, hasCC := obj["cache_control"]; !hasCC {
		return raw, 0
	}
	var kind string
	_ = json.Unmarshal(obj["type"], &kind)
	if kind == "thinking" || kind == "redacted_thinking" {
		return raw, 1
	}
	delete(obj, "cache_control")
	cleaned, err := json.Marshal(obj)
	if err != nil {
		return raw, 1
	}
	return jsontext.Value(cleaned), 0
}

// anthropicTurns alternates roles. Tool results must immediately follow their calls, before other user content.
// Opaque blocks such as redacted thinking can be replayed only to their originating model.
func anthropicTurns(r Request, budget bool) ([]anthropicTurn, int, error) {
	var turns []anthropicTurn
	existingBreakpoints := 0
	add := func(role string, blocks []any, front bool) {
		if len(blocks) == 0 {
			return
		}
		if n := len(turns); n > 0 && turns[n-1].role == role {
			if front {
				turns[n-1].blocks = append(blocks, turns[n-1].blocks...)
			} else {
				turns[n-1].blocks = append(turns[n-1].blocks, blocks...)
			}
			return
		}
		turns = append(turns, anthropicTurn{role: role, blocks: blocks})
	}
	for _, m := range r.Messages {
		switch m.Role {
		case RoleUser:
			blocks, err := anthropicContent(m.Parts, r.Model.Info, budget)
			if err != nil {
				return nil, 0, err
			}
			add("user", blocks, false)
		case RoleTool:
			content, err := anthropicContent(m.Parts, r.Model.Info, budget)
			if err != nil {
				return nil, 0, err
			}
			result := map[string]any{"type": "tool_result", "tool_use_id": anthropicID(m.ToolCallID), "content": content}
			if m.IsError {
				result["is_error"] = true
			}
			n := len(turns)
			if n > 0 && turns[n-1].role == "user" {
				i := slices.IndexFunc(turns[n-1].blocks, func(b any) bool {
					v, ok := b.(map[string]any)
					return !ok || v["type"] != "tool_result"
				})
				if i < 0 {
					i = len(turns[n-1].blocks)
				}
				turns[n-1].blocks = slices.Insert(turns[n-1].blocks, i, any(result))
			} else {
				add("user", []any{result}, true)
			}
		case RoleAssistant:
			same := sameOrigin(m, r.Model)
			blocks := []any{}
			for _, p := range m.Parts {
				if same && len(p.Native) > 0 {
					blk, used := anthropicNativeBlock(p.Native)
					existingBreakpoints += used
					blocks = append(blocks, blk)
					continue
				}
				switch p.Type {
				case PartText:
					if p.Text != "" {
						blocks = append(blocks, map[string]string{"type": "text", "text": p.Text})
					}
				case PartToolCall:
					if p.ToolCall == nil {
						return nil, 0, errors.ErrInvalidArgument.New("Incomplete tool call cannot be replayed")
					}
					blocks = append(blocks, map[string]any{"type": "tool_use", "id": anthropicID(p.ToolCall.ID), "name": p.ToolCall.Name, "input": p.ToolCall.Arguments})
				}
			}
			add("assistant", blocks, false)
		default:
			return nil, 0, errors.ErrInvalidArgument.New("Unsupported message role")
		}
	}
	if len(turns) > 0 && turns[0].role != "user" {
		turns = append([]anthropicTurn{{role: "user", blocks: []any{map[string]string{"type": "text", "text": "Continue."}}}}, turns...)
	}
	return turns, existingBreakpoints, nil
}

// anthropicContent encodes user or tool result content blocks.
func anthropicContent(parts []Part, info ModelInfo, budget bool) ([]any, error) {
	blocks := make([]any, 0, len(parts))
	for _, part := range parts {
		switch part.Type {
		case PartText:
			if part.Text != "" {
				blocks = append(blocks, map[string]string{"type": "text", "text": part.Text})
			}
		case PartMedia:
			block, err := anthropicMedia(part, info, budget)
			if err != nil {
				return nil, err
			}
			blocks = append(blocks, block)
		default:
			return nil, errors.ErrInvalidArgument.New("Unsupported input part")
		}
	}
	if len(blocks) == 0 {
		blocks = append(blocks, map[string]string{"type": "text", "text": "(empty)"})
	}
	return blocks, nil
}

// anthropicMedia encodes images and PDFs; audio and video have no corresponding blocks and are explicitly reported as unread.
func anthropicMedia(part Part, info ModelInfo, budget bool) (any, error) {
	ref := *part.Media
	if note := unreadText(part, info); note != "" {
		return map[string]string{"type": "text", "text": note}, nil
	}
	if !protocolSupportsMedia(ProtocolAnthropic, ref.Media.Type) {
		return map[string]string{"type": "text", "text": unsupportedMediaText + " " + ref.Media.URL}, nil
	}
	kind := "image"
	if ref.Media.Type == base.MediaTypeFile {
		kind = "document"
	}
	if budget {
		return map[string]string{"type": info.mediaBlockType(ref)}, nil
	}
	data, err := mediaPayload(part)
	if err != nil {
		return nil, err
	}
	source := map[string]string{"type": "url", "url": data.URL}
	if data.URL == "" {
		mime, payload, ok := dataURI(data.Data)
		if !ok {
			return nil, errors.ErrInvalidArgument.New("Invalid inline media")
		}
		source = map[string]string{"type": "base64", "media_type": mime, "data": payload}
	}
	return map[string]any{"type": kind, "source": source}, nil
}

func (anthropicProtocol) decode(raw jsontext.Value) (Response, error) {
	var wire struct {
		ID         string           `json:"id"`
		Model      string           `json:"model"`
		StopReason string           `json:"stop_reason"`
		Content    []jsontext.Value `json:"content"`
		Usage      jsontext.Value   `json:"usage"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		return Response{}, ErrResponse.New("Invalid model response")
	}
	acc := anthropicAccumulator{blocks: map[int]*anthropicBlock{}}
	for i, block := range wire.Content {
		acc.blocks[i] = &anthropicBlock{raw: block}
	}
	acc.id, acc.model, acc.stop = wire.ID, wire.Model, wire.StopReason
	acc.usage = wire.Usage
	r, err := acc.response(true)
	if err == nil && r.Status != "completed" {
		err = terminalError(acc.stop)
	}
	return r, err
}

// anthropicBlock is a content block; streaming incrementally writes text/thinking/signature/input.
type anthropicBlock struct {
	raw       jsontext.Value
	kind      string
	text      strings.Builder
	signature strings.Builder
	input     strings.Builder
}

type anthropicAccumulator struct {
	blocks           map[int]*anthropicBlock
	id, model, stop  string
	usage, lastUsage jsontext.Value
}

// value returns the original block with any streamed deltas applied. It preserves partial tool arguments as a string for inspection.
func (b *anthropicBlock) value() (map[string]jsontext.Value, error) {
	var object map[string]jsontext.Value
	if err := json.Unmarshal(b.raw, &object); err != nil || object == nil {
		return nil, ErrResponse.New("Invalid model content block")
	}
	set := func(key, value string) {
		encoded, _ := json.Marshal(value)
		object[key] = encoded
	}
	switch b.kind {
	case "text":
		if b.text.Len() > 0 {
			set("text", b.text.String())
		}
	case "thinking":
		if b.text.Len() > 0 {
			set("thinking", b.text.String())
		}
		if b.signature.Len() > 0 {
			set("signature", b.signature.String())
		}
	case "tool_use":
		if b.input.Len() > 0 {
			if input := jsontext.Value(b.input.String()); input.IsValid() {
				object["input"] = input
			} else {
				set("input", b.input.String())
			}
		}
	}
	return object, nil
}

func (a *anthropicAccumulator) response(complete bool) (Response, error) {
	r := Response{ID: a.id, Model: a.model, Status: anthropicStatus(a.stop), Usage: anthropicUsage(a.usage, a.lastUsage), Message: Message{Role: RoleAssistant, Parts: []Part{}}}
	if !complete {
		r.Status = "interrupted"
	}
	r.Metadata = metadataOf(map[string]any{"id": a.id, "model": a.model, "stop_reason": a.stop, "usage": a.usage, "delta_usage": a.lastUsage})
	indexes := make([]int, 0, len(a.blocks))
	for i := range a.blocks {
		indexes = append(indexes, i)
	}
	slices.Sort(indexes)
	for _, i := range indexes {
		object, err := a.blocks[i].value()
		if err != nil {
			if complete {
				return r, err
			}
			continue
		}
		native, _ := json.Marshal(object)
		var kind string
		_ = json.Unmarshal(object["type"], &kind)
		switch kind {
		case "text":
			var text string
			_ = json.Unmarshal(object["text"], &text)
			r.Text += text
			r.Message.Parts = append(r.Message.Parts, Part{Type: PartText, Text: text, Native: native})
		case "thinking":
			var text string
			_ = json.Unmarshal(object["thinking"], &text)
			r.Message.Parts = append(r.Message.Parts, Part{Type: PartReasoning, Text: text, Native: native})
		case "tool_use":
			var id, name string
			_ = json.Unmarshal(object["id"], &id)
			_ = json.Unmarshal(object["name"], &name)
			args := object["input"]
			if len(args) == 0 {
				args = jsontext.Value(`{}`)
			}
			part := Part{Type: PartToolCall, Native: native}
			if id != "" && name != "" && isObject(args) {
				call := ToolCall{ID: id, Name: name, Arguments: args}
				part.ToolCall = &call
				if complete {
					r.ToolCalls = append(r.ToolCalls, call)
				}
			} else if complete {
				return r, ErrResponse.New("Model returned incomplete tool arguments")
			}
			r.Message.Parts = append(r.Message.Parts, part)
		default:
			r.Message.Parts = append(r.Message.Parts, Part{Type: PartReasoning, Native: native})
		}
	}
	return r, nil
}

// anthropicStatus maps stop reasons to unified statuses; refusal is not successful output.
func anthropicStatus(reason string) string {
	switch reason {
	case "end_turn", "tool_use", "stop_sequence":
		return "completed"
	case "max_tokens", "pause_turn", "model_context_window_exceeded":
		return "incomplete"
	case "":
		return "interrupted"
	}
	return "failed"
}

// anthropicUsage normalizes usage; input_tokens excludes cache, while Input includes cache reads and writes.
func anthropicUsage(start, delta jsontext.Value) *Usage {
	var u, d struct {
		Input       int64 `json:"input_tokens"`
		Output      int64 `json:"output_tokens"`
		CacheRead   int64 `json:"cache_read_input_tokens"`
		CacheCreate int64 `json:"cache_creation_input_tokens"`
	}
	if len(start) == 0 && len(delta) == 0 {
		return nil
	}
	_ = json.Unmarshal(start, &u)
	if len(delta) > 0 && json.Unmarshal(delta, &d) == nil {
		u.Output = max(u.Output, d.Output)
		u.Input, u.CacheRead, u.CacheCreate = cmp.Or(d.Input, u.Input), cmp.Or(d.CacheRead, u.CacheRead), cmp.Or(d.CacheCreate, u.CacheCreate)
	}
	input := u.Input + u.CacheRead + u.CacheCreate
	return &Usage{Input: input, Output: u.Output, CacheRead: u.CacheRead, CacheWrite: u.CacheCreate, Total: input + u.Output}
}

func (anthropicProtocol) stream(reader io.Reader, emit func(Event) error) (Response, error) {
	return readAnthropicStream(reader, emit)
}

func readAnthropicStream(reader io.Reader, emit func(Event) error) (Response, error) {
	acc := anthropicAccumulator{blocks: map[int]*anthropicBlock{}}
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
	stopped := false
	err := readSSE(reader, func(e sseEvent) (bool, error) {
		var event struct {
			Type         string         `json:"type"`
			Index        int            `json:"index"`
			Message      jsontext.Value `json:"message"`
			ContentBlock jsontext.Value `json:"content_block"`
			Delta        struct {
				Type        string `json:"type"`
				Text        string `json:"text"`
				Thinking    string `json:"thinking"`
				Signature   string `json:"signature"`
				PartialJSON string `json:"partial_json"`
				StopReason  string `json:"stop_reason"`
			} `json:"delta"`
			Usage jsontext.Value `json:"usage"`
		}
		if err := json.Unmarshal(e.data, &event); err != nil {
			return false, ErrResponse.New("Invalid model stream event")
		}
		switch event.Type {
		case "message_start":
			var m struct {
				ID    string         `json:"id"`
				Model string         `json:"model"`
				Usage jsontext.Value `json:"usage"`
			}
			if err := json.Unmarshal(event.Message, &m); err != nil {
				return false, ErrResponse.New("Invalid model stream event")
			}
			acc.id, acc.model, acc.usage = m.ID, m.Model, m.Usage
		case "content_block_start":
			var kind struct {
				Type string `json:"type"`
			}
			_ = json.Unmarshal(event.ContentBlock, &kind)
			acc.blocks[event.Index] = &anthropicBlock{raw: event.ContentBlock, kind: kind.Type}
			if kind.Type == "tool_use" && emit != nil {
				return false, emit(Event{Type: EventToolCall, Index: eventIndex(event.Index), Kind: PartToolCall})
			}
		case "content_block_delta":
			block, ok := acc.blocks[event.Index]
			if !ok {
				return false, ErrResponse.New("Model stream delta without content block")
			}
			switch event.Delta.Type {
			case "text_delta":
				block.text.WriteString(event.Delta.Text)
				if emit != nil && event.Delta.Text != "" {
					return false, emit(Event{Type: EventTextDelta, Index: eventIndex(event.Index), Kind: PartText, Delta: event.Delta.Text})
				}
			case "thinking_delta":
				block.text.WriteString(event.Delta.Thinking)
				if emit != nil && event.Delta.Thinking != "" {
					return false, emit(Event{Type: EventReasoningDelta, Index: eventIndex(event.Index), Kind: PartReasoning, Delta: event.Delta.Thinking})
				}
			case "signature_delta":
				block.signature.WriteString(event.Delta.Signature)
			case "input_json_delta":
				block.input.WriteString(event.Delta.PartialJSON)
			}
		case "message_delta":
			if event.Delta.StopReason != "" {
				acc.stop = event.Delta.StopReason
			}
			if len(event.Usage) > 0 {
				acc.lastUsage = event.Usage
			}
		case "message_stop":
			stopped = true
			return true, nil
		case "error":
			return false, providerError(e.data)
		}
		return false, nil
	})
	if err != nil || !stopped {
		r, _ := acc.response(false)
		if err == nil {
			err = ErrTransient.New("Model stream ended without a terminal response")
		}
		return r, err
	}
	r, err := acc.response(true)
	if err == nil && r.Status != "completed" {
		err = terminalError(acc.stop)
	}
	return r, err
}
