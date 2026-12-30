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

	"github.com/vibeidle/morning/internal/agent"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	aiservice "github.com/vibeidle/morning/internal/morning/service/ai"
	"github.com/vibeidle/morning/internal/morning/service/analyze"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	"github.com/vibeidle/morning/internal/workflow"
	workflowdb "github.com/vibeidle/morning/internal/workflow/db"
	execution "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

type stubChannels struct {
	ch        model.Channel
	sess      model.Session
	messages  []model.Message
	contacts  map[string]model.Contact
	pageSize  int
	listCalls atomic.Int32
}

func (s *stubChannels) GetChannel(_ context.Context, id string) (model.Channel, error) {
	if string(s.ch.ID) != id {
		return model.Channel{}, errors.ErrNotFound
	}
	return s.ch, nil
}

func (s *stubChannels) GetSession(_ context.Context, _ base.ChannelID, key string) (model.Session, error) {
	if s.sess.ID == key {
		return s.sess, nil
	}
	return model.Session{}, errors.ErrNotFound
}

func (s *stubChannels) ListMessages(_ context.Context, _ base.ChannelID, q model.MessageQuery) (model.MessagePage, error) {
	s.listCalls.Add(1)
	limit := s.pageSize
	if limit <= 0 {
		limit = q.Limit
		if limit <= 0 || limit > 50 {
			limit = 50
		}
	}
	if q.Before != "" {
		endIdx := len(s.messages)
		if q.Before != "END" {
			_, _ = fmt.Sscanf(q.Before, "idx:%d", &endIdx)
		}
		if endIdx <= 0 {
			return model.MessagePage{}, nil
		}
		if endIdx > len(s.messages) {
			endIdx = len(s.messages)
		}
		startIdx := max(0, endIdx-limit)
		page := model.MessagePage{Items: s.messages[startIdx:endIdx]}
		if startIdx > 0 {
			page.Pagination.HasMoreBefore = true
			page.Pagination.BeforeCursor = fmt.Sprintf("idx:%d", startIdx)
		}
		return page, nil
	}
	startIdx := 0
	if q.After != "" {
		_, _ = fmt.Sscanf(q.After, "idx:%d", &startIdx)
	}
	if startIdx >= len(s.messages) {
		return model.MessagePage{}, nil
	}
	endIdx := min(len(s.messages), startIdx+limit)
	page := model.MessagePage{Items: s.messages[startIdx:endIdx]}
	if endIdx < len(s.messages) {
		page.Pagination.HasMoreAfter = true
		page.Pagination.AfterCursor = fmt.Sprintf("idx:%d", endIdx)
	}
	return page, nil
}

func (s *stubChannels) GetContact(_ context.Context, _, key string, _ bool) (model.Contact, error) {
	if c, ok := s.contacts[key]; ok {
		return c, nil
	}
	return model.Contact{}, errors.ErrNotFound
}

type stubModels struct{}

func (stubModels) SelectModel(_ context.Context, _ string, _ llm.Requirements) (llm.ResolvedModel, error) {
	return llm.ResolvedModel{
		ModelID:  "test-model",
		Protocol: llm.ProtocolCompletions,
		Info:     llm.ModelInfo{Kind: llm.KindLLM},
	}, nil
}

type funcLLM func(ctx context.Context, req llm.Request) (llm.Response, error)

func (f funcLLM) Generate(ctx context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
	return f(ctx, req)
}

func TestAnalyzeMapInRunFlowConcurrencyAndStepPersistence(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		wfStore := workflowdb.New(handle)
		if err := wfStore.Migrate(t.Context()); err != nil {
			t.Fatal(err)
		}
		engine, err := workflow.New(t.Context(), wfStore, 2, 4, func(error) {})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(engine.Close)

		chID := base.NewChannelID()
		t0 := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
		var msgs []model.Message
		for i := range 9 {
			msgs = append(msgs, model.Message{
				ChannelID:  chID,
				SessionID:  "grp_vip",
				ID:         fmt.Sprintf("msg_%02d", i+1),
				Time:       t0.Add(time.Duration(i) * time.Hour),
				SenderID:   "u_alice",
				SenderName: "Alice",
				Type:       "text",
				Content:    fmt.Sprintf("Chunkable customer feedback item %d: %s", i+1, strings.Repeat("detail ", 30)),
			})
		}

		var inFlight atomic.Int32
		var maxInFlight atomic.Int32
		release := make(chan struct{})
		var releaseOnce sync.Once

		llmStub := funcLLM(func(ctx context.Context, req llm.Request) (llm.Response, error) {
			cur := inFlight.Add(1)
			for {
				prev := maxInFlight.Load()
				if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
					break
				}
			}
			defer inFlight.Add(-1)

			if cur >= 2 {
				releaseOnce.Do(func() { close(release) })
			}
			select {
			case <-release:
			case <-time.After(2 * time.Second):
				releaseOnce.Do(func() { close(release) })
			case <-ctx.Done():
				return llm.Response{}, ctx.Err()
			}

			return llm.Response{
				Status: "completed",
				Text:   `{"items":[{"title":"Feedback","content":"Observed issue","message":"#1"}],"summary":"chunk ok"}`,
				Usage:  &llm.Usage{Input: 100, Output: 40, Total: 140},
			}, nil
		})

		svc := analyze.New(
			&stubChannels{
				ch:       model.Channel{ID: chID, Name: "Discord"},
				sess:     model.Session{ID: "grp_vip", ChannelID: chID, Name: "VIP Group"},
				messages: msgs,
			},
			stubModels{},
			llmStub,
			nil,
			nil,
			nil,
		)
		svc.SetChunkBudget(160)

		runID := base.NewRunID()
		parentCallID := "tool_call_parent_123"
		var mapOut analyze.MapOutput
		var mapErr error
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
			ctx = model.WithToolCaller(ctx, "script_call", parentCallID)
			mapOut, mapErr = svc.Map(ctx, analyze.MapInput{
				ChannelID:      chID,
				SessionID:      "grp_vip",
				Start:          t0.Add(-time.Minute).Format(time.RFC3339),
				End:            t0.Add(10 * time.Hour).Format(time.RFC3339),
				Prompt:         "Extract customer feedback",
				MaxConcurrency: 4,
			})
			return workflow.Outcome{Status: "succeeded"}, mapErr
		}, func(_ context.Context, _ execution.Run) error {
			close(done)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		<-done

		if mapErr != nil {
			t.Fatalf("Map failed: %v", mapErr)
		}
		if mapOut.Stats.TotalChunks < 3 {
			t.Fatalf("expected >= 3 chunks, got %d", mapOut.Stats.TotalChunks)
		}
		if maxInFlight.Load() < 2 {
			t.Fatalf("expected concurrent chunk execution via flow.Submit, maxInFlight = %d, chunks = %d", maxInFlight.Load(), mapOut.Stats.TotalChunks)
		}
		if len(mapOut.FailedChunks) != 0 || mapOut.Stats.SucceededChunks != mapOut.Stats.TotalChunks {
			t.Fatalf("unexpected chunk stats: %+v", mapOut.Stats)
		}

		runRow, err := wfStore.Run(t.Context(), runID)
		if err != nil {
			t.Fatal(err)
		}
		if runRow.Stage != "analyze.map" || runRow.CompletedSteps != int64(mapOut.Stats.TotalChunks) || runRow.TotalSteps != int64(mapOut.Stats.TotalChunks) {
			t.Fatalf("unexpected run stage/progress: stage=%q completed=%d total=%d", runRow.Stage, runRow.CompletedSteps, runRow.TotalSteps)
		}

		steps, err := wfStore.Steps(t.Context(), runID, "", "", 100)
		if err != nil {
			t.Fatal(err)
		}
		if len(steps) != mapOut.Stats.TotalChunks {
			t.Fatalf("expected %d persisted step_runs, got %d", mapOut.Stats.TotalChunks, len(steps))
		}
		for _, st := range steps {
			if !strings.HasPrefix(st.Name, "analyze.map/chunk_") {
				t.Fatalf("unexpected step name: %q", st.Name)
			}
			inContent, err := wfStore.Content(t.Context(), st.InputContentID)
			if err != nil {
				t.Fatal(err)
			}
			var inObj struct {
				ParentID string `json:"parentID"`
			}
			if err := json.Unmarshal([]byte(inContent.Data), &inObj); err != nil || inObj.ParentID != parentCallID {
				t.Fatalf("step %s input missing parentID=%q: %s (%v)", st.Name, parentCallID, inContent.Data, err)
			}
			outContent, err := wfStore.Content(t.Context(), st.OutputContentID)
			if err != nil {
				t.Fatal(err)
			}
			var outObj struct {
				Usage *llm.Usage `json:"usage"`
			}
			if err := json.Unmarshal([]byte(outContent.Data), &outObj); err != nil || outObj.Usage == nil || outObj.Usage.Total != 140 {
				t.Fatalf("step %s output missing usage: %s", st.Name, outContent.Data)
			}
		}
	})
}

func TestAnalyzeMapTableDirectWriteLargeBatchAnchorsDedupAndFailureIsolation(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ws := workspace.New(store, nil)
		if err := ws.Initialize(t.Context()); err != nil {
			t.Fatal(err)
		}
		adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		ch, err := store.EnsureChannel(t.Context(), "discord", "vip-acct")
		if err != nil {
			t.Fatal(err)
		}

		tablePath := "/collections/Discord/VIP客户群A/客户反馈"
		createBody, err := json.Marshal(map[string]any{
			"path": tablePath,
			"fields": []map[string]any{
				{"name": "title", "kind": "text", "primary": true},
				{"name": "category", "kind": "select", "config": map[string]any{"options": []map[string]any{{"name": "bug"}, {"name": "feature"}}}},
				{"name": "message", "kind": "message"},
			},
			"initialView": map[string]any{"hidden": []string{"message"}},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ws.CreateTable(adminCtx, createBody, ""); err != nil {
			t.Fatalf("CreateTable: %v", err)
		}

		existingURI := uri.FormatMessageURI(string(ch.ID), "vip_room", "msg_01")
		seedInsert, _ := json.Marshal(map[string]any{
			"rows": []map[string]any{
				{"title": "Old title for msg 1", "category": "bug", "message": existingURI},
			},
		})
		targetJSON, _ := json.Marshal(tablePath)
		if _, err := ws.Insert(adminCtx, targetJSON, seedInsert, ""); err != nil {
			t.Fatalf("seed insert: %v", err)
		}

		t0 := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
		var msgs []model.Message
		for i := range 12 {
			msgs = append(msgs, model.Message{
				ChannelID:  ch.ID,
				SessionID:  "vip_room",
				ID:         fmt.Sprintf("msg_%02d", i+1),
				Time:       t0.Add(time.Duration(i) * time.Hour),
				SenderID:   "u_cust",
				SenderName: "Customer",
				Type:       "text",
				Content:    fmt.Sprintf("Customer note %d: %s", i+1, strings.Repeat("feedback ", 25)),
			})
		}

		var chunkCalls atomic.Int32
		llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
			userText := req.Messages[0].Parts[0].Text
			_, msgSection, _ := strings.Cut(userText, "\nmessages:\n")
			if strings.Contains(msgSection, "Customer note 10:") {
				return llm.Response{}, errors.ErrUpstream.New("simulated chunk failure")
			}
			chunkCalls.Add(1)
			if strings.Contains(msgSection, "Customer note 1:") {
				items := []map[string]any{
					{"title": "Updated title for msg 1", "category": "bug", "message": "#1"},
					{"title": "Anchored via messageAnchor", "category": "feature", "messageAnchor": "#2"},
					{"title": "Unanchored summary insight", "category": "insight", "message": ""},
					{"title": "Multi-anchor retained without URI", "category": "insight", "message": "#1-#2"},
					{"title": "Invalid anchor retained without URI", "category": "insight", "message": "#999"},
				}
				for j := range 120 {
					items = append(items, map[string]any{
						"title":    fmt.Sprintf("Bulk item A-%03d", j+1),
						"category": "feature",
					})
				}
				raw, _ := json.Marshal(map[string]any{"items": items, "summary": "chunk 1 ok"})
				return llm.Response{Status: "completed", Text: string(raw), Usage: &llm.Usage{Input: 200, Output: 100, Total: 300}}, nil
			}
			var items []map[string]any
			for j := range 60 {
				items = append(items, map[string]any{
					"title":    fmt.Sprintf("Bulk item B-%d-%02d", chunkCalls.Load(), j+1),
					"category": "bug",
					"message":  "",
				})
			}
			raw, _ := json.Marshal(map[string]any{"items": items, "summary": "chunk ok"})
			return llm.Response{Status: "completed", Text: string(raw), Usage: &llm.Usage{Input: 100, Output: 50, Total: 150}}, nil
		})

		svc := analyze.New(
			&stubChannels{
				ch:       ch,
				sess:     model.Session{ID: "vip_room", ChannelID: ch.ID, Name: "VIP客户群A"},
				messages: msgs,
			},
			stubModels{},
			llmStub,
			ws,
			nil,
			nil,
		)
		svc.SetChunkBudget(260)

		out, err := svc.Map(adminCtx, analyze.MapInput{
			ChannelID: ch.ID,
			SessionID: "vip_room",
			Start:     t0.Add(-time.Minute).Format(time.RFC3339),
			End:       t0.Add(24 * time.Hour).Format(time.RFC3339),
			Prompt:    "Extract all feedback items",
			Table:     tablePath,
		})
		if err != nil {
			t.Fatalf("Map failed: %v", err)
		}

		if len(out.Items) != 0 {
			t.Fatalf("table direct-write mode must not return full items, got %d", len(out.Items))
		}
		if len(out.SampleItems) != 5 {
			t.Fatalf("expected 5 sampleItems for >5 items, got %d", len(out.SampleItems))
		}
		if !out.SampleTruncated || out.SampleHint == "" || out.TotalRows == nil || *out.TotalRows < 200 {
			t.Fatalf("expected sampleTruncated=true, hint, and totalRows>=200, got truncated=%v hint=%q total=%v", out.SampleTruncated, out.SampleHint, out.TotalRows)
		}
		if out.UpdatedRows == nil || *out.UpdatedRows != 1 {
			t.Fatalf("expected updatedRows=1 for existing message anchor, got %v", out.UpdatedRows)
		}
		if out.InsertedRows == nil || *out.InsertedRows < 200 {
			t.Fatalf("expected >200 insertedRows across batches, got %v", out.InsertedRows)
		}
		if len(out.FailedChunks) != 1 || !strings.Contains(out.FailedChunks[0].Error, "simulated chunk failure") {
			t.Fatalf("expected exactly 1 failedChunk with error, got %+v", out.FailedChunks)
		}

		schemaPage, err := ws.TableSchema(adminCtx, targetJSON, jsontext.Value(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		var titleFieldID, msgFieldID base.WorkspaceFieldID
		for _, f := range schemaPage.Fields {
			if f.Name == "title" {
				titleFieldID = f.ID
			}
			if f.Name == "message" {
				msgFieldID = f.ID
			}
		}

		var allRows []model.TableRowValue
		after := ""
		for {
			q := map[string]any{"limit": 500}
			if after != "" {
				q["after"] = after
			}
			qRaw, _ := json.Marshal(q)
			page, err := ws.Rows(adminCtx, targetJSON, qRaw)
			if err != nil {
				t.Fatal(err)
			}
			allRows = append(allRows, page.Items...)
			if !page.Pagination.HasMoreAfter || page.Pagination.AfterCursor == "" {
				break
			}
			after = page.Pagination.AfterCursor
		}

		wantTotalRows := 1 + *out.InsertedRows
		if len(allRows) != wantTotalRows {
			t.Fatalf("table has %d rows, want %d (1 updated + %d inserted)", len(allRows), wantTotalRows, *out.InsertedRows)
		}

		msg1Matches := 0
		foundMsg2Anchor := false
		foundUnanchored := false
		foundMultiAnchorRetained := false
		foundInvalidAnchorRetained := false
		wantMsg2URI := uri.FormatMessageURI(string(ch.ID), "vip_room", "msg_02")

		for _, r := range allRows {
			var title string
			_ = json.Unmarshal(r.Values[string(titleFieldID)], &title)
			msgURIs := analyze.DecodeStringOrSlice(r.Values[string(msgFieldID)])
			switch title {
			case "Updated title for msg 1":
				msg1Matches++
				if len(msgURIs) != 1 || msgURIs[0] != existingURI {
					t.Fatalf("updated row has wrong message URI: %v", msgURIs)
				}
			case "Old title for msg 1":
				t.Fatalf("old row title should have been updated in place, not left stale")
			case "Anchored via messageAnchor":
				foundMsg2Anchor = len(msgURIs) == 1 && msgURIs[0] == wantMsg2URI
			case "Unanchored summary insight":
				foundUnanchored = len(msgURIs) == 0
			case "Multi-anchor retained without URI":
				foundMultiAnchorRetained = len(msgURIs) == 0
			case "Invalid anchor retained without URI":
				foundInvalidAnchorRetained = len(msgURIs) == 0
			}
		}
		if msg1Matches != 1 {
			t.Fatalf("expected 1 deduplicated updated row for msg_01, got %d", msg1Matches)
		}
		if !foundMsg2Anchor {
			t.Fatalf("expected messageAnchor #2 restored to %s", wantMsg2URI)
		}
		if !foundUnanchored || !foundMultiAnchorRetained || !foundInvalidAnchorRetained {
			t.Fatalf("expected unanchored/multi-anchor/invalid-anchor items retained with empty message: unanchored=%v multi=%v invalid=%v",
				foundUnanchored, foundMultiAnchorRetained, foundInvalidAnchorRetained)
		}
	})
}

func TestAnalyzeMapNonRunPoolAndSingleFormatRetry(t *testing.T) {
	t.Parallel()
	chID := base.NewChannelID()
	t0 := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	msgs := []model.Message{
		{ChannelID: chID, SessionID: "dm_bob", ID: "m1", Time: t0, SenderID: "u_bob", SenderName: "Bob", Type: "text", Content: "Let us ship on Friday"},
		{ChannelID: chID, SessionID: "dm_bob", ID: "m2", Time: t0.Add(time.Minute), SenderID: "u_me", IsSelf: true, Type: "text", Content: "Sounds good"},
	}

	var calls atomic.Int32
	llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
		n := calls.Add(1)
		if n == 1 {
			return llm.Response{Status: "completed", Text: "not json at all", Usage: &llm.Usage{Input: 50, Output: 10, Total: 60}}, nil
		}
		if len(req.Messages) != 2 {
			return llm.Response{}, fmt.Errorf("expected 2 clean User messages on retry (no RoleAssistant), got %d", len(req.Messages))
		}
		if req.Messages[0].Role != llm.RoleUser || req.Messages[1].Role != llm.RoleUser {
			return llm.Response{}, fmt.Errorf("expected both retry messages to be RoleUser for prompt cache preservation, got %v %v", req.Messages[0].Role, req.Messages[1].Role)
		}
		return llm.Response{
			Status: "completed",
			Text:   `{"items":[{"title":"Ship date","content":"Friday","message":"#1"},{"title":"General note","content":"All aligned"}],"summary":"retry ok"}`,
			Usage:  &llm.Usage{Input: 80, Output: 30, Total: 110},
		}, nil
	})

	svc := analyze.New(
		&stubChannels{ch: model.Channel{ID: chID, Name: "Slack"}, sess: model.Session{ID: "dm_bob", ChannelID: chID, Name: "Bob"}, messages: msgs},
		stubModels{},
		llmStub,
		nil,
		nil,
		nil,
	)

	out, err := svc.Map(t.Context(), analyze.MapInput{
		ChannelID: chID,
		SessionID: "dm_bob",
		Start:     t0.Add(-time.Minute).Format(time.RFC3339),
		End:       t0.Add(time.Hour).Format(time.RFC3339),
		Prompt:    "Extract commitments",
	})
	if err != nil {
		t.Fatalf("Map failed: %v", err)
	}
	if calls.Load() != 2 {
		t.Fatalf("expected 2 LLM calls (1 retry), got %d", calls.Load())
	}
	if out.Stats.Usage == nil || out.Stats.Usage.Total != 170 {
		t.Fatalf("expected combined retry usage 170, got %+v", out.Stats.Usage)
	}
	if len(out.Items) != 2 {
		t.Fatalf("expected 2 items, got %d", len(out.Items))
	}
	var first, second map[string]string
	_ = json.Unmarshal(out.Items[0], &first)
	_ = json.Unmarshal(out.Items[1], &second)
	wantURI := uri.FormatMessageURI(string(chID), "dm_bob", "m1")
	if first["message"] != wantURI {
		t.Fatalf("first item message = %q, want %q", first["message"], wantURI)
	}
	if second["message"] != "" {
		t.Fatalf("unanchored second item message = %q, want empty", second["message"])
	}
}

func TestEnsureDefaultSkillsIdempotentPreservesUserEdits(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ai := aiservice.New(store, nil, nil, nil)
		svc := analyze.New(nil, nil, nil, nil, nil, ai)

		if err := svc.Initialize(t.Context()); err != nil {
			t.Fatalf("first Initialize: %v", err)
		}
		seeded, err := ai.Skill(t.Context(), analyze.SkillAnalyzeSummaryID)
		if err != nil {
			t.Fatalf("seeded skill missing: %v", err)
		}
		if !strings.Contains(seeded.Content, "ANALYZE") || !strings.Contains(seeded.Content, "analyze.map") || !strings.Contains(seeded.Content, "reportPath") {
			t.Fatalf("seeded analyze-summary skill missing expected methodology: %s", seeded.Content)
		}

		custom := "User customized methodology v99"
		if _, err := ai.UpdateSkill(t.Context(), analyze.SkillAnalyzeSummaryID, nil, nil, &custom, nil); err != nil {
			t.Fatalf("UpdateSkill: %v", err)
		}
		if err := svc.Initialize(t.Context()); err != nil {
			t.Fatalf("second Initialize: %v", err)
		}
		after, err := ai.Skill(t.Context(), analyze.SkillAnalyzeSummaryID)
		if err != nil {
			t.Fatal(err)
		}
		if after.Content != custom {
			t.Fatalf("Initialize overwrote user-edited skill: got %q, want %q", after.Content, custom)
		}
	})
}

// Keep unused agent import check clean by testing EntryIDFrom parent resolution helper indirectly when agent package is linked.
var _ = agent.EntryIDFrom

func TestAnalyzeMapFetchRangePageLimitBoundary(t *testing.T) {
	t.Parallel()
	chID := base.NewChannelID()
	t0 := time.Date(2026, 12, 8, 8, 0, 0, 0, time.UTC)

	makeMsgs := func(n int) []model.Message {
		msgs := make([]model.Message, n)
		for i := range n {
			msgs[i] = model.Message{
				ChannelID:  chID,
				SessionID:  "grp_busy",
				ID:         fmt.Sprintf("m_%04d", i+1),
				Time:       t0.Add(time.Duration(i) * time.Second),
				SenderID:   "u_alice",
				SenderName: "Alice",
				Type:       "text",
				Content:    fmt.Sprintf("Message %d", i+1),
			}
		}
		return msgs
	}

	t.Run("exact_limit_200_pages_returns_complete_messages", func(t *testing.T) {
		t.Parallel()
		chStub := &stubChannels{
			ch:       model.Channel{ID: chID, Name: "Slack"},
			sess:     model.Session{ID: "grp_busy", ChannelID: chID, Name: "Busy Group"},
			messages: makeMsgs(200),
			pageSize: 1,
		}
		var llmCalls atomic.Int32
		llmStub := funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
			llmCalls.Add(1)
			return llm.Response{
				Status: "completed",
				Text:   `{"items":[{"title":"Ok","content":"Full range","message":"#1"}],"summary":"complete"}`,
			}, nil
		})
		svc := analyze.New(chStub, stubModels{}, llmStub, nil, nil, nil)
		out, err := svc.Map(t.Context(), analyze.MapInput{
			ChannelID: chID,
			SessionID: "grp_busy",
			Start:     t0.Add(-time.Minute).Format(time.RFC3339),
			End:       t0.Add(time.Hour).Format(time.RFC3339),
			Prompt:    "Extract summary",
		})
		if err != nil {
			t.Fatalf("expected 200 pages to succeed, got error: %v", err)
		}
		if chStub.listCalls.Load() != 200 {
			t.Fatalf("expected 200 ListMessages calls, got %d", chStub.listCalls.Load())
		}
		if out.Stats.TotalMessages != 200 || out.Stats.FilteredMessages != 200 {
			t.Fatalf("expected all 200 messages fetched, got total=%d filtered=%d", out.Stats.TotalMessages, out.Stats.FilteredMessages)
		}
		if llmCalls.Load() == 0 {
			t.Fatalf("expected LLM to run on complete 200-page range")
		}
	})

	t.Run("exceeding_limit_201_pages_returns_explicit_error", func(t *testing.T) {
		t.Parallel()
		chStub := &stubChannels{
			ch:       model.Channel{ID: chID, Name: "Slack"},
			sess:     model.Session{ID: "grp_busy", ChannelID: chID, Name: "Busy Group"},
			messages: makeMsgs(201),
			pageSize: 1,
		}
		var llmCalls atomic.Int32
		llmStub := funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
			llmCalls.Add(1)
			return llm.Response{Status: "completed", Text: `{"items":[],"summary":"should not run"}`}, nil
		})
		svc := analyze.New(chStub, stubModels{}, llmStub, nil, nil, nil)
		_, err := svc.Map(t.Context(), analyze.MapInput{
			ChannelID: chID,
			SessionID: "grp_busy",
			Start:     t0.Add(-time.Minute).Format(time.RFC3339),
			End:       t0.Add(time.Hour).Format(time.RFC3339),
			Prompt:    "Extract summary",
		})
		if err == nil {
			t.Fatalf("expected explicit error when range exceeds 200 pages, got nil (silent truncation)")
		}
		if !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("expected ErrInvalidArgument for oversized range, got %v", err)
		}
		msg := strings.ToLower(err.Error())
		if !strings.Contains(msg, "start") || !strings.Contains(msg, "end") {
			t.Fatalf("expected error to advise narrowing start/end range, got: %v", err)
		}
		if llmCalls.Load() != 0 {
			t.Fatalf("LLM must not run when message range is truncated, got %d calls", llmCalls.Load())
		}
	})
}

type pagedWorkspaceTables struct {
	analyze.WorkspaceTables
	pageLimit int
	rowsCalls atomic.Int32
}

func (w *pagedWorkspaceTables) Rows(ctx context.Context, target, raw jsontext.Value) (model.RowsPage, error) {
	w.rowsCalls.Add(1)
	var req map[string]any
	if err := json.Unmarshal(raw, &req); err != nil {
		return model.RowsPage{}, err
	}
	req["limit"] = w.pageLimit
	rewritten, err := json.Marshal(req)
	if err != nil {
		return model.RowsPage{}, err
	}
	return w.WorkspaceTables.Rows(ctx, target, rewritten)
}

func TestAnalyzeMapAnchorScanExceeds200PagesUpdatesInPlace(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ws := workspace.New(store, nil)
		if err := ws.Initialize(t.Context()); err != nil {
			t.Fatal(err)
		}
		adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		ch, err := store.EnsureChannel(t.Context(), "discord", "large-table-acct")
		if err != nil {
			t.Fatal(err)
		}

		tablePath := "/collections/Discord/LargeGroup/Feedback"
		createBody, err := json.Marshal(map[string]any{
			"path": tablePath,
			"fields": []map[string]any{
				{"name": "title", "kind": "text", "primary": true},
				{"name": "message", "kind": "message"},
			},
			"initialView": map[string]any{"hidden": []string{"message"}},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ws.CreateTable(adminCtx, createBody, ""); err != nil {
			t.Fatalf("CreateTable: %v", err)
		}

		targetJSON, _ := json.Marshal(tablePath)
		const fillerCount = 204
		fillerRows := make([]map[string]any, 0, fillerCount)
		for i := range fillerCount {
			fillerRows = append(fillerRows, map[string]any{
				"title":   fmt.Sprintf("Filler row %03d", i+1),
				"message": uri.FormatMessageURI(string(ch.ID), "large_room", fmt.Sprintf("filler_%03d", i+1)),
			})
		}
		for start := 0; start < len(fillerRows); start += 100 {
			end := min(start+100, len(fillerRows))
			seedBody, _ := json.Marshal(map[string]any{"rows": fillerRows[start:end]})
			if _, err := ws.Insert(adminCtx, targetJSON, seedBody, ""); err != nil {
				t.Fatalf("seed insert [%d:%d]: %v", start, end, err)
			}
		}

		t0 := time.Date(2026, 12, 8, 14, 0, 0, 0, time.UTC)
		msgs := []model.Message{
			{
				ChannelID:  ch.ID,
				SessionID:  "large_room",
				ID:         "msg_tail_target",
				Time:       t0,
				SenderID:   "u_vip",
				SenderName: "VIP",
				Type:       "text",
				Content:    "Important feedback anchored on page 205",
			},
		}

		var titleText string
		llmStub := funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
			raw, _ := json.Marshal(map[string]any{
				"items":   []map[string]any{{"title": titleText, "message": "#1"}},
				"summary": "single target",
			})
			return llm.Response{Status: "completed", Text: string(raw)}, nil
		})

		pagedWS := &pagedWorkspaceTables{WorkspaceTables: ws, pageLimit: 1}
		svc := analyze.New(
			&stubChannels{
				ch:       ch,
				sess:     model.Session{ID: "large_room", ChannelID: ch.ID, Name: "LargeGroup"},
				messages: msgs,
			},
			stubModels{},
			llmStub,
			pagedWS,
			nil,
			nil,
		)

		mapIn := analyze.MapInput{
			ChannelID: ch.ID,
			SessionID: "large_room",
			Start:     t0.Add(-time.Minute).Format(time.RFC3339),
			End:       t0.Add(time.Minute).Format(time.RFC3339),
			Prompt:    "Extract feedback",
			Table:     tablePath,
		}

		titleText = "First pass title"
		out1, err := svc.Map(adminCtx, mapIn)
		if err != nil {
			t.Fatalf("first Map failed: %v", err)
		}
		if out1.InsertedRows == nil || *out1.InsertedRows != 1 || out1.UpdatedRows == nil || *out1.UpdatedRows != 0 {
			t.Fatalf("first Map counts: inserted=%v updated=%v, want 1/0", out1.InsertedRows, out1.UpdatedRows)
		}

		pagedWS.rowsCalls.Store(0)
		titleText = "Second pass updated title"
		out2, err := svc.Map(adminCtx, mapIn)
		if err != nil {
			t.Fatalf("second Map failed: %v", err)
		}
		if pagedWS.rowsCalls.Load() != 1 {
			t.Fatalf("expected batch message anchor lookup to use 1 Rows call instead of full-table scan, got %d", pagedWS.rowsCalls.Load())
		}
		if out2.InsertedRows == nil || *out2.InsertedRows != 0 {
			t.Fatalf("second Map insertedRows = %v, want 0 (must not duplicate row on page 205)", out2.InsertedRows)
		}
		if out2.UpdatedRows == nil || *out2.UpdatedRows != 1 {
			t.Fatalf("second Map updatedRows = %v, want 1 (must update row on page 205 in place)", out2.UpdatedRows)
		}

		schemaPage, err := ws.TableSchema(adminCtx, targetJSON, jsontext.Value(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		var titleFieldID, msgFieldID base.WorkspaceFieldID
		for _, f := range schemaPage.Fields {
			switch f.Name {
			case "title":
				titleFieldID = f.ID
			case "message":
				msgFieldID = f.ID
			}
		}
		allRows, err := ws.Rows(adminCtx, targetJSON, jsontext.Value(`{"limit":500}`))
		if err != nil {
			t.Fatal(err)
		}
		if len(allRows.Items) != fillerCount+1 {
			t.Fatalf("table row count = %d, want %d", len(allRows.Items), fillerCount+1)
		}
		wantURI := uri.FormatMessageURI(string(ch.ID), "large_room", "msg_tail_target")
		matches := 0
		for _, r := range allRows.Items {
			uris := analyze.DecodeStringOrSlice(r.Values[string(msgFieldID)])
			if len(uris) == 1 && uris[0] == wantURI {
				matches++
				var gotTitle string
				_ = json.Unmarshal(r.Values[string(titleFieldID)], &gotTitle)
				if gotTitle != "Second pass updated title" {
					t.Fatalf("target row title = %q, want %q", gotTitle, "Second pass updated title")
				}
			}
		}
		if matches != 1 {
			t.Fatalf("expected exactly 1 row for target anchor %s, got %d", wantURI, matches)
		}
	})
}

type stalledWorkspaceTables struct {
	schema      model.SchemaPage
	onRows      func(call int32) (model.RowsPage, error)
	rowsCalls   atomic.Int32
	insertCalls atomic.Int32
	updateCalls atomic.Int32
}

func (s *stalledWorkspaceTables) TableSchema(_ context.Context, _, _ jsontext.Value) (model.SchemaPage, error) {
	return s.schema, nil
}

func (s *stalledWorkspaceTables) Rows(_ context.Context, _, _ jsontext.Value) (model.RowsPage, error) {
	n := s.rowsCalls.Add(1)
	if s.onRows != nil {
		return s.onRows(n)
	}
	return model.RowsPage{
		Items: []model.TableRowValue{
			{RowID: "row_1", Values: map[string]jsontext.Value{}},
		},
		Pagination: base.Pagination{
			HasMoreAfter: true,
			AfterCursor:  "stuck_cursor",
		},
	}, nil
}

func (s *stalledWorkspaceTables) Insert(_ context.Context, _, _ jsontext.Value, _ string) (model.WorkspaceWriteResult, error) {
	s.insertCalls.Add(1)
	return model.WorkspaceWriteResult{
		Status: "committed",
		Items:  []model.WorkspaceWriteItem{{Status: "applied", RowID: "row_inserted"}},
	}, nil
}

func (s *stalledWorkspaceTables) Update(_ context.Context, _, _ jsontext.Value, _ string) (model.WorkspaceWriteResult, error) {
	s.updateCalls.Add(1)
	return model.WorkspaceWriteResult{}, nil
}

func TestAnalyzeMapAnchorScanRejectsStalledPaginationAndRespectsCancel(t *testing.T) {
	t.Parallel()
	chID := base.NewChannelID()
	t0 := time.Date(2026, 12, 8, 15, 0, 0, 0, time.UTC)
	msgs := []model.Message{
		{ChannelID: chID, SessionID: "s1", ID: "m1", Time: t0, SenderID: "u1", Type: "text", Content: "hi"},
	}
	schema := model.SchemaPage{
		Complete: true,
		Fields: []model.TableFieldInfo{
			{ID: "fld_title", Name: "title", Kind: "text", Writable: true},
			{ID: "fld_msg", Name: "message", Kind: "message", Writable: true},
		},
	}
	llmStub := funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
		return llm.Response{Status: "completed", Text: `{"items":[{"title":"A","message":"#1"}],"chunkSummary":"single item"}`}, nil
	})
	mapIn := analyze.MapInput{
		ChannelID: chID,
		SessionID: "s1",
		Start:     t0.Add(-time.Minute).Format(time.RFC3339),
		End:       t0.Add(time.Minute).Format(time.RFC3339),
		Prompt:    "Extract",
		Table:     "/collections/Test/S1/Items",
	}

	t.Run("stalled_duplicate_cursor", func(t *testing.T) {
		t.Parallel()
		stalledWS := &stalledWorkspaceTables{schema: schema}
		svc := analyze.New(
			&stubChannels{ch: model.Channel{ID: chID, Name: "Test"}, sess: model.Session{ID: "s1", ChannelID: chID}, messages: msgs},
			stubModels{},
			llmStub,
			stalledWS,
			nil,
			nil,
		)
		_, err := svc.Map(t.Context(), mapIn)
		if err == nil {
			t.Fatalf("expected error when table anchor scan pagination stalls with duplicate cursor")
		}
		if stalledWS.insertCalls.Load() != 0 || stalledWS.updateCalls.Load() != 0 {
			t.Fatalf("must not write rows after stalled anchor scan: inserts=%d updates=%d", stalledWS.insertCalls.Load(), stalledWS.updateCalls.Load())
		}
	})

	t.Run("outer_cancel_mid_scan_completes_via_commit_ctx", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		cancelWS := &stalledWorkspaceTables{
			schema: schema,
			onRows: func(call int32) (model.RowsPage, error) {
				if call == 1 {
					cancel()
					return model.RowsPage{
						Items: []model.TableRowValue{
							{RowID: "row_1", Values: map[string]jsontext.Value{}},
						},
						Pagination: base.Pagination{
							HasMoreAfter: true,
							AfterCursor:  "cursor_1",
						},
					}, nil
				}
				return model.RowsPage{
					Items: []model.TableRowValue{
						{RowID: "row_2", Values: map[string]jsontext.Value{}},
					},
				}, nil
			},
		}
		svc := analyze.New(
			&stubChannels{ch: model.Channel{ID: chID, Name: "Test"}, sess: model.Session{ID: "s1", ChannelID: chID}, messages: msgs},
			stubModels{},
			llmStub,
			cancelWS,
			nil,
			nil,
		)
		_, err := svc.Map(ctx, mapIn)
		if err != nil {
			t.Fatalf("expected commitCtx to finish anchor scan and commit after outer cancel, got %v", err)
		}
		if cancelWS.rowsCalls.Load() != 2 {
			t.Fatalf("expected scan to complete both pages via commitCtx, got %d Rows calls", cancelWS.rowsCalls.Load())
		}
		if cancelWS.insertCalls.Load() != 1 {
			t.Fatalf("expected 1 insert commit after anchor scan completed, got inserts=%d updates=%d", cancelWS.insertCalls.Load(), cancelWS.updateCalls.Load())
		}
	})
}

func TestAnalyzeMapIdentityColumnResolutionBackfillAndXRef(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		ws := workspace.New(store, nil)
		ch, err := store.EnsureChannel(t.Context(), "discord", "analyze-identity-xref")
		if err != nil {
			t.Fatal(err)
		}

		tablePath := "/collections/Discord/产品出海群/核心议题与洞察"
		createBody := fmt.Sprintf(`{
			"path": %q,
			"fields": [
				{"name": "主题", "kind": "text", "primary": true},
				{"name": "负责人", "kind": "identity"},
				{"name": "相关人物", "kind": "identity", "config": {"multiple": true}},
				{"name": "message", "kind": "message"}
			],
			"initialView": {"hidden": ["message"]}
		}`, tablePath)
		if res, err := ws.CreateTable(adminCtx, jsontext.Value(createBody), ""); err != nil || res.Status != "committed" {
			t.Fatalf("CreateTable: %+v %v", res, err)
		}

		t0 := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
		msgs := []model.Message{
			{ChannelID: ch.ID, SessionID: "grp_out", ID: "m1", Time: t0, SenderID: "uid_alice", SenderName: "群昵称Alice", Type: "text", Content: "我们下周发布海外支付能力"},
			{ChannelID: ch.ID, SessionID: "grp_out", ID: "m2", Time: t0.Add(time.Minute), SenderID: "uid_bob", SenderName: "Bob", Type: "text", Content: "Stripe 结算周期偏长需要优化"},
			{ChannelID: ch.ID, SessionID: "grp_out", ID: "m3", Time: t0.Add(2 * time.Minute), SenderID: "uid_bob", SenderName: "Bob", Type: "text", Content: "另外本地化定价也要同步"},
		}
		contacts := map[string]model.Contact{
			"uid_alice": {ChannelID: ch.ID, ID: "uid_alice", Name: "AliceNick", DisplayName: "Alice Display", Remark: "张总"},
			"uid_bob":   {ChannelID: ch.ID, ID: "uid_bob", Name: "Bob", DisplayName: "Bob Chen"},
		}

		var capturedSchema jsontext.Value
		llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
			capturedSchema = req.OutputSchema
			resp := map[string]any{
				"chunkSummary": "讨论了海外支付能力上线、Stripe 结算周期痛点及本地化定价方案。",
				"items": []map[string]any{
					{
						"主题":      "海外支付能力发布",
						"负责人":     "张总",
						"相关人物":    []string{"Alice Display", "uid_bob", "不存在的神秘人"},
						"message": "#1",
					},
					{
						"主题":      "Stripe 结算周期痛点",
						"负责人":     "",
						"相关人物":    []string{},
						"message": "#2",
					},
					{
						"主题":      "全局综述无锚点",
						"负责人":     "未知路人",
						"相关人物":    []string{"未知路人"},
						"message": "",
					},
				},
			}
			raw, _ := json.Marshal(resp)
			return llm.Response{Status: "completed", Text: string(raw)}, nil
		})

		svc := analyze.New(
			&stubChannels{
				ch:       ch,
				sess:     model.Session{ID: "grp_out", ChannelID: ch.ID, Name: "产品出海群"},
				messages: msgs,
				contacts: contacts,
			},
			stubModels{},
			llmStub,
			ws,
			nil,
			nil,
		)

		out, err := svc.Map(adminCtx, analyze.MapInput{
			ChannelID: ch.ID,
			SessionID: "grp_out",
			Start:     t0.Add(-time.Minute).Format(time.RFC3339),
			End:       t0.Add(time.Hour).Format(time.RFC3339),
			Prompt:    "提取核心议题与痛点",
			Table:     tablePath,
		})
		if err != nil {
			t.Fatalf("Map failed: %v", err)
		}
		if out.InsertedRows == nil || *out.InsertedRows != 3 {
			t.Fatalf("expected 3 insertedRows (including row with unresolvable identity), got %v", out.InsertedRows)
		}
		if !strings.Contains(string(capturedSchema), `"相关人物"`) || !strings.Contains(string(capturedSchema), `"array"`) {
			t.Fatalf("expected multi-value identity array schema hint, got: %s", string(capturedSchema))
		}

		aliceURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, "uid_alice")
		bobURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, "uid_bob")

		aliceRefs, err := ws.IdentityReferences(adminCtx, aliceURI, model.Page{Limit: 10})
		if err != nil {
			t.Fatalf("IdentityReferences(alice): %v", err)
		}
		if len(aliceRefs) != 1 || aliceRefs[0].RowTitle != "海外支付能力发布" {
			t.Fatalf("alice XRef = %+v, want 1 row ref for 海外支付能力发布", aliceRefs)
		}

		bobRefs, err := ws.IdentityReferences(adminCtx, bobURI, model.Page{Limit: 10})
		if err != nil {
			t.Fatalf("IdentityReferences(bob): %v", err)
		}
		if len(bobRefs) != 1 || bobRefs[0].RowTitle != "海外支付能力发布" {
			t.Fatalf("bob XRef = %+v, want 1 row ref (explicit in row 1; multi-identity table must not mis-backfill empty columns in row 2)", bobRefs)
		}

		if len(out.Chunks) != 1 || !strings.Contains(out.Chunks[0].Summary, "Stripe 结算周期") {
			t.Fatalf("expected chunk summary populated, got %+v", out.Chunks)
		}
		if len(out.SampleItems) != 3 {
			t.Fatalf("expected all 3 compact sampleItems when total <= 40, got %d", len(out.SampleItems))
		}
		if len(out.TopSenders) != 2 || out.TopSenders[0].SenderID != "uid_bob" || out.TopSenders[0].MessageCount != 2 || out.TopSenders[0].IdentityURI != bobURI {
			t.Fatalf("unexpected topSenders: %+v", out.TopSenders)
		}
	})
}

type rejectingInsertTables struct {
	analyze.WorkspaceTables
}

func (r *rejectingInsertTables) Insert(_ context.Context, _, _ jsontext.Value, _ string) (model.WorkspaceWriteResult, error) {
	return model.WorkspaceWriteResult{
		Status: "failed",
		Error:  &model.WorkspaceError{Code: "not_found", Message: "simulated rejected batch"},
	}, nil
}

func TestAnalyzeMapFixupsM1M2M3M6M7(t *testing.T) {
	t.Parallel()

	t.Run("M1_invalid_channel_uri_dropped_without_breaking_batch_and_receipt_failure_surfaces_error", func(t *testing.T) {
		t.Parallel()
		dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
			ws := workspace.New(store, nil)
			ch, err := store.EnsureChannel(t.Context(), "discord", "analyze-m1")
			if err != nil {
				t.Fatal(err)
			}

			tablePath := "/collections/Discord/M1群/核心议题"
			createBody := fmt.Sprintf(`{
				"path": %q,
				"fields": [
					{"name": "主题", "kind": "text", "primary": true},
					{"name": "负责人", "kind": "identity"},
					{"name": "相关人物", "kind": "identity", "config": {"multiple": true}},
					{"name": "message", "kind": "message"}
				],
				"initialView": {"hidden": ["message"]}
			}`, tablePath)
			if res, err := ws.CreateTable(adminCtx, jsontext.Value(createBody), ""); err != nil || res.Status != "committed" {
				t.Fatalf("CreateTable: %+v %v", res, err)
			}

			t0 := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
			msgs := []model.Message{
				{ChannelID: ch.ID, SessionID: "grp_m1", ID: "m1", Time: t0, SenderID: "uid_alice", SenderName: "Alice", Type: "text", Content: "推进海外支付"},
				{ChannelID: ch.ID, SessionID: "grp_m1", ID: "m2", Time: t0.Add(time.Minute), SenderID: "uid_bob", SenderName: "Bob", Type: "text", Content: "优化结算周期"},
			}
			bogusChannelURI := uri.FormatIdentityURI(string(base.NewChannelID()), model.IdentityKindContact, "ghost_user")

			llmStub := funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
				resp := map[string]any{
					"chunkSummary": "讨论了海外支付和结算周期。",
					"items": []map[string]any{
						{"主题": "议题一", "负责人": "Alice", "相关人物": []string{"Alice", "Bob", bogusChannelURI}, "message": "#1"},
						{"主题": "议题二", "负责人": "Bob", "相关人物": []string{"Bob"}, "message": "#2"},
						{"主题": "议题三", "负责人": "", "相关人物": []string{}, "message": ""},
					},
				}
				raw, _ := json.Marshal(resp)
				return llm.Response{Status: "completed", Text: string(raw)}, nil
			})

			svc := analyze.New(
				&stubChannels{ch: ch, sess: model.Session{ID: "grp_m1", ChannelID: ch.ID, Name: "M1群"}, messages: msgs},
				stubModels{}, llmStub, ws, nil, nil,
			)
			out, err := svc.Map(adminCtx, analyze.MapInput{
				ChannelID: ch.ID, SessionID: "grp_m1",
				Start: t0.Add(-time.Minute).Format(time.RFC3339), End: t0.Add(time.Hour).Format(time.RFC3339),
				Prompt: "提取议题", Table: tablePath,
			})
			if err != nil {
				t.Fatalf("Map failed: %v", err)
			}
			if out.InsertedRows == nil || *out.InsertedRows != 3 {
				t.Fatalf("expected 3 insertedRows despite bogus cross-channel URI in row 1, got %v", out.InsertedRows)
			}
			bobURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, "uid_bob")
			bobRefs, err := ws.IdentityReferences(adminCtx, bobURI, model.Page{Limit: 10})
			if err != nil || len(bobRefs) != 2 {
				t.Fatalf("expected 2 bob refs across rows 1 & 2, got %+v (err=%v)", bobRefs, err)
			}

			rejectSvc := analyze.New(
				&stubChannels{ch: ch, sess: model.Session{ID: "grp_m1", ChannelID: ch.ID, Name: "M1群"}, messages: msgs},
				stubModels{}, llmStub, &rejectingInsertTables{WorkspaceTables: ws}, nil, nil,
			)
			_, rejectErr := rejectSvc.Map(adminCtx, analyze.MapInput{
				ChannelID: ch.ID, SessionID: "grp_m1",
				Start: t0.Add(-time.Minute).Format(time.RFC3339), End: t0.Add(time.Hour).Format(time.RFC3339),
				Prompt: "提取议题", Table: tablePath,
			})
			if rejectErr == nil {
				t.Fatalf("expected explicit error when table write receipt status is failed")
			}
		})
	})

	t.Run("M2_explicit_unknown_name_not_overwritten_by_anchor_sender_while_empty_still_backfills", func(t *testing.T) {
		t.Parallel()
		dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
			ws := workspace.New(store, nil)
			ch, err := store.EnsureChannel(t.Context(), "discord", "analyze-m2")
			if err != nil {
				t.Fatal(err)
			}
			tablePath := "/collections/Discord/M2群/任务"
			createBody := fmt.Sprintf(`{
				"path": %q,
				"fields": [
					{"name": "主题", "kind": "text", "primary": true},
					{"name": "负责人", "kind": "identity"},
					{"name": "message", "kind": "message"}
				],
				"initialView": {"hidden": ["message"]}
			}`, tablePath)
			if res, err := ws.CreateTable(adminCtx, jsontext.Value(createBody), ""); err != nil || res.Status != "committed" {
				t.Fatalf("CreateTable: %+v %v", res, err)
			}

			t0 := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
			msgs := []model.Message{
				{ChannelID: ch.ID, SessionID: "grp_m2", ID: "m1", Time: t0, SenderID: "uid_alice", SenderName: "Alice", Type: "text", Content: "第一条"},
				{ChannelID: ch.ID, SessionID: "grp_m2", ID: "m2", Time: t0.Add(time.Minute), SenderID: "uid_bob", SenderName: "Bob", Type: "text", Content: "我来处理结算"},
				{ChannelID: ch.ID, SessionID: "grp_m2", ID: "m3", Time: t0.Add(2 * time.Minute), SenderID: "uid_bob", SenderName: "Bob", Type: "text", Content: "法务由外部顾问跟进"},
			}
			llmStub := funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
				resp := map[string]any{
					"chunkSummary": "讨论了结算和法务分工。",
					"items": []map[string]any{
						{"主题": "空字段回填Bob", "负责人": "", "message": "#2"},
						{"主题": "明确未知路人不改写为Bob", "负责人": "未知路人", "message": "#3"},
					},
				}
				raw, _ := json.Marshal(resp)
				return llm.Response{Status: "completed", Text: string(raw)}, nil
			})
			svc := analyze.New(
				&stubChannels{ch: ch, sess: model.Session{ID: "grp_m2", ChannelID: ch.ID, Name: "M2群"}, messages: msgs},
				stubModels{}, llmStub, ws, nil, nil,
			)
			out, err := svc.Map(adminCtx, analyze.MapInput{
				ChannelID: ch.ID, SessionID: "grp_m2",
				Start: t0.Add(-time.Minute).Format(time.RFC3339), End: t0.Add(time.Hour).Format(time.RFC3339),
				Prompt: "提取任务", Table: tablePath,
			})
			if err != nil {
				t.Fatalf("Map failed: %v", err)
			}
			if out.InsertedRows == nil || *out.InsertedRows != 2 {
				t.Fatalf("expected 2 insertedRows, got %v", out.InsertedRows)
			}
			bobURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, "uid_bob")
			bobRefs, err := ws.IdentityReferences(adminCtx, bobURI, model.Page{Limit: 10})
			if err != nil {
				t.Fatalf("IdentityReferences(bob): %v", err)
			}
			if len(bobRefs) != 1 || bobRefs[0].RowTitle != "空字段回填Bob" {
				t.Fatalf("bob XRef = %+v, want only 1 ref (空字段回填Bob), must NOT backfill 明确未知路人不改写为Bob", bobRefs)
			}
		})
	})

	t.Run("M3_chunk_isolated_disambiguation_and_case_sensitive_exact_ids", func(t *testing.T) {
		t.Parallel()
		dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
			ws := workspace.New(store, nil)
			ch, err := store.EnsureChannel(t.Context(), "discord", "analyze-m3")
			if err != nil {
				t.Fatal(err)
			}
			tablePath := "/collections/Discord/M3群/成员记录"
			createBody := fmt.Sprintf(`{
				"path": %q,
				"fields": [
					{"name": "主题", "kind": "text", "primary": true},
					{"name": "负责人", "kind": "identity"},
					{"name": "message", "kind": "message"}
				],
				"initialView": {"hidden": ["message"]}
			}`, tablePath)
			if res, err := ws.CreateTable(adminCtx, jsontext.Value(createBody), ""); err != nil || res.Status != "committed" {
				t.Fatalf("CreateTable: %+v %v", res, err)
			}

			t0 := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
			msgs := []model.Message{
				{ChannelID: ch.ID, SessionID: "grp_m3", ID: "m1", Time: t0, SenderID: "u_lin_1", SenderName: "小林", Type: "text", Content: "第一片小林发言 " + strings.Repeat("alpha ", 35)},
				{ChannelID: ch.ID, SessionID: "grp_m3", ID: "m2", Time: t0.Add(time.Hour), SenderID: "u_lin_2", SenderName: "小林", Type: "text", Content: "第二片小林发言 " + strings.Repeat("beta ", 35)},
				{ChannelID: ch.ID, SessionID: "grp_m3", ID: "m3", Time: t0.Add(2 * time.Hour), SenderID: "Sam", SenderName: "SamUpper", Type: "text", Content: "Sam upper speaking"},
				{ChannelID: ch.ID, SessionID: "grp_m3", ID: "m4", Time: t0.Add(2*time.Hour + time.Minute), SenderID: "sam", SenderName: "SamLower", Type: "text", Content: "sam lower speaking"},
			}
			llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
				txt := req.Messages[0].Parts[0].Text
				switch {
				case strings.Contains(txt, "第一片小林发言"):
					return llm.Response{Status: "completed", Text: `{"chunkSummary":"第一片小林总结","items":[{"主题":"第一片无锚点记录","负责人":"小林","message":""}]}`}, nil
				case strings.Contains(txt, "第二片小林发言"):
					return llm.Response{Status: "completed", Text: `{"chunkSummary":"第二片小林总结","items":[{"主题":"第二片无锚点记录","负责人":"小林","message":""}]}`}, nil
				default:
					return llm.Response{Status: "completed", Text: `{"chunkSummary":"大小写ID测试","items":[{"主题":"大写Sam","负责人":"Sam","message":""},{"主题":"小写sam","负责人":"sam","message":""}]}`}, nil
				}
			})
			svc := analyze.New(
				&stubChannels{ch: ch, sess: model.Session{ID: "grp_m3", ChannelID: ch.ID, Name: "M3群"}, messages: msgs},
				stubModels{}, llmStub, ws, nil, nil,
			)
			svc.SetChunkBudget(80)
			zeroOverlap := 0
			out, err := svc.Map(adminCtx, analyze.MapInput{
				ChannelID: ch.ID, SessionID: "grp_m3",
				Start: t0.Add(-time.Minute).Format(time.RFC3339), End: t0.Add(4 * time.Hour).Format(time.RFC3339),
				Prompt: "提取成员记录", Table: tablePath, ContextOverlap: &zeroOverlap,
			})
			if err != nil {
				t.Fatalf("Map failed: %v", err)
			}
			if out.Stats.TotalChunks != 3 {
				t.Fatalf("expected 3 chunks, got %d", out.Stats.TotalChunks)
			}
			lin1Refs, err := ws.IdentityReferences(adminCtx, uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, "u_lin_1"), model.Page{Limit: 10})
			if err != nil || len(lin1Refs) != 1 || lin1Refs[0].RowTitle != "第一片无锚点记录" {
				t.Fatalf("u_lin_1 refs = %+v (err=%v), want 1 ref for 第一片无锚点记录", lin1Refs, err)
			}
			lin2Refs, err := ws.IdentityReferences(adminCtx, uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, "u_lin_2"), model.Page{Limit: 10})
			if err != nil || len(lin2Refs) != 1 || lin2Refs[0].RowTitle != "第二片无锚点记录" {
				t.Fatalf("u_lin_2 refs = %+v (err=%v), want 1 ref for 第二片无锚点记录", lin2Refs, err)
			}
			samUpperRefs, err := ws.IdentityReferences(adminCtx, uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, "Sam"), model.Page{Limit: 10})
			if err != nil || len(samUpperRefs) != 1 || samUpperRefs[0].RowTitle != "大写Sam" {
				t.Fatalf("Sam refs = %+v (err=%v), want 1 ref for 大写Sam", samUpperRefs, err)
			}
			samLowerRefs, err := ws.IdentityReferences(adminCtx, uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, "sam"), model.Page{Limit: 10})
			if err != nil || len(samLowerRefs) != 1 || samLowerRefs[0].RowTitle != "小写sam" {
				t.Fatalf("sam refs = %+v (err=%v), want 1 ref for 小写sam", samLowerRefs, err)
			}
		})
	})

	t.Run("M6_missing_chunkSummary_triggers_retry_and_isolates_failure_when_still_missing", func(t *testing.T) {
		t.Parallel()
		chID := base.NewChannelID()
		t0 := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
		msgs := []model.Message{
			{ChannelID: chID, SessionID: "s_m6", ID: "m1", Time: t0, SenderID: "u1", SenderName: "Alice", Type: "text", Content: "Discuss roadmap"},
		}

		var callsA atomic.Int32
		var schemaA jsontext.Value
		svcA := analyze.New(
			&stubChannels{ch: model.Channel{ID: chID, Name: "Slack"}, sess: model.Session{ID: "s_m6", ChannelID: chID}, messages: msgs},
			stubModels{},
			funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
				schemaA = req.OutputSchema
				if callsA.Add(1) == 1 {
					return llm.Response{Status: "completed", Text: `{"items":[{"title":"Roadmap","content":"Q1 plan"}]}`}, nil
				}
				return llm.Response{Status: "completed", Text: `{"items":[{"title":"Roadmap","content":"Q1 plan"}],"chunkSummary":"讨论了 Q1 路线图。"}`}, nil
			}),
			nil, nil, nil,
		)
		outA, err := svcA.Map(t.Context(), analyze.MapInput{
			ChannelID: chID, SessionID: "s_m6",
			Start: t0.Add(-time.Minute).Format(time.RFC3339), End: t0.Add(time.Hour).Format(time.RFC3339),
			Prompt: "Extract",
		})
		if err != nil {
			t.Fatalf("Map A failed: %v", err)
		}
		if callsA.Load() != 2 {
			t.Fatalf("expected retry when chunkSummary omitted, got %d calls", callsA.Load())
		}
		if !strings.Contains(string(schemaA), `"required":["items","chunkSummary"]`) {
			t.Fatalf("expected chunkSummary in schema required, got: %s", string(schemaA))
		}
		if outA.Stats.SucceededChunks != 1 || len(outA.Chunks) != 1 || strings.TrimSpace(outA.Chunks[0].Summary) == "" {
			t.Fatalf("expected recovered chunk with summary, got stats=%+v chunks=%+v", outA.Stats, outA.Chunks)
		}

		var callsB atomic.Int32
		svcB := analyze.New(
			&stubChannels{ch: model.Channel{ID: chID, Name: "Slack"}, sess: model.Session{ID: "s_m6", ChannelID: chID}, messages: msgs},
			stubModels{},
			funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
				callsB.Add(1)
				return llm.Response{Status: "completed", Text: `{"items":[{"title":"Roadmap","content":"Q1 plan"}]}`}, nil
			}),
			nil, nil, nil,
		)
		outB, err := svcB.Map(t.Context(), analyze.MapInput{
			ChannelID: chID, SessionID: "s_m6",
			Start: t0.Add(-time.Minute).Format(time.RFC3339), End: t0.Add(time.Hour).Format(time.RFC3339),
			Prompt: "Extract",
		})
		if err != nil {
			t.Fatalf("Map B returned top-level err: %v", err)
		}
		if callsB.Load() != 3 {
			t.Fatalf("expected 3 attempts before failing chunk, got %d", callsB.Load())
		}
		if outB.Stats.SucceededChunks != 0 || outB.Stats.FailedChunks != 1 || len(outB.FailedChunks) != 1 {
			t.Fatalf("expected failed chunk when chunkSummary persistently missing, got stats=%+v failed=%+v", outB.Stats, outB.FailedChunks)
		}
	})

	t.Run("M7_topSenders_counts_full_deduplicated_window_including_non_text_stickers", func(t *testing.T) {
		t.Parallel()
		chID := base.NewChannelID()
		t0 := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
		msgs := []model.Message{
			{ChannelID: chID, SessionID: "s_m7", ID: "m1", Time: t0, SenderID: "u_bob", SenderName: "Bob", Type: "text", Content: "Hello"},
			{ChannelID: chID, SessionID: "s_m7", ID: "m2", Time: t0.Add(time.Minute), SenderID: "u_bob", SenderName: "Bob", Type: "text", Content: "World"},
			{ChannelID: chID, SessionID: "s_m7", ID: "m3", Time: t0.Add(2 * time.Minute), SenderID: "u_bob", SenderName: "Bob", Type: "sticker", Content: ""},
			{ChannelID: chID, SessionID: "s_m7", ID: "m3", Time: t0.Add(2 * time.Minute), SenderID: "u_bob", SenderName: "Bob", Type: "sticker", Content: ""},
			{ChannelID: chID, SessionID: "s_m7", ID: "m4", Time: t0.Add(3 * time.Minute), SenderID: "u_alice", SenderName: "Alice", Type: "text", Content: "Hi"},
		}
		svc := analyze.New(
			&stubChannels{ch: model.Channel{ID: chID, Name: "Discord"}, sess: model.Session{ID: "s_m7", ChannelID: chID}, messages: msgs},
			stubModels{},
			funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
				return llm.Response{Status: "completed", Text: `{"items":[],"chunkSummary":"日常问候。"}`}, nil
			}),
			nil, nil, nil,
		)
		out, err := svc.Map(t.Context(), analyze.MapInput{
			ChannelID: chID, SessionID: "s_m7",
			Start: t0.Add(-time.Minute).Format(time.RFC3339), End: t0.Add(time.Hour).Format(time.RFC3339),
			Prompt: "Extract",
		})
		if err != nil {
			t.Fatalf("Map failed: %v", err)
		}
		if out.Stats.TotalMessages != 4 || out.Stats.FilteredMessages != 3 {
			t.Fatalf("expected total=4 filtered=3, got %+v", out.Stats)
		}
		if len(out.TopSenders) != 2 || out.TopSenders[0].SenderID != "u_bob" || out.TopSenders[0].MessageCount != 3 {
			t.Fatalf("expected Bob messageCount=3 (2 text + 1 sticker), got %+v", out.TopSenders)
		}
	})
}

func TestAnalyzeMapDefaultConcurrencyScalesToEightAndRespectsExplicit(t *testing.T) {
	t.Parallel()

	runCase := func(t *testing.T, msgCount, requestedConc, wantPeak int) {
		t.Helper()
		chID := base.NewChannelID()
		t0 := time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC)
		msgs := make([]model.Message, 0, msgCount)
		body := strings.Repeat("discussion payload ", 12)
		for i := range msgCount {
			msgs = append(msgs, model.Message{
				ChannelID:  chID,
				SessionID:  "s_conc",
				ID:         fmt.Sprintf("m_%02d", i+1),
				Time:       t0.Add(time.Duration(i) * time.Minute),
				SenderID:   "u_alice",
				SenderName: "Alice",
				Type:       "text",
				Content:    fmt.Sprintf("chunk %d %s", i+1, body),
			})
		}

		var inFlight atomic.Int32
		var peak atomic.Int32
		var entered atomic.Int32
		gate := make(chan struct{})
		var gateOnce sync.Once
		reached := make(chan struct{})
		var reachedOnce sync.Once

		svc := analyze.New(
			&stubChannels{ch: model.Channel{ID: chID, Name: "Discord"}, sess: model.Session{ID: "s_conc", ChannelID: chID}, messages: msgs},
			stubModels{},
			funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
				cur := inFlight.Add(1)
				for {
					prev := peak.Load()
					if cur <= prev || peak.CompareAndSwap(prev, cur) {
						break
					}
				}
				if int(entered.Add(1)) >= wantPeak {
					reachedOnce.Do(func() { close(reached) })
				}
				<-gate
				inFlight.Add(-1)
				return llm.Response{Status: "completed", Text: `{"items":[],"chunkSummary":"ok"}`}, nil
			}),
			nil, nil, nil,
		)
		svc.SetChunkBudget(40)

		go func() {
			select {
			case <-reached:
				time.Sleep(25 * time.Millisecond)
			case <-time.After(1500 * time.Millisecond):
			}
			gateOnce.Do(func() { close(gate) })
		}()

		out, err := svc.Map(t.Context(), analyze.MapInput{
			ChannelID:      chID,
			SessionID:      "s_conc",
			Start:          t0.Add(-time.Minute).Format(time.RFC3339),
			End:            t0.Add(time.Hour).Format(time.RFC3339),
			Prompt:         "Extract topics",
			MaxConcurrency: requestedConc,
		})
		gateOnce.Do(func() { close(gate) })
		if err != nil {
			t.Fatalf("Map failed: %v", err)
		}
		if out.Stats.TotalChunks != msgCount {
			t.Fatalf("expected %d chunks (1 msg/chunk with budget 40), got %d", msgCount, out.Stats.TotalChunks)
		}
		if got := int(peak.Load()); got != wantPeak {
			t.Fatalf("peak concurrency = %d, want %d (chunks=%d requested=%d)", got, wantPeak, out.Stats.TotalChunks, requestedConc)
		}
	}

	t.Run("default_3_chunks", func(t *testing.T) {
		t.Parallel()
		runCase(t, 3, 0, 3)
	})
	t.Run("default_8_chunks", func(t *testing.T) {
		t.Parallel()
		runCase(t, 8, 0, 8)
	})
	t.Run("default_12_chunks_capped_at_8", func(t *testing.T) {
		t.Parallel()
		runCase(t, 12, 0, 8)
	})
	t.Run("explicit_2_preserved", func(t *testing.T) {
		t.Parallel()
		runCase(t, 6, 2, 2)
	})
	t.Run("explicit_above_max_capped_at_8", func(t *testing.T) {
		t.Parallel()
		runCase(t, 10, 12, 8)
	})
}

type captureAdmissions struct{}

func (captureAdmissions) AdmitOneOff(_ context.Context, row model.RunAssignment, _ db.BindDestinations) (model.RunAssignment, error) {
	return row, nil
}

func TestSummarizeRunWorkflowFlowConcurrencyReachesEightAndRespectsCaps(t *testing.T) {
	t.Parallel()

	runCase := func(t *testing.T, engineSlots, requestedConc, wantPeak int) {
		t.Helper()
		dbtest.RunSQLite(t, func(t *testing.T, _ *db.Store, handle *database.Handle) {
			wfStore := workflowdb.New(handle)
			if err := wfStore.Migrate(t.Context()); err != nil {
				t.Fatal(err)
			}
			engine, err := workflow.New(t.Context(), wfStore, 4, engineSlots, func(error) {})
			if err != nil {
				t.Fatal(err)
			}
			defer engine.Close()

			const chunkCount = 8
			chID := base.NewChannelID()
			t0 := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
			msgs := make([]model.Message, 0, chunkCount)
			body := strings.Repeat("discussion payload ", 12)
			for i := range chunkCount {
				msgs = append(msgs, model.Message{
					ChannelID:  chID,
					SessionID:  "s_flow",
					ID:         fmt.Sprintf("m_%02d", i+1),
					Time:       t0.Add(time.Duration(i) * time.Minute),
					SenderID:   "u_alice",
					SenderName: "Alice",
					Type:       "text",
					Content:    fmt.Sprintf("chunk %d %s", i+1, body),
				})
			}

			var inFlight atomic.Int32
			var peak atomic.Int32
			var entered atomic.Int32
			gate := make(chan struct{})
			var gateOnce sync.Once
			reached := make(chan struct{})
			var reachedOnce sync.Once

			svc := analyze.New(
				&stubChannels{
					ch:       model.Channel{ID: chID, Name: "Discord"},
					sess:     model.Session{ID: "s_flow", ChannelID: chID, Name: "Flow Group"},
					messages: msgs,
				},
				stubModels{},
				funcLLM(func(ctx context.Context, _ llm.Request) (llm.Response, error) {
					cur := inFlight.Add(1)
					for {
						prev := peak.Load()
						if cur <= prev || peak.CompareAndSwap(prev, cur) {
							break
						}
					}
					if int(entered.Add(1)) >= wantPeak {
						reachedOnce.Do(func() { close(reached) })
					}
					select {
					case <-gate:
					case <-ctx.Done():
						inFlight.Add(-1)
						return llm.Response{}, ctx.Err()
					}
					inFlight.Add(-1)
					return llm.Response{Status: "completed", Text: `{"items":[],"chunkSummary":"ok"}`}, nil
				}),
				nil,
				captureAdmissions{},
				nil,
			)
			svc.SetChunkBudget(40)

			summaryRun, err := svc.Summarize(t.Context(), auth.LocalAdmin, model.RunOrigin{Kind: model.RunOriginAPI}, analyze.SummarizeInput{
				ChannelID: chID,
				SessionID: "s_flow",
				Start:     t0.Add(-time.Minute).Format(time.RFC3339),
				End:       t0.Add(time.Hour).Format(time.RFC3339),
			})
			if err != nil {
				t.Fatalf("Summarize: %v", err)
			}
			if summaryRun.MaxParallel != 8 {
				t.Fatalf("Summarize Run.MaxParallel = %d, want 8", summaryRun.MaxParallel)
			}

			go func() {
				select {
				case <-reached:
					time.Sleep(50 * time.Millisecond)
				case <-time.After(2 * time.Second):
				}
				gateOnce.Do(func() { close(gate) })
			}()

			var mapOut analyze.MapOutput
			var mapErr error
			done := make(chan struct{})
			_, err = engine.ClaimForeground(t.Context(), func() (execution.Run, error) {
				return summaryRun, nil
			}, func(ctx context.Context, _ execution.Run, flow *workflow.Flow) (workflow.Outcome, error) {
				ctx = workflow.WithFlow(ctx, flow)
				mapOut, mapErr = svc.Map(ctx, analyze.MapInput{
					ChannelID:      chID,
					SessionID:      "s_flow",
					Start:          t0.Add(-time.Minute).Format(time.RFC3339),
					End:            t0.Add(time.Hour).Format(time.RFC3339),
					Prompt:         "Extract topics",
					MaxConcurrency: requestedConc,
				})
				return workflow.Outcome{Status: "succeeded"}, mapErr
			}, func(_ context.Context, _ execution.Run) error {
				close(done)
				return nil
			})
			if err != nil {
				gateOnce.Do(func() { close(gate) })
				t.Fatalf("ClaimForeground: %v", err)
			}
			<-done
			gateOnce.Do(func() { close(gate) })

			if mapErr != nil {
				t.Fatalf("Map failed: %v", mapErr)
			}
			if mapOut.Stats.TotalChunks != chunkCount {
				t.Fatalf("TotalChunks = %d, want %d", mapOut.Stats.TotalChunks, chunkCount)
			}
			if got := int(peak.Load()); got != wantPeak {
				t.Fatalf("maxInFlight = %d, want %d (engineSlots=%d runMaxParallel=%d requestedConc=%d)", got, wantPeak, engineSlots, summaryRun.MaxParallel, requestedConc)
			}
		})
	}

	t.Run("default_summarize_run_reaches_8_in_one_wave", func(t *testing.T) {
		t.Parallel()
		runCase(t, 16, 0, 8)
	})
	t.Run("explicit_max_concurrency_2_caps_at_2", func(t *testing.T) {
		t.Parallel()
		runCase(t, 16, 2, 2)
	})
	t.Run("engine_slot_cap_2_caps_at_2", func(t *testing.T) {
		t.Parallel()
		runCase(t, 2, 0, 2)
	})
}
