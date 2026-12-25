package tool

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"slices"
	"testing"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	aiservice "github.com/vibeidle/morning/internal/morning/service/ai"
	"github.com/vibeidle/morning/internal/morning/service/setting"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestSkillToolsAgentTaggingAndDisabledFiltering(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		aiSvc := aiservice.New(store, setting.New(store), nil, llm.New(nil, nil))
		aiSvc.RegisterBuiltinSkill(model.Skill{
			ID:          base.SkillID("analyze-summary"),
			Name:        "Analyze Summary",
			Description: "Default builtin",
			Content:     "Builtin body",
		})
		accounts := &testAccounts{user: auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin}}
		accessCtx := WithAccess(ctx, Access{Subject: accounts.user.Subject, Management: true})

		byID := map[string]agenttool.Entry{}
		for _, e := range SkillEntries(accounts, aiSvc) {
			byID[e.Definition.ID] = e
		}

		rawCreate, err := byID["skill.save"].Execute(accessCtx, agenttool.ResolvedTool{}, jsontext.Value(`{"op":"create","skillID":"agent_learned","name":"Learned Rule","description":"From chat","content":"Always summarize action items."}`))
		if err != nil {
			t.Fatalf("skill.save create: %v", err)
		}
		var created struct {
			ID         string `json:"id"`
			Source     string `json:"source"`
			Disabled   *bool  `json:"disabled"`
			Overridden *bool  `json:"overridden"`
		}
		if err := json.Unmarshal([]byte(rawCreate), &created); err != nil {
			t.Fatalf("unmarshal created: %v", err)
		}
		if created.Source != model.SkillSourceAgent {
			t.Fatalf("skill.save create source = %q, want %q", created.Source, model.SkillSourceAgent)
		}
		persisted, err := aiSvc.Skill(ctx, base.SkillID("agent_learned"))
		if err != nil || persisted.Source != model.SkillSourceAgent {
			t.Fatalf("persisted agent skill = %+v, err=%v", persisted, err)
		}

		if _, err := byID["skill.save"].Execute(accessCtx, agenttool.ResolvedTool{}, jsontext.Value(`{"op":"update","skillID":"agent_learned","description":"Updated desc"}`)); err != nil {
			t.Fatalf("skill.save update: %v", err)
		}
		persisted, err = aiSvc.Skill(ctx, base.SkillID("agent_learned"))
		if err != nil || persisted.Source != model.SkillSourceAgent || persisted.Description != "Updated desc" {
			t.Fatalf("updated agent skill lost source or desc: %+v, err=%v", persisted, err)
		}

		if _, err := byID["skill.save"].Execute(accessCtx, agenttool.ResolvedTool{}, jsontext.Value(`{"op":"delete","skillID":"analyze-summary"}`)); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("skill.save delete builtin = %v, want ErrInvalidArgument", err)
		}

		if err := aiSvc.CreateSkill(ctx, &model.Skill{ID: base.SkillID("b_disabled"), Name: "B Disabled", Content: "skip me", Disabled: true}); err != nil {
			t.Fatal(err)
		}
		if err := aiSvc.CreateSkill(ctx, &model.Skill{ID: base.SkillID("c_disabled"), Name: "C Disabled", Content: "skip me too", Disabled: true}); err != nil {
			t.Fatal(err)
		}
		if err := aiSvc.CreateSkill(ctx, &model.Skill{ID: base.SkillID("d_enabled"), Name: "D Enabled", Content: "keep me"}); err != nil {
			t.Fatal(err)
		}
		if err := aiSvc.CreateSkill(ctx, &model.Skill{ID: base.SkillID("e_disabled"), Name: "E Disabled", Content: "tail disabled", Disabled: true}); err != nil {
			t.Fatal(err)
		}

		type listOut struct {
			Items []struct {
				ID     string `json:"id"`
				Source string `json:"source"`
			} `json:"items"`
			Pagination base.Pagination `json:"pagination"`
		}
		var seen []string
		sources := map[string]string{}
		cursor := ""
		for range 10 {
			args := `{"limit":1}`
			if cursor != "" {
				args = `{"limit":1,"cursor":"` + cursor + `"}`
			}
			raw, err := byID["skill.list"].Execute(accessCtx, agenttool.ResolvedTool{}, jsontext.Value(args))
			if err != nil {
				t.Fatalf("skill.list cursor=%q: %v", cursor, err)
			}
			var page listOut
			if err := json.Unmarshal([]byte(raw), &page); err != nil {
				t.Fatalf("unmarshal skill.list: %v", err)
			}
			if len(page.Items) != 1 {
				t.Fatalf("expected 1 enabled item per page without premature empty page, got %+v", page)
			}
			seen = append(seen, page.Items[0].ID)
			sources[page.Items[0].ID] = page.Items[0].Source
			if !page.Pagination.HasMoreAfter {
				break
			}
			cursor = page.Pagination.AfterCursor
		}
		wantOrder := []string{"agent_learned", "analyze-summary", "d_enabled"}
		if !slices.Equal(seen, wantOrder) {
			t.Fatalf("skill.list enabled pagination = %v, want %v", seen, wantOrder)
		}
		if sources["agent_learned"] != model.SkillSourceAgent || sources["analyze-summary"] != model.SkillSourceBuiltin || sources["d_enabled"] != model.SkillSourceUser {
			t.Fatalf("skill.list sources mismatch: %v", sources)
		}

		rawDetail, err := byID["skill.list"].Execute(accessCtx, agenttool.ResolvedTool{}, jsontext.Value(`{"skillID":"b_disabled"}`))
		if err != nil {
			t.Fatalf("skill.list by skillID for disabled skill: %v", err)
		}
		var detail struct {
			ID         string `json:"id"`
			Source     string `json:"source"`
			Disabled   *bool  `json:"disabled"`
			Overridden *bool  `json:"overridden"`
			Content    string `json:"content"`
		}
		if err := json.Unmarshal([]byte(rawDetail), &detail); err != nil {
			t.Fatalf("unmarshal detail: %v", err)
		}
		if detail.Source != model.SkillSourceUser || detail.Disabled == nil || !*detail.Disabled || detail.Overridden == nil || *detail.Overridden || detail.Content != "skip me" {
			t.Fatalf("skill.list detail mismatch: %+v", detail)
		}
	})
}

func TestSkillToolsExternalSkillsReadOnlyAndOrigin(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		aiSvc := aiservice.New(store, setting.New(store), nil, llm.New(nil, nil))
		chID := base.NewChannelID()
		chSkillID := base.SkillID("channel." + string(chID) + ".triage")
		aiSvc.SetExternalSkills(
			func(context.Context) ([]model.Skill, error) {
				return []model.Skill{
					{ID: "acme.triage", Name: "Acme Triage", Description: "From plugin", Content: "PLUGIN_BODY", Source: model.SkillSourcePlugin, Origin: "acme", OriginID: "acme", ReadOnly: true},
					{ID: "acme.disabled-ext", Name: "Disabled Ext", Description: "Off", Content: "OFF_BODY", Source: model.SkillSourcePlugin, Origin: "acme", OriginID: "acme", ReadOnly: true},
				}, nil
			},
			func(context.Context) ([]model.Skill, error) {
				return []model.Skill{
					{ID: chSkillID, Name: "Discord Triage", Description: "From channel", Content: "CHANNEL_BODY", Source: model.SkillSourceChannel, Origin: "Discord", OriginID: string(chID), ReadOnly: true},
				}, nil
			},
		)
		disabledTrue := true
		if _, err := aiSvc.UpdateSkill(ctx, "acme.disabled-ext", nil, nil, nil, &disabledTrue); err != nil {
			t.Fatal(err)
		}

		accounts := &testAccounts{user: auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin}}
		accessCtx := WithAccess(ctx, Access{Subject: accounts.user.Subject, Management: true})
		byID := map[string]agenttool.Entry{}
		for _, e := range SkillEntries(accounts, aiSvc) {
			byID[e.Definition.ID] = e
		}

		rawList, err := byID["skill.list"].Execute(accessCtx, agenttool.ResolvedTool{}, jsontext.Value(`{"limit":10}`))
		if err != nil {
			t.Fatalf("skill.list: %v", err)
		}
		var listOut struct {
			Items []struct {
				ID       string `json:"id"`
				Source   string `json:"source"`
				Origin   string `json:"origin"`
				ReadOnly bool   `json:"readOnly"`
			} `json:"items"`
		}
		if err := json.Unmarshal([]byte(rawList), &listOut); err != nil {
			t.Fatal(err)
		}
		if len(listOut.Items) != 2 {
			t.Fatalf("expected 2 enabled external skills, got %+v", listOut.Items)
		}
		if listOut.Items[0].ID != "acme.triage" || listOut.Items[0].Origin != "acme" || !listOut.Items[0].ReadOnly || listOut.Items[0].Source != model.SkillSourcePlugin {
			t.Fatalf("plugin skill.list item mismatch: %+v", listOut.Items[0])
		}
		if listOut.Items[1].ID != string(chSkillID) || listOut.Items[1].Origin != "Discord" || !listOut.Items[1].ReadOnly || listOut.Items[1].Source != model.SkillSourceChannel {
			t.Fatalf("channel skill.list item mismatch: %+v", listOut.Items[1])
		}

		if _, err := byID["skill.save"].Execute(accessCtx, agenttool.ResolvedTool{}, jsontext.Value(`{"op":"create","skillID":"acme.new","name":"Bad","content":"x"}`)); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("skill.save create qualified ID = %v, want ErrInvalidArgument", err)
		}
		if _, err := byID["skill.save"].Execute(accessCtx, agenttool.ResolvedTool{}, jsontext.Value(`{"op":"update","skillID":"acme.triage","content":"hacked"}`)); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("skill.save update external = %v, want ErrInvalidArgument", err)
		}
		if _, err := byID["skill.save"].Execute(accessCtx, agenttool.ResolvedTool{}, jsontext.Value(`{"op":"delete","skillID":"acme.triage"}`)); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("skill.save delete external = %v, want ErrInvalidArgument", err)
		}
	})
}

func TestSkillListPaginationSkipsLargeDisabledRun(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		aiSvc := aiservice.New(store, setting.New(store), nil, llm.New(nil, nil))
		accounts := &testAccounts{user: auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin}}
		accessCtx := WithAccess(ctx, Access{Subject: accounts.user.Subject, Management: true})

		var listTool agenttool.Entry
		for _, e := range SkillEntries(accounts, aiSvc) {
			if e.Definition.ID == "skill.list" {
				listTool = e
				break
			}
		}

		const disabledRun = 65
		for i := range disabledRun {
			if err := aiSvc.CreateSkill(ctx, &model.Skill{
				ID:       base.SkillID(fmt.Sprintf("d_%03d", i)),
				Name:     fmt.Sprintf("Disabled %03d", i),
				Content:  "skip me",
				Disabled: true,
			}); err != nil {
				t.Fatalf("create disabled skill %d: %v", i, err)
			}
		}
		if err := aiSvc.CreateSkill(ctx, &model.Skill{
			ID:      base.SkillID("z_enabled"),
			Name:    "Z Enabled",
			Content: "keep me",
		}); err != nil {
			t.Fatalf("create z_enabled: %v", err)
		}

		type listOut struct {
			Items []struct {
				ID string `json:"id"`
			} `json:"items"`
			Pagination base.Pagination `json:"pagination"`
		}
		callList := func(args string) listOut {
			t.Helper()
			raw, err := listTool.Execute(accessCtx, agenttool.ResolvedTool{}, jsontext.Value(args))
			if err != nil {
				t.Fatalf("skill.list %s: %v", args, err)
			}
			var out listOut
			if err := json.Unmarshal([]byte(raw), &out); err != nil {
				t.Fatalf("unmarshal skill.list %s: %v", args, err)
			}
			return out
		}
		itemIDs := func(out listOut) []string {
			ids := make([]string, 0, len(out.Items))
			for _, it := range out.Items {
				ids = append(ids, it.ID)
			}
			return ids
		}

		for _, args := range []string{`{}`, `{"limit":0}`, `{"limit":1}`} {
			page := callList(args)
			if got := itemIDs(page); !slices.Equal(got, []string{"z_enabled"}) {
				t.Fatalf("phase1 skill.list %s items = %v, want [z_enabled]", args, got)
			}
			if page.Pagination.HasMoreBefore {
				t.Fatalf("phase1 skill.list %s HasMoreBefore = true, want false when only disabled skills precede cursor", args)
			}
			if page.Pagination.HasMoreAfter {
				t.Fatalf("phase1 skill.list %s HasMoreAfter = true, want false", args)
			}
		}

		beforeOnlyDisabled, err := fetchEnabledSkills(ctx, aiSvc, model.Page{Before: "z_enabled", Limit: 1})
		if err != nil {
			t.Fatalf("fetchEnabledSkills before=z_enabled (only disabled precede): %v", err)
		}
		if len(beforeOnlyDisabled) != 0 {
			t.Fatalf("fetchEnabledSkills before=z_enabled = %+v, want empty", beforeOnlyDisabled)
		}

		for _, s := range []model.Skill{
			{ID: base.SkillID("a_disabled"), Name: "A Disabled", Content: "skip head", Disabled: true},
			{ID: base.SkillID("b_enabled"), Name: "B Enabled", Content: "first enabled"},
			{ID: base.SkillID("zz_disabled"), Name: "ZZ Disabled", Content: "skip tail", Disabled: true},
		} {
			row := s
			if err := aiSvc.CreateSkill(ctx, &row); err != nil {
				t.Fatalf("create %s: %v", row.ID, err)
			}
		}

		page1 := callList(`{"limit":1}`)
		if got := itemIDs(page1); !slices.Equal(got, []string{"b_enabled"}) {
			t.Fatalf("phase2 limit=1 page1 items = %v, want [b_enabled]", got)
		}
		if page1.Pagination.HasMoreBefore {
			t.Fatalf("phase2 limit=1 page1 HasMoreBefore = true, want false when only a_disabled precedes b_enabled")
		}
		if !page1.Pagination.HasMoreAfter || page1.Pagination.AfterCursor == "" {
			t.Fatalf("phase2 limit=1 page1 must advertise HasMoreAfter across >50 disabled skills, got %+v", page1.Pagination)
		}

		page2 := callList(fmt.Sprintf(`{"limit":1,"cursor":%q}`, page1.Pagination.AfterCursor))
		if got := itemIDs(page2); !slices.Equal(got, []string{"z_enabled"}) {
			t.Fatalf("phase2 limit=1 page2 items = %v, want [z_enabled]", got)
		}
		if !page2.Pagination.HasMoreBefore {
			t.Fatalf("phase2 limit=1 page2 HasMoreBefore = false, want true (b_enabled precedes 65 disabled skills)")
		}
		if page2.Pagination.HasMoreAfter {
			t.Fatalf("phase2 limit=1 page2 HasMoreAfter = true, want false when only zz_disabled follows")
		}

		defaultPage := callList(`{"limit":0}`)
		if got := itemIDs(defaultPage); !slices.Equal(got, []string{"b_enabled", "z_enabled"}) {
			t.Fatalf("phase2 default page items = %v, want [b_enabled z_enabled]", got)
		}
		if defaultPage.Pagination.HasMoreBefore || defaultPage.Pagination.HasMoreAfter {
			t.Fatalf("phase2 default page pagination = %+v, want both HasMore flags false", defaultPage.Pagination)
		}

		beforeZ, err := fetchEnabledSkills(ctx, aiSvc, model.Page{Before: "z_enabled", Limit: 1})
		if err != nil {
			t.Fatalf("fetchEnabledSkills before=z_enabled: %v", err)
		}
		if len(beforeZ) != 1 || beforeZ[0].ID != "b_enabled" {
			t.Fatalf("fetchEnabledSkills before=z_enabled = %+v, want [b_enabled]", beforeZ)
		}

		beforeB, err := fetchEnabledSkills(ctx, aiSvc, model.Page{Before: "b_enabled", Limit: 1})
		if err != nil {
			t.Fatalf("fetchEnabledSkills before=b_enabled: %v", err)
		}
		if len(beforeB) != 0 {
			t.Fatalf("fetchEnabledSkills before=b_enabled = %+v, want empty when only a_disabled precedes", beforeB)
		}

		beforeEnd, err := fetchEnabledSkills(ctx, aiSvc, model.Page{Before: database.KeyPageEnd, Limit: 2})
		if err != nil {
			t.Fatalf("fetchEnabledSkills before=END: %v", err)
		}
		if len(beforeEnd) != 2 || beforeEnd[0].ID != "b_enabled" || beforeEnd[1].ID != "z_enabled" {
			t.Fatalf("fetchEnabledSkills before=END limit=2 = %+v, want [b_enabled z_enabled]", beforeEnd)
		}
	})
}
