package auth

import (
	"crypto/ed25519"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"

	baseconf "github.com/vibeidle/morning/internal/base/conf"
	"github.com/vibeidle/morning/pkg/errors"
)

// Claims contains only standard session claims; user roles and impersonation rules belong to the business domain.
type Claims struct{ jwt.RegisteredClaims }

// JWT provides Ed25519 session signing, verification, rotation, and Cookie operations without reading or writing key files.
type JWT struct {
	cfg     baseconf.JWTConfig
	private ed25519.PrivateKey
	keys    []ed25519.PublicKey
}

// NewJWT loads explicit keys; a public-key-only configuration can verify but cannot sign.
// Missing or invalid keys return errors; no implicit credentials are generated and no keys are logged.
// __Host- and __Secure- cookies require secure transport. Key loading discards PEM strings and caller-owned key slices after parsing.
func NewJWT(cfg baseconf.JWTConfig) (*JWT, error) {
	if cfg.Issuer == "" || cfg.Audience == "" || cfg.ExpirySeconds <= 0 || cfg.ExpirySeconds > 2147483647 || cfg.RenewBeforeSeconds < 0 || cfg.RenewBeforeSeconds >= cfg.ExpirySeconds {
		return nil, errors.ErrInvalidArgument.New("JWT requires issuer, audience, positive expiry seconds, and a renewal window shorter than expiry.")
	}
	if cfg.CookieName == "" || (&http.Cookie{Name: cfg.CookieName, Value: "test", Path: "/", Secure: cfg.Secure, HttpOnly: true}).Valid() != nil {
		return nil, errors.ErrInvalidArgument.New("A valid JWT cookie name is required.")
	}
	if (strings.HasPrefix(cfg.CookieName, "__Host-") || strings.HasPrefix(cfg.CookieName, "__Secure-")) && !cfg.Secure {
		return nil, errors.ErrInvalidArgument.New("Prefixed JWT cookies require secure transport.")
	}
	s := &JWT{cfg: cfg}
	var current ed25519.PublicKey
	if cfg.PrivateKey != "" {
		private, err := ParsePrivateKey(cfg.PrivateKey)
		if err != nil {
			return nil, err
		}
		s.private = private
		current = private.Public().(ed25519.PublicKey)
	}
	if cfg.PublicKey != "" {
		key, err := parsePublicKey(cfg.PublicKey)
		if err != nil {
			return nil, err
		}
		if current != nil && !current.Equal(key) {
			return nil, errors.ErrInvalidArgument.New("JWT public and private keys do not match.")
		}
		current = key
	}
	if current == nil {
		return nil, errors.ErrInvalidArgument.New("A JWT signing or verification key is required.")
	}
	s.keys = append(s.keys, current)
	for _, raw := range cfg.OldPublicKeys {
		key, err := parsePublicKey(raw)
		if err != nil {
			return nil, err
		}
		s.keys = append(s.keys, key)
	}
	s.cfg.PrivateKey = ""
	s.cfg.PublicKey = ""
	s.cfg.OldPublicKeys = nil
	return s, nil
}

// ParsePrivateKey validates and parses Base64-encoded Ed25519 PKCS#8 PEM without echoing the key.
func ParsePrivateKey(raw string) (ed25519.PrivateKey, error) {
	block, err := decodePEM(raw)
	if err != nil {
		return nil, err
	}
	key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, errors.ErrInvalidArgument.New("Invalid JWT private key.")
	}
	private, ok := key.(ed25519.PrivateKey)
	if !ok {
		return nil, errors.ErrInvalidArgument.New("JWT private key must use Ed25519.")
	}
	return private, nil
}

// SignWithID issues a session with a standard jti; the consuming domain checks revocation semantics.
func (s *JWT) SignWithID(subject, id string) (string, error) {
	if subject == "" {
		return "", errors.ErrInvalidArgument.New("JWT subject is required.")
	}
	if s.private == nil {
		return "", errors.ErrUnavailable.New("JWT signing is not configured.")
	}
	now := time.Now()
	claims := Claims{
		Issuer: s.cfg.Issuer, Audience: jwt.ClaimStrings{s.cfg.Audience}, Subject: subject, ID: id,
		IssuedAt: jwt.NewNumericDate(now), ExpiresAt: jwt.NewNumericDate(now.Add(time.Duration(s.cfg.ExpirySeconds) * time.Second))}
	token, err := jwt.NewWithClaims(jwt.SigningMethodEdDSA, claims).SignedString(s.private)
	if err != nil {
		return "", errors.ErrInternal.New("JWT signing failed.")
	}
	return token, nil
}

// Verify restricts algorithm, issuer, and audience, requires valid expiry and issuance times, and supports old public keys during rotation.
// Invalid credentials return ErrUnauthenticated without a parser error that could expose raw claims.
func (s *JWT) Verify(raw string) (*Claims, error) {
	if !validToken(raw) {
		return nil, errors.ErrUnauthenticated
	}
	for _, key := range s.keys {
		claims := new(Claims)
		token, err := jwt.ParseWithClaims(raw, claims, func(*jwt.Token) (any, error) { return key, nil },
			jwt.WithValidMethods([]string{"EdDSA"}), jwt.WithExpirationRequired(), jwt.WithIssuedAt(), jwt.WithIssuer(s.cfg.Issuer), jwt.WithAudience(s.cfg.Audience))
		if err == nil && token.Valid && claims.Subject != "" && claims.IssuedAt != nil && claims.ExpiresAt.After(claims.IssuedAt.Time) {
			return claims, nil
		}
	}
	return nil, errors.ErrUnauthenticated
}

// NeedsRenewal reports whether a verified session has entered its renewal window; renewal requires the domain to confirm identity validity.
func (s *JWT) NeedsRenewal(claims *Claims) bool {
	if claims == nil || claims.ExpiresAt == nil {
		return false
	}
	remaining := time.Until(claims.ExpiresAt.Time)
	return remaining > 0 && remaining < time.Duration(s.cfg.RenewBeforeSeconds)*time.Second
}

// CookieName returns the configured Cookie name.
func (s *JWT) CookieName() string { return s.cfg.CookieName }

// SetCookie writes a host-only, HttpOnly, SameSite=Lax Cookie and must run before the response is committed.
func (s *JWT) SetCookie(c *gin.Context, token string) error {
	if c.Writer.Written() {
		return errors.ErrInternal.New("Cannot set a session cookie after the response is committed.")
	}
	if !validToken(token) {
		return errors.ErrInvalidArgument.New("Invalid session cookie value.")
	}
	http.SetCookie(c.Writer, &http.Cookie{Name: s.cfg.CookieName, Value: token, Path: "/", MaxAge: s.cfg.ExpirySeconds, Secure: s.cfg.Secure, HttpOnly: true, SameSite: http.SameSiteLaxMode})
	return nil
}

// ClearCookie deletes the browser Cookie; it does not revoke issued JWTs on the server.
func (s *JWT) ClearCookie(c *gin.Context) error {
	if c.Writer.Written() {
		return errors.ErrInternal.New("Cannot clear a session cookie after the response is committed.")
	}
	http.SetCookie(c.Writer, &http.Cookie{Name: s.cfg.CookieName, Path: "/", MaxAge: -1, Secure: s.cfg.Secure, HttpOnly: true, SameSite: http.SameSiteLaxMode})
	return nil
}

// decodePEM decodes the single PEM block in Base64 and rejects trailing data.
func decodePEM(raw string) (*pem.Block, error) {
	data, err := base64.StdEncoding.DecodeString(raw)
	if err != nil {
		return nil, errors.ErrInvalidArgument.New("Invalid Base64 JWT key.")
	}
	block, rest := pem.Decode(data)
	if block == nil || len(rest) != 0 {
		return nil, errors.ErrInvalidArgument.New("Invalid JWT PEM key.")
	}
	return block, nil
}

// parsePublicKey parses a PKIX-encoded Ed25519 public key.
func parsePublicKey(raw string) (ed25519.PublicKey, error) {
	block, err := decodePEM(raw)
	if err != nil {
		return nil, err
	}
	key, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return nil, errors.ErrInvalidArgument.New("Invalid JWT public key.")
	}
	public, ok := key.(ed25519.PublicKey)
	if !ok {
		return nil, errors.ErrInvalidArgument.New("JWT public key must use Ed25519.")
	}
	return public, nil
}
