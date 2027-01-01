package task

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/agent"
	agentdb "github.com/vibeidle/morning/internal/agent/db"
	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	baseconf "github.com/vibeidle/morning/internal/base/conf"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	morninghttp "github.com/vibeidle/morning/internal/morning/http"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/admin"
	"github.com/vibeidle/morning/internal/morning/service/ai"
	"github.com/vibeidle/morning/internal/morning/service/analyze"
	"github.com/vibeidle/morning/internal/morning/service/apikey"
	"github.com/vibeidle/morning/internal/morning/service/events"
	"github.com/vibeidle/morning/internal/morning/service/execution"
	"github.com/vibeidle/morning/internal/morning/service/library"
	"github.com/vibeidle/morning/internal/morning/service/outbox"
	scriptservice "github.com/vibeidle/morning/internal/morning/service/script"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/internal/morningcli/integration/testsource"
	runtime "github.com/vibeidle/morning/internal/script"
	scriptdb "github.com/vibeidle/morning/internal/script/db"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/xlog"
)

func TestScriptAutomationRunOwnedEndToEndAndTrialParity(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		agentStore := agentdb.New(h)
		if err := agentStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		agents := agent.NewService(agentStore)
		t.Cleanup(agents.Close)

		scriptStore := scriptdb.New(h)
		if err := scriptStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}

		hub, err := events.New()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = hub.Close() })

		chID := retryChannel(t, store, "script-e2e")
		outboxSvc := outbox.New(store, nil, time.Second, hub)
		keys := apikey.New(store)
		accounts, err := admin.New(ctx, store, nil, keys, "", "")
		if err != nil {
			t.Fatal(err)
		}
		outboxSvc.SetAccounts(accounts)

		service := windowFixture(t, h, store, emptyChannels{}, nil, &recordingPublisher{})
		service.accounts = accounts
		ws := library.New(store, nil)

		registry, err := agenttool.NewRegistry(morningtool.LibraryEntries(accounts, ws))
		if err != nil {
			t.Fatal(err)
		}
		execSvc := execution.New(store, service.records, service.engine, agents)
		execSvc.SetScriptStore(scriptStore)
		if err := registry.Register(morningtool.AutomationEntries(accounts, service, execSvc)...); err != nil {
			t.Fatal(err)
		}
		if err := registry.Register(morningtool.OutboxEntries(accounts, outboxSvc, testOutboxChannels{})...); err != nil {
			t.Fatal(err)
		}

		aiSvc := ai.New(store, nil, registry, nil)
		catalog := morningtool.NewCatalog(accounts, aiSvc, registry, nil)
		if err := registry.Register(catalog.Entries()...); err != nil {
			t.Fatal(err)
		}

		modelFn := historyModelFunc(func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			txt := "reply:" + req.Messages[0].Parts[0].Text
			return llm.Response{
				Status:  "completed",
				Text:    txt,
				Message: llm.TextMessage(llm.RoleAssistant, txt),
				Usage:   &llm.Usage{Input: 10, Output: 5, Total: 15},
			}, nil
		})
		scripts := scriptservice.New(
			catalog,
			fixedResources{model: llm.ResolvedModel{ModelID: "fixture", Protocol: "openai-responses", ForwardID: "fixture", Info: llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 32000, ToolCalling: true}}},
			modelFn,
			agents,
			scriptStore,
		)
		t.Cleanup(scripts.Close)
		scripts.SetTables(ws)
		if err := registry.Register(scripts.Entries()...); err != nil {
			t.Fatal(err)
		}
		service.SetScriptRunner(scripts)

		futureAt := time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339)
		scriptCode := `export default async (input) => {
			morning.log("start", { ch: input.channelID });
			const parts = await Promise.all([
				morning.llm.generate({ parallel: true, prompt: "alpha" }),
				morning.llm.generate({ parallel: true, prompt: "beta" }),
			]);
			const draft = morning.call("outbox.draft", {
				to: [{ channelID: input.channelID, sessionID: input.sessionID }],
				text: parts.map(p => p.text).join(" + "),
				reason: "cold-followup",
			});
			const timer = morning.call("automation.save", {
				op: "upsert",
				dedupKey: "timer:" + input.sessionID,
				name: "Follow-up timer",
				trigger: "once",
				at: input.futureAt,
				action: { kind: "script", code: "export default () => ({ ping: true })" },
			});
			morning.log("done", { draftID: draft.outboxID, timerID: timer.id });
			return { texts: parts.map(p => p.text), hasDraft: Boolean(draft.outboxID), hasTimer: Boolean(timer.id) };
		}`
		inputJSON, err := json.Marshal(map[string]any{
			"channelID": string(chID),
			"sessionID": testsource.SessionID,
			"futureAt":  futureAt,
		})
		if err != nil {
			t.Fatal(err)
		}

		rule, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:           new("Cold follow-up script"),
			PermissionMode: new(model.ChatPermissionFullAccess),
			Action:         &model.AutomationAction{Kind: "script", Code: scriptCode, Input: inputJSON},
		})
		if err != nil {
			t.Fatalf("create script automation: %v", err)
		}
		run, err := service.Start(ctx, auth.LocalAdmin, rule.ID)
		if err != nil {
			t.Fatalf("start script automation: %v", err)
		}
		if err := service.engine.Wait(ctx, run.ID); err != nil {
			t.Fatal(err)
		}
		finished, err := service.records.Run(ctx, run.ID)
		if err != nil || finished.Status != "succeeded" {
			t.Fatalf("script run finished=%+v err=%v", finished, err)
		}
		cfg, err := finished.Config.Decode[model.RunConfig]()
		if err != nil || cfg.ScriptReceiptID == "" {
			t.Fatalf("missing pre-generated ScriptReceiptID in RunConfig: %+v %v", cfg, err)
		}
		content, err := service.records.Content(ctx, finished.ResultContentID)
		if err != nil {
			t.Fatal(err)
		}
		wantOut := `{"texts":["reply:alpha","reply:beta"],"hasDraft":true,"hasTimer":true}`
		if content.Data != wantOut {
			t.Fatalf("script automation output = %s, want %s", content.Data, wantOut)
		}
		factsContent, foundFacts, err := service.records.RunFacts(ctx, finished.ID)
		if err != nil || !foundFacts {
			t.Fatalf("expected persisted run_facts for script run: found=%v err=%v", foundFacts, err)
		}
		var facts model.RunFacts
		if err := json.Unmarshal([]byte(factsContent.Data), &facts); err != nil {
			t.Fatalf("unmarshal run_facts: %v (%s)", err, factsContent.Data)
		}
		if len(facts.Outputs) != 0 {
			t.Fatalf("expected 0 outputs for llm-only script, got %+v", facts.Outputs)
		}
		if facts.Usage == nil || facts.Usage.Input != 20 || facts.Usage.Output != 10 || facts.Usage.Total != 30 {
			t.Fatalf("expected cumulative script LLM usage {Input:20 Output:10 Total:30}, got %+v", facts.Usage)
		}

		recs, err := scriptStore.RecordsByRoot(ctx, cfg.ScriptReceiptID)
		if err != nil {
			t.Fatal(err)
		}
		names := map[string]int{}
		for _, r := range recs {
			names[r.Name]++
		}
		if names["log"] != 2 || names["outbox.draft"] != 1 || names["automation.save"] != 1 || names["llm.generate"] != 2 {
			t.Fatalf("unexpected script_call_records counts: %+v", names)
		}

		timerRow, err := store.AutomationByDedupKey(ctx, "timer:"+testsource.SessionID)
		if err != nil || timerRow.Trigger != "once" {
			t.Fatalf("expected upserted timer automation, got %+v %v", timerRow, err)
		}

		entries, err := agentStore.RunEntries(ctx, run.ID)
		if err != nil || len(entries) == 0 {
			t.Fatalf("expected agent_session_entries for run %s, got %d (%v)", run.ID, len(entries), err)
		}

		trialCtx := morningtool.WithAccess(ctx, morningtool.Access{Subject: auth.LocalAdmin, Management: true})
		trialRes, err := scripts.Run(trialCtx, runtime.Request{
			Filename: "trial.ts",
			Code:     scriptCode,
			Input:    inputJSON,
		})
		if err != nil {
			t.Fatalf("Chat execute trial run failed: %v", err)
		}
		if string(trialRes.Output) != wantOut {
			t.Fatalf("Chat execute trial output = %s, want %s", trialRes.Output, wantOut)
		}
	})
}

func TestAgentAutomationWithSkillAndRunIDAccounting(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		agentStore := agentdb.New(h)
		if err := agentStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		agents := agent.NewService(agentStore)
		t.Cleanup(agents.Close)

		keys := apikey.New(store)
		accounts, err := admin.New(ctx, store, nil, keys, "", "")
		if err != nil {
			t.Fatal(err)
		}
		service := windowFixture(t, h, store, emptyChannels{}, nil, &recordingPublisher{})
		service.accounts = accounts
		ws := library.New(store, nil)
		if err := ws.Initialize(ctx); err != nil {
			t.Fatal(err)
		}
		registry, err := agenttool.NewRegistry(morningtool.LibraryEntries(accounts, ws))
		if err != nil {
			t.Fatal(err)
		}
		aiSvc := ai.New(store, nil, registry, nil)
		catalog := morningtool.NewCatalog(accounts, aiSvc, registry, nil)
		if err := registry.Register(catalog.Entries()...); err != nil {
			t.Fatal(err)
		}

		skill := model.Skill{ID: base.SkillID("daily-brief"), Name: "Daily Brief", Content: "Always tag reports with #daily-brief."}
		if err := store.CreateSkill(ctx, &skill); err != nil {
			t.Fatal(err)
		}

		var capturedInstructions string
		step := 0
		modelFn := historyModelFunc(func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			step++
			if step == 1 {
				capturedInstructions = req.Instructions
				call := llm.ToolCall{
					ID:        "tc_1",
					Name:      "call",
					Arguments: jsontext.Value(`{"name":"doc.write","args":{"path":"/reports/daily","content":"# Report\n#daily-brief"}}`),
				}
				return llm.Response{
					Status:    "completed",
					ToolCalls: []llm.ToolCall{call},
					Message:   llm.Message{Role: llm.RoleAssistant, Parts: []llm.Part{{Type: llm.PartToolCall, ToolCall: &call}}},
					Usage:     &llm.Usage{Input: 20, Output: 10, Total: 30},
				}, nil
			}
			return llm.Response{
				Status:  "completed",
				Text:    "Report written.",
				Message: llm.TextMessage(llm.RoleAssistant, "Report written."),
				Usage:   &llm.Usage{Input: 25, Output: 5, Total: 30},
			}, nil
		})

		service.SetSkills(aiSvc)
		service.SetAgentRuntime(
			catalog,
			fixedResources{model: llm.ResolvedModel{ModelID: "fixture", Protocol: "openai-responses", ForwardID: "fixture", Info: llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 32000, ToolCalling: true}}},
			modelFn,
			agents,
			nil,
		)

		rule, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:           new("Daily brief agent"),
			PermissionMode: new(model.ChatPermissionFullAccess),
			Action: &model.AutomationAction{
				Kind:     "agent",
				Prompt:   "/" + string(skill.ID) + "\n\nWrite today's brief.",
				MaxSteps: 8,
			},
		})
		if err != nil {
			t.Fatalf("create agent automation: %v", err)
		}
		run, err := service.Start(ctx, auth.LocalAdmin, rule.ID)
		if err != nil {
			t.Fatalf("start agent automation: %v", err)
		}
		if err := service.engine.Wait(ctx, run.ID); err != nil {
			t.Fatal(err)
		}
		finished, err := service.records.Run(ctx, run.ID)
		if err != nil || finished.Status != "succeeded" {
			t.Fatalf("agent run finished=%+v err=%v", finished, err)
		}
		if !strings.Contains(capturedInstructions, "Always tag reports with #daily-brief.") {
			t.Fatalf("Skill content missing from agent instructions: %s", capturedInstructions)
		}
		readRes, err := ws.Read(auth.WithPrincipal(ctx, &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin}), model.LibraryTarget{Path: "/reports/daily"})
		if err != nil || !strings.Contains(readRes.Node.Content, "#daily-brief") {
			t.Fatalf("expected /reports/daily document written by agent, got %+v %v", readRes, err)
		}
		entries, err := agentStore.RunEntries(ctx, run.ID)
		if err != nil || len(entries) < 3 {
			t.Fatalf("expected >=3 agent_session_entries for run %s, got %d (%v)", run.ID, len(entries), err)
		}
		tokens, err := agentStore.RunTokens(ctx, run.ID)
		if err != nil || tokens != 60 {
			t.Fatalf("RunTokens = %d (%v), want 60", tokens, err)
		}
	})
}

type testOutboxChannels struct{ morningtool.OutboxChannels }

func (testOutboxChannels) ToolTimeoutMax() time.Duration { return time.Minute }

type traceTestAuth struct{}

func (traceTestAuth) CookieName() string              { return "morning_session" }
func (traceTestAuth) CheckOrigin(*http.Request) error { return nil }
func (traceTestAuth) Middleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Request = c.Request.WithContext(auth.WithPrincipal(c.Request.Context(), &auth.Principal{
			Subject: auth.LocalAdmin,
			Kind:    auth.LocalAdmin,
		}))
		c.Next()
	}
}
func (traceTestAuth) Revalidate(*http.Request) (*auth.Principal, error) {
	return &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin}, nil
}
func (traceTestAuth) VerifyBearer(context.Context, string) (*auth.Principal, error) {
	return &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin}, nil
}

type traceTestChannels struct{ morninghttp.ChannelService }

func (traceTestChannels) SetHandler(http.Handler) {}

func (traceTestChannels) GetChannel(context.Context, string) (model.Channel, error) {
	return model.Channel{}, errors.ErrNotFound
}

func (traceTestChannels) GetSession(context.Context, base.ChannelID, string) (model.Session, error) {
	return model.Session{}, errors.ErrNotFound
}

type traceTestJWT struct{ morninghttp.JWTService }

type analyzeChannelsFixture struct {
	ch   model.Channel
	sess model.Session
	msgs []model.Message
}

func (f *analyzeChannelsFixture) GetChannel(_ context.Context, _ string) (model.Channel, error) {
	return f.ch, nil
}

func (f *analyzeChannelsFixture) GetSession(_ context.Context, _ base.ChannelID, _ string) (model.Session, error) {
	return f.sess, nil
}

func (f *analyzeChannelsFixture) ListMessages(_ context.Context, _ base.ChannelID, _ model.MessageQuery) (model.MessagePage, error) {
	return model.MessagePage{Items: f.msgs}, nil
}

func newRunTraceHandler(t *testing.T, accounts *admin.Service, keys *apikey.Service, channels morninghttp.ChannelService, execSvc *execution.Service) http.Handler {
	t.Helper()
	gin.SetMode(gin.TestMode)
	logs, err := xlog.Open(xlog.LogConfig{Level: "disabled"})
	if err != nil {
		t.Fatalf("xlog.Open: %v", err)
	}
	t.Cleanup(func() { _ = logs.Close() })
	if channels == nil {
		channels = traceTestChannels{}
	}
	httpSvc, err := morninghttp.New(morninghttp.Deps{
		Config: baseconf.HTTPConfig{
			Addr:                     "127.0.0.1:0",
			ReadHeaderTimeoutSeconds: 5,
			ReadTimeoutSeconds:       30,
			WriteTimeoutSeconds:      30,
			IdleTimeoutSeconds:       60,
			ShutdownTimeoutSeconds:   5,
			MaxHeaderBytes:           1048576,
		},
		Logs:          logs,
		Auth:          traceTestAuth{},
		Accounts:      accounts,
		Keys:          keys,
		JWT:           traceTestJWT{},
		Channels:      channels,
		Executions:    execSvc,
		AgentSessions: execSvc,
	})
	if err != nil {
		t.Fatalf("http.New: %v", err)
	}
	return httpSvc.Handler()
}

func fetchRunTrace(t *testing.T, handler http.Handler, runID base.RunID) morninghttp.RunTraceResp {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/runs/"+string(runID)+"/trace", nil)
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/runs/%s/trace = %d: %s", runID, rec.Code, rec.Body.String())
	}
	var env struct {
		Code string                   `json:"code"`
		Data morninghttp.RunTraceResp `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode /trace response: %v (%s)", err, rec.Body.String())
	}
	return env.Data
}

func TestScriptAgentDefaultToolsAndAnalyzeSummarizeTrace(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		agentStore := agentdb.New(h)
		if err := agentStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		agents := agent.NewService(agentStore)
		t.Cleanup(agents.Close)

		scriptStore := scriptdb.New(h)
		if err := scriptStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}

		keys := apikey.New(store)
		accounts, err := admin.New(ctx, store, nil, keys, "", "")
		if err != nil {
			t.Fatal(err)
		}

		chID := retryChannel(t, store, "agent-default-tools")
		chRow, err := store.Channel(ctx, string(chID))
		if err != nil {
			t.Fatal(err)
		}
		chFixture := &analyzeChannelsFixture{
			ch:   chRow,
			sess: model.Session{ID: "vip-room", ChannelID: chID, Name: "VIP Room"},
		}

		service := windowFixture(t, h, store, emptyChannels{}, nil, &recordingPublisher{})
		service.accounts = accounts

		ws := library.New(store, nil)
		if err := ws.Initialize(ctx); err != nil {
			t.Fatal(err)
		}

		registry, err := agenttool.NewRegistry(morningtool.LibraryEntries(accounts, ws))
		if err != nil {
			t.Fatal(err)
		}
		aiSvc := ai.New(store, nil, registry, nil)
		catalog := morningtool.NewCatalog(accounts, aiSvc, registry, nil)
		if err := registry.Register(catalog.Entries()...); err != nil {
			t.Fatal(err)
		}

		fixedModel := llm.ResolvedModel{
			ModelID:   "fixture",
			Protocol:  "openai-responses",
			ForwardID: "fixture",
			Info:      llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 32000, ToolCalling: true},
		}

		var toolIDsSeen [][]string
		var instructionsSeen []string
		var modelCalls atomic.Int32
		modelFn := historyModelFunc(func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			n := modelCalls.Add(1)
			ids := make([]string, 0, len(req.Tools))
			for _, td := range req.Tools {
				ids = append(ids, td.Name)
			}
			toolIDsSeen = append(toolIDsSeen, ids)
			instructionsSeen = append(instructionsSeen, req.Instructions)

			switch n {
			case 1:
				call := llm.ToolCall{
					ID:        "tc_search",
					Name:      "search",
					Arguments: jsontext.Value(`{"q":"doc.write"}`),
				}
				return llm.Response{
					Status:    "completed",
					ToolCalls: []llm.ToolCall{call},
					Message:   llm.Message{Role: llm.RoleAssistant, Parts: []llm.Part{{Type: llm.PartToolCall, ToolCall: &call}}},
					Usage:     &llm.Usage{Input: 15, Output: 5, Total: 20},
				}, nil
			case 2:
				call := llm.ToolCall{
					ID:        "tc_call_write",
					Name:      "call",
					Arguments: jsontext.Value(`{"name":"doc.write","args":{"path":"/reports/default-tools","content":"# Default Tools Verified"}}`),
				}
				return llm.Response{
					Status:    "completed",
					ToolCalls: []llm.ToolCall{call},
					Message:   llm.Message{Role: llm.RoleAssistant, Parts: []llm.Part{{Type: llm.PartToolCall, ToolCall: &call}}},
					Usage:     &llm.Usage{Input: 20, Output: 10, Total: 30},
				}, nil
			case 3:
				return llm.Response{
					Status:  "completed",
					Text:    "Default-tools agent finished cleanly.",
					Message: llm.TextMessage(llm.RoleAssistant, "Default-tools agent finished cleanly."),
					Usage:   &llm.Usage{Input: 25, Output: 5, Total: 30},
				}, nil
			case 4:
				call := llm.ToolCall{
					ID:        "tc_sum_write",
					Name:      "call",
					Arguments: jsontext.Value(`{"name":"doc.write","args":{"path":"/collections/agent-default-tools/VIP Room/SUMMARY","content":"# VIP Room Summary"}}`),
				}
				return llm.Response{
					Status:    "completed",
					ToolCalls: []llm.ToolCall{call},
					Message:   llm.Message{Role: llm.RoleAssistant, Parts: []llm.Part{{Type: llm.PartToolCall, ToolCall: &call}}},
					Usage:     &llm.Usage{Input: 30, Output: 10, Total: 40},
				}, nil
			default:
				return llm.Response{
					Status:  "completed",
					Text:    "Analyze summary finished cleanly.",
					Message: llm.TextMessage(llm.RoleAssistant, "Analyze summary finished cleanly."),
					Usage:   &llm.Usage{Input: 20, Output: 10, Total: 30},
				}, nil
			}
		})

		scripts := scriptservice.New(catalog, fixedResources{model: fixedModel}, modelFn, agents, scriptStore)
		t.Cleanup(scripts.Close)
		scripts.SetTables(ws)
		if err := registry.Register(scripts.Entries()...); err != nil {
			t.Fatal(err)
		}

		analyzeSvc := analyze.New(chFixture, fixedResources{model: fixedModel}, modelFn, ws, service, aiSvc)
		if err := analyzeSvc.Initialize(ctx); err != nil {
			t.Fatalf("analyze.Initialize: %v", err)
		}
		if err := registry.Register(morningtool.AnalyzeEntries(accounts, analyzeSvc, chFixture)...); err != nil {
			t.Fatal(err)
		}

		service.SetScriptRunner(scripts)
		service.SetSkills(aiSvc)
		service.SetAgentRuntime(catalog, fixedResources{model: fixedModel}, modelFn, agents, nil)

		execSvc := execution.New(store, service.records, service.engine, agents)
		execSvc.SetScriptStore(scriptStore)
		traceHandler := newRunTraceHandler(t, accounts, keys, nil, execSvc)

		rule, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:           new("Default tools agent"),
			PermissionMode: new(model.ChatPermissionFullAccess),
			Action: &model.AutomationAction{
				Kind:     "agent",
				Prompt:   "Discover doc.write and write /reports/default-tools.",
				MaxSteps: 8,
			},
		})
		if err != nil {
			t.Fatalf("create default-tools agent automation: %v", err)
		}
		agentRun, err := service.Start(ctx, auth.LocalAdmin, rule.ID)
		if err != nil {
			t.Fatalf("start default-tools agent automation: %v", err)
		}
		if err := service.engine.Wait(ctx, agentRun.ID); err != nil {
			t.Fatal(err)
		}
		finishedAgent, err := service.records.Run(ctx, agentRun.ID)
		if err != nil || finishedAgent.Status != "succeeded" {
			t.Fatalf("default-tools agent run finished=%+v err=%v", finishedAgent, err)
		}
		if len(toolIDsSeen) < 1 {
			t.Fatal("expected model to be invoked at least once")
		}
		for _, wantTool := range []string{"search", "call", "execute"} {
			if !slices.Contains(toolIDsSeen[0], wantTool) {
				t.Fatalf("default agent tools = %v, missing %q", toolIDsSeen[0], wantTool)
			}
		}
		if slices.Contains(toolIDsSeen[0], "ask_user") {
			t.Fatalf("default agent tools unexpectedly included ask_user: %v", toolIDsSeen[0])
		}
		doc, err := ws.Read(auth.WithPrincipal(ctx, &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin}), model.LibraryTarget{Path: "/reports/default-tools"})
		if err != nil || !strings.Contains(doc.Node.Content, "Default Tools Verified") {
			t.Fatalf("expected /reports/default-tools written by default-tools agent, got %+v %v", doc, err)
		}
		agentEntries, err := agentStore.RunEntries(ctx, agentRun.ID)
		if err != nil || len(agentEntries) < 4 {
			t.Fatalf("expected >=4 agent_session_entries for default-tools agent run %s, got %d (%v)", agentRun.ID, len(agentEntries), err)
		}
		agentTrace := fetchRunTrace(t, traceHandler, agentRun.ID)
		if agentTrace.Run.Status != "succeeded" || len(agentTrace.Timeline) < 3 {
			t.Fatalf("expected populated trace timeline for default-tools agent run, got status=%s len=%d", agentTrace.Run.Status, len(agentTrace.Timeline))
		}

		sumRun, err := analyzeSvc.Summarize(ctx, auth.LocalAdmin, model.RunOrigin{Kind: model.RunOriginAPI}, model.AnalyzeSummarizeInput{
			ChannelID: chID,
			SessionID: "vip-room",
			Focus:     "key risks",
		})
		if err != nil {
			t.Fatalf("analyze.Summarize: %v", err)
		}
		if err := service.engine.Wait(ctx, sumRun.ID); err != nil {
			t.Fatal(err)
		}
		finishedSum, err := service.records.Run(ctx, sumRun.ID)
		if err != nil || finishedSum.Status != "succeeded" {
			t.Fatalf("analyze.summarize run finished=%+v err=%v", finishedSum, err)
		}
		if len(instructionsSeen) < 4 || !strings.Contains(instructionsSeen[3], "analyze-summary") {
			t.Fatalf("expected analyze-summary skill in summarize agent instructions")
		}
		sumEntries, err := agentStore.RunEntries(ctx, sumRun.ID)
		if err != nil || len(sumEntries) < 3 {
			t.Fatalf("expected >=3 agent_session_entries for analyze.summarize run %s, got %d (%v)", sumRun.ID, len(sumEntries), err)
		}
		sumTrace := fetchRunTrace(t, traceHandler, sumRun.ID)
		if sumTrace.Run.Status != "succeeded" || len(sumTrace.Timeline) < 2 {
			t.Fatalf("expected populated trace timeline for analyze.summarize run, got status=%s len=%d", sumTrace.Run.Status, len(sumTrace.Timeline))
		}

		adminCtx := morningtool.WithAccess(ctx, morningtool.Access{Subject: auth.LocalAdmin, Management: true})
		if _, err := catalog.Resolve(adminCtx, "call"); err == nil || !strings.Contains(err.Error(), "call cannot call itself") {
			t.Fatalf("catalog.Resolve(call) = %v, want 'call cannot call itself'", err)
		}
		if _, err := catalog.ResolveDeclaration(adminCtx, "ask_user"); err == nil {
			t.Fatal("catalog.ResolveDeclaration(ask_user) succeeded without chat session")
		}
		nonAdminCtx := morningtool.WithAccess(ctx, morningtool.Access{Subject: "non-admin-user", Management: true})
		if _, err := catalog.ResolveDeclaration(nonAdminCtx, "call"); err == nil {
			t.Fatal("catalog.ResolveDeclaration(call) succeeded for non-admin")
		}
	})
}

type mapCallingInstalled struct {
	fixtureFunctions
	runFn func(context.Context) (runtime.Result, error)
}

func (m *mapCallingInstalled) RunAccepted(ctx context.Context, _ *model.PluginSnapshot, _ *model.InvocationInput) (runtime.Result, error) {
	return m.runFn(ctx)
}

// TestInstalledFunctionAnalyzeMapNoDeadlock verifies that a MaxParallel=1 installed_function Run
// invoking analyze.Service.Map does not deadlock on the single workflow slot because executeInstalled
// omits workflow.WithFlow and lets analyze.map fall back to its bounded worker pool.
func TestInstalledFunctionAnalyzeMapNoDeadlock(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		chID := retryChannel(t, store, "installed-map-nodeadlock")
		chRow, err := store.Channel(ctx, string(chID))
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC().Truncate(time.Second)
		chFixture := &analyzeChannelsFixture{
			ch:   chRow,
			sess: model.Session{ID: "room_deadlock", ChannelID: chID, Name: "Deadlock Check Room"},
			msgs: []model.Message{
				{ID: "m1", ChannelID: chID, SessionID: "room_deadlock", SenderID: "alice", Content: "Need Q4 pricing update", Time: now.Add(-2 * time.Minute)},
				{ID: "m2", ChannelID: chID, SessionID: "room_deadlock", SenderID: "bob", Content: "Will send revised quote tomorrow", Time: now.Add(-1 * time.Minute)},
			},
		}

		fixedModel := llm.ResolvedModel{
			ModelID:   "fixture",
			Protocol:  "openai-responses",
			ForwardID: "fixture",
			Info:      llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 32000, ToolCalling: true},
		}
		modelFn := historyModelFunc(func(_ context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			txt := `{"chunkSummary":"Q4 pricing update requested","items":[{"title":"pricing","content":"Q4 pricing update requested","message":"#1"}]}`
			return llm.Response{
				Status:  "completed",
				Text:    txt,
				Message: llm.TextMessage(llm.RoleAssistant, txt),
				Usage:   &llm.Usage{Input: 30, Output: 15, Total: 45},
			}, nil
		})

		analyzeSvc := analyze.New(chFixture, fixedResources{model: fixedModel}, modelFn, nil, nil, nil)
		service := windowFixture(t, h, store, emptyChannels{}, nil, &recordingPublisher{})

		var mapOut model.AnalyzeMapOutput
		service.SetInstalledFunctions(&mapCallingInstalled{
			runFn: func(runCtx context.Context) (runtime.Result, error) {
				out, err := analyzeSvc.Map(runCtx, model.AnalyzeMapInput{
					ChannelID: chID,
					SessionID: "room_deadlock",
					Start:     now.Add(-5 * time.Minute).Format(time.RFC3339),
					End:       now.Add(time.Minute).Format(time.RFC3339),
					Prompt:    "Extract pricing items.",
				})
				if err != nil {
					return runtime.Result{}, err
				}
				mapOut = out
				raw, err := json.Marshal(out.Stats)
				return runtime.Result{Output: raw}, err
			},
		})

		rule, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:   new("Installed map caller"),
			Action: testFunctionAction(),
		})
		if err != nil {
			t.Fatalf("create installed automation: %v", err)
		}
		run, err := service.Start(ctx, auth.LocalAdmin, rule.ID)
		if err != nil {
			t.Fatalf("start installed automation: %v", err)
		}
		waitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if err := service.engine.Wait(waitCtx, run.ID); err != nil {
			t.Fatalf("installed_function calling analyze.map deadlocked or timed out: %v", err)
		}
		finished, err := service.records.Run(ctx, run.ID)
		if err != nil || finished.Status != "succeeded" {
			t.Fatalf("installed run finished=%+v err=%v", finished, err)
		}
		if mapOut.Stats.SucceededChunks < 1 || mapOut.Stats.ExtractedItems < 1 {
			t.Fatalf("unexpected analyze.map stats = %+v, want >=1 chunk and >=1 item", mapOut.Stats)
		}
	})
}

func TestAgentRunCollectorInsertedRowsCumulativeUsageAndAnalyzeProvenance(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		adminCtx := auth.WithPrincipal(ctx, &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		agentStore := agentdb.New(h)
		if err := agentStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		agents := agent.NewService(agentStore)
		t.Cleanup(agents.Close)

		keys := apikey.New(store)
		accounts, err := admin.New(ctx, store, nil, keys, "", "")
		if err != nil {
			t.Fatal(err)
		}

		chID := retryChannel(t, store, "run-collector-e2e")
		chRow, err := store.Channel(ctx, string(chID))
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC().Truncate(time.Second)
		chFixture := &analyzeChannelsFixture{
			ch:   chRow,
			sess: model.Session{ID: "room_collect", ChannelID: chID, Name: "Collector Room"},
			msgs: []model.Message{
				{ID: "m1", ChannelID: chID, SessionID: "room_collect", SenderID: "alice", Content: "Issue 1: checkout latency", Time: now.Add(-2 * time.Minute)},
				{ID: "m2", ChannelID: chID, SessionID: "room_collect", SenderID: "bob", Content: "Issue 2: invoice currency bug", Time: now.Add(-1 * time.Minute)},
			},
		}

		service := windowFixture(t, h, store, emptyChannels{}, nil, &recordingPublisher{})
		service.accounts = accounts

		ws := library.New(store, nil)
		if err := ws.Initialize(ctx); err != nil {
			t.Fatal(err)
		}
		itemsTblRes, err := ws.CreateTable(adminCtx, []byte(`{"path":"/reports/items","fields":[{"name":"topic","kind":"text","primary":true},{"name":"message","kind":"message"}]}`), "")
		if err != nil || itemsTblRes.Status != "committed" {
			t.Fatalf("create items table: %+v %v", itemsTblRes, err)
		}
		itemsTblID := itemsTblRes.Items[0].NodeID

		logTblRes, err := ws.CreateTable(adminCtx, []byte(`{"path":"/reports/log","fields":[{"name":"notes","kind":"text","primary":true}]}`), "")
		if err != nil || logTblRes.Status != "committed" {
			t.Fatalf("create log table: %+v %v", logTblRes, err)
		}
		logTblID := logTblRes.Items[0].NodeID

		fixedModel := llm.ResolvedModel{
			ModelID:   "fixture",
			Protocol:  "openai-responses",
			ForwardID: "fixture",
			Info:      llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 32000, ToolCalling: true},
		}

		var agentTurn atomic.Int32
		agentModelFn := historyModelFunc(func(_ context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			switch agentTurn.Add(1) {
			case 1:
				mapArgs, _ := json.Marshal(map[string]any{
					"name": "analyze.map",
					"args": map[string]any{
						"channelID": string(chID),
						"sessionID": "room_collect",
						"start":     now.Add(-5 * time.Minute).Format(time.RFC3339),
						"end":       now.Add(time.Minute).Format(time.RFC3339),
						"prompt":    "Extract issues",
						"table":     "/reports/items",
					},
				})
				call := llm.ToolCall{ID: "tc_map", Name: "call", Arguments: mapArgs}
				return llm.Response{
					Status:    "completed",
					ToolCalls: []llm.ToolCall{call},
					Message:   llm.Message{Role: llm.RoleAssistant, Parts: []llm.Part{{Type: llm.PartToolCall, ToolCall: &call}}},
					Usage:     &llm.Usage{Input: 100, CacheRead: 20, Output: 10, Reasoning: 2, Total: 110},
				}, nil
			case 2:
				upsertCall := llm.ToolCall{
					ID:        "tc_upsert",
					Name:      "call",
					Arguments: jsontext.Value(`{"name":"table.upsert","args":{"table":"/reports/log","rows":[{"notes":"run completed"}]}}`),
				}
				docCall := llm.ToolCall{
					ID:        "tc_doc",
					Name:      "call",
					Arguments: jsontext.Value(`{"name":"doc.write","args":{"path":"/reports/summary","content":"# Summary\n2 issues extracted."}}`),
				}
				return llm.Response{
					Status:    "completed",
					ToolCalls: []llm.ToolCall{upsertCall, docCall},
					Message: llm.Message{
						Role: llm.RoleAssistant,
						Parts: []llm.Part{
							{Type: llm.PartToolCall, ToolCall: &upsertCall},
							{Type: llm.PartToolCall, ToolCall: &docCall},
						},
					},
					Usage: &llm.Usage{Input: 120, CacheRead: 60, Output: 12, Reasoning: 3, Total: 132},
				}, nil
			default:
				return llm.Response{
					Status:  "completed",
					Text:    "All done.",
					Message: llm.TextMessage(llm.RoleAssistant, "All done."),
					Usage:   &llm.Usage{Input: 130, CacheRead: 80, Output: 20, Reasoning: 4, Total: 150},
				}, nil
			}
		})

		mapModelFn := historyModelFunc(func(_ context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			txt := `{"chunkSummary":"Two issues","items":[{"topic":"checkout latency","message":"#1"},{"topic":"invoice currency bug","message":"#2"}]}`
			return llm.Response{
				Status:  "completed",
				Text:    txt,
				Message: llm.TextMessage(llm.RoleAssistant, txt),
				Usage:   &llm.Usage{Input: 50, CacheRead: 10, Output: 15, Reasoning: 5, Total: 65},
			}, nil
		})

		registry, err := agenttool.NewRegistry(morningtool.LibraryEntries(accounts, ws))
		if err != nil {
			t.Fatal(err)
		}
		aiSvc := ai.New(store, nil, registry, nil)
		analyzeSvc := analyze.New(chFixture, fixedResources{model: fixedModel}, mapModelFn, ws, service, aiSvc)
		if err := registry.Register(morningtool.AnalyzeEntries(accounts, analyzeSvc, chFixture)...); err != nil {
			t.Fatal(err)
		}
		catalog := morningtool.NewCatalog(accounts, aiSvc, registry, nil)
		if err := registry.Register(catalog.Entries()...); err != nil {
			t.Fatal(err)
		}
		service.SetSkills(aiSvc)
		service.SetAgentRuntime(catalog, fixedResources{model: fixedModel}, agentModelFn, agents, nil)

		rule, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:           new("Collector E2E Agent"),
			PermissionMode: new(model.ChatPermissionFullAccess),
			Action: &model.AutomationAction{
				Kind:     "agent",
				Prompt:   "Run map, log, and write summary.",
				MaxSteps: 8,
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		run, err := service.Start(ctx, auth.LocalAdmin, rule.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err := service.engine.Wait(ctx, run.ID); err != nil {
			t.Fatal(err)
		}
		finished, err := service.records.Run(ctx, run.ID)
		if err != nil || finished.Status != "succeeded" {
			t.Fatalf("run finished=%+v err=%v", finished, err)
		}
		if finished.InsertedRows != 3 {
			t.Fatalf("runs.inserted_rows = %d, want 3 (2 from analyze.map + 1 from table.upsert)", finished.InsertedRows)
		}

		resContent, err := service.records.Content(ctx, finished.ResultContentID)
		if err != nil {
			t.Fatal(err)
		}
		var parsed struct {
			Text         string            `json:"text"`
			InsertedRows int64             `json:"insertedRows"`
			Usage        *llm.Usage        `json:"usage"`
			Outputs      []model.RunOutput `json:"outputs"`
		}
		if err := json.Unmarshal([]byte(resContent.Data), &parsed); err != nil {
			t.Fatalf("unmarshal runs.result: %v (%s)", err, resContent.Data)
		}
		if parsed.InsertedRows != 3 {
			t.Fatalf("runs.result.insertedRows = %d, want 3", parsed.InsertedRows)
		}
		if parsed.Usage == nil || parsed.Usage.Input != 400 || parsed.Usage.CacheRead != 170 || parsed.Usage.Output != 57 || parsed.Usage.Reasoning != 14 || parsed.Usage.Total != 457 {
			t.Fatalf("cumulative usage = %+v, want {Input:400 CacheRead:170 Output:57 Reasoning:14 Total:457}", parsed.Usage)
		}
		if len(parsed.Outputs) != 3 {
			t.Fatalf("runs.result.outputs len = %d, want 3: %+v", len(parsed.Outputs), parsed.Outputs)
		}
		byID := map[base.LibraryNodeID]model.RunOutput{}
		for _, o := range parsed.Outputs {
			byID[o.NodeID] = o
		}
		if byID[itemsTblID].Inserted != 2 || byID[itemsTblID].Kind != "table" || byID[itemsTblID].Path != "/reports/items" {
			t.Fatalf("unexpected items output: %+v", byID[itemsTblID])
		}
		if byID[logTblID].Inserted != 1 || byID[logTblID].Kind != "table" || byID[logTblID].Path != "/reports/log" {
			t.Fatalf("unexpected log output: %+v", byID[logTblID])
		}

		var provRows []model.LibraryRow
		if err := store.LibraryRead(adminCtx, func(w *db.LibraryTx) error {
			var rErr error
			provRows, rErr = w.QueryLibraryRows("r.table_id = ?", []any{itemsTblID}, "r.id ASC", 10)
			return rErr
		}); err != nil {
			t.Fatal(err)
		}
		if len(provRows) != 2 {
			t.Fatalf("expected 2 rows in /reports/items, got %d", len(provRows))
		}
	})
}

type countingTraceLibrary struct {
	morninghttp.LibraryService
	reads atomic.Int64
}

func (c *countingTraceLibrary) Read(ctx context.Context, target model.LibraryTarget) (model.LibraryNodeView, error) {
	c.reads.Add(1)
	return c.LibraryService.Read(ctx, target)
}

func newFullRunHTTPHandler(t *testing.T, accounts *admin.Service, keys *apikey.Service, execSvc *execution.Service, tasks *Service, ws morninghttp.LibraryService) http.Handler {
	t.Helper()
	gin.SetMode(gin.TestMode)
	logs, err := xlog.Open(xlog.LogConfig{Level: "disabled"})
	if err != nil {
		t.Fatalf("xlog.Open: %v", err)
	}
	t.Cleanup(func() { _ = logs.Close() })
	if execSvc != nil {
		if tasks != nil {
			execSvc.SetActiveRunOutputs(tasks.ActiveRunOutputs)
		}
		if ws != nil {
			execSvc.SetLibraryReader(ws)
		}
	}
	httpSvc, err := morninghttp.New(morninghttp.Deps{
		Config: baseconf.HTTPConfig{
			Addr:                     "127.0.0.1:0",
			ReadHeaderTimeoutSeconds: 5,
			ReadTimeoutSeconds:       30,
			WriteTimeoutSeconds:      30,
			IdleTimeoutSeconds:       60,
			ShutdownTimeoutSeconds:   5,
			MaxHeaderBytes:           1048576,
		},
		Logs:          logs,
		Auth:          traceTestAuth{},
		Accounts:      accounts,
		Keys:          keys,
		JWT:           traceTestJWT{},
		Channels:      traceTestChannels{},
		Executions:    execSvc,
		AgentSessions: execSvc,
		Automations:   tasks,
		Library:       ws,
	})
	if err != nil {
		t.Fatalf("http.New: %v", err)
	}
	return httpSvc.Handler()
}

func fetchRunDetail(t *testing.T, handler http.Handler, runID base.RunID) morninghttp.RunDetailResp {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/runs/"+string(runID), nil)
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/runs/%s = %d: %s", runID, rec.Code, rec.Body.String())
	}
	var env struct {
		Code string                    `json:"code"`
		Data morninghttp.RunDetailResp `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode /runs/{id} response: %v (%s)", err, rec.Body.String())
	}
	return env.Data
}

func TestScriptRunFactsAuthoritativeAndNonColliding(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		adminCtx := auth.WithPrincipal(ctx, &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		agentStore := agentdb.New(h)
		if err := agentStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		agents := agent.NewService(agentStore)
		t.Cleanup(agents.Close)

		scriptStore := scriptdb.New(h)
		if err := scriptStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		keys := apikey.New(store)
		accounts, err := admin.New(ctx, store, nil, keys, "", "")
		if err != nil {
			t.Fatal(err)
		}
		service := windowFixture(t, h, store, emptyChannels{}, nil, &recordingPublisher{})
		service.accounts = accounts
		ws := library.New(store, nil)
		if err := ws.Initialize(ctx); err != nil {
			t.Fatal(err)
		}
		tblRes, err := ws.CreateTable(adminCtx, []byte(`{"path":"/scripts/items","fields":[{"name":"title","kind":"text","primary":true}]}`), "")
		if err != nil || tblRes.Status != "committed" {
			t.Fatalf("seed table: %+v %v", tblRes, err)
		}
		tblID := tblRes.Items[0].NodeID

		registry, err := agenttool.NewRegistry(morningtool.LibraryEntries(accounts, ws))
		if err != nil {
			t.Fatal(err)
		}
		execSvc := execution.New(store, service.records, service.engine, agents)
		execSvc.SetScriptStore(scriptStore)
		aiSvc := ai.New(store, nil, registry, nil)
		catalog := morningtool.NewCatalog(accounts, aiSvc, registry, nil)
		if err := registry.Register(catalog.Entries()...); err != nil {
			t.Fatal(err)
		}
		modelFn := historyModelFunc(func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			return llm.Response{
				Status:  "completed",
				Text:    "ok:" + req.Messages[0].Parts[0].Text,
				Message: llm.TextMessage(llm.RoleAssistant, "ok"),
				Usage:   &llm.Usage{Input: 12, CacheRead: 4, Output: 8, Total: 20},
			}, nil
		})
		scripts := scriptservice.New(
			catalog,
			fixedResources{model: llm.ResolvedModel{ModelID: "fixture", Protocol: "openai-responses", ForwardID: "fixture", Info: llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 32000, ToolCalling: true}}},
			modelFn,
			agents,
			scriptStore,
		)
		t.Cleanup(scripts.Close)
		scripts.SetTables(ws)
		service.SetScriptRunner(scripts)
		handler := newFullRunHTTPHandler(t, accounts, keys, execSvc, service, ws)

		runScript := func(name, code string) (base.RunID, morninghttp.RunDetailResp, morninghttp.RunTraceResp) {
			t.Helper()
			rule, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
				Name:           new(name),
				PermissionMode: new(model.ChatPermissionFullAccess),
				Action:         &model.AutomationAction{Kind: "script", Code: code},
			})
			if err != nil {
				t.Fatalf("create %s: %v", name, err)
			}
			run, err := service.Start(ctx, auth.LocalAdmin, rule.ID)
			if err != nil {
				t.Fatalf("start %s: %v", name, err)
			}
			if err := service.engine.Wait(ctx, run.ID); err != nil {
				t.Fatalf("wait %s: %v", name, err)
			}
			finished, err := service.records.Run(ctx, run.ID)
			if err != nil || finished.Status != "succeeded" {
				t.Fatalf("%s finished=%+v err=%v", name, finished, err)
			}
			return finished.ID, fetchRunDetail(t, handler, finished.ID), fetchRunTrace(t, handler, finished.ID)
		}

		_, detail1, trace1 := runScript("llm-only", `export default async () => {
			const res = await morning.llm.generate({ prompt: "hello" });
			return { answer: res.text };
		}`)
		if detail1.InsertedRows != 0 || detail1.Usage == nil || detail1.Usage.Total != 20 || detail1.Usage.CacheRead != 4 {
			t.Fatalf("case 1 detail facts = rows:%d usage:%+v", detail1.InsertedRows, detail1.Usage)
		}
		if trace1.Run.Usage == nil || trace1.Run.Usage.Total != 20 || len(trace1.Artifacts) != 0 {
			t.Fatalf("case 1 trace facts = usage:%+v artifacts:%+v", trace1.Run.Usage, trace1.Artifacts)
		}
		if string(detail1.Result) != `{"answer":"ok:hello"}` {
			t.Fatalf("case 1 business result = %s", detail1.Result)
		}

		runID2, detail2, trace2 := runScript("array-return", `export default async () => {
			await morning.llm.generate({ prompt: "arr" });
			morning.call("table.upsert", { table: "/scripts/items", rows: [{ title: "A1" }, { title: "A2" }] });
			return ["A1", "A2"];
		}`)
		finished2, _ := service.records.Run(ctx, runID2)
		if finished2.InsertedRows != 2 || detail2.InsertedRows != 2 || trace2.Run.InsertedRows != 2 {
			t.Fatalf("case 2 insertedRows mismatch: db=%d detail=%d trace=%d", finished2.InsertedRows, detail2.InsertedRows, trace2.Run.InsertedRows)
		}
		if string(detail2.Result) != `["A1","A2"]` {
			t.Fatalf("case 2 array business result corrupted: %s", detail2.Result)
		}
		if detail2.Usage == nil || detail2.Usage.Total != 20 {
			t.Fatalf("case 2 usage lost on array return: %+v", detail2.Usage)
		}
		if len(trace2.Artifacts) != 1 || trace2.Artifacts[0].NodeID != string(tblID) || trace2.Artifacts[0].InsertedRows != 2 {
			t.Fatalf("case 2 artifacts lost on array return: %+v", trace2.Artifacts)
		}

		_, detail2b, trace2b := runScript("scalar-return", `export default () => {
			morning.call("table.upsert", { table: "/scripts/items", rows: [{ title: "S1" }] });
			return "done-scalar";
		}`)
		if detail2b.InsertedRows != 1 || string(detail2b.Result) != `"done-scalar"` || len(trace2b.Artifacts) != 1 || trace2b.Artifacts[0].InsertedRows != 1 {
			t.Fatalf("case 2b scalar return mismatch: rows=%d result=%s artifacts=%+v", detail2b.InsertedRows, detail2b.Result, trace2b.Artifacts)
		}

		runID3, detail3, trace3 := runScript("colliding-keys", `export default async () => {
			await morning.llm.generate({ prompt: "collide" });
			morning.call("table.upsert", { table: "/scripts/items", rows: [{ title: "RealRow" }] });
			return {
				note: "kept",
				insertedRows: 999,
				usage: { input: 999, output: 999, total: 1998 },
				outputs: [{ nodeID: "node_01fake000000000000000000", kind: "document", path: "/spoofed/report" }]
			};
		}`)
		finished3, _ := service.records.Run(ctx, runID3)
		if finished3.InsertedRows != 1 || detail3.InsertedRows != 1 || trace3.Run.InsertedRows != 1 {
			t.Fatalf("case 3 fake insertedRows leaked: db=%d detail=%d trace=%d", finished3.InsertedRows, detail3.InsertedRows, trace3.Run.InsertedRows)
		}
		if detail3.Usage == nil || detail3.Usage.Total != 20 || trace3.Run.Usage == nil || trace3.Run.Usage.Total != 20 {
			t.Fatalf("case 3 fake usage leaked: detail=%+v trace=%+v", detail3.Usage, trace3.Run.Usage)
		}
		if len(trace3.Artifacts) != 1 || trace3.Artifacts[0].NodeID != string(tblID) || trace3.Artifacts[0].Path != "/scripts/items" {
			t.Fatalf("case 3 fake outputs leaked into /trace: %+v", trace3.Artifacts)
		}
		var biz3 map[string]any
		if err := json.Unmarshal(detail3.Result, &biz3); err != nil || biz3["note"] != "kept" {
			t.Fatalf("case 3 business output lost: %s (%v)", detail3.Result, err)
		}
	})
}

func TestActiveRunTraceLiveOutputsAndZeroRead(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		adminCtx := auth.WithPrincipal(ctx, &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		agentStore := agentdb.New(h)
		if err := agentStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		agents := agent.NewService(agentStore)
		t.Cleanup(agents.Close)

		keys := apikey.New(store)
		accounts, err := admin.New(ctx, store, nil, keys, "", "")
		if err != nil {
			t.Fatal(err)
		}
		service := windowFixture(t, h, store, emptyChannels{}, nil, &recordingPublisher{})
		service.accounts = accounts
		ws := library.New(store, nil)
		if err := ws.Initialize(ctx); err != nil {
			t.Fatal(err)
		}
		tblRes, err := ws.CreateTable(adminCtx, []byte(`{"path":"/live/items","fields":[{"name":"title","kind":"text","primary":true}]}`), "")
		if err != nil || tblRes.Status != "committed" {
			t.Fatalf("seed table: %+v %v", tblRes, err)
		}
		tblID := tblRes.Items[0].NodeID

		turn2Entered := make(chan struct{})
		releaseTurn2 := make(chan struct{})
		var turn atomic.Int32
		modelFn := historyModelFunc(func(_ context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			switch turn.Add(1) {
			case 1:
				docCall := llm.ToolCall{
					ID:        "tc_doc",
					Name:      "call",
					Arguments: jsontext.Value(`{"name":"doc.write","args":{"path":"/live/report","content":"# Live Report\nSee [Items](/live/items)\n"}}`),
				}
				rowCall := llm.ToolCall{
					ID:        "tc_row",
					Name:      "call",
					Arguments: jsontext.Value(`{"name":"table.upsert","args":{"table":"/live/items","rows":[{"title":"Live item 1"}]}}`),
				}
				return llm.Response{
					Status:    "completed",
					ToolCalls: []llm.ToolCall{docCall, rowCall},
					Message: llm.Message{
						Role: llm.RoleAssistant,
						Parts: []llm.Part{
							{Type: llm.PartToolCall, ToolCall: &docCall},
							{Type: llm.PartToolCall, ToolCall: &rowCall},
						},
					},
					Usage: &llm.Usage{Input: 80, CacheRead: 10, Output: 20, Total: 100},
				}, nil
			default:
				close(turn2Entered)
				<-releaseTurn2
				return llm.Response{
					Status:  "completed",
					Text:    "Finished live run.",
					Message: llm.TextMessage(llm.RoleAssistant, "Finished live run."),
					Usage:   &llm.Usage{Input: 90, CacheRead: 50, Output: 10, Total: 100},
				}, nil
			}
		})

		fixedModel := llm.ResolvedModel{
			ModelID:   "fixture",
			Protocol:  "openai-responses",
			ForwardID: "fixture",
			Info:      llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 32000, ToolCalling: true},
		}
		registry, err := agenttool.NewRegistry(morningtool.LibraryEntries(accounts, ws))
		if err != nil {
			t.Fatal(err)
		}
		aiSvc := ai.New(store, nil, registry, nil)
		catalog := morningtool.NewCatalog(accounts, aiSvc, registry, nil)
		if err := registry.Register(catalog.Entries()...); err != nil {
			t.Fatal(err)
		}
		service.SetSkills(aiSvc)
		service.SetAgentRuntime(catalog, fixedResources{model: fixedModel}, modelFn, agents, nil)

		spyWS := &countingTraceLibrary{LibraryService: ws}
		execSvc := execution.New(store, service.records, service.engine, agents)
		handler := newFullRunHTTPHandler(t, accounts, keys, execSvc, service, spyWS)

		rule, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:           new("Barrier Live Agent"),
			PermissionMode: new(model.ChatPermissionFullAccess),
			Action: &model.AutomationAction{
				Kind:     "agent",
				Prompt:   "Write report and upsert item.",
				MaxSteps: 4,
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		run, err := service.Start(ctx, auth.LocalAdmin, rule.ID)
		if err != nil {
			t.Fatal(err)
		}

		select {
		case <-turn2Entered:
		case <-time.After(10 * time.Second):
			t.Fatal("timed out waiting for turn 2 barrier")
		}

		spyWS.reads.Store(0)
		liveTrace := fetchRunTrace(t, handler, run.ID)
		if liveTrace.Run.Status != "running" {
			t.Fatalf("expected active running status, got %q", liveTrace.Run.Status)
		}
		if got := spyWS.reads.Load(); got != 0 {
			t.Fatalf("active /trace called library.Read %d times, want 0", got)
		}
		if len(liveTrace.Artifacts) != 2 {
			t.Fatalf("expected 2 live committed artifacts while running, got %+v", liveTrace.Artifacts)
		}
		byPath := map[string]morninghttp.TraceArtifactResp{}
		for _, art := range liveTrace.Artifacts {
			byPath[art.Path] = art
			if art.Content != "" {
				t.Fatalf("active /trace must not return document content: %+v", art)
			}
		}
		if rep := byPath["/live/report"]; rep.Kind != "document" || !rep.IsPrimary || rep.NodeID == "" {
			t.Fatalf("unexpected live report metadata: %+v", rep)
		}
		if tbl := byPath["/live/items"]; tbl.Kind != "table" || tbl.NodeID != string(tblID) || tbl.InsertedRows != 1 {
			t.Fatalf("unexpected live table metadata: %+v", tbl)
		}

		close(releaseTurn2)
		if err := service.engine.Wait(ctx, run.ID); err != nil {
			t.Fatal(err)
		}
		if leftover := service.ActiveRunOutputs(run.ID); len(leftover) != 0 {
			t.Fatalf("expected ActiveRunOutputs to be cleaned up after FinishRun, got %+v", leftover)
		}

		spyWS.reads.Store(0)
		doneTrace := fetchRunTrace(t, handler, run.ID)
		if doneTrace.Run.Status != "succeeded" {
			t.Fatalf("expected succeeded status, got %q", doneTrace.Run.Status)
		}
		if got := spyWS.reads.Load(); got != 1 {
			t.Fatalf("terminal /trace called library.Read %d times, want 1", got)
		}
		var primary *morninghttp.TraceArtifactResp
		for i := range doneTrace.Artifacts {
			if doneTrace.Artifacts[i].IsPrimary {
				primary = &doneTrace.Artifacts[i]
				break
			}
		}
		if primary == nil || primary.Path != "/live/report" || !strings.Contains(primary.Content, "# Live Report") {
			t.Fatalf("unexpected terminal primary report: %+v", primary)
		}
		if len(primary.Links) != 1 || primary.Links[0].Path != "/live/items" {
			t.Fatalf("expected terminal primary links to /live/items, got %+v", primary.Links)
		}
		if primary.Refs == nil || primary.Refs.Files[string(tblID)].Path != "/live/items" {
			t.Fatalf("expected terminal primary refs.files populated, got %+v", primary.Refs)
		}
	})
}

func TestExecuteAgentStableInstructionsAndCacheKey(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		agentStore := agentdb.New(h)
		if err := agentStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		agents := agent.NewService(agentStore)
		t.Cleanup(agents.Close)

		keys := apikey.New(store)
		accounts, err := admin.New(ctx, store, nil, keys, "", "")
		if err != nil {
			t.Fatal(err)
		}
		service := windowFixture(t, h, store, emptyChannels{}, nil, &recordingPublisher{})
		service.accounts = accounts
		ws := library.New(store, nil)
		if err := ws.Initialize(ctx); err != nil {
			t.Fatal(err)
		}
		registry, err := agenttool.NewRegistry(morningtool.LibraryEntries(accounts, ws))
		if err != nil {
			t.Fatal(err)
		}
		aiSvc := ai.New(store, nil, registry, nil)
		catalog := morningtool.NewCatalog(accounts, aiSvc, registry, nil)
		if err := registry.Register(catalog.Entries()...); err != nil {
			t.Fatal(err)
		}

		skill := model.Skill{ID: base.SkillID("cache-brief"), Name: "Cache Brief", Content: "Follow stable prompt rules."}
		if err := store.CreateSkill(ctx, &skill); err != nil {
			t.Fatal(err)
		}

		type capturedTurn struct {
			instructions string
			userText     string
			cacheKey     string
		}
		var mu sync.Mutex
		var turns []capturedTurn
		var callCount atomic.Int32
		modelFn := historyModelFunc(func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			n := callCount.Add(1)
			userText := ""
			if len(req.Messages) > 0 {
				userText = req.Messages[0].Text()
			}
			mu.Lock()
			turns = append(turns, capturedTurn{
				instructions: req.Instructions,
				userText:     userText,
				cacheKey:     req.CacheKey,
			})
			mu.Unlock()
			if n == 1 {
				call := llm.ToolCall{
					ID:        "tc_cache_1",
					Name:      "call",
					Arguments: jsontext.Value(`{"name":"doc.write","args":{"path":"/reports/cache-check","content":"ok"}}`),
				}
				return llm.Response{
					Status:    "completed",
					ToolCalls: []llm.ToolCall{call},
					Message:   llm.Message{Role: llm.RoleAssistant, Parts: []llm.Part{{Type: llm.PartToolCall, ToolCall: &call}}},
				}, nil
			}
			return llm.Response{
				Status:  "completed",
				Text:    "done",
				Message: llm.TextMessage(llm.RoleAssistant, "done"),
			}, nil
		})

		service.SetSkills(aiSvc)
		service.SetAgentRuntime(
			catalog,
			fixedResources{model: llm.ResolvedModel{ModelID: "fixture", Protocol: "openai-responses", ForwardID: "fixture", Info: llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 32000, ToolCalling: true}}},
			modelFn,
			agents,
			nil,
		)

		rule, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name: new("Weekly Executive Digest"),
			Action: &model.AutomationAction{
				Kind:     "agent",
				Prompt:   "/" + string(skill.ID) + "\n\nCompile digest.",
				MaxSteps: 4,
			},
		})
		if err != nil {
			t.Fatalf("create automation: %v", err)
		}

		run1, err := service.Start(ctx, auth.LocalAdmin, rule.ID)
		if err != nil {
			t.Fatalf("start run1: %v", err)
		}
		if err := service.engine.Wait(ctx, run1.ID); err != nil {
			t.Fatal(err)
		}
		waitRunCallbacks(t, service.engine, run1.ID)
		run2, err := service.Start(ctx, auth.LocalAdmin, rule.ID)
		if err != nil {
			t.Fatalf("start run2: %v", err)
		}
		if err := service.engine.Wait(ctx, run2.ID); err != nil {
			t.Fatal(err)
		}
		waitRunCallbacks(t, service.engine, run2.ID)

		oneOffID := base.NewRunID()
		rawOneOffCfg, err := sqltype.EncodeJSON(model.RunConfig{
			Name:    "One-off Adhoc Analysis",
			Subject: auth.LocalAdmin,
			Origin:  model.RunOrigin{Kind: model.RunOriginAPI},
			Action: &model.AutomationAction{
				Kind:     "agent",
				Prompt:   "/" + string(skill.ID) + "\n\nAdhoc task.",
				MaxSteps: 4,
			},
			MaxSteps: 4,
		})
		if err != nil {
			t.Fatalf("encode one-off cfg: %v", err)
		}
		admitted3, err := service.AdmitOneOff(ctx, model.RunAssignment{
			ID:         oneOffID,
			Lane:       string(oneOffID),
			Subject:    auth.LocalAdmin,
			OriginKind: model.RunOriginAPI,
			Config:     rawOneOffCfg,
		}, nil)
		if err != nil {
			t.Fatalf("admit one-off run3: %v", err)
		}
		run3 := admitted3.Run()
		if err := service.engine.Wait(ctx, run3.ID); err != nil {
			t.Fatal(err)
		}

		mu.Lock()
		defer mu.Unlock()
		if len(turns) != 4 {
			t.Fatalf("expected 4 total model turns (2 + 1 + 1), got %d", len(turns))
		}
		baseInst := turns[0].instructions
		for i, turn := range turns {
			if turn.instructions != baseInst {
				t.Fatalf("turn %d instructions drifted:\ngot:  %q\nwant: %q", i, turn.instructions, baseInst)
			}
			for _, dynamic := range []string{string(run1.ID), string(run2.ID), string(run3.ID), "Weekly Executive Digest", "One-off Adhoc Analysis"} {
				if strings.Contains(turn.instructions, dynamic) {
					t.Fatalf("turn %d instructions leaked dynamic value %q: %s", i, dynamic, turn.instructions)
				}
			}
			if !strings.Contains(turn.instructions, "Follow stable prompt rules.") {
				t.Fatalf("turn %d missing skill content", i)
			}
		}

		if !strings.Contains(turns[0].userText, string(run1.ID)) || !strings.Contains(turns[0].userText, "Weekly Executive Digest") {
			t.Fatalf("run1 user prompt missing run context: %s", turns[0].userText)
		}
		if !strings.Contains(turns[2].userText, string(run2.ID)) || !strings.Contains(turns[2].userText, "Weekly Executive Digest") {
			t.Fatalf("run2 user prompt missing run context: %s", turns[2].userText)
		}
		if !strings.Contains(turns[3].userText, string(run3.ID)) || !strings.Contains(turns[3].userText, "One-off Adhoc Analysis") {
			t.Fatalf("run3 user prompt missing run context: %s", turns[3].userText)
		}

		wantAutoKey := "automation:" + string(rule.ID)
		for i := range 3 {
			if turns[i].cacheKey != wantAutoKey {
				t.Fatalf("turn %d CacheKey = %q, want %q", i, turns[i].cacheKey, wantAutoKey)
			}
		}
		facts3Content, foundFacts3, err := service.records.RunFacts(ctx, run3.ID)
		if err != nil || !foundFacts3 {
			t.Fatalf("expected persisted RunFacts for one-off run3: found=%v err=%v", foundFacts3, err)
		}
		var facts3 model.RunFacts
		if err := json.Unmarshal([]byte(facts3Content.Data), &facts3); err != nil || facts3.AgentLoopSessionID == "" {
			t.Fatalf("expected AgentLoopSessionID in run3 RunFacts: %s (%v)", facts3Content.Data, err)
		}
		wantOneOffKey := "agent-session:" + facts3.AgentLoopSessionID
		if turns[3].cacheKey != wantOneOffKey {
			t.Fatalf("one-off run3 CacheKey = %q, want %q", turns[3].cacheKey, wantOneOffKey)
		}
	})
}

func TestScriptAutomationCanCallAnalyzeMapButNestedExecuteCannot(t *testing.T) {
	t.Parallel()
	dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		agentStore := agentdb.New(h)
		if err := agentStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		agents := agent.NewService(agentStore)
		t.Cleanup(agents.Close)

		scriptStore := scriptdb.New(h)
		if err := scriptStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}

		chID := retryChannel(t, store, "script-auto-map")
		chRow, err := store.Channel(ctx, string(chID))
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC().Truncate(time.Second)
		chFixture := &analyzeChannelsFixture{
			ch:   chRow,
			sess: model.Session{ID: "room_auto_map", ChannelID: chID, Name: "Auto Map Room"},
			msgs: []model.Message{
				{ID: "m1", ChannelID: chID, SessionID: "room_auto_map", SenderID: "alice", Content: "Ship v0.7 script automation", Time: now.Add(-2 * time.Minute)},
				{ID: "m2", ChannelID: chID, SessionID: "room_auto_map", SenderID: "bob", Content: "Confirmed release checklist", Time: now.Add(-1 * time.Minute)},
			},
		}

		keys := apikey.New(store)
		accounts, err := admin.New(ctx, store, nil, keys, "", "")
		if err != nil {
			t.Fatal(err)
		}
		service := windowFixture(t, h, store, emptyChannels{}, nil, &recordingPublisher{})
		service.accounts = accounts
		ws := library.New(store, nil)

		fixedModel := llm.ResolvedModel{
			ModelID:   "fixture",
			Protocol:  "openai-responses",
			ForwardID: "fixture",
			Info:      llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 32000, ToolCalling: true},
		}
		var mapModelCalls atomic.Int32
		modelFn := historyModelFunc(func(_ context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			mapModelCalls.Add(1)
			txt := `{"chunkSummary":"Release checklist confirmed","items":[{"title":"Release","content":"Confirmed release checklist","message":"⟦1⟧"}]}`
			return llm.Response{
				Status:  "completed",
				Text:    txt,
				Message: llm.TextMessage(llm.RoleAssistant, txt),
				Usage:   &llm.Usage{Input: 20, Output: 10, Total: 30},
			}, nil
		})

		analyzeSvc := analyze.New(chFixture, fixedResources{model: fixedModel}, modelFn, ws, service, nil)
		registry, err := agenttool.NewRegistry(morningtool.LibraryEntries(accounts, ws))
		if err != nil {
			t.Fatal(err)
		}
		if err := registry.Register(morningtool.AnalyzeEntries(accounts, analyzeSvc, nil)...); err != nil {
			t.Fatal(err)
		}
		aiSvc := ai.New(store, nil, registry, nil)
		catalog := morningtool.NewCatalog(accounts, aiSvc, registry, nil)
		if err := registry.Register(catalog.Entries()...); err != nil {
			t.Fatal(err)
		}
		scripts := scriptservice.New(catalog, fixedResources{model: fixedModel}, modelFn, agents, scriptStore)
		t.Cleanup(scripts.Close)
		scripts.SetTables(ws)
		if err := registry.Register(scripts.Entries()...); err != nil {
			t.Fatal(err)
		}
		service.SetScriptRunner(scripts)

		inputJSON, err := json.Marshal(map[string]any{
			"channelID": string(chID),
			"sessionID": "room_auto_map",
			"start":     now.Add(-5 * time.Minute).Format(time.RFC3339),
			"end":       now.Add(time.Minute).Format(time.RFC3339),
		})
		if err != nil {
			t.Fatal(err)
		}

		directRule, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name: new("Saved script direct analyze.map"),
			Action: &model.AutomationAction{
				Kind: "script",
				Code: `export default (input) => morning.call("analyze.map", {
					channelID: input.channelID,
					sessionID: input.sessionID,
					start: input.start,
					end: input.end,
					prompt: "Extract release updates.",
				})`,
				Input: inputJSON,
			},
		})
		if err != nil {
			t.Fatalf("create direct script automation: %v", err)
		}
		directRun, err := service.Start(ctx, auth.LocalAdmin, directRule.ID)
		if err != nil {
			t.Fatalf("start direct script automation: %v", err)
		}
		waitCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if err := service.engine.Wait(waitCtx, directRun.ID); err != nil {
			t.Fatalf("wait direct script automation: %v", err)
		}
		directDone, err := service.records.Run(ctx, directRun.ID)
		if err != nil {
			t.Fatalf("read direct run: %v", err)
		}
		if directDone.Status != "succeeded" {
			t.Fatalf("saved kind=script automation calling analyze.map failed: status=%s err=%s", directDone.Status, directDone.Error)
		}
		if mapModelCalls.Load() != 1 {
			t.Fatalf("expected 1 analyze.map LLM call, got %d", mapModelCalls.Load())
		}

		nestedRule, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name: new("Saved script nested execute analyze.map"),
			Action: &model.AutomationAction{
				Kind: "script",
				Code: `export default (input) => morning.call("execute", {
					code: 'export default (arg) => morning.call("analyze.map", arg)',
					input: {
						channelID: input.channelID,
						sessionID: input.sessionID,
						start: input.start,
						end: input.end,
						prompt: "Should be blocked",
					},
				})`,
				Input: inputJSON,
			},
		})
		if err != nil {
			t.Fatalf("create nested script automation: %v", err)
		}
		nestedRun, err := service.Start(ctx, auth.LocalAdmin, nestedRule.ID)
		if err != nil {
			t.Fatalf("start nested script automation: %v", err)
		}
		waitCtx2, cancel2 := context.WithTimeout(ctx, 10*time.Second)
		defer cancel2()
		if err := service.engine.Wait(waitCtx2, nestedRun.ID); err != nil {
			t.Fatalf("wait nested script automation: %v", err)
		}
		nestedDone, err := service.records.Run(ctx, nestedRun.ID)
		if err != nil {
			t.Fatalf("read nested run: %v", err)
		}
		if nestedDone.Status != "failed" || !strings.Contains(nestedDone.Error, "analyze.map cannot be called inside execute (240s deadline)") {
			t.Fatalf("expected nested execute inside script automation to fail with deadline guard, got status=%s err=%q", nestedDone.Status, nestedDone.Error)
		}
		if mapModelCalls.Load() != 1 {
			t.Fatalf("blocked nested execute must not invoke analyze.map LLM, got total calls=%d", mapModelCalls.Load())
		}
	})
}
