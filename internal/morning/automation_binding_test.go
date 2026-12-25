package morning

import (
	"encoding/json/v2"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	morninghttp "github.com/vibeidle/morning/internal/morning/http"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

func TestAutomationHTTPStableBinding(t *testing.T) {
	t.Parallel()
	databasetest.RunConfig(t, func(t *testing.T, connection database.Config) {
		app := startAssembledApp(t, connection)
		store := db.New(app.database)
		dbtest.SeedWorkspaceDirectories(t, store)
		ctx := t.Context()
		call := func(method, path, body string, want int) []byte {
			t.Helper()
			r := httptest.NewRequest(method, path, strings.NewReader(body))
			r = r.WithContext(auth.LocalContext(r.Context()))
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			app.http.Handler().ServeHTTP(w, r)
			if w.Code != want {
				t.Fatalf("%s %s = %d %s", method, path, w.Code, w.Body)
			}
			return w.Body.Bytes()
		}
		function := installAutomationFunction(t, app, "local-binding", `export default () => ({text:"bound function"})`)
		var node model.WorkspaceNode
		if err := store.WorkspaceWrite(ctx, func(w *db.WorkspaceTx) error {
			var err error
			node, err = w.CreateNode("/data/input.md", "document", "original")
			return err
		}); err != nil {
			t.Fatal(err)
		}
		for _, target := range []string{`{"path":"reports/x"}`, `{"ref":{"nodeID":"invalid","admissionPath":"/data"}}`} {
			body := fmt.Sprintf(`{"name":"Invalid workspace argument","action":{"kind":"tool","tool":%q,"input":{},"arguments":{"outputDir":%s}}}`, function, target)
			failure := call("POST", "/api/v1/automations", body, 400)
			if !strings.Contains(string(failure), "outputDir") || !strings.Contains(string(failure), "absolute virtual path") {
				t.Fatalf("Automation argument lacks correction: %s", failure)
			}
			var count int64
			if err := app.database.Read().Model(&model.Automation{}).Where("name = ?", "Invalid workspace argument").Count(&count).Error; err != nil || count != 0 {
				t.Fatalf("invalid argument created Automation: count=%d err=%v", count, err)
			}
		}
		var accepted struct {
			Data morninghttp.AutomationResp `json:"data"`
		}
		if err := json.Unmarshal(call("POST", "/api/v1/automations", fmt.Sprintf(`{"name":"Bound input","action":{"kind":"tool","tool":%q,"input":{},"arguments":{"file":{"path":"/data/input.md"}}}}`, function), 200), &accepted); err != nil {
			t.Fatal(err)
		}
		bound := accepted.Data.Action.Arguments.File
		if bound == nil || bound.Ref == nil || bound.Ref.NodeID != string(node.ID) {
			t.Fatalf("HTTP did not bind stable identity: %+v", bound)
		}
		if err := store.WorkspaceWrite(ctx, func(w *db.WorkspaceTx) error {
			var err error
			node, err = w.SaveNode(node, node.Content, "/data/moved.md")
			return err
		}); err != nil {
			t.Fatal(err)
		}
		path := "/api/v1/automations/" + accepted.Data.ID
		if err := json.Unmarshal(call("GET", path, "", 200), &accepted); err != nil {
			t.Fatal(err)
		}
		if accepted.Data.ArgumentPaths.File != "/data/moved.md" || accepted.Data.Action.Arguments.File.Ref.NodeID != string(node.ID) {
			t.Fatalf("moved HTTP binding = %+v", accepted.Data)
		}
		var started struct {
			Data morninghttp.RunResp `json:"data"`
		}
		if err := json.Unmarshal(call("POST", path+"/runs", "{}", 200), &started); err != nil {
			t.Fatal(err)
		}
		if err := app.runs.Wait(ctx, base.RunID(started.Data.ID)); err != nil {
			t.Fatal(err)
		}
		run, err := app.runStore.Run(ctx, base.RunID(started.Data.ID))
		if err != nil {
			t.Fatal(err)
		}
		cfg, err := run.Config.Decode[model.RunConfig]()
		if err != nil {
			t.Fatal(err)
		}
		if run.Status != "succeeded" || cfg.Plugin == nil || cfg.Invocation == nil || cfg.Invocation.Arguments.File.Ref.NodeID != node.ID || cfg.Invocation.Paths.File != "/data/moved.md" {
			t.Fatalf("bound run=%+v input=%+v", run, cfg.Invocation)
		}
		call("PUT", path, `{"name":"Renamed automation"}`, 200)
		if err := store.WorkspaceWrite(ctx, func(w *db.WorkspaceTx) error {
			if err := w.DeleteNode(node); err != nil {
				return err
			}
			_, err := w.CreateNode("/data/input.md", "document", "replacement")
			return err
		}); err != nil {
			t.Fatal(err)
		}
		var failure struct {
			Data morninghttp.AutomationFailureResp `json:"data"`
		}
		if err := json.Unmarshal(call("POST", path+"/runs", "{}", 404), &failure); err != nil || failure.Data.Reason != "target_missing" {
			t.Fatalf("missing binding = %+v %v", failure, err)
		}
		if err := store.WorkspaceRead(ctx, func(w *db.WorkspaceTx) error {
			replacement, err := w.Node(model.WorkspaceTarget{Path: "/data/input.md"})
			if err == nil && (replacement.ID == node.ID || replacement.Content != "replacement") {
				t.Fatalf("recreated target changed: %+v", replacement)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	})
}
