package admin

import (
	"bytes"
	"context"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/apikey"
	"github.com/vibeidle/morning/internal/testutil/accounttest"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestMain(m *testing.M) {
	os.Exit(databasetest.Main(m, func(ctx context.Context, h *database.Handle) error { return db.New(h).Migrate(ctx) }))
}

// Both storage backends must retain the generated credential and reject the old generation without a time delay.
func TestKeyLifecycle(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		jwt, err := auth.NewJWT(accounttest.JWT(t))
		if err != nil {
			t.Fatal(err)
		}
		keys := apikey.New(store)
		t.Cleanup(func() {
			if err := keys.Shutdown(context.Background()); err != nil {
				t.Error(err)
			}
		})
		var output bytes.Buffer
		logger := zerolog.New(&output)
		ctx := logger.WithContext(t.Context())
		start := func(override string) *Service {
			t.Helper()
			s, err := New(ctx, store, jwt, keys, override, "https://console.example.test")
			if err != nil {
				t.Fatal(err)
			}
			return s
		}
		s := start("")
		key, err := keys.Get(ctx, s.bootstrapID)
		if err != nil || !strings.HasPrefix(key.Key, "sk-") || key.Name != "default" || !key.Admin {
			t.Fatalf("default key: %+v %v", key, err)
		}
		if err := s.LogLink(ctx); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(output.String(), "https://console.example.test/?k="+key.Key) {
			t.Fatal("console link missing")
		}
		restarted := start("")
		if restarted.bootstrapID != key.ID {
			t.Fatal("restart replaced default")
		}
		cookie, loginPrincipal, err := s.Login(ctx, key.Key)
		if err != nil || loginPrincipal == nil || !loginPrincipal.IsAdmin() || loginPrincipal.APIKeyID != string(key.ID) {
			t.Fatalf("login: %+v %v", loginPrincipal, err)
		}
		p, err := s.VerifyCookie(ctx, cookie)
		if err != nil || p.Kind != auth.APIKey || p.APIKeyID != string(key.ID) || !p.IsAdmin() {
			t.Fatalf("admin principal: %+v %v", p, err)
		}
		second, err := keys.Create(ctx, &model.APIKey{Admin: true, Name: "second"})
		if err != nil {
			t.Fatal(err)
		}
		next, err := keys.UpdateKey(ctx, key.ID, "")
		if err != nil || next.Key == key.Key {
			t.Fatalf("rotate: %v", err)
		}
		for name, verify := range map[string]func() error{
			"bearer": func() error { _, err := s.VerifyKey(ctx, key.Key); return err },
			"login":  func() error { _, _, err := s.Login(ctx, key.Key); return err },
			"cookie": func() error { _, err := s.VerifyCookie(ctx, cookie); return err },
		} {
			if !errors.Is(verify(), errors.ErrUnauthenticated) {
				t.Fatalf("old %s accepted", name)
			}
		}
		if _, _, err := s.Login(ctx, next.Key); err != nil {
			t.Fatal(err)
		}
		secondCookie, _, err := s.Login(ctx, second.Key)
		if err != nil {
			t.Fatal(err)
		}
		for _, id := range []base.APIKeyID{key.ID, second.ID} {
			if err := keys.Delete(ctx, id); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := s.VerifyCookie(ctx, secondCookie); !errors.Is(err, errors.ErrUnauthenticated) {
			t.Fatalf("deleted session: %v", err)
		}
		s = start("")
		rows, total, err := keys.List(ctx, model.Page{Limit: 100}, nil)
		if err != nil || total != 0 || len(rows) != 0 {
			t.Fatalf("recreated deleted admins: %+v %v", rows, err)
		}
		local, err := s.jwt.SignWithID(auth.LocalAdmin, "")
		if err != nil {
			t.Fatal(err)
		}
		if p, err := s.VerifyCookie(ctx, local); !errors.Is(err, errors.ErrUnauthenticated) {
			t.Fatalf("local administrator cookie: %+v %v", p, err)
		}
		if renewed, err := s.RenewSession(auth.Session{Subject: auth.LocalAdmin, NeedsRenewal: true}); err != nil || renewed != "" {
			t.Fatalf("local administrator session renewed: %q %v", renewed, err)
		}
		if p, err := s.Get(ctx, auth.LocalAdmin); err != nil || !p.IsAdmin() || p.Kind != auth.LocalAdmin {
			t.Fatalf("local administrator execution principal: %+v %v", p, err)
		}
		env := start("synthetic-environment-key")
		envCookie, _, err := env.Login(ctx, "synthetic-environment-key")
		if err != nil {
			t.Fatal(err)
		}
		managed, err := keys.Get(ctx, env.bootstrapID)
		if err != nil {
			t.Fatal(err)
		}
		if !managed.Admin || !managed.ReadOnly {
			t.Fatalf("environment key: %+v", managed)
		}
		if _, err := keys.Update(ctx, managed); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("environment update: %v", err)
		}
		if _, err := keys.UpdateKey(ctx, managed.ID, ""); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("environment rotate: %v", err)
		}
		if err := keys.Delete(ctx, managed.ID); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("environment delete: %v", err)
		}
		env = start("synthetic-replacement-key")
		if _, err := env.VerifyKey(ctx, "synthetic-environment-key"); !errors.Is(err, errors.ErrUnauthenticated) {
			t.Fatalf("old environment key: %v", err)
		}
		if _, err := env.VerifyCookie(ctx, envCookie); !errors.Is(err, errors.ErrUnauthenticated) {
			t.Fatalf("old environment session: %v", err)
		}
		if p, err := env.VerifyKey(ctx, "synthetic-replacement-key"); err != nil || !p.IsAdmin() {
			t.Fatalf("new environment key: %v", err)
		}
		retainedCookie, _, err := env.Login(ctx, "synthetic-replacement-key")
		if err != nil {
			t.Fatal(err)
		}
		ordinary := start("")
		retained, err := keys.Get(ctx, managed.ID)
		if err != nil || retained.ReadOnly || retained.Key != "synthetic-replacement-key" {
			t.Fatalf("environment removal: %+v %v", retained, err)
		}
		if _, err := ordinary.VerifyCookie(ctx, retainedCookie); err != nil {
			t.Fatalf("environment removal invalidated session: %v", err)
		}
		retained.Name = "managed in console"
		if _, err := keys.Update(ctx, retained); err != nil {
			t.Fatal(err)
		}
		if err := keys.Delete(ctx, retained.ID); err != nil {
			t.Fatal(err)
		}

	})
}

// API-key Cookies preserve the principal and use current persisted grants, never grants embedded in a JWT.
func TestAPIKeyCookieScopesAndRevocation(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		jwt, err := auth.NewJWT(accounttest.JWT(t))
		if err != nil {
			t.Fatal(err)
		}
		keys := apikey.New(store)
		service, err := New(t.Context(), store, jwt, keys, "administrator", "http://example.test")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := keys.Shutdown(context.Background()); err != nil {
				t.Error(err)
			}
		})
		channel, err := store.EnsureChannel(t.Context(), "scope", "cookie")
		if err != nil {
			t.Fatal(err)
		}
		key, err := keys.Create(t.Context(), &model.APIKey{Name: "cookie", ChannelPermissions: permissionJSON(t, true, string(channel.ID)), WorkspaceRead: true})
		if err != nil {
			t.Fatal(err)
		}
		cookie, _, err := service.Login(t.Context(), key.Key)
		if err != nil {
			t.Fatal(err)
		}
		p, err := service.VerifyCookie(t.Context(), cookie)
		if err != nil || p.Kind != auth.APIKey || p.IsAdmin() || !p.WorkspaceRead || !p.CanReadWorkspace() || !p.CanReadChannel(string(channel.ID)) || p.CanWriteChannel(string(channel.ID)) {
			t.Fatalf("cookie principal: %+v %v", p, err)
		}
		key.ChannelPermissions = permissionJSON(t, false, string(channel.ID))
		key.WorkspaceRead = false
		if _, err := keys.Update(t.Context(), key); err != nil {
			t.Fatal(err)
		}
		p, err = service.VerifyCookie(t.Context(), cookie)
		if err != nil || p.WorkspaceRead || p.CanReadWorkspace() || !p.CanReadChannel(string(channel.ID)) || !p.CanWriteChannel(string(channel.ID)) {
			t.Fatalf("stale cookie grant: %+v %v", p, err)
		}
		key.Status = model.APIKeyStatusDisabled
		if _, err := keys.Update(t.Context(), key); err != nil {
			t.Fatal(err)
		}
		if _, err := service.VerifyCookie(t.Context(), cookie); !errors.Is(err, errors.ErrUnauthenticated) {
			t.Fatalf("disabled cookie: %v", err)
		}
		key.Status = model.APIKeyStatusActive
		if _, err := keys.Update(t.Context(), key); err != nil {
			t.Fatal(err)
		}
		if _, err := keys.UpdateKey(t.Context(), key.ID, "replacement"); err != nil {
			t.Fatal(err)
		}
		if _, err := service.VerifyCookie(t.Context(), cookie); !errors.Is(err, errors.ErrUnauthenticated) {
			t.Fatalf("replaced cookie: %v", err)
		}
		cookie, _, err = service.Login(t.Context(), "replacement")
		if err != nil {
			t.Fatal(err)
		}
		if err := keys.Delete(t.Context(), key.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := service.VerifyCookie(t.Context(), cookie); !errors.Is(err, errors.ErrUnauthenticated) {
			t.Fatalf("deleted cookie: %v", err)
		}
	})
}

type countingStore struct {
	Store
	lookups atomic.Int32
}

func (c *countingStore) APIKey(ctx context.Context, id base.APIKeyID) (*model.APIKey, error) {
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

func TestChannelAccessAndCountingCookieStore(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		jwtCfg := accounttest.JWT(t)
		jwt, err := auth.NewJWT(jwtCfg)
		if err != nil {
			t.Fatal(err)
		}
		countedJWT := &countingJWT{JWT: jwt}
		shortCfg := jwtCfg
		shortCfg.ExpirySeconds = 60
		shortCfg.RenewBeforeSeconds = 10
		shortJWT, err := auth.NewJWT(shortCfg)
		if err != nil {
			t.Fatal(err)
		}
		keys := apikey.New(store)
		t.Cleanup(func() {
			if err := keys.Shutdown(context.Background()); err != nil {
				t.Error(err)
			}
		})
		counted := &countingStore{Store: store}
		s, err := New(t.Context(), counted, countedJWT, keys, "admin-secret", "http://example.test")
		if err != nil {
			t.Fatal(err)
		}
		channelKey, err := keys.Create(t.Context(), &model.APIKey{Name: "reg", ChannelAccess: true})
		if err != nil {
			t.Fatal(err)
		}
		ordinaryKey, err := keys.Create(t.Context(), &model.APIKey{Name: "ordinary", AllChannels: true})
		if err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			name, header string
			want         error
		}{
			{"empty", "", errors.ErrUnauthenticated},
			{"empty bearer", "Bearer ", errors.ErrUnauthenticated},
			{"bare key", channelKey.Key, errors.ErrUnauthenticated},
			{"invalid bearer", "Bearer invalid", errors.ErrUnauthenticated},
			{"ordinary key denied", "Bearer " + ordinaryKey.Key, errors.ErrPermissionDenied},
			{"upper bearer channelAccess", "Bearer " + channelKey.Key, nil},
			{"lower bearer channelAccess", "bearer " + channelKey.Key, nil},
			{"rfc6750 multiple spaces channelAccess", "Bearer  " + channelKey.Key, nil},
			{"admin key", "Bearer admin-secret", nil},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if _, err := s.ChannelAccess(t.Context(), tc.header); !errors.Is(err, tc.want) {
					t.Fatalf("%s: got %v, want %v", tc.name, err, tc.want)
				}
			})
		}

		_, loginPrincipal, err := s.Login(t.Context(), ordinaryKey.Key)
		if err != nil || loginPrincipal.APIKeyID != string(ordinaryKey.ID) {
			t.Fatalf("login: %+v %v", loginPrincipal, err)
		}
		expiringToken, err := shortJWT.SignWithID(string(ordinaryKey.ID), fingerprint(ordinaryKey.Key))
		if err != nil {
			t.Fatal(err)
		}
		counted.lookups.Store(0)
		countedJWT.verifies.Store(0)
		p, err := s.VerifyCookie(t.Context(), expiringToken)
		if err != nil || p.Session == nil || !p.Session.NeedsRenewal {
			t.Fatalf("VerifyCookie: %+v %v", p, err)
		}
		renewed, err := s.RenewSession(*p.Session)
		if err != nil || renewed == "" {
			t.Fatalf("RenewSession: %q %v", renewed, err)
		}
		if got := counted.lookups.Load(); got != 1 {
			t.Fatalf("VerifyCookie + RenewSession lookups = %d, want 1", got)
		}
		if got := countedJWT.verifies.Load(); got != 1 {
			t.Fatalf("VerifyCookie + RenewSession JWT verifies = %d, want 1", got)
		}
	})
}

func TestLogLinkEmptyOrigin(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		jwt, err := auth.NewJWT(accounttest.JWT(t))
		if err != nil {
			t.Fatal(err)
		}
		keys := apikey.New(store)
		t.Cleanup(func() {
			if err := keys.Shutdown(context.Background()); err != nil {
				t.Error(err)
			}
		})
		var output bytes.Buffer
		ctx := zerolog.New(&output).WithContext(t.Context())
		s, err := New(ctx, store, jwt, keys, "", "")
		if err != nil {
			t.Fatal(err)
		}
		if err := s.LogLink(ctx); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(output.String(), "/?k=") {
			t.Fatalf("LogLink emitted relative link with empty origin: %s", output.String())
		}
		if !strings.Contains(output.String(), "Administrator console HTTP gateway is disabled") {
			t.Fatalf("LogLink missing disabled message with empty origin: %s", output.String())
		}
	})
}

func TestLogLinkBootstrapConvergence(t *testing.T) {
	t.Parallel()
	const origin = "https://console.example.test"

	t.Run("fresh auto-generated key logs query key once and restart logs origin only", func(t *testing.T) {
		dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			jwt, err := auth.NewJWT(accounttest.JWT(t))
			if err != nil {
				t.Fatal(err)
			}
			keys := apikey.New(store)
			t.Cleanup(func() {
				if err := keys.Shutdown(context.Background()); err != nil {
					t.Error(err)
				}
			})

			var firstLog bytes.Buffer
			firstCtx := zerolog.New(&firstLog).WithContext(t.Context())
			first, err := New(firstCtx, store, jwt, keys, "", origin)
			if err != nil {
				t.Fatal(err)
			}
			key, err := keys.Get(firstCtx, first.bootstrapID)
			if err != nil {
				t.Fatal(err)
			}
			if err := first.LogLink(firstCtx); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(firstLog.String(), origin+"/?k="+key.Key) {
				t.Fatalf("first startup log missing bootstrap link: %s", firstLog.String())
			}

			var restartLog bytes.Buffer
			restartCtx := zerolog.New(&restartLog).WithContext(t.Context())
			restarted, err := New(restartCtx, store, jwt, keys, "", origin)
			if err != nil {
				t.Fatal(err)
			}
			if restarted.bootstrapID != first.bootstrapID {
				t.Fatalf("restart bootstrapID = %q, want %q", restarted.bootstrapID, first.bootstrapID)
			}
			if err := restarted.LogLink(restartCtx); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(restartLog.String(), "/?k=") || strings.Contains(restartLog.String(), key.Key) {
				t.Fatalf("restart log leaked plaintext key: %s", restartLog.String())
			}
			if !strings.Contains(restartLog.String(), `"url":"`+origin+`"`) {
				t.Fatalf("restart log missing origin-only URL: %s", restartLog.String())
			}
		})
	})

	t.Run("explicit MORNING_ADMIN_KEY logs origin only", func(t *testing.T) {
		dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
			jwt, err := auth.NewJWT(accounttest.JWT(t))
			if err != nil {
				t.Fatal(err)
			}
			keys := apikey.New(store)
			t.Cleanup(func() {
				if err := keys.Shutdown(context.Background()); err != nil {
					t.Error(err)
				}
			})

			const override = "sk-explicit-admin-key-123456"
			var output bytes.Buffer
			ctx := zerolog.New(&output).WithContext(t.Context())
			s, err := New(ctx, store, jwt, keys, override, origin)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.LogLink(ctx); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(output.String(), "/?k=") || strings.Contains(output.String(), override) {
				t.Fatalf("override log leaked explicit admin key: %s", output.String())
			}
			if !strings.Contains(output.String(), `"url":"`+origin+`"`) {
				t.Fatalf("override log missing origin-only URL: %s", output.String())
			}
		})
	})
}
