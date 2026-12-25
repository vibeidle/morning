package http

import (
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/base/auth"
	baseconf "github.com/vibeidle/morning/internal/base/conf"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	executionmodel "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

// stubExecutionService records filters and ad hoc execution requests without accessing execution storage.
type stubExecutionService struct {
	ExecutionService

	filter executionmodel.RunFilter
	runs   []executionmodel.Run
}

func (s *stubExecutionService) ListRuns(_ context.Context, query model.RunListQuery) (model.RunListResult, error) {
	s.filter = query.Filter
	return model.RunListResult{Items: s.runs}, nil
}

// stubAccountService provides only current-user reads.
type stubAccountService struct{ AccountService }

// stubAutomationService records field changes from one save.
type stubAutomationService struct {
	AutomationService
	changes []model.AutomationChanges
	row     model.Automation
	err     error
}

func (s *stubAutomationService) Create(_ context.Context, _ string, changes model.AutomationChanges) (model.Automation, error) {
	s.changes = append(s.changes, changes)
	return s.row, s.err
}

func runTestRouter(t *testing.T, service *Service) *gin.Engine {
	t.Helper()
	authentication, err := auth.New(baseconf.AuthConfig{CookieName: "test_session"}, "", auth.Verifiers{Bearer: func(context.Context, string) (*auth.Principal, error) {
		return &auth.Principal{Kind: auth.LocalAdmin, Subject: "usr_test"}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	group := router.Group("", authentication.Middleware())
	group.GET("/runs", service.handleRuns)
	group.POST("/automations", service.handleCreateAutomation)
	return router
}

func callRunAPI(t *testing.T, router *gin.Engine, method, path, body string) (int, map[string]any) {
	t.Helper()
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer test-token")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, request)
	var envelope map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("%s %s: %v (%s)", method, path, err, w.Body)
	}
	return w.Code, envelope
}

func TestRunListFilters(t *testing.T) {
	t.Parallel()
	runID := base.NewRunID()
	executions := &stubExecutionService{runs: []executionmodel.Run{{
		ID:           runID,
		Status:       "succeeded",
		OriginKind:   model.RunOriginChat,
		Title:        "Daily recap",
		Summary:      "3 highlights extracted",
		InsertedRows: 2,
	}}}
	service := &Service{executions: executions}
	router := runTestRouter(t, service)
	code, envelope := callRunAPI(t, router, "GET", "/runs?automationID=task_1&originKind=chat,schedule&source=automation&status=succeeded,partial", "")
	if code != 200 {
		t.Fatalf("list status = %d (%v)", code, envelope)
	}
	if executions.filter.AutomationID != "task_1" ||
		strings.Join(executions.filter.OriginKinds, ",") != "chat,schedule" ||
		executions.filter.Source != "automation" ||
		strings.Join(executions.filter.Statuses, ",") != "succeeded,partial" {
		t.Fatalf("filters = %+v", executions.filter)
	}
	data, ok := envelope["data"].(map[string]any)
	if !ok {
		t.Fatalf("run list data = %#v", envelope["data"])
	}
	items, ok := data["items"].([]any)
	if !ok || len(items) != 1 {
		t.Fatalf("run list items = %#v", data["items"])
	}
	item, ok := items[0].(map[string]any)
	if !ok || item["id"] != string(runID) || item["status"] != "succeeded" || item["originKind"] != "chat" || item["title"] != "Daily recap" || item["summary"] != "3 highlights extracted" || item["insertedRows"] != float64(2) {
		t.Fatalf("run list item = %#v", item)
	}
	for _, query := range []string{"originKind=manual", "originKind=chat,manual", "status=done", "status=succeeded,bogus", "source=other"} {
		if code, body := callRunAPI(t, router, "GET", "/runs?"+query, ""); code != 400 {
			t.Fatalf("%s status = %d (%v)", query, code, body)
		}
	}
}

func TestCreateAutomationForwardsInstalledAction(t *testing.T) {
	t.Parallel()
	rules, err := sqltype.EncodeJSON([]model.SessionRules{})
	if err != nil {
		t.Fatal(err)
	}
	filters, err := sqltype.EncodeJSON([]model.MessageFilter{})
	if err != nil {
		t.Fatal(err)
	}
	defaults, err := sqltype.ParseJSON([]byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	tasks := &stubAutomationService{row: model.Automation{Action: defaults, Senders: defaults, ID: base.NewTaskID(), SessionRules: rules, MessageFilters: filters, Events: sqltype.StringList{}}}
	service := &Service{automations: tasks, accounts: &stubAccountService{}}
	router := runTestRouter(t, service)

	const action = `{"kind":"tool","tool":"recap.analyze","input":{"tag":"fixture"}}`
	for _, field := range []string{`"fixtureUnknown":true`, `"messageFilters":[{"fixtureUnknown":true}]`} {
		if code, resp := callRunAPI(t, router, "POST", "/automations", `{"name":"x","action":`+action+`,`+field+`}`); code != 400 {
			t.Fatalf("unknown field %s: %d %v", field, code, resp)
		}
	}
	if len(tasks.changes) != 0 {
		t.Fatal("rejected request reached the domain")
	}
	code, envelope := callRunAPI(t, router, "POST", "/automations", `{"name":"x","action":`+action+`}`)
	if code != 200 {
		t.Fatalf("create status = %d (%v)", code, envelope)
	}
	if len(tasks.changes) != 1 || tasks.changes[0].Action == nil || tasks.changes[0].Action.Tool != "recap.analyze" || string(tasks.changes[0].Action.Input) != `{"tag":"fixture"}` {
		t.Fatalf("function action not forwarded: %+v", tasks.changes)
	}
	data := envelope["data"].(map[string]any)
	if data["id"] != string(tasks.row.ID) {
		t.Fatalf("created Automation ID = %v", data["id"])
	}
}

// TestRunDetailLocalizesInvocationEventTime checks that the frozen trigger event time reads in the service time zone,
// while the event's untrusted data, including a field also named time, is returned unchanged.
func TestRunDetailLocalizesInvocationEventTime(t *testing.T) {
	databasetest.Serial("pin the process time zone before converting frozen Run times")
	zone, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	previous := time.Local
	time.Local = zone
	t.Cleanup(func() { time.Local = previous })
	out, err := localExecutionConfig(jsontext.Value(`{"endAt":"2026-12-01T02:00:00Z","invocation":{"automationID":"task_x","event":{"channelID":"ch_1","type":"rpa.failed","time":"2026-12-01T02:00:00Z","data":{"time":"2026-12-01T02:00:00Z","step":3}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		EndAt      string `json:"endAt"`
		Invocation struct {
			AutomationID string `json:"automationID"`
			Event        struct {
				Time string         `json:"time"`
				Data map[string]any `json:"data"`
			} `json:"event"`
		} `json:"invocation"`
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	if got.EndAt != "2026-12-01T10:00:00+08:00" || got.Invocation.Event.Time != "2026-12-01T10:00:00+08:00" || got.Invocation.AutomationID != "task_x" {
		t.Fatalf("localized config = %s", out)
	}
	if got.Invocation.Event.Data["time"] != "2026-12-01T02:00:00Z" || got.Invocation.Event.Data["step"] != float64(3) {
		t.Fatalf("event data changed: %s", out)
	}
}
