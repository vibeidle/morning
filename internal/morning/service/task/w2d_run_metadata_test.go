package task

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/vibeidle/morning/internal/agent"
	agentdb "github.com/vibeidle/morning/internal/agent/db"
	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	morninghttp "github.com/vibeidle/morning/internal/morning/http"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/admin"
	"github.com/vibeidle/morning/internal/morning/service/ai"
	"github.com/vibeidle/morning/internal/morning/service/apikey"
	"github.com/vibeidle/morning/internal/morning/service/execution"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

func fetchRunsList(t *testing.T, handler http.Handler) morninghttp.RunsResp {
	t.Helper()
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/runs", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/runs = %d: %s", rec.Code, rec.Body.String())
	}
	var env struct {
		Data morninghttp.RunsResp `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode runs list: %v (%s)", err, rec.Body.String())
	}
	return env.Data
}

func TestW2DAPIContinueRunRetainsSessionAttribution(t *testing.T) {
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
		ws := workspace.New(store, nil)
		if err := ws.Initialize(ctx); err != nil {
			t.Fatal(err)
		}
		registry, err := agenttool.NewRegistry(morningtool.WorkspaceEntries(accounts, ws))
		if err != nil {
			t.Fatal(err)
		}
		aiSvc := ai.New(store, nil, registry, nil)
		catalog := morningtool.NewCatalog(accounts, aiSvc, registry, nil)
		if err := registry.Register(catalog.Entries()...); err != nil {
			t.Fatal(err)
		}

		modelFn := historyModelFunc(func(_ context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			return llm.Response{
				Status:  "completed",
				Text:    "ok",
				Message: llm.TextMessage(llm.RoleAssistant, "ok"),
			}, nil
		})
		fixedModel := llm.ResolvedModel{
			ModelID:   "fixture",
			Protocol:  "openai-responses",
			ForwardID: "fixture",
			Info:      llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 32000, ToolCalling: true},
		}
		service.SetAgentRuntime(catalog, fixedResources{model: fixedModel}, modelFn, agents, nil)
		execSvc := execution.New(store, service.records, service.engine, agents)
		execSvc.SetWorkspaceReader(ws)
		handler := newContinueTestHandler(t, accounts, keys, execSvc, service)

		chID := retryChannel(t, store, "w2d-api-ch")
		const sessID = "s_1"

		parentID := base.NewRunID()
		rawParentCfg, err := sqltype.EncodeJSON(model.RunConfig{
			Name:    "Analyze Summary · LongGroup",
			Subject: auth.LocalAdmin,
			Origin: model.RunOrigin{
				Kind:      model.RunOriginAPI,
				Subject:   auth.LocalAdmin,
				ChannelID: chID,
				SessionID: sessID,
			},
			RunKind:  model.RunKindAnalysis,
			Action:   &model.AutomationAction{Kind: "agent", Prompt: "Analyze messages.", MaxSteps: 8},
			Sessions: []model.SessionRef{{ChannelID: chID, SessionID: sessID}},
			MaxSteps: 8,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := service.AdmitOneOff(ctx, model.RunAssignment{
			ID:         parentID,
			Lane:       string(parentID),
			Subject:    auth.LocalAdmin,
			OriginKind: model.RunOriginAPI,
			Config:     rawParentCfg,
		}, nil); err != nil {
			t.Fatal(err)
		}
		if err := service.engine.Wait(ctx, parentID); err != nil {
			t.Fatal(err)
		}

		code, contResp, rawBody := postContinueRun(t, handler, parentID, `{"prompt":"Continue analysis."}`)
		if code != http.StatusOK {
			t.Fatalf("POST /continue = %d: %s", code, rawBody)
		}
		childID := base.RunID(contResp.ID)
		if contResp.ChannelID != string(chID) || contResp.SessionID != sessID {
			t.Fatalf("POST /continue returned session (%q, %q), want (%q, %q)", contResp.ChannelID, contResp.SessionID, chID, sessID)
		}
		if err := service.engine.Wait(ctx, childID); err != nil {
			t.Fatal(err)
		}

		childDetail := fetchRunDetail(t, handler, childID)
		if childDetail.ChannelID != string(chID) || childDetail.SessionID != sessID {
			t.Fatalf("GET /runs/{child} session = (%q, %q), want (%q, %q)", childDetail.ChannelID, childDetail.SessionID, chID, sessID)
		}
		childTrace := fetchRunTrace(t, handler, childID)
		if childTrace.Run.ChannelID != string(chID) || childTrace.Run.SessionID != sessID {
			t.Fatalf("GET /runs/{child}/trace session = (%q, %q), want (%q, %q)", childTrace.Run.ChannelID, childTrace.Run.SessionID, chID, sessID)
		}

		listResp := fetchRunsList(t, handler)
		matched := map[base.RunID]bool{}
		for _, item := range listResp.Runs {
			if item.ChannelID == string(chID) && item.SessionID == sessID {
				matched[base.RunID(item.ID)] = true
			}
		}
		if !matched[parentID] || !matched[childID] {
			t.Fatalf("filtering GET /api/v1/runs by channelID=%s did not find both parent %s and child %s: matched=%+v runs=%+v", chID, parentID, childID, matched, listResp.Runs)
		}

		savedChild, err := service.records.Run(ctx, childID)
		if err != nil {
			t.Fatal(err)
		}
		childCfg, err := savedChild.Config.Decode[model.RunConfig]()
		if err != nil {
			t.Fatal(err)
		}
		if childCfg.Origin.ChannelID != "" || childCfg.Origin.SessionID != "" {
			t.Fatalf("ContinueRun must not mutate Origin with source session: origin=%+v", childCfg.Origin)
		}
	})
}

func TestW2DChatContinueRunPreservesChatWakeOrigin(t *testing.T) {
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
		ws := workspace.New(store, nil)
		if err := ws.Initialize(ctx); err != nil {
			t.Fatal(err)
		}
		execSvc := execution.New(store, service.records, service.engine, agents)
		service.SetContinueTargetReader(execSvc.ResolveContinueTarget)

		registry, err := agenttool.NewRegistry(morningtool.WorkspaceEntries(accounts, ws))
		if err != nil {
			t.Fatal(err)
		}
		if err := registry.Register(morningtool.AutomationEntries(accounts, service, execSvc)...); err != nil {
			t.Fatal(err)
		}
		aiSvc := ai.New(store, nil, registry, nil)
		catalog := morningtool.NewCatalog(accounts, aiSvc, registry, nil)
		if err := registry.Register(catalog.Entries()...); err != nil {
			t.Fatal(err)
		}

		modelFn := historyModelFunc(func(_ context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			return llm.Response{
				Status:  "completed",
				Text:    "chat continue ok",
				Message: llm.TextMessage(llm.RoleAssistant, "chat continue ok"),
			}, nil
		})
		fixedModel := llm.ResolvedModel{
			ModelID:   "fixture",
			Protocol:  "openai-responses",
			ForwardID: "fixture",
			Info:      llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 32000, ToolCalling: true},
		}
		service.SetAgentRuntime(catalog, fixedResources{model: fixedModel}, modelFn, agents, nil)

		chID := retryChannel(t, store, "w2d-chat-ch")
		parentID := base.NewRunID()
		rawParentCfg, err := sqltype.EncodeJSON(model.RunConfig{
			Name:    "Analyze Summary · LongGroup",
			Subject: auth.LocalAdmin,
			Origin: model.RunOrigin{
				Kind:      model.RunOriginAPI,
				Subject:   auth.LocalAdmin,
				ChannelID: chID,
				SessionID: "s_1",
			},
			RunKind:  model.RunKindAnalysis,
			Action:   &model.AutomationAction{Kind: "agent", Prompt: "Initial analysis.", MaxSteps: 4},
			Sessions: []model.SessionRef{{ChannelID: chID, SessionID: "s_1"}},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := service.AdmitOneOff(ctx, model.RunAssignment{
			ID:         parentID,
			Lane:       string(parentID),
			Subject:    auth.LocalAdmin,
			OriginKind: model.RunOriginAPI,
			Config:     rawParentCfg,
		}, nil); err != nil {
			t.Fatal(err)
		}
		if err := service.engine.Wait(ctx, parentID); err != nil {
			t.Fatal(err)
		}

		chatSessID := "chat_sess_w2d_wake"
		chatCtx := morningtool.WithAccess(ctx, morningtool.Access{
			Subject:     auth.LocalAdmin,
			ExecutionID: string(base.NewAgentSessionID()),
			ReplyTo:     model.SessionRef{SessionID: chatSessID},
			Management:  true,
		})
		resolved, err := catalog.Resolve(chatCtx, "run.manage")
		if err != nil {
			t.Fatal(err)
		}
		outJSON, err := catalog.Execute(chatCtx, resolved, jsontext.Value(`{"op":"continue","runID":"`+string(parentID)+`","prompt":"Finish report"}`))
		if err != nil {
			t.Fatalf("run.manage continue failed: %v", err)
		}
		var out struct {
			ID base.RunID `json:"id"`
		}
		if err := json.Unmarshal([]byte(outJSON), &out); err != nil {
			t.Fatalf("decode run.manage output: %v (%s)", err, outJSON)
		}
		if err := service.engine.Wait(ctx, out.ID); err != nil {
			t.Fatal(err)
		}

		delivery, err := store.ChatRunDelivery(ctx, chatSessID, out.ID)
		if err != nil || delivery.RunID != out.ID {
			t.Fatalf("expected ChatRunDelivery for continued Chat run %s, got %+v err=%v", out.ID, delivery, err)
		}
		savedChild, err := service.records.Run(ctx, out.ID)
		if err != nil {
			t.Fatal(err)
		}
		if savedChild.ChannelID != "" || savedChild.SessionID != "" {
			t.Fatalf("Chat continuation Run row must not backfill source session: channelID=%q sessionID=%q", savedChild.ChannelID, savedChild.SessionID)
		}
		cfgChild, err := savedChild.Config.Decode[model.RunConfig]()
		if err != nil {
			t.Fatal(err)
		}
		if cfgChild.Origin.ChannelID != "" {
			t.Fatalf("Chat continuation Origin.ChannelID must stay empty, got %q", cfgChild.Origin.ChannelID)
		}
		wake := cfgChild.ChatWakeOrigin()
		if wake.Kind != model.RunOriginChat || wake.SessionID != chatSessID || wake.ChannelID != "" {
			t.Fatalf("ChatWakeOrigin broken on Chat continuation: origin=%+v wake=%+v", cfgChild.Origin, wake)
		}
	})
}

func TestW2DFailedAnalyzeOnlyRunAndContinuedReportHasPrimaryReport(t *testing.T) {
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
		ws := workspace.New(store, nil)
		if err := ws.Initialize(ctx); err != nil {
			t.Fatal(err)
		}
		registry, err := agenttool.NewRegistry(morningtool.WorkspaceEntries(accounts, ws))
		if err != nil {
			t.Fatal(err)
		}
		aiSvc := ai.New(store, nil, registry, nil)
		catalog := morningtool.NewCatalog(accounts, aiSvc, registry, nil)
		if err := registry.Register(catalog.Entries()...); err != nil {
			t.Fatal(err)
		}

		const analyzePath = "/collections/Telegram/LongGroup/ANALYZE"
		const reportPath = "/collections/Telegram/LongGroup/reports/2026-12-29_weekly_report"
		const reportBody = "# Weekly Report\nComplete summary."

		var step atomic.Int32
		modelFn := historyModelFunc(func(_ context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			switch step.Add(1) {
			case 1:
				call := llm.ToolCall{
					ID:        "call_analyze_1",
					Name:      "call",
					Arguments: jsontext.Value(`{"name":"doc.write","args":{"path":"` + analyzePath + `","content":"# LongGroup Index"}}`),
				}
				return llm.Response{
					Status:    "completed",
					ToolCalls: []llm.ToolCall{call},
					Message: llm.Message{
						Role:  llm.RoleAssistant,
						Parts: []llm.Part{{Type: llm.PartToolCall, ToolCall: &call}},
					},
				}, nil
			case 2:
				return llm.Response{}, errors.ErrResourceExhausted.New("simulated tool limit failure before report")
			case 3:
				argsJSON, _ := json.Marshal(map[string]any{
					"name": "doc.write",
					"args": map[string]any{
						"path":    reportPath,
						"content": reportBody,
					},
				})
				call := llm.ToolCall{
					ID:        "call_report_1",
					Name:      "call",
					Arguments: jsontext.Value(argsJSON),
				}
				return llm.Response{
					Status:    "completed",
					ToolCalls: []llm.ToolCall{call},
					Message: llm.Message{
						Role:  llm.RoleAssistant,
						Parts: []llm.Part{{Type: llm.PartToolCall, ToolCall: &call}},
					},
				}, nil
			case 4:
				adminCtx := auth.WithPrincipal(ctx, &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
				analyzeView, readErr := ws.Read(adminCtx, model.WorkspaceTarget{Path: analyzePath})
				if readErr != nil {
					return llm.Response{}, readErr
				}
				argsJSON, _ := json.Marshal(map[string]any{
					"name": "doc.write",
					"args": map[string]any{
						"path":    analyzePath,
						"content": "# LongGroup Index\n- [Weekly Report](" + reportPath + ")",
						"ifMatch": analyzeView.ETag,
					},
				})
				call := llm.ToolCall{
					ID:        "call_analyze_2",
					Name:      "call",
					Arguments: jsontext.Value(argsJSON),
				}
				return llm.Response{
					Status:    "completed",
					ToolCalls: []llm.ToolCall{call},
					Message: llm.Message{
						Role:  llm.RoleAssistant,
						Parts: []llm.Part{{Type: llm.PartToolCall, ToolCall: &call}},
					},
				}, nil
			default:
				return llm.Response{
					Status:  "completed",
					Text:    "Formal report committed.",
					Message: llm.TextMessage(llm.RoleAssistant, "Formal report committed."),
				}, nil
			}
		})

		fixedModel := llm.ResolvedModel{
			ModelID:   "fixture",
			Protocol:  "openai-responses",
			ForwardID: "fixture",
			Info:      llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 32000, ToolCalling: true},
		}
		service.SetAgentRuntime(catalog, fixedResources{model: fixedModel}, modelFn, agents, nil)
		execSvc := execution.New(store, service.records, service.engine, agents)
		execSvc.SetWorkspaceReader(ws)
		handler := newContinueTestHandler(t, accounts, keys, execSvc, service)

		chID := retryChannel(t, store, "w2d-report-ch")
		parentID := base.NewRunID()
		rawParentCfg, err := sqltype.EncodeJSON(model.RunConfig{
			Name:    "Analyze Summary · LongGroup",
			Subject: auth.LocalAdmin,
			Origin: model.RunOrigin{
				Kind:      model.RunOriginAPI,
				Subject:   auth.LocalAdmin,
				ChannelID: chID,
				SessionID: "s_1",
			},
			RunKind:        model.RunKindAnalysis,
			PermissionMode: model.ChatPermissionStandard,
			Action:         &model.AutomationAction{Kind: "agent", Prompt: "Analyze group.", MaxSteps: 8},
			Sessions:       []model.SessionRef{{ChannelID: chID, SessionID: "s_1"}},
			MaxSteps:       8,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := service.AdmitOneOff(ctx, model.RunAssignment{
			ID:         parentID,
			Lane:       string(parentID),
			Subject:    auth.LocalAdmin,
			OriginKind: model.RunOriginAPI,
			Config:     rawParentCfg,
		}, nil); err != nil {
			t.Fatal(err)
		}
		if err := service.engine.Wait(ctx, parentID); err != nil {
			t.Fatal(err)
		}

		parentDetail := fetchRunDetail(t, handler, parentID)
		if parentDetail.Status != "failed" {
			t.Fatalf("parent status = %q, want failed", parentDetail.Status)
		}
		if parentDetail.HasPrimaryReport {
			t.Fatalf("GET /runs/{parent}: failed ANALYZE-only run must have hasPrimaryReport=false")
		}
		parentList := fetchRunsList(t, handler)
		var foundParent *morninghttp.RunResp
		for i := range parentList.Runs {
			if parentList.Runs[i].ID == string(parentID) {
				foundParent = &parentList.Runs[i]
				break
			}
		}
		if foundParent == nil {
			t.Fatalf("parent run %s missing from GET /api/v1/runs", parentID)
		}
		if foundParent.HasPrimaryReport {
			t.Fatalf("GET /api/v1/runs: failed ANALYZE-only run must have hasPrimaryReport=false")
		}

		parentTrace := fetchRunTrace(t, handler, parentID)
		if len(parentTrace.Artifacts) != 1 || parentTrace.Artifacts[0].Path != analyzePath {
			t.Fatalf("parent trace artifacts = %+v, want only %s", parentTrace.Artifacts, analyzePath)
		}
		if parentTrace.Artifacts[0].IsPrimary {
			t.Fatalf("parent trace must not mark ANALYZE as isPrimary=true: %+v", parentTrace.Artifacts[0])
		}

		code, contResp, rawBody := postContinueRun(t, handler, parentID, `{"prompt":"Now write the formal report."}`)
		if code != http.StatusOK {
			t.Fatalf("POST /continue = %d: %s", code, rawBody)
		}
		childID := base.RunID(contResp.ID)
		if err := service.engine.Wait(ctx, childID); err != nil {
			t.Fatal(err)
		}

		childDetail := fetchRunDetail(t, handler, childID)
		if childDetail.Status != "succeeded" {
			t.Fatalf("child status = %q (%s), want succeeded", childDetail.Status, childDetail.Error)
		}
		if !childDetail.HasPrimaryReport {
			t.Fatalf("GET /runs/{child}: succeeded run with formal report must have hasPrimaryReport=true")
		}
		afterList := fetchRunsList(t, handler)
		var foundChild *morninghttp.RunResp
		for i := range afterList.Runs {
			if afterList.Runs[i].ID == string(childID) {
				foundChild = &afterList.Runs[i]
				break
			}
		}
		if foundChild == nil || !foundChild.HasPrimaryReport {
			t.Fatalf("GET /api/v1/runs: child run must have hasPrimaryReport=true, got %+v", foundChild)
		}

		childTrace := fetchRunTrace(t, handler, childID)
		if len(childTrace.Artifacts) != 2 {
			t.Fatalf("child trace artifacts = %+v, want 2 artifacts (report + ANALYZE)", childTrace.Artifacts)
		}
		childArtifactsByPath := map[string]morninghttp.TraceArtifactResp{}
		for _, art := range childTrace.Artifacts {
			childArtifactsByPath[art.Path] = art
		}
		reportArt, ok := childArtifactsByPath[reportPath]
		if !ok || !reportArt.IsPrimary || reportArt.Content != reportBody {
			t.Fatalf("child trace primary report mismatch: %+v", reportArt)
		}
		analyzeArt, ok := childArtifactsByPath[analyzePath]
		if !ok || analyzeArt.IsPrimary {
			t.Fatalf("child trace ANALYZE must not be primary: %+v", analyzeArt)
		}
	})
}

func TestW2DAnalyzeMixedCaseExtensionDoesNotShadowFormalReport(t *testing.T) {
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
		ws := workspace.New(store, nil)
		if err := ws.Initialize(ctx); err != nil {
			t.Fatal(err)
		}
		registry, err := agenttool.NewRegistry(morningtool.WorkspaceEntries(accounts, ws))
		if err != nil {
			t.Fatal(err)
		}
		aiSvc := ai.New(store, nil, registry, nil)
		catalog := morningtool.NewCatalog(accounts, aiSvc, registry, nil)
		if err := registry.Register(catalog.Entries()...); err != nil {
			t.Fatal(err)
		}

		const analyzeUpperPath = "/collections/Telegram/CaseGroup/ANALYZE.MD"
		const analyzeMixedPath = "/collections/Telegram/CaseGroup/aNaLyZe.Md"
		const reportPath = "/collections/Telegram/CaseGroup/reports/2026-12-29_case_report"
		const reportBody = "# Case Report\nFormal report body."

		var step atomic.Int32
		modelFn := historyModelFunc(func(_ context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			switch step.Add(1) {
			case 1:
				argsJSON, _ := json.Marshal(map[string]any{
					"name": "doc.write",
					"args": map[string]any{
						"path":    analyzeUpperPath,
						"content": "# CaseGroup Index",
					},
				})
				call := llm.ToolCall{
					ID:        "call_upper_1",
					Name:      "call",
					Arguments: jsontext.Value(argsJSON),
				}
				return llm.Response{
					Status:    "completed",
					ToolCalls: []llm.ToolCall{call},
					Message: llm.Message{
						Role:  llm.RoleAssistant,
						Parts: []llm.Part{{Type: llm.PartToolCall, ToolCall: &call}},
					},
				}, nil
			case 2:
				return llm.Response{}, errors.ErrResourceExhausted.New("simulated failure after ANALYZE.MD")
			case 3:
				argsJSON, _ := json.Marshal(map[string]any{
					"name": "doc.write",
					"args": map[string]any{
						"path":    reportPath,
						"content": reportBody,
					},
				})
				call := llm.ToolCall{
					ID:        "call_case_report_1",
					Name:      "call",
					Arguments: jsontext.Value(argsJSON),
				}
				return llm.Response{
					Status:    "completed",
					ToolCalls: []llm.ToolCall{call},
					Message: llm.Message{
						Role:  llm.RoleAssistant,
						Parts: []llm.Part{{Type: llm.PartToolCall, ToolCall: &call}},
					},
				}, nil
			case 4:
				argsJSON, _ := json.Marshal(map[string]any{
					"name": "doc.write",
					"args": map[string]any{
						"path":    analyzeMixedPath,
						"content": "# Mixed-case Index\n- [Case Report](" + reportPath + ")",
					},
				})
				call := llm.ToolCall{
					ID:        "call_mixed_2",
					Name:      "call",
					Arguments: jsontext.Value(argsJSON),
				}
				return llm.Response{
					Status:    "completed",
					ToolCalls: []llm.ToolCall{call},
					Message: llm.Message{
						Role:  llm.RoleAssistant,
						Parts: []llm.Part{{Type: llm.PartToolCall, ToolCall: &call}},
					},
				}, nil
			default:
				return llm.Response{
					Status:  "completed",
					Text:    "Case report committed.",
					Message: llm.TextMessage(llm.RoleAssistant, "Case report committed."),
				}, nil
			}
		})

		fixedModel := llm.ResolvedModel{
			ModelID:   "fixture",
			Protocol:  "openai-responses",
			ForwardID: "fixture",
			Info:      llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 32000, ToolCalling: true},
		}
		service.SetAgentRuntime(catalog, fixedResources{model: fixedModel}, modelFn, agents, nil)
		execSvc := execution.New(store, service.records, service.engine, agents)
		execSvc.SetWorkspaceReader(ws)
		handler := newContinueTestHandler(t, accounts, keys, execSvc, service)

		chID := retryChannel(t, store, "w2d-case-ch")
		parentID := base.NewRunID()
		rawParentCfg, err := sqltype.EncodeJSON(model.RunConfig{
			Name:    "Analyze Summary · CaseGroup",
			Subject: auth.LocalAdmin,
			Origin: model.RunOrigin{
				Kind:      model.RunOriginAPI,
				Subject:   auth.LocalAdmin,
				ChannelID: chID,
				SessionID: "s_case",
			},
			RunKind:        model.RunKindAnalysis,
			PermissionMode: model.ChatPermissionStandard,
			Action:         &model.AutomationAction{Kind: "agent", Prompt: "Analyze case group.", MaxSteps: 8},
			Sessions:       []model.SessionRef{{ChannelID: chID, SessionID: "s_case"}},
			MaxSteps:       8,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := service.AdmitOneOff(ctx, model.RunAssignment{
			ID:         parentID,
			Lane:       string(parentID),
			Subject:    auth.LocalAdmin,
			OriginKind: model.RunOriginAPI,
			Config:     rawParentCfg,
		}, nil); err != nil {
			t.Fatal(err)
		}
		if err := service.engine.Wait(ctx, parentID); err != nil {
			t.Fatal(err)
		}

		parentDetail := fetchRunDetail(t, handler, parentID)
		if parentDetail.Status != "failed" || parentDetail.HasPrimaryReport {
			t.Fatalf("failed ANALYZE.MD-only parent: status=%q hasPrimaryReport=%v, want failed/false", parentDetail.Status, parentDetail.HasPrimaryReport)
		}
		parentTrace := fetchRunTrace(t, handler, parentID)
		if len(parentTrace.Artifacts) != 1 || parentTrace.Artifacts[0].Path != analyzeUpperPath || parentTrace.Artifacts[0].IsPrimary {
			t.Fatalf("parent trace must keep %s non-primary, got %+v", analyzeUpperPath, parentTrace.Artifacts)
		}

		code, contResp, rawBody := postContinueRun(t, handler, parentID, `{"prompt":"Write formal report and update index."}`)
		if code != http.StatusOK {
			t.Fatalf("POST /continue = %d: %s", code, rawBody)
		}
		childID := base.RunID(contResp.ID)
		if err := service.engine.Wait(ctx, childID); err != nil {
			t.Fatal(err)
		}

		childDetail := fetchRunDetail(t, handler, childID)
		if childDetail.Status != "succeeded" || !childDetail.HasPrimaryReport {
			t.Fatalf("continued run: status=%q hasPrimaryReport=%v, want succeeded/true", childDetail.Status, childDetail.HasPrimaryReport)
		}
		childTrace := fetchRunTrace(t, handler, childID)
		if len(childTrace.Artifacts) != 2 {
			t.Fatalf("child trace artifacts = %+v, want 2 (report + aNaLyZe.Md)", childTrace.Artifacts)
		}
		byPath := map[string]morninghttp.TraceArtifactResp{}
		for _, art := range childTrace.Artifacts {
			byPath[art.Path] = art
		}
		if rep := byPath[reportPath]; !rep.IsPrimary || rep.Content != reportBody {
			t.Fatalf("formal report must remain primary even after aNaLyZe.Md write: %+v", rep)
		}
		if idx := byPath[analyzeMixedPath]; idx.Path == "" || idx.IsPrimary {
			t.Fatalf("aNaLyZe.Md must not be primary: %+v", idx)
		}
	})
}
