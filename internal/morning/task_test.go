package morning

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	morninghttp "github.com/vibeidle/morning/internal/morning/http"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/workflow"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

func waitRunCallbacks(t *testing.T, engine *workflow.Engine, id base.RunID) {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for engine.Active(id) {
		select {
		case <-deadline:
			t.Fatalf("Run %s still has active callbacks", id)
		case <-time.After(time.Millisecond):
		}
	}
}

// Public Automations require explicit installed functions and retain execution,
// cancellation and history independently of their configuration.
func TestTaskHTTP(t *testing.T) {
	t.Parallel()
	databasetest.RunConfig(t, func(t *testing.T, connection database.Config) {
		app := startAssembledApp(t, connection)
		decode := func(raw []byte, v any) {
			t.Helper()
			if err := json.Unmarshal(raw, v); err != nil {
				t.Fatal(err)
			}
		}
		call := func(method, path, body string, want int) jsontext.Value {
			t.Helper()
			r := httptest.NewRequest(method, path, strings.NewReader(body))
			r = r.WithContext(auth.LocalContext(r.Context()))
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			app.http.Handler().ServeHTTP(w, r)
			if w.Code != want {
				t.Fatalf("%s %s = %d %s", method, path, w.Code, w.Body)
			}
			var envelope struct {
				Data jsontext.Value `json:"data"`
			}
			decode(w.Body.Bytes(), &envelope)
			return envelope.Data
		}
		root := "/api/v1/automations"
		for _, body := range []string{`{"name":"No implicit install"}`, `{"name":"Builtin","action":{"kind":"builtin"}}`} {
			call("POST", root, body, 400)
		}
		call("POST", root, `{"name":"Missing","action":{"kind":"tool","tool":"not.installed.run","input":{}}}`, 404)
		function := installAutomationFunction(t, app, "local-lifecycle", `export default () => {const result=morning.llm.generate({instructions:"fictional lifecycle",prompt:"run"});return {text:result.text,version:"accepted"}}`, "llm.generate")
		var row morninghttp.AutomationResp
		decode(call("POST", root, fmt.Sprintf(`{"name":"Accepted action","action":{"kind":"tool","tool":%q,"input":{}}}`, function), 200), &row)
		if row.Action.Tool != function || row.Subject != auth.LocalAdmin {
			t.Fatalf("created=%+v", row)
		}
		path := root + "/" + row.ID
		for _, bad := range []string{`{"name":"Rejected","fixtureUnknown":true}`, `{"subject":"x"}`, `{"budgetTokensPerHour":-1}`, `{}`} {
			call("PUT", path, bad, 400)
		}
		var list morninghttp.AutomationsResp
		decode(call("GET", root, "", 200), &list)
		if len(list.Items) != 1 || list.Items[0].ID != row.ID || list.Items[0].Name != "Accepted action" || list.Items[0].Action.Tool != function || list.Items[0].Subject != auth.LocalAdmin {
			t.Fatalf("list=%+v", list)
		}
		entered, release := make(chan struct{}), make(chan struct{})
		var first sync.Once
		var providerCalls atomic.Int64
		provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			providerCalls.Add(1)
			blocked := false
			first.Do(func() { blocked = true; close(entered) })
			if blocked {
				select {
				case <-release:
				case <-r.Context().Done():
					return
				}
			}
			fmt.Fprint(w, `{"id":"fixture","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Fictional result"}]}]}`)
		}))
		var unblock sync.Once
		defer provider.Close()
		defer unblock.Do(func() { close(release) })
		call("POST", "/api/v1/modelproviders", fmt.Sprintf(`{"id":"lifecycle","preset":"custom-responses","baseURL":%q,"models":[{"modelID":"fixture-model","kind":"llm","contextWindow":32768}]}`, provider.URL), 200)
		call("PUT", "/api/v1/settings", `{"defaultModelID":"fixture-model"}`, 200)
		start := func() morninghttp.RunResp {
			t.Helper()
			var r morninghttp.RunResp
			decode(call("POST", path+"/runs", "{}", 200), &r)
			return r
		}
		wait := func(id, status string) morninghttp.RunDetailResp {
			t.Helper()
			if err := app.runs.Wait(t.Context(), base.RunID(id)); err != nil {
				t.Fatal(err)
			}
			waitRunCallbacks(t, app.runs, base.RunID(id))
			var r morninghttp.RunDetailResp
			decode(call("GET", "/api/v1/runs/"+id, "", 200), &r)
			if r.Status != status {
				t.Fatalf("Run=%+v", r)
			}
			return r
		}
		run := start()
		<-entered
		queued := start()
		if queued.Status != "queued" || queued.ID == run.ID {
			t.Fatalf("second start=%+v", queued)
		}
		call("POST", "/api/v1/runs/"+queued.ID+"/cancel", "{}", 200)
		wait(queued.ID, "canceled")
		call("PUT", path, `{"name":"Edited action"}`, 200)
		installAutomationFunction(t, app, "local-lifecycle", `export default () => ({text:"new code",version:"edited"})`, "llm.generate")
		unblock.Do(func() { close(release) })
		done := wait(run.ID, "canceled")
		if done.Error != "Canceled because the plugin was updated; outcome unknown; no retry" || (len(done.Result) != 0 && string(done.Result) != "null") || len(done.Steps) != 1 {
			t.Fatalf("updated Run=%+v", done)
		}
		var frozen model.RunConfig
		decode(done.Config, &frozen)
		if frozen.Name != "Accepted action" || frozen.Plugin == nil || frozen.Invocation == nil || done.AutomationID != row.ID || done.OriginKind != model.RunOriginAPI {
			t.Fatalf("accepted configuration changed: %+v", frozen)
		}
		next := wait(start().ID, "succeeded")
		if !bytes.Contains(next.Result, []byte(`"version":"edited"`)) || len(next.Steps) != 1 || next.Steps[0].Name != "installed_function" {
			t.Fatalf("next=%+v", next)
		}
		var runs morninghttp.RunsResp
		decode(call("GET", "/api/v1/runs?automationID="+row.ID, "", 200), &runs)
		if len(runs.Items) != 3 {
			t.Fatalf("update created an unsolicited Run: %+v", runs.Items)
		}
		installAutomationFunction(t, app, "local-lifecycle", `export default () => morning.call("fixture_missing", {})`)
		failed := wait(start().ID, "failed")
		if !strings.Contains(strings.ToLower(failed.Error), "not found") {
			t.Fatalf("unknown function error: %s", failed.Error)
		}
		call("DELETE", "/api/v1/runs/"+failed.ID, "", 200)
		preserved := wait(next.ID, "succeeded")
		if !bytes.Equal(preserved.Result, next.Result) {
			t.Fatal("Run deletion changed other result")
		}
		call("DELETE", path, "", 200)
		call("GET", path, "", 404)
		preserved = wait(run.ID, "canceled")
		if preserved.Error != done.Error || !bytes.Equal(preserved.Result, done.Result) || !preserved.FinishedAt.Equal(done.FinishedAt) || providerCalls.Load() != 1 {
			t.Fatalf("canceled Run changed or retried: %+v provider calls=%d", preserved, providerCalls.Load())
		}
		var count int64
		if err := app.database.Read().Model(&model.Automation{}).Where("id = ?", row.ID).Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("deleted Automation=%d %v", count, err)
		}
		exerciseManagementTools(t, app, call)
	})
}
