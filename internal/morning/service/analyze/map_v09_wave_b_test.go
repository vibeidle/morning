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
	"time"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/analyze"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/internal/morning/transcript"
	"github.com/vibeidle/morning/internal/workflow"
	wfdb "github.com/vibeidle/morning/internal/workflow/db"
	execution "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

type countingLedgerChannels struct {
	mu       sync.Mutex
	ch       model.Channel
	sessions map[string]model.Session
	msgs     map[string][]model.Message
	listFn   func(ctx context.Context, sessionID string, q model.MessageQuery) (model.MessagePage, error)
	calls    atomic.Int32
}

func (c *countingLedgerChannels) GetChannel(_ context.Context, _ string) (model.Channel, error) {
	return c.ch, nil
}

func (c *countingLedgerChannels) GetSession(_ context.Context, _ base.ChannelID, key string) (model.Session, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if s, ok := c.sessions[key]; ok {
		return s, nil
	}
	return model.Session{ID: key, ChannelID: c.ch.ID, Name: key}, nil
}

func (c *countingLedgerChannels) ListMessages(ctx context.Context, _ base.ChannelID, q model.MessageQuery) (model.MessagePage, error) {
	c.calls.Add(1)
	if c.listFn != nil {
		return c.listFn(ctx, q.SessionID, q)
	}
	c.mu.Lock()
	all := slices.Clone(c.msgs[q.SessionID])
	c.mu.Unlock()

	var startT, endT time.Time
	if q.Start != "" {
		startT, _ = time.Parse(time.RFC3339Nano, q.Start)
	}
	if q.End != "" {
		endT, _ = time.Parse(time.RFC3339Nano, q.End)
	}
	var items []model.Message
	for _, m := range all {
		if !startT.IsZero() && m.Time.Before(startT) {
			continue
		}
		if !endT.IsZero() && !m.Time.Before(endT) {
			continue
		}
		items = append(items, m)
	}
	return model.MessagePage{Items: items}, nil
}

func createLegacy7ColLedgerTable(t *testing.T, ctx context.Context, ws *workspace.Service, path string) {
	t.Helper()
	body := fmt.Sprintf(`{
		"path": %q,
		"fields": [
			{"name": "topic", "kind": "text", "primary": true},
			{"name": "start", "kind": "date", "config": {"withTime": false}},
			{"name": "end", "kind": "date", "config": {"withTime": false}},
			{"name": "reportPath", "kind": "text"},
			{"name": "messageCount", "kind": "number", "config": {"format": "integer"}},
			{"name": "runID", "kind": "text"},
			{"name": "notes", "kind": "text"}
		]
	}`, path)
	if res, err := ws.CreateTable(ctx, jsontext.Value(body), ""); err != nil || res.Status != "committed" {
		t.Fatalf("CreateTable legacy ledger %s: %+v %v", path, res, err)
	}
}

func createPerspectiveTable(t *testing.T, ctx context.Context, ws *workspace.Service, path string) base.WorkspaceNodeID {
	t.Helper()
	body := fmt.Sprintf(`{
		"path": %q,
		"fields": [
			{"name": "Topic", "kind": "text", "primary": true},
			{"name": "讨论日期", "kind": "date", "config": {"withTime": false}},
			{"name": "message", "kind": "message"}
		]
	}`, path)
	res, err := ws.CreateTable(ctx, jsontext.Value(body), "")
	if err != nil || res.Status != "committed" {
		t.Fatalf("CreateTable %s: %+v %v", path, res, err)
	}
	targetJSON, _ := json.Marshal(path)
	schemaPage, err := ws.TableSchema(ctx, targetJSON, jsontext.Value(`{}`))
	if err != nil {
		t.Fatalf("TableSchema %s: %v", path, err)
	}
	return schemaPage.Table.ID
}

func TestAnalyzeMapV09WaveB_ACB1_IsolationFastPathEmptyGuardAndUntrackedWarning(t *testing.T) {
	t.Parallel()

	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		ws := workspace.New(store, nil)
		ch, err := store.EnsureChannel(t.Context(), "wechat", "v09-wb-acb1")
		if err != nil {
			t.Fatal(err)
		}

		ledgerPath := "/collections/WeChat/V09B/分析台账"
		createLegacy7ColLedgerTable(t, adminCtx, ws, ledgerPath)
		topicsTable := "/collections/WeChat/V09B/讨论主题"
		sentimentTable := "/collections/WeChat/V09B/情绪评估"
		topicsID := createPerspectiveTable(t, adminCtx, ws, topicsTable)
		sentimentID := createPerspectiveTable(t, adminCtx, ws, sentimentTable)

		msgsA := []model.Message{
			{ChannelID: ch.ID, SessionID: "sess_A", ID: "a1", Time: time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC), SenderID: "u1", SenderName: "Alice", Type: "text", Content: "Session A day 23"},
			{ChannelID: ch.ID, SessionID: "sess_A", ID: "a2", Time: time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC), SenderID: "u2", SenderName: "Bob", Type: "text", Content: "Session A day 26"},
			{ChannelID: ch.ID, SessionID: "sess_A", ID: "a3", Time: time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC), SenderID: "u1", SenderName: "Alice", Type: "text", Content: "Session A day 29"},
		}
		msgsB := []model.Message{
			{ChannelID: ch.ID, SessionID: "sess_B", ID: "b1", Time: time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC), SenderID: "u3", SenderName: "Carol", Type: "text", Content: "Session B day 25"},
		}
		chStub := &countingLedgerChannels{
			ch: ch,
			msgs: map[string][]model.Message{
				"sess_A": msgsA,
				"sess_B": msgsB,
			},
		}
		var llmCalls atomic.Int32
		llmStub := funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
			llmCalls.Add(1)
			raw, _ := json.Marshal(map[string]any{
				"chunkSummary": "Extracted item.",
				"items":        []map[string]any{{"Topic": fmt.Sprintf("Topic %d", llmCalls.Load()), "message": "⟦1⟧"}},
			})
			return llm.Response{Status: "completed", Text: string(raw)}, nil
		})

		svc := analyze.New(chStub, stubModels{}, llmStub, ws, nil, nil)
		svc.SetRangeFetchPolicy(transcript.RangeFetchPolicy{
			Now: func() time.Time { return time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC) },
		})

		outTopics, err := svc.Map(adminCtx, analyze.MapInput{
			ChannelID: ch.ID,
			SessionID: "sess_A",
			Start:     "2026-12-23",
			End:       "2026-12-29",
			Timezone:  "UTC",
			Prompt:    "Extract topics",
			Table:     topicsTable,
			Ledger:    ledgerPath,
			Set:       map[string]any{"讨论日期": "$anchor.date"},
		})
		if err != nil {
			t.Fatalf("Map topics failed: %v", err)
		}
		if outTopics.Incremental == nil || outTopics.Incremental.Skipped || !outTopics.Incremental.LedgerUpdated {
			t.Fatalf("expected topics ledger updated and not skipped, got %+v", outTopics.Incremental)
		}
		if outTopics.Incremental.LedgerKey.TableID != string(topicsID) || outTopics.Incremental.LedgerKey.SessionID != "sess_A" {
			t.Fatalf("unexpected topics ledgerKey: %+v", outTopics.Incremental.LedgerKey)
		}

		outSent, err := svc.Map(adminCtx, analyze.MapInput{
			ChannelID: ch.ID,
			SessionID: "sess_A",
			Start:     "2026-12-23",
			End:       "2026-12-29",
			Timezone:  "UTC",
			Prompt:    "Extract sentiment",
			Table:     sentimentTable,
			Ledger:    ledgerPath,
			Set:       map[string]any{"讨论日期": "$anchor.date"},
		})
		if err != nil {
			t.Fatalf("Map sentiment failed: %v", err)
		}
		if outSent.Incremental == nil || outSent.Incremental.Skipped || !outSent.Incremental.LedgerUpdated {
			t.Fatalf("perspective isolation failed: sentiment table must NOT reuse topics coverage, got %+v", outSent.Incremental)
		}
		if outSent.Incremental.LedgerKey.TableID != string(sentimentID) {
			t.Fatalf("unexpected sentiment ledgerKey: %+v", outSent.Incremental.LedgerKey)
		}

		outSessB, err := svc.Map(adminCtx, analyze.MapInput{
			ChannelID: ch.ID,
			SessionID: "sess_B",
			Start:     "2026-12-23",
			End:       "2026-12-29",
			Timezone:  "UTC",
			Prompt:    "Extract topics for session B",
			Table:     topicsTable,
			Ledger:    ledgerPath,
			Set:       map[string]any{"讨论日期": "$anchor.date"},
		})
		if err != nil {
			t.Fatalf("Map sess_B failed: %v", err)
		}
		if outSessB.Incremental == nil || outSessB.Incremental.Skipped || !outSessB.Incremental.LedgerUpdated {
			t.Fatalf("session isolation failed: sess_B must NOT reuse sess_A coverage, got %+v", outSessB.Incremental)
		}

		ledgerTargetJSON, _ := json.Marshal(ledgerPath)
		ledgerRows, err := ws.Rows(adminCtx, ledgerTargetJSON, jsontext.Value(`{"keys":"name","compact":false}`))
		if err != nil || len(ledgerRows.Items) != 3 {
			t.Fatalf("expected 3 isolated ledger rows (topics/A, sentiment/A, topics/B), got len=%d err=%v", len(ledgerRows.Items), err)
		}

		fetchBefore := chStub.calls.Load()
		llmBefore := llmCalls.Load()
		collector := model.NewRunCollector()
		ctxWithCol := model.WithRunCollector(adminCtx, collector)
		outSkip, err := svc.Map(ctxWithCol, analyze.MapInput{
			ChannelID: ch.ID,
			SessionID: "sess_A",
			Start:     "2026-12-24",
			End:       "2026-12-28",
			Timezone:  "UTC",
			Prompt:    "Extract topics",
			Table:     topicsTable,
			Ledger:    ledgerPath,
			Set:       map[string]any{"讨论日期": "$anchor.date"},
		})
		if err != nil {
			t.Fatalf("fast-path skip Map failed: %v", err)
		}
		if chStub.calls.Load() != fetchBefore || llmCalls.Load() != llmBefore {
			t.Fatalf("fast-path skip must make 0 channel fetches and 0 LLM calls; fetch delta=%d llm delta=%d", chStub.calls.Load()-fetchBefore, llmCalls.Load()-llmBefore)
		}
		if outSkip.Incremental == nil || !outSkip.Incremental.Skipped || outSkip.Incremental.LedgerUpdated {
			t.Fatalf("expected skipped=true ledgerUpdated=false, got %+v", outSkip.Incremental)
		}
		if len(outSkip.Incremental.ReusedRanges) == 0 || len(outSkip.Incremental.MappedRanges) != 0 {
			t.Fatalf("expected reusedRanges non-empty and mappedRanges empty, got %+v", outSkip.Incremental)
		}
		if outSkip.TotalRows != nil || outSkip.InsertedRows != nil || outSkip.UpdatedRows != nil || len(outSkip.TopSenders) != 0 || len(outSkip.FieldStats) != 0 {
			t.Fatalf("fast-path skip must omit totalRows/insertedRows/topSenders/fieldStats, got %+v", outSkip)
		}
		if outs := collector.Outputs(); len(outs) != 1 || outs[0].NodeID != topicsID {
			t.Fatalf("fast-path skip must still RecordTableTarget, got %+v", outs)
		}

		topicsTargetJSON, _ := json.Marshal(topicsTable)
		delRes, err := ws.Delete(adminCtx, topicsTargetJSON, jsontext.Value(`{"filter":{"all":true},"maxRows":100}`), "")
		if err != nil || delRes.Status != "committed" {
			t.Fatalf("delete all rows in topicsTable: %+v %v", delRes, err)
		}
		outEmptyGuard, err := svc.Map(adminCtx, analyze.MapInput{
			ChannelID: ch.ID,
			SessionID: "sess_A",
			Start:     "2026-12-24",
			End:       "2026-12-28",
			Timezone:  "UTC",
			Prompt:    "Extract topics after table cleared",
			Table:     topicsTable,
			Ledger:    ledgerPath,
			Set:       map[string]any{"讨论日期": "$anchor.date"},
		})
		if err != nil {
			t.Fatalf("empty table guard Map failed: %v", err)
		}
		if outEmptyGuard.Incremental == nil || outEmptyGuard.Incremental.Skipped || !outEmptyGuard.Incremental.IgnoredEmptyTable {
			t.Fatalf("expected ignoredEmptyTable=true and skipped=false after clearing target table, got %+v", outEmptyGuard.Incremental)
		}

		legacyNonEmpty := "/collections/WeChat/V09B/LegacyNonEmpty"
		createPerspectiveTable(t, adminCtx, ws, legacyNonEmpty)
		mustInsertRows(t, adminCtx, ws, legacyNonEmpty, []map[string]any{
			{"Topic": "Pre-existing row", "讨论日期": "2026-12-25"},
		})
		outUntracked, err := svc.Map(adminCtx, analyze.MapInput{
			ChannelID: ch.ID,
			SessionID: "sess_A",
			Start:     "2026-12-24",
			End:       "2026-12-28",
			Timezone:  "UTC",
			Prompt:    "Extract topics into untracked table",
			Table:     legacyNonEmpty,
			Ledger:    ledgerPath,
			Set:       map[string]any{"讨论日期": "$anchor.date"},
		})
		if err != nil {
			t.Fatalf("untracked table Map failed: %v", err)
		}
		if outUntracked.Incremental == nil || outUntracked.Incremental.LedgerWarning != "table_has_untracked_rows" {
			t.Fatalf("expected ledgerWarning=table_has_untracked_rows, got %+v", outUntracked.Incremental)
		}

		badLedger := "/collections/WeChat/V09B/BadSchemaLedger"
		badLedgerBody := fmt.Sprintf(`{
			"path": %q,
			"fields": [
				{"name": "runID", "kind": "text", "primary": true},
				{"name": "tableID", "kind": "text"},
				{"name": "channelID", "kind": "text"},
				{"name": "sessionID", "kind": "text"},
				{"name": "coverageRanges", "kind": "number"}
			]
		}`, badLedger)
		if res, cErr := ws.CreateTable(adminCtx, jsontext.Value(badLedgerBody), ""); cErr != nil || res.Status != "committed" {
			t.Fatalf("CreateTable bad ledger: %+v %v", res, cErr)
		}
		outBadLedger, err := svc.Map(adminCtx, analyze.MapInput{
			ChannelID: ch.ID,
			SessionID: "sess_A",
			Start:     "2026-12-24",
			End:       "2026-12-28",
			Timezone:  "UTC",
			Prompt:    "Extract with incompatible ledger schema",
			Table:     topicsTable,
			Ledger:    badLedger,
			Set:       map[string]any{"讨论日期": "$anchor.date"},
		})
		if err != nil {
			t.Fatalf("incompatible ledger schema must NOT fail Map, got %v", err)
		}
		if outBadLedger.Incremental == nil || outBadLedger.Incremental.Skipped || outBadLedger.Incremental.LedgerUpdated || outBadLedger.Incremental.LedgerWarning == "" {
			t.Fatalf("expected graceful degradation with ledgerWarning and ledgerUpdated=false, got %+v", outBadLedger.Incremental)
		}
	})
}

func TestAnalyzeMapV09WaveB_ACB2_TodayTruncationPointGapPoisonNoPermanentForceAndValidation(t *testing.T) {
	t.Parallel()

	t.Run("today_end_truncation_adjacent_days_and_force", func(t *testing.T) {
		t.Parallel()
		dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
			ws := workspace.New(store, nil)
			ch, err := store.EnsureChannel(t.Context(), "wechat", "v09-wb-s1s2")
			if err != nil {
				t.Fatal(err)
			}

			ledgerPath := "/collections/WeChat/V09B/S1S2Ledger"
			createLegacy7ColLedgerTable(t, adminCtx, ws, ledgerPath)
			tablePath := "/collections/WeChat/V09B/S1S2Topics"
			createPerspectiveTable(t, adminCtx, ws, tablePath)

			shanghai, _ := time.LoadLocation("Asia/Shanghai")
			nowTime := time.Date(2026, 12, 30, 16, 0, 0, 0, shanghai)
			var nowMu sync.Mutex
			getNow := func() time.Time {
				nowMu.Lock()
				defer nowMu.Unlock()
				return nowTime
			}

			chStub := &countingLedgerChannels{
				ch: ch,
				msgs: map[string][]model.Message{
					"s_today": {
						{ChannelID: ch.ID, SessionID: "s_today", ID: "d23_1", Time: time.Date(2026, 12, 23, 12, 0, 0, 0, shanghai), SenderID: "u1", SenderName: "Alice", Type: "text", Content: "Dec 23 msg"},
						{ChannelID: ch.ID, SessionID: "s_today", ID: "d24_1", Time: time.Date(2026, 12, 24, 12, 0, 0, 0, shanghai), SenderID: "u1", SenderName: "Alice", Type: "text", Content: "Dec 24 msg"},
						{ChannelID: ch.ID, SessionID: "s_today", ID: "d30_1", Time: time.Date(2026, 12, 30, 10, 0, 0, 0, shanghai), SenderID: "u1", SenderName: "Alice", Type: "text", Content: "Dec 30 morning 1"},
						{ChannelID: ch.ID, SessionID: "s_today", ID: "d30_2", Time: time.Date(2026, 12, 30, 15, 0, 0, 0, shanghai), SenderID: "u2", SenderName: "Bob", Type: "text", Content: "Dec 30 afternoon 1"},
					},
				},
			}
			var mu sync.Mutex
			var seenPrompts []string
			llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
				mu.Lock()
				seenPrompts = append(seenPrompts, req.Messages[0].Text())
				mu.Unlock()
				raw, _ := json.Marshal(map[string]any{
					"chunkSummary": "Extracted.",
					"items":        []map[string]any{{"Topic": "T", "message": "⟦1⟧"}},
				})
				return llm.Response{Status: "completed", Text: string(raw)}, nil
			})
			svc := analyze.New(chStub, stubModels{}, llmStub, ws, nil, nil)
			svc.SetRangeFetchPolicy(transcript.RangeFetchPolicy{Now: getNow})

			out1, err := svc.Map(adminCtx, analyze.MapInput{
				ChannelID: ch.ID, SessionID: "s_today", Start: "2026-12-30", End: "2026-12-30", Timezone: "Asia/Shanghai",
				Prompt: "Extract", Table: tablePath, Ledger: ledgerPath, Set: map[string]any{"讨论日期": "$anchor.date"},
			})
			if err != nil || out1.Incremental == nil || !out1.Incremental.LedgerUpdated {
				t.Fatalf("today pass1 failed: err=%v inc=%+v", err, out1.Incremental)
			}

			chStub.mu.Lock()
			chStub.msgs["s_today"] = append(chStub.msgs["s_today"],
				model.Message{ChannelID: ch.ID, SessionID: "s_today", ID: "d30_3", Time: time.Date(2026, 12, 30, 17, 0, 0, 0, shanghai), SenderID: "u1", SenderName: "Alice", Type: "text", Content: "Dec 30 evening A"},
				model.Message{ChannelID: ch.ID, SessionID: "s_today", ID: "d30_4", Time: time.Date(2026, 12, 30, 18, 0, 0, 0, shanghai), SenderID: "u2", SenderName: "Bob", Type: "text", Content: "Dec 30 evening B"},
				model.Message{ChannelID: ch.ID, SessionID: "s_today", ID: "d30_5", Time: time.Date(2026, 12, 30, 19, 0, 0, 0, shanghai), SenderID: "u3", SenderName: "Carol", Type: "text", Content: "Dec 30 evening C"},
			)
			chStub.mu.Unlock()
			nowMu.Lock()
			nowTime = time.Date(2026, 12, 30, 20, 0, 0, 0, shanghai)
			nowMu.Unlock()

			seenPrompts = nil
			out2, err := svc.Map(adminCtx, analyze.MapInput{
				ChannelID: ch.ID, SessionID: "s_today", Start: "2026-12-30", End: "2026-12-30", Timezone: "Asia/Shanghai",
				Prompt: "Extract", Table: tablePath, Ledger: ledgerPath, Set: map[string]any{"讨论日期": "$anchor.date"},
			})
			if err != nil {
				t.Fatalf("today pass2 failed: %v", err)
			}
			if out2.Incremental == nil || out2.Incremental.Skipped {
				t.Fatalf("today pass2 must NOT skip when new evening messages arrived, got %+v", out2.Incremental)
			}
			if out2.Stats.TotalMessages != 3 {
				t.Fatalf("today pass2 must fetch ONLY the 3 new messages, got TotalMessages=%d", out2.Stats.TotalMessages)
			}

			if _, err := svc.Map(adminCtx, analyze.MapInput{
				ChannelID: ch.ID, SessionID: "s_today", Start: "2026-12-23", End: "2026-12-23", Timezone: "Asia/Shanghai",
				Prompt: "Extract", Table: tablePath, Ledger: ledgerPath, Set: map[string]any{"讨论日期": "$anchor.date"},
			}); err != nil {
				t.Fatalf("day 23 Map failed: %v", err)
			}
			if _, err := svc.Map(adminCtx, analyze.MapInput{
				ChannelID: ch.ID, SessionID: "s_today", Start: "2026-12-24", End: "2026-12-24", Timezone: "Asia/Shanghai",
				Prompt: "Extract", Table: tablePath, Ledger: ledgerPath, Set: map[string]any{"讨论日期": "$anchor.date"},
			}); err != nil {
				t.Fatalf("day 24 Map failed: %v", err)
			}
			outMerged, err := svc.Map(adminCtx, analyze.MapInput{
				ChannelID: ch.ID, SessionID: "s_today", Start: "2026-12-23", End: "2026-12-24", Timezone: "Asia/Shanghai",
				Prompt: "Extract", Table: tablePath, Ledger: ledgerPath, Set: map[string]any{"讨论日期": "$anchor.date"},
			})
			if err != nil || outMerged.Incremental == nil || !outMerged.Incremental.Skipped {
				t.Fatalf("adjacent covered days [12/23]+[12/24] must merge seamlessly to skipped=true, got err=%v inc=%+v", err, outMerged.Incremental)
			}

			outForce, err := svc.Map(adminCtx, analyze.MapInput{
				ChannelID: ch.ID, SessionID: "s_today", Start: "2026-12-23", End: "2026-12-24", Timezone: "Asia/Shanghai",
				Prompt: "Extract", Table: tablePath, Ledger: ledgerPath, Force: true, Set: map[string]any{"讨论日期": "$anchor.date"},
			})
			if err != nil || outForce.Incremental == nil || outForce.Incremental.Skipped || outForce.Stats.TotalMessages != 2 {
				t.Fatalf("force=true must re-extract full 2 messages, got err=%v stats=%+v inc=%+v", err, outForce.Stats, outForce.Incremental)
			}
		})
	})

	t.Run("point_gap_and_poison_leaf_retried_without_permanent", func(t *testing.T) {
		t.Parallel()
		dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
			ws := workspace.New(store, nil)
			ch, err := store.EnsureChannel(t.Context(), "wechat", "v09-wb-s2s4")
			if err != nil {
				t.Fatal(err)
			}

			ledgerPath := "/collections/WeChat/V09B/S4Ledger"
			createLegacy7ColLedgerTable(t, adminCtx, ws, ledgerPath)
			tablePath := "/collections/WeChat/V09B/S4Topics"
			createPerspectiveTable(t, adminCtx, ws, tablePath)

			pad := strings.Repeat("long healthy discussion text ", 45)
			t0 := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
			msgs := []model.Message{
				{ChannelID: ch.ID, SessionID: "s_gap", ID: "m1", Time: t0, SenderID: "u1", SenderName: "Alice", Type: "text", Content: "Healthy chunk A " + pad},
				{ChannelID: ch.ID, SessionID: "s_gap", ID: "m2", Time: t0.Add(10 * time.Minute), SenderID: "u2", SenderName: "Bob", Type: "text", Content: "POISON_SINGLE_MSG " + pad},
				{ChannelID: ch.ID, SessionID: "s_gap", ID: "m3", Time: t0.Add(20 * time.Minute), SenderID: "u3", SenderName: "Carol", Type: "text", Content: "Healthy chunk C " + pad},
			}
			chStub := &countingLedgerChannels{ch: ch, msgs: map[string][]model.Message{"s_gap": msgs}}

			var poisonCalls atomic.Int32
			var healthyCalls atomic.Int32
			llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
				txt := req.Messages[0].Text()
				if strings.Contains(txt, "POISON_SINGLE_MSG") {
					poisonCalls.Add(1)
					return llm.Response{}, errors.ErrInvalidArgument.New("upstream HTTP 400 content policy filter")
				}
				healthyCalls.Add(1)
				raw, _ := json.Marshal(map[string]any{
					"chunkSummary": "Healthy.",
					"items":        []map[string]any{{"Topic": "Healthy", "message": "⟦1⟧"}},
				})
				return llm.Response{Status: "completed", Text: string(raw)}, nil
			})

			svc := analyze.New(chStub, stubModels{}, llmStub, ws, nil, nil)
			svc.SetChunkBudget(550)
			svc.SetRangeFetchPolicy(transcript.RangeFetchPolicy{
				Now: func() time.Time { return time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC) },
			})

			zeroOverlap := 0
			col := model.NewRunCollector()
			ctxCol := model.WithRunCollector(adminCtx, col)
			out1, err := svc.Map(ctxCol, analyze.MapInput{
				ChannelID: ch.ID, SessionID: "s_gap",
				Start: t0.Add(-time.Minute).Format(time.RFC3339), End: t0.Add(30 * time.Minute).Format(time.RFC3339),
				ContextOverlap: &zeroOverlap,
				Prompt:         "Extract", Table: tablePath, Ledger: ledgerPath, Set: map[string]any{"讨论日期": "$anchor.date"},
			})
			if err != nil {
				t.Fatalf("pass1 failed: %v", err)
			}
			if len(out1.FailedChunks) != 1 || out1.FailedChunks[0].Start != out1.FailedChunks[0].End {
				t.Fatalf("expected 1 single-point failed chunk (start==end), got %+v", out1.FailedChunks)
			}
			if out1.Incremental == nil || !out1.Incremental.LedgerUpdated {
				t.Fatalf("expected healthy segments persisted to ledger, got %+v", out1.Incremental)
			}

			healthyBefore := healthyCalls.Load()
			poisonBefore := poisonCalls.Load()
			out2, err := svc.Map(ctxCol, analyze.MapInput{
				ChannelID: ch.ID, SessionID: "s_gap",
				Start: t0.Add(-time.Minute).Format(time.RFC3339), End: t0.Add(30 * time.Minute).Format(time.RFC3339),
				ContextOverlap: &zeroOverlap,
				Prompt:         "Extract", Table: tablePath, Ledger: ledgerPath, Set: map[string]any{"讨论日期": "$anchor.date"},
			})
			if err != nil {
				t.Fatalf("pass2 failed: %v", err)
			}
			if out2.Incremental == nil || out2.Incremental.Skipped {
				t.Fatalf("pass2 must retry single-point poison gap (not skipped), got %+v", out2.Incremental)
			}
			if healthyCalls.Load()-healthyBefore != 0 {
				t.Fatalf("already-covered healthy chunks must incur 0 LLM calls, got %d", healthyCalls.Load()-healthyBefore)
			}
			if poisonCalls.Load()-poisonBefore != 1 {
				t.Fatalf("poison leaf must incur exactly 1 retry LLM call, got %d", poisonCalls.Load()-poisonBefore)
			}
			if len(out2.NetGaps) == 0 {
				t.Fatalf("failed poison leaf must remain visible in netGaps")
			}
		})
	})

	t.Run("validation_rejects_invalid_ledger_combinations_and_self_reference", func(t *testing.T) {
		t.Parallel()
		dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
			ws := workspace.New(store, nil)
			ch, err := store.EnsureChannel(t.Context(), "wechat", "v09-wb-val")
			if err != nil {
				t.Fatal(err)
			}

			ledgerPath := "/collections/WeChat/V09B/ValLedger"
			createLegacy7ColLedgerTable(t, adminCtx, ws, ledgerPath)
			tablePath := "/collections/WeChat/V09B/ValTopics"
			tableID := createPerspectiveTable(t, adminCtx, ws, tablePath)

			svc := analyze.New(
				&countingLedgerChannels{ch: ch},
				stubModels{},
				funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
					t.Fatalf("LLM must not be called on invalid ledger input")
					return llm.Response{}, nil
				}),
				ws, nil, nil,
			)

			cases := []struct {
				name string
				in   analyze.MapInput
			}{
				{
					name: "ledger_without_table",
					in:   analyze.MapInput{ChannelID: ch.ID, SessionID: "s1", Start: "2026-12-23", End: "2026-12-24", Prompt: "x", Ledger: ledgerPath},
				},
				{
					name: "ledger_with_grain",
					in:   analyze.MapInput{ChannelID: ch.ID, SessionID: "s1", Start: "2026-12-23", End: "2026-12-24", Prompt: "x", Table: tablePath, Grain: "day", Ledger: ledgerPath},
				},
				{
					name: "ledger_with_sessions",
					in:   analyze.MapInput{Sessions: []model.MapSessionRef{{ChannelID: ch.ID, SessionID: "s1"}}, Start: "2026-12-23", End: "2026-12-24", Prompt: "x", Table: tablePath, Ledger: ledgerPath},
				},
				{
					name: "ledger_with_startMsgID",
					in:   analyze.MapInput{ChannelID: ch.ID, SessionID: "s1", Start: "2026-12-23", End: "2026-12-24", StartMsgID: "m1", Prompt: "x", Table: tablePath, Ledger: ledgerPath},
				},
				{
					name: "ledger_with_afterMsgID",
					in:   analyze.MapInput{ChannelID: ch.ID, SessionID: "s1", Start: "2026-12-23", End: "2026-12-24", AfterMsgID: "m1", Prompt: "x", Table: tablePath, Ledger: ledgerPath},
				},
				{
					name: "ledger_with_endMsgID",
					in:   analyze.MapInput{ChannelID: ch.ID, SessionID: "s1", Start: "2026-12-23", End: "2026-12-24", EndMsgID: "m1", Prompt: "x", Table: tablePath, Ledger: ledgerPath},
				},
				{
					name: "self_reference_same_path",
					in:   analyze.MapInput{ChannelID: ch.ID, SessionID: "s1", Start: "2026-12-23", End: "2026-12-24", Prompt: "x", Table: tablePath, Ledger: tablePath},
				},
				{
					name: "self_reference_path_vs_nodeID",
					in:   analyze.MapInput{ChannelID: ch.ID, SessionID: "s1", Start: "2026-12-23", End: "2026-12-24", Prompt: "x", Table: tablePath, Ledger: string(tableID)},
				},
			}
			for _, tc := range cases {
				if _, err := svc.Map(adminCtx, tc.in); !errors.Is(err, errors.ErrInvalidArgument) {
					t.Fatalf("case %s: expected ErrInvalidArgument, got %v", tc.name, err)
				}
			}
		})
	})
}

func TestAnalyzeMapV09WaveB_ACB3_BudgetSuffixBackupMultiSubrangeStep4AndDateFilterReduce(t *testing.T) {
	t.Parallel()

	t.Run("budget_exhausted_suffix_backup_and_step4_backfill", func(t *testing.T) {
		t.Parallel()
		dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
			ws := workspace.New(store, nil)
			ch, err := store.EnsureChannel(t.Context(), "wechat", "v09-wb-acb3a")
			if err != nil {
				t.Fatal(err)
			}

			ledgerPath := "/collections/WeChat/V09B/ACB3Ledger"
			createLegacy7ColLedgerTable(t, adminCtx, ws, ledgerPath)
			tablePath := "/collections/WeChat/V09B/ACB3Topics"
			createPerspectiveTable(t, adminCtx, ws, tablePath)

			tStart := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
			tActual := time.Date(2026, 12, 20, 11, 0, 0, 0, time.UTC)
			tEnd := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

			fromBackupMode := true
			budgetExhaustedMode := false
			var fetchedQueries []model.MessageQuery
			chStub := &countingLedgerChannels{
				ch: ch,
				listFn: func(_ context.Context, sessID string, q model.MessageQuery) (model.MessagePage, error) {
					fetchedQueries = append(fetchedQueries, q)
					if fromBackupMode {
						return model.MessagePage{
							FromBackup: true,
							Items: []model.Message{
								{ChannelID: ch.ID, SessionID: sessID, ID: "bk1", Time: tActual, SenderID: "u1", SenderName: "Alice", Type: "text", Content: "Backup message"},
							},
						}, nil
					}
					if budgetExhaustedMode && q.Before == "END" {
						return model.MessagePage{
							Items: []model.Message{
								{ChannelID: ch.ID, SessionID: sessID, ID: "m_suf1", Time: tActual, SenderID: "u1", SenderName: "Alice", Type: "text", Content: "At actualStart"},
								{ChannelID: ch.ID, SessionID: sessID, ID: "m_suf2", Time: tEnd.Add(-time.Minute), SenderID: "u2", SenderName: "Bob", Type: "text", Content: "Near end"},
							},
							Pagination: base.Pagination{HasMoreBefore: true, BeforeCursor: "page2"},
						}, nil
					}
					if budgetExhaustedMode {
						return model.MessagePage{}, errors.ErrUnavailable.New("transient stall")
					}
					return model.MessagePage{
						Items: []model.Message{
							{ChannelID: ch.ID, SessionID: sessID, ID: "m_pre", Time: tStart.Add(time.Minute), SenderID: "u1", SenderName: "Alice", Type: "text", Content: "Prefix message"},
							{ChannelID: ch.ID, SessionID: sessID, ID: "m_suf1", Time: tActual, SenderID: "u1", SenderName: "Alice", Type: "text", Content: "At actualStart boundary"},
						},
					}, nil
				},
			}

			llmStub := funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
				raw, _ := json.Marshal(map[string]any{
					"chunkSummary": "Extracted.",
					"items":        []map[string]any{{"Topic": "T", "message": "⟦1⟧"}},
				})
				return llm.Response{Status: "completed", Text: string(raw)}, nil
			})

			svc := analyze.New(chStub, stubModels{}, llmStub, ws, nil, nil)
			svc.SetRangeFetchPolicy(transcript.RangeFetchPolicy{
				Now:       func() time.Time { return time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC) },
				MaxBudget: 20 * time.Millisecond,
				Backoffs:  []time.Duration{50 * time.Millisecond},
			})

			outBackup, err := svc.Map(adminCtx, analyze.MapInput{
				ChannelID: ch.ID, SessionID: "s_b3",
				Start: tStart.Format(time.RFC3339), End: tEnd.Format(time.RFC3339),
				Prompt: "Extract", Table: tablePath, Ledger: ledgerPath, Set: map[string]any{"讨论日期": "$anchor.date"},
			})
			if err != nil {
				t.Fatalf("backup Map failed: %v", err)
			}
			if outBackup.Incremental == nil || outBackup.Incremental.LedgerUpdated {
				t.Fatalf("FromBackup=true must NOT record coverage in ledger, got %+v", outBackup.Incremental)
			}

			fromBackupMode = false
			budgetExhaustedMode = true
			outSuffix, err := svc.Map(adminCtx, analyze.MapInput{
				ChannelID: ch.ID, SessionID: "s_b3",
				Start: tStart.Format(time.RFC3339), End: tEnd.Format(time.RFC3339),
				Prompt: "Extract", Table: tablePath, Ledger: ledgerPath, Set: map[string]any{"讨论日期": "$anchor.date"},
			})
			if err != nil {
				t.Fatalf("suffix Map failed: %v", err)
			}
			if outSuffix.Incremental == nil || !outSuffix.Incremental.LedgerUpdated || len(outSuffix.Incremental.MappedRanges) != 1 {
				t.Fatalf("expected suffix coverage recorded, got %+v", outSuffix.Incremental)
			}
			wantSuffixStart := tActual.Add(time.Nanosecond).UTC().Format(time.RFC3339Nano)
			if outSuffix.Incremental.MappedRanges[0].Start != wantSuffixStart {
				t.Fatalf("suffix start = %q, want %q (actualStart + 1ns)", outSuffix.Incremental.MappedRanges[0].Start, wantSuffixStart)
			}

			budgetExhaustedMode = false
			fetchedQueries = nil
			outPrefix, err := svc.Map(adminCtx, analyze.MapInput{
				ChannelID: ch.ID, SessionID: "s_b3",
				Start: tStart.Format(time.RFC3339), End: tEnd.Format(time.RFC3339),
				Prompt: "Extract", Table: tablePath, Ledger: ledgerPath, Set: map[string]any{"讨论日期": "$anchor.date"},
			})
			if err != nil {
				t.Fatalf("prefix resume Map failed: %v", err)
			}
			if outPrefix.Incremental == nil || outPrefix.Incremental.Skipped || !outPrefix.Incremental.LedgerUpdated {
				t.Fatalf("expected prefix resume to execute and update ledger, got %+v", outPrefix.Incremental)
			}
			if len(fetchedQueries) == 0 {
				t.Fatalf("expected prefix resume to query channel")
			}
			qEnd, _ := time.Parse(time.RFC3339Nano, fetchedQueries[0].End)
			if qEnd.Before(tActual) {
				t.Fatalf("prefix resume query end %s must include actualStart %s", qEnd, tActual)
			}

			lk := outPrefix.Incremental.LedgerKey
			ledgerTargetJSON, _ := json.Marshal(ledgerPath)
			upsertBody, _ := json.Marshal(map[string]any{
				"match": []string{"runID", "tableID", "channelID", "sessionID"},
				"rows": []map[string]any{{
					"runID":      lk.RunID,
					"tableID":    lk.TableID,
					"channelID":  lk.ChannelID,
					"sessionID":  lk.SessionID,
					"topic":      "Weekly Report",
					"reportPath": "/collections/WeChat/V09B/reports/2026-12-20_Weekly",
					"notes":      "Step 4 backfilled",
				}},
			})
			upRes, err := ws.Insert(adminCtx, ledgerTargetJSON, upsertBody, "")
			if err != nil || upRes.Status != "committed" {
				t.Fatalf("Step 4 ledger upsert failed: %+v %v", upRes, err)
			}
			ledgerPage, err := ws.Rows(adminCtx, ledgerTargetJSON, jsontext.Value(`{"keys":"name","compact":false}`))
			if err != nil {
				t.Fatalf("read ledger rows: %v", err)
			}
			matchedCount := 0
			for _, it := range ledgerPage.Items {
				var rid string
				_ = json.Unmarshal(it.Values["runID"], &rid)
				if rid == lk.RunID {
					matchedCount++
					var covRanges, topic, notes string
					_ = json.Unmarshal(it.Values["coverageRanges"], &covRanges)
					_ = json.Unmarshal(it.Values["topic"], &topic)
					_ = json.Unmarshal(it.Values["notes"], &notes)
					if covRanges == "" || topic != "Weekly Report" || notes != "Step 4 backfilled" {
						t.Fatalf("Step 4 upsert must preserve coverageRanges and backfill report fields; got cov=%q topic=%q notes=%q", covRanges, topic, notes)
					}
				}
			}
			if matchedCount != 1 {
				t.Fatalf("expected exactly 1 ledger row for runID=%s after Step 4 backfill, got %d", lk.RunID, matchedCount)
			}
		})
	})

	t.Run("multi_subrange_partial_fetch_failure_and_date_filter_reduce", func(t *testing.T) {
		t.Parallel()
		dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
			ws := workspace.New(store, nil)
			ch, err := store.EnsureChannel(t.Context(), "wechat", "v09-wb-acb3b")
			if err != nil {
				t.Fatal(err)
			}

			ledgerPath := "/collections/WeChat/V09B/ACB3MultiLedger"
			createLegacy7ColLedgerTable(t, adminCtx, ws, ledgerPath)
			tablePath := "/collections/WeChat/V09B/ACB3MultiTopics"
			createPerspectiveTable(t, adminCtx, ws, tablePath)

			d1 := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
			d2 := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
			d3 := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)

			failThird := false
			chStub := &countingLedgerChannels{
				ch: ch,
				listFn: func(_ context.Context, sessID string, q model.MessageQuery) (model.MessagePage, error) {
					st, _ := time.Parse(time.RFC3339Nano, q.Start)
					en, _ := time.Parse(time.RFC3339Nano, q.End)
					if failThird && !st.Before(time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)) {
						return model.MessagePage{}, errors.ErrInternal.New("subrange 2 fetch error")
					}
					all := []model.Message{
						{ChannelID: ch.ID, SessionID: sessID, ID: "m_d1", Time: d1, SenderID: "u1", SenderName: "Alice", Type: "text", Content: "Day 21 content"},
						{ChannelID: ch.ID, SessionID: sessID, ID: "m_d2", Time: d2, SenderID: "u2", SenderName: "Bob", Type: "text", Content: "Day 22 content"},
						{ChannelID: ch.ID, SessionID: sessID, ID: "m_d3", Time: d3, SenderID: "u3", SenderName: "Carol", Type: "text", Content: "Day 23 content"},
					}
					var out []model.Message
					for _, m := range all {
						if !m.Time.Before(st) && m.Time.Before(en) {
							out = append(out, m)
						}
					}
					return model.MessagePage{Items: out}, nil
				},
			}

			llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
				txt := req.Messages[0].Text()
				if strings.Contains(txt, "Day 22") {
					return llm.Response{Status: "completed", Text: `{"chunkSummary":"Day 22","items":[{"Topic":"Mid Unanchored","message":""}]}`}, nil
				}
				return llm.Response{Status: "completed", Text: `{"chunkSummary":"Day","items":[{"Topic":"Anchored Day","message":"⟦1⟧"}]}`}, nil
			})
			svc := analyze.New(chStub, stubModels{}, llmStub, ws, nil, nil)
			svc.SetRangeFetchPolicy(transcript.RangeFetchPolicy{
				Now: func() time.Time { return time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC) },
			})

			if _, err := svc.Map(adminCtx, analyze.MapInput{
				ChannelID: ch.ID, SessionID: "s_multi", Start: "2026-12-22", End: "2026-12-22", Timezone: "UTC",
				Prompt: "Extract day 22", Table: tablePath, Ledger: ledgerPath, Set: map[string]any{"讨论日期": "$anchor.date"},
			}); err != nil {
				t.Fatalf("seed day 22 failed: %v", err)
			}

			failThird = true
			outPartial, err := svc.Map(adminCtx, analyze.MapInput{
				ChannelID: ch.ID, SessionID: "s_multi", Start: "2026-12-21", End: "2026-12-23", Timezone: "UTC",
				Prompt: "Extract 21..23", Table: tablePath, Ledger: ledgerPath, Set: map[string]any{"讨论日期": "$anchor.date"},
			})
			if err != nil {
				t.Fatalf("2nd subrange fetch failure must NOT fail entire Map when 1st subrange succeeded, got %v", err)
			}
			if outPartial.Coverage == nil || outPartial.Coverage.Complete {
				t.Fatalf("expected coverage.complete=false on partial subrange failure, got %+v", outPartial.Coverage)
			}
			if outPartial.Incremental == nil || !outPartial.Incremental.LedgerUpdated {
				t.Fatalf("expected 1st subrange coverage persisted to ledger, got %+v", outPartial.Incremental)
			}

			mustInsertRows(t, adminCtx, ws, tablePath, []map[string]any{
				{"Topic": "Out Of Window Old", "讨论日期": "2026-12-10"},
			})
			reduceLLM := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
				rowRefs := extractHandles(req.Messages[0].Text(), reRowHandle)
				raw, _ := json.Marshal(map[string]any{
					"events": []map[string]any{{
						"title":   "Windowed Summary",
						"pool":    "hot",
						"rowRefs": rowRefs,
						"facts":   []string{"All windowed rows included"},
					}},
					"omittedTopClusters": []map[string]any{},
				})
				return llm.Response{Status: "completed", Text: string(raw)}, nil
			})
			svcReduce := analyze.New(nil, fixedModels{resolved: llm.ResolvedModel{
				ModelID: "big", Protocol: llm.ProtocolCompletions,
				Info: llm.ModelInfo{Kind: llm.KindLLM, ContextWindow: 128000},
			}}, reduceLLM, ws, nil, nil)
			filter := jsontext.Value(`{"op":"and","args":[{"op":"gte","field":"讨论日期","value":"2026-12-21"},{"op":"lte","field":"讨论日期","value":"2026-12-22"}]}`)
			redOut, err := svcReduce.Reduce(adminCtx, analyze.ReduceInput{
				Table:  tablePath,
				Prompt: "Summarize window",
				Filter: filter,
			})
			if err != nil {
				t.Fatalf("windowed Reduce failed: %v", err)
			}
			if redOut.Coverage.TotalRows != 2 || redOut.Coverage.RowsRead != 2 {
				t.Fatalf("expected inclusive date filter to read 2 rows (first day + unanchored day 22, excluding 2026-12-10), got %+v", redOut.Coverage)
			}
		})
	})

	t.Run("multi_subrange_work_budget_cap_and_write_failure_skip_coverage", func(t *testing.T) {
		t.Parallel()
		dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
			ws := workspace.New(store, nil)
			ch, err := store.EnsureChannel(t.Context(), "wechat", "v09-wb-acb3c")
			if err != nil {
				t.Fatal(err)
			}

			ledgerPath := "/collections/WeChat/V09B/ACB3CapLedger"
			createLegacy7ColLedgerTable(t, adminCtx, ws, ledgerPath)
			tablePath := "/collections/WeChat/V09B/ACB3CapTopics"
			createPerspectiveTable(t, adminCtx, ws, tablePath)

			pad := strings.Repeat("dense message body text ", 35)
			var allMsgs []model.Message
			allMsgs = append(allMsgs,
				model.Message{ChannelID: ch.ID, SessionID: "s_cap", ID: "c_d1", Time: time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC), SenderID: "u1", SenderName: "Alice", Type: "text", Content: "Day 21 item"},
				model.Message{ChannelID: ch.ID, SessionID: "s_cap", ID: "c_d2", Time: time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC), SenderID: "u2", SenderName: "Bob", Type: "text", Content: "Day 22 item"},
			)
			baseD3 := time.Date(2026, 12, 23, 0, 1, 0, 0, time.UTC)
			for i := range 205 {
				allMsgs = append(allMsgs, model.Message{
					ChannelID: ch.ID, SessionID: "s_cap", ID: fmt.Sprintf("c_d3_%03d", i),
					Time: baseD3.Add(time.Duration(i) * time.Minute), SenderID: "u3", SenderName: "Carol", Type: "text",
					Content: fmt.Sprintf("Day 23 heavy %d %s", i, pad),
				})
			}
			chStub := &countingLedgerChannels{ch: ch, msgs: map[string][]model.Message{"s_cap": allMsgs}}
			llmStub := funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
				return llm.Response{Status: "completed", Text: `{"chunkSummary":"ok","items":[{"Topic":"Cap Topic","message":"⟦1⟧"}]}`}, nil
			})
			svc := analyze.New(chStub, stubModels{}, llmStub, ws, nil, nil)
			svc.SetChunkBudget(450)
			svc.SetRangeFetchPolicy(transcript.RangeFetchPolicy{
				Now: func() time.Time { return time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC) },
			})

			if _, err := svc.Map(adminCtx, analyze.MapInput{
				ChannelID: ch.ID, SessionID: "s_cap", Start: "2026-12-22", End: "2026-12-22", Timezone: "UTC",
				Prompt: "Seed day 22", Table: tablePath, Ledger: ledgerPath, Set: map[string]any{"讨论日期": "$anchor.date"},
			}); err != nil {
				t.Fatalf("seed day 22 failed: %v", err)
			}

			outCap, err := svc.Map(adminCtx, analyze.MapInput{
				ChannelID: ch.ID, SessionID: "s_cap", Start: "2026-12-21", End: "2026-12-23", Timezone: "UTC",
				Prompt: "Extract 21..23 with cap", Table: tablePath, Ledger: ledgerPath, Set: map[string]any{"讨论日期": "$anchor.date"},
			})
			if err != nil {
				t.Fatalf("2nd subrange exceeding 200 units must execute 1st subrange without error, got %v", err)
			}
			if outCap.Coverage == nil || outCap.Coverage.Complete || outCap.Coverage.Reason != "work_budget" {
				t.Fatalf("expected coverage={complete:false, reason:work_budget}, got %+v", outCap.Coverage)
			}
			if outCap.Incremental == nil || !outCap.Incremental.LedgerUpdated || len(outCap.Incremental.MappedRanges) != 1 {
				t.Fatalf("expected 1st subrange booked in ledger, got %+v", outCap.Incremental)
			}

			failWS := &targetInsertFailingWorkspace{WorkspaceTables: ws, failTargetSubstring: "WriteFailTopics"}
			failTable := "/collections/WeChat/V09B/WriteFailTopics"
			createPerspectiveTable(t, adminCtx, ws, failTable)
			svcFail := analyze.New(chStub, stubModels{}, llmStub, failWS, nil, nil)
			svcFail.SetRangeFetchPolicy(transcript.RangeFetchPolicy{
				Now: func() time.Time { return time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC) },
			})
			outFail, err := svcFail.Map(adminCtx, analyze.MapInput{
				ChannelID: ch.ID, SessionID: "s_cap", Start: "2026-12-21", End: "2026-12-21", Timezone: "UTC",
				Prompt: "Extract with write failure", Table: failTable, Ledger: ledgerPath, Set: map[string]any{"讨论日期": "$anchor.date"},
			})
			if err == nil {
				t.Fatalf("expected target write failure error")
			}
			if outFail.Incremental != nil && outFail.Incremental.LedgerUpdated {
				t.Fatalf("target write failure must NOT record coverage in ledger, got %+v", outFail.Incremental)
			}
		})
	})
}

type targetInsertFailingWorkspace struct {
	analyze.WorkspaceTables
	failTargetSubstring string
}

func (w *targetInsertFailingWorkspace) Insert(ctx context.Context, target, input jsontext.Value, headerID string) (model.WorkspaceWriteResult, error) {
	if strings.Contains(string(target), w.failTargetSubstring) {
		return model.WorkspaceWriteResult{}, errors.ErrInternal.New("simulated target table write failure")
	}
	return w.WorkspaceTables.Insert(ctx, target, input, headerID)
}

func TestAnalyzeMapV09WaveB_ReviewM1_ClearTargetInvalidatesStaleLedgerCoverage(t *testing.T) {
	t.Parallel()

	t.Run("clear_poison", func(t *testing.T) {
		t.Parallel()
		dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
			ws := workspace.New(store, nil)
			ch, err := store.EnsureChannel(t.Context(), "wechat", "v09-m1-poison")
			if err != nil {
				t.Fatal(err)
			}
			ledgerPath := "/collections/WeChat/V09M1/PoisonLedger"
			createLegacy7ColLedgerTable(t, adminCtx, ws, ledgerPath)
			tablePath := "/collections/WeChat/V09M1/PoisonTopics"
			createPerspectiveTable(t, adminCtx, ws, tablePath)

			pad := strings.Repeat("dense clear poison check ", 45)
			t0 := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
			msgs := []model.Message{
				{ChannelID: ch.ID, SessionID: "s_cp", ID: "cp1", Time: t0, SenderID: "u1", SenderName: "Alice", Type: "text", Content: "MSG_ONE " + pad},
				{ChannelID: ch.ID, SessionID: "s_cp", ID: "cp2", Time: t0.Add(time.Minute), SenderID: "u2", SenderName: "Bob", Type: "text", Content: "MSG_TWO_POISON " + pad},
				{ChannelID: ch.ID, SessionID: "s_cp", ID: "cp3", Time: t0.Add(2 * time.Minute), SenderID: "u3", SenderName: "Carol", Type: "text", Content: "MSG_THREE " + pad},
			}
			chStub := &countingLedgerChannels{ch: ch, msgs: map[string][]model.Message{"s_cp": msgs}}

			var failMid atomic.Bool
			llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
				txt := req.Messages[0].Text()
				if failMid.Load() && strings.Contains(txt, "MSG_TWO_POISON") {
					return llm.Response{}, errors.ErrInvalidArgument.New("upstream HTTP 400 content filter")
				}
				topic := "One"
				switch {
				case strings.Contains(txt, "MSG_TWO_POISON"):
					topic = "Two"
				case strings.Contains(txt, "MSG_THREE"):
					topic = "Three"
				}
				raw, _ := json.Marshal(map[string]any{
					"chunkSummary": topic,
					"items":        []map[string]any{{"Topic": topic, "message": "⟦1⟧"}},
				})
				return llm.Response{Status: "completed", Text: string(raw)}, nil
			})

			svc := analyze.New(chStub, stubModels{}, llmStub, ws, nil, nil)
			svc.SetChunkBudget(550)
			svc.SetRangeFetchPolicy(transcript.RangeFetchPolicy{
				Now: func() time.Time { return time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC) },
			})
			zeroOverlap := 0
			baseInput := analyze.MapInput{
				ChannelID: ch.ID, SessionID: "s_cp",
				Start: "2026-12-23", End: "2026-12-23", Timezone: "UTC",
				ContextOverlap: &zeroOverlap,
				Prompt:         "Extract", Table: tablePath, Ledger: ledgerPath,
				Set: map[string]any{"讨论日期": "$anchor.date"},
			}

			out1, err := svc.Map(adminCtx, baseInput)
			if err != nil {
				t.Fatalf("pass1 failed: %v", err)
			}
			if out1.Incremental == nil || !out1.Incremental.IgnoredEmptyTable || !out1.Incremental.LedgerUpdated {
				t.Fatalf("pass1 on fresh empty table must report ignoredEmptyTable=true and ledgerUpdated=true, got %+v", out1.Incremental)
			}

			ledgerTargetJSON, _ := json.Marshal(ledgerPath)
			lk1 := out1.Incremental.LedgerKey
			backfill1, _ := json.Marshal(map[string]any{
				"match": []string{"runID", "tableID", "channelID", "sessionID"},
				"rows": []map[string]any{{
					"runID":      lk1.RunID,
					"tableID":    lk1.TableID,
					"channelID":  lk1.ChannelID,
					"sessionID":  lk1.SessionID,
					"topic":      "Historical Report 1",
					"reportPath": "/collections/WeChat/V09M1/reports/R1",
					"notes":      "Keep me intact",
				}},
			})
			if res, err := ws.Insert(adminCtx, ledgerTargetJSON, backfill1, ""); err != nil || res.Status != "committed" {
				t.Fatalf("backfill ledger1: %+v %v", res, err)
			}

			tableTargetJSON, _ := json.Marshal(tablePath)
			if res, err := ws.Delete(adminCtx, tableTargetJSON, jsontext.Value(`{"filter":{"all":true},"maxRows":100}`), ""); err != nil || res.Status != "committed" {
				t.Fatalf("clear target table: %+v %v", res, err)
			}

			failMid.Store(true)
			out2, err := svc.Map(adminCtx, baseInput)
			if err != nil {
				t.Fatalf("pass2 failed: %v", err)
			}
			if out2.Incremental == nil || out2.Incremental.Skipped || !out2.Incremental.IgnoredEmptyTable {
				t.Fatalf("pass2 after clearing table must set ignoredEmptyTable=true and skipped=false, got %+v", out2.Incremental)
			}
			if len(out2.FailedChunks) != 1 {
				t.Fatalf("pass2 expected 1 failed chunk for poison msg, got %+v", out2.FailedChunks)
			}

			failMid.Store(false)
			out3, err := svc.Map(adminCtx, baseInput)
			if err != nil {
				t.Fatalf("pass3 failed: %v", err)
			}
			if out3.Incremental == nil || out3.Incremental.Skipped {
				t.Fatalf("pass3 must NOT skip poison point after table was cleared; got %+v", out3.Incremental)
			}
			rowsAfter, err := ws.Rows(adminCtx, tableTargetJSON, jsontext.Value(`{"keys":"name","compact":false}`))
			if err != nil || len(rowsAfter.Items) != 3 {
				t.Fatalf("expected all 3 rows restored after pass3, got len=%d err=%v", len(rowsAfter.Items), err)
			}

			ledgerRows, err := ws.Rows(adminCtx, ledgerTargetJSON, jsontext.Value(`{"keys":"name","compact":false}`))
			if err != nil {
				t.Fatalf("read ledger rows: %v", err)
			}
			foundHist := false
			for _, it := range ledgerRows.Items {
				var rid, topic, rpath, notes, cov string
				_ = json.Unmarshal(it.Values["runID"], &rid)
				if rid == lk1.RunID {
					foundHist = true
					_ = json.Unmarshal(it.Values["topic"], &topic)
					_ = json.Unmarshal(it.Values["reportPath"], &rpath)
					_ = json.Unmarshal(it.Values["notes"], &notes)
					_ = json.Unmarshal(it.Values["coverageRanges"], &cov)
					if topic != "Historical Report 1" || rpath != "/collections/WeChat/V09M1/reports/R1" || notes != "Keep me intact" {
						t.Fatalf("clearing stale coverage must preserve historical report fields, got topic=%q rpath=%q notes=%q", topic, rpath, notes)
					}
					if cov != "[]" {
						t.Fatalf("historical row coverageRanges must be cleared to [], got %q", cov)
					}
				}
			}
			if !foundHist {
				t.Fatalf("historical ledger row %s missing", lk1.RunID)
			}
		})
	})

	t.Run("clear_refill", func(t *testing.T) {
		t.Parallel()
		dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
			ws := workspace.New(store, nil)
			ch, err := store.EnsureChannel(t.Context(), "wechat", "v09-m1-refill")
			if err != nil {
				t.Fatal(err)
			}
			ledgerPath := "/collections/WeChat/V09M1/RefillLedger"
			createLegacy7ColLedgerTable(t, adminCtx, ws, ledgerPath)
			tablePath := "/collections/WeChat/V09M1/RefillTopics"
			createPerspectiveTable(t, adminCtx, ws, tablePath)

			msgs := []model.Message{
				{ChannelID: ch.ID, SessionID: "s_rf", ID: "rf23", Time: time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC), SenderID: "u1", SenderName: "Alice", Type: "text", Content: "Day 23 content"},
				{ChannelID: ch.ID, SessionID: "s_rf", ID: "rf24", Time: time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC), SenderID: "u2", SenderName: "Bob", Type: "text", Content: "Day 24 content"},
			}
			chStub := &countingLedgerChannels{ch: ch, msgs: map[string][]model.Message{"s_rf": msgs}}
			llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
				txt := req.Messages[0].Text()
				topic := "Day23"
				if strings.Contains(txt, "Day 24") {
					topic = "Day24"
				}
				raw, _ := json.Marshal(map[string]any{
					"chunkSummary": topic,
					"items":        []map[string]any{{"Topic": topic, "message": "⟦1⟧"}},
				})
				return llm.Response{Status: "completed", Text: string(raw)}, nil
			})
			svc := analyze.New(chStub, stubModels{}, llmStub, ws, nil, nil)
			svc.SetRangeFetchPolicy(transcript.RangeFetchPolicy{
				Now: func() time.Time { return time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC) },
			})

			if _, err := svc.Map(adminCtx, analyze.MapInput{
				ChannelID: ch.ID, SessionID: "s_rf", Start: "2026-12-23", End: "2026-12-23", Timezone: "UTC",
				Prompt: "Extract", Table: tablePath, Ledger: ledgerPath, Set: map[string]any{"讨论日期": "$anchor.date"},
			}); err != nil {
				t.Fatalf("seed 12/23: %v", err)
			}
			if _, err := svc.Map(adminCtx, analyze.MapInput{
				ChannelID: ch.ID, SessionID: "s_rf", Start: "2026-12-24", End: "2026-12-24", Timezone: "UTC",
				Prompt: "Extract", Table: tablePath, Ledger: ledgerPath, Set: map[string]any{"讨论日期": "$anchor.date"},
			}); err != nil {
				t.Fatalf("seed 12/24: %v", err)
			}

			tableTargetJSON, _ := json.Marshal(tablePath)
			if res, err := ws.Delete(adminCtx, tableTargetJSON, jsontext.Value(`{"filter":{"all":true},"maxRows":100}`), ""); err != nil || res.Status != "committed" {
				t.Fatalf("clear table: %+v %v", res, err)
			}

			out24, err := svc.Map(adminCtx, analyze.MapInput{
				ChannelID: ch.ID, SessionID: "s_rf", Start: "2026-12-24", End: "2026-12-24", Timezone: "UTC",
				Prompt: "Extract", Table: tablePath, Ledger: ledgerPath, Set: map[string]any{"讨论日期": "$anchor.date"},
			})
			if err != nil || out24.Incremental == nil || !out24.Incremental.IgnoredEmptyTable {
				t.Fatalf("refill 12/24 failed: err=%v inc=%+v", err, out24.Incremental)
			}

			outBoth, err := svc.Map(adminCtx, analyze.MapInput{
				ChannelID: ch.ID, SessionID: "s_rf", Start: "2026-12-23", End: "2026-12-24", Timezone: "UTC",
				Prompt: "Extract", Table: tablePath, Ledger: ledgerPath, Set: map[string]any{"讨论日期": "$anchor.date"},
			})
			if err != nil {
				t.Fatalf("refill 12/23..24 failed: %v", err)
			}
			if outBoth.Incremental == nil || outBoth.Incremental.Skipped {
				t.Fatalf("must reuse 12/24 and re-extract 12/23 (not skipped), got %+v", outBoth.Incremental)
			}
			if len(outBoth.Incremental.ReusedRanges) != 1 || len(outBoth.Incremental.MappedRanges) != 1 {
				t.Fatalf("expected 1 reused range (12/24) and 1 mapped range (12/23), got %+v", outBoth.Incremental)
			}
			rowsAfter, err := ws.Rows(adminCtx, tableTargetJSON, jsontext.Value(`{"keys":"name","compact":false}`))
			if err != nil || len(rowsAfter.Items) != 2 {
				t.Fatalf("expected 2 rows in target table after refill, got len=%d err=%v", len(rowsAfter.Items), err)
			}
		})
	})
}

func TestAnalyzeMapV09WaveB_ReviewM2_SessionIDPreservesTrailingWhitespace(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		ws := workspace.New(store, nil)
		ch, err := store.EnsureChannel(t.Context(), "wechat", "v09-m2-sess")
		if err != nil {
			t.Fatal(err)
		}
		ledgerPath := "/collections/WeChat/V09M2/Ledger"
		createLegacy7ColLedgerTable(t, adminCtx, ws, ledgerPath)
		tablePath := "/collections/WeChat/V09M2/Topics"
		createPerspectiveTable(t, adminCtx, ws, tablePath)

		chStub := &countingLedgerChannels{
			ch: ch,
			msgs: map[string][]model.Message{
				"S ": {{ChannelID: ch.ID, SessionID: "S ", ID: "ms1", Time: time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC), SenderID: "u1", SenderName: "Alice", Type: "text", Content: "Trailing space session"}},
				"S":  {{ChannelID: ch.ID, SessionID: "S", ID: "ms2", Time: time.Date(2026, 12, 23, 11, 0, 0, 0, time.UTC), SenderID: "u2", SenderName: "Bob", Type: "text", Content: "Plain session S"}},
			},
		}
		llmStub := funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
			return llm.Response{Status: "completed", Text: `{"chunkSummary":"ok","items":[{"Topic":"T","message":"⟦1⟧"}]}`}, nil
		})
		svc := analyze.New(chStub, stubModels{}, llmStub, ws, nil, nil)
		svc.SetRangeFetchPolicy(transcript.RangeFetchPolicy{
			Now: func() time.Time { return time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC) },
		})

		out1, err := svc.Map(adminCtx, analyze.MapInput{
			ChannelID: ch.ID, SessionID: "S ", Start: "2026-12-23", End: "2026-12-23", Timezone: "UTC",
			Prompt: "Extract", Table: tablePath, Ledger: ledgerPath, Set: map[string]any{"讨论日期": "$anchor.date"},
		})
		if err != nil || out1.Incremental == nil || !out1.Incremental.LedgerUpdated {
			t.Fatalf("Map session 'S ' failed: err=%v inc=%+v", err, out1.Incremental)
		}

		out2, err := svc.Map(adminCtx, analyze.MapInput{
			ChannelID: ch.ID, SessionID: "S", Start: "2026-12-23", End: "2026-12-23", Timezone: "UTC",
			Prompt: "Extract", Table: tablePath, Ledger: ledgerPath, Set: map[string]any{"讨论日期": "$anchor.date"},
		})
		if err != nil {
			t.Fatalf("Map session 'S' failed: %v", err)
		}
		if out2.Incremental == nil || out2.Incremental.Skipped || !out2.Incremental.LedgerUpdated {
			t.Fatalf("session 'S' must NOT collide with session 'S ', got %+v", out2.Incremental)
		}
		if out2.Stats.TotalMessages != 1 {
			t.Fatalf("session 'S' must fetch its own 1 message, got %d", out2.Stats.TotalMessages)
		}
	})
}

func TestAnalyzeMapV09WaveB_ReviewM3_LedgerRejectsFieldsBackfill(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		ws := workspace.New(store, nil)
		ch, err := store.EnsureChannel(t.Context(), "wechat", "v09-m3-fields")
		if err != nil {
			t.Fatal(err)
		}
		ledgerPath := "/collections/WeChat/V09M3/Ledger"
		createLegacy7ColLedgerTable(t, adminCtx, ws, ledgerPath)
		tablePath := "/collections/WeChat/V09M3/Topics"
		createPerspectiveTable(t, adminCtx, ws, tablePath)

		svc := analyze.New(
			&countingLedgerChannels{ch: ch},
			stubModels{},
			funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
				t.Fatalf("LLM must not be called when fields and ledger are combined")
				return llm.Response{}, nil
			}),
			ws, nil, nil,
		)

		_, err = svc.Map(adminCtx, analyze.MapInput{
			ChannelID: ch.ID, SessionID: "s1", Start: "2026-12-23", End: "2026-12-24", Timezone: "UTC",
			Prompt: "Backfill", Table: tablePath, Ledger: ledgerPath, Fields: []string{"Topic"},
		})
		if !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("expected ErrInvalidArgument when combining fields with ledger, got %v", err)
		}
		if !agenttool.IsCorrectable(err) {
			t.Fatalf("expected correctable=true for fields+ledger rejection, got err=%v", err)
		}
	})
}

func TestAnalyzeMapV09WaveB_ReviewM4_PartialReuseRunTotalsScopedToCurrentCall(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		wfStore := wfdb.New(handle)
		engine, err := workflow.New(t.Context(), wfStore, 2, 4, func(error) {})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(engine.Close)

		adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		ws := workspace.New(store, nil)
		ch, err := store.EnsureChannel(t.Context(), "wechat", "v09-m4-flow")
		if err != nil {
			t.Fatal(err)
		}
		ledgerPath := "/collections/WeChat/V09M4/Ledger"
		createLegacy7ColLedgerTable(t, adminCtx, ws, ledgerPath)
		tablePath := "/collections/WeChat/V09M4/Topics"
		createPerspectiveTable(t, adminCtx, ws, tablePath)

		chStub := &countingLedgerChannels{
			ch: ch,
			msgs: map[string][]model.Message{
				"S": {
					{ChannelID: ch.ID, SessionID: "S", ID: "s23", Time: time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC), SenderID: "u1", SenderName: "Alice", Type: "text", Content: "S day 23"},
					{ChannelID: ch.ID, SessionID: "S", ID: "s24", Time: time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC), SenderID: "u1", SenderName: "Alice", Type: "text", Content: "S day 24"},
				},
				"B": {
					{ChannelID: ch.ID, SessionID: "B", ID: "b23", Time: time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC), SenderID: "u2", SenderName: "Bob", Type: "text", Content: "B day 23"},
				},
			},
		}
		llmStub := funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
			return llm.Response{Status: "completed", Text: `{"chunkSummary":"ok","items":[{"Topic":"T","message":"⟦1⟧"}]}`}, nil
		})
		svc := analyze.New(chStub, stubModels{}, llmStub, ws, nil, nil)
		svc.SetRangeFetchPolicy(transcript.RangeFetchPolicy{
			Now: func() time.Time { return time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC) },
		})

		runID := base.NewRunID()
		var out3, out4 analyze.MapOutput
		var flowErr error
		done := make(chan struct{})
		_, err = engine.ClaimForeground(t.Context(), func() (execution.Run, error) {
			cfgRaw, _ := sqltype.EncodeJSON(model.RunConfig{})
			return execution.Run{ID: runID, OriginKind: model.RunOriginAPI, MaxParallel: 4, Config: cfgRaw}, nil
		}, func(ctx context.Context, _ execution.Run, flow *workflow.Flow) (workflow.Outcome, error) {
			col := model.NewRunCollector()
			runCtx := auth.WithPrincipal(model.WithRunCollector(workflow.WithFlow(ctx, flow), col), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
			if _, flowErr = svc.Map(runCtx, analyze.MapInput{
				ChannelID: ch.ID, SessionID: "S", Start: "2026-12-23", End: "2026-12-23", Timezone: "UTC",
				Prompt: "Extract", Table: tablePath, Ledger: ledgerPath, Set: map[string]any{"讨论日期": "$anchor.date"},
			}); flowErr != nil {
				return workflow.Outcome{Status: "failed"}, flowErr
			}
			if _, flowErr = svc.Map(runCtx, analyze.MapInput{
				ChannelID: ch.ID, SessionID: "B", Start: "2026-12-23", End: "2026-12-23", Timezone: "UTC",
				Prompt: "Extract", Table: tablePath, Ledger: ledgerPath, Set: map[string]any{"讨论日期": "$anchor.date"},
			}); flowErr != nil {
				return workflow.Outcome{Status: "failed"}, flowErr
			}
			out3, flowErr = svc.Map(runCtx, analyze.MapInput{
				ChannelID: ch.ID, SessionID: "S", Start: "2026-12-23", End: "2026-12-24", Timezone: "UTC",
				Prompt: "Extract", Table: tablePath, Ledger: ledgerPath, Set: map[string]any{"讨论日期": "$anchor.date"},
			})
			if flowErr != nil {
				return workflow.Outcome{Status: "failed"}, flowErr
			}
			out4, flowErr = svc.Map(runCtx, analyze.MapInput{
				ChannelID: ch.ID, SessionID: "S", Start: "2026-12-23", End: "2026-12-24", Timezone: "UTC",
				Prompt: "Extract", Table: tablePath, Ledger: ledgerPath, Set: map[string]any{"讨论日期": "$anchor.date"},
			})
			return workflow.Outcome{Status: "succeeded"}, flowErr
		}, func(_ context.Context, _ execution.Run) error {
			close(done)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		<-done
		if flowErr != nil {
			t.Fatalf("flow Map sequence failed: %v", flowErr)
		}
		if out3.Incremental == nil || out3.Incremental.Skipped || len(out3.Incremental.ReusedRanges) == 0 {
			t.Fatalf("call 3 must be partial reuse, got %+v", out3.Incremental)
		}
		if out3.RunTotals == nil || out3.RunTotals.RawMessages != 1 || out3.RunTotals.SucceededMessages != 1 {
			t.Fatalf("call 3 partial reuse runTotals must reflect only newly mapped 1 message, got %+v", out3.RunTotals)
		}
		if out4.Incremental == nil || !out4.Incremental.Skipped {
			t.Fatalf("call 4 must be fast-path skip, got %+v", out4.Incremental)
		}
		if out4.RunTotals == nil || out4.RunTotals.RawMessages != 3 || out4.RunTotals.SucceededMessages != 3 {
			t.Fatalf("call 4 fast-path skip runTotals must return RunCollector cumulative snapshot 3, got %+v", out4.RunTotals)
		}
	})
}

func TestAnalyzeMapV09WaveB_ReviewM5_RegistryPreWriteValidationCorrectable(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		ws := workspace.New(store, nil)
		ch, err := store.EnsureChannel(t.Context(), "wechat", "v09-m5-reg")
		if err != nil {
			t.Fatal(err)
		}
		ledgerPath := "/collections/WeChat/V09M5/Ledger"
		createLegacy7ColLedgerTable(t, adminCtx, ws, ledgerPath)
		tablePath := "/collections/WeChat/V09M5/Topics"
		tableID := createPerspectiveTable(t, adminCtx, ws, tablePath)

		chStub := &countingLedgerChannels{
			ch: ch,
			msgs: map[string][]model.Message{
				"s1": {{ChannelID: ch.ID, SessionID: "s1", ID: "m1", Time: time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC), SenderID: "u1", SenderName: "Alice", Type: "text", Content: "Msg"}},
			},
		}
		llmStub := funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
			return llm.Response{Status: "completed", Text: `{"chunkSummary":"ok","items":[{"Topic":"T","message":"⟦1⟧"}]}`}, nil
		})
		svc := analyze.New(chStub, stubModels{}, llmStub, ws, nil, nil)

		entries := morningtool.AnalyzeEntries(morningtool.APIKeyAccounts(nil), svc, chStub)
		reg, err := agenttool.NewRegistry(entries)
		if err != nil {
			t.Fatalf("NewRegistry: %v", err)
		}
		resolved, err := reg.Resolve("analyze.map", "analyze.map", "", "", nil)
		if err != nil {
			t.Fatalf("Resolve analyze.map: %v", err)
		}
		execCtx := morningtool.WithAccess(adminCtx, morningtool.Access{
			Subject:    auth.LocalAdmin,
			Management: true,
		})

		cases := []struct {
			name string
			args map[string]any
		}{
			{
				name: "missing_table",
				args: map[string]any{"channelID": ch.ID, "sessionID": "s1", "start": "2026-12-23", "end": "2026-12-24", "prompt": "x", "ledger": ledgerPath},
			},
			{
				name: "with_grain",
				args: map[string]any{"channelID": ch.ID, "sessionID": "s1", "start": "2026-12-23", "end": "2026-12-24", "prompt": "x", "table": tablePath, "grain": "day", "ledger": ledgerPath},
			},
			{
				name: "with_sessions",
				args: map[string]any{"sessions": []map[string]any{{"channelID": ch.ID, "sessionID": "s1"}}, "start": "2026-12-23", "end": "2026-12-24", "prompt": "x", "table": tablePath, "ledger": ledgerPath},
			},
			{
				name: "with_startMsgID",
				args: map[string]any{"channelID": ch.ID, "sessionID": "s1", "start": "2026-12-23", "end": "2026-12-24", "startMsgID": "m1", "prompt": "x", "table": tablePath, "ledger": ledgerPath},
			},
			{
				name: "with_afterMsgID",
				args: map[string]any{"channelID": ch.ID, "sessionID": "s1", "start": "2026-12-23", "end": "2026-12-24", "afterMsgID": "m1", "prompt": "x", "table": tablePath, "ledger": ledgerPath},
			},
			{
				name: "with_endMsgID",
				args: map[string]any{"channelID": ch.ID, "sessionID": "s1", "start": "2026-12-23", "end": "2026-12-24", "endMsgID": "m1", "prompt": "x", "table": tablePath, "ledger": ledgerPath},
			},
			{
				name: "with_fields",
				args: map[string]any{"channelID": ch.ID, "sessionID": "s1", "start": "2026-12-23", "end": "2026-12-24", "fields": []string{"Topic"}, "prompt": "x", "table": tablePath, "ledger": ledgerPath},
			},
			{
				name: "self_reference_path_vs_nodeID",
				args: map[string]any{"channelID": ch.ID, "sessionID": "s1", "start": "2026-12-23", "end": "2026-12-24", "prompt": "x", "table": tablePath, "ledger": string(tableID)},
			},
		}
		for _, tc := range cases {
			rawArgs, _ := json.Marshal(tc.args)
			_, callErr := reg.Execute(execCtx, resolved, rawArgs, false, false)
			if !errors.Is(callErr, errors.ErrInvalidArgument) {
				t.Fatalf("case %s: expected ErrInvalidArgument, got %v", tc.name, callErr)
			}
			if !agenttool.IsCorrectable(callErr) {
				t.Fatalf("case %s: expected correctable=true from Registry.Execute, got err=%v", tc.name, callErr)
			}
		}

		failWS := &targetInsertFailingWorkspace{WorkspaceTables: ws, failTargetSubstring: "FailWriteReg"}
		failTable := "/collections/WeChat/V09M5/FailWriteReg"
		createPerspectiveTable(t, adminCtx, ws, failTable)
		svcFail := analyze.New(chStub, stubModels{}, llmStub, failWS, nil, nil)
		regFail, err := agenttool.NewRegistry(morningtool.AnalyzeEntries(morningtool.APIKeyAccounts(nil), svcFail, chStub))
		if err != nil {
			t.Fatal(err)
		}
		resolvedFail, err := regFail.Resolve("analyze.map", "analyze.map", "", "", nil)
		if err != nil {
			t.Fatal(err)
		}
		rawPostWrite, _ := json.Marshal(map[string]any{
			"channelID": ch.ID, "sessionID": "s1", "start": "2026-12-23", "end": "2026-12-23",
			"prompt": "x", "table": failTable, "ledger": ledgerPath,
		})
		_, postErr := regFail.Execute(execCtx, resolvedFail, rawPostWrite, false, false)
		if postErr == nil {
			t.Fatalf("expected post-write failure")
		}
		if agenttool.IsCorrectable(postErr) {
			t.Fatalf("real post-write failure must NOT be classified as correctable, got %v", postErr)
		}
	})
}

func TestAnalyzeMapV09WaveB_OpusFinalGate_M1_ClearThenForceInvalidatesStaleCoverage(t *testing.T) {
	t.Parallel()

	t.Run("clear_then_force_other_window", func(t *testing.T) {
		t.Parallel()
		dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
			ws := workspace.New(store, nil)
			ch, err := store.EnsureChannel(t.Context(), "wechat", "v09-opus-m1a")
			if err != nil {
				t.Fatal(err)
			}
			ledgerPath := "/collections/WeChat/V09OpusM1/OtherWinLedger"
			createLegacy7ColLedgerTable(t, adminCtx, ws, ledgerPath)
			tablePath := "/collections/WeChat/V09OpusM1/OtherWinTopics"
			createPerspectiveTable(t, adminCtx, ws, tablePath)

			msgs := []model.Message{
				{ChannelID: ch.ID, SessionID: "s_fo", ID: "fo23", Time: time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC), SenderID: "u1", SenderName: "Alice", Type: "text", Content: "Day 23 topic"},
				{ChannelID: ch.ID, SessionID: "s_fo", ID: "fo24", Time: time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC), SenderID: "u2", SenderName: "Bob", Type: "text", Content: "Day 24 topic"},
			}
			chStub := &countingLedgerChannels{ch: ch, msgs: map[string][]model.Message{"s_fo": msgs}}
			llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
				txt := req.Messages[0].Text()
				var items []map[string]any
				if strings.Contains(txt, "Day 23") {
					items = append(items, map[string]any{"Topic": "Day23", "message": "⟦1⟧"})
				}
				if strings.Contains(txt, "Day 24") {
					anchor := "⟦1⟧"
					if len(items) == 1 {
						anchor = "⟦2⟧"
					}
					items = append(items, map[string]any{"Topic": "Day24", "message": anchor})
				}
				raw, _ := json.Marshal(map[string]any{"chunkSummary": "ok", "items": items})
				return llm.Response{Status: "completed", Text: string(raw)}, nil
			})
			svc := analyze.New(chStub, stubModels{}, llmStub, ws, nil, nil)
			svc.SetRangeFetchPolicy(transcript.RangeFetchPolicy{
				Now: func() time.Time { return time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC) },
			})

			if _, err := svc.Map(adminCtx, analyze.MapInput{
				ChannelID: ch.ID, SessionID: "s_fo", Start: "2026-12-23", End: "2026-12-24", Timezone: "UTC",
				Prompt: "Extract", Table: tablePath, Ledger: ledgerPath, Set: map[string]any{"讨论日期": "$anchor.date"},
			}); err != nil {
				t.Fatalf("initial 23..24 Map failed: %v", err)
			}

			tableTargetJSON, _ := json.Marshal(tablePath)
			if res, err := ws.Delete(adminCtx, tableTargetJSON, jsontext.Value(`{"filter":{"all":true},"maxRows":100}`), ""); err != nil || res.Status != "committed" {
				t.Fatalf("clear target table: %+v %v", res, err)
			}

			if _, err := svc.Map(adminCtx, analyze.MapInput{
				ChannelID: ch.ID, SessionID: "s_fo", Start: "2026-12-24", End: "2026-12-24", Timezone: "UTC",
				Force: true, Prompt: "Extract", Table: tablePath, Ledger: ledgerPath, Set: map[string]any{"讨论日期": "$anchor.date"},
			}); err != nil {
				t.Fatalf("force 24 Map failed: %v", err)
			}

			outBoth, err := svc.Map(adminCtx, analyze.MapInput{
				ChannelID: ch.ID, SessionID: "s_fo", Start: "2026-12-23", End: "2026-12-24", Timezone: "UTC",
				Prompt: "Extract", Table: tablePath, Ledger: ledgerPath, Set: map[string]any{"讨论日期": "$anchor.date"},
			})
			if err != nil {
				t.Fatalf("follow-up 23..24 Map failed: %v", err)
			}
			if outBoth.Incremental == nil || outBoth.Incremental.Skipped {
				t.Fatalf("must re-extract 12/23 after clear + force 12/24 (not skipped), got %+v", outBoth.Incremental)
			}
			rowsAfter, err := ws.Rows(adminCtx, tableTargetJSON, jsontext.Value(`{"keys":"name","compact":false}`))
			if err != nil || len(rowsAfter.Items) != 2 {
				t.Fatalf("expected 2 rows (12/23 and 12/24), got len=%d err=%v", len(rowsAfter.Items), err)
			}
		})
	})

	t.Run("clear_then_force_same_window_poison", func(t *testing.T) {
		t.Parallel()
		dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
			ws := workspace.New(store, nil)
			ch, err := store.EnsureChannel(t.Context(), "wechat", "v09-opus-m1b")
			if err != nil {
				t.Fatal(err)
			}
			ledgerPath := "/collections/WeChat/V09OpusM1/ForcePoisonLedger"
			createLegacy7ColLedgerTable(t, adminCtx, ws, ledgerPath)
			tablePath := "/collections/WeChat/V09OpusM1/ForcePoisonTopics"
			createPerspectiveTable(t, adminCtx, ws, tablePath)

			pad := strings.Repeat("force clear poison check ", 45)
			t0 := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
			msgs := []model.Message{
				{ChannelID: ch.ID, SessionID: "s_fp", ID: "fp1", Time: t0, SenderID: "u1", SenderName: "Alice", Type: "text", Content: "FP_ONE " + pad},
				{ChannelID: ch.ID, SessionID: "s_fp", ID: "fp2", Time: t0.Add(time.Minute), SenderID: "u2", SenderName: "Bob", Type: "text", Content: "FP_TWO_POISON " + pad},
				{ChannelID: ch.ID, SessionID: "s_fp", ID: "fp3", Time: t0.Add(2 * time.Minute), SenderID: "u3", SenderName: "Carol", Type: "text", Content: "FP_THREE " + pad},
			}
			chStub := &countingLedgerChannels{ch: ch, msgs: map[string][]model.Message{"s_fp": msgs}}
			var failMid atomic.Bool
			llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
				txt := req.Messages[0].Text()
				if failMid.Load() && strings.Contains(txt, "FP_TWO_POISON") {
					return llm.Response{}, errors.ErrInvalidArgument.New("upstream HTTP 400 content filter")
				}
				topic := "One"
				switch {
				case strings.Contains(txt, "FP_TWO_POISON"):
					topic = "Two"
				case strings.Contains(txt, "FP_THREE"):
					topic = "Three"
				}
				raw, _ := json.Marshal(map[string]any{
					"chunkSummary": topic,
					"items":        []map[string]any{{"Topic": topic, "message": "⟦1⟧"}},
				})
				return llm.Response{Status: "completed", Text: string(raw)}, nil
			})
			svc := analyze.New(chStub, stubModels{}, llmStub, ws, nil, nil)
			svc.SetChunkBudget(550)
			svc.SetRangeFetchPolicy(transcript.RangeFetchPolicy{
				Now: func() time.Time { return time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC) },
			})
			zeroOverlap := 0
			baseInput := analyze.MapInput{
				ChannelID: ch.ID, SessionID: "s_fp",
				Start: "2026-12-23", End: "2026-12-23", Timezone: "UTC",
				ContextOverlap: &zeroOverlap,
				Prompt:         "Extract", Table: tablePath, Ledger: ledgerPath,
				Set: map[string]any{"讨论日期": "$anchor.date"},
			}

			if _, err := svc.Map(adminCtx, baseInput); err != nil {
				t.Fatalf("pass1 failed: %v", err)
			}
			tableTargetJSON, _ := json.Marshal(tablePath)
			if res, err := ws.Delete(adminCtx, tableTargetJSON, jsontext.Value(`{"filter":{"all":true},"maxRows":100}`), ""); err != nil || res.Status != "committed" {
				t.Fatalf("clear target table: %+v %v", res, err)
			}

			failMid.Store(true)
			forceInput := baseInput
			forceInput.Force = true
			out2, err := svc.Map(adminCtx, forceInput)
			if err != nil {
				t.Fatalf("pass2 force failed: %v", err)
			}
			if len(out2.FailedChunks) != 1 {
				t.Fatalf("pass2 expected 1 failed poison chunk, got %+v", out2.FailedChunks)
			}

			failMid.Store(false)
			out3, err := svc.Map(adminCtx, baseInput)
			if err != nil {
				t.Fatalf("pass3 recovery failed: %v", err)
			}
			if out3.Incremental == nil || out3.Incremental.Skipped {
				t.Fatalf("pass3 must NOT skip poison point after clear + force, got %+v", out3.Incremental)
			}
			rowsAfter, err := ws.Rows(adminCtx, tableTargetJSON, jsontext.Value(`{"keys":"name","compact":false}`))
			if err != nil || len(rowsAfter.Items) != 3 {
				t.Fatalf("expected all 3 rows restored after pass3, got len=%d err=%v", len(rowsAfter.Items), err)
			}
		})
	})
}

func TestAnalyzeMapV09WaveB_OpusFinalGate_M2_S1TodayEmptyAnd10MinMargin(t *testing.T) {
	t.Parallel()

	t.Run("empty_today_window_not_recorded", func(t *testing.T) {
		t.Parallel()
		dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
			ws := workspace.New(store, nil)
			ch, err := store.EnsureChannel(t.Context(), "wechat", "v09-opus-m2a")
			if err != nil {
				t.Fatal(err)
			}
			ledgerPath := "/collections/WeChat/V09OpusM2/EmptyTodayLedger"
			createLegacy7ColLedgerTable(t, adminCtx, ws, ledgerPath)
			tablePath := "/collections/WeChat/V09OpusM2/EmptyTodayTopics"
			createPerspectiveTable(t, adminCtx, ws, tablePath)

			var nowMu sync.Mutex
			nowTime := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
			getNow := func() time.Time {
				nowMu.Lock()
				defer nowMu.Unlock()
				return nowTime
			}

			chStub := &countingLedgerChannels{ch: ch, msgs: map[string][]model.Message{"s_et": nil}}
			llmStub := funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
				return llm.Response{Status: "completed", Text: `{"chunkSummary":"ok","items":[{"Topic":"Afternoon Msg","message":"⟦1⟧"}]}`}, nil
			})
			svc := analyze.New(chStub, stubModels{}, llmStub, ws, nil, nil)
			svc.SetRangeFetchPolicy(transcript.RangeFetchPolicy{Now: getNow})

			out1, err := svc.Map(adminCtx, analyze.MapInput{
				ChannelID: ch.ID, SessionID: "s_et", Start: "2026-12-30", End: "2026-12-30", Timezone: "UTC",
				Prompt: "Extract", Table: tablePath, Ledger: ledgerPath, Set: map[string]any{"讨论日期": "$anchor.date"},
			})
			if err != nil {
				t.Fatalf("empty today pass1 failed: %v", err)
			}
			if out1.Incremental == nil || out1.Incremental.LedgerUpdated || len(out1.Incremental.MappedRanges) != 0 {
				t.Fatalf("empty today window with 0 messages must NOT record coverage, got %+v", out1.Incremental)
			}

			chStub.mu.Lock()
			chStub.msgs["s_et"] = []model.Message{
				{ChannelID: ch.ID, SessionID: "s_et", ID: "et1", Time: time.Date(2026, 12, 30, 15, 0, 0, 0, time.UTC), SenderID: "u1", SenderName: "Alice", Type: "text", Content: "Arrived at 15:00"},
			}
			chStub.mu.Unlock()
			nowMu.Lock()
			nowTime = time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
			nowMu.Unlock()

			out2, err := svc.Map(adminCtx, analyze.MapInput{
				ChannelID: ch.ID, SessionID: "s_et", Start: "2026-12-30", End: "2026-12-30", Timezone: "UTC",
				Prompt: "Extract", Table: tablePath, Ledger: ledgerPath, Set: map[string]any{"讨论日期": "$anchor.date"},
			})
			if err != nil {
				t.Fatalf("next-day pass2 failed: %v", err)
			}
			if out2.Incremental == nil || out2.Incremental.Skipped || !out2.Incremental.LedgerUpdated {
				t.Fatalf("next-day pass2 must fetch and book the 15:00 message (not skipped), got %+v", out2.Incremental)
			}
			if out2.Stats.TotalMessages != 1 {
				t.Fatalf("expected 1 fetched message, got %d", out2.Stats.TotalMessages)
			}
			tableTargetJSON, _ := json.Marshal(tablePath)
			rowsAfter, err := ws.Rows(adminCtx, tableTargetJSON, jsontext.Value(`{"keys":"name","compact":false}`))
			if err != nil || len(rowsAfter.Items) != 1 {
				t.Fatalf("expected 1 persisted row, got len=%d err=%v", len(rowsAfter.Items), err)
			}
		})
	})

	t.Run("truncation_margin_10min_boundary", func(t *testing.T) {
		t.Parallel()
		dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
			ws := workspace.New(store, nil)
			ch, err := store.EnsureChannel(t.Context(), "wechat", "v09-opus-m2b")
			if err != nil {
				t.Fatal(err)
			}
			ledgerPath := "/collections/WeChat/V09OpusM2/MarginLedger"
			createLegacy7ColLedgerTable(t, adminCtx, ws, ledgerPath)
			tablePath := "/collections/WeChat/V09OpusM2/MarginTopics"
			createPerspectiveTable(t, adminCtx, ws, tablePath)

			t09 := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
			t10 := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
			t1155 := time.Date(2026, 12, 30, 11, 55, 0, 0, time.UTC)
			t1200 := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)

			chStub := &countingLedgerChannels{
				ch: ch,
				msgs: map[string][]model.Message{
					"s_mg": {
						{ChannelID: ch.ID, SessionID: "s_mg", ID: "mg1", Time: t09, SenderID: "u1", SenderName: "Alice", Type: "text", Content: "Msg at 09:00"},
					},
				},
			}
			llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
				topic := "Msg09"
				if strings.Contains(req.Messages[0].Text(), "10:00") {
					topic = "Msg10"
				}
				raw, _ := json.Marshal(map[string]any{
					"chunkSummary": topic,
					"items":        []map[string]any{{"Topic": topic, "message": "⟦1⟧"}},
				})
				return llm.Response{Status: "completed", Text: string(raw)}, nil
			})
			svc := analyze.New(chStub, stubModels{}, llmStub, ws, nil, nil)
			svc.SetRangeFetchPolicy(transcript.RangeFetchPolicy{
				Now: func() time.Time { return t1200 },
			})

			out1, err := svc.Map(adminCtx, analyze.MapInput{
				ChannelID: ch.ID, SessionID: "s_mg",
				Start:  time.Date(2026, 12, 30, 8, 0, 0, 0, time.UTC).Format(time.RFC3339),
				End:    t1155.Format(time.RFC3339),
				Prompt: "Extract", Table: tablePath, Ledger: ledgerPath, Set: map[string]any{"讨论日期": "$anchor.date"},
			})
			if err != nil {
				t.Fatalf("margin pass1 failed: %v", err)
			}
			if out1.Incremental == nil || !out1.Incremental.LedgerUpdated || len(out1.Incremental.MappedRanges) != 1 {
				t.Fatalf("expected 1 mapped range truncated to 09:00, got %+v", out1.Incremental)
			}
			if out1.Incremental.MappedRanges[0].End != t09.Format(time.RFC3339Nano) {
				t.Fatalf("mapped range end = %q, want %q (truncated to maxMsgTS within 10m margin, NOT 11:55)", out1.Incremental.MappedRanges[0].End, t09.Format(time.RFC3339Nano))
			}

			chStub.mu.Lock()
			chStub.msgs["s_mg"] = append(chStub.msgs["s_mg"], model.Message{
				ChannelID: ch.ID, SessionID: "s_mg", ID: "mg2", Time: t10, SenderID: "u2", SenderName: "Bob", Type: "text", Content: "Delayed msg at 10:00",
			})
			chStub.mu.Unlock()

			out2, err := svc.Map(adminCtx, analyze.MapInput{
				ChannelID: ch.ID, SessionID: "s_mg",
				Start:  time.Date(2026, 12, 30, 8, 0, 0, 0, time.UTC).Format(time.RFC3339),
				End:    t1155.Format(time.RFC3339),
				Prompt: "Extract", Table: tablePath, Ledger: ledgerPath, Set: map[string]any{"讨论日期": "$anchor.date"},
			})
			if err != nil {
				t.Fatalf("margin pass2 failed: %v", err)
			}
			if out2.Incremental == nil || out2.Incremental.Skipped || out2.Stats.TotalMessages != 1 {
				t.Fatalf("expected delayed 10:00 message to be extracted on rerun (not skipped), got stats=%+v inc=%+v", out2.Stats, out2.Incremental)
			}
		})
	})
}

func TestAnalyzeMapV09WaveB_MissingTableAndLedgerNotFoundCorrectable(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		ws := workspace.New(store, nil)
		ch, err := store.EnsureChannel(t.Context(), "wechat", "v09-notfound-reg")
		if err != nil {
			t.Fatal(err)
		}
		existingTable := "/collections/WeChat/V09NF/ExistingTopics"
		createPerspectiveTable(t, adminCtx, ws, existingTable)

		chStub := &countingLedgerChannels{
			ch: ch,
			msgs: map[string][]model.Message{
				"s1": {{ChannelID: ch.ID, SessionID: "s1", ID: "m1", Time: time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC), SenderID: "u1", SenderName: "Alice", Type: "text", Content: "Hello"}},
			},
		}
		llmStub := funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
			return llm.Response{Status: "completed", Text: `{"chunkSummary":"ok","items":[{"Topic":"T","message":"⟦1⟧"}]}`}, nil
		})
		svc := analyze.New(chStub, stubModels{}, llmStub, ws, nil, nil)
		reg, err := agenttool.NewRegistry(morningtool.AnalyzeEntries(morningtool.APIKeyAccounts(nil), svc, chStub))
		if err != nil {
			t.Fatalf("NewRegistry: %v", err)
		}
		resolvedMap, err := reg.Resolve("analyze.map", "analyze.map", "", "", nil)
		if err != nil {
			t.Fatalf("Resolve analyze.map: %v", err)
		}
		resolvedReduce, err := reg.Resolve("analyze.reduce", "analyze.reduce", "", "", nil)
		if err != nil {
			t.Fatalf("Resolve analyze.reduce: %v", err)
		}
		execCtx := morningtool.WithAccess(adminCtx, morningtool.Access{
			Subject:    auth.LocalAdmin,
			Management: true,
		})

		rawMissingLedger, _ := json.Marshal(map[string]any{
			"channelID": ch.ID, "sessionID": "s1", "start": "2026-12-23", "end": "2026-12-23",
			"prompt": "Extract", "table": existingTable, "ledger": "/collections/WeChat/V09NF/MissingLedger",
		})
		_, missingLedgerErr := reg.Execute(execCtx, resolvedMap, rawMissingLedger, false, false)
		if missingLedgerErr == nil {
			t.Fatalf("expected error for missing ledger table")
		}
		if gotKind := errors.Describe(missingLedgerErr).Kind; gotKind != errors.NotFound {
			t.Fatalf("missing ledger error kind = %v, want NotFound (err=%v)", gotKind, missingLedgerErr)
		}
		if !agenttool.IsCorrectable(missingLedgerErr) {
			t.Fatalf("missing ledger error must be correctable=true, got err=%v", missingLedgerErr)
		}
		if !strings.Contains(missingLedgerErr.Error(), "table.create") {
			t.Fatalf("missing ledger error must suggest table.create, got %q", missingLedgerErr.Error())
		}

		rawMissingTable, _ := json.Marshal(map[string]any{
			"channelID": ch.ID, "sessionID": "s1", "start": "2026-12-23", "end": "2026-12-23",
			"prompt": "Extract", "table": "/collections/WeChat/V09NF/MissingTable",
		})
		_, missingTableErr := reg.Execute(execCtx, resolvedMap, rawMissingTable, false, false)
		if missingTableErr == nil {
			t.Fatalf("expected error for missing target table")
		}
		if gotKind := errors.Describe(missingTableErr).Kind; gotKind != errors.NotFound {
			t.Fatalf("missing target table error kind = %v, want NotFound (err=%v)", gotKind, missingTableErr)
		}
		if !agenttool.IsCorrectable(missingTableErr) {
			t.Fatalf("missing target table error must be correctable=true, got err=%v", missingTableErr)
		}
		if !strings.Contains(missingTableErr.Error(), "table.create") {
			t.Fatalf("missing target table error must suggest table.create, got %q", missingTableErr.Error())
		}

		rawReduceMissingTable, _ := json.Marshal(map[string]any{
			"table": "/collections/WeChat/V09NF/MissingReduceTable", "prompt": "Summarize",
		})
		_, reduceMissingErr := reg.Execute(execCtx, resolvedReduce, rawReduceMissingTable, false, false)
		if reduceMissingErr == nil {
			t.Fatalf("expected error for missing reduce table")
		}
		if gotKind := errors.Describe(reduceMissingErr).Kind; gotKind != errors.NotFound {
			t.Fatalf("reduce missing table error kind = %v, want NotFound (err=%v)", gotKind, reduceMissingErr)
		}
		if !agenttool.IsCorrectable(reduceMissingErr) {
			t.Fatalf("reduce missing table error must be correctable=true, got err=%v", reduceMissingErr)
		}

		rawReduceBadFilter, _ := json.Marshal(map[string]any{
			"table":  existingTable,
			"prompt": "Summarize",
			"filter": map[string]any{"op": "eq", "field": "NoSuchColumn", "value": "x"},
		})
		_, reduceFilterErr := reg.Execute(execCtx, resolvedReduce, rawReduceBadFilter, false, false)
		if reduceFilterErr == nil {
			t.Fatalf("expected error for invalid reduce filter")
		}
		if gotKind := errors.Describe(reduceFilterErr).Kind; gotKind != errors.InvalidArgument {
			t.Fatalf("reduce invalid filter error kind = %v, want InvalidArgument (err=%v)", gotKind, reduceFilterErr)
		}
		if !agenttool.IsCorrectable(reduceFilterErr) {
			t.Fatalf("reduce invalid filter error must be correctable=true, got err=%v", reduceFilterErr)
		}

		wsErrStub := &workspaceErrorInsertStub{WorkspaceTables: ws, failTargetSubstring: "PostWriteWSErr"}
		wsErrTable := "/collections/WeChat/V09NF/PostWriteWSErr"
		createPerspectiveTable(t, adminCtx, ws, wsErrTable)
		svcPostFail := analyze.New(chStub, stubModels{}, llmStub, wsErrStub, nil, nil)
		regPostFail, err := agenttool.NewRegistry(morningtool.AnalyzeEntries(morningtool.APIKeyAccounts(nil), svcPostFail, chStub))
		if err != nil {
			t.Fatal(err)
		}
		resolvedPostMap, err := regPostFail.Resolve("analyze.map", "analyze.map", "", "", nil)
		if err != nil {
			t.Fatal(err)
		}
		rawPostWrite, _ := json.Marshal(map[string]any{
			"channelID": ch.ID, "sessionID": "s1", "start": "2026-12-23", "end": "2026-12-23",
			"prompt": "Extract", "table": wsErrTable,
		})
		_, postWSErr := regPostFail.Execute(execCtx, resolvedPostMap, rawPostWrite, false, false)
		if postWSErr == nil {
			t.Fatalf("expected post-write WorkspaceError")
		}
		if gotKind := errors.Describe(postWSErr).Kind; gotKind == errors.Internal {
			t.Fatalf("post-write WorkspaceError must NOT leak as Internal, got %v", postWSErr)
		}
		if agenttool.IsCorrectable(postWSErr) {
			t.Fatalf("post-write failure must NOT be classified as correctable=true, got %v", postWSErr)
		}
	})
}

type workspaceErrorInsertStub struct {
	analyze.WorkspaceTables
	failTargetSubstring string
}

func (w *workspaceErrorInsertStub) Insert(ctx context.Context, target, input jsontext.Value, headerID string) (model.WorkspaceWriteResult, error) {
	if strings.Contains(string(target), w.failTargetSubstring) {
		return model.WorkspaceWriteResult{}, model.WorkspaceFailure("invalid_field", "simulated post-write workspace failure")
	}
	return w.WorkspaceTables.Insert(ctx, target, input, headerID)
}

type milliValidatingLedgerChannels struct {
	mu   sync.Mutex
	ch   model.Channel
	msgs map[string][]model.Message
}

func (c *milliValidatingLedgerChannels) GetChannel(_ context.Context, _ string) (model.Channel, error) {
	return c.ch, nil
}

func (c *milliValidatingLedgerChannels) GetSession(_ context.Context, _ base.ChannelID, key string) (model.Session, error) {
	return model.Session{ID: key, ChannelID: c.ch.ID, Name: key}, nil
}

func (c *milliValidatingLedgerChannels) ListMessages(_ context.Context, _ base.ChannelID, q model.MessageQuery) (model.MessagePage, error) {
	c.mu.Lock()
	all := slices.Clone(c.msgs[q.SessionID])
	c.mu.Unlock()

	var origStart, origEnd time.Time
	var milliStart, milliEnd time.Time
	if q.Start != "" {
		origStart, _ = time.Parse(time.RFC3339Nano, q.Start)
		milliStart = time.UnixMilli(origStart.UnixMilli()).UTC()
	}
	if q.End != "" {
		origEnd, _ = time.Parse(time.RFC3339Nano, q.End)
		milliEnd = time.UnixMilli(origEnd.UnixMilli()).UTC()
	}
	var items []model.Message
	for _, m := range all {
		mt := time.UnixMilli(m.Time.UnixMilli()).UTC()
		if !milliStart.IsZero() && mt.Before(milliStart) {
			continue
		}
		if !milliEnd.IsZero() && !mt.Before(milliEnd) {
			continue
		}
		items = append(items, m)
	}
	for _, item := range items {
		if !origStart.IsZero() && item.Time.Before(origStart) {
			return model.MessagePage{}, errors.ErrUpstream.New("Channel returned a message outside the requested time range.")
		}
		if !origEnd.IsZero() && !item.Time.Before(origEnd) {
			return model.MessagePage{}, errors.ErrUpstream.New("Channel returned a message outside the requested time range.")
		}
	}
	return model.MessagePage{Items: items}, nil
}

func TestAnalyzeMapV09WaveB_SubMillisecondStartAlignedForMillisecondChannel(t *testing.T) {
	t.Parallel()

	t.Run("new_message_after_boundary", func(t *testing.T) {
		t.Parallel()
		dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
			ws := workspace.New(store, nil)
			ch, err := store.EnsureChannel(t.Context(), "telegram", "v09-milli-edge")
			if err != nil {
				t.Fatal(err)
			}
			ledgerPath := "/collections/Telegram/V09Milli/Ledger"
			createLegacy7ColLedgerTable(t, adminCtx, ws, ledgerPath)
			tablePath := "/collections/Telegram/V09Milli/Topics"
			createPerspectiveTable(t, adminCtx, ws, tablePath)

			tStart := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
			tEdge := time.Date(2026, 12, 30, 12, 41, 51, 0, time.UTC)
			tNow1 := time.Date(2026, 12, 30, 12, 42, 0, 0, time.UTC)
			tNew := time.Date(2026, 12, 30, 12, 43, 0, 0, time.UTC)
			tNow2 := time.Date(2026, 12, 30, 12, 49, 0, 0, time.UTC)

			var nowMu sync.Mutex
			nowTime := tNow1
			getNow := func() time.Time {
				nowMu.Lock()
				defer nowMu.Unlock()
				return nowTime
			}

			chStub := &milliValidatingLedgerChannels{
				ch: ch,
				msgs: map[string][]model.Message{
					"tg_1": {
						{ChannelID: ch.ID, SessionID: "tg_1", ID: "m_edge", Time: tEdge, SenderID: "u1", SenderName: "Alice", Type: "text", Content: "EDGE_BOUNDARY_MSG"},
					},
				},
			}
			var seenPrompts []string
			var promptMu sync.Mutex
			llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
				txt := req.Messages[0].Text()
				promptMu.Lock()
				seenPrompts = append(seenPrompts, txt)
				promptMu.Unlock()
				topic := "Edge"
				if strings.Contains(txt, "TAIL_NEW_MSG") {
					topic = "NewTail"
				}
				raw, _ := json.Marshal(map[string]any{
					"chunkSummary": topic,
					"items":        []map[string]any{{"Topic": topic, "message": "⟦1⟧"}},
				})
				return llm.Response{Status: "completed", Text: string(raw)}, nil
			})

			svc := analyze.New(chStub, stubModels{}, llmStub, ws, nil, nil)
			svc.SetRangeFetchPolicy(transcript.RangeFetchPolicy{Now: getNow})

			out1, err := svc.Map(adminCtx, analyze.MapInput{
				ChannelID: ch.ID, SessionID: "tg_1",
				Start: tStart.Format(time.RFC3339), End: tNow1.Format(time.RFC3339),
				Prompt: "Extract", Table: tablePath, Ledger: ledgerPath,
				Set: map[string]any{"讨论日期": "$anchor.date"},
			})
			if err != nil {
				t.Fatalf("pass1 failed: %v", err)
			}
			if out1.Incremental == nil || !out1.Incremental.LedgerUpdated || len(out1.Incremental.MappedRanges) != 1 || out1.Incremental.MappedRanges[0].End != tEdge.Format(time.RFC3339Nano) {
				t.Fatalf("pass1 expected coverage up to %s, got %+v", tEdge.Format(time.RFC3339Nano), out1.Incremental)
			}

			chStub.mu.Lock()
			chStub.msgs["tg_1"] = append(chStub.msgs["tg_1"], model.Message{
				ChannelID: ch.ID, SessionID: "tg_1", ID: "m_new", Time: tNew, SenderID: "u2", SenderName: "Bob", Type: "text", Content: "TAIL_NEW_MSG",
			})
			chStub.mu.Unlock()
			nowMu.Lock()
			nowTime = tNow2
			nowMu.Unlock()
			promptMu.Lock()
			seenPrompts = nil
			promptMu.Unlock()

			out2, err := svc.Map(adminCtx, analyze.MapInput{
				ChannelID: ch.ID, SessionID: "tg_1",
				Start: tStart.Format(time.RFC3339), End: tNow2.Format(time.RFC3339),
				Prompt: "Extract", Table: tablePath, Ledger: ledgerPath,
				Set: map[string]any{"讨论日期": "$anchor.date"},
			})
			if err != nil {
				t.Fatalf("pass2 failed with upstream error on 1ns subStart: %v", err)
			}
			if out2.Coverage == nil || !out2.Coverage.Complete {
				t.Fatalf("pass2 expected coverage.complete=true, got %+v", out2.Coverage)
			}
			if out2.Stats.TotalMessages != 1 {
				t.Fatalf("pass2 expected only 1 new message (m_edge filtered out), got TotalMessages=%d", out2.Stats.TotalMessages)
			}
			promptMu.Lock()
			for _, p := range seenPrompts {
				if strings.Contains(p, "EDGE_BOUNDARY_MSG") {
					t.Fatalf("pass2 must not re-extract already covered boundary message m_edge")
				}
			}
			promptMu.Unlock()
			if out2.Incremental == nil || !out2.Incremental.LedgerUpdated || len(out2.Incremental.MappedRanges) != 1 || out2.Incremental.MappedRanges[0].End != tNew.Format(time.RFC3339Nano) {
				t.Fatalf("pass2 expected ledger coverage advanced to %s, got %+v", tNew.Format(time.RFC3339Nano), out2.Incremental)
			}
			tableTargetJSON, _ := json.Marshal(tablePath)
			rows, err := ws.Rows(adminCtx, tableTargetJSON, jsontext.Value(`{"keys":"name","compact":false}`))
			if err != nil || len(rows.Items) != 2 {
				t.Fatalf("expected 2 distinct rows (Edge + NewTail), got len=%d err=%v", len(rows.Items), err)
			}
		})
	})

	t.Run("zero_new_messages_after_boundary", func(t *testing.T) {
		t.Parallel()
		dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
			ws := workspace.New(store, nil)
			ch, err := store.EnsureChannel(t.Context(), "telegram", "v09-milli-zero")
			if err != nil {
				t.Fatal(err)
			}
			ledgerPath := "/collections/Telegram/V09Milli/ZeroLedger"
			createLegacy7ColLedgerTable(t, adminCtx, ws, ledgerPath)
			tablePath := "/collections/Telegram/V09Milli/ZeroTopics"
			createPerspectiveTable(t, adminCtx, ws, tablePath)

			tStart := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
			tEdge := time.Date(2026, 12, 30, 12, 41, 51, 0, time.UTC)
			tNow1 := time.Date(2026, 12, 30, 12, 42, 0, 0, time.UTC)
			tNow2 := time.Date(2026, 12, 30, 12, 49, 0, 0, time.UTC)

			var nowMu sync.Mutex
			nowTime := tNow1
			getNow := func() time.Time {
				nowMu.Lock()
				defer nowMu.Unlock()
				return nowTime
			}

			chStub := &milliValidatingLedgerChannels{
				ch: ch,
				msgs: map[string][]model.Message{
					"tg_z": {
						{ChannelID: ch.ID, SessionID: "tg_z", ID: "m_edge", Time: tEdge, SenderID: "u1", SenderName: "Alice", Type: "text", Content: "ONLY_EDGE_MSG"},
					},
				},
			}
			var llmCalls atomic.Int32
			llmStub := funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
				llmCalls.Add(1)
				return llm.Response{Status: "completed", Text: `{"chunkSummary":"Edge","items":[{"Topic":"Edge","message":"⟦1⟧"}]}`}, nil
			})

			svc := analyze.New(chStub, stubModels{}, llmStub, ws, nil, nil)
			svc.SetRangeFetchPolicy(transcript.RangeFetchPolicy{Now: getNow})

			if _, err := svc.Map(adminCtx, analyze.MapInput{
				ChannelID: ch.ID, SessionID: "tg_z",
				Start: tStart.Format(time.RFC3339), End: tNow1.Format(time.RFC3339),
				Prompt: "Extract", Table: tablePath, Ledger: ledgerPath,
				Set: map[string]any{"讨论日期": "$anchor.date"},
			}); err != nil {
				t.Fatalf("pass1 failed: %v", err)
			}

			nowMu.Lock()
			nowTime = tNow2
			nowMu.Unlock()
			llmBefore := llmCalls.Load()

			out2, err := svc.Map(adminCtx, analyze.MapInput{
				ChannelID: ch.ID, SessionID: "tg_z",
				Start: tStart.Format(time.RFC3339), End: tNow2.Format(time.RFC3339),
				Prompt: "Extract", Table: tablePath, Ledger: ledgerPath,
				Set: map[string]any{"讨论日期": "$anchor.date"},
			})
			if err != nil {
				t.Fatalf("pass2 with 0 new messages failed: %v", err)
			}
			if out2.Coverage == nil || !out2.Coverage.Complete {
				t.Fatalf("pass2 expected coverage.complete=true, got %+v", out2.Coverage)
			}
			if out2.Stats.TotalMessages != 0 || llmCalls.Load() != llmBefore {
				t.Fatalf("pass2 expected 0 new messages and 0 LLM calls, got total=%d llmDelta=%d", out2.Stats.TotalMessages, llmCalls.Load()-llmBefore)
			}
			if out2.Incremental == nil || out2.Incremental.LedgerUpdated || len(out2.Incremental.MappedRanges) != 0 {
				t.Fatalf("pass2 with 0 new messages in near-now tail must not fabricate coverage, got %+v", out2.Incremental)
			}
		})
	})
}
