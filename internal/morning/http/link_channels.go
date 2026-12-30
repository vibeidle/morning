package http

import (
	"context"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/base/auth"
	basehttp "github.com/vibeidle/morning/internal/base/http"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

type channelRemoteDeleterWithOptions interface {
	DeleteRemoteChannelWithOptions(context.Context, base.ChannelID, model.DeleteRemoteChannelOptions) error
}

// LinkHandler mounts Channel operations and FileID capabilities, under the identity verified by the link owner.
func (s *Service) LinkHandler() http.Handler {
	engine := newEngine(s.logs, nil)
	engine.Use(func(c *gin.Context) {
		p := auth.FromContext(c.Request.Context())
		if p == nil {
			basehttp.Fail(c, errors.ErrPermissionDenied)
			return
		}
		c.Request = c.Request.WithContext(model.WithToolVia(c.Request.Context(), "link"))
		c.Next()
	}, toolCaller)
	s.initLinkFiles(engine)
	engine.GET("/api/v1/channeltools", func(c *gin.Context) {
		_, err := s.channels.GetChannel(c.Request.Context(), c.Query("channelID"))
		if err != nil {
			basehttp.Fail(c, err)
			return
		}
		s.handleChannelTools(c)
	})
	resources := engine.Group("/api/v1/channels/:channelID", func(c *gin.Context) {
		_, err := s.channels.GetChannel(c.Request.Context(), c.Param("channelID"))
		if err != nil {
			basehttp.Fail(c, err)
			return
		}
		c.Next()
	})
	resources.GET("/tools", s.handleChannelToolSpecs)
	resources.GET("/tools/:name", s.handleChannelToolSpec)
	resources.POST("/call", s.handleCallTool)
	resources.GET("/directory-export", s.handleLinkDirectoryExport)
	resources.Use(s.requestTimeout)
	resources.GET("", s.handleLinkChannel)
	s.initContactGroupRouter(resources)
	resources.GET("/sessions", s.handleSessions)
	resources.GET("/sessions/search", s.handleSearchSessions)
	resources.GET("/sessions/:sessionID", s.handleSourceSession)
	resources.GET("/sessions/:sessionID/messages", s.handleMessages)
	resources.GET("/messages/search", s.handleChannelMessageSearch)
	resources.GET("/sessions/:sessionID/messages/:messageID", s.handleMessage)
	resources.GET("/sessions/:sessionID/messages/:messageID/submessages", s.handleSubmessages)
	resources.GET("/sessions/:sessionID/subsessions/:subID", s.handleSubsession)
	engine.NoRoute(func(c *gin.Context) { basehttp.Fail(c, errors.ErrNotFound) })
	return engine
}

// handleDeleteRemoteChannel removes a retained offline remote identity (including disabled and undecided channels).
//
//	@Summary		Delete an offline remote Channel
//	@Description	Administrator only. Local and online remote Channels cannot be deleted. Supports disabled and undecided remote Channels. When requireDetached=true, returns 409 Conflict unless the Channel is currently detached (no live route and no active direct-peer offer).
//	@ID				deleteRemoteChannel
//	@Tags			Channel
//	@Param			channelID		path		string	true	"Remote Channel ID"
//	@Param			requireDetached	query		boolean	false	"When true, require the Channel to be detached before deletion (returns 409 if recovered)"
//	@Success		200				{object}	basehttp.Response
//	@Failure		400				{object}	basehttp.Response	"Invalid Channel ID or local Channel cannot be deleted"
//	@Failure		404				{object}	basehttp.Response	"Channel not found"
//	@Failure		409				{object}	basehttp.Response	"Channel is online or no longer detached"
//	@Failure		default			{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/channels/{channelID} [delete]
func (s *Service) handleDeleteRemoteChannel(c *gin.Context) {
	var uri ChannelURI
	if c.ShouldBindUri(&uri) != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("Channel ID is required."))
		return
	}
	chID := base.ChannelID(uri.ChannelID)
	if err := chID.Validate(); err != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("Invalid Channel ID."))
		return
	}
	requireDetachedPtr, ok := queryBool(c, "requireDetached")
	if !ok {
		return
	}
	opts := model.DeleteRemoteChannelOptions{
		RequireDetached: requireDetachedPtr != nil && *requireDetachedPtr,
	}
	var err error
	if withOpts, hasOpts := s.channels.(channelRemoteDeleterWithOptions); hasOpts {
		err = withOpts.DeleteRemoteChannelWithOptions(c.Request.Context(), chID, opts)
	} else if opts.RequireDetached {
		err = errors.ErrUnavailable.New("Detached channel verification is unavailable.")
	} else {
		err = s.channels.DeleteRemoteChannel(c.Request.Context(), chID)
	}
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, nil)
}
