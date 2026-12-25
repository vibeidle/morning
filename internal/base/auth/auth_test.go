package auth

import (
	"bytes"
	"context"
	stderrors "errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"

	baseconf "github.com/vibeidle/morning/internal/base/conf"
	basehttp "github.com/vibeidle/morning/internal/base/http"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/xlog"
)

func authEngine(t *testing.T, verifiers Verifiers) *gin.Engine {
	t.Helper()
	logs, err := xlog.Open(xlog.LogConfig{Level: "disabled"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { logs.Close() })
	service, err := New(baseconf.AuthConfig{CookieName: "session"}, "", verifiers)
	if err != nil {
		t.Fatal(err)
	}
	engine := gin.New()
	engine.Use(basehttp.Middleware(logs))
	engine.Any("/protected", service.Middleware(), func(c *gin.Context) {
		if p := FromContext(c.Request.Context()); p == nil || p.Subject != "subject" {
			t.Error("principal not injected")
		}
		c.Status(http.StatusNoContent)
	})
	return engine
}

func TestCredentialSelectionAndCSRF(t *testing.T) {
	t.Parallel()
	verify := func(ctx context.Context, token string) (*Principal, error) {
		if token != "valid" {
			return nil, errors.ErrUnauthenticated
		}
		return &Principal{Subject: "subject"}, nil
	}
	engine := authEngine(t, Verifiers{Bearer: verify, Cookie: verify})
	for _, tc := range []struct {
		name, method, authorization, cookie, origin, fetch string
		authPresent, fetchPresent                          bool
		status                                             int
	}{
		{name: "missing", method: "GET", status: 401},
		{name: "bearer", method: "GET", authorization: "Bearer valid", authPresent: true, status: 204},
		{name: "case insensitive", method: "GET", authorization: "bEaReR valid", authPresent: true, status: 204},
		{name: "cookie", method: "GET", cookie: "valid", status: 204},
		{name: "bearer wins", method: "GET", authorization: "Bearer valid", authPresent: true, cookie: "invalid", status: 204},
		{name: "bad bearer no fallback", method: "GET", authorization: "Bearer invalid", authPresent: true, cookie: "valid", status: 401},
		{name: "empty bearer no fallback", method: "GET", authPresent: true, cookie: "valid", status: 401},
		{name: "basic no fallback", method: "GET", authorization: "Basic valid", authPresent: true, cookie: "valid", status: 401},
		{name: "multiple bearer spaces", method: "GET", authorization: "Bearer  valid", authPresent: true, status: 204},
		{name: "trailing bearer whitespace", method: "GET", authorization: "Bearer valid ", authPresent: true, status: 401},
		{name: "tab bearer separator", method: "GET", authorization: "Bearer \tvalid", authPresent: true, status: 401},
		{name: "same origin cookie write", method: "POST", cookie: "valid", origin: "https://example.com", status: 204},
		{name: "cross origin cookie write", method: "POST", cookie: "valid", origin: "https://evil.example", status: 403},
		{name: "opaque cookie origin", method: "POST", cookie: "valid", origin: "null", status: 403},
		{name: "missing cookie origin", method: "POST", cookie: "valid", status: 204},
		{name: "cross site cookie read", method: "GET", cookie: "valid", fetch: "cross-site", status: 403},
		{name: "same site cookie read", method: "GET", cookie: "valid", fetch: "same-site", status: 403},
		{name: "empty site cookie read", method: "GET", cookie: "valid", fetchPresent: true, status: 403},
		{name: "cross site cookie head", method: "HEAD", cookie: "valid", fetch: "cross-site", status: 403},
		{name: "cross site cookie options", method: "OPTIONS", cookie: "valid", fetch: "cross-site", status: 403},
		{name: "unknown site cookie read", method: "GET", cookie: "valid", fetch: "unknown", status: 403},
		{name: "same origin cookie read", method: "GET", cookie: "valid", fetch: "same-origin", status: 204},
		{name: "direct navigation cookie read", method: "GET", cookie: "valid", fetch: "none", status: 204},
		{name: "direct cookie write", method: "POST", cookie: "valid", fetch: "none", status: 204},
		{name: "cross site bearer read", method: "GET", authorization: "Bearer valid", authPresent: true, cookie: "valid", fetch: "cross-site", status: 204},
		{name: "cross site bearer write", method: "POST", authorization: "Bearer valid", authPresent: true, cookie: "valid", fetch: "cross-site", origin: "https://evil.example", status: 204},
		{name: "cross site metadata", method: "POST", cookie: "valid", origin: "https://example.com", fetch: "cross-site", status: 403},
		{name: "same origin metadata", method: "POST", cookie: "valid", fetch: "same-origin", status: 204},
		{name: "bearer not ambient", method: "POST", authorization: "Bearer valid", authPresent: true, origin: "https://evil.example", status: 204},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(tc.method, "https://example.com/protected", nil)
			if tc.authPresent {
				r.Header.Set("Authorization", tc.authorization)
			}
			if tc.cookie != "" {
				r.AddCookie(&http.Cookie{Name: "session", Value: tc.cookie})
			}
			r.Header.Set("Origin", tc.origin)
			if tc.fetch != "" || tc.fetchPresent {
				r.Header.Set("Sec-Fetch-Site", tc.fetch)
			}
			w := httptest.NewRecorder()
			engine.ServeHTTP(w, r)
			if w.Code != tc.status {
				t.Fatalf("status=%d body=%s", w.Code, w.Body)
			}
			if tc.status == 401 && w.Header().Get("WWW-Authenticate") == "" {
				t.Fatal("missing Bearer challenge")
			}
		})
	}
}

func TestDuplicateAndUnavailableCredentials(t *testing.T) {
	t.Parallel()
	engine := authEngine(t, Verifiers{})
	for _, tc := range []struct {
		name    string
		headers []string
		cookies int
		status  int
	}{
		{"missing verifier", []string{"Bearer valid"}, 0, 503},
		{"duplicate authorization", []string{"Bearer valid", "Bearer valid"}, 0, 401},
		{"duplicate cookie", nil, 2, 401},
		{"cookie verifier missing", nil, 1, 503},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("GET", "https://example.com/protected", nil)
			for _, h := range tc.headers {
				r.Header.Add("Authorization", h)
			}
			for range tc.cookies {
				r.AddCookie(&http.Cookie{Name: "session", Value: "valid"})
			}
			w := httptest.NewRecorder()
			engine.ServeHTTP(w, r)
			if w.Code != tc.status {
				t.Fatalf("status=%d body=%s", w.Code, w.Body)
			}
		})
	}
	engine = authEngine(t, Verifiers{Bearer: func(context.Context, string) (*Principal, error) { return nil, errors.ErrUnavailable }})
	r := httptest.NewRequest("GET", "https://example.com/protected", nil)
	r.Header.Set("Authorization", "Bearer valid")
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, r)
	if w.Code != 503 {
		t.Fatalf("verifier failure became status %d", w.Code)
	}
}

// TestSourceAPIKeyHeader verifies both raw and Bearer source credential formats without rewriting custom Keys.
func TestSourceAPIKeyHeader(t *testing.T) {
	t.Parallel()
	const key = "custom!key@2026"
	engine := authEngine(t, Verifiers{Bearer: func(_ context.Context, raw string) (*Principal, error) {
		if raw != key {
			return nil, errors.ErrUnauthenticated
		}
		return &Principal{Subject: "subject"}, nil
	}})
	for _, header := range []string{key, "Bearer " + key} {
		r := httptest.NewRequest("GET", "https://example.com/protected", nil)
		r.Header.Set("Authorization", header)
		w := httptest.NewRecorder()
		engine.ServeHTTP(w, r)
		if w.Code != http.StatusNoContent {
			t.Fatalf("source key header rejected: %d", w.Code)
		}
	}
}

func TestInvalidPublicOrigin(t *testing.T) {
	t.Parallel()
	if _, err := New(baseconf.AuthConfig{CookieName: "session"}, "https://console.example/path", Verifiers{}); !errors.Is(err, errors.ErrInvalidArgument) {
		t.Fatalf("invalid public origin: %v", err)
	}
}

func TestParseBearer(t *testing.T) {
	t.Parallel()
	oversized := strings.Repeat("a", 8193)
	for _, tc := range []struct {
		name      string
		headers   []string
		allowBare bool
		wantToken string
		wantOK    bool
	}{
		{"missing", nil, true, "", false},
		{"empty slice", []string{}, false, "", false},
		{"duplicate headers", []string{"Bearer a", "Bearer b"}, true, "", false},
		{"duplicate headers strict", []string{"Bearer a", "Bearer a"}, false, "", false},
		{"upper scheme", []string{"Bearer tok"}, false, "tok", true},
		{"lower scheme", []string{"bearer tok"}, false, "tok", true},
		{"mixed scheme", []string{"bEaReR tok"}, false, "tok", true},
		{"empty bearer token strict", []string{"Bearer "}, false, "", false},
		{"empty bearer token bare allowed", []string{"Bearer "}, true, "", false},
		{"whitespace only bearer token", []string{"Bearer   "}, false, "", false},
		{"multiple spaces after bearer", []string{"Bearer  tok"}, false, "tok", true},
		{"multiple spaces bare allowed", []string{"Bearer   tok"}, true, "tok", true},
		{"trailing space after bearer", []string{"Bearer tok "}, false, "", false},
		{"tab after bearer", []string{"Bearer \ttok"}, false, "", false},
		{"custom key with multiple spaces", []string{"Bearer  custom!key@2026"}, false, "custom!key@2026", true},
		{"bare key rejected when strict", []string{"raw-key"}, false, "", false},
		{"bare key accepted when allowed", []string{"raw-key"}, true, "raw-key", true},
		{"empty raw header", []string{""}, true, "", false},
		{"oversized bearer", []string{"Bearer " + oversized}, false, "", false},
		{"oversized bare", []string{oversized}, true, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := ParseBearer(tc.headers, tc.allowBare)
			if ok != tc.wantOK || got != tc.wantToken {
				t.Fatalf("ParseBearer(%v, %v) = (%q, %v), want (%q, %v)", tc.headers, tc.allowBare, got, ok, tc.wantToken, tc.wantOK)
			}
		})
	}
}

func TestNewAPIKeyPrincipalAndPermissions(t *testing.T) {
	t.Parallel()
	grants := []base.ChannelPermission{{ChannelID: "c1", ReadOnly: true}}
	p := NewAPIKeyPrincipal(APIKeyGrant{
		ID:                 "ak_1",
		ChannelPermissions: grants,
		ChannelAccess:      true,
		MorningAccess:      true,
	})
	grants[0].ChannelID = "mutated"
	if p.Subject != "ak_1" || p.APIKeyID != "ak_1" || p.Kind != APIKey || p.IsAdmin() || !p.ChannelAccess || !p.MorningAccess {
		t.Fatalf("unexpected principal: %+v", p)
	}
	if !p.CanReadChannel("c1") || p.CanWriteChannel("c1") || p.CanReadChannel("c2") {
		t.Fatalf("unexpected Channel grants: %+v", p)
	}
	for _, tc := range []struct {
		name string
		p    *Principal
		read bool
	}{
		{name: "anonymous"},
		{name: "administrator", p: &Principal{Kind: LocalAdmin}, read: true},
		{name: "read", p: NewAPIKeyPrincipal(APIKeyGrant{ID: "key", ChannelPermissions: []base.ChannelPermission{{ChannelID: "c1", ReadOnly: true}}}), read: true},
		{name: "write", p: NewAPIKeyPrincipal(APIKeyGrant{ID: "key", ChannelPermissions: []base.ChannelPermission{{ChannelID: "c1"}}}), read: true},
		{name: "other", p: NewAPIKeyPrincipal(APIKeyGrant{ID: "key", ChannelPermissions: []base.ChannelPermission{{ChannelID: "c2", ReadOnly: true}}})},
		{name: "all", p: NewAPIKeyPrincipal(APIKeyGrant{ID: "key", AllChannels: true, AllChannelsReadOnly: true}), read: true},
		{name: "register", p: NewAPIKeyPrincipal(APIKeyGrant{ID: "key", ChannelAccess: true})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.p.CanReadChannel("c1") != tc.read {
				t.Fatal("incorrect Channel grant")
			}
		})
	}
}

func TestCanReadWorkspacePrincipalMatrix(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		p    *Principal
		want bool
	}{
		{name: "nil"},
		{name: "local_admin", p: &Principal{Kind: LocalAdmin, Subject: LocalAdmin}, want: true},
		{name: "admin_apikey", p: NewAPIKeyPrincipal(APIKeyGrant{ID: "ak_admin", Admin: true}), want: true},
		{name: "apikey_workspace_read_true", p: NewAPIKeyPrincipal(APIKeyGrant{ID: "ak_ws", WorkspaceRead: true}), want: true},
		{name: "apikey_workspace_read_false", p: NewAPIKeyPrincipal(APIKeyGrant{ID: "ak_no", AllChannels: true, MorningAccess: true})},
		{name: "apikey_empty_id", p: &Principal{Kind: APIKey, Subject: "ak_empty", WorkspaceRead: true}},
		{name: "instance_link_denied", p: &Principal{Kind: InstanceLink, Subject: "link_1", Admin: true, WorkspaceRead: true, AllChannels: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.p.CanReadWorkspace(); got != tc.want {
				t.Fatalf("CanReadWorkspace() = %v, want %v (principal=%+v)", got, tc.want, tc.p)
			}
		})
	}
}

func TestCheckOriginAndCookieSessionContext(t *testing.T) {
	t.Parallel()
	logs, err := xlog.Open(xlog.LogConfig{Level: "disabled"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { logs.Close() })
	service, err := New(baseconf.AuthConfig{CookieName: "session"}, "https://console.example.com/", Verifiers{
		Bearer: func(context.Context, string) (*Principal, error) {
			return &Principal{Subject: "k1", Kind: APIKey, APIKeyID: "k1", Session: &Session{Subject: "k1", ID: "gen", NeedsRenewal: true}}, nil
		},
		Cookie: func(context.Context, string) (*Principal, error) {
			return &Principal{Subject: "k1", Kind: APIKey, APIKeyID: "k1", Session: &Session{Subject: "k1", ID: "gen", NeedsRenewal: true}}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	trusted := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/v1/login", nil)
	trusted.Header.Set("Origin", "https://console.example.com")
	if err := service.CheckOrigin(trusted); err != nil {
		t.Fatalf("trusted public origin rejected: %v", err)
	}
	evil := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/v1/login", nil)
	evil.Header.Set("Origin", "https://evil.example.com")
	if err := service.CheckOrigin(evil); !errors.Is(err, errors.ErrPermissionDenied) {
		t.Fatalf("untrusted origin accepted: %v", err)
	}

	engine := gin.New()
	engine.Use(basehttp.Middleware(logs))
	var gotSession Session
	var hasSession bool
	var principalSessionNil bool
	engine.GET("/check", service.Middleware(), func(c *gin.Context) {
		gotSession, hasSession = CookieSession(c.Request.Context())
		p := FromContext(c.Request.Context())
		principalSessionNil = p != nil && p.Session == nil
		c.Status(http.StatusNoContent)
	})

	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/check", nil)
	r.AddCookie(&http.Cookie{Name: "session", Value: "tok"})
	engine.ServeHTTP(w, r)
	if w.Code != http.StatusNoContent || !hasSession || !gotSession.NeedsRenewal || gotSession.ID != "gen" || !principalSessionNil {
		t.Fatalf("cookie session context: status=%d has=%v session=%+v principalClean=%v", w.Code, hasSession, gotSession, principalSessionNil)
	}

	w = httptest.NewRecorder()
	r = httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/check", nil)
	r.Header.Set("Authorization", "Bearer tok")
	r.AddCookie(&http.Cookie{Name: "session", Value: "tok"})
	engine.ServeHTTP(w, r)
	if w.Code != http.StatusNoContent || hasSession || !principalSessionNil {
		t.Fatalf("bearer request leaked cookie session: status=%d has=%v", w.Code, hasSession)
	}
}

func TestAuthMiddlewareClientCancelDoesNotLogError(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	logger := zerolog.New(&buf).Level(zerolog.DebugLevel)

	service, err := New(baseconf.AuthConfig{CookieName: "session"}, "", Verifiers{
		Bearer: func(ctx context.Context, _ string) (*Principal, error) {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, errors.ErrInternal.New("db down")
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	engine := gin.New()
	engine.Use(func(c *gin.Context) {
		c.Request = c.Request.WithContext(logger.WithContext(c.Request.Context()))
		c.Next()
	})
	engine.GET("/protected", service.Middleware(), func(c *gin.Context) {
		c.Status(http.StatusNoContent)
	})

	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()
	req := httptest.NewRequestWithContext(canceledCtx, http.MethodGet, "http://127.0.0.1:8080/protected", nil)
	req.Header.Set("Authorization", "Bearer tok")
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, req)

	logged := buf.String()
	if strings.Contains(logged, `"level":"error"`) || strings.Contains(logged, "authentication failed") {
		t.Fatalf("client-canceled auth must not log error-level authentication failed, got: %s", logged)
	}

	buf.Reset()
	req2 := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/protected", nil)
	req2.Header.Set("Authorization", "Bearer tok")
	w2 := httptest.NewRecorder()
	engine.ServeHTTP(w2, req2)
	if !strings.Contains(buf.String(), `"level":"error"`) || !strings.Contains(buf.String(), "authentication failed") {
		t.Fatalf("real internal auth error must still log level=error authentication failed, got: %s", buf.String())
	}
}

func TestAuthMiddlewareRealErrorWithConcurrentDisconnectLogsError(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		verify    func(cancel context.CancelFunc) error
		wantLevel string
		wantMsg   string
	}{
		{
			name: "real_internal_error_with_concurrent_disconnect",
			verify: func(cancel context.CancelFunc) error {
				err := errors.ErrInternal.New("db down")
				cancel()
				return err
			},
			wantLevel: `"level":"error"`,
			wantMsg:   "authentication failed",
		},
		{
			name: "mixed_internal_and_canceled_logs_error",
			verify: func(cancel context.CancelFunc) error {
				cancel()
				return stderrors.Join(errors.ErrInternal.New("db down"), context.Canceled)
			},
			wantLevel: `"level":"error"`,
			wantMsg:   "authentication failed",
		},
		{
			name: "deadline_exceeded_logs_error",
			verify: func(cancel context.CancelFunc) error {
				cancel()
				return context.DeadlineExceeded
			},
			wantLevel: `"level":"error"`,
			wantMsg:   "authentication failed",
		},
		{
			name: "pure_context_canceled_logs_debug",
			verify: func(cancel context.CancelFunc) error {
				cancel()
				return context.Canceled
			},
			wantLevel: `"level":"debug"`,
			wantMsg:   "authentication canceled by client",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var buf bytes.Buffer
			logger := zerolog.New(&buf).Level(zerolog.DebugLevel)

			reqCtx, cancel := context.WithCancel(t.Context())
			defer cancel()

			service, err := New(baseconf.AuthConfig{CookieName: "session"}, "", Verifiers{
				Bearer: func(_ context.Context, _ string) (*Principal, error) {
					return nil, tc.verify(cancel)
				},
			})
			if err != nil {
				t.Fatal(err)
			}

			engine := gin.New()
			engine.Use(func(c *gin.Context) {
				c.Request = c.Request.WithContext(logger.WithContext(c.Request.Context()))
				c.Next()
			})
			engine.GET("/protected", service.Middleware(), func(c *gin.Context) {
				c.Status(http.StatusNoContent)
			})

			req := httptest.NewRequestWithContext(reqCtx, http.MethodGet, "http://127.0.0.1:8080/protected", nil)
			req.Header.Set("Authorization", "Bearer tok")
			w := httptest.NewRecorder()
			engine.ServeHTTP(w, req)

			logged := buf.String()
			if !strings.Contains(logged, tc.wantLevel) || !strings.Contains(logged, tc.wantMsg) {
				t.Fatalf("%s: logged=%s, want level=%s msg=%q", tc.name, logged, tc.wantLevel, tc.wantMsg)
			}
		})
	}
}
