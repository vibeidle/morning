package http

import (
	"context"
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/channelclient"
	baseconf "github.com/vibeidle/morning/internal/base/conf"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	channelservice "github.com/vibeidle/morning/internal/morning/service/channel"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/errors/errhttp"
)

// contextChannels filters in-memory messages by time range to verify the context bundle's message window and after semantics.
type contextChannels struct {
	ChannelService
	channel  model.Channel
	messages []model.Message
	err      error
	pageSize int
	cycle    bool
}

func (c *contextChannels) Info(context.Context) (model.Channel, error) {
	return c.channel, nil
}

func (c *contextChannels) SessionContextMessages(ctx context.Context, id base.ChannelID, q model.MessageQuery, after string) ([]model.Message, error) {
	return c.ChannelService.SessionContextMessages(model.WithToolCaller(ctx, "user", "context-reader"), id, q, after)
}

// ServeHTTP simulates only source pages; continuation uses the real Channel service rather than reimplementing it in the fixture.
func (c *contextChannels) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	name, args := channeltest.Call(r)
	messageResp := func(m model.Message) channelclient.MessageResp {
		return channelclient.MessageResp{ID: m.ID, SessionID: m.SessionID, SenderID: m.SenderID, Type: m.Type, Content: m.Content, Time: m.Time}
	}
	var data any
	var err error
	switch name {
	case channelclient.ToolMessageGet:
		var message model.Message
		message, err = c.GetMessage(r.Context(), c.channel.ID, args.Get("sessionID"), args.Get("messageID"))
		data = messageResp(message)
	case channelclient.ToolMessageList:
		limit, _ := strconv.Atoi(args.Get("limit"))
		var page model.MessagePage
		page, err = c.ListMessages(r.Context(), c.channel.ID, model.MessageQuery{SessionID: args.Get("sessionID"), Start: args.Get("start"), End: args.Get("end"), After: args.Get("after"), Limit: limit})
		items := make([]channelclient.MessageResp, 0, len(page.Items))
		for _, message := range page.Items {
			items = append(items, messageResp(message))
		}
		data = channelclient.MessagePage{Items: items, Pagination: page.Pagination}
	default:
		err = errors.ErrNotFound
	}
	code := "ok"
	w.Header().Set("Content-Type", "application/json")
	if err != nil {
		report := errors.Describe(err)
		code = report.Code
		w.WriteHeader(errhttp.Status(report.Kind))
	}
	_ = json.MarshalWrite(w, struct {
		Code string `json:"code"`
		Data any    `json:"data"`
	}{Code: code, Data: data})
}

func (c *contextChannels) GetChannel(context.Context, string) (model.Channel, error) {
	return c.channel, nil
}

func (c *contextChannels) GetMessage(_ context.Context, _ base.ChannelID, sessionID, id string) (model.Message, error) {
	for _, message := range c.messages {
		if message.SessionID == sessionID && message.ID == id {
			return message, nil
		}
	}
	return model.Message{}, errors.ErrNotFound
}

func (c *contextChannels) ListMessages(_ context.Context, _ base.ChannelID, q model.MessageQuery) (model.MessagePage, error) {
	if c.err != nil {
		return model.MessagePage{}, c.err
	}
	items := []model.Message{}
	start, end := time.Time{}, time.Time{}
	var err error
	if q.Start != "" {
		if start, err = time.Parse(time.RFC3339Nano, q.Start); err != nil {
			return model.MessagePage{}, err
		}
	}
	if q.End != "" {
		if end, err = time.Parse(time.RFC3339Nano, q.End); err != nil {
			return model.MessagePage{}, err
		}
	}
	for _, message := range c.messages {
		if message.SessionID != q.SessionID || !start.IsZero() && message.Time.Before(start) || !end.IsZero() && !message.Time.Before(end) {
			continue
		}
		items = append(items, message)
	}
	offset := 0
	if q.After != "" {
		offset, err = strconv.Atoi(q.After)
		if err != nil || offset > len(items) {
			return model.MessagePage{}, errors.ErrInvalidArgument
		}
	}
	limit := max(q.Limit, 1)
	if c.pageSize > 0 {
		limit = min(limit, c.pageSize)
	}
	endIndex := min(offset+limit, len(items))
	page := model.MessagePage{Items: items[offset:endIndex]}
	if endIndex < len(items) {
		page.Pagination.HasMoreAfter = true
		page.Pagination.AfterCursor = strconv.Itoa(endIndex)
		if c.cycle && endIndex == 3 {
			page.Pagination.AfterCursor = "1"
		}
	}
	return page, nil
}

// contextAutomations provides only session state reads.
type contextAutomations struct {
	AutomationService
	states []model.AutomationSessionState
	err    error
}

func (a *contextAutomations) SessionStates(context.Context, base.ChannelID, string) ([]model.AutomationSessionState, error) {
	return a.states, a.err
}

// contextFixture constructs the minimal services and in-memory source required for the context bundle route.
func contextFixture(t *testing.T, handle *database.Handle) (*contextChannels, *contextAutomations, *gin.Engine) {
	t.Helper()
	channel := model.Channel{ID: base.NewChannelID(), ChannelType: "mock", AccountID: "context"}
	start := time.Date(2026, 10, 22, 9, 0, 0, 0, time.UTC)
	empty, err := sqltype.ParseJSON([]byte("[]"))
	if err != nil {
		t.Fatal(err)
	}
	message := func(id string, at time.Time, content string) model.Message {
		return model.Message{ID: id, ChannelID: channel.ID, SessionID: "room", SenderID: "alice", Type: "text", Time: at, Content: content, Media: empty, Mentions: empty}
	}
	channels := &contextChannels{channel: channel, messages: []model.Message{
		message("m1", start, "第一条"),
		message("m2", start.Add(time.Minute), "第二条"),
		message("m3", start.Add(2*time.Minute), "第三条"),
	}}
	manager, err := channelservice.New(4, channelservice.ToolConfig{Timeout: time.Second, TimeoutMax: 600 * time.Second, RetentionDays: 7, RetentionCount: 100000}, db.New(handle), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = manager.Close() })
	channeltest.Connect(t, manager, channels, nil)
	registered, err := manager.ListChannels(t.Context(), model.Page{})
	if err != nil || len(registered) != 1 {
		t.Fatalf("registered channels = %v, %v", registered, err)
	}
	channel.ID = registered[0].ID
	channels.channel = channel
	channels.ChannelService = manager
	for i := range channels.messages {
		channels.messages[i].ChannelID = channel.ID
	}
	skipped := start.Add(time.Minute)
	decided := skipped.Add(time.Minute)
	automations := &contextAutomations{states: []model.AutomationSessionState{
		{AutomationID: base.NewTaskID(), ChannelID: channel.ID, SessionID: "room", PendingMessageID: "m3", SkippedCount: 1, LastSkipReason: "run_failed", LastSkipAt: &skipped, UpdatedAt: decided},
	}}
	service := &Service{channels: channels, automations: automations}
	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Request = c.Request.WithContext(auth.WithPrincipal(c.Request.Context(), &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin}))
		c.Next()
	})
	router.GET("/sessions/:channelID/:sessionID/context", service.handleSessionContext)
	return channels, automations, router
}

// The context bundle returns recent messages and Automation budget and skip state.
func TestSessionContext(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		channels, automations, router := contextFixture(t, handle)
		code, envelope := callRunAPI(t, router, "GET", "/sessions/"+string(channels.channel.ID)+"/room/context", "")
		if code != http.StatusOK {
			t.Fatalf("context status = %d (%v)", code, envelope)
		}
		data := envelope["data"].(map[string]any)
		if data["channelID"] != string(channels.channel.ID) || data["sessionID"] != "room" {
			t.Fatalf("context scope = %v", data)
		}
		messages := data["messages"].([]any)
		if len(messages) != 3 || messages[0].(map[string]any)["id"] != "m1" || messages[2].(map[string]any)["id"] != "m3" {
			t.Fatalf("context messages = %v", messages)
		}
		if len(data) != 4 {
			t.Fatalf("context must contain only channelID/sessionID/messages/automations: %v", data)
		}
		states := data["automations"].([]any)
		if len(states) != 1 {
			t.Fatalf("automations = %v", states)
		}
		state := states[0].(map[string]any)
		if state["automationID"] != string(automations.states[0].AutomationID) || state["pendingMessageID"] != "m3" || state["skippedCount"] != float64(1) || state["lastSkipReason"] != "run_failed" {
			t.Fatalf("automation state = %v", state)
		}

		code, envelope = callRunAPI(t, router, "GET", "/sessions/"+string(channels.channel.ID)+"/room/context?after=m1", "")
		if code != http.StatusOK {
			t.Fatalf("after context status = %d (%v)", code, envelope)
		}
		messages = envelope["data"].(map[string]any)["messages"].([]any)
		if len(messages) != 2 || messages[0].(map[string]any)["id"] != "m2" || messages[1].(map[string]any)["id"] != "m3" {
			t.Fatalf("after messages = %v", messages)
		}
		code, envelope = callRunAPI(t, router, "GET", "/sessions/"+string(channels.channel.ID)+"/room/context?after=m3", "")
		if code != http.StatusOK || len(envelope["data"].(map[string]any)["messages"].([]any)) != 0 {
			t.Fatalf("after last message = %d (%v)", code, envelope)
		}

		code, envelope = callRunAPI(t, router, "GET", "/sessions/"+string(channels.channel.ID)+"/room/context?limit=2", "")
		if code != http.StatusOK || len(envelope["data"].(map[string]any)["messages"].([]any)) != 2 {
			t.Fatalf("limited context = %d (%v)", code, envelope)
		}
		if code, _ := callRunAPI(t, router, "GET", "/sessions/"+string(channels.channel.ID)+"/room/context?limit=201", ""); code != http.StatusBadRequest {
			t.Fatalf("oversized limit status = %d", code)
		}
		if code, _ := callRunAPI(t, router, "GET", "/sessions/"+string(channels.channel.ID)+"/room/context?after=unknown", ""); code != http.StatusNotFound {
			t.Fatalf("unknown anchor message status = %d", code)
		}

		automations.states = nil
		service := &Service{channels: channels, automations: automations}
		router = gin.New()
		router.Use(func(c *gin.Context) {
			c.Request = c.Request.WithContext(auth.WithPrincipal(c.Request.Context(), &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin}))
			c.Next()
		})
		router.GET("/sessions/:channelID/:sessionID/context", service.handleSessionContext)
		code, envelope = callRunAPI(t, router, "GET", "/sessions/"+string(channels.channel.ID)+"/new/context", "")
		if code != http.StatusOK {
			t.Fatalf("empty context status = %d (%v)", code, envelope)
		}
		data = envelope["data"].(map[string]any)
		for _, key := range []string{"messages", "automations"} {
			if items, ok := data[key].([]any); !ok || len(items) != 0 {
				t.Fatalf("empty %s = %v", key, data[key])
			}
		}

		channels.err = errors.ErrUnavailable.New("Channel is offline")
		if code, _ := callRunAPI(t, router, "GET", "/sessions/"+string(channels.channel.ID)+"/room/context", ""); code != http.StatusServiceUnavailable {
			t.Fatalf("offline context status = %d", code)
		}
	})
}

func TestSessionContextAfterSameTime(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		for _, pageSize := range []int{1, 2, 200} {
			t.Run(strconv.Itoa(pageSize), func(t *testing.T) {
				channels, _, router := contextFixture(t, handle)
				message := channels.messages[0]
				channels.messages = nil
				for _, id := range []string{"z", "anchor", "b", "a", "last"} {
					message.ID = id
					channels.messages = append(channels.messages, message)
				}
				channels.pageSize = pageSize
				path := "/sessions/" + string(channels.channel.ID) + "/room/context?after=anchor&limit=2"
				code, envelope := callRunAPI(t, router, "GET", path, "")
				if code != http.StatusOK {
					t.Fatalf("context = %d %v", code, envelope)
				}
				messages := envelope["data"].(map[string]any)["messages"].([]any)
				if len(messages) != 2 || messages[0].(map[string]any)["id"] != "b" || messages[1].(map[string]any)["id"] != "a" {
					t.Fatalf("after same time = %v", messages)
				}
			})
		}
	})
}

func TestSessionContextAfterCursorCycle(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		channels, _, router := contextFixture(t, handle)
		message := channels.messages[0]
		channels.messages = nil
		for _, id := range []string{"a", "b", "c", "anchor"} {
			message.ID = id
			channels.messages = append(channels.messages, message)
		}
		channels.pageSize, channels.cycle = 1, true
		path := "/sessions/" + string(channels.channel.ID) + "/room/context?after=anchor&limit=2"
		code, envelope := callRunAPI(t, router, "GET", path, "")
		if code != http.StatusBadGateway || envelope["code"] != "common.upstream_error" {
			t.Fatalf("cursor cycle = %d %v", code, envelope)
		}
		if data, ok := envelope["data"].(map[string]any); !ok || data["reason"] != "invalid_pagination" {
			t.Fatalf("cursor cycle data = %v", envelope)
		}
	})
}

// Channel read permission must not expose administrator-only Automation accounting.
func TestSessionContextRouteAuthorization(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		channels, automations, _ := contextFixture(t, handle)
		service := testService(t, "context-session")
		service.channels, service.automations = channels, automations
		reader := &auth.Principal{Kind: auth.APIKey, APIKeyID: "context-reader", Subject: "context-reader", ChannelPermissions: []base.ChannelPermission{{ChannelID: string(channels.channel.ID), ReadOnly: true}}}
		if !reader.CanReadChannel(string(channels.channel.ID)) || reader.IsAdmin() {
			t.Fatal("reader must have Channel read permission without administration")
		}
		var err error
		service.auth, err = auth.New(baseconf.AuthConfig{CookieName: "context-session"}, "", auth.Verifiers{Bearer: func(_ context.Context, key string) (*auth.Principal, error) {
			switch key {
			case "reader":
				return reader, nil
			case "admin":
				return &auth.Principal{Kind: auth.APIKey, APIKeyID: "context-admin", Subject: "context-admin", Admin: true}, nil
			default:
				return nil, errors.ErrUnauthenticated
			}
		}})
		if err != nil {
			t.Fatal(err)
		}
		service.engine = newEngine(service.logs, nil)
		service.initRouter()
		for _, tc := range []struct {
			name, key string
			status    int
		}{
			{"anonymous", "", http.StatusUnauthorized},
			{"reader", "reader", http.StatusForbidden},
			{"admin", "admin", http.StatusOK},
		} {
			t.Run(tc.name, func(t *testing.T) {
				req := httptest.NewRequest(http.MethodGet, "/api/v1/sessions/"+string(channels.channel.ID)+"/room/context", nil)
				if tc.key != "" {
					req.Header.Set("Authorization", "Bearer "+tc.key)
				}
				w := httptest.NewRecorder()
				service.Handler().ServeHTTP(w, req)
				if w.Code != tc.status {
					t.Fatalf("context caller=%q got %d want %d: %s", tc.name, w.Code, tc.status, w.Body)
				}
				var envelope map[string]any
				if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil {
					t.Fatal(err)
				}
				if tc.status != http.StatusOK {
					if _, ok := envelope["data"]; ok {
						t.Fatalf("denied context leaked data: %s", w.Body)
					}
					for _, secret := range []string{channels.messages[0].Content, string(automations.states[0].AutomationID), "pendingMessageID", "budgetTokensUsed"} {
						if strings.Contains(w.Body.String(), secret) {
							t.Fatalf("denied context leaked %q: %s", secret, w.Body)
						}
					}
					return
				}
				data, ok := envelope["data"].(map[string]any)
				if !ok || len(data) != 4 || data["channelID"] != string(channels.channel.ID) || data["sessionID"] != "room" {
					t.Fatalf("context fields = %v", envelope)
				}
				messages, ok := data["messages"].([]any)
				if !ok || len(messages) != 3 || messages[0].(map[string]any)["content"] != channels.messages[0].Content {
					t.Fatalf("context messages = %v", data["messages"])
				}
				states, ok := data["automations"].([]any)
				if !ok || len(states) != 1 || states[0].(map[string]any)["pendingMessageID"] != "m3" {
					t.Fatalf("context automations = %v", data["automations"])
				}
			})
		}
	})
}
