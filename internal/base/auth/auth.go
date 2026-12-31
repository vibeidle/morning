// Package auth provides APIKey and Cookie authentication boundaries without owning account or credential storage.
package auth

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"

	baseconf "github.com/vibeidle/morning/internal/base/conf"
	basehttp "github.com/vibeidle/morning/internal/base/http"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/xlog"
)

// Session carries non-secret renewal metadata for a verified browser Cookie session.
type Session struct {
	Subject      string
	ID           string
	NeedsRenewal bool
}

// Principal carries verified identity and current credential grants, without raw credentials.
// Domain operations still validate resource permissions within the actual resource scope.
type Principal struct {
	Subject  string `json:"subject"`
	Kind     string `json:"kind"`
	APIKeyID string `json:"apiKeyID,omitempty"`
	Admin    bool   `json:"admin"`
	// ChannelPermissions are refreshed by the credential verifier, never taken from session claims.
	ChannelPermissions []base.ChannelPermission `json:"-"`
	// AllChannels grants access to current and future Channels for API keys.
	AllChannels bool `json:"-"`
	// AllChannelsReadOnly limits an all-Channels grant to read-only tools.
	AllChannelsReadOnly bool `json:"-"`
	// ChannelAccess permits HTTP Channel registration independently of business access.
	ChannelAccess bool `json:"-"`
	// MorningAccess permits sharing local Channels into this instance over a link.
	MorningAccess bool `json:"-"`
	// LibraryRead grants read-only access to the shared instance Library independently of Channel permissions.
	LibraryRead bool `json:"-"`
	// Session is populated by a Cookie verifier for sliding renewal and stripped from context principals.
	Session *Session `json:"-"`
}

// APIKeyGrant holds the verified live scope of an API key.
type APIKeyGrant struct {
	ID                  string
	Admin               bool
	AllChannels         bool
	AllChannelsReadOnly bool
	ChannelAccess       bool
	MorningAccess       bool
	LibraryRead         bool
	ChannelPermissions  []base.ChannelPermission
}

// NewAPIKeyPrincipal builds an API-key principal with cloned Channel permissions.
func NewAPIKeyPrincipal(grant APIKeyGrant) *Principal {
	return &Principal{
		Subject:             grant.ID,
		Kind:                APIKey,
		APIKeyID:            grant.ID,
		Admin:               grant.Admin,
		ChannelPermissions:  slices.Clone(grant.ChannelPermissions),
		AllChannels:         grant.AllChannels,
		AllChannelsReadOnly: grant.AllChannelsReadOnly,
		ChannelAccess:       grant.ChannelAccess,
		MorningAccess:       grant.MorningAccess,
		LibraryRead:         grant.LibraryRead,
	}
}

// ParseBearer extracts one RFC 6750 Bearer token from Authorization header values.
// It accepts one or more ASCII space separators after the case-insensitive Bearer scheme and rejects missing,
// duplicate, empty, whitespace-padded, or oversized tokens; when allowBare is true, a non-Bearer value is returned unchanged.
func ParseBearer(headers []string, allowBare bool) (string, bool) {
	if len(headers) != 1 {
		return "", false
	}
	raw := headers[0]
	if len(raw) >= 7 && strings.EqualFold(raw[:7], "Bearer ") {
		token := strings.TrimLeft(raw[7:], " ")
		if token == "" || len(token) > 8192 || strings.TrimSpace(token) != token {
			return "", false
		}
		return token, true
	}
	if !allowBare || raw == "" || len(raw) > 8192 {
		return "", false
	}
	return raw, true
}

const (
	LocalAdmin = "local_admin"
	APIKey     = "apikey"
	// InstanceLink identifies the remote instance on a reverse, explicitly selected share.
	InstanceLink = "instance_link"
)

// IsAdmin requires explicit administration, never inferred from Channel grants.
func (p *Principal) IsAdmin() bool {
	return p != nil && (p.Kind == LocalAdmin || p.Kind == APIKey && p.APIKeyID != "" && p.Admin)
}

// LocalContext marks requests received by the Unix socket listener. Network headers never set this marker.
func LocalContext(ctx context.Context) context.Context {
	return context.WithValue(ctx, localKey{}, true)
}

type localKey struct{}

// VerifyFunc verifies credentials and queries the currently valid identity; it must handle domain rules such as revocation and disabling.
// Invalid credentials return ErrUnauthenticated; storage or upstream failures retain their actual error semantics.
type VerifyFunc func(context.Context, string) (*Principal, error)

// Verifiers injects API Key and Cookie session verification separately; a missing verifier never grants access.
type Verifiers struct {
	Bearer VerifyFunc
	Cookie VerifyFunc
}

// Service stores immutable authentication dependencies and can be shared by multiple Gin route groups.
type Service struct {
	cfg       baseconf.AuthConfig
	verifiers Verifiers
	origin    *http.CrossOriginProtection
}

// New checks the Cookie name and configures the public origin without reading the environment or creating credentials.
func New(cfg baseconf.AuthConfig, publicURL string, verifiers Verifiers) (*Service, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	origin := http.NewCrossOriginProtection()
	if publicURL != "" {
		if err := origin.AddTrustedOrigin(strings.TrimRight(publicURL, "/")); err != nil {
			return nil, errors.ErrInvalidArgument.Wrap(err, "Invalid public origin for Cookie authentication.")
		}
	}
	return &Service{cfg: cfg, verifiers: verifiers, origin: origin}, nil
}

type principalKey struct{}

type sessionKey struct{}

// CookieName returns the Cookie name used by this authentication boundary for adapters such as protocol documentation.
func (s *Service) CookieName() string { return s.cfg.CookieName }

// CheckOrigin enforces the configured same-origin policy, including trusted public origins.
// Explicit Sec-Fetch-Site metadata also protects safe methods that CrossOriginProtection exempts.
func (s *Service) CheckOrigin(r *http.Request) error {
	if sites, present := r.Header["Sec-Fetch-Site"]; present && (len(sites) != 1 || (sites[0] != "same-origin" && sites[0] != "none")) {
		return errors.ErrPermissionDenied.New("Cookie authentication requires a same-origin request.")
	}
	origin := s.origin
	if origin == nil {
		origin = http.NewCrossOriginProtection()
	}
	if origin.Check(r) != nil {
		return errors.ErrPermissionDenied.New("Cookie authentication requires a same-origin request.")
	}
	return nil
}

// CookieSession returns the verified browser Cookie session attached by authentication middleware.
func CookieSession(ctx context.Context) (Session, bool) {
	s, ok := ctx.Value(sessionKey{}).(Session)
	return s, ok
}

// FromContext reads the principal injected by authentication middleware, returning nil if absent.
func FromContext(ctx context.Context) *Principal {
	p, _ := ctx.Value(principalKey{}).(*Principal)
	if p == nil {
		return nil
	}
	copy := *p
	copy.ChannelPermissions = slices.Clone(p.ChannelPermissions)
	copy.Session = nil
	return &copy
}

// WithPrincipal injects an already-verified identity at a trusted internal boundary.
// Public entry points must verify credentials before calling it.
func WithPrincipal(ctx context.Context, principal *Principal) context.Context {
	copy := *principal
	copy.ChannelPermissions = slices.Clone(principal.ChannelPermissions)
	copy.Session = nil
	return context.WithValue(ctx, principalKey{}, &copy)
}

// Middleware prioritizes explicit Authorization; invalid or expired Bearer credentials do not fall back to Cookie.
// Cookie authentication rejects cross-origin browser requests; successful authentication injects the principal into the request context.
func (s *Service) Middleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		principal, session, err := s.authenticate(c.Request)
		if err != nil {
			report := errors.Describe(err)
			if report.Kind == errors.Unauthenticated {
				c.Header("WWW-Authenticate", `Bearer realm="morning"`)
			}
			if report.Kind != errors.Unauthenticated && report.Kind != errors.PermissionDenied {
				if report.Kind == errors.Canceled {
					xlog.WithError(zerolog.Ctx(c.Request.Context()).Debug(), err).Msg("authentication canceled by client")
				} else {
					xlog.WithError(zerolog.Ctx(c.Request.Context()).Error(), err).Msg("authentication failed")
				}
			}
			basehttp.Fail(c, err)
			return
		}
		ctx := context.WithValue(c.Request.Context(), principalKey{}, principal)
		if session != nil {
			ctx = context.WithValue(ctx, sessionKey{}, *session)
		}
		c.Request = c.Request.WithContext(ctx)
		c.Next()
	}
}

// Revalidate checks credential revocation before output on long-lived connections without storing raw credentials in Principal.
func (s *Service) Revalidate(r *http.Request) (*Principal, error) {
	principal, _, err := s.authenticate(r)
	return principal, err
}

// VerifyBearer verifies a raw Bearer token using the configured Bearer verifier,
// ignoring Unix socket local-admin markers and browser Cookies.
func (s *Service) VerifyBearer(ctx context.Context, token string) (*Principal, error) {
	if s.verifiers.Bearer == nil {
		return nil, errors.ErrUnavailable.New("The credential verifier is not configured.")
	}
	p, err := s.verifiers.Bearer(ctx, token)
	if err != nil {
		return nil, err
	}
	if p == nil || p.Subject == "" {
		return nil, errors.ErrUnauthenticated
	}
	copy := *p
	copy.ChannelPermissions = slices.Clone(p.ChannelPermissions)
	copy.Session = nil
	return &copy, nil
}

// authenticate selects an explicit Bearer or login Cookie and checks the origin of Cookie-authenticated requests.
func (s *Service) authenticate(r *http.Request) (*Principal, *Session, error) {
	if local, _ := r.Context().Value(localKey{}).(bool); local {
		return &Principal{Subject: LocalAdmin, Kind: LocalAdmin}, nil, nil
	}
	var token string
	var verify VerifyFunc
	fromCookie := false
	if headers, present := r.Header["Authorization"]; present {
		var ok bool
		token, ok = ParseBearer(headers, true)
		if !ok {
			return nil, nil, errors.ErrUnauthenticated
		}
		verify = s.verifiers.Bearer
	} else {
		cookies := r.CookiesNamed(s.cfg.CookieName)
		if len(cookies) != 1 || !validToken(cookies[0].Value) {
			return nil, nil, errors.ErrUnauthenticated
		}
		token, verify, fromCookie = cookies[0].Value, s.verifiers.Cookie, true
		if err := s.CheckOrigin(r); err != nil {
			return nil, nil, err
		}
	}
	if verify == nil {
		return nil, nil, errors.ErrUnavailable.New("The credential verifier is not configured.")
	}
	p, err := verify(r.Context(), token)
	if err != nil {
		return nil, nil, err
	}
	if p == nil || p.Subject == "" {
		return nil, nil, errors.ErrUnauthenticated
	}
	copy := *p
	copy.ChannelPermissions = slices.Clone(p.ChannelPermissions)
	copy.Session = nil
	var session *Session
	if fromCookie && p.Session != nil {
		value := *p.Session
		session = &value
	}
	return &copy, session, nil
}

// validToken checks the token character set for session Cookies; custom APIKeys are exempt.
func validToken(token string) bool {
	if len(token) == 0 || len(token) > 8192 {
		return false
	}
	for _, c := range token {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("-._~+/=", c)) {
			return false
		}
	}
	return true
}

// CanReadChannel applies current Channel grants.
func (p *Principal) CanReadChannel(id string) bool {
	if p.IsAdmin() {
		return true
	}
	if p == nil || (p.Kind != APIKey || p.APIKeyID == "") && (p.Kind != InstanceLink || p.Subject == "") {
		return false
	}
	return p.Kind == APIKey && p.AllChannels || slices.ContainsFunc(p.ChannelPermissions, func(grant base.ChannelPermission) bool { return grant.ChannelID == id })
}

// CanWriteChannel requires a read-write grant.
func (p *Principal) CanWriteChannel(id string) bool {
	if p.IsAdmin() {
		return true
	}
	if p == nil || (p.Kind != APIKey || p.APIKeyID == "") && (p.Kind != InstanceLink || p.Subject == "") {
		return false
	}
	if p.Kind == APIKey && p.AllChannels {
		return !p.AllChannelsReadOnly
	}
	return slices.ContainsFunc(p.ChannelPermissions, func(grant base.ChannelPermission) bool { return grant.ChannelID == id && !grant.ReadOnly })
}

// CanCallTool applies the Channel declaration to per-Channel grants.
func (p *Principal) CanCallTool(id string, readOnly bool) bool {
	if readOnly {
		return p.CanReadChannel(id)
	}
	return p.CanWriteChannel(id)
}

// CanReadLibrary reports whether the principal may read the shared instance Library.
// Instance links are always denied.
func (p *Principal) CanReadLibrary() bool {
	if p.IsAdmin() {
		return true
	}
	return p != nil && p.Kind == APIKey && p.APIKeyID != "" && p.LibraryRead
}

// CanViewAllPlugins reports whether the principal is eligible to open all-visible
// plugin views and receive their events (administrators, or API keys with libraryRead or
// any Channel read grant; instance links are always denied).
func (p *Principal) CanViewAllPlugins() bool {
	if p.IsAdmin() {
		return true
	}
	if p == nil || p.Kind != APIKey || p.APIKeyID == "" {
		return false
	}
	return p.LibraryRead || p.AllChannels || len(p.ChannelPermissions) > 0
}

// ViewerKey returns the canonical per-viewer partition key for private plugin KV state and
// real-time event isolation: "admin" for all administrators, the API key ID for non-admin
// API keys, and "" for principals without a viewer identity.
func ViewerKey(p *Principal) string {
	if p == nil {
		return ""
	}
	if p.IsAdmin() {
		return "admin"
	}
	if p.Kind == APIKey && p.APIKeyID != "" {
		return p.APIKeyID
	}
	return ""
}
