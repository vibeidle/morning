package execution_test

import (
	"context"
	"encoding/json/v2"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/agent"
	agentdb "github.com/vibeidle/morning/internal/agent/db"
	agentmodel "github.com/vibeidle/morning/internal/agent/model"
	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	business "github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/execution"
	scriptdb "github.com/vibeidle/morning/internal/script/db"
	"github.com/vibeidle/morning/internal/trace"
	workflowdb "github.com/vibeidle/morning/internal/workflow/db"
	workflowmodel "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestMain(m *testing.M) {
	os.Exit(databasetest.Main(m, func(ctx context.Context, handle *database.Handle) error {
		if err := business.New(handle).Migrate(ctx); err != nil {
			return err
		}
		if err := workflowdb.New(handle).Migrate(ctx); err != nil {
			return err
		}
		if err := agentdb.New(handle).Migrate(ctx); err != nil {
			return err
		}
		return scriptdb.New(handle).Migrate(ctx)
	}))
}

type spyWorkspaceReader struct {
	reads atomic.Int32
	fn    func(context.Context, model.WorkspaceTarget) (model.WorkspaceNodeView, error)
}

func (r *spyWorkspaceReader) Read(ctx context.Context, target model.WorkspaceTarget) (model.WorkspaceNodeView, error) {
	r.reads.Add(1)
	if r.fn == nil {
		return model.WorkspaceNodeView{}, errors.ErrNotFound
	}
	return r.fn(ctx, target)
}

func setupExecutionFixture(t *testing.T, store *business.Store, h *database.Handle) (*execution.Service, *workflowdb.Store, *agentdb.Store, *scriptdb.Store) {
	t.Helper()
	ctx := t.Context()
	wfStore := workflowdb.New(h)
	if err := wfStore.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	agentStore := agentdb.New(h)
	if err := agentStore.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	scriptStore := scriptdb.New(h)
	if err := scriptStore.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	agents := agent.NewService(agentStore)
	t.Cleanup(agents.Close)
	svc := execution.New(store, wfStore, nil, agents)
	svc.SetScriptStore(scriptStore)
	return svc, wfStore, agentStore, scriptStore
}

func TestRunFactsAntiSpoofingAndLegacyFallback(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *business.Store, h *database.Handle) {
		ctx := t.Context()
		svc, wfStore, agentStore, _ := setupExecutionFixture(t, store, h)
		now := sqltype.NormalizeTime(time.Now().Add(-10 * time.Second))

		spoofedResult := `{"note":"biz","insertedRows":999,"usage":{"input":999,"output":1,"total":1000},"outputs":[{"nodeID":"node_01fake000000000000000000","kind":"document","path":"/spoofed/report"}]}`

		t.Run("script_without_run_facts_cannot_spoof", func(t *testing.T) {
			runID := base.NewRunID()
			cfgJSON, _ := sqltype.EncodeJSON(model.RunConfig{
				Name:   "Script Run",
				Action: &model.AutomationAction{Kind: "script", Code: "export default () => ({})"},
			})
			if err := wfStore.CreateRun(ctx, workflowmodel.Run{
				ID: runID, OriginKind: model.RunOriginAPI, Status: "running", Config: cfgJSON, StartedAt: now,
			}); err != nil {
				t.Fatal(err)
			}
			if err := wfStore.FinishRun(ctx, runID, "succeeded", "", new(workflowdb.NewContent(runID, "json", spoofedResult))); err != nil {
				t.Fatal(err)
			}

			detail, err := svc.RunDetail(ctx, runID)
			if err != nil {
				t.Fatal(err)
			}
			if detail.Run.ID != runID || detail.Usage != nil {
				t.Fatalf("script run spoofed usage or wrong run in RunDetail: id=%s usage=%+v", detail.Run.ID, detail.Usage)
			}
			tr, err := svc.RunTrace(ctx, runID)
			if err != nil {
				t.Fatal(err)
			}
			if tr.Run.ID != runID || tr.Facts != nil || len(tr.Artifacts) != 0 {
				t.Fatalf("script run spoofed facts/artifacts leaked into RunTrace: id=%s facts=%+v artifacts=%+v", tr.Run.ID, tr.Facts, tr.Artifacts)
			}
		})

		t.Run("plugin_without_run_facts_cannot_spoof", func(t *testing.T) {
			runID := base.NewRunID()
			cfgJSON, _ := sqltype.EncodeJSON(model.RunConfig{
				Name:   "Plugin Run",
				Plugin: &model.PluginSnapshot{Name: "pkg.fn"},
			})
			if err := wfStore.CreateRun(ctx, workflowmodel.Run{
				ID: runID, OriginKind: model.RunOriginAPI, Status: "running", Config: cfgJSON, StartedAt: now,
			}); err != nil {
				t.Fatal(err)
			}
			if err := wfStore.FinishRun(ctx, runID, "succeeded", "", new(workflowdb.NewContent(runID, "json", spoofedResult))); err != nil {
				t.Fatal(err)
			}

			tr, err := svc.RunTrace(ctx, runID)
			if err != nil {
				t.Fatal(err)
			}
			if tr.Run.ID != runID || tr.Facts != nil || len(tr.Artifacts) != 0 {
				t.Fatalf("plugin run spoofed facts/artifacts leaked: id=%s facts=%+v artifacts=%+v", tr.Run.ID, tr.Facts, tr.Artifacts)
			}
		})

		t.Run("script_with_persisted_run_facts_ignores_spoofed_result", func(t *testing.T) {
			runID := base.NewRunID()
			realNodeID := base.NewWorkspaceNodeID()
			cfgJSON, _ := sqltype.EncodeJSON(model.RunConfig{
				Name:   "Authoritative Script",
				Action: &model.AutomationAction{Kind: "script", Code: "export default () => ({})"},
			})
			if err := wfStore.CreateRun(ctx, workflowmodel.Run{
				ID: runID, OriginKind: model.RunOriginAPI, Status: "running", Config: cfgJSON, StartedAt: now,
			}); err != nil {
				t.Fatal(err)
			}
			factsJSON, _ := json.Marshal(model.RunFacts{
				Usage: &llm.Usage{Input: 10, Output: 5, Total: 15},
				Outputs: []model.RunOutput{
					{NodeID: realNodeID, Kind: "table", Path: "/real/items", Inserted: 3},
				},
			})
			if err := wfStore.FinishRun(ctx, runID, "succeeded", "",
				new(workflowdb.NewContent(runID, "json", spoofedResult)),
				workflowdb.WithFacts(new(workflowdb.NewContent(runID, "run_facts", string(factsJSON)))),
			); err != nil {
				t.Fatal(err)
			}

			tr, err := svc.RunTrace(ctx, runID)
			if err != nil {
				t.Fatal(err)
			}
			if tr.Facts == nil || tr.Facts.Usage == nil || tr.Facts.Usage.Total != 15 {
				t.Fatalf("expected authoritative usage total=15, got %+v", tr.Facts)
			}
			if len(tr.Artifacts) != 1 || tr.Artifacts[0].NodeID != string(realNodeID) || tr.Artifacts[0].InsertedRows != 3 {
				t.Fatalf("expected authoritative table artifact, got %+v", tr.Artifacts)
			}
		})

		t.Run("legacy_agent_falls_back_to_result_and_doc_write", func(t *testing.T) {
			runA := base.NewRunID()
			docNodeA := base.NewWorkspaceNodeID()
			cfgJSON, _ := sqltype.EncodeJSON(model.RunConfig{
				Name:   "Legacy Agent Result",
				Action: &model.AutomationAction{Kind: "agent", Prompt: "Summarize"},
			})
			if err := wfStore.CreateRun(ctx, workflowmodel.Run{
				ID: runA, OriginKind: model.RunOriginAPI, Status: "running", Config: cfgJSON, StartedAt: now,
			}); err != nil {
				t.Fatal(err)
			}
			legacyRes, _ := json.Marshal(model.RunFacts{
				Usage:   &llm.Usage{Input: 40, Output: 10, Total: 50},
				Outputs: []model.RunOutput{{NodeID: docNodeA, Kind: "document", Path: "/legacy/report.md"}},
			})
			if err := wfStore.FinishRun(ctx, runA, "succeeded", "", new(workflowdb.NewContent(runA, "json", string(legacyRes)))); err != nil {
				t.Fatal(err)
			}
			trA, err := svc.RunTrace(ctx, runA)
			if err != nil {
				t.Fatal(err)
			}
			if trA.Facts == nil || trA.Facts.Usage == nil || trA.Facts.Usage.Total != 50 {
				t.Fatalf("expected legacy agent usage total=50, got %+v", trA.Facts)
			}
			if len(trA.Artifacts) != 1 || trA.Artifacts[0].NodeID != string(docNodeA) || !trA.Artifacts[0].IsPrimary {
				t.Fatalf("expected legacy result artifact, got %+v", trA.Artifacts)
			}

			runB := base.NewRunID()
			docNodeB := base.NewWorkspaceNodeID()
			if err := wfStore.CreateRun(ctx, workflowmodel.Run{
				ID: runB, OriginKind: model.RunOriginAPI, Status: "running", Config: cfgJSON, StartedAt: now,
			}); err != nil {
				t.Fatal(err)
			}
			sess, err := agentStore.Resolve(ctx, "", "", "")
			if err != nil {
				t.Fatal(err)
			}
			inEntry := agentmodel.Entry{
				ID: base.NewAgentEntryID(), SessionID: sess.ID, Kind: "message", Role: "user", Source: "input",
				RunID: runB, Status: "succeeded", StartedAt: now,
			}
			inEntry.InputEntryID = inEntry.ID
			if err := agentStore.Append(ctx, &inEntry); err != nil {
				t.Fatal(err)
			}
			writeReq := trace.Content{ID: base.NewTraceContentID(), AgentSessionID: sess.ID, Format: "json", Data: `{"arguments":{"path":"/legacy/weekly.md"}}`}
			writeOutMsg, _ := json.Marshal([]llm.Message{{Role: llm.RoleTool, Parts: []llm.Part{{Type: llm.PartText, Text: `{"status":"committed","items":[{"path":"/legacy/weekly.md","nodeID":"` + string(docNodeB) + `","kind":"document"}]}`}}}})
			writeOut := trace.Content{ID: base.NewTraceContentID(), AgentSessionID: sess.ID, Format: "json", Data: string(writeOutMsg)}
			writeEntry := agentmodel.Entry{
				ID: base.NewAgentEntryID(), SessionID: sess.ID, InputEntryID: inEntry.ID, Kind: "message",
				Role: "tool", Source: "tool", RunID: runB, ToolID: "doc.write", Status: "succeeded",
				RequestContentID: writeReq.ID, ContentID: writeOut.ID, StartedAt: now.Add(time.Second),
			}
			if err := agentStore.Append(ctx, &writeEntry, writeReq, writeOut); err != nil {
				t.Fatal(err)
			}
			if err := wfStore.FinishRun(ctx, runB, "succeeded", "", new(workflowdb.NewContent(runB, "json", `{"text":"short"}`))); err != nil {
				t.Fatal(err)
			}

			trB, err := svc.RunTrace(ctx, runB)
			if err != nil {
				t.Fatal(err)
			}
			if len(trB.Artifacts) != 1 || trB.Artifacts[0].NodeID != string(docNodeB) || trB.Artifacts[0].Path != "/legacy/weekly.md" || !trB.Artifacts[0].IsPrimary {
				t.Fatalf("expected legacy doc.write fallback artifact, got %+v", trB.Artifacts)
			}
		})
	})
}

func TestRunTraceArtifactsLiveZeroReadAndTerminalSingleRead(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *business.Store, h *database.Handle) {
		ctx := t.Context()
		svc, wfStore, _, _ := setupExecutionFixture(t, store, h)
		now := sqltype.NormalizeTime(time.Now().Add(-5 * time.Second))

		analyzeID := base.NewWorkspaceNodeID()
		reportID := base.NewWorkspaceNodeID()
		deletedID := base.NewWorkspaceNodeID()

		spyWS := &spyWorkspaceReader{
			fn: func(_ context.Context, target model.WorkspaceTarget) (model.WorkspaceNodeView, error) {
				if target.Ref != nil && target.Ref.NodeID == deletedID {
					return model.WorkspaceNodeView{}, &model.WorkspaceError{Code: "not_found", Message: "deleted"}
				}
				return model.WorkspaceNodeView{
					Node: model.WorkspaceNode{ID: reportID, Kind: "document", Content: "# Final Report"},
					Path: "/reports/final.md",
					Links: []model.WorkspaceLink{
						{Input: "/tables/topics", Reference: "morning://files/node_1", Path: "/tables/topics", State: "resolved"},
					},
					Refs: &model.WorkspaceRefs{
						Files: map[base.WorkspaceNodeID]model.FileRefSummary{"node_1": {Path: "/tables/topics", Kind: "table"}},
					},
				}, nil
			},
		}
		svc.SetWorkspaceReader(spyWS)

		activeRunID := base.NewRunID()
		liveOutputs := []model.RunOutput{
			{NodeID: analyzeID, Kind: "document", Path: "/reports/ANALYZE.md"},
			{NodeID: reportID, Kind: "document", Path: "/reports/final.md"},
		}
		svc.SetActiveRunOutputs(func(id base.RunID) []model.RunOutput {
			if id == activeRunID {
				return liveOutputs
			}
			return nil
		})

		cfgJSON, _ := sqltype.EncodeJSON(model.RunConfig{
			Name:   "Live Run",
			Action: &model.AutomationAction{Kind: "agent"},
		})
		if err := wfStore.CreateRun(ctx, workflowmodel.Run{
			ID: activeRunID, OriginKind: model.RunOriginAPI, Status: "running", Config: cfgJSON, StartedAt: now,
		}); err != nil {
			t.Fatal(err)
		}

		liveTrace, err := svc.RunTrace(ctx, activeRunID)
		if err != nil {
			t.Fatal(err)
		}
		if got := spyWS.reads.Load(); got != 0 {
			t.Fatalf("active run performed %d workspace reads, want 0", got)
		}
		if len(liveTrace.Artifacts) != 2 {
			t.Fatalf("expected 2 live artifacts, got %+v", liveTrace.Artifacts)
		}
		if liveTrace.Artifacts[0].IsPrimary || !liveTrace.Artifacts[1].IsPrimary || liveTrace.Artifacts[1].Content != "" {
			t.Fatalf("unexpected live artifact primary/content: %+v", liveTrace.Artifacts)
		}

		factsJSON, _ := json.Marshal(model.RunFacts{Outputs: liveOutputs})
		if err := wfStore.FinishRun(ctx, activeRunID, "succeeded", "",
			new(workflowdb.NewContent(activeRunID, "json", `{"text":"ok"}`)),
			workflowdb.WithFacts(new(workflowdb.NewContent(activeRunID, "run_facts", string(factsJSON)))),
		); err != nil {
			t.Fatal(err)
		}

		spyWS.reads.Store(0)
		doneTrace, err := svc.RunTrace(ctx, activeRunID)
		if err != nil {
			t.Fatal(err)
		}
		if got := spyWS.reads.Load(); got != 1 {
			t.Fatalf("terminal run performed %d workspace reads, want 1", got)
		}
		if doneTrace.Artifacts[0].Content != "" || doneTrace.Artifacts[1].Content != "# Final Report" || len(doneTrace.Artifacts[1].Links) != 1 || doneTrace.Artifacts[1].Refs == nil {
			t.Fatalf("unexpected terminal artifact preview: %+v", doneTrace.Artifacts)
		}

		deletedRunID := base.NewRunID()
		if err := wfStore.CreateRun(ctx, workflowmodel.Run{
			ID: deletedRunID, OriginKind: model.RunOriginAPI, Status: "running", Config: cfgJSON, StartedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
		delFactsJSON, _ := json.Marshal(model.RunFacts{
			Outputs: []model.RunOutput{{NodeID: deletedID, Kind: "document", Path: "/reports/deleted.md"}},
		})
		if err := wfStore.FinishRun(ctx, deletedRunID, "succeeded", "", nil,
			workflowdb.WithFacts(new(workflowdb.NewContent(deletedRunID, "run_facts", string(delFactsJSON)))),
		); err != nil {
			t.Fatal(err)
		}
		spyWS.reads.Store(0)
		delTrace, err := svc.RunTrace(ctx, deletedRunID)
		if err != nil {
			t.Fatal(err)
		}
		if got := spyWS.reads.Load(); got != 1 {
			t.Fatalf("deleted primary artifact performed %d workspace reads, want 1", got)
		}
		if len(delTrace.Artifacts) != 1 || !delTrace.Artifacts[0].Deleted || delTrace.Artifacts[0].Content != "" {
			t.Fatalf("expected deleted=true with empty content, got %+v", delTrace.Artifacts)
		}
	})
}

func TestListRunsWorkbenchLegacyFusionAndViewFilter(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *business.Store, h *database.Handle) {
		ctx := t.Context()
		svc, wfStore, _, _ := setupExecutionFixture(t, store, h)
		now := sqltype.NormalizeTime(time.Now().Add(-time.Minute))
		cfgRaw, _ := sqltype.EncodeJSON(model.RunConfig{Name: "List Test", Subject: auth.LocalAdmin})

		botRow := model.Bot{
			ID: base.NewBotID(), Name: "Analyst Bot", Enabled: true, CreatedAt: now, UpdatedAt: now,
		}
		if err := store.CreateBot(ctx, &botRow); err != nil {
			t.Fatal(err)
		}

		reportRunID := base.NewRunID()
		if err := wfStore.CreateRun(ctx, workflowmodel.Run{
			ID: reportRunID, OriginKind: model.RunOriginAPI, RunKind: model.RunKindAnalysis, HasPrimaryReport: true,
			Status: "running", Title: "Analysis Report", Config: cfgRaw, StartedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
		if err := wfStore.FinishRun(ctx, reportRunID, "succeeded", "", nil); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Millisecond)

		botRunID := base.NewRunID()
		if err := wfStore.CreateRun(ctx, workflowmodel.Run{
			ID: botRunID, BotID: string(botRow.ID), OriginKind: model.RunOriginSchedule, RunKind: model.RunKindBot,
			Status: "running", Title: "Bot Patrol", Config: cfgRaw, StartedAt: now.Add(time.Second),
		}); err != nil {
			t.Fatal(err)
		}
		if err := wfStore.FinishRun(ctx, botRunID, "succeeded", "", nil); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Millisecond)

		queuedRunID := base.NewRunID()
		if _, err := store.AdmitAssignment(ctx, model.RunAssignment{
			ID: queuedRunID, BotID: string(botRow.ID), Lane: "lane-q", Subject: auth.LocalAdmin,
			OriginKind: model.RunOriginSchedule, RunKind: model.RunKindBot, Title: "Queued Bot", Config: cfgRaw,
		}, nil); err != nil {
			t.Fatal(err)
		}

		trialRunID := base.NewRunID()
		if err := wfStore.CreateRun(ctx, workflowmodel.Run{
			ID: trialRunID, OriginKind: model.RunOriginAPI, RunKind: model.RunKindTrial,
			Status: "running", Title: "Trial Hidden", Config: cfgRaw, StartedAt: now.Add(2 * time.Second),
		}); err != nil {
			t.Fatal(err)
		}
		if err := wfStore.FinishRun(ctx, trialRunID, "succeeded", "", nil); err != nil {
			t.Fatal(err)
		}

		allRes, err := svc.ListRuns(ctx, model.RunListQuery{View: "all", Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		if len(allRes.Queued) != 1 || allRes.Queued[0].ID != queuedRunID {
			t.Fatalf("queued = %+v, want [%s]", allRes.Queued, queuedRunID)
		}
		if len(allRes.Runs) != 2 || allRes.Runs[0].ID != botRunID || allRes.Runs[1].ID != reportRunID {
			t.Fatalf("runs DESC = %+v, want [%s, %s]", allRes.Runs, botRunID, reportRunID)
		}
		if len(allRes.Items) != 3 || allRes.Items[0].ID != reportRunID || allRes.Items[1].ID != botRunID || allRes.Items[2].ID != queuedRunID {
			t.Fatalf("legacy fused items ASC = %+v, want [%s, %s, %s]", allRes.Items, reportRunID, botRunID, queuedRunID)
		}
		if allRes.BotNames[string(botRow.ID)] != "Analyst Bot" {
			t.Fatalf("expected hydrated BotName, got %+v", allRes.BotNames)
		}

		page1, err := svc.ListRuns(ctx, model.RunListQuery{View: "all", Limit: 1})
		if err != nil {
			t.Fatal(err)
		}
		if len(page1.Items) != 1 || !page1.HasMoreAfter || page1.AfterKey != string(reportRunID) || page1.NextCursor != string(botRunID) {
			t.Fatalf("limit=1 fusion mismatch: items=%d hasMoreAfter=%v afterKey=%q nextCursor=%q", len(page1.Items), page1.HasMoreAfter, page1.AfterKey, page1.NextCursor)
		}

		cursorPage, err := svc.ListRuns(ctx, model.RunListQuery{View: "all", Cursor: base.RunID(page1.NextCursor), Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		if len(cursorPage.Runs) != 1 || cursorPage.Runs[0].ID != reportRunID || len(cursorPage.Items) != 1 || cursorPage.Items[0].ID != reportRunID {
			t.Fatalf("cursor page mismatch: runs=%+v items=%+v", cursorPage.Runs, cursorPage.Items)
		}

		reportsRes, err := svc.ListRuns(ctx, model.RunListQuery{View: "reports", Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		if len(reportsRes.Runs) != 1 || reportsRes.Runs[0].ID != reportRunID || len(reportsRes.Items) != 1 || reportsRes.Items[0].ID != reportRunID {
			t.Fatalf("view=reports mismatch: runs=%+v items=%+v", reportsRes.Runs, reportsRes.Items)
		}

		botsLegacy, err := svc.ListRuns(ctx, model.RunListQuery{View: "bots", After: reportRunID, Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		if len(botsLegacy.Items) != 2 || botsLegacy.Items[0].ID != botRunID || botsLegacy.Items[1].ID != queuedRunID {
			t.Fatalf("view=bots legacy cursor mismatch: items=%+v", botsLegacy.Items)
		}
		if botsLegacy.BotNames[string(botRow.ID)] != "Analyst Bot" {
			t.Fatalf("view=bots legacy cursor missing BotNames hydration: %+v", botsLegacy.BotNames)
		}
	})
}

func TestStepDetailReadStepManifestPagination(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *business.Store, h *database.Handle) {
		ctx := t.Context()
		svc, wfStore, agentStore, _ := setupExecutionFixture(t, store, h)
		now := sqltype.NormalizeTime(time.Now().Add(-5 * time.Second))

		runID := base.NewRunID()
		cfgJSON, _ := sqltype.EncodeJSON(model.RunConfig{Name: "Steps"})
		if err := wfStore.CreateRun(ctx, workflowmodel.Run{
			ID: runID, OriginKind: model.RunOriginAPI, Status: "running", Config: cfgJSON, StartedAt: now,
		}); err != nil {
			t.Fatal(err)
		}

		page1 := workflowdb.NewContent(runID, "json", `[{"id":"m1"},{"id":"m2"}]`)
		page2 := workflowdb.NewContent(runID, "json", `[{"id":"m3"}]`)
		seedStep := base.NewStepRunID()
		if err := wfStore.CreateStep(ctx, workflowmodel.StepRun{
			ID: seedStep, RunID: runID, Name: "seed_pages", Status: "running",
			InputContentID: page1.ID, CreatedAt: now, StartedAt: now,
		}, &page1); err != nil {
			t.Fatal(err)
		}
		if err := wfStore.FinishStep(ctx, seedStep, "succeeded", "", &page2); err != nil {
			t.Fatal(err)
		}

		manifestData := `{"messages":3,"pages":["` + string(page1.ID) + `","` + string(page2.ID) + `"]}`
		for _, name := range []string{"read_messages", "read_messages_2", "read_wave_1", "read_recent"} {
			t.Run(name, func(t *testing.T) {
				manifest := workflowdb.NewContent(runID, "json", manifestData)
				stepID := base.NewStepRunID()
				if err := wfStore.CreateStep(ctx, workflowmodel.StepRun{
					ID: stepID, RunID: runID, Name: name, Status: "succeeded",
					OutputContentID: manifest.ID, CreatedAt: now, StartedAt: now, FinishedAt: now,
				}, &manifest); err != nil {
					t.Fatal(err)
				}

				d1, err := svc.StepDetail(ctx, stepID, 0)
				if err != nil {
					t.Fatal(err)
				}
				if d1.MessagesPage == nil || d1.MessagesPage.Messages != 3 || d1.MessagesPage.Page != 1 || d1.MessagesPage.TotalPages != 2 || string(d1.MessagesPage.Items) != `[{"id":"m1"},{"id":"m2"}]` {
					t.Fatalf("page 1 = %+v", d1.MessagesPage)
				}

				d2, err := svc.StepDetail(ctx, stepID, 2)
				if err != nil {
					t.Fatal(err)
				}
				if d2.MessagesPage == nil || d2.MessagesPage.Page != 2 || string(d2.MessagesPage.Items) != `[{"id":"m3"}]` {
					t.Fatalf("page 2 = %+v", d2.MessagesPage)
				}

				if _, err := svc.StepDetail(ctx, stepID, 3); !errors.Is(err, errors.ErrInvalidArgument) {
					t.Fatalf("out-of-range page err = %v, want ErrInvalidArgument", err)
				}
			})
		}

		otherContent := workflowdb.NewContent(runID, "json", manifestData)
		otherStepID := base.NewStepRunID()
		if err := wfStore.CreateStep(ctx, workflowmodel.StepRun{
			ID: otherStepID, RunID: runID, Name: "estimate_sources", Status: "succeeded",
			OutputContentID: otherContent.ID, CreatedAt: now, StartedAt: now, FinishedAt: now,
		}, &otherContent); err != nil {
			t.Fatal(err)
		}
		sess, err := agentStore.Resolve(ctx, "", "", "")
		if err != nil {
			t.Fatal(err)
		}
		execBlob, _ := sqltype.EncodeJSON(agentmodel.Execution{Status: "succeeded", StartedAt: now, FinishedAt: now})
		inEntry := agentmodel.Entry{
			ID: base.NewAgentEntryID(), SessionID: sess.ID, Kind: "message", Role: "user", Source: "input",
			RunID: runID, StepRunID: otherStepID, Status: "succeeded", Execution: execBlob, StartedAt: now,
		}
		inEntry.InputEntryID = inEntry.ID
		if err := agentStore.Append(ctx, &inEntry); err != nil {
			t.Fatal(err)
		}

		otherDetail, err := svc.StepDetail(ctx, otherStepID, 1)
		if err != nil {
			t.Fatal(err)
		}
		if otherDetail.MessagesPage != nil || !strings.Contains(string(otherDetail.Output), string(page1.ID)) {
			t.Fatalf("non-read step should preserve raw output, got detail=%+v", otherDetail)
		}
		if len(otherDetail.AgentInputs) != 1 || otherDetail.AgentInputs[0].SessionID != sess.ID || otherDetail.AgentInputs[0].Status != "succeeded" {
			t.Fatalf("expected attached AgentInputs, got %+v", otherDetail.AgentInputs)
		}
	})
}

func TestAgentLoopSessionStrictVsLooseSemantics(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *business.Store, h *database.Handle) {
		ctx := t.Context()
		svc, wfStore, agentStore, _ := setupExecutionFixture(t, store, h)
		now := sqltype.NormalizeTime(time.Now().Add(-5 * time.Second))
		agentCfgJSON, _ := sqltype.EncodeJSON(model.RunConfig{
			Name:   "Agent Session Test",
			Action: &model.AutomationAction{Kind: "agent", Prompt: "hello"},
		})

		t.Run("null_execution_input_resolved_in_loose_only", func(t *testing.T) {
			runID := base.NewRunID()
			if err := wfStore.CreateRun(ctx, workflowmodel.Run{
				ID: runID, OriginKind: model.RunOriginAPI, Status: "running", Config: agentCfgJSON, StartedAt: now,
			}); err != nil {
				t.Fatal(err)
			}
			sess, err := agentStore.Resolve(ctx, "", "", "")
			if err != nil {
				t.Fatal(err)
			}
			inEntry := agentmodel.Entry{
				ID: base.NewAgentEntryID(), SessionID: sess.ID, Kind: "message", Role: "user", Source: "input",
				RunID: runID, Status: "succeeded", StartedAt: now,
			}
			inEntry.InputEntryID = inEntry.ID
			if err := agentStore.Append(ctx, &inEntry); err != nil {
				t.Fatal(err)
			}
			if err := wfStore.FinishRun(ctx, runID, "succeeded", "", nil); err != nil {
				t.Fatal(err)
			}

			detail, err := svc.RunDetail(ctx, runID)
			if err != nil {
				t.Fatal(err)
			}
			if detail.AgentLoopSessionID != string(sess.ID) {
				t.Fatalf("loose RunDetail AgentLoopSessionID = %q, want %q", detail.AgentLoopSessionID, sess.ID)
			}
			tr, err := svc.RunTrace(ctx, runID)
			if err != nil {
				t.Fatal(err)
			}
			if tr.AgentLoopSessionID != string(sess.ID) {
				t.Fatalf("loose RunTrace AgentLoopSessionID = %q, want %q", tr.AgentLoopSessionID, sess.ID)
			}

			strict, err := svc.ResolveContinueTarget(ctx, runID)
			if err != nil {
				t.Fatal(err)
			}
			if strict.SessionID != "" {
				t.Fatalf("strict ResolveContinueTarget must ignore null-Execution entry, got %q", strict.SessionID)
			}
		})

		t.Run("first_decodable_non_scriptCall_with_empty_session_stops_strict_only", func(t *testing.T) {
			runID := base.NewRunID()
			if err := wfStore.CreateRun(ctx, workflowmodel.Run{
				ID: runID, OriginKind: model.RunOriginAPI, Status: "running", Config: agentCfgJSON, StartedAt: now,
			}); err != nil {
				t.Fatal(err)
			}
			sessSecond, err := agentStore.Resolve(ctx, "", "", "")
			if err != nil {
				t.Fatal(err)
			}

			firstCfg, _ := json.Marshal(map[string]any{"cacheKey": "custom-cache-key"})
			firstExec, _ := sqltype.EncodeJSON(agentmodel.Execution{Config: firstCfg, Status: "succeeded", StartedAt: now})
			emptySessionEntry := agentmodel.Entry{
				ID: base.NewAgentEntryID(), SessionID: "", Seq: 1, Kind: "message", Role: "user", Source: "input",
				RunID: runID, Status: "succeeded", Execution: firstExec, StartedAt: now, CreatedAt: now,
			}
			emptySessionEntry.InputEntryID = emptySessionEntry.ID
			if err := h.Write().WithContext(ctx).Table("agent_session_entries").Create(&emptySessionEntry).Error; err != nil {
				t.Fatal(err)
			}
			time.Sleep(2 * time.Millisecond)

			secondExec, _ := sqltype.EncodeJSON(agentmodel.Execution{Status: "succeeded", StartedAt: now.Add(time.Second)})
			validEntry := agentmodel.Entry{
				ID: base.NewAgentEntryID(), SessionID: sessSecond.ID, Kind: "message", Role: "user", Source: "input",
				RunID: runID, Status: "succeeded", Execution: secondExec, StartedAt: now.Add(time.Second),
			}
			validEntry.InputEntryID = validEntry.ID
			if err := agentStore.Append(ctx, &validEntry); err != nil {
				t.Fatal(err)
			}
			if err := wfStore.FinishRun(ctx, runID, "succeeded", "", nil); err != nil {
				t.Fatal(err)
			}

			strict, err := svc.ResolveContinueTarget(ctx, runID)
			if err != nil {
				t.Fatal(err)
			}
			if strict.SessionID != "" || strict.CacheKey != "custom-cache-key" {
				t.Fatalf("strict must stop at first decodable non-scriptCall entry: got session=%q cacheKey=%q", strict.SessionID, strict.CacheKey)
			}

			detail, err := svc.RunDetail(ctx, runID)
			if err != nil {
				t.Fatal(err)
			}
			if detail.AgentLoopSessionID != string(sessSecond.ID) {
				t.Fatalf("loose must skip empty SessionID and resolve %q, got %q", sessSecond.ID, detail.AgentLoopSessionID)
			}
		})

		t.Run("scriptCall_entry_skipped_by_both_modes_and_legacy_facts_loose_only", func(t *testing.T) {
			runID := base.NewRunID()
			if err := wfStore.CreateRun(ctx, workflowmodel.Run{
				ID: runID, OriginKind: model.RunOriginAPI, Status: "running", Config: agentCfgJSON, StartedAt: now,
			}); err != nil {
				t.Fatal(err)
			}
			sessScript, err := agentStore.Resolve(ctx, "", "", "")
			if err != nil {
				t.Fatal(err)
			}
			sessReal, err := agentStore.Resolve(ctx, "", "", "")
			if err != nil {
				t.Fatal(err)
			}

			scriptCfg, _ := json.Marshal(map[string]any{
				"references": []map[string]string{{"ref": "scriptCall", "id": "call_1"}},
			})
			scriptExec, _ := sqltype.EncodeJSON(agentmodel.Execution{Config: scriptCfg, Status: "succeeded", StartedAt: now})
			scriptEntry := agentmodel.Entry{
				ID: base.NewAgentEntryID(), SessionID: sessScript.ID, Kind: "message", Role: "user", Source: "input",
				RunID: runID, Status: "succeeded", Execution: scriptExec, StartedAt: now,
			}
			scriptEntry.InputEntryID = scriptEntry.ID
			if err := agentStore.Append(ctx, &scriptEntry); err != nil {
				t.Fatal(err)
			}
			time.Sleep(2 * time.Millisecond)

			realCfg, _ := json.Marshal(map[string]any{"cacheKey": "real-cache"})
			realExec, _ := sqltype.EncodeJSON(agentmodel.Execution{Config: realCfg, Status: "succeeded", StartedAt: now.Add(time.Second)})
			realEntry := agentmodel.Entry{
				ID: base.NewAgentEntryID(), SessionID: sessReal.ID, Kind: "message", Role: "user", Source: "input",
				RunID: runID, Status: "succeeded", Execution: realExec, StartedAt: now.Add(time.Second),
			}
			realEntry.InputEntryID = realEntry.ID
			if err := agentStore.Append(ctx, &realEntry); err != nil {
				t.Fatal(err)
			}
			if err := wfStore.FinishRun(ctx, runID, "succeeded", "", nil); err != nil {
				t.Fatal(err)
			}

			strict, err := svc.ResolveContinueTarget(ctx, runID)
			if err != nil {
				t.Fatal(err)
			}
			if strict.SessionID != sessReal.ID || strict.CacheKey != "real-cache" {
				t.Fatalf("strict skipped scriptCall got session=%q cacheKey=%q, want %q / real-cache", strict.SessionID, strict.CacheKey, sessReal.ID)
			}
			tr, err := svc.RunTrace(ctx, runID)
			if err != nil {
				t.Fatal(err)
			}
			if tr.AgentLoopSessionID != string(sessReal.ID) {
				t.Fatalf("loose skipped scriptCall got %q, want %q", tr.AgentLoopSessionID, sessReal.ID)
			}

			legacyRunID := base.NewRunID()
			legacySessID := base.NewAgentSessionID()
			if err := wfStore.CreateRun(ctx, workflowmodel.Run{
				ID: legacyRunID, OriginKind: model.RunOriginAPI, Status: "running", Config: agentCfgJSON, StartedAt: now,
			}); err != nil {
				t.Fatal(err)
			}
			legacyRes, _ := json.Marshal(model.RunFacts{
				AgentLoopSessionID: string(legacySessID),
				Usage:              &llm.Usage{Total: 10},
			})
			if err := wfStore.FinishRun(ctx, legacyRunID, "succeeded", "", new(workflowdb.NewContent(legacyRunID, "json", string(legacyRes)))); err != nil {
				t.Fatal(err)
			}
			looseDetail, err := svc.RunDetail(ctx, legacyRunID)
			if err != nil {
				t.Fatal(err)
			}
			if looseDetail.AgentLoopSessionID != string(legacySessID) {
				t.Fatalf("loose must read legacy result facts agentLoopSessionID=%q, got %q", legacySessID, looseDetail.AgentLoopSessionID)
			}
			strictLegacy, err := svc.ResolveContinueTarget(ctx, legacyRunID)
			if err != nil {
				t.Fatal(err)
			}
			if strictLegacy.SessionID != "" {
				t.Fatalf("strict must not read legacy result JSON agentLoopSessionID, got %q", strictLegacy.SessionID)
			}
		})
	})
}

type spyRunEventPublisher struct {
	events []event.Event
}

func (p *spyRunEventPublisher) Publish(_ context.Context, ev event.Event) (event.PublishResult, error) {
	p.events = append(p.events, ev)
	return event.Accepted, nil
}

// TestCancelQueuedRunEmitsRunFinishedCanceled verifies Deliverable 4:
// Cancel on a queued run emits run.finished with status="canceled" and matching automation/bot/origin/sessionRef fields.
func TestCancelQueuedRunEmitsRunFinishedCanceled(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *business.Store, h *database.Handle) {
		ctx := t.Context()
		svc, _, _, _ := setupExecutionFixture(t, store, h)
		pub := &spyRunEventPublisher{}
		svc.SetEventPublisher(pub)

		botRow := &model.Bot{
			ID:        base.NewBotID(),
			Slug:      "cancel-bot",
			Name:      "Cancel Bot",
			Enabled:   true,
			CreatedAt: sqltype.NormalizeTime(time.Now()),
			UpdatedAt: sqltype.NormalizeTime(time.Now()),
		}
		if err := store.CreateBot(ctx, botRow); err != nil {
			t.Fatal(err)
		}
		ch, err := store.EnsureChannel(ctx, "mock", "cancel-ch")
		if err != nil {
			t.Fatal(err)
		}
		autoID := base.NewTaskID()
		emptyArr, _ := sqltype.ParseJSON([]byte(`[]`))
		actJSON, _ := sqltype.EncodeJSON(model.BoundAutomationAction{Kind: "script", Code: "export default () => ({})"})
		if err := store.CreateAutomation(ctx, &model.Automation{
			ID:             autoID,
			Name:           "Queued Rule",
			BotID:          botRow.ID,
			Trigger:        "manual",
			Enabled:        true,
			Subject:        auth.LocalAdmin,
			Action:         actJSON,
			SessionRules:   emptyArr,
			MessageFilters: emptyArr,
			Events:         sqltype.StringList{},
			CreatedAt:      sqltype.NormalizeTime(time.Now()),
			UpdatedAt:      sqltype.NormalizeTime(time.Now()),
		}); err != nil {
			t.Fatal(err)
		}

		cfgJSON, err := sqltype.EncodeJSON(model.RunConfig{
			Name:  "Queued Rule",
			BotID: botRow.ID,
			Origin: model.RunOrigin{
				Kind:      model.RunOriginEvent,
				ChannelID: ch.ID,
				SessionID: "vip-room",
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		queued, err := store.AdmitAssignment(ctx, model.RunAssignment{
			ID:           base.NewRunID(),
			AutomationID: autoID,
			BotID:        string(botRow.ID),
			Lane:         string(autoID),
			OriginKind:   model.RunOriginEvent,
			Config:       cfgJSON,
		}, nil)
		if err != nil {
			t.Fatal(err)
		}

		if err := svc.Cancel(ctx, queued.ID); err != nil {
			t.Fatalf("Cancel queued run: %v", err)
		}
		if len(pub.events) != 1 {
			t.Fatalf("published events = %d, want 1 (%+v)", len(pub.events), pub.events)
		}
		ev := pub.events[0]
		if ev.Type != event.RunFinished || ev.Time.IsZero() {
			t.Fatalf("event = %+v, want run.finished with non-zero time", ev)
		}
		var payload model.RunFinished
		if err := json.Unmarshal(ev.Data, &payload); err != nil {
			t.Fatal(err)
		}
		if payload.RunID != queued.ID || payload.AutomationID != string(autoID) || payload.BotID != botRow.ID || payload.Status != "canceled" {
			t.Fatalf("payload = %+v, want runID=%s autoID=%s botID=%s status=canceled", payload, queued.ID, autoID, botRow.ID)
		}
		if payload.Origin.Kind != model.RunOriginEvent || payload.SessionRef == nil || payload.SessionRef.ChannelID != ch.ID || payload.SessionRef.SessionID != "vip-room" {
			t.Fatalf("payload origin/sessionRef = %+v", payload)
		}
	})
}
