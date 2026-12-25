// Package admin manages console sessions for API keys and execution principals, including the trusted local socket's.
package admin

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"strings"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// Store reads persisted API keys for live session verification and console link logging.
type Store interface {
	APIKey(context.Context, base.APIKeyID) (*model.APIKey, error)
}

// Keys owns credential initialization and live Bearer verification.
type Keys interface {
	Initialize(context.Context, string) (base.APIKeyID, bool, error)
	Verify(context.Context, string) (*model.APIKey, error)
}

// Tokens signs, verifies, and evaluates renewal windows for browser session JWTs.
type Tokens interface {
	SignWithID(subject, id string) (string, error)
	Verify(raw string) (*auth.Claims, error)
	NeedsRenewal(claims *auth.Claims) bool
}

// Service validates sessions against current API keys, never permissions embedded in tokens.
type Service struct {
	store            Store
	jwt              Tokens
	keys             Keys
	bootstrapID      base.APIKeyID
	bootstrapCreated bool
	publicURL        string
	currentURL       func() string
}

// New prepares the initial API key before accepting requests.
func New(ctx context.Context, store Store, jwt Tokens, keys Keys, override, publicURL string) (*Service, error) {
	id, created, err := keys.Initialize(ctx, override)
	if err != nil {
		return nil, err
	}
	return &Service{store: store, jwt: jwt, keys: keys, bootstrapID: id, bootstrapCreated: created, publicURL: strings.TrimRight(publicURL, "/")}, nil
}
func fingerprint(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

// LogLink emits the console origin, including the bootstrap key only when first created.
func (s *Service) LogLink(ctx context.Context) error {
	if s.bootstrapID == "" {
		return nil
	}
	key, err := s.store.APIKey(ctx, s.bootstrapID)
	if errors.Is(err, errors.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if !key.IsActive() || !key.Admin {
		return nil
	}
	origin := s.publicURL
	if s.currentURL != nil {
		origin = s.currentURL()
	}
	if origin == "" {
		zerolog.Ctx(ctx).Info().Msg("Administrator console HTTP gateway is disabled")
		return nil
	}
	if s.bootstrapCreated {
		zerolog.Ctx(ctx).Info().Str("url", origin+"/?k="+url.QueryEscape(key.Key)).Msg("Administrator console")
		return nil
	}
	zerolog.Ctx(ctx).Info().Str("url", origin).Msg("Administrator console")
	return nil
}

// VerifyKey uses the same live API-key verifier for every network credential.
func (s *Service) VerifyKey(ctx context.Context, raw string) (*auth.Principal, error) {
	key, err := s.keys.Verify(ctx, raw)
	if err != nil {
		return nil, err
	}
	return keyPrincipal(key)
}

// ChannelAccess checks the live Bearer key for Channel registration and every connection request.
func (s *Service) ChannelAccess(ctx context.Context, authorization string) (*auth.Principal, error) {
	token, ok := auth.ParseBearer([]string{authorization}, false)
	if !ok {
		return nil, errors.ErrUnauthenticated
	}
	p, err := s.VerifyKey(ctx, token)
	if err != nil {
		return nil, err
	}
	if p.IsAdmin() || p.Kind == auth.APIKey && p.APIKeyID != "" && p.ChannelAccess {
		return p, nil
	}
	return nil, errors.ErrPermissionDenied
}

// Login binds the session to the current key value and returns the verified principal.
func (s *Service) Login(ctx context.Context, raw string) (string, *auth.Principal, error) {
	p, err := s.VerifyKey(ctx, raw)
	if err != nil {
		return "", nil, err
	}
	token, err := s.jwt.SignWithID(p.Subject, fingerprint(raw))
	if err != nil {
		return "", nil, err
	}
	return token, p, nil
}

// VerifyCookie rechecks live key permissions and generation on every request. Only key login
// issues session cookies; the local administrator is the Unix socket's, never a cookie's.
func (s *Service) VerifyCookie(ctx context.Context, raw string) (*auth.Principal, error) {
	c, err := s.jwt.Verify(raw)
	if err != nil {
		return nil, model.ErrAuthSessionExpired.Wrap(err, "")
	}
	id := base.APIKeyID(c.Subject)
	if id.Validate() != nil {
		return nil, model.ErrAuthSessionExpired.Wrap(errors.ErrUnauthenticated, "")
	}
	key, err := s.store.APIKey(ctx, id)
	if errors.Is(err, errors.ErrNotFound) {
		return nil, model.ErrAuthSessionExpired.Wrap(errors.ErrUnauthenticated, "")
	}
	if err != nil {
		return nil, err
	}
	if !key.IsActive() || c.ID != fingerprint(key.Key) {
		return nil, model.ErrAuthSessionExpired.Wrap(errors.ErrUnauthenticated, "")
	}
	p, err := keyPrincipal(key)
	if err != nil {
		return nil, err
	}
	p.Session = &auth.Session{Subject: c.Subject, ID: c.ID, NeedsRenewal: s.jwt.NeedsRenewal(c)}
	return p, nil
}

// RenewSession reissues an already-verified Cookie session that entered its renewal window.
func (s *Service) RenewSession(session auth.Session) (string, error) {
	if !session.NeedsRenewal || session.Subject == "" || session.Subject == auth.LocalAdmin {
		return "", nil
	}
	return s.jwt.SignWithID(session.Subject, session.ID)
}

// Get revalidates an execution principal; API keys remain revocable during long-running work.
func (s *Service) Get(ctx context.Context, subject string) (*auth.Principal, error) {
	return SubjectLookup(s.store.APIKey).Get(ctx, subject)
}

type SubjectLookup func(context.Context, base.APIKeyID) (*model.APIKey, error)

func (lookup SubjectLookup) Get(ctx context.Context, subject string) (*auth.Principal, error) {
	if subject == auth.LocalAdmin {
		return &auth.Principal{Subject: subject, Kind: subject}, nil
	}
	id := base.APIKeyID(subject)
	if err := id.Validate(); err != nil {
		return nil, model.ErrAuthSessionExpired.Wrap(errors.ErrUnauthenticated, "")
	}
	key, err := lookup(ctx, id)
	if errors.Is(err, errors.ErrNotFound) {
		return nil, model.ErrAuthSessionExpired.Wrap(errors.ErrUnauthenticated, "")
	}
	if err != nil {
		return nil, err
	}
	if !key.IsActive() {
		return nil, model.ErrAuthSessionExpired.Wrap(errors.ErrUnauthenticated, "")
	}
	return keyPrincipal(key)
}

func keyPrincipal(key *model.APIKey) (*auth.Principal, error) {
	grants, err := key.ChannelPermissions.Decode[[]base.ChannelPermission]()
	if err != nil {
		return nil, err
	}
	return auth.NewAPIKeyPrincipal(auth.APIKeyGrant{
		ID:                  string(key.ID),
		Admin:               key.Admin,
		AllChannels:         key.AllChannels,
		AllChannelsReadOnly: key.AllChannelsReadOnly,
		ChannelAccess:       key.ChannelAccess,
		MorningAccess:       key.MorningAccess,
		WorkspaceRead:       key.WorkspaceRead,
		ChannelPermissions:  grants,
	}), nil
}

// SetPublicURL injects the current console origin before requests start.
func (s *Service) SetPublicURL(current func() string) { s.currentURL = current }
