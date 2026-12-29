package execution_test

import (
	"context"
	"encoding/json/v2"
	"testing"
	"time"

	agentmodel "github.com/vibeidle/morning/internal/agent/model"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	business "github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/trace"
	workflowdb "github.com/vibeidle/morning/internal/workflow/db"
	workflowmodel "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

func TestRunTraceAnalyzeOnlyIsNeverPrimary(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *business.Store, h *database.Handle) {
		ctx := t.Context()
		svc, wfStore, agentStore, _ := setupExecutionFixture(t, store, h)
		now := sqltype.NormalizeTime(time.Now().Add(-5 * time.Second))

		spyWS := &spyWorkspaceReader{
			fn: func(_ context.Context, target model.WorkspaceTarget) (model.WorkspaceNodeView, error) {
				var nodeID base.WorkspaceNodeID
				if target.Ref != nil {
					nodeID = target.Ref.NodeID
				}
				return model.WorkspaceNodeView{
					Node: model.WorkspaceNode{ID: nodeID, Kind: "document", Content: "# Preview Content"},
					Path: target.Path,
				}, nil
			},
		}
		svc.SetWorkspaceReader(spyWS)

		cfgJSON, err := sqltype.EncodeJSON(model.RunConfig{
			Name:   "Analyze Only Run",
			Action: &model.AutomationAction{Kind: "agent", Prompt: "Summarize"},
		})
		if err != nil {
			t.Fatal(err)
		}

		t.Run("run_facts_analyze_only_failed_run", func(t *testing.T) {
			spyWS.reads.Store(0)
			runID := base.NewRunID()
			analyzeNodeID := base.NewWorkspaceNodeID()
			if err := wfStore.CreateRun(ctx, workflowmodel.Run{
				ID: runID, OriginKind: model.RunOriginAPI, RunKind: model.RunKindAnalysis, Status: "running", Config: cfgJSON, StartedAt: now,
			}); err != nil {
				t.Fatal(err)
			}
			factsJSON, _ := json.Marshal(model.RunFacts{
				Outputs: []model.RunOutput{
					{NodeID: analyzeNodeID, Kind: "document", Path: "/collections/Telegram/LongGroup/ANALYZE"},
				},
			})
			if err := wfStore.FinishRun(ctx, runID, "failed", "tool limit reached", nil,
				workflowdb.WithFacts(new(workflowdb.NewContent(runID, "run_facts", string(factsJSON)))),
				workflowdb.WithHasPrimaryReport(false),
			); err != nil {
				t.Fatal(err)
			}

			tr, err := svc.RunTrace(ctx, runID)
			if err != nil {
				t.Fatal(err)
			}
			if len(tr.Artifacts) != 1 {
				t.Fatalf("expected 1 artifact (ANALYZE), got %+v", tr.Artifacts)
			}
			if tr.Artifacts[0].IsPrimary {
				t.Fatalf("ANALYZE must not be marked IsPrimary=true: %+v", tr.Artifacts[0])
			}
			if got := spyWS.reads.Load(); got != 0 {
				t.Fatalf("ANALYZE-only trace performed %d workspace reads, want 0", got)
			}
		})

		t.Run("run_facts_analyze_mixed_case_md_only_failed_run", func(t *testing.T) {
			for _, analyzePath := range []string{
				"/collections/Telegram/LongGroup/ANALYZE.MD",
				"/collections/Telegram/LongGroup/aNaLyZe.Md",
			} {
				spyWS.reads.Store(0)
				runID := base.NewRunID()
				analyzeNodeID := base.NewWorkspaceNodeID()
				if err := wfStore.CreateRun(ctx, workflowmodel.Run{
					ID: runID, OriginKind: model.RunOriginAPI, RunKind: model.RunKindAnalysis, Status: "running", Config: cfgJSON, StartedAt: now,
				}); err != nil {
					t.Fatal(err)
				}
				factsJSON, _ := json.Marshal(model.RunFacts{
					Outputs: []model.RunOutput{
						{NodeID: analyzeNodeID, Kind: "document", Path: analyzePath},
					},
				})
				if err := wfStore.FinishRun(ctx, runID, "failed", "tool limit reached", nil,
					workflowdb.WithFacts(new(workflowdb.NewContent(runID, "run_facts", string(factsJSON)))),
					workflowdb.WithHasPrimaryReport(false),
				); err != nil {
					t.Fatal(err)
				}

				tr, err := svc.RunTrace(ctx, runID)
				if err != nil {
					t.Fatal(err)
				}
				if len(tr.Artifacts) != 1 || tr.Artifacts[0].Path != analyzePath {
					t.Fatalf("expected 1 artifact at %s, got %+v", analyzePath, tr.Artifacts)
				}
				if tr.Artifacts[0].IsPrimary {
					t.Fatalf("%s must not be marked IsPrimary=true: %+v", analyzePath, tr.Artifacts[0])
				}
				if got := spyWS.reads.Load(); got != 0 {
					t.Fatalf("%s-only trace performed %d workspace reads, want 0", analyzePath, got)
				}
			}
		})

		t.Run("legacy_doc_write_analyze_only_not_primary", func(t *testing.T) {
			for _, analyzePath := range []string{
				"/collections/Telegram/LongGroup/ANALYZE",
				"/collections/Telegram/LongGroup/ANALYZE.MD",
				"/collections/Telegram/LongGroup/aNaLyZe.Md",
			} {
				spyWS.reads.Store(0)
				runID := base.NewRunID()
				analyzeNodeID := base.NewWorkspaceNodeID()
				if err := wfStore.CreateRun(ctx, workflowmodel.Run{
					ID: runID, OriginKind: model.RunOriginAPI, RunKind: model.RunKindAnalysis, Status: "running", Config: cfgJSON, StartedAt: now,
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
				writeReq := trace.Content{ID: base.NewTraceContentID(), AgentSessionID: sess.ID, Format: "json", Data: `{"arguments":{"path":"` + analyzePath + `"}}`}
				writeOutMsg, _ := json.Marshal([]llm.Message{{Role: llm.RoleTool, Parts: []llm.Part{{Type: llm.PartText, Text: `{"status":"committed","items":[{"path":"` + analyzePath + `","nodeID":"` + string(analyzeNodeID) + `","kind":"document"}]}`}}}})
				writeOut := trace.Content{ID: base.NewTraceContentID(), AgentSessionID: sess.ID, Format: "json", Data: string(writeOutMsg)}
				writeEntry := agentmodel.Entry{
					ID: base.NewAgentEntryID(), SessionID: sess.ID, InputEntryID: inEntry.ID, Kind: "message",
					Role: "tool", Source: "tool", RunID: runID, ToolID: "doc.write", Status: "succeeded",
					RequestContentID: writeReq.ID, ContentID: writeOut.ID, StartedAt: now.Add(time.Second),
				}
				if err := agentStore.Append(ctx, &writeEntry, writeReq, writeOut); err != nil {
					t.Fatal(err)
				}
				if err := wfStore.FinishRun(ctx, runID, "failed", "tool limit reached", nil); err != nil {
					t.Fatal(err)
				}

				tr, err := svc.RunTrace(ctx, runID)
				if err != nil {
					t.Fatal(err)
				}
				if len(tr.Artifacts) != 1 || tr.Artifacts[0].Path != analyzePath {
					t.Fatalf("expected 1 legacy artifact at %s, got %+v", analyzePath, tr.Artifacts)
				}
				if tr.Artifacts[0].IsPrimary {
					t.Fatalf("legacy %s artifact must not be marked IsPrimary=true: %+v", analyzePath, tr.Artifacts[0])
				}
				if got := spyWS.reads.Load(); got != 0 {
					t.Fatalf("legacy %s-only trace performed %d workspace reads, want 0", analyzePath, got)
				}
			}
		})

		t.Run("legacy_doc_write_formal_report_not_shadowed_by_later_analyze_md", func(t *testing.T) {
			spyWS.reads.Store(0)
			runID := base.NewRunID()
			reportNodeID := base.NewWorkspaceNodeID()
			analyzeNodeID := base.NewWorkspaceNodeID()
			const reportPath = "/collections/Telegram/LongGroup/reports/2026-12-29_weekly"
			const analyzePath = "/collections/Telegram/LongGroup/ANALYZE.MD"

			if err := wfStore.CreateRun(ctx, workflowmodel.Run{
				ID: runID, OriginKind: model.RunOriginAPI, RunKind: model.RunKindAnalysis, Status: "running", Config: cfgJSON, StartedAt: now,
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
			repReq := trace.Content{ID: base.NewTraceContentID(), AgentSessionID: sess.ID, Format: "json", Data: `{"arguments":{"path":"` + reportPath + `"}}`}
			repOutMsg, _ := json.Marshal([]llm.Message{{Role: llm.RoleTool, Parts: []llm.Part{{Type: llm.PartText, Text: `{"status":"committed","items":[{"path":"` + reportPath + `","nodeID":"` + string(reportNodeID) + `","kind":"document"}]}`}}}})
			repOut := trace.Content{ID: base.NewTraceContentID(), AgentSessionID: sess.ID, Format: "json", Data: string(repOutMsg)}
			repEntry := agentmodel.Entry{
				ID: base.NewAgentEntryID(), SessionID: sess.ID, InputEntryID: inEntry.ID, Kind: "message",
				Role: "tool", Source: "tool", RunID: runID, ToolID: "doc.write", Status: "succeeded",
				RequestContentID: repReq.ID, ContentID: repOut.ID, StartedAt: now.Add(time.Second),
			}
			idxReq := trace.Content{ID: base.NewTraceContentID(), AgentSessionID: sess.ID, Format: "json", Data: `{"arguments":{"path":"` + analyzePath + `"}}`}
			idxOutMsg, _ := json.Marshal([]llm.Message{{Role: llm.RoleTool, Parts: []llm.Part{{Type: llm.PartText, Text: `{"status":"committed","items":[{"path":"` + analyzePath + `","nodeID":"` + string(analyzeNodeID) + `","kind":"document"}]}`}}}})
			idxOut := trace.Content{ID: base.NewTraceContentID(), AgentSessionID: sess.ID, Format: "json", Data: string(idxOutMsg)}
			idxEntry := agentmodel.Entry{
				ID: base.NewAgentEntryID(), SessionID: sess.ID, InputEntryID: inEntry.ID, Kind: "message",
				Role: "tool", Source: "tool", RunID: runID, ToolID: "doc.write", Status: "succeeded",
				RequestContentID: idxReq.ID, ContentID: idxOut.ID, StartedAt: now.Add(2 * time.Second),
			}
			if err := agentStore.Append(ctx, &repEntry, repReq, repOut); err != nil {
				t.Fatal(err)
			}
			if err := agentStore.Append(ctx, &idxEntry, idxReq, idxOut); err != nil {
				t.Fatal(err)
			}
			if err := wfStore.FinishRun(ctx, runID, "succeeded", "", nil); err != nil {
				t.Fatal(err)
			}

			tr, err := svc.RunTrace(ctx, runID)
			if err != nil {
				t.Fatal(err)
			}
			if len(tr.Artifacts) != 1 || tr.Artifacts[0].NodeID != string(reportNodeID) || tr.Artifacts[0].Path != reportPath || !tr.Artifacts[0].IsPrimary {
				t.Fatalf("expected legacy formal report %s as primary (not shadowed by %s), got %+v", reportPath, analyzePath, tr.Artifacts)
			}
		})
	})
}
