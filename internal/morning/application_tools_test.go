package morning

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/vibeidle/morning/internal/base/auth"

	"github.com/vibeidle/morning/internal/morning/service/admin"
	"github.com/vibeidle/morning/internal/morning/service/apikey"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	morninghttp "github.com/vibeidle/morning/internal/morning/http"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/execution"

	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/errors"
)

// exerciseManagementTools tests real domain/storage/model work through the tool dispatcher,
// with HTTP reads and principal revocation. It does not claim a delivered Chat entry point.
func exerciseManagementTools(t *testing.T, app *Service, call func(string, string, string, int) jsontext.Value) {
	t.Helper()
	decode := func(raw []byte, v any) {
		t.Helper()
		if err := json.Unmarshal(raw, v); err != nil {
			t.Fatal(err)
		}
	}
	var admin morninghttp.PrincipalResp
	decode(call("GET", "/api/v1/me", "", 200), &admin)
	store := db.New(app.database)
	accounts := applicationPrincipals(t, store)

	registry, err := agenttool.NewRegistry(morningtool.AutomationEntries(accounts, app.tasks, execution.New(store, app.runStore, app.runs, app.agents)))
	if err != nil {
		t.Fatal(err)
	}
	access := morningtool.Access{Subject: cmp.Or(admin.APIKeyID, auth.LocalAdmin), Management: true}
	ctx := morningtool.WithAccess(t.Context(), access)
	invoke := func(ctx context.Context, id, input string) (string, error) {
		t.Helper()
		resolved, err := registry.Resolve(id, id, "", "", nil)
		if err != nil {
			return "", err
		}
		return registry.Execute(ctx, resolved, jsontext.Value(input), true, false)
	}
	exec := func(id, input string) string {
		t.Helper()
		raw, err := invoke(ctx, id, input)
		if err != nil {
			t.Fatal(id, err)
		}
		return raw
	}
	function := installAutomationFunction(t, app, "local-management", `export default () => morning.llm.generate({instructions:"Fictional management check",prompt:"Say created and started through management tools"})`, "llm.generate")
	create := fmt.Sprintf(`{"op":"create","name":"From tool","action":{"kind":"tool","tool":%q,"input":{}}}`, function)
	if _, err := invoke(t.Context(), "automation.save", create); !errors.Is(err, errors.ErrUnauthenticated) {
		t.Fatal("missing execution identity allowed", err)
	}
	business := access
	business.Management = false
	if _, err := invoke(morningtool.WithAccess(t.Context(), business), "automation.save", create); !errors.Is(err, errors.ErrPermissionDenied) {
		t.Fatal("business execution gained management permission", err)
	}
	for _, field := range []string{`"subject":"admin"`, `"fixtureUnknown":true`} {
		bad := strings.TrimSuffix(create, "}") + "," + field + "}"
		if _, err := invoke(ctx, "automation.save", bad); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("automation.save create with %s: got %v, want invalid argument", field, err)
		}
	}
	var task morninghttp.AutomationResp
	decode([]byte(exec("automation.save", create)), &task)
	if task.Subject != access.Subject {
		t.Fatal("creation lost server identity", task)
	}
	path := "/api/v1/automations/" + task.ID
	ref := fmt.Sprintf(`{"automationID":%q}`, task.ID)
	start := fmt.Sprintf(`{"op":"trigger","automationID":%q}`, task.ID)
	rename := fmt.Sprintf(`{"op":"update","automationID":%q,"name":"Changed","enabled":false}`, task.ID)
	_, err = invoke(ctx, "automation.save", strings.TrimSuffix(rename, "}")+`,"fixtureUnknown":true}`)
	var afterRejection morninghttp.AutomationResp
	decode(call("GET", path, "", 200), &afterRejection)
	if !errors.Is(err, errors.ErrInvalidArgument) || afterRejection.Name != "From tool" {
		t.Fatalf("automation.save update with fixtureUnknown: err=%v, HTTP name=%q; want invalid argument and unchanged name", err, afterRejection.Name)
	}
	var updated, httpTask morninghttp.AutomationResp
	decode([]byte(exec("automation.save", rename)), &updated)
	decode(call("GET", path, "", 200), &httpTask)
	if updated.Name != "Changed" || httpTask.Name != updated.Name || httpTask.Enabled || httpTask.Action.Tool != updated.Action.Tool || updated.Action.Tool != function {
		t.Fatal("tool and HTTP task behavior diverged", updated, httpTask)
	}
	var fetched morninghttp.AutomationResp
	decode([]byte(exec("automation.list", ref)), &fetched)
	if fetched.ID != task.ID || fetched.Name != updated.Name || fetched.Action.Tool != function {
		t.Fatal("automation.list did not return the renamed task", fetched)
	}
	var second morninghttp.AutomationResp
	decode([]byte(exec("automation.save", create)), &second)
	type taskPage struct {
		Items      []morninghttp.AutomationResp `json:"items"`
		Pagination base.Pagination              `json:"pagination"`
	}
	var tasks taskPage
	decode([]byte(exec("automation.list", `{"limit":1}`)), &tasks)
	if len(tasks.Items) != 1 || !tasks.Pagination.HasMoreAfter || tasks.Pagination.AfterCursor == "" || tasks.Pagination.BeforeCursor != "" {
		t.Fatal("management tool first page", tasks)
	}
	if first := tasks.Items[0]; first.ID != task.ID || first.Name != updated.Name || first.Action.Tool != function {
		t.Fatal("automation.list did not return the renamed task", first)
	}
	var last taskPage
	decode([]byte(exec("automation.list", fmt.Sprintf(`{"cursor":%q}`, tasks.Pagination.AfterCursor))), &last)
	if len(last.Items) != 1 || last.Items[0].ID != second.ID || last.Pagination.HasMoreAfter || last.Pagination.AfterCursor != "" || !last.Pagination.HasMoreBefore || last.Pagination.BeforeCursor == "" {
		t.Fatal("management tool final page", last)
	}
	exec("automation.save", fmt.Sprintf(`{"op":"delete","automationID":%q}`, second.ID))
	var previous morninghttp.BusinessSettingsResp
	decode(call("GET", "/api/v1/settings", "", 200), &previous)
	var hold atomic.Bool
	entered := make(chan struct{})
	release := make(chan struct{})
	modelServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Instructions string `json:"instructions"`
		}
		if err := json.UnmarshalRead(r.Body, &req); err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		if hold.Load() {
			close(entered)
			select {
			case <-r.Context().Done():
			case <-release:
			}
			return
		}
		fmt.Fprint(w, `{"id":"tool-report","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"created and started through management tools"}]}]}`)
	}))
	defer func() { close(release); modelServer.Close() }()
	call("POST", "/api/v1/modelproviders", fmt.Sprintf(`{"id":"management_tool_test","preset":"custom-responses","baseURL":%q,"models":[{"modelID":"management-logical","kind":"llm","contextWindow":32768}]}`, modelServer.URL), 200)
	call("PUT", "/api/v1/settings", `{"defaultModelID":"management-logical"}`, 200)
	var run morninghttp.RunResp
	decode([]byte(exec("automation.save", start)), &run)
	if run.ID == "" || run.AutomationID != task.ID {
		t.Fatal("background execution reference missing", run)
	}
	var started morninghttp.RunDetailResp
	decode(call("GET", "/api/v1/runs/"+run.ID, "", 200), &started)
	if started.OriginKind != model.RunOriginChat || started.AutomationID != task.ID {
		t.Fatalf("run snapshot projection missing: %+v", started)
	}
	if err := app.runs.Wait(t.Context(), base.RunID(run.ID)); err != nil {
		t.Fatal(err)
	}
	raw := exec("run.list", fmt.Sprintf(`{"runID":%q}`, run.ID))
	var result struct {
		Status string         `json:"status"`
		Result jsontext.Value `json:"result"`
	}
	decode([]byte(raw), &result)
	if result.Status != "succeeded" || !strings.Contains(string(result.Result), "created and started") || strings.Contains(raw, `"config"`) || strings.Contains(raw, modelServer.URL) {
		t.Fatal("invalid public tool result", raw)
	}
	hold.Store(true)
	decode([]byte(exec("automation.save", start)), &run)
	<-entered
	var queued morninghttp.RunResp
	decode([]byte(exec("automation.save", start)), &queued)
	if queued.ID == run.ID || queued.Status != "queued" {
		t.Fatalf("queued tool admission = %+v", queued)
	}
	queuedRef := fmt.Sprintf(`{"runID":%q}`, queued.ID)
	decode([]byte(exec("run.list", queuedRef)), &result)
	if result.Status != "queued" {
		t.Fatalf("queued tool status = %s", result.Status)
	}
	exec("run.manage", fmt.Sprintf(`{"op":"cancel","runID":%q}`, queued.ID))
	decode([]byte(exec("run.list", queuedRef)), &result)
	if result.Status != "canceled" {
		t.Fatalf("canceled tool status = %s", result.Status)
	}
	exec("run.manage", fmt.Sprintf(`{"op":"cancel","runID":%q}`, run.ID))
	if err := app.runs.Wait(t.Context(), base.RunID(run.ID)); err != nil {
		t.Fatal(err)
	}
	decode([]byte(exec("run.list", fmt.Sprintf(`{"runID":%q}`, run.ID))), &result)
	if result.Status != "canceled" {
		t.Fatal("cancel did not reach actual model operation", result.Status)
	}
	call("PUT", "/api/v1/settings", fmt.Sprintf(`{"defaultModelID":%q}`, previous.DefaultModelID), 200)
	call("DELETE", "/api/v1/modelproviders/management_tool_test", "", 200)
	var observer morninghttp.APIKeyResp
	decode(call("POST", "/api/v1/apikeys", `{"name":"Tool observer"}`, 201), &observer)
	observerAccess := morningtool.Access{Subject: observer.ID, Management: true}
	observerContext := morningtool.WithAccess(t.Context(), observerAccess)
	if _, err := invoke(observerContext, "automation.list", ref); !errors.Is(err, errors.ErrPermissionDenied) {
		t.Fatal("API key gained management tools", err)
	}
	call("DELETE", "/api/v1/apikeys/"+observer.ID, "", 200)
	if _, err := invoke(observerContext, "automation.list", ref); !errors.Is(err, errors.ErrUnauthenticated) {
		t.Fatal("deleted key retained access", err)
	}
	exec("automation.save", fmt.Sprintf(`{"op":"delete","automationID":%q}`, task.ID))
	call("GET", path, "", 404)
	exec("run.list", fmt.Sprintf(`{"runID":%q}`, run.ID))
}

func applicationPrincipals(t *testing.T, store *db.Store) *admin.Service {
	t.Helper()
	s, err := admin.New(t.Context(), store, nil, apikey.New(store), "test-admin-key", "")
	if err != nil {
		t.Fatal(err)
	}
	return s
}
