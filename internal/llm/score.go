package llm

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"slices"
	"strings"
	"time"

	"github.com/vibeidle/morning/pkg/errors"
)

// scoreTimeout is the limit for one LLM substitute decision. The dedicated systemone decision endpoint uses 5s;
// ordinary generative models take longer to produce the first token, so allow 15s. The caller treats timeouts as permission to proceed. It is a variable only so tests can shorten waits.
var scoreTimeout = 15 * time.Second

// scoreSchema restricts the substitute model to a single score from 0 to 1.
var scoreSchema = jsontext.Value(`{"type":"object","required":["score"],"additionalProperties":false,"properties":{"score":{"type":"number","minimum":0,"maximum":1}}}`)

// scoreSections fixes the section order in decision input; other section names are appended in name order,
// so the same state appears in the same readable order for both model kinds.
var scoreSections = []string{"goal", "known_state", "recent_context", "progress", "new_messages"}

// scoreInstructions supplements the output contract; caller instructions still define the decision criteria.
const scoreInstructions = "Return only a JSON object {\"score\": a number between 0 and 1} representing the probability that the answer to the decision above is \"yes\"; do not output explanations or Markdown."

// ScoreRequest constructs the exact generative Request used by Score for an ordinary llm model.
func ScoreRequest(model ResolvedModel, state map[string]string, instructions string) (Request, error) {
	if model.Info.Kind != KindLLM {
		return Request{}, errors.ErrInvalidArgument.New("Score requires an llm model")
	}
	if len(state) == 0 || strings.TrimSpace(instructions) == "" {
		return Request{}, errors.ErrInvalidArgument.New("Score requires state sections and question instructions")
	}
	return Request{
		Model:        model,
		Instructions: strings.TrimSpace(instructions) + "\n" + scoreInstructions,
		Messages:     []Message{TextMessage(RoleUser, scoreStateText(state))},
		OutputSchema: scoreSchema,
		Strict:       true,
		DisableTools: true,
	}, nil
}

// Score asks an ordinary generative model the same decision question as Decide, as a substitute for a systemone decision model.
// state is rendered as text by section name, and the model returns only {"score": number}; out-of-range values, missing fields, or parse failures return call errors.
// The same instructions and state are not rewritten, and this is not a secondary fallback after systemone failure.
func (c *Client) Score(ctx context.Context, model ResolvedModel, state map[string]string, instructions string) (Decision, error) {
	req, err := ScoreRequest(model, state, instructions)
	if err != nil {
		return Decision{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, scoreTimeout)
	defer cancel()
	response, err := c.Generate(ctx, req, nil)
	if err != nil {
		return Decision{}, err
	}
	var out struct {
		Score *float64 `json:"score"`
	}
	output, err := response.StructuredOutput()
	if err != nil {
		return Decision{}, err
	}
	if err := json.Unmarshal(output, &out); err != nil || out.Score == nil || *out.Score < 0 || *out.Score > 1 {
		return Decision{}, errors.ErrUpstream.New("Decision model returned no score between 0 and 1")
	}
	result := Decision{Kind: KindLLM, Score: *out.Score, Model: response.Model}
	if response.Usage != nil {
		usage := *response.Usage
		result.Usage = &usage
	}
	return result, nil
}

// scoreStateText renders state as plain text with `## section name` followed by content, omitting empty sections.
func scoreStateText(state map[string]string) string {
	keys := make([]string, 0, len(state))
	seen := make(map[string]bool, len(state))
	for _, key := range scoreSections {
		if _, ok := state[key]; ok {
			keys = append(keys, key)
			seen[key] = true
		}
	}
	extra := make([]string, 0, len(state))
	for key := range state {
		if !seen[key] {
			extra = append(extra, key)
		}
	}
	slices.Sort(extra)
	keys = append(keys, extra...)
	var builder strings.Builder
	for _, key := range keys {
		value := strings.TrimSpace(state[key])
		if value == "" {
			continue
		}
		if builder.Len() > 0 {
			builder.WriteString("\n\n")
		}
		builder.WriteString("## " + key + "\n" + value)
	}
	return builder.String()
}
