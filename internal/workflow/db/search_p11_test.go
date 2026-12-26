package db

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/rs/zerolog"
	"gorm.io/gorm"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

func TestRunSearchAndFiltersWave4(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		ctx := t.Context()
		store := newStore(t, handle)

		for _, col := range []string{"has_primary_report", "search_text", "bot_id", "run_kind"} {
			if !handle.Read().Migrator().HasColumn(&model.Run{}, col) {
				t.Fatalf("missing expected column %s on runs", col)
			}
		}
		if !handle.Read().Migrator().HasIndex(&model.Run{}, "idx_runs_report_id") {
			t.Fatalf("missing expected index idx_runs_report_id on runs")
		}

		longChinese := strings.Repeat("周报摘要测试", 1000)
		truncated := TruncateSearchText(longChinese)
		if len(truncated) > MaxSearchTextBytes {
			t.Fatalf("TruncateSearchText length = %d, want <= %d", len(truncated), MaxSearchTextBytes)
		}
		if !utf8.ValidString(truncated) {
			t.Fatalf("TruncateSearchText produced invalid UTF-8")
		}

		rChinese := testRun(t, "task-cn", "schedule")
		rChinese.Title = "本周群聊周报汇总"
		rChinese.SearchText = "本周群聊周报汇总 产品研发群 巡检机器人"
		if err := store.CreateRun(ctx, rChinese); err != nil {
			t.Fatal(err)
		}

		hits, err := store.RunsDesc(ctx, model.RunFilter{Query: "周报"}, "", 20)
		if err != nil || len(hits) != 1 || hits[0].ID != rChinese.ID {
			t.Fatalf("initial Chinese search for 周报 = %+v, err=%v", hits, err)
		}

		if err := store.FinishRun(
			ctx,
			rChinese.ID,
			"succeeded",
			"",
			nil,
			WithRunKind("analysis"),
			WithHasPrimaryReport(true),
			WithSummary("已完成月度复盘报告"),
			WithSearchText("本月群聊月度复盘 已完成月度复盘报告 产品研发群"),
		); err != nil {
			t.Fatal(err)
		}

		oldHits, err := store.RunsDesc(ctx, model.RunFilter{Query: "周报"}, "", 20)
		if err != nil || len(oldHits) != 0 {
			t.Fatalf("stale keyword 周报 still matched after update: %+v, err=%v", oldHits, err)
		}
		newHits, err := store.RunsDesc(ctx, model.RunFilter{Query: "月度复盘"}, "", 20)
		if err != nil || len(newHits) != 1 || newHits[0].ID != rChinese.ID || !newHits[0].HasPrimaryReport || newHits[0].RunKind != "analysis" {
			t.Fatalf("updated keyword 月度复盘 mismatch: %+v, err=%v", newHits, err)
		}

		rWild := testRun(t, "task-wild", "api")
		rWild.SearchText = `KPI_Target 100% Path\Report Alpha`
		if err := store.CreateRun(ctx, rWild); err != nil {
			t.Fatal(err)
		}
		rDecoy := testRun(t, "task-decoy", "api")
		rDecoy.SearchText = `KPIXTarget 1000 PathXReport Beta`
		if err := store.CreateRun(ctx, rDecoy); err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			q    string
			want base.RunID
		}{
			{q: "100%", want: rWild.ID},
			{q: "kpi_target", want: rWild.ID},
			{q: `path\report`, want: rWild.ID},
		} {
			got, err := store.RunsDesc(ctx, model.RunFilter{Query: tc.q}, "", 20)
			if err != nil || len(got) != 1 || got[0].ID != tc.want {
				t.Fatalf("escaped query %q = %+v (err=%v), want [%s]", tc.q, got, err, tc.want)
			}
		}

		rAnalysisNoFlag := testRun(t, "task-an", "api")
		rAnalysisNoFlag.RunKind = "analysis"
		rAnalysisNoFlag.SearchText = "分析任务"
		if err := store.CreateRun(ctx, rAnalysisNoFlag); err != nil {
			t.Fatal(err)
		}
		if err := store.FinishRun(ctx, rAnalysisNoFlag.ID, "succeeded", "", nil, WithSummary("分析完成")); err != nil {
			t.Fatal(err)
		}

		rQuiet := testRun(t, "task-quiet", "message")
		rQuiet.SearchText = "静默运行"
		if err := store.CreateRun(ctx, rQuiet); err != nil {
			t.Fatal(err)
		}
		if err := store.FinishRun(ctx, rQuiet.ID, "succeeded", "", nil); err != nil {
			t.Fatal(err)
		}

		rQuietExempt := testRun(t, "task-quiet-exempt", "message")
		rQuietExempt.SearchText = "外发静默运行"
		if err := store.CreateRun(ctx, rQuietExempt); err != nil {
			t.Fatal(err)
		}
		if err := store.FinishRun(ctx, rQuietExempt.ID, "succeeded", "", nil); err != nil {
			t.Fatal(err)
		}

		rFailed := testRun(t, "task-fail", "message")
		rFailed.SearchText = "失败运行"
		if err := store.CreateRun(ctx, rFailed); err != nil {
			t.Fatal(err)
		}
		if err := store.FinishRun(ctx, rFailed.ID, "failed", "", nil); err != nil {
			t.Fatal(err)
		}

		reportRows, err := store.RunsDesc(ctx, model.RunFilter{
			HasPrimaryReportOnly:  true,
			PrimaryReportRunKinds: []string{"analysis"},
		}, "", 20)
		if err != nil || len(reportRows) != 2 {
			t.Fatalf("report filter = %d (%+v), err=%v, want 2", len(reportRows), reportRows, err)
		}
		if reportRows[0].ID <= reportRows[1].ID {
			t.Fatalf("RunsDesc must sort id DESC: got %s then %s", reportRows[0].ID, reportRows[1].ID)
		}

		page1, err := store.RunsDesc(ctx, model.RunFilter{}, "", 2)
		if err != nil || len(page1) != 2 {
			t.Fatalf("page1 = %d %v", len(page1), err)
		}
		page2, err := store.RunsDesc(ctx, model.RunFilter{}, page1[len(page1)-1].ID, 2)
		if err != nil || len(page2) != 2 {
			t.Fatalf("page2 = %d %v", len(page2), err)
		}
		if page2[0].ID >= page1[len(page1)-1].ID {
			t.Fatalf("cursor did not advance strictly descending: p1_last=%s p2_first=%s", page1[len(page1)-1].ID, page2[0].ID)
		}

		nonQuiet, err := store.RunsDesc(ctx, model.RunFilter{
			HideQuiet:         true,
			QuietExemptRunIDs: []base.RunID{rQuietExempt.ID},
		}, "", 50)
		if err != nil {
			t.Fatal(err)
		}
		gotIDs := make([]base.RunID, 0, len(nonQuiet))
		for _, r := range nonQuiet {
			gotIDs = append(gotIDs, r.ID)
		}
		if slices.Contains(gotIDs, rQuiet.ID) {
			t.Fatalf("HideQuiet did not filter out quiet succeeded run %s", rQuiet.ID)
		}
		for _, want := range []base.RunID{rChinese.ID, rAnalysisNoFlag.ID, rQuietExempt.ID, rFailed.ID} {
			if !slices.Contains(gotIDs, want) {
				t.Fatalf("HideQuiet unexpectedly excluded %s; got %v", want, gotIDs)
			}
		}

		if err := store.DeleteRun(ctx, rChinese.ID); err != nil {
			t.Fatal(err)
		}
		afterDel, err := store.RunsDesc(ctx, model.RunFilter{Query: "月度复盘"}, "", 20)
		if err != nil || len(afterDel) != 0 {
			t.Fatalf("deleted run still matched search: %+v, err=%v", afterDel, err)
		}
	})
}

func runChineseLikeSearchProbe(t *testing.T, handle *database.Handle, totalRows int, assertLatency bool) {
	t.Helper()
	ctx := t.Context()
	store := newStore(t, handle)
	backend := handle.Read().Dialector.Name()

	const batchSize = 1000
	cfgJSON, err := sqltype.EncodeJSON(map[string]any{"name": "p11"})
	if err != nil {
		t.Fatal(err)
	}
	now := sqltype.NormalizeTime(time.Now())
	filler := strings.Repeat("客户反馈跟进与群聊摘要记录整理 ", 10)

	seedStart := time.Now()
	var sampleTargetID base.RunID
	if err := handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		rows := make([]model.Run, 0, min(batchSize, totalRows))
		for i := range totalRows {
			id := base.NewRunID()
			isHit := i%100 == 0
			hasReport := isHit && (i%200 == 0)
			runKind := "bot"
			searchText := fmt.Sprintf("日常巡检 #%05d 运营支持群 客服助手 %s", i, filler)
			if isHit {
				runKind = "analysis"
				searchText = fmt.Sprintf("本周群聊周报汇总 #%05d 核心研发群 汇总机器人 %s", i, filler)
				sampleTargetID = id
			}
			if i == 0 {
				searchText = TruncateSearchText(searchText + strings.Repeat("详细背景说明", 600))
			}
			rows = append(rows, model.Run{
				ID:               id,
				AutomationID:     fmt.Sprintf("tsk_%03d", i%50),
				BotID:            fmt.Sprintf("bot_%02d", i%10),
				OriginKind:       "schedule",
				RunKind:          runKind,
				HasPrimaryReport: hasReport,
				SearchText:       searchText,
				Config:           cfgJSON,
				Status:           "succeeded",
				Stage:            "completed",
				Title:            fmt.Sprintf("Run #%05d", i),
				Summary:          "completed",
				StartedAt:        now,
				FinishedAt:       now,
			})
			if len(rows) == batchSize || i == totalRows-1 {
				if err := tx.CreateInBatches(&rows, batchSize).Error; err != nil {
					return fmt.Errorf("seed batch failed at %d: %w", i, err)
				}
				rows = rows[:0]
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	seedDur := time.Since(seedStart)
	if backend == "postgres" {
		_ = handle.Write().WithContext(ctx).Exec("ANALYZE runs").Error
	}

	wantPageSize := min(50, totalRows/100)
	measure := func(label string, filter model.RunFilter, wantCount int, wantSubstr string) (p50, p95, maxDur time.Duration) {
		t.Helper()
		reqLimit := 51
		if wantCount == wantPageSize && wantCount > 1 {
			reqLimit = wantPageSize + 1
		}
		for range 2 {
			warm, err := store.RunsDesc(ctx, filter, "", reqLimit)
			if err != nil {
				t.Fatalf("%s warmup failed: %v", label, err)
			}
			if wantCount == wantPageSize {
				if len(warm) < wantPageSize {
					t.Fatalf("%s warmup returned %d rows, want >= %d", label, len(warm), wantPageSize)
				}
			} else if len(warm) != wantCount {
				t.Fatalf("%s warmup returned %d rows, want %d", label, len(warm), wantCount)
			}
			for _, r := range warm {
				if !strings.Contains(r.SearchText, wantSubstr) {
					t.Fatalf("%s returned non-matching row %s", label, r.ID)
				}
			}
		}
		iters := 20
		if !assertLatency {
			iters = 1
		}
		durs := make([]time.Duration, iters)
		for i := range iters {
			start := time.Now()
			got, err := store.RunsDesc(ctx, filter, "", reqLimit)
			durs[i] = time.Since(start)
			if err != nil {
				t.Fatalf("%s iter %d failed: err=%v", label, i, err)
			}
			if wantCount == wantPageSize {
				if len(got) < wantPageSize {
					t.Fatalf("%s iter %d returned %d rows, want >= %d", label, i, len(got), wantPageSize)
				}
			} else if len(got) != wantCount {
				t.Fatalf("%s iter %d returned %d rows, want %d", label, i, len(got), wantCount)
			}
		}
		slices.Sort(durs)
		return durs[iters/2], durs[(iters*95+99)/100-1], durs[iters-1]
	}

	allP50, allP95, allMax := measure("all-view", model.RunFilter{
		Query:           "周报",
		ExcludeRunKinds: []string{"trial"},
	}, wantPageSize, "周报")
	repP50, repP95, repMax := measure("reports-view", model.RunFilter{
		HasPrimaryReportOnly:  true,
		PrimaryReportRunKinds: []string{"analysis"},
		Query:                 "周报",
		ExcludeRunKinds:       []string{"trial"},
	}, wantPageSize, "周报")
	rareP50, rareP95, rareMax := measure("all-view-low-selectivity", model.RunFilter{
		Query:           "详细背景说明",
		ExcludeRunKinds: []string{"trial"},
	}, 1, "详细背景说明")

	t.Logf("P11 [%s] %d rows seeded in %v | all-view(q=周报) p50=%v p95=%v max=%v | reports-view(q=周报) p50=%v p95=%v max=%v | rare(q=详细背景说明,1-hit) p50=%v p95=%v max=%v",
		backend, totalRows, seedDur.Round(time.Millisecond),
		allP50.Round(time.Microsecond), allP95.Round(time.Microsecond), allMax.Round(time.Microsecond),
		repP50.Round(time.Microsecond), repP95.Round(time.Microsecond), repMax.Round(time.Microsecond),
		rareP50.Round(time.Microsecond), rareP95.Round(time.Microsecond), rareMax.Round(time.Microsecond),
	)

	if err := handle.Write().WithContext(ctx).Model(&model.Run{}).
		Where("id = ?", sampleTargetID).
		Update("search_text", "本周群聊季度复盘 已切换关键词").Error; err != nil {
		t.Fatal(err)
	}
	recheck, err := store.RunsDesc(ctx, model.RunFilter{Query: "周报"}, "", 50)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range recheck {
		if r.ID == sampleTargetID {
			t.Fatalf("updated run %s still matched old keyword 周报", sampleTargetID)
		}
	}
	switched, err := store.RunsDesc(ctx, model.RunFilter{Query: "季度复盘"}, "", 10)
	if err != nil || len(switched) != 1 || switched[0].ID != sampleTargetID {
		t.Fatalf("updated run %s did not match new keyword 季度复盘: %+v err=%v", sampleTargetID, switched, err)
	}
	if err := store.DeleteRun(ctx, sampleTargetID); err != nil {
		t.Fatal(err)
	}
	afterDel, err := store.RunsDesc(ctx, model.RunFilter{Query: "季度复盘"}, "", 10)
	if err != nil || len(afterDel) != 0 {
		t.Fatalf("deleted run %s still matched 季度复盘: %+v err=%v", sampleTargetID, afterDel, err)
	}

	if assertLatency && !raceDetectorEnabled {
		if allP95 > 100*time.Millisecond {
			t.Errorf("P11 [%s] all-view p95 = %v exceeded 100ms target", backend, allP95)
		}
		if repP95 > 100*time.Millisecond {
			t.Errorf("P11 [%s] reports-view p95 = %v exceeded 100ms target", backend, repP95)
		}
		if rareP95 > 100*time.Millisecond {
			t.Errorf("P11 [%s] all-view-low-selectivity p95 = %v exceeded 100ms target", backend, rareP95)
		}
	}
}

// TestChineseLikeSearchSmallDataset verifies Chinese LIKE search correctness and update/delete index sync in default integration.
func TestChineseLikeSearchSmallDataset(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		runChineseLikeSearchProbe(t, handle, 200, false)
	})
}

func TestProbeP11ChineseLikeSearch50kRows(t *testing.T) {
	if os.Getenv("MORNING_TEST_DATABASE_LOAD") != "1" {
		t.Skip("set MORNING_TEST_DATABASE_LOAD=1 for the 50k-row P11 Chinese LIKE search benchmark")
	}
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		totalRows := 50000
		if raceDetectorEnabled {
			totalRows = 2000
		}
		runChineseLikeSearchProbe(t, handle, totalRows, true)
	})
}

// TestWave4M10RestrictedSchemaOwnerMigrationAndSearch verifies M10:
// A restricted PostgreSQL 18 schema-owner role with NO database-level CREATE privilege (cannot run
// CREATE EXTENSION pg_trgm) must succeed on workflowdb.Store.Migrate against an empty schema,
// support Chinese/literal substring search, and meet <= 100ms p95 on uninstrumented 50k-row P11.
func TestWave4M10RestrictedSchemaOwnerMigrationAndSearch(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("MORNING_TEST_POSTGRES_DSN"))
	if dsn == "" {
		if os.Getenv("MORNING_TEST_REQUIRE_POSTGRES") == "1" {
			t.Fatal("MORNING_TEST_REQUIRE_POSTGRES=1 but MORNING_TEST_POSTGRES_DSN is empty")
		}
		t.Skip("MORNING_TEST_POSTGRES_DSN not set")
	}

	ctx := t.Context()
	adminCfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("parse admin DSN: %v", err)
	}
	adminConn, err := pgx.ConnectConfig(ctx, adminCfg)
	if err != nil {
		t.Fatalf("connect admin PG: %v", err)
	}
	t.Cleanup(func() { _ = adminConn.Close(t.Context()) })

	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	roleName := "m10_role_" + suffix
	schemaName := "m10_schema_" + suffix
	dbName := adminCfg.Database
	const rolePassword = "m10_test_only_password"

	t.Cleanup(func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		c, cErr := pgx.ConnectConfig(cleanCtx, adminCfg)
		if cErr != nil {
			return
		}
		defer func() { _ = c.Close(cleanCtx) }()
		_, _ = c.Exec(cleanCtx, "DROP SCHEMA IF EXISTS "+pgx.Identifier{schemaName}.Sanitize()+" CASCADE")
		_, _ = c.Exec(cleanCtx, "REVOKE ALL ON DATABASE "+pgx.Identifier{dbName}.Sanitize()+" FROM "+pgx.Identifier{roleName}.Sanitize())
		_, _ = c.Exec(cleanCtx, "DROP ROLE IF EXISTS "+pgx.Identifier{roleName}.Sanitize())
	})

	for _, stmt := range []string{
		fmt.Sprintf("CREATE ROLE %s LOGIN PASSWORD '%s' NOSUPERUSER NOCREATEDB NOCREATEROLE", pgx.Identifier{roleName}.Sanitize(), rolePassword),
		fmt.Sprintf("GRANT CONNECT ON DATABASE %s TO %s", pgx.Identifier{dbName}.Sanitize(), pgx.Identifier{roleName}.Sanitize()),
		fmt.Sprintf("REVOKE CREATE ON DATABASE %s FROM %s", pgx.Identifier{dbName}.Sanitize(), pgx.Identifier{roleName}.Sanitize()),
		fmt.Sprintf("CREATE SCHEMA %s AUTHORIZATION %s", pgx.Identifier{schemaName}.Sanitize(), pgx.Identifier{roleName}.Sanitize()),
		fmt.Sprintf("ALTER ROLE %s SET search_path TO %s", pgx.Identifier{roleName}.Sanitize(), pgx.Identifier{schemaName}.Sanitize()),
	} {
		if _, err := adminConn.Exec(ctx, stmt); err != nil {
			t.Fatalf("setup restricted role (%s): %v", stmt, err)
		}
	}

	roleDSN := fmt.Sprintf("postgres://%s:%s@%s:%d/%s?sslmode=disable", roleName, rolePassword, adminCfg.Host, adminCfg.Port, dbName)
	dbCfg := database.DefaultConfig(database.PostgreSQL)
	dbCfg.Postgres.DSN = roleDSN
	restrictedHandle, err := database.Open(ctx, dbCfg, zerolog.Nop())
	if err != nil {
		t.Fatalf("open restricted PG handle: %v", err)
	}
	t.Cleanup(func() { _ = restrictedHandle.Close() })

	var hasDBCreate bool
	if err := restrictedHandle.Read().WithContext(ctx).
		Raw("SELECT has_database_privilege(current_user, current_database(), 'CREATE')").
		Scan(&hasDBCreate).Error; err != nil {
		t.Fatalf("check has_database_privilege: %v", err)
	}
	if hasDBCreate {
		t.Fatalf("restricted role %s unexpectedly has database-level CREATE privilege", roleName)
	}

	store := New(restrictedHandle)
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("M10 violation: Migrate failed under restricted schema-owner role: %v", err)
	}

	r1 := testRun(t, "m10-cn", "schedule")
	r1.SearchText = `本周群聊周报汇总 100% KPI_Target Path\Report`
	if err := store.CreateRun(ctx, r1); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"周报", "周", "100%", "kpi_target", `path\report`} {
		got, err := store.RunsDesc(ctx, model.RunFilter{Query: q}, "", 10)
		if err != nil || len(got) != 1 || got[0].ID != r1.ID {
			t.Fatalf("restricted role query %q = %+v (err=%v), want [%s]", q, got, err, r1.ID)
		}
	}
	rFP := testRun(t, "m10-fp", "api")
	rFP.SearchText = "ab bc"
	if err := store.CreateRun(ctx, rFP); err != nil {
		t.Fatal(err)
	}
	fpGot, err := store.RunsDesc(ctx, model.RunFilter{Query: "abc"}, "", 10)
	if err != nil || len(fpGot) != 0 {
		t.Fatalf("bigram false positive for query abc: got %+v, err=%v", fpGot, err)
	}

	if testing.Short() {
		return
	}
	if err := restrictedHandle.Write().WithContext(ctx).Exec("TRUNCATE TABLE runs").Error; err != nil {
		t.Fatal(err)
	}

	isLoad := os.Getenv("MORNING_TEST_DATABASE_LOAD") == "1"
	totalRows := 200
	if isLoad {
		totalRows = 50000
		if raceDetectorEnabled {
			totalRows = 2000
		}
	}
	const batchSize = 1000
	cfgJSON, _ := sqltype.EncodeJSON(map[string]any{"name": "m10-p11"})
	now := sqltype.NormalizeTime(time.Now())
	filler := strings.Repeat("客户反馈跟进与群聊摘要记录整理 ", 10)

	if err := restrictedHandle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		rows := make([]model.Run, 0, min(batchSize, totalRows))
		for i := range totalRows {
			id := base.NewRunID()
			isHit := i%100 == 0
			runKind := "bot"
			searchText := fmt.Sprintf("日常巡检 #%05d 运营支持群 客服助手 %s", i, filler)
			if isHit {
				runKind = "analysis"
				searchText = fmt.Sprintf("本周群聊周报汇总 #%05d 核心研发群 汇总机器人 %s", i, filler)
			}
			if i == 0 {
				searchText = TruncateSearchText(searchText + strings.Repeat("详细背景说明", 600))
			}
			rows = append(rows, model.Run{
				ID:               id,
				AutomationID:     fmt.Sprintf("tsk_%03d", i%50),
				BotID:            fmt.Sprintf("bot_%02d", i%10),
				OriginKind:       "schedule",
				RunKind:          runKind,
				HasPrimaryReport: isHit && (i%200 == 0),
				SearchText:       searchText,
				Config:           cfgJSON,
				Status:           "succeeded",
				Stage:            "completed",
				Title:            fmt.Sprintf("Run #%05d", i),
				Summary:          "completed",
				StartedAt:        now,
				FinishedAt:       now,
			})
			if len(rows) == batchSize || i == totalRows-1 {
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
	_ = restrictedHandle.Write().WithContext(ctx).Exec("ANALYZE runs").Error

	wantCommon := min(50, totalRows/100)
	measure := func(label string, filter model.RunFilter, wantCount int) (p50, p95, maxDur time.Duration) {
		t.Helper()
		reqLimit := 51
		for range 2 {
			warm, err := store.RunsDesc(ctx, filter, "", reqLimit)
			if err != nil || len(warm) < wantCount {
				t.Fatalf("%s warmup got %d (err=%v), want >= %d", label, len(warm), err, wantCount)
			}
		}
		iters := 20
		if !isLoad {
			iters = 1
		}
		durs := make([]time.Duration, iters)
		for i := range iters {
			start := time.Now()
			got, err := store.RunsDesc(ctx, filter, "", reqLimit)
			durs[i] = time.Since(start)
			if err != nil || len(got) < wantCount {
				t.Fatalf("%s iter %d got %d (err=%v), want >= %d", label, i, len(got), err, wantCount)
			}
		}
		slices.Sort(durs)
		return durs[iters/2], durs[(iters*95+99)/100-1], durs[iters-1]
	}

	cP50, cP95, cMax := measure("restricted-common", model.RunFilter{Query: "周报", ExcludeRunKinds: []string{"trial"}}, wantCommon)
	rP50, rP95, rMax := measure("restricted-rare", model.RunFilter{Query: "详细背景说明", ExcludeRunKinds: []string{"trial"}}, 1)
	t.Logf("P11 [postgres-restricted-role] %d rows | q=周报 p50=%v p95=%v max=%v | q=详细背景说明(1-hit) p50=%v p95=%v max=%v",
		totalRows,
		cP50.Round(time.Microsecond), cP95.Round(time.Microsecond), cMax.Round(time.Microsecond),
		rP50.Round(time.Microsecond), rP95.Round(time.Microsecond), rMax.Round(time.Microsecond),
	)
	if isLoad && !raceDetectorEnabled {
		if cP95 > 100*time.Millisecond {
			t.Errorf("P11 [postgres-restricted-role] q=周报 p95 = %v exceeded 100ms target", cP95)
		}
		if rP95 > 100*time.Millisecond {
			t.Errorf("P11 [postgres-restricted-role] q=详细背景说明 p95 = %v exceeded 100ms target", rP95)
		}
	}
}
