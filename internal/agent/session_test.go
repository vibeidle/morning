package agent_test

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/agent"
	agentdb "github.com/vibeidle/morning/internal/agent/db"
	agentmodel "github.com/vibeidle/morning/internal/agent/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"
)

type generateFunc func(context.Context, llm.Request, func(llm.Event) error) (llm.Response, error)

func (f generateFunc) Generate(ctx context.Context, r llm.Request, e func(llm.Event) error) (llm.Response, error) {
	return f(ctx, r, e)
}
func sessionService(t *testing.T) *agent.Service {
	t.Helper()
	h := databasetest.Open(t, database.SQLite)
	store := agentdb.New(h)
	s := agent.NewService(store)
	t.Cleanup(s.Close)
	return s
}
func response(text string) llm.Response {
	return llm.Response{Status: "completed", Text: text, Message: llm.TextMessage(llm.RoleAssistant, text), Usage: &llm.Usage{Input: 11, Output: 3, Total: 14}}
}
func request(text, prompt string) agent.Request {
	return agent.Request{MaxSteps: 4, TimeoutSeconds: 10, Model: llm.Request{Instructions: prompt, Messages: []llm.Message{llm.TextMessage(llm.RoleUser, text)}, Model: llm.ResolvedModel{Protocol: "openai-responses", ForwardID: "test", Info: llm.ModelInfo{ContextWindow: 32000}}}}
}

func TestSessionRejectsBusyAndSteersOnlyActiveInput(t *testing.T) {
	t.Parallel()
	s := sessionService(t)
	entered := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	model := generateFunc(func(ctx context.Context, r llm.Request, _ func(llm.Event) error) (llm.Response, error) {
		n := calls.Add(1)
		if n == 1 {
			close(entered)
			select {
			case <-ctx.Done():
				return llm.Response{}, ctx.Err()
			case <-release:
			}
		}
		if n == 2 && !strings.Contains(r.Messages[len(r.Messages)-1].Text(), "补充") {
			t.Error("steer not in current input")
		}
		if n == 3 {
			if !strings.HasPrefix(r.Instructions, "new-system") || strings.Contains(r.Instructions, "old-system") {
				t.Error("old prompt inherited")
			}
			all, _ := json.Marshal(r.Messages)
			if !strings.Contains(string(all), "original") || !strings.Contains(string(all), "补充") {
				t.Error("context not inherited")
			}
		}
		return response("answer"), nil
	})
	h, err := s.Start(t.Context(), agent.Call{Scope: "chat", Key: "room", Model: model, Request: request("original", "old-system")}, nil)
	if err != nil {
		t.Fatal(err)
	}
	<-entered
	_, err = s.Run(t.Context(), agent.Call{SessionID: h.SessionID, Model: model, Request: request("must-not-queue", "new-system")})
	if !errors.Is(err, errors.ErrConflict) {
		t.Fatal("busy input not rejected", err)
	}
	if err := s.Steer(h.SessionID, "补充", ""); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := s.Wait(t.Context(), h); err != nil {
		t.Fatal(err)
	}
	_, x, err := s.Execution(t.Context(), h)
	if err != nil || x.Status != "succeeded" {
		t.Fatal(x, err)
	}
	if err := s.Steer(h.SessionID, "must-not-leak", ""); !errors.Is(err, errors.ErrConflict) {
		t.Fatal(err)
	}
	_, err = s.Run(t.Context(), agent.Call{SessionID: h.SessionID, Model: model, Request: request("next", "new-system")})
	if err != nil {
		t.Fatal(err)
	}
	entries, err := s.Store().Entries(t.Context(), h.SessionID, "", 0, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.ContentID == "" {
			continue
		}
		c, err := s.Store().Content(t.Context(), e.ContentID)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(c.Data, "must-not-") {
			t.Fatal("rejected input persisted")
		}
	}
}

func TestStructuredOutputNUL(t *testing.T) {
	t.Parallel()
	for _, sample := range []struct {
		name, text string
		schema     jsontext.Value
		path       string
	}{
		{"key", `{"groups":[{"private\u0000key":null}]}`, jsontext.Value(`{}`), "/groups/0"},
		{"literal_escape", `{"title":"\\u0000"}`, jsontext.Value(`{}`), ""},
		{"free_text", `{"title":"\u0000private"}`, nil, ""},
	} {
		t.Run(sample.name, func(t *testing.T) {
			model := generateFunc(func(context.Context, llm.Request, func(llm.Event) error) (llm.Response, error) {
				return response(sample.text), nil
			})
			req := request("input", "system")
			req.Model.OutputSchema = sample.schema
			result, err := agent.New(model, nil).Run(t.Context(), req, nil)
			if sample.path != "" {
				if !errors.Is(err, llm.ErrOutputSchema) || !strings.Contains(err.Error(), "U+0000") || !strings.Contains(err.Error(), sample.path) || strings.Contains(err.Error(), "private") {
					t.Fatalf("structured key rejection: %v", err)
				}
			} else if err != nil || result.Response.Text != sample.text {
				t.Fatalf("output changed: %q, %v", result.Response.Text, err)
			}
		})
	}
}

func TestSessionSchemaFailureAndCancellationKeepReceipt(t *testing.T) {
	t.Parallel()
	databasetest.RunEmpty(t, func(t *testing.T, dbHandle *database.Handle) {
		s := agent.NewService(agentdb.New(dbHandle))
		t.Cleanup(s.Close)
		req := request("input", "system")
		req.Model.OutputSchema = jsontext.Value(`{"type":"object","required":["answer"],"properties":{"answer":{"type":"string"}},"additionalProperties":false}`)
		h, err := s.Start(t.Context(), agent.Call{Model: generateFunc(func(context.Context, llm.Request, func(llm.Event) error) (llm.Response, error) {
			return response("not json"), nil
		}), Request: req}, nil)
		if err != nil {
			t.Fatal(err)
		}
		s.Wait(t.Context(), h)
		_, x, err := s.Execution(t.Context(), h)
		if err != nil || x.Status != "failed" {
			t.Fatal(x, err)
		}
		rows, err := s.Store().Entries(t.Context(), h.SessionID, "", 0, 0, 100)
		if err != nil || rows[1].Status != "succeeded" {
			t.Fatal("model success must differ from loop failure", rows, err)
		}
		entered := make(chan struct{})
		closing := make(chan struct{})
		finish := make(chan struct{})
		finishCallback := sync.OnceFunc(func() { close(finish) })
		t.Cleanup(finishCallback)
		h, err = s.Start(t.Context(), agent.Call{SessionID: h.SessionID, Model: generateFunc(func(ctx context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			close(entered)
			<-ctx.Done()
			return llm.Response{}, ctx.Err()
		}), Request: request("cancel", "system")}, func(context.Context, agent.Handle, agent.Result, error) error { close(closing); <-finish; return nil })
		if err != nil {
			t.Fatal(err)
		}
		<-entered
		if err := s.Cancel(t.Context(), h.SessionID); err != nil {
			t.Fatal(err)
		}
		<-closing
		_, err = s.Start(t.Context(), agent.Call{SessionID: h.SessionID, Model: generateFunc(func(context.Context, llm.Request, func(llm.Event) error) (llm.Response, error) {
			t.Error("overlap")
			return response("bad"), nil
		}), Request: request("must reject", "system")}, nil)
		if !errors.Is(err, errors.ErrConflict) {
			t.Fatal(err)
		}
		finishCallback()
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if err := s.Wait(ctx, h); err != nil {
			t.Fatal(err)
		}
		row, x, err := s.Execution(ctx, h)
		if err != nil || x.Status != "canceled" || row.Execution.IsSQLNull() {
			t.Fatal(x, err)
		}
		var saved agentmodel.Execution
		if err := json.Unmarshal(row.Execution.Bytes(), &saved); err != nil || saved.Status != "canceled" {
			t.Fatal(saved, err)
		}
	})
}

func TestSessionPreservesHostContinueHook(t *testing.T) {
	t.Parallel()
	s := sessionService(t)
	req := request("goal", "fresh")
	continuations := 0
	req.Hooks.Continue = func(context.Context) (bool, error) { continuations++; return continuations == 1, nil }
	result, err := s.Run(t.Context(), agent.Call{Request: req, Model: generateFunc(func(context.Context, llm.Request, func(llm.Event) error) (llm.Response, error) {
		return response("answer"), nil
	})})
	if err != nil || result.Steps != 2 || result.Response.Text != "answer" {
		t.Fatal("host continuation ignored", err, result)
	}
}

func TestUnconsumedSteerIsRecordedButNeverInherited(t *testing.T) {
	t.Parallel()
	s := sessionService(t)
	entered, resume := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	t.Cleanup(release)
	req := request("first", "policy")
	req.MaxSteps = 1
	h, err := s.Start(t.Context(), agent.Call{Request: req, Model: generateFunc(func(ctx context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
		close(entered)
		<-resume
		return response("last step"), nil
	})}, nil)
	if err != nil {
		t.Fatal(err)
	}
	<-entered
	if err := s.Steer(h.SessionID, "UNCONSUMED", ""); err != nil {
		t.Fatal(err)
	}
	release()
	if err := s.Wait(t.Context(), h); err != nil {
		t.Fatal(err)
	}
	entries, err := s.Store().Entries(t.Context(), h.SessionID, "", 0, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 3 || entries[2].Status != "unconsumed" {
		t.Fatal("steering receipt lost", entries)
	}
	_, err = s.Run(t.Context(), agent.Call{SessionID: h.SessionID, Request: request("next", "new policy"), Model: generateFunc(func(ctx context.Context, r llm.Request, _ func(llm.Event) error) (llm.Response, error) {
		raw, _ := json.Marshal(r.Messages)
		if strings.Contains(string(raw), "UNCONSUMED") {
			t.Fatal("old steering leaked")
		}
		return response("done"), nil
	})})
	if err != nil {
		t.Fatal(err)
	}
}

func TestSteerConsumedReportsHostMessages(t *testing.T) {
	t.Parallel()
	s := sessionService(t)
	entered, release := make(chan struct{}), make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	t.Cleanup(resume)
	var consumed []string
	calls := 0
	h, err := s.Start(t.Context(), agent.Call{
		Request: request("first", "policy"),
		OnSteerConsumed: func(_ context.Context, entries []agentmodel.Entry) error {
			for _, entry := range entries {
				consumed = append(consumed, entry.HostMessageID)
			}
			return nil
		},
		Model: generateFunc(func(ctx context.Context, r llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			calls++
			if calls == 1 {
				close(entered)
				<-release
				return response("first"), nil
			}
			raw, _ := json.Marshal(r.Messages)
			if !strings.Contains(string(raw), "补充") || !strings.Contains(string(raw), "再来") {
				t.Error("steering input not consumed together")
			}
			return response("second"), nil
		}),
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	<-entered
	if err := s.Steer(h.SessionID, "补充", "msg_1"); err != nil {
		t.Fatal(err)
	}
	if err := s.Steer(h.SessionID, "再来", "msg_2"); err != nil {
		t.Fatal(err)
	}
	resume()
	if err := s.Wait(t.Context(), h); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(consumed, []string{"msg_1", "msg_2"}) {
		t.Fatalf("consumed reports %v", consumed)
	}
}

func TestSteerDuringCompactionReachesImmediatelyFollowingRequest(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		s := agent.NewService(agentdb.New(handle))
		defer s.Close()
		seed := request("historical goal", "policy")
		_, err := s.Run(t.Context(), agent.Call{Scope: "late", Key: "compaction", Request: seed, Model: generateFunc(func(context.Context, llm.Request, func(llm.Event) error) (llm.Response, error) {
			return response(strings.Repeat("historical answer ", 500)), nil
		})})
		if err != nil {
			t.Fatal(err)
		}
		session, err := s.Store().Resolve(t.Context(), "", "late", "compaction")
		if err != nil {
			t.Fatal(err)
		}
		entered, resume := make(chan struct{}), make(chan struct{})
		release := sync.OnceFunc(func() { close(resume) })
		defer release()
		mark := sync.OnceFunc(func() { close(entered) })
		var observed []llm.Message
		req := request("new goal", "policy")
		req.Model.Model.Info.ContextWindow = 3000
		h, err := s.Start(t.Context(), agent.Call{SessionID: session.ID, Request: req, Model: generateFunc(func(ctx context.Context, request llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			if agent.IsCompacting(ctx) {
				mark()
				<-resume
				return response("short summary"), nil
			}
			if observed == nil {
				observed = request.Messages
			}
			return response("done"), nil
		})}, nil)
		if err != nil {
			t.Fatal(err)
		}
		<-entered
		if err := s.Steer(h.SessionID, "correction during compaction", "late-message"); err != nil {
			t.Fatal(err)
		}
		release()
		if err := s.Wait(t.Context(), h); err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(observed)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(raw), "correction during compaction") || !strings.Contains(string(raw), "new goal") {
			t.Fatalf("immediately following request missed input: %s", raw)
		}
	})
}

func TestCancelPropagatesContext(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		s := agent.NewService(agentdb.New(h))
		defer s.Close()
		entered := make(chan struct{})
		handle, err := s.Start(t.Context(), agent.Call{
			CheckpointHost: jsontext.Value(`{"host":"test"}`),
			Model: generateFunc(func(ctx context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
				close(entered)
				<-ctx.Done()
				return llm.Response{}, ctx.Err()
			}),
			Request: request("cancel ctx", "system"),
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		<-entered
		canceledCtx, cancel := context.WithCancel(t.Context())
		cancel()
		if err := s.Cancel(canceledCtx, handle.SessionID); !errors.Is(err, context.Canceled) {
			t.Fatalf("Cancel with canceled context = %v, want context.Canceled", err)
		}
		if err := s.Cancel(t.Context(), handle.SessionID); err != nil {
			t.Fatalf("Cancel with live context = %v", err)
		}
		if err := s.Wait(t.Context(), handle); err != nil {
			t.Fatal(err)
		}
	})
}
