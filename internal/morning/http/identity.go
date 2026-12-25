package http

import (
	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/base/auth"
	basehttp "github.com/vibeidle/morning/internal/base/http"
	"github.com/vibeidle/morning/pkg/errors"
)

// MorningResp describes this instance's persistent identity.
type MorningResp struct {
	// ID is the globally unique mo_ TypeID.
	ID string `json:"id" binding:"required"`
	// Alias is the optional local instance reference.
	Alias string `json:"alias" binding:"required"`
	// Name is the administrator-set name, initially the hostname.
	Name string `json:"name" binding:"required"`
}

// RenameMorningReq changes the local name, not its identity.
type RenameMorningReq struct {
	// Name is nonempty, at most 1024 bytes, and cannot contain /; null is forbidden.
	Name string `json:"name" binding:"required"`
}

// ResolveQuery contains a Channel reference.
type ResolveQuery struct {
	// Ref is [morning/]channel; segments match ID, alias, then name.
	Ref string `form:"ref" binding:"required"`
}

// ResolveResp contains the persistent IDs to use in HTTP paths and records.
type ResolveResp struct {
	// MorningID identifies the owning instance.
	MorningID string `json:"morningID" binding:"required"`
	// ChannelID identifies the visible Channel.
	ChannelID string `json:"channelID" binding:"required"`
}

// handleMorning reads the instance identity.
//
//	@Summary		Get local instance identity
//	@Description	Administrator only; the ID persists across restarts and the initial name is the hostname.
//	@ID				getMorning
//	@Tags			System
//	@Produce		json
//	@Success		200		{object}	SuccessResp[MorningResp]
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administration required"
//	@Failure		default	{object}	basehttp.Response	"Storage failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/morning [get]
func (s *Service) handleMorning(c *gin.Context) {
	row, err := s.channels.Morning(c.Request.Context())
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, MorningResp{ID: string(row.ID), Name: row.Name, Alias: row.Alias})
}

// handleRenameMorning updates the instance name.
//
//	@Summary		Update local instance name
//	@Description	Administrator only; name cannot contain / and the stable ID is unchanged.
//	@ID				renameMorning
//	@Tags			System
//	@Accept			json
//	@Produce		json
//	@Param			body	body		RenameMorningReq	true	"New instance name; null is forbidden"
//	@Success		200		{object}	SuccessResp[MorningResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid name"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administration required"
//	@Failure		default	{object}	basehttp.Response	"Storage failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/morning [put]
func (s *Service) handleRenameMorning(c *gin.Context) {
	var req RenameMorningReq
	if !readConfigJSON(c, &req) {
		return
	}
	row, err := s.channels.RenameMorning(c.Request.Context(), req.Name)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, MorningResp{ID: string(row.ID), Name: row.Name, Alias: row.Alias})
}

// handleResolve resolves visible Channel references.
//
//	@Summary		Get resolved Channel IDs
//	@Description	Match [morning/]channel by ID, then alias, then name. Return only Channels on which the caller holds a tool; unknown or invisible references return 404. If several visible Channels match, the 409 response lists their Channel IDs. For an ambiguous instance name, only administrators receive candidate instance IDs. HTTP resource paths still require IDs.
//	@ID				resolveChannel
//	@Tags			Channel
//	@Param			ref	query	string	true	"Channel reference: [morning/]channel"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[ResolveResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid reference"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		404		{object}	basehttp.Response	"No visible match"
//	@Failure		409		{object}	basehttp.Response	"Multiple visible Channels: lists their Channel IDs. Ambiguous instance name: omits instance IDs for non-administrators."
//	@Failure		default	{object}	basehttp.Response	"Storage failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/resolve [get]
func (s *Service) handleResolve(c *gin.Context) {
	var req ResolveQuery
	if err := c.ShouldBindQuery(&req); err != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("A reference is required."))
		return
	}
	row, err := s.channels.ResolveChannel(c.Request.Context(), req.Ref, auth.FromContext(c.Request.Context()))
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, ResolveResp{MorningID: string(row.MorningID), ChannelID: string(row.ID)})
}
