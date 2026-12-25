package http

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/channelclient"
	baseconf "github.com/vibeidle/morning/internal/base/conf"
	basehttp "github.com/vibeidle/morning/internal/base/http"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/storage"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/admin"
	"github.com/vibeidle/morning/internal/morning/service/apikey"
	channelservice "github.com/vibeidle/morning/internal/morning/service/channel"
	filesvc "github.com/vibeidle/morning/internal/morning/service/file"
	"github.com/vibeidle/morning/internal/testutil/accounttest"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/xlog"
)

type maxBytesFailReader struct {
	prefix []byte
	pos    int
}

func (r *maxBytesFailReader) Read(p []byte) (int, error) {
	if r.pos < len(r.prefix) {
		n := copy(p, r.prefix[r.pos:])
		r.pos += n
		return n, nil
	}
	return 0, &http.MaxBytesError{Limit: model.MaxFileSize}
}

func TestW1DomainAuthErrorsPreserveSentinelsAndEnvelopeCodes(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		keys := apikey.New(store)
		adminKey, err := keys.Create(ctx, &model.APIKey{Name: "admin", Admin: true})
		if err != nil {
			t.Fatal(err)
		}
		disabledKey, err := keys.Create(ctx, &model.APIKey{Name: "disabled"})
		if err != nil {
			t.Fatal(err)
		}
		disabledKey.Status = model.APIKeyStatusDisabled
		if _, err := keys.Update(ctx, disabledKey); err != nil {
			t.Fatal(err)
		}
		regularKey, err := keys.Create(ctx, &model.APIKey{Name: "regular"})
		if err != nil {
			t.Fatal(err)
		}

		if _, err := keys.Verify(ctx, "mk_nonexistent"); !errors.Is(err, errors.ErrUnauthenticated) || errors.Describe(err).Code != "auth.invalid_credentials" {
			t.Fatalf("invalid key: err=%v report=%+v", err, errors.Describe(err))
		}
		if _, err := keys.Verify(ctx, disabledKey.Key); !errors.Is(err, errors.ErrUnauthenticated) || errors.Describe(err).Code != "auth.key_disabled" {
			t.Fatalf("disabled key: err=%v report=%+v", err, errors.Describe(err))
		}

		jwt, err := auth.NewJWT(accounttest.JWT(t))
		if err != nil {
			t.Fatal(err)
		}
		accounts, err := admin.New(ctx, store, jwt, keys, adminKey.Key, "")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := accounts.VerifyCookie(ctx, "not-a-jwt"); !errors.Is(err, errors.ErrUnauthenticated) || errors.Describe(err).Code != "auth.session_expired" {
			t.Fatalf("expired cookie: err=%v report=%+v", err, errors.Describe(err))
		}

		authentication, err := auth.New(baseconf.AuthConfig{CookieName: "session"}, "", auth.Verifiers{
			Bearer: func(ctx context.Context, raw string) (*auth.Principal, error) {
				key, err := keys.Verify(ctx, raw)
				if err != nil {
					return nil, err
				}
				return &auth.Principal{Kind: auth.APIKey, Subject: string(key.ID), APIKeyID: string(key.ID), Admin: key.Admin}, nil
			},
			Cookie: accounts.VerifyCookie,
		})
		if err != nil {
			t.Fatal(err)
		}
		logs, err := xlog.Open(xlog.LogConfig{Level: "disabled"})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { logs.Close() })
		svc, err := New(Deps{
			Config:   baseconf.HTTPConfig{Addr: "127.0.0.1:0", ReadHeaderTimeoutSeconds: 5, ReadTimeoutSeconds: 30, WriteTimeoutSeconds: 30, IdleTimeoutSeconds: 60, ShutdownTimeoutSeconds: 5, MaxHeaderBytes: 1048576},
			Logs:     logs,
			Auth:     authentication,
			JWT:      jwt,
			Accounts: accounts,
			Keys:     keys,
		})
		if err != nil {
			t.Fatal(err)
		}
		router := svc.Handler()

		check := func(name, method, path, bearer, cookie string, wantStatus int, wantCode string) {
			t.Helper()
			req := httptest.NewRequest(method, path, nil)
			if bearer != "" {
				req.Header.Set("Authorization", "Bearer "+bearer)
			}
			if cookie != "" {
				req.AddCookie(&http.Cookie{Name: "session", Value: cookie})
			}
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			var env basehttp.Response
			if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
				t.Fatalf("%s: decode %v (%s)", name, err, w.Body.String())
			}
			if w.Code != wantStatus || env.Code != wantCode {
				t.Fatalf("%s: status=%d code=%q want=%d/%q body=%s", name, w.Code, env.Code, wantStatus, wantCode, w.Body.String())
			}
		}

		check("health", "GET", "/health", "", "", http.StatusOK, "ok")
		check("logout", "POST", "/api/v1/logout", adminKey.Key, "", http.StatusOK, "ok")
		check("invalid-credentials", "GET", "/api/v1/me", "mk_wrong", "", http.StatusUnauthorized, "auth.invalid_credentials")
		check("key-disabled", "GET", "/api/v1/me", disabledKey.Key, "", http.StatusUnauthorized, "auth.key_disabled")
		check("session-expired", "GET", "/api/v1/me", "", "bad-session-cookie", http.StatusUnauthorized, "auth.session_expired")
		check("admin-required", "GET", "/api/v1/apikeys", regularKey.Key, "", http.StatusForbidden, "auth.admin_required")
	})
}

func TestW1FileTooLargeAllThreeEntryPoints(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		objects, err := storage.NewService(baseconf.StorageConfig{Items: []baseconf.StorageItem{{ID: "local", Type: "local", Config: map[string]any{"base_path": t.TempDir()}}}})
		if err != nil {
			t.Fatal(err)
		}
		jwtSvc, err := auth.NewJWT(accounttest.JWT(t))
		if err != nil {
			t.Fatal(err)
		}
		files := filesvc.New(store, objects, nil, jwtSvc, "http://morning.test")
		if err := files.Initialize(t.Context(), t.TempDir()); err != nil {
			t.Fatal(err)
		}
		svc := testService(t, "morning_session")
		svc.files = files
		svc.jwt = jwtSvc

		assertTooLarge := func(name string, w *httptest.ResponseRecorder, wantMax int64) {
			t.Helper()
			if w.Code != http.StatusRequestEntityTooLarge {
				t.Fatalf("%s: status=%d want=413 body=%s", name, w.Code, w.Body.String())
			}
			var env basehttp.Response
			if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
				t.Fatalf("%s: decode %v (%s)", name, err, w.Body.String())
			}
			if env.Code != "file.too_large" {
				t.Fatalf("%s: code=%q want=file.too_large", name, env.Code)
			}
			gotMax, ok := env.MessageParams["maxBytes"].(float64)
			if !ok || int64(gotMax) != wantMax {
				t.Fatalf("%s: messageParams=%#v want maxBytes=%d", name, env.MessageParams, wantMax)
			}
			if !strings.Contains(env.Message, fmt.Sprint(wantMax)) {
				t.Fatalf("%s: message=%q missing rendered maxBytes=%d", name, env.Message, wantMax)
			}
		}

		reqHeader := httptest.NewRequest("POST", "/api/v1/fileaction/upload", strings.NewReader("x"))
		reqHeader = reqHeader.WithContext(auth.LocalContext(reqHeader.Context()))
		reqHeader.Header.Set("Content-Type", "application/octet-stream")
		reqHeader.Header.Set("X-File-Name", "big.bin")
		reqHeader.Header.Set("X-File-Size", fmt.Sprint(model.MaxFileSize+1))
		wHeader := httptest.NewRecorder()
		svc.Handler().ServeHTTP(wHeader, reqHeader)
		assertTooLarge("header-precheck", wHeader, model.MaxFileSize)

		var mpPrefix bytes.Buffer
		mw := multipart.NewWriter(&mpPrefix)
		part, err := mw.CreateFormFile("file", "big.bin")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = part.Write([]byte("partial"))
		reqMP := httptest.NewRequest("POST", "/api/v1/fileaction/upload", &maxBytesFailReader{prefix: mpPrefix.Bytes()})
		reqMP = reqMP.WithContext(auth.LocalContext(reqMP.Context()))
		reqMP.Header.Set("Content-Type", mw.FormDataContentType())
		wMP := httptest.NewRecorder()
		svc.Handler().ServeHTTP(wMP, reqMP)
		assertTooLarge("multipart-maxbytes", wMP, model.MaxFileSize)

		const smallLimit int64 = 1024
		files.SetMaxFileSizeForTest(smallLimit)
		overPayload := bytes.Repeat([]byte("a"), int(smallLimit+1))

		reqStream := httptest.NewRequest("POST", "/api/v1/fileaction/upload", io.NopCloser(bytes.NewReader(overPayload)))
		reqStream.ContentLength = -1
		reqStream = reqStream.WithContext(auth.LocalContext(reqStream.Context()))
		reqStream.Header.Set("Content-Type", "application/octet-stream")
		reqStream.Header.Set("X-File-Name", "stream.bin")
		wStream := httptest.NewRecorder()
		svc.Handler().ServeHTTP(wStream, reqStream)
		assertTooLarge("service-stream-byte-count-eof", wStream, smallLimit)

		chID := base.NewChannelID()
		globalTicket, err := files.PresignUploadIdempotent(t.Context(), &model.File{ID: base.NewFileID(), ChannelID: chID, Name: "ticket-global.bin"})
		if err != nil {
			t.Fatal(err)
		}
		reqGlobalTicket := httptest.NewRequest("POST", "/api/v1/fileaction/upload", io.NopCloser(bytes.NewReader(overPayload)))
		reqGlobalTicket.ContentLength = -1
		reqGlobalTicket.Header.Set("Authorization", globalTicket.Headers["Authorization"])
		reqGlobalTicket.Header.Set("Content-Type", "application/octet-stream")
		wGlobalTicket := httptest.NewRecorder()
		svc.Handler().ServeHTTP(wGlobalTicket, reqGlobalTicket)
		assertTooLarge("ticket-global-cap-eof", wGlobalTicket, smallLimit)

		scopedTicket, err := files.PresignUploadIdempotent(t.Context(), &model.File{ID: base.NewFileID(), ChannelID: chID, Name: "ticket-scoped.bin", Size: 10})
		if err != nil {
			t.Fatal(err)
		}
		reqScopedTicket := httptest.NewRequest("POST", "/api/v1/fileaction/upload", io.NopCloser(bytes.NewReader(bytes.Repeat([]byte("b"), 11))))
		reqScopedTicket.ContentLength = -1
		reqScopedTicket.Header.Set("Authorization", scopedTicket.Headers["Authorization"])
		reqScopedTicket.Header.Set("Content-Type", "application/octet-stream")
		wScopedTicket := httptest.NewRecorder()
		svc.Handler().ServeHTTP(wScopedTicket, reqScopedTicket)
		var envScoped basehttp.Response
		if err := json.Unmarshal(wScopedTicket.Body.Bytes(), &envScoped); err != nil || wScopedTicket.Code != http.StatusBadRequest || envScoped.Code != "common.invalid_argument" {
			t.Fatalf("scoped ticket over size: status=%d body=%s err=%v", wScopedTicket.Code, wScopedTicket.Body.String(), err)
		}

		reqOK := httptest.NewRequest("POST", "/api/v1/fileaction/upload", strings.NewReader("hello"))
		reqOK = reqOK.WithContext(auth.LocalContext(reqOK.Context()))
		reqOK.Header.Set("Content-Type", "application/octet-stream")
		reqOK.Header.Set("X-File-Name", "ok.txt")
		wOK := httptest.NewRecorder()
		svc.Handler().ServeHTTP(wOK, reqOK)
		var envOK basehttp.Response
		if err := json.Unmarshal(wOK.Body.Bytes(), &envOK); err != nil || wOK.Code != http.StatusOK || envOK.Code != "ok" {
			t.Fatalf("upload success envelope: status=%d body=%s err=%v", wOK.Code, wOK.Body.String(), err)
		}
	})
}

func TestW1WorkspaceOuterEnvelopeVsShortCodeData(t *testing.T) {
	t.Parallel()
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("PATCH", "/api/v1/workspace/tables/t1/rows", nil)
	workspaceError(c, model.WorkspaceFailure("etag_conflict", "Version changed"))
	if w.Code != http.StatusConflict {
		t.Fatalf("status=%d want=409 body=%s", w.Code, w.Body.String())
	}
	var env struct {
		Code string `json:"code"`
		Data struct {
			Code string `json:"code"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatal(err)
	}
	if env.Code != "workspace.etag_conflict" || env.Data.Code != "etag_conflict" {
		t.Fatalf("workspace error mismatch: outer=%q inner=%q body=%s", env.Code, env.Data.Code, w.Body.String())
	}
}

type w1ToolRefreshSource struct {
	toolListCalls atomic.Int64
	mode          atomic.Value
}

func (*w1ToolRefreshSource) Info(context.Context) (model.Channel, error) {
	return model.Channel{ChannelType: "mock", AccountID: "w1-refresh"}, nil
}

func (s *w1ToolRefreshSource) ToolSpecs() []channelclient.ToolSpec {
	s.toolListCalls.Add(1)
	return []channelclient.ToolSpec{
		{Name: "custom.read", ReadOnly: true, InputSchema: jsontext.Value(`{"type":"object"}`)},
	}
}

func (s *w1ToolRefreshSource) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	switch s.mode.Load() {
	case "not_found":
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"code":"common.not_found","message":"Object missing"}`))
	case "tool_not_found":
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"code":"channel.tool_not_found","message":"Tool removed"}`))
	case "upstream_401":
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"code":"common.unauthenticated","message":"Source token expired","data":{"errorCode":"source.reauth"}}`))
	default:
		_, _ = w.Write([]byte(`{"code":"ok","data":{"ok":true}}`))
	}
}

func TestW1ToolNotFoundRefreshAndUpstream401DataAndOffline(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		channels, err := channelservice.New(4, channelservice.ToolConfig{Timeout: 2 * time.Second}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = channels.Close() })

		source := &w1ToolRefreshSource{}
		var chID base.ChannelID
		channeltest.Connect(t, channels, source, func(_ context.Context, row model.Channel) (model.Channel, error) {
			chID = row.ID
			return row, nil
		})

		logs, err := xlog.Open(xlog.LogConfig{Level: "disabled"})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { logs.Close() })
		authentication, err := auth.New(baseconf.AuthConfig{CookieName: "session"}, "", auth.Verifiers{
			Bearer: func(context.Context, string) (*auth.Principal, error) {
				return &auth.Principal{Kind: auth.LocalAdmin, Subject: "admin", Admin: true}, nil
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		svc, err := New(Deps{
			Config:      baseconf.HTTPConfig{Addr: "127.0.0.1:0", ReadHeaderTimeoutSeconds: 5, ReadTimeoutSeconds: 30, WriteTimeoutSeconds: 30, IdleTimeoutSeconds: 60, ShutdownTimeoutSeconds: 5, MaxHeaderBytes: 1048576},
			Logs:        logs,
			Auth:        authentication,
			Channels:    channels,
			CallTimeout: 2 * time.Second,
		})
		if err != nil {
			t.Fatal(err)
		}
		router := svc.Handler()

		callTool := func(id base.ChannelID) *httptest.ResponseRecorder {
			req := httptest.NewRequest("POST", "/api/v1/channels/"+string(id)+"/call", strings.NewReader(`{"name":"custom.read","arguments":{}}`))
			req.Header.Set("Authorization", "Bearer synthetic")
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			return w
		}

		baseline := source.toolListCalls.Load()
		source.mode.Store("not_found")
		w404 := callTool(chID)
		var env404 basehttp.Response
		if err := json.Unmarshal(w404.Body.Bytes(), &env404); err != nil || w404.Code != http.StatusNotFound || env404.Code != "common.not_found" {
			t.Fatalf("ordinary 404: status=%d body=%s err=%v", w404.Code, w404.Body.String(), err)
		}
		time.Sleep(50 * time.Millisecond)
		if got := source.toolListCalls.Load(); got != baseline {
			t.Fatalf("ordinary 404 triggered tool refresh: before=%d after=%d", baseline, got)
		}

		source.mode.Store("tool_not_found")
		wToolMissing := callTool(chID)
		var envMissing basehttp.Response
		if err := json.Unmarshal(wToolMissing.Body.Bytes(), &envMissing); err != nil || wToolMissing.Code != http.StatusNotFound || envMissing.Code != "channel.tool_not_found" {
			t.Fatalf("tool_not_found: status=%d body=%s err=%v", wToolMissing.Code, wToolMissing.Body.String(), err)
		}
		deadline := time.Now().Add(2 * time.Second)
		for source.toolListCalls.Load() == baseline {
			if time.Now().After(deadline) {
				t.Fatal("channel.tool_not_found did not trigger async tool refresh")
			}
			time.Sleep(10 * time.Millisecond)
		}

		source.mode.Store("upstream_401")
		w401 := callTool(chID)
		var env401 struct {
			Code string         `json:"code"`
			Data map[string]any `json:"data"`
		}
		if err := json.Unmarshal(w401.Body.Bytes(), &env401); err != nil || w401.Code != http.StatusUnauthorized || env401.Data["errorCode"] != "source.reauth" {
			t.Fatalf("upstream 401: status=%d body=%s err=%v", w401.Code, w401.Body.String(), err)
		}

		offlineRow, err := store.EnsureChannel(t.Context(), "mock", "w1-offline")
		if err != nil {
			t.Fatal(err)
		}
		_, offlineErr := channels.GetClient(offlineRow.ID)
		if !errors.Is(offlineErr, errors.ErrUnavailable) || errors.Describe(offlineErr).Code != "channel.offline" {
			t.Fatalf("offline channel error: err=%v report=%+v", offlineErr, errors.Describe(offlineErr))
		}
	})
}

type w1RemoteRouter struct {
	handler http.HandlerFunc
}

func (*w1RemoteRouter) DeleteRemoteChannel(context.Context, base.ChannelID) error { return nil }
func (*w1RemoteRouter) RemoteCatalog() []model.RemoteChannel                      { return nil }
func (r *w1RemoteRouter) RemoteRequest(ctx context.Context, _ base.ChannelID, _ string, req *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	r.handler(rec, req.WithContext(ctx))
	return rec.Result(), nil
}

func TestW1RemoteSessionErrorPreservation(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		logs, err := xlog.Open(xlog.LogConfig{Level: "disabled"})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { logs.Close() })
		channels, err := channelservice.New(4, channelservice.ToolConfig{Timeout: 2 * time.Second}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = channels.Close() })
		remoteCh := base.NewChannelID()
		if err := handle.Write().WithContext(t.Context()).Create(&model.Channel{
			ID:          remoteCh,
			MorningID:   base.NewMorningID(),
			ChannelType: "discord",
			AccountID:   "remote-acct",
			Name:        "remote-channel",
			Finger:      "remote-finger",
		}).Error; err != nil {
			t.Fatal(err)
		}
		if err := store.SetChannelEnablement(t.Context(), remoteCh, model.ChannelEnablementEnabled); err != nil {
			t.Fatal(err)
		}
		var mode atomic.Value
		channels.SetRemotes(&w1RemoteRouter{handler: func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch mode.Load() {
			case "upstream_401":
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"code":"common.unauthenticated","message":"Source token expired","data":{"errorCode":"source.reauth","extra":"must-drop"}}`))
			case "action_required":
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"code":"channel.action_required","message":"Scan QR","data":{"reason":"reauth","errorCode":"source.reauth","hint":"Re-login","extra":"must-drop"}}`))
			case "offline":
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"code":"channel.offline","message":"Remote channel offline"}`))
			}
		}})
		authentication, err := auth.New(baseconf.AuthConfig{CookieName: "morning_session"}, "", auth.Verifiers{
			Bearer: func(_ context.Context, key string) (*auth.Principal, error) {
				if key == "synthetic" {
					return &auth.Principal{Kind: auth.LocalAdmin, Subject: "admin", Admin: true}, nil
				}
				return nil, model.ErrAuthInvalidCredentials
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		svc, err := New(Deps{
			Config:      baseconf.HTTPConfig{Addr: "127.0.0.1:0", ReadHeaderTimeoutSeconds: 5, ReadTimeoutSeconds: 30, WriteTimeoutSeconds: 30, IdleTimeoutSeconds: 60, ShutdownTimeoutSeconds: 5, MaxHeaderBytes: 1048576},
			Logs:        logs,
			Auth:        authentication,
			Channels:    channels,
			CallTimeout: 2 * time.Second,
		})
		if err != nil {
			t.Fatal(err)
		}
		router := svc.Handler()

		getSessions := func(authHeader string) *httptest.ResponseRecorder {
			req := httptest.NewRequest("GET", "/api/v1/channels/"+string(remoteCh)+"/sessions", nil)
			if authHeader != "" {
				req.Header.Set("Authorization", authHeader)
			}
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			return w
		}

		mode.Store("upstream_401")
		w401 := getSessions("Bearer synthetic")
		var env401 struct {
			Code string         `json:"code"`
			Data map[string]any `json:"data"`
		}
		if err := json.Unmarshal(w401.Body.Bytes(), &env401); err != nil || w401.Code != http.StatusUnauthorized || env401.Code != "common.unauthenticated" {
			t.Fatalf("remote 401: status=%d body=%s err=%v", w401.Code, w401.Body.String(), err)
		}
		if env401.Data["errorCode"] != "source.reauth" {
			t.Fatalf("remote 401 lost errorCode: %#v", env401.Data)
		}
		if _, leaked := env401.Data["extra"]; leaked {
			t.Fatalf("remote 401 leaked extra field: %#v", env401.Data)
		}

		mode.Store("action_required")
		wAction := getSessions("Bearer synthetic")
		var envAction struct {
			Code string         `json:"code"`
			Data map[string]any `json:"data"`
		}
		if err := json.Unmarshal(wAction.Body.Bytes(), &envAction); err != nil || wAction.Code != http.StatusServiceUnavailable || envAction.Code != "channel.action_required" {
			t.Fatalf("remote action_required: status=%d body=%s err=%v", wAction.Code, wAction.Body.String(), err)
		}
		if envAction.Data["reason"] != "reauth" || envAction.Data["errorCode"] != "source.reauth" || envAction.Data["hint"] != "Re-login" {
			t.Fatalf("remote action_required data=%#v", envAction.Data)
		}
		if _, leaked := envAction.Data["extra"]; leaked {
			t.Fatalf("remote action_required leaked extra field: %#v", envAction.Data)
		}

		mode.Store("offline")
		wOffline := getSessions("Bearer synthetic")
		var envOffline basehttp.Response
		if err := json.Unmarshal(wOffline.Body.Bytes(), &envOffline); err != nil || wOffline.Code != http.StatusServiceUnavailable || envOffline.Code != "channel.offline" {
			t.Fatalf("remote offline: status=%d body=%s err=%v", wOffline.Code, wOffline.Body.String(), err)
		}

		wLocal401 := getSessions("")
		var envLocal401 struct {
			Code string         `json:"code"`
			Data map[string]any `json:"data"`
		}
		if err := json.Unmarshal(wLocal401.Body.Bytes(), &envLocal401); err != nil || wLocal401.Code != http.StatusUnauthorized || len(envLocal401.Data) != 0 {
			t.Fatalf("local 401 must remain unmarked: status=%d body=%s err=%v", wLocal401.Code, wLocal401.Body.String(), err)
		}
	})
}
