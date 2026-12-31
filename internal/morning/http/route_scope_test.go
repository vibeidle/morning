package http

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/base/auth"
	baseconf "github.com/vibeidle/morning/internal/base/conf"
	"github.com/vibeidle/morning/internal/morning/model"
)

type routeScopeChannels struct{ ChannelService }

func (routeScopeChannels) ListChannels(context.Context, model.Page) ([]model.Channel, error) {
	return nil, nil
}

func publicOrSharedAPIV1Routes() []string {
	const api = "/api/v1"
	const channel = api + "/channels/:channelID"
	const session = channel + "/sessions/:sessionID"
	const message = session + "/messages/:messageID"
	routes := []string{}
	for _, path := range []string{api + "/me", api + "/events", api + "/resolve", api + "/channels", api + "/directory", api + "/directory/summary", api + "/identities/detail", api + "/identities/stats", api + "/identities/groups", api + "/identities/messages", api + "/identities/sessions", api + "/identities/content", api + "/identities/relations", api + "/channeltools", channel, channel + "/tools", channel + "/tools/:name", channel + "/tasks", channel + "/contacts", channel + "/contacts/:contactID", channel + "/groups", channel + "/groups/:groupID", channel + "/groups/:groupID/members", channel + "/sessions", channel + "/sessions/search", channel + "/messages", channel + "/messages/search", session, session + "/messages", session + "/messages/estimate", message, message + "/context", message + "/submessages", session + "/subsessions/:subID"} {
		routes = append(routes, "GET "+path)
	}
	for _, path := range []string{api + "/login", api + "/logout", api + "/fileaction/upload", api + "/messages/search", channel + "/call", channel + "/messages", session + "/cancel", api + "/views/channel/:channelID/call"} {
		routes = append(routes, "POST "+path)
	}
	routes = append(routes,
		"GET "+api+"/views/channel/:channelID/file",
		"GET "+api+"/views/channel/:channelID/:sha",
		"GET "+api+"/views/kv",
		"PUT "+api+"/views/kv",
		"PATCH "+api+"/views/kv",
		"DELETE "+api+"/views/kv",
		"GET "+api+"/views/plugins",
		"GET "+api+"/views/plugin/:name/:entryID/:sha",
		"POST "+api+"/views/plugin/:name/call",
		"GET "+api+"/views/plugin/:name/config",
		"GET "+api+"/plugins/:name/board/:pageID",
	)
	slices.Sort(routes)
	return routes
}

func workspaceReadAPIV1Routes() []string {
	const api = "/api/v1"
	const ws = api + "/workspace"
	routes := []string{
		"GET " + api + "/identities/avatar",
		"GET " + api + "/identities/references",
		"POST " + api + "/refs",
		"GET " + ws + "/files",
		"GET " + ws + "/files/list",
		"GET " + ws + "/nodes",
		"GET " + ws + "/summary",
		"GET " + ws + "/backlinks",
		"POST " + ws + "/search",
		"GET " + ws + "/tables/:id",
		"POST " + ws + "/tables/:id/rows/query",
		"POST " + ws + "/tables/:id/rows/window",
		"GET " + ws + "/tables/:id/views",
		"GET " + ws + "/tables/:id/views/:vid",
	}
	slices.Sort(routes)
	return routes
}

func TestSharedBusinessRoutes(t *testing.T) {
	t.Parallel()
	wantShared := publicOrSharedAPIV1Routes()
	wantWorkspaceRead := workspaceReadAPIV1Routes()
	var shared []string
	var workspaceRead []string
	service := &Service{engine: gin.New(), auth: &auth.Service{}}
	service.engine.Use(func(ctx *gin.Context) {
		names := ctx.HandlerNames()
		hasAdmin := slices.ContainsFunc(names, func(name string) bool { return strings.HasSuffix(name, ".(*Service).requireAdmin-fm") })
		hasWorkspaceRead := slices.ContainsFunc(names, func(name string) bool { return strings.HasSuffix(name, ".(*Service).requireWorkspaceRead-fm") })
		if !hasAdmin {
			route := ctx.Request.Method + " " + ctx.FullPath()
			if hasWorkspaceRead {
				workspaceRead = append(workspaceRead, route)
			} else {
				shared = append(shared, route)
			}
		}
		ctx.Abort()
	})
	service.initRouter()
	for _, route := range service.engine.Routes() {
		switch route.Method + " " + route.Path {
		case "GET /api/link", "POST /api/channel", "POST /api/channel/heartbeat", "GET /api/channel/tunnel", "POST /api/channel/events", "POST /api/channel/tasks":
			continue
		}
		if strings.HasPrefix(route.Path, "/api/") {
			service.engine.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(route.Method, route.Path, nil))
		}
	}
	slices.Sort(shared)
	slices.Sort(workspaceRead)
	if !slices.Equal(shared, wantShared) {
		t.Errorf("business routes without administrator or workspaceRead gate:\ngot %v\nwant %v", shared, wantShared)
	}
	if !slices.Equal(workspaceRead, wantWorkspaceRead) {
		t.Errorf("business routes with workspaceRead gate:\ngot %v\nwant %v", workspaceRead, wantWorkspaceRead)
	}
}

func TestNonAdminScopedAPIKeyRejectedWith403(t *testing.T) {
	t.Parallel()
	publicOrShared := map[string]bool{}
	for _, route := range publicOrSharedAPIV1Routes() {
		publicOrShared[route] = true
	}

	authentication, err := auth.New(baseconf.AuthConfig{CookieName: "route-scope-fixture"}, "", auth.Verifiers{
		Bearer: func(context.Context, string) (*auth.Principal, error) {
			return &auth.Principal{
				Kind:          auth.APIKey,
				Subject:       "key_scoped",
				APIKeyID:      "key_scoped",
				Admin:         false,
				AllChannels:   true,
				MorningAccess: true,
			}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	service := &Service{engine: gin.New(), auth: authentication, channels: routeScopeChannels{}}
	service.initRouter()

	concretePath := func(pattern string) string {
		parts := strings.Split(pattern, "/")
		for i, part := range parts {
			if strings.HasPrefix(part, ":") || strings.HasPrefix(part, "*") {
				parts[i] = "fixture"
			}
		}
		return strings.Join(parts, "/")
	}

	checkedAdminRoutes := 0
	for _, route := range service.engine.Routes() {
		if !strings.HasPrefix(route.Path, "/api/v1/") {
			continue
		}
		key := route.Method + " " + route.Path
		if publicOrShared[key] {
			continue
		}
		checkedAdminRoutes++
		req := httptest.NewRequest(route.Method, concretePath(route.Path), nil)
		req.Header.Set("Authorization", "Bearer synthetic-scoped-key")
		rec := httptest.NewRecorder()
		service.engine.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s: non-admin scoped key (AllChannels=true, MorningAccess=true) got HTTP %d, want 403 (body=%s)", key, rec.Code, rec.Body.String())
		}
	}
	if checkedAdminRoutes == 0 {
		t.Fatal("expected admin /api/v1/* routes to be exercised")
	}

	sharedReq := httptest.NewRequest(http.MethodGet, "/api/v1/channels", nil)
	sharedReq.Header.Set("Authorization", "Bearer synthetic-scoped-key")
	sharedRec := httptest.NewRecorder()
	service.engine.ServeHTTP(sharedRec, sharedReq)
	if sharedRec.Code != http.StatusOK {
		t.Fatalf("positive control GET /api/v1/channels got HTTP %d, want 200 (body=%s)", sharedRec.Code, sharedRec.Body.String())
	}
}
