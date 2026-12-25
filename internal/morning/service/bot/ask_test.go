package bot_test

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/agent"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	botservice "github.com/vibeidle/morning/internal/morning/service/bot"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

type stubSkillResolver struct {
	skills map[base.SkillID]model.Skill
}

func (r stubSkillResolver) Skill(_ context.Context, id base.SkillID) (model.Skill, error) {
	sk, ok := r.skills[id]
	if !ok {
		return model.Skill{}, errors.ErrNotFound
	}
	return sk, nil
}

type recordingModelSelector struct {
	mu       sync.Mutex
	modelID  string
	req      llm.Requirements
	resolved llm.ResolvedModel
}

func (s *recordingModelSelector) SelectModel(_ context.Context, modelID string, req llm.Requirements) (llm.ResolvedModel, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.modelID = modelID
	s.req = req
	return s.resolved, nil
}

type noopLLMModel struct{}

func (noopLLMModel) Generate(context.Context, llm.Request, func(llm.Event) error) (llm.Response, error) {
	return llm.Response{}, nil
}

type recordingAgentExecutor struct {
	mu    sync.Mutex
	calls []agent.Call
	res   agent.Result
	err   error
}

func (e *recordingAgentExecutor) Run(_ context.Context, call agent.Call) (agent.Result, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.calls = append(e.calls, call)
	return e.res, e.err
}

// TestBotAskReadOnlyPromptAssemblyAndDisabledRejection verifies pure service/bot.Ask without task.Service or workflow.Engine.
func TestBotAskReadOnlyPromptAssemblyAndDisabledRejection(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		svc := botservice.New(store, nil, nil, nil)

		reviewer := model.Bot{
			ID:          base.NewBotID(),
			Slug:        "reviewer",
			Name:        "Reviewer Bot",
			Description: "Reviews replies for tone",
			Model:       "reviewer-model",
			Enabled:     true,
			SoulPath:    "/bots/reviewer/SOUL",
		}
		if err := store.CreateBot(ctx, &reviewer); err != nil {
			t.Fatal(err)
		}
		if err := store.WorkspaceWrite(ctx, func(w *db.WorkspaceTx) error {
			if err := w.EnsureParentDirectories(reviewer.SoulPath); err != nil {
				return err
			}
			_, err := w.CreateNode(reviewer.SoulPath, "document", "Follow /soul-only and /shared and /disabled.")
			return err
		}); err != nil {
			t.Fatal(err)
		}

		if _, err := svc.Ask(ctx, reviewer.ID, "Check draft"); !errors.Is(err, errors.ErrUnavailable) {
			t.Fatalf("Ask without runtime err = %v, want ErrUnavailable", err)
		}

		skills := stubSkillResolver{skills: map[base.SkillID]model.Skill{
			"soul-only": {ID: "soul-only", Name: "Soul Only", Content: "SOUL_ONLY_CONTENT"},
			"shared":    {ID: "shared", Name: "Shared", Content: "SHARED_CONTENT"},
			"extra":     {ID: "extra", Name: "Extra", Content: "EXTRA_CONTENT"},
			"disabled":  {ID: "disabled", Name: "Disabled", Content: "DISABLED_CONTENT", Disabled: true},
		}}
		selector := &recordingModelSelector{
			resolved: llm.ResolvedModel{
				ModelID:   "reviewer-model",
				Protocol:  "openai-responses",
				ForwardID: "reviewer-model",
			},
		}
		executor := &recordingAgentExecutor{
			res: agent.Result{
				Response: llm.Response{Text: "Tone looks clear and polite."},
				Usage:    &llm.Usage{Input: 100, Output: 40, Total: 140},
			},
		}
		svc.SetAskRuntime(skills, selector, noopLLMModel{}, executor)

		if _, err := svc.Ask(ctx, base.BotID("bad"), "Check draft"); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("Ask invalid botID err = %v, want ErrInvalidArgument", err)
		}
		if _, err := svc.Ask(ctx, reviewer.ID, "   "); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("Ask blank prompt err = %v, want ErrInvalidArgument", err)
		}

		collector := model.NewRunCollector()
		askCtx := model.WithRunCollector(ctx, collector)
		answer, err := svc.Ask(askCtx, reviewer.ID, "Please apply /shared and /extra to this draft.")
		if err != nil {
			t.Fatalf("Ask: %v", err)
		}
		if answer.BotID != reviewer.ID || answer.Name != "Reviewer Bot" || answer.Text != "Tone looks clear and polite." {
			t.Fatalf("unexpected answer: %+v", answer)
		}

		if selector.modelID != "reviewer-model" || selector.req.Kind != llm.KindLLM || selector.req.Tools {
			t.Fatalf("SelectModel got (%q, %+v), want (reviewer-model, KindLLM, Tools:false)", selector.modelID, selector.req)
		}
		if len(executor.calls) != 1 {
			t.Fatalf("expected 1 executor call, got %d", len(executor.calls))
		}
		call := executor.calls[0]
		if call.SessionID != "" || call.RunID != "" || call.Tools != nil {
			t.Fatalf("Ask must not attach session, run, or tool executor: SessionID=%q RunID=%q Tools=%v", call.SessionID, call.RunID, call.Tools)
		}
		if call.Request.MaxSteps != 1 || !call.Request.ReadOnly || call.Request.Management {
			t.Fatalf("Ask request bounds = MaxSteps:%d ReadOnly:%v Management:%v, want 1/true/false", call.Request.MaxSteps, call.Request.ReadOnly, call.Request.Management)
		}
		if !call.Request.Model.DisableTools || len(call.Request.Model.Tools) != 0 {
			t.Fatalf("Ask model request must disable tools: DisableTools=%v len(Tools)=%d", call.Request.Model.DisableTools, len(call.Request.Model.Tools))
		}
		inst := call.Request.Model.Instructions
		if !strings.Contains(inst, "Follow /soul-only and /shared and /disabled.") {
			t.Fatalf("missing SOUL in instructions:\n%s", inst)
		}
		if strings.Count(inst, "SOUL_ONLY_CONTENT") != 1 || strings.Count(inst, "SHARED_CONTENT") != 1 || strings.Count(inst, "EXTRA_CONTENT") != 1 {
			t.Fatalf("unexpected skill occurrences:\n%s", inst)
		}
		if strings.Contains(inst, "DISABLED_CONTENT") {
			t.Fatalf("disabled skill leaked into instructions:\n%s", inst)
		}
		p1 := strings.Index(inst, "SOUL_ONLY_CONTENT")
		p2 := strings.Index(inst, "SHARED_CONTENT")
		p3 := strings.Index(inst, "EXTRA_CONTENT")
		if !(p1 >= 0 && p1 < p2 && p2 < p3) {
			t.Fatalf("expected SOUL-before-prompt skill order (%d, %d, %d):\n%s", p1, p2, p3, inst)
		}

		usage := collector.Usage()
		if usage == nil || usage.Input != 100 || usage.Output != 40 || usage.Total != 140 {
			t.Fatalf("parent collector usage = %+v, want 100/40/140", usage)
		}

		if _, err := svc.Ask(ctx, reviewer.ID, "Plain check without prompt skills"); err != nil {
			t.Fatalf("second Ask: %v", err)
		}
		secondInst := executor.calls[1].Request.Model.Instructions
		if strings.Count(secondInst, "SOUL_ONLY_CONTENT") != 1 || strings.Count(secondInst, "SHARED_CONTENT") != 1 || strings.Contains(secondInst, "EXTRA_CONTENT") {
			t.Fatalf("prompt without skills should load SOUL skills only:\n%s", secondInst)
		}

		if _, err := store.DisableBot(ctx, reviewer.ID, time.Now()); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.Ask(ctx, reviewer.ID, "Check disabled"); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("disabled Bot Ask err = %v, want ErrConflict", err)
		}
		if len(executor.calls) != 2 {
			t.Fatalf("disabled Bot must not invoke agent executor; calls = %d", len(executor.calls))
		}
	})
}
