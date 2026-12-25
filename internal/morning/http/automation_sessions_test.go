package http

import (
	"context"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/base/auth"
	baseconf "github.com/vibeidle/morning/internal/base/conf"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
)

// stubSessionAutomationService provides only session state reads; other Automation operations are outside this case.
type stubSessionAutomationService struct {
	AutomationService
	rows []model.AutomationSessionState
	err  error
}

func (s *stubSessionAutomationService) Sessions(context.Context, string, base.TaskID) ([]model.AutomationSessionState, error) {
	return s.rows, s.err
}

// GET /automations/{automationID}/sessions returns pending messages, budgets, and skips, with times in the service TZ.
func TestListAutomationSessions(t *testing.T) {
	t.Parallel()
	skipped := time.Date(2026, 10, 21, 9, 30, 0, 0, time.UTC)
	updated := skipped.Add(2 * time.Minute)
	channel := base.NewChannelID()
	automations := &stubSessionAutomationService{rows: []model.AutomationSessionState{
		{ChannelID: channel, SessionID: "room", PendingMessageID: "m3", SkippedCount: 1, LastSkipReason: "run_failed", LastSkipAt: &skipped, UpdatedAt: updated},
	}}
	service := &Service{automations: automations, accounts: &stubAccountService{}}
	authentication, err := auth.New(baseconf.AuthConfig{CookieName: "test_session"}, "", auth.Verifiers{Bearer: func(context.Context, string) (*auth.Principal, error) {
		return &auth.Principal{Kind: auth.LocalAdmin, Subject: "usr_test"}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	group := router.Group("", authentication.Middleware())
	group.GET("/automations/:automationID/sessions", service.handleAutomationSessions)

	id := string(base.NewTaskID())
	code, envelope := callRunAPI(t, router, "GET", "/automations/"+id+"/sessions", "")
	if code != 200 {
		t.Fatalf("list status = %d (%v)", code, envelope)
	}
	items, ok := envelope["data"].(map[string]any)["items"].([]any)
	if !ok || len(items) != 1 {
		t.Fatalf("items = %v", envelope["data"])
	}
	item := items[0].(map[string]any)
	if item["channelID"] != string(channel) || item["sessionID"] != "room" || item["pendingMessageID"] != "m3" || item["skippedCount"] != float64(1) || item["lastSkipReason"] != "run_failed" {
		t.Fatalf("session item = %v", item)
	}
	if _, hasBudget := item["budgetTokensUsed"]; hasBudget {
		t.Fatalf("session item must not include removed budgetTokensUsed: %v", item)
	}
	if item["lastSkipAt"] != skipped.Local().Format(time.RFC3339) || item["updatedAt"] != updated.Local().Format(time.RFC3339) {
		t.Fatalf("session times = %v / %v", item["lastSkipAt"], item["updatedAt"])
	}

	automations.rows = []model.AutomationSessionState{{ChannelID: channel, SessionID: "quiet", UpdatedAt: updated}}
	code, envelope = callRunAPI(t, router, "GET", "/automations/"+id+"/sessions", "")
	if code != 200 {
		t.Fatalf("quiet session status = %d (%v)", code, envelope)
	}
	quiet := envelope["data"].(map[string]any)["items"].([]any)[0].(map[string]any)
	_, hasSkipTime := quiet["lastSkipAt"]
	_, hasSkipReason := quiet["lastSkipReason"]
	if quiet["sessionID"] != "quiet" || quiet["skippedCount"] != float64(0) || hasSkipTime || hasSkipReason {
		t.Fatalf("quiet session = %v", quiet)
	}

	automations.rows = nil
	code, envelope = callRunAPI(t, router, "GET", "/automations/"+id+"/sessions", "")
	if code != 200 || len(envelope["data"].(map[string]any)["items"].([]any)) != 0 {
		t.Fatalf("empty session list = %d (%v)", code, envelope)
	}
	if code, _ := callRunAPI(t, router, "GET", "/automations/not-a-task/sessions", ""); code != 400 {
		t.Fatalf("invalid automation ID status = %d", code)
	}
}
