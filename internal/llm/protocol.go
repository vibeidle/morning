package llm

import (
	"bufio"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"slices"
	"strings"

	zlog "github.com/rs/zerolog/log"

	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/xlog"
)

// SchemaToolName is the synthetic schemaMode=tool tool; its result becomes final content and is not sent for tool execution.
const SchemaToolName = "final_result"

// schemaToolInstructions asks the model to submit its final result through the synthetic tool.
const schemaToolInstructions = "\nAfter completing any necessary tool calls, submit the final result by calling the final_result tool. Its arguments are the final JSON; do not output the result as body text."

// schemaPromptInstructions asks the model to emit only JSON matching OutputSchema in prompt mode.
const schemaPromptInstructions = "\nAfter completing any necessary tool calls, the final answer must be only a JSON value matching the following JSON Schema. Do not output Markdown, explanatory prefixes or suffixes, or meaningless whitespace.\n"

// toolChoice is the tool selection adapters must express; empty means provider default (automatic).
type toolChoice struct {
	// none forbids new tool calls.
	none bool
	// name forces a call to the specified tool.
	name string
}

// schemaRequest prepares schemaMode=tool by appending a synthetic tool and forcing it when only a final result is requested.
// Adapters encode the returned choice; other modes forbid calls only when DisableTools is set.
// The synthetic tool carries the original schema. Only OpenAI adapters apply strictOutput.
func schemaRequest(r Request) (Request, toolChoice, error) {
	if len(r.OutputSchema) == 0 || r.Model.SchemaMode != "tool" {
		return r, toolChoice{none: r.DisableTools}, nil
	}
	if slices.ContainsFunc(r.Tools, func(t Tool) bool { return t.Name == SchemaToolName }) {
		return r, toolChoice{}, errors.ErrInvalidArgument.New("Tool name final_result is reserved for structured output")
	}
	r.Tools = append(slices.Clone(r.Tools), Tool{Name: SchemaToolName, Description: "Submit the final result.", Parameters: r.OutputSchema})
	r.Instructions += schemaToolInstructions
	choice := toolChoice{}
	if r.DisableTools || len(r.Tools) == 1 {
		choice.name = SchemaToolName
	}
	return r, choice, nil
}

// schemaPrompt appends JSON Schema instructions for schemaMode=prompt after prepareTools so prompt schemas remain at the end of instructions.
func schemaPrompt(r Request) Request {
	if len(r.OutputSchema) > 0 && r.Model.SchemaMode == "prompt" {
		r.Instructions += schemaPromptInstructions + string(r.OutputSchema)
	}
	return r
}

// isSchemaTool reports whether t is the synthetic schemaMode=tool result tool; schemaRequest already rejects business tools with the same name.
func isSchemaTool(r Request, t Tool) bool {
	return t.Name == SchemaToolName && r.Model.SchemaMode == "tool" && len(r.OutputSchema) > 0
}

// strictOutput returns the outgoing result schema and strict flag: when business logic requires strict and conversion to the OpenAI subset is possible, send the conversion;
// otherwise, send the original schema without strict. Only OpenAI adapters call it; the host always validates against the original schema.
func strictOutput(r Request) (jsontext.Value, bool) {
	if !r.Strict {
		return r.OutputSchema, false
	}
	converted, err := StrictSchema(r.OutputSchema)
	if err != nil {
		xlog.WithError(zlog.Warn().Str("model", r.Model.ModelID).Str("protocol", r.Model.Protocol), err).Msg("Strict JSON schema conversion failed; falling back to non-strict output")
		return r.OutputSchema, false
	}
	return converted, true
}

// schemaResponse converts synthetic tool calls to final content. When other calls coexist, execute those tools first and defer the result to the next round.
// Dropping a synthetic call can remove a signature for the entire round. The remaining calls then replay from their neutral representation.
func schemaResponse(r Request, response Response) Response {
	if len(r.OutputSchema) == 0 || r.Model.SchemaMode != "tool" {
		return response
	}
	var final *ToolCall
	calls := response.ToolCalls[:0:0]
	for _, call := range response.ToolCalls {
		if call.Name == SchemaToolName {
			final = &call
		} else {
			calls = append(calls, call)
		}
	}
	if final == nil {
		return response
	}
	parts := make([]Part, 0, len(response.Message.Parts))
	dropped := false
	for _, p := range response.Message.Parts {
		if p.Type != PartToolCall || p.ToolCall == nil || p.ToolCall.Name != SchemaToolName {
			parts = append(parts, p)
			continue
		}
		dropped = dropped || len(p.Native) > 0
		if len(calls) == 0 {
			parts = append(parts, Part{Type: PartText, Text: string(final.Arguments)})
		}
	}
	if dropped && len(calls) > 0 {
		for i := range parts {
			parts[i].Native = nil
		}
	}
	response.Message.Parts = parts
	response.ToolCalls = calls
	if len(calls) == 0 {
		response.Text = string(final.Arguments)
	}
	return response
}

// sseEvent is an assembled SSE event.
type sseEvent struct {
	name string
	data []byte
}

// errStreamEnd means the connection closed normally without a protocol terminal state; some compatible implementations use finish reasons instead of terminal events.
var errStreamEnd = errors.Define("llm.stream_end", errors.Upstream, "Model stream ended without a terminal response", "")

// readSSE delivers events individually, limiting each to 32 MiB; next returning true terminates reading.
func readSSE(reader io.Reader, next func(sseEvent) (bool, error)) error {
	scanner := bufio.NewScanner(reader)
	const maxEventSize = 32 << 20
	scanner.Buffer(make([]byte, 4096), maxEventSize)
	var event sseEvent
	dispatch := func() (bool, error) {
		if len(event.data) == 0 {
			event = sseEvent{}
			return false, nil
		}
		current := event
		event = sseEvent{}
		return next(current)
	}
	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case line == "":
			if done, err := dispatch(); done || err != nil {
				return err
			}
		case strings.HasPrefix(line, "event:"):
			event.name = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			value := strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " ")
			separator := 0
			if len(event.data) > 0 {
				separator = 1
			}
			if len(event.data)+separator+len(value) > maxEventSize {
				return ErrResponse.New("Model stream event exceeds 32 MiB")
			}
			if separator > 0 {
				event.data = append(event.data, '\n')
			}
			event.data = append(event.data, value...)
		}
	}
	if err := scanner.Err(); err != nil {
		if errors.Is(err, bufio.ErrTooLong) {
			return ErrResponse.New("Model stream event exceeds 32 MiB")
		}
		return ErrTransient.Wrap(err, "Model stream interrupted")
	}
	if done, err := dispatch(); done || err != nil {
		return err
	}
	return ErrTransient.Wrap(errStreamEnd, "Model stream ended without a terminal response")
}

// metadataOf stores the response envelope without content for call record auditing.
func metadataOf(fields map[string]any) jsontext.Value {
	raw, err := json.Marshal(fields, json.Deterministic(true))
	if err != nil {
		return nil
	}
	return raw
}

// reasoningBudget maps reasoning levels to token budgets; off is 0.
func reasoningBudget(level string, outputLimit int64) int64 {
	switch level {
	case "minimal":
		return 1024
	case "low":
		return 2048
	case "medium":
		return 8192
	case "high":
		return 24576
	case "xhigh":
		return 32768
	case "max":
		return max(int64(32768), outputLimit/2)
	}
	return 0
}

// parameterMap returns validated provider parameters keyed by name.
func parameterMap(m ResolvedModel) map[string]jsontext.Value {
	out := make(map[string]jsontext.Value, len(m.Parameters))
	for _, p := range m.Parameters {
		out[p.Name] = p.Value
	}
	return out
}

// toolArguments checks that call arguments form a complete object; interrupted or malformed calls cannot execute.
func toolArguments(raw string) (jsontext.Value, bool) {
	args := jsontext.Value(raw)
	if strings.TrimSpace(raw) == "" {
		args = jsontext.Value(`{}`)
	}
	return args, isObject(args)
}

// sameOrigin reports whether the target model produced a message; only then may native protocol items replay.
func sameOrigin(m Message, model ResolvedModel) bool {
	return m.Origin != nil && *m.Origin == OriginOf(model)
}

// mediaPayload returns media content from output preparation; unprepared media cannot be sent to providers.
func mediaPayload(part Part) (MediaData, error) {
	if part.data == nil {
		return MediaData{}, errors.ErrInvalidArgument.New("Media must be prepared before it is sent to the model")
	}
	return *part.data, nil
}

// dataURI splits a data URI into MIME type and base64 content.
func dataURI(value string) (mime, data string, ok bool) {
	rest, found := strings.CutPrefix(value, "data:")
	if !found {
		return "", "", false
	}
	meta, payload, found := strings.Cut(rest, ",")
	if !found || !strings.HasSuffix(meta, ";base64") {
		return "", "", false
	}
	return strings.TrimSuffix(meta, ";base64"), payload, true
}
