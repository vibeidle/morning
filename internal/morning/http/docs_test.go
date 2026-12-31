package http

import (
	"encoding/json/v2"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/base/auth"

	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/version"
)

func TestOptionalReasonSerialization(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		schema    string
		value     any
		populated any
		fields    []string
	}{
		{"http.OutboxTaskResp", NewOutboxTaskResp(model.Outbox{}), NewOutboxTaskResp(model.Outbox{HoldReason: "approval_required", CancelReason: "user"}), []string{"holdReason", "cancelReason"}},
		{"http.SessionContextAutomationResp", sessionContextAutomationResp(model.AutomationSessionState{}), sessionContextAutomationResp(model.AutomationSessionState{LastSkipReason: "run_failed"}), []string{"lastSkipReason"}},
		{"http.AutomationSessionStateResp", AutomationSessionStateResp{}, AutomationSessionStateResp{LastSkipReason: "run_failed"}, []string{"lastSkipReason"}},
	} {
		t.Run(tc.schema, func(t *testing.T) {
			encoded, err := json.Marshal(tc.value)
			if err != nil {
				t.Fatal(err)
			}
			var value map[string]any
			if err := json.Unmarshal(encoded, &value); err != nil {
				t.Fatal(err)
			}
			populated, err := json.Marshal(tc.populated)
			if err != nil {
				t.Fatal(err)
			}
			var present map[string]any
			if err := json.Unmarshal(populated, &present); err != nil {
				t.Fatal(err)
			}
			for _, field := range tc.fields {
				if _, exists := value[field]; exists {
					t.Errorf("zero-value %s must be omitted, got %v", field, value[field])
				}
				want := "run_failed"
				switch field {
				case "holdReason":
					want = "approval_required"
				case "cancelReason":
					want = "user"
				}
				if present[field] != want {
					t.Errorf("populated %s=%v, want %s", field, present[field], want)
				}
			}
		})
	}
}

func TestEmbeddedDocs(t *testing.T) {
	t.Parallel()
	s := testService(t, "morning_session")
	for _, path := range []string{"/docs", "/docs/", "/docs/openapi.json", "/docs/scalar.js", "/docs/scalar-reference.js", "/docs/scalar-init.js", "/docs/scalar.LICENSE"} {
		for _, method := range []string{"GET", "HEAD"} {
			t.Run(method+path, func(t *testing.T) {
				w := httptest.NewRecorder()
				s.Handler().ServeHTTP(w, httptest.NewRequest(method, path, nil))
				if w.Code != 200 || (method == "HEAD" && w.Body.Len() != 0) || (method == "GET" && w.Body.Len() == 0) {
					t.Fatalf("status=%d bytes=%d", w.Code, w.Body.Len())
				}
				media := "application/json"
				switch {
				case path == "/docs" || path == "/docs/":
					media = "text/html"
				case strings.HasSuffix(path, ".js"):
					media = "javascript"
				case strings.HasSuffix(path, ".LICENSE"):
					media = "text/plain"
				}
				if !strings.Contains(w.Header().Get("Content-Type"), media) {
					t.Fatalf("%s %s media type: %s", method, path, w.Header().Get("Content-Type"))
				}
				if path == "/docs" || path == "/docs/" {
					if !strings.Contains(w.Header().Get("Content-Type"), "text/html") || !strings.Contains(w.Header().Get("Content-Security-Policy"), "connect-src 'self'") {
						t.Fatalf("documentation headers: %v", w.Header())
					}
				}
			})
		}
	}
	for _, path := range []string{"/docs/missing.js", "/docs/assets/", "/docs/../morning.go"} {
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 404 || w.Header().Get("Content-Type") != "application/json" {
			t.Fatalf("unexpected fallback for %s: %d", path, w.Code)
		}
	}
}

func TestOpenAPIContract(t *testing.T) {
	t.Parallel()
	s := testService(t, "custom_session")
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/docs/openapi.json", nil))
	var document struct {
		OpenAPI string
		Info    struct{ Description, Version string }
		Servers []struct{ URL string }
		Paths   map[string]map[string]struct {
			OperationID string
			Summary     string
			Description string
			Tags        []string
			Security    []map[string][]string
			Responses   map[string]struct {
				Content map[string]any
			}
		}
		Components struct {
			SecuritySchemes map[string]struct{ Type, Scheme, In, Name, BearerFormat string }
			Schemas         map[string]struct{ Properties map[string]any }
		}
	}
	if err := json.Unmarshal(w.Body.Bytes(), &document, json.MatchCaseInsensitiveNames(true)); err != nil {
		t.Fatal(err)
	}
	if document.OpenAPI != "3.1.0" || len(document.Servers) != 1 || document.Servers[0].URL != "/" {
		t.Fatalf("expected OpenAPI 3.1 and a same-origin server: %s, %+v; status=%d body=%s", document.OpenAPI, document.Servers, w.Code, w.Body)
	}
	if want := version.Current(); document.Info.Version != want {
		t.Fatalf("API version=%q, binary version=%q", document.Info.Version, want)
	}
	bearer := document.Components.SecuritySchemes["BearerAuth"]
	cookie := document.Components.SecuritySchemes["CookieAuth"]
	if len(document.Components.SecuritySchemes) != 2 || bearer.Type != "http" || bearer.Scheme != "bearer" || bearer.BearerFormat != "" || cookie.Type != "apiKey" || cookie.In != "cookie" || cookie.Name != "custom_session" {
		t.Fatalf("incorrect authentication schemes: %+v", document.Components.SecuritySchemes)
	}
	ids := map[string]bool{}
	for _, route := range s.engine.Routes() {
		if strings.HasPrefix(route.Path, "/docs") || strings.HasPrefix(route.Path, "/assets/") || route.Path == "/mcp" || route.Path == "/mcp/compact" {
			continue
		}
		segments := strings.Split(route.Path, "/")
		for i, segment := range segments {
			if name, ok := strings.CutPrefix(segment, ":"); ok {
				segments[i] = "{" + name + "}"
			} else if name, ok := strings.CutPrefix(segment, "*"); ok {
				segments[i] = "{" + name + "}"
			}
		}
		path := strings.Join(segments, "/")
		op, ok := document.Paths[path][strings.ToLower(route.Method)]
		if !ok || op.OperationID == "" || ids[op.OperationID] {
			t.Fatalf("missing or duplicate operation: %s %s", route.Method, route.Path)
		}
		ids[op.OperationID] = true
		if (route.Path == "/health" || route.Path == "/api/channel") && len(op.Security) != 0 {
			t.Fatal("health must be public")
		}
		if strings.HasPrefix(route.Path, "/api/v1/") && route.Path != "/api/v1/login" {
			if len(op.Security) != 2 || len(op.Security[0]) != 1 || len(op.Security[1]) != 1 {
				t.Fatal("expected Bearer OR Cookie")
			}
			if _, ok := op.Security[0]["BearerAuth"]; !ok {
				t.Fatal("missing Bearer requirement")
			}
			if _, ok := op.Security[1]["CookieAuth"]; !ok {
				t.Fatal("missing Cookie requirement")
			}
		}
		if strings.HasPrefix(route.Path, "/api/channel/") {
			if len(op.Security) != 1 || op.Security[0]["BearerAuth"] == nil {
				t.Fatal("missing Channel API key security")
			}
		}
		success := "200"
		if route.Method == "POST" && (strings.HasSuffix(route.Path, "/apikeys") || route.Path == "/api/v1/mcp-servers") {
			success = "201"
		}
		if route.Method == "POST" && route.Path == "/api/v1/outbox" {
			success = "202"
		}
		if route.Method == "GET" && (route.Path == "/api/v1/events" || route.Path == "/api/channel/tunnel" || route.Path == "/api/link") {
			success = "101"
		}
		if route.Method == "GET" && route.Path == "/api/v1/identities/avatar" {
			success = "302"
		}
		if _, ok := op.Responses[success]; !ok {
			t.Fatalf("missing success response %s for %s %s", success, route.Method, route.Path)
		}
		for code, response := range op.Responses {
			if route.Method == "HEAD" || code == "101" || code == "302" || code == "304" || code == "307" {
				if len(response.Content) != 0 {
					t.Fatal("HEAD must not describe a response body")
				}
				continue
			}
			media := "application/json"
			if route.Path == "/files/*path" && code == "200" {
				media = "application/octet-stream"
			}
			if route.Method == "GET" && code == "200" {
				switch route.Path {
				case "/api/v1/views/plugin/:name/:entryID/:sha", "/api/v1/views/channel/:channelID/:sha":
					media = "text/html"
				case "/api/v1/views/channel/:channelID/file":
					media = "application/octet-stream"
				}
			}

			expectedMedia := 1
			if route.Method == "POST" && code == "200" && (route.Path == "/api/v1/channels/:channelID/call" || route.Path == "/api/v1/channels/:channelID/messages" || route.Path == "/api/v1/chat/messages") {
				expectedMedia = 2
				if response.Content["text/event-stream"] == nil {
					t.Fatal("missing SSE schema")
				}
			}
			if len(response.Content) != expectedMedia || response.Content[media] == nil {
				t.Fatalf("wrong media type for %s %s: %v", route.Path, code, response.Content)
			}
		}
	}
	count := 0
	for _, path := range document.Paths {
		count += len(path)
	}
	if count != len(ids) {
		t.Fatal("OpenAPI contains unregistered operations")
	}
}

func TestPublicIdentitySerialization(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		value       any
		field, want string
	}{
		{"user", PrincipalResp{Kind: auth.LocalAdmin}, "kind", auth.LocalAdmin},
		{"key", func() APIKeyResp {
			value, err := keyResp(&model.APIKey{Name: "visible-key", Key: "returned-by-contract", ChannelPermissions: permissionJSON(t, false)})
			if err != nil {
				t.Fatal(err)
			}
			return value
		}(), "name", "visible-key"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(tc.value)
			if err != nil {
				t.Fatal(err)
			}
			var value map[string]any
			if err := json.Unmarshal(raw, &value); err != nil {
				t.Fatal(err)
			}
			if value[tc.field] != tc.want {
				t.Fatalf("public field %s=%v, want %s", tc.field, value[tc.field], tc.want)
			}
			for _, secret := range []string{"password", "digest", "authVersion"} {
				if _, exists := value[secret]; exists {
					t.Fatalf("public %s exposes %s: %s", tc.name, secret, raw)
				}
			}
		})
	}
}

func TestDocsCookieInstances(t *testing.T) {
	t.Parallel()
	first, second := testService(t, "first_session"), testService(t, "second_session")
	for _, tc := range []struct {
		service *Service
		cookie  string
	}{
		{first, "first_session"}, {second, "second_session"}, {first, "first_session"},
	} {
		w := httptest.NewRecorder()
		tc.service.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/docs/openapi.json", nil))
		var document struct {
			Components struct {
				SecuritySchemes map[string]struct{ Name string }
			}
		}
		if err := json.Unmarshal(w.Body.Bytes(), &document, json.MatchCaseInsensitiveNames(true)); err != nil {
			t.Fatal(err)
		}
		if w.Code != 200 || document.Components.SecuritySchemes["CookieAuth"].Name != tc.cookie {
			t.Fatalf("status=%d cookie=%s, want %s", w.Code, document.Components.SecuritySchemes["CookieAuth"].Name, tc.cookie)
		}
	}
}

func TestDocsLocalizedTitleAndNoScript(t *testing.T) {
	t.Parallel()
	s := testService(t, "morning_session")
	for _, tc := range []struct {
		name, accept, wantLang, wantTitle, forbid string
	}{
		{"english", "en-US,en;q=0.9", `lang="en"`, "<title>morning API documentation</title>", "API 文档"},
		{"chinese", "zh-CN,zh;q=0.9,en;q=0.8", `lang="zh-CN"`, "<title>morning API 文档</title>", "API documentation"},
		{"zh-Hans", "zh-Hans", `lang="zh-CN"`, "<title>morning API 文档</title>", "API documentation"},
		{"english preferred over chinese", "en;q=0.9, zh-CN;q=0.5", `lang="en"`, "<title>morning API documentation</title>", "API 文档"},
		{"default english", "", `lang="en"`, "<title>morning API documentation</title>", "API 文档"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest("GET", "/docs", nil)
			if tc.accept != "" {
				req.Header.Set("Accept-Language", tc.accept)
			}
			w := httptest.NewRecorder()
			s.Handler().ServeHTTP(w, req)
			body := w.Body.String()
			if w.Code != 200 || !strings.Contains(body, tc.wantLang) || !strings.Contains(body, tc.wantTitle) || strings.Contains(body, tc.forbid) {
				t.Fatalf("GET /docs (%s): status=%d body=%s", tc.accept, w.Code, body)
			}
			if !strings.Contains(w.Header().Get("Vary"), "Accept-Language") {
				t.Fatalf("GET /docs missing Vary: Accept-Language: %v", w.Header())
			}
		})
	}
}
