package analyze_test

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"math/rand/v2"
	"regexp"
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
	"github.com/vibeidle/morning/pkg/errors"
)

type fixedModels struct {
	resolved llm.ResolvedModel
}

func (m fixedModels) SelectModel(_ context.Context, _ string, _ llm.Requirements) (llm.ResolvedModel, error) {
	return m.resolved, nil
}

var (
	reRowHandle       = regexp.MustCompile(`\bR(\d+)\b`)
	reCandidateHandle = regexp.MustCompile(`\bK(\d+)\b`)
)

func extractHandles(text string, re *regexp.Regexp) []string {
	matches := re.FindAllString(text, -1)
	seen := make(map[string]bool, len(matches))
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		if !seen[m] {
			seen[m] = true
			out = append(out, m)
		}
	}
	return out
}

func mustInsertRows(t *testing.T, ctx context.Context, ws *workspace.Service, tablePath string, rows []map[string]any) {
	t.Helper()
	targetJSON, _ := json.Marshal(tablePath)
	for chunk := range slices.Chunk(rows, 50) {
		payload, err := json.Marshal(map[string]any{"rows": chunk})
		if err != nil {
			t.Fatalf("marshal rows: %v", err)
		}
		res, err := ws.Insert(ctx, targetJSON, payload, "")
		if err != nil || res.Status != "committed" {
			t.Fatalf("Insert failed: res=%+v err=%v", res, err)
		}
	}
}

func TestAnalyzeReduceV08_ACB1_FullReadDeterminismUnionFindAndEmptyBatch(t *testing.T) {
	t.Parallel()

	t.Run("150_rows_30_clusters_deterministic_and_max_weight", func(t *testing.T) {
		t.Parallel()
		dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
			ws := workspace.New(store, nil)
			chID := base.NewChannelID()
			const sessID = "grp_b1"

			createTable := func(path string) {
				body := fmt.Sprintf(`{
					"path": %q,
					"fields": [
						{"name": "Topic", "kind": "text", "primary": true},
						{"name": "Highlights", "kind": "text"},
						{"name": "Date", "kind": "date", "config": {"withTime": false}},
						{"name": "ThreadRoot", "kind": "message"},
						{"name": "ThreadMessages", "kind": "number", "config": {"format": "integer"}},
						{"name": "message", "kind": "message"}
					]
				}`, path)
				if res, err := ws.CreateTable(adminCtx, jsontext.Value(body), ""); err != nil || res.Status != "committed" {
					t.Fatalf("CreateTable %s: %+v %v", path, res, err)
				}
			}

			baseRows := make([]map[string]any, 0, 150)
			padding := strings.Repeat("detailed engineering benchmark discussion regarding latency throughput and rollout milestones ", 14)
			for c := range 30 {
				rootURI := uri.FormatMessageURI(string(chID), sessID, fmt.Sprintf("root_%02d", c+1))
				baseWeight := (c + 1) * 10
				for j := range 5 {
					msgURI := uri.FormatMessageURI(string(chID), sessID, fmt.Sprintf("m_%02d_%02d", c+1, j+1))

					w := baseWeight + j
					day := fmt.Sprintf("2026-12-%02d", 1+(c+j)%25)
					baseRows = append(baseRows, map[string]any{
						"Topic":          fmt.Sprintf("Cluster %02d Item %02d", c+1, j+1),
						"Highlights":     fmt.Sprintf("Cluster %02d row %d findings: %s", c+1, j+1, padding),
						"Date":           day,
						"ThreadRoot":     rootURI,
						"ThreadMessages": w,
						"message":        msgURI,
					})
				}
			}

			tableA := "/collections/Test/ReduceB1_A"
			tableB := "/collections/Test/ReduceB1_B"
			createTable(tableA)
			createTable(tableB)
			mustInsertRows(t, adminCtx, ws, tableA, baseRows)

			shuffled := slices.Clone(baseRows)
			rng := rand.New(rand.NewPCG(42, 99))
			rng.Shuffle(len(shuffled), func(i, j int) { shuffled[i], shuffled[j] = shuffled[j], shuffled[i] })
			mustInsertRows(t, adminCtx, ws, tableB, shuffled)

			runReduce := func(tablePath string) (analyze.ReduceOutput, []string, string) {
				var mu sync.Mutex
				var stage1Prompts []string
				var consolidatePrompt string
				llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
					userText := req.Messages[0].Text()
					if strings.Contains(userText, "morning://") {
						t.Errorf("LLM prompt leaked morning:// URI: %s", userText[:min(400, len(userText))])
					}
					if strings.Contains(req.Instructions, "consolidat") || strings.Contains(userText, "TOP_CLUSTERS_TO_AUDIT") {
						mu.Lock()
						consolidatePrompt = userText
						mu.Unlock()
						cands := extractHandles(userText, reCandidateHandle)
						rows := extractHandles(userText, reRowHandle)
						events := make([]map[string]any, 0, 5)
						for i := range min(5, len(cands)) {
							ev := map[string]any{
								"title":         fmt.Sprintf("Consolidated Event %d", i+1),
								"category":      "Engineering",
								"pool":          "hot",
								"dateRange":     "2026-12-01..2026-12-25",
								"candidateRefs": []string{cands[i]},
								"facts":         []string{"Concrete benchmark metric verified."},
								"currentStatus": "Ongoing rollout.",
							}
							if len(cands) == 0 && i < len(rows) {
								ev["rowRefs"] = []string{rows[i]}
							}
							events = append(events, ev)
						}
						raw, _ := json.Marshal(map[string]any{
							"events":             events,
							"omittedTopClusters": []map[string]any{},
						})
						return llm.Response{
							Status: "completed",
							Text:   string(raw),
							Usage:  &llm.Usage{Input: 100, Output: 50, Total: 150},
						}, nil
					}
					mu.Lock()
					stage1Prompts = append(stage1Prompts, userText)
					mu.Unlock()
					rowRefs := extractHandles(userText, reRowHandle)
					cands := make([]map[string]any, 0, min(6, len(rowRefs)))
					for i := range min(6, len(rowRefs)) {
						cands = append(cands, map[string]any{
							"pool":          "hot",
							"title":         fmt.Sprintf("Candidate %s", rowRefs[i]),
							"rowRefs":       []string{rowRefs[i]},
							"dateRange":     "2026-12-01",
							"keyFacts":      []string{"Key fact for " + rowRefs[i]},
							"currentStatus": "Active",
						})
					}
					raw, _ := json.Marshal(map[string]any{"candidates": cands})
					return llm.Response{
						Status: "completed",
						Text:   string(raw),
						Usage:  &llm.Usage{Input: 50, Output: 25, Total: 75},
					}, nil
				})

				svc := analyze.New(nil, fixedModels{resolved: llm.ResolvedModel{
					ModelID:  "big-model",
					Protocol: llm.ProtocolCompletions,
					Info:     llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 128000, MaxOutputTokens: 16384},
				}}, llmStub, ws, nil, nil)
				svc.SetChunkBudget(6000)

				collector := model.NewRunCollector()
				ctx := model.WithRunCollector(adminCtx, collector)
				out, err := svc.Reduce(ctx, analyze.ReduceInput{
					Table:           tablePath,
					Prompt:          "Synthesize key engineering discussions",
					GroupByField:    "ThreadRoot",
					WeightField:     "ThreadMessages",
					MaxEvents:       10,
					TopClusterAudit: new(10),
				})
				if err != nil {
					t.Fatalf("Reduce(%s) failed: %v", tablePath, err)
				}
				if collector.Usage() == nil || collector.Usage().Total == 0 {
					t.Fatalf("expected RunCollector to accumulate token usage")
				}
				return out, stage1Prompts, consolidatePrompt
			}

			outA, _, auditA := runReduce(tableA)
			outB, _, auditB := runReduce(tableB)
			if outB.Coverage.RowsRead != 150 {
				t.Fatalf("expected shuffled table B rowsRead=150, got %+v", outB.Coverage)
			}

			if outA.Coverage.TotalRows != 150 || outA.Coverage.RowsRead != 150 {
				t.Fatalf("expected 150/150 rows read, got %+v", outA.Coverage)
			}
			if outA.Coverage.BatchCount < 3 {
				t.Fatalf("expected >= 3 Stage 1 batches, got %d", outA.Coverage.BatchCount)
			}
			if !outA.Coverage.Complete || !outA.Coverage.Consolidated {
				t.Fatalf("expected complete=true consolidated=true, got %+v", outA.Coverage)
			}
			if outA.Coverage.TotalClusters != 30 || outA.Coverage.TopClustersAudited != 10 {
				t.Fatalf("unexpected cluster counts: %+v", outA.Coverage)
			}
			if outA.Coverage.TopClustersCovered+outA.Coverage.TopClustersOmitted != outA.Coverage.TopClustersAudited {
				t.Fatalf("audit invariant broken: %+v", outA.Coverage)
			}

			extractAuditSection := func(p string) string {
				_, after, ok := strings.Cut(p, "TOP_CLUSTERS_TO_AUDIT")
				if !ok {
					return ""
				}
				return after
			}
			if extractAuditSection(auditA) == "" || extractAuditSection(auditA) != extractAuditSection(auditB) {
				t.Fatalf("topAuditList order drifted across shuffled insertions:\nA:\n%s\nB:\n%s", extractAuditSection(auditA), extractAuditSection(auditB))
			}

			maxPeak := 0
			for _, ev := range outA.Events {
				if ev.PeakWindowWeight > maxPeak {
					maxPeak = ev.PeakWindowWeight
				}
			}
			for _, om := range outA.OmittedTopClusters {
				if om.PeakWindowWeight > maxPeak {
					maxPeak = om.PeakWindowWeight
				}
			}
			if maxPeak != 304 {
				t.Fatalf("expected top cluster PeakWindowWeight == 304 (MAX), got %d", maxPeak)
			}
		})
	})

	t.Run("cross_window_union_find_merges_clusters", func(t *testing.T) {
		t.Parallel()
		dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
			ws := workspace.New(store, nil)
			chID := base.NewChannelID()
			const sessID = "grp_uf"
			tablePath := "/collections/Test/ReduceUF"
			body := fmt.Sprintf(`{
				"path": %q,
				"fields": [
					{"name": "Topic", "kind": "text", "primary": true},
					{"name": "Date", "kind": "date", "config": {"withTime": false}},
					{"name": "ThreadRoot", "kind": "message"},
					{"name": "ThreadMessages", "kind": "number", "config": {"format": "integer"}},
					{"name": "Evidence", "kind": "message", "config": {"multiple": true}},
					{"name": "message", "kind": "message"}
				]
			}`, tablePath)
			if res, err := ws.CreateTable(adminCtx, jsontext.Value(body), ""); err != nil || res.Status != "committed" {
				t.Fatalf("CreateTable: %+v %v", res, err)
			}

			uriR := uri.FormatMessageURI(string(chID), sessID, "msg_R")
			uriP := uri.FormatMessageURI(string(chID), sessID, "msg_P")
			uriQ := uri.FormatMessageURI(string(chID), sessID, "msg_Q")
			uriS := uri.FormatMessageURI(string(chID), sessID, "msg_S")
			uriE := uri.FormatMessageURI(string(chID), sessID, "msg_E")
			mustInsertRows(t, adminCtx, ws, tablePath, []map[string]any{

				{"Topic": "Win1 Thread", "Date": "2026-12-01", "ThreadRoot": uriR, "ThreadMessages": 20, "Evidence": []string{uriE}, "message": uriP},

				{"Topic": "Win2 Followup", "Date": "2026-12-03", "ThreadRoot": uriP, "ThreadMessages": 15, "message": uriQ},

				{"Topic": "Win3 Followup", "Date": "2026-12-04", "ThreadRoot": uriE, "ThreadMessages": 12, "message": uriS},
			})

			llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
				rowRefs := extractHandles(req.Messages[0].Text(), reRowHandle)
				raw, _ := json.Marshal(map[string]any{
					"events": []map[string]any{{
						"title":   "Merged Cross-Window Event",
						"pool":    "evolving",
						"rowRefs": rowRefs,
						"facts":   []string{"All three windows merged."},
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
				Table:        tablePath,
				Prompt:       "Summarize",
				GroupByField: "ThreadRoot",
				WeightField:  "ThreadMessages",
			})
			if err != nil {
				t.Fatalf("Reduce failed: %v", err)
			}
			if out.Coverage.TotalClusters != 1 {
				t.Fatalf("expected union-find to merge into 1 cluster, got %d", out.Coverage.TotalClusters)
			}
			if len(out.Events) != 1 || len(out.Events[0].ClusterKeys) != 1 || out.Events[0].ClusterKeys[0] != uriR {
				t.Fatalf("expected merged clusterKey == %s (earliest date), got %+v", uriR, out.Events)
			}
			if out.Events[0].PeakWindowWeight != 20 {
				t.Fatalf("expected PeakWindowWeight == 20, got %d", out.Events[0].PeakWindowWeight)
			}
		})
	})

	t.Run("empty_batch_retries_once_and_marks_incomplete", func(t *testing.T) {
		t.Parallel()
		dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
			ws := workspace.New(store, nil)
			chID := base.NewChannelID()
			tablePath := "/collections/Test/ReduceEmptyBatch"
			body := fmt.Sprintf(`{
				"path": %q,
				"fields": [
					{"name": "Topic", "kind": "text", "primary": true},
					{"name": "Body", "kind": "text"},
					{"name": "message", "kind": "message"}
				]
			}`, tablePath)
			if res, err := ws.CreateTable(adminCtx, jsontext.Value(body), ""); err != nil || res.Status != "committed" {
				t.Fatalf("CreateTable: %+v %v", res, err)
			}
			pad := strings.Repeat("alpha beta gamma delta epsilon ", 60)
			rows := make([]map[string]any, 0, 20)
			for i := range 20 {
				rows = append(rows, map[string]any{
					"Topic":   fmt.Sprintf("Item %02d", i+1),
					"Body":    pad,
					"message": uri.FormatMessageURI(string(chID), "s1", fmt.Sprintf("m%02d", i+1)),
				})
			}
			mustInsertRows(t, adminCtx, ws, tablePath, rows)

			var emptyBatchCalls atomic.Int32
			llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
				txt := req.Messages[0].Text()
				if strings.Contains(txt, "TOP_CLUSTERS_TO_AUDIT") || strings.Contains(req.Instructions, "consolidat") {
					cands := extractHandles(txt, reCandidateHandle)
					raw, _ := json.Marshal(map[string]any{
						"events": []map[string]any{{
							"title":         "Event",
							"pool":          "hot",
							"candidateRefs": cands[:min(1, len(cands))],
							"facts":         []string{"Fact"},
						}},
						"omittedTopClusters": []map[string]any{},
					})
					return llm.Response{Status: "completed", Text: string(raw)}, nil
				}

				if strings.Contains(txt, "R1 ") || strings.Contains(txt, "[R1]") || strings.Contains(txt, "R1:") {
					emptyBatchCalls.Add(1)
					return llm.Response{Status: "completed", Text: `{"candidates":[]}`}, nil
				}
				rowRefs := extractHandles(txt, reRowHandle)
				raw, _ := json.Marshal(map[string]any{
					"candidates": []map[string]any{{
						"pool":     "hot",
						"title":    "Valid Candidate",
						"rowRefs":  rowRefs[:min(1, len(rowRefs))],
						"keyFacts": []string{"Fact"},
					}},
				})
				return llm.Response{Status: "completed", Text: string(raw)}, nil
			})

			svc := analyze.New(nil, fixedModels{resolved: llm.ResolvedModel{
				ModelID: "big", Protocol: llm.ProtocolCompletions,
				Info: llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 128000},
			}}, llmStub, ws, nil, nil)
			svc.SetChunkBudget(2500)

			out, err := svc.Reduce(adminCtx, analyze.ReduceInput{
				Table:  tablePath,
				Prompt: "Summarize",
			})
			if err != nil {
				t.Fatalf("Reduce failed: %v", err)
			}
			if emptyBatchCalls.Load() != 2 {
				t.Fatalf("expected empty batch to be retried exactly once (2 calls), got %d", emptyBatchCalls.Load())
			}
			if out.Coverage.EmptyBatches != 1 || out.Coverage.Complete {
				t.Fatalf("expected emptyBatches=1 complete=false, got %+v", out.Coverage)
			}
		})
	})
}

func TestAnalyzeReduceV08_ACB2_ShortHandlesAntiHallucinationAndCoverageAudit(t *testing.T) {
	t.Parallel()
	dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		ws := workspace.New(store, nil)
		chID := base.NewChannelID()
		const sessID = "grp_b2"
		tablePath := "/collections/Test/ReduceB2"
		body := fmt.Sprintf(`{
			"path": %q,
			"fields": [
				{"name": "Topic", "kind": "text", "primary": true},
				{"name": "ThreadRoot", "kind": "message"},
				{"name": "ThreadMessages", "kind": "number", "config": {"format": "integer"}},
				{"name": "Evidence", "kind": "message", "config": {"multiple": true}},
				{"name": "message", "kind": "message"}
			]
		}`, tablePath)
		if res, err := ws.CreateTable(adminCtx, jsontext.Value(body), ""); err != nil || res.Status != "committed" {
			t.Fatalf("CreateTable: %+v %v", res, err)
		}

		rootURIs := make([]string, 4)
		anchorURIs := make([]string, 4)
		extraURIs := make([]string, 4)
		rows := make([]map[string]any, 0, 4)
		for i := range 4 {
			rootURIs[i] = uri.FormatMessageURI(string(chID), sessID, fmt.Sprintf("deleted_root_%d", i+1))
			anchorURIs[i] = uri.FormatMessageURI(string(chID), sessID, fmt.Sprintf("anchor_%d", i+1))
			extraURIs[i] = uri.FormatMessageURI(string(chID), sessID, fmt.Sprintf("extra_%d", i+1))
			rows = append(rows, map[string]any{
				"Topic":          fmt.Sprintf("Topic %d", i+1),
				"ThreadRoot":     rootURIs[i],
				"ThreadMessages": (4 - i) * 10,
				"Evidence":       []string{extraURIs[i]},
				"message":        anchorURIs[i],
			})
		}
		mustInsertRows(t, adminCtx, ws, tablePath, rows)

		llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
			txt := req.Messages[0].Text()
			if strings.Contains(txt, "morning://") {
				t.Errorf("input prompt must not expose morning:// URIs")
			}
			raw, _ := json.Marshal(map[string]any{
				"events": []map[string]any{{
					"title":   "Only Cluster 1",
					"pool":    "hot",
					"rowRefs": []string{"R1", "R9999"},
					"facts":   []string{"Verified fact"},
				}},
				"omittedTopClusters": []map[string]any{{
					"clusterRef": "C2",
					"reason":     "lower_priority_duplicate",
				}},
			})
			return llm.Response{Status: "completed", Text: string(raw)}, nil
		})

		svc := analyze.New(nil, fixedModels{resolved: llm.ResolvedModel{
			ModelID: "big", Protocol: llm.ProtocolCompletions,
			Info: llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 128000},
		}}, llmStub, ws, nil, nil)

		out, err := svc.Reduce(adminCtx, analyze.ReduceInput{
			Table:           tablePath,
			Prompt:          "Synthesize",
			GroupByField:    "ThreadRoot",
			WeightField:     "ThreadMessages",
			TopClusterAudit: new(4),
		})
		if err != nil {
			t.Fatalf("Reduce failed: %v", err)
		}

		encoded, err := json.Marshal(out)
		if err != nil {
			t.Fatalf("marshal output: %v", err)
		}
		trimmed := strings.TrimSpace(string(encoded))
		if !strings.HasPrefix(trimmed, `{"coverage":`) {
			t.Fatalf("expected coverage to be FIRST JSON field, got prefix: %s", trimmed[:min(80, len(trimmed))])
		}

		if len(out.Events) != 1 {
			t.Fatalf("expected 1 event, got %d", len(out.Events))
		}
		ev := out.Events[0]
		if ev.RowCount != 1 {
			t.Fatalf("expected unknown R9999 dropped leaving rowCount=1, got %d", ev.RowCount)
		}
		if len(ev.ClusterKeys) != 1 || ev.ClusterKeys[0] != rootURIs[0] {
			t.Fatalf("expected host-derived clusterKeys=[%s], got %v", rootURIs[0], ev.ClusterKeys)
		}
		for _, evURI := range ev.Evidence {
			if slices.Contains(rootURIs, evURI) {
				t.Fatalf("evidence must NEVER pull groupByField URI %s", evURI)
			}
		}
		if !slices.Contains(ev.Evidence, anchorURIs[0]) || !slices.Contains(ev.Evidence, extraURIs[0]) {
			t.Fatalf("expected evidence from cited row anchor + extra message[], got %v", ev.Evidence)
		}

		if out.Coverage.TopClustersAudited != 4 || out.Coverage.TopClustersCovered != 1 || out.Coverage.TopClustersOmitted != 3 {
			t.Fatalf("expected audited=4 covered=1 omitted=3, got %+v", out.Coverage)
		}
		if out.Coverage.RowsCited != 1 {
			t.Fatalf("expected rowsCited=1, got %d", out.Coverage.RowsCited)
		}
		reasonByKey := map[string]string{}
		for _, om := range out.OmittedTopClusters {
			reasonByKey[om.ClusterKey] = om.Reason
			if om.AnchorURI == om.ClusterKey {
				t.Fatalf("omitted cluster anchorURI must not be groupByField root URI: %+v", om)
			}
		}
		if reasonByKey[rootURIs[1]] != "lower_priority_duplicate" {
			t.Fatalf("expected model reason preserved for C2, got %q", reasonByKey[rootURIs[1]])
		}
		if reasonByKey[rootURIs[2]] != "not_selected_within_event_budget" || reasonByKey[rootURIs[3]] != "not_selected_within_event_budget" {
			t.Fatalf("expected host auto-backfill reason for C3/C4, got %+v", reasonByKey)
		}
	})
}

func TestAnalyzeReduceV08_ACB3_AdmissionFastPathMergePruneBisectTruncateLimitAndFallback(t *testing.T) {
	t.Parallel()

	t.Run("16k_model_rejected_with_zero_llm_calls", func(t *testing.T) {
		t.Parallel()
		dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
			ws := workspace.New(store, nil)
			var calls atomic.Int32
			svc := analyze.New(nil, fixedModels{resolved: llm.ResolvedModel{
				ModelID: "small-16k", Protocol: llm.ProtocolCompletions,
				Info: llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 16384},
			}}, funcLLM(func(context.Context, llm.Request) (llm.Response, error) {
				calls.Add(1)
				return llm.Response{}, nil
			}), ws, nil, nil)

			_, err := svc.Reduce(adminCtx, analyze.ReduceInput{
				Table:  "/collections/Test/Any",
				Prompt: "Summarize",
			})
			if !errors.Is(err, errors.ErrInvalidArgument) {
				t.Fatalf("expected ErrInvalidArgument for 16k model, got %v", err)
			}
			if calls.Load() != 0 {
				t.Fatalf("expected 0 LLM calls, got %d", calls.Load())
			}
		})
	})

	t.Run("small_table_fast_path_single_llm_call_and_output_limit_cap", func(t *testing.T) {
		t.Parallel()
		dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
			ws := workspace.New(store, nil)
			tablePath := "/collections/Test/ReduceFastPath"
			body := fmt.Sprintf(`{"path":%q,"fields":[{"name":"Topic","kind":"text","primary":true}]}`, tablePath)
			if res, err := ws.CreateTable(adminCtx, jsontext.Value(body), ""); err != nil || res.Status != "committed" {
				t.Fatalf("CreateTable: %+v %v", res, err)
			}
			mustInsertRows(t, adminCtx, ws, tablePath, []map[string]any{
				{"Topic": "Small 1"}, {"Topic": "Small 2"}, {"Topic": "Small 3"},
			})

			var calls atomic.Int32
			svc := analyze.New(nil, fixedModels{resolved: llm.ResolvedModel{
				ModelID: "med", Protocol: llm.ProtocolCompletions,

				Info: llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 64000, MaxOutputTokens: 8192},
			}}, funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
				calls.Add(1)
				raw, _ := json.Marshal(map[string]any{
					"events": []map[string]any{{
						"title":   "All Small",
						"pool":    "hot",
						"rowRefs": []string{"R1", "R2", "R3"},
						"facts":   []string{"Three small items"},
					}},
					"omittedTopClusters": []map[string]any{},
				})
				return llm.Response{Status: "completed", Text: string(raw)}, nil
			}), ws, nil, nil)

			out, err := svc.Reduce(adminCtx, analyze.ReduceInput{
				Table:     tablePath,
				Prompt:    "Summarize",
				MaxEvents: 30,
			})
			if err != nil {
				t.Fatalf("Reduce failed: %v", err)
			}
			if calls.Load() != 1 {
				t.Fatalf("expected 1 LLM call on <=1 batch fast path, got %d", calls.Load())
			}
			if out.Coverage.EffectiveMaxEvents != 9 {
				t.Fatalf("expected effectiveMaxEvents=9 from OutputLimit=8192, got %d", out.Coverage.EffectiveMaxEvents)
			}
			if out.Coverage.TreeLevels != 1 || !out.Coverage.Complete {
				t.Fatalf("unexpected coverage: %+v", out.Coverage)
			}
		})
	})

	t.Run("stage2_merge_level2_and_deterministic_pool_pruning", func(t *testing.T) {
		t.Parallel()
		dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
			ws := workspace.New(store, nil)
			tablePath := "/collections/Test/ReduceMergePrune"
			body := fmt.Sprintf(`{"path":%q,"fields":[{"name":"Topic","kind":"text","primary":true},{"name":"Body","kind":"text"}]}`, tablePath)
			if res, err := ws.CreateTable(adminCtx, jsontext.Value(body), ""); err != nil || res.Status != "committed" {
				t.Fatalf("CreateTable: %+v %v", res, err)
			}
			pad := strings.Repeat("architecture detail discussion metrics ", 45)
			rows := make([]map[string]any, 0, 24)
			for i := range 24 {
				rows = append(rows, map[string]any{"Topic": fmt.Sprintf("T%02d", i+1), "Body": pad})
			}
			mustInsertRows(t, adminCtx, ws, tablePath, rows)

			pools := []string{"hot", "disagreement", "low_freq_high_impact", "evolving"}
			longFact := strings.Repeat("detailed engineering measurement fact ", 5)
			var mergeCalls atomic.Int32
			llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
				txt := req.Messages[0].Text()
				if strings.Contains(txt, "STAGE1_CANDIDATES:") || strings.Contains(txt, "ALL_TABLE_ROWS:") {
					cands := extractHandles(txt, reCandidateHandle)
					raw, _ := json.Marshal(map[string]any{
						"events": []map[string]any{{
							"title":         "Consolidated",
							"pool":          "hot",
							"candidateRefs": cands[:min(2, len(cands))],
							"facts":         []string{"Consolidated fact"},
						}},
						"omittedTopClusters": []map[string]any{},
					})
					return llm.Response{Status: "completed", Text: string(raw)}, nil
				}
				if strings.Contains(txt, "CANDIDATES_TO_MERGE:") {
					mergeCalls.Add(1)
					cands := extractHandles(txt, reCandidateHandle)
					outCands := make([]map[string]any, 0, 12)
					for i := range min(12, len(cands)) {
						outCands = append(outCands, map[string]any{
							"pool":          pools[i%4],
							"title":         fmt.Sprintf("Merged Verbose Candidate %d %s", i, strings.Repeat("x", 80)),
							"candidateRefs": []string{cands[i]},
							"keyFacts":      []string{longFact, longFact, longFact, longFact, longFact},
							"currentStatus": strings.Repeat("status ", 20),
						})
					}
					raw, _ := json.Marshal(map[string]any{"candidates": outCands})
					return llm.Response{Status: "completed", Text: string(raw)}, nil
				}

				rowRefs := extractHandles(txt, reRowHandle)
				outCands := make([]map[string]any, 0, 12)
				for i := range 12 {
					r := rowRefs[i%len(rowRefs)]
					outCands = append(outCands, map[string]any{
						"pool":          pools[i%4],
						"title":         fmt.Sprintf("Stage1 Verbose Candidate %d %s", i, strings.Repeat("y", 80)),
						"rowRefs":       []string{r},
						"keyFacts":      []string{longFact, longFact, longFact, longFact, longFact},
						"currentStatus": strings.Repeat("open ", 20),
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

			out, err := svc.Reduce(adminCtx, analyze.ReduceInput{
				Table:  tablePath,
				Prompt: "Synthesize",
			})
			if err != nil {
				t.Fatalf("Reduce failed: %v", err)
			}
			if out.Coverage.TreeLevels != 2 || mergeCalls.Load() == 0 {
				t.Fatalf("expected treeLevels=2 and mergeCalls>0, got treeLevels=%d mergeCalls=%d", out.Coverage.TreeLevels, mergeCalls.Load())
			}
			if out.Coverage.CandidatesDropped <= 0 || out.Coverage.Complete {
				t.Fatalf("expected candidatesDropped > 0 and complete=false, got %+v", out.Coverage)
			}
		})
	})

	t.Run("stage1_bisect_on_length_and_content_filter_and_single_row_truncation", func(t *testing.T) {
		t.Parallel()
		dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
			ws := workspace.New(store, nil)
			tablePath := "/collections/Test/ReduceBisectTrunc"
			body := fmt.Sprintf(`{"path":%q,"fields":[{"name":"Topic","kind":"text","primary":true},{"name":"Body","kind":"text"}]}`, tablePath)
			if res, err := ws.CreateTable(adminCtx, jsontext.Value(body), ""); err != nil || res.Status != "committed" {
				t.Fatalf("CreateTable: %+v %v", res, err)
			}

			rows := make([]map[string]any, 0, 13)
			rows = append(rows, map[string]any{"Topic": "Huge Row", "Body": strings.Repeat("oversized text content payload ", 400)})
			for i := range 12 {
				rows = append(rows, map[string]any{"Topic": fmt.Sprintf("Normal %02d", i+1), "Body": strings.Repeat("normal discussion ", 15)})
			}
			mustInsertRows(t, adminCtx, ws, tablePath, rows)

			var bisectTriggers atomic.Int32
			llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
				txt := req.Messages[0].Text()
				if strings.Contains(txt, "TOP_CLUSTERS_TO_AUDIT") || strings.Contains(req.Instructions, "consolidat") {
					cands := extractHandles(txt, reCandidateHandle)
					raw, _ := json.Marshal(map[string]any{
						"events": []map[string]any{{
							"title":         "Consolidated",
							"pool":          "hot",
							"candidateRefs": cands[:min(3, len(cands))],
							"facts":         []string{"Recovered via bisection"},
						}},
						"omittedTopClusters": []map[string]any{},
					})
					return llm.Response{Status: "completed", Text: string(raw)}, nil
				}
				rowRefs := extractHandles(txt, reRowHandle)
				if len(rowRefs) >= 5 {
					n := bisectTriggers.Add(1)
					if n == 1 {
						return llm.Response{}, llm.ErrLength.New("output truncated")
					}
					return llm.Response{}, llm.ErrContentFilter.New("filtered")
				}
				raw, _ := json.Marshal(map[string]any{
					"candidates": []map[string]any{{
						"pool":     "hot",
						"title":    "Recovered " + rowRefs[0],
						"rowRefs":  rowRefs[:1],
						"keyFacts": []string{"Fact"},
					}},
				})
				return llm.Response{Status: "completed", Text: string(raw)}, nil
			})

			svc := analyze.New(nil, fixedModels{resolved: llm.ResolvedModel{
				ModelID: "big", Protocol: llm.ProtocolCompletions,
				Info: llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 128000},
			}}, llmStub, ws, nil, nil)
			svc.SetChunkBudget(2000)

			out, err := svc.Reduce(adminCtx, analyze.ReduceInput{
				Table:  tablePath,
				Prompt: "Summarize",
			})
			if err != nil {
				t.Fatalf("Reduce failed: %v", err)
			}
			if bisectTriggers.Load() == 0 {
				t.Fatalf("expected bisection to trigger")
			}
			if out.Coverage.TruncatedRows != 1 {
				t.Fatalf("expected truncatedRows=1, got %d", out.Coverage.TruncatedRows)
			}
			if out.Coverage.FailedBatches != 0 || out.Coverage.Complete {
				t.Fatalf("expected failedBatches=0 and complete=false (due to truncation), got %+v", out.Coverage)
			}
		})
	})

	t.Run("final_consolidate_length_retry_and_deterministic_fallback", func(t *testing.T) {
		t.Parallel()
		dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
			ws := workspace.New(store, nil)
			tablePath := "/collections/Test/ReduceFallback"
			body := fmt.Sprintf(`{"path":%q,"fields":[{"name":"Topic","kind":"text","primary":true},{"name":"Body","kind":"text"}]}`, tablePath)
			if res, err := ws.CreateTable(adminCtx, jsontext.Value(body), ""); err != nil || res.Status != "committed" {
				t.Fatalf("CreateTable: %+v %v", res, err)
			}
			pad := strings.Repeat("engineering notes ", 50)
			rows := make([]map[string]any, 0, 12)
			for i := range 12 {
				rows = append(rows, map[string]any{"Topic": fmt.Sprintf("Item %02d", i+1), "Body": pad})
			}
			mustInsertRows(t, adminCtx, ws, tablePath, rows)

			var consolidateCalls atomic.Int32
			var seenPrompts []string
			var mu sync.Mutex
			llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
				txt := req.Messages[0].Text()
				if strings.Contains(txt, "TOP_CLUSTERS_TO_AUDIT") || strings.Contains(req.Instructions, "consolidat") {
					n := consolidateCalls.Add(1)
					mu.Lock()
					seenPrompts = append(seenPrompts, txt)
					mu.Unlock()
					if n == 1 {
						return llm.Response{}, llm.ErrLength.New("max output length reached")
					}
					return llm.Response{}, llm.ErrContentFilter.New("blocked by safety policy")
				}
				rowRefs := extractHandles(txt, reRowHandle)
				raw, _ := json.Marshal(map[string]any{
					"candidates": []map[string]any{{
						"pool":     "hot",
						"title":    "Stage1 Card " + rowRefs[0],
						"rowRefs":  rowRefs[:1],
						"keyFacts": []string{"Important fact"},
					}},
				})
				return llm.Response{Status: "completed", Text: string(raw)}, nil
			})

			svc := analyze.New(nil, fixedModels{resolved: llm.ResolvedModel{
				ModelID: "big", Protocol: llm.ProtocolCompletions,
				Info: llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 128000},
			}}, llmStub, ws, nil, nil)
			svc.SetChunkBudget(2000)

			out, err := svc.Reduce(adminCtx, analyze.ReduceInput{
				Table:     tablePath,
				Prompt:    "Summarize",
				MaxEvents: 16,
			})
			if err != nil {
				t.Fatalf("expected deterministic fallback instead of error, got: %v", err)
			}
			if consolidateCalls.Load() != 2 {
				t.Fatalf("expected consolidate to retry once with halved maxEvents (2 calls), got %d", consolidateCalls.Load())
			}
			if out.Coverage.Consolidated || out.Coverage.Complete {
				t.Fatalf("expected consolidated=false complete=false on fallback, got %+v", out.Coverage)
			}
			if len(out.Events) == 0 {
				t.Fatalf("expected non-empty deterministic fallback events")
			}
			if out.Coverage.EffectiveMaxEvents != 8 {
				t.Fatalf("expected halved effectiveMaxEvents=8 after retry, got %d", out.Coverage.EffectiveMaxEvents)
			}
		})
	})

	t.Run("over_10000_rows_rejected_and_zero_rows_fast_complete", func(t *testing.T) {
		t.Parallel()
		wsStub := &syntheticRowsWorkspace{totalRows: 10001}
		var calls atomic.Int32
		svc := analyze.New(nil, fixedModels{resolved: llm.ResolvedModel{
			ModelID: "big", Protocol: llm.ProtocolCompletions,
			Info: llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 128000},
		}}, funcLLM(func(context.Context, llm.Request) (llm.Response, error) {
			calls.Add(1)
			return llm.Response{}, nil
		}), wsStub, nil, nil)

		_, err := svc.Reduce(t.Context(), analyze.ReduceInput{
			Table:  "/collections/Test/Huge",
			Prompt: "Summarize",
		})
		if !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("expected ErrInvalidArgument for >10000 rows, got %v", err)
		}
		if calls.Load() != 0 {
			t.Fatalf("expected 0 LLM calls for >10000 rows, got %d", calls.Load())
		}

		wsZero := &syntheticRowsWorkspace{totalRows: 0}
		svcZero := analyze.New(nil, fixedModels{resolved: llm.ResolvedModel{
			ModelID: "big", Protocol: llm.ProtocolCompletions,
			Info: llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 128000},
		}}, funcLLM(func(context.Context, llm.Request) (llm.Response, error) {
			calls.Add(1)
			return llm.Response{}, nil
		}), wsZero, nil, nil)
		outZero, err := svcZero.Reduce(t.Context(), analyze.ReduceInput{
			Table:  "/collections/Test/Empty",
			Prompt: "Summarize",
		})
		if err != nil {
			t.Fatalf("0-row Reduce failed: %v", err)
		}
		if !outZero.Coverage.Complete || outZero.Coverage.TotalRows != 0 || len(outZero.Events) != 0 {
			t.Fatalf("unexpected 0-row output: %+v", outZero)
		}
		if calls.Load() != 0 {
			t.Fatalf("expected 0 LLM calls for 0 rows, got %d", calls.Load())
		}
	})
}

func TestAnalyzeReduceV08_ACB4_GenericRenderMultiPageOptionsIdentityAndFlowSteps(t *testing.T) {
	t.Parallel()
	dbtest.RunSQLite(t, func(t *testing.T, _ *db.Store, h *database.Handle) {
		wsStub := &multiPageSchemaWorkspace{
			chID: base.NewChannelID(),
		}

		var capturedPrompts []string
		var mu sync.Mutex
		llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
			txt := req.Messages[0].Text()
			mu.Lock()
			capturedPrompts = append(capturedPrompts, txt)
			mu.Unlock()
			raw, _ := json.Marshal(map[string]any{
				"events": []map[string]any{{
					"title":   "CRM Opportunity",
					"pool":    "hot",
					"rowRefs": []string{"R1", "R2"},
					"facts":   []string{"Enterprise deal closed"},
				}},
				"omittedTopClusters": []map[string]any{},
			})
			return llm.Response{Status: "completed", Text: string(raw)}, nil
		})

		svc := analyze.New(nil, fixedModels{resolved: llm.ResolvedModel{
			ModelID: "big", Protocol: llm.ProtocolCompletions,
			Info: llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 128000},
		}}, llmStub, wsStub, nil, nil)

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
		var out analyze.ReduceOutput
		var reduceErr error
		done := make(chan struct{})
		_, err = engine.ClaimForeground(t.Context(), func() (execution.Run, error) {
			cfgRaw, _ := sqltype.EncodeJSON(model.RunConfig{})
			return execution.Run{
				ID:          runID,
				OriginKind:  model.RunOriginAPI,
				MaxParallel: 4,
				Config:      cfgRaw,
			}, nil
		}, func(ctx context.Context, _ execution.Run, flow *workflow.Flow) (workflow.Outcome, error) {
			ctx = workflow.WithFlow(ctx, flow)
			ctx = auth.WithPrincipal(ctx, &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
			out, reduceErr = svc.Reduce(ctx, analyze.ReduceInput{
				Table:  "/collections/CRM/Deals",
				Prompt: "Summarize CRM pipeline",
			})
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
		if !out.Coverage.Complete || out.Coverage.RowsRead != 2 {
			t.Fatalf("unexpected coverage: %+v", out.Coverage)
		}
		if len(capturedPrompts) == 0 {
			t.Fatalf("expected at least 1 LLM prompt")
		}
		prompt := capturedPrompts[0]
		if strings.Contains(prompt, "opt_") {
			t.Fatalf("prompt leaked raw option ID (opt_): %s", prompt)
		}
		if strings.Contains(prompt, "morning://") {
			t.Fatalf("prompt leaked morning:// URI: %s", prompt)
		}
		for _, want := range []string{"Acme Corp", "Enterprise Tier", "VIP Priority", "alice_src", "Needs custom SSO", "Closed Won"} {
			if !strings.Contains(prompt, want) {
				t.Fatalf("prompt missing expected rendered value %q:\n%s", want, prompt)
			}
		}

		steps, err := wfStore.Steps(t.Context(), runID, "", "", 100)
		if err != nil {
			t.Fatalf("ListSteps: %v", err)
		}
		foundReduceStep := false
		for _, st := range steps {
			if strings.HasPrefix(st.Name, "analyze.reduce/") {
				foundReduceStep = true
			}
		}
		if !foundReduceStep {
			t.Fatalf("expected workflow steps with analyze.reduce/ prefix, got %+v", steps)
		}
	})
}

type syntheticRowsWorkspace struct {
	totalRows int
}

func (w *syntheticRowsWorkspace) TableSchema(_ context.Context, _ jsontext.Value, _ jsontext.Value) (model.SchemaPage, error) {
	return model.SchemaPage{
		Table: model.SchemaTable{ID: base.NewWorkspaceNodeID(), Path: "/collections/Test/Synthetic", Name: "Synthetic"},
		Fields: []model.TableFieldInfo{
			{ID: "fld_title", Name: "Topic", Kind: "text", Primary: true, Writable: true},
		},
		Complete: true,
	}, nil
}

func (w *syntheticRowsWorkspace) Rows(_ context.Context, _ jsontext.Value, raw jsontext.Value) (model.RowsPage, error) {
	var req struct {
		After string `json:"after"`
		Limit int    `json:"limit"`
	}
	_ = json.Unmarshal(raw, &req)
	offset := 0
	if req.After != "" {
		_, _ = fmt.Sscanf(req.After, "off:%d", &offset)
	}
	limit := req.Limit
	if limit <= 0 {
		limit = 500
	}
	end := min(w.totalRows, offset+limit)
	items := make([]model.TableRowValue, 0, max(0, end-offset))
	for i := offset; i < end; i++ {
		items = append(items, model.TableRowValue{
			RowID:  base.WorkspaceRowID(fmt.Sprintf("row_%05d", i+1)),
			Values: map[string]jsontext.Value{"fld_title": jsontext.Value(fmt.Sprintf(`"Row %d"`, i+1))},
		})
	}
	page := model.RowsPage{Items: items}
	if end < w.totalRows {
		page.Pagination.HasMoreAfter = true
		page.Pagination.AfterCursor = fmt.Sprintf("off:%d", end)
	}
	return page, nil
}

func (w *syntheticRowsWorkspace) Insert(context.Context, jsontext.Value, jsontext.Value, string) (model.WorkspaceWriteResult, error) {
	return model.WorkspaceWriteResult{}, errors.ErrPermissionDenied
}

func (w *syntheticRowsWorkspace) Update(context.Context, jsontext.Value, jsontext.Value, string) (model.WorkspaceWriteResult, error) {
	return model.WorkspaceWriteResult{}, errors.ErrPermissionDenied
}

// multiPageSchemaWorkspace splits a select field's options across 2 TableSchema pages to verify option accumulation.
type multiPageSchemaWorkspace struct {
	chID       base.ChannelID
	staleOnce  bool
	rowsCalled int
}

func (w *multiPageSchemaWorkspace) TableSchema(_ context.Context, _ jsontext.Value, raw jsontext.Value) (model.SchemaPage, error) {
	var req struct {
		Cursor string `json:"cursor"`
	}
	_ = json.Unmarshal(raw, &req)
	tableID := base.WorkspaceNodeID("wn_01j90000000000000000000099")
	if req.Cursor == "" {
		return model.SchemaPage{
			Table: model.SchemaTable{ID: tableID, Path: "/collections/CRM/Deals", Name: "Deals"},
			Fields: []model.TableFieldInfo{
				{ID: "fld_account", Name: "Account", Kind: "text", Primary: true, Writable: true},
				{
					ID: "fld_stage", Name: "Stage", Kind: "select", Writable: true,
					Config: model.TableFieldConfig{
						Options: []model.TableOption{{ID: "opt_stage_1", Name: "Enterprise Tier"}},
					},
					OptionsPage: &model.TableOptionsPage{Offset: 0, Total: 2, Complete: false, NextCursor: "page2"},
				},
			},
			Complete:   false,
			NextCursor: "page2",
		}, nil
	}
	return model.SchemaPage{
		Table: model.SchemaTable{ID: tableID, Path: "/collections/CRM/Deals", Name: "Deals"},
		Fields: []model.TableFieldInfo{

			{
				ID: "fld_stage", Name: "Stage", Kind: "select", Writable: true,
				Config: model.TableFieldConfig{
					Options: []model.TableOption{{ID: "opt_stage_2", Name: "Closed Won"}},
				},
				OptionsPage: &model.TableOptionsPage{Offset: 1, Total: 2, Complete: true},
			},
			{
				ID: "fld_tags", Name: "Tags", Kind: "multiSelect", Writable: true,
				Config: model.TableFieldConfig{
					Multiple: true,
					Options:  []model.TableOption{{ID: "opt_vip", Name: "VIP Priority"}},
				},
			},
			{ID: "fld_owner", Name: "Owner", Kind: "identity", Writable: true},
			{ID: "fld_notes", Name: "CustomerNotes", Kind: "text", Writable: true},
		},
		Complete: true,
	}, nil
}

func (w *multiPageSchemaWorkspace) Rows(_ context.Context, _ jsontext.Value, _ jsontext.Value) (model.RowsPage, error) {
	w.rowsCalled++
	if !w.staleOnce {
		w.staleOnce = true
		return model.RowsPage{}, model.WorkspaceFailure("cursor_stale", "Table changed during read")
	}
	idURI := uri.FormatIdentityURI(string(w.chID), model.IdentityKindContact, "alice_src")
	return model.RowsPage{
		Items: []model.TableRowValue{
			{
				RowID: "row_1",
				Values: map[string]jsontext.Value{
					"fld_account": jsontext.Value(`"Acme Corp"`),
					"fld_stage":   jsontext.Value(`"opt_stage_1"`),
					"fld_tags":    jsontext.Value(`["opt_vip"]`),
					"fld_owner":   jsontext.Value(fmt.Sprintf("%q", idURI)),
					"fld_notes":   jsontext.Value(`"Needs custom SSO"`),
				},
			},
			{
				RowID: "row_2",
				Values: map[string]jsontext.Value{
					"fld_account": jsontext.Value(`"Beta Inc"`),
					"fld_stage":   jsontext.Value(`"opt_stage_2"`),
					"fld_notes":   jsontext.Value(`"Signed annual contract"`),
				},
			},
		},
	}, nil
}

func (w *multiPageSchemaWorkspace) Insert(context.Context, jsontext.Value, jsontext.Value, string) (model.WorkspaceWriteResult, error) {
	return model.WorkspaceWriteResult{}, errors.ErrPermissionDenied
}

func (w *multiPageSchemaWorkspace) Update(context.Context, jsontext.Value, jsontext.Value, string) (model.WorkspaceWriteResult, error) {
	return model.WorkspaceWriteResult{}, errors.ErrPermissionDenied
}
