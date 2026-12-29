package analyze_test

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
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
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

type spyWorkspaceTables struct {
	inner            analyze.WorkspaceTables
	mu               sync.Mutex
	insertCalls      int
	rowsCalls        int
	rowsAfterCancel  int
	failInsertOnCall int
	failErr          error
	outerCtx         context.Context
}

func (w *spyWorkspaceTables) TableSchema(ctx context.Context, target, raw jsontext.Value) (model.SchemaPage, error) {
	return w.inner.TableSchema(ctx, target, raw)
}

func (w *spyWorkspaceTables) Rows(ctx context.Context, target, raw jsontext.Value) (model.RowsPage, error) {
	w.mu.Lock()
	w.rowsCalls++
	if w.outerCtx != nil && w.outerCtx.Err() != nil {
		w.rowsAfterCancel++
	}
	w.mu.Unlock()
	return w.inner.Rows(ctx, target, raw)
}

func (w *spyWorkspaceTables) Insert(ctx context.Context, target, input jsontext.Value, headerID string) (model.WorkspaceWriteResult, error) {
	w.mu.Lock()
	w.insertCalls++
	callNo := w.insertCalls
	failOn := w.failInsertOnCall
	failErr := w.failErr
	w.mu.Unlock()
	if failOn > 0 && callNo == failOn {
		return model.WorkspaceWriteResult{}, failErr
	}
	return w.inner.Insert(ctx, target, input, headerID)
}

func (w *spyWorkspaceTables) Update(ctx context.Context, target, input jsontext.Value, headerID string) (model.WorkspaceWriteResult, error) {
	return w.inner.Update(ctx, target, input, headerID)
}

func TestP0CommitCtxTailFlushAfterCancel(t *testing.T) {
	t.Parallel()
	dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		ws := workspace.New(store, nil)
		ch, err := store.EnsureChannel(t.Context(), "discord", "p0-tail-cancel")
		if err != nil {
			t.Fatal(err)
		}

		const tablePath = "/collections/P0/TailFlushTopics"
		if res, err := ws.CreateTable(adminCtx, jsontext.Value(fmt.Sprintf(`{
			"path": %q,
			"fields": [
				{"name": "Topic", "kind": "text", "primary": true},
				{"name": "message", "kind": "message"}
			]
		}`, tablePath)), ""); err != nil || res.Status != "committed" {
			t.Fatalf("CreateTable: %+v %v", res, err)
		}

		const totalChunks = 12
		t0 := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
		msgs := make([]model.Message, totalChunks)
		for i := range totalChunks {
			msgs[i] = model.Message{
				ChannelID:  ch.ID,
				SessionID:  "grp_tail",
				ID:         fmt.Sprintf("tail_m_%02d", i+1),
				Time:       t0.Add(time.Duration(i) * time.Minute),
				SenderID:   "u_alice",
				SenderName: "Alice",
				Type:       "text",
				Content:    fmt.Sprintf("Discussion %02d: %s", i+1, strings.Repeat("payload ", 25)),
			}
		}

		runCtx, cancel := context.WithCancel(adminCtx)
		defer cancel()
		collector := model.NewRunCollector()
		runCtx = model.WithRunCollector(runCtx, collector)

		spy := &spyWorkspaceTables{
			inner:    ws,
			outerCtx: runCtx,
		}

		var llmCalls atomic.Int32
		svc := analyze.New(
			&stubChannels{ch: ch, sess: model.Session{ID: "grp_tail", ChannelID: ch.ID}, messages: msgs},
			stubModels{},
			funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
				n := llmCalls.Add(1)
				if n == totalChunks {
					cancel()
				}
				return llm.Response{
					Status: "completed",
					Text:   fmt.Sprintf(`{"items":[{"Topic":"Topic %02d","message":"⟦1⟧"}],"chunkSummary":"chunk %02d"}`, n, n),
				}, nil
			}),
			spy, nil, nil,
		)
		svc.SetChunkBudget(40)

		out, err := svc.Map(runCtx, analyze.MapInput{
			ChannelID:      ch.ID,
			SessionID:      "grp_tail",
			Start:          t0.Add(-time.Minute).Format(time.RFC3339),
			End:            t0.Add(time.Hour).Format(time.RFC3339),
			Timezone:       "UTC",
			MaxConcurrency: 1,
			Prompt:         "Extract topics with message anchor",
			Table:          tablePath,
		})
		if err != nil {
			t.Fatalf("Map returned error on tail flush after outer cancel: %v", err)
		}
		if out.Stats.TotalChunks != totalChunks {
			t.Fatalf("expected %d chunks, got %d", totalChunks, out.Stats.TotalChunks)
		}
		if out.InsertedRows == nil || *out.InsertedRows != totalChunks {
			t.Fatalf("expected %d inserted rows (10 batch + 2 tail), got %v", totalChunks, out.InsertedRows)
		}
		if out.Stats.SucceededChunks != totalChunks || out.Stats.SucceededMessages != totalChunks || out.Stats.FailedChunks != 0 {
			t.Fatalf("unexpected stats: %+v", out.Stats)
		}
		if spy.rowsAfterCancel < 1 {
			t.Fatalf("expected lookupMessageAnchorsByURIs (Rows) to execute after outer ctx cancel, got rowsAfterCancel=%d", spy.rowsAfterCancel)
		}

		totals, netGaps := collector.CoverageSnapshot()
		if totals == nil || totals.SucceededMessages != totalChunks || totals.FailedMessages != 0 || len(netGaps) != 0 {
			t.Fatalf("unexpected collector snapshot: totals=%+v netGaps=%+v", totals, netGaps)
		}

		targetJSON, _ := json.Marshal(tablePath)
		saved, err := ws.Rows(adminCtx, targetJSON, jsontext.Value(`{"keys":"name","limit":50}`))
		if err != nil {
			t.Fatalf("Rows: %v", err)
		}
		if len(saved.Items) != totalChunks {
			t.Fatalf("expected %d persisted rows in table, got %d", totalChunks, len(saved.Items))
		}
		seenAnchors := map[string]bool{}
		for _, row := range saved.Items {
			var u string
			if raw, ok := row.Values["message"]; ok {
				_ = json.Unmarshal(raw, &u)
			}
			if u != "" {
				seenAnchors[u] = true
			}
		}
		for i := range totalChunks {
			wantURI := uri.FormatMessageURI(string(ch.ID), "grp_tail", fmt.Sprintf("tail_m_%02d", i+1))
			if !seenAnchors[wantURI] {
				t.Fatalf("missing persisted message anchor %s in table rows", wantURI)
			}
		}
	})
}

func TestP0TableWriteFailureAccounting(t *testing.T) {
	t.Parallel()

	t.Run("single_session_free", func(t *testing.T) {
		t.Parallel()
		dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
			ws := workspace.New(store, nil)
			ch, err := store.EnsureChannel(t.Context(), "discord", "p0-free-write-fail")
			if err != nil {
				t.Fatal(err)
			}
			const tablePath = "/collections/P0/FreeWriteFail"
			if res, err := ws.CreateTable(adminCtx, jsontext.Value(fmt.Sprintf(`{
				"path": %q,
				"fields": [
					{"name": "Topic", "kind": "text", "primary": true},
					{"name": "message", "kind": "message"}
				]
			}`, tablePath)), ""); err != nil || res.Status != "committed" {
				t.Fatalf("CreateTable: %+v %v", res, err)
			}

			const totalChunks = 13
			t0 := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
			msgs := make([]model.Message, totalChunks)
			for i := range totalChunks {
				msgs[i] = model.Message{
					ChannelID: ch.ID, SessionID: "grp_free_fail",
					ID: fmt.Sprintf("free_m_%02d", i+1), Time: t0.Add(time.Duration(i) * time.Minute),
					SenderID: "u1", SenderName: "Alice", Type: "text",
					Content: fmt.Sprintf("Message %02d: %s", i+1, strings.Repeat("payload ", 25)),
				}
			}

			collector := model.NewRunCollector()
			runCtx := model.WithRunCollector(adminCtx, collector)
			injectedErr := errors.ErrInternal.New("injected free batch 2 write failure")
			spy := &spyWorkspaceTables{inner: ws, failInsertOnCall: 2, failErr: injectedErr}

			var llmCalls atomic.Int32
			svc := analyze.New(
				&stubChannels{ch: ch, sess: model.Session{ID: "grp_free_fail", ChannelID: ch.ID}, messages: msgs},
				stubModels{},
				funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
					n := llmCalls.Add(1)
					if n == 13 {
						return llm.Response{Status: "completed", Text: `{"items":[],"chunkSummary":"empty chunk"}`}, nil
					}
					return llm.Response{
						Status: "completed",
						Text:   fmt.Sprintf(`{"items":[{"Topic":"T%02d","message":"⟦1⟧"}],"chunkSummary":"c%02d"}`, n, n),
					}, nil
				}),
				spy, nil, nil,
			)
			svc.SetChunkBudget(40)

			out, err := svc.Map(runCtx, analyze.MapInput{
				ChannelID: ch.ID, SessionID: "grp_free_fail",
				Start: t0.Add(-time.Minute).Format(time.RFC3339), End: t0.Add(time.Hour).Format(time.RFC3339),
				Timezone: "UTC", MaxConcurrency: 1, Prompt: "Extract topics", Table: tablePath,
			})
			if err == nil || !strings.Contains(err.Error(), "injected free batch 2 write failure") {
				t.Fatalf("expected injected write error, got %v", err)
			}
			if out.InsertedRows == nil || *out.InsertedRows != 10 {
				t.Fatalf("expected 10 inserted rows from batch 1, got %v", out.InsertedRows)
			}
			if out.Stats.SucceededChunks != 11 || out.Stats.SucceededMessages != 11 {
				t.Fatalf("expected 11 succeeded chunks/messages (10 committed + 1 empty), got %+v", out.Stats)
			}
			if out.Stats.FailedChunks != 2 || out.Stats.FailedMessages != 2 {
				t.Fatalf("expected 2 failed chunks/messages from batch 2, got %+v", out.Stats)
			}
			if len(out.FailedChunks) != 2 {
				t.Fatalf("expected 2 failedChunks entries, got %+v", out.FailedChunks)
			}
			for _, fc := range out.FailedChunks {
				if !strings.Contains(fc.Error, "table write failed:") {
					t.Fatalf("failed chunk error must clarify table write failed, got %q", fc.Error)
				}
			}
			if out.Chunks[10].Status != "failed" || out.Chunks[11].Status != "failed" || out.Chunks[12].Status != "succeeded" {
				t.Fatalf("unexpected chunk statuses: 11=%+v 12=%+v 13=%+v", out.Chunks[10], out.Chunks[11], out.Chunks[12])
			}
			totals, netGaps := collector.CoverageSnapshot()
			if totals == nil || totals.SucceededMessages != 11 || totals.FailedMessages != 2 {
				t.Fatalf("unexpected collector totals: %+v", totals)
			}
			if len(netGaps) != 2 {
				t.Fatalf("expected 2 netGaps for failed batch 2 chunks, got %+v", netGaps)
			}
			for _, g := range netGaps {
				if !strings.Contains(g.Error, "table write failed:") {
					t.Fatalf("netGap error must clarify table write failed, got %+v", g)
				}
				if g.StartMsgID != "free_m_11" && g.StartMsgID != "free_m_12" {
					t.Fatalf("unexpected netGap message range: %+v", g)
				}
			}
		})
	})

	t.Run("single_session_bucketed", func(t *testing.T) {
		t.Parallel()
		dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
			ws := workspace.New(store, nil)
			ch, err := store.EnsureChannel(t.Context(), "discord", "p0-bucket-write-fail")
			if err != nil {
				t.Fatal(err)
			}
			const tablePath = "/collections/P0/BucketWriteFail"
			if res, err := ws.CreateTable(adminCtx, jsontext.Value(fmt.Sprintf(`{
				"path": %q,
				"fields": [
					{"name": "Session", "kind": "session"},
					{"name": "Date", "kind": "date", "config": {"withTime": false}},
					{"name": "Summary", "kind": "text"}
				]
			}`, tablePath)), ""); err != nil || res.Status != "committed" {
				t.Fatalf("CreateTable: %+v %v", res, err)
			}

			const totalDays = 12
			msgs := make([]model.Message, totalDays)
			for i := range totalDays {
				msgs[i] = model.Message{
					ChannelID: ch.ID, SessionID: "grp_bucket_fail",
					ID: fmt.Sprintf("day_m_%02d", i+1), Time: time.Date(2026, 12, 1+i, 10, 0, 0, 0, time.UTC),
					SenderID: "u1", SenderName: "Alice", Type: "text",
					Content: fmt.Sprintf("Day %02d activity", i+1),
				}
			}

			collector := model.NewRunCollector()
			runCtx := model.WithRunCollector(adminCtx, collector)
			injectedErr := errors.ErrInternal.New("injected bucket batch 2 write failure")
			spy := &spyWorkspaceTables{inner: ws, failInsertOnCall: 2, failErr: injectedErr}

			var llmCalls atomic.Int32
			svc := analyze.New(
				&stubChannels{ch: ch, sess: model.Session{ID: "grp_bucket_fail", ChannelID: ch.ID}, messages: msgs},
				stubModels{},
				funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
					n := llmCalls.Add(1)
					return llm.Response{
						Status: "completed",
						Text:   fmt.Sprintf(`{"items":[{"Summary":"Day %02d"}],"chunkSummary":"d%02d"}`, n, n),
					}, nil
				}),
				spy, nil, nil,
			)

			out, err := svc.Map(runCtx, analyze.MapInput{
				ChannelID: ch.ID, SessionID: "grp_bucket_fail",
				Start: "2026-12-01", End: "2026-12-12",
				Grain: "day", Timezone: "UTC", MaxConcurrency: 1,
				Prompt: "Daily summary", Table: tablePath,
				Set:   map[string]any{"Session": "$session.uri", "Date": "$bucket.date"},
				Match: []string{"Session", "Date"},
			})
			if err == nil || !strings.Contains(err.Error(), "injected bucket batch 2 write failure") {
				t.Fatalf("expected injected bucket write error, got %v", err)
			}
			if out.InsertedRows == nil || *out.InsertedRows != 10 {
				t.Fatalf("expected 10 inserted rows from batch 1, got %v", out.InsertedRows)
			}
			if out.Stats.SucceededChunks != 10 || out.Stats.SucceededMessages != 10 {
				t.Fatalf("expected 10 succeeded chunks/messages, got %+v", out.Stats)
			}
			if out.Stats.FailedChunks != 2 || out.Stats.FailedMessages != 2 || len(out.FailedChunks) != 2 {
				t.Fatalf("expected 2 failed chunks/messages, got stats=%+v failed=%+v", out.Stats, out.FailedChunks)
			}
			for _, fc := range out.FailedChunks {
				if !strings.Contains(fc.Error, "table write failed:") {
					t.Fatalf("failed bucket chunk error must clarify table write failed, got %q", fc.Error)
				}
			}
			totals, netGaps := collector.CoverageSnapshot()
			if totals == nil || totals.SucceededMessages != 10 || totals.FailedMessages != 2 {
				t.Fatalf("unexpected collector totals: %+v", totals)
			}
			if len(netGaps) != 2 {
				t.Fatalf("expected 2 netGaps for failed bucket batch 2, got %+v", netGaps)
			}
			for _, g := range netGaps {
				if !strings.Contains(g.Error, "table write failed:") {
					t.Fatalf("bucket netGap must clarify table write failed, got %+v", g)
				}
			}
		})
	})

	t.Run("multi_session_free", func(t *testing.T) {
		t.Parallel()
		dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
			ws := workspace.New(store, nil)
			ch, err := store.EnsureChannel(t.Context(), "discord", "p0-multi-free-fail")
			if err != nil {
				t.Fatal(err)
			}
			const tablePath = "/collections/P0/MultiFreeFail"
			if res, err := ws.CreateTable(adminCtx, jsontext.Value(fmt.Sprintf(`{
				"path": %q,
				"fields": [
					{"name": "Topic", "kind": "text", "primary": true},
					{"name": "message", "kind": "message"}
				]
			}`, tablePath)), ""); err != nil || res.Status != "committed" {
				t.Fatalf("CreateTable: %+v %v", res, err)
			}

			t0 := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
			stubCh := &multiStubChannels{
				channels: map[base.ChannelID]model.Channel{ch.ID: ch},
				sessions: map[model.SessionRef]model.Session{
					{ChannelID: ch.ID, SessionID: "s1"}: {ID: "s1", ChannelID: ch.ID, Name: "S1"},
					{ChannelID: ch.ID, SessionID: "s2"}: {ID: "s2", ChannelID: ch.ID, Name: "S2"},
				},
				messages: map[model.SessionRef][]model.Message{
					{ChannelID: ch.ID, SessionID: "s1"}: {
						{ChannelID: ch.ID, SessionID: "s1", ID: "s1_m1", Time: t0, SenderID: "u1", Type: "text", Content: "S1 topic one"},
						{ChannelID: ch.ID, SessionID: "s1", ID: "s1_m2", Time: t0.Add(time.Minute), SenderID: "u1", Type: "text", Content: "S1 topic two"},
					},
					{ChannelID: ch.ID, SessionID: "s2"}: {
						{ChannelID: ch.ID, SessionID: "s2", ID: "s2_m1", Time: t0.Add(2 * time.Minute), SenderID: "u2", Type: "text", Content: "S2 topic one"},
						{ChannelID: ch.ID, SessionID: "s2", ID: "s2_m2", Time: t0.Add(3 * time.Minute), SenderID: "u2", Type: "text", Content: "S2 topic two"},
					},
				},
				failSess: map[model.SessionRef]error{},
			}

			collector := model.NewRunCollector()
			runCtx := model.WithRunCollector(adminCtx, collector)
			injectedErr := errors.ErrInternal.New("injected multi-free batch 2 write failure")
			spy := &spyWorkspaceTables{inner: ws, failInsertOnCall: 2, failErr: injectedErr}

			var llmCalls atomic.Int32
			svc := analyze.New(
				stubCh,
				stubModels{},
				funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
					n := llmCalls.Add(1)
					return llm.Response{
						Status: "completed",
						Text:   fmt.Sprintf(`{"items":[{"Topic":"MultiFree %d","message":"⟦1⟧"}],"chunkSummary":"mf%d"}`, n, n),
					}, nil
				}),
				spy, nil, nil,
			)

			out, err := svc.Map(runCtx, analyze.MapInput{
				Sessions: []analyze.MapSessionRef{
					{ChannelID: ch.ID, SessionID: "s1"},
					{ChannelID: ch.ID, SessionID: "s2"},
				},
				Start:          t0.Add(-time.Minute).Format(time.RFC3339),
				End:            t0.Add(time.Hour).Format(time.RFC3339),
				Timezone:       "UTC",
				MaxConcurrency: 1,
				Prompt:         "Extract topics",
				Table:          tablePath,
			})
			if err == nil || !strings.Contains(err.Error(), "injected multi-free batch 2 write failure") {
				t.Fatalf("expected injected multi-free write error, got %v", err)
			}
			if out.Stats.SucceededChunks != 1 || out.Stats.SucceededMessages != 2 {
				t.Fatalf("expected s1 succeeded (1 chunk, 2 msgs), got %+v", out.Stats)
			}
			if out.Stats.FailedChunks != 1 || out.Stats.FailedMessages != 2 || len(out.FailedChunks) != 1 {
				t.Fatalf("expected s2 failed (1 chunk, 2 msgs), got stats=%+v failed=%+v", out.Stats, out.FailedChunks)
			}
			if out.FailedChunks[0].SessionID != "s2" || !strings.Contains(out.FailedChunks[0].Error, "table write failed:") {
				t.Fatalf("unexpected failed chunk: %+v", out.FailedChunks[0])
			}
			totals, netGaps := collector.CoverageSnapshot()
			if totals == nil || totals.SucceededMessages != 2 || totals.FailedMessages != 2 {
				t.Fatalf("unexpected collector totals: %+v", totals)
			}
			if len(netGaps) != 1 || netGaps[0].SessionID != "s2" || !strings.Contains(netGaps[0].Error, "table write failed:") {
				t.Fatalf("expected netGap for s2 write failure, got %+v", netGaps)
			}
		})
	})

	t.Run("multi_session_bucketed", func(t *testing.T) {
		t.Parallel()
		dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
			ws := workspace.New(store, nil)
			ch, err := store.EnsureChannel(t.Context(), "discord", "p0-multi-bucket-fail")
			if err != nil {
				t.Fatal(err)
			}
			const tablePath = "/collections/P0/MultiBucketFail"
			if res, err := ws.CreateTable(adminCtx, jsontext.Value(fmt.Sprintf(`{
				"path": %q,
				"fields": [
					{"name": "Session", "kind": "session"},
					{"name": "Summary", "kind": "text"}
				]
			}`, tablePath)), ""); err != nil || res.Status != "committed" {
				t.Fatalf("CreateTable: %+v %v", res, err)
			}

			t0 := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
			stubCh := &multiStubChannels{
				channels: map[base.ChannelID]model.Channel{ch.ID: ch},
				sessions: map[model.SessionRef]model.Session{
					{ChannelID: ch.ID, SessionID: "sb1"}: {ID: "sb1", ChannelID: ch.ID, Name: "SB1"},
					{ChannelID: ch.ID, SessionID: "sb2"}: {ID: "sb2", ChannelID: ch.ID, Name: "SB2"},
				},
				messages: map[model.SessionRef][]model.Message{
					{ChannelID: ch.ID, SessionID: "sb1"}: {
						{ChannelID: ch.ID, SessionID: "sb1", ID: "sb1_m1", Time: t0, SenderID: "u1", Type: "text", Content: "SB1 content"},
					},
					{ChannelID: ch.ID, SessionID: "sb2"}: {
						{ChannelID: ch.ID, SessionID: "sb2", ID: "sb2_m1", Time: t0.Add(time.Minute), SenderID: "u2", Type: "text", Content: "SB2 content"},
					},
				},
				failSess: map[model.SessionRef]error{},
			}

			collector := model.NewRunCollector()
			runCtx := model.WithRunCollector(adminCtx, collector)
			injectedErr := errors.ErrInternal.New("injected multi-bucket batch 2 write failure")
			spy := &spyWorkspaceTables{inner: ws, failInsertOnCall: 2, failErr: injectedErr}

			svc := analyze.New(
				stubCh,
				stubModels{},
				funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
					return llm.Response{
						Status: "completed",
						Text:   `{"items":[{"Summary":"Session summary"}],"chunkSummary":"ok"}`,
					}, nil
				}),
				spy, nil, nil,
			)

			out, err := svc.Map(runCtx, analyze.MapInput{
				Sessions: []analyze.MapSessionRef{
					{ChannelID: ch.ID, SessionID: "sb1"},
					{ChannelID: ch.ID, SessionID: "sb2"},
				},
				Start:          t0.Add(-time.Minute).Format(time.RFC3339),
				End:            t0.Add(time.Hour).Format(time.RFC3339),
				Grain:          "session",
				Timezone:       "UTC",
				MaxConcurrency: 1,
				Prompt:         "Summarize session",
				Table:          tablePath,
				Set:            map[string]any{"Session": "$session.uri"},
				Match:          []string{"Session"},
			})
			if err == nil || !strings.Contains(err.Error(), "injected multi-bucket batch 2 write failure") {
				t.Fatalf("expected injected multi-bucket write error, got %v", err)
			}
			if out.Stats.SucceededChunks != 1 || out.Stats.SucceededMessages != 1 {
				t.Fatalf("expected sb1 succeeded, got %+v", out.Stats)
			}
			if out.Stats.FailedChunks != 1 || out.Stats.FailedMessages != 1 || len(out.FailedChunks) != 1 {
				t.Fatalf("expected sb2 failed, got stats=%+v failed=%+v", out.Stats, out.FailedChunks)
			}
			if out.FailedChunks[0].SessionID != "sb2" || !strings.Contains(out.FailedChunks[0].Error, "table write failed:") {
				t.Fatalf("unexpected failed chunk: %+v", out.FailedChunks[0])
			}
			totals, netGaps := collector.CoverageSnapshot()
			if totals == nil || totals.SucceededMessages != 1 || totals.FailedMessages != 1 {
				t.Fatalf("unexpected collector totals: %+v", totals)
			}
			if len(netGaps) != 1 || netGaps[0].SessionID != "sb2" || !strings.Contains(netGaps[0].Error, "table write failed:") {
				t.Fatalf("expected netGap for sb2 write failure, got %+v", netGaps)
			}
		})
	})

	t.Run("poison_bisect_write_failure_single_and_multi", func(t *testing.T) {
		t.Parallel()
		for _, multi := range []bool{false, true} {
			name := "single"
			if multi {
				name = "multi"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
					adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
					ws := workspace.New(store, nil)
					ch, err := store.EnsureChannel(t.Context(), "discord", "p0-poison-"+name)
					if err != nil {
						t.Fatal(err)
					}
					tablePath := "/collections/P0/PoisonWriteFail_" + name
					if res, err := ws.CreateTable(adminCtx, jsontext.Value(fmt.Sprintf(`{
						"path": %q,
						"fields": [
							{"name": "Topic", "kind": "text", "primary": true},
							{"name": "message", "kind": "message"}
						]
					}`, tablePath)), ""); err != nil || res.Status != "committed" {
						t.Fatalf("CreateTable: %+v %v", res, err)
					}

					t0 := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
					msgs := make([]model.Message, 20)
					for i := range 20 {
						msgs[i] = model.Message{
							ChannelID: ch.ID, SessionID: "grp_poison",
							ID: fmt.Sprintf("pm_%02d", i+1), Time: t0.Add(time.Duration(i) * time.Minute),
							SenderID: "u1", Type: "text", Content: fmt.Sprintf("Normal message %02d", i+1),
						}
					}

					collector := model.NewRunCollector()
					runCtx := model.WithRunCollector(adminCtx, collector)
					injectedErr := errors.ErrInternal.New("injected poison recovery write failure")
					spy := &spyWorkspaceTables{inner: ws, failInsertOnCall: 1, failErr: injectedErr}

					var llmCalls atomic.Int32
					svc := analyze.New(
						&stubChannels{ch: ch, sess: model.Session{ID: "grp_poison", ChannelID: ch.ID}, messages: msgs},
						stubModels{},
						funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
							if llmCalls.Add(1) == 1 {
								return llm.Response{}, llm.ErrContentFilter.New("synthetic content filter on full chunk")
							}
							return llm.Response{
								Status: "completed",
								Text:   `{"items":[{"Topic":"Recovered","message":"⟦1⟧"}],"chunkSummary":"recovered"}`,
							}, nil
						}),
						spy, nil, nil,
					)
					svc.SetRetryBackoffs(0)

					in := analyze.MapInput{
						Start:          t0.Add(-time.Minute).Format(time.RFC3339),
						End:            t0.Add(time.Hour).Format(time.RFC3339),
						Timezone:       "UTC",
						MaxConcurrency: 1,
						Prompt:         "Extract topics",
						Table:          tablePath,
					}
					if multi {
						in.Sessions = []analyze.MapSessionRef{{ChannelID: ch.ID, SessionID: "grp_poison"}}
					} else {
						in.ChannelID = ch.ID
						in.SessionID = "grp_poison"
					}

					out, err := svc.Map(runCtx, in)
					if err == nil || !strings.Contains(err.Error(), "injected poison recovery write failure") {
						t.Fatalf("expected poison recovery write error, got %v", err)
					}
					if out.Stats.SucceededChunks != 0 || out.Stats.SucceededMessages != 0 {
						t.Fatalf("recovered chunk with failed write must not be counted as succeeded, got %+v", out.Stats)
					}
					if out.Stats.FailedChunks == 0 || out.Stats.FailedMessages != 20 || len(out.FailedChunks) == 0 {
						t.Fatalf("expected failed chunk with 20 failed messages, got stats=%+v failed=%+v", out.Stats, out.FailedChunks)
					}
					if !strings.Contains(out.FailedChunks[0].Error, "table write failed:") {
						t.Fatalf("expected table write failed error, got %+v", out.FailedChunks[0])
					}
					totals, netGaps := collector.CoverageSnapshot()
					if totals == nil || totals.SucceededMessages != 0 || totals.FailedMessages != 20 || len(netGaps) == 0 {
						t.Fatalf("unexpected collector snapshot: totals=%+v netGaps=%+v", totals, netGaps)
					}
					if !strings.Contains(netGaps[0].Error, "table write failed:") {
						t.Fatalf("expected table write failed in netGap, got %+v", netGaps[0])
					}
				})
			})
		}
	})

	t.Run("poison_bisect_middle_subfailure_non_overlapping_write_failure", func(t *testing.T) {
		t.Parallel()
		for _, multi := range []bool{false, true} {
			name := "single"
			if multi {
				name = "multi"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
					adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
					ws := workspace.New(store, nil)
					ch, err := store.EnsureChannel(t.Context(), "discord", "p0-m4-"+name)
					if err != nil {
						t.Fatal(err)
					}
					tablePath := "/collections/P0/PoisonMiddleWriteFail_" + name
					if res, err := ws.CreateTable(adminCtx, jsontext.Value(fmt.Sprintf(`{
						"path": %q,
						"fields": [
							{"name": "Topic", "kind": "text", "primary": true},
							{"name": "message", "kind": "message"}
						]
					}`, tablePath)), ""); err != nil || res.Status != "committed" {
						t.Fatalf("CreateTable: %+v %v", res, err)
					}

					t0 := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
					msgs := make([]model.Message, 40)
					for i := range 40 {
						content := fmt.Sprintf("Clean message %02d", i+1)
						if i+1 >= 11 && i+1 <= 20 {
							content = fmt.Sprintf("POISON_LEAF_MARKER %02d", i+1)
						}
						msgs[i] = model.Message{
							ChannelID: ch.ID, SessionID: "grp_m4",
							ID: fmt.Sprintf("pm_%02d", i+1), Time: t0.Add(time.Duration(i) * time.Minute),
							SenderID: "u1", Type: "text", Content: content,
						}
					}

					collector := model.NewRunCollector()
					runCtx := model.WithRunCollector(adminCtx, collector)
					injectedErr := errors.ErrInternal.New("injected partial bisect write failure")
					spy := &spyWorkspaceTables{inner: ws, failInsertOnCall: 1, failErr: injectedErr}

					svc := analyze.New(
						&stubChannels{ch: ch, sess: model.Session{ID: "grp_m4", ChannelID: ch.ID}, messages: msgs},
						stubModels{},
						funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
							var sb strings.Builder
							for _, m := range req.Messages {
								for _, p := range m.Parts {
									sb.WriteString(p.Text)
								}
							}
							if strings.Contains(sb.String(), "POISON_LEAF_MARKER") {
								return llm.Response{}, llm.ErrContentFilter.New("synthetic filter on middle leaf")
							}
							return llm.Response{
								Status: "completed",
								Text:   `{"items":[{"Topic":"Recovered segment","message":"⟦1⟧"}],"chunkSummary":"recovered"}`,
							}, nil
						}),
						spy, nil, nil,
					)
					svc.SetRetryBackoffs(0)

					in := analyze.MapInput{
						Start:          t0.Add(-time.Minute).Format(time.RFC3339),
						End:            t0.Add(time.Hour).Format(time.RFC3339),
						Timezone:       "UTC",
						MaxConcurrency: 1,
						Prompt:         "Extract topics",
						Table:          tablePath,
					}
					if multi {
						in.Sessions = []analyze.MapSessionRef{{ChannelID: ch.ID, SessionID: "grp_m4"}}
					} else {
						in.ChannelID = ch.ID
						in.SessionID = "grp_m4"
					}

					out, err := svc.Map(runCtx, in)
					if err == nil || !strings.Contains(err.Error(), "injected partial bisect write failure") {
						t.Fatalf("expected partial bisect write error, got %v", err)
					}
					if out.Stats.SucceededChunks != 0 || out.Stats.SucceededMessages != 0 || out.Stats.FailedMessages != 40 {
						t.Fatalf("unexpected stats: %+v", out.Stats)
					}
					if len(out.FailedChunks) != 3 {
						t.Fatalf("expected 3 non-overlapping failedChunks (pm_01..pm_10, pm_11..pm_20, pm_21..pm_40), got %d: %+v", len(out.FailedChunks), out.FailedChunks)
					}
					wantRanges := []struct {
						startID string
						endID   string
						count   int
						isWrite bool
					}{
						{"pm_01", "pm_10", 10, true},
						{"pm_11", "pm_20", 10, false},
						{"pm_21", "pm_40", 20, true},
					}
					for idx, want := range wantRanges {
						fc := out.FailedChunks[idx]
						if fc.StartMsgID != want.startID || fc.EndMsgID != want.endID || fc.MessageCount != want.count {
							t.Fatalf("failedChunks[%d] = (%s..%s count=%d), want (%s..%s count=%d); all=%+v",
								idx, fc.StartMsgID, fc.EndMsgID, fc.MessageCount, want.startID, want.endID, want.count, out.FailedChunks)
						}
						hasWriteErr := strings.Contains(fc.Error, "table write failed:")
						if hasWriteErr != want.isWrite {
							t.Fatalf("failedChunks[%d] error=%q wantWriteErr=%v", idx, fc.Error, want.isWrite)
						}
					}

					totals, netGaps := collector.CoverageSnapshot()
					if totals == nil || totals.SucceededMessages != 0 || totals.FailedMessages != 40 {
						t.Fatalf("unexpected collector totals: %+v", totals)
					}
					if len(netGaps) != 3 {
						t.Fatalf("expected 3 non-overlapping netGaps, got %d: %+v", len(netGaps), netGaps)
					}
					for idx, want := range wantRanges {
						g := netGaps[idx]
						if g.StartMsgID != want.startID || g.EndMsgID != want.endID {
							t.Fatalf("netGaps[%d] = (%s..%s), want (%s..%s); all=%+v",
								idx, g.StartMsgID, g.EndMsgID, want.startID, want.endID, netGaps)
						}
						hasWriteErr := strings.Contains(g.Error, "table write failed:")
						if hasWriteErr != want.isWrite {
							t.Fatalf("netGaps[%d] error=%q wantWriteErr=%v", idx, g.Error, want.isWrite)
						}
					}
				})
			})
		}
	})
}
