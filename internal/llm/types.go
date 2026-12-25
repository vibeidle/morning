// Package llm resolves models and calls protocols without reading application databases or retrying automatically.
package llm

import (
	"encoding/json/jsontext"
	"strings"
)

// Tool describes a function the model may request, without carrying execution permissions or implementations.
type Tool struct {
	// Kind is function (also the zero value) or custom.
	Kind string `json:"kind,omitempty"`
	// Format describes custom text; nil means unconstrained text.
	Format *ToolFormat `json:"format,omitempty"`
	// Name is the tool's semantic ID.
	Name string `json:"name"`
	// Description is the tool's purpose.
	Description string `json:"description"`
	// Parameters is the argument JSON Schema.
	Parameters jsontext.Value `json:"parameters,omitzero"`
}

// Request is a resolved model call; Messages contains protocol-neutral messages, and adapters encode wire protocols.
type Request struct {
	// TextTool explicitly enables one selected custom editor for assistant-text transport when native custom is unsupported.
	TextTool string
	// TextToolAmbiguous blocks execution when multiple activated editors accept the same envelope.
	TextToolAmbiguous bool
	// Media describes outgoing media transport for this call, used only for recording and not sent to providers.
	Media []MediaTransfer
	// Model contains frozen connection and capability data without plaintext credentials.
	Model ResolvedModel
	// Instructions contains the current system instructions.
	Instructions string
	// Messages is the ordered conversation; the caller maintains tool call/result pairing.
	Messages []Message
	// Truncated lists indexes of host-truncated Messages, used only for execution records and not sent to providers.
	Truncated []int
	// Tools lists functions the model may request in this call.
	Tools []Tool
	// DisableTools requests only final content, retaining tool definitions and existing call context while forbidding new calls.
	DisableTools bool
	// OutputSchema is the optional final result JSON Schema.
	OutputSchema jsontext.Value `json:",omitzero"`
	// Strict requests provider strict constrained decoding for structured output; it applies only to OpenAI protocols in native/tool modes,
	// using non-strict output when the schema cannot be converted. Model.Info.Streaming determines streaming, not the request.
	Strict bool
	// CacheKey is an optional stable prompt-cache routing key (for example a session or automation identifier).
	CacheKey string `json:"cacheKey,omitempty"`
	// MaxOutputTokens optionally enforces a per-call output token ceiling sent to the provider wire protocol.
	MaxOutputTokens int64 `json:"maxOutputTokens,omitempty"`
}

// ToolCall is a model-requested call; Arguments retains raw JSON without executing early.
type ToolCall struct {
	// Kind distinguishes JSON function arguments from custom input.
	Kind string `json:"kind,omitempty"`
	// Input retains custom input exactly as received, including newlines.
	Input string `json:"input,omitempty"`
	// Transport is the actual custom wire protocol or assistant_text, never inferred during replay.
	Transport string `json:"transport,omitempty"`
	// ID is the provider call identifier, or a host-generated identity for assistant-text transport; it is not an execution record ID.
	ID string `json:"id"`
	// Name is the semantic tool name.
	Name string `json:"name"`
	// Arguments is the function argument object.
	Arguments jsontext.Value `json:"arguments,omitzero"`
}

// Response retains actual provider output; failures may still return received partial content.
type Response struct {
	// ID is the provider response identifier.
	ID string
	// Model is the actual model reported by the provider.
	Model string
	// Status is completed, incomplete, failed, or interrupted.
	Status string
	// Text is user-facing content, excluding reasoning.
	// For structured output, DropOptionalNulls normalizes Text using the original schema. Message retains the model's raw output.
	Text string
	// Message is this call's assistant output; interruptions retain only received content, and incomplete calls have no ToolCall and cannot replay.
	Message Message
	// ToolCalls contains fully parsed function calls; they must not execute when an error is returned.
	ToolCalls []ToolCall
	// HostFeedback is non-executing raw-envelope validation feedback, recorded separately from user input and tool results.
	HostFeedback string
	// Usage is normalized usage; nil when not returned.
	Usage *Usage
	// Metadata is the response envelope without content, retaining raw usage for call records.
	Metadata jsontext.Value
}

// StructuredOutput returns the final JSON for schema validation after recording the original response.
func (r *Response) StructuredOutput() (jsontext.Value, error) {
	if strings.Contains(r.Text, `\u0000`) {
		decoder := jsontext.NewDecoder(strings.NewReader(r.Text), jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
		for {
			token, err := decoder.ReadToken()
			if err != nil {
				break
			}
			if token.Kind() == '"' && strings.ContainsRune(token.String(), 0) {
				path := decoder.StackPointer()
				kind, length := decoder.StackIndex(decoder.StackDepth())
				if kind == '{' && length%2 == 1 {
					return nil, ErrOutputSchema.Newf("Structured output contains U+0000 in a key at JSON pointer %q. Remove it.", path.Parent())
				}
				return nil, ErrOutputSchema.Newf("Structured output contains U+0000 at JSON pointer %q. Remove it.", path)
			}
		}
	}
	return jsontext.Value(r.Text), nil
}

// Usage is normalized token usage; unreported fields are 0.
type Usage struct {
	// Input is all input, including cache hits and writes.
	Input int64 `json:"input"`
	// Output is all output, including reasoning.
	Output int64 `json:"output"`
	// CacheRead is the cache-hit portion of Input.
	CacheRead int64 `json:"cacheRead"`
	// CacheWrite is the cache-write portion of Input.
	CacheWrite int64 `json:"cacheWrite"`
	// Reasoning is the reasoning portion of Output.
	Reasoning int64 `json:"reasoning"`
	// Total is the provider-reported total, or Input+Output when unreported.
	Total int64 `json:"total"`
}

// AddUsage sums src into dst without mutating src, computing Total from Input+Output when unreported.
func AddUsage(dst, src *Usage) *Usage {
	if src == nil {
		return dst
	}
	srcTotal := src.Total
	if srcTotal == 0 {
		srcTotal = src.Input + src.Output
	}
	if dst == nil {
		cp := *src
		cp.Total = srcTotal
		return &cp
	}
	dst.Input += src.Input
	dst.Output += src.Output
	dst.CacheRead += src.CacheRead
	dst.CacheWrite += src.CacheWrite
	dst.Reasoning += src.Reasoning
	dst.Total += srcTotal
	return dst
}

// Delta event types; tool_call only indicates the first appearance of a tool call block and has no incremental text.
const (
	// EventTextDelta is a text delta.
	EventTextDelta = "text_delta"
	// EventReasoningDelta is a readable reasoning delta.
	EventReasoningDelta = "reasoning_delta"
	// EventToolCall is the first appearance of a tool call block.
	EventToolCall = "tool_call"
)

// Event is a received content block delta; Index assigned on first appearance correlates deltas for the same block.
type Event struct {
	// Type is text_delta, reasoning_delta, or tool_call.
	Type string
	// Index is the projected index assigned on first appearance; skipped blocks such as empty text or unreadable reasoning receive none.
	Index int
	// Kind is text, reasoning, or tool_call.
	Kind string
	// Delta is a text or reasoning delta; empty for tool_call.
	Delta string
}
