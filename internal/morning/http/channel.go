package http

import (
	"context"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/channelrpc"
	basehttp "github.com/vibeidle/morning/internal/base/http"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/tunnel"
	"github.com/vibeidle/morning/pkg/xlog"
)

// handleRegisterChannel reports Channel information.
//
//	@Summary		Register a Channel
//	@Description	Local socket registration is credential-free. HTTP requires an administrator key or an API key with channelAccess permission. The reserved morning type is rejected; morning chat is not a Channel. Return identity and heartbeat intervals without credentials. Existing identities require the same key, administration or the local socket; an administrator or socket becomes the new accessor. The same accessor cannot preempt a healthy connection.
//	@ID				registerChannel
//	@Tags			Channel access
//	@Accept			json
//	@Param			body	body	ChannelRegisterReq	true	"Operation request; at most 1 MiB; reject unknown fields and extra JSON values"
//	@Produce		json
//	@Failure		400		{object}	basehttp.Response	"Input or capabilities violate the contract"
//	@Failure		401		{object}	basehttp.Response	"Missing or invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Principal lacks resource permission"
//	@Failure		404		{object}	basehttp.Response	"Resource not found"
//	@Failure		409		{object}	basehttp.Response	"Binding or sync baseline conflict"
//	@Failure		503		{object}	basehttp.Response	"Source offline, timeout, or service unavailable"
//	@Failure		default	{object}	basehttp.Response	"Business or storage failure; do not blindly retry writes"
//	@Produce		json
//	@Success		200	{object}	SuccessResp[RegistrationResp]
//	@Router			/api/channel [post]
//
//	@Param			Authorization	header	string	true	"Bearer administrator key or API key with channelAccess permission; omitted on the local socket"
func (s *Service) handleRegisterChannel(c *gin.Context) {
	var request ChannelRegisterReq
	if !readJSON(c, &request) {
		return
	}
	value, err := request.Value()
	if err != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument.Wrap(err, "Invalid Channel registration."))
		return
	}
	registration, err := s.channels.Register(c.Request.Context(), singleAuthorization(c), c.Request.Context().Value(channelSocketKey{}) == true, value)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.JSON(c, http.StatusOK, RegistrationResp{ChannelID: registration.ChannelID, HeartbeatIntervalSeconds: registration.HeartbeatIntervalSeconds, HeartbeatTimeoutSeconds: registration.HeartbeatTimeoutSeconds})
}

// handleTunnel establishes a reverse Channel tunnel connection.
//
//	@Summary		Establish a reverse Channel connection
//	@Description	Require HTTP/1.1, Connection: Upgrade, and Upgrade: websocket. Negotiate Sec-WebSocket-Protocol at 101: absent or morning.yamux.v1 uses reverse yamux HTTP (GET /tools, POST /call, GET/HEAD /files/*); morning.jsonrpc.v1 uses JSON-RPC 2.0 WebSocket text frames (initialize, tools/list, tools/call, morning/file.read) while keeping registration, heartbeat, events and tasks on HTTP. Authorize and exclude active account conflicts first; after 101, obtain declarations and optional channel.info before enabling downstream access. Connection identity follows registration information; failed or disconnected operations are not resent.
//	@ID				connectChannel
//	@Tags			Channel access
//	@Param			Connection	header	string	true	"Upgrade"
//	@Param			Upgrade		header	string	true	"websocket"
//	@Produce		json
//	@Failure		400		{object}	basehttp.Response	"Input or capabilities violate the contract"
//	@Failure		401		{object}	basehttp.Response	"Missing or invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Principal lacks resource permission"
//	@Failure		404		{object}	basehttp.Response	"Resource not found"
//	@Failure		409		{object}	basehttp.Response	"Binding or sync baseline conflict"
//	@Failure		503		{object}	basehttp.Response	"Source offline, timeout, or service unavailable"
//	@Failure		default	{object}	basehttp.Response	"Business or storage failure; do not blindly retry writes"
//	@Success		101		"Protocol upgrade succeeded; this response has no JSON body"
//	@Router			/api/channel/tunnel [get]
//
//	@Security		BearerAuth
//	@Param			X-Channel-ID	header	string	true	"Registered Channel ID; the authenticated tunnel supplies identity without headers"
//	@Param			X-Finger		header	string	true	"Registered client fingerprint"
func (s *Service) handleTunnel(c *gin.Context) {
	resource, ok := s.channels.GetBoundInfo(c.Request.Context())
	if !ok {
		basehttp.Fail(c, errors.ErrUnauthenticated)
		return
	}
	subprotocol, err := negotiateTunnelSubprotocol(c.Request.Header.Values("Sec-WebSocket-Protocol"))
	if err != nil {
		basehttp.Fail(c, err)
		return
	}

	switch subprotocol {
	case channelrpc.Subprotocol:
		err = s.channels.ConnectRPC(c.Request.Context(), resource.ID, resource.Finger, func() (*channelrpc.Peer, error) {
			stream, err := channelrpc.AcceptWebSocket(c.Writer, c.Request)
			if err != nil {
				return nil, err
			}
			return channelrpc.NewPeer(stream, channelrpc.PeerOptions{}), nil
		})
	case tunnel.SubprotocolYamux:
		err = s.channels.Connect(c.Request.Context(), resource.ID, resource.Finger, func() (*tunnel.Session, error) {
			return tunnel.UpgradeSubprotocol(c.Writer, c.Request, tunnel.SubprotocolYamux)
		})
	default:
		err = s.channels.Connect(c.Request.Context(), resource.ID, resource.Finger, func() (*tunnel.Session, error) {
			return tunnel.Upgrade(c.Writer, c.Request)
		})
	}
	if err != nil {
		if c.Writer.Written() {
			xlog.WithError(zerolog.Ctx(c.Request.Context()).Error(), err).Msg("channel connection failed")
			return
		}
		basehttp.Fail(c, err)
	}
}

func negotiateTunnelSubprotocol(headers []string) (string, error) {
	var offered []string
	for _, header := range headers {
		for part := range strings.SplitSeq(header, ",") {
			if token := strings.TrimSpace(part); token != "" {
				offered = append(offered, token)
			}
		}
	}
	if len(offered) == 0 {
		return "", nil
	}
	for _, token := range offered {
		if token == tunnel.SubprotocolYamux || token == channelrpc.Subprotocol {
			return token, nil
		}
	}
	return "", errors.ErrInvalidArgument.New("Unsupported WebSocket subprotocol.")
}

type channelDetachedService interface {
	GetRawChannel(context.Context, string) (model.Channel, error)
	ListChannelsIncludingIDs(context.Context, model.Page, map[base.ChannelID]bool) ([]model.Channel, error)
}

type linkDetachedChannelService interface {
	DetachedRemoteChannelIDs(context.Context) (map[base.ChannelID]bool, error)
}

// handleChannels lists visible Channels.
//
//	@Summary		List Channels
//	@Description	Require administration or at least one held tool per Channel; sort by ascending ch_ ID, default 100 and maximum 500 items. Channel online state comes from its current connection. Going offline does not delete identity information.
//
//	@Description	Sort stably by ascending ID; without a cursor, read the first page. before=END reads the last page without changing the order; continue with the pagination cursors and has_more flags on either side.
//
//	@ID				listChannels
//	@Tags			Channel
//
//	@Param			after			query	string	false	"Read the page after this opaque cursor; mutually exclusive with before"							maxlength(8192)
//	@Param			before			query	string	false	"Read the page before this opaque cursor; mutually exclusive with after; END locates the last page"	maxlength(8192)
//	@Param			limit			query	int		false	"Maximum number of items to return"																	default(100)	minimum(1)	maximum(500)
//	@Param			includeDetached	query	boolean	false	"Administrator only; when true, also include detached disabled or undecided remote Channels"
//
//	@Produce		json
//	@Failure		400		{object}	basehttp.Response	"Input or capabilities violate the contract"
//	@Failure		401		{object}	basehttp.Response	"Missing or invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Principal lacks resource permission"
//	@Failure		404		{object}	basehttp.Response	"Resource not found"
//	@Failure		409		{object}	basehttp.Response	"Binding or sync baseline conflict"
//	@Failure		503		{object}	basehttp.Response	"Source offline, timeout, or service unavailable"
//	@Failure		default	{object}	basehttp.Response	"Business or storage failure; do not blindly retry writes"
//	@Produce		json
//	@Success		200	{object}	SuccessResp[ChannelsResp]
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/channels [get]
func (s *Service) handleChannels(c *gin.Context) {
	page, ok := listPage(c)
	if !ok {
		return
	}
	includeDetachedPtr, ok := queryBool(c, "includeDetached")
	if !ok {
		return
	}
	p := auth.FromContext(c.Request.Context())
	includeDetached := includeDetachedPtr != nil && *includeDetachedPtr && p != nil && p.IsAdmin() && model.ViewScopeFromContext(c.Request.Context()) == nil
	var detachedIDs map[base.ChannelID]bool
	if includeDetached && s.links != nil {
		if lister, hasDetached := s.links.(linkDetachedChannelService); hasDetached {
			var dErr error
			detachedIDs, dErr = lister.DetachedRemoteChannelIDs(c.Request.Context())
			if dErr != nil {
				basehttp.Fail(c, dErr)
				return
			}
		}
	}
	values, pagination, err := readList(c, page, func(page model.Page) ([]model.Channel, error) {
		if len(detachedIDs) > 0 {
			if withDetached, hasDetached := s.channels.(channelDetachedService); hasDetached {
				return withDetached.ListChannelsIncludingIDs(c.Request.Context(), page, detachedIDs)
			}
		}
		return s.channels.ListChannels(c.Request.Context(), page)
	}, func(v model.Channel) string { return string(v.ID) })
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	response := ChannelsResp{Pagination: pagination, Items: []ChannelResp{}}
	var metaViews map[base.ChannelID]model.ChannelMetadataEntry
	if s.links != nil && len(values) > 0 {
		metaViews = s.links.ChannelMetadataViews(c.Request.Context(), values)
	}
	var dirStates map[base.ChannelID]model.ChannelDirectoryState
	if syncSvc, ok := s.channels.(channelDirectorySyncService); ok && len(values) > 0 {
		dirStates, _ = syncSvc.BatchDirectoryStates(c.Request.Context(), values)
	}
	for _, value := range values {
		item := NewChannelResp(value, s.channels.IsOnline(value.ID))
		meta, hasMeta := metaViews[value.ID]
		if hasMeta && meta.HasOwnerInfo {
			item.MorningName, item.Remote = meta.OwnerName, !meta.OwnerLocal
		} else {
			owner, err := s.channels.ChannelMorning(c.Request.Context(), value.MorningID)
			if err != nil {
				basehttp.Fail(c, err)
				return
			}
			item.MorningName, item.Remote = owner.Name, !owner.Local
		}
		item.ProcessState, item.ProcessError = s.channels.LocalStatus(value.ID)
		item.Disabled = s.localAgents != nil && s.localAgents.IsChannelDisabled(value.ID)
		if hasMeta {
			applyChannelMeta(&item, meta.Source, meta.EffectivePermission, meta.OwnershipState, meta.Enablement)
			if !meta.OwnerLocal && meta.Source != nil {
				item.Online = meta.Source.ConnectionState == "connected"
			}
		}
		if st, ok := dirStates[value.ID]; ok {
			ds := directoryStateResp(st)
			item.DirectoryState = &ds
		}
		response.Items = append(response.Items, item)
	}
	basehttp.JSON(c, http.StatusOK, response)
}

// handleChannel gets Channel information.
//
//	@Summary		Get a Channel
//	@Description	Require administration or at least one held tool and return current persisted information, execution connection online state, messageBackupEnabled, and the read-only messageBackup progress summary. Native source permissions may still reject operations.
//	@ID				getChannel
//	@Tags			Channel
//	@Param			channelID	path	string	true	"morning Channel resource ID"
//	@Produce		json
//	@Failure		400		{object}	basehttp.Response	"Input or capabilities violate the contract"
//	@Failure		401		{object}	basehttp.Response	"Missing or invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Principal lacks resource permission"
//	@Failure		404		{object}	basehttp.Response	"Resource not found"
//	@Failure		409		{object}	basehttp.Response	"Binding or sync baseline conflict"
//	@Failure		503		{object}	basehttp.Response	"Source offline, timeout, or service unavailable"
//	@Failure		default	{object}	basehttp.Response	"Business or storage failure; do not blindly retry writes"
//	@Produce		json
//	@Success		200	{object}	SuccessResp[ChannelResp]
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/channels/{channelID} [get]
func (s *Service) channelOrDetachedForAdmin(c *gin.Context) (model.Channel, bool, bool) {
	var uri ChannelURI
	if c.ShouldBindUri(&uri) != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument)
		return model.Channel{}, false, false
	}
	p := auth.FromContext(c.Request.Context())
	vs := model.ViewScopeFromContext(c.Request.Context())
	if p != nil && p.IsAdmin() && vs == nil {
		value, err := s.channels.GetChannel(c.Request.Context(), uri.ChannelID)
		if err == nil {
			return value, false, true
		}
		if errors.Is(err, errors.ErrNotFound) && s.links != nil {
			if withDetached, hasDetached := s.channels.(channelDetachedService); hasDetached {
				if rawCh, rawErr := withDetached.GetRawChannel(c.Request.Context(), uri.ChannelID); rawErr == nil {
					entry := s.links.ChannelMetadataViews(c.Request.Context(), []model.Channel{rawCh})[rawCh.ID]
					if !entry.OwnerLocal && entry.Source != nil && entry.Source.DetachedReason != "" {
						return rawCh, true, true
					}
				}
			}
		}
		basehttp.Fail(c, err)
		return model.Channel{}, false, false
	}
	value, ok := s.toolResource(c, "")
	return value, false, ok
}

func (s *Service) handleChannel(c *gin.Context) {
	value, detachedUnenabled, ok := s.channelOrDetachedForAdmin(c)
	if ok {
		s.writeChannelResponse(c, value, false, detachedUnenabled)
	}
}

// handleLinkChannel serves GET /api/v1/channels/:channelID over the instance link tunnel,
// strictly stripping owner-local alias and comment so L2 private metadata never crosses the link.
func (s *Service) handleLinkChannel(c *gin.Context) {
	value, ok := s.toolResource(c, "")
	if !ok {
		return
	}
	s.writeChannelResponse(c, value, true, false)
}

func (s *Service) writeChannel(c *gin.Context, value model.Channel) {
	s.writeChannelResponse(c, value, false, false)
}

func applyChannelMeta(resp *ChannelResp, src *model.ChannelSourceInfo, perm, ownState, enablement string) {
	if src != nil {
		resp.Source = &ChannelSourceResp{
			OwnerMorningID:   string(src.OwnerMorningID),
			OwnerMorningName: src.OwnerMorningName,
			ViaMorningID:     string(src.ViaMorningID),
			ViaMorningName:   src.ViaMorningName,
			Hops:             src.Hops,
			ConnectionState:  src.ConnectionState,
			HistoryReadable:  src.HistoryReadable,
			DetachedReason:   src.DetachedReason,
		}
		resp.HistoryReadable = src.HistoryReadable
	}
	resp.EffectivePermission = perm
	resp.OwnershipState = ownState
	resp.Enablement = enablement
}

func (s *Service) enrichChannelMeta(ctx context.Context, value model.Channel, resp *ChannelResp) {
	if s.links == nil {
		return
	}
	entry := s.links.ChannelMetadataViews(ctx, []model.Channel{value})[value.ID]
	if entry.Source != nil || entry.EffectivePermission != "" || entry.OwnershipState != "" || entry.Enablement != "" {
		applyChannelMeta(resp, entry.Source, entry.EffectivePermission, entry.OwnershipState, entry.Enablement)
		return
	}
	src, perm, ownState := s.links.ChannelMetadataView(ctx, value)
	applyChannelMeta(resp, src, perm, ownState, "")
}

func (s *Service) writeChannelResponse(c *gin.Context, value model.Channel, stripPrivate, detachedUnenabled bool) {
	progress, err := s.channels.MessageBackupProgress(c.Request.Context(), value.ID)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	result := NewChannelResp(value, !detachedUnenabled && s.channels.IsOnline(value.ID))
	owner, err := s.channels.ChannelMorning(c.Request.Context(), value.MorningID)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	result.MorningName, result.Remote = owner.Name, !owner.Local
	result.ProcessState, result.ProcessError = s.channels.LocalStatus(value.ID)
	result.Disabled = s.localAgents != nil && s.localAgents.IsChannelDisabled(value.ID)
	result.MessageBackup = messageBackupResp(progress)
	if !detachedUnenabled {
		_, _, result.ToolsError, err = s.channels.Tools(c.Request.Context(), value.ID)
		if err != nil {
			basehttp.Fail(c, err)
			return
		}
		manifest, err := s.channels.UIManifest(c.Request.Context(), value.ID, true)
		if err != nil {
			basehttp.Fail(c, err)
			return
		}
		result.UIManifest = channelUIManifestResp(manifest)
	}
	s.enrichChannelMeta(c.Request.Context(), value, &result)
	if !stripPrivate {
		if syncSvc, ok := s.channels.(channelDirectorySyncService); ok {
			if st, dErr := syncSvc.DirectoryState(c.Request.Context(), value.ID); dErr == nil {
				ds := directoryStateResp(st)
				result.DirectoryState = &ds
			}
		}
	}
	if stripPrivate {
		result.Alias = ""
		result.Comment = ""
		result.Enablement = ""
	}

	basehttp.Success(c, result)
}

// handleChannelAccess lists remote devices and API keys that can access a Channel.
//
//	@Summary		List Channel access entries
//	@Description	Administrator only. List remote devices and API keys that currently grant read or write access to this Channel.
//	@ID				getChannelAccess
//	@Tags			Channel
//	@Param			channelID	path	string	true	"morning Channel ID"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[ChannelAccessResp]
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administration required"
//	@Failure		404		{object}	basehttp.Response	"Channel not found"
//	@Failure		default	{object}	basehttp.Response	"Service or storage failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/channels/{channelID}/access [get]
func (s *Service) handleChannelAccess(c *gin.Context) {
	row, ok := s.resource(c)
	if !ok {
		return
	}
	if s.links == nil {
		basehttp.Fail(c, errors.ErrUnavailable)
		return
	}
	entries, err := s.links.ChannelAccess(c.Request.Context(), row.ID)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	items := make([]ChannelAccessEntryResp, 0, len(entries))
	for _, e := range entries {
		items = append(items, ChannelAccessEntryResp{
			Kind:        e.Kind,
			ID:          e.ID,
			Name:        e.Name,
			Permission:  e.Permission,
			Via:         e.Via,
			KeyID:       e.KeyID,
			KeyName:     e.KeyName,
			AllChannels: e.AllChannels,
			Admin:       e.Admin,
		})
	}
	basehttp.Success(c, ChannelAccessResp{Items: items})
}

// handleUpdateChannel updates administrator-owned Channel configuration.
//
//	@Summary		Update Channel configuration
//	@Description	Administrator only; update explicit name, alias, comment and messageBackupEnabled fields and reject null. Names are unique and cannot contain /; aliases are optional, unique when nonempty, and cannot be valid mo_ or ch_ IDs. Source reports never overwrite these fields. Conflicts return 409. messageBackupEnabled defaults to off; enabling it asynchronously backs up messages, sessions, and media from newest to oldest, and copies contacts and groups to HOME/backup/<channelID>/db/backup.db. Disabling stops backup and retains existing data.
//	@ID				updateChannel
//	@Tags			Channel
//	@Accept			json
//	@Produce		json
//	@Param			channelID	path		string				true	"morning Channel ID"
//	@Param			body		body		UpdateChannelReq	true	"Fields to update"
//	@Success		200			{object}	SuccessResp[ChannelResp]
//	@Failure		400			{object}	basehttp.Response	"Invalid configuration or built-in Channel"
//	@Failure		401			{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403			{object}	basehttp.Response	"Principal lacks permission"
//	@Failure		404			{object}	basehttp.Response	"Channel not found"
//	@Failure		409			{object}	basehttp.Response	"Name or alias already in use"
//	@Failure		default		{object}	basehttp.Response	"Storage or service failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/channels/{channelID} [put]
func (s *Service) handleUpdateChannel(c *gin.Context) {
	row, ok := s.resource(c)
	if !ok {
		return
	}
	var req UpdateChannelReq
	if !readConfigJSON(c, &req) {
		return
	}
	if req.Name == nil && req.Alias == nil && req.Comment == nil && req.MessageBackupEnabled == nil {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("No channel fields to update"))
		return
	}
	row, err := s.channels.UpdateChannel(c.Request.Context(), row.ID, model.ChannelChanges{Name: req.Name, Alias: req.Alias, Comment: req.Comment, MessageBackupEnabled: req.MessageBackupEnabled})
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	s.writeChannel(c, row)
}

// handleReassignChannelID allocates a fresh longer short Channel ID for a local Channel while keeping historical references on the old ID.
//
//	@Summary		Reassign a local Channel ID
//	@Description	Administrator only. Allocate a new, longer short Channel ID for an existing local Channel to resolve cross-device or local ID collisions without modifying historical references on the old ID. Disconnects any active adapter binding so it re-registers under the new ID.
//	@ID				reassignChannelID
//	@Tags			Channel
//	@Produce		json
//	@Param			channelID	path		string	true	"Existing local morning Channel ID"
//	@Success		200			{object}	SuccessResp[ChannelResp]
//	@Failure		400			{object}	basehttp.Response	"Invalid Channel ID"
//	@Failure		401			{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403			{object}	basehttp.Response	"Administration required or remote Channel"
//	@Failure		404			{object}	basehttp.Response	"Channel not found"
//	@Failure		default		{object}	basehttp.Response	"Storage or service failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/channels/{channelID}/reassign-id [post]
func (s *Service) handleReassignChannelID(c *gin.Context) {
	row, ok := s.resource(c)
	if !ok {
		return
	}
	reassigned, err := s.channels.ReassignChannelID(c.Request.Context(), row.ID)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	s.writeChannel(c, reassigned)
}

// handleDeleteMessageBackup stops backup and removes the entire local copy directory.
//
//	@Summary		Delete message backup
//	@Description	Administrator only. Disable backup, wait for background work and file reads to finish, close the SQLite handle, and delete HOME/backup/<channelID>. Do not delete source messages or global Files; a missing directory also succeeds, and cleanup failure leaves backup disabled.
//	@ID				deleteMessageBackup
//	@Tags			Channel
//	@Produce		json
//	@Param			channelID	path		string	true	"morning Channel ID"
//	@Success		200			{object}	basehttp.Response
//	@Failure		400			{object}	basehttp.Response	"Not applicable to built-in Channels"
//	@Failure		401			{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403			{object}	basehttp.Response	"Principal lacks permission"
//	@Failure		404			{object}	basehttp.Response	"Channel not found"
//	@Failure		default		{object}	basehttp.Response	"Stop or directory cleanup failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/channels/{channelID}/messagebackup [delete]
func (s *Service) handleDeleteMessageBackup(c *gin.Context) {
	row, ok := s.resource(c)
	if !ok {
		return
	}
	if err := s.channels.DeleteMessageBackup(c.Request.Context(), row.ID); err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, nil)
}
