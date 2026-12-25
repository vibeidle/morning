package http

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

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

func TestWave4RunsThreeSegmentsHydrationAndDetail(t *testing.T) {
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

		botA := model.Bot{ID: base.NewBotID(), Slug: "bot-alpha-w4", Name: "阿尔法助手", Enabled: true}
		botB := model.Bot{ID: base.NewBotID(), Slug: "bot-beta-w4", Name: "贝塔助手", Enabled: true}
		for _, b := range []*model.Bot{&botA, &botB} {
			if err := store.CreateBot(ctx, b); err != nil {
				t.Fatal(err)
			}
		}

		now := sqltype.NormalizeTime(time.Now())
		cfgRaw, _ := sqltype.EncodeJSON(model.RunConfig{Name: "Wave4 Fixture", Subject: auth.LocalAdmin})

		queuedRunID := base.NewRunID()
		if _, err := store.AdmitAssignment(ctx, model.RunAssignment{
			ID:         queuedRunID,
			BotID:      string(botA.ID),
			Lane:       "lane-q-1",
			Subject:    auth.LocalAdmin,
			OriginKind: model.RunOriginSchedule,
			RunKind:    model.RunKindBot,
			Title:      "排队中的周报汇总",
			SearchText: "排队中的周报汇总 阿尔法助手",
			Config:     cfgRaw,
		}, nil); err != nil {
			t.Fatal(err)
		}

		handoffRunID := base.NewRunID()
		if _, err := store.AdmitImmediate(ctx, model.RunAssignment{
			ID:         handoffRunID,
			BotID:      string(botA.ID),
			Lane:       "lane-handoff",
			Subject:    auth.LocalAdmin,
			OriginKind: model.RunOriginSchedule,
			RunKind:    model.RunKindBot,
			Title:      "交接中的周报任务",
			SearchText: "交接中的周报任务 阿尔法助手",
			Config:     cfgRaw,
		}, nil); err != nil {
			t.Fatal(err)
		}
		if err := wfStore.CreateRun(ctx, executionmodel.Run{
			ID:         handoffRunID,
			BotID:      string(botA.ID),
			OriginKind: model.RunOriginSchedule,
			RunKind:    model.RunKindBot,
			Status:     "running",
			Title:      "交接中的周报任务",
			SearchText: "交接中的周报任务 阿尔法助手",
			Config:     cfgRaw,
			StartedAt:  now,
		}); err != nil {
			t.Fatal(err)
		}

		canceledUnrecordedID := base.NewRunID()
		if _, err := store.AdmitAssignment(ctx, model.RunAssignment{
			ID:         canceledUnrecordedID,
			BotID:      string(botA.ID),
			Lane:       "lane-cancel",
			Subject:    auth.LocalAdmin,
			OriginKind: model.RunOriginSchedule,
			Title:      "取消的周报任务",
			SearchText: "取消的周报任务 阿尔法助手",
			Config:     cfgRaw,
		}, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := store.CancelQueuedRun(ctx, canceledUnrecordedID); err != nil {
			t.Fatal(err)
		}

		reportRunID := base.NewRunID()
		if err := wfStore.CreateRun(ctx, executionmodel.Run{
			ID:               reportRunID,
			BotID:            string(botA.ID),
			OriginKind:       model.RunOriginSchedule,
			RunKind:          model.RunKindBot,
			HasPrimaryReport: true,
			Status:           "running",
			Title:            "本周群聊周报汇总",
			SearchText:       "本周群聊周报汇总 阿尔法助手 产品研发群",
			Config:           cfgRaw,
			StartedAt:        now,
		}); err != nil {
			t.Fatal(err)
		}
		if err := wfStore.FinishRun(ctx, reportRunID, "succeeded", "", nil, workflowdb.WithSummary("周报已生成"), workflowdb.WithHasPrimaryReport(true)); err != nil {
			t.Fatal(err)
		}

		draftID := "obx_w4_draft_1"
		if err := h.Write().WithContext(ctx).Create(&model.Outbox{
			ID:         draftID,
			Name:       "发送本周周报给产品群",
			Status:     model.OutboxStatusDraft,
			BotID:      string(botA.ID),
			RunID:      string(reportRunID),
			AuthorKind: "run",
			CreatedAt:  now,
			UpdatedAt:  now,
		}).Error; err != nil {
			t.Fatal(err)
		}
		actionID := base.NewPendingActionID()
		argsJSON, _ := sqltype.EncodeJSON(map[string]any{"emoji": "thumbsup"})
		if err := h.Write().WithContext(ctx).Create(&model.PendingAction{
			ID:               actionID,
			RunID:            reportRunID,
			AutomationID:     base.NewTaskID(),
			BotID:            botA.ID,
			ToolID:           "channel.react",
			ToolTitle:        "给消息点赞",
			DescriptorDigest: "desc_1",
			ArgsJSON:         argsJSON,
			ArgsDigest:       "args_1",
			State:            model.PendingActionStatePending,
			CreatedAt:        now,
			UpdatedAt:        now,
		}).Error; err != nil {
			t.Fatal(err)
		}

		quietRunID := base.NewRunID()
		if err := wfStore.CreateRun(ctx, executionmodel.Run{
			ID:         quietRunID,
			BotID:      string(botB.ID),
			OriginKind: model.RunOriginMessage,
			RunKind:    model.RunKindBot,
			Status:     "running",
			Title:      "静默巡检",
			SearchText: "静默巡检 贝塔助手",
			Config:     cfgRaw,
			StartedAt:  now,
		}); err != nil {
			t.Fatal(err)
		}
		if err := wfStore.FinishRun(ctx, quietRunID, "succeeded", "", nil); err != nil {
			t.Fatal(err)
		}

		outboxOnlyRunID := base.NewRunID()
		if err := wfStore.CreateRun(ctx, executionmodel.Run{
			ID:         outboxOnlyRunID,
			BotID:      string(botB.ID),
			OriginKind: model.RunOriginMessage,
			RunKind:    model.RunKindBot,
			Status:     "running",
			Title:      "草稿外发运行",
			SearchText: "草稿外发运行 贝塔助手",
			Config:     cfgRaw,
			StartedAt:  now,
		}); err != nil {
			t.Fatal(err)
		}
		if err := wfStore.FinishRun(ctx, outboxOnlyRunID, "succeeded", "", nil); err != nil {
			t.Fatal(err)
		}
		if err := h.Write().WithContext(ctx).Create(&model.Outbox{
			ID:         "obx_w4_draft_2",
			Name:       "自动回复草稿",
			Status:     model.OutboxStatusDraft,
			BotID:      string(botB.ID),
			RunID:      string(outboxOnlyRunID),
			AuthorKind: "run",
			CreatedAt:  now,
			UpdatedAt:  now,
		}).Error; err != nil {
			t.Fatal(err)
		}

		trialRunID := base.NewRunID()
		if err := wfStore.CreateRun(ctx, executionmodel.Run{
			ID:         trialRunID,
			BotID:      string(botA.ID),
			OriginKind: model.RunOriginAPI,
			RunKind:    model.RunKindTrial,
			Status:     "running",
			Title:      "试跑周报",
			SearchText: "试跑周报 阿尔法助手",
			Config:     cfgRaw,
			StartedAt:  now,
		}); err != nil {
			t.Fatal(err)
		}
		if err := wfStore.FinishRun(ctx, trialRunID, "succeeded", "", nil); err != nil {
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

		getJSON := func(path string, wantCode int, out any) {
			t.Helper()
			req := httptest.NewRequest(http.MethodGet, path, nil)
			req.Header.Set("Authorization", "Bearer test")
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			if rec.Code != wantCode {
				t.Fatalf("GET %s = %d, want %d: %s", path, rec.Code, wantCode, rec.Body.String())
			}
			if out != nil {
				var env struct {
					Data jsontext.Value `json:"data"`
				}
				if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
					t.Fatalf("decode envelope %s: %v", path, err)
				}
				if err := json.Unmarshal(env.Data, out); err != nil {
					t.Fatalf("decode data %s: %v (%s)", path, err, string(env.Data))
				}
			}
		}

		var allRes RunsResp
		getJSON("/api/v1/runs?view=all&q=%E5%91%A8%E6%8A%A5", http.StatusOK, &allRes)
		if len(allRes.Queued) != 1 || allRes.Queued[0].ID != string(queuedRunID) || allRes.Queued[0].BotName != "阿尔法助手" {
			t.Fatalf("queued = %+v, want only %s with BotName", allRes.Queued, queuedRunID)
		}
		if len(allRes.Runs) != 2 || allRes.Runs[0].ID != string(reportRunID) || allRes.Runs[1].ID != string(handoffRunID) {
			t.Fatalf("runs = %+v, want [%s, %s] in id DESC order", allRes.Runs, reportRunID, handoffRunID)
		}
		if !allRes.Runs[0].HasPrimaryReport || allRes.Runs[0].BotName != "阿尔法助手" || allRes.Runs[0].ProducedAttentionCount != 2 {
			t.Fatalf("report run hydration mismatch: %+v", allRes.Runs[0])
		}
		if len(allRes.UnrecordedTerminals) != 1 || allRes.UnrecordedTerminals[0].ID != string(canceledUnrecordedID) {
			t.Fatalf("unrecordedTerminals = %+v, want [%s]", allRes.UnrecordedTerminals, canceledUnrecordedID)
		}

		var repRes RunsResp
		getJSON("/api/v1/runs?view=reports&q=%E5%91%A8%E6%8A%A5", http.StatusOK, &repRes)
		if len(repRes.Runs) != 1 || repRes.Runs[0].ID != string(reportRunID) {
			t.Fatalf("reports view runs = %+v, want [%s]", repRes.Runs, reportRunID)
		}
		if len(repRes.UnrecordedTerminals) != 0 {
			t.Fatalf("reports view must not include unrecordedTerminals: %+v", repRes.UnrecordedTerminals)
		}

		var nonQuiet RunsResp
		getJSON("/api/v1/runs?view=all&hideQuiet=true", http.StatusOK, &nonQuiet)
		runIDs := make([]string, 0, len(nonQuiet.Runs))
		for _, r := range nonQuiet.Runs {
			runIDs = append(runIDs, r.ID)
		}
		if slices.Contains(runIDs, string(quietRunID)) {
			t.Fatalf("hideQuiet=true failed to hide quiet run %s: got %v", quietRunID, runIDs)
		}
		for _, want := range []base.RunID{outboxOnlyRunID, reportRunID, handoffRunID} {
			if !slices.Contains(runIDs, string(want)) {
				t.Fatalf("hideQuiet=true unexpectedly hid %s: got %v", want, runIDs)
			}
		}

		var p1, p2 RunsResp
		getJSON("/api/v1/runs?view=all&limit=2", http.StatusOK, &p1)
		if len(p1.Runs) != 2 || p1.NextCursor == "" {
			t.Fatalf("page1 = len=%d nextCursor=%q", len(p1.Runs), p1.NextCursor)
		}
		getJSON("/api/v1/runs?view=all&limit=2&cursor="+p1.NextCursor, http.StatusOK, &p2)
		if len(p2.Runs) != 2 || p2.Runs[0].ID >= p1.Runs[1].ID {
			t.Fatalf("page2 did not continue id DESC cleanly: p1=%v p2=%v", p1.Runs, p2.Runs)
		}
		if len(p2.Queued) != 0 || len(p2.UnrecordedTerminals) != 0 {
			t.Fatalf("subsequent cursor pages must not duplicate pinned queued/unrecorded sections: q=%d u=%d", len(p2.Queued), len(p2.UnrecordedTerminals))
		}

		var detail RunDetailResp
		getJSON("/api/v1/runs/"+string(reportRunID), http.StatusOK, &detail)
		if detail.ID != string(reportRunID) || detail.BotID != string(botA.ID) || detail.BotName != "阿尔法助手" || !detail.HasPrimaryReport {
			t.Fatalf("detail metadata mismatch: %+v", detail)
		}
		if len(detail.ProducedAttention) != 2 {
			t.Fatalf("detail producedAttention = %+v, want 2 items", detail.ProducedAttention)
		}
		kinds := map[string]RunProducedAttentionResp{}
		for _, item := range detail.ProducedAttention {
			kinds[item.Kind] = item
		}
		if kinds["outbox"].ID != draftID || kinds["outbox"].Status != model.OutboxStatusDraft || kinds["outbox"].Title != "发送本周周报给产品群" {
			t.Fatalf("detail produced outbox mismatch: %+v", kinds["outbox"])
		}
		if kinds["pending_action"].ID != string(actionID) || kinds["pending_action"].Status != model.PendingActionStatePending || kinds["pending_action"].Title != "给消息点赞" {
			t.Fatalf("detail produced pending_action mismatch: %+v", kinds["pending_action"])
		}

		for _, bad := range []string{
			"/api/v1/runs?view=bogus",
			"/api/v1/runs?cursor=not-a-run-id",
			"/api/v1/runs?cursor=" + string(reportRunID) + "&before=END",
			"/api/v1/runs?q=" + strings.Repeat("a", 201),
		} {
			getJSON(bad, http.StatusBadRequest, nil)
		}
	})
}
