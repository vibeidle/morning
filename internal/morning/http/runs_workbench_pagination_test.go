package http

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"
	"gorm.io/gorm"

	"github.com/vibeidle/morning/internal/base/auth"
	baseconf "github.com/vibeidle/morning/internal/base/conf"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	execsvc "github.com/vibeidle/morning/internal/morning/service/execution"
	"github.com/vibeidle/morning/internal/workflow"
	workflowdb "github.com/vibeidle/morning/internal/workflow/db"
	executionmodel "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

// TestWave4M2HandoffSnapshotZeroDrop verifies M2:
// When ClaimRun -> CreateRun handoff commits right after RunsDesc reads an empty workflow.runs table,
// RunsWorkbench MUST still return the Run exactly once (never queued=0, main=0, terminal=0).
func TestWave4M2HandoffSnapshotZeroDrop(t *testing.T) {
	t.Parallel()

	runScenario := func(t *testing.T, store *db.Store, wfStore *workflowdb.Store, wfHandle *database.Handle) {
		t.Helper()
		ctx := t.Context()
		eng, err := workflow.New(ctx, wfStore, 4, 2, func(error) {})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(eng.Close)
		executions := execsvc.New(store, wfStore, eng, nil)

		now := sqltype.NormalizeTime(time.Now())
		cfgRaw, _ := sqltype.EncodeJSON(model.RunConfig{Name: "Handoff Run", Subject: auth.LocalAdmin})
		handoffID := base.NewRunID()
		if _, err := store.AdmitImmediate(ctx, model.RunAssignment{
			ID:         handoffID,
			Lane:       "lane-m2-handoff",
			Subject:    auth.LocalAdmin,
			OriginKind: model.RunOriginSchedule,
			RunKind:    model.RunKindAutomation,
			Title:      "认领交接测试",
			SearchText: "认领交接测试",
			Config:     cfgRaw,
		}, nil); err != nil {
			t.Fatal(err)
		}

		const cbName = "test_m2_handoff_create_run"
		var triggered atomic.Bool
		var createErr error
		if err := wfHandle.Read().Callback().Query().After("gorm:query").Register(cbName, func(tx *gorm.DB) {
			if tx.Statement == nil {
				return
			}
			sqlStr := tx.Statement.SQL.String()
			if !strings.Contains(sqlStr, "runs") || !strings.Contains(sqlStr, "ORDER BY id DESC") {
				return
			}
			if triggered.CompareAndSwap(false, true) {
				createErr = wfStore.CreateRun(ctx, executionmodel.Run{
					ID:         handoffID,
					OriginKind: model.RunOriginSchedule,
					RunKind:    model.RunKindAutomation,
					Status:     "running",
					Title:      "认领交接测试",
					SearchText: "认领交接测试",
					Config:     cfgRaw,
					StartedAt:  now,
				})
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = wfHandle.Read().Callback().Query().Remove(cbName)
		})

		page, err := executions.RunsWorkbench(ctx, executionmodel.RunFilter{}, "all", "", 50)
		if err != nil {
			t.Fatalf("RunsWorkbench err = %v", err)
		}
		if createErr != nil {
			t.Fatalf("CreateRun inside AfterQuery failed: %v", createErr)
		}
		if !triggered.Load() {
			t.Fatalf("expected AfterQuery barrier on ORDER BY id DESC to trigger")
		}

		hits := 0
		for _, r := range page.Queued {
			if r.ID == handoffID {
				hits++
			}
		}
		for _, r := range page.Runs {
			if r.ID == handoffID {
				hits++
			}
		}
		for _, r := range page.UnrecordedTerminals {
			if r.ID == handoffID {
				hits++
			}
		}
		if hits != 1 {
			t.Fatalf("M2 violation: handoff run %s appeared %d times (queued=%d main=%d terminal=%d next=%q), want exactly 1",
				handoffID, hits, len(page.Queued), len(page.Runs), len(page.UnrecordedTerminals), page.NextCursor)
		}
	}

	t.Run("dual_backend_shared_handle", func(t *testing.T) {
		t.Parallel()
		dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
			wfStore := workflowdb.New(h)
			if err := wfStore.Migrate(t.Context()); err != nil {
				t.Fatal(err)
			}
			runScenario(t, store, wfStore, h)
		})
	})

	t.Run("sqlite_separate_reader_pool_like_prod", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		dir := t.TempDir()
		mCfg := database.DefaultConfig(database.SQLite)
		mCfg.SQLite.Path = filepath.Join(dir, "morning.db")
		mCfg.SQLite.Reader = database.PoolConfig{MaxOpen: 2, MaxIdle: 1}
		mHandle, err := database.Open(ctx, mCfg, zerolog.Nop())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = mHandle.Close() })
		store := db.New(mHandle)
		if err := store.Migrate(ctx); err != nil {
			t.Fatal(err)
		}

		wfCfg := database.DefaultConfig(database.SQLite)
		wfCfg.SQLite.Path = filepath.Join(dir, "workflow.db")
		wfCfg.SQLite.Reader = database.PoolConfig{MaxOpen: 2, MaxIdle: 1}
		wfHandle, err := database.Open(ctx, wfCfg, zerolog.Nop())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = wfHandle.Close() })
		wfStore := workflowdb.New(wfHandle)
		if err := wfStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		runScenario(t, store, wfStore, wfHandle)
	})
}

// TestWave4M3FixedSegmentsNo200Truncation verifies M3:
// Enqueue 402 assignments across distinct lanes, cancel every even one -> 201 queued + 201 unrecorded terminal,
// plus mix 5 claimed assignments already recorded in workflow.runs -> RunsWorkbench returns ALL 201 queued
// and ALL 201 unrecorded terminal IDs with exact counts and zero truncation at 200.
func TestWave4M3FixedSegmentsNo200Truncation(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		wfStore := workflowdb.New(h)
		if err := wfStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		eng, err := workflow.New(ctx, wfStore, 4, 2, func(error) {})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(eng.Close)
		executions := execsvc.New(store, wfStore, eng, nil)

		now := sqltype.NormalizeTime(time.Now())
		cfgRaw, _ := sqltype.EncodeJSON(model.RunConfig{Name: "M3 Batch", Subject: auth.LocalAdmin})

		wantQueued := make(map[base.RunID]bool, 201)
		wantTerminal := make(map[base.RunID]bool, 201)
		for i := range 402 {
			id := base.NewRunID()
			if _, err := store.AdmitAssignment(ctx, model.RunAssignment{
				ID:         id,
				Lane:       fmt.Sprintf("m3-lane-%03d", i),
				Subject:    auth.LocalAdmin,
				OriginKind: model.RunOriginSchedule,
				Title:      fmt.Sprintf("排队项 #%d", i),
				SearchText: fmt.Sprintf("排队项 #%d", i),
				Config:     cfgRaw,
			}, nil); err != nil {
				t.Fatal(err)
			}
			if i%2 == 0 {
				if _, err := store.CancelQueuedRun(ctx, id); err != nil {
					t.Fatal(err)
				}
				wantTerminal[id] = true
			} else {
				wantQueued[id] = true
			}
		}

		wantMain := make(map[base.RunID]bool, 5)
		for i := range 5 {
			id := base.NewRunID()
			if _, err := store.AdmitImmediate(ctx, model.RunAssignment{
				ID:         id,
				Lane:       fmt.Sprintf("m3-claimed-%d", i),
				Subject:    auth.LocalAdmin,
				OriginKind: model.RunOriginSchedule,
				Title:      fmt.Sprintf("已落库认领 #%d", i),
				SearchText: fmt.Sprintf("已落库认领 #%d", i),
				Config:     cfgRaw,
			}, nil); err != nil {
				t.Fatal(err)
			}
			if err := wfStore.CreateRun(ctx, executionmodel.Run{
				ID:         id,
				OriginKind: model.RunOriginSchedule,
				Status:     "running",
				Title:      fmt.Sprintf("已落库认领 #%d", i),
				SearchText: fmt.Sprintf("已落库认领 #%d", i),
				Config:     cfgRaw,
				StartedAt:  now,
			}); err != nil {
				t.Fatal(err)
			}
			wantMain[id] = true
		}

		page, err := executions.RunsWorkbench(ctx, executionmodel.RunFilter{}, "all", "", 50)
		if err != nil {
			t.Fatalf("RunsWorkbench err = %v", err)
		}
		if len(page.Queued) != 201 || page.QueuedTotal != 201 {
			t.Fatalf("M3 violation: len(Queued) = %d QueuedTotal = %d, want 201", len(page.Queued), page.QueuedTotal)
		}
		if len(page.UnrecordedTerminals) != 201 || page.UnrecordedTerminalsTotal != 201 {
			t.Fatalf("M3 violation: len(UnrecordedTerminals) = %d UnrecordedTerminalsTotal = %d, want 201", len(page.UnrecordedTerminals), page.UnrecordedTerminalsTotal)
		}
		if len(page.Runs) != 5 {
			t.Fatalf("len(Runs) = %d, want 5", len(page.Runs))
		}
		for _, q := range page.Queued {
			if !wantQueued[q.ID] {
				t.Fatalf("unexpected ID in Queued: %s", q.ID)
			}
			delete(wantQueued, q.ID)
		}
		if len(wantQueued) != 0 {
			t.Fatalf("missing %d queued IDs", len(wantQueued))
		}
		for _, u := range page.UnrecordedTerminals {
			if !wantTerminal[u.ID] {
				t.Fatalf("unexpected ID in UnrecordedTerminals: %s", u.ID)
			}
			delete(wantTerminal, u.ID)
		}
		if len(wantTerminal) != 0 {
			t.Fatalf("missing %d unrecorded terminal IDs", len(wantTerminal))
		}
		for _, r := range page.Runs {
			if !wantMain[r.ID] {
				t.Fatalf("unexpected ID in Runs: %s", r.ID)
			}
		}
	})
}

// TestWave4M4ProducedAttentionMatchesProjection verifies M4 backend:
//  1. pending_actions counts/lists ONLY pending and uncertain (never dispatching).
//  2. Outbox counts/lists BOTH draft AND unresolved outcome_unknown / partial-delivery tasks (deduplicated per Outbox).
func TestWave4M4ProducedAttentionMatchesProjection(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		now := sqltype.NormalizeTime(time.Now())
		runID := base.NewRunID()
		botID := base.NewBotID()
		if err := store.CreateBot(ctx, &model.Bot{ID: botID, Slug: "m4-bot", Name: "M4 Bot", Enabled: true}); err != nil {
			t.Fatal(err)
		}
		chRow, err := store.EnsureChannel(ctx, "mock", "M4 Ch")
		if err != nil {
			t.Fatal(err)
		}
		chID := chRow.ID

		if err := h.Write().WithContext(ctx).Create(&model.Outbox{
			ID: "obx_m4_draft", Name: "草稿发件", Status: model.OutboxStatusDraft,
			BotID: string(botID), RunID: string(runID), AuthorKind: "run", CreatedAt: now, UpdatedAt: now,
		}).Error; err != nil {
			t.Fatal(err)
		}

		if err := h.Write().WithContext(ctx).Create(&model.Outbox{
			ID: "obx_m4_unknown", Name: "未知结果发件", Status: model.OutboxStatusFailed,
			BotID: string(botID), RunID: string(runID), AuthorKind: "run", CreatedAt: now, UpdatedAt: now,
		}).Error; err != nil {
			t.Fatal(err)
		}
		for pos := range 2 {
			if err := h.Write().WithContext(ctx).Create(&model.OutboxTarget{
				OutboxID: "obx_m4_unknown", Position: int64(pos), ChannelID: string(chID),
				SessionID: fmt.Sprintf("sess_%d", pos), Status: model.OutboxTargetStatusFailed,
				OutcomeUnknown: true,
			}).Error; err != nil {
				t.Fatal(err)
			}
		}

		resolvedAt := now
		if err := h.Write().WithContext(ctx).Create(&model.Outbox{
			ID: "obx_m4_resolved", Name: "已核销发件", Status: model.OutboxStatusFailed,
			BotID: string(botID), RunID: string(runID), AuthorKind: "run", ResolvedAt: &resolvedAt,
			CreatedAt: now, UpdatedAt: now,
		}).Error; err != nil {
			t.Fatal(err)
		}
		if err := h.Write().WithContext(ctx).Create(&model.OutboxTarget{
			OutboxID: "obx_m4_resolved", Position: 0, ChannelID: string(chID),
			SessionID: "sess_res", Status: model.OutboxTargetStatusFailed, OutcomeUnknown: true,
		}).Error; err != nil {
			t.Fatal(err)
		}

		argsJSON, _ := sqltype.EncodeJSON(map[string]any{"x": 1})
		for idx, tc := range []struct {
			state string
			title string
		}{
			{model.PendingActionStatePending, "待批动作"},
			{model.PendingActionStateDispatching, "执行中动作"},
			{model.PendingActionStateUncertain, "异常动作"},
		} {
			if err := h.Write().WithContext(ctx).Create(&model.PendingAction{
				ID: base.NewPendingActionID(), RunID: runID, AutomationID: base.NewTaskID(), BotID: botID,
				ToolID: "test.op", ToolTitle: tc.title, DescriptorDigest: "d", ArgsJSON: argsJSON, ArgsDigest: fmt.Sprintf("a_%d", idx),
				State: tc.state, CreatedAt: now, UpdatedAt: now,
			}).Error; err != nil {
				t.Fatal(err)
			}
		}

		counts, err := store.ProducedAttentionCountsByRunIDs(ctx, []base.RunID{runID})
		if err != nil {
			t.Fatal(err)
		}
		if counts[runID] != 4 {
			t.Fatalf("M4 violation: ProducedAttentionCountsByRunIDs[%s] = %d, want 4 (1 draft + 1 unresolved unknown outbox + 1 pending + 1 uncertain; excluding dispatching & resolved)", runID, counts[runID])
		}

		items, err := store.ProducedAttentionForRun(ctx, runID)
		if err != nil {
			t.Fatal(err)
		}
		if len(items) != 4 {
			t.Fatalf("M4 violation: len(ProducedAttentionForRun) = %d, want 4: %+v", len(items), items)
		}
		for _, it := range items {
			if it.Status == model.PendingActionStateDispatching {
				t.Fatalf("M4 violation: dispatching action leaked into ProducedAttentionForRun: %+v", it)
			}
			if it.ID == "obx_m4_resolved" {
				t.Fatalf("M4 violation: resolved outbox leaked into ProducedAttentionForRun: %+v", it)
			}
		}
		foundUnknown := false
		for _, it := range items {
			if it.ID == "obx_m4_unknown" {
				foundUnknown = true
				if it.Bucket != "attention" {
					t.Fatalf("M4 violation: unresolved outcome_unknown outbox bucket = %q, want attention", it.Bucket)
				}
			}
			if it.ID == "obx_m4_draft" && it.Bucket != "outbox" {
				t.Fatalf("M4 violation: draft outbox bucket = %q, want outbox", it.Bucket)
			}
			if it.Status == model.PendingActionStatePending && it.Bucket != "action" {
				t.Fatalf("M4 violation: pending action bucket = %q, want action", it.Bucket)
			}
			if it.Status == model.PendingActionStateUncertain && it.Bucket != "attention" {
				t.Fatalf("M4 violation: uncertain action bucket = %q, want attention", it.Bucket)
			}
		}
		if !foundUnknown {
			t.Fatalf("M4 violation: unresolved outcome_unknown outbox missing from ProducedAttentionForRun: %+v", items)
		}
	})
}

// TestWave4M6HideQuietBeyond2000EffectRuns verifies M6:
// An old succeeded Run with no text summary, no report, and 0 inserted rows — ONLY an Outbox draft —
// followed by 2001 newer effect-producing Runs MUST still be returned when hideQuiet=true under q/bot/automation filters.
func TestWave4M6HideQuietBeyond2000EffectRuns(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		wfStore := workflowdb.New(h)
		if err := wfStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		eng, err := workflow.New(ctx, wfStore, 4, 2, func(error) {})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(eng.Close)
		executions := execsvc.New(store, wfStore, eng, nil)

		now := sqltype.NormalizeTime(time.Now())
		cfgRaw, _ := sqltype.EncodeJSON(model.RunConfig{Name: "M6", Subject: auth.LocalAdmin})
		botID := base.NewBotID()
		autoID := base.NewTaskID()

		oldRunID := base.NewRunID()
		if err := wfStore.CreateRun(ctx, executionmodel.Run{
			ID:           oldRunID,
			AutomationID: string(autoID),
			BotID:        string(botID),
			OriginKind:   model.RunOriginSchedule,
			RunKind:      model.RunKindBot,
			Status:       "running",
			Title:        "唯一周报",
			SearchText:   "唯一周报",
			Config:       cfgRaw,
			StartedAt:    now,
		}); err != nil {
			t.Fatal(err)
		}
		if err := wfStore.FinishRun(ctx, oldRunID, "succeeded", "", nil, workflowdb.WithSummary("")); err != nil {
			t.Fatal(err)
		}
		if err := h.Write().WithContext(ctx).Create(&model.Outbox{
			ID: "obx_m6_old", Name: "唯一周报草稿", Status: model.OutboxStatusDraft,
			BotID: string(botID), RunID: string(oldRunID), AuthorKind: "run", CreatedAt: now, UpdatedAt: now,
		}).Error; err != nil {
			t.Fatal(err)
		}

		time.Sleep(2 * time.Millisecond)

		newOutboxes := make([]model.Outbox, 0, 2001)
		newRuns := make([]executionmodel.Run, 0, 2001)
		for i := range 2001 {
			rid := base.NewRunID()
			newRuns = append(newRuns, executionmodel.Run{
				ID:         rid,
				BotID:      string(botID),
				OriginKind: model.RunOriginSchedule,
				RunKind:    model.RunKindBot,
				Status:     "succeeded",
				Stage:      "completed",
				Title:      fmt.Sprintf("常规巡检 #%d", i),
				SearchText: fmt.Sprintf("常规巡检 #%d", i),
				Summary:    "ok",
				Config:     cfgRaw,
				StartedAt:  now,
				FinishedAt: now,
			})
			newOutboxes = append(newOutboxes, model.Outbox{
				ID: fmt.Sprintf("obx_m6_new_%04d", i), Name: "常规发件", Status: model.OutboxStatusDone,
				BotID: string(botID), RunID: string(rid), AuthorKind: "run", CreatedAt: now, UpdatedAt: now,
			})
		}
		if err := h.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			if err := tx.CreateInBatches(&newRuns, 500).Error; err != nil {
				return err
			}
			return tx.CreateInBatches(&newOutboxes, 500).Error
		}); err != nil {
			t.Fatal(err)
		}

		page, err := executions.RunsWorkbench(ctx, executionmodel.RunFilter{
			Query:     "唯一周报",
			HideQuiet: true,
		}, "all", "", 50)
		if err != nil {
			t.Fatalf("RunsWorkbench(q, hideQuiet) err = %v", err)
		}
		if len(page.Runs) != 1 || page.Runs[0].ID != oldRunID {
			t.Fatalf("M6 violation: q=唯一周报 hideQuiet=true got %d runs (%+v), want [%s]", len(page.Runs), page.Runs, oldRunID)
		}
		if page.ProducedAttentionCounts[oldRunID] != 1 {
			t.Fatalf("ProducedAttentionCounts[%s] = %d, want 1", oldRunID, page.ProducedAttentionCounts[oldRunID])
		}

		pageAuto, err := executions.RunsWorkbench(ctx, executionmodel.RunFilter{
			AutomationID: string(autoID),
			HideQuiet:    true,
		}, "all", "", 50)
		if err != nil {
			t.Fatalf("RunsWorkbench(automationID, hideQuiet) err = %v", err)
		}
		if len(pageAuto.Runs) != 1 || pageAuto.Runs[0].ID != oldRunID {
			t.Fatalf("M6 violation: automationID + hideQuiet=true got %d runs, want [%s]", len(pageAuto.Runs), oldRunID)
		}
	})
}

// TestWave4M9LegacyItemsRespectsLimitAndPagination verifies M9:
// GET /api/v1/runs?limit=1 returns len(items)==1 with pagination.has_more_after==true and valid after_cursor,
// allowing legacy callers to traverse all 3 unique IDs, while preserving new three-segment fields and nextCursor.
func TestWave4M9LegacyItemsRespectsLimitAndPagination(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		wfStore := workflowdb.New(h)
		if err := wfStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		eng, err := workflow.New(ctx, wfStore, 4, 2, func(error) {})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(eng.Close)
		executions := execsvc.New(store, wfStore, eng, nil)

		now := sqltype.NormalizeTime(time.Now())
		cfgRaw, _ := sqltype.EncodeJSON(model.RunConfig{Name: "M9", Subject: auth.LocalAdmin})

		id1 := base.NewRunID()
		if err := wfStore.CreateRun(ctx, executionmodel.Run{
			ID: id1, OriginKind: model.RunOriginSchedule, Status: "running", Title: "Run 1", SearchText: "Run 1", Config: cfgRaw, StartedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
		_ = wfStore.FinishRun(ctx, id1, "succeeded", "", nil)
		time.Sleep(2 * time.Millisecond)

		id2 := base.NewRunID()
		if err := wfStore.CreateRun(ctx, executionmodel.Run{
			ID: id2, OriginKind: model.RunOriginSchedule, Status: "running", Title: "Run 2", SearchText: "Run 2", Config: cfgRaw, StartedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
		_ = wfStore.FinishRun(ctx, id2, "succeeded", "", nil)
		time.Sleep(2 * time.Millisecond)

		id3 := base.NewRunID()
		if _, err := store.AdmitAssignment(ctx, model.RunAssignment{
			ID: id3, Lane: "m9-q", Subject: auth.LocalAdmin, OriginKind: model.RunOriginSchedule, Title: "Run 3 Queued", SearchText: "Run 3 Queued", Config: cfgRaw,
		}, nil); err != nil {
			t.Fatal(err)
		}

		svc := &Service{executions: executions, accounts: &stubAccountService{}}
		authentication, err := auth.New(baseconf.AuthConfig{CookieName: "test_session"}, "", auth.Verifiers{Bearer: func(context.Context, string) (*auth.Principal, error) {
			return &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin}, nil
		}})
		if err != nil {
			t.Fatal(err)
		}
		router := gin.New()
		api := router.Group("/api/v1", authentication.Middleware())
		svc.initExecutionRouter(api)

		getRuns := func(path string) RunsResp {
			t.Helper()
			req := httptest.NewRequest(http.MethodGet, path, nil)
			req.Header.Set("Authorization", "Bearer test")
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("GET %s = %d: %s", path, rec.Code, rec.Body.String())
			}
			var env struct {
				Data jsontext.Value `json:"data"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
				t.Fatal(err)
			}
			var out RunsResp
			if err := json.Unmarshal(env.Data, &out); err != nil {
				t.Fatal(err)
			}
			return out
		}

		p1 := getRuns("/api/v1/runs?limit=1")
		if len(p1.Items) != 1 {
			t.Fatalf("M9 violation: GET /api/v1/runs?limit=1 returned len(items)=%d, want 1", len(p1.Items))
		}
		if !p1.Pagination.HasMoreAfter || p1.Pagination.AfterCursor == nil || *p1.Pagination.AfterCursor == "" {
			t.Fatalf("M9 violation: expected pagination.has_more_after=true with after_cursor, got %+v", p1.Pagination)
		}
		if len(p1.Queued) != 1 || p1.Queued[0].ID != string(id3) || len(p1.Runs) != 1 || p1.Runs[0].ID != string(id2) || p1.NextCursor == "" {
			t.Fatalf("M9 broke new 3-segment projection: queued=%+v runs=%+v nextCursor=%q", p1.Queued, p1.Runs, p1.NextCursor)
		}

		seen := []string{p1.Items[0].ID}
		cursor := *p1.Pagination.AfterCursor
		for range 5 {
			next := getRuns("/api/v1/runs?limit=1&after=" + cursor)
			if len(next.Items) != 1 {
				t.Fatalf("legacy page expected 1 item, got %d", len(next.Items))
			}
			seen = append(seen, next.Items[0].ID)
			if !next.Pagination.HasMoreAfter {
				break
			}
			if next.Pagination.AfterCursor == nil {
				t.Fatalf("has_more_after=true with nil after_cursor")
			}
			cursor = *next.Pagination.AfterCursor
		}
		wantAll := []string{string(id1), string(id2), string(id3)}
		slices.Sort(wantAll)
		if !slices.Equal(seen, wantAll) {
			t.Fatalf("M9 legacy pagination traversed %v, want %v", seen, wantAll)
		}

		var revSeen []string
		revCur := "END"
		for range 5 {
			prev := getRuns("/api/v1/runs?limit=1&before=" + revCur)
			if len(prev.Items) != 1 {
				t.Fatalf("reverse legacy page expected 1 item, got %d", len(prev.Items))
			}
			revSeen = append(revSeen, prev.Items[0].ID)
			if !prev.Pagination.HasMoreBefore {
				break
			}
			if prev.Pagination.BeforeCursor == nil {
				t.Fatalf("has_more_before=true with nil before_cursor")
			}
			revCur = *prev.Pagination.BeforeCursor
		}
		slices.Reverse(revSeen)
		if !slices.Equal(revSeen, wantAll) {
			t.Fatalf("M9 reverse pagination traversed %v, want %v", revSeen, wantAll)
		}
	})
}

// TestWave4M8HTTPFirstPageNoRedundantScanAndP11 verifies M8:
//  1. When the first page (no before/after/cursor) already captures all matching workflow.runs
//     (nextCursor == ""), handleRuns derives ascending items and pagination in-memory without
//     triggering redundant readList scans of workflow.runs.
//  2. Uninstrumented 50k-row admin HTTP first-page p95 is <= 100ms on both SQLite (separate 2/1
//     workflow.db reader pool) and PG 18 for both common and 1-hit Chinese queries.
func TestWave4M8HTTPFirstPageNoRedundantScanAndP11(t *testing.T) {
	t.Run("first_page_single_scan_and_inmemory_pagination", func(t *testing.T) {
		t.Parallel()
		dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
			ctx := t.Context()
			wfStore := workflowdb.New(h)
			if err := wfStore.Migrate(ctx); err != nil {
				t.Fatal(err)
			}
			eng, err := workflow.New(ctx, wfStore, 4, 2, func(error) {})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(eng.Close)
			executions := execsvc.New(store, wfStore, eng, nil)

			now := sqltype.NormalizeTime(time.Now())
			cfgRaw, _ := sqltype.EncodeJSON(model.RunConfig{Name: "M8", Subject: auth.LocalAdmin})

			id1 := base.NewRunID()
			if err := wfStore.CreateRun(ctx, executionmodel.Run{
				ID: id1, OriginKind: model.RunOriginSchedule, Status: "running", Title: "唯一背景说明", SearchText: "唯一背景说明", Config: cfgRaw, StartedAt: now,
			}); err != nil {
				t.Fatal(err)
			}
			if err := wfStore.FinishRun(ctx, id1, "succeeded", "", nil); err != nil {
				t.Fatal(err)
			}
			time.Sleep(2 * time.Millisecond)

			id2 := base.NewRunID()
			if _, err := store.AdmitAssignment(ctx, model.RunAssignment{
				ID: id2, Lane: "m8-q", Subject: auth.LocalAdmin, OriginKind: model.RunOriginSchedule, Title: "排队项", SearchText: "唯一背景说明 排队项", Config: cfgRaw,
			}, nil); err != nil {
				t.Fatal(err)
			}

			svc := &Service{executions: executions, accounts: &stubAccountService{}}
			authentication, err := auth.New(baseconf.AuthConfig{CookieName: "test_session"}, "", auth.Verifiers{Bearer: func(context.Context, string) (*auth.Principal, error) {
				return &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin}, nil
			}})
			if err != nil {
				t.Fatal(err)
			}
			router := gin.New()
			api := router.Group("/api/v1", authentication.Middleware())
			svc.initExecutionRouter(api)

			getRuns := func(path string) RunsResp {
				t.Helper()
				req := httptest.NewRequest(http.MethodGet, path, nil)
				req.Header.Set("Authorization", "Bearer test")
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, req)
				if rec.Code != http.StatusOK {
					t.Fatalf("GET %s = %d: %s", path, rec.Code, rec.Body.String())
				}
				var env struct {
					Data jsontext.Value `json:"data"`
				}
				if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
					t.Fatal(err)
				}
				var out RunsResp
				if err := json.Unmarshal(env.Data, &out); err != nil {
					t.Fatal(err)
				}
				return out
			}

			var runTableScans atomic.Int64
			const cbName = "test_m8_count_runs_selects"
			if err := h.Read().Callback().Query().After("gorm:query").Register(cbName, func(tx *gorm.DB) {
				if tx.Statement == nil {
					return
				}
				if tx.Statement.Table != "runs" {
					return
				}
				sqlStr := tx.Statement.SQL.String()
				if strings.Contains(sqlStr, "ORDER BY") && !strings.Contains(sqlStr, "id IN (") {
					runTableScans.Add(1)
				}
			}); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = h.Read().Callback().Query().Remove(cbName) })

			runTableScans.Store(0)
			all := getRuns("/api/v1/runs?view=all&limit=50&q=%E5%94%AF%E4%B8%80%E8%83%8C%E6%99%AF%E8%AF%B4%E6%98%8E")
			if got := runTableScans.Load(); got != 1 {
				t.Fatalf("M8 violation: first-page exhaustive query scanned workflow.runs %d times, want 1", got)
			}
			if len(all.Runs) != 1 || all.Runs[0].ID != string(id1) || len(all.Queued) != 1 || all.Queued[0].ID != string(id2) {
				t.Fatalf("unexpected workbench segments: runs=%+v queued=%+v", all.Runs, all.Queued)
			}
			if len(all.Items) != 2 || all.Items[0].ID != string(id1) || all.Items[1].ID != string(id2) {
				t.Fatalf("expected ascending items [%s, %s], got %+v", id1, id2, all.Items)
			}
			if all.Pagination.HasMoreBefore || all.Pagination.HasMoreAfter || all.Pagination.AfterCursor != nil {
				t.Fatalf("unexpected pagination for exhaustive page: %+v", all.Pagination)
			}

			runTableScans.Store(0)
			p1 := getRuns("/api/v1/runs?view=all&limit=1&q=%E5%94%AF%E4%B8%80%E8%83%8C%E6%99%AF%E8%AF%B4%E6%98%8E")
			if got := runTableScans.Load(); got != 1 {
				t.Fatalf("M8 violation: limit=1 exhaustive main table scanned workflow.runs %d times, want 1", got)
			}
			if len(p1.Items) != 1 || p1.Items[0].ID != string(id1) {
				t.Fatalf("expected first item %s, got %+v", id1, p1.Items)
			}
			if p1.Pagination.HasMoreBefore || !p1.Pagination.HasMoreAfter || p1.Pagination.AfterCursor == nil {
				t.Fatalf("expected has_more_before=false, has_more_after=true with cursor, got %+v", p1.Pagination)
			}
			p2 := getRuns("/api/v1/runs?view=all&limit=1&q=%E5%94%AF%E4%B8%80%E8%83%8C%E6%99%AF%E8%AF%B4%E6%98%8E&after=" + *p1.Pagination.AfterCursor)
			if len(p2.Items) != 1 || p2.Items[0].ID != string(id2) || p2.Pagination.HasMoreAfter || !p2.Pagination.HasMoreBefore {
				t.Fatalf("expected second page [%s] with has_more_before=true, has_more_after=false, got items=%+v pag=%+v", id2, p2.Items, p2.Pagination)
			}
		})
	})

	runHTTPBench := func(t *testing.T, label string, store *db.Store, wfStore *workflowdb.Store, wfHandle *database.Handle) {
		t.Helper()
		ctx := t.Context()
		eng, err := workflow.New(ctx, wfStore, 4, 2, func(error) {})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(eng.Close)
		executions := execsvc.New(store, wfStore, eng, nil)

		totalRows := 50000
		if raceDetectorEnabled {
			totalRows = 2000
		}
		const batchSize = 1000
		cfgRaw, _ := sqltype.EncodeJSON(model.RunConfig{Name: "p11-http", Subject: auth.LocalAdmin})
		now := sqltype.NormalizeTime(time.Now())
		filler := strings.Repeat("客户反馈跟进与群聊摘要记录整理 ", 10)

		if err := wfHandle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			rows := make([]executionmodel.Run, 0, batchSize)
			for i := range totalRows {
				id := base.NewRunID()
				isHit := i%100 == 0
				hasReport := isHit && (i%200 == 0)
				runKind := "bot"
				searchText := fmt.Sprintf("日常巡检 #%05d 运营支持群 客服助手 %s", i, filler)
				if isHit {
					runKind = "analysis"
					searchText = fmt.Sprintf("本周群聊周报汇总 #%05d 核心研发群 汇总机器人 %s", i, filler)
				}
				if i == 0 {
					searchText = workflowdb.TruncateSearchText(searchText + strings.Repeat("详细背景说明", 600))
				}
				rows = append(rows, executionmodel.Run{
					ID:               id,
					AutomationID:     fmt.Sprintf("tsk_%03d", i%50),
					BotID:            fmt.Sprintf("bot_%02d", i%10),
					OriginKind:       "schedule",
					RunKind:          runKind,
					HasPrimaryReport: hasReport,
					SearchText:       searchText,
					Config:           cfgRaw,
					Status:           "succeeded",
					Stage:            "completed",
					Title:            fmt.Sprintf("Run #%05d", i),
					Summary:          "completed",
					StartedAt:        now,
					FinishedAt:       now,
				})
				if len(rows) == batchSize {
					if err := tx.CreateInBatches(&rows, batchSize).Error; err != nil {
						return err
					}
					rows = rows[:0]
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if wfHandle.Backend() == database.PostgreSQL {
			_ = wfHandle.Write().WithContext(ctx).Exec("ANALYZE runs").Error
		}

		svc := &Service{executions: executions, accounts: &stubAccountService{}}
		authentication, err := auth.New(baseconf.AuthConfig{CookieName: "test_session"}, "", auth.Verifiers{Bearer: func(context.Context, string) (*auth.Principal, error) {
			return &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin}, nil
		}})
		if err != nil {
			t.Fatal(err)
		}
		router := gin.New()
		api := router.Group("/api/v1", authentication.Middleware())
		svc.initExecutionRouter(api)

		measureHTTP := func(name, path string, wantCount int) (p50, p95, maxDur time.Duration) {
			t.Helper()
			doReq := func() RunsResp {
				req := httptest.NewRequest(http.MethodGet, path, nil)
				req.Header.Set("Authorization", "Bearer test")
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, req)
				if rec.Code != http.StatusOK {
					t.Fatalf("%s GET %s = %d: %s", name, path, rec.Code, rec.Body.String())
				}
				var env struct {
					Data jsontext.Value `json:"data"`
				}
				if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
					t.Fatal(err)
				}
				var out RunsResp
				if err := json.Unmarshal(env.Data, &out); err != nil {
					t.Fatal(err)
				}
				return out
			}
			for range 2 {
				got := doReq()
				if len(got.Runs) != wantCount || len(got.Items) != wantCount {
					t.Fatalf("%s warmup runs=%d items=%d, want %d", name, len(got.Runs), len(got.Items), wantCount)
				}
			}
			const iters = 20
			durs := make([]time.Duration, iters)
			for i := range iters {
				start := time.Now()
				got := doReq()
				durs[i] = time.Since(start)
				if len(got.Runs) != wantCount || len(got.Items) != wantCount {
					t.Fatalf("%s iter %d runs=%d items=%d, want %d", name, i, len(got.Runs), len(got.Items), wantCount)
				}
			}
			slices.Sort(durs)
			return durs[iters/2], durs[(iters*95+99)/100-1], durs[iters-1]
		}

		wantCommon := min(50, totalRows/100)
		commonP50, commonP95, commonMax := measureHTTP(label+"-common", "/api/v1/runs?view=all&limit=50&q=%E5%91%A8%E6%8A%A5", wantCommon)
		rareP50, rareP95, rareMax := measureHTTP(label+"-rare", "/api/v1/runs?view=all&limit=50&q=%E8%AF%A6%E7%BB%86%E8%83%8C%E6%99%AF%E8%AF%B4%E6%98%8E", 1)
		t.Logf("P11-HTTP [%s] %d rows | q=周报 p50=%v p95=%v max=%v | q=详细背景说明(1-hit) p50=%v p95=%v max=%v",
			label, totalRows,
			commonP50.Round(time.Microsecond), commonP95.Round(time.Microsecond), commonMax.Round(time.Microsecond),
			rareP50.Round(time.Microsecond), rareP95.Round(time.Microsecond), rareMax.Round(time.Microsecond),
		)
		if !raceDetectorEnabled {
			if commonP95 > 100*time.Millisecond {
				t.Errorf("P11-HTTP [%s] q=周报 p95 = %v exceeded 100ms target", label, commonP95)
			}
			if rareP95 > 100*time.Millisecond {
				t.Errorf("P11-HTTP [%s] q=详细背景说明 p95 = %v exceeded 100ms target", label, rareP95)
			}
		}
	}

	t.Run("p11_50k_http_first_page_p95_sqlite", func(t *testing.T) {
		if os.Getenv("MORNING_TEST_DATABASE_LOAD") != "1" {
			t.Skip("set MORNING_TEST_DATABASE_LOAD=1 for the 50k-row HTTP P11 latency benchmark")
		}
		ctx := t.Context()
		dir := t.TempDir()
		mCfg := database.DefaultConfig(database.SQLite)
		mCfg.SQLite.Path = filepath.Join(dir, "morning.db")
		mCfg.SQLite.Reader = database.PoolConfig{MaxOpen: 2, MaxIdle: 1}
		mHandle, err := database.Open(ctx, mCfg, zerolog.Nop())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = mHandle.Close() })
		store := db.New(mHandle)
		if err := store.Migrate(ctx); err != nil {
			t.Fatal(err)
		}

		wfCfg := database.DefaultConfig(database.SQLite)
		wfCfg.SQLite.Path = filepath.Join(dir, "workflow.db")
		wfCfg.SQLite.Reader = database.PoolConfig{MaxOpen: 2, MaxIdle: 1}
		wfHandle, err := database.Open(ctx, wfCfg, zerolog.Nop())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = wfHandle.Close() })
		wfStore := workflowdb.New(wfHandle)
		if err := wfStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		runHTTPBench(t, "sqlite-reader-2-1", store, wfStore, wfHandle)
	})

	t.Run("p11_50k_http_first_page_p95", func(t *testing.T) {
		if os.Getenv("MORNING_TEST_DATABASE_LOAD") != "1" {
			t.Skip("set MORNING_TEST_DATABASE_LOAD=1 for the 50k-row HTTP P11 latency benchmark")
		}
		t.Run("dual_backend", func(t *testing.T) {
			dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
				if h.Backend() != database.PostgreSQL {
					return
				}
				wfStore := workflowdb.New(h)
				if err := wfStore.Migrate(t.Context()); err != nil {
					t.Fatal(err)
				}
				runHTTPBench(t, "postgres", store, wfStore, h)
			})
		})
	})
}

// TestWave4M8R3LegacyFirstPageParity verifies legacy first-page pagination parity:
// On the exhaustive first-page fast path (no after/before/cursor and nextCursor == ""),
// legacy ascending items[] and pagination must match before=END reverse queries across:
//   - canceled Bot assignments under view=bots&status=canceled
//   - evicted assignments under q=..., automationID=... (257 tasks), and status=evicted
//   - unrecorded claimed assignments and limit-bounded pagination across >limit unrecorded rows
//
// while preserving the 3-segment workbench view rules and scanning workflow.runs at most once.
func TestWave4M8R3LegacyFirstPageParity(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		wfStore := workflowdb.New(h)
		if err := wfStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		eng, err := workflow.New(ctx, wfStore, 4, 2, func(error) {})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(eng.Close)
		executions := execsvc.New(store, wfStore, eng, nil)

		bot := model.Bot{
			ID:      base.NewBotID(),
			Slug:    "r3-parity-bot",
			Name:    "R3 巡检助手",
			Enabled: true,
		}
		if err := store.CreateBot(ctx, &bot); err != nil {
			t.Fatal(err)
		}

		cfgRaw, _ := sqltype.EncodeJSON(model.RunConfig{Name: "M8 R3", Subject: auth.LocalAdmin})

		canceledBotRunID := base.NewRunID()
		if _, err := store.AdmitAssignment(ctx, model.RunAssignment{
			ID:         canceledBotRunID,
			BotID:      string(bot.ID),
			Lane:       "r3-bot-cancel",
			Subject:    auth.LocalAdmin,
			OriginKind: model.RunOriginSchedule,
			RunKind:    model.RunKindBot,
			Title:      "已取消的机器人任务",
			SearchText: "已取消的机器人任务 R3 巡检助手",
			Config:     cfgRaw,
		}, nil); err != nil {
			t.Fatal(err)
		}
		canceled, err := store.CancelQueuedRun(ctx, canceledBotRunID)
		if err != nil || !canceled {
			t.Fatalf("CancelQueuedRun(%s) = %v, %v; want true, nil", canceledBotRunID, canceled, err)
		}

		ruleID := base.NewTaskID()
		rulesJSON, _ := sqltype.EncodeJSON([]model.SessionRules{})
		filtersJSON, _ := sqltype.EncodeJSON([]model.MessageFilter{})
		if err := store.CreateAutomation(ctx, &model.Automation{
			ID:             ruleID,
			Subject:        auth.LocalAdmin,
			Name:           "R3 队列淘汰规则",
			Trigger:        "manual",
			Enabled:        true,
			SessionRules:   rulesJSON,
			MessageFilters: filtersJSON,
		}); err != nil {
			t.Fatal(err)
		}

		const totalRuleTasks = 257
		var evictedID base.RunID
		for i := range totalRuleTasks {
			id := base.NewRunID()
			title := fmt.Sprintf("排队API任务 #%03d", i)
			if i == 0 {
				evictedID = id
				title = "唯一被淘汰"
			}
			if _, err := store.AdmitAssignment(ctx, model.RunAssignment{
				ID:           id,
				AutomationID: ruleID,
				Lane:         string(ruleID),
				Subject:      auth.LocalAdmin,
				OriginKind:   model.RunOriginAPI,
				Title:        title,
				SearchText:   title,
				Config:       cfgRaw,
			}, nil); err != nil {
				t.Fatalf("AdmitAssignment #%d: %v", i, err)
			}
			if i == 0 {
				time.Sleep(2 * time.Millisecond)
			}
		}
		evictedRow, err := store.Assignment(ctx, evictedID)
		if err != nil {
			t.Fatal(err)
		}
		if evictedRow.Status != "evicted" {
			t.Fatalf("oldest assignment %s status = %q, want evicted", evictedID, evictedRow.Status)
		}

		claimedRunID := base.NewRunID()
		if _, err := store.AdmitImmediate(ctx, model.RunAssignment{
			ID:         claimedRunID,
			BotID:      string(bot.ID),
			Lane:       "r3-bot-claimed",
			Subject:    auth.LocalAdmin,
			OriginKind: model.RunOriginAPI,
			RunKind:    model.RunKindBot,
			Title:      "已认领未落表任务",
			SearchText: "已认领未落表任务 R3 巡检助手",
			Config:     cfgRaw,
		}, nil); err != nil {
			t.Fatal(err)
		}

		svc := &Service{executions: executions, accounts: &stubAccountService{}}
		authentication, err := auth.New(baseconf.AuthConfig{CookieName: "test_session"}, "", auth.Verifiers{Bearer: func(context.Context, string) (*auth.Principal, error) {
			return &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin}, nil
		}})
		if err != nil {
			t.Fatal(err)
		}
		router := gin.New()
		api := router.Group("/api/v1", authentication.Middleware())
		svc.initExecutionRouter(api)

		getRuns := func(path string) RunsResp {
			t.Helper()
			req := httptest.NewRequest(http.MethodGet, path, nil)
			req.Header.Set("Authorization", "Bearer test")
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("GET %s = %d: %s", path, rec.Code, rec.Body.String())
			}
			var env struct {
				Data jsontext.Value `json:"data"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
				t.Fatal(err)
			}
			var out RunsResp
			if err := json.Unmarshal(env.Data, &out); err != nil {
				t.Fatal(err)
			}
			return out
		}

		itemIDs := func(items []RunResp) []string {
			out := make([]string, len(items))
			for i, item := range items {
				out[i] = item.ID
			}
			return out
		}

		var runTableScans atomic.Int64
		const cbName = "test_m8_r3_count_runs_selects"
		if err := h.Read().Callback().Query().After("gorm:query").Register(cbName, func(tx *gorm.DB) {
			if tx.Statement == nil || tx.Statement.Table != "runs" {
				return
			}
			sqlStr := tx.Statement.SQL.String()
			if strings.Contains(sqlStr, "ORDER BY") && !strings.Contains(sqlStr, "id IN (") {
				runTableScans.Add(1)
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = h.Read().Callback().Query().Remove(cbName) })

		runTableScans.Store(0)
		fwdBotCanceled := getRuns("/api/v1/runs?view=bots&limit=50&status=canceled")
		if got := runTableScans.Load(); got != 1 {
			t.Fatalf("case1 scanned workflow.runs %d times, want 1", got)
		}
		revBotCanceled := getRuns("/api/v1/runs?view=bots&limit=50&status=canceled&before=END")
		if len(fwdBotCanceled.Items) != 1 || len(revBotCanceled.Items) != 1 {
			t.Fatalf("case1 len fwd/rev = %d/%d, want 1/1", len(fwdBotCanceled.Items), len(revBotCanceled.Items))
		}
		if !slices.Equal(itemIDs(fwdBotCanceled.Items), itemIDs(revBotCanceled.Items)) || fwdBotCanceled.Items[0].ID != string(canceledBotRunID) {
			t.Fatalf("case1 IDs fwd=%v rev=%v want=[%s]", itemIDs(fwdBotCanceled.Items), itemIDs(revBotCanceled.Items), canceledBotRunID)
		}
		if fwdBotCanceled.Items[0].BotName != bot.Name || revBotCanceled.Items[0].BotName != bot.Name {
			t.Fatalf("case1 botName fwd=%q rev=%q want=%q", fwdBotCanceled.Items[0].BotName, revBotCanceled.Items[0].BotName, bot.Name)
		}
		if fwdBotCanceled.Pagination.HasMoreBefore || fwdBotCanceled.Pagination.HasMoreAfter {
			t.Fatalf("case1 pagination = %+v, want both false", fwdBotCanceled.Pagination)
		}
		if len(fwdBotCanceled.Queued) != 0 || len(fwdBotCanceled.Runs) != 0 || len(fwdBotCanceled.UnrecordedTerminals) != 0 || fwdBotCanceled.NextCursor != "" {
			t.Fatalf("case1 broke view=bots workbench segments: queued=%d runs=%d unrecorded=%d nextCursor=%q",
				len(fwdBotCanceled.Queued), len(fwdBotCanceled.Runs), len(fwdBotCanceled.UnrecordedTerminals), fwdBotCanceled.NextCursor)
		}

		runTableScans.Store(0)
		fwdEvictedQ := getRuns("/api/v1/runs?limit=50&q=%E5%94%AF%E4%B8%80%E8%A2%AB%E6%B7%98%E6%B1%B0")
		if got := runTableScans.Load(); got != 1 {
			t.Fatalf("case2 scanned workflow.runs %d times, want 1", got)
		}
		revEvictedQ := getRuns("/api/v1/runs?limit=50&q=%E5%94%AF%E4%B8%80%E8%A2%AB%E6%B7%98%E6%B1%B0&before=END")
		if len(fwdEvictedQ.Items) != 1 || len(revEvictedQ.Items) != 1 {
			t.Fatalf("case2 len fwd/rev = %d/%d, want 1/1", len(fwdEvictedQ.Items), len(revEvictedQ.Items))
		}
		if !slices.Equal(itemIDs(fwdEvictedQ.Items), itemIDs(revEvictedQ.Items)) || fwdEvictedQ.Items[0].ID != string(evictedID) {
			t.Fatalf("case2 IDs fwd=%v rev=%v want=[%s]", itemIDs(fwdEvictedQ.Items), itemIDs(revEvictedQ.Items), evictedID)
		}
		if fwdEvictedQ.Pagination.HasMoreBefore || fwdEvictedQ.Pagination.HasMoreAfter {
			t.Fatalf("case2 pagination = %+v, want both false", fwdEvictedQ.Pagination)
		}
		if len(fwdEvictedQ.Queued) != 0 || len(fwdEvictedQ.Runs) != 0 || len(fwdEvictedQ.UnrecordedTerminals) != 0 {
			t.Fatalf("case2 broke workbench segments: queued=%d runs=%d unrecorded=%d",
				len(fwdEvictedQ.Queued), len(fwdEvictedQ.Runs), len(fwdEvictedQ.UnrecordedTerminals))
		}

		runTableScans.Store(0)
		fwdAuto := getRuns("/api/v1/runs?limit=500&automationID=" + string(ruleID))
		if got := runTableScans.Load(); got != 1 {
			t.Fatalf("case3 scanned workflow.runs %d times, want 1", got)
		}
		revAuto := getRuns("/api/v1/runs?limit=500&automationID=" + string(ruleID) + "&before=END")
		if len(fwdAuto.Items) != totalRuleTasks || len(revAuto.Items) != totalRuleTasks {
			t.Fatalf("case3 len fwd/rev = %d/%d, want %d/%d", len(fwdAuto.Items), len(revAuto.Items), totalRuleTasks, totalRuleTasks)
		}
		if !slices.Equal(itemIDs(fwdAuto.Items), itemIDs(revAuto.Items)) {
			t.Fatalf("case3 forward and reverse ID sets differ")
		}
		if fwdAuto.Items[0].ID != string(evictedID) || fwdAuto.Items[0].Status != "evicted" {
			t.Fatalf("case3 oldest item = %s (%s), want %s (evicted)", fwdAuto.Items[0].ID, fwdAuto.Items[0].Status, evictedID)
		}
		if fwdAuto.Pagination.HasMoreBefore || fwdAuto.Pagination.HasMoreAfter {
			t.Fatalf("case3 pagination = %+v, want both false", fwdAuto.Pagination)
		}
		if len(fwdAuto.Queued) != 256 || fwdAuto.QueuedTotal != 256 || len(fwdAuto.Runs) != 0 || len(fwdAuto.UnrecordedTerminals) != 0 || fwdAuto.NextCursor != "" {
			t.Fatalf("case3 broke workbench segments: queued=%d total=%d runs=%d unrecorded=%d nextCursor=%q",
				len(fwdAuto.Queued), fwdAuto.QueuedTotal, len(fwdAuto.Runs), len(fwdAuto.UnrecordedTerminals), fwdAuto.NextCursor)
		}

		runTableScans.Store(0)
		fwdEvictedStatus := getRuns("/api/v1/runs?limit=50&status=evicted")
		if got := runTableScans.Load(); got != 1 {
			t.Fatalf("case4 scanned workflow.runs %d times, want 1", got)
		}
		revEvictedStatus := getRuns("/api/v1/runs?limit=50&status=evicted&before=END")
		if len(fwdEvictedStatus.Items) != 1 || len(revEvictedStatus.Items) != 1 {
			t.Fatalf("case4 len fwd/rev = %d/%d, want 1/1", len(fwdEvictedStatus.Items), len(revEvictedStatus.Items))
		}
		if !slices.Equal(itemIDs(fwdEvictedStatus.Items), itemIDs(revEvictedStatus.Items)) || fwdEvictedStatus.Items[0].ID != string(evictedID) {
			t.Fatalf("case4 IDs fwd=%v rev=%v want=[%s]", itemIDs(fwdEvictedStatus.Items), itemIDs(revEvictedStatus.Items), evictedID)
		}
		if fwdEvictedStatus.Pagination.HasMoreBefore || fwdEvictedStatus.Pagination.HasMoreAfter {
			t.Fatalf("case4 pagination = %+v, want both false", fwdEvictedStatus.Pagination)
		}

		runTableScans.Store(0)
		p1 := getRuns("/api/v1/runs?limit=50&automationID=" + string(ruleID))
		if got := runTableScans.Load(); got != 1 {
			t.Fatalf("case5 scanned workflow.runs %d times, want 1", got)
		}
		if len(p1.Items) != 50 || p1.Items[0].ID != string(evictedID) {
			t.Fatalf("case5 page1 len=%d first=%s, want len=50 first=%s", len(p1.Items), p1.Items[0].ID, evictedID)
		}
		if p1.Pagination.HasMoreBefore || !p1.Pagination.HasMoreAfter || p1.Pagination.AfterCursor == nil {
			t.Fatalf("case5 page1 pagination = %+v, want has_more_before=false has_more_after=true", p1.Pagination)
		}
		p2 := getRuns("/api/v1/runs?limit=50&automationID=" + string(ruleID) + "&after=" + *p1.Pagination.AfterCursor)
		if len(p2.Items) != 50 || p2.Items[0].ID <= p1.Items[49].ID || !p2.Pagination.HasMoreBefore || !p2.Pagination.HasMoreAfter {
			t.Fatalf("case5 page2 mismatch: len=%d pag=%+v", len(p2.Items), p2.Pagination)
		}

		runTableScans.Store(0)
		fwdBots := getRuns("/api/v1/runs?view=bots&limit=50")
		if got := runTableScans.Load(); got != 1 {
			t.Fatalf("case6 scanned workflow.runs %d times, want 1", got)
		}
		revBots := getRuns("/api/v1/runs?view=bots&limit=50&before=END")
		wantBotIDs := []string{string(canceledBotRunID), string(claimedRunID)}
		slices.Sort(wantBotIDs)
		if !slices.Equal(itemIDs(fwdBots.Items), wantBotIDs) || !slices.Equal(itemIDs(revBots.Items), wantBotIDs) {
			t.Fatalf("case6 bots fwd=%v rev=%v want=%v", itemIDs(fwdBots.Items), itemIDs(revBots.Items), wantBotIDs)
		}
		if len(fwdBots.Queued) != 1 || fwdBots.Queued[0].ID != string(claimedRunID) || len(fwdBots.UnrecordedTerminals) != 0 {
			t.Fatalf("case6 broke view=bots workbench segments: queued=%+v unrecorded=%+v", fwdBots.Queued, fwdBots.UnrecordedTerminals)
		}
	})
}
