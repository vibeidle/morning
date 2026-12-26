package morning

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/conf"
	"github.com/vibeidle/morning/internal/morning/db"
	morninghttp "github.com/vibeidle/morning/internal/morning/http"
	"github.com/vibeidle/morning/internal/morning/model"
	aiservice "github.com/vibeidle/morning/internal/morning/service/ai"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/internal/testutil/accounttest"
	"github.com/vibeidle/morning/pkg/confm"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/xlog"
)

// TestAIResourceHTTP exercises real login, resource APIs, persistence and a configured HTTP tool.
func TestAIResourceHTTP(t *testing.T) {
	t.Parallel()
	databasetest.RunConfig(t, func(t *testing.T, connection database.Config) {
		cfg := loadConfig(t)
		cfg.Database.Backend = string(connection.Backend)
		cfg.Database.SQLitePath = connection.SQLite.Path
		cfg.Database.PostgresDSN = connection.Postgres.DSN
		logs, err := xlog.Open(xlog.LogConfig{Level: "disabled"})
		if err != nil {
			t.Fatal(err)
		}
		defer logs.Close()
		app, err := New(t.Context(), *cfg, logs, auth.Verifiers{})
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := app.Close(); err != nil {
				t.Error(err)
			}
		}()
		server := httptest.NewServer(app.http.Handler())
		defer func() { server.Close() }()
		jar, err := cookiejar.New(nil)
		if err != nil {
			t.Fatal(err)
		}
		client := &http.Client{Jar: jar, Timeout: 10 * time.Second}
		var bearer string
		call := func(method, path, body string, want int) jsontext.Value {
			t.Helper()
			req, err := http.NewRequestWithContext(t.Context(), method, server.URL+path, strings.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Origin", server.URL)
			if bearer != "" {
				req.Header.Set("Authorization", "Bearer "+bearer)
			}
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			raw, err := io.ReadAll(resp.Body)
			if err != nil || resp.StatusCode != want {
				t.Fatalf("%s %s: status=%d want=%d body=%s err=%v", method, path, resp.StatusCode, want, raw, err)
			}
			var envelope struct {
				Code *string        `json:"code"`
				Data jsontext.Value `json:"data"`
			}
			if err := json.Unmarshal(raw, &envelope); err != nil || envelope.Code == nil || (want < 400) != (*envelope.Code == "ok") {
				t.Fatalf("invalid envelope: %s %v", raw, err)
			}
			return envelope.Data
		}
		decode := func(raw jsontext.Value, target any) {
			t.Helper()
			if err := json.Unmarshal(raw, target); err != nil {
				t.Fatal(err)
			}
		}
		call("GET", "/api/v1/models", "", 401)
		var login morninghttp.PrincipalResp
		decode(call("POST", "/api/v1/login", `{"key":"test-admin-key"}`, 200), &login)
		origin, err := url.Parse(server.URL)
		if err != nil {
			t.Fatal(err)
		}
		adminCookies := jar.Cookies(origin)
		var key morninghttp.APIKeyResp
		decode(call("POST", "/api/v1/apikeys", `{"name":"resource-client"}`, 201), &key)
		apiCall(t, server.URL, key.Key, "GET", "/api/v1/models", "", 403)
		var models morninghttp.ModelsResp
		decode(call("GET", "/api/v1/models", "", 200), &models)
		if len(models.Items) != 0 {
			t.Fatal("new instance has models")
		}
		provider := `{"id":"first","preset":"custom-responses","baseURL":"http://127.0.0.1:12345/v1","models":[{"modelID":"gpt-6-astra","contextWindow":32768,"inputModalities":[],"streaming":null,"parameters":[{"name":"text","value":{"format":{"type":"json_schema","name":"answer","schema":{"type":"integer","maximum":9007199254740993}}}}]}]}`
		call("POST", "/api/v1/modelproviders", provider, 200)
		call("POST", "/api/v1/modelproviders", provider, 409)
		call("POST", "/api/v1/modelproviders", strings.Replace(provider, `"first"`, `"second"`, 1), 200)
		call("PUT", "/api/v1/settings", `{"defaultModelID":"gpt-6-astra"}`, 200)
		raw := call("GET", "/api/v1/modelproviders/first", "", 200)
		var first morninghttp.ModelProviderResp
		decode(raw, &first)
		if bytes.Contains(raw, []byte(`"streaming"`)) || bytes.Contains(raw, []byte(`"thinking"`)) || bytes.Contains(raw, []byte(`"toolCalling"`)) || first.Weight != 1 || first.Models[0].InputModalities == nil || len(*first.Models[0].InputModalities) != 0 || !bytes.Contains(raw, []byte("9007199254740993")) {
			t.Fatal("provider capability or parameter precision lost", string(raw))
		}
		call("PUT", "/api/v1/modelproviders/first", `{"disabled":true}`, 200)
		decode(call("GET", "/api/v1/models", "", 200), &models)
		if len(models.Items) != 1 || len(models.Items[0].Providers) != 2 || !models.Items[0].Providers[0].Disabled || models.Items[0].Providers[1].Disabled {
			t.Fatal("aggregate or disabled state lost", models)
		}
		call("PUT", "/api/v1/modelproviders/first", `{"disabled":false}`, 200)
		call("DELETE", "/api/v1/modelproviders/second", "", 200)
		call("DELETE", "/api/v1/modelproviders/first", "", 200)
		var clearedSettings morninghttp.BusinessSettingsResp
		decode(call("GET", "/api/v1/settings", "", 200), &clearedSettings)
		if clearedSettings.DefaultModelID != "" {
			t.Fatalf("deleting last default candidate did not clear defaultModelID: %+v", clearedSettings)
		}
		call("POST", "/api/v1/modelproviders", provider, 200)
		call("POST", "/api/v1/modelproviders", `{"id":"bad","preset":"unknown","baseURL":"http://localhost","models":[]}`, 400)
		call("PUT", "/api/v1/settings", `{"defaultModelID":null}`, 400)
		var business morninghttp.BusinessSettingsResp
		rawBusiness := call("GET", "/api/v1/settings", "", 200)
		if bytes.Contains(rawBusiness, []byte("summaryLanguage")) {
			t.Fatalf("GET /api/v1/settings leaked removed summaryLanguage: %s", rawBusiness)
		}
		decode(rawBusiness, &business)
		if business.DefaultModelID != "gpt-6-astra" {
			t.Fatalf("settings=%+v", business)
		}
		for _, body := range []string{`{"summaryLanguage":"x"}`, `{"summaryLanguage":"English"}`, `{"defaultModelID":"gpt-6-astra"} {}`, `{"defaultModelID":"gpt-6-astra"}x`} {
			call("PUT", "/api/v1/settings", body, 400)
		}
		decode(call("PUT", "/api/v1/settings", `{}`, 200), &business)
		if business.DefaultModelID != "gpt-6-astra" {
			t.Fatalf("omitted update changed defaultModelID=%q", business.DefaultModelID)
		}

		call("PUT", "/api/v1/modelproviders/first", `{"models":null}`, 400)
		call("PUT", "/api/v1/modelproviders/first", `{"unknown":true}`, 400)

		var skill morninghttp.SkillResp
		decode(call("POST", "/api/v1/skills", `{"id":"reply_style","name":"回复风格","description":"initial","content":"先确认对方意图，再简短回应。"}`, 200), &skill)
		if skill.ID != "reply_style" || skill.CreatedAt.IsZero() || skill.Source != model.SkillSourceUser || skill.Disabled || skill.Overridden {
			t.Fatal("skill identity, metadata or timestamp missing", skill)
		}
		_, offset := skill.CreatedAt.Zone()
		_, localOffset := skill.CreatedAt.Local().Zone()
		if offset != localOffset {
			t.Fatal("API timestamp is not in service TZ")
		}
		decode(call("PUT", "/api/v1/skills/reply_style", `{"description":""}`, 200), &skill)
		if skill.Description != "" || skill.Content != "先确认对方意图，再简短回应。" || skill.Name != "回复风格" || skill.Source != model.SkillSourceUser || skill.Disabled {
			t.Fatal("partial update lost fields", skill)
		}
		decode(call("PUT", "/api/v1/skills/reply_style", `{"disabled":true}`, 200), &skill)
		if !skill.Disabled || skill.Source != model.SkillSourceUser || skill.Overridden {
			t.Fatal("disable update failed", skill)
		}
		decode(call("PUT", "/api/v1/skills/reply_style", `{"disabled":false}`, 200), &skill)
		if skill.Disabled {
			t.Fatal("re-enable update failed", skill)
		}
		call("POST", "/api/v1/skills", `{"id":"duplicate","name":"回复风格","content":"another"}`, 200)
		call("DELETE", "/api/v1/skills/duplicate", "", 200)
		call("POST", "/api/v1/skills", `{"id":"reply_style","name":"Other","content":"another"}`, 409)
		call("POST", "/api/v1/skills", `{"id":"analyze-summary","name":"Clash","content":"another"}`, 409)
		call("POST", "/api/v1/skills", `{"id":"Bad ID","name":"bad","content":"another"}`, 400)
		call("PUT", "/api/v1/skills/reply_style", `{"name":" "}`, 400)
		for _, body := range []string{`null`, `[]`, `{"content":null}`, `{"disabled":null}`, `{"content":"x","unknown":true}`, `{} {}`, `{}junk`, `{}` + strings.Repeat(" ", 1<<20)} {
			call("PUT", "/api/v1/skills/reply_style", body, 400)
		}
		call("DELETE", "/api/v1/skills/analyze-summary", "", 400)
		call("POST", "/api/v1/skills/reply_style/reset", "", 400)
		call("POST", "/api/v1/skills/no_such_skill/reset", "", 404)

		rawBuiltinSkill := call("GET", "/api/v1/skills/analyze-summary", "", 200)
		if bytes.Contains(rawBuiltinSkill, []byte(`"createdAt"`)) || bytes.Contains(rawBuiltinSkill, []byte(`"updatedAt"`)) {
			t.Fatalf("unmodified builtin skill should omit timestamps, got %s", rawBuiltinSkill)
		}
		var builtinSkill morninghttp.SkillResp
		decode(rawBuiltinSkill, &builtinSkill)
		if builtinSkill.Source != model.SkillSourceBuiltin || builtinSkill.Disabled || builtinSkill.Overridden {
			t.Fatalf("unmodified builtin skill metadata mismatch: %+v", builtinSkill)
		}
		decode(call("PUT", "/api/v1/skills/analyze-summary", `{"content":"Custom override","disabled":true}`, 200), &builtinSkill)
		if builtinSkill.Source != model.SkillSourceBuiltin || !builtinSkill.Overridden || !builtinSkill.Disabled || builtinSkill.UpdatedAt.IsZero() {
			t.Fatalf("overridden builtin skill mismatch: %+v", builtinSkill)
		}
		decode(call("POST", "/api/v1/skills/analyze-summary/reset", "", 200), &builtinSkill)
		if builtinSkill.Source != model.SkillSourceBuiltin || builtinSkill.Overridden || !builtinSkill.Disabled {
			t.Fatalf("reset builtin skill should clear overridden while keeping disabled: %+v", builtinSkill)
		}
		rawReenabled := call("PUT", "/api/v1/skills/analyze-summary", `{"disabled":false}`, 200)
		if bytes.Contains(rawReenabled, []byte(`"createdAt"`)) || bytes.Contains(rawReenabled, []byte(`"updatedAt"`)) {
			t.Fatalf("re-enabling unmodified builtin skill should omit timestamps, got %s", rawReenabled)
		}
		var reenabledBuiltin morninghttp.SkillResp
		decode(rawReenabled, &reenabledBuiltin)
		if reenabledBuiltin.Overridden || reenabledBuiltin.Disabled || !reenabledBuiltin.UpdatedAt.IsZero() {
			t.Fatalf("re-enabling unmodified builtin skill should clear overlay: %+v", reenabledBuiltin)
		}

		call("POST", "/api/v1/skills", `{"id":"z_style","name":"第二种风格","content":"倾听。"}`, 200)
		var skills morninghttp.SkillsResp
		decode(call("GET", "/api/v1/skills?limit=1", "", 200), &skills)
		if len(skills.Items) != 1 || skills.Items[0].ID != "analyze-summary" || skills.Items[0].Source != model.SkillSourceBuiltin {
			t.Fatal("incorrect first page", skills)
		}
		decode(call("GET", "/api/v1/skills?after="+*skills.Pagination.AfterCursor+"&limit=1", "", 200), &skills)
		if len(skills.Items) != 1 || skills.Items[0].ID != "morning-view" || skills.Items[0].Source != model.SkillSourceBuiltin {
			t.Fatal("incorrect second page", skills)
		}
		decode(call("GET", "/api/v1/skills?after="+*skills.Pagination.AfterCursor+"&limit=1", "", 200), &skills)
		if len(skills.Items) != 1 || skills.Items[0].ID != "reply_style" || skills.Items[0].Source != model.SkillSourceUser {
			t.Fatal("incorrect third page", skills)
		}
		decode(call("GET", "/api/v1/skills?after="+*skills.Pagination.AfterCursor+"&limit=1", "", 200), &skills)
		if len(skills.Items) != 1 || skills.Items[0].ID != "z_style" || skills.Items[0].Source != model.SkillSourceUser {
			t.Fatal("incorrect fourth page", skills)
		}
		call("GET", "/api/v1/skills?limit=501", "", 400)

		var templates morninghttp.ToolTemplatesResp
		decode(call("GET", "/api/v1/tooltemplates", "", 200), &templates)
		if len(templates.Items) != 1 || templates.Items[0].ID != "httptool" || len(templates.Items[0].ConfigSchema) == 0 {
			t.Fatal("template directory incorrect", templates)
		}
		var builtin morninghttp.ToolResp
		decode(call("GET", "/api/v1/tools/automation.list", "", 200), &builtin)
		if !builtin.Builtin || builtin.Template != "" || len(builtin.InputSchema) == 0 || string(builtin.Config) != "{}" {
			t.Fatal("builtin tool not directly available", builtin)
		}
		call("PUT", "/api/v1/tools/automation.list", `{"description":"changed"}`, 400)
		call("GET", "/api/v1/tools/current_time", "", 404)
		external := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body struct {
				Text string `json:"text"`
			}
			if err := json.UnmarshalRead(r.Body, &body); err != nil || r.Method != "POST" || body.Text != "hello" {
				t.Error("invalid configured tool request", err)
				w.WriteHeader(400)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Path == "/old" {
				io.WriteString(w, `{"destination":"old"}`)
			} else {
				io.WriteString(w, `{"destination":"new"}`)
			}
		}))
		defer external.Close()
		config := `{"url":"` + external.URL + `/old","method":"POST","inputSchema":{"type":"object","properties":{"text":{"type":"string"}},"required":["text"],"additionalProperties":false},"readOnly":false}`
		createTool := `{"id":"notify_ops","template":"httptool","name":"通知值班","description":"initial","config":` + config + `}`
		call("POST", "/api/v1/tools", createTool, 200)
		call("POST", "/api/v1/tools", strings.Replace(createTool, `"notify_ops"`, `"automation.list"`, 1), 400)
		call("POST", "/api/v1/tools", strings.Replace(strings.Replace(createTool, `"notify_ops"`, `"reserved_name"`, 1), "通知值班", "Current time", 1), 200)
		call("POST", "/api/v1/tools", strings.Replace(createTool, `"notify_ops"`, `"same_title"`, 1), 200)
		call("DELETE", "/api/v1/tools/reserved_name", "", 200)
		call("DELETE", "/api/v1/tools/same_title", "", 200)
		call("POST", "/api/v1/tools", `{"id":"invalid","template":"httptool","name":"invalid","config":{}}`, 400)
		call("POST", "/api/v1/tools", `{"id":"copy","template":"automation.list","name":"copy","config":{}}`, 400)
		seenTools := map[string]bool{}
		direct := []string{}
		domains := map[string]int{}
		nameStyle := regexp.MustCompile(`^(Aggregate|Apply|Approve|Ask|Call|Cancel|Change|Check|Configure|Create|Delete|Describe|Draft|Enable|Estimate|Execute|Find|Insert|Inspect|Install|List|Maintain|Manage|Move|Preview|Query|Read|Resolve|Save|Schedule|Search|Send|Start|Update)(?:, [a-z]+)*(?: or [a-z]+)?(?: (?:[a-z][a-z-]*|API|MCP|Assistant|Chat|Automation|Automations|Run|Skill|Skills))+$`)
		allowedDomains := append(slices.Clone(model.BuiltinDomains), "discovery", "assistant")
		after := ""
		for {
			var page morninghttp.ToolsResp
			decode(call("GET", "/api/v1/tools?limit=7&after="+after, "", 200), &page)
			if len(page.Items) == 0 {
				break
			}
			for _, v := range page.Items {
				if seenTools[v.ID] || v.ID == "httptool" {
					t.Fatal("invalid merged tool pagination", v.ID)
				}
				seenTools[v.ID] = true
				if v.ChatDirect {
					direct = append(direct, v.ID)
				}
				if v.Builtin {
					if prefix, _, dotted := strings.Cut(v.ID, "."); dotted && v.Domain != prefix || !dotted && !slices.Contains(model.DirectTools, v.ID) || !slices.Contains(allowedDomains, v.Domain) {
						t.Fatalf("tool %s has missing/unknown domain %q", v.ID, v.Domain)
					}
					if v.Name == v.ID || !nameStyle.MatchString(v.Name) {
						t.Fatalf("tool %s has inconsistent display name %q", v.ID, v.Name)
					}
					domains[v.Domain]++
				} else if v.Domain != "" {
					t.Fatalf("configured tool has a built-in domain: %+v", v)
				}
			}
			if !page.Pagination.HasMoreAfter {
				break
			}
			after = *page.Pagination.AfterCursor
		}
		t.Logf("Built-in domains: %v", domains)
		if slices.Sort(direct); !slices.Equal(direct, []string{"ask_user", "call", "execute", "search"}) {
			t.Fatalf("Chat direct tools = %v", direct)
		}
		if !seenTools["automation.list"] || !seenTools["doc.edit"] || !seenTools["notify_ops"] || seenTools["current_time"] {
			t.Fatal("merged directory omitted tools", seenTools)
		}
		var unnamed morninghttp.ToolResp
		decode(call("POST", "/api/v1/tools", `{"id":"unnamed","template":"httptool","description":"Optional name","config":`+config+`}`, 200), &unnamed)
		if unnamed.Name != "unnamed" || unnamed.Builtin || unnamed.Template != "httptool" {
			t.Fatal("simple tool creation failed", unnamed)
		}
		call("DELETE", "/api/v1/tools/unnamed", "", 200)

		registry, err := tool.NewRegistry(tool.Builtins(&tool.HTTP{}))
		if err != nil {
			t.Fatal(err)
		}
		resources := aiservice.New(db.New(app.database), app.settings, registry, llm.New(nil, nil))
		if err := registry.Register(morningtool.SystemEntries(applicationPrincipals(t, db.New(app.database)), morningtool.SystemServices{Settings: app.settings, Defaults: resources, Instance: app.channels})...); err != nil {
			t.Fatal(err)
		}
		toolContext := morningtool.WithAccess(t.Context(), morningtool.Access{Subject: login.APIKeyID, Management: true})
		resolved, err := resources.ResolveTool(toolContext, "system.set")
		if err != nil {
			t.Fatal(err)
		}
		for _, bad := range []string{`{"op":"defaults"}`, `{"op":"defaults","summaryLanguage":" 中文 "}`} {
			if _, err := registry.Execute(toolContext, resolved, jsontext.Value(bad), true, false); err == nil {
				t.Fatalf("system.set unexpectedly accepted %s", bad)
			}
		}
		rawTool, err := registry.Execute(toolContext, resolved, jsontext.Value(`{"op":"defaults","defaultModelID":"gpt-6-astra"}`), true, false)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(rawTool, "summaryLanguage") {
			t.Fatalf("system.set output leaked removed summaryLanguage: %s", rawTool)
		}
		decode([]byte(rawTool), &business)
		if business.DefaultModelID != "gpt-6-astra" {
			t.Fatalf("tool settings=%+v", business)
		}

		frozen, err := resources.ResolveTool(t.Context(), "notify_ops")
		if err != nil {
			t.Fatal(err)
		}
		call("PUT", "/api/v1/tools/notify_ops", `{"config":`+strings.Replace(config, "/old", "/new", 1)+`}`, 200)
		var instance morninghttp.ToolResp
		decode(call("PUT", "/api/v1/tools/notify_ops", `{"description":""}`, 200), &instance)
		if instance.Name != "通知值班" || instance.Description != "" || !bytes.Contains(instance.Config, []byte("/new")) {
			t.Fatal("tool update replaced unrelated fields", instance)
		}
		current, err := resources.ResolveTool(t.Context(), "notify_ops")
		if err != nil {
			t.Fatal(err)
		}
		for _, test := range []struct {
			value tool.ResolvedTool
			want  string
		}{{frozen, "old"}, {current, "new"}} {
			output, err := registry.Execute(t.Context(), test.value, jsontext.Value(`{"text":"hello"}`), false, false)
			if err != nil || output != `{"destination":"`+test.want+`"}` {
				t.Fatal("frozen tool execution changed", output, err)
			}
		}
		if _, err := registry.Execute(t.Context(), current, jsontext.Value(`{"text":"hello"}`), false, true); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatal("write tool executed in read-only analysis", err)
		}
		if _, err := registry.Execute(t.Context(), current, jsontext.Value(`{}`), false, false); err == nil {
			t.Fatal("invalid arguments executed")
		}
		if _, err := resources.ResolveTool(t.Context(), "httptool"); err == nil {
			t.Fatal("template is executable without configuration")
		}

		bearer = key.Key
		call("GET", "/api/v1/skills/reply_style", "", 403)
		call("GET", "/api/v1/tooltemplates", "", 403)
		call("GET", "/api/v1/model-catalog", "", 403)
		call("GET", "/api/v1/models", "", 403)
		call("GET", "/api/v1/tools", "", 403)
		call("PUT", "/api/v1/skills/reply_style", `{"content":"overwrite"}`, 403)
		bearer = ""
		jar.SetCookies(origin, adminCookies)

		server.Close()
		if err := app.Close(); err != nil {
			t.Fatal(err)
		}
		app, err = New(t.Context(), *cfg, logs, auth.Verifiers{})
		if err != nil {
			t.Fatal(err)
		}
		server = httptest.NewServer(app.http.Handler())
		var settings morninghttp.BusinessSettingsResp
		decode(call("GET", "/api/v1/settings", "", 200), &settings)
		decode(call("GET", "/api/v1/modelproviders/first", "", 200), &first)
		if settings.DefaultModelID != "gpt-6-astra" || first.Disabled || len(first.Models) != 1 {
			t.Fatal("provider/default did not survive restart", first, settings)
		}
		decode(call("GET", "/api/v1/skills/reply_style", "", 200), &skill)
		if skill.Content != "先确认对方意图，再简短回应。" {
			t.Fatal("denied API key update changed persisted content")
		}
		decode(call("GET", "/api/v1/tools/notify_ops", "", 200), &instance)
		if !bytes.Contains(instance.Config, []byte("/new")) {
			t.Fatal("tool config did not survive restart")
		}

		call("DELETE", "/api/v1/tools/automation.list", "", 400)
		call("DELETE", "/api/v1/tools/notify_ops", "", 200)
		call("DELETE", "/api/v1/skills/reply_style", "", 200)
		call("GET", "/api/v1/tools/notify_ops", "", 404)
		call("GET", "/api/v1/skills/reply_style", "", 404)
		for _, row := range []any{&model.Tool{}, &model.Skill{}} {
			var count int64
			if err := app.database.Read().Unscoped().Model(row).Where("id IN ?", []string{"notify_ops", "reply_style"}).Count(&count).Error; err != nil || count != 0 {
				t.Fatal("resource not physically deleted", count, err)
			}
		}
		call("PUT", "/api/v1/settings", `{"defaultModelID":""}`, 200)
		call("DELETE", "/api/v1/modelproviders/first", "", 200)
		decode(call("GET", "/api/v1/models", "", 200), &models)
		if len(models.Items) != 0 {
			t.Fatal("models remain after removing providers")
		}

	})
}

// TestModelProvidersFromEnvironment uses real configuration loading and startup import: each startup overwrites connection fields by id, preserves UI edits, and checks storage and responses independently.
func TestModelProvidersFromEnvironment(t *testing.T) {
	databasetest.Serial("changes process environment: MORNING_MODEL_PROVIDERS")
	databasetest.RunConfig(t, func(t *testing.T, connection database.Config) {
		t.Setenv("MORNING_MODEL_PROVIDERS", `[{"id":"ark","preset":"volcengine","apiKey":"ark-first-key-0000000","models":["doubao-seed-1-6"]}]`)
		t.Setenv("MORNING_HOME", t.TempDir())
		cfg, err := confm.Load[conf.Config]()
		if err != nil {
			t.Fatal(err)
		}
		accounttest.Configure(t, cfg)
		cfg.Database.Backend = string(connection.Backend)
		cfg.Database.SQLitePath = connection.SQLite.Path
		cfg.Database.PostgresDSN = connection.Postgres.DSN
		if len(cfg.ModelProviders) != 1 || cfg.ModelProviders[0].Preset != "volcengine" {
			t.Fatal("environment JSON not loaded", cfg.ModelProviders)
		}
		start := func() *Service {
			logs, err := xlog.Open(xlog.LogConfig{Level: "disabled"})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { logs.Close() })
			app, err := New(t.Context(), *cfg, logs, auth.Verifiers{})
			if err != nil {
				t.Fatal(err)
			}
			return app
		}
		stored := func(app *Service) model.ModelProvider {
			row, err := db.New(app.database).ModelProvider(t.Context(), "ark")
			if err != nil {
				t.Fatal(err)
			}
			return row
		}
		app := start()
		row := stored(app)
		if row.Source != "env" || row.BaseURL != "https://ark.cn-beijing.volces.com/api/v3" || row.APIKey != "ark-first-key-0000000" || !strings.Contains(string(row.Models.Bytes()), "doubao-seed-1-6") {
			t.Fatal("environment provider not imported", row)
		}
		if err := app.database.Write().Model(&model.ModelProvider{}).Where("id = ?", "ark").Update("weight", 7).Error; err != nil {
			t.Fatal(err)
		}
		if err := app.Close(); err != nil {
			t.Fatal(err)
		}
		cfg.ModelProviders[0].APIKey = "ark-rotated-key-111111"
		app = start()
		defer app.Close()
		row = stored(app)
		if row.APIKey != "ark-rotated-key-111111" || row.Weight != 7 {
			t.Fatal("restart did not rotate the key or lost page edits", row.APIKey, row.Weight)
		}
		var count int64
		if err := app.database.Read().Model(&model.ModelProvider{}).Count(&count).Error; err != nil || count != 1 {
			t.Fatal("re-import duplicated provider", count, err)
		}
		resp, err := modelProviderJSON(app, "ark")
		if err != nil || strings.Contains(resp, "rotated-key") || !strings.Contains(resp, `"apiKey":"ark-**************1111"`) || !strings.Contains(resp, `"source":"env"`) {
			t.Fatal("provider response leaked or lost the key mask", resp, err)
		}
	})
}

// modelProviderJSON reads a provider's HTTP response body using an API key.
func modelProviderJSON(app *Service, id string) (string, error) {
	server := httptest.NewServer(app.http.Handler())
	defer server.Close()
	login, err := http.Post(server.URL+"/api/v1/login", "application/json", strings.NewReader(`{"key":"test-admin-key"}`))
	if err != nil {
		return "", err
	}
	defer login.Body.Close()
	req, err := http.NewRequest("GET", server.URL+"/api/v1/modelproviders/"+id, nil)
	if err != nil {
		return "", err
	}
	for _, c := range login.Cookies() {
		req.AddCookie(c)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	return string(raw), err
}

func TestSkillOverlayAndSourcesHTTP(t *testing.T) {
	t.Parallel()
	databasetest.RunConfig(t, func(t *testing.T, connection database.Config) {
		cfg := loadConfig(t)
		cfg.Database.Backend = string(connection.Backend)
		cfg.Database.SQLitePath = connection.SQLite.Path
		cfg.Database.PostgresDSN = connection.Postgres.DSN
		logs, err := xlog.Open(xlog.LogConfig{Level: "disabled"})
		if err != nil {
			t.Fatal(err)
		}
		defer logs.Close()
		app, err := New(t.Context(), *cfg, logs, auth.Verifiers{})
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := app.Close(); err != nil {
				t.Error(err)
			}
		}()
		server := httptest.NewServer(app.http.Handler())
		defer server.Close()
		jar, err := cookiejar.New(nil)
		if err != nil {
			t.Fatal(err)
		}
		client := &http.Client{Jar: jar, Timeout: 10 * time.Second}
		call := func(method, path, body string, want int) jsontext.Value {
			t.Helper()
			req, err := http.NewRequestWithContext(t.Context(), method, server.URL+path, strings.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Origin", server.URL)
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			raw, err := io.ReadAll(resp.Body)
			if err != nil || resp.StatusCode != want {
				t.Fatalf("%s %s: status=%d want=%d body=%s err=%v", method, path, resp.StatusCode, want, raw, err)
			}
			var envelope struct {
				Code *string        `json:"code"`
				Data jsontext.Value `json:"data"`
			}
			if err := json.Unmarshal(raw, &envelope); err != nil || envelope.Code == nil || (want < 400) != (*envelope.Code == "ok") {
				t.Fatalf("invalid envelope: %s %v", raw, err)
			}
			return envelope.Data
		}
		decode := func(raw jsontext.Value, target any) {
			t.Helper()
			if err := json.Unmarshal(raw, target); err != nil {
				t.Fatal(err)
			}
		}

		call("POST", "/api/v1/login", `{"key":"test-admin-key"}`, 200)

		rawBuiltin := call("GET", "/api/v1/skills/analyze-summary", "", 200)
		if bytes.Contains(rawBuiltin, []byte(`"createdAt"`)) || bytes.Contains(rawBuiltin, []byte(`"updatedAt"`)) {
			t.Fatalf("unmodified builtin should omit timestamps: %s", rawBuiltin)
		}
		var builtin morninghttp.SkillResp
		decode(rawBuiltin, &builtin)
		if builtin.Source != model.SkillSourceBuiltin || builtin.Disabled || builtin.Overridden {
			t.Fatalf("unexpected builtin metadata: %+v", builtin)
		}

		call("POST", "/api/v1/skills", `{"id":"analyze-summary","name":"Dup","content":"x"}`, 409)
		call("DELETE", "/api/v1/skills/analyze-summary", "", 400)

		var created morninghttp.SkillResp
		decode(call("POST", "/api/v1/skills", `{"id":"reply_style","name":"Reply Style","description":"short","content":"Be brief."}`, 200), &created)
		if created.Source != model.SkillSourceUser || created.Disabled || created.Overridden || created.CreatedAt.IsZero() {
			t.Fatalf("unexpected user skill: %+v", created)
		}
		call("POST", "/api/v1/skills", `{"id":"reply_style","name":"Bad","content":"x","source":"agent"}`, 400)
		call("PUT", "/api/v1/skills/reply_style", `{"disabled":null}`, 400)
		call("POST", "/api/v1/skills/reply_style/reset", "", 400)
		call("POST", "/api/v1/skills/no_such_skill/reset", "", 404)

		var disabledUser morninghttp.SkillResp
		decode(call("PUT", "/api/v1/skills/reply_style", `{"disabled":true}`, 200), &disabledUser)
		if !disabledUser.Disabled || disabledUser.Source != model.SkillSourceUser {
			t.Fatalf("expected disabled user skill: %+v", disabledUser)
		}

		var overridden morninghttp.SkillResp
		decode(call("PUT", "/api/v1/skills/analyze-summary", `{"content":"Custom override","disabled":true}`, 200), &overridden)
		if overridden.Source != model.SkillSourceBuiltin || !overridden.Overridden || !overridden.Disabled || overridden.UpdatedAt.IsZero() {
			t.Fatalf("unexpected overridden builtin: %+v", overridden)
		}

		var resetSkill morninghttp.SkillResp
		decode(call("POST", "/api/v1/skills/analyze-summary/reset", "", 200), &resetSkill)
		if resetSkill.Source != model.SkillSourceBuiltin || resetSkill.Overridden || !resetSkill.Disabled || resetSkill.Content != builtin.Content {
			t.Fatalf("reset should restore default while preserving disabled: %+v", resetSkill)
		}

		rawReenabled := call("PUT", "/api/v1/skills/analyze-summary", `{"disabled":false}`, 200)
		if bytes.Contains(rawReenabled, []byte(`"createdAt"`)) || bytes.Contains(rawReenabled, []byte(`"updatedAt"`)) {
			t.Fatalf("re-enabled unmodified builtin should prune overlay and omit timestamps: %s", rawReenabled)
		}

		call("POST", "/api/v1/skills", `{"id":"z_style","name":"Z Style","content":"Listen."}`, 200)
		var page morninghttp.SkillsResp
		decode(call("GET", "/api/v1/skills?limit=1", "", 200), &page)
		if len(page.Items) != 1 || page.Items[0].ID != "analyze-summary" || !page.Pagination.HasMoreAfter {
			t.Fatalf("page 1 mismatch: %+v", page)
		}
		decode(call("GET", "/api/v1/skills?after="+*page.Pagination.AfterCursor+"&limit=1", "", 200), &page)
		if len(page.Items) != 1 || page.Items[0].ID != "morning-view" || page.Items[0].Source != model.SkillSourceBuiltin || !page.Pagination.HasMoreAfter {
			t.Fatalf("page 2 mismatch: %+v", page)
		}
		decode(call("GET", "/api/v1/skills?after="+*page.Pagination.AfterCursor+"&limit=1", "", 200), &page)
		if len(page.Items) != 1 || page.Items[0].ID != "reply_style" || !page.Items[0].Disabled || !page.Pagination.HasMoreAfter {
			t.Fatalf("page 3 mismatch: %+v", page)
		}
		decode(call("GET", "/api/v1/skills?after="+*page.Pagination.AfterCursor+"&limit=1", "", 200), &page)
		if len(page.Items) != 1 || page.Items[0].ID != "z_style" || page.Pagination.HasMoreAfter {
			t.Fatalf("page 4 mismatch: %+v", page)
		}
		var endPage morninghttp.SkillsResp
		decode(call("GET", "/api/v1/skills?before=END&limit=2", "", 200), &endPage)
		if len(endPage.Items) != 2 || endPage.Items[0].ID != "reply_style" || endPage.Items[1].ID != "z_style" {
			t.Fatalf("before=END mismatch: %+v", endPage)
		}
	})
}

func TestExternalSkillsHTTPContract(t *testing.T) {
	t.Parallel()
	databasetest.RunConfig(t, func(t *testing.T, connection database.Config) {
		cfg := loadConfig(t)
		cfg.Database.Backend = string(connection.Backend)
		cfg.Database.SQLitePath = connection.SQLite.Path
		cfg.Database.PostgresDSN = connection.Postgres.DSN
		logs, err := xlog.Open(xlog.LogConfig{Level: "disabled"})
		if err != nil {
			t.Fatal(err)
		}
		defer logs.Close()
		app, err := New(t.Context(), *cfg, logs, auth.Verifiers{})
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := app.Close(); err != nil {
				t.Error(err)
			}
		}()
		server := httptest.NewServer(app.http.Handler())
		defer server.Close()
		jar, err := cookiejar.New(nil)
		if err != nil {
			t.Fatal(err)
		}
		client := &http.Client{Jar: jar, Timeout: 10 * time.Second}
		call := func(method, path, body string, want int) jsontext.Value {
			t.Helper()
			req, err := http.NewRequestWithContext(t.Context(), method, server.URL+path, strings.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Origin", server.URL)
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			raw, err := io.ReadAll(resp.Body)
			if err != nil || resp.StatusCode != want {
				t.Fatalf("%s %s: status=%d want=%d body=%s err=%v", method, path, resp.StatusCode, want, raw, err)
			}
			var envelope struct {
				Code *string        `json:"code"`
				Data jsontext.Value `json:"data"`
			}
			if err := json.Unmarshal(raw, &envelope); err != nil || envelope.Code == nil || (want < 400) != (*envelope.Code == "ok") {
				t.Fatalf("invalid envelope: %s %v", raw, err)
			}
			return envelope.Data
		}
		decode := func(raw jsontext.Value, target any) {
			t.Helper()
			if err := json.Unmarshal(raw, target); err != nil {
				t.Fatal(err)
			}
		}

		call("POST", "/api/v1/login", `{"key":"test-admin-key"}`, 200)

		adminCtx := morningtool.WithAccess(t.Context(), morningtool.Access{Subject: auth.LocalAdmin, Management: true})
		if _, err := app.plugins.Install(adminCtx, model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "acme",
				Version:     "1.0.0",
				Description: "Acme skills plugin",
				Skills: []model.PluginSkill{
					{ID: "triage", Name: "Acme Triage", Description: "Plugin triage guide", File: "skills/triage.md"},
				},
			},
			Files: map[string][]byte{
				"skills/triage.md": []byte("# Acme Triage\nPrioritize VIP messages."),
			},
		}, ""); err != nil {
			t.Fatalf("install skills-only plugin: %v", err)
		}

		store := db.New(app.database)
		chRow, err := store.SaveInfo(t.Context(), model.Channel{
			ChannelType: "discord",
			AccountID:   "acct-1",
			DisplayName: "Discord Main",
		})
		if err != nil {
			t.Fatalf("seed channel: %v", err)
		}
		if err := store.SetChannelSkillsSnapshot(t.Context(), chRow.ID, []model.ChannelSkillSnapshot{
			{ID: "reply", Name: "Discord Reply", Description: "Tone guide", Content: "# Reply\nBe polite.", SHA256: strings.Repeat("a", 64)},
		}); err != nil {
			t.Fatalf("seed channel skills snapshot: %v", err)
		}
		chSkillID := "channel." + string(chRow.ID) + ".reply"

		var listed morninghttp.SkillsResp
		decode(call("GET", "/api/v1/skills?limit=50", "", 200), &listed)
		byID := map[string]morninghttp.SkillResp{}
		for _, item := range listed.Items {
			byID[item.ID] = item
		}
		pSkill, ok := byID["acme.triage"]
		if !ok || pSkill.Source != model.SkillSourcePlugin || pSkill.Origin != "acme" || pSkill.OriginID != "acme" || !pSkill.ReadOnly || pSkill.Offline {
			t.Fatalf("plugin skill in HTTP list mismatch: %+v", pSkill)
		}
		cSkill, ok := byID[chSkillID]
		if !ok || cSkill.Source != model.SkillSourceChannel || cSkill.Origin != "Discord Main" || cSkill.OriginID != string(chRow.ID) || !cSkill.ReadOnly || !cSkill.Offline {
			t.Fatalf("channel skill in HTTP list mismatch: %+v", cSkill)
		}

		var detail morninghttp.SkillResp
		decode(call("GET", "/api/v1/skills/acme.triage", "", 200), &detail)
		if detail.Content != "# Acme Triage\nPrioritize VIP messages." || !detail.ReadOnly {
			t.Fatalf("GET external skill detail mismatch: %+v", detail)
		}

		call("POST", "/api/v1/skills", `{"id":"acme.bad","name":"Bad","content":"x"}`, 400)
		call("PUT", "/api/v1/skills/acme.triage", `{"content":"edited"}`, 400)
		call("DELETE", "/api/v1/skills/acme.triage", "", 400)
		call("POST", "/api/v1/skills/acme.triage/reset", "", 400)

		var toggled morninghttp.SkillResp
		decode(call("PUT", "/api/v1/skills/acme.triage", `{"disabled":true}`, 200), &toggled)
		if !toggled.Disabled || !toggled.ReadOnly || toggled.Origin != "acme" {
			t.Fatalf("PUT disable external skill mismatch: %+v", toggled)
		}
		decode(call("PUT", "/api/v1/skills/acme.triage", `{"disabled":false}`, 200), &toggled)
		if toggled.Disabled {
			t.Fatalf("PUT re-enable external skill mismatch: %+v", toggled)
		}

		call("POST", "/api/v1/automations", `{"name":"Reject skillIDs","trigger":"manual","action":{"kind":"agent","prompt":"Run","skillIDs":["acme.triage"]}}`, 400)

		var createdAuto struct {
			Action struct {
				Prompt string `json:"prompt"`
			} `json:"action"`
		}
		decode(call("POST", "/api/v1/automations", `{"name":"Inline skill test","trigger":"manual","action":{"kind":"agent","prompt":"Use /acme.triage and /`+chSkillID+`"}}`, 200), &createdAuto)
		if !strings.Contains(createdAuto.Action.Prompt, "/acme.triage") || !strings.Contains(createdAuto.Action.Prompt, "/"+chSkillID) {
			t.Fatalf("POST /api/v1/automations prompt = %q, want inline canonical skill IDs", createdAuto.Action.Prompt)
		}
	})
}

func TestExternalSkillsPluginFunctionUsesCanonicalInlineSkill(t *testing.T) {
	t.Parallel()
	databasetest.RunConfig(t, func(t *testing.T, connection database.Config) {
		cfg := loadConfig(t)
		cfg.Database.Backend = string(connection.Backend)
		cfg.Database.SQLitePath = connection.SQLite.Path
		cfg.Database.PostgresDSN = connection.Postgres.DSN
		logs, err := xlog.Open(xlog.LogConfig{Level: "disabled"})
		if err != nil {
			t.Fatal(err)
		}
		defer logs.Close()
		app, err := New(t.Context(), *cfg, logs, auth.Verifiers{})
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := app.Close(); err != nil {
				t.Error(err)
			}
		}()
		server := httptest.NewServer(app.http.Handler())
		defer server.Close()
		jar, err := cookiejar.New(nil)
		if err != nil {
			t.Fatal(err)
		}
		client := &http.Client{Jar: jar, Timeout: 10 * time.Second}
		call := func(method, path, body string, want int) jsontext.Value {
			t.Helper()
			req, err := http.NewRequestWithContext(t.Context(), method, server.URL+path, strings.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Origin", server.URL)
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			raw, err := io.ReadAll(resp.Body)
			if err != nil || resp.StatusCode != want {
				t.Fatalf("%s %s: status=%d want=%d body=%s err=%v", method, path, resp.StatusCode, want, raw, err)
			}
			var envelope struct {
				Code *string        `json:"code"`
				Data jsontext.Value `json:"data"`
			}
			if err := json.Unmarshal(raw, &envelope); err != nil || envelope.Code == nil || (want < 400) != (*envelope.Code == "ok") {
				t.Fatalf("invalid envelope: %s %v", raw, err)
			}
			return envelope.Data
		}

		call("POST", "/api/v1/login", `{"key":"test-admin-key"}`, 200)

		adminCtx := morningtool.WithAccess(t.Context(), morningtool.Access{Subject: auth.LocalAdmin, Management: true})
		if _, err := app.plugins.Install(adminCtx, model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "acme",
				Version:     "1.0.0",
				Description: "Acme skills plugin",
				Permissions: []string{model.PluginPermLLM},
				Tools: map[string]model.PluginTool{
					"mk": {
						Description:  "Attempt forbidden management call",
						Script:       "mk.js",
						InputSchema:  jsontext.Value(`{"type":"object"}`),
						OutputSchema: jsontext.Value(`{"type":"object"}`),
						ReadOnly:     false,
					},
				},
				Automation: &model.PluginAutomationBundle{
					Rules: []model.PluginAutomationRule{
						{
							Key:     "triage_rule",
							Name:    "Acme Plugin Auto",
							Trigger: "manual",
							Action: model.PluginAutomationAction{
								Kind:   "agent",
								Prompt: "Run /acme.triage",
							},
						},
					},
				},
				Skills: []model.PluginSkill{
					{ID: "triage", Name: "Acme Triage", Description: "Acme triage guide", File: "skills/triage.md"},
				},
			},
			Files: map[string][]byte{
				"mk.js":            []byte(`export default () => morning.call("automation.save", {op: "create", name: "Acme Plugin Auto", trigger: "manual", action: {kind: "agent", prompt: "Run /acme.triage"}})`),
				"skills/triage.md": []byte("# Acme Triage\nAcme rules."),
			},
		}, ""); err != nil {
			t.Fatalf("install acme plugin: %v", err)
		}
		if _, err := app.plugins.Install(adminCtx, model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "beta",
				Version:     "1.0.0",
				Description: "Beta skills plugin",
				Skills: []model.PluginSkill{
					{ID: "triage", Name: "Beta Triage", Description: "Beta triage guide", File: "skills/triage.md"},
				},
			},
			Files: map[string][]byte{
				"skills/triage.md": []byte("# Beta Triage\nBeta rules."),
			},
		}, ""); err != nil {
			t.Fatalf("install beta plugin: %v", err)
		}

		call("POST", "/api/v1/automations", `{"name":"Legacy skillIDs rejected","trigger":"manual","action":{"kind":"agent","prompt":"Run","skillIDs":["triage"]}}`, 400)

		call("POST", "/api/v1/call", `{"name":"acme.mk","args":{}}`, 403)

		var listedAutos struct {
			Items []struct {
				ID          string `json:"id"`
				OwnerPlugin string `json:"ownerPlugin"`
				Action      struct {
					Prompt string `json:"prompt"`
				} `json:"action"`
			} `json:"items"`
		}
		if err := json.Unmarshal(call("GET", "/api/v1/automations", "", 200), &listedAutos); err != nil {
			t.Fatalf("decode GET /api/v1/automations: %v", err)
		}
		var foundID string
		for _, item := range listedAutos.Items {
			if item.OwnerPlugin == "acme" {
				foundID = item.ID
				if item.Action.Prompt != "Run /acme.triage" {
					t.Fatalf("plugin automation prompt = %q, want %q", item.Action.Prompt, "Run /acme.triage")
				}
			}
		}
		if foundID == "" {
			t.Fatalf("expected declarative acme plugin automation in list: %+v", listedAutos.Items)
		}

		var persisted struct {
			Action struct {
				Prompt string `json:"prompt"`
			} `json:"action"`
		}
		if err := json.Unmarshal(call("GET", "/api/v1/automations/"+foundID, "", 200), &persisted); err != nil {
			t.Fatalf("decode GET /api/v1/automations/%s: %v", foundID, err)
		}
		if persisted.Action.Prompt != "Run /acme.triage" {
			t.Fatalf("persisted automation prompt = %q, want %q", persisted.Action.Prompt, "Run /acme.triage")
		}
	})
}
