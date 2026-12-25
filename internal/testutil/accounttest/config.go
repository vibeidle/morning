// Package accounttest generates temporary deployment credentials for isolated account tests.
package accounttest

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"testing"

	baseconf "github.com/vibeidle/morning/internal/base/conf"
	"github.com/vibeidle/morning/internal/morning/conf"
)

// JWT generates signing configuration only for this test without writing files.
func JWT(t *testing.T) baseconf.JWTConfig {
	t.Helper()
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		t.Fatal(err)
	}
	return baseconf.JWTConfig{PrivateKey: base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})), Issuer: "morning", Audience: "morning", CookieName: "morning_session", ExpirySeconds: 604800, RenewBeforeSeconds: 172800}
}

// Configure supplies initialization input required by a new account database.
func Configure(t *testing.T, cfg *conf.Config) {
	t.Helper()
	cfg.JWT.PrivateKey = JWT(t).PrivateKey
	cfg.AdminKey = "test-admin-key"
}
