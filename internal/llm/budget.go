package llm

import (
	"encoding/json/v2"
	"unicode"

	"github.com/vibeidle/morning/pkg/errors"
)

// EstimateTokens estimates text using character weights, not a provider tokenizer or billing usage.
// ASCII uses 0.5 and CJK 1.5: chat inputs include dense JSON, dates and IDs,
// for which prose-oriented four-characters-per-token estimates undercount.
func EstimateTokens(text string) int64 {
	// Accumulate tenths of a token so JSON object key order cannot change floating-point rounding,
	// which could make material that just fit during binary-search chunking exceed the budget when recalculated at enqueue time.
	var weight int64
	for _, r := range text {
		switch {
		case unicode.IsSpace(r):
			weight++
		case r < unicode.MaxASCII+1:
			weight += 5
		case unicode.In(r, unicode.Han, unicode.Hangul, unicode.Hiragana, unicode.Katakana):
			weight += 15
		default:
			weight += 20
		}
	}
	if weight == 0 {
		return 0
	}
	return weight*102/1000 + 1
}

// AnalysisInputLimit leaves room for existing knowledge, corrections and output.
// 128K includes models advertised with either 128000 or 131072 tokens.
func (m ModelInfo) AnalysisInputLimit() int64 {
	percent := int64(80)
	if m.ContextWindow > 128*1024 {
		percent = 60
	}
	return m.ContextWindow/100*percent + m.ContextWindow%100*percent/100
}

// OutputLimit returns the known single-call limit, or zero when only the provider knows it.
func (m ResolvedModel) OutputLimit() int64 {
	if m.Protocol == ProtocolAnthropic && m.Info.MaxOutputTokens <= 0 {
		return min(anthropicDefaultMaxTokens, max(1024, m.Info.ContextWindow/10))
	}
	return m.Info.MaxOutputTokens
}

// InputBudget includes instructions, schemas, tools and the encoded conversation.
// The final request retains 10% for output; analysis partitioning uses AnalysisInputLimit.
// Media counts by category, not by URL or base64 length, using the same capability check as egress.
func (r Request) InputBudget() (used, limit int64, err error) {
	if r.Model.Info.ContextWindow <= 0 {
		return 0, 0, errors.ErrInvalidArgument.New("Model context window must be positive")
	}
	if r.Model.Protocol == ProtocolSystemOne {
		raw, err := json.Marshal(struct {
			Model        string    `json:"model"`
			Instructions string    `json:"instructions,omitempty"`
			Messages     []Message `json:"messages,omitempty"`
		}{r.Model.ForwardID, r.Instructions, r.Messages}, json.Deterministic(true))
		if err != nil {
			return 0, 0, err
		}
		return EstimateTokens(string(raw)), r.Model.Info.ContextWindow - r.Model.Info.ContextWindow/10, nil
	}
	_, _, fields, err := encode(r, true)
	if err != nil {
		return 0, 0, err
	}
	raw, err := json.Marshal(fields)
	if err != nil {
		return 0, 0, err
	}
	var media int64
	for _, m := range r.Messages {
		for _, part := range m.Parts {
			if part.Type == PartMedia && part.Media != nil && part.Unread == "" && protocolSupportsMedia(r.Model.Protocol, part.Media.Media.Type) {
				media += mediaKindTokens(r.Model.Info.mediaBlockType(*part.Media))
			}
		}
	}
	return EstimateTokens(string(raw)) + media, r.Model.Info.ContextWindow - r.Model.Info.ContextWindow/10, nil
}

// InputEstimate breaks down the actual outgoing request estimate, not provider-billed usage.
type InputEstimate struct {
	// Conversation includes encoded conversation text and media placeholder envelopes, excluding media content estimates.
	Conversation int64 `json:"conversation"`
	// Structure includes prompts, Schema, tool definitions, and protocol envelopes outside conversation fields; Completions system prompts count toward Conversation.
	Structure int64 `json:"structure"`
	// Media estimates actually transferable categories without counting URL/base64 length.
	Media int64 `json:"media"`
	// Total matches the input estimate in InputBudget.
	Total int64 `json:"total"`
}

// EstimateInput is only for outgoing observation; windowing hot paths still use InputBudget.
func (r Request) EstimateInput() (InputEstimate, error) {
	total, _, err := r.InputBudget()
	if err != nil {
		return InputEstimate{}, err
	}
	if r.Model.Protocol == ProtocolSystemOne {
		rawMsg, err := json.Marshal(r.Messages, json.Deterministic(true))
		if err != nil {
			return InputEstimate{}, err
		}
		conversation := min(total, EstimateTokens(string(rawMsg)))
		return InputEstimate{Conversation: conversation, Structure: max(0, total-conversation), Total: total}, nil
	}
	p, _, fields, err := encode(r, true)
	if err != nil {
		return InputEstimate{}, err
	}
	raw, err := json.Marshal(fields)
	if err != nil {
		return InputEstimate{}, err
	}
	text := EstimateTokens(string(raw))
	raw, err = json.Marshal(fields[p.conversation()])
	if err != nil {
		return InputEstimate{}, err
	}
	conversation := EstimateTokens(string(raw))
	return InputEstimate{Conversation: conversation, Structure: text - conversation, Media: total - text, Total: total}, nil
}

// MessageTokens estimates one message as encoded for the request's protocol, for trimming decisions.
func (r Request) MessageTokens(m Message) (int64, error) {
	r.Messages = []Message{m}
	r.Instructions, r.Tools, r.OutputSchema = "", nil, nil
	p, _, fields, err := encode(r, true)
	if err != nil {
		return 0, err
	}
	raw, err := json.Marshal(fields[p.conversation()])
	if err != nil {
		return 0, err
	}
	return EstimateTokens(string(raw)), nil
}

// CheckInputBudget rejects oversized requests without truncating original material or retrying.
func (r Request) CheckInputBudget() error {
	used, limit, err := r.InputBudget()
	if err != nil {
		return err
	}
	if used > limit {
		return errors.ErrResourceExhausted.Newf("Estimated model input exceeds budget (%d > %d tokens); reduce input or use a larger context window", used, max(0, limit))
	}
	return nil
}
