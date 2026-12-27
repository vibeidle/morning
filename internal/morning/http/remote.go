package http

import (
	"cmp"
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/base/auth"
	basehttp "github.com/vibeidle/morning/internal/base/http"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/tunnel"
)

// LinkService owns instance links separately from Channel connections.
type LinkService interface {
	IdentityHeader(context.Context) (string, error)
	IdentityHeaderForKey(context.Context, string) (string, error)
	Accept(context.Context, string, string, func() (*tunnel.Session, error)) error
	Add(context.Context, string, string, *string) (model.InstanceLink, error)
	UpdateKey(context.Context, string, string, string, *string) (model.InstanceLink, error)
	List(context.Context) ([]model.InstanceLink, error)
	GetRemote(context.Context, string) (model.InstanceLink, error)
	SetAlias(context.Context, string, string) (model.InstanceLink, error)
	SetShares(context.Context, string, []base.ChannelPermission) (model.InstanceLink, error)
	UpdateShares(context.Context, string, model.RemoteShareUpdate) (model.InstanceLink, error)
	SetAllowShares(context.Context, string, bool) (model.InstanceLink, error)
	Disconnect(context.Context, string, string) (model.InstanceLink, error)
	Connect(context.Context, string, string) (model.InstanceLink, error)
	ReplacePreview(context.Context, string, string, string) (model.RemoteIdentityCandidate, error)
	ReplaceIdentity(context.Context, string, string, string, *string, string, string) (model.InstanceLink, error)
	RemovalPreview(context.Context, string) (model.RemoteRemovalPreview, error)
	Remove(context.Context, string) error
	RemoveWithOptions(context.Context, string, model.RemoteRemovalOptions) error
	PeerChannels(context.Context, string) ([]model.RemoteChannelOfferView, error)
	PatchPeerChannels(context.Context, string, model.RemoteChannelsPatchRequest) ([]model.RemoteChannelOfferView, error)
	ListClaims(context.Context, string) ([]model.ChannelOwnershipClaimView, error)
	ResolveClaim(context.Context, string, string, int64) (model.ChannelOwnershipClaimView, error)
	ChannelMetadataView(context.Context, model.Channel) (*model.ChannelSourceInfo, string, string)
	ChannelMetadataViews(context.Context, []model.Channel) map[base.ChannelID]model.ChannelMetadataEntry
	ChannelAccess(context.Context, base.ChannelID) ([]model.ChannelAccessEntry, error)
}

// PendingShareChannelResp describes one Channel an inbound peer attempted to share before morningAccess was allowed.
type PendingShareChannelResp struct {
	ChannelID   string `json:"channelID"`
	Name        string `json:"name"`
	DisplayName string `json:"displayName,omitempty"`
	Type        string `json:"type"`
	Permission  string `json:"permission" enums:"read_only,read_write"`
}

// PendingShareRequestResp summarizes an unapproved inbound share attempt awaiting decision.
type PendingShareRequestResp struct {
	Channels    []PendingShareChannelResp `json:"channels"`
	Count       int                       `json:"count"`
	RequestedAt time.Time                 `json:"requestedAt" format:"date-time"`
}

// MorningSummaryResp identifies a peer device in shared-key or multi-path references.
type MorningSummaryResp struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// RemoteResp contains safe instance identity and independent link states, never the outbound credential.
type RemoteResp struct {
	// ID is the stable instance ID.
	ID string `json:"id" binding:"required"`
	// Name is the owning instance's current name.
	Name string `json:"name" binding:"required"`
	// Alias is this instance's optional local reference.
	Alias string `json:"alias" binding:"required"`
	// Local identifies this instance's own row (always false in direct-link lists).
	Local bool `json:"local" binding:"required"`
	// URL is the outbound origin, absent when no outbound direction is configured.
	URL string `json:"url,omitempty"`
	// Enabled permits automatic outbound retry; authentication failures disable it.
	Enabled bool `json:"enabled" binding:"required"`
	// OutboundPaused is true when the user explicitly paused the outbound connection.
	OutboundPaused bool `json:"outboundPaused"`
	// InboundPaused is true when the user explicitly paused the inbound connection.
	InboundPaused bool `json:"inboundPaused"`
	// NewChannelPolicy controls how newly offered remote Channels are handled ("ask" or "enable").
	NewChannelPolicy string `json:"newChannelPolicy,omitempty"`
	// OutboundConnected is true only while the dialed connection is live.
	OutboundConnected bool `json:"outboundConnected" binding:"required"`
	// InboundConnected is true only while an accepted connection is live.
	InboundConnected bool `json:"inboundConnected" binding:"required"`
	// PeerAcceptsShares reports whether the remote peer's credential allows sharing local channels.
	PeerAcceptsShares *bool `json:"peerAcceptsShares,omitempty"`
	// Accessor is the nonsecret local API key ID used by the latest inbound connection.
	Accessor string `json:"accessor,omitempty"`
	// SharedChannelPermissions is the explicit outbound selection; empty shares nothing.
	SharedChannelPermissions []base.ChannelPermission `json:"sharedChannelPermissions" binding:"required"`
	// ReceivedChannelIDs contains the current share received on the inbound link.
	ReceivedChannelIDs []string `json:"receivedChannelIDs" binding:"required"`
	// ShareError explains refusal of the outbound share independently of connection state.
	ShareError string `json:"shareError,omitempty"`
	// LastError explains an outbound failure without raw network errors or secrets.
	LastError string `json:"lastError,omitempty"`
	// LastErrorCode is the structured error code corresponding to LastError (e.g. "link.identity_changed").
	LastErrorCode string `json:"lastErrorCode,omitempty"`
	// OfferedCount is the number of active channel offers from this peer.
	OfferedCount int `json:"offeredCount"`
	// EnabledCount is the number of enabled channels offered by this peer.
	EnabledCount int `json:"enabledCount"`
	// UnseenCount is the number of unseen active offers from this peer.
	UnseenCount int `json:"unseenCount"`
	// PendingClaimsCount is the number of pending ownership claims involving this peer.
	PendingClaimsCount int `json:"pendingClaimsCount"`
	// KeyMode classifies the local inbound API key ("none", "dedicated", "shared", "admin", "readonly").
	KeyMode string `json:"keyMode,omitempty"`
	// KeySharedDevices lists other direct devices sharing the same inbound API key.
	KeySharedDevices []MorningSummaryResp `json:"keySharedDevices,omitempty"`
	// SharedChannelStatuses maps outbound shared Channel IDs to the peer's latest ACK status ("accepted", "pending", "refused").
	SharedChannelStatuses map[string]string `json:"sharedChannelStatuses,omitempty"`
	// PendingShareRequest summarizes an inbound peer's share attempt awaiting morningAccess approval.
	PendingShareRequest *PendingShareRequestResp `json:"pendingShareRequest,omitempty"`
}

// RemotesResp lists known identities including the local instance for alias management.
type RemotesResp struct {
	// Items are ordered by full instance ID.
	Items []RemoteResp `json:"items" binding:"required"`
}

// AddRemoteReq creates an outbound link or updates a link's key.
type AddRemoteReq struct {
	// URL is an HTTP(S) origin without user information, path, query or fragment.
	URL string `json:"url" binding:"required"`
	// Key is issued by the accepting instance and is never included in a response.
	Key string `json:"key" binding:"required,max=100"`
	// Alias optionally replaces the local instance reference; empty clears it, omission preserves it.
	Alias *string `json:"alias,omitempty"`
	// UpdateKey smoothly replaces the API key on an existing (even live) outbound link when true.
	UpdateKey bool `json:"updateKey,omitempty"`
	// RemoteID optionally pins UpdateKey to a specific existing remote device so stale updates cannot recreate removed devices.
	RemoteID string `json:"remoteID,omitempty"`
}

// RemoteAliasReq replaces or clears an instance alias.
type RemoteAliasReq struct {
	// Alias is at most 1024 UTF-8 bytes, without /, and cannot be an instance or Channel ID; null is forbidden.
	Alias *string `json:"alias" binding:"required"`
}

func remoteResp(v model.InstanceLink) (RemoteResp, error) {
	row := v.Instance
	grants, err := row.SharedChannelPermissions.Decode[[]base.ChannelPermission]()
	if err != nil {
		return RemoteResp{}, err
	}
	var sharedDevs []MorningSummaryResp
	if len(v.KeySharedDevices) > 0 {
		sharedDevs = make([]MorningSummaryResp, 0, len(v.KeySharedDevices))
		for _, d := range v.KeySharedDevices {
			sharedDevs = append(sharedDevs, MorningSummaryResp{ID: string(d.ID), Name: d.Name})
		}
	}
	var pendingShare *PendingShareRequestResp
	if v.PendingShareRequest != nil {
		chs := make([]PendingShareChannelResp, 0, len(v.PendingShareRequest.Channels))
		for _, ch := range v.PendingShareRequest.Channels {
			chs = append(chs, PendingShareChannelResp{
				ChannelID:   string(ch.ChannelID),
				Name:        ch.Name,
				DisplayName: ch.DisplayName,
				Type:        ch.ChannelType,
				Permission:  ch.Permission,
			})
		}
		pendingShare = &PendingShareRequestResp{
			Channels:    chs,
			Count:       v.PendingShareRequest.Count,
			RequestedAt: v.PendingShareRequest.RequestedAt,
		}
	}
	return RemoteResp{
		ID:                       string(row.ID),
		Name:                     row.Name,
		Alias:                    row.Alias,
		Local:                    row.Local,
		URL:                      row.URL,
		Enabled:                  row.Enabled,
		OutboundPaused:           row.OutboundPaused,
		InboundPaused:            row.InboundPaused,
		NewChannelPolicy:         row.NewChannelPolicy,
		OutboundConnected:        v.OutboundConnected,
		InboundConnected:         v.InboundConnected,
		PeerAcceptsShares:        v.PeerAcceptsShares,
		Accessor:                 string(row.Accessor),
		LastError:                row.LastError,
		LastErrorCode:            row.LastErrorCode,
		SharedChannelPermissions: grants,
		ShareError:               v.ShareError,
		ReceivedChannelIDs:       v.ReceivedChannelIDs,
		OfferedCount:             v.OfferedCount,
		EnabledCount:             v.EnabledCount,
		UnseenCount:              v.UnseenCount,
		PendingClaimsCount:       v.PendingClaimsCount,
		KeyMode:                  v.KeyMode,
		KeySharedDevices:         sharedDevs,
		SharedChannelStatuses:    v.SharedChannelStatuses,
		PendingShareRequest:      pendingShare,
	}, nil
}

// SetLinks injects the link owner before serving requests.
func (s *Service) SetLinks(links LinkService) { s.links = links }

func (s *Service) requireLinks(c *gin.Context) {
	if s.links == nil {
		basehttp.Fail(c, errors.ErrUnavailable)
		return
	}
	c.Next()
}

type linkIdentityHeadersForKey interface {
	IdentityHeadersForKey(context.Context, string) (string, *bool, error)
}

type linkAcceptWithCapabilities interface {
	AcceptWithCapabilities(context.Context, string, string, string, func() (*tunnel.Session, error)) error
}

// handleLink accepts the standalone instance protocol.
//
//	@Summary		Get an instance link connection
//	@Description	Authenticate a currently valid Bearer API key. Any valid key may open an unoccupied inbound direction; each successful handshake records that key as the accessor. A live identity conflict names the occupied instance ID and may indicate a copied configuration, without changing the existing link or stored state. Exchange base64url JSON id/name/version/optional target in X-Morning-Link. Channel reads and tool calls follow current key or explicit share permissions at every hop. The accepting side uses the opening key's current principal, including its admin flag; the tunnel router allowlist limits available operations. Version, self-link and duplicate-direction conflicts return 409. Connection liveness uses yamux; current key validity is rechecked at most every 30 seconds.
//	@ID				connectInstance
//	@Tags			System
//	@Param			X-Morning-Link	header	string	true	"Base64url JSON handshake identity; maximum 8192 bytes"
//	@Param			Connection		header	string	true	"Upgrade"
//	@Param			Upgrade			header	string	true	"websocket"
//	@Produce		json
//	@Success		101		"WebSocket upgrade; no response body"
//	@Failure		400		{object}	basehttp.Response	"Invalid identity"
//	@Failure		401		{object}	basehttp.Response	"Invalid key"
//	@Failure		409		{object}	basehttp.Response	"Identity, version or direction conflict"
//	@Failure		default	{object}	basehttp.Response	"Service or storage failure"
//	@Security		BearerAuth
//	@Router			/api/link [get]
func (s *Service) handleLink(c *gin.Context) {
	token, ok := auth.ParseBearer(c.Request.Header.Values("Authorization"), false)
	var (
		header        string
		keyRestricted *bool
		err           error
	)
	if ok {
		if withHeaders, hasHeaders := s.links.(linkIdentityHeadersForKey); hasHeaders {
			header, keyRestricted, err = withHeaders.IdentityHeadersForKey(c.Request.Context(), token)
		} else {
			header, err = s.links.IdentityHeaderForKey(c.Request.Context(), token)
		}
	} else {
		header, err = s.links.IdentityHeader(c.Request.Context())
	}
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	c.Header(model.LinkIdentityHeader, header)
	c.Header(model.LinkCapabilitiesHeader, model.LinkCapabilityChannelIcon)
	if keyRestricted != nil {
		c.Header(model.LinkKeyRestrictedHeader, strconv.FormatBool(*keyRestricted))
	}
	if !ok {
		basehttp.Fail(c, errors.ErrUnauthenticated)
		return
	}
	var upgrade func() (*tunnel.Session, error)
	if isWebSocketUpgrade(c.Request) {
		upgrade = func() (*tunnel.Session, error) { return tunnel.Upgrade(c.Writer, c.Request) }
	}
	if withCaps, hasCaps := s.links.(linkAcceptWithCapabilities); hasCaps {
		err = withCaps.AcceptWithCapabilities(c.Request.Context(), c.GetHeader(model.LinkIdentityHeader), c.GetHeader(model.LinkCapabilitiesHeader), token, upgrade)
	} else {
		err = s.links.Accept(c.Request.Context(), c.GetHeader(model.LinkIdentityHeader), token, upgrade)
	}
	if err != nil && !c.Writer.Written() {
		if errors.Is(err, model.ErrLinkPaused) {
			c.Header(model.LinkReasonHeader, model.LinkReasonPeerPaused)
			basehttp.AbortWithCode(c, http.StatusLocked, "link.paused", "The remote device has paused this connection.")
			return
		}
		basehttp.Fail(c, err)
		return
	}
	if upgrade == nil && !c.Writer.Written() {
		c.Status(http.StatusNoContent)
	}
}

func headerContainsToken(values []string, target string) bool {
	for _, value := range values {
		for part := range strings.SplitSeq(value, ",") {
			if strings.EqualFold(strings.TrimSpace(part), target) {
				return true
			}
		}
	}
	return false
}

func isWebSocketUpgrade(r *http.Request) bool {
	return headerContainsToken(r.Header.Values("Connection"), "upgrade") &&
		headerContainsToken(r.Header.Values("Upgrade"), tunnel.UpgradeProtocol) &&
		strings.TrimSpace(r.Header.Get("Sec-WebSocket-Key")) != ""
}

// handleRemotes lists safe link state.
//
//	@Summary		List instance links
//	@Description	Administrator only. Include the local instance for alias management and remote identities with independent inbound/outbound state. Inbound accessor is a key ID; credentials are never returned. Removing outbound links retains identity and inbound history; disconnected inbound-only records can be deleted.
//	@ID				listRemotes
//	@Tags			System
//	@Produce		json
//	@Success		200		{object}	SuccessResp[RemotesResp]
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administration required"
//	@Failure		default	{object}	basehttp.Response	"Service or storage failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/remotes [get]
func (s *Service) handleRemotes(c *gin.Context) {
	rows, err := s.links.List(c.Request.Context())
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	result := RemotesResp{Items: make([]RemoteResp, 0, len(rows))}
	for _, row := range rows {
		item, err := remoteResp(row)
		if err != nil {
			basehttp.Fail(c, err)
			return
		}
		result.Items = append(result.Items, item)
	}
	basehttp.Success(c, result)
}

// handleAddRemote creates a direction after a successful handshake.
//
//	@Summary		Add an instance link
//	@Description	Administrator only. Dial an HTTP(S) origin with its key, then save the verified remote ID. Re-add a disconnected URL with a new key to resume after 401/403; omission of alias preserves it. Active duplicates and URL identity changes return 409. The remote advertises local and learned Channels permitted by the key; the initial outbound share selection is empty.
//	@ID				addRemote
//	@Tags			System
//	@Accept			json
//	@Produce		json
//	@Param			body	body		AddRemoteReq	true	"Outbound origin, credential and optional alias; null is forbidden"
//	@Success		200		{object}	SuccessResp[RemoteResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid origin, key or alias"
//	@Failure		401		{object}	basehttp.Response	"Invalid local credentials"
//	@Failure		403		{object}	basehttp.Response	"Administration required"
//	@Failure		409		{object}	basehttp.Response	"Alias, identity, version or direction conflict"
//	@Failure		502		{object}	basehttp.Response	"Remote credentials refused"
//	@Failure		503		{object}	basehttp.Response	"Remote unavailable"
//	@Failure		default	{object}	basehttp.Response	"Service or storage failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/remotes [post]
func (s *Service) handleAddRemote(c *gin.Context) {
	var req AddRemoteReq
	if !readConfigJSON(c, &req) {
		return
	}
	var (
		row model.InstanceLink
		err error
	)
	if req.UpdateKey {
		row, err = s.links.UpdateKey(c.Request.Context(), req.RemoteID, req.URL, req.Key, req.Alias)
	} else {
		row, err = s.links.Add(c.Request.Context(), req.URL, req.Key, req.Alias)
	}
	if err != nil {
		if idErr, ok := errors.AsType[*model.LinkIdentityChangedError](err); ok {
			basehttp.FailData(c, err, map[string]any{"candidate": toRemoteIdentityCandidateResp(idErr.Candidate)})
			return
		}
		if dupErr, ok := errors.AsType[*model.LinkDuplicateError](err); ok {
			basehttp.FailData(c, err, map[string]any{
				"remoteID":   string(dupErr.RemoteID),
				"remoteName": dupErr.RemoteName,
			})
			return
		}
		if protoErr, ok := errors.AsType[*model.LinkProtocolMismatchError](err); ok {
			basehttp.FailData(c, err, map[string]any{
				"localVersion":  protoErr.LocalVersion,
				"remoteVersion": protoErr.RemoteVersion,
			})
			return
		}
		if errors.Is(err, errors.ErrUnauthenticated) || errors.Is(err, errors.ErrPermissionDenied) {
			report := errors.Describe(err)
			err = errors.ErrUpstream.Wrap(err, cmp.Or(report.Detail, report.Message))
		}
		basehttp.Fail(c, err)
		return
	}
	result, err := remoteResp(row)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, result)
}

// handleRemoteAlias edits a local reference.
//
//	@Summary		Update instance alias
//	@Description	Administrator only. Resolve ref by ID, then local alias, then name. Ambiguous names return 409 with full IDs. Empty alias clears it; names with / or valid mo_/ch_ IDs are rejected. Aliases are unique across all instance rows.
//	@ID				updateRemoteAlias
//	@Tags			System
//	@Accept			json
//	@Produce		json
//	@Param			ref		path		string			true	"Instance ID, alias or name"
//	@Param			body	body		RemoteAliasReq	true	"Local alias; null is forbidden"
//	@Success		200		{object}	SuccessResp[RemoteResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid alias"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administration required"
//	@Failure		404		{object}	basehttp.Response	"Unknown instance"
//	@Failure		409		{object}	basehttp.Response	"Duplicate alias or ambiguous name"
//	@Failure		default	{object}	basehttp.Response	"Service or storage failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/remotes/{ref} [put]
func (s *Service) handleRemoteAlias(c *gin.Context) {
	ref, ok := sourceKey(c, "ref")
	if !ok {
		return
	}
	var req RemoteAliasReq
	if !readConfigJSON(c, &req) {
		return
	}
	row, err := s.links.SetAlias(c.Request.Context(), ref, *req.Alias)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	result, err := remoteResp(row)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, result)
}

// handleRemoveRemote atomically validates the optional preview revision before disconnecting and removes a direct remote device.
//
//	@Summary		Delete a remote device
//	@Description	Administrator only. Resolve by ID, alias or name; validate the optional preview revision inside the write transaction before disconnecting, remove exclusive channels (writing tombstones), optionally disable its associated local inbound API key, and clean up the direct link relationship. The local instance returns 400.
//	@ID				removeRemote
//	@Tags			System
//	@Param			ref				path	string	true	"Instance ID, alias or name"
//	@Param			mode			query	string	false	"Removal mode: standard retains valuable L2 entities as archived; deep purges L2 data"	Enums(standard, deep)	default(standard)
//	@Param			disableAPIKey	query	boolean	false	"Disable the local inbound API key linked to this remote device"
//	@Param			revision		query	string	false	"Optimistic lock revision returned by removal-preview; stale revisions return 409 without disconnecting"
//	@Produce		json
//	@Success		200		{object}	basehttp.Response
//	@Failure		400		{object}	basehttp.Response	"Invalid removal mode or local instance cannot be removed"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administration required"
//	@Failure		404		{object}	basehttp.Response	"Unknown remote device"
//	@Failure		409		{object}	basehttp.Response	"Stale removal preview revision, ambiguous name, or inbound upgrade in progress"
//	@Failure		default	{object}	basehttp.Response	"Service or storage failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/remotes/{ref} [delete]
func (s *Service) handleRemoveRemote(c *gin.Context) {
	ref, ok := sourceKey(c, "ref")
	if !ok {
		return
	}
	opts := model.RemoteRemovalOptions{
		Mode:          c.Query("mode"),
		DisableAPIKey: c.Query("disableAPIKey") == "true" || c.Query("disableAPIKey") == "1",
		Revision:      c.Query("revision"),
	}
	if opts.Mode == "" {
		opts.Mode = model.RemoveModeStandard
	}
	if err := s.links.RemoveWithOptions(c.Request.Context(), ref, opts); err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.JSON(c, http.StatusOK, nil)
}

// RemoteSharesReq replaces the outbound share selection or updates a dedicated inbound API key's permissions.
type RemoteSharesReq struct {
	// Direction optionally selects "outbound" or "inbound"; defaults to outbound if configured, else inbound.
	Direction string `json:"direction,omitempty" enums:"outbound,inbound"`
	// ChannelPermissions selects Channels; an empty array withdraws explicit shares.
	ChannelPermissions *[]base.ChannelPermission `json:"channelPermissions,omitzero"`
	// AllChannels applies to inbound dedicated API keys.
	AllChannels *bool `json:"allChannels,omitempty"`
	// AllChannelsReadOnly applies to inbound dedicated API keys.
	AllChannelsReadOnly *bool `json:"allChannelsReadOnly,omitempty"`
	// MorningAccess applies to inbound dedicated API keys.
	MorningAccess *bool `json:"morningAccess,omitempty"`
}

// handleRemoteShares updates outbound or inbound-dedicated sharing permissions.
//
//	@Summary		Update shared Channels
//	@Description	Administrator only. Update outbound share selection or modify a dedicated normal inbound API key's permissions in place.
//	@ID				updateRemoteShares
//	@Tags			System
//	@Accept			json
//	@Produce		json
//	@Param			ref		path		string			true	"Instance ID, alias or name"
//	@Param			body	body		RemoteSharesReq	true	"Share selection"
//	@Success		200		{object}	SuccessResp[RemoteResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid selection"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administration required"
//	@Failure		404		{object}	basehttp.Response	"Unknown instance or Channel"
//	@Failure		409		{object}	basehttp.Response	"API key cannot be edited in place"
//	@Failure		default	{object}	basehttp.Response	"Service or storage failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/remotes/{ref}/shares [put]
func (s *Service) handleRemoteShares(c *gin.Context) {
	ref, ok := sourceKey(c, "ref")
	if !ok {
		return
	}
	var req RemoteSharesReq
	if !readConfigJSON(c, &req) {
		return
	}
	row, err := s.links.UpdateShares(c.Request.Context(), ref, model.RemoteShareUpdate{
		Direction:           req.Direction,
		ChannelPermissions:  req.ChannelPermissions,
		AllChannels:         req.AllChannels,
		AllChannelsReadOnly: req.AllChannelsReadOnly,
		MorningAccess:       req.MorningAccess,
	})
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	result, err := remoteResp(row)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, result)
}
