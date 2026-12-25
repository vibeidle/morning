package llm

import (
	"cmp"
	"encoding/json/v2"
	"net/http"
	"net/url"
	"slices"
	"strings"

	zlog "github.com/rs/zerolog/log"

	"github.com/vibeidle/morning/pkg/errors"
)

// Catalog returns verified model capabilities; unknown windows remain zero for provider models to fill in.
// It returns a new array so callers cannot modify the process-wide shared catalog.
func Catalog() []ModelInfo {
	out := slices.Clone(knownModels)
	for i := range out {
		out[i].InputModalities = slices.Clone(out[i].InputModalities)
		out[i].ReasoningLevels = slices.Clone(out[i].ReasoningLevels)
	}
	return out
}

// Validate checks the entire configuration; empty configuration disables internal model capabilities.
// The default must support execution. Automations must select decision models explicitly.
func (c ModelsConfig) Validate() error {
	providers := make(map[string]bool)
	for _, p := range c.Providers {
		if err := p.Validate(); err != nil {
			return err
		}
		if providers[p.ID] {
			return errors.ErrInvalidArgument.New("Provider IDs must be unique names without slashes or whitespace")
		}
		providers[p.ID] = true
		models := make(map[string]bool)
		for _, m := range p.Models {
			if !ValidModelID(m.ID) || models[m.ID] {
				return errors.ErrInvalidArgument.New("Model IDs must be unique names within a provider")
			}
			models[m.ID] = true
			if _, err := resolve(p, m, p.ID+"/"+m.ID, catalogInfoFor(m), false); err != nil {
				return err
			}
		}
	}
	if c.Default != "" {
		_, err := c.Candidates(c.Default, Requirements{Kind: KindLLM})
		return err
	}
	return nil
}

// Validate checks provider connection fields; ModelsConfig resolves and validates models individually.
func (p ProviderConfig) Validate() error {
	if !ValidProviderID(p.ID) {
		return errors.ErrInvalidArgument.New("Provider IDs must be unique names without slashes or whitespace")
	}
	if p.Weight < 0 || p.Weight > 1000000 {
		return errors.ErrInvalidArgument.New("Provider weight must be between 0 and 1000000")
	}
	preset, ok := PresetFor(p.Preset)
	if !ok {
		return errors.ErrInvalidArgument.New("Unknown provider preset")
	}
	if p.Protocol != preset.Protocol {
		return errors.ErrInvalidArgument.New("Provider protocol must match its preset")
	}
	switch p.Compat.ThinkingFormat {
	case "", "thinking-type", "enable-thinking", "openrouter":
	default:
		return errors.ErrInvalidArgument.New("Unsupported thinkingFormat")
	}
	if !validReasoning(p.Compat.DefaultReasoning) {
		return errors.ErrInvalidArgument.New("Default reasoning must be off, minimal, low, medium, high, xhigh or max")
	}
	switch p.Compat.SchemaMode {
	case "", "native", "tool", "prompt":
	default:
		return errors.ErrInvalidArgument.New("Default schemaMode must be native, tool or prompt")
	}
	u, err := url.Parse(p.BaseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return errors.ErrInvalidArgument.New("Provider baseURL must be an HTTP URL without credentials, query or fragment")
	}
	for _, h := range p.Headers {
		if !validHeader(h) {
			return errors.ErrInvalidArgument.New("Provider headers must be valid non-credential HTTP headers")
		}
	}
	return nil
}

// Resolve validates a reference and returns the first executable candidate without changing routing state.
func (c ModelsConfig) Resolve(ref string) (ResolvedModel, error) {
	candidates, err := c.Candidates(ref, Requirements{})
	if err != nil {
		return ResolvedModel{}, err
	}
	return candidates[0], nil
}

// Candidates collects executable connections satisfying declared capability requirements without networking or weight selection.
// Exact bare model IDs take precedence over explicit providerID/modelID references; a ref is split on the first slash
// only when no configured provider declares m.ID == ref and the prefix matches an existing configured provider ID.
// If all matching connections are rejected, the error identifies the first one and the reason.
func (c ModelsConfig) Candidates(ref string, needs Requirements) ([]ResolvedModel, error) {
	ref = cmp.Or(ref, c.Default)
	if !ValidModelID(ref) {
		return nil, errors.ErrInvalidArgument.New("A configured model ID or provider/model reference is required")
	}
	hasExactModel := false
	for _, p := range c.Providers {
		if slices.ContainsFunc(p.Models, func(m ModelConfig) bool { return m.ID == ref }) {
			hasExactModel = true
			break
		}
	}
	qualified := false
	provider := ""
	model := ref
	if !hasExactModel {
		if pID, rest, hasSlash := strings.Cut(ref, "/"); hasSlash && ValidProviderID(pID) && ValidModelID(rest) {
			if slices.ContainsFunc(c.Providers, func(p ProviderConfig) bool { return p.ID == pID }) {
				qualified = true
				provider = pID
				model = rest
			}
		}
	}
	result := []ResolvedModel{}
	rejected := ""
	for _, p := range c.Providers {
		if p.Disabled || qualified && p.ID != provider || !qualified && p.Weight == 0 {
			continue
		}
		for _, m := range p.Models {
			if m.ID != model {
				continue
			}
			resolved, err := resolve(p, m, ref, catalogInfoFor(m), true)
			reason := ""
			switch {
			case err != nil:
				reason = errors.Describe(err).Detail
			case needs.Kind != "" && resolved.Info.Kind != needs.Kind:
				reason = "model kind is not " + needs.Kind
			case needs.Tools && !resolved.Info.ToolCalling:
				reason = "tool calling is required but the model does not declare it; set toolCalling on the model or remove tools"
			case needs.Input != "" && !resolved.Info.Accepts(needs.Input):
				reason = "input " + needs.Input + " is not in the model inputModalities"
			}
			if reason != "" {
				if rejected == "" {
					rejected = p.ID + "/" + m.ID + ": " + reason
				}
				continue
			}
			result = append(result, resolved)
		}
	}
	if len(result) == 0 {
		if rejected != "" {
			return nil, errors.ErrNotFound.New("No enabled provider can run this model; " + rejected)
		}
		return nil, errors.ErrNotFound.New("No enabled provider with routing weight declares this model")
	}
	return result, nil
}

// Info returns built-in model data; unknown models have only an ID.
func Info(id string) ModelInfo {
	for _, known := range knownModels {
		if known.ID == id {
			known.InputModalities = slices.Clone(known.InputModalities)
			known.ReasoningLevels = slices.Clone(known.ReasoningLevels)
			return known
		}
	}
	return ModelInfo{ID: id, Name: id}
}

// catalogInfoFor resolves built-in model metadata by exact logical ID first, falling back to
// CatalogMatch on upstreamModelID (or logical ID) so aliased/multi-segment gateway IDs inherit
// verified catalog capabilities without guessing on truly unknown models.
func catalogInfoFor(m ModelConfig) ModelInfo {
	info := Info(m.ID)
	if info.Kind == "" {
		if matched, ok := CatalogMatch(cmp.Or(m.ForwardID, m.ID)); ok {
			return matched
		}
		if m.ForwardID != "" && m.ForwardID != m.ID {
			if matched, ok := CatalogMatch(m.ID); ok {
				return matched
			}
		}
	}
	return info
}

// ProviderModel returns effective data for a connection, allowing incomplete data for catalog display.
func (c ModelsConfig) ProviderModel(p ProviderConfig, m ModelConfig) (ResolvedModel, error) {
	return resolve(p, m, m.ID, catalogInfoFor(m), false)
}

// ResolveProviderModel resolves a specific provider and exact model ID for execution without string-splitting ref.
// Explicit selection allows weight==0 providers and, when allowDisabled is true, disabled providers (for diagnostics).
func (c ModelsConfig) ResolveProviderModel(providerID, modelID string, allowDisabled bool) (ResolvedModel, error) {
	if !ValidProviderID(providerID) || !ValidModelID(modelID) {
		return ResolvedModel{}, errors.ErrInvalidArgument.New("Invalid model or provider ID")
	}
	for _, p := range c.Providers {
		if p.ID != providerID {
			continue
		}
		if p.Disabled && !allowDisabled {
			return ResolvedModel{}, errors.ErrNotFound.New("No enabled provider with routing weight declares this model")
		}
		for _, m := range p.Models {
			if m.ID != modelID {
				continue
			}
			resolved, err := resolve(p, m, providerID+"/"+modelID, catalogInfoFor(m), true)
			if err != nil {
				return ResolvedModel{}, errors.ErrNotFound.New("No enabled provider can run this model; " + p.ID + "/" + m.ID + ": " + errors.Describe(err).Detail)
			}
			return resolved, nil
		}
		break
	}
	return ResolvedModel{}, errors.ErrNotFound.New("No enabled provider with routing weight declares this model")
}

// canonicalReasoningLevels orders Morning's 7-level wire reasoning vocabulary weakest-first.
var canonicalReasoningLevels = []string{"off", "minimal", "low", "medium", "high", "xhigh", "max"}

// defaultAssumedReasoningLevels is the legacy 4-level fallback for thinking models without declared levels.
var defaultAssumedReasoningLevels = []string{"off", "low", "medium", "high"}

func reasoningRank(level string) int {
	return slices.Index(canonicalReasoningLevels, level)
}

func sortReasoningLevels(levels []string) {
	slices.SortFunc(levels, func(a, b string) int {
		return cmp.Compare(reasoningRank(a), reasoningRank(b))
	})
}

// ValidReasoning reports whether level is an accepted unified reasoning level (including empty for default).
func ValidReasoning(level string) bool {
	if level == "" {
		return true
	}
	return reasoningRank(level) >= 0
}

func validReasoning(level string) bool {
	return ValidReasoning(level)
}

// NormalizeReasoningLevel maps upstream/catalog effort aliases (none->off, light->low, extra_high->xhigh)
// into Morning's 7-level wire vocabulary, dropping non-wire modes such as ultra and persistent.
func NormalizeReasoningLevel(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "off", "none":
		return "off", true
	case "minimal":
		return "minimal", true
	case "low", "light":
		return "low", true
	case "medium":
		return "medium", true
	case "high":
		return "high", true
	case "xhigh", "extra_high":
		return "xhigh", true
	case "max":
		return "max", true
	default:
		return "", false
	}
}

// NormalizeReasoningLevels normalizes, deduplicates, and sorts a list of reasoning levels weakest-first,
// dropping unrecognized entries such as ultra or persistent.
func NormalizeReasoningLevels(raw []string) []string {
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		norm, ok := NormalizeReasoningLevel(item)
		if ok && !slices.Contains(out, norm) {
			out = append(out, norm)
		}
	}
	if len(out) == 0 {
		return nil
	}
	sortReasoningLevels(out)
	return out
}

// NearestReasoningLevel returns the supported level closest to want in canonical rank order
// (off:0, minimal:1, low:2, medium:3, high:4, xhigh:5, max:6), breaking ties toward the higher rank.
// It never auto-downgrades to "off" unless want == "off"; if supported contains only "off" and want != "off",
// or if supported is empty or want is invalid, it returns "".
func NearestReasoningLevel(want string, supported []string) string {
	at := reasoningRank(want)
	if at < 0 || len(supported) == 0 {
		return ""
	}
	if slices.Contains(supported, want) {
		return want
	}
	best := ""
	bestDist := len(canonicalReasoningLevels) + 1
	bestRank := -1
	for _, l := range supported {
		rank := reasoningRank(l)
		if rank < 0 || (l == "off" && want != "off") {
			continue
		}
		dist := rank - at
		if dist < 0 {
			dist = -dist
		}
		if dist < bestDist || (dist == bestDist && rank > bestRank) {
			best, bestDist, bestRank = l, dist, rank
		}
	}
	return best
}

func hasExplicitFastParam(params []ModelParameter) bool {
	for _, param := range params {
		switch param.Name {
		case "service_tier", "speed":
			return true
		}
	}
	return false
}

// ApplyExecutionPreferences applies reasoning and fast-mode execution preferences onto a resolved model.
func ApplyExecutionPreferences(m ResolvedModel, prefs ExecutionPreferences) ResolvedModel {
	m = applyReasoning(m, prefs.Reasoning, prefs.OverrideReasoning)
	return applyFast(m, prefs.Fast)
}

// ApplyChatFast applies an explicit Chat fast-mode preference onto a resolved model.
// Fast is enabled only when on is true, the resolved connection supports fast mode (m.Info.Fast),
// and no explicit service_tier or speed provider parameter is already configured.
func ApplyChatFast(m ResolvedModel, on bool) ResolvedModel {
	return applyFast(m, on)
}

func applyFast(m ResolvedModel, on bool) ResolvedModel {
	if !on {
		m.Fast = false
		return m
	}
	if !m.Info.Fast {
		zlog.Debug().
			Str("event", "fast_skipped").
			Str("reason", "model_not_fast").
			Str("modelID", m.ModelID).
			Str("forwardID", m.ForwardID).
			Msg("Skipped fast mode because connection does not support fast mode")
		m.Fast = false
		return m
	}
	if hasExplicitFastParam(m.Parameters) {
		zlog.Debug().
			Str("event", "fast_skipped").
			Str("reason", "explicit_provider_parameter").
			Str("modelID", m.ModelID).
			Str("forwardID", m.ForwardID).
			Msg("Skipped fast mode because explicit provider speed parameter is set")
		m.Fast = false
		return m
	}
	m.Fast = true
	return m
}

func protocolSupportsFast(protocol string) bool {
	switch protocol {
	case ProtocolResponses, ProtocolCompletions, ProtocolAnthropic:
		return true
	default:
		return false
	}
}

func hasExplicitReasoningParam(params []ModelParameter) bool {
	for _, param := range params {
		switch param.Name {
		case "reasoning", "thinking", "reasoning_effort", "enable_thinking", "thinkingConfig":
			return true
		}
	}
	return false
}

// ApplyChatReasoning applies an explicit Chat reasoning level override onto a resolved model.
// Unlike ApplyDefaultReasoning, a valid non-empty level overrides any provider/model preset m.Reasoning.
func ApplyChatReasoning(m ResolvedModel, level string) ResolvedModel {
	return applyReasoning(m, level, true)
}

// ApplyDefaultReasoning applies a default reasoning level onto a resolved model when the model and provider
// did not specify an explicit reasoning level or provider reasoning parameters, and the model supports thinking.
func ApplyDefaultReasoning(m ResolvedModel, level string) ResolvedModel {
	return applyReasoning(m, level, false)
}

func applyReasoning(m ResolvedModel, level string, override bool) ResolvedModel {
	if level == "" || !validReasoning(level) {
		return m
	}
	if !override && m.Reasoning != "" {
		return m
	}
	if hasExplicitReasoningParam(m.Parameters) {
		zlog.Debug().
			Str("event", "reasoning_skipped").
			Str("reason", "explicit_provider_parameter").
			Bool("override", override).
			Str("modelID", m.ModelID).
			Str("forwardID", m.ForwardID).
			Str("requested", level).
			Msg("Skipped reasoning preference because explicit provider reasoning parameter is set")
		return m
	}
	if !m.Info.Thinking {
		zlog.Debug().
			Str("event", "reasoning_skipped").
			Str("reason", "model_not_thinking").
			Bool("override", override).
			Str("modelID", m.ModelID).
			Str("forwardID", m.ForwardID).
			Str("requested", level).
			Msg("Skipped reasoning preference because model does not support thinking")
		return m
	}
	if len(m.Info.ReasoningLevels) > 0 {
		fitted := NearestReasoningLevel(level, m.Info.ReasoningLevels)
		if fitted == "" {
			zlog.Debug().
				Str("event", "reasoning_skipped").
				Str("reason", "no_matching_level").
				Bool("override", override).
				Str("modelID", m.ModelID).
				Str("forwardID", m.ForwardID).
				Str("requested", level).
				Msg("Skipped reasoning preference because no supported level matches")
			return m
		}
		if fitted != level {
			zlog.Debug().
				Str("event", "reasoning_fitted").
				Bool("override", override).
				Str("modelID", m.ModelID).
				Str("forwardID", m.ForwardID).
				Str("requested", level).
				Str("fitted", fitted).
				Msg("Fitted reasoning level to nearest model-supported effort")
		}
		level = fitted
	}
	if m.Protocol == ProtocolAnthropic && level != "off" && !claudeUsesAdaptiveThinking(m.ForwardID) && m.OutputLimit() < 2048 {
		zlog.Debug().
			Str("event", "reasoning_skipped").
			Str("reason", "anthropic_output_limit_too_small").
			Bool("override", override).
			Str("modelID", m.ModelID).
			Str("forwardID", m.ForwardID).
			Str("requested", level).
			Msg("Skipped reasoning preference because Anthropic output limit is below 2048")
		return m
	}
	m.Reasoning = level
	if level != "off" && m.SchemaMode == "tool" && (m.Protocol == ProtocolAnthropic || m.Compat.ThinkingNoForcedTool) {
		m.SchemaMode = "prompt"
	}
	return m
}

// ValidProviderID validates single-segment provider reference names: ASCII [A-Za-z0-9._-]+,
// disallowing empty strings, leading '.' or '-', '..', slashes, colons, '@', whitespace, and control characters.
func ValidProviderID(id string) bool {
	if id == "" || id[0] == '.' || id[0] == '-' || strings.Contains(id, "..") {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.') {
			return false
		}
	}
	return true
}

// ValidModelID validates logical model IDs and explicit provider/model references.
// It allows non-empty ASCII [A-Za-z0-9._/:@-] and rejects leading, trailing, or consecutive slashes
// as well as any slash-separated segment equal to "." or "..".
func ValidModelID(id string) bool {
	if id == "" || id[0] == '/' || id[len(id)-1] == '/' {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
			c == '.' || c == '_' || c == '/' || c == ':' || c == '@' || c == '-') {
			return false
		}
	}
	for seg := range strings.SplitSeq(id, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

// resolve builds a snapshot independent of mutable configuration. Missing catalog entries use their kind's defaults.
// A missing context window uses the default even for cataloged models. Only System One accepts decision models and it requires that kind.
// Explicit reasoning parameters override the preset level and cannot accompany a configured level. Messages disallows forced tools with extended thinking.
func resolve(p ProviderConfig, m ModelConfig, ref string, info ModelInfo, executable bool) (ResolvedModel, error) {
	assumed := map[string]bool{}
	if info.Kind == "" {
		name := info.Name
		info = UnknownModel
		if m.Kind == KindDecision {
			info = UnknownDecision
		}
		info.Name = name
		info.InputModalities = slices.Clone(info.InputModalities)
		for _, f := range AssumedFields {
			assumed[f] = true
		}
	}
	info.ID = m.ID
	info.Name = cmp.Or(m.Name, info.Name, m.ID)
	info.Kind = cmp.Or(m.Kind, info.Kind, KindLLM)
	switch {
	case m.ContextWindow != 0:
		info.ContextWindow = m.ContextWindow
		delete(assumed, "contextWindow")
	case info.ContextWindow == 0:
		info.ContextWindow = UnknownModel.ContextWindow
		assumed["contextWindow"] = true
	}
	if m.Thinking != nil {
		info.Thinking = *m.Thinking
		delete(assumed, "thinking")
	}
	hasReasoningLevelsOverride := m.ReasoningLevels != nil && len(*m.ReasoningLevels) > 0
	if hasReasoningLevelsOverride {
		levels := make([]string, 0, len(*m.ReasoningLevels))
		for _, l := range *m.ReasoningLevels {
			if l == "" || !ValidReasoning(l) {
				return ResolvedModel{}, errors.ErrInvalidArgument.New("Unsupported reasoning level in model reasoningLevels")
			}
			if !slices.Contains(levels, l) {
				levels = append(levels, l)
			}
		}
		sortReasoningLevels(levels)
		info.ReasoningLevels = levels
		delete(assumed, "reasoningLevels")
	}
	if !info.Thinking {
		info.ReasoningLevels = nil
		delete(assumed, "reasoningLevels")
	} else {
		if !hasReasoningLevelsOverride {
			if len(info.ReasoningLevels) > 0 {
				info.ReasoningLevels = slices.Clone(info.ReasoningLevels)
				delete(assumed, "reasoningLevels")
			} else {
				info.ReasoningLevels = slices.Clone(defaultAssumedReasoningLevels)
				assumed["reasoningLevels"] = true
			}
		}
		if p.Protocol == ProtocolCompletions && p.Compat.ThinkingFormat == "thinking-type" {
			info.ReasoningLevels = []string{"off", "high"}
		}
	}
	if m.Fast != nil {
		info.Fast = *m.Fast
		delete(assumed, "fast")
	}
	if !protocolSupportsFast(p.Protocol) {
		info.Fast = false
		delete(assumed, "fast")
	}
	if m.InputModalities != nil {
		info.InputModalities = slices.Clone(*m.InputModalities)
		delete(assumed, "inputModalities")
	}
	if m.Streaming != nil {
		info.Streaming = *m.Streaming
		delete(assumed, "streaming")
	}
	if m.ToolCalling != nil {
		info.ToolCalling = *m.ToolCalling
		delete(assumed, "toolCalling")
	}
	info.Assumed = []string{}
	for _, f := range AssumedFields {
		if assumed[f] {
			info.Assumed = append(info.Assumed, f)
		}
	}
	if m.CustomTools && p.Protocol != ProtocolResponses && p.Protocol != ProtocolCompletions {
		return ResolvedModel{}, errors.ErrInvalidArgument.New("Native custom tools require OpenAI Responses or Chat Completions")
	}
	if info.Kind != KindLLM && info.Kind != KindDecision {
		return ResolvedModel{}, errors.ErrInvalidArgument.New("Model kind must be llm or decision")
	}
	if (info.Kind == KindDecision) != (p.Protocol == ProtocolSystemOne) {
		return ResolvedModel{}, errors.ErrInvalidArgument.New("Decision models require the systemone protocol, and systemone providers accept only decision models")
	}
	if info.ContextWindow < 0 || executable && info.ContextWindow == 0 {
		return ResolvedModel{}, errors.ErrInvalidArgument.New("Model contextWindow must be positive")
	}
	if executable {
		if preset, _ := PresetFor(p.Preset); preset.KeyRequired && !p.HasKey {
			return ResolvedModel{}, errors.ErrInvalidArgument.New("Provider requires an API key")
		}
	}
	if m.MaxOutputTokens < 0 {
		return ResolvedModel{}, errors.ErrInvalidArgument.New("Model maxOutputTokens must not be negative")
	}
	info.MaxOutputTokens = cmp.Or(m.MaxOutputTokens, info.MaxOutputTokens)
	explicitSchemaMode := cmp.Or(m.SchemaMode, p.Compat.SchemaMode)
	schemaMode := cmp.Or(explicitSchemaMode, defaultSchemaMode(p.Protocol, info))
	switch schemaMode {
	case "native", "prompt":
	case "tool":
		if executable && !info.ToolCalling {
			return ResolvedModel{}, errors.ErrInvalidArgument.New("Model schemaMode tool requires tool calling")
		}
	default:
		return ResolvedModel{}, errors.ErrInvalidArgument.New("Model schemaMode must be native, tool or prompt")
	}
	if schemaMode == "native" && p.Protocol == ProtocolAnthropic {
		return ResolvedModel{}, errors.ErrInvalidArgument.New("anthropic-messages has no native schema; use tool or prompt")
	}
	if !validReasoning(m.Reasoning) {
		return ResolvedModel{}, errors.ErrInvalidArgument.New("Model reasoning must be off, minimal, low, medium, high, xhigh or max")
	}
	reasoning := cmp.Or(m.Reasoning, p.Compat.DefaultReasoning)
	for _, modality := range inputModalitiesOf(m.InputModalities) {
		if !SupportedInputModality(modality) {
			return ResolvedModel{}, errors.ErrInvalidArgument.New("Unsupported input modality in model inputModalities")
		}
	}
	seen := make(map[string]bool)
	for _, param := range m.Parameters {
		if seen[param.Name] || !param.Value.IsValid() {
			return ResolvedModel{}, errors.ErrInvalidArgument.New("Model parameters must have unique names and valid JSON values")
		}
		seen[param.Name] = true
		if !slices.Contains(protocolParameters(p.Protocol), param.Name) {
			return ResolvedModel{}, errors.ErrInvalidArgument.New("Unsupported model parameter")
		}
	}
	if seen["reasoning"] || seen["thinking"] || seen["reasoning_effort"] || seen["enable_thinking"] || seen["thinkingConfig"] {
		if m.Reasoning != "" {
			return ResolvedModel{}, errors.ErrInvalidArgument.New("Use either reasoning or provider reasoning parameters, not both")
		}
		reasoning = ""
	}
	if p.Protocol == ProtocolAnthropic && schemaMode == "tool" && (reasoning != "" && reasoning != "off" || anthropicThinking(m.Parameters)) {
		if explicitSchemaMode == "" {
			schemaMode = "prompt"
		} else {
			return ResolvedModel{}, errors.ErrInvalidArgument.New("anthropic-messages cannot force the schema tool while reasoning is enabled; use prompt")
		}
	}
	if p.Compat.ThinkingNoForcedTool && schemaMode == "tool" && openAIThinking(reasoning, m.Parameters) {
		if explicitSchemaMode == "" {
			schemaMode = "prompt"
		} else {
			return ResolvedModel{}, errors.ErrInvalidArgument.New("This provider cannot force the schema tool while thinking is enabled; use native or turn reasoning off")
		}
	}
	resolved := ResolvedModel{CustomTools: m.CustomTools, ModelID: ref, ProviderID: p.ID, Protocol: p.Protocol, Compat: p.Compat, BaseURL: p.BaseURL, Headers: p.Headers, ForwardID: cmp.Or(m.ForwardID, m.ID), Info: info, SchemaMode: schemaMode, Reasoning: reasoning, Parameters: m.Parameters}
	data, err := json.Marshal(resolved)
	if err != nil {
		return ResolvedModel{}, err
	}
	var snapshot ResolvedModel
	err = json.Unmarshal(data, &snapshot)
	return snapshot, err
}

// anthropicThinking reports whether explicit thinking parameters enable extended thinking; only type=disabled means disabled.
func anthropicThinking(params []ModelParameter) bool {
	for _, param := range params {
		if param.Name != "thinking" {
			continue
		}
		var v struct {
			Type string `json:"type"`
		}
		return json.Unmarshal(param.Value, &v) != nil || v.Type != "disabled"
	}
	return false
}

// openAIThinking reports whether a Completions/Responses request enables thinking. Explicit reasoning parameters take precedence:
// thinking.type=disabled, reasoning_effort=none, reasoning.effort=none, reasoning.enabled=false, and enable_thinking=false disable it;
// without explicit parameters, use the unified level; empty means provider default and is treated as enabled.
func openAIThinking(level string, params []ModelParameter) bool {
	explicit, enabled := false, false
	for _, param := range params {
		var on bool
		switch param.Name {
		case "thinking":
			var v struct {
				Type string `json:"type"`
			}
			on = json.Unmarshal(param.Value, &v) != nil || v.Type != "disabled"
		case "reasoning_effort":
			var v string
			on = json.Unmarshal(param.Value, &v) != nil || v != "none"
		case "reasoning":
			var v struct {
				Effort  string `json:"effort"`
				Enabled *bool  `json:"enabled"`
			}
			on = json.Unmarshal(param.Value, &v) != nil || v.Effort != "none" && (v.Enabled == nil || *v.Enabled)
		case "enable_thinking":
			var v bool
			on = json.Unmarshal(param.Value, &v) != nil || v
		default:
			continue
		}
		explicit = true
		enabled = enabled || on
	}
	if explicit {
		return enabled
	}
	return level != "off"
}

// defaultSchemaMode infers structured output mode from protocol and known capabilities.
// Uncataloged LLMs assume native schema support except on Messages. Without native support, tool calling takes precedence over prompting.
func defaultSchemaMode(protocol string, info ModelInfo) string {
	if protocol == ProtocolAnthropic {
		if info.ToolCalling {
			return "tool"
		}
		return "prompt"
	}
	switch {
	case info.StructuredOutput:
		return "native"
	case info.ToolCalling:
		return "tool"
	}
	return "prompt"
}

// protocolParameters lists provider parameter names each protocol allows passing through directly.
func protocolParameters(kind string) []string {
	switch kind {
	case ProtocolResponses:
		return []string{"temperature", "top_p", "reasoning", "thinking", "service_tier", "text"}
	case ProtocolCompletions:
		return []string{"temperature", "top_p", "service_tier", "reasoning_effort", "thinking", "enable_thinking", "thinking_budget", "reasoning"}
	case ProtocolAnthropic:
		return []string{"temperature", "top_p", "top_k", "thinking"}
	case ProtocolGemini:
		return []string{"temperature", "topP", "topK", "thinkingConfig"}
	}
	return nil
}

func validName(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.') {
			return false
		}
	}
	return true
}

func validHeader(h Header) bool {
	if h.Name == "" || strings.ContainsAny(h.Value, "\r\n") {
		return false
	}
	for _, r := range h.Name {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("!#$%&'*+-.^_`|~", r)) {
			return false
		}
	}
	switch http.CanonicalHeaderKey(h.Name) {
	case "Cookie", "Set-Cookie", "Content-Length", "Host", "Content-Type", "Accept", "Anthropic-Version":
		return false
	}
	name := strings.ToLower(h.Name)
	for _, credential := range []string{"auth", "api-key", "apikey", "token", "secret"} {
		if strings.Contains(name, credential) {
			return false
		}
	}
	return true
}

// Validate checks additional header syntax; credentials use separate references and must not enter execution snapshots.
// Additional headers appear in API output and cannot override headers owned by the protocol adapter.
func (h Header) Validate() error {
	if !validHeader(h) {
		return errors.ErrInvalidArgument.New("Invalid non-credential HTTP header")
	}
	return nil
}
