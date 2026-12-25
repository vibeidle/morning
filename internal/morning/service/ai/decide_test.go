package ai

import (
	"context"
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/setting"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

// decisionService registers a systemone decision provider and a regular generation provider, making the generation model the instance default.
func decisionService(t *testing.T, store *db.Store) (*Service, *decisionUpstream, *scoreUpstream, string) {
	t.Helper()
	ctx := t.Context()
	decision := newDecisionUpstream(t)
	t.Cleanup(decision.Close)
	fallback := newScoreUpstream(t)
	t.Cleanup(fallback.Close)
	var s *Service
	client := llm.New(nil, func(ctx context.Context, m llm.ResolvedModel) (string, error) { return s.ProviderKey(ctx, m) })
	s = New(store, setting.New(store), nil, client)
	key := "test-key"
	if _, err := s.CreateProvider(ctx, "decide", model.ProviderInput{Preset: "custom-systemone", BaseURL: decision.URL() + "/v1", APIKey: &key, Weight: 1, Models: []llm.ModelConfig{{ID: "decide", Kind: llm.KindDecision, ContextWindow: 32000}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateProvider(ctx, "chat", model.ProviderInput{Preset: "custom-completions", BaseURL: fallback.URL() + "/v1", APIKey: &key, Weight: 1, Models: []llm.ModelConfig{{ID: "chat", Kind: llm.KindLLM, ContextWindow: 32000, Streaming: new(false), ToolCalling: new(false)}}}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetDefaultModel(ctx, "chat"); err != nil {
		t.Fatal(err)
	}
	return s, decision, fallback, key
}

// decisionUpstream is a local System One endpoint that records question names and returns fixed scores.
type decisionUpstream struct {
	server    *httptest.Server
	questions atomic.Int32
	score     atomic.Value
}

func newDecisionUpstream(t *testing.T) *decisionUpstream {
	t.Helper()
	upstream := &decisionUpstream{}
	upstream.score.Store(0.82)
	upstream.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/systemone" {
			t.Errorf("unexpected decision path %s", r.URL.Path)
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		if got := r.Header.Get("Authorization"); got != "Bearer test-key" {
			t.Errorf("decision authorization = %q", got)
		}
		var body struct {
			Questions map[string]struct {
				Type         string `json:"type"`
				Instructions string `json:"instructions"`
			} `json:"questions"`
		}
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read decision request: %v", err)
			http.Error(w, "read", http.StatusBadRequest)
			return
		}
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Errorf("decision request: %v", err)
			http.Error(w, "decode", http.StatusBadRequest)
			return
		}
		if question, ok := body.Questions["record"]; !ok || question.Type != "noul" || question.Instructions == "" {
			t.Errorf("decision questions = %+v", body.Questions)
		}
		upstream.questions.Add(1)
		response, err := json.Marshal(map[string]any{
			"model":   "fake-jev",
			"answers": map[string]any{"record": map[string]any{"type": "noul", "noul": upstream.score.Load().(float64)}},
			"usage":   map[string]int{"input_tokens": 10, "output_tokens": 2},
		})
		if err != nil {
			t.Errorf("decision response: %v", err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(response)
	}))
	return upstream
}

// URL returns the upstream root URL; the provider base URL appends /v1, and the protocol path is /systemone.
func (u *decisionUpstream) URL() string { return u.server.URL }

// Close shuts down the local endpoint.
func (u *decisionUpstream) Close() { u.server.Close() }

// scoreUpstream is a local generation endpoint that echoes the prompt unchanged into a user message to verify state rendering.
type scoreUpstream struct {
	server *httptest.Server
	calls  atomic.Int32
	answer atomic.Value
	users  atomic.Value
}

// newScoreUpstream starts a local generation endpoint; answer is the model body and defaults to a valid score.
func newScoreUpstream(t *testing.T) *scoreUpstream {
	t.Helper()
	upstream := &scoreUpstream{}
	upstream.answer.Store(`{"score":0.31}`)
	upstream.users.Store("")
	upstream.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Errorf("unexpected score path %s", r.URL.Path)
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		if got := r.Header.Get("Authorization"); got != "Bearer test-key" {
			t.Errorf("score authorization = %q", got)
		}
		var request struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read score request: %v", err)
			http.Error(w, "read", http.StatusBadRequest)
			return
		}
		if err := json.Unmarshal(raw, &request); err != nil {
			t.Errorf("score request: %v", err)
			http.Error(w, "decode", http.StatusBadRequest)
			return
		}
		user := ""
		for _, message := range request.Messages {
			if message.Role == "user" {
				user = message.Content
			}
		}
		upstream.users.Store(user)
		upstream.calls.Add(1)
		response, err := json.Marshal(map[string]any{
			"id":    "score",
			"model": "fake-chat",
			"choices": []any{map[string]any{
				"finish_reason": "stop",
				"message":       map[string]string{"role": "assistant", "content": upstream.answer.Load().(string)},
			}},
			"usage": map[string]int{"prompt_tokens": 10, "completion_tokens": 2, "total_tokens": 12},
		})
		if err != nil {
			t.Errorf("score response: %v", err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(response)
	}))
	return upstream
}

// URL returns the upstream root URL; the provider base URL appends /v1, and the protocol path is /chat/completions.
func (u *scoreUpstream) URL() string { return u.server.URL }

// Close shuts down the local endpoint.
func (u *scoreUpstream) Close() { u.server.Close() }

// TestDecideDispatchesByModelKind verifies that decision uses systemone, llm uses a generation model substitute, and an empty reference uses the default model.
func TestDecideDispatchesByModelKind(t *testing.T) {
	t.Parallel()
	dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		service, decision, fallback, _ := decisionService(t, store)
		state := map[string]string{"goal": "客户交付群", "new_messages": "[10-21 09:00] Alice: 改到周五"}
		const instructions = "Decide whether `new_messages` matter."

		answer, err := service.Decide(t.Context(), "decide", instructions, state)
		if err != nil {
			t.Fatal(err)
		}
		if answer.Kind != llm.KindDecision || answer.Score != 0.82 || answer.Model != "fake-jev" {
			t.Fatalf("decision answer = %+v", answer)
		}
		if answer.Usage == nil || answer.Usage.Total != 12 {
			t.Fatalf("decision usage = %+v", answer.Usage)
		}
		if fallback.calls.Load() != 0 {
			t.Fatalf("decision calls = %d/%d", decision.questions.Load(), fallback.calls.Load())
		}

		answer, err = service.Decide(t.Context(), "chat", instructions, state)
		if err != nil {
			t.Fatal(err)
		}
		if answer.Kind != llm.KindLLM || answer.Score != 0.31 || answer.Model != "fake-chat" {
			t.Fatalf("fallback answer = %+v", answer)
		}
		if answer.Usage == nil || answer.Usage.Total != 12 {
			t.Fatalf("fallback usage = %+v", answer.Usage)
		}
		user, _ := fallback.users.Load().(string)
		if !strings.Contains(user, "## goal") || !strings.Contains(user, "## new_messages") || !strings.Contains(user, "改到周五") {
			t.Fatalf("fallback user message = %q", user)
		}

		answer, err = service.Decide(t.Context(), "", instructions, state)
		if err != nil || answer.Kind != llm.KindLLM {
			t.Fatalf("default model answer = %+v, %v (calls %d/%d)", answer, err, decision.questions.Load(), fallback.calls.Load())
		}

		if _, err := service.Decide(t.Context(), "missing", instructions, state); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("unknown model error = %v", err)
		}
	})
}

// TestDecideFallbackRejectsInvalidScore verifies that an out-of-range score or non-JSON substitute response returns a call failure.
func TestDecideFallbackRejectsInvalidScore(t *testing.T) {
	t.Parallel()
	dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		service, _, fallback, _ := decisionService(t, store)
		state := map[string]string{"goal": "g"}
		for _, answer := range []string{`{"score":1.5}`, `{}`, `not json`} {
			fallback.answer.Store(answer)
			if _, err := service.Decide(t.Context(), "chat", "question", state); !errors.Is(err, errors.ErrUpstream) {
				t.Fatalf("invalid score %q error = %v", answer, err)
			}
		}
	})
}
