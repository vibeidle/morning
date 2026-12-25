package morning

import (
	"encoding/json/v2"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"uuid"

	"github.com/vibeidle/morning/internal/base/auth"
	api "github.com/vibeidle/morning/internal/morning/http"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/plugin"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

func TestPluginViewHTTPAuthorityAndReceipts(t *testing.T) {
	t.Parallel()
	databasetest.RunConfig(t, func(t *testing.T, connection database.Config) {
		app := startAssembledApp(t, connection)
		request := func(method, path string, body any, local bool) *httptest.ResponseRecorder {
			t.Helper()
			raw, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(method, path, strings.NewReader(string(raw)))
			req.Header.Set("Content-Type", "application/json")
			if local {
				req = req.WithContext(auth.LocalContext(req.Context()))
			}
			out := httptest.NewRecorder()
			app.http.Handler().ServeHTTP(out, req)
			return out
		}
		call := func(name string, args any) string {
			t.Helper()
			out := request("POST", "/api/v1/call", map[string]any{"name": name, "args": args}, true)
			if out.Code != 200 {
				t.Fatalf("%s: %d %s", name, out.Code, out.Body)
			}
			var wire struct {
				Data api.CallFunctionResp `json:"data"`
			}
			if err := json.Unmarshal(out.Body.Bytes(), &wire); err != nil {
				t.Fatal(err)
			}
			return wire.Data.Output
		}
		bundle, err := plugin.ReadDirectory("testdata/local-todo")
		if err != nil {
			t.Fatal(err)
		}
		call("plugin.install", map[string]any{"op": "install", "bundle": bundle})
		if got := call("local-todo.echo", map[string]string{"label": "catalog result"}); got != `{"label":"catalog result"}` {
			t.Fatalf("catalog result: %s", got)
		}
		out := request("GET", "/api/v1/plugins?management=true", nil, true)
		var listed struct {
			Data api.PluginListResp `json:"data"`
		}
		if err := json.Unmarshal(out.Body.Bytes(), &listed); err != nil || out.Code != 200 {
			t.Fatalf("list: %d %s %v", out.Code, out.Body, err)
		}
		digest := ""
		for _, item := range listed.Data.Items {
			if item.Name == "local-todo" && item.UI != nil {
				digest = item.UI.Digest
			}
		}
		if len(digest) != 64 {
			t.Fatalf("management listing lacks the view digest: %s", out.Body)
		}
		base := "/api/v1/views/plugin/local-todo"
		document := base + "/main/" + digest
		if out := request("GET", base+"/main/"+strings.Repeat("0", 64), nil, true); out.Code != 409 {
			t.Fatalf("stale digest: %d %s", out.Code, out.Body)
		}
		if out := request("GET", document, nil, true); out.Code != 200 || !strings.Contains(out.Header().Get("Content-Security-Policy"), "sandbox allow-scripts") || !strings.Contains(out.Body.String(), "<title>Item fixture</title>") {
			t.Fatalf("document: %d %s", out.Code, out.Body)
		}
		for _, size := range []int{1126400, 4<<20 + 1} {
			args := map[string]any{"path": fmt.Sprintf("/Plugins/local-todo/budget-%d.md", size), "content": strings.Repeat("x", size), "requestID": uuid.NewV7().String()}
			result := request("POST", "/api/v1/call", map[string]any{"name": "doc.write", "args": args}, true)
			if size == 1126400 {
				if result.Code != 200 || !strings.Contains(result.Body.String(), `committed`) {
					t.Fatalf("allowed large document: %d %s", result.Code, result.Body)
				}
			} else if result.Code == 200 || strings.Contains(result.Body.String(), "transport budget") {
				t.Fatalf("shared document budget: %d %s", result.Code, result.Body)
			}
		}
		if out := request("POST", base+"/call", map[string]any{"name": "echo", "args": map[string]string{"label": strings.Repeat("x", 1<<20)}}, true); out.Code != 400 || !strings.Contains(out.Body.String(), "1048576 bytes") {
			t.Fatalf("view envelope budget: %d %s", out.Code, out.Body)
		}
		if out := request("POST", base+"/call", map[string]any{"name": "echo", "args": map[string]string{"label": "view"}}, true); out.Code != 200 || !strings.Contains(out.Body.String(), "view") {
			t.Fatalf("administrator view could not call its declared function: %d %s", out.Code, out.Body)
		}
		if out := request("GET", document, nil, false); out.Code != 401 {
			t.Fatalf("anonymous document access: %d", out.Code)
		}
		if out := request("POST", base+"/call", map[string]any{"name": "echo", "args": map[string]string{"label": "view"}}, false); out.Code != 401 {
			t.Fatalf("anonymous call: %d", out.Code)
		}
		const todo = "/Plugins/local-todo/items.data"
		for _, body := range []any{
			map[string]any{"name": "local-other.on_message", "args": map[string]string{}},
			map[string]any{"name": "table.upsert", "args": map[string]any{}, "package": "local-other"},
			map[string]any{"name": "table.upsert", "args": map[string]any{"table": todo, "requestID": uuid.NewV7().String(), "rows": []map[string]string{{"Task": "undeclared"}}}},
			map[string]any{"name": "table.query", "args": map[string]any{"table": todo}},
			map[string]any{"name": "skill.list", "args": map[string]string{}},
			map[string]any{"name": "on_message", "args": map[string]string{}},
		} {
			if out := request("POST", base+"/call", body, true); out.Code == 200 {
				t.Fatalf("undeclared view operation accepted: %v %s", body, out.Body)
			}
		}
		call("table.upsert", map[string]any{"table": todo, "requestID": uuid.NewV7().String(), "rows": []map[string]string{{"Task": "HTTP view control", "Status": "open", "Source message": "morning://channels/ch_0000000000e008000000000000/sessions/X/messages/X1"}}})
		viewCall := func(name string, args any) string {
			t.Helper()
			out := request("POST", base+"/call", map[string]any{"name": name, "args": args}, true)
			if out.Code != 200 {
				t.Fatalf("view %s: %d %s", name, out.Code, out.Body)
			}
			var wire struct {
				Data api.CallFunctionResp `json:"data"`
			}
			if err := json.Unmarshal(out.Body.Bytes(), &wire); err != nil {
				t.Fatal(err)
			}
			return wire.Data.Output
		}
		var page model.RowsPage
		if err := json.Unmarshal([]byte(viewCall("list_items", map[string]any{"table": todo, "fields": []string{"Task"}})), &page); err != nil {
			t.Fatal(err)
		}
		if len(page.Items) != 1 || string(page.Items[0].Values[page.Fields[0].Name]) != `"HTTP view control"` {
			t.Fatalf("declared list function: %+v", page)
		}
		update := map[string]any{"row": page.Items[0].RowID, "set": map[string]string{string(page.Fields[0].ID): "Edited by view"}, "expect": map[string]string{string(page.Fields[0].ID): "HTTP view control"}}
		if out := viewCall("save_item", map[string]any{"table": todo, "requestID": uuid.NewV7().String(), "updates": []any{update}}); !strings.Contains(out, "committed") {
			t.Fatalf("declared write function: %s", out)
		}
		if rows := call("table.query", map[string]any{"table": todo}); !strings.Contains(rows, "Edited by view") {
			t.Fatalf("view edit did not persist: %s", rows)
		}
		call("plugin.control", map[string]string{"op": "uninstall", "name": "local-todo"})
		if out := request("GET", document, nil, true); out.Code == 200 {
			t.Fatal("uninstall retained view")
		}
		if rows := call("table.query", map[string]any{"table": todo}); !strings.Contains(rows, "Edited by view") {
			t.Fatalf("business row lost: %s", rows)
		}
	})
}
