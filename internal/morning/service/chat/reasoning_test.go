package chat

import (
	"context"
	"runtime"
	"sync"
	"testing"

	"github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/ai"
	"github.com/vibeidle/morning/internal/morning/service/setting"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

func newThinkingAI(t *testing.T, store *db.Store, registry *tool.Registry, defaultReasoning string, thinking bool) *ai.Service {
	t.Helper()
	svc := ai.New(store, setting.New(store), registry, nil)
	if _, err := svc.CreateProvider(t.Context(), "fixture", model.ProviderInput{
		Preset:  "custom-responses",
		BaseURL: "http://127.0.0.1:1/v1",
		Weight:  1,
		Compat:  llm.Compat{DefaultReasoning: defaultReasoning},
		Models: []llm.ModelConfig{{
			ID:            "thinking-model",
			ContextWindow: 128000,
			ToolCalling:   new(true),
			Thinking:      &thinking,
		}},
	}); err != nil {
		t.Fatalf("CreateProvider fixture: %v", err)
	}
	return svc
}

func TestChatConfigReasoningValidationAndPersistence(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		s := New(store, setting.New(store), &compactionAccounts{active: true}, unavailableModels{}, nil, nil, nil, nil, nil)

		for _, level := range []string{"off", "minimal", "low", "medium", "high", "xhigh", "max"} {
			got, err := s.UpdateConfig(ctx, auth.LocalAdmin, model.ChatChanges{Reasoning: new(level)})
			if err != nil {
				t.Fatalf("UpdateConfig(reasoning=%q): %v", level, err)
			}
			if got.Reasoning != level {
				t.Fatalf("UpdateConfig(reasoning=%q) returned %q", level, got.Reasoning)
			}
		}

		got, err := s.UpdateConfig(ctx, auth.LocalAdmin, model.ChatChanges{MaxSteps: new(int64(12)), FastMode: new(true)})
		if err != nil {
			t.Fatalf("UpdateConfig(maxSteps=12, fastMode=true): %v", err)
		}
		if got.Reasoning != "max" || got.MaxSteps != 12 || !got.FastMode {
			t.Fatalf("omitted reasoning must preserve max and save fastMode, got %+v", got)
		}

		for _, invalid := range []string{"ultra", "persistent", "none", "HIGH", "auto", " "} {
			if _, err := s.UpdateConfig(ctx, auth.LocalAdmin, model.ChatChanges{Reasoning: new(invalid)}); !errors.Is(err, errors.ErrInvalidArgument) {
				t.Fatalf("UpdateConfig(reasoning=%q) err = %v, want ErrInvalidArgument", invalid, err)
			}
		}
		persisted, err := s.Config(ctx)
		if err != nil || persisted.Reasoning != "max" || !persisted.FastMode {
			t.Fatalf("invalid update must not alter stored reasoning/fastMode, got %+v err=%v", persisted, err)
		}

		reset, err := s.UpdateConfig(ctx, auth.LocalAdmin, model.ChatChanges{Reasoning: new("")})
		if err != nil {
			t.Fatalf("UpdateConfig(reasoning=''): %v", err)
		}
		if reset.Reasoning != "" {
			t.Fatalf("empty reasoning must reset to '', got %q", reset.Reasoning)
		}
	})
}

func TestChatStartAppliesReasoningAndRestartKeepsFrozenCheckpoint(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		var mu sync.Mutex
		var seen []string

		fixture := newTurnFixture(t, store, handle, func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			mu.Lock()
			seen = append(seen, req.Model.Reasoning)
			mu.Unlock()
			return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "ok")}, nil
		})
		aiSvc := newThinkingAI(t, store, fixture.service.tools, "off", true)
		fixture.service.settings = setting.New(store)
		fixture.service.resources = aiSvc

		turn1 := fixture.send(t, "default preset")
		fixture.wait(t, turn1)

		if _, err := fixture.service.UpdateConfig(ctx, fixture.subject, model.ChatChanges{Reasoning: new("high")}); err != nil {
			t.Fatalf("UpdateConfig(high): %v", err)
		}
		turn2 := fixture.send(t, "snapshotted session stays independent")
		fixture.wait(t, turn2)

		if _, err := fixture.service.UpdateSession(ctx, fixture.subject, fixture.ref.SessionID, model.ChatSessionUpdate{Reasoning: new("high")}); err != nil {
			t.Fatalf("UpdateSession(high): %v", err)
		}
		turn3 := fixture.send(t, "session override high")
		fixture.wait(t, turn3)

		mu.Lock()
		gotSeen := append([]string(nil), seen...)
		mu.Unlock()
		if len(gotSeen) != 3 || gotSeen[0] != "off" || gotSeen[1] != "off" || gotSeen[2] != "high" {
			t.Fatalf("start reasoning sequence = %v, want [off off high]", gotSeen)
		}

		crashFixture := newTurnFixture(t, store, handle, func(context.Context, llm.Request, func(llm.Event) error) (llm.Response, error) {
			runtime.Goexit()
			return llm.Response{}, nil
		})
		crashFixture.service.settings = setting.New(store)
		crashFixture.service.resources = ai.New(store, setting.New(store), crashFixture.service.tools, nil)
		interrupted := crashFixture.send(t, "crash while high")
		crashFixture.wait(t, interrupted)

		if _, err := crashFixture.service.UpdateConfig(ctx, crashFixture.subject, model.ChatChanges{Reasoning: new("off")}); err != nil {
			t.Fatalf("UpdateConfig(off): %v", err)
		}

		var recoveredReasoning string
		rebuilt := rebuildChat(t, crashFixture, handle, crashFixture.service.accounts, crashFixture.service.resources, func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			mu.Lock()
			recoveredReasoning = req.Model.Reasoning
			mu.Unlock()
			return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "recovered")}, nil
		})
		if err := rebuilt.RecoverTurns(ctx); err != nil {
			t.Fatalf("RecoverTurns: %v", err)
		}
		crashFixture.wait(t, interrupted)

		mu.Lock()
		gotRecovered := recoveredReasoning
		mu.Unlock()
		if gotRecovered != "high" {
			t.Fatalf("recovered turn reasoning = %q, want frozen checkpoint value \"high\"", gotRecovered)
		}
	})
}
