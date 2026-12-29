package analyze_test

import (
	"context"
	"encoding/json/jsontext"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"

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
	workflowmodel "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

type multiStubChannels struct {
	mu        sync.Mutex
	channels  map[base.ChannelID]model.Channel
	sessions  map[model.SessionRef]model.Session
	messages  map[model.SessionRef][]model.Message
	failSess  map[model.SessionRef]error
	listCalls map[model.SessionRef]int
}

func (m *multiStubChannels) GetChannel(_ context.Context, id string) (model.Channel, error) {
	if ch, ok := m.channels[base.ChannelID(id)]; ok {
		return ch, nil
	}
	return model.Channel{}, errors.ErrNotFound
}

func (m *multiStubChannels) GetSession(_ context.Context, chID base.ChannelID, sessionID string) (model.Session, error) {
	if s, ok := m.sessions[model.SessionRef{ChannelID: chID, SessionID: sessionID}]; ok {
		return s, nil
	}
	return model.Session{}, errors.ErrNotFound
}

func (m *multiStubChannels) ListMessages(_ context.Context, chID base.ChannelID, q model.MessageQuery) (model.MessagePage, error) {
	ref := model.SessionRef{ChannelID: chID, SessionID: q.SessionID}
	if m.listCalls != nil {
		m.mu.Lock()
		m.listCalls[ref]++
		m.mu.Unlock()
	}
	if err, bad := m.failSess[ref]; bad {
		return model.MessagePage{}, err
	}
	return model.MessagePage{Items: m.messages[ref]}, nil
}

func TestAnalyzeMapMultiSessionTwelvePresalesGroupsAndMaxParallelOne(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		adminCtx := auth.WithPrincipal(ctx, &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		ws := workspace.New(store, nil)

		wfStore := workflowdb.New(handle)
		if err := wfStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		engine, err := workflow.New(zerolog.Nop().WithContext(ctx), wfStore, 2, 1, func(error) {})
		if err != nil {
			t.Fatal(err)
		}
		defer engine.Close()

		ch, err := store.EnsureChannel(ctx, "discord", "presales-multi")
		if err != nil {
			t.Fatal(err)
		}

		tablePath := "/collections/CRM/Presales"
		createBody := fmt.Sprintf(`{
			"path": %q,
			"fields": [
				{"name": "客户群", "kind": "identity"},
				{"name": "会话", "kind": "session"},
				{"name": "消息数", "kind": "number", "config": {"format": "integer"}},
				{"name": "商机阶段", "kind": "select", "config": {"options": [{"name": "初触"}, {"name": "方案中"}, {"name": "赢单"}]}},
				{"name": "摘要", "kind": "text"}
			]
		}`, tablePath)
		created, err := ws.CreateTable(adminCtx, jsontext.Value(createBody), "")
		if err != nil || created.Status != "committed" {
			t.Fatalf("CreateTable: %+v %v", created, err)
		}
		tableNodeID := created.Items[0].NodeID

		stubCh := &multiStubChannels{
			channels: map[base.ChannelID]model.Channel{ch.ID: ch},
			sessions: map[model.SessionRef]model.Session{},
			messages: map[model.SessionRef][]model.Message{},
			failSess: map[model.SessionRef]error{},
		}

		t0 := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
		sessionRefs := make([]analyze.MapSessionRef, 0, 12)
		for i := 1; i <= 12; i++ {
			sid := fmt.Sprintf("presales_%02d@group", i)
			ref := model.SessionRef{ChannelID: ch.ID, SessionID: sid}
			stubCh.sessions[ref] = model.Session{ID: sid, ChannelID: ch.ID, Name: fmt.Sprintf("Customer %02d", i), GroupID: sid}
			stubCh.messages[ref] = []model.Message{
				{ChannelID: ch.ID, SessionID: sid, ID: fmt.Sprintf("m%d_1", i), Time: t0.Add(time.Duration(i) * time.Minute), SenderID: fmt.Sprintf("u%d", i), SenderName: fmt.Sprintf("Lead %d", i), Type: "text", Content: fmt.Sprintf("Need enterprise quote for team %d", i)},
				{ChannelID: ch.ID, SessionID: sid, ID: fmt.Sprintf("m%d_2", i), Time: t0.Add(time.Duration(i)*time.Minute + 30*time.Second), SenderID: "sales_rep", SenderName: "Rep", Type: "text", Content: "Sending proposal today"},
			}
			sessionRefs = append(sessionRefs, analyze.MapSessionRef{ChannelID: ch.ID, SessionID: sid})
		}

		var llmCalls atomic.Int32
		llmStub := funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
			n := llmCalls.Add(1)
			return llm.Response{
				Status: "completed",
				Text:   fmt.Sprintf(`{"items":[{"商机阶段":"方案中","摘要":"Proposal sent #%d"}],"chunkSummary":"Proposal sent"}`, n),
			}, nil
		})

		svc := analyze.New(stubCh, stubModels{}, llmStub, ws, nil, nil)

		var mapOut analyze.MapOutput
		var mapErr error
		runCfg, _ := sqltype.EncodeJSON(map[string]any{"test": true})
		run, err := engine.Start(ctx, workflowmodel.Run{
			ID:          base.NewRunID(),
			OriginKind:  "api",
			Status:      "running",
			Config:      runCfg,
			MaxParallel: 1,
		}, func(runCtx context.Context, _ workflowmodel.Run, flow *workflow.Flow) (workflow.Outcome, error) {
			flowCtx := auth.WithPrincipal(workflow.WithFlow(runCtx, flow), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
			mapOut, mapErr = svc.Map(flowCtx, analyze.MapInput{
				Sessions: sessionRefs,
				Start:    "2026-12-10T00:00:00Z",
				End:      "2026-12-10T23:59:59Z",
				Grain:    "session",
				Prompt:   "Extract CRM status for each presales group",
				Table:    tablePath,
				Set: map[string]any{
					"客户群": "$session.identityURI",
					"会话":  "$session.uri",
					"消息数": "$unit.messageCount",
				},
				Match: []string{"客户群"},
			})
			if mapErr != nil {
				return workflow.Outcome{Status: "failed"}, mapErr
			}
			return workflow.Outcome{Status: "succeeded"}, nil
		}, nil)
		if err != nil {
			t.Fatalf("engine.Start: %v", err)
		}
		waitCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		if err := engine.Wait(waitCtx, run.ID); err != nil {
			t.Fatalf("engine.Wait (MaxParallel=1 deadlock check): %v", err)
		}
		if mapErr != nil {
			t.Fatalf("multi-session Map failed: %v", mapErr)
		}
		if mapOut.InsertedRows == nil || *mapOut.InsertedRows != 12 || len(mapOut.FailedSessions) != 0 {
			t.Fatalf("expected 12 inserted rows and 0 failed sessions, got %+v", mapOut)
		}

		var idRefCount int64
		if err := handle.Read().Model(&model.WorkspaceIdentityRef{}).Where("node_id = ?", tableNodeID).Count(&idRefCount).Error; err != nil {
			t.Fatal(err)
		}
		if idRefCount != 24 {
			t.Fatalf("expected 24 workspace_identity_refs rows (12 identity + 12 session), got %d", idRefCount)
		}

		grp1URI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindGroup, "presales_01@group")
		refs, err := ws.IdentityReferences(adminCtx, grp1URI, model.Page{Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		if len(refs) != 1 || refs[0].NodeID != tableNodeID {
			t.Fatalf("expected 1 table row reference for %s, got %+v", grp1URI, refs)
		}

		rerunOut, err := svc.Map(adminCtx, analyze.MapInput{
			Sessions: sessionRefs,
			Start:    "2026-12-10T00:00:00Z",
			End:      "2026-12-10T23:59:59Z",
			Grain:    "session",
			Prompt:   "Refresh CRM status",
			Table:    tablePath,
			Set: map[string]any{
				"客户群": "$session.identityURI",
				"会话":  "$session.uri",
				"消息数": "$unit.messageCount",
			},
			Match: []string{"客户群"},
		})
		if err != nil {
			t.Fatalf("rerun Map failed: %v", err)
		}
		if rerunOut.InsertedRows == nil || *rerunOut.InsertedRows != 0 || rerunOut.UpdatedRows == nil || *rerunOut.UpdatedRows != 12 {
			t.Fatalf("expected 0 inserted, 12 updated on rerun, got %+v", rerunOut)
		}
	})
}

func TestAnalyzeMapMultiSessionFaultIsolationAndValidation(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		collector := model.NewRunCollector()
		adminCtx := model.WithRunCollector(auth.WithPrincipal(ctx, &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin}), collector)
		ws := workspace.New(store, nil)

		ch, err := store.EnsureChannel(ctx, "discord", "fault-isolation")
		if err != nil {
			t.Fatal(err)
		}
		tablePath := "/collections/CRM/FaultTest"
		if res, err := ws.CreateTable(adminCtx, jsontext.Value(fmt.Sprintf(`{
			"path": %q,
			"fields": [
				{"name": "客户群", "kind": "identity"},
				{"name": "会话", "kind": "session"},
				{"name": "摘要", "kind": "text"}
			]
		}`, tablePath)), ""); err != nil || res.Status != "committed" {
			t.Fatalf("CreateTable: %+v %v", res, err)
		}

		t0 := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
		stubCh := &multiStubChannels{
			channels: map[base.ChannelID]model.Channel{ch.ID: ch},
			sessions: map[model.SessionRef]model.Session{},
			messages: map[model.SessionRef][]model.Message{},
			failSess: map[model.SessionRef]error{
				{ChannelID: ch.ID, SessionID: "bad_offline"}: model.ErrChannelOffline.Wrap(errors.ErrUnavailable, "channel offline"),
			},
		}
		var refs []analyze.MapSessionRef
		refs = append(refs, analyze.MapSessionRef{ChannelID: ch.ID, SessionID: "bad_offline"})
		for _, sid := range []string{"good_1", "good_2", "good_3"} {
			ref := model.SessionRef{ChannelID: ch.ID, SessionID: sid}
			stubCh.sessions[ref] = model.Session{ID: sid, ChannelID: ch.ID, Name: sid, GroupID: sid}
			stubCh.messages[ref] = []model.Message{
				{ChannelID: ch.ID, SessionID: sid, ID: sid + "_m1", Time: t0, SenderID: "u1", SenderName: "U1", Type: "text", Content: "hello " + sid},
			}
			refs = append(refs, analyze.MapSessionRef{ChannelID: ch.ID, SessionID: sid})
		}

		llmStub := funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
			return llm.Response{
				Status: "completed",
				Text:   `{"items":[{"摘要":"ok"}],"chunkSummary":"ok"}`,
			}, nil
		})
		svc := analyze.New(stubCh, stubModels{}, llmStub, ws, nil, nil)

		if _, err := svc.Map(adminCtx, analyze.MapInput{
			Sessions: refs,
			Start:    "2026-12-10",
			End:      "2026-12-10",
			Prompt:   "test",
		}); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("missing table err = %v, want ErrInvalidArgument", err)
		}
		if _, err := svc.Map(adminCtx, analyze.MapInput{
			ChannelID: ch.ID,
			SessionID: "good_1",
			Sessions:  refs,
			Start:     "2026-12-10",
			End:       "2026-12-10",
			Prompt:    "test",
			Table:     tablePath,
		}); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("mutually exclusive err = %v, want ErrInvalidArgument", err)
		}
		if _, err := svc.Map(adminCtx, analyze.MapInput{
			Sessions:   refs,
			Start:      "2026-12-10",
			End:        "2026-12-10",
			StartMsgID: "m1",
			Prompt:     "test",
			Table:      tablePath,
		}); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("startMsgID with sessions err = %v, want ErrInvalidArgument", err)
		}

		out, err := svc.Map(adminCtx, analyze.MapInput{
			Sessions: refs,
			Start:    "2026-12-10T00:00:00Z",
			End:      "2026-12-10T23:59:59Z",
			Grain:    "session",
			Prompt:   "Summarize",
			Table:    tablePath,
			Set: map[string]any{
				"客户群": "$session.identityURI",
				"会话":  "$session.uri",
			},
			Match: []string{"客户群"},
		})
		if err != nil {
			t.Fatalf("fault isolation Map returned top-level err: %v", err)
		}
		if out.InsertedRows == nil || *out.InsertedRows != 3 {
			t.Fatalf("expected 3 inserted rows, got %+v", out)
		}
		if len(out.FailedSessions) != 1 || out.FailedSessions[0].SessionID != "bad_offline" {
			t.Fatalf("expected 1 failedSession for bad_offline, got %+v", out.FailedSessions)
		}
		facts := collector.Facts()
		if len(facts.Gaps) != 1 || facts.Gaps[0].SessionID != "bad_offline" {
			t.Fatalf("expected 1 RunFacts.Gap for bad_offline, got %+v", facts.Gaps)
		}
	})
}

func TestAnalyzeMapMultiSessionPreFlightRejectsOverBudgetBeforeAnyLLMCall(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		adminCtx := auth.WithPrincipal(ctx, &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		ws := workspace.New(store, nil)

		ch, err := store.EnsureChannel(ctx, "discord", "preflight-budget")
		if err != nil {
			t.Fatal(err)
		}

		tablePath := "/collections/CRM/BudgetGuard"
		created, err := ws.CreateTable(adminCtx, jsontext.Value(fmt.Sprintf(`{
			"path": %q,
			"fields": [
				{"name": "客户群", "kind": "identity"},
				{"name": "会话", "kind": "session"},
				{"name": "摘要", "kind": "text"}
			]
		}`, tablePath)), "")
		if err != nil || created.Status != "committed" {
			t.Fatalf("CreateTable: %+v %v", created, err)
		}
		tableNodeID := created.Items[0].NodeID

		sampleMsg := model.Message{
			ChannelID:  ch.ID,
			SessionID:  "s_01",
			ID:         "m_01",
			Time:       time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC),
			SenderID:   "u1",
			SenderName: "User",
			Type:       "text",
			Content:    strings.Repeat("budget test payload ", 25),
		}
		perMsgTokens := analyze.EstimateMessageTokens(sampleMsg)
		if perMsgTokens <= 0 {
			t.Fatalf("expected positive token estimate, got %d", perMsgTokens)
		}
		chunkBudget := perMsgTokens * 2

		stubCh := &multiStubChannels{
			channels: map[base.ChannelID]model.Channel{ch.ID: ch},
			sessions: map[model.SessionRef]model.Session{},
			messages: map[model.SessionRef][]model.Message{},
			failSess: map[model.SessionRef]error{},
		}
		t0 := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
		sessionRefs := make([]analyze.MapSessionRef, 0, 50)
		for sIdx := 1; sIdx <= 50; sIdx++ {
			sid := fmt.Sprintf("heavy_session_%02d@group", sIdx)
			ref := model.SessionRef{ChannelID: ch.ID, SessionID: sid}
			stubCh.sessions[ref] = model.Session{ID: sid, ChannelID: ch.ID, Name: sid, GroupID: sid}
			msgs := make([]model.Message, 0, 20)
			for mIdx := 1; mIdx <= 20; mIdx++ {
				msgs = append(msgs, model.Message{
					ChannelID:  ch.ID,
					SessionID:  sid,
					ID:         fmt.Sprintf("s%02d_m%02d", sIdx, mIdx),
					Time:       t0.Add(time.Duration(mIdx) * time.Minute),
					SenderID:   "u1",
					SenderName: "User",
					Type:       "text",
					Content:    sampleMsg.Content,
				})
			}
			stubCh.messages[ref] = msgs
			sessionRefs = append(sessionRefs, analyze.MapSessionRef{ChannelID: ch.ID, SessionID: sid})
		}

		var llmCalls atomic.Int32
		llmStub := funcLLM(func(_ context.Context, _ llm.Request) (llm.Response, error) {
			llmCalls.Add(1)
			return llm.Response{
				Status: "completed",
				Text:   `{"items":[{"摘要":"should never execute"}],"chunkSummary":"should never execute"}`,
			}, nil
		})
		svc := analyze.New(stubCh, stubModels{}, llmStub, ws, nil, nil)
		svc.SetChunkBudget(chunkBudget)

		for _, tc := range []struct {
			name  string
			grain string
			refs  []analyze.MapSessionRef
		}{
			{name: "bucketed_50x10", grain: "session", refs: sessionRefs},
			{name: "unbucketed_25x10", grain: "", refs: sessionRefs[:25]},
		} {
			t.Run(tc.name, func(t *testing.T) {
				llmCalls.Store(0)
				_, err := svc.Map(adminCtx, analyze.MapInput{
					Sessions:       tc.refs,
					Start:          "2026-12-10T00:00:00Z",
					End:            "2026-12-10T23:59:59Z",
					Grain:          tc.grain,
					MaxConcurrency: 4,
					Prompt:         "Extract summaries",
					Table:          tablePath,
					Set: map[string]any{
						"客户群": "$session.identityURI",
						"会话":  "$session.uri",
					},
					Match: []string{"客户群"},
				})
				if !errors.Is(err, errors.ErrInvalidArgument) {
					t.Fatalf("expected ErrInvalidArgument for over-budget multi-session map, got %v", err)
				}
				if !strings.Contains(strings.ToLower(err.Error()), "split") {
					t.Fatalf("expected split hint in budget error, got %q", err.Error())
				}
				if gotCalls := llmCalls.Load(); gotCalls != 0 {
					t.Fatalf("expected 0 LLM calls before pre-flight rejection, got %d", gotCalls)
				}
				var rowCount int64
				if err := handle.Read().Model(&model.WorkspaceRow{}).Where("table_id = ?", tableNodeID).Count(&rowCount).Error; err != nil {
					t.Fatal(err)
				}
				if rowCount != 0 {
					t.Fatalf("expected 0 inserted rows after pre-flight rejection, got %d", rowCount)
				}
			})
		}

		t.Run("bounded_preflight_cache_and_wave_reload", func(t *testing.T) {
			stubCh.listCalls = map[model.SessionRef]int{}
			llmCalls.Store(0)
			waveRefs := make([]analyze.MapSessionRef, 0, 6)
			for i := 1; i <= 6; i++ {
				sid := fmt.Sprintf("wave_session_%02d@group", i)
				ref := model.SessionRef{ChannelID: ch.ID, SessionID: sid}
				stubCh.sessions[ref] = model.Session{ID: sid, ChannelID: ch.ID, Name: sid, GroupID: sid}
				stubCh.messages[ref] = []model.Message{{
					ChannelID:  ch.ID,
					SessionID:  sid,
					ID:         fmt.Sprintf("w%02d_m1", i),
					Time:       t0.Add(time.Duration(i) * time.Minute),
					SenderID:   "u1",
					SenderName: "User",
					Type:       "text",
					Content:    "short wave message",
				}}
				waveRefs = append(waveRefs, analyze.MapSessionRef{ChannelID: ch.ID, SessionID: sid})
			}
			out, err := svc.Map(adminCtx, analyze.MapInput{
				Sessions:       waveRefs,
				Start:          "2026-12-10T00:00:00Z",
				End:            "2026-12-10T23:59:59Z",
				Grain:          "session",
				MaxConcurrency: 2,
				Prompt:         "Extract summaries",
				Table:          tablePath,
				Set: map[string]any{
					"客户群": "$session.identityURI",
					"会话":  "$session.uri",
				},
				Match: []string{"客户群"},
			})
			if err != nil {
				t.Fatalf("wave reload Map failed: %v", err)
			}
			if out.InsertedRows == nil || *out.InsertedRows != 6 {
				t.Fatalf("expected 6 inserted rows, got %+v", out)
			}
			if gotCalls := llmCalls.Load(); gotCalls != 6 {
				t.Fatalf("expected 6 LLM calls, got %d", gotCalls)
			}
			for i, sr := range waveRefs {
				ref := model.SessionRef(sr)
				wantFetches := 2
				if i < 2 {
					wantFetches = 1
				}
				if got := stubCh.listCalls[ref]; got != wantFetches {
					t.Fatalf("session[%d] %s ListMessages calls = %d, want %d", i, sr.SessionID, got, wantFetches)
				}
			}
		})
	})
}
