package morning

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	morninghttp "github.com/vibeidle/morning/internal/morning/http"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

func TestAssembledPluginSourceRoutes(t *testing.T) {
	t.Parallel()
	databasetest.RunConfig(t, func(t *testing.T, connection database.Config) {
		app := startAssembledApp(t, connection)
		server := httptest.NewServer(app.http.Handler())
		defer server.Close()
		directory := t.TempDir()
		manifest := `{"name":"local-source","version":"1.0.0","description":"Source fixture","tools":{"read":{"description":"Read","script":"read.js","inputSchema":{"type":"object"},"outputSchema":{"type":"object"},"readOnly":true}},"ui":{"pages":[{"id":"main","entry":"index.html","assets":[],"title":"Source Board","icon":"bar-chart-3"}]},"hooks":{"tool.before":{"script":"guard.js","timeoutMs":500,"onError":"deny"}}}`
		write := func(name, content string) {
			t.Helper()
			if err := os.WriteFile(filepath.Join(directory, name), []byte(content), 0600); err != nil {
				t.Fatal(err)
			}
		}
		encode := func(value any) string {
			t.Helper()
			raw, err := json.Marshal(value)
			if err != nil {
				t.Fatal(err)
			}
			return string(raw)
		}
		const admin = "test-admin-key"
		const name = "local-source"
		const install = "/api/v1/plugins/install"
		const check = "/api/v1/plugins/check-updates"
		const update = "/api/v1/plugins/update"
		write("plugin.json", manifest)
		write("read.js", `export default () => ({value:1})`)
		write("index.html", `<main>Source Board</main>`)
		write("guard.js", `export default () => null`)
		var scoped morninghttp.APIKeyResp
		if err := json.Unmarshal(apiCall(t, server.URL, admin, "POST", "/api/v1/apikeys", `{"name":"Scoped fixture","morningAccess":true}`, 201), &scoped); err != nil {
			t.Fatal(err)
		}
		body := encode(morninghttp.PluginInstallSourceReq{Source: directory})
		for _, path := range []string{install, check, update} {
			apiCall(t, server.URL, scoped.Key, "POST", path, body, 403)
		}
		var installed morninghttp.PluginInstalledResp
		if err := json.Unmarshal(apiCall(t, server.URL, admin, "POST", install, body, 200), &installed); err != nil || installed.Name != name {
			t.Fatalf("install: %+v %v", installed, err)
		}
		assertCode := func(want string) {
			t.Helper()
			var response morninghttp.CallFunctionResp
			if err := json.Unmarshal(apiCall(t, server.URL, admin, "POST", "/api/v1/call", `{"name":"local-source.read","args":{}}`, 200), &response); err != nil || response.Output != want {
				t.Fatalf("running code: %+v %v, expected %s", response, err, want)
			}
		}
		write("read.js", `export default () => ({value:2})`)
		write("plugin.json", strings.Replace(manifest, `"Source fixture"`, `"Source fixture v2"`, 1))
		var updates morninghttp.PluginUpdatesResp
		if err := json.Unmarshal(apiCall(t, server.URL, admin, "POST", check, "", 200), &updates); err != nil {
			t.Fatal(err)
		}
		offer := updates.Items[name]
		if offer.State != "available" || offer.Current == offer.Revision {
			t.Fatalf("update offer: %+v", offer)
		}
		for _, suffix := range []string{"", "?management=true"} {
			var list morninghttp.PluginListResp
			if err := json.Unmarshal(apiCall(t, server.URL, admin, "GET", "/api/v1/plugins"+suffix, "", 200), &list); err != nil {
				t.Fatal(err)
			}
			var seen bool
			for _, pkg := range list.Items {
				if pkg.Name != name {
					continue
				}
				seen = true
				if pkg.UI == nil || suffix == "" && len(pkg.UI.Pages) != 0 || suffix != "" && (len(pkg.UI.Pages) != 1 || pkg.UI.Pages[0].Title != "Source Board" || pkg.UI.Pages[0].Icon == nil || pkg.UI.Pages[0].Icon.Name != "bar-chart-3") {
					t.Fatalf("incorrect ui projection %s: %+v", suffix, pkg.UI)
				}
				if suffix == "" && (pkg.Source != nil || pkg.Update != nil) || suffix != "" && (pkg.Source == nil || pkg.Source.Spec != directory || pkg.Update == nil || pkg.Update.Revision != offer.Revision) {
					t.Fatalf("incorrect catalog projection %s: %+v", suffix, pkg)
				}
				if suffix == "" && len(pkg.Hooks) != 0 || suffix != "" && (len(pkg.Hooks) != 1 || pkg.Hooks[0].Point != "tool.before" || pkg.Hooks[0].Script != "guard.js" || pkg.Hooks[0].TimeoutMs != 500 || pkg.Hooks[0].Failures != 0) {
					t.Fatalf("incorrect hooks projection %s: %+v", suffix, pkg.Hooks)
				}
			}
			if !seen {
				t.Fatalf("source install missing from catalog %s", suffix)
			}
		}
		apiCall(t, server.URL, admin, "POST", update, `{"updates":[{"name":"local-source"}]}`, 400)
		apiCall(t, server.URL, admin, "POST", update, `{"names":[]}`, 400)
		assertCode(`{"value":1}`)
		apiCall(t, server.URL, admin, "POST", update, encode(morninghttp.PluginApplyUpdatesReq{Names: []string{name}}), 200)
		assertCode(`{"value":2}`)
	})
}

func TestAssembledPluginCreationLoop(t *testing.T) {
	t.Parallel()
	databasetest.RunConfig(t, func(t *testing.T, connection database.Config) {
		app := startAssembledApp(t, connection)
		call := func(name string, args any, want int) string {
			t.Helper()
			body, err := json.Marshal(struct {
				Name string `json:"name"`
				Args any    `json:"args"`
			}{name, args})
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest("POST", "/api/v1/call", strings.NewReader(string(body)))
			req = req.WithContext(auth.LocalContext(req.Context()))
			req.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			app.http.Handler().ServeHTTP(response, req)
			if response.Code != want {
				t.Fatalf("%s: %d %s", name, response.Code, response.Body)
			}
			if want >= 400 {
				return response.Body.String()
			}
			var decoded struct {
				Data struct {
					Output string `json:"output"`
				} `json:"data"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &decoded); err != nil {
				t.Fatal(err)
			}
			return decoded.Data.Output
		}
		bundle := model.PluginBundle{Manifest: model.PluginManifest{Name: "local-todo", Version: "1.0.0", Description: "Todo methods", Permissions: []string{model.PluginPermLibraryRead, model.PluginPermLibraryWrite}, Templates: []string{"items.data"}, Tools: map[string]model.PluginTool{"add": {Script: "add.js", Description: "Add one item", InputSchema: jsontext.Value(`{"type":"object","required":["text"],"properties":{"text":{"type":"string"}}}`), OutputSchema: jsontext.Value(`{"type":"object"}`)}}}, Files: map[string][]byte{"items.data": []byte(`{"name":"Items","fields":[{"name":"Text","kind":"text","primary":true}],"indexes":[{"name":"by_text","fields":["Text"]}]}`), "add.js": []byte(`export default input => morning.call("table.upsert",{table:"/Plugins/local-todo/items.data",requestID:morning.context.requestID,rows:[{Text:input.text}]})`)}}
		generated := map[string]any{"op": "validate", "bundle": bundle}
		if message := call("plugin.install", map[string]any{"op": "install", "bundle": bundle, "grants": []string{}}, 400); !strings.Contains(message, "unexpected grants") {
			t.Fatalf("retired input: %s", message)
		}
		encoded, err := json.Marshal(bundle)
		if err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{"analysis", "capabilities", "execution", "unknownFixture"} {
			unknown := jsontext.Value(strings.Replace(string(encoded), `{"name":`, `{"`+key+`":[],"name":`, 1))
			for _, operation := range []string{"install", "validate"} {
				if message := call("plugin.install", map[string]any{"op": operation, "bundle": unknown}, 400); !strings.Contains(message, key) || !strings.Contains(message, "manifest") || strings.Contains(message, "Replace manifest") {
					t.Fatalf("%s unknown member: %s", operation, message)
				}
			}
		}
		outValidate := call("plugin.install", generated, 200)
		var validated struct {
			Valid bool `json:"valid"`
			model.PluginPreview
		}
		if err := json.Unmarshal([]byte(outValidate), &validated); err != nil || !validated.Valid || validated.Name != "local-todo" || validated.Version != "1.0.0" || len(validated.Tools) != 1 || len(validated.Templates) != 1 || validated.Templates[0] != "items.data" {
			t.Fatalf("validate preview: %s %v", outValidate, err)
		}
		generated["op"] = "install"
		call("plugin.install", generated, 200)
		out := call("local-todo.add", map[string]string{"text": "created through the shared host"}, 200)
		var receipt model.WorkspaceWriteResult
		if err := json.Unmarshal([]byte(out), &receipt); err != nil || receipt.Status != "committed" || len(receipt.Items) != 1 {
			t.Fatalf("installed call receipt: %s %v", out, err)
		}
		rows := call("table.query", map[string]any{"table": "/Plugins/local-todo/items.data", "includeMeta": true}, 200)
		var result model.RowsPage
		if err := json.Unmarshal([]byte(rows), &result); err != nil || len(result.Items) != 1 || string(result.Items[0].Values[result.Fields[0].Name]) != `"created through the shared host"` {
			t.Fatalf("rows: %s %v", rows, err)
		}
		created := result.Items[0]
		if created.Meta == nil || created.Meta.CreatedBy == "" || created.Meta.UpdatedBy == "" || created.Meta.CreatedAt.IsZero() || created.Meta.UpdatedAt.IsZero() {
			t.Fatalf("direct call row audit: %+v", created.Meta)
		}
		call("reply", map[string]any{"action": "silent", "reason": "outside invocation", "candidates": []any{}}, 404)
		call("plugin.control", map[string]string{"op": "uninstall", "name": "local-todo"}, 200)
		call("local-todo.add", map[string]string{"text": "must fail"}, 404)
	})
}

func TestPluginAdministratorBoundary(t *testing.T) {
	t.Parallel()
	databasetest.RunConfig(t, func(t *testing.T, connection database.Config) {
		app := startAssembledApp(t, connection)
		server := httptest.NewServer(app.http.Handler())
		defer server.Close()
		channeltest.Connect(t, app.channels, scopedSource{"plugin-authority"}, nil)
		channels, err := app.channels.ListChannels(t.Context(), model.Page{})
		if err != nil || len(channels) != 1 {
			t.Fatal(channels, err)
		}
		channel := string(channels[0].ID)
		const admin = "test-admin-key"
		var key morninghttp.APIKeyResp
		if err := json.Unmarshal(apiCall(t, server.URL, admin, "POST", "/api/v1/apikeys", `{"name":"plugin fixture","admin":true}`, 201), &key); err != nil {
			t.Fatal(err)
		}
		call := func(token, name string, args any, status int) string {
			t.Helper()
			raw, err := json.Marshal(map[string]any{"name": name, "args": args})
			if err != nil {
				t.Fatal(err)
			}
			data := apiCall(t, server.URL, token, "POST", "/api/v1/call", string(raw), status)
			if status != 200 {
				return string(data)
			}
			var response morninghttp.CallFunctionResp
			if err := json.Unmarshal(data, &response); err != nil {
				t.Fatal(err)
			}
			return response.Output
		}
		const name = "local-authority.run"
		bundle := model.PluginBundle{Manifest: model.PluginManifest{Name: "local-authority", Version: "1.0.0", Permissions: []string{model.PluginPermLibraryRead, model.PluginPermLibraryWrite, model.PluginPermChannelsRead, model.PluginPermChannelsWrite}, Description: "Authority fixture", Docs: []string{"guide.md"}, UI: &model.PluginUI{Pages: []model.PluginUIPage{{ID: "main", Entry: "view.html", Assets: []string{}, Title: "Authority"}}}, Tools: map[string]model.PluginTool{"run": {Description: "Read, write and manage", Script: "run.js", InputSchema: jsontext.Value(`{"type":"object"}`), OutputSchema: jsontext.Value(`{"type":"object"}`)}}}, Files: map[string][]byte{"guide.md": []byte("authorityneedle"), "view.html": []byte("<p>fixture</p>"), "run.js": []byte(`export default input => ({source:morning.call("message.read",{channelID:input.channel,sessionID:"session"}),receipt:morning.call("doc.write",{path:"/data/authority.md",content:"fixture",requestID:morning.requestID()})})`)}}
		bundle.Manifest.Tools["send"] = model.PluginTool{Description: "Send to synthetic Channel", Script: "send.js", InputSchema: jsontext.Value(`{"type":"object"}`), OutputSchema: jsontext.Value(`{"type":"object"}`)}
		bundle.Files["send.js"] = []byte(`export default input => morning.call("outbox.send",{channelID:input.channel,sessionID:"session",contents:[{type:"text",content:"explicit fixture send"}]})`)
		call(admin, "plugin.install", map[string]any{"op": "install", "bundle": bundle}, 200)
		cookies := chatAdminCookies(t, server, key.Key)
		script := map[string]string{"code": fmt.Sprintf(`export default () => morning.call(%q,{channel:%q})`, name, channel)}
		out := call(key.Key, "execute", script, 200)
		for _, want := range []string{"plugin-authority", "committed"} {
			if !strings.Contains(out, want) {
				t.Fatalf("missing %q: %s", want, out)
			}
		}
		var result struct {
			ReceiptID string `json:"receiptID"`
		}
		if err := json.Unmarshal([]byte(out), &result); err != nil || result.ReceiptID == "" {
			t.Fatal("missing script receipt", err)
		}
		receipt := map[string]string{"kind": "script_receipt", "id": result.ReceiptID}
		if out := call(key.Key, "system.audit", receipt, 200); !strings.Contains(out, name) {
			t.Fatal("administrator could not inspect own installed-function record")
		}
		const auditPath = "/api/v1/toolcalls?limit=1"
		chatCookieCall(t, server, cookies, "GET", auditPath, "")
		apiCall(t, server.URL, key.Key, "GET", auditPath, "", 200)
		apiCall(t, server.URL, admin, "PUT", "/api/v1/apikeys/"+key.ID, fmt.Sprintf(`{"admin":false,"channelPermissions":[{"channelID":%q}]}`, channel), 200)
		cookieCallStatus(t, server, cookies, "GET", auditPath, "", 403)
		apiCall(t, server.URL, key.Key, "GET", auditPath, "", 403)
		call(key.Key, "system.audit", receipt, 403)
		for _, req := range []struct{ method, path, body string }{
			{"POST", "/api/v1/call", fmt.Sprintf(`{"name":"system.audit","args":{"kind":"script_receipt","id":%q}}`, result.ReceiptID)},
			{"POST", "/api/v1/call", `{"name":"execute","args":{"code":"export default () => morning.call('search_tools',{q:'fixture'})"}}`},
			{"GET", "/api/v1/toolcatalog?q=fixture", ""},
			{"GET", "/api/v1/views/plugin/local-authority/main/" + strings.Repeat("0", 64), ""},
			{"POST", "/api/v1/views/plugin/local-authority/call", `{"name":"plugin.list","args":{"kind":"docs","name":"local-authority"}}`},
		} {
			cookieCallStatus(t, server, cookies, req.method, req.path, req.body, 403)
		}
		if data := chatCookieCall(t, server, cookies, "GET", "/api/v1/channels/"+channel+"/messages?sessionID=session", ""); !strings.Contains(string(data), "plugin-authority") {
			t.Fatal("existing cookie lost granted Channel read")
		}
		var parent morninghttp.AutomationResp
		if err := json.Unmarshal(apiCall(t, server.URL, admin, "POST", "/api/v1/automations", fmt.Sprintf(`{"name":"Direct send","permissionMode":"full_access","action":{"kind":"tool","tool":"local-authority.send","input":{"channel":%q}}}`, channel), 200), &parent); err != nil {
			t.Fatal(err)
		}
		var run morninghttp.RunResp
		if err := json.Unmarshal(apiCall(t, server.URL, admin, "POST", "/api/v1/automations/"+parent.ID+"/runs", "{}", 200), &run); err != nil {
			t.Fatal(err)
		}
		if err := app.runs.Wait(t.Context(), base.RunID(run.ID)); err != nil {
			t.Fatal(err)
		}
		finished, err := app.runStore.Run(t.Context(), base.RunID(run.ID))
		if err != nil || finished.Status != "succeeded" {
			t.Fatalf("direct send: %v %v", finished, err)
		}
		content, err := app.runStore.Content(t.Context(), finished.ResultContentID)
		if err != nil || !strings.Contains(content.Data, `"outboxID"`) || !strings.Contains(content.Data, `"status":"pending"`) {
			t.Fatalf("queued outbox send receipt missing: %v %v", content, err)
		}
		var queued struct {
			OutboxID string `json:"outboxID"`
		}
		if err := json.Unmarshal([]byte(content.Data), &queued); err != nil || queued.OutboxID == "" {
			t.Fatalf("parse queued outbox receipt: %q %v", content.Data, err)
		}
		outboxTask, err := app.outbox.GetTask(t.Context(), queued.OutboxID)
		if err != nil || outboxTask.AuthorKind != model.OutboxAuthorRun || outboxTask.RunID != run.ID || outboxTask.AutomationID != parent.ID {
			t.Fatalf("queued outbox task provenance mismatch: %+v err=%v", outboxTask, err)
		}
		for _, target := range []string{name, "recap.analyze", "extract.fill"} {
			call(key.Key, target, map[string]any{}, 403)
			call(key.Key, "execute", map[string]string{"code": fmt.Sprintf(`export default () => morning.call(%q,{})`, target)}, 403)
			call(key.Key, "execute", map[string]string{"code": fmt.Sprintf(`export default () => morning.call('search_tools',{q:%q})`, target)}, 403)
		}
		for _, query := range []string{"authority", "recap", "extract", "plugin.list"} {
			apiCall(t, server.URL, key.Key, "GET", "/api/v1/toolcatalog?q="+query, "", 403)
		}
		apiCall(t, server.URL, key.Key, "GET", "/api/v1/plugins", "", 403)
		const jobList = "/api/v1/plugins/jobs"
		const jobKill = "/api/v1/plugins/local-authority/jobs/018f8fea-4150-720c-887c-347645d0f706/kill"
		if got := apiCall(t, server.URL, admin, "GET", jobList, "", 200); string(got) != `{"items":[]}` {
			t.Fatalf("empty administrator jobs: %s", got)
		}
		apiCall(t, server.URL, key.Key, "GET", jobList, "", 403)
		apiCall(t, server.URL, key.Key, "POST", jobKill, "", 403)
		apiCall(t, server.URL, admin, "POST", jobKill, "", 404)
		apiCall(t, server.URL, admin, "POST", "/api/v1/plugins/local-authority/jobs/invalid/kill", "", 400)
		call(key.Key, "plugin.list", map[string]string{"kind": "docs", "name": "local-authority"}, 403)
		call(key.Key, "automation.once", map[string]any{}, 403)
		search := `{"query":"authorityneedle","kinds":["plugin"]}`
		if out := apiCall(t, server.URL, admin, "POST", "/api/v1/workspace/search", search, 200); !strings.Contains(string(out), "authorityneedle") {
			t.Fatalf("missing indexed control: %s", out)
		}
		apiCall(t, server.URL, key.Key, "POST", "/api/v1/workspace/search", search, 403)
		apiCall(t, server.URL, key.Key, "GET", "/api/v1/views/plugin/local-authority/main/"+strings.Repeat("0", 64), "", 403)
		apiCall(t, server.URL, key.Key, "POST", "/api/v1/views/plugin/local-authority/call", `{"name":"plugin.list","args":{"kind":"docs","name":"local-authority"}}`, 403)
		base := "/api/v1/channels/" + channel
		if out := apiCall(t, server.URL, key.Key, "GET", base+"/messages?sessionID=session", "", 200); !strings.Contains(string(out), "plugin-authority") {
			t.Fatalf("granted read: %s", out)
		}
		if out := apiCall(t, server.URL, key.Key, "POST", base+"/messages", `{"sessionID":"session","contents":[{"type":"text","content":"fixture write"}]}`, 200); !strings.Contains(string(out), "sent") {
			t.Fatalf("granted send: %s", out)
		}
	})
}
