package task

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/agent"
	agentdb "github.com/vibeidle/morning/internal/agent/db"
	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/admin"
	"github.com/vibeidle/morning/internal/morning/service/ai"
	"github.com/vibeidle/morning/internal/morning/service/analyze"
	"github.com/vibeidle/morning/internal/morning/service/apikey"
	"github.com/vibeidle/morning/internal/morning/service/bot"
	"github.com/vibeidle/morning/internal/morning/service/execution"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

type multiModelSelector struct {
	defaultModel llm.ResolvedModel
	byID         map[string]llm.ResolvedModel
}

func (m multiModelSelector) SelectModel(_ context.Context, modelID string, _ llm.Requirements) (llm.ResolvedModel, error) {
	if modelID != "" {
		if resolved, ok := m.byID[modelID]; ok {
			return resolved, nil
		}
	}
	return m.defaultModel, nil
}

type wbAnalyzeChannelsStub struct {
	ch   model.Channel
	sess model.Session
}

func (s wbAnalyzeChannelsStub) GetChannel(_ context.Context, id string) (model.Channel, error) {
	if id == string(s.ch.ID) {
		return s.ch, nil
	}
	return model.Channel{}, errors.ErrNotFound
}

func (s wbAnalyzeChannelsStub) GetSession(_ context.Context, chID base.ChannelID, key string) (model.Session, error) {
	if chID == s.ch.ID && key == s.sess.ID {
		return s.sess, nil
	}
	return model.Session{}, errors.ErrNotFound
}

func (s wbAnalyzeChannelsStub) ListMessages(_ context.Context, _ base.ChannelID, _ model.MessageQuery) (model.MessagePage, error) {
	return model.MessagePage{}, nil
}

func TestWBInlineSkillsAndBotSoulExpansion(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		service := windowFixture(t, h, store, emptyChannels{}, nil, &recordingPublisher{})
		keys := apikey.New(store)
		accounts, err := admin.New(ctx, store, nil, keys, "", "")
		if err != nil {
			t.Fatal(err)
		}
		service.accounts = accounts

		agStore := agentdb.New(h)
		if err := agStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		agents := agent.NewService(agStore)
		t.Cleanup(agents.Close)

		registry, err := agenttool.NewRegistry(nil)
		if err != nil {
			t.Fatal(err)
		}
		aiSvc := ai.New(store, nil, registry, nil)
		catalog := morningtool.NewCatalog(accounts, aiSvc, registry, nil)
		ws := workspace.New(store, catalog)
		if err := ws.Initialize(ctx); err != nil {
			t.Fatal(err)
		}
		if err := registry.Register(catalog.Entries()...); err != nil {
			t.Fatal(err)
		}

		for _, sk := range []model.Skill{
			{ID: "skill-s", Name: "Skill S", Content: "SKILL_S_BODY"},
			{ID: "skill-a", Name: "Skill A", Content: "SKILL_A_BODY"},
			{ID: "skill-b", Name: "Skill B", Content: "SKILL_B_BODY"},
			{ID: "disabled-sk", Name: "Disabled", Content: "DISABLED_BODY", Disabled: true},
			{ID: "empty-sk", Name: "Empty", Content: "   \n\t  "},
		} {
			s := sk
			if err := store.CreateSkill(ctx, &s); err != nil {
				t.Fatal(err)
			}
		}

		var mu sync.Mutex
		var captured []string
		modelFn := historyModelFunc(func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			mu.Lock()
			captured = append(captured, req.Instructions)
			mu.Unlock()
			return llm.Response{Status: "completed", Text: "ok", Message: llm.TextMessage(llm.RoleAssistant, "ok")}, nil
		})
		fixedModel := llm.ResolvedModel{
			ModelID: "fixture", Protocol: "openai-responses", ForwardID: "fixture",
			Info: llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 32000, ToolCalling: true},
		}
		service.SetSkills(aiSvc)
		service.SetAgentRuntime(catalog, fixedResources{model: fixedModel}, modelFn, agents, nil)

		unboundRule, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name: new("Unbound inline skills"),
			Action: &model.AutomationAction{
				Kind:   "agent",
				Prompt: "Run /skill-a then /skill-b, ignore /unknown /disabled-sk /empty-sk.",
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		r1, err := service.Start(ctx, auth.LocalAdmin, unboundRule.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err := service.engine.Wait(ctx, r1.ID); err != nil {
			t.Fatal(err)
		}
		fin1, err := service.records.Run(ctx, r1.ID)
		if err != nil || fin1.Status != "succeeded" {
			t.Fatalf("unbound run = %+v err=%v", fin1, err)
		}
		mu.Lock()
		inst1 := captured[0]
		mu.Unlock()
		posA, posB := strings.Index(inst1, "SKILL_A_BODY"), strings.Index(inst1, "SKILL_B_BODY")
		if posA < 0 || posB < 0 || posA >= posB {
			t.Fatalf("expected skill-a before skill-b:\n%s", inst1)
		}
		if strings.Count(inst1, "SKILL_A_BODY") != 1 || strings.Count(inst1, "SKILL_B_BODY") != 1 {
			t.Fatalf("expected each skill once:\n%s", inst1)
		}
		if strings.Contains(inst1, "DISABLED_BODY") || strings.Contains(inst1, "(empty-sk)") || strings.Contains(inst1, "(unknown)") {
			t.Fatalf("disabled/empty/unknown skills must be skipped:\n%s", inst1)
		}
		for _, kw := range []string{"workspace://", "morning://bots/"} {
			if !strings.Contains(inst1, kw) {
				t.Fatalf("background instructions missing mention syntax keyword %q:\n%s", kw, inst1)
			}
		}

		botRow := model.Bot{
			ID:       base.NewBotID(),
			Slug:     "ops-soul-bot",
			Name:     "Ops Soul Bot",
			Enabled:  true,
			SoulPath: "/bots/ops-soul-bot/SOUL",
		}
		if err := store.CreateBot(ctx, &botRow); err != nil {
			t.Fatal(err)
		}
		if err := store.WorkspaceWrite(ctx, func(w *db.WorkspaceTx) error {
			if err := w.EnsureParentDirectories(botRow.SoulPath); err != nil {
				return err
			}
			_, err := w.CreateNode(botRow.SoulPath, "document", "Follow /skill-s and /skill-a.")
			return err
		}); err != nil {
			t.Fatal(err)
		}
		boundRule, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:  new("Bot bound inline skills"),
			BotID: &botRow.ID,
			Action: &model.AutomationAction{
				Kind:   "agent",
				Prompt: "Apply /skill-a and /skill-b.",
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		r2, err := service.Start(ctx, auth.LocalAdmin, boundRule.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err := service.engine.Wait(ctx, r2.ID); err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		inst2 := captured[1]
		mu.Unlock()
		posS2, posA2, posB2 := strings.Index(inst2, "SKILL_S_BODY"), strings.Index(inst2, "SKILL_A_BODY"), strings.Index(inst2, "SKILL_B_BODY")
		if posS2 < 0 || posA2 < 0 || posB2 < 0 || !(posS2 < posA2 && posA2 < posB2) {
			t.Fatalf("expected s < a < b order in bound bot run:\n%s", inst2)
		}
		if strings.Count(inst2, "SKILL_S_BODY") != 1 || strings.Count(inst2, "SKILL_A_BODY") != 1 || strings.Count(inst2, "SKILL_B_BODY") != 1 {
			t.Fatalf("expected s, a, b each once:\n%s", inst2)
		}

		if err := store.WorkspaceWrite(ctx, func(w *db.WorkspaceTx) error {
			node, err := w.Node(model.WorkspaceTarget{Path: botRow.SoulPath})
			if err != nil {
				return err
			}
			_, err = w.SaveNode(node, "Follow /skill-a only.", "")
			return err
		}); err != nil {
			t.Fatal(err)
		}
		r3, err := service.Start(ctx, auth.LocalAdmin, boundRule.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err := service.engine.Wait(ctx, r3.ID); err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		inst3 := captured[2]
		mu.Unlock()
		if strings.Contains(inst3, "SKILL_S_BODY") {
			t.Fatalf("removed SOUL skill-s must not appear in next run:\n%s", inst3)
		}
		if !strings.Contains(inst3, "SKILL_A_BODY") || !strings.Contains(inst3, "SKILL_B_BODY") {
			t.Fatalf("remaining skills missing after SOUL edit:\n%s", inst3)
		}
	})
}

func TestWBContinueSkillPrefixRunKindStabilityAndHTTPDetail(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		service := windowFixture(t, h, store, emptyChannels{}, nil, &recordingPublisher{})
		keys := apikey.New(store)
		accounts, err := admin.New(ctx, store, nil, keys, "", "")
		if err != nil {
			t.Fatal(err)
		}
		service.accounts = accounts

		agStore := agentdb.New(h)
		if err := agStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		agents := agent.NewService(agStore)
		t.Cleanup(agents.Close)

		registry, err := agenttool.NewRegistry(nil)
		if err != nil {
			t.Fatal(err)
		}
		aiSvc := ai.New(store, nil, registry, nil)
		catalog := morningtool.NewCatalog(accounts, aiSvc, registry, nil)
		ws := workspace.New(store, catalog)
		if err := ws.Initialize(ctx); err != nil {
			t.Fatal(err)
		}
		if err := registry.Register(catalog.Entries()...); err != nil {
			t.Fatal(err)
		}

		for _, sk := range []model.Skill{
			{ID: "skill-a", Name: "Skill A", Content: "BODY_A"},
			{ID: "skill-b", Name: "Skill B", Content: "BODY_B"},
			{ID: "soul-skill", Name: "Soul Skill", Content: "SOUL_ONLY_BODY"},
			{ID: analyze.SkillAnalyzeSummaryID, Name: "Analyze Summary", Content: "ANALYZE_SUMMARY_BODY"},
		} {
			s := sk
			if err := store.CreateSkill(ctx, &s); err != nil {
				t.Fatal(err)
			}
		}

		var mu sync.Mutex
		var turns []string
		modelFn := historyModelFunc(func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			mu.Lock()
			turns = append(turns, req.Instructions)
			mu.Unlock()
			return llm.Response{Status: "completed", Text: "done", Message: llm.TextMessage(llm.RoleAssistant, "done")}, nil
		})
		fixedModel := llm.ResolvedModel{
			ModelID: "fixture", Protocol: "openai-responses", ForwardID: "fixture",
			Info: llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 32000, ToolCalling: true},
		}
		service.SetSkills(aiSvc)
		service.SetAgentRuntime(catalog, fixedResources{model: fixedModel}, modelFn, agents, nil)
		execSvc := execution.New(store, service.records, service.engine, agents)
		handler := newContinueTestHandler(t, accounts, keys, execSvc, service)

		autoRule, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name: new("Auto rule with analyze-summary"),
			Action: &model.AutomationAction{
				Kind:   "agent",
				Prompt: "Analyze with /skill-a /skill-b /unknown and /analyze-summary",
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		run1, err := service.Start(ctx, auth.LocalAdmin, autoRule.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err := service.engine.Wait(ctx, run1.ID); err != nil {
			t.Fatal(err)
		}
		d1 := fetchRunDetail(t, handler, run1.ID)
		if d1.RunKind != model.RunKindAutomation {
			t.Fatalf("auto run1 RunKind = %q, want automation", d1.RunKind)
		}

		code, cont2, body2 := postContinueRun(t, handler, run1.ID, `{"prompt":"继续整理"}`)
		if code != http.StatusOK {
			t.Fatalf("continue 2 = %d: %s", code, body2)
		}
		if err := service.engine.Wait(ctx, base.RunID(cont2.ID)); err != nil {
			t.Fatal(err)
		}
		d2 := fetchRunDetail(t, handler, base.RunID(cont2.ID))
		if d2.RunKind != model.RunKindAutomation {
			t.Fatalf("auto run2 RunKind = %q, want automation", d2.RunKind)
		}
		var cfg2 model.RunConfig
		if err := json.Unmarshal(d2.Config, &cfg2); err != nil {
			t.Fatalf("decode d2 config: %v", err)
		}
		wantPrompt2 := "/skill-a /skill-b /analyze-summary\n\n继续整理"
		if cfg2.Action == nil || cfg2.Action.Prompt != wantPrompt2 {
			t.Fatalf("run2 config.action.prompt = %q, want %q", cfg2.Action.Prompt, wantPrompt2)
		}

		code, cont3, body3 := postContinueRun(t, handler, base.RunID(cont2.ID), `{"prompt":"再补充"}`)
		if code != http.StatusOK {
			t.Fatalf("continue 3 = %d: %s", code, body3)
		}
		if err := service.engine.Wait(ctx, base.RunID(cont3.ID)); err != nil {
			t.Fatal(err)
		}
		d3 := fetchRunDetail(t, handler, base.RunID(cont3.ID))
		if d3.RunKind != model.RunKindAutomation {
			t.Fatalf("auto run3 RunKind = %q, want automation", d3.RunKind)
		}
		var cfg3 model.RunConfig
		if err := json.Unmarshal(d3.Config, &cfg3); err != nil {
			t.Fatalf("decode d3 config: %v", err)
		}
		wantPrompt3 := "/skill-a /skill-b /analyze-summary\n\n再补充"
		if cfg3.Action == nil || cfg3.Action.Prompt != wantPrompt3 {
			t.Fatalf("run3 config.action.prompt = %q, want %q (single inherited prefix)", cfg3.Action.Prompt, wantPrompt3)
		}
		mu.Lock()
		t1, t2, t3 := turns[0], turns[1], turns[2]
		mu.Unlock()
		if t1 != t2 || t2 != t3 || strings.Count(t3, "ANALYZE_SUMMARY_BODY") != 1 {
			t.Fatalf("instructions drifted across continuations:\nt1=%q\nt2=%q\nt3=%q", t1, t2, t3)
		}

		botRow := model.Bot{
			ID:       base.NewBotID(),
			Slug:     "bot-cont-kind",
			Name:     "Bot Cont",
			Enabled:  true,
			SoulPath: "/bots/bot-cont-kind/SOUL",
		}
		if err := store.CreateBot(ctx, &botRow); err != nil {
			t.Fatal(err)
		}
		if err := store.WorkspaceWrite(ctx, func(w *db.WorkspaceTx) error {
			if err := w.EnsureParentDirectories(botRow.SoulPath); err != nil {
				return err
			}
			_, err := w.CreateNode(botRow.SoulPath, "document", "Always apply /soul-skill.")
			return err
		}); err != nil {
			t.Fatal(err)
		}
		botRule, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:  new("Bot rule with analyze-summary"),
			BotID: &botRow.ID,
			Action: &model.AutomationAction{
				Kind:   "agent",
				Prompt: "Check with /analyze-summary",
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		bRun1, err := service.Start(ctx, auth.LocalAdmin, botRule.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err := service.engine.Wait(ctx, bRun1.ID); err != nil {
			t.Fatal(err)
		}
		bd1 := fetchRunDetail(t, handler, bRun1.ID)
		if bd1.RunKind != model.RunKindBot {
			t.Fatalf("bot run1 RunKind = %q, want bot", bd1.RunKind)
		}
		code, bCont2, body := postContinueRun(t, handler, bRun1.ID, `{"prompt":"follow up 1"}`)
		if code != http.StatusOK {
			t.Fatalf("bot continue 2 = %d: %s", code, body)
		}
		if err := service.engine.Wait(ctx, base.RunID(bCont2.ID)); err != nil {
			t.Fatal(err)
		}
		bd2 := fetchRunDetail(t, handler, base.RunID(bCont2.ID))
		if bd2.RunKind != model.RunKindBot {
			t.Fatalf("bot run2 RunKind = %q, want bot", bd2.RunKind)
		}
		var bCfg2 model.RunConfig
		if err := json.Unmarshal(bd2.Config, &bCfg2); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(bCfg2.Action.Prompt, "soul-skill") {
			t.Fatalf("SOUL skill must not be copied into continuation prompt prefix: %q", bCfg2.Action.Prompt)
		}
		if bCfg2.Action.Prompt != "/analyze-summary\n\nfollow up 1" {
			t.Fatalf("bot run2 prompt = %q, want %q", bCfg2.Action.Prompt, "/analyze-summary\n\nfollow up 1")
		}
		code, bCont3, body := postContinueRun(t, handler, base.RunID(bCont2.ID), `{"prompt":"follow up 2"}`)
		if code != http.StatusOK {
			t.Fatalf("bot continue 3 = %d: %s", code, body)
		}
		if err := service.engine.Wait(ctx, base.RunID(bCont3.ID)); err != nil {
			t.Fatal(err)
		}
		bd3 := fetchRunDetail(t, handler, base.RunID(bCont3.ID))
		if bd3.RunKind != model.RunKindBot {
			t.Fatalf("bot run3 RunKind = %q, want bot", bd3.RunKind)
		}
		mu.Lock()
		btLast := turns[len(turns)-1]
		mu.Unlock()
		if strings.Count(btLast, "SOUL_ONLY_BODY") != 1 || strings.Count(btLast, "ANALYZE_SUMMARY_BODY") != 1 {
			t.Fatalf("bot continuation instructions missing SOUL or prompt skill once:\n%s", btLast)
		}

		ch, err := store.EnsureChannel(ctx, "discord", "acct-analyze")
		if err != nil {
			t.Fatal(err)
		}
		analyzeSvc := analyze.New(
			wbAnalyzeChannelsStub{ch: ch, sess: model.Session{ID: "room_1", ChannelID: ch.ID, Name: "VIP"}},
			nil, nil, nil, service, nil,
		)
		aRun1, err := analyzeSvc.Summarize(ctx, auth.LocalAdmin, model.RunOrigin{Kind: model.RunOriginAPI}, model.AnalyzeSummarizeInput{
			ChannelID: ch.ID,
			SessionID: "room_1",
		})
		if err != nil {
			t.Fatalf("analyze.Summarize: %v", err)
		}
		if err := service.engine.Wait(ctx, aRun1.ID); err != nil {
			t.Fatal(err)
		}
		ad1 := fetchRunDetail(t, handler, aRun1.ID)
		if ad1.RunKind != model.RunKindAnalysis {
			t.Fatalf("analyze run1 RunKind = %q, want analysis", ad1.RunKind)
		}
		var aCfg1 model.RunConfig
		if err := json.Unmarshal(ad1.Config, &aCfg1); err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(aCfg1.Action.Prompt, "/"+string(analyze.SkillAnalyzeSummaryID)+"\n\n") {
			t.Fatalf("analyze run1 prompt must start with /analyze-summary: %q", aCfg1.Action.Prompt)
		}
		code, aCont2, body := postContinueRun(t, handler, aRun1.ID, `{"prompt":"dig deeper"}`)
		if code != http.StatusOK {
			t.Fatalf("analyze continue 2 = %d: %s", code, body)
		}
		if err := service.engine.Wait(ctx, base.RunID(aCont2.ID)); err != nil {
			t.Fatal(err)
		}
		ad2 := fetchRunDetail(t, handler, base.RunID(aCont2.ID))
		if ad2.RunKind != model.RunKindAnalysis {
			t.Fatalf("analyze run2 RunKind = %q, want analysis", ad2.RunKind)
		}
		code, aCont3, body := postContinueRun(t, handler, base.RunID(aCont2.ID), `{"prompt":"final polish"}`)
		if code != http.StatusOK {
			t.Fatalf("analyze continue 3 = %d: %s", code, body)
		}
		if err := service.engine.Wait(ctx, base.RunID(aCont3.ID)); err != nil {
			t.Fatal(err)
		}
		ad3 := fetchRunDetail(t, handler, base.RunID(aCont3.ID))
		if ad3.RunKind != model.RunKindAnalysis {
			t.Fatalf("analyze run3 RunKind = %q, want analysis", ad3.RunKind)
		}
	})
}

func TestWBBotAskViaCatalogUsageSessionContinuityAndPermissions(t *testing.T) {
	t.Parallel()
	if dec := morningtool.BackgroundPermissionDecision(model.ChatPermissionReadOnly, "bot.ask", true); dec != morningtool.BackgroundDecisionAllow {
		t.Fatalf("BackgroundPermissionDecision(read_only, bot.ask, true) = %q, want allow", dec)
	}

	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		service := windowFixture(t, h, store, emptyChannels{}, nil, &recordingPublisher{})
		keys := apikey.New(store)
		accounts, err := admin.New(ctx, store, nil, keys, "", "")
		if err != nil {
			t.Fatal(err)
		}
		service.accounts = accounts

		agStore := agentdb.New(h)
		if err := agStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		agents := agent.NewService(agStore)
		t.Cleanup(agents.Close)

		botSvc := bot.New(store, service.engine, service, ReconcileBotSchedule)
		registry, err := agenttool.NewRegistry(nil)
		if err != nil {
			t.Fatal(err)
		}
		aiSvc := ai.New(store, nil, registry, nil)
		catalog := morningtool.NewCatalog(accounts, aiSvc, registry, nil)
		catalog.SetBotChecker(store)
		ws := workspace.New(store, catalog)
		if err := ws.Initialize(ctx); err != nil {
			t.Fatal(err)
		}
		botSvc.SetWorkspace(ws)
		for _, entries := range [][]agenttool.Entry{
			morningtool.BotEntries(accounts, botSvc),
			catalog.Entries(),
		} {
			if err := registry.Register(entries...); err != nil {
				t.Fatal(err)
			}
		}

		for _, sk := range []model.Skill{
			{ID: "soul-only-skill", Name: "Soul Only Skill", Content: "SOUL_ONLY_SKILL_BODY"},
			{ID: "review-skill", Name: "Review Skill", Content: "REVIEW_SKILL_BODY"},
			{ID: "extra-skill", Name: "Extra Skill", Content: "EXTRA_SKILL_BODY"},
		} {
			s := sk
			if err := store.CreateSkill(ctx, &s); err != nil {
				t.Fatal(err)
			}
		}

		reviewer := model.Bot{
			ID:          base.NewBotID(),
			Slug:        "reviewer",
			Name:        "审查专家",
			Description: "审查客户回复语气与合规",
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
			_, err := w.CreateNode(reviewer.SoulPath, "document", "严格按 /soul-only-skill 与 /review-skill 审查所有对外回复。")
			return err
		}); err != nil {
			t.Fatal(err)
		}

		var mu sync.Mutex
		var botAskReq *llm.Request
		parentStep := 0
		modelFn := historyModelFunc(func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			if req.Model.ModelID == "reviewer-model" {
				cp := req
				mu.Lock()
				botAskReq = &cp
				mu.Unlock()
				return llm.Response{
					Status:  "completed",
					Text:    "审查通过：语气礼貌清晰。",
					Message: llm.TextMessage(llm.RoleAssistant, "审查通过：语气礼貌清晰。"),
					Usage:   &llm.Usage{Input: 100, Output: 40, Total: 140},
				}, nil
			}
			mu.Lock()
			parentStep++
			step := parentStep
			mu.Unlock()
			if step == 1 {
				args, _ := json.Marshal(map[string]any{
					"name": "bot.ask",
					"args": map[string]any{
						"botID":  reviewer.ID,
						"prompt": "请按 /review-skill 与 /extra-skill 审查草稿：您好，已处理。",
					},
				})
				call := llm.ToolCall{ID: "tc_bot_ask", Name: "call", Arguments: jsontext.Value(args)}
				return llm.Response{
					Status:    "completed",
					ToolCalls: []llm.ToolCall{call},
					Message:   llm.Message{Role: llm.RoleAssistant, Parts: []llm.Part{{Type: llm.PartToolCall, ToolCall: &call}}},
					Usage:     &llm.Usage{Input: 200, Output: 50, Total: 250},
				}, nil
			}
			return llm.Response{
				Status:  "completed",
				Text:    "最终回复已采纳审查意见。",
				Message: llm.TextMessage(llm.RoleAssistant, "最终回复已采纳审查意见。"),
				Usage:   &llm.Usage{Input: 300, Output: 60, Total: 360},
			}, nil
		})

		selector := multiModelSelector{
			defaultModel: llm.ResolvedModel{
				ModelID: "parent-model", Protocol: "openai-responses", ForwardID: "parent-model",
				Info: llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 32000, ToolCalling: true},
			},
			byID: map[string]llm.ResolvedModel{
				"reviewer-model": {
					ModelID: "reviewer-model", Protocol: "openai-responses", ForwardID: "reviewer-model",
					Info: llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 32000, ToolCalling: false},
				},
			},
		}
		service.SetSkills(aiSvc)
		service.SetAgentRuntime(catalog, selector, modelFn, agents, nil)
		botSvc.SetAskRuntime(aiSvc, selector, modelFn, agents)
		execSvc := execution.New(store, service.records, service.engine, agents)
		handler := newContinueTestHandler(t, accounts, keys, execSvc, service)

		rule, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:           new("Consult reviewer bot"),
			PermissionMode: new(model.ChatPermissionReadOnly),
			Action: &model.AutomationAction{
				Kind:   "agent",
				Prompt: "先起草回复，再找 @[审查专家](morning://bots/" + string(reviewer.ID) + ") 审查。",
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		run1, err := service.Start(ctx, auth.LocalAdmin, rule.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err := service.engine.Wait(ctx, run1.ID); err != nil {
			t.Fatal(err)
		}
		d1 := fetchRunDetail(t, handler, run1.ID)
		if d1.Status != "succeeded" {
			t.Fatalf("parent run status = %s (%s)", d1.Status, d1.Error)
		}

		mu.Lock()
		gotAsk := botAskReq
		mu.Unlock()
		if gotAsk == nil {
			t.Fatal("expected bot.ask to invoke reviewer-model")
		}
		if !gotAsk.DisableTools || len(gotAsk.Tools) != 0 {
			t.Fatalf("bot.ask must run without tools: DisableTools=%v len(Tools)=%d", gotAsk.DisableTools, len(gotAsk.Tools))
		}
		if !strings.Contains(gotAsk.Instructions, "严格按 /soul-only-skill 与 /review-skill 审查所有对外回复。") {
			t.Fatalf("bot.ask instructions missing target Bot SOUL:\n%s", gotAsk.Instructions)
		}
		if strings.Count(gotAsk.Instructions, "SOUL_ONLY_SKILL_BODY") != 1 {
			t.Fatalf("bot.ask must include target SOUL-only /soul-only-skill once:\n%s", gotAsk.Instructions)
		}
		if strings.Count(gotAsk.Instructions, "REVIEW_SKILL_BODY") != 1 {
			t.Fatalf("bot.ask must include shared /review-skill once:\n%s", gotAsk.Instructions)
		}
		if strings.Count(gotAsk.Instructions, "EXTRA_SKILL_BODY") != 1 {
			t.Fatalf("bot.ask must include prompt /extra-skill once:\n%s", gotAsk.Instructions)
		}
		soulOnlyPos := strings.Index(gotAsk.Instructions, "SOUL_ONLY_SKILL_BODY")
		reviewPos := strings.Index(gotAsk.Instructions, "REVIEW_SKILL_BODY")
		extraPos := strings.Index(gotAsk.Instructions, "EXTRA_SKILL_BODY")
		if !(soulOnlyPos >= 0 && soulOnlyPos < reviewPos && reviewPos < extraPos) {
			t.Fatalf("bot.ask skills must be ordered SOUL-before-prompt (soulOnly=%d review=%d extra=%d):\n%s", soulOnlyPos, reviewPos, extraPos, gotAsk.Instructions)
		}

		if d1.Usage == nil {
			t.Fatal("expected usage on parent run")
		}
		if d1.Usage.Input != 600 || d1.Usage.Output != 150 || d1.Usage.Total != 750 {
			t.Fatalf("run total usage = %+v, want input=600 output=150 total=750", d1.Usage)
		}

		if d1.AgentLoopSessionID == "" {
			t.Fatal("expected non-empty AgentLoopSessionID on parent run")
		}
		code, contResp, contBody := postContinueRun(t, handler, run1.ID, `{"prompt":"继续微调语气"}`)
		if code != http.StatusOK {
			t.Fatalf("continue parent run after bot.ask = %d: %s", code, contBody)
		}
		if contResp.AgentLoopSessionID != d1.AgentLoopSessionID {
			t.Fatalf("continuation sessionID = %q, want parent %q", contResp.AgentLoopSessionID, d1.AgentLoopSessionID)
		}
		if err := service.engine.Wait(ctx, base.RunID(contResp.ID)); err != nil {
			t.Fatal(err)
		}

		adminCtx := morningtool.WithAccess(ctx, morningtool.Access{Subject: auth.LocalAdmin, Management: true})
		askArgs, _ := json.Marshal(map[string]any{"botID": reviewer.ID, "prompt": "简短确认"})
		outRaw, err := catalog.Call(adminCtx, "bot.ask", "", jsontext.Value(askArgs))
		if err != nil {
			t.Fatalf("catalog.Call bot.ask: %v", err)
		}
		var answer model.BotAnswer
		if err := json.Unmarshal([]byte(outRaw), &answer); err != nil {
			t.Fatalf("unmarshal bot.ask output %q: %v", outRaw, err)
		}
		if answer.BotID != reviewer.ID || answer.Name != "审查专家" || answer.Text != "审查通过：语气礼貌清晰。" {
			t.Fatalf("bot.ask answer = %+v", answer)
		}
		mu.Lock()
		secondAsk := botAskReq
		mu.Unlock()
		if secondAsk == nil || strings.Count(secondAsk.Instructions, "SOUL_ONLY_SKILL_BODY") != 1 || strings.Count(secondAsk.Instructions, "REVIEW_SKILL_BODY") != 1 || strings.Contains(secondAsk.Instructions, "EXTRA_SKILL_BODY") {
			t.Fatalf("direct bot.ask without prompt skills must still load target SOUL skills only:\n%v", secondAsk)
		}

		if _, err := store.DisableBot(ctx, reviewer.ID, time.Now()); err != nil {
			t.Fatal(err)
		}
		if _, err := catalog.Call(adminCtx, "bot.ask", "", jsontext.Value(askArgs)); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("disabled bot.ask err = %v, want ErrConflict", err)
		}
	})
}
