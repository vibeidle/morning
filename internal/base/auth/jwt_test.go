package auth

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"

	baseconf "github.com/vibeidle/morning/internal/base/conf"
	"github.com/vibeidle/morning/pkg/errors"
)

func keyConfig(t *testing.T) (baseconf.JWTConfig, ed25519.PrivateKey) {
	t.Helper()
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := x509.MarshalPKIXPublicKey(public)
	if err != nil {
		t.Fatal(err)
	}
	return baseconf.JWTConfig{
		PrivateKey: base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
		PublicKey:  base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pub})),
		Issuer:     "morning", Audience: "console", CookieName: "session", ExpirySeconds: 3600, RenewBeforeSeconds: 600, Secure: true,
	}, private
}

func TestJWTValidationAndRotation(t *testing.T) {
	t.Parallel()
	cfg, private := keyConfig(t)
	s, err := NewJWT(cfg)
	if err != nil {
		t.Fatal(err)
	}
	token, err := s.SignWithID("subject", "")
	if err != nil {
		t.Fatal(err)
	}
	claims, err := s.Verify(token)
	if err != nil || claims.Subject != "subject" || s.NeedsRenewal(claims) {
		t.Fatalf("fresh token: %+v %v", claims, err)
	}
	for _, tc := range []struct {
		name   string
		change func(*Claims)
	}{
		{"expired", func(c *Claims) { c.ExpiresAt = jwt.NewNumericDate(time.Now().Add(-time.Second)) }},
		{"missing expiry", func(c *Claims) { c.ExpiresAt = nil }},
		{"missing issued time", func(c *Claims) { c.IssuedAt = nil }},
		{"future issued time", func(c *Claims) { c.IssuedAt = jwt.NewNumericDate(time.Now().Add(time.Hour)) }},
		{"wrong issuer", func(c *Claims) { c.Issuer = "other" }},
		{"wrong audience", func(c *Claims) { c.Audience = jwt.ClaimStrings{"other"} }},
		{"missing subject", func(c *Claims) { c.Subject = "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changed := *claims
			tc.change(&changed)
			raw, err := jwt.NewWithClaims(jwt.SigningMethodEdDSA, changed).SignedString(private)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.Verify(raw); !errors.Is(err, errors.ErrUnauthenticated) {
				t.Fatalf("accepted invalid token: %v", err)
			}
		})
	}
	raw, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte("wrong-algorithm"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Verify(raw); !errors.Is(err, errors.ErrUnauthenticated) {
		t.Fatal("accepted wrong algorithm")
	}
	newCfg, _ := keyConfig(t)
	verifier, err := NewJWT(newCfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := verifier.Verify(token); !errors.Is(err, errors.ErrUnauthenticated) {
		t.Fatal("accepted wrong key")
	}
	newCfg.OldPublicKeys = []string{cfg.PublicKey}
	verifier, err = NewJWT(newCfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := verifier.Verify(token); err != nil {
		t.Fatalf("old key rotation: %v", err)
	}
	newCfg.PrivateKey = ""
	verifier, err = NewJWT(newCfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := verifier.SignWithID("subject", ""); !errors.Is(err, errors.ErrUnavailable) {
		t.Fatal("public-only verifier signed token")
	}
	expiring := *claims
	expiring.ExpiresAt = jwt.NewNumericDate(time.Now().Add(time.Minute))
	if !s.NeedsRenewal(&expiring) {
		t.Fatal("missed renewal window")
	}
	expiring.ExpiresAt = jwt.NewNumericDate(time.Now().Add(-time.Minute))
	if s.NeedsRenewal(&expiring) {
		t.Fatal("renewed expired token")
	}
	for _, change := range []func(*baseconf.JWTConfig){
		func(c *baseconf.JWTConfig) { c.PrivateKey = "secret-invalid" },
		func(c *baseconf.JWTConfig) { c.OldPublicKeys = []string{"secret-invalid"} },
		func(c *baseconf.JWTConfig) { c.RenewBeforeSeconds = c.ExpirySeconds },
		func(c *baseconf.JWTConfig) { c.PrivateKey = ""; c.PublicKey = "" },
	} {
		bad := cfg
		change(&bad)
		if _, err := NewJWT(bad); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("bad configuration accepted: %v", err)
		}
	}
}

func TestCookieAuthenticationWithJWT(t *testing.T) {
	t.Parallel()
	cfg, _ := keyConfig(t)
	s, err := NewJWT(cfg)
	if err != nil {
		t.Fatal(err)
	}
	token, err := s.SignWithID("subject", "")
	if err != nil {
		t.Fatal(err)
	}
	revoked := false
	engine := authEngine(t, Verifiers{Cookie: func(_ context.Context, raw string) (*Principal, error) {
		c, err := s.Verify(raw)
		if err != nil {
			return nil, err
		}
		if revoked {
			return nil, errors.ErrUnauthenticated
		}
		return &Principal{Subject: c.Subject}, nil
	}})
	for _, status := range []int{204, 401} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", "https://example.com/protected", nil)
		r.AddCookie(&http.Cookie{Name: s.CookieName(), Value: token})
		engine.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("cookie status=%d body=%s", w.Code, w.Body)
		}
		revoked = true
	}
}

func TestCookieAttributesAndCommit(t *testing.T) {
	t.Parallel()
	cfg, _ := keyConfig(t)
	s, err := NewJWT(cfg)
	if err != nil {
		t.Fatal(err)
	}
	token, err := s.SignWithID("subject", "")
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	if err := s.SetCookie(c, token); err != nil {
		t.Fatal(err)
	}
	cookies := w.Result().Cookies()
	if len(cookies) != 1 || !cookies[0].Secure || !cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteLaxMode || cookies[0].Domain != "" || cookies[0].Path != "/" || cookies[0].MaxAge != 3600 {
		t.Fatalf("cookie attributes: %+v", cookies)
	}
	w = httptest.NewRecorder()
	c, _ = gin.CreateTestContext(w)
	if err := s.ClearCookie(c); err != nil {
		t.Fatal(err)
	}
	if cookie := w.Result().Cookies()[0]; cookie.MaxAge != -1 || !cookie.HttpOnly || !cookie.Secure {
		t.Fatalf("delete cookie: %+v", cookie)
	}
	c.Writer.WriteHeaderNow()
	if err := s.SetCookie(c, token); err == nil {
		t.Fatal("set cookie after commit")
	}
	if err := s.ClearCookie(c); err == nil {
		t.Fatal("clear cookie after commit")
	}
}
