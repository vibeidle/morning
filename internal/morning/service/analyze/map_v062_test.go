package analyze_test

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/analyze"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	"github.com/vibeidle/morning/pkg/database"
)

type recordingWorkspaceTables struct {
	*workspace.Service
	insertCreateOptions []bool
	updateCreateOptions []bool
}

func (w *recordingWorkspaceTables) Insert(ctx context.Context, target, body jsontext.Value, idem string) (model.WorkspaceWriteResult, error) {
	var req struct {
		CreateOptions bool `json:"createOptions"`
	}
	_ = json.Unmarshal(body, &req)
	w.insertCreateOptions = append(w.insertCreateOptions, req.CreateOptions)
	return w.Service.Insert(ctx, target, body, idem)
}

func (w *recordingWorkspaceTables) Update(ctx context.Context, target, body jsontext.Value, idem string) (model.WorkspaceWriteResult, error) {
	var req struct {
		CreateOptions bool `json:"createOptions"`
	}
	_ = json.Unmarshal(body, &req)
	w.updateCreateOptions = append(w.updateCreateOptions, req.CreateOptions)
	return w.Service.Update(ctx, target, body, idem)
}

func TestAnalyzeMapV062TwoPhaseTaxonomyConsolidationSingleSession(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		ws := workspace.New(store, nil)
		recWS := &recordingWorkspaceTables{Service: ws}
		ch, err := store.EnsureChannel(t.Context(), "discord", "v062-taxonomy")
		if err != nil {
			t.Fatal(err)
		}

		tablePath := "/collections/Discord/V062/Topics"
		createBody := fmt.Sprintf(`{
			"path": %q,
			"fields": [
				{"name": "主题", "kind": "text", "primary": true},
				{"name": "类别", "kind": "select", "description": "核心主题分类", "config": {"options": [
					{"name": "账号与风控"},
					{"name": "订阅与额度"},
					{"name": "模型与能力"},
					{"name": "工具链"},
					{"name": "工作流"},
					{"name": "其他"}
				]}},
				{"name": "标签", "kind": "multiSelect", "config": {"options": [{"name": "热门"}, {"name": "其他"}]}},
				{"name": "子方向", "kind": "select"},
				{"name": "message", "kind": "message"}
			],
			"initialView": {"hidden": ["message"]}
		}`, tablePath)
		if res, err := ws.CreateTable(adminCtx, jsontext.Value(createBody), ""); err != nil || res.Status != "committed" {
			t.Fatalf("CreateTable: %+v %v", res, err)
		}

		t0 := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
		msgs := []model.Message{
			{ChannelID: ch.ID, SessionID: "grp_tax", ID: "m1", Time: t0, SenderID: "u1", SenderName: "Alice", Type: "text", Content: "Plus 周额度不够用"},
			{ChannelID: ch.ID, SessionID: "grp_tax", ID: "m2", Time: t0.Add(time.Minute), SenderID: "u2", SenderName: "Bob", Type: "text", Content: "第三方反代报 429"},
			{ChannelID: ch.ID, SessionID: "grp_tax", ID: "m3", Time: t0.Add(2 * time.Minute), SenderID: "u1", SenderName: "Alice", Type: "text", Content: "中转代理又挂了"},
			{ChannelID: ch.ID, SessionID: "grp_tax", ID: "m4", Time: t0.Add(3 * time.Minute), SenderID: "u2", SenderName: "Bob", Type: "text", Content: "封号风险讨论"},
			{ChannelID: ch.ID, SessionID: "grp_tax", ID: "m5", Time: t0.Add(4 * time.Minute), SenderID: "u1", SenderName: "Alice", Type: "text", Content: "脏标签测试"},
		}

		var chunkCalls, stageBCalls atomic.Int32
		var chunkInstructions, chunkSchema, stageBInput string
		var stageBStrict bool
		llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
			if strings.Contains(req.Instructions, "consolidating divergent category labels") {
				stageBCalls.Add(1)
				stageBStrict = req.Strict
				if len(req.Messages) > 0 {
					stageBInput = req.Messages[0].Text()
				}
				raw, _ := json.Marshal(map[string]any{
					"fields": []map[string]any{
						{
							"field": "类别",
							"mappings": []map[string]any{
								{"source": "Plus周额度耗尽", "action": "existing", "target": "订阅与额度"},
								{"source": "第三方反代与429", "action": "new", "target": "第三方反代"},
								{"source": "中转站不稳定", "action": "new", "target": "第三方反代"},
								{"source": "账号封禁申诉", "action": "existing", "target": "账号与风控"},
							},
						},
						{
							"field": "标签",
							"mappings": []map[string]any{
								{"source": "代理踩坑", "action": "new", "target": "反代问题"},
							},
						},
						{
							"field": "子方向",
							"mappings": []map[string]any{
								{"source": "计费额度", "action": "new", "target": "计费与额度"},
								{"source": "代理网关", "action": "new", "target": "反代与网关"},
							},
						},
					},
				})
				return llm.Response{
					Status: "completed",
					Text:   string(raw),
					Usage:  &llm.Usage{Input: 100, Output: 50, Total: 150},
				}, nil
			}
			chunkCalls.Add(1)
			chunkInstructions = req.Instructions
			chunkSchema = string(req.OutputSchema)
			raw, _ := json.Marshal(map[string]any{
				"chunkSummary": "Members discussed quotas, third-party proxies, and account bans.",
				"items": []map[string]any{
					{"主题": "Plus 周额度讨论", "类别": "Plus周额度耗尽", "标签": []string{"热门", "代理踩坑"}, "子方向": "计费额度", "message": "#1"},
					{"主题": "反代 429 报错", "类别": "第三方反代与429", "标签": []string{"热门", "代理踩坑"}, "子方向": "代理网关", "message": "#2"},
					{"主题": "中转服务波动", "类别": "中转站不稳定", "标签": []string{"热门"}, "子方向": "代理网关", "message": "#3"},
					{"主题": "账号风控申诉", "类别": "账号封禁申诉", "标签": []string{"热门"}, "子方向": "计费额度", "message": "#4"},
					{"主题": "超长脏串测试", "类别": "这是一个超过二十四个字符的异常长分类短语不应该污染表定义字典", "标签": []string{"合法\n换行脏标签"}, "子方向": "计费额度", "message": "#5"},
				},
			})
			return llm.Response{
				Status: "completed",
				Text:   string(raw),
				Usage:  &llm.Usage{Input: 200, Output: 100, Total: 300},
			}, nil
		})

		collector := model.NewRunCollector()
		runCtx := model.WithRunCollector(adminCtx, collector)
		svc := analyze.New(
			&stubChannels{ch: ch, sess: model.Session{ID: "grp_tax", ChannelID: ch.ID, Name: "TaxRoom"}, messages: msgs},
			stubModels{}, llmStub, recWS, nil, nil,
		)

		out, err := svc.Map(runCtx, analyze.MapInput{
			ChannelID: ch.ID,
			SessionID: "grp_tax",
			Start:     t0.Add(-time.Minute).Format(time.RFC3339),
			End:       t0.Add(time.Hour).Format(time.RFC3339),
			Prompt:    "Extract discussion threads",
			Table:     tablePath,
		})
		if err != nil {
			t.Fatalf("Map failed: %v", err)
		}

		if strings.Contains(chunkSchema, `"enum":[`) {
			t.Fatalf("Stage A schema must omit hard enum for divergent select columns: %s", chunkSchema)
		}
		if !strings.Contains(chunkSchema, "Prefer existing options when fitting: [账号与风控, 订阅与额度, 模型与能力, 工具链, 工作流, 其他]") {
			t.Fatalf("Stage A schema missing existing options guidance: %s", chunkSchema)
		}
		if !strings.Contains(chunkInstructions, "Merge follow-ups, replies, and conclusions belonging to the same continuous discussion thread") {
			t.Fatalf("Stage A instructions missing thread-merging guidance: %s", chunkInstructions)
		}
		if !strings.Contains(chunkInstructions, `"类别": [账号与风控, 订阅与额度, 模型与能力, 工具链, 工作流, 其他]`) {
			t.Fatalf("Stage A instructions missing existing options list: %s", chunkInstructions)
		}

		for i, co := range recWS.insertCreateOptions {
			if co {
				t.Fatalf("Stage A Insert[%d] passed createOptions=true; temp option pollution forbidden", i)
			}
		}
		if len(recWS.updateCreateOptions) != 1 || !recWS.updateCreateOptions[0] {
			t.Fatalf("expected exactly 1 Stage B Update batch with createOptions=true, got %v", recWS.updateCreateOptions)
		}

		if stageBCalls.Load() != 1 || !stageBStrict {
			t.Fatalf("expected 1 strict Stage B call, got calls=%d strict=%v", stageBCalls.Load(), stageBStrict)
		}
		if strings.Contains(stageBInput, "超过二十四个字符") || strings.Contains(stageBInput, "换行脏标签") {
			t.Fatalf("Stage A rune/newline guard failed to filter dirty labels before Stage B: %s", stageBInput)
		}
		if out.Stats.Usage == nil || out.Stats.Usage.Total != 450 {
			t.Fatalf("expected combined chunk(300) + Stage B(150) usage=450, got %+v", out.Stats.Usage)
		}
		if out.InsertedRows == nil || *out.InsertedRows != 5 || out.UpdatedRows == nil || *out.UpdatedRows != 0 {
			t.Fatalf("expected insertedRows=5 updatedRows=0 (Stage B must not inflate updatedRows), got ins=%v upd=%v", out.InsertedRows, out.UpdatedRows)
		}

		targetJSON, _ := json.Marshal(tablePath)
		page, err := ws.Rows(adminCtx, targetJSON, jsontext.Value(`{"keys":"name","compact":true}`))
		if err != nil || len(page.Items) != 5 {
			t.Fatalf("query rows: len=%d err=%v", len(page.Items), err)
		}
		byTitle := map[string]map[string]jsontext.Value{}
		for _, item := range page.Items {
			var title string
			_ = json.Unmarshal(item.Values["主题"], &title)
			byTitle[title] = item.Values
		}
		checkSelect := func(title, field, want string) {
			t.Helper()
			var got string
			_ = json.Unmarshal(byTitle[title][field], &got)
			if got != want {
				t.Fatalf("row %q field %q = %q, want %q", title, field, got, want)
			}
		}
		checkSelect("Plus 周额度讨论", "类别", "订阅与额度")
		checkSelect("反代 429 报错", "类别", "第三方反代")
		checkSelect("中转服务波动", "类别", "第三方反代")
		checkSelect("账号风控申诉", "类别", "账号与风控")
		checkSelect("超长脏串测试", "类别", "其他")
		checkSelect("反代 429 报错", "子方向", "反代与网关")
		checkSelect("Plus 周额度讨论", "子方向", "计费与额度")

		var tags1 []string
		_ = json.Unmarshal(byTitle["Plus 周额度讨论"]["标签"], &tags1)
		if !slices.Equal(tags1, []string{"热门", "反代问题"}) {
			t.Fatalf("multiSelect must preserve matched existing options + add converged new options in order, got %v", tags1)
		}

		schemaPage, err := ws.TableSchema(adminCtx, targetJSON, jsontext.Value(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range schemaPage.Fields {
			if f.Name == "类别" {
				names := make([]string, len(f.Config.Options))
				for i, o := range f.Config.Options {
					names[i] = o.Name
				}
				want := []string{"账号与风控", "订阅与额度", "模型与能力", "工具链", "工作流", "其他", "第三方反代"}
				if !slices.Equal(names, want) {
					t.Fatalf("类别 options = %v, want %v (existing options must be immutable)", names, want)
				}
			}
		}

		catStat := out.FieldStats["类别"]
		if catStat.Coerced != 5 || catStat.ConvergedFrom != 4 || !slices.Equal(catStat.AddedOptions, []string{"第三方反代"}) {
			t.Fatalf("unexpected 类别 fieldStat: %+v", catStat)
		}
		if catStat.Options["第三方反代"] != 2 || catStat.Options["订阅与额度"] != 1 || catStat.Options["账号与风控"] != 1 || catStat.Options["其他"] != 1 {
			t.Fatalf("unexpected 类别 converged option distribution: %+v", catStat.Options)
		}
		if len(catStat.RawLabels) != 0 {
			t.Fatalf("succeeded consolidation should not emit RawLabels, got %+v", catStat.RawLabels)
		}
		var sample0 map[string]any
		_ = json.Unmarshal(out.SampleItems[0], &sample0)
		if sample0["类别"] != "订阅与额度" {
			t.Fatalf("expected sampleItems[0] refreshed with converged category '订阅与额度', got %v", sample0["类别"])
		}
	})
}

func TestAnalyzeMapV062TaxonomyConsolidationMultiSessionAndDegradation(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		ws := workspace.New(store, nil)
		ch, err := store.EnsureChannel(t.Context(), "discord", "v062-multi-tax")
		if err != nil {
			t.Fatal(err)
		}

		tablePath := "/collections/Discord/V062/MultiTopics"
		createBody := fmt.Sprintf(`{
			"path": %q,
			"fields": [
				{"name": "Topic", "kind": "text", "primary": true},
				{"name": "Category", "kind": "select", "config": {"options": [{"name": "Infra"}, {"name": "Other"}]}},
				{"name": "message", "kind": "message"}
			]
		}`, tablePath)
		if res, err := ws.CreateTable(adminCtx, jsontext.Value(createBody), ""); err != nil || res.Status != "committed" {
			t.Fatalf("CreateTable: %+v %v", res, err)
		}

		t0 := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
		ref1 := model.SessionRef{ChannelID: ch.ID, SessionID: "s1"}
		ref2 := model.SessionRef{ChannelID: ch.ID, SessionID: "s2"}
		stubCh := &multiStubChannels{
			channels: map[base.ChannelID]model.Channel{ch.ID: ch},
			sessions: map[model.SessionRef]model.Session{
				ref1: {ID: "s1", ChannelID: ch.ID, Name: "Room 1"},
				ref2: {ID: "s2", ChannelID: ch.ID, Name: "Room 2"},
			},
			messages: map[model.SessionRef][]model.Message{
				ref1: {{ChannelID: ch.ID, SessionID: "s1", ID: "m1", Time: t0, SenderID: "u1", SenderName: "Alice", Type: "text", Content: "DB latency"}},
				ref2: {{ChannelID: ch.ID, SessionID: "s2", ID: "m2", Time: t0.Add(time.Minute), SenderID: "u2", SenderName: "Bob", Type: "text", Content: "Pricing tier"}},
			},
		}

		var stageBCount atomic.Int32
		llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
			if strings.Contains(req.Instructions, "consolidating divergent category labels") {
				stageBCount.Add(1)
				return llm.Response{
					Status: "completed",
					Text:   `{"fields":[{"field":"Category","mappings":[{"source":"Database Perf","action":"existing","target":"Infra"},{"source":"Billing Plans","action":"new","target":"Pricing"}]}]}`,
				}, nil
			}
			if strings.Contains(req.Messages[0].Text(), "DB latency") {
				return llm.Response{Status: "completed", Text: `{"chunkSummary":"Discussed DB latency.","items":[{"Topic":"DB Spike","Category":"Database Perf","message":"#1"}]}`}, nil
			}
			return llm.Response{Status: "completed", Text: `{"chunkSummary":"Discussed pricing.","items":[{"Topic":"Tier Change","Category":"Billing Plans","message":"#1"}]}`}, nil
		})

		svc := analyze.New(stubCh, stubModels{}, llmStub, ws, nil, nil)
		out, err := svc.Map(adminCtx, analyze.MapInput{
			Sessions: []model.MapSessionRef{
				{ChannelID: ch.ID, SessionID: "s1"},
				{ChannelID: ch.ID, SessionID: "s2"},
			},
			Start:  t0.Add(-time.Minute).Format(time.RFC3339),
			End:    t0.Add(time.Hour).Format(time.RFC3339),
			Prompt: "Extract topics",
			Table:  tablePath,
		})
		if err != nil {
			t.Fatalf("multi-session Map failed: %v", err)
		}
		if stageBCount.Load() != 1 {
			t.Fatalf("expected 1 Stage B consolidation call across multi-session map, got %d", stageBCount.Load())
		}
		catStat := out.FieldStats["Category"]
		if catStat.Options["Infra"] != 1 || catStat.Options["Pricing"] != 1 || catStat.Options["Other"] != 0 {
			t.Fatalf("multi-session consolidation failed: %+v", catStat)
		}

		degradeTable := "/collections/Discord/V062/DegradeTopics"
		createBody2 := fmt.Sprintf(`{
			"path": %q,
			"fields": [
				{"name": "Topic", "kind": "text", "primary": true},
				{"name": "Category", "kind": "select", "config": {"options": [{"name": "Infra"}, {"name": "Other"}]}},
				{"name": "message", "kind": "message"}
			]
		}`, degradeTable)
		if res, err := ws.CreateTable(adminCtx, jsontext.Value(createBody2), ""); err != nil || res.Status != "committed" {
			t.Fatalf("CreateTable degrade: %+v %v", res, err)
		}
		failStageB := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
			if strings.Contains(req.Instructions, "consolidating divergent category labels") {
				return llm.Response{}, errors.New("upstream consolidation timeout")
			}
			return llm.Response{Status: "completed", Text: `{"chunkSummary":"Discussed proxies.","items":[{"Topic":"Proxy 429","Category":"ProxyRateLimit","message":"#1"}]}`}, nil
		})
		svcDegrade := analyze.New(
			&stubChannels{ch: ch, sess: model.Session{ID: "s1", ChannelID: ch.ID, Name: "Room 1"}, messages: stubCh.messages[ref1]},
			stubModels{}, failStageB, ws, nil, nil,
		)
		outDegrade, err := svcDegrade.Map(adminCtx, analyze.MapInput{
			ChannelID: ch.ID,
			SessionID: "s1",
			Start:     t0.Add(-time.Minute).Format(time.RFC3339),
			End:       t0.Add(time.Hour).Format(time.RFC3339),
			Prompt:    "Extract topics",
			Table:     degradeTable,
		})
		if err != nil {
			t.Fatalf("Stage B timeout must degrade gracefully, got error: %v", err)
		}
		if outDegrade.InsertedRows == nil || *outDegrade.InsertedRows != 1 {
			t.Fatalf("Stage A row must be preserved on Stage B failure, got %+v", outDegrade.InsertedRows)
		}
		degStat := outDegrade.FieldStats["Category"]
		if degStat.Coerced != 1 || degStat.RawLabels["ProxyRateLimit"] != 1 || degStat.Options["Other"] != 1 {
			t.Fatalf("degraded Stage B must expose Coerced + RawLabels histogram + Stage A fallback, got %+v", degStat)
		}
	})
}

func TestAnalyzeMapV062AnchorDatePlaceholderSingleAndMultiSession(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		ws := workspace.New(store, nil)
		ch, err := store.EnsureChannel(t.Context(), "discord", "v062-anchor-date")
		if err != nil {
			t.Fatal(err)
		}

		tablePath := "/collections/Discord/V062/DatedTopics"
		createBody := fmt.Sprintf(`{
			"path": %q,
			"fields": [
				{"name": "主题", "kind": "text", "primary": true},
				{"name": "讨论日期", "kind": "date", "config": {"withTime": false}},
				{"name": "message", "kind": "message"}
			]
		}`, tablePath)
		if res, err := ws.CreateTable(adminCtx, jsontext.Value(createBody), ""); err != nil || res.Status != "committed" {
			t.Fatalf("CreateTable: %+v %v", res, err)
		}

		t1 := time.Date(2026, 12, 1, 18, 30, 0, 0, time.UTC)
		t2 := time.Date(2026, 12, 5, 6, 0, 0, 0, time.UTC)
		msgs := []model.Message{
			{ChannelID: ch.ID, SessionID: "s_date", ID: "m1", Time: t1, SenderID: "u1", SenderName: "Alice", Type: "text", Content: "Late night UTC discussion"},
			{ChannelID: ch.ID, SessionID: "s_date", ID: "m2", Time: t2, SenderID: "u2", SenderName: "Bob", Type: "text", Content: "Afternoon discussion"},
		}

		var capturedSchema string
		llmStub := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
			capturedSchema = string(req.OutputSchema)
			return llm.Response{
				Status: "completed",
				Text: `{
					"chunkSummary": "Two dated topics and one unanchored note.",
					"items": [
						{"主题": "跨日时区话题", "message": "#1"},
						{"主题": "正常日期话题", "message": "#2"},
						{"主题": "无锚点记录", "message": ""}
					]
				}`,
			}, nil
		})

		svc := analyze.New(
			&stubChannels{ch: ch, sess: model.Session{ID: "s_date", ChannelID: ch.ID, Name: "DateRoom"}, messages: msgs},
			stubModels{}, llmStub, ws, nil, nil,
		)

		if _, err := svc.Map(adminCtx, analyze.MapInput{
			ChannelID: ch.ID,
			SessionID: "s_date",
			Start:     t1.Add(-time.Hour).Format(time.RFC3339),
			End:       t2.Add(time.Hour).Format(time.RFC3339),
			Timezone:  "Asia/Shanghai",
			Table:     tablePath,
			Set:       map[string]any{"讨论日期": "$anchor.unknown"},
			Prompt:    "Extract topics",
		}); err == nil {
			t.Fatal("expected unknown $anchor.unknown placeholder to be rejected")
		}

		out, err := svc.Map(adminCtx, analyze.MapInput{
			ChannelID: ch.ID,
			SessionID: "s_date",
			Start:     t1.Add(-time.Hour).Format(time.RFC3339),
			End:       t2.Add(time.Hour).Format(time.RFC3339),
			Timezone:  "Asia/Shanghai",
			Table:     tablePath,
			Set:       map[string]any{"讨论日期": "$anchor.date"},
			Prompt:    "Extract topics",
		})
		if err != nil {
			t.Fatalf("Map with $anchor.date failed: %v", err)
		}
		if strings.Contains(capturedSchema, `"讨论日期"`) {
			t.Fatalf("$anchor.date set column must be stripped from LLM schema: %s", capturedSchema)
		}
		if out.InsertedRows == nil || *out.InsertedRows != 3 {
			t.Fatalf("expected 3 rows inserted, got %+v", out.InsertedRows)
		}

		targetJSON, _ := json.Marshal(tablePath)
		page, err := ws.Rows(adminCtx, targetJSON, jsontext.Value(`{"keys":"name"}`))
		if err != nil || len(page.Items) != 3 {
			t.Fatalf("query dated rows: len=%d err=%v", len(page.Items), err)
		}
		byTitle := map[string]map[string]jsontext.Value{}
		for _, item := range page.Items {
			var title string
			_ = json.Unmarshal(item.Values["主题"], &title)
			byTitle[title] = item.Values
		}
		var d1, d2 string
		_ = json.Unmarshal(byTitle["跨日时区话题"]["讨论日期"], &d1)
		_ = json.Unmarshal(byTitle["正常日期话题"]["讨论日期"], &d2)
		if d1 != "2026-12-02" {
			t.Fatalf("expected Asia/Shanghai local date 2026-12-02 for 2026-12-01T18:30Z, got %q", d1)
		}
		if d2 != "2026-12-05" {
			t.Fatalf("expected date 2026-12-05, got %q", d2)
		}
		var d3 string
		_ = json.Unmarshal(byTitle["无锚点记录"]["讨论日期"], &d3)
		if d3 != "2026-12-02" {
			t.Fatalf("unanchored row must fall back to chunk start date 2026-12-02, got %q", d3)
		}

		multiTable := "/collections/Discord/V062/MultiDated"
		createMulti := fmt.Sprintf(`{
			"path": %q,
			"fields": [
				{"name": "主题", "kind": "text", "primary": true},
				{"name": "讨论日期", "kind": "date", "config": {"withTime": false}},
				{"name": "message", "kind": "message"}
			]
		}`, multiTable)
		if res, err := ws.CreateTable(adminCtx, jsontext.Value(createMulti), ""); err != nil || res.Status != "committed" {
			t.Fatalf("CreateTable multi: %+v %v", res, err)
		}
		mref1 := model.SessionRef{ChannelID: ch.ID, SessionID: "s1"}
		mref2 := model.SessionRef{ChannelID: ch.ID, SessionID: "s2"}
		stubMulti := &multiStubChannels{
			channels: map[base.ChannelID]model.Channel{ch.ID: ch},
			sessions: map[model.SessionRef]model.Session{
				mref1: {ID: "s1", ChannelID: ch.ID, Name: "S1"},
				mref2: {ID: "s2", ChannelID: ch.ID, Name: "S2"},
			},
			messages: map[model.SessionRef][]model.Message{
				mref1: {msgs[0]},
				mref2: {msgs[1]},
			},
		}
		llmMulti := funcLLM(func(_ context.Context, req llm.Request) (llm.Response, error) {
			if strings.Contains(req.Messages[0].Text(), "Late night") {
				return llm.Response{Status: "completed", Text: `{"chunkSummary":"S1","items":[{"主题":"S1主题","message":"#1"}]}`}, nil
			}
			return llm.Response{Status: "completed", Text: `{"chunkSummary":"S2","items":[{"主题":"S2主题","message":"#1"}]}`}, nil
		})
		svcMulti := analyze.New(stubMulti, stubModels{}, llmMulti, ws, nil, nil)
		if _, err := svcMulti.Map(adminCtx, analyze.MapInput{
			Sessions: []model.MapSessionRef{{ChannelID: ch.ID, SessionID: "s1"}, {ChannelID: ch.ID, SessionID: "s2"}},
			Start:    t1.Add(-time.Hour).Format(time.RFC3339),
			End:      t2.Add(time.Hour).Format(time.RFC3339),
			Timezone: "Asia/Shanghai",
			Table:    multiTable,
			Set:      map[string]any{"讨论日期": "$anchor.date"},
			Prompt:   "Extract topics",
		}); err != nil {
			t.Fatalf("multi-session $anchor.date failed: %v", err)
		}
		multiTargetJSON, _ := json.Marshal(multiTable)
		multiPage, err := ws.Rows(adminCtx, multiTargetJSON, jsontext.Value(`{"keys":"name"}`))
		if err != nil || len(multiPage.Items) != 2 {
			t.Fatalf("query multi dated rows: len=%d err=%v", len(multiPage.Items), err)
		}
		gotDates := map[string]string{}
		for _, item := range multiPage.Items {
			var title, dt string
			_ = json.Unmarshal(item.Values["主题"], &title)
			_ = json.Unmarshal(item.Values["讨论日期"], &dt)
			gotDates[title] = dt
		}
		if gotDates["S1主题"] != "2026-12-02" || gotDates["S2主题"] != "2026-12-05" {
			t.Fatalf("unexpected multi-session $anchor.date values: %+v", gotDates)
		}
	})
}
