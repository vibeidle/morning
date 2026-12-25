package llm

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/vibeidle/morning/pkg/errors"
)

// LocalMagpieBaseURL is the default local Magpie gateway address.
// Tests should use Client.SetLocalMagpieURL to avoid mutating global state across parallel tests.
var LocalMagpieBaseURL = "http://127.0.0.1:3425/v1"

// UpstreamModel is an item in the upstream model list, populated from actual provider responses.
type UpstreamModel struct {
	// ID is the upstream model name, used unchanged as upstreamModelID.
	ID string `json:"id"`
	// Name is the upstream display name; empty if absent.
	Name string `json:"name"`
	// Kind is the upstream-reported model kind (e.g. llm); empty if absent.
	Kind string `json:"kind,omitempty"`
	// ContextWindow is the upstream-reported context limit; 0 if absent.
	ContextWindow int64 `json:"contextWindow"`
	// MaxOutputTokens is the upstream-reported output token limit; 0 if absent.
	MaxOutputTokens int64 `json:"maxOutputTokens,omitempty"`
	// Thinking reports upstream-declared reasoning capability; nil if absent.
	Thinking *bool `json:"thinking,omitempty"`
	// ReasoningLevels lists upstream-declared wire effort levels; nil if absent.
	ReasoningLevels *[]string `json:"reasoningLevels,omitempty"`
	// Fast reports upstream-declared priority/fast tier support; nil if absent.
	Fast *bool `json:"fast,omitempty"`
	// InputModalities lists upstream-declared supported input modalities; nil if absent.
	InputModalities *[]string `json:"inputModalities,omitempty"`
	// ToolCalling reports upstream-declared tool calling capability; nil if absent.
	ToolCalling *bool `json:"toolCalling,omitempty"`
}

// AutoDiscoverResult contains the detected preset, normalized base URL, and filtered chat models.
type AutoDiscoverResult struct {
	DetectedPreset  string
	DetectedBaseURL string
	Models          []UpstreamModel
}

// NormalizeBaseURL trims whitespace, strips mistakenly pasted endpoint paths (/chat/completions, /responses, /messages),
// and appends /v1 to bare hosts for presets that expect an OpenAI-style /v1 prefix (magpie, new-api, auto).
func NormalizeBaseURL(raw, presetID string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if !strings.Contains(s, "://") && !strings.ContainsAny(s, " \t\r\n") && looksLikeHost(s) {
		if probe, err := url.Parse("https://" + s); err == nil && isLoopbackHostname(probe.Hostname()) {
			s = "http://" + s
		} else {
			s = "https://" + s
		}
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return strings.TrimSpace(raw)
	}
	path := strings.TrimRight(u.Path, "/")
	for _, suffix := range []string{"/chat/completions", "/responses", "/messages"} {
		if strings.HasSuffix(strings.ToLower(path), suffix) {
			path = path[:len(path)-len(suffix)]
			path = strings.TrimRight(path, "/")
			break
		}
	}
	if path == "" {
		switch presetID {
		case "magpie", "new-api", "auto":
			path = "/v1"
		}
	}
	u.Path = path
	return strings.TrimRight(u.String(), "/")
}

func isLoopbackHostname(host string) bool {
	switch strings.ToLower(host) {
	case "localhost", "127.0.0.1", "::1":
		return true
	default:
		return false
	}
}

func looksLikeHost(s string) bool {
	host := s
	if idx := strings.IndexByte(host, '/'); idx >= 0 {
		host = host[:idx]
	}
	lower := strings.ToLower(host)
	return lower == "localhost" ||
		strings.Contains(host, ".") ||
		strings.Contains(host, ":")
}

type discoverWire struct {
	Data   []discoverDataItem `json:"data"`
	Models []struct {
		Name             string   `json:"name"`
		Model            string   `json:"model"`
		DisplayName      string   `json:"displayName"`
		InputTokenLimit  int64    `json:"inputTokenLimit"`
		OutputTokenLimit int64    `json:"outputTokenLimit"`
		Thinking         *bool    `json:"thinking"`
		SupportedMethods []string `json:"supportedGenerationMethods"`
	} `json:"models"`
}

type discoverDataItem struct {
	ID                       string         `json:"id"`
	Name                     string         `json:"name"`
	DisplayName              string         `json:"display_name"`
	Kind                     string         `json:"kind"`
	Type                     string         `json:"type"`
	Mode                     string         `json:"mode"`
	ContextWindow            int64          `json:"context_window"`
	ContextLength            int64          `json:"context_length"`
	MaxInputTokens           int64          `json:"max_input_tokens"`
	MaxOutputTokens          int64          `json:"max_output_tokens"`
	MaxCompletionTokens      int64          `json:"max_completion_tokens"`
	Thinking                 jsontext.Value `json:"thinking"`
	Reasoning                jsontext.Value `json:"reasoning"`
	ToolCall                 jsontext.Value `json:"tool_call"`
	ToolCalling              jsontext.Value `json:"tool_calling"`
	Tools                    jsontext.Value `json:"tools"`
	SupportsFuncCalling      jsontext.Value `json:"supports_function_calling"`
	InputModalities          []string       `json:"input_modalities"`
	SupportedParameters      []string       `json:"supported_parameters"`
	ReasoningLevels          []string       `json:"reasoning_levels"`
	SupportedReasoningLevels []struct {
		Effort string `json:"effort"`
	} `json:"supported_reasoning_levels"`
	ServiceTiers []jsontext.Value `json:"service_tiers"`
	Limit        *struct {
		Context int64 `json:"context"`
		Output  int64 `json:"output"`
	} `json:"limit"`
	Modalities *struct {
		Input  []string `json:"input"`
		Output []string `json:"output"`
	} `json:"modalities"`
	TopProvider *struct {
		ContextLength       int64 `json:"context_length"`
		MaxCompletionTokens int64 `json:"max_completion_tokens"`
	} `json:"top_provider"`
	Architecture *struct {
		InputModalities  []string `json:"input_modalities"`
		OutputModalities []string `json:"output_modalities"`
		Modality         string   `json:"modality"`
	} `json:"architecture"`
	Capabilities *struct {
		Thinking    *bool `json:"thinking"`
		Reasoning   *bool `json:"reasoning"`
		ToolCall    *bool `json:"tool_call"`
		ToolCalling *bool `json:"tool_calling"`
		Tools       *bool `json:"tools"`
		Vision      *bool `json:"vision"`
	} `json:"capabilities"`
}

func parseBoolField(raw jsontext.Value) *bool {
	if len(raw) == 0 {
		return nil
	}
	var b bool
	if err := json.Unmarshal(raw, &b); err == nil {
		return &b
	}
	return nil
}

func normalizeInputModalities(raw []string, vision *bool) *[]string {
	if len(raw) == 0 && (vision == nil || !*vision) {
		return nil
	}
	out := []string{}
	add := func(m string) {
		if SupportedInputModality(m) && !slices.Contains(out, m) {
			out = append(out, m)
		}
	}
	for _, item := range raw {
		switch strings.ToLower(strings.TrimSpace(item)) {
		case "text":
			add(ModalityText)
		case "image", "vision":
			add(ModalityImage)
		case "file", "pdf", "document":
			add(ModalityFile)
		case "audio":
			add(ModalityAudio)
		case "video":
			add(ModalityVideo)
		}
	}
	if vision != nil && *vision {
		add(ModalityText)
		add(ModalityImage)
	}
	if len(out) == 0 {
		return nil
	}
	if !slices.Contains(out, ModalityText) {
		out = append([]string{ModalityText}, out...)
	}
	return &out
}

func parseServiceTiersFast(raw []jsontext.Value) *bool {
	for _, item := range raw {
		var s string
		if json.Unmarshal(item, &s) == nil {
			switch strings.ToLower(strings.TrimSpace(s)) {
			case "priority", "fast":
				v := true
				return &v
			}
			continue
		}
		var obj struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		}
		if json.Unmarshal(item, &obj) == nil {
			switch strings.ToLower(strings.TrimSpace(obj.ID)) {
			case "priority", "fast":
				v := true
				return &v
			}
			switch strings.ToLower(strings.TrimSpace(obj.Name)) {
			case "priority", "fast":
				v := true
				return &v
			}
		}
	}
	return nil
}

func firstBoolPtr(ptrs ...*bool) *bool {
	for _, p := range ptrs {
		if p != nil {
			v := *p
			return &v
		}
	}
	return nil
}

func parseDataItem(m discoverDataItem) (UpstreamModel, bool) {
	if m.ID == "" {
		return UpstreamModel{}, false
	}
	kind := strings.ToLower(strings.TrimSpace(cmp.Or(m.Kind, m.Mode)))
	if kind == "" && m.Type != "" && !strings.EqualFold(m.Type, "model") {
		kind = strings.ToLower(strings.TrimSpace(m.Type))
	}
	var outputModalities []string
	if m.Modalities != nil && len(m.Modalities.Output) > 0 {
		outputModalities = m.Modalities.Output
	} else if m.Architecture != nil && len(m.Architecture.OutputModalities) > 0 {
		outputModalities = m.Architecture.OutputModalities
	}

	var limitCtx, limitOut int64
	if m.Limit != nil {
		limitCtx, limitOut = m.Limit.Context, m.Limit.Output
	}
	var topCtx, topOut int64
	if m.TopProvider != nil {
		topCtx, topOut = m.TopProvider.ContextLength, m.TopProvider.MaxCompletionTokens
	}
	ctxWin := cmp.Or(m.ContextWindow, m.ContextLength, topCtx, limitCtx, m.MaxInputTokens)
	maxOut := cmp.Or(m.MaxOutputTokens, m.MaxCompletionTokens, topOut, limitOut)

	var capThinking, capReasoning, capToolCall, capToolCalling, capTools, capVision *bool
	if m.Capabilities != nil {
		capThinking = m.Capabilities.Thinking
		capReasoning = m.Capabilities.Reasoning
		capToolCall = m.Capabilities.ToolCall
		capToolCalling = m.Capabilities.ToolCalling
		capTools = m.Capabilities.Tools
		capVision = m.Capabilities.Vision
	}
	var paramThinking, paramTools *bool
	for _, p := range m.SupportedParameters {
		switch strings.ToLower(strings.TrimSpace(p)) {
		case "reasoning", "include_reasoning":
			v := true
			paramThinking = &v
		case "tools", "tool_choice":
			v := true
			paramTools = &v
		}
	}

	thinking := firstBoolPtr(
		parseBoolField(m.Thinking),
		parseBoolField(m.Reasoning),
		capThinking,
		capReasoning,
		paramThinking,
	)
	toolCalling := firstBoolPtr(
		parseBoolField(m.ToolCalling),
		parseBoolField(m.ToolCall),
		parseBoolField(m.Tools),
		parseBoolField(m.SupportsFuncCalling),
		capToolCalling,
		capToolCall,
		capTools,
		paramTools,
	)

	var rawInputMods []string
	switch {
	case len(m.InputModalities) > 0:
		rawInputMods = m.InputModalities
	case m.Modalities != nil && len(m.Modalities.Input) > 0:
		rawInputMods = m.Modalities.Input
	case m.Architecture != nil && len(m.Architecture.InputModalities) > 0:
		rawInputMods = m.Architecture.InputModalities
	}
	inputMods := normalizeInputModalities(rawInputMods, capVision)

	var rawReasoningLevels []string
	if len(m.ReasoningLevels) > 0 {
		rawReasoningLevels = m.ReasoningLevels
	} else if len(m.SupportedReasoningLevels) > 0 {
		rawReasoningLevels = make([]string, 0, len(m.SupportedReasoningLevels))
		for _, item := range m.SupportedReasoningLevels {
			if item.Effort != "" {
				rawReasoningLevels = append(rawReasoningLevels, item.Effort)
			}
		}
	}
	var reasoningLevels *[]string
	if norm := NormalizeReasoningLevels(rawReasoningLevels); len(norm) > 0 {
		reasoningLevels = &norm
	}
	fast := parseServiceTiersFast(m.ServiceTiers)

	um := UpstreamModel{
		ID:              m.ID,
		Name:            CleanModelName(cmp.Or(m.DisplayName, m.Name)),
		Kind:            kind,
		ContextWindow:   ctxWin,
		MaxOutputTokens: maxOut,
		Thinking:        thinking,
		ReasoningLevels: reasoningLevels,
		Fast:            fast,
		InputModalities: inputMods,
		ToolCalling:     toolCalling,
	}
	if isNonChatModel(um, outputModalities) {
		return UpstreamModel{}, false
	}
	return um, true
}

var (
	chatIDPattern    = regexp.MustCompile(`(^|[-_.:])(chat|instruct|llm)($|[-_.:0-9])`)
	nonChatIDPattern = regexp.MustCompile(
		`(^|[-_.:])(` +
			`embedding|embeddings|` +
			`embed-(?:english|multilingual|text|large|small|base|v?\d)|` +
			`rerank|reranker|` +
			`whisper|transcribe|transcription|` +
			`dall-e|dalle|gpt-image|imagen|flux|stable-diffusion|sdxl|sd3|midjourney|ideogram|recraft|kolors|seedream|wanx|cogview|qwen-image|` +
			`sora|veo|runway|pika|luma|seedance|cogvideo|` +
			`moderation|omni-moderation|text-moderation|` +
			`davinci-002|babbage-002` +
			`)($|[-_.:0-9])` +
			`|[-_.]embed(?:$|[-_.:](?:v?\d|english|multilingual|text|large|small|base))` +
			`|^(?:tts|stt|asr|speech)(?:$|[-_.:](?:v?\d|hd|mini|pro|flash|turbo|preview|latest))` +
			`|[-_.](?:tts|stt|asr|speech)(?:$|[-_.:](?:v?\d|hd|mini|pro|flash|turbo|preview|latest))`,
	)
)

// isNonChatModel filters out embedding, rerank, image/video/audio generation, speech, and moderation models.
func isNonChatModel(m UpstreamModel, outputModalities []string) bool {
	kind := strings.ToLower(strings.TrimSpace(m.Kind))
	switch kind {
	case "image", "video", "audio", "embedding", "embeddings", "rerank", "reranker", "tts", "stt", "asr", "speech", "transcription", "moderation", "image_generation", "audio_transcription", "audio_speech":
		return true
	}
	if len(outputModalities) > 0 {
		hasText := false
		for _, mod := range outputModalities {
			if strings.EqualFold(strings.TrimSpace(mod), "text") {
				hasText = true
				break
			}
		}
		if !hasText {
			return true
		}
	}
	switch kind {
	case KindLLM, KindDecision, "chat", "text":
		return false
	}
	if info, ok := CatalogMatch(m.ID); ok && (info.Kind == KindLLM || info.Kind == KindDecision) {
		return false
	}
	bare := strings.ToLower(m.ID)
	if i := strings.LastIndex(bare, "/"); i >= 0 {
		bare = bare[i+1:]
	}
	if chatIDPattern.MatchString(bare) {
		return false
	}
	return nonChatIDPattern.MatchString(bare)
}

func (c *Client) fetchModelList(ctx context.Context, modelList, protocol, baseURL, key string) ([]UpstreamModel, http.Header, bool, int, error) {
	path := map[string]string{"openai": "/models", "anthropic": "/models?limit=1000", "gemini": "/models?pageSize=1000", "ollama": "/api/tags"}[modelList]
	if path == "" {
		return nil, nil, false, 0, errors.ErrInvalidArgument.New("This provider does not offer a model list")
	}
	base := strings.TrimRight(baseURL, "/")
	if modelList == "ollama" {
		base = strings.TrimSuffix(base, "/v1")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
	if err != nil {
		return nil, nil, false, 0, errors.ErrInvalidArgument.New("Invalid provider address")
	}
	p, err := protocolFor(protocol)
	if err != nil {
		return nil, nil, false, 0, err
	}
	p.headers(req.Header, key)
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, nil, false, 0, ctx.Err()
		}
		return nil, nil, false, 0, errors.ErrUpstream.Wrap(err, "Model list request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, resp.Header, false, resp.StatusCode, errors.ErrUpstream.Newf("Model provider returned HTTP %d", resp.StatusCode)
	}
	var wire discoverWire
	if err := json.UnmarshalRead(io.LimitReader(resp.Body, 16<<20), &wire); err != nil {
		return nil, resp.Header, false, resp.StatusCode, errors.ErrUpstream.New("Invalid model list response")
	}
	openRouterShape := false
	out := []UpstreamModel{}
	for _, m := range wire.Data {
		if m.TopProvider != nil || m.Architecture != nil {
			openRouterShape = true
		}
		if item, keep := parseDataItem(m); keep {
			out = append(out, item)
		}
	}
	for _, m := range wire.Models {
		switch modelList {
		case "gemini":
			if len(m.SupportedMethods) > 0 && !slices.Contains(m.SupportedMethods, "generateContent") {
				continue
			}
			item := UpstreamModel{
				ID:              strings.TrimPrefix(m.Name, "models/"),
				Name:            CleanModelName(m.DisplayName),
				ContextWindow:   m.InputTokenLimit,
				MaxOutputTokens: m.OutputTokenLimit,
				Thinking:        m.Thinking,
			}
			if !isNonChatModel(item, nil) {
				out = append(out, item)
			}
		case "ollama":
			item := UpstreamModel{ID: cmp.Or(m.Model, m.Name), Name: CleanModelName(m.Name)}
			if !isNonChatModel(item, nil) {
				out = append(out, item)
			}
		}
	}
	slices.SortFunc(out, func(a, b UpstreamModel) int { return strings.Compare(a.ID, b.ID) })
	return slices.CompactFunc(out, func(a, b UpstreamModel) bool { return a.ID == b.ID }), resp.Header, openRouterShape, resp.StatusCode, nil
}

// Discover reads the upstream model list with a single GET; it does not call generation endpoints or incur model charges.
// Ollama uses its native API outside /v1. Gemini IDs omit the models/ prefix and entries declaring only non-generation methods are skipped.
func (c *Client) Discover(ctx context.Context, preset Preset, baseURL, key string) ([]UpstreamModel, error) {
	normalized := NormalizeBaseURL(baseURL, preset.ID)
	models, _, _, status, err := c.fetchModelList(ctx, preset.ModelList, preset.Protocol, normalized, key)
	if err != nil && status == http.StatusNotFound && (preset.ModelList == "openai" || preset.ModelList == "anthropic") {
		if u, parseErr := url.Parse(normalized); parseErr == nil && (u.Path == "" || u.Path == "/") {
			if retryModels, _, _, _, retryErr := c.fetchModelList(ctx, preset.ModelList, preset.Protocol, normalized+"/v1", key); retryErr == nil {
				return retryModels, nil
			}
		}
	}
	return models, err
}

func (c *Client) probeMagpieHandshake(ctx context.Context, v1Base string) (isMagpie bool, networkErr error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(v1Base, "/"), nil)
	if err != nil {
		return false, nil
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		return false, errors.ErrUpstream.Wrap(err, "Model provider unreachable")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return false, nil
	}
	var handshake struct {
		Name string `json:"name"`
	}
	if err := json.UnmarshalRead(io.LimitReader(resp.Body, 1<<20), &handshake); err != nil {
		return false, nil
	}
	return strings.EqualFold(strings.TrimSpace(handshake.Name), "magpie"), nil
}

// DiscoverLocalMagpie probes the fixed local magpie gateway (http://127.0.0.1:3425/v1) without credentials.
func (c *Client) DiscoverLocalMagpie(ctx context.Context) (AutoDiscoverResult, error) {
	base := c.localMagpieBaseURL()
	isMagpie, netErr := c.probeMagpieHandshake(ctx, base)
	if netErr != nil {
		return AutoDiscoverResult{}, errors.ErrUpstream.Wrap(netErr, "The local magpie gateway (127.0.0.1:3425) is not reachable; make sure magpie is running locally")
	}
	models, _, _, _, err := c.fetchModelList(ctx, "openai", ProtocolCompletions, base, "")
	if err != nil {
		if !isMagpie {
			return AutoDiscoverResult{}, errors.ErrUpstream.Wrap(err, "The local magpie gateway (127.0.0.1:3425) did not return a valid model list")
		}
		return AutoDiscoverResult{}, err
	}
	return AutoDiscoverResult{
		DetectedPreset:  "magpie",
		DetectedBaseURL: base,
		Models:          models,
	}, nil
}

// AutoDiscover probes a user-supplied host and optional API key using read-only GET requests
// to detect the provider preset (magpie, new-api, openrouter, anthropic, gemini, ollama, or custom-completions)
// and normalized base URL.
func (c *Client) AutoDiscover(ctx context.Context, rawBaseURL, key string) (AutoDiscoverResult, error) {
	rawBaseURL = strings.TrimSpace(rawBaseURL)
	if rawBaseURL == "" {
		return AutoDiscoverResult{}, errors.ErrInvalidArgument.New("Provider baseURL is required for auto detection")
	}
	stripped := NormalizeBaseURL(rawBaseURL, "")
	u, err := url.Parse(stripped)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return AutoDiscoverResult{}, errors.ErrInvalidArgument.New("Provider baseURL must be an HTTP URL without credentials, query or fragment")
	}

	host := strings.ToLower(u.Hostname())
	barePath := u.Path == "" || u.Path == "/"
	v1Base := stripped
	if barePath {
		v1Base = stripped + "/v1"
	}

	switch {
	case host == "openrouter.ai" || strings.HasSuffix(host, ".openrouter.ai"):
		base := stripped
		if barePath {
			base = stripped + "/api/v1"
		}
		models, _, _, _, err := c.fetchModelList(ctx, "openai", ProtocolCompletions, base, key)
		if err != nil {
			return AutoDiscoverResult{}, err
		}
		return AutoDiscoverResult{DetectedPreset: "openrouter", DetectedBaseURL: base, Models: models}, nil
	case host == "api.anthropic.com":
		models, _, _, _, err := c.fetchModelList(ctx, "anthropic", ProtocolAnthropic, v1Base, key)
		if err != nil {
			return AutoDiscoverResult{}, err
		}
		return AutoDiscoverResult{DetectedPreset: "anthropic", DetectedBaseURL: v1Base, Models: models}, nil
	case host == "generativelanguage.googleapis.com":
		base := stripped
		if barePath {
			base = stripped + "/v1beta"
		}
		models, _, _, _, err := c.fetchModelList(ctx, "gemini", ProtocolGemini, base, key)
		if err != nil {
			return AutoDiscoverResult{}, err
		}
		return AutoDiscoverResult{DetectedPreset: "gemini", DetectedBaseURL: base, Models: models}, nil
	case host == "api.openai.com":
		models, _, _, _, err := c.fetchModelList(ctx, "openai", ProtocolResponses, v1Base, key)
		if err != nil {
			return AutoDiscoverResult{}, err
		}
		return AutoDiscoverResult{DetectedPreset: "openai", DetectedBaseURL: v1Base, Models: models}, nil
	case host == "api.deepseek.com":
		models, _, _, _, err := c.fetchModelList(ctx, "openai", ProtocolCompletions, stripped, key)
		if err != nil {
			return AutoDiscoverResult{}, err
		}
		return AutoDiscoverResult{DetectedPreset: "deepseek", DetectedBaseURL: stripped, Models: models}, nil
	}

	isMagpie, netErr := c.probeMagpieHandshake(ctx, v1Base)
	if netErr != nil {
		return AutoDiscoverResult{}, netErr
	}
	if isMagpie {
		models, _, _, _, err := c.fetchModelList(ctx, "openai", ProtocolCompletions, v1Base, key)
		if err == nil {
			return AutoDiscoverResult{DetectedPreset: "magpie", DetectedBaseURL: v1Base, Models: models}, nil
		}
	}

	models, hdrs, openRouterShape, openAIStatus, openAIErr := c.fetchModelList(ctx, "openai", ProtocolCompletions, v1Base, key)
	if openAIErr == nil {
		presetID := "custom-completions"
		switch {
		case hdrs.Get("X-New-Api-Version") != "" || hdrs.Get("X-One-Api-Version") != "":
			presetID = "new-api"
		case strings.Contains(strings.ToLower(hdrs.Get("Server")), "magpie"):
			presetID = "magpie"
		case openRouterShape:
			presetID = "openrouter"
		}
		return AutoDiscoverResult{DetectedPreset: presetID, DetectedBaseURL: v1Base, Models: models}, nil
	}

	if antModels, _, _, _, antErr := c.fetchModelList(ctx, "anthropic", ProtocolAnthropic, v1Base, key); antErr == nil {
		return AutoDiscoverResult{DetectedPreset: "anthropic", DetectedBaseURL: v1Base, Models: antModels}, nil
	}

	geminiBase := stripped
	if barePath {
		geminiBase = stripped + "/v1beta"
	}
	if gemModels, _, _, _, gemErr := c.fetchModelList(ctx, "gemini", ProtocolGemini, geminiBase, key); gemErr == nil {
		return AutoDiscoverResult{DetectedPreset: "gemini", DetectedBaseURL: geminiBase, Models: gemModels}, nil
	}

	if ollamaModels, _, _, _, ollamaErr := c.fetchModelList(ctx, "ollama", ProtocolCompletions, v1Base, key); ollamaErr == nil && len(ollamaModels) > 0 {
		return AutoDiscoverResult{DetectedPreset: "ollama", DetectedBaseURL: v1Base, Models: ollamaModels}, nil
	}

	if barePath && openAIStatus == http.StatusNotFound {
		if bareModels, bareHdrs, bareOR, _, bareErr := c.fetchModelList(ctx, "openai", ProtocolCompletions, stripped, key); bareErr == nil {
			presetID := "custom-completions"
			if bareHdrs.Get("X-New-Api-Version") != "" || bareHdrs.Get("X-One-Api-Version") != "" {
				presetID = "new-api"
			} else if bareOR {
				presetID = "openrouter"
			}
			return AutoDiscoverResult{DetectedPreset: presetID, DetectedBaseURL: stripped, Models: bareModels}, nil
		}
	}

	return AutoDiscoverResult{}, openAIErr
}

// datedSuffix matches a release date, month-day snapshot, or latest marker at the end of an upstream name.
var (
	bedrockVersionSuffix = regexp.MustCompile(`-v\d+$`)
	datedSuffix          = regexp.MustCompile(`(-\d{8}|-\d{4}-\d{2}-\d{2}|-\d{2}-\d{2}|-latest|@\d{8})$`)
	bedrockVendorPrefix  = regexp.MustCompile(`^(?:[a-z]{2,4}\.)?(?:anthropic|openai|google|deepseek|meta|mistral|amazon|cohere)\.`)
)

// CatalogMatch matches upstream model names to built-in data by exact comparison after removing provider prefixes and differences in dates and version separators.
// If no match is found, it returns false; the caller must have the user complete the capabilities.
func CatalogMatch(upstream string) (ModelInfo, bool) {
	baseCandidates := []string{}
	addBase := func(s string) {
		s = strings.TrimSpace(s)
		if s != "" && !slices.Contains(baseCandidates, s) {
			baseCandidates = append(baseCandidates, s)
		}
	}

	addBase(upstream)
	if _, bare, ok := strings.Cut(upstream, "/"); ok {
		addBase(bare)
	}
	if last := strings.LastIndex(upstream, "/"); last >= 0 && last+1 < len(upstream) {
		addBase(upstream[last+1:])
	}

	candidates := []string{}
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s != "" && !slices.Contains(candidates, s) {
			candidates = append(candidates, s)
		}
	}

	for _, c := range baseCandidates {
		add(c)
	}
	for _, c := range baseCandidates {
		noTag, _, _ := strings.Cut(c, ":")
		add(noTag)
		noBedrockVendor := bedrockVendorPrefix.ReplaceAllString(strings.ToLower(noTag), "")
		if noBedrockVendor != strings.ToLower(noTag) {
			add(noBedrockVendor)
		}
		for _, stem := range []string{noTag, noBedrockVendor} {
			hyphenated := strings.ReplaceAll(stem, "_", "-")
			add(hyphenated)
			add(versionDots(hyphenated))

			noVer := bedrockVersionSuffix.ReplaceAllString(hyphenated, "")
			add(noVer)
			add(versionDots(noVer))

			noDate := datedSuffix.ReplaceAllString(noVer, "")
			add(noDate)
			add(versionDots(noDate))

			noPreview := strings.TrimSuffix(noDate, "-preview")
			noPreview = datedSuffix.ReplaceAllString(noPreview, "")
			add(noPreview)
			add(versionDots(noPreview))
		}
	}

	for _, c := range candidates {
		for _, known := range knownModels {
			if strings.EqualFold(known.ID, c) {
				known.InputModalities = slices.Clone(known.InputModalities)
				known.ReasoningLevels = slices.Clone(known.ReasoningLevels)
				return known, true
			}
		}
	}
	return ModelInfo{}, false
}

// versionDots converts hyphenated versions such as claude-sonnet-4-5 to the catalog's 4.5 form.
var dashedVersion = regexp.MustCompile(`-(\d+)-(\d)\b`)

func versionDots(id string) string {
	return dashedVersion.ReplaceAllString(id, "-$1.$2")
}

// VersionDots converts hyphenated version numbers such as claude-opus-5-5 to dot form (claude-opus-5.5).
func VersionDots(id string) string {
	return versionDots(id)
}

// SuggestedModelID returns upstream unchanged whenever it already satisfies ValidModelID.
// Only invalid upstream strings undergo minimal fallback sanitization, keeping allowed [A-Za-z0-9._/:@-] characters
// and removing invalid characters or dot/empty path segments so the result always satisfies ValidModelID.
func SuggestedModelID(upstream string) string {
	if ValidModelID(upstream) {
		return upstream
	}
	var b strings.Builder
	prevDash := false
	for _, r := range upstream {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' ||
			r == '.' || r == '_' || r == '/' || r == ':' || r == '@' || r == '-' {
			b.WriteRune(r)
			prevDash = r == '-'
		} else if !prevDash {
			b.WriteByte('-')
			prevDash = true
		}
	}
	clean := []string{}
	for seg := range strings.SplitSeq(b.String(), "/") {
		seg = strings.Trim(seg, "-")
		if seg == "" || seg == "." || seg == ".." {
			continue
		}
		clean = append(clean, seg)
	}
	if len(clean) == 0 {
		return "model"
	}
	out := strings.Join(clean, "/")
	if !ValidModelID(out) {
		return "model"
	}
	return out
}
