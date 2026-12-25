package http

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json/v2"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/vibeidle/morning/internal/base/auth"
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
	fileservice "github.com/vibeidle/morning/internal/morning/service/file"
	"github.com/vibeidle/morning/internal/testutil/accounttest"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/tunnel"
	"github.com/vibeidle/morning/pkg/xlog"
)

type recordingLinkService struct {
	LinkService
	acceptCalls atomic.Int32
	lastToken   string
	addErr      error
}

func (s *recordingLinkService) IdentityHeader(context.Context) (string, error) {
	return "eyJpZCI6Im1vXzAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwIn0", nil
}

func (s *recordingLinkService) IdentityHeaderForKey(ctx context.Context, _ string) (string, error) {
	return s.IdentityHeader(ctx)
}

func (s *recordingLinkService) Accept(_ context.Context, _, token string, _ func() (*tunnel.Session, error)) error {
	s.acceptCalls.Add(1)
	s.lastToken = token
	return errors.ErrConflict.New("synthetic link accept stop")
}

func (s *recordingLinkService) Add(context.Context, string, string, *string) (model.InstanceLink, error) {
	return model.InstanceLink{}, s.addErr
}

type countingAPIKeyStore struct {
	admin.Store
	lookups atomic.Int32
}

func (c *countingAPIKeyStore) APIKey(ctx context.Context, id base.APIKeyID) (*model.APIKey, error) {
	c.lookups.Add(1)
	return c.Store.APIKey(ctx, id)
}

type countingJWT struct {
	*auth.JWT
	verifies atomic.Int32
}

func (c *countingJWT) Verify(raw string) (*auth.Claims, error) {
	c.verifies.Add(1)
	return c.JWT.Verify(raw)
}

type accountFixture struct {
	api      *Service
	keys     *apikey.Service
	files    *fileservice.Service
	counted  *countingAPIKeyStore
	jwt      *countingJWT
	jwtCfg   baseconf.JWTConfig
	adminKey string
}

func newAccountFixture(t *testing.T, store *db.Store, publicURL string, configureJWT func(*baseconf.JWTConfig)) accountFixture {
	t.Helper()
	jwtCfg := accounttest.JWT(t)
	jwtCfg.CookieName = "account_test"
	jwtCfg.Secure = false
	if configureJWT != nil {
		configureJWT(&jwtCfg)
	}
	jwt, err := auth.NewJWT(jwtCfg)
	if err != nil {
		t.Fatal(err)
	}
	countedJWT := &countingJWT{JWT: jwt}
	keys := apikey.New(store)
	t.Cleanup(func() {
		if err := keys.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	})
	objects, err := storage.NewService(baseconf.StorageConfig{
		Items: []baseconf.StorageItem{{ID: "disk", Type: "local", Config: map[string]any{"base_path": t.TempDir()}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	files := fileservice.New(store, objects, nil, jwt, "http://127.0.0.1:8080")
	if err := files.Initialize(t.Context(), t.TempDir()); err != nil {
		t.Fatal(err)
	}
	const adminKey = "synthetic-admin-key"
	counted := &countingAPIKeyStore{Store: store}
	accounts, err := admin.New(t.Context(), counted, countedJWT, keys, adminKey, publicURL)
	if err != nil {
		t.Fatal(err)
	}
	authentication, err := auth.New(baseconf.AuthConfig{CookieName: jwtCfg.CookieName}, publicURL, auth.Verifiers{
		Bearer: accounts.VerifyKey,
		Cookie: accounts.VerifyCookie,
	})
	if err != nil {
		t.Fatal(err)
	}
	channels, err := channelservice.New(8, channelservice.ToolConfig{Timeout: time.Second, TimeoutMax: time.Minute, RetentionDays: 7, RetentionCount: 1000}, store, accounts, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := channels.Close(); err != nil {
			t.Error(err)
		}
	})
	logs, err := xlog.Open(xlog.LogConfig{Level: "disabled"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = logs.Close() })
	api, err := New(Deps{
		Config: baseconf.HTTPConfig{
			Addr: "127.0.0.1:0", ReadHeaderTimeoutSeconds: 5, ReadTimeoutSeconds: 30,
			WriteTimeoutSeconds: 30, IdleTimeoutSeconds: 60, ShutdownTimeoutSeconds: 5,
			MaxHeaderBytes: 1048576,
		},
		Logs: logs, Auth: authentication, Channels: channels, CallTimeout: time.Second, Accounts: accounts, Keys: keys, JWT: countedJWT, Files: files,
	})
	if err != nil {
		t.Fatal(err)
	}
	return accountFixture{api: api, keys: keys, files: files, counted: counted, jwt: countedJWT, jwtCfg: jwtCfg, adminKey: adminKey}
}

func countAPIKeyQueries(t *testing.T, handle *database.Handle) *atomic.Int32 {
	t.Helper()
	var count atomic.Int32
	table := (model.APIKey{}).TableName()
	name := "test:apikey-count:" + t.Name()
	cb := handle.Read().Callback().Query()
	if err := cb.After("gorm:query").Register(name, func(tx *gorm.DB) {
		if tx.Statement != nil && tx.Statement.Table == table {
			count.Add(1)
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := cb.Remove(name); err != nil {
			t.Error(err)
		}
	})
	return &count
}

func TestChannelAndLinkBearerAuthorization(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		f := newAccountFixture(t, store, "", nil)
		api, keys, adminKey := f.api, f.keys, f.adminKey
		channelKey, err := keys.Create(t.Context(), &model.APIKey{Name: "channel-reg", ChannelAccess: true})
		if err != nil {
			t.Fatal(err)
		}
		ordinaryKey, err := keys.Create(t.Context(), &model.APIKey{Name: "ordinary", AllChannels: true})
		if err != nil {
			t.Fatal(err)
		}

		register := func(authHeaders []string, account string) (int, []byte) {
			t.Helper()
			body := `{"protocolVersion":1,"channelType":"fixture","accountID":"` + account + `","displayName":"Fixture","finger":"fp-` + account + `"}`
			req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/channel", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			for _, h := range authHeaders {
				req.Header.Add("Authorization", h)
			}
			w := httptest.NewRecorder()
			api.Handler().ServeHTTP(w, req)
			return w.Code, w.Body.Bytes()
		}
		var registeredChannelID string
		for _, tc := range []struct {
			name    string
			headers []string
			account string
			want    int
		}{
			{"upper bearer channelAccess", []string{"Bearer " + channelKey.Key}, "acc-upper", http.StatusOK},
			{"lower bearer channelAccess", []string{"bearer " + channelKey.Key}, "acc-lower", http.StatusOK},
			{"rfc6750 multiple spaces channelAccess", []string{"Bearer  " + channelKey.Key}, "acc-spaces", http.StatusOK},
			{"empty bearer token", []string{"Bearer "}, "acc-empty", http.StatusUnauthorized},
			{"duplicate authorization headers", []string{"Bearer " + channelKey.Key, "Bearer " + channelKey.Key}, "acc-dup", http.StatusUnauthorized},
			{"bare key rejected", []string{channelKey.Key}, "acc-bare", http.StatusUnauthorized},
			{"ordinary key denied", []string{"Bearer " + ordinaryKey.Key}, "acc-denied", http.StatusForbidden},
			{"admin key allowed", []string{"Bearer " + adminKey}, "acc-admin", http.StatusOK},
		} {
			t.Run(tc.name, func(t *testing.T) {
				got, body := register(tc.headers, tc.account)
				if got != tc.want {
					t.Fatalf("POST /api/channel (%s): status=%d, want %d, body=%s", tc.name, got, tc.want, body)
				}
				if tc.name == "upper bearer channelAccess" {
					var wire SuccessResp[RegistrationResp]
					if err := json.Unmarshal(body, &wire); err != nil || wire.Data.ChannelID == "" {
						t.Fatalf("decode registration: %s %v", body, err)
					}
					registeredChannelID = string(wire.Data.ChannelID)
				}
			})
		}

		for _, tc := range []struct {
			name    string
			headers []string
			want    int
		}{
			{"channel heartbeat single valid bearer", []string{"Bearer  " + channelKey.Key}, http.StatusOK},
			{"channel heartbeat duplicate authorization", []string{"Bearer " + channelKey.Key, "Bearer " + channelKey.Key}, http.StatusUnauthorized},
		} {
			t.Run(tc.name, func(t *testing.T) {
				req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/channel/heartbeat", nil)
				req.Header.Set("X-Channel-ID", registeredChannelID)
				req.Header.Set("X-Finger", "fp-acc-upper")
				for _, h := range tc.headers {
					req.Header.Add("Authorization", h)
				}
				w := httptest.NewRecorder()
				api.Handler().ServeHTTP(w, req)
				if w.Code != tc.want {
					t.Fatalf("POST /api/channel/heartbeat (%s): status=%d, want %d, body=%s", tc.name, w.Code, tc.want, w.Body)
				}
			})
		}

		links := &recordingLinkService{
			addErr: errors.ErrUnauthenticated.New("Remote refused the link (HTTP 401); update its key."),
		}
		api.SetLinks(links)
		for _, tc := range []struct {
			name       string
			headers    []string
			wantStatus int
			wantCalls  int32
			wantToken  string
		}{
			{"link bare key rejected", []string{adminKey}, http.StatusUnauthorized, 0, ""},
			{"link empty bearer rejected before accept", []string{"Bearer "}, http.StatusUnauthorized, 0, ""},
			{"link duplicate authorization rejected", []string{"Bearer " + adminKey, "Bearer " + adminKey}, http.StatusUnauthorized, 0, ""},
			{"link lowercase bearer accepted", []string{"bearer " + adminKey}, http.StatusConflict, 1, adminKey},
			{"link rfc6750 multiple spaces accepted", []string{"Bearer  " + adminKey}, http.StatusConflict, 1, adminKey},
		} {
			t.Run(tc.name, func(t *testing.T) {
				links.acceptCalls.Store(0)
				links.lastToken = ""
				req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/api/link", nil)
				for _, h := range tc.headers {
					req.Header.Add("Authorization", h)
				}
				w := httptest.NewRecorder()
				api.Handler().ServeHTTP(w, req)
				if w.Code != tc.wantStatus {
					t.Fatalf("GET /api/link (%s): status=%d, want %d, body=%s", tc.name, w.Code, tc.wantStatus, w.Body)
				}
				if got := links.acceptCalls.Load(); got != tc.wantCalls {
					t.Fatalf("GET /api/link (%s): Accept calls=%d, want %d", tc.name, got, tc.wantCalls)
				}
				if links.lastToken != tc.wantToken {
					t.Fatalf("GET /api/link (%s): token=%q, want %q", tc.name, links.lastToken, tc.wantToken)
				}
			})
		}

		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/v1/remotes", strings.NewReader(`{"url":"https://peer.example","key":"bad"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+adminKey)
		w := httptest.NewRecorder()
		api.Handler().ServeHTTP(w, req)
		if w.Code != http.StatusBadGateway {
			t.Fatalf("POST /api/v1/remotes: status=%d, want 502, body=%s", w.Code, w.Body)
		}
		var resp basehttp.Response
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(resp.Message, "401") || strings.Contains(resp.Message, "\n") || strings.HasPrefix(resp.Message, "error [") {
			t.Fatalf("POST /api/v1/remotes error message is not single-line safe description: %q", resp.Message)
		}
	})
}

func TestCookieSingleLookupRenewalAndRevocation(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		oldCfg := accounttest.JWT(t)
		oldCfg.ExpirySeconds = 60
		oldCfg.RenewBeforeSeconds = 10
		oldPrivate, err := auth.ParsePrivateKey(oldCfg.PrivateKey)
		if err != nil {
			t.Fatal(err)
		}
		oldPubDER, err := x509.MarshalPKIXPublicKey(oldPrivate.Public())
		if err != nil {
			t.Fatal(err)
		}
		oldPubPEM := base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: oldPubDER}))
		oldJWT, err := auth.NewJWT(oldCfg)
		if err != nil {
			t.Fatal(err)
		}
		f := newAccountFixture(t, store, "", func(cfg *baseconf.JWTConfig) {
			cfg.OldPublicKeys = []string{oldPubPEM}
		})
		api, keys, counted, countedJWT, jwtCfg := f.api, f.keys, f.counted, f.jwt, f.jwtCfg
		key, err := keys.Create(t.Context(), &model.APIKey{Name: "cookie-user", AllChannels: true})
		if err != nil {
			t.Fatal(err)
		}
		shortCfg := jwtCfg
		shortCfg.ExpirySeconds = 60
		shortCfg.RenewBeforeSeconds = 10
		shortJWT, err := auth.NewJWT(shortCfg)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256([]byte(key.Key))
		keyFingerprint := hex.EncodeToString(sum[:])
		expiringToken, err := shortJWT.SignWithID(string(key.ID), keyFingerprint)
		if err != nil {
			t.Fatal(err)
		}
		sessionCookie := &http.Cookie{Name: jwtCfg.CookieName, Value: expiringToken}

		queries := countAPIKeyQueries(t, handle)
		queries.Store(0)
		counted.lookups.Store(0)
		countedJWT.verifies.Store(0)

		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/api/v1/me", nil)
		req.AddCookie(sessionCookie)
		w := httptest.NewRecorder()
		api.Handler().ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/me failed: %d %s", w.Code, w.Body)
		}
		if got := queries.Load(); got != 1 {
			t.Fatalf("Cookie request queried api_keys %d times, want 1", got)
		}
		if got := counted.lookups.Load(); got != 1 {
			t.Fatalf("Cookie request store.APIKey lookups = %d, want 1", got)
		}
		if got := countedJWT.verifies.Load(); got != 1 {
			t.Fatalf("Cookie request verified JWT %d times, want 1", got)
		}
		renewed := w.Result().Cookies()
		if len(renewed) != 1 || renewed[0].Value == "" {
			t.Fatalf("expected renewed Set-Cookie, got %+v", renewed)
		}

		oldExpiringToken, err := oldJWT.SignWithID(string(key.ID), keyFingerprint)
		if err != nil {
			t.Fatal(err)
		}
		queries.Store(0)
		counted.lookups.Store(0)
		countedJWT.verifies.Store(0)
		rotatedReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/api/v1/me", nil)
		rotatedReq.AddCookie(&http.Cookie{Name: jwtCfg.CookieName, Value: oldExpiringToken})
		rotatedW := httptest.NewRecorder()
		api.Handler().ServeHTTP(rotatedW, rotatedReq)
		if rotatedW.Code != http.StatusOK {
			t.Fatalf("rotated old-key cookie failed: %d %s", rotatedW.Code, rotatedW.Body)
		}
		if got := queries.Load(); got != 1 || counted.lookups.Load() != 1 || countedJWT.verifies.Load() != 1 {
			t.Fatalf("rotated cookie counts db=%d store=%d jwt=%d, want 1/1/1", got, counted.lookups.Load(), countedJWT.verifies.Load())
		}
		rotatedRenewed := rotatedW.Result().Cookies()
		if len(rotatedRenewed) != 1 || rotatedRenewed[0].Value == "" {
			t.Fatalf("expected renewed Set-Cookie after old-key rotation, got %+v", rotatedRenewed)
		}

		queries.Store(0)
		counted.lookups.Store(0)
		countedJWT.verifies.Store(0)
		bearerReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/api/v1/me", nil)
		bearerReq.Header.Set("Authorization", "Bearer "+key.Key)
		bearerReq.AddCookie(sessionCookie)
		bearerW := httptest.NewRecorder()
		api.Handler().ServeHTTP(bearerW, bearerReq)
		if bearerW.Code != http.StatusOK || len(bearerW.Result().Cookies()) != 0 {
			t.Fatalf("Bearer request renewed cookie or failed: %d cookies=%v", bearerW.Code, bearerW.Result().Cookies())
		}
		if got := countedJWT.verifies.Load(); got != 0 {
			t.Fatalf("Bearer request verified JWT %d times, want 0", got)
		}

		key.Status = model.APIKeyStatusDisabled
		if _, err := keys.Update(t.Context(), key); err != nil {
			t.Fatal(err)
		}
		queries.Store(0)
		counted.lookups.Store(0)
		countedJWT.verifies.Store(0)
		revokedReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/api/v1/me", nil)
		revokedReq.AddCookie(renewed[0])
		revokedW := httptest.NewRecorder()
		api.Handler().ServeHTTP(revokedW, revokedReq)
		if revokedW.Code != http.StatusUnauthorized || len(revokedW.Result().Cookies()) != 0 {
			t.Fatalf("revoked cookie accepted: %d cookies=%v", revokedW.Code, revokedW.Result().Cookies())
		}
		if got := queries.Load(); got != 1 || counted.lookups.Load() != 1 || countedJWT.verifies.Load() != 1 {
			t.Fatalf("revoked cookie counts db=%d store=%d jwt=%d, want 1/1/1", got, counted.lookups.Load(), countedJWT.verifies.Load())
		}
	})
}

func TestUploadTicketBearerPrefix(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		f := newAccountFixture(t, store, "", nil)
		pending := &model.File{ID: base.NewFileID(), ChannelID: base.NewChannelID(), Name: "ticket.bin", Size: 3}
		grant, err := f.files.PresignUploadIdempotent(t.Context(), pending)
		if err != nil {
			t.Fatal(err)
		}
		authHeader := grant.Headers["Authorization"]
		rawTicket, ok := strings.CutPrefix(authHeader, "Bearer ")
		if !ok || rawTicket == "" {
			t.Fatalf("unexpected presign authorization header: %q", authHeader)
		}

		postUpload := func(headers []string, payload string) *httptest.ResponseRecorder {
			t.Helper()
			req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080"+grant.URL, strings.NewReader(payload))
			req.Header.Set("Content-Type", "application/octet-stream")
			for _, h := range headers {
				req.Header.Add("Authorization", h)
			}
			w := httptest.NewRecorder()
			f.api.Handler().ServeHTTP(w, req)
			return w
		}

		for _, tc := range []struct {
			name    string
			headers []string
			want    int
		}{
			{"bare upload ticket rejected", []string{rawTicket}, http.StatusUnauthorized},
			{"empty bearer rejected", []string{"Bearer "}, http.StatusUnauthorized},
			{"duplicate authorization rejected", []string{authHeader, authHeader}, http.StatusUnauthorized},
			{"service issued bearer ticket accepted", []string{authHeader}, http.StatusOK},
		} {
			t.Run(tc.name, func(t *testing.T) {
				w := postUpload(tc.headers, "abc")
				if w.Code != tc.want {
					t.Fatalf("POST %s (%s): status=%d, want %d, body=%s", grant.URL, tc.name, w.Code, tc.want, w.Body)
				}
			})
		}

		confirmed, err := f.files.ConfirmUpload(t.Context(), pending.ID)
		if err != nil || confirmed.Status != model.FileStatusSuccess || confirmed.Size != 3 {
			t.Fatalf("confirm upload: %+v %v", confirmed, err)
		}
		reader, err := f.files.OpenLocal(t.Context(), confirmed)
		if err != nil {
			t.Fatal(err)
		}
		defer reader.Close()
		data, err := io.ReadAll(reader)
		if err != nil || string(data) != "abc" {
			t.Fatalf("uploaded bytes=%q err=%v", data, err)
		}

		second := &model.File{ID: base.NewFileID(), ChannelID: base.NewChannelID(), Name: "ticket-spaces.bin", Size: 3}
		secondGrant, err := f.files.PresignUploadIdempotent(t.Context(), second)
		if err != nil {
			t.Fatal(err)
		}
		secondRaw, ok := strings.CutPrefix(secondGrant.Headers["Authorization"], "Bearer ")
		if !ok || secondRaw == "" {
			t.Fatalf("unexpected second presign header: %q", secondGrant.Headers["Authorization"])
		}
		if w := postUpload([]string{"bearer  " + secondRaw}, "xyz"); w.Code != http.StatusOK {
			t.Fatalf("POST %s (lowercase multiple spaces): status=%d, want 200, body=%s", secondGrant.URL, w.Code, w.Body)
		}
	})
}

func TestLoginTrustedPublicOriginAndSingleQuery(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		f := newAccountFixture(t, store, "https://console.example.com", nil)
		api, adminKey := f.api, f.adminKey
		queries := countAPIKeyQueries(t, handle)

		queries.Store(0)
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/v1/login", strings.NewReader(`{"key":"`+adminKey+`"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "https://console.example.com")
		w := httptest.NewRecorder()
		api.Handler().ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("trusted public origin login failed: %d %s", w.Code, w.Body)
		}
		if len(w.Result().Cookies()) != 1 {
			t.Fatalf("trusted public origin login missing Set-Cookie")
		}
		var wire SuccessResp[PrincipalResp]
		if err := json.Unmarshal(w.Body.Bytes(), &wire); err != nil || !wire.Data.Admin || wire.Data.Kind != auth.APIKey {
			t.Fatalf("trusted public origin login principal: %+v %v", wire, err)
		}
		if got := queries.Load(); got != 1 {
			t.Fatalf("login queried api_keys %d times, want 1", got)
		}

		queries.Store(0)
		evilReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/v1/login", strings.NewReader(`{"key":"`+adminKey+`"}`))
		evilReq.Header.Set("Content-Type", "application/json")
		evilReq.Header.Set("Origin", "https://evil.example.com")
		evilW := httptest.NewRecorder()
		api.Handler().ServeHTTP(evilW, evilReq)
		if evilW.Code != http.StatusForbidden || len(evilW.Result().Cookies()) != 0 {
			t.Fatalf("untrusted origin login accepted: %d cookies=%v", evilW.Code, evilW.Result().Cookies())
		}
		if got := queries.Load(); got != 0 {
			t.Fatalf("rejected origin still queried api_keys %d times", got)
		}

		crossSiteReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/api/v1/login", strings.NewReader(`{"key":"`+adminKey+`"}`))
		crossSiteReq.Header.Set("Content-Type", "application/json")
		crossSiteReq.Header.Set("Origin", "https://console.example.com")
		crossSiteReq.Header.Set("Sec-Fetch-Site", "cross-site")
		crossSiteW := httptest.NewRecorder()
		api.Handler().ServeHTTP(crossSiteW, crossSiteReq)
		if crossSiteW.Code != http.StatusForbidden || len(crossSiteW.Result().Cookies()) != 0 {
			t.Fatalf("cross-site metadata override accepted: %d cookies=%v", crossSiteW.Code, crossSiteW.Result().Cookies())
		}
	})
}
