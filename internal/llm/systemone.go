package llm

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/vibeidle/morning/pkg/errors"
)

// decideTimeout is the limit for one decision call. The message window's acceptance limit is 60s, and deciding is just one step;
// the caller treats timeouts as permission to proceed. It is a variable only so tests can shorten waits.
var decideTimeout = 5 * time.Second

// decisionQuestion is the decision gate's sole noul question name; responses read the answer under the same name.
const decisionQuestion = "record"

// decideBodyLimit caps decision response reads; answers are only a few JSON lines, so large bodies are not accepted.
const decideBodyLimit = 1 << 20

// Decision contains a decision gate's answer and usage, returned by both model kinds.
type Decision struct {
	// Kind is the effective model kind: decision for systemone or llm for an ordinary generative substitute.
	Kind string
	// Score is the probability of yes, from 0 to 1.
	Score float64
	// Model is the actual model name reported by the provider.
	Model string
	// Usage is normalized usage; nil when unreported.
	Usage *Usage
}

// Decide uses one noul question to ask a decision model whether state is worth processing.
// Only this question type is implemented, not a general choice/score framework; requests are non-streaming and share generation authentication and additional headers.
// This is the fixed POST /systemone protocol; it bypasses Generate and does not follow the unified Model.Info.Streaming rule.
// Non-2xx responses report only the HTTP status because the upstream body may contain credentials or input.
func (c *Client) Decide(ctx context.Context, model ResolvedModel, state map[string]string, instructions string) (Decision, error) {
	if model.Info.Kind != KindDecision || model.Protocol != ProtocolSystemOne {
		return Decision{}, errors.ErrInvalidArgument.New("Decision requires a systemone decision model")
	}
	if len(state) == 0 || strings.TrimSpace(instructions) == "" {
		return Decision{}, errors.ErrInvalidArgument.New("Decision requires state sections and question instructions")
	}
	body, err := json.Marshal(map[string]any{
		"model":     model.ForwardID,
		"state":     state,
		"questions": map[string]any{decisionQuestion: map[string]any{"type": "noul", "instructions": instructions}},
	}, json.Deterministic(true))
	if err != nil {
		return Decision{}, err
	}
	return c.decideOnce(ctx, model, body)
}

func (c *Client) decideOnce(ctx context.Context, model ResolvedModel, body []byte) (Decision, error) {
	ctx, cancel := context.WithTimeout(ctx, decideTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(model.BaseURL, "/")+"/systemone", bytes.NewReader(body))
	if err != nil {
		return Decision{}, errors.ErrInvalidArgument.New("Invalid decision provider address")
	}
	for _, h := range model.Headers {
		if !validHeader(h) {
			return Decision{}, errors.ErrInvalidArgument.New("Invalid provider header")
		}
		req.Header.Add(h.Name, h.Value)
	}
	req.Header.Set("Content-Type", "application/json")
	// Read the latest provider key at call time through the same resolver as generation requests.
	var key string
	if c.keys != nil {
		key, err = c.keys(ctx, model)
		if err != nil {
			return Decision{}, err
		}
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return Decision{}, context.Cause(ctx)
		}
		return Decision{}, errors.ErrUpstream.Wrap(err, "Decision request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return Decision{}, errors.ErrUpstream.Newf("Decision provider returned HTTP %d", resp.StatusCode)
	}
	data, readErr := io.ReadAll(io.LimitReader(resp.Body, decideBodyLimit))
	if readErr != nil {
		if ctx.Err() != nil {
			return Decision{}, context.Cause(ctx)
		}
		return Decision{}, ErrTransient.Wrap(readErr, "Decision response was interrupted")
	}
	var raw jsontext.Value
	if err := json.Unmarshal(data, &raw); err != nil {
		if ctx.Err() != nil {
			return Decision{}, context.Cause(ctx)
		}
		return Decision{}, errors.ErrUpstream.New("Invalid decision response JSON")
	}
	var out struct {
		Model   string `json:"model"`
		Answers map[string]struct {
			Type string   `json:"type"`
			Noul *float64 `json:"noul"`
		} `json:"answers"`
		Usage *struct {
			InputTokens  int64 `json:"input_tokens"`
			OutputTokens int64 `json:"output_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return Decision{}, errors.ErrUpstream.New("Invalid decision response shape")
	}
	answer, ok := out.Answers[decisionQuestion]
	if !ok || answer.Type != "noul" || answer.Noul == nil || *answer.Noul < 0 || *answer.Noul > 1 {
		return Decision{}, errors.ErrUpstream.New("Decision provider returned no noul answer")
	}
	result := Decision{Kind: KindDecision, Score: *answer.Noul, Model: out.Model}
	if out.Usage != nil {
		result.Usage = &Usage{Input: out.Usage.InputTokens, Output: out.Usage.OutputTokens, Total: out.Usage.InputTokens + out.Usage.OutputTokens}
	}
	return result, nil
}
