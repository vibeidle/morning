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
	"testing/synctest"
	"time"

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

func TestAnalyzeReduceV08_ReviewM1_UnseenRowRefsAndZeroValidEventsFallback(t *testing.T) {
	t.Parallel()

	t.Run("final_rejects_unseen_row_handle_and_triggers_fallback_on_zero_valid", func(t *testing.T) {
		t.Parallel()
		dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
			ws := workspace.New(store, nil)
			chID := base.NewChannelID()
			tablePath := "/collections/Test/ReviewM1"
			body := fmt.Sprintf(`{
				"path": %q,
				"fields": [
					{"name": "Topic", "kind": "text", "primary": true},
					{"name": "Body", "kind": "text"},
					{"name": "Group", "kind": "message"},
					{"name": "Weight", "kind": "number", "config": {"format": "integer"}},
					{"name": "message", "kind": "message"}
				]
			}`, tablePath)
			if res, err := ws.CreateTable(adminCtx, jsontext.Value(body), ""); err != nil || res.Status != "committed" {
				t.Fatalf("CreateTable: %+v %v", res, err)
			}

			bigBody := strings.Repeat("x", 16000)
			msgURIs := make([]string, 4)
			rows := make([]map[string]any, 0, 4)
			for i := range 4 {
				msgURIs[i] = uri.FormatMessageURI(string(chID), "s1", fmt.Sprintf("m%d", i+1))
				rows = append(rows, map[string]any{
					"Topic":   fmt.Sprintf("T%d", i+1),
					"Body":    bigBody,
					"Group":   uri.FormatMessageURI(string(chID), "s1", fmt.Sprintf("g%d", i+1)),
					"Weight":  9 - i,
					"message": msgURIs[i],
				})
			}
			mustInsertRows(t, adminCtx, ws, tablePath, rows)

			var consolidateCalls atomic.Int32
			llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
				txt := req.Messages[0].Text()
				if strings.Contains(txt, "STAGE1_CANDIDATES:") {
					consolidateCalls.Add(1)
					raw, _ := json.Marshal(map[string]any{
						"events": []map[string]any{{
							"title":   "Hallucinated Unseen Row",
							"pool":    "hot",
							"rowRefs": []string{"R2"},
							"facts":   []string{"Claimed unseen R2"},
						}},
						"omittedTopClusters": []map[string]any{},
					})
					return llm.Response{Status: "completed", Text: string(raw)}, nil
				}
				rowRefs := extractHandles(txt, reRowHandle)
				raw, _ := json.Marshal(map[string]any{
					"candidates": []map[string]any{{
						"pool":     "hot",
						"title":    "Extracted " + rowRefs[0],
						"rowRefs":  []string{rowRefs[0]},
						"keyFacts": []string{"Fact for " + rowRefs[0]},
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
				GroupByField:    "Group",
				WeightField:     "Weight",
				TopClusterAudit: new(1),
			})
			if err != nil {
				t.Fatalf("Reduce failed: %v", err)
			}
			if consolidateCalls.Load() != 2 {
				t.Fatalf("expected zero-valid consolidation to trigger halve-retry (2 consolidate calls), got %d", consolidateCalls.Load())
			}
			if out.Coverage.Consolidated || out.Coverage.Complete {
				t.Fatalf("expected fallback consolidated=false complete=false when only unseen R2 cited, got %+v", out.Coverage)
			}
			if len(out.Events) == 0 {
				t.Fatalf("expected deterministic host fallback events from valid Stage 1 candidates")
			}
			for _, ev := range out.Events {
				if slices.Contains(ev.Evidence, msgURIs[1]) {
					t.Fatalf("unseen row R2 URI %s must not be attached to events: %+v", msgURIs[1], out.Events)
				}
			}
		})
	})

	t.Run("all_R9999_invalid_events_triggers_retry_and_fallback", func(t *testing.T) {
		t.Parallel()
		dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
			ws := workspace.New(store, nil)
			tablePath := "/collections/Test/ReviewM1_R9999"
			body := fmt.Sprintf(`{"path":%q,"fields":[{"name":"Topic","kind":"text","primary":true}]}`, tablePath)
			if res, err := ws.CreateTable(adminCtx, jsontext.Value(body), ""); err != nil || res.Status != "committed" {
				t.Fatalf("CreateTable: %+v %v", res, err)
			}
			mustInsertRows(t, adminCtx, ws, tablePath, []map[string]any{
				{"Topic": "Alpha"}, {"Topic": "Beta"},
			})

			var consolidateCalls atomic.Int32
			llmStub := funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
				consolidateCalls.Add(1)
				raw, _ := json.Marshal(map[string]any{
					"events": []map[string]any{{
						"title":   "Bogus",
						"pool":    "hot",
						"rowRefs": []string{"R9999"},
						"facts":   []string{"Invalid handle"},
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
				Table:  tablePath,
				Prompt: "Synthesize",
			})
			if err != nil {
				t.Fatalf("Reduce failed: %v", err)
			}
			if consolidateCalls.Load() != 2 {
				t.Fatalf("expected 2 consolidate calls on zero valid events, got %d", consolidateCalls.Load())
			}
			if out.Coverage.Consolidated || out.Coverage.Complete {
				t.Fatalf("expected consolidated=false complete=false, got %+v", out.Coverage)
			}
			if len(out.Events) == 0 || out.Coverage.RowsCited == 0 {
				t.Fatalf("expected fallback events citing real rows, got events=%d rowsCited=%d", len(out.Events), out.Coverage.RowsCited)
			}
		})
	})
}

func TestAnalyzeReduceV08_ReviewM2_ScrubMorningMessageURIsPreserveHTTPAndEvidence(t *testing.T) {
	t.Parallel()
	dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		ws := workspace.New(store, nil)
		chID := base.NewChannelID()
		tablePath := "/collections/Test/ReviewM2"
		body := fmt.Sprintf(`{
			"path": %q,
			"fields": [
				{"name": "Topic", "kind": "text", "primary": true},
				{"name": "Body", "kind": "text"},
				{"name": "Group", "kind": "message"},
				{"name": "Weight", "kind": "number", "config": {"format": "integer"}},
				{"name": "message", "kind": "message"}
			]
		}`, tablePath)
		if res, err := ws.CreateTable(adminCtx, jsontext.Value(body), ""); err != nil || res.Status != "committed" {
			t.Fatalf("CreateTable: %+v %v", res, err)
		}

		bodyMsgURI := uri.FormatMessageURI(string(chID), "s1", "leaked_in_body")
		realAnchor1 := uri.FormatMessageURI(string(chID), "s1", "anchor_1")
		realAnchor2 := uri.FormatMessageURI(string(chID), "s1", "anchor_2")
		hallucinatedURI := uri.FormatMessageURI(string(chID), "s1", "hallucinated_999")
		const httpURL = "https://example.com/docs/messages/42"

		mustInsertRows(t, adminCtx, ws, tablePath, []map[string]any{
			{
				"Topic":   "Item 1",
				"Body":    "details " + bodyMsgURI + " and ref " + httpURL,
				"Group":   uri.FormatMessageURI(string(chID), "s1", "root_1"),
				"Weight":  10,
				"message": realAnchor1,
			},
			{
				"Topic":   "Item 2",
				"Body":    "other details",
				"Group":   uri.FormatMessageURI(string(chID), "s1", "root_2"),
				"Weight":  5,
				"message": realAnchor2,
			},
		})

		var seenPrompt string
		llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
			seenPrompt = req.Messages[0].Text()
			raw, _ := json.Marshal(map[string]any{
				"events": []map[string]any{{
					"title":                      "Event " + hallucinatedURI,
					"pool":                       "hot",
					"rowRefs":                    []string{"R1"},
					"facts":                      []string{"Check " + hallucinatedURI + " and " + httpURL},
					"disagreementsOrCorrections": "Disputed at " + hallucinatedURI,
					"currentStatus":              "See " + hallucinatedURI,
				}},
				"omittedTopClusters": []map[string]any{{
					"clusterRef": "C2",
					"reason":     "Covered in " + hallucinatedURI,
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
			GroupByField:    "Group",
			WeightField:     "Weight",
			TopClusterAudit: new(2),
		})
		if err != nil {
			t.Fatalf("Reduce failed: %v", err)
		}
		if strings.Contains(seenPrompt, "morning://") {
			t.Fatalf("model prompt leaked morning:// URI: %s", seenPrompt)
		}
		if !strings.Contains(seenPrompt, httpURL) {
			t.Fatalf("model prompt stripped normal https URL %s: %s", httpURL, seenPrompt)
		}
		if len(out.Events) != 1 {
			t.Fatalf("expected 1 event, got %d", len(out.Events))
		}
		ev := out.Events[0]
		for _, field := range []string{ev.Title, ev.Facts[0], ev.DisagreementsOrCorrections, ev.CurrentStatus} {
			if strings.Contains(field, "morning://") {
				t.Fatalf("event prose leaked hallucinated morning:// URI: %q", field)
			}
		}
		if !strings.Contains(ev.Facts[0], httpURL) {
			t.Fatalf("event fact stripped normal https URL %s: %q", httpURL, ev.Facts[0])
		}
		if !slices.Contains(ev.Evidence, realAnchor1) {
			t.Fatalf("host-resolved evidence must remain intact: %v", ev.Evidence)
		}
		if len(out.OmittedTopClusters) != 1 {
			t.Fatalf("expected 1 omitted cluster, got %+v", out.OmittedTopClusters)
		}
		if strings.Contains(out.OmittedTopClusters[0].Reason, "morning://") {
			t.Fatalf("omitted cluster reason leaked hallucinated morning:// URI: %q", out.OmittedTopClusters[0].Reason)
		}
		if out.OmittedTopClusters[0].AnchorURI != realAnchor2 {
			t.Fatalf("omitted cluster host anchorURI must remain intact: got %q want %q", out.OmittedTopClusters[0].AnchorURI, realAnchor2)
		}
	})
}

type manyPageSchemaWorkspace struct {
	pages         int
	neverComplete bool
}

func (w *manyPageSchemaWorkspace) TableSchema(_ context.Context, _ jsontext.Value, raw jsontext.Value) (model.SchemaPage, error) {
	var req struct {
		Cursor string `json:"cursor"`
	}
	_ = json.Unmarshal(raw, &req)
	pageIdx := 0
	if req.Cursor != "" {
		_, _ = fmt.Sscanf(req.Cursor, "p:%d", &pageIdx)
	}
	tableID := base.WorkspaceNodeID("wn_01j90000000000000000000077")
	f := model.TableFieldInfo{
		ID:       base.WorkspaceFieldID(fmt.Sprintf("fld_%03d", pageIdx)),
		Name:     fmt.Sprintf("F%d", pageIdx),
		Kind:     "text",
		Primary:  pageIdx == 0,
		Writable: true,
	}
	complete := !w.neverComplete && pageIdx+1 >= w.pages
	nextCursor := ""
	if !complete {
		nextCursor = fmt.Sprintf("p:%d", pageIdx+1)
	}
	return model.SchemaPage{
		Table:      model.SchemaTable{ID: tableID, Path: "/collections/Test/Wide", Name: "Wide"},
		Fields:     []model.TableFieldInfo{f},
		Complete:   complete,
		NextCursor: nextCursor,
	}, nil
}

func (w *manyPageSchemaWorkspace) Rows(_ context.Context, _ jsontext.Value, _ jsontext.Value) (model.RowsPage, error) {
	lastKey := fmt.Sprintf("fld_%03d", w.pages-1)
	return model.RowsPage{
		Items: []model.TableRowValue{{
			RowID: "row_1",
			Values: map[string]jsontext.Value{
				"fld_000": jsontext.Value(`"FirstTitle"`),
				lastKey:   jsontext.Value(`"LASTCOLUMN_VALUE"`),
			},
		}},
	}, nil
}

func (w *manyPageSchemaWorkspace) Insert(context.Context, jsontext.Value, jsontext.Value, string) (model.WorkspaceWriteResult, error) {
	return model.WorkspaceWriteResult{}, errors.ErrPermissionDenied
}

func (w *manyPageSchemaWorkspace) Update(context.Context, jsontext.Value, jsontext.Value, string) (model.WorkspaceWriteResult, error) {
	return model.WorkspaceWriteResult{}, errors.ErrPermissionDenied
}

func TestAnalyzeReduceV08_ReviewM3_WideSchemaBeyond64PagesAndIncompleteError(t *testing.T) {
	t.Parallel()

	t.Run("reads_75_schema_pages_and_renders_last_column", func(t *testing.T) {
		t.Parallel()
		wsStub := &manyPageSchemaWorkspace{pages: 75}
		var seenPrompt string
		llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
			seenPrompt = req.Messages[0].Text()
			raw, _ := json.Marshal(map[string]any{
				"events": []map[string]any{{
					"title":   "Wide",
					"pool":    "hot",
					"rowRefs": []string{"R1"},
					"facts":   []string{"Saw last column"},
				}},
				"omittedTopClusters": []map[string]any{},
			})
			return llm.Response{Status: "completed", Text: string(raw)}, nil
		})

		svc := analyze.New(nil, fixedModels{resolved: llm.ResolvedModel{
			ModelID: "big", Protocol: llm.ProtocolCompletions,
			Info: llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 128000},
		}}, llmStub, wsStub, nil, nil)

		out, err := svc.Reduce(t.Context(), analyze.ReduceInput{
			Table:  "/collections/Test/Wide",
			Prompt: "Summarize",
		})
		if err != nil {
			t.Fatalf("Reduce failed: %v", err)
		}
		if !out.Coverage.Complete {
			t.Fatalf("expected complete=true, got %+v", out.Coverage)
		}
		if !strings.Contains(seenPrompt, "LASTCOLUMN_VALUE") {
			t.Fatalf("last column F74 missing from prompt after 75 schema pages:\n%s", seenPrompt)
		}
	})

	t.Run("exceeding_schema_page_bound_returns_error", func(t *testing.T) {
		t.Parallel()
		wsStub := &manyPageSchemaWorkspace{pages: 600, neverComplete: true}
		svc := analyze.New(nil, fixedModels{resolved: llm.ResolvedModel{
			ModelID: "big", Protocol: llm.ProtocolCompletions,
			Info: llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 128000},
		}}, funcLLM(func(context.Context, llm.Request) (llm.Response, error) {
			t.Fatal("LLM must not be called when schema pagination fails")
			return llm.Response{}, nil
		}), wsStub, nil, nil)

		_, err := svc.Reduce(t.Context(), analyze.ReduceInput{
			Table:  "/collections/Test/TooWide",
			Prompt: "Summarize",
		})
		if err == nil {
			t.Fatalf("expected error when schema pagination does not complete")
		}
	})
}

func TestAnalyzeReduceV08_ReviewM4_EmptyStringGroupAndReadableNonMessageHeader(t *testing.T) {
	t.Parallel()
	dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		ws := workspace.New(store, nil)

		emptyTable := "/collections/Test/ReviewM4_EmptyGroup"
		body := fmt.Sprintf(`{
			"path": %q,
			"fields": [
				{"name": "Topic", "kind": "text", "primary": true},
				{"name": "Group", "kind": "text"}
			]
		}`, emptyTable)
		if res, err := ws.CreateTable(adminCtx, jsontext.Value(body), ""); err != nil || res.Status != "committed" {
			t.Fatalf("CreateTable: %+v %v", res, err)
		}
		mustInsertRows(t, adminCtx, ws, emptyTable, []map[string]any{
			{"Topic": "T1", "Group": ""},
			{"Topic": "T2", "Group": "   "},
		})

		llmStub := funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
			raw, _ := json.Marshal(map[string]any{
				"events": []map[string]any{{
					"title":   "Singleton",
					"pool":    "hot",
					"rowRefs": []string{"R1"},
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

		outEmpty, err := svc.Reduce(adminCtx, analyze.ReduceInput{
			Table:        emptyTable,
			Prompt:       "Summarize",
			GroupByField: "Group",
		})
		if err != nil {
			t.Fatalf("Reduce(emptyGroup) failed: %v", err)
		}
		if outEmpty.Coverage.TotalClusters != 2 || outEmpty.Coverage.TopClustersAudited != 0 {
			t.Fatalf("empty group strings must become 2 singleton clusters with audited=0, got %+v", outEmpty.Coverage)
		}
		if len(outEmpty.Events) == 1 && !strings.HasPrefix(outEmpty.Events[0].ClusterKeys[0], "row:") {
			t.Fatalf("expected row:<id> cluster key for empty group string, got %+v", outEmpty.Events[0].ClusterKeys)
		}

		namedTable := "/collections/Test/ReviewM4_NamedGroup"
		bodyNamed := fmt.Sprintf(`{
			"path": %q,
			"fields": [
				{"name": "Topic", "kind": "text", "primary": true},
				{"name": "Group", "kind": "text"}
			]
		}`, namedTable)
		if res, err := ws.CreateTable(adminCtx, jsontext.Value(bodyNamed), ""); err != nil || res.Status != "committed" {
			t.Fatalf("CreateTable: %+v %v", res, err)
		}
		mustInsertRows(t, adminCtx, ws, namedTable, []map[string]any{
			{"Topic": "T1", "Group": "AccountA"},
			{"Topic": "T2", "Group": "AccountB"},
		})

		var seenNamedPrompt string
		svcNamed := analyze.New(nil, fixedModels{resolved: llm.ResolvedModel{
			ModelID: "big", Protocol: llm.ProtocolCompletions,
			Info: llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 128000},
		}}, funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
			seenNamedPrompt = req.Messages[0].Text()
			raw, _ := json.Marshal(map[string]any{
				"events": []map[string]any{{
					"title":   "Accounts",
					"pool":    "hot",
					"rowRefs": []string{"R1", "R2"},
					"facts":   []string{"Saw both accounts"},
				}},
				"omittedTopClusters": []map[string]any{},
			})
			return llm.Response{Status: "completed", Text: string(raw)}, nil
		}), ws, nil, nil)

		if _, err := svcNamed.Reduce(adminCtx, analyze.ReduceInput{
			Table:        namedTable,
			Prompt:       "Summarize",
			GroupByField: "Group",
		}); err != nil {
			t.Fatalf("Reduce(namedGroup) failed: %v", err)
		}
		if !strings.Contains(seenNamedPrompt, "AccountA") || !strings.Contains(seenNamedPrompt, "AccountB") {
			t.Fatalf("non-message groupByField values missing from cluster headers:\n%s", seenNamedPrompt)
		}
	})
}

func TestAnalyzeReduceV08_ReviewM5_NegativeWeightsOrderingAndMax(t *testing.T) {
	t.Parallel()
	dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		ws := workspace.New(store, nil)
		tablePath := "/collections/Test/ReviewM5"
		body := fmt.Sprintf(`{
			"path": %q,
			"fields": [
				{"name": "Topic", "kind": "text", "primary": true},
				{"name": "Group", "kind": "text"},
				{"name": "Weight", "kind": "number", "config": {"format": "integer"}}
			]
		}`, tablePath)
		if res, err := ws.CreateTable(adminCtx, jsontext.Value(body), ""); err != nil || res.Status != "committed" {
			t.Fatalf("CreateTable: %+v %v", res, err)
		}
		mustInsertRows(t, adminCtx, ws, tablePath, []map[string]any{
			{"Topic": "A1", "Group": "A", "Weight": -7},
			{"Topic": "A2", "Group": "A", "Weight": -8},
			{"Topic": "B1", "Group": "B", "Weight": -2},
			{"Topic": "B2", "Group": "B", "Weight": -3},
		})

		llmStub := funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
			raw, _ := json.Marshal(map[string]any{
				"events": []map[string]any{{
					"title":   "Top Cluster",
					"pool":    "hot",
					"rowRefs": []string{"R1"},
					"facts":   []string{"B ranks above A"},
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
			Table:           tablePath,
			Prompt:          "Rank negative scores",
			GroupByField:    "Group",
			WeightField:     "Weight",
			TopClusterAudit: new(2),
		})
		if err != nil {
			t.Fatalf("Reduce failed: %v", err)
		}
		if len(out.Events) != 1 {
			t.Fatalf("expected 1 event, got %d", len(out.Events))
		}
		if len(out.Events[0].ClusterKeys) != 1 || out.Events[0].ClusterKeys[0] != "B" {
			t.Fatalf("expected top cluster B (weight -2 > -7), got %+v", out.Events[0].ClusterKeys)
		}
		if out.Events[0].PeakWindowWeight != -2 {
			t.Fatalf("expected PeakWindowWeight == -2, got %d", out.Events[0].PeakWindowWeight)
		}
		if len(out.OmittedTopClusters) != 1 || out.OmittedTopClusters[0].ClusterKey != "A" || out.OmittedTopClusters[0].PeakWindowWeight != -7 {
			t.Fatalf("expected omitted cluster A with peak -7, got %+v", out.OmittedTopClusters)
		}
	})
}

func TestAnalyzeReduceV08_ReviewM6_LongPrimaryTitleAndAuditRespectInputBudget(t *testing.T) {
	t.Parallel()
	dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		ws := workspace.New(store, nil)

		for _, tc := range []struct {
			name     string
			titleLen int
			bodyLen  int
		}{
			{"36k_title_with_audit", 36000, 0},
			{"65k_title_with_short_body", 65000, 60},
		} {
			tablePath := "/collections/Test/ReviewM6_" + tc.name
			body := fmt.Sprintf(`{
				"path": %q,
				"fields": [
					{"name": "Topic", "kind": "text", "primary": true},
					{"name": "Body", "kind": "text"},
					{"name": "Group", "kind": "text"},
					{"name": "Weight", "kind": "number", "config": {"format": "integer"}}
				]
			}`, tablePath)
			if res, err := ws.CreateTable(adminCtx, jsontext.Value(body), ""); err != nil || res.Status != "committed" {
				t.Fatalf("CreateTable %s: %+v %v", tc.name, res, err)
			}
			row := map[string]any{
				"Topic":  strings.Repeat("X", tc.titleLen),
				"Group":  "G1",
				"Weight": 5,
			}
			if tc.bodyLen > 0 {
				row["Body"] = strings.Repeat("y", tc.bodyLen)
			}
			mustInsertRows(t, adminCtx, ws, tablePath, []map[string]any{row})

			svc := analyze.New(nil, fixedModels{resolved: llm.ResolvedModel{
				ModelID:   "ctx-32k",
				ForwardID: "ctx-32k",
				Protocol:  llm.ProtocolCompletions,
				Info:      llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 32000, MaxOutputTokens: 8192},
			}}, funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
				if err := req.CheckInputBudget(); err != nil {
					return llm.Response{}, err
				}
				raw, _ := json.Marshal(map[string]any{
					"events": []map[string]any{{
						"title":   "Bounded Title",
						"pool":    "hot",
						"rowRefs": []string{"R1"},
						"facts":   []string{"Fit inside CheckInputBudget"},
					}},
					"omittedTopClusters": []map[string]any{},
				})
				return llm.Response{Status: "completed", Text: string(raw)}, nil
			}), ws, nil, nil)

			out, err := svc.Reduce(adminCtx, analyze.ReduceInput{
				Table:           tablePath,
				Prompt:          "Synthesize",
				GroupByField:    "Group",
				WeightField:     "Weight",
				TopClusterAudit: new(1),
			})
			if err != nil {
				t.Fatalf("%s: Reduce failed: %v", tc.name, err)
			}
			if !out.Coverage.Consolidated {
				t.Fatalf("%s: expected consolidated=true (CheckInputBudget must pass), got %+v", tc.name, out.Coverage)
			}
		}
	})
}

func TestAnalyzeReduceV08_ReviewM7_WorkUnitBudgetCap200OnRetries(t *testing.T) {
	t.Parallel()

	t.Run("199_batches_plus_consolidate_length_never_exceeds_200", func(t *testing.T) {
		t.Parallel()
		wsStub := &sizedRowsWorkspace{rowCount: 199, bodyText: strings.Repeat("X", 600)}
		var totalCalls atomic.Int32
		llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
			totalCalls.Add(1)
			txt := req.Messages[0].Text()
			if strings.Contains(txt, "STAGE1_CANDIDATES:") {
				return llm.Response{}, llm.ErrLength.New("too long")
			}
			rowRefs := extractHandles(txt, reRowHandle)
			raw, _ := json.Marshal(map[string]any{
				"candidates": []map[string]any{{
					"pool":     "hot",
					"title":    "C " + rowRefs[0],
					"rowRefs":  rowRefs[:1],
					"keyFacts": []string{"F"},
				}},
			})
			return llm.Response{Status: "completed", Text: string(raw)}, nil
		})

		svc := analyze.New(nil, fixedModels{resolved: llm.ResolvedModel{
			ModelID: "big", Protocol: llm.ProtocolCompletions,
			Info: llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 128000},
		}}, llmStub, wsStub, nil, nil)
		svc.SetChunkBudget(500)

		out, err := svc.Reduce(t.Context(), analyze.ReduceInput{
			Table:     "/collections/Test/Budget199",
			Prompt:    "Synthesize",
			MaxEvents: 10,
		})
		if err != nil {
			t.Fatalf("Reduce failed: %v", err)
		}
		if totalCalls.Load() > 200 {
			t.Fatalf("total LLM calls = %d, exceeded 200 workUnitBudget", totalCalls.Load())
		}
		if out.Coverage.Consolidated || out.Coverage.Complete || len(out.Events) == 0 {
			t.Fatalf("expected host fallback with consolidated=false complete=false, got %+v events=%d", out.Coverage, len(out.Events))
		}
	})

	t.Run("199_empty_batches_never_exceeds_200", func(t *testing.T) {
		t.Parallel()
		wsStub := &sizedRowsWorkspace{rowCount: 199, bodyText: strings.Repeat("X", 600)}
		var totalCalls atomic.Int32
		llmStub := funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
			totalCalls.Add(1)
			return llm.Response{Status: "completed", Text: `{"candidates":[]}`}, nil
		})

		svc := analyze.New(nil, fixedModels{resolved: llm.ResolvedModel{
			ModelID: "big", Protocol: llm.ProtocolCompletions,
			Info: llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 128000},
		}}, llmStub, wsStub, nil, nil)
		svc.SetChunkBudget(500)

		out, err := svc.Reduce(t.Context(), analyze.ReduceInput{
			Table:  "/collections/Test/Empty199",
			Prompt: "Synthesize",
		})
		if err != nil {
			t.Fatalf("Reduce failed: %v", err)
		}
		if totalCalls.Load() > 200 {
			t.Fatalf("total LLM calls = %d, exceeded 200 workUnitBudget on empty batches", totalCalls.Load())
		}
		if out.Coverage.EmptyBatches != 199 || out.Coverage.Complete {
			t.Fatalf("expected 199 emptyBatches and complete=false, got %+v", out.Coverage)
		}
	})
}

func TestAnalyzeReduceV08_ReviewM8_SoftDeadlineRecheckedAfterSemaphore(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		wsStub := &sizedRowsWorkspace{rowCount: 100, bodyText: strings.Repeat("W", 20)}
		var stage1Sent atomic.Int32
		var lateSent atomic.Int32
		var mu sync.Mutex
		var seenStage2 bool

		ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(330*time.Second))
		defer cancel()

		llmStub := funcLLM(func(callCtx context.Context, req llm.Request) (llm.Response, error) {
			txt := req.Messages[0].Text()
			if strings.Contains(txt, "STAGE1_CANDIDATES:") {
				mu.Lock()
				seenStage2 = true
				mu.Unlock()
				cands := extractHandles(txt, reCandidateHandle)
				raw, _ := json.Marshal(map[string]any{
					"events": []map[string]any{{
						"title":         "Partial Result",
						"pool":          "hot",
						"candidateRefs": cands[:min(2, len(cands))],
						"facts":         []string{"Completed before soft deadline"},
					}},
					"omittedTopClusters": []map[string]any{},
				})
				return llm.Response{Status: "completed", Text: string(raw)}, nil
			}
			if dl, ok := callCtx.Deadline(); ok && time.Until(dl) < 5*time.Minute {
				lateSent.Add(1)
			}
			stage1Sent.Add(1)
			time.Sleep(60 * time.Second)
			rowRefs := extractHandles(txt, reRowHandle)
			raw, _ := json.Marshal(map[string]any{
				"candidates": []map[string]any{{
					"pool":     "hot",
					"title":    "Batch " + rowRefs[0],
					"rowRefs":  rowRefs[:1],
					"keyFacts": []string{"Fact"},
				}},
			})
			return llm.Response{Status: "completed", Text: string(raw)}, nil
		})

		svc := analyze.New(nil, fixedModels{resolved: llm.ResolvedModel{
			ModelID: "big", Protocol: llm.ProtocolCompletions,
			Info: llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 128000},
		}}, llmStub, wsStub, nil, nil)
		svc.SetChunkBudget(200)

		out, err := svc.Reduce(ctx, analyze.ReduceInput{
			Table:  "/collections/Test/SoftDeadline",
			Prompt: "Synthesize",
		})
		if err != nil {
			t.Fatalf("Reduce failed: %v", err)
		}
		if lateSent.Load() != 0 {
			t.Fatalf("expected 0 batches sent after crossing 5m soft deadline, got %d (total stage1 sent=%d)", lateSent.Load(), stage1Sent.Load())
		}
		if stage1Sent.Load() != 4 {
			t.Fatalf("expected only initial 4 concurrent batches sent, got %d (batchCount=%d)", stage1Sent.Load(), out.Coverage.BatchCount)
		}
		if out.Coverage.FailedBatches != out.Coverage.BatchCount-4 || out.Coverage.FailedRowCount == 0 || out.Coverage.Complete {
			t.Fatalf("unexpected soft-deadline coverage: %+v", out.Coverage)
		}
		if !seenStage2 || !out.Coverage.Consolidated {
			t.Fatalf("expected Stage 2 consolidation with completed batches, seenStage2=%v cov=%+v", seenStage2, out.Coverage)
		}
	})
}

type sizedRowsWorkspace struct {
	rowCount int
	bodyText string
}

func (w *sizedRowsWorkspace) TableSchema(_ context.Context, _ jsontext.Value, _ jsontext.Value) (model.SchemaPage, error) {
	return model.SchemaPage{
		Table: model.SchemaTable{ID: base.NewWorkspaceNodeID(), Path: "/collections/Test/Sized", Name: "Sized"},
		Fields: []model.TableFieldInfo{
			{ID: "fld_title", Name: "Topic", Kind: "text", Primary: true, Writable: true},
			{ID: "fld_body", Name: "Body", Kind: "text", Writable: true},
		},
		Complete: true,
	}, nil
}

func (w *sizedRowsWorkspace) Rows(_ context.Context, _ jsontext.Value, raw jsontext.Value) (model.RowsPage, error) {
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
	end := min(w.rowCount, offset+limit)
	items := make([]model.TableRowValue, 0, max(0, end-offset))
	bodyJSON, _ := json.Marshal(w.bodyText)
	for i := offset; i < end; i++ {
		items = append(items, model.TableRowValue{
			RowID: base.WorkspaceRowID(fmt.Sprintf("row_%04d", i+1)),
			Values: map[string]jsontext.Value{
				"fld_title": jsontext.Value(fmt.Sprintf(`"Row %d"`, i+1)),
				"fld_body":  bodyJSON,
			},
		})
	}
	page := model.RowsPage{Items: items}
	if end < w.rowCount {
		page.Pagination.HasMoreAfter = true
		page.Pagination.AfterCursor = fmt.Sprintf("off:%d", end)
	}
	return page, nil
}

func (w *sizedRowsWorkspace) Insert(context.Context, jsontext.Value, jsontext.Value, string) (model.WorkspaceWriteResult, error) {
	return model.WorkspaceWriteResult{}, errors.ErrPermissionDenied
}

func (w *sizedRowsWorkspace) Update(context.Context, jsontext.Value, jsontext.Value, string) (model.WorkspaceWriteResult, error) {
	return model.WorkspaceWriteResult{}, errors.ErrPermissionDenied
}

func TestAnalyzeReduceV08_ReviewM2_ChineseTextAndHTTPSPreservedAfterMessageURI(t *testing.T) {
	t.Parallel()
	dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		ws := workspace.New(store, nil)
		chID := base.NewChannelID()
		tablePath := "/collections/Test/ReviewM2_Chinese"
		body := fmt.Sprintf(`{
			"path": %q,
			"fields": [
				{"name": "Topic", "kind": "text", "primary": true},
				{"name": "Body", "kind": "text"},
				{"name": "Group", "kind": "message"},
				{"name": "Weight", "kind": "number", "config": {"format": "integer"}},
				{"name": "message", "kind": "message"}
			]
		}`, tablePath)
		if res, err := ws.CreateTable(adminCtx, jsontext.Value(body), ""); err != nil || res.Status != "committed" {
			t.Fatalf("CreateTable: %+v %v", res, err)
		}

		msgURI := uri.FormatMessageURI(string(chID), "s1", "msg_zh_1")
		anchor1 := uri.FormatMessageURI(string(chID), "s1", "anchor_zh_1")
		anchor2 := uri.FormatMessageURI(string(chID), "s1", "anchor_zh_2")
		const httpsDoc = "https://example.com/docs/42"
		const zhCorrection = "更正为12毫秒"
		mixedLine := "详情见" + msgURI + "，" + zhCorrection + "，文档见" + httpsDoc

		mustInsertRows(t, adminCtx, ws, tablePath, []map[string]any{
			{
				"Topic":   "中文延迟讨论",
				"Body":    mixedLine,
				"Group":   uri.FormatMessageURI(string(chID), "s1", "root_zh_1"),
				"Weight":  8,
				"message": anchor1,
			},
			{
				"Topic":   "次要话题",
				"Body":    "补充说明",
				"Group":   uri.FormatMessageURI(string(chID), "s1", "root_zh_2"),
				"Weight":  4,
				"message": anchor2,
			},
		})

		var seenPrompt string
		llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
			seenPrompt = req.Messages[0].Text()
			raw, _ := json.Marshal(map[string]any{
				"events": []map[string]any{{
					"title":   "延迟更正",
					"pool":    "disagreement",
					"rowRefs": []string{"R1"},
					"facts":   []string{mixedLine},
				}},
				"omittedTopClusters": []map[string]any{{
					"clusterRef": "C2",
					"reason":     mixedLine,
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
			GroupByField:    "Group",
			WeightField:     "Weight",
			TopClusterAudit: new(2),
		})
		if err != nil {
			t.Fatalf("Reduce failed: %v", err)
		}
		if strings.Contains(seenPrompt, "morning://") {
			t.Fatalf("prompt leaked morning:// URI: %s", seenPrompt)
		}
		if !strings.Contains(seenPrompt, zhCorrection) || !strings.Contains(seenPrompt, httpsDoc) {
			t.Fatalf("prompt lost Chinese correction or HTTPS URL after message URI:\n%s", seenPrompt)
		}
		if len(out.Events) != 1 || !strings.Contains(out.Events[0].Facts[0], zhCorrection) || !strings.Contains(out.Events[0].Facts[0], httpsDoc) || strings.Contains(out.Events[0].Facts[0], "morning://") {
			t.Fatalf("event fact corrupted or leaked URI: %+v", out.Events)
		}
		if len(out.OmittedTopClusters) != 1 || !strings.Contains(out.OmittedTopClusters[0].Reason, zhCorrection) || !strings.Contains(out.OmittedTopClusters[0].Reason, httpsDoc) || strings.Contains(out.OmittedTopClusters[0].Reason, "morning://") {
			t.Fatalf("omitted reason corrupted or leaked URI: %+v", out.OmittedTopClusters)
		}
	})
}

func TestAnalyzeReduceV08_ReviewM4_IdentityGroupByRendersSourceIDNotRawURI(t *testing.T) {
	t.Parallel()
	dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		ws := workspace.New(store, nil)
		ch, err := store.EnsureChannel(t.Context(), "telegram", "v08-m4-identity")
		if err != nil {
			t.Fatalf("EnsureChannel: %v", err)
		}
		tablePath := "/collections/Test/ReviewM4_IdentityGroup"
		body := fmt.Sprintf(`{
			"path": %q,
			"fields": [
				{"name": "Topic", "kind": "text", "primary": true},
				{"name": "Owner", "kind": "identity"},
				{"name": "Weight", "kind": "number", "config": {"format": "integer"}}
			]
		}`, tablePath)
		if res, err := ws.CreateTable(adminCtx, jsontext.Value(body), ""); err != nil || res.Status != "committed" {
			t.Fatalf("CreateTable: %+v %v", res, err)
		}

		ownerURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, "alice_src")
		mustInsertRows(t, adminCtx, ws, tablePath, []map[string]any{
			{"Topic": "Deal 1", "Owner": ownerURI, "Weight": 5},
		})

		var seenPrompt string
		llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
			seenPrompt = req.Messages[0].Text()
			raw, _ := json.Marshal(map[string]any{
				"events": []map[string]any{{
					"title":   "Owner Deal",
					"pool":    "hot",
					"rowRefs": []string{"R1"},
					"facts":   []string{"Owned by alice_src"},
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
			Table:           tablePath,
			Prompt:          "Synthesize",
			GroupByField:    "Owner",
			WeightField:     "Weight",
			TopClusterAudit: new(1),
		})
		if err != nil {
			t.Fatalf("Reduce failed: %v", err)
		}
		if strings.Contains(seenPrompt, "morning://") {
			t.Fatalf("identity groupByField exposed raw morning:// URI in prompt:\n%s", seenPrompt)
		}
		if !strings.Contains(seenPrompt, "alice_src") {
			t.Fatalf("expected concise sourceID alice_src in cluster header / audit list:\n%s", seenPrompt)
		}
		if len(out.Events) != 1 || len(out.Events[0].ClusterKeys) != 1 || out.Events[0].ClusterKeys[0] != ownerURI {
			t.Fatalf("internal clusterKey must remain stable identity URI %s, got %+v", ownerURI, out.Events)
		}
	})
}

func TestAnalyzeReduceV08_ReviewM5_DegenerateSingleRowClustersDoNotTriggerAudit(t *testing.T) {
	t.Parallel()
	dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		ws := workspace.New(store, nil)

		for _, tc := range []struct {
			name string
			wA   int
			wB   int
		}{
			{"weights_0_and_1", 0, 1},
			{"weights_neg7_and_neg2", -7, -2},
		} {
			tablePath := "/collections/Test/ReviewM5_Degenerate_" + tc.name
			body := fmt.Sprintf(`{
				"path": %q,
				"fields": [
					{"name": "Topic", "kind": "text", "primary": true},
					{"name": "Group", "kind": "text"},
					{"name": "Weight", "kind": "number", "config": {"format": "integer"}}
				]
			}`, tablePath)
			if res, err := ws.CreateTable(adminCtx, jsontext.Value(body), ""); err != nil || res.Status != "committed" {
				t.Fatalf("CreateTable %s: %+v %v", tc.name, res, err)
			}
			mustInsertRows(t, adminCtx, ws, tablePath, []map[string]any{
				{"Topic": "A1", "Group": "A", "Weight": tc.wA},
				{"Topic": "B1", "Group": "B", "Weight": tc.wB},
			})

			llmStub := funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
				raw, _ := json.Marshal(map[string]any{
					"events": []map[string]any{{
						"title":   "Only R1",
						"pool":    "hot",
						"rowRefs": []string{"R1"},
						"facts":   []string{"Single row"},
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
				Table:           tablePath,
				Prompt:          "Synthesize",
				GroupByField:    "Group",
				WeightField:     "Weight",
				TopClusterAudit: new(2),
			})
			if err != nil {
				t.Fatalf("%s: Reduce failed: %v", tc.name, err)
			}
			if out.Coverage.TopClustersAudited != 0 || out.Coverage.TopClustersCovered != 0 || out.Coverage.TopClustersOmitted != 0 {
				t.Fatalf("%s: expected audited=covered=omitted=0 for degenerate single-row clusters, got %+v", tc.name, out.Coverage)
			}
			if len(out.Events) != 1 || out.Events[0].ClusterKeys[0] != "B" || out.Events[0].PeakWindowWeight != tc.wB {
				t.Fatalf("%s: expected B (weight %d) ranked first, got %+v", tc.name, tc.wB, out.Events)
			}
		}
	})
}

func TestAnalyzeReduceV08_ReviewM6_EscapedTitleBudgetAndStage1NoAuditReserve(t *testing.T) {
	t.Parallel()
	dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		ws := workspace.New(store, nil)

		escapedTable := "/collections/Test/ReviewM6_Escaped"
		bodyEsc := fmt.Sprintf(`{
			"path": %q,
			"fields": [
				{"name": "Topic", "kind": "text", "primary": true},
				{"name": "Body", "kind": "text"},
				{"name": "Group", "kind": "text"},
				{"name": "Weight", "kind": "number", "config": {"format": "integer"}}
			]
		}`, escapedTable)
		if res, err := ws.CreateTable(adminCtx, jsontext.Value(bodyEsc), ""); err != nil || res.Status != "committed" {
			t.Fatalf("CreateTable escaped: %+v %v", res, err)
		}
		mustInsertRows(t, adminCtx, ws, escapedTable, []map[string]any{{
			"Topic":  strings.Repeat(`"x",`, 10000),
			"Body":   strings.Repeat("y", 60),
			"Group":  "A",
			"Weight": 5,
		}})

		svcEsc := analyze.New(nil, fixedModels{resolved: llm.ResolvedModel{
			ModelID:   "ctx-32k",
			ForwardID: "ctx-32k",
			Protocol:  llm.ProtocolCompletions,
			Info:      llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 32000, MaxOutputTokens: 8192},
		}}, funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
			if err := req.CheckInputBudget(); err != nil {
				return llm.Response{}, err
			}
			raw, _ := json.Marshal(map[string]any{
				"events": []map[string]any{{
					"title":   "Escaped Fit",
					"pool":    "hot",
					"rowRefs": []string{"R1"},
					"facts":   []string{"Passed CheckInputBudget"},
				}},
				"omittedTopClusters": []map[string]any{},
			})
			return llm.Response{Status: "completed", Text: string(raw)}, nil
		}), ws, nil, nil)

		outEsc, err := svcEsc.Reduce(adminCtx, analyze.ReduceInput{
			Table:           escapedTable,
			Prompt:          "Synthesize",
			GroupByField:    "Group",
			WeightField:     "Weight",
			TopClusterAudit: new(1),
		})
		if err != nil {
			t.Fatalf("escaped Reduce failed: %v", err)
		}
		if !outEsc.Coverage.Consolidated || outEsc.Coverage.TruncatedRows != 1 {
			t.Fatalf("expected consolidated=true truncatedRows=1 on escaped title, got %+v", outEsc.Coverage)
		}

		multiTable := "/collections/Test/ReviewM6_50ClustersAudit"
		bodyMulti := fmt.Sprintf(`{
			"path": %q,
			"fields": [
				{"name": "Topic", "kind": "text", "primary": true},
				{"name": "Body", "kind": "text"},
				{"name": "Group", "kind": "text"},
				{"name": "Weight", "kind": "number", "config": {"format": "integer"}}
			]
		}`, multiTable)
		if res, err := ws.CreateTable(adminCtx, jsontext.Value(bodyMulti), ""); err != nil || res.Status != "committed" {
			t.Fatalf("CreateTable multi: %+v %v", res, err)
		}
		rows50 := make([]map[string]any, 0, 50)
		title60 := strings.Repeat("数据", 60)
		for i := range 50 {
			b := "normal detail"
			if i == 0 {
				b = strings.Repeat("x", 30000) + " LASTDETAIL"
			}
			rows50 = append(rows50, map[string]any{
				"Topic":  title60,
				"Body":   b,
				"Group":  fmt.Sprintf("Group%02d", i),
				"Weight": 100 - i,
			})
		}
		mustInsertRows(t, adminCtx, ws, multiTable, rows50)

		var sawLastDetail atomic.Bool
		svcMulti := analyze.New(nil, fixedModels{resolved: llm.ResolvedModel{
			ModelID:   "ctx-32k",
			ForwardID: "ctx-32k",
			Protocol:  llm.ProtocolCompletions,
			Info:      llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 32000, MaxOutputTokens: 8192},
		}}, funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
			if err := req.CheckInputBudget(); err != nil {
				return llm.Response{}, err
			}
			txt := req.Messages[0].Text()
			if strings.Contains(txt, "LASTDETAIL") {
				sawLastDetail.Store(true)
			}
			if strings.Contains(txt, "STAGE1_CANDIDATES:") {
				cands := extractHandles(txt, reCandidateHandle)
				raw, _ := json.Marshal(map[string]any{
					"events": []map[string]any{{
						"title":         "Top Event",
						"pool":          "hot",
						"candidateRefs": cands[:min(2, len(cands))],
						"facts":         []string{"Saw full body"},
					}},
					"omittedTopClusters": []map[string]any{},
				})
				return llm.Response{Status: "completed", Text: string(raw)}, nil
			}
			rowRefs := extractHandles(txt, reRowHandle)
			raw, _ := json.Marshal(map[string]any{
				"candidates": []map[string]any{{
					"pool":     "hot",
					"title":    "Cand " + rowRefs[0],
					"rowRefs":  rowRefs[:1],
					"keyFacts": []string{"Fact"},
				}},
			})
			return llm.Response{Status: "completed", Text: string(raw)}, nil
		}), ws, nil, nil)

		outMulti, err := svcMulti.Reduce(adminCtx, analyze.ReduceInput{
			Table:           multiTable,
			Prompt:          "Synthesize",
			GroupByField:    "Group",
			WeightField:     "Weight",
			TopClusterAudit: new(50),
		})
		if err != nil {
			t.Fatalf("multi 50-cluster Reduce failed: %v", err)
		}
		if outMulti.Coverage.TruncatedRows != 0 || !outMulti.Coverage.Complete {
			t.Fatalf("expected truncatedRows=0 complete=true with topClusterAudit=50 in multi-batch Stage 1, got %+v", outMulti.Coverage)
		}
		if !sawLastDetail.Load() {
			t.Fatalf("Stage 1 batch dropped LASTDETAIL due to final audit reserve")
		}
	})
}

func TestAnalyzeReduceV08_ReviewR2_ColonAtSessionIDsInM2AndM4(t *testing.T) {
	t.Parallel()
	dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		ws := workspace.New(store, nil)
		ch, err := store.EnsureChannel(t.Context(), "wechat", "v08-r2-colon-at")
		if err != nil {
			t.Fatalf("EnsureChannel: %v", err)
		}

		tablePath := "/collections/Test/ReviewR2_ColonAt"
		body := fmt.Sprintf(`{
			"path": %q,
			"fields": [
				{"name": "Topic", "kind": "text", "primary": true},
				{"name": "Body", "kind": "text"},
				{"name": "Group", "kind": "session"},
				{"name": "Weight", "kind": "number", "config": {"format": "integer"}},
				{"name": "message", "kind": "message"}
			]
		}`, tablePath)
		if res, err := ws.CreateTable(adminCtx, jsontext.Value(body), ""); err != nil || res.Status != "committed" {
			t.Fatalf("CreateTable: %+v %v", res, err)
		}

		const rawSessionID = "room:1@group"
		const rawMsgID = "msg:42@group"
		unescapedMsgURI := fmt.Sprintf("morning://channels/%s/sessions/%s/messages/%s", ch.ID, rawSessionID, rawMsgID)
		if _, err := uri.ParseMessageURI(unescapedMsgURI); err != nil {
			t.Fatalf("ParseMessageURI(%q) unexpectedly failed: %v", unescapedMsgURI, err)
		}
		canonicalSession1 := uri.FormatSessionURI(string(ch.ID), rawSessionID)
		canonicalSession2 := uri.FormatSessionURI(string(ch.ID), "room:2@group")
		anchor1 := uri.FormatMessageURI(string(ch.ID), rawSessionID, "a1")
		anchor2 := uri.FormatMessageURI(string(ch.ID), "room:2@group", "a2")
		const httpsURL = "https://example.com/docs/42?q=x"
		const zhCorrection = "更正为12毫秒"
		mixedLine := "详情见" + unescapedMsgURI + "，" + zhCorrection + "，文档见" + httpsURL + "。"

		mustInsertRows(t, adminCtx, ws, tablePath, []map[string]any{
			{
				"Topic":   "WeCom Room Thread",
				"Body":    mixedLine,
				"Group":   canonicalSession1,
				"Weight":  8,
				"message": anchor1,
			},
			{
				"Topic":   "Secondary Room",
				"Body":    "notes",
				"Group":   canonicalSession2,
				"Weight":  4,
				"message": anchor2,
			},
		})

		var seenPrompt string
		llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
			seenPrompt = req.Messages[0].Text()
			raw, _ := json.Marshal(map[string]any{
				"events": []map[string]any{{
					"title":   "Room Event",
					"pool":    "hot",
					"rowRefs": []string{"R1"},
					"facts":   []string{mixedLine},
				}},
				"omittedTopClusters": []map[string]any{{
					"clusterRef": "C2",
					"reason":     mixedLine,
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
			GroupByField:    "Group",
			WeightField:     "Weight",
			TopClusterAudit: new(2),
		})
		if err != nil {
			t.Fatalf("Reduce failed: %v", err)
		}
		if strings.Contains(seenPrompt, "morning://") {
			t.Fatalf("prompt leaked unescaped morning:// URI:\n%s", seenPrompt)
		}
		if !strings.Contains(seenPrompt, zhCorrection) || !strings.Contains(seenPrompt, httpsURL) {
			t.Fatalf("prompt lost Chinese correction or HTTPS URL:\n%s", seenPrompt)
		}
		if strings.Contains(seenPrompt, "%3A") || strings.Contains(seenPrompt, "%40") {
			t.Fatalf("prompt showed percent-encoded session ID instead of decoded room:1@group:\n%s", seenPrompt)
		}
		if !strings.Contains(seenPrompt, "[Group: "+rawSessionID+"]") || !strings.Contains(seenPrompt, "(Group: "+rawSessionID+")") {
			t.Fatalf("expected decoded session ID %q in cluster header and TOP_CLUSTERS_TO_AUDIT:\n%s", rawSessionID, seenPrompt)
		}
		if len(out.Events) != 1 {
			t.Fatalf("expected 1 event, got %d", len(out.Events))
		}
		if strings.Contains(out.Events[0].Facts[0], "morning://") || !strings.Contains(out.Events[0].Facts[0], zhCorrection) || !strings.Contains(out.Events[0].Facts[0], httpsURL) {
			t.Fatalf("event fact leaked URI or lost prose: %q", out.Events[0].Facts[0])
		}
		if len(out.Events[0].ClusterKeys) != 1 || out.Events[0].ClusterKeys[0] != canonicalSession1 {
			t.Fatalf("expected canonical clusterKey %q, got %+v", canonicalSession1, out.Events[0].ClusterKeys)
		}
		if !slices.Contains(out.Events[0].Evidence, anchor1) {
			t.Fatalf("host evidence missing anchor1 %q: %+v", anchor1, out.Events[0].Evidence)
		}
		if len(out.OmittedTopClusters) != 1 {
			t.Fatalf("expected 1 omitted cluster, got %+v", out.OmittedTopClusters)
		}
		if strings.Contains(out.OmittedTopClusters[0].Reason, "morning://") || !strings.Contains(out.OmittedTopClusters[0].Reason, zhCorrection) || !strings.Contains(out.OmittedTopClusters[0].Reason, httpsURL) {
			t.Fatalf("omitted reason leaked URI or lost prose: %q", out.OmittedTopClusters[0].Reason)
		}
		if out.OmittedTopClusters[0].AnchorURI != anchor2 {
			t.Fatalf("omitted anchorURI = %q, want %q", out.OmittedTopClusters[0].AnchorURI, anchor2)
		}
	})
}

func TestAnalyzeReduceV08_FinalGateM1_WorkflowBatchPanicCountsFailure(t *testing.T) {
	t.Parallel()
	dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		ws := workspace.New(store, nil)
		tablePath := "/collections/Test/FinalGateM1_FlowPanic"
		body := fmt.Sprintf(`{
			"path": %q,
			"fields": [
				{"name": "Topic", "kind": "text", "primary": true},
				{"name": "Body", "kind": "text"}
			]
		}`, tablePath)
		if res, err := ws.CreateTable(adminCtx, jsontext.Value(body), ""); err != nil || res.Status != "committed" {
			t.Fatalf("CreateTable: %+v %v", res, err)
		}

		pad := strings.Repeat("alpha beta gamma delta ", 35)
		rows := make([]map[string]any, 0, 24)
		for i := range 24 {
			rows = append(rows, map[string]any{
				"Topic": fmt.Sprintf("Item %02d", i+1),
				"Body":  pad,
			})
		}
		mustInsertRows(t, adminCtx, ws, tablePath, rows)

		var panickedOnce atomic.Bool
		llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
			txt := req.Messages[0].Text()
			if strings.Contains(txt, "STAGE1_CANDIDATES:") {
				cands := extractHandles(txt, reCandidateHandle)
				raw, _ := json.Marshal(map[string]any{
					"events": []map[string]any{{
						"title":         "Surviving Batches Event",
						"pool":          "hot",
						"candidateRefs": cands[:min(2, len(cands))],
						"facts":         []string{"Built from surviving batches"},
					}},
					"omittedTopClusters": []map[string]any{},
				})
				return llm.Response{Status: "completed", Text: string(raw)}, nil
			}
			if panickedOnce.CompareAndSwap(false, true) {
				panic("injected stage1 batch panic")
			}
			rowRefs := extractHandles(txt, reRowHandle)
			raw, _ := json.Marshal(map[string]any{
				"candidates": []map[string]any{{
					"pool":     "hot",
					"title":    "Batch " + rowRefs[0],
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
		svc.SetChunkBudget(1200)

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
				Table:  tablePath,
				Prompt: "Synthesize",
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
		if out.Coverage.BatchCount < 3 {
			t.Fatalf("expected >=3 batches, got %d", out.Coverage.BatchCount)
		}
		if out.Coverage.FailedBatches != 1 || out.Coverage.FailedRowCount <= 0 || out.Coverage.Complete {
			t.Fatalf("panicking workflow Stage 1 batch must report failedBatches=1 failedRowCount>0 complete=false, got %+v", out.Coverage)
		}
	})
}
