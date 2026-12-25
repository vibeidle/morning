package chat

import (
	"context"
	"runtime"
	"sync"
	"testing"

	"github.com/vibeidle/morning/internal/agent/tool"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/ai"
	"github.com/vibeidle/morning/internal/morning/service/setting"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

func newSessionConfigAI(t *testing.T, store *db.Store, registry *tool.Registry) *ai.Service {
	t.Helper()
	ctx := t.Context()
	yes := true
	no := false
	levelsSol := []string{"off", "low", "medium", "high", "xhigh", "max"}
	levelsO3 := []string{"low", "medium", "high"}
	key := "test-key"
	svc := ai.New(store, setting.New(store), registry, nil)
	if _, err := svc.CreateProvider(ctx, "p1", model.ProviderInput{
		Preset:  "openai",
		BaseURL: "https://api.openai.com/v1",
		APIKey:  &key,
		Weight:  1,
		Models: []llm.ModelConfig{
			{ID: "gpt-6-sol", ContextWindow: 200000, ToolCalling: &yes, Thinking: &yes, ReasoningLevels: &levelsSol, Fast: &yes},
			{ID: "no-tools", ContextWindow: 128000, ToolCalling: &no, Thinking: &no},
		},
	}); err != nil {
		t.Fatalf("CreateProvider p1: %v", err)
	}
	if _, err := svc.CreateProvider(ctx, "p2", model.ProviderInput{
		Preset:  "openai",
		BaseURL: "https://api.openai.com/v1",
		APIKey:  &key,
		Weight:  1,
		Models: []llm.ModelConfig{
			{ID: "o3", ContextWindow: 200000, ToolCalling: &yes, Thinking: &yes, ReasoningLevels: &levelsO3, Fast: &no},
		},
	}); err != nil {
		t.Fatalf("CreateProvider p2: %v", err)
	}
	return svc
}

type capturedTurnModel struct {
	modelID    string
	providerID string
	reasoning  string
	fast       bool
}

func TestSessionIndependentFromGlobalConfig(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		var mu sync.Mutex
		var seen []capturedTurnModel

		f := newTurnFixture(t, store, handle, func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			mu.Lock()
			seen = append(seen, capturedTurnModel{
				modelID:    req.Model.ModelID,
				providerID: req.Model.ProviderID,
				reasoning:  req.Model.Reasoning,
				fast:       req.Model.Fast,
			})
			mu.Unlock()
			return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "ok")}, nil
		})
		f.service.settings = setting.New(store)
		f.service.resources = newSessionConfigAI(t, store, f.service.tools)

		cfg, err := f.service.UpdateConfig(ctx, f.subject, model.ChatChanges{
			ModelID:   new("p1/gpt-6-sol"),
			Reasoning: new("high"),
			FastMode:  new(true),
		})
		if err != nil {
			t.Fatalf("UpdateConfig: %v", err)
		}
		if !cfg.FastMode || cfg.Reasoning != "high" || cfg.ModelID != "p1/gpt-6-sol" {
			t.Fatalf("UpdateConfig returned %+v", cfg)
		}

		runB, err := f.service.Start(ctx, f.subject, model.SessionRef{}, model.OutboxContentItem{Type: base.MessageTypeText, Content: "hello B"}, nil)
		if err != nil {
			t.Fatalf("Start blank session B: %v", err)
		}
		f.wait(t, runB)
		sessB, err := store.ChatSession(ctx, runB.SessionID)
		if err != nil {
			t.Fatalf("ChatSession B: %v", err)
		}
		if sessB.ModelID != "p1/gpt-6-sol" || sessB.Reasoning != "high" || !sessB.FastMode {
			t.Fatalf("session B snapshot = (model:%q reasoning:%q fast:%v), want (p1/gpt-6-sol, high, true)", sessB.ModelID, sessB.Reasoning, sessB.FastMode)
		}

		sessA, err := f.service.CreateSession(ctx, f.subject, "Session A", model.ChatSessionUpdate{
			ModelID:   new("p1/gpt-6-sol"),
			Reasoning: new("xhigh"),
			FastMode:  new(true),
		})
		if err != nil {
			t.Fatalf("CreateSession A: %v", err)
		}
		if _, err := f.service.UpdateSession(ctx, f.subject, sessA.ID, model.ChatSessionUpdate{
			Reasoning: new(""),
			FastMode:  new(false),
		}); err != nil {
			t.Fatalf("UpdateSession A: %v", err)
		}

		globalAfter, err := f.service.Config(ctx)
		if err != nil || globalAfter.Reasoning != "high" || !globalAfter.FastMode {
			t.Fatalf("global ChatConfig mutated by UpdateSession: %+v err=%v", globalAfter, err)
		}

		runA, err := f.service.Start(ctx, f.subject, model.SessionRef{SessionID: sessA.ID}, model.OutboxContentItem{Type: base.MessageTypeText, Content: "hello A"}, nil)
		if err != nil {
			t.Fatalf("Start session A: %v", err)
		}
		f.wait(t, runA)

		mu.Lock()
		got := append([]capturedTurnModel(nil), seen...)
		mu.Unlock()
		if len(got) != 2 {
			t.Fatalf("captured turns = %d, want 2: %+v", len(got), got)
		}
		if got[0].reasoning != "high" || !got[0].fast {
			t.Fatalf("Session B turn = %+v, want reasoning=high fast=true", got[0])
		}
		if got[1].reasoning != "" || got[1].fast {
			t.Fatalf("Session A turn = %+v, want reasoning='' fast=false", got[1])
		}
	})
}

func TestSessionModelSwitchProviderRebindAndNearestReasoning(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		var mu sync.Mutex
		var seen []capturedTurnModel

		f := newTurnFixture(t, store, handle, func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			mu.Lock()
			seen = append(seen, capturedTurnModel{
				modelID:    req.Model.ModelID,
				providerID: req.Model.ProviderID,
				reasoning:  req.Model.Reasoning,
				fast:       req.Model.Fast,
			})
			mu.Unlock()
			return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "ok")}, nil
		})
		f.service.settings = setting.New(store)
		f.service.resources = newSessionConfigAI(t, store, f.service.tools)

		sess, err := f.service.CreateSession(ctx, f.subject, "Switch Test", model.ChatSessionUpdate{
			ModelID:   new("gpt-6-sol"),
			Reasoning: new("max"),
			FastMode:  new(true),
		})
		if err != nil {
			t.Fatalf("CreateSession: %v", err)
		}
		run1, err := f.service.Start(ctx, f.subject, model.SessionRef{SessionID: sess.ID}, model.OutboxContentItem{Type: base.MessageTypeText, Content: "turn 1"}, nil)
		if err != nil {
			t.Fatalf("Start turn 1: %v", err)
		}
		f.wait(t, run1)

		row1, err := store.ChatSession(ctx, sess.ID)
		if err != nil || row1.ProviderID != "p1" {
			t.Fatalf("after turn 1 providerID = %q (err=%v), want p1", row1.ProviderID, err)
		}

		if _, err := f.service.UpdateSession(ctx, f.subject, sess.ID, model.ChatSessionUpdate{
			ModelID: new("o3"),
		}); err != nil {
			t.Fatalf("UpdateSession(o3): %v", err)
		}
		rowMid, err := store.ChatSession(ctx, sess.ID)
		if err != nil || rowMid.ProviderID != "p1" || rowMid.Reasoning != "max" {
			t.Fatalf("after PUT o3 row = (provider:%q reasoning:%q), want (p1, max)", rowMid.ProviderID, rowMid.Reasoning)
		}

		run2, err := f.service.Start(ctx, f.subject, model.SessionRef{SessionID: sess.ID}, model.OutboxContentItem{Type: base.MessageTypeText, Content: "turn 2"}, nil)
		if err != nil {
			t.Fatalf("Start turn 2 on o3: %v", err)
		}
		f.wait(t, run2)

		row2, err := store.ChatSession(ctx, sess.ID)
		if err != nil || row2.ProviderID != "p2" || row2.Reasoning != "max" || !row2.FastMode {
			t.Fatalf("after turn 2 row = (provider:%q reasoning:%q fast:%v), want (p2, max, true)", row2.ProviderID, row2.Reasoning, row2.FastMode)
		}

		mu.Lock()
		got := append([]capturedTurnModel(nil), seen...)
		mu.Unlock()
		if len(got) != 2 {
			t.Fatalf("turns = %d, want 2", len(got))
		}
		if got[0].providerID != "p1" || got[0].reasoning != "max" || !got[0].fast {
			t.Fatalf("turn 1 = %+v, want p1/max/fast=true", got[0])
		}
		if got[1].providerID != "p2" || got[1].reasoning != "high" || got[1].fast {
			t.Fatalf("turn 2 = %+v, want p2/high/fast=false", got[1])
		}
	})
}

func TestSessionUpdateDuringActiveTurnAndRestartPreservesFrozenFast(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		entered := make(chan struct{}, 1)
		crash := make(chan struct{})
		var closeOnce sync.Once
		closeCrash := func() { closeOnce.Do(func() { close(crash) }) }
		defer closeCrash()

		f := newTurnFixture(t, store, handle, func(context.Context, llm.Request, func(llm.Event) error) (llm.Response, error) {
			select {
			case entered <- struct{}{}:
			default:
			}
			<-crash
			runtime.Goexit()
			return llm.Response{}, nil
		})
		f.service.settings = setting.New(store)
		f.service.resources = newSessionConfigAI(t, store, f.service.tools)

		sess, err := f.service.CreateSession(ctx, f.subject, "Restart Fast", model.ChatSessionUpdate{
			ModelID:   new("gpt-6-sol"),
			Reasoning: new("xhigh"),
			FastMode:  new(true),
		})
		if err != nil {
			t.Fatalf("CreateSession: %v", err)
		}
		f.ref = model.SessionRef{SessionID: sess.ID}
		run := f.send(t, "in-flight fast turn")
		<-entered

		updated, err := f.service.UpdateSession(ctx, f.subject, sess.ID, model.ChatSessionUpdate{
			Reasoning: new("low"),
			FastMode:  new(false),
		})
		if err != nil || !updated.Running || updated.Reasoning != "low" || updated.FastMode {
			t.Fatalf("UpdateSession while running = %+v err=%v", updated, err)
		}

		closeCrash()
		f.wait(t, run)

		var mu sync.Mutex
		var recovered capturedTurnModel
		rebuilt := rebuildChat(t, f, handle, f.service.accounts, f.service.resources, func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			mu.Lock()
			recovered = capturedTurnModel{
				modelID:    req.Model.ModelID,
				providerID: req.Model.ProviderID,
				reasoning:  req.Model.Reasoning,
				fast:       req.Model.Fast,
			}
			mu.Unlock()
			return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "recovered")}, nil
		})
		if err := rebuilt.RecoverTurns(ctx); err != nil {
			t.Fatalf("RecoverTurns: %v", err)
		}
		f.wait(t, run)

		mu.Lock()
		got := recovered
		mu.Unlock()
		if got.reasoning != "xhigh" || !got.fast {
			t.Fatalf("recovered turn = %+v, want frozen reasoning=xhigh fast=true", got)
		}
	})
}

func TestSessionConfigValidation(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		f := newTurnFixture(t, store, handle, nil)
		f.service.settings = setting.New(store)
		f.service.resources = newSessionConfigAI(t, store, f.service.tools)

		if _, err := f.service.CreateSession(ctx, f.subject, "Bad Model", model.ChatSessionUpdate{ModelID: new("does-not-exist")}); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("CreateSession unknown model err = %v, want ErrNotFound", err)
		}
		if _, err := f.service.CreateSession(ctx, f.subject, "No Tools", model.ChatSessionUpdate{ModelID: new("no-tools")}); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("CreateSession non-tool model err = %v, want ErrNotFound", err)
		}
		if _, err := f.service.CreateSession(ctx, f.subject, "Bad Reasoning", model.ChatSessionUpdate{Reasoning: new("ultra")}); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("CreateSession ultra reasoning err = %v, want ErrInvalidArgument", err)
		}

		sess, err := f.service.CreateSession(ctx, f.subject, "Good")
		if err != nil {
			t.Fatalf("CreateSession: %v", err)
		}
		if _, err := f.service.UpdateSession(ctx, f.subject, sess.ID, model.ChatSessionUpdate{ModelID: new("does-not-exist")}); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("UpdateSession unknown model err = %v, want ErrNotFound", err)
		}
		if _, err := f.service.UpdateSession(ctx, f.subject, sess.ID, model.ChatSessionUpdate{Reasoning: new("persistent")}); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("UpdateSession persistent reasoning err = %v, want ErrInvalidArgument", err)
		}
		if _, err := f.service.UpdateSession(ctx, f.subject, sess.ID, model.ChatSessionUpdate{ModelID: new("o3"), Reasoning: new("xhigh")}); err != nil {
			t.Fatalf("UpdateSession(o3, xhigh) should succeed (syntax-only): %v", err)
		}
		reset, err := f.service.UpdateSession(ctx, f.subject, sess.ID, model.ChatSessionUpdate{ModelID: new("")})
		if err != nil || reset.ModelID != "" {
			t.Fatalf("UpdateSession(modelID='') = %+v err=%v", reset, err)
		}
	})
}
