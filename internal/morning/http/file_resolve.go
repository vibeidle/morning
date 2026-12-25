package http

import (
	"context"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"

	basehttp "github.com/vibeidle/morning/internal/base/http"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// Rate limiting by address for public POST /files: replenish resolveRate tokens per second, with at most resolveBurst consecutive requests.
// At most 100 references per request; combine references for the same Channel into one tunnel call.
const (
	resolveRate       = 5
	resolveBurst      = 20
	fileDiscoveryWait = 2 * time.Second
)

// handleResolveFiles resolves current read URLs for media references in a batch.
// Without an existing caller it attributes discovery and known-owner lookups to an internal call.
//
//	@Summary		Resolve file read URLs
//	@Description	Public access, with the same authorization boundary as GET /files: an unpredictable FileID is itself the access capability. Accept 1 to 100 items per request, rate limited by client address; results preserve request length and order, each being `{ref,url,expiresAt}` or `{ref,error}`.
//	@Description
//	@Description	- `media://<fileID>`: remote storage returns a signed URL (with expiresAt) or a direct public_domain URL; local returns `/files/<...>`; an incomplete item with a source URL returns that URL, an incomplete item without one returns `pending`, and an unregistered item returns `not_found`.
//	@Description	Unknown IDs try the owning Channel, online local Channels, then linked instances within one deadline; a failed lookup is offline, confirmed absence is not_found with a 30-second negative cache. Known owners resolve together; unavailable owners return offline unless a local copy exists.
//	@Description	Stable public http(s) URLs are recorded and returned unchanged; other references are invalid. With local=true, only the local socket downloads local content and returns localPath, verifying size, hash and extension; files held by another instance return a read URL without caching; TCP ignores local and never returns a path or writes cache content.
//	@Description
//	@Description	URLs beginning with `/` are expanded to absolute URLs only when MORNING_PUBLIC_URL is configured and the request does not arrive over the local Unix socket, never inferred from the request Host; callers resolve relative paths against the morning address they use. Obtain URLs only immediately before use; never persist them as references.
//	@ID				resolveFiles
//	@Tags			General
//	@Accept			json
//	@Produce		json
//	@Param			body	body		FileResolveReq	true	"Request body"
//	@Success		200		{object}	SuccessResp[FileResolveResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid input or more than 100 items"
//	@Failure		429		{object}	basehttp.Response	"Too many requests"
//	@Failure		default	{object}	basehttp.Response	"Storage or database failure"
//	@Router			/files [post]
func (s *Service) handleResolveFiles(c *gin.Context) {
	if !s.resolveLimit.Allow(c.ClientIP()) {
		basehttp.Fail(c, errors.ErrResourceExhausted.New("Too many file resolution requests."))
		return
	}
	var req FileResolveReq
	if !readJSON(c, &req) {
		return
	}
	ctx := c.Request.Context()
	if model.ToolCallerFrom(ctx).Kind == "" {
		ctx = model.WithToolCaller(ctx, "internal", "http.resolveFiles")
	}
	if req.OwnerHint != "" {
		if err := base.ChannelID(req.OwnerHint).Validate(); err != nil {
			basehttp.Fail(c, err)
			return
		}
	}
	local := false
	authenticated := false
	if s.auth != nil {
		p, err := s.auth.Revalidate(c.Request)
		if err == nil && p != nil {
			authenticated = true
			local = p.Kind == auth.LocalAdmin
		}
	}
	if !authenticated {
		ctx = model.WithFileDiscoveryAdmission(ctx, s.anonymousDiscoveryAdmission())
	}
	relativeURL := ctx.Value(channelSocketKey{}) == true
	addresses, err := s.files.ResolveWithOptions(ctx, req.Refs, model.ResolveOptions{
		Local:       req.Local && local,
		RelativeURL: relativeURL,
		OwnerHint:   base.ChannelID(req.OwnerHint),
	})
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, fileResolveResp(addresses))
}

// fileLookupAdmission returns an admission gate for anonymous remote/broadcast discovery fan-out.
// Authenticated callers (including local Unix socket requests) and lookups served by local records
// bypass this gate completely.
func (s *Service) fileLookupAdmission(c *gin.Context) model.FileDiscoveryAdmission {
	request := c.Request
	return func(ctx context.Context) (func(), error) {
		if s.auth != nil {
			if p, err := s.auth.Revalidate(request); err == nil && p != nil {
				return func() {}, nil
			}
		}
		return s.anonymousDiscoveryAdmission()(ctx)
	}
}

func (s *Service) anonymousDiscoveryAdmission() model.FileDiscoveryAdmission {
	s.fileLookupOnce.Do(func() { s.fileLookupSlots = make(chan struct{}, 8) })
	wait := s.fileLookupWait
	if wait <= 0 {
		wait = fileDiscoveryWait
	}
	return func(ctx context.Context) (func(), error) {
		select {
		case s.fileLookupSlots <- struct{}{}:
			return func() { <-s.fileLookupSlots }, nil
		default:
		}
		timer := time.NewTimer(wait)
		defer timer.Stop()
		select {
		case s.fileLookupSlots <- struct{}{}:
			return func() { <-s.fileLookupSlots }, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-timer.C:
			return nil, errors.ErrUnavailable.New("File discovery is busy.")
		}
	}
}
