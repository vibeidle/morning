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

type channelDeleterWithOptions interface {
	DeleteChannelWithOptions(context.Context, base.ChannelID, model.DeleteRemoteChannelOptions) error
}

type channelRemoteDeleterWithOptions interface {
	DeleteRemoteChannelWithOptions(context.Context, base.ChannelID, model.DeleteRemoteChannelOptions) error
}

type channelDeletePreviewer interface {
	ChannelDeletePreview(context.Context, base.ChannelID) (model.ChannelDeletePreview, error)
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

// handleChannelDeletePreview returns deterministic impact and removable data counts before deleting an offline Channel.
//
//	@Summary		Get Channel delete preview
//	@Description	Administrator only. Returns deterministic online/remote/local-agent status, directory and identity counts, local backup footprint, and affected automations, webhooks, and pending outbox items before deleting a Channel.
//	@ID				getChannelDeletePreview
//	@Tags			Channel
//	@Produce		json
//	@Param			channelID	path		string	true	"Channel ID"
//	@Success		200			{object}	SuccessResp[ChannelDeletePreviewResp]
//	@Failure		400			{object}	basehttp.Response	"Invalid Channel ID"
//	@Failure		401			{object}	basehttp.Response	"Missing or invalid credentials"
//	@Failure		403			{object}	basehttp.Response	"Administrator permission required"
//	@Failure		404			{object}	basehttp.Response	"Channel not found"
//	@Failure		default		{object}	basehttp.Response
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/channels/{channelID}/delete-preview [get]
func (s *Service) handleChannelDeletePreview(c *gin.Context) {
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
	previewer, ok := s.channels.(channelDeletePreviewer)
	if !ok {
		basehttp.Fail(c, errors.ErrUnavailable.New("Channel delete preview is unavailable."))
		return
	}
	preview, err := previewer.ChannelDeletePreview(c.Request.Context(), chID)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	if preview.Remote && s.links != nil {
		if ch, chErr := s.channels.GetChannel(c.Request.Context(), string(chID)); chErr == nil {
			entry := s.links.ChannelMetadataViews(c.Request.Context(), []model.Channel{ch})[chID]
			if entry.Source != nil {
				preview.DetachedReason = entry.Source.DetachedReason
			}
		}
	}
	mapAffected := func(src []model.AffectedItem) []AffectedItemResp {
		if len(src) == 0 {
			return nil
		}
		out := make([]AffectedItemResp, 0, len(src))
		for _, item := range src {
			out = append(out, AffectedItemResp{ID: item.ID, Name: item.Name, Summary: item.Summary})
		}
		return out
	}
	resp := ChannelDeletePreviewResp{
		Online:               preview.Online,
		Remote:               preview.Remote,
		LocalAgent:           preview.LocalAgent,
		LocalAgentEnabled:    preview.LocalAgentEnabled,
		DetachedReason:       preview.DetachedReason,
		HasActiveRemoteOffer: preview.HasActiveRemoteOffer,
		HasBackup:            preview.HasBackup,
		BackupBytes:          preview.BackupBytes,
		ContactsCount:        preview.ContactsCount,
		GroupsCount:          preview.GroupsCount,
		IdentitiesCount:      preview.IdentitiesCount,
		Impact: ChannelImpactCountsResp{
			Automations:      preview.Impact.Automations,
			Webhooks:         preview.Impact.Webhooks,
			PendingOutbox:    preview.Impact.PendingOutbox,
			AutomationIDs:    preview.Impact.AutomationIDs,
			WebhookIDs:       preview.Impact.WebhookIDs,
			PendingOutboxIDs: preview.Impact.PendingOutboxIDs,
		},
		AffectedAutomations: mapAffected(preview.AffectedAutomations),
		AffectedWebhooks:    mapAffected(preview.AffectedWebhooks),
		AffectedOutbox:      mapAffected(preview.AffectedOutbox),
	}
	basehttp.Success(c, resp)
}

// handleDeleteRemoteChannel removes an offline local or remote Channel (including disabled and undecided remote channels).
//
//	@Summary		Delete an offline Channel
//	@Description	Administrator only. Deletes an offline local or remote Channel; online Channels return 409 Conflict. For enabled managed local Agent Channels, atomically disables the Agent and stops its supervisor before deleting. By default clears L1 directory cache, freezes L2 identity snapshots, writes a tombstone, and retains L2 archived entities and local message backup; pass deleteEntities=true to deep-purge L2 entities/labels/relations and deleteBackup=true to remove local message backup files. When requireDetached=true for a remote Channel, returns 409 Conflict unless detached.
//	@ID				deleteRemoteChannel
//	@Tags			Channel
//	@Param			channelID		path		string	true	"Channel ID"
//	@Param			requireDetached	query		boolean	false	"When true, require a remote Channel to be detached before deletion (returns 409 if recovered)"
//	@Param			deleteEntities	query		boolean	false	"When true, also permanently delete L2 identities, labels, person links, and relations for this Channel"
//	@Param			deleteBackup	query		boolean	false	"When true (local Channels only), also delete the local message backup directory on disk"
//	@Success		200				{object}	basehttp.Response
//	@Failure		400				{object}	basehttp.Response	"Invalid Channel ID"
//	@Failure		404				{object}	basehttp.Response	"Channel not found"
//	@Failure		409				{object}	basehttp.Response	"Channel is online, local Agent supervisor cannot be stopped, or remote Channel is no longer detached"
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
	deleteEntitiesPtr, ok := queryBool(c, "deleteEntities")
	if !ok {
		return
	}
	deleteBackupPtr, ok := queryBool(c, "deleteBackup")
	if !ok {
		return
	}
	opts := model.DeleteRemoteChannelOptions{
		RequireDetached: requireDetachedPtr != nil && *requireDetachedPtr,
		DeleteEntities:  deleteEntitiesPtr != nil && *deleteEntitiesPtr,
		DeleteBackup:    deleteBackupPtr != nil && *deleteBackupPtr,
	}
	var err error
	if deleter, hasUnified := s.channels.(channelDeleterWithOptions); hasUnified {
		err = deleter.DeleteChannelWithOptions(c.Request.Context(), chID, opts)
	} else if withOpts, hasOpts := s.channels.(channelRemoteDeleterWithOptions); hasOpts {
		err = withOpts.DeleteRemoteChannelWithOptions(c.Request.Context(), chID, opts)
	} else if opts.RequireDetached || opts.DeleteEntities || opts.DeleteBackup {
		err = errors.ErrUnavailable.New("Channel deletion options are unavailable.")
	} else {
		err = s.channels.DeleteRemoteChannel(c.Request.Context(), chID)
	}
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, nil)
}
