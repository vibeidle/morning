package http

import (
	"context"
	"encoding/json/jsontext"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/base/auth"
	baseconf "github.com/vibeidle/morning/internal/base/conf"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	channelservice "github.com/vibeidle/morning/internal/morning/service/channel"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestToolPage(t *testing.T) {
	t.Parallel()
	channelID := base.NewChannelID()
	items := []model.ChannelTool{{ChannelID: channelID, Name: "custom.alpha"}, {ChannelID: channelID, Name: "custom.beta"}}
	for _, page := range []model.Page{{After: toolPosition(items[0]), Limit: 1}, {Before: database.KeyPageEnd, Limit: 1}} {
		rows, err := toolPage(items, page)
		if err != nil || len(rows) != 1 || rows[0].Name != "custom.beta" {
			t.Fatal(rows, err)
		}
	}
	rows, err := toolPage(items, model.Page{Before: toolPosition(items[0]), Limit: 1})
	if err != nil || len(rows) != 0 {
		t.Fatal(rows, err)
	}
}

type delayedToolCalls struct {
	ChannelService
	stream bool
	fail   bool
}

func (*delayedToolCalls) GetChannel(_ context.Context, id string) (model.Channel, error) {
	return model.Channel{ID: base.ChannelID(id)}, nil
}

func (*delayedToolCalls) ToolCallTimeout(base.ChannelID, string) time.Duration { return time.Second }

func (calls *delayedToolCalls) CallTool(_ context.Context, _ model.ToolInvocation, emit func(model.ToolFrame) error) (jsontext.Value, error) {
	if calls.stream {
		time.Sleep(45 * time.Second)
	} else {
		time.Sleep(8 * time.Second)
	}
	if calls.fail {
		return jsontext.Value(`{"partial":true}`), errors.ErrUnavailable
	}
	if calls.stream {
		if err := emit(model.ToolFrame{}); err != nil {
			return nil, err
		}
		if err := emit(model.ToolFrame{ID: 1, Event: "done", Data: jsontext.Value(`{"ok":true}`)}); err != nil {
			return nil, err
		}
	}
	return jsontext.Value(`{"ok":true}`), nil
}

// deadlineToolWriter models the server deadline using synctest's virtual clock.
type deadlineToolWriter struct {
	*httptest.ResponseRecorder
	deadline time.Time
}

func (writer *deadlineToolWriter) SetWriteDeadline(deadline time.Time) error {
	writer.deadline = deadline
	return nil
}

func (writer *deadlineToolWriter) Write(raw []byte) (int, error) {
	if !time.Now().Before(writer.deadline) {
		return 0, os.ErrDeadlineExceeded
	}
	return writer.ResponseRecorder.Write(raw)
}

// TestCallToolWriteDeadline runs serially because its synctest bubbles own the timers and goroutines.
func TestCallToolWriteDeadline(t *testing.T) {
	for _, stream := range []bool{false, true} {
		for _, fail := range []bool{false, true} {
			synctest.Test(t, func(t *testing.T) {
				calls := &delayedToolCalls{stream: stream, fail: fail}
				service := &Service{channels: calls}
				authentication, err := auth.New(baseconf.AuthConfig{CookieName: "session"}, "", auth.Verifiers{Bearer: func(context.Context, string) (*auth.Principal, error) {
					return &auth.Principal{Kind: auth.LocalAdmin, Subject: "operator"}, nil
				}})
				if err != nil {
					t.Fatal(err)
				}
				router := gin.New()
				router.POST("/channels/:channelID/call", authentication.Middleware(), service.handleCallTool)
				body := `{"name":"test.tool"}`
				if stream {
					body = `{"name":"test.tool","stream":true}`
				}
				request := httptest.NewRequest(http.MethodPost, "/channels/"+string(base.NewChannelID())+"/call", strings.NewReader(body))
				request.Header.Set("Authorization", "Bearer fixture")
				request.Header.Set("Content-Type", "application/json")
				start := time.Now()
				writer := &deadlineToolWriter{ResponseRecorder: httptest.NewRecorder(), deadline: start.Add(40 * time.Second)}
				router.ServeHTTP(writer, request)
				wantStatus, wantBody := 200, `"ok":true`
				if fail {
					wantStatus, wantBody = 503, `"partial":true`
				}
				if writer.Code != wantStatus || !strings.Contains(writer.Body.String(), wantBody) {
					t.Fatalf("stream=%t fail=%t: %d %s", stream, fail, writer.Code, writer.Body.String())
				}
				if stream && !fail && !strings.Contains(writer.Body.String(), "event: done\n") {
					t.Fatal("stream lost completion frame", writer.Body.String())
				}
			})
		}
	}
}

type errorToolCalls struct{ ChannelService }

func (errorToolCalls) GetChannel(_ context.Context, id string) (model.Channel, error) {
	return model.Channel{ID: base.ChannelID(id)}, nil
}

func (errorToolCalls) ToolCallTimeout(base.ChannelID, string) time.Duration { return time.Second }

func (errorToolCalls) CallTool(_ context.Context, _ model.ToolInvocation, emit func(model.ToolFrame) error) (jsontext.Value, error) {
	for _, frame := range []model.ToolFrame{
		{},
		{ID: 1, Event: "progress", Data: jsontext.Value(`{"count":1}`)},
		{ID: 2, Event: "error", Data: jsontext.Value(`{"code":"channel.tool_not_found","message":"The requested tool is no longer available."}`)},
	} {
		if err := emit(frame); err != nil {
			return nil, err
		}
	}
	return nil, base.ErrToolNotFound.New("The requested tool is no longer available.")
}

func TestCallToolStreamPreservesErrorFrame(t *testing.T) {
	t.Parallel()
	service := &Service{channels: errorToolCalls{}}
	authentication, err := auth.New(baseconf.AuthConfig{CookieName: "session"}, "", auth.Verifiers{Bearer: func(context.Context, string) (*auth.Principal, error) {
		return &auth.Principal{Kind: auth.LocalAdmin, Subject: "operator"}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	router.POST("/channels/:channelID/call", authentication.Middleware(), service.handleCallTool)
	request := httptest.NewRequest(http.MethodPost, "/channels/"+string(base.NewChannelID())+"/call", strings.NewReader(`{"name":"test.tool","stream":true}`))
	request.Header.Set("Authorization", "Bearer fixture")
	request.Header.Set("Content-Type", "application/json")
	writer := httptest.NewRecorder()
	router.ServeHTTP(writer, request)
	want := ": ping\n\nid: 1\nevent: progress\ndata: {\"count\":1}\n\nid: 2\nevent: error\ndata: {\"code\":\"channel.tool_not_found\",\"message\":\"The requested tool is no longer available.\"}\n\n"
	if writer.Code != http.StatusOK || writer.Header().Get("Content-Type") != "text/event-stream" || writer.Body.String() != want {
		t.Fatalf("SSE error response changed: status=%d, content-type=%q, body=%q; want body=%q", writer.Code, writer.Header().Get("Content-Type"), writer.Body.String(), want)
	}
}

type slowPluginViewService struct {
	PluginViewService
	delay time.Duration
}

func (s slowPluginViewService) CallView(_ context.Context, _, _, _ string, _ jsontext.Value) (string, error) {
	time.Sleep(s.delay)
	return `{"done":true}`, nil
}

type slowCatalogService struct {
	CatalogService
	delay time.Duration
}

func (s slowCatalogService) Call(_ context.Context, _, _ string, _ jsontext.Value) (string, error) {
	time.Sleep(s.delay)
	return `{"ok":true}`, nil
}

type slowChannelTimeout struct {
	ChannelService
	timeout time.Duration
}

func (s slowChannelTimeout) ToolCallTimeout(base.ChannelID, string) time.Duration { return s.timeout }
func (s slowChannelTimeout) ToolTimeoutMax() time.Duration                        { return s.timeout }

func TestLongRunningPluginViewAndCatalogCallsExtendHTTPWriteDeadline(t *testing.T) {
	t.Parallel()
	channelID := base.NewChannelID()
	service := &Service{
		pluginViews: slowPluginViewService{delay: 250 * time.Millisecond},
		catalog:     slowCatalogService{delay: 250 * time.Millisecond},
		channels:    slowChannelTimeout{timeout: 180 * time.Second},
	}
	authentication, err := auth.New(baseconf.AuthConfig{CookieName: "deadline-test"}, "", auth.Verifiers{Bearer: func(context.Context, string) (*auth.Principal, error) {
		return &auth.Principal{Kind: auth.LocalAdmin, Subject: "operator"}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	api := router.Group("/api/v1", authentication.Middleware(), toolCaller)
	api.POST("/call", service.requireAdmin, service.handleCallFunction)
	service.initViewRouter(api)

	server := httptest.NewUnstartedServer(router)
	server.Config.WriteTimeout = 100 * time.Millisecond
	server.Start()
	defer server.Close()

	for _, tc := range []struct {
		name string
		path string
		body string
		want string
	}{
		{"plugin-view-call", "/api/v1/views/plugin/local-plugin/call", `{"name":"slow","args":{}}`, `\"done\":true`},
		{"catalog-channel-call", "/api/v1/call", `{"name":"channel.` + string(channelID) + `.media.download","args":{}}`, `\"ok\":true`},
		{"catalog-plugin-call", "/api/v1/call", `{"name":"local-plugin.slow","args":{}}`, `\"ok\":true`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+tc.path, strings.NewReader(tc.body))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer fixture")
			req.Header.Set("Content-Type", "application/json")
			resp, err := server.Client().Do(req)
			if err != nil {
				t.Fatalf("request failed before extended write deadline: %v", err)
			}
			defer resp.Body.Close()
			raw, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatalf("read response body: %v", err)
			}
			if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), tc.want) {
				t.Fatalf("status=%d body=%s", resp.StatusCode, string(raw))
			}
		})
	}
}

type stubSearchTools struct {
	ChannelService
	items []model.ChannelTool
}

func (s stubSearchTools) SearchTools(_ context.Context, channelID base.ChannelID, _ string) ([]model.ChannelTool, error) {
	out := make([]model.ChannelTool, 0, len(s.items))
	for _, item := range s.items {
		if channelID != "" && item.ChannelID != channelID {
			continue
		}
		out = append(out, item)
	}
	return out, nil
}

func TestChannelToolsExcludeStandardAndPermissions(t *testing.T) {
	t.Parallel()
	chID := base.NewChannelID()
	items := []model.ChannelTool{
		{ChannelID: chID, Name: "calendar.create_event", Title: "Create event", ReadOnly: false, Online: false},
		{ChannelID: chID, Name: "calendar.list_events", Title: "List events", ReadOnly: true, Online: false},
		{ChannelID: chID, Name: "message.send", Title: "Send message", ReadOnly: false, Online: false},
		{ChannelID: chID, Name: "session.list", Title: "List sessions", ReadOnly: true, Online: false},
	}
	service := &Service{channels: stubSearchTools{items: items}}

	run := func(t *testing.T, principal *auth.Principal, rawURL string) *httptest.ResponseRecorder {
		t.Helper()
		authentication, err := auth.New(baseconf.AuthConfig{CookieName: "session"}, "", auth.Verifiers{Bearer: func(context.Context, string) (*auth.Principal, error) {
			return principal, nil
		}})
		if err != nil {
			t.Fatal(err)
		}
		router := gin.New()
		router.GET("/api/v1/channeltools", authentication.Middleware(), service.handleChannelTools)
		req := httptest.NewRequest(http.MethodGet, rawURL, nil)
		req.Header.Set("Authorization", "Bearer fixture")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	admin := &auth.Principal{Kind: auth.LocalAdmin, Subject: "operator"}

	rec := run(t, admin, "/api/v1/channeltools?channelID="+string(chID))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"message.send"`) || !strings.Contains(rec.Body.String(), `"calendar.create_event"`) {
		t.Fatalf("default response: %d %s", rec.Code, rec.Body.String())
	}

	rec = run(t, admin, "/api/v1/channeltools?channelID="+string(chID)+"&excludeStandard=true")
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), `"message.send"`) || strings.Contains(rec.Body.String(), `"session.list"`) || !strings.Contains(rec.Body.String(), `"calendar.create_event"`) || !strings.Contains(rec.Body.String(), `"calendar.list_events"`) {
		t.Fatalf("excludeStandard=true response: %d %s", rec.Code, rec.Body.String())
	}

	rec = run(t, admin, "/api/v1/channeltools?channelID="+string(chID)+"&excludeStandard=false")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"message.send"`) || !strings.Contains(rec.Body.String(), `"calendar.create_event"`) {
		t.Fatalf("excludeStandard=false response: %d %s", rec.Code, rec.Body.String())
	}

	rec = run(t, admin, "/api/v1/channeltools?excludeStandard=notabool")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid excludeStandard status=%d body=%s, want 400", rec.Code, rec.Body.String())
	}

	ro := auth.NewAPIKeyPrincipal(auth.APIKeyGrant{
		ID:                 "ak_ro",
		ChannelPermissions: []base.ChannelPermission{{ChannelID: string(chID), ReadOnly: true}},
	})
	rec = run(t, ro, "/api/v1/channeltools?channelID="+string(chID)+"&excludeStandard=true")
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), `"calendar.create_event"`) || strings.Contains(rec.Body.String(), `"session.list"`) || !strings.Contains(rec.Body.String(), `"calendar.list_events"`) {
		t.Fatalf("read-only excludeStandard=true response: %d %s", rec.Code, rec.Body.String())
	}
}

type linkedToolsRouter struct {
	catalog []model.RemoteChannel
}

func (*linkedToolsRouter) DeleteRemoteChannel(context.Context, base.ChannelID) error { return nil }
func (r *linkedToolsRouter) RemoteCatalog() []model.RemoteChannel                    { return r.catalog }
func (*linkedToolsRouter) RemoteRequest(context.Context, base.ChannelID, string, *http.Request) (*http.Response, error) {
	return nil, errors.ErrUnavailable
}

func TestCallToolLinkedChannelUngrantedReturns403(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		channels, err := channelservice.New(4, channelservice.ToolConfig{Timeout: 2 * time.Second}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = channels.Close() })
		remoteCh := base.NewChannelID()
		chRow := model.Channel{
			ID:          remoteCh,
			MorningID:   base.NewMorningID(),
			ChannelType: "discord",
			AccountID:   "linked-acct",
			Name:        "linked-channel",
			Finger:      "linked-finger",
		}
		if err := handle.Write().WithContext(t.Context()).Create(&chRow).Error; err != nil {
			t.Fatal(err)
		}
		if err := store.SetChannelEnablement(t.Context(), remoteCh, model.ChannelEnablementEnabled); err != nil {
			t.Fatal(err)
		}
		channels.SetRemotes(&linkedToolsRouter{
			catalog: []model.RemoteChannel{{
				Channel:     chRow,
				MorningName: "remote-morning",
				Online:      true,
				Tools: []model.ChannelTool{{
					ChannelID:   remoteCh,
					Name:        "session.list",
					Title:       "List sessions",
					ReadOnly:    true,
					Online:      true,
					InputSchema: jsontext.Value(`{"type":"object"}`),
				}},
			}},
		})
		authentication, err := auth.New(baseconf.AuthConfig{CookieName: "session"}, "", auth.Verifiers{Bearer: func(context.Context, string) (*auth.Principal, error) {
			return &auth.Principal{Kind: auth.LocalAdmin, Subject: "operator", Admin: true}, nil
		}})
		if err != nil {
			t.Fatal(err)
		}
		service := &Service{channels: channels}
		router := gin.New()
		router.POST("/api/v1/channels/:channelID/call", authentication.Middleware(), service.handleCallTool)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/channels/"+string(remoteCh)+"/call", strings.NewReader(`{"name":"message.send","arguments":{}}`))
		req.Header.Set("Authorization", "Bearer fixture")
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), `"common.permission_denied"`) {
			t.Fatalf("linked ungranted tool: status=%d body=%s, want 403 common.permission_denied", rec.Code, rec.Body.String())
		}
	})
}
