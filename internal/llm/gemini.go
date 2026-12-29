package llm

import (
	"cmp"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// geminiProtocol implements Google Gemini generateContent; thought signatures are replayed only to the same model.
type geminiProtocol struct{}

// geminiSkipSignature is Gemini's documented placeholder signature for historical calls produced by other models.
const geminiSkipSignature = "skip_thought_signature_validator"

// geminiMinThinking is the budget used for Gemini Pro when thinking is set to off. Pro rejects a zero budget.
const geminiMinThinking = 128

func (geminiProtocol) conversation() string { return "contents" }
func (geminiProtocol) path(r Request) string {
	model := url.PathEscape(strings.TrimPrefix(r.Model.ForwardID, "models/"))
	if r.Model.Info.Streaming {
		return "/models/" + model + ":streamGenerateContent?alt=sse"
	}
	return "/models/" + model + ":generateContent"
}
func (geminiProtocol) headers(h http.Header, key string) {
	if key != "" {
		h.Set("x-goog-api-key", key)
	}
}

func (geminiProtocol) body(r Request, choice toolChoice, budget bool) (map[string]any, error) {
	contents, err := geminiContents(r, budget)
	if err != nil {
		return nil, err
	}
	body := map[string]any{"contents": contents}
	if r.Instructions != "" {
		body["systemInstruction"] = map[string]any{"parts": []any{map[string]string{"text": r.Instructions}}}
	}
	config := map[string]any{}
	for name, value := range parameterMap(r.Model) {
		config[name] = value
	}
	if r.MaxOutputTokens > 0 {
		config["maxOutputTokens"] = r.MaxOutputTokens
	}
	if _, hasExplicitThinking := config["thinkingConfig"]; !hasExplicitThinking && r.Model.Reasoning != "" {
		if geminiUsesThinkingLevel(r.Model.ForwardID) {
			if level := geminiThinkingLevel(r.Model.Reasoning); level != "" {
				config["thinkingConfig"] = map[string]string{"thinkingLevel": level}
			}
		} else {
			budget := reasoningBudget(r.Model.Reasoning, r.Model.Info.MaxOutputTokens)
			if budget == 0 && strings.Contains(r.Model.ForwardID, "-pro") {
				budget = geminiMinThinking
			}
			config["thinkingConfig"] = map[string]int64{"thinkingBudget": budget}
		}
	}
	if len(r.OutputSchema) > 0 && r.Model.SchemaMode == "native" {
		if !r.OutputSchema.IsValid() {
			return nil, errors.ErrInvalidArgument.New("Invalid output schema")
		}
		config["responseMimeType"] = "application/json"
		config["responseJsonSchema"] = r.OutputSchema
	}
	if len(config) > 0 {
		body["generationConfig"] = config
	}
	if len(r.Tools) > 0 {
		declarations := make([]any, 0, len(r.Tools))
		for _, t := range r.Tools {
			if !validName(t.Name) || !t.Parameters.IsValid() {
				return nil, errors.ErrInvalidArgument.New("Invalid model tool definition")
			}
			declarations = append(declarations, map[string]any{"name": t.Name, "description": t.Description, "parametersJsonSchema": t.Parameters})
		}
		body["tools"] = []any{map[string]any{"functionDeclarations": declarations}}
		if choice.none {
			body["toolConfig"] = map[string]any{"functionCallingConfig": map[string]string{"mode": "NONE"}}
		} else if choice.name != "" {
			body["toolConfig"] = map[string]any{"functionCallingConfig": map[string]any{"mode": "ANY", "allowedFunctionNames": []string{choice.name}}}
		}
	}
	return body, nil
}

// geminiVersion matches the major generation number in a Gemini model ID, including models/ and vendor/ prefixes.
var geminiVersion = regexp.MustCompile(`(?:^|/)gemini-(\d+)`)

// geminiUsesThinkingLevel reports whether the Gemini model uses thinkingLevel instead of thinkingBudget (Gemini 3 and later).
func geminiUsesThinkingLevel(modelID string) bool {
	m := geminiVersion.FindStringSubmatch(strings.ToLower(strings.TrimSpace(modelID)))
	if m == nil {
		return false
	}
	gen, _ := strconv.Atoi(m[1])
	return gen >= 3
}

// geminiThinkingLevel maps a unified reasoning level to Gemini >=3's thinkingConfig.thinkingLevel value.
// Gemini >=3 does not support disabling thinking via thinkingBudget=0; "off" maps to "low" (the lowest level accepted across all Gemini 3+ text models).
func geminiThinkingLevel(level string) string {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "minimal":
		return "minimal"
	case "off", "low":
		return "low"
	case "medium":
		return "medium"
	case "high", "xhigh", "max":
		return "high"
	}
	return ""
}

// geminiContents groups functionResponse blocks in turns of their own. Gemini requires text and attachments in a subsequent user turn.
// The first call replayed without a native signature gets Gemini's placeholder signature.
func geminiContents(r Request, budget bool) ([]any, error) {
	type content struct {
		role      string
		responses bool
		parts     []any
	}
	var out []content
	add := func(role string, responses bool, parts []any) {
		if len(parts) == 0 {
			return
		}
		if n := len(out); n > 0 && out[n-1].role == role && out[n-1].responses == responses {
			out[n-1].parts = append(out[n-1].parts, parts...)
			return
		}
		out = append(out, content{role: role, responses: responses, parts: parts})
	}
	var media []any
	flushMedia := func() {
		if len(media) > 0 {
			add("user", false, append([]any{map[string]string{"text": "Attachments from the tool results above:"}}, media...))
			media = nil
		}
	}
	for _, m := range r.Messages {
		if m.Role != RoleTool {
			flushMedia()
		}
		switch m.Role {
		case RoleUser:
			parts, err := geminiParts(m.Parts, r.Model.Info, budget)
			if err != nil {
				return nil, err
			}
			add("user", false, parts)
		case RoleTool:
			var text strings.Builder
			for _, p := range m.Parts {
				switch p.Type {
				case PartText:
					text.WriteString(p.Text)
				case PartMedia:
					part, err := geminiMedia(p, r.Model.Info, budget)
					if err != nil {
						return nil, err
					}
					media = append(media, part)
				}
			}
			response := map[string]any{"name": m.ToolName, "response": map[string]string{"result": text.String()}}
			if !strings.HasPrefix(m.ToolCallID, geminiGeneratedID) {
				response["id"] = m.ToolCallID
			}
			add("user", true, []any{map[string]any{"functionResponse": response}})
		case RoleAssistant:
			same := sameOrigin(m, r.Model)
			parts := []any{}
			signed := false
			for _, p := range m.Parts {
				if same && len(p.Native) > 0 {
					parts = append(parts, p.Native)
					continue
				}
				switch p.Type {
				case PartText:
					if p.Text != "" {
						parts = append(parts, map[string]string{"text": p.Text})
					}
				case PartToolCall:
					if p.ToolCall == nil {
						return nil, errors.ErrInvalidArgument.New("Incomplete tool call cannot be replayed")
					}
					call := map[string]any{"name": p.ToolCall.Name, "args": p.ToolCall.Arguments}
					if !strings.HasPrefix(p.ToolCall.ID, geminiGeneratedID) {
						call["id"] = p.ToolCall.ID
					}
					part := map[string]any{"functionCall": call}
					if !signed {
						part["thoughtSignature"] = geminiSkipSignature
						signed = true
					}
					parts = append(parts, part)
				}
			}
			add("model", false, parts)
		default:
			return nil, errors.ErrInvalidArgument.New("Unsupported message role")
		}
	}
	flushMedia()
	items := make([]any, len(out))
	for i, c := range out {
		items[i] = map[string]any{"role": c.role, "parts": c.parts}
	}
	return items, nil
}

func geminiParts(parts []Part, info ModelInfo, budget bool) ([]any, error) {
	out := make([]any, 0, len(parts))
	for _, part := range parts {
		switch part.Type {
		case PartText:
			if part.Text != "" {
				out = append(out, map[string]string{"text": part.Text})
			}
		case PartMedia:
			block, err := geminiMedia(part, info, budget)
			if err != nil {
				return nil, err
			}
			out = append(out, block)
		default:
			return nil, errors.ErrInvalidArgument.New("Unsupported input part")
		}
	}
	return out, nil
}

// geminiMedia encodes media as inlineData for inline content and fileData for public URLs.
func geminiMedia(part Part, info ModelInfo, budget bool) (any, error) {
	ref := *part.Media
	if note := unreadText(part, info); note != "" {
		return map[string]string{"text": note}, nil
	}
	if budget {
		return map[string]string{"type": info.mediaBlockType(ref)}, nil
	}
	data, err := mediaPayload(part)
	if err != nil {
		return nil, err
	}
	if mime, payload, ok := dataURI(data.Data); ok && data.URL == "" {
		return map[string]any{"inlineData": map[string]string{"mimeType": mime, "data": payload}}, nil
	}
	mime := ref.Media.MIMEType
	if mime == "" {
		mime = map[string]string{base.MediaTypeVoice: "audio/wav", base.MediaTypeVideo: "video/mp4", base.MediaTypeFile: "application/pdf"}[ref.Media.Type]
		if mime == "" {
			mime = "image/png"
		}
	}
	return map[string]any{"fileData": map[string]string{"mimeType": mime, "fileUri": data.URL}}, nil
}

// geminiGeneratedID marks locally generated call identities, which are not sent as provider ids during replay.
const geminiGeneratedID = "gemini-call-"

func (geminiProtocol) decode(raw jsontext.Value) (Response, error) {
	var acc geminiAccumulator
	if err := acc.add(raw, nil); err != nil {
		return Response{}, err
	}
	r, err := acc.response(true)
	if err == nil && r.Status != "completed" {
		err = terminalError(acc.finish)
		if acc.blocked != "" {
			err = buildProviderError(ErrContentFilter, "", ProviderErrorMeta{Code: sanitizeErrorField(acc.blocked)})
		}
	}
	return r, err
}

// geminiPart is an output part; adjacent text is merged, and signatures are retained with their parts.
type geminiPart struct {
	kind      string
	text      strings.Builder
	thought   bool
	signature string
	raw       jsontext.Value
	// event is the projected block index; -1 means not yet seen.
	event int
}

type geminiAccumulator struct {
	parts    []*geminiPart
	model    string
	id       string
	finish   string
	blocked  string
	usage    jsontext.Value
	received bool
	// events counts assigned projected block indexes; only readable content or tool calls receive indexes.
	events int
}

// eventIndex returns a block's projected index, allocating it on first appearance; unreadable blocks receive none.
func (a *geminiAccumulator) eventIndex(part *geminiPart) int {
	if part.event < 0 {
		part.event = a.events
		a.events++
	}
	return part.event
}

// add merges a response or streaming chunk; emit delivers public text deltas.
func (a *geminiAccumulator) add(raw jsontext.Value, emit func(Event) error) error {
	var chunk struct {
		ResponseID    string         `json:"responseId"`
		ModelVersion  string         `json:"modelVersion"`
		UsageMetadata jsontext.Value `json:"usageMetadata"`
		Prompt        struct {
			BlockReason string `json:"blockReason"`
		} `json:"promptFeedback"`
		Candidates []struct {
			FinishReason string `json:"finishReason"`
			Content      struct {
				Parts []jsontext.Value `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
	}
	if err := json.Unmarshal(raw, &chunk); err != nil {
		return ErrResponse.New("Invalid model response")
	}
	a.received = true
	a.id, a.model = cmp.Or(a.id, chunk.ResponseID), cmp.Or(a.model, chunk.ModelVersion)
	if len(chunk.UsageMetadata) > 0 {
		a.usage = chunk.UsageMetadata
	}
	a.blocked = cmp.Or(a.blocked, chunk.Prompt.BlockReason)
	if len(chunk.Candidates) == 0 {
		return nil
	}
	candidate := chunk.Candidates[0]
	if candidate.FinishReason != "" {
		a.finish = candidate.FinishReason
	}
	for _, raw := range candidate.Content.Parts {
		var p struct {
			Text             *string        `json:"text"`
			Thought          bool           `json:"thought"`
			ThoughtSignature string         `json:"thoughtSignature"`
			FunctionCall     jsontext.Value `json:"functionCall"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return ErrResponse.New("Invalid model output part")
		}
		switch {
		case len(p.FunctionCall) > 0:
			item := &geminiPart{kind: "call", raw: raw, event: -1}
			a.parts = append(a.parts, item)
			if emit != nil {
				if err := emit(Event{Type: EventToolCall, Index: a.eventIndex(item), Kind: PartToolCall}); err != nil {
					return err
				}
			}
		case p.Text != nil:
			last := len(a.parts) - 1
			if last < 0 || a.parts[last].kind != "text" || a.parts[last].thought != p.Thought || a.parts[last].signature != "" {
				a.parts = append(a.parts, &geminiPart{kind: "text", thought: p.Thought, event: -1})
				last++
			}
			a.parts[last].text.WriteString(*p.Text)
			a.parts[last].signature = cmp.Or(a.parts[last].signature, p.ThoughtSignature)
			if emit != nil && *p.Text != "" {
				kind, event := PartText, EventTextDelta
				if p.Thought {
					kind, event = PartReasoning, EventReasoningDelta
				}
				if err := emit(Event{Type: event, Index: a.eventIndex(a.parts[last]), Kind: kind, Delta: *p.Text}); err != nil {
					return err
				}
			}
		default:
			a.parts = append(a.parts, &geminiPart{kind: "other", raw: raw, signature: p.ThoughtSignature, event: -1})
		}
	}
	return nil
}

func (a *geminiAccumulator) response(complete bool) (Response, error) {
	r := Response{ID: a.id, Model: a.model, Status: geminiStatus(a.finish, a.blocked), Usage: geminiUsage(a.usage), Message: Message{Role: RoleAssistant, Parts: []Part{}}}
	if !complete {
		r.Status = "interrupted"
	}
	r.Metadata = metadataOf(map[string]any{"responseId": a.id, "modelVersion": a.model, "finishReason": a.finish, "blockReason": a.blocked, "usageMetadata": a.usage})
	calls := 0
	for _, p := range a.parts {
		switch p.kind {
		case "text":
			native := map[string]any{"text": p.text.String()}
			if p.thought {
				native["thought"] = true
			}
			if p.signature != "" {
				native["thoughtSignature"] = p.signature
			}
			raw, _ := json.Marshal(native)
			if p.thought {
				r.Message.Parts = append(r.Message.Parts, Part{Type: PartReasoning, Text: p.text.String(), Native: raw})
				continue
			}
			r.Text += p.text.String()
			r.Message.Parts = append(r.Message.Parts, Part{Type: PartText, Text: p.text.String(), Native: raw})
		case "call":
			var call struct {
				FunctionCall struct {
					ID   string         `json:"id"`
					Name string         `json:"name"`
					Args jsontext.Value `json:"args"`
				} `json:"functionCall"`
			}
			_ = json.Unmarshal(p.raw, &call)
			args := call.FunctionCall.Args
			if len(args) == 0 {
				args = jsontext.Value(`{}`)
			}
			id := call.FunctionCall.ID
			if id == "" {
				id = geminiGeneratedID + strconv.Itoa(calls)
			}
			calls++
			part := Part{Type: PartToolCall, Native: p.raw}
			if call.FunctionCall.Name != "" && isObject(args) {
				tc := ToolCall{ID: id, Name: call.FunctionCall.Name, Arguments: args}
				part.ToolCall = &tc
				if complete {
					r.ToolCalls = append(r.ToolCalls, tc)
				}
			} else if complete {
				return r, ErrResponse.New("Model returned incomplete tool arguments")
			}
			r.Message.Parts = append(r.Message.Parts, part)
		default:
			r.Message.Parts = append(r.Message.Parts, Part{Type: PartReasoning, Native: p.raw})
		}
	}
	return r, nil
}

// geminiStatus maps finish reasons to unified statuses; safety blocks are not successful output.
func geminiStatus(reason, blocked string) string {
	if blocked != "" {
		return "failed"
	}
	switch reason {
	case "STOP":
		return "completed"
	case "MAX_TOKENS":
		return "incomplete"
	case "":
		return "interrupted"
	}
	return "failed"
}

// geminiUsage normalizes usage; output includes thinking tokens.
func geminiUsage(raw jsontext.Value) *Usage {
	if len(raw) == 0 {
		return nil
	}
	var u struct {
		Prompt     int64 `json:"promptTokenCount"`
		Candidates int64 `json:"candidatesTokenCount"`
		Thoughts   int64 `json:"thoughtsTokenCount"`
		Cached     int64 `json:"cachedContentTokenCount"`
		Total      int64 `json:"totalTokenCount"`
	}
	if json.Unmarshal(raw, &u) != nil {
		return nil
	}
	output := u.Candidates + u.Thoughts
	return &Usage{Input: u.Prompt, Output: output, CacheRead: u.Cached, Reasoning: u.Thoughts, Total: cmp.Or(u.Total, u.Prompt+output)}
}

func (geminiProtocol) stream(reader io.Reader, emit func(Event) error) (Response, error) {
	return readGeminiStream(reader, emit)
}

// readGeminiStream treats a clean close as terminal only after a finish or blocking reason.
func readGeminiStream(reader io.Reader, emit func(Event) error) (Response, error) {
	var acc geminiAccumulator
	err := readSSE(reader, func(e sseEvent) (bool, error) {
		var probe struct {
			Error jsontext.Value `json:"error"`
		}
		if json.Unmarshal(e.data, &probe) == nil && len(probe.Error) > 0 {
			return false, providerError(e.data)
		}
		if err := acc.add(jsontext.Value(e.data), emit); err != nil {
			return false, err
		}
		return false, nil
	})
	if errors.Is(err, errStreamEnd) && (acc.finish != "" || acc.blocked != "") {
		err = nil
	}
	if err != nil {
		r, _ := acc.response(false)
		return r, err
	}
	r, err := acc.response(true)
	if err == nil && r.Status != "completed" {
		err = terminalError(acc.finish)
		if acc.blocked != "" {
			err = buildProviderError(ErrContentFilter, "", ProviderErrorMeta{Code: sanitizeErrorField(acc.blocked)})
		}
	}
	return r, err
}
