package http

import (
	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/base/auth"
	basehttp "github.com/vibeidle/morning/internal/base/http"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// requireAccounts checks that the administrator service is configured before entering the handler.
func (s *Service) requireAccounts(c *gin.Context) {
	if s.accounts == nil || s.keys == nil || s.jwt == nil {
		basehttp.Fail(c, errors.ErrUnavailable.New("Administrator service is not configured."))
		return
	}
	c.Header("Cache-Control", "no-store")
	c.Next()
}

// handleLogin creates a session with the verified key principal.
// Its origin check prevents cross-site replacement of a browser session while allowing CLI requests without an Origin header.
//
//	@Summary		Log in with a key
//	@Description	Exchange an administrator or API key for an HttpOnly session Cookie with that principal's current permissions. Browser requests must be same-origin. Requests with any field other than key return 400 without setting a Cookie.
//	@ID				login
//	@Tags			Authentication
//	@Produce		json
//	@Accept			json
//	@Param			body	body		LoginReq	true	"Request body"
//	@Success		200		{object}	SuccessResp[PrincipalResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid request body, including unknown fields"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Access denied"
//	@Failure		409		{object}	basehttp.Response	"Resource or state conflict"
//	@Failure		default	{object}	basehttp.Response	"Service error"
//	@Header			200		{string}	Cache-Control		"no-store"
//	@Router			/api/v1/login [post]
func (s *Service) handleLogin(c *gin.Context) {
	if err := s.auth.CheckOrigin(c.Request); err != nil {
		basehttp.Fail(c, err)
		return
	}
	var req LoginReq
	if !readJSON(c, &req) {
		return
	}
	token, principal, err := s.accounts.Login(c.Request.Context(), req.Key)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	if err := s.jwt.SetCookie(c, token); err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, principalResp(principal))
}

// handleLogout logs out.
//
//	@Summary		Log out
//	@Description	Clear the current browser Cookie without revoking other sessions; Cookie writes must be same-origin.
//	@ID				logout
//	@Tags			Authentication
//	@Produce		json
//	@Success		200		{object}	basehttp.Response
//	@Failure		400		{object}	basehttp.Response	"Invalid input"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Access denied"
//	@Failure		404		{object}	basehttp.Response	"Resource not found"
//	@Failure		409		{object}	basehttp.Response	"Resource or state conflict"
//	@Failure		default	{object}	basehttp.Response	"Service error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Header			200	{string}	Cache-Control	"no-store"
//	@Router			/api/v1/logout [post]
func (s *Service) handleLogout(c *gin.Context) {
	if err := s.jwt.ClearCookie(c); err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, nil)
}

// renewSession renews only key-login Cookie authentication; explicit Bearer authentication neither reads nor renews the Cookie,
// and the socket's local administrator has no Cookie.
func (s *Service) renewSession(c *gin.Context) {
	session, ok := auth.CookieSession(c.Request.Context())
	if !ok || !session.NeedsRenewal || s.accounts == nil || s.jwt == nil {
		c.Next()
		return
	}
	token, err := s.accounts.RenewSession(session)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	if token != "" {
		if err := s.jwt.SetCookie(c, token); err != nil {
			basehttp.Fail(c, err)
			return
		}
	}
	c.Next()
}

// currentPrincipal reads only the identity already verified by transport or credentials.
func (s *Service) currentPrincipal(c *gin.Context) (*auth.Principal, bool) {
	p := auth.FromContext(c.Request.Context())
	if p == nil {
		basehttp.Fail(c, errors.ErrUnauthenticated)
		return nil, false
	}
	return p, true
}

// requireAdmin requires explicit administration for every administrative operation.
func (s *Service) requireAdmin(c *gin.Context) {
	p := auth.FromContext(c.Request.Context())
	if !p.IsAdmin() {
		basehttp.Fail(c, model.ErrAuthAdminRequired.Wrap(errors.ErrPermissionDenied, ""))
		return
	}
	c.Next()
}

// requireWorkspaceRead requires administrator authority or an API key with WorkspaceRead; instance links are denied.
func (s *Service) requireWorkspaceRead(c *gin.Context) {
	p := auth.FromContext(c.Request.Context())
	if !p.CanReadWorkspace() {
		basehttp.Fail(c, errors.ErrPermissionDenied)
		return
	}
	c.Next()
}

// handleMe returns the authenticated principal.
//
//	@Summary		Get current principal
//	@Description	Return the verified principal kind and non-secret API key ID, without credentials.
//	@ID				getMe
//	@Tags			Authentication
//	@Produce		json
//	@Success		200	{object}	SuccessResp[PrincipalResp]
//	@Failure		401	{object}	basehttp.Response	"Invalid credentials"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/me [get]
func (s *Service) handleMe(c *gin.Context) {
	if p, ok := s.currentPrincipal(c); ok {
		basehttp.Success(c, principalResp(p))
	}
}

func principalResp(p *auth.Principal) PrincipalResp {
	return PrincipalResp{Kind: p.Kind, APIKeyID: p.APIKeyID, AllChannels: p.AllChannels, ChannelPermissions: p.ChannelPermissions, AllChannelsReadOnly: p.AllChannelsReadOnly, ChannelAccess: p.ChannelAccess, MorningAccess: p.MorningAccess, WorkspaceRead: p.WorkspaceRead, Admin: p.IsAdmin()}
}
