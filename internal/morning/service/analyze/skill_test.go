package analyze

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	aiservice "github.com/vibeidle/morning/internal/morning/service/ai"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	"github.com/vibeidle/morning/pkg/database"
)

func readSkillSnapshot(t *testing.T, sha string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "skill_history", sha+".md"))
	if err != nil {
		t.Fatalf("read historical snapshot %s: %v", sha, err)
	}
	return string(raw)
}

func TestEnsureDefaultSkillsUpgradesUnmodifiedV1AndPreservesUserEdits(t *testing.T) {
	t.Parallel()
	v1Content := readSkillSnapshot(t, "6dec6650")
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		ai := aiservice.New(store, nil, nil, nil)
		svc := New(nil, nil, nil, nil, nil, ai)

		if err := ai.CreateSkill(ctx, &model.Skill{
			ID:          SkillAnalyzeSummaryID,
			Name:        analyzeSummarySkillName,
			Description: "old v1 description",
			Content:     v1Content,
		}); err != nil {
			t.Fatalf("seed v1 skill: %v", err)
		}

		if err := svc.Initialize(ctx); err != nil {
			t.Fatalf("Initialize upgrade from v1: %v", err)
		}
		upgraded, err := ai.Skill(ctx, SkillAnalyzeSummaryID)
		if err != nil {
			t.Fatalf("read upgraded skill: %v", err)
		}
		if upgraded.Content != analyzeSummarySkillContent {
			t.Fatalf("expected v1 default skill to upgrade to v4")
		}
		if !strings.Contains(upgraded.Content, "Direct Tool Signatures") || !strings.Contains(upgraded.Content, `"kind":"identity"`) || !strings.Contains(upgraded.Content, "Data Coverage Notes") {
			t.Fatalf("upgraded v4.2 skill missing expected sections: %s", upgraded.Content)
		}

		custom := "# Custom user analyze methodology\nKeep this untouched."
		if _, err := ai.UpdateSkill(ctx, SkillAnalyzeSummaryID, nil, nil, &custom, nil); err != nil {
			t.Fatalf("UpdateSkill custom: %v", err)
		}
		if err := svc.Initialize(ctx); err != nil {
			t.Fatalf("Initialize after user edit: %v", err)
		}
		after, err := ai.Skill(ctx, SkillAnalyzeSummaryID)
		if err != nil {
			t.Fatalf("read custom skill: %v", err)
		}
		if after.Content != custom {
			t.Fatalf("Initialize overwrote user-edited skill: got %q, want %q", after.Content, custom)
		}
	})
}

func TestEnsureDefaultSkillsUpgradesUnmodifiedV2ToV3AndPreservesCustomMetadata(t *testing.T) {
	t.Parallel()
	const v2Name = "Analyze Summary (Library 5-Step Workflow)"
	const v2Desc = "5-step suffixless Library methodology with direct tool signatures, participant identity XRef, Chinese/localized naming, and deep structured summary reports."
	v2Content := readSkillSnapshot(t, "40b39c183")
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		ai := aiservice.New(store, nil, nil, nil)
		svc := New(nil, nil, nil, nil, nil, ai)

		if err := ai.CreateSkill(ctx, &model.Skill{
			ID:          SkillAnalyzeSummaryID,
			Name:        v2Name,
			Description: v2Desc,
			Content:     v2Content,
		}); err != nil {
			t.Fatalf("seed v2 skill: %v", err)
		}

		if err := svc.Initialize(ctx); err != nil {
			t.Fatalf("Initialize upgrade from v2: %v", err)
		}
		upgraded, err := ai.Skill(ctx, SkillAnalyzeSummaryID)
		if err != nil {
			t.Fatalf("read upgraded skill: %v", err)
		}
		if upgraded.Content != analyzeSummarySkillContent {
			t.Fatalf("expected v2 default skill to upgrade to v3")
		}
		if upgraded.Name != analyzeSummarySkillName || upgraded.Description != analyzeSummarySkillDescription {
			t.Fatalf("expected default v2 name/description to upgrade to v3, got name=%q desc=%q", upgraded.Name, upgraded.Description)
		}
		if upgraded.Source != model.SkillSourceBuiltin || upgraded.Overridden || upgraded.Disabled {
			t.Fatalf("expected upgraded default skill to be un-overridden builtin, got %+v", upgraded)
		}
		if _, err := store.Skill(ctx, SkillAnalyzeSummaryID); err == nil {
			t.Fatalf("expected redundant DB overlay row to be deleted after upgrading to default")
		}
	})

	dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		ai := aiservice.New(store, nil, nil, nil)
		svc := New(nil, nil, nil, nil, nil, ai)

		const customName = "我的 v2 分析"
		const customDesc = "我的 v2 自定义说明"
		if err := ai.CreateSkill(ctx, &model.Skill{
			ID:          SkillAnalyzeSummaryID,
			Name:        customName,
			Description: customDesc,
			Content:     v2Content,
		}); err != nil {
			t.Fatalf("seed customized v2 skill: %v", err)
		}

		if err := svc.Initialize(ctx); err != nil {
			t.Fatalf("Initialize upgrade from customized v2: %v", err)
		}
		upgraded, err := ai.Skill(ctx, SkillAnalyzeSummaryID)
		if err != nil {
			t.Fatalf("read upgraded customized v2 skill: %v", err)
		}
		if upgraded.Content != analyzeSummarySkillContent {
			t.Fatalf("expected unmodified v2 content to upgrade to v3")
		}
		if upgraded.Name != customName || upgraded.Description != customDesc {
			t.Fatalf("Initialize overwrote custom v2 metadata: name=%q desc=%q", upgraded.Name, upgraded.Description)
		}
		if upgraded.Source != model.SkillSourceBuiltin || !upgraded.Overridden {
			t.Fatalf("expected customized skill to be overridden builtin, got %+v", upgraded)
		}
		rawRow, err := store.Skill(ctx, SkillAnalyzeSummaryID)
		if err != nil {
			t.Fatalf("expected DB overlay row to remain for customized skill: %v", err)
		}
		if rawRow.Source != model.SkillSourceBuiltin {
			t.Fatalf("expected DB overlay row source=builtin, got %q", rawRow.Source)
		}
	})
}

func TestAnalyzeSummarySkillV4MethodologySizeAndPaginationGuidance(t *testing.T) {
	t.Parallel()
	dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		ai := aiservice.New(store, nil, nil, nil)
		svc := New(nil, nil, nil, nil, nil, ai)

		if err := svc.EnsureDefaultSkills(ctx); err != nil {
			t.Fatalf("EnsureDefaultSkills: %v", err)
		}
		seeded, err := ai.Skill(ctx, SkillAnalyzeSummaryID)
		if err != nil {
			t.Fatalf("read seeded skill: %v", err)
		}
		if seeded.Source != model.SkillSourceBuiltin || seeded.Overridden || seeded.Disabled {
			t.Fatalf("fresh builtin skill metadata mismatch: %+v", seeded)
		}
		if _, err := store.Skill(ctx, SkillAnalyzeSummaryID); err == nil {
			t.Fatalf("fresh EnsureDefaultSkills should not insert a DB row for unmodified builtin skill")
		}
		if len(seeded.Content) > MaxAnalyzeSummarySkillBytes {
			t.Fatalf("v4 skill body is %d bytes, exceeds limit %d bytes", len(seeded.Content), MaxAnalyzeSummarySkillBytes)
		}
		for _, forbidden := range []string{
			`Core Topics & Pain Points`,
			`"limit":50,`,
			`"limit":50}`,
			`limit: 50,`,
			`"recent":50`,
			`recent: 50`,
			`chunkSummaries`,
			`"after"`,
			`"dir"`,
			"paginating with `after`",
			"Write the report and append the ledger entry **in parallel in the same turn**",
			"2–3 parallel",
			"Run independent reads in parallel",
			"Direct Tool Signatures & Parallelism",
		} {
			if strings.Contains(seeded.Content, forbidden) {
				t.Fatalf("v4 skill must not contain %q", forbidden)
			}
		}
		for _, required := range []string{
			`has_more_after`,
			`after_cursor`,
			`"cursor"`,
			`committed: true`,
			`"recent":20`,
			`doc.list`,
			`doc.read`,
			`message.read`,
			`table.schema`,
			`table.definitionETag`,
			`table.column`,
			`table.aggregate`,
			`optionOps`,
			`"op":"merge"`,
			`$unit.messageCount`,
			`$unit.activeSenderCount`,
			`$unit.topSender`,
			`$bucket.date`,
			`$session.uri`,
			`$session.identityURI`,
			`ledger`,
			`ledgerKey`,
			`skipped: true`,
			`filter`,
			`$row.participantCount`,
			`candidatesCondensed`,
			`table_has_untracked_rows`,
			`200`,
			`{dir}/reports/YYYY-MM-DD_`,
			`chunks[].summary`,
			`[Document or Table Name](/collections/.../Name)`,
			`Cross-link sibling Library documents and tables`,
			`"limit":500`,
			`"compact":true`,
			`"sort":[{"field":"讨论日期"}]`,
			`$anchor.date`,
			`参与者`,
			`讨论日期`,
			`<identityURI>`,
			`"kind":"message"`,
			"Window rows `<= 40`",
			"Window rows `> 40`",
			`analyze.reduce`,
			`$thread.root`,
			`$thread.messageCount`,
			`$thread.senderCount`,
			`message[]`,
			`extractedItems > 0 && totalRows == 0`,
			`[Name](</collections/.../Name>)`,
			`"aggregate":[{"name":"count","op":"count"}]`,
			`"refs":true`,
			`runTotals`,
			`coverage`,
			`netGaps`,
			`omittedTopClusters`,
			`executed serially by the Runner`,
			`format:"transcript"`,
			`"format":"json"`,
			`<= 16`,
			`topSenders[].kind`,
			"never wrap them inside `execute`",
		} {
			if !strings.Contains(seeded.Content, required) {
				t.Fatalf("v4.2 skill missing required guidance %q", required)
			}
		}
		if strings.Contains(seeded.Content, "allowNewOptions") {
			t.Fatalf("v4.1 skill must not reference removed allowNewOptions")
		}
		if strings.Contains(seeded.Content, "/collections/{channelName}/{entityName}/") {
			t.Fatalf("v4.1 skill must not include trailing slash on default entity directory")
		}
		step4Idx := strings.Index(seeded.Content, "## Step 4:")
		if step4Idx < 0 {
			t.Fatalf("v4 skill missing Step 4 heading")
		}
		step4 := seeded.Content[step4Idx:]
		if !strings.Contains(step4, "do NOT call `doc.write` and `table.upsert` in parallel") {
			t.Fatalf("Step 4 must explicitly prohibit parallel doc.write and table.upsert")
		}
		item1 := strings.Index(step4, "\n  1. ")
		item2 := strings.Index(step4, "\n  2. ")
		item3 := strings.Index(step4, "\n  3. ")
		if item1 < 0 || item2 < 0 || item3 < 0 || !(item1 < item2 && item2 < item3) {
			t.Fatalf("Step 4 missing ordered 1/2/3 sequence")
		}
		if !strings.Contains(step4[item1:item2], "`doc.write`") || !strings.Contains(step4[item2:item3], "`committed: true`") || !strings.Contains(step4[item3:], "`table.upsert`") {
			t.Fatalf("Step 4 must sequence 1:doc.write -> 2:verify committed: true -> 3:table.upsert")
		}
	})
}

func TestEnsureDefaultSkillsUpgradesAllHistoricalBuiltinSnapshots(t *testing.T) {
	t.Parallel()

	snapshots := []struct {
		sha  string
		name string
		desc string
	}{
		{
			sha:  "8ef04d67",
			name: "分析总结（Library 5 步法）",
			desc: "按 5 步无后缀 Library 方法论分片采集会话消息、更新业务数据表并产出结构化分析报告。",
		},
		{
			sha:  "988d0a14",
			name: "Analyze Summary (Library 5-Step Workflow)",
			desc: "5-step suffixless Library methodology for chunked session extraction, entity table updates, and structured summary reports.",
		},
		{
			sha:  "6dec6650",
			name: "Analyze Summary (Library 5-Step Workflow)",
			desc: "5-step suffixless Library methodology for chunked session extraction, entity table updates, and structured summary reports.",
		},
		{
			sha:  "5983f780",
			name: "Analyze Summary (Library 5-Step Workflow)",
			desc: "5-step suffixless Library methodology with direct tool signatures, participant identity XRef, Chinese/localized naming, and deep structured summary reports.",
		},
		{
			sha:  "b3541cc9",
			name: "Analyze Summary (Library 5-Step Workflow)",
			desc: "5-step suffixless Library methodology with direct tool signatures, participant identity XRef, Chinese/localized naming, and deep structured summary reports.",
		},
		{
			sha:  "40b39c183",
			name: "Analyze Summary (Library 5-Step Workflow)",
			desc: "5-step suffixless Library methodology with direct tool signatures, participant identity XRef, Chinese/localized naming, and deep structured summary reports.",
		},
		{
			sha:  "0ccde0b48",
			name: "Analyze Summary (Library 5-Step Workflow)",
			desc: "5-step suffixless Library methodology with parallelized exploration, full table pagination, participant identity XRef, localized naming, and deep structured summary reports.",
		},
		{
			sha:  "858d853e1",
			name: "Analyze Summary (Library 5-Step Workflow)",
			desc: "5-step suffixless Library methodology with parallelized exploration, full table pagination, participant identity XRef, localized naming, and deep structured summary reports.",
		},
		{
			sha:  "74372ee50",
			name: "Analyze Summary (Library 5-Step Workflow)",
			desc: "5-step suffixless Library methodology with parallelized exploration, full table pagination, participant identity XRef, localized naming, and deep structured summary reports.",
		},
		{
			sha:  "a6ac11338",
			name: "Analyze Summary (Library Semantic Methodology)",
			desc: "General suffixless Library semantic analysis methodology: multi-segment sampling, free/session/day/week/month grain, deterministic set stats, match upsert, gap retry, option merge, and structured reports.",
		},
		{
			sha:  "ce8705c29",
			name: "Analyze Summary (Library Semantic Methodology)",
			desc: "General suffixless Library semantic analysis methodology: multi-segment sampling, free/session/day/week/month grain, deterministic set stats, match upsert, gap retry, option merge, and structured reports.",
		},
		{
			sha:  "d37f9cf2a",
			name: "Analyze Summary (Library Semantic Methodology)",
			desc: "General suffixless Library semantic analysis methodology: multi-segment sampling, free/session/day/week/month grain, deterministic set stats, match upsert, gap retry, option merge, and structured reports.",
		},
		{
			sha:  "b68e50bcb",
			name: "Analyze Summary (Library Semantic Methodology)",
			desc: "General suffixless Library semantic analysis methodology: multi-segment sampling, free/session/day/week/month grain, deterministic set stats, match upsert, gap retry, option merge, and structured reports.",
		},
		{
			sha:  "de5441848",
			name: "Analyze Summary (Library Semantic Methodology)",
			desc: "General suffixless Library semantic analysis methodology: multi-segment sampling, free/session/day/week/month grain, deterministic set stats, match upsert, gap retry, option merge, and structured reports.",
		},
		{
			sha:  "9b2c35ed7",
			name: "Analyze Summary (Library Semantic Methodology)",
			desc: "General suffixless Library semantic analysis methodology: multi-segment sampling, free/session/day/week/month grain, deterministic set stats, match upsert, gap retry, option merge, and structured reports.",
		},
		{
			sha:  "5ebe3fec2",
			name: "Analyze Summary (Library Semantic Methodology)",
			desc: "General suffixless Library semantic analysis methodology: multi-segment sampling, free/session/day/week/month grain, deterministic set stats, match upsert, gap retry, option merge, and structured reports.",
		},
		{
			sha:  "36c81da6e",
			name: "Analyze Summary (Library Semantic Methodology)",
			desc: "General suffixless Library semantic analysis methodology: multi-segment sampling, free/session/day/week/month grain, deterministic set stats, match upsert, gap retry, option merge, and structured reports.",
		},
		{
			sha:  "520a936f4",
			name: "Analyze Summary (Library Semantic Methodology)",
			desc: "General suffixless Library semantic analysis methodology: multi-segment sampling, free/session/day/week/month grain, deterministic set stats, match upsert, gap retry, option merge, and structured reports.",
		},
		{
			sha:  "df6e7a57a",
			name: "Analyze Summary (Library Semantic Methodology)",
			desc: "General suffixless Library semantic analysis methodology: multi-segment sampling, free/session/day/week/month grain, deterministic set stats, match upsert, gap retry, option merge, and structured reports.",
		},
		{
			sha:  "65e764cb8",
			name: "Analyze Summary (Library Semantic Methodology)",
			desc: "General suffixless Library semantic analysis methodology: multi-segment sampling, free/session/day/week/month grain, deterministic set stats, match upsert, gap retry, option merge, and structured reports.",
		},
	}

	for _, snap := range snapshots {
		t.Run(snap.sha, func(t *testing.T) {
			t.Parallel()
			raw, err := os.ReadFile(filepath.Join("testdata", "skill_history", snap.sha+".md"))
			if err != nil {
				t.Fatalf("read historical snapshot %s: %v", snap.sha, err)
			}
			histContent := string(raw)

			t.Run("upgrades_default_metadata_and_content", func(t *testing.T) {
				dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
					ctx := t.Context()
					ai := aiservice.New(store, nil, nil, nil)
					svc := New(nil, nil, nil, nil, nil, ai)

					if err := ai.CreateSkill(ctx, &model.Skill{
						ID:          SkillAnalyzeSummaryID,
						Name:        snap.name,
						Description: snap.desc,
						Content:     histContent,
					}); err != nil {
						t.Fatalf("seed %s: %v", snap.sha, err)
					}
					if err := svc.Initialize(ctx); err != nil {
						t.Fatalf("Initialize %s: %v", snap.sha, err)
					}
					got, err := ai.Skill(ctx, SkillAnalyzeSummaryID)
					if err != nil {
						t.Fatalf("read %s: %v", snap.sha, err)
					}
					if got.Content != analyzeSummarySkillContent {
						t.Fatalf("snapshot %s did not upgrade to v3", snap.sha)
					}
					if got.Name != analyzeSummarySkillName || got.Description != analyzeSummarySkillDescription {
						t.Fatalf("snapshot %s default metadata did not upgrade to v3: name=%q desc=%q", snap.sha, got.Name, got.Description)
					}
				})
			})

			t.Run("preserves_custom_name_and_description", func(t *testing.T) {
				dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
					ctx := t.Context()
					ai := aiservice.New(store, nil, nil, nil)
					svc := New(nil, nil, nil, nil, nil, ai)

					const customName = "我的自定义摘要技能"
					const customDesc = "保留我的自定义描述"
					if err := ai.CreateSkill(ctx, &model.Skill{
						ID:          SkillAnalyzeSummaryID,
						Name:        customName,
						Description: customDesc,
						Content:     histContent,
					}); err != nil {
						t.Fatalf("seed custom %s: %v", snap.sha, err)
					}
					if err := svc.Initialize(ctx); err != nil {
						t.Fatalf("Initialize custom %s: %v", snap.sha, err)
					}
					got, err := ai.Skill(ctx, SkillAnalyzeSummaryID)
					if err != nil {
						t.Fatalf("read custom %s: %v", snap.sha, err)
					}
					if got.Content != analyzeSummarySkillContent {
						t.Fatalf("snapshot %s unmodified content did not upgrade to v3", snap.sha)
					}
					if got.Name != customName || got.Description != customDesc {
						t.Fatalf("snapshot %s overwrote custom metadata: name=%q desc=%q", snap.sha, got.Name, got.Description)
					}
				})
			})

			t.Run("preserves_user_edited_content", func(t *testing.T) {
				dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
					ctx := t.Context()
					ai := aiservice.New(store, nil, nil, nil)
					svc := New(nil, nil, nil, nil, nil, ai)

					edited := histContent + "\n<!-- custom user edit -->\n"
					if err := ai.CreateSkill(ctx, &model.Skill{
						ID:          SkillAnalyzeSummaryID,
						Name:        snap.name,
						Description: snap.desc,
						Content:     edited,
					}); err != nil {
						t.Fatalf("seed edited %s: %v", snap.sha, err)
					}
					if err := svc.Initialize(ctx); err != nil {
						t.Fatalf("Initialize edited %s: %v", snap.sha, err)
					}
					got, err := ai.Skill(ctx, SkillAnalyzeSummaryID)
					if err != nil {
						t.Fatalf("read edited %s: %v", snap.sha, err)
					}
					if got.Content != edited {
						t.Fatalf("snapshot %s overwrote user-edited content", snap.sha)
					}
				})
			})
		})
	}
}

func TestEnsureDefaultSkillsUpgradePreservesCustomNameAndDescription(t *testing.T) {
	t.Parallel()
	v1Content := readSkillSnapshot(t, "6dec6650")
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		ai := aiservice.New(store, nil, nil, nil)
		svc := New(nil, nil, nil, nil, nil, ai)

		const customName = "我的分析"
		const customDesc = "我的自定义分析说明"
		if err := ai.CreateSkill(ctx, &model.Skill{
			ID:          SkillAnalyzeSummaryID,
			Name:        customName,
			Description: customDesc,
			Content:     v1Content,
		}); err != nil {
			t.Fatalf("seed renamed v1 skill: %v", err)
		}

		if err := svc.Initialize(ctx); err != nil {
			t.Fatalf("Initialize upgrade from renamed v1: %v", err)
		}
		upgraded, err := ai.Skill(ctx, SkillAnalyzeSummaryID)
		if err != nil {
			t.Fatalf("read upgraded skill: %v", err)
		}
		if upgraded.Content != analyzeSummarySkillContent {
			t.Fatalf("expected unmodified v1 content to upgrade to v3")
		}
		if upgraded.Name != customName {
			t.Fatalf("Initialize overwrote custom skill name: got %q, want %q", upgraded.Name, customName)
		}
		if upgraded.Description != customDesc {
			t.Fatalf("Initialize overwrote custom skill description: got %q, want %q", upgraded.Description, customDesc)
		}
		if !strings.Contains(upgraded.Content, "ifMatch") {
			t.Fatalf("expected v4 skill to document ifMatch for doc.write overwrites")
		}
	})
}

func TestAnalyzeSummarySkillMatchesAnalyzeMapOutputJSONSchema(t *testing.T) {
	t.Parallel()
	dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		ai := aiservice.New(store, nil, nil, nil)
		svc := New(nil, nil, nil, nil, nil, ai)

		if err := svc.EnsureDefaultSkills(ctx); err != nil {
			t.Fatalf("EnsureDefaultSkills: %v", err)
		}
		seeded, err := ai.Skill(ctx, SkillAnalyzeSummaryID)
		if err != nil {
			t.Fatalf("read seeded skill: %v", err)
		}
		if seeded.Source != model.SkillSourceBuiltin || seeded.Overridden || seeded.Disabled {
			t.Fatalf("fresh builtin skill metadata mismatch: %+v", seeded)
		}
		if _, err := store.Skill(ctx, SkillAnalyzeSummaryID); err == nil {
			t.Fatalf("fresh EnsureDefaultSkills should not insert a DB row for unmodified builtin skill")
		}
		if strings.Contains(seeded.Content, "chunkSummaries") {
			t.Fatalf("analyze-summary skill must not reference removed chunkSummaries field")
		}
		if !strings.Contains(seeded.Content, "chunks[].summary") {
			t.Fatalf("analyze-summary skill must reference chunks[].summary")
		}

		sample := model.AnalyzeMapOutput{
			Table:     "/collections/demo/Topics",
			Stats:     model.AnalyzeMapStats{TotalMessages: 10, TotalChunks: 1, SucceededChunks: 1, SucceededMessages: 10},
			Coverage:  &model.RangeCoverage{Complete: true},
			RunTotals: &model.RunCoverageTotals{RawMessages: 10, SucceededMessages: 10},
			NetGaps:   []model.RunGap{{Start: "2026-12-01T00:00:00Z", End: "2026-12-01T01:00:00Z", Error: "sample"}},
			Chunks: []model.AnalyzeMapChunkSummary{{
				Index:        0,
				Status:       "ok",
				MessageCount: 10,
				ItemCount:    1,
				Summary:      "sample summary",
			}},
			TopSenders: []model.AnalyzeMapSenderStat{{
				SenderID:     "u_1",
				DisplayName:  "Alice",
				IdentityURI:  "morning://channels/chn_01/contacts/u_1",
				MessageCount: 5,
			}},
			FailedChunks: []model.AnalyzeMapFailedChunk{},
			SampleItems:  []jsontext.Value{jsontext.Value(`{"Topic":"Latency"}`)},
		}
		raw, err := json.Marshal(sample)
		if err != nil {
			t.Fatalf("marshal AnalyzeMapOutput: %v", err)
		}
		var payload map[string]any
		if err := json.Unmarshal(raw, &payload); err != nil {
			t.Fatalf("unmarshal AnalyzeMapOutput: %v", err)
		}
		if _, exists := payload["chunkSummaries"]; exists {
			t.Fatalf("AnalyzeMapOutput unexpectedly serialized chunkSummaries: %s", raw)
		}
		chunks, ok := payload["chunks"].([]any)
		if !ok || len(chunks) != 1 {
			t.Fatalf("AnalyzeMapOutput missing chunks array: %s", raw)
		}
		firstChunk, ok := chunks[0].(map[string]any)
		if !ok || firstChunk["summary"] != "sample summary" {
			t.Fatalf("AnalyzeMapOutput chunks[0] missing summary field: %s", raw)
		}
		for _, field := range []string{"topSenders", "sampleItems", "failedChunks", "coverage", "runTotals", "netGaps"} {
			if _, ok := payload[field]; !ok {
				t.Fatalf("AnalyzeMapOutput missing %q field: %s", field, raw)
			}
			if !strings.Contains(seeded.Content, "`"+field+"`") {
				t.Fatalf("analyze-summary skill missing expected field %q", field)
			}
		}
	})
}

func TestAnalyzeSummarySkillTableQueryExamplesPassRowsValidator(t *testing.T) {
	t.Parallel()
	dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		ws := workspace.New(store, nil)

		const tablePath = "/collections/demo/SkillQueryValidation"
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

		re := regexp.MustCompile("(?:" + "`table\\.query`: `(\\{[^`]+\\})`" + "|" + "`table\\.query\\((\\{[^`]+\\})\\)`" + ")")
		matches := re.FindAllStringSubmatch(analyzeSummarySkillContent, -1)
		if len(matches) < 2 {
			t.Fatalf("expected at least 2 table.query JSON examples in analyzeSummarySkillContent, found %d", len(matches))
		}

		targetJSON, _ := json.Marshal(tablePath)
		for i, m := range matches {
			rawJSON := m[1]
			if rawJSON == "" {
				rawJSON = m[2]
			}
			var args map[string]jsontext.Value
			if err := json.Unmarshal([]byte(rawJSON), &args); err != nil {
				t.Fatalf("table.query example[%d] is invalid JSON %q: %v", i, rawJSON, err)
			}
			delete(args, "table")
			queryBody, err := json.Marshal(args)
			if err != nil {
				t.Fatalf("marshal table.query example[%d]: %v", i, err)
			}
			if _, err := ws.Rows(adminCtx, targetJSON, queryBody); err != nil {
				t.Fatalf("table.query example[%d] %s rejected by Rows validator: %v", i, rawJSON, err)
			}
		}
	})
}

func TestAnalyzeSummarySkillTableAggregateExamplesPassStatsValidator(t *testing.T) {
	t.Parallel()
	dbtest.RunSQLite(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		adminCtx := auth.WithPrincipal(t.Context(), &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
		ws := workspace.New(store, nil)

		const tablePath = "/collections/demo/SkillAggregateValidation"
		createBody := fmt.Sprintf(`{
			"path": %q,
			"fields": [
				{"name": "主题", "kind": "text", "primary": true},
				{"name": "Category", "kind": "select", "config": {"options": [{"name": "Tech"}, {"name": "Ops"}]}},
				{"name": "讨论日期", "kind": "date", "config": {"withTime": false}}
			]
		}`, tablePath)
		if res, err := ws.CreateTable(adminCtx, jsontext.Value(createBody), ""); err != nil || res.Status != "committed" {
			t.Fatalf("CreateTable: %+v %v", res, err)
		}

		re := regexp.MustCompile("(?:" + "`table\\.aggregate`: `(\\{[^`]+\\})`" + "|" + "`table\\.aggregate\\((\\{[^`]+\\})\\)`" + ")")
		matches := re.FindAllStringSubmatch(analyzeSummarySkillContent, -1)
		if len(matches) < 1 {
			t.Fatalf("expected at least 1 table.aggregate JSON example in analyzeSummarySkillContent, found %d", len(matches))
		}

		targetJSON, _ := json.Marshal(tablePath)
		for i, m := range matches {
			rawJSON := m[1]
			if rawJSON == "" {
				rawJSON = m[2]
			}
			var args map[string]jsontext.Value
			if err := json.Unmarshal([]byte(rawJSON), &args); err != nil {
				t.Fatalf("table.aggregate example[%d] is invalid JSON %q: %v", i, rawJSON, err)
			}
			delete(args, "table")
			if rawGroupBy, ok := args["groupBy"]; ok {
				var groupBy []string
				if err := json.Unmarshal(rawGroupBy, &groupBy); err != nil {
					t.Fatalf("table.aggregate example[%d] invalid groupBy %s: %v", i, rawGroupBy, err)
				}
				for j, g := range groupBy {
					if g == "..." {
						groupBy[j] = "Category"
					}
				}
				args["groupBy"], _ = json.Marshal(groupBy)
			}
			statsBody, err := json.Marshal(args)
			if err != nil {
				t.Fatalf("marshal table.aggregate example[%d]: %v", i, err)
			}
			if _, err := ws.Stats(adminCtx, targetJSON, statsBody); err != nil {
				t.Fatalf("table.aggregate example[%d] %s rejected by Stats validator: %v", i, rawJSON, err)
			}
		}
	})
}
