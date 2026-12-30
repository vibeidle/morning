package analyze_test

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/analyze"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	"github.com/vibeidle/morning/internal/workflow"
	workflowdb "github.com/vibeidle/morning/internal/workflow/db"
	execution "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

func TestAnalyzeReduceV09WaveA_ACA2_FlatWeightAuditAndCleanup(t *testing.T) {
	t.Parallel()

	t.Run("weight_only_audits_gt1_orders_high_first_omits_clusterKey_and_falls_back_title", func(t *testing.T) {
		t.Parallel()
		dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
			ws := workspace.New(store, nil)
			chID := base.NewChannelID()
			const sessID = "grp_flat_reduce"
			tablePath := "/collections/WeChat/V09/FlatReduce"

			body := fmt.Sprintf(`{
				"path": %q,
				"fields": [
					{"name": "Topic", "kind": "text", "primary": true},
					{"name": "Highlights", "kind": "text"},
					{"name": "Date", "kind": "date", "config": {"withTime": false}},
					{"name": "参与人数", "kind": "number", "config": {"format": "integer"}},
					{"name": "message", "kind": "message"}
				]
			}`, tablePath)
			if res, err := ws.CreateTable(adminCtx, jsontext.Value(body), ""); err != nil || res.Status != "committed" {
				t.Fatalf("CreateTable: %+v %v", res, err)
			}

			pad := strings.Repeat("flat chat discussion details about product roadmap ", 35)
			mustInsertRows(t, adminCtx, ws, tablePath, []map[string]any{
				{"Topic": "LowNoiseA", "Highlights": "noise a " + pad, "Date": "2026-12-01", "参与人数": 1, "message": uri.FormatMessageURI(string(chID), sessID, "m_low1")},
				{"Topic": "", "Highlights": "Fallback text title for weight 8 " + pad, "Date": "2026-12-02", "参与人数": 8, "message": uri.FormatMessageURI(string(chID), sessID, "m_w8")},
				{"Topic": "Top12", "Highlights": "hottest topic " + pad, "Date": "2026-12-03", "参与人数": 12, "message": uri.FormatMessageURI(string(chID), sessID, "m_w12")},
				{"Topic": "LowNoiseB", "Highlights": "noise b " + pad, "Date": "2026-12-04", "参与人数": 1, "message": uri.FormatMessageURI(string(chID), sessID, "m_low2")},
				{"Topic": "Mid5", "Highlights": "mid heat topic " + pad, "Date": "2026-12-05", "参与人数": 5, "message": uri.FormatMessageURI(string(chID), sessID, "m_w5")},
			})

			var mu sync.Mutex
			var stage1Prompts []string
			var consolidatePrompt string
			llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
				txt := req.Messages[0].Text()
				if strings.Contains(txt, "STAGE1_CANDIDATES:") || strings.Contains(txt, "ALL_TABLE_ROWS:") {
					mu.Lock()
					consolidatePrompt = txt
					mu.Unlock()
					cands := extractHandles(txt, reCandidateHandle)
					rows := extractHandles(txt, reRowHandle)
					ev := map[string]any{
						"title": "Covered Hot Topic",
						"pool":  "hot",
						"facts": []string{"Top topic covered."},
					}
					if len(cands) > 0 {
						ev["candidateRefs"] = []string{cands[0]}
					} else if len(rows) > 0 {
						ev["rowRefs"] = []string{rows[0]}
					}
					raw, _ := json.Marshal(map[string]any{
						"events":             []map[string]any{ev},
						"omittedTopClusters": []map[string]any{},
					})
					return llm.Response{Status: "completed", Text: string(raw)}, nil
				}
				mu.Lock()
				stage1Prompts = append(stage1Prompts, txt)
				mu.Unlock()
				rows := extractHandles(txt, reRowHandle)
				raw, _ := json.Marshal(map[string]any{
					"candidates": []map[string]any{{
						"pool":     "hot",
						"title":    "Batch Cand",
						"rowRefs":  []string{rows[0]},
						"keyFacts": []string{"Fact"},
					}},
				})
				return llm.Response{Status: "completed", Text: string(raw)}, nil
			})

			svc := analyze.New(nil, fixedModels{resolved: llm.ResolvedModel{
				ModelID: "big", Protocol: llm.ProtocolCompletions,
				Info: llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 128000},
			}}, llmStub, ws, nil, nil)
			svc.SetChunkBudget(550)

			out, err := svc.Reduce(adminCtx, analyze.ReduceInput{
				Table:       tablePath,
				Prompt:      "Summarize flat group chat",
				WeightField: "参与人数",
			})
			if err != nil {
				t.Fatalf("Reduce failed: %v", err)
			}
			if out.Coverage.TopClustersAudited != 3 {
				t.Fatalf("expected topClustersAudited == 3 (only weights > 1), got %+v", out.Coverage)
			}
			if out.Coverage.BatchCount < 2 {
				t.Fatalf("expected multiple batches to verify high-weight packing order, got %d", out.Coverage.BatchCount)
			}
			firstBatchPrompt := ""
			for _, p := range stage1Prompts {
				if strings.Contains(p, "### C1 ") {
					firstBatchPrompt = p
					break
				}
			}
			if !strings.Contains(firstBatchPrompt, "Top12") || !strings.Contains(firstBatchPrompt, "weight(参与人数)=12") {
				t.Fatalf("expected highest-weight row Top12 in C1 batch, got:\n%s", firstBatchPrompt)
			}
			if !strings.Contains(consolidatePrompt, "TOP_CLUSTERS_TO_AUDIT (weightField: 参与人数):") {
				t.Fatalf("consolidate prompt missing weightField audit header:\n%s", consolidatePrompt)
			}
			if len(out.OmittedTopClusters) == 0 {
				t.Fatalf("expected omitted top clusters when only 1 event is selected")
			}

			rawOmitted, err := json.Marshal(out.OmittedTopClusters)
			if err != nil {
				t.Fatalf("marshal OmittedTopClusters: %v", err)
			}
			if strings.Contains(string(rawOmitted), `"clusterKey"`) || strings.Contains(string(rawOmitted), `"row:`) {
				t.Fatalf("omittedTopClusters must omit clusterKey when groupByField is empty: %s", string(rawOmitted))
			}

			foundFallbackTitle := false
			for _, om := range out.OmittedTopClusters {
				if om.ClusterKey != "" {
					t.Fatalf("expected empty ClusterKey when groupByField is empty, got %q", om.ClusterKey)
				}
				if om.PeakWindowWeight == 8 {
					if !strings.Contains(om.SampleTitle, "Fallback text title for weight 8") {
						t.Fatalf("expected empty primary title to fall back to first non-empty text column, got %q", om.SampleTitle)
					}
					foundFallbackTitle = true
				}
			}
			if !foundFallbackTitle {
				t.Fatalf("expected weight=8 omitted cluster with fallback sample title, got %+v", out.OmittedTopClusters)
			}
		})
	})

	t.Run("all_weights_le_1_and_negative_do_not_trigger_audit", func(t *testing.T) {
		t.Parallel()
		dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
			ws := workspace.New(store, nil)

			for _, tc := range []struct {
				name    string
				weights []int
			}{
				{name: "zero_and_one", weights: []int{0, 1}},
				{name: "negative_only", weights: []int{-7, -2}},
			} {
				tablePath := "/collections/WeChat/V09/FlatDegen_" + tc.name
				body := fmt.Sprintf(`{
					"path": %q,
					"fields": [
						{"name": "Topic", "kind": "text", "primary": true},
						{"name": "参与人数", "kind": "number", "config": {"format": "integer"}}
					]
				}`, tablePath)
				if res, err := ws.CreateTable(adminCtx, jsontext.Value(body), ""); err != nil || res.Status != "committed" {
					t.Fatalf("CreateTable %s: %+v %v", tc.name, res, err)
				}
				rows := make([]map[string]any, 0, len(tc.weights))
				for i, w := range tc.weights {
					rows = append(rows, map[string]any{
						"Topic": fmt.Sprintf("Item %d", i+1),
						"参与人数":  w,
					})
				}
				mustInsertRows(t, adminCtx, ws, tablePath, rows)

				llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
					rows := extractHandles(req.Messages[0].Text(), reRowHandle)
					raw, _ := json.Marshal(map[string]any{
						"events": []map[string]any{{
							"title":   "Summary",
							"pool":    "hot",
							"rowRefs": rows,
							"facts":   []string{"Fact"},
						}},
						"omittedTopClusters": []map[string]any{},
					})
					return llm.Response{Status: "completed", Text: string(raw)}, nil
				})
				svc := analyze.New(nil, fixedModels{resolved: llm.ResolvedModel{
					ModelID: "big", Protocol: llm.ProtocolCompletions,
					Info: llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 128000},
				}}, llmStub, ws, nil, nil)

				out, err := svc.Reduce(adminCtx, analyze.ReduceInput{
					Table:       tablePath,
					Prompt:      "Summarize",
					WeightField: "参与人数",
				})
				if err != nil {
					t.Fatalf("%s Reduce failed: %v", tc.name, err)
				}
				if out.Coverage.TopClustersAudited != 0 {
					t.Fatalf("%s expected topClustersAudited == 0, got %+v", tc.name, out.Coverage)
				}
			}
		})
	})
}

func TestAnalyzeReduceV09WaveA_ACA3_WeightFieldNameEverywhere(t *testing.T) {
	t.Parallel()

	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		ws := workspace.New(store, nil)
		chID := base.NewChannelID()
		const sessID = "grp_wname"
		tablePath := "/collections/WeChat/V09/WeightName"

		body := fmt.Sprintf(`{
			"path": %q,
			"fields": [
				{"name": "Topic", "kind": "text", "primary": true},
				{"name": "Highlights", "kind": "text"},
				{"name": "线程根", "kind": "message"},
				{"name": "线程消息数", "kind": "number", "config": {"format": "integer"}},
				{"name": "message", "kind": "message"}
			]
		}`, tablePath)
		if res, err := ws.CreateTable(adminCtx, jsontext.Value(body), ""); err != nil || res.Status != "committed" {
			t.Fatalf("CreateTable: %+v %v", res, err)
		}

		longTitle := strings.Repeat("LongThreadTitle ", 8)
		pad := strings.Repeat("benchmark analysis notes ", 35)
		rows := make([]map[string]any, 0, 45)
		for i := range 45 {
			w := 108 - i
			rootURI := uri.FormatMessageURI(string(chID), sessID, fmt.Sprintf("root_%02d", i+1))
			msgURI := uri.FormatMessageURI(string(chID), sessID, fmt.Sprintf("m_%02d", i+1))
			rows = append(rows, map[string]any{
				"Topic":      fmt.Sprintf("T%02d %s", i+1, longTitle),
				"Highlights": pad,
				"线程根":        rootURI,
				"线程消息数":      w,
				"message":    msgURI,
			})
		}
		mustInsertRows(t, adminCtx, ws, tablePath, rows)

		var mu sync.Mutex
		var stage1Prompts []string
		var mergePrompts []string
		var consolidatePrompt string
		var consolidateInstructions string
		llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
			txt := req.Messages[0].Text()
			if strings.Contains(txt, "STAGE1_CANDIDATES:") {
				mu.Lock()
				consolidatePrompt = txt
				consolidateInstructions = req.Instructions
				mu.Unlock()
				cands := extractHandles(txt, reCandidateHandle)
				raw, _ := json.Marshal(map[string]any{
					"events": []map[string]any{{
						"title":         "Hot Thread",
						"pool":          "hot",
						"candidateRefs": cands[:min(1, len(cands))],
						"facts":         []string{"108 messages"},
					}},
					"omittedTopClusters": []map[string]any{},
				})
				return llm.Response{Status: "completed", Text: string(raw)}, nil
			}
			if strings.Contains(txt, "CANDIDATES_TO_MERGE:") {
				mu.Lock()
				mergePrompts = append(mergePrompts, txt)
				mu.Unlock()
				cands := extractHandles(txt, reCandidateHandle)
				raw, _ := json.Marshal(map[string]any{
					"candidates": []map[string]any{{
						"pool":          "hot",
						"title":         "Merged Hot",
						"candidateRefs": cands[:min(2, len(cands))],
						"keyFacts":      []string{"Merged"},
					}},
				})
				return llm.Response{Status: "completed", Text: string(raw)}, nil
			}
			mu.Lock()
			stage1Prompts = append(stage1Prompts, txt)
			mu.Unlock()
			rHandles := extractHandles(txt, reRowHandle)
			outCands := make([]map[string]any, 0, min(6, len(rHandles)))
			for i := range min(6, len(rHandles)) {
				outCands = append(outCands, map[string]any{
					"pool":     "hot",
					"title":    fmt.Sprintf("Cand %s %s", rHandles[i], strings.Repeat("detail ", 30)),
					"rowRefs":  []string{rHandles[i]},
					"keyFacts": []string{strings.Repeat("fact ", 20), strings.Repeat("fact ", 20)},
				})
			}
			raw, _ := json.Marshal(map[string]any{"candidates": outCands})
			return llm.Response{Status: "completed", Text: string(raw)}, nil
		})

		svc := analyze.New(nil, fixedModels{resolved: llm.ResolvedModel{
			ModelID: "ctx-32k", Protocol: llm.ProtocolCompletions,
			Info: llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 32000, MaxOutputTokens: 8192},
		}}, llmStub, ws, nil, nil)
		svc.SetChunkBudget(2000)

		out, err := svc.Reduce(adminCtx, analyze.ReduceInput{
			Table:           tablePath,
			Prompt:          "Summarize threads",
			GroupByField:    "线程根",
			WeightField:     "线程消息数",
			TopClusterAudit: new(45),
		})
		if err != nil {
			t.Fatalf("Reduce failed: %v", err)
		}
		if out.Coverage.TopClustersAudited != 45 {
			t.Fatalf("expected 45 audited clusters, got %d", out.Coverage.TopClustersAudited)
		}

		allStage1 := strings.Join(stage1Prompts, "\n")
		if !strings.Contains(allStage1, "weight(线程消息数)=108") {
			t.Fatalf("stage1 cluster header missing weight(线程消息数)=108")
		}
		if strings.Contains(allStage1, "peakWindowWeight=") {
			t.Fatalf("stage1 must not emit generic peakWindowWeight= when weightField is set")
		}
		candSection, auditSection, hasAuditSplit := strings.Cut(consolidatePrompt, "TOP_CLUSTERS_TO_AUDIT")
		if !hasAuditSplit {
			t.Fatalf("consolidate prompt missing TOP_CLUSTERS_TO_AUDIT section:\n%s", consolidatePrompt)
		}
		if !strings.Contains(candSection, "STAGE1_CANDIDATES:") || !strings.Contains(candSection, "weight(线程消息数)=108") {
			t.Fatalf("STAGE1_CANDIDATES section missing weight(线程消息数)=108:\n%s", candSection)
		}
		if strings.Contains(candSection, "peakWindowWeight=") {
			t.Fatalf("STAGE1_CANDIDATES section must not emit generic peakWindowWeight=:\n%s", candSection)
		}
		if !strings.Contains("TOP_CLUSTERS_TO_AUDIT"+auditSection, "TOP_CLUSTERS_TO_AUDIT (weightField: 线程消息数):") {
			t.Fatalf("consolidate audit section missing weightField header:\n%s", auditSection)
		}
		if !strings.Contains(auditSection, "weight(线程消息数)=108") {
			t.Fatalf("consolidate audit section missing weight(线程消息数)=108:\n%s", auditSection)
		}
		if strings.Contains(auditSection, "peakWindowWeight=") {
			t.Fatalf("consolidate audit section must not emit generic peakWindowWeight=:\n%s", auditSection)
		}
		if !strings.Contains(consolidateInstructions, "线程消息数") {
			t.Fatalf("consolidate instructions must reference weightField name 线程消息数:\n%s", consolidateInstructions)
		}
		if len(mergePrompts) > 0 {
			allMerge := strings.Join(mergePrompts, "\n")
			if !strings.Contains(allMerge, "weight(线程消息数)=") || strings.Contains(allMerge, "peakWindowWeight=") {
				t.Fatalf("merge candidate block must use weight(线程消息数)=, got:\n%s", allMerge[:min(600, len(allMerge))])
			}
		}

		svcTight := analyze.New(nil, fixedModels{resolved: llm.ResolvedModel{
			ModelID: "ctx-32k", Protocol: llm.ProtocolCompletions,
			Info: llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 32000, MaxOutputTokens: 28000},
		}}, llmStub, ws, nil, nil)
		svcTight.SetChunkBudget(2000)
		consolidatePrompt = ""
		if _, err := svcTight.Reduce(adminCtx, analyze.ReduceInput{
			Table:           tablePath,
			Prompt:          "Summarize threads under tight audit budget",
			GroupByField:    "线程根",
			WeightField:     "线程消息数",
			TopClusterAudit: new(45),
		}); err != nil {
			t.Fatalf("tight Reduce failed: %v", err)
		}
		if !strings.Contains(consolidatePrompt, "TOP_CLUSTERS_TO_AUDIT (weightField: 线程消息数):") ||
			!strings.Contains(consolidatePrompt, "weight(线程消息数)=108") ||
			strings.Contains(consolidatePrompt, "peakWindowWeight=") {
			t.Fatalf("bounded over-budget audit block must preserve weightField header and weight(线程消息数)=108:\n%s", consolidatePrompt)
		}
	})
}

func TestAnalyzeReduceV09WaveA_ACA3_ProgressIncludesConsolidateAndMerge(t *testing.T) {
	t.Parallel()

	t.Run("single_batch_fast_path_reaches_1_of_1", func(t *testing.T) {
		t.Parallel()
		dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
			adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
			ws := workspace.New(store, nil)
			tablePath := "/collections/Test/V09ProgFast"
			body := fmt.Sprintf(`{"path":%q,"fields":[{"name":"Topic","kind":"text","primary":true}]}`, tablePath)
			if res, err := ws.CreateTable(adminCtx, jsontext.Value(body), ""); err != nil || res.Status != "committed" {
				t.Fatalf("CreateTable: %+v %v", res, err)
			}
			mustInsertRows(t, adminCtx, ws, tablePath, []map[string]any{{"Topic": "Single row"}})

			wfStore := workflowdb.New(h)
			if err := wfStore.Migrate(t.Context()); err != nil {
				t.Fatal(err)
			}
			engine, err := workflow.New(t.Context(), wfStore, 2, 4, func(error) {})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(engine.Close)

			runID := base.NewRunID()
			var seenBeforeConsolidate [2]int64
			llmStub := funcLLM(func(ctx context.Context, _ llm.Request) (llm.Response, error) {
				if run, rErr := wfStore.Run(ctx, runID); rErr == nil {
					seenBeforeConsolidate = [2]int64{run.CompletedSteps, run.TotalSteps}
				}
				return llm.Response{Status: "completed", Text: `{"events":[{"title":"E1","pool":"hot","rowRefs":["R1"],"facts":["F1"]}],"omittedTopClusters":[]}`}, nil
			})
			svc := analyze.New(nil, fixedModels{resolved: llm.ResolvedModel{
				ModelID: "big", Protocol: llm.ProtocolCompletions,
				Info: llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 128000},
			}}, llmStub, ws, nil, nil)

			var afterRun execution.Run
			var reduceErr error
			done := make(chan struct{})
			_, err = engine.ClaimForeground(t.Context(), func() (execution.Run, error) {
				cfgRaw, _ := sqltype.EncodeJSON(model.RunConfig{})
				return execution.Run{ID: runID, OriginKind: model.RunOriginAPI, MaxParallel: 4, Config: cfgRaw}, nil
			}, func(ctx context.Context, _ execution.Run, flow *workflow.Flow) (workflow.Outcome, error) {
				ctx = auth.WithPrincipal(workflow.WithFlow(ctx, flow), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
				_, reduceErr = svc.Reduce(ctx, analyze.ReduceInput{Table: tablePath, Prompt: "Summarize"})
				afterRun, _ = wfStore.Run(ctx, runID)
				return workflow.Outcome{Status: "succeeded"}, reduceErr
			}, func(_ context.Context, _ execution.Run) error {
				close(done)
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			<-done
			if reduceErr != nil {
				t.Fatalf("Reduce failed: %v", reduceErr)
			}
			if seenBeforeConsolidate != [2]int64{0, 1} {
				t.Fatalf("expected 0/1 during single-batch consolidate, got %d/%d", seenBeforeConsolidate[0], seenBeforeConsolidate[1])
			}
			if afterRun.Stage != "analyze.reduce" || afterRun.CompletedSteps != 1 || afterRun.TotalSteps != 1 {
				t.Fatalf("expected final stage analyze.reduce 1/1, got stage=%q %d/%d", afterRun.Stage, afterRun.CompletedSteps, afterRun.TotalSteps)
			}
		})
	})

	t.Run("multi_batch_with_merge_and_failed_consolidate_reaches_total", func(t *testing.T) {
		t.Parallel()
		dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
			adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
			ws := workspace.New(store, nil)
			tablePath := "/collections/Test/V09ProgMerge"
			body := fmt.Sprintf(`{"path":%q,"fields":[{"name":"Topic","kind":"text","primary":true},{"name":"Body","kind":"text"}]}`, tablePath)
			if res, err := ws.CreateTable(adminCtx, jsontext.Value(body), ""); err != nil || res.Status != "committed" {
				t.Fatalf("CreateTable: %+v %v", res, err)
			}
			pad := strings.Repeat("engineering discussion details ", 45)
			rows := make([]map[string]any, 0, 16)
			for i := range 16 {
				rows = append(rows, map[string]any{"Topic": fmt.Sprintf("T%02d", i+1), "Body": pad})
			}
			mustInsertRows(t, adminCtx, ws, tablePath, rows)

			wfStore := workflowdb.New(h)
			if err := wfStore.Migrate(t.Context()); err != nil {
				t.Fatal(err)
			}
			engine, err := workflow.New(t.Context(), wfStore, 2, 4, func(error) {})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(engine.Close)

			runID := base.NewRunID()
			var mergeCount atomic.Int64
			var observedMergeTotal atomic.Int64
			var observedConsolidateCompleted atomic.Int64
			var observedConsolidateTotal atomic.Int64
			longFact := strings.Repeat("detailed fact ", 15)
			llmStub := funcLLM(func(ctx context.Context, req llm.Request) (llm.Response, error) {
				txt := req.Messages[0].Text()
				if strings.Contains(txt, "STAGE1_CANDIDATES:") {
					if run, rErr := wfStore.Run(ctx, runID); rErr == nil {
						observedConsolidateCompleted.Store(run.CompletedSteps)
						observedConsolidateTotal.Store(run.TotalSteps)
					}
					return llm.Response{}, llm.ErrOutputSchema.New("forced consolidate failure")
				}
				if strings.Contains(txt, "CANDIDATES_TO_MERGE:") {
					mergeCount.Add(1)
					if run, rErr := wfStore.Run(ctx, runID); rErr == nil {
						observedMergeTotal.Store(run.TotalSteps)
					}
					cands := extractHandles(txt, reCandidateHandle)
					raw, _ := json.Marshal(map[string]any{
						"candidates": []map[string]any{{
							"pool":          "hot",
							"title":         "Merged",
							"candidateRefs": cands[:min(2, len(cands))],
							"keyFacts":      []string{"Merged fact"},
						}},
					})
					return llm.Response{Status: "completed", Text: string(raw)}, nil
				}
				rHandles := extractHandles(txt, reRowHandle)
				outCands := make([]map[string]any, 0, 12)
				for i := range 12 {
					outCands = append(outCands, map[string]any{
						"pool":          "hot",
						"title":         fmt.Sprintf("Verbose %d %s", i, strings.Repeat("v", 90)),
						"rowRefs":       []string{rHandles[i%len(rHandles)]},
						"keyFacts":      []string{longFact, longFact, longFact, longFact, longFact},
						"currentStatus": strings.Repeat("status ", 20),
					})
				}
				raw, _ := json.Marshal(map[string]any{"candidates": outCands})
				return llm.Response{Status: "completed", Text: string(raw)}, nil
			})

			svc := analyze.New(nil, fixedModels{resolved: llm.ResolvedModel{
				ModelID: "ctx-32k", Protocol: llm.ProtocolCompletions,
				Info: llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 32000, MaxOutputTokens: 8192},
			}}, llmStub, ws, nil, nil)
			svc.SetChunkBudget(1500)

			var out analyze.ReduceOutput
			var afterRun execution.Run
			var reduceErr error
			done := make(chan struct{})
			_, err = engine.ClaimForeground(t.Context(), func() (execution.Run, error) {
				cfgRaw, _ := sqltype.EncodeJSON(model.RunConfig{})
				return execution.Run{ID: runID, OriginKind: model.RunOriginAPI, MaxParallel: 4, Config: cfgRaw}, nil
			}, func(ctx context.Context, _ execution.Run, flow *workflow.Flow) (workflow.Outcome, error) {
				ctx = auth.WithPrincipal(workflow.WithFlow(ctx, flow), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
				out, reduceErr = svc.Reduce(ctx, analyze.ReduceInput{Table: tablePath, Prompt: "Summarize"})
				afterRun, _ = wfStore.Run(ctx, runID)
				return workflow.Outcome{Status: "succeeded"}, reduceErr
			}, func(_ context.Context, _ execution.Run) error {
				close(done)
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			<-done
			if reduceErr != nil {
				t.Fatalf("Reduce failed: %v", reduceErr)
			}
			if out.Coverage.TreeLevels != 2 || mergeCount.Load() == 0 {
				t.Fatalf("expected merge to run, got treeLevels=%d mergeCount=%d", out.Coverage.TreeLevels, mergeCount.Load())
			}
			wantTotal := int64(out.Coverage.BatchCount) + mergeCount.Load() + 1
			if observedMergeTotal.Load() != wantTotal {
				t.Fatalf("expected total steps during merge == %d (batches=%d + merges=%d + consolidate=1), got %d", wantTotal, out.Coverage.BatchCount, mergeCount.Load(), observedMergeTotal.Load())
			}
			if observedConsolidateCompleted.Load() != wantTotal-1 || observedConsolidateTotal.Load() != wantTotal {
				t.Fatalf("expected consolidate to start at %d/%d, got %d/%d", wantTotal-1, wantTotal, observedConsolidateCompleted.Load(), observedConsolidateTotal.Load())
			}
			if afterRun.CompletedSteps != wantTotal || afterRun.TotalSteps != wantTotal {
				t.Fatalf("expected final progress %d/%d even after failed consolidate, got %d/%d", wantTotal, wantTotal, afterRun.CompletedSteps, afterRun.TotalSteps)
			}
		})
	})

	t.Run("all_stage1_batches_failed_empty_valid_input_reaches_total", func(t *testing.T) {
		t.Parallel()
		dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
			adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
			ws := workspace.New(store, nil)
			tablePath := "/collections/Test/V09ProgEmptyValid"
			body := fmt.Sprintf(`{"path":%q,"fields":[{"name":"Topic","kind":"text","primary":true},{"name":"Body","kind":"text"}]}`, tablePath)
			if res, err := ws.CreateTable(adminCtx, jsontext.Value(body), ""); err != nil || res.Status != "committed" {
				t.Fatalf("CreateTable: %+v %v", res, err)
			}
			pad := strings.Repeat("topic details ", 60)
			mustInsertRows(t, adminCtx, ws, tablePath, []map[string]any{
				{"Topic": "T1", "Body": pad},
				{"Topic": "T2", "Body": pad},
				{"Topic": "T3", "Body": pad},
				{"Topic": "T4", "Body": pad},
			})

			wfStore := workflowdb.New(h)
			if err := wfStore.Migrate(t.Context()); err != nil {
				t.Fatal(err)
			}
			engine, err := workflow.New(t.Context(), wfStore, 2, 4, func(error) {})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(engine.Close)

			runID := base.NewRunID()
			llmStub := funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
				return llm.Response{}, llm.ErrOutputSchema.New("forced stage1 failure")
			})
			svc := analyze.New(nil, fixedModels{resolved: llm.ResolvedModel{
				ModelID: "big", Protocol: llm.ProtocolCompletions,
				Info: llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 128000},
			}}, llmStub, ws, nil, nil)
			svc.SetChunkBudget(450)

			var out analyze.ReduceOutput
			var afterRun execution.Run
			var reduceErr error
			done := make(chan struct{})
			_, err = engine.ClaimForeground(t.Context(), func() (execution.Run, error) {
				cfgRaw, _ := sqltype.EncodeJSON(model.RunConfig{})
				return execution.Run{ID: runID, OriginKind: model.RunOriginAPI, MaxParallel: 4, Config: cfgRaw}, nil
			}, func(ctx context.Context, _ execution.Run, flow *workflow.Flow) (workflow.Outcome, error) {
				ctx = auth.WithPrincipal(workflow.WithFlow(ctx, flow), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
				out, reduceErr = svc.Reduce(ctx, analyze.ReduceInput{Table: tablePath, Prompt: "Summarize"})
				afterRun, _ = wfStore.Run(ctx, runID)
				return workflow.Outcome{Status: "succeeded"}, reduceErr
			}, func(_ context.Context, _ execution.Run) error {
				close(done)
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			<-done
			if reduceErr != nil {
				t.Fatalf("Reduce failed: %v", reduceErr)
			}
			if out.Coverage.BatchCount < 2 || out.Coverage.Consolidated {
				t.Fatalf("expected multi-batch empty valid input, got %+v", out.Coverage)
			}
			wantTotal := int64(out.Coverage.BatchCount) + 1
			if afterRun.CompletedSteps != wantTotal || afterRun.TotalSteps != wantTotal {
				t.Fatalf("expected final progress %d/%d on empty valid input, got %d/%d", wantTotal, wantTotal, afterRun.CompletedSteps, afterRun.TotalSteps)
			}
		})
	})
}

func TestAnalyzeReduceV09WaveA_ACA3_EvidenceRoundRobinFirstMidLast(t *testing.T) {
	t.Parallel()

	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		ws := workspace.New(store, nil)
		chID := base.NewChannelID()
		const sessID = "grp_ev"
		tablePath := "/collections/WeChat/V09/EvidenceRR"

		body := fmt.Sprintf(`{
			"path": %q,
			"fields": [
				{"name": "Topic", "kind": "text", "primary": true},
				{"name": "Date", "kind": "date", "config": {"withTime": false}},
				{"name": "ThreadRoot", "kind": "message"},
				{"name": "Evidence", "kind": "message", "config": {"multiple": true}},
				{"name": "message", "kind": "message"}
			]
		}`, tablePath)
		if res, err := ws.CreateTable(adminCtx, jsontext.Value(body), ""); err != nil || res.Status != "committed" {
			t.Fatalf("CreateTable: %+v %v", res, err)
		}

		rootURI := uri.FormatMessageURI(string(chID), sessID, "root_ignored")
		m1 := uri.FormatMessageURI(string(chID), sessID, "m1")
		e11 := uri.FormatMessageURI(string(chID), sessID, "e1_1")
		e12 := uri.FormatMessageURI(string(chID), sessID, "e1_2")
		m2 := uri.FormatMessageURI(string(chID), sessID, "m2")
		e21 := uri.FormatMessageURI(string(chID), sessID, "e2_1")
		m3 := uri.FormatMessageURI(string(chID), sessID, "m3")
		e31 := uri.FormatMessageURI(string(chID), sessID, "e3_1")
		m4 := uri.FormatMessageURI(string(chID), sessID, "m4")
		m5 := uri.FormatMessageURI(string(chID), sessID, "m5")

		mustInsertRows(t, adminCtx, ws, tablePath, []map[string]any{
			{"Topic": "Day1", "Date": "2026-12-01", "ThreadRoot": rootURI, "message": m1, "Evidence": []string{e11, e12}},
			{"Topic": "Day2", "Date": "2026-12-02", "ThreadRoot": rootURI, "message": m2, "Evidence": []string{e21}},
			{"Topic": "Day3", "Date": "2026-12-03", "ThreadRoot": rootURI, "message": m3, "Evidence": []string{e31}},
			{"Topic": "Day4", "Date": "2026-12-04", "ThreadRoot": rootURI, "message": m4},
			{"Topic": "Day5", "Date": "2026-12-05", "ThreadRoot": rootURI, "message": m5},
		})

		llmStub := funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
			raw, _ := json.Marshal(map[string]any{
				"events": []map[string]any{
					{"title": "Three Rows", "pool": "hot", "rowRefs": []string{"R1", "R2", "R3"}, "facts": []string{"3 rows"}},
					{"title": "Five Rows", "pool": "evolving", "rowRefs": []string{"R5", "R2", "R1", "R4", "R3"}, "facts": []string{"5 rows"}},
					{"title": "One Row", "pool": "low_freq_high_impact", "rowRefs": []string{"R1"}, "facts": []string{"1 row"}},
				},
				"omittedTopClusters": []map[string]any{},
			})
			return llm.Response{Status: "completed", Text: string(raw)}, nil
		})

		svc := analyze.New(nil, fixedModels{resolved: llm.ResolvedModel{
			ModelID: "big", Protocol: llm.ProtocolCompletions,
			Info: llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 128000},
		}}, llmStub, ws, nil, nil)

		out, err := svc.Reduce(adminCtx, analyze.ReduceInput{
			Table:        tablePath,
			Prompt:       "Summarize",
			GroupByField: "ThreadRoot",
		})
		if err != nil {
			t.Fatalf("Reduce failed: %v", err)
		}
		if len(out.Events) != 3 {
			t.Fatalf("expected 3 events, got %d", len(out.Events))
		}
		if !slices.Equal(out.Events[0].Evidence, []string{m1, m2, m3}) {
			t.Fatalf("3-row evidence = %v, want [%s %s %s]", out.Events[0].Evidence, m1, m2, m3)
		}
		if !slices.Equal(out.Events[1].Evidence, []string{m1, m3, m5}) {
			t.Fatalf("5-row first/mid/last evidence = %v, want [%s %s %s]", out.Events[1].Evidence, m1, m3, m5)
		}
		if !slices.Equal(out.Events[2].Evidence, []string{m1, e11, e12}) {
			t.Fatalf("1-row evidence = %v, want [%s %s %s]", out.Events[2].Evidence, m1, e11, e12)
		}
		for _, ev := range out.Events {
			if slices.Contains(ev.Evidence, rootURI) {
				t.Fatalf("evidence must not include groupByField ThreadRoot URI: %v", ev.Evidence)
			}
		}
	})
}

func TestAnalyzeReduceV09WaveA_ACA3_CandidatesCondensedVsDropped(t *testing.T) {
	t.Parallel()

	t.Run("merge_10_to_3_sets_candidatesCondensed_7_and_complete_true", func(t *testing.T) {
		t.Parallel()
		dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
			ws := workspace.New(store, nil)
			tablePath := "/collections/Test/V09MergeCondense"
			body := fmt.Sprintf(`{"path":%q,"fields":[{"name":"Topic","kind":"text","primary":true},{"name":"Body","kind":"text"}]}`, tablePath)
			if res, err := ws.CreateTable(adminCtx, jsontext.Value(body), ""); err != nil || res.Status != "committed" {
				t.Fatalf("CreateTable: %+v %v", res, err)
			}
			pad := strings.Repeat("topic details for condensation test ", 55)
			rows := make([]map[string]any, 0, 10)
			for i := range 10 {
				rows = append(rows, map[string]any{"Topic": fmt.Sprintf("Topic %02d", i+1), "Body": pad})
			}
			mustInsertRows(t, adminCtx, ws, tablePath, rows)

			longFact := strings.Repeat("detailed measurement fact ", 8)
			longCounter := strings.Repeat("counter evidence technical benchmark detail ", 105)
			var mergeGroups atomic.Int32
			var mergeInputTotal atomic.Int32
			var mergeKeptTotal atomic.Int32
			llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
				txt := req.Messages[0].Text()
				if strings.Contains(txt, "STAGE1_CANDIDATES:") {
					cands := extractHandles(txt, reCandidateHandle)
					raw, _ := json.Marshal(map[string]any{
						"events": []map[string]any{{
							"title":         "Final Event",
							"pool":          "hot",
							"candidateRefs": cands[:min(1, len(cands))],
							"facts":         []string{"Consolidated"},
						}},
						"omittedTopClusters": []map[string]any{},
					})
					return llm.Response{Status: "completed", Text: string(raw)}, nil
				}
				if strings.Contains(txt, "CANDIDATES_TO_MERGE:") {
					mergeGroups.Add(1)
					cands := extractHandles(txt, reCandidateHandle)
					mergeInputTotal.Add(int32(len(cands)))
					keep := 1
					mergeKeptTotal.Add(int32(keep))
					outCands := make([]map[string]any, 0, keep)
					for i := range keep {
						outCands = append(outCands, map[string]any{
							"pool":          "hot",
							"title":         fmt.Sprintf("Kept %s", cands[i]),
							"candidateRefs": []string{cands[i]},
							"keyFacts":      []string{"Kept fact"},
						})
					}
					raw, _ := json.Marshal(map[string]any{"candidates": outCands})
					return llm.Response{Status: "completed", Text: string(raw)}, nil
				}
				rHandles := extractHandles(txt, reRowHandle)
				outCands := make([]map[string]any, 0, len(rHandles))
				for _, rh := range rHandles {
					outCands = append(outCands, map[string]any{
						"pool":            "hot",
						"title":           fmt.Sprintf("Cand %s %s", rh, strings.Repeat("x", 100)),
						"rowRefs":         []string{rh},
						"keyFacts":        []string{longFact, longFact, longFact, longFact, longFact},
						"counterEvidence": longCounter,
						"currentStatus":   strings.Repeat("open ", 25),
					})
				}
				raw, _ := json.Marshal(map[string]any{"candidates": outCands})
				return llm.Response{Status: "completed", Text: string(raw)}, nil
			})

			svc := analyze.New(nil, fixedModels{resolved: llm.ResolvedModel{
				ModelID: "ctx-32k", Protocol: llm.ProtocolCompletions,
				Info: llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 32000, MaxOutputTokens: 28000},
			}}, llmStub, ws, nil, nil)
			svc.SetChunkBudget(1200)

			out, err := svc.Reduce(adminCtx, analyze.ReduceInput{
				Table:  tablePath,
				Prompt: "Synthesize",
			})
			if err != nil {
				t.Fatalf("Reduce failed: %v", err)
			}
			if out.Coverage.TreeLevels != 2 || mergeInputTotal.Load() != 10 || mergeKeptTotal.Load() != 3 {
				t.Fatalf("expected treeLevels=2 with 10 merge inputs -> 3 kept (groups=%d), got in=%d kept=%d cov=%+v", mergeGroups.Load(), mergeInputTotal.Load(), mergeKeptTotal.Load(), out.Coverage)
			}
			if out.Coverage.CandidatesCondensed != 7 {
				t.Fatalf("expected candidatesCondensed == 7, got %+v", out.Coverage)
			}
			if out.Coverage.CandidatesDropped != 0 || !out.Coverage.Complete {
				t.Fatalf("expected candidatesDropped == 0 and complete == true, got %+v", out.Coverage)
			}
		})
	})

	t.Run("merge_returning_15_truncated_to_12_sets_candidatesDropped_3_and_complete_false", func(t *testing.T) {
		t.Parallel()
		dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
			ws := workspace.New(store, nil)
			tablePath := "/collections/Test/V09MergeTruncate"
			body := fmt.Sprintf(`{"path":%q,"fields":[{"name":"Topic","kind":"text","primary":true},{"name":"Body","kind":"text"}]}`, tablePath)
			if res, err := ws.CreateTable(adminCtx, jsontext.Value(body), ""); err != nil || res.Status != "committed" {
				t.Fatalf("CreateTable: %+v %v", res, err)
			}
			pad := strings.Repeat("topic details for merge truncation test ", 55)
			rows := make([]map[string]any, 0, 20)
			for i := range 20 {
				rows = append(rows, map[string]any{"Topic": fmt.Sprintf("Topic %02d", i+1), "Body": pad})
			}
			mustInsertRows(t, adminCtx, ws, tablePath, rows)

			longFact := strings.Repeat("detailed measurement fact ", 8)
			longCounter := strings.Repeat("counter evidence technical benchmark detail ", 120)
			var didOverflow atomic.Bool
			llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
				txt := req.Messages[0].Text()
				if strings.Contains(txt, "STAGE1_CANDIDATES:") {
					cands := extractHandles(txt, reCandidateHandle)
					raw, _ := json.Marshal(map[string]any{
						"events": []map[string]any{{
							"title":         "Final Event",
							"pool":          "hot",
							"candidateRefs": cands[:min(1, len(cands))],
							"facts":         []string{"Consolidated"},
						}},
						"omittedTopClusters": []map[string]any{},
					})
					return llm.Response{Status: "completed", Text: string(raw)}, nil
				}
				if strings.Contains(txt, "CANDIDATES_TO_MERGE:") {
					cands := extractHandles(txt, reCandidateHandle)
					if !didOverflow.Swap(true) {
						outCands := make([]map[string]any, 0, 15)
						for i := range 15 {
							outCands = append(outCands, map[string]any{
								"pool":          "hot",
								"title":         fmt.Sprintf("Overflow %d", i+1),
								"candidateRefs": []string{cands[i%len(cands)]},
								"keyFacts":      []string{"Fact"},
							})
						}
						raw, _ := json.Marshal(map[string]any{"candidates": outCands})
						return llm.Response{Status: "completed", Text: string(raw)}, nil
					}
					raw, _ := json.Marshal(map[string]any{
						"candidates": []map[string]any{{
							"pool":          "hot",
							"title":         "Merged Other Group",
							"candidateRefs": cands,
							"keyFacts":      []string{"All merged"},
						}},
					})
					return llm.Response{Status: "completed", Text: string(raw)}, nil
				}
				rHandles := extractHandles(txt, reRowHandle)
				outCands := make([]map[string]any, 0, len(rHandles))
				for _, rh := range rHandles {
					outCands = append(outCands, map[string]any{
						"pool":            "hot",
						"title":           fmt.Sprintf("Cand %s %s", rh, strings.Repeat("x", 100)),
						"rowRefs":         []string{rh},
						"keyFacts":        []string{longFact, longFact, longFact, longFact, longFact},
						"counterEvidence": longCounter,
						"currentStatus":   strings.Repeat("open ", 25),
					})
				}
				raw, _ := json.Marshal(map[string]any{"candidates": outCands})
				return llm.Response{Status: "completed", Text: string(raw)}, nil
			})

			svc := analyze.New(nil, fixedModels{resolved: llm.ResolvedModel{
				ModelID: "ctx-32k", Protocol: llm.ProtocolCompletions,
				Info: llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 32000, MaxOutputTokens: 28000},
			}}, llmStub, ws, nil, nil)
			svc.SetChunkBudget(1200)

			out, err := svc.Reduce(adminCtx, analyze.ReduceInput{
				Table:  tablePath,
				Prompt: "Synthesize",
			})
			if err != nil {
				t.Fatalf("Reduce failed: %v", err)
			}
			if !didOverflow.Load() {
				t.Fatalf("expected merge overflow branch to execute")
			}
			if out.Coverage.CandidatesDropped != 3 || out.Coverage.Complete {
				t.Fatalf("expected candidatesDropped == 3 and complete == false, got %+v", out.Coverage)
			}
		})
	})
}
