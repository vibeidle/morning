package llm

import (
	"context"
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/vibeidle/morning/pkg/errors"
)

// scoreResponse constructs a successful responses protocol response whose content is the model's JSON text.
func scoreResponse(text string) string {
	raw, err := json.Marshal(map[string]any{
		"id":     "r1",
		"model":  "actual-model",
		"status": "completed",
		"output": []any{map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": text}}}},
		"usage":  map[string]int{"input_tokens": 9, "output_tokens": 3},
	})
	if err != nil {
		panic(err)
	}
	return string(raw)
}

func TestScoreRejectsStructuredNUL(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		io.WriteString(writer, scoreResponse(`{"score":0.5,"note":"\u0000private"}`))
	}))
	defer server.Close()
	_, err := New(server.Client(), nil).Score(t.Context(), testModel(server.URL), map[string]string{"goal": "Review"}, "Ready?")
	if !errors.Is(err, ErrOutputSchema) {
		t.Fatalf("score accepted invalid output: %v", err)
	}
}

// TestScoreRequestShape checks the LLM substitute's request shape, state rendering order, structured output, and score/usage decoding.
func TestScoreRequestShape(t *testing.T) {
	t.Parallel()
	state := map[string]string{"goal": "客户交付群", "known_state": "", "new_messages": "[10-21 09:00] Alice: 改到周五"}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/responses" {
			t.Errorf("score request = %s %s", r.Method, r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer secret" {
			t.Errorf("authorization = %q", got)
		}
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read body: %v", err)
			return
		}
		body := string(raw)
		for _, want := range []string{`"score"`, "Return only a JSON object", "## goal", "## new_messages"} {
			if !strings.Contains(body, want) {
				t.Errorf("request body is missing %q: %s", want, body)
			}
		}
		if strings.Contains(body, "## known_state") {
			t.Errorf("empty state section was rendered: %s", body)
		}
		if strings.Index(body, "## goal") > strings.Index(body, "## new_messages") {
			t.Errorf("state sections are not in the fixed order: %s", body)
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, scoreResponse(`{"score":0.37}`))
	}))
	defer upstream.Close()
	keys := func(context.Context, ResolvedModel) (string, error) { return "secret", nil }
	got, err := New(upstream.Client(), keys).Score(t.Context(), testModel(upstream.URL), state, "Decide whether `new_messages` matter.")
	if err != nil {
		t.Fatal(err)
	}
	if got.Kind != KindLLM || got.Score != 0.37 || got.Model != "actual-model" {
		t.Fatalf("score = %+v", got)
	}
	if got.Usage == nil || got.Usage.Input != 9 || got.Usage.Output != 3 || got.Usage.Total != 12 {
		t.Fatalf("score usage = %+v", got.Usage)
	}
}

// TestScoreRejectsInvalidAnswers returns upstream errors for out-of-range scores, missing fields, non-JSON, or mixed text without a second request.
func TestScoreRejectsInvalidAnswers(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		text string
	}{
		{name: "out of range", text: `{"score":1.5}`},
		{name: "negative", text: `{"score":-0.1}`},
		{name: "missing score", text: `{}`},
		{name: "not json", text: `0.4`},
		{name: "prose", text: `The score is {"score":0.4}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requests := 0
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests++
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, scoreResponse(tc.text))
			}))
			defer upstream.Close()
			_, err := New(upstream.Client(), nil).Score(t.Context(), testModel(upstream.URL), map[string]string{"goal": "g"}, "question")
			if err == nil || !errors.Is(err, errors.ErrUpstream) {
				t.Fatalf("invalid answer error = %v", err)
			}
			if requests != 1 {
				t.Fatalf("invalid answer made %d requests", requests)
			}
		})
	}
}

// TestScoreRejectsNonLLM disallows decision models as substitutes and sends no request when state or instructions are missing.
func TestScoreRejectsNonLLM(t *testing.T) {
	t.Parallel()
	requests := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		io.WriteString(w, scoreResponse(`{"score":0.5}`))
	}))
	defer upstream.Close()
	client := New(upstream.Client(), nil)
	model := testModel(upstream.URL)
	model.Info.Kind = KindDecision
	if _, err := client.Score(t.Context(), model, map[string]string{"goal": "g"}, "question"); !errors.Is(err, errors.ErrInvalidArgument) {
		t.Fatalf("decision model accepted for the llm fallback: %v", err)
	}
	if _, err := client.Score(t.Context(), testModel(upstream.URL), nil, "question"); !errors.Is(err, errors.ErrInvalidArgument) {
		t.Fatalf("empty state accepted: %v", err)
	}
	if _, err := client.Score(t.Context(), testModel(upstream.URL), map[string]string{"goal": "g"}, " "); !errors.Is(err, errors.ErrInvalidArgument) {
		t.Fatalf("empty instructions accepted: %v", err)
	}
	if requests != 0 {
		t.Fatalf("invalid score calls made %d requests", requests)
	}
}

// TestScoreTimeout checks the substitute call's fixed timeout, returning a context error rather than waiting for upstream.
// It runs serially because its synctest bubble owns the timers and goroutines.
func TestScoreTimeout(t *testing.T) {
	for _, slow := range []bool{false, true} {
		t.Run(map[bool]string{false: "response", true: "deadline"}[slow], func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const timeout = 15 * time.Second
				client := &http.Client{Transport: decisionTransport(func(r *http.Request) (*http.Response, error) {
					if slow {
						select {
						case <-r.Context().Done():
							return nil, r.Context().Err()
						case <-time.After(2 * timeout):
						}
					}
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(scoreResponse(`{"score":0.5}`)))}, nil
				})}
				got, err := New(client, nil).Score(t.Context(), testModel("http://decision.test"), map[string]string{"goal": "g"}, "question")
				if slow {
					if !errors.Is(err, context.DeadlineExceeded) {
						t.Fatalf("timeout error = %v", err)
					}
				} else if err != nil || got.Score != 0.5 {
					t.Fatalf("response before deadline = %+v, %v", got, err)
				}
			})
		})
	}
}

// TestScoreStreams checks streaming Score: requests include the stream flag, terminal SSE content decodes to a score, and usage is retained.
func TestScoreStreams(t *testing.T) {
	t.Parallel()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Stream bool `json:"stream"`
		}
		_ = json.UnmarshalRead(r.Body, &body)
		if !body.Stream || r.Header.Get("Accept") != "text/event-stream" {
			t.Errorf("score request must stream: %v %q", body.Stream, r.Header.Get("Accept"))
		}
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"{\\\"score\\\":0.8}\"}\n\n")
		io.WriteString(w, "data: {\"type\":\"response.completed\",\"response\":"+scoreResponse(`{"score":0.8}`)+"}\n\n")
	}))
	defer upstream.Close()
	got, err := New(upstream.Client(), nil).Score(t.Context(), testModel(upstream.URL), map[string]string{"goal": "g"}, "Decide.")
	if err != nil || got.Score != 0.8 || got.Usage == nil || got.Usage.Input != 9 {
		t.Fatalf("streamed score = %+v %v", got, err)
	}
}

type decisionTransport func(*http.Request) (*http.Response, error)

func (f decisionTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
