package http

import (
	"cmp"
	"encoding/json/jsontext"
	"io"
	"time"

	"github.com/gin-gonic/gin"

	basehttp "github.com/vibeidle/morning/internal/base/http"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// RemoteDirectionReq optionally narrows disconnect/connect to one direction (defaults to "both").
type RemoteDirectionReq struct {
	Direction string `json:"direction,omitempty" enums:"both,outbound,inbound"`
}

// ReplaceRemotePreviewReq optionally overrides the saved outbound URL or API key when probing a replacement device.
type ReplaceRemotePreviewReq struct {
	URL string `json:"url,omitempty"`
	Key string `json:"key,omitempty" binding:"max=100"`
}

// RemoteIdentityMatchedChannelResp describes one existing Channel matched against the replacement device.
type RemoteIdentityMatchedChannelResp struct {
	ChannelID    string `json:"channelID"`
	Name         string `json:"name"`
	DisplayName  string `json:"displayName,omitempty"`
	Type         string `json:"type"`
	SelfID       string `json:"selfID,omitempty"`
	Online       bool   `json:"online"`
	AccountMatch string `json:"accountMatch" enums:"matched,unverifiable,account_mismatch,type_mismatch"`
}

// RemoteIdentityReplacementMatchResp describes a likely replacement Channel on the new device sharing the same type and selfID.
type RemoteIdentityReplacementMatchResp struct {
	ChannelID   string `json:"channelID"`
	Name        string `json:"name"`
	DisplayName string `json:"displayName,omitempty"`
}

// RemoteIdentityCleanableChannelResp describes one exclusive old Channel that can be cleaned after replacing a remote device.
type RemoteIdentityCleanableChannelResp struct {
	ChannelID              string                              `json:"channelID"`
	Name                   string                              `json:"name"`
	DisplayName            string                              `json:"displayName,omitempty"`
	Type                   string                              `json:"type"`
	SelfID                 string                              `json:"selfID,omitempty"`
	OwnedByPrevious        bool                                `json:"ownedByPrevious"`
	Enablement             string                              `json:"enablement" enums:"enabled,disabled,undecided"`
	CleanableReason        string                              `json:"cleanableReason" enums:"unmatched,account_mismatch,type_mismatch"`
	DefaultChecked         bool                                `json:"defaultChecked"`
	ContactsCount          int64                               `json:"contactsCount"`
	GroupsCount            int64                               `json:"groupsCount"`
	MembersCount           int64                               `json:"membersCount"`
	ArchivedCount          int64                               `json:"archivedCount"`
	HasLocalAliasOrComment bool                                `json:"hasLocalAliasOrComment"`
	AutomationsCount       int64                               `json:"automationsCount"`
	WebhooksCount          int64                               `json:"webhooksCount"`
	PendingOutboxCount     int64                               `json:"pendingOutboxCount"`
	LikelyReplacedBy       *RemoteIdentityReplacementMatchResp `json:"likelyReplacedBy,omitempty"`
}

// RemoteIdentityCandidateResp summarizes the probed replacement device identity, matched channels, and cleanable old channels.
type RemoteIdentityCandidateResp struct {
	PreviousMorningID      string                               `json:"previousMorningID"`
	PreviousMorningName    string                               `json:"previousMorningName"`
	NewMorningID           string                               `json:"newMorningID"`
	NewMorningName         string                               `json:"newMorningName"`
	URL                    string                               `json:"url"`
	IdentityUnchanged      bool                                 `json:"identityUnchanged,omitempty"`
	KeyValid               bool                                 `json:"keyValid"`
	KeyRestricted          bool                                 `json:"keyRestricted,omitempty"`
	ProbeStatus            string                               `json:"probeStatus" enums:"ok,auth_failed,unreachable"`
	PreviousStillConnected bool                                 `json:"previousStillConnected,omitempty"`
	PreviousHasInbound     bool                                 `json:"previousHasInbound,omitempty"`
	MatchedChannels        []RemoteIdentityMatchedChannelResp   `json:"matchedChannels"`
	CleanableChannels      []RemoteIdentityCleanableChannelResp `json:"cleanableChannels"`
}

func toRemoteIdentityCandidateResp(cand model.RemoteIdentityCandidate) RemoteIdentityCandidateResp {
	matched := make([]RemoteIdentityMatchedChannelResp, 0, len(cand.MatchedChannels))
	for _, m := range cand.MatchedChannels {
		matched = append(matched, RemoteIdentityMatchedChannelResp{
			ChannelID:    string(m.ChannelID),
			Name:         m.Name,
			DisplayName:  m.DisplayName,
			Type:         m.ChannelType,
			SelfID:       m.SelfID,
			Online:       m.Online,
			AccountMatch: m.AccountMatch,
		})
	}
	cleanable := make([]RemoteIdentityCleanableChannelResp, 0, len(cand.CleanableChannels))
	for _, c := range cand.CleanableChannels {
		var repl *RemoteIdentityReplacementMatchResp
		if c.LikelyReplacedBy != nil {
			repl = &RemoteIdentityReplacementMatchResp{
				ChannelID:   string(c.LikelyReplacedBy.ChannelID),
				Name:        c.LikelyReplacedBy.Name,
				DisplayName: c.LikelyReplacedBy.DisplayName,
			}
		}
		cleanable = append(cleanable, RemoteIdentityCleanableChannelResp{
			ChannelID:              string(c.ChannelID),
			Name:                   c.Name,
			DisplayName:            c.DisplayName,
			Type:                   c.ChannelType,
			SelfID:                 c.SelfID,
			OwnedByPrevious:        c.OwnedByPrevious,
			Enablement:             c.Enablement,
			CleanableReason:        c.CleanableReason,
			DefaultChecked:         c.DefaultChecked,
			ContactsCount:          c.ContactsCount,
			GroupsCount:            c.GroupsCount,
			MembersCount:           c.MembersCount,
			ArchivedCount:          c.ArchivedCount,
			HasLocalAliasOrComment: c.HasLocalAliasOrComment,
			AutomationsCount:       c.AutomationsCount,
			WebhooksCount:          c.WebhooksCount,
			PendingOutboxCount:     c.PendingOutboxCount,
			LikelyReplacedBy:       repl,
		})
	}
	return RemoteIdentityCandidateResp{
		PreviousMorningID:      string(cand.PreviousMorningID),
		PreviousMorningName:    cand.PreviousMorningName,
		NewMorningID:           string(cand.NewMorningID),
		NewMorningName:         cand.NewMorningName,
		URL:                    cand.URL,
		IdentityUnchanged:      cand.IdentityUnchanged,
		KeyValid:               cand.KeyValid,
		KeyRestricted:          cand.KeyRestricted,
		ProbeStatus:            cand.ProbeStatus,
		PreviousStillConnected: cand.PreviousStillConnected,
		PreviousHasInbound:     cand.PreviousHasInbound,
		MatchedChannels:        matched,
		CleanableChannels:      cleanable,
	}
}

// ReplaceRemoteReq confirms replacing a remote device's identity at an existing outbound URL,
// or connecting it as a separate new device while keeping the previous device disconnected.
type ReplaceRemoteReq struct {
	URL               string  `json:"url,omitempty"`
	Key               string  `json:"key,omitempty" binding:"max=100"`
	Alias             *string `json:"alias,omitempty"`
	Mode              string  `json:"mode,omitempty" enums:"replace,keep_separate"`
	ExpectedMorningID string  `json:"expectedMorningID" binding:"required"`
}

// AllowSharesReq toggles morningAccess on an inbound peer's dedicated normal API key.
type AllowSharesReq struct {
	Allow *bool `json:"allow" binding:"required"`
}

// AffectedItemResp describes one affected automation, webhook, or pending outbox item in a removal preview.
type AffectedItemResp struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Summary string `json:"summary,omitempty"`
}

// ChannelImpactCountsResp summarizes explicit references to affected Channels.
type ChannelImpactCountsResp struct {
	Automations      int      `json:"automations"`
	Webhooks         int      `json:"webhooks"`
	PendingOutbox    int      `json:"pendingOutbox"`
	AutomationIDs    []string `json:"automationIDs,omitempty"`
	WebhookIDs       []string `json:"webhookIDs,omitempty"`
	PendingOutboxIDs []string `json:"pendingOutboxIDs,omitempty"`
}

// RemovalChannelPreviewResp describes one Channel in a removal preview.
type RemovalChannelPreviewResp struct {
	ChannelID         string               `json:"channelID"`
	Name              string               `json:"name"`
	Type              string               `json:"type"`
	OriginMorningID   string               `json:"originMorningID"`
	OriginMorningName string               `json:"originMorningName"`
	OtherPeers        []MorningSummaryResp `json:"otherPeers,omitempty"`
	OtherPathsOffline bool                 `json:"otherPathsOffline,omitempty"`
}

// RemovalAPIKeyPreviewResp describes the local inbound API key linked to a remote device.
type RemovalAPIKeyPreviewResp struct {
	ID           string               `json:"id"`
	Name         string               `json:"name"`
	Admin        bool                 `json:"admin"`
	ReadOnly     bool                 `json:"readOnly"`
	Dedicated    bool                 `json:"dedicated"`
	OtherDevices []MorningSummaryResp `json:"otherDevices"`
}

// RemoteRemovalPreviewResp returns the complete impact preview for one-step device removal.
type RemoteRemovalPreviewResp struct {
	DeviceID              string                      `json:"deviceID"`
	DeviceName            string                      `json:"deviceName"`
	Revision              string                      `json:"revision"`
	ExclusiveChannels     []RemovalChannelPreviewResp `json:"exclusiveChannels"`
	MultiPathChannels     []RemovalChannelPreviewResp `json:"multiPathChannels"`
	DirectoryCacheCount   int64                       `json:"directoryCacheCount"`
	ArchivedEntitiesCount int64                       `json:"archivedEntitiesCount"`
	Impact                ChannelImpactCountsResp     `json:"impact"`
	AffectedAutomations   []AffectedItemResp          `json:"affectedAutomations,omitempty"`
	AffectedWebhooks      []AffectedItemResp          `json:"affectedWebhooks,omitempty"`
	AffectedOutbox        []AffectedItemResp          `json:"affectedOutbox,omitempty"`
	APIKey                *RemovalAPIKeyPreviewResp   `json:"apiKey,omitempty"`
}

// ChannelOwnershipClaimResp describes one pending or resolved ownership conflict.
type ChannelOwnershipClaimResp struct {
	ID                     string                  `json:"id"`
	ChannelID              string                  `json:"channelID"`
	Kind                   string                  `json:"kind"`
	Status                 string                  `json:"status"`
	Resolution             string                  `json:"resolution,omitempty"`
	CurrentMorningID       string                  `json:"currentMorningID"`
	CurrentMorningName     string                  `json:"currentMorningName"`
	CurrentName            string                  `json:"currentName,omitempty"`
	CurrentDisplayName     string                  `json:"currentDisplayName,omitempty"`
	CurrentReadOnly        bool                    `json:"currentReadOnly,omitempty"`
	CurrentType            string                  `json:"currentType"`
	CurrentSelfID          string                  `json:"currentSelfID,omitempty"`
	CurrentAccountID       string                  `json:"currentAccountID,omitempty"`
	CurrentOnline          bool                    `json:"currentOnline"`
	IncomingMorningID      string                  `json:"incomingMorningID"`
	IncomingMorningName    string                  `json:"incomingMorningName"`
	IncomingPeerDeviceID   string                  `json:"incomingPeerDeviceID,omitempty"`
	IncomingType           string                  `json:"incomingType"`
	IncomingSelfID         string                  `json:"incomingSelfID,omitempty"`
	IncomingAccountID      string                  `json:"incomingAccountID,omitempty"`
	IncomingName           string                  `json:"incomingName,omitempty"`
	IncomingDisplayName    string                  `json:"incomingDisplayName,omitempty"`
	IncomingReadOnly       bool                    `json:"incomingReadOnly,omitempty"`
	IncomingAvatarURL      string                  `json:"incomingAvatarURL,omitempty"`
	IncomingHasOwnerBackup bool                    `json:"incomingHasOwnerBackup,omitempty"`
	IncomingOnline         bool                    `json:"incomingOnline"`
	SelfIDUnverifiable     bool                    `json:"selfIDUnverifiable,omitempty"`
	AssignedChannelID      string                  `json:"assignedChannelID,omitempty"`
	Revision               int64                   `json:"revision"`
	FirstReportedAt        time.Time               `json:"firstReportedAt"`
	LastReportedAt         time.Time               `json:"lastReportedAt"`
	ResolvedAt             *time.Time              `json:"resolvedAt,omitempty"`
	Impact                 ChannelImpactCountsResp `json:"impact"`
}

// ChannelOwnershipClaimsResp lists ownership claims.
type ChannelOwnershipClaimsResp struct {
	Items []ChannelOwnershipClaimResp `json:"items" binding:"required"`
}

// ResolveClaimReq resolves a pending ownership claim with optimistic locking.
type ResolveClaimReq struct {
	Action   string `json:"action" binding:"required" enums:"take_over,keep,ignore,assign_new_id"`
	Revision int64  `json:"revision"`
}

// RemoteChannelOfferResp describes one Channel offered by a direct peer device.
type RemoteChannelOfferResp struct {
	ChannelID         string                     `json:"channelID"`
	OriginMorningID   string                     `json:"originMorningID"`
	OriginMorningName string                     `json:"originMorningName"`
	Type              string                     `json:"type"`
	Name              string                     `json:"name"`
	DisplayName       string                     `json:"displayName"`
	AvatarURL         string                     `json:"avatarURL"`
	Icon              *ChannelIconResp           `json:"icon,omitempty"`
	SelfID            string                     `json:"selfID,omitempty"`
	AccountID         string                     `json:"accountID,omitempty"`
	Payload           jsontext.Value             `json:"payload,omitempty" swaggertype:"object"`
	HasOwnerBackup    bool                       `json:"hasOwnerBackup,omitempty"`
	Permission        string                     `json:"permission" enums:"read_only,read_write"`
	Online            bool                       `json:"online"`
	OwnerOffline      bool                       `json:"ownerOffline,omitempty"`
	Hops              int                        `json:"hops"`
	FirstSeenAt       time.Time                  `json:"firstSeenAt"`
	Seen              bool                       `json:"seen"`
	LastSeenAt        time.Time                  `json:"lastSeenAt"`
	EnablementState   string                     `json:"enablementState" enums:"undecided,enabled,disabled"`
	OtherPeers        []MorningSummaryResp       `json:"otherPeers,omitempty"`
	PendingClaim      *ChannelOwnershipClaimResp `json:"pendingClaim,omitempty"`
	LiveOnline        bool                       `json:"liveOnline"`
	EffectiveRouting  bool                       `json:"effectiveRouting"`
	HasOtherLiveRoute bool                       `json:"hasOtherLiveRoute,omitempty"`
	DirectoryState    *DirectoryStateResp        `json:"directoryState,omitempty"`
}

// RemoteChannelsResp lists offered Channels for a remote device.
type RemoteChannelsResp struct {
	Items []RemoteChannelOfferResp `json:"items" binding:"required"`
}

// RemoteChannelUpdateReq updates enablement for one offered Channel.
type RemoteChannelUpdateReq struct {
	ChannelID  string `json:"channelID" binding:"required"`
	State      string `json:"state" binding:"required" enums:"undecided,enabled,disabled"`
	PurgeCache bool   `json:"purgeCache,omitempty"`
}

// PatchRemoteChannelsReq batches enablement updates, seen markers, and new-channel policy changes.
type PatchRemoteChannelsReq struct {
	Updates          []RemoteChannelUpdateReq `json:"updates,omitempty"`
	MarkAllSeen      bool                     `json:"markAllSeen,omitempty"`
	MarkSeenIDs      []string                 `json:"markSeenIDs,omitempty"`
	NewChannelPolicy *string                  `json:"newChannelPolicy,omitempty" enums:"ask,enable"`
}

// handleGetRemote gets one direct remote device.
//
//	@Summary		Get a remote device
//	@Description	Administrator only. Return live connection state, offer counts, and API key mode for one directly linked remote device.
//	@ID				getRemote
//	@Tags			System
//	@Param			ref	path	string	true	"Instance ID, alias or name"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[RemoteResp]
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administration required"
//	@Failure		404		{object}	basehttp.Response	"Unknown remote device"
//	@Failure		default	{object}	basehttp.Response	"Service or storage failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/remotes/{ref} [get]
func (s *Service) handleGetRemote(c *gin.Context) {
	ref, ok := sourceKey(c, "ref")
	if !ok {
		return
	}
	row, err := s.links.GetRemote(c.Request.Context(), ref)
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

func readOptionalDirection(c *gin.Context) (string, bool) {
	if c.Request.Body == nil || c.Request.ContentLength == 0 {
		return "both", true
	}
	var req RemoteDirectionReq
	if !readConfigJSON(c, &req) {
		return "", false
	}
	return cmp.Or(req.Direction, "both"), true
}

// handleDisconnectRemote persists a pause and closes live link sessions for a remote device.
//
//	@Summary		Disconnect a remote device
//	@Description	Administrator only. Persistently pause outbound, inbound, or both link directions for a remote device while retaining credentials and cached directories.
//	@ID				disconnectRemote
//	@Tags			System
//	@Accept			json
//	@Produce		json
//	@Param			ref		path		string				true	"Instance ID, alias or name"
//	@Param			body	body		RemoteDirectionReq	false	"Optional direction filter"
//	@Success		200		{object}	SuccessResp[RemoteResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid direction"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administration required"
//	@Failure		404		{object}	basehttp.Response	"Unknown remote device"
//	@Failure		default	{object}	basehttp.Response	"Service or storage failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/remotes/{ref}/disconnect [post]
func (s *Service) handleDisconnectRemote(c *gin.Context) {
	ref, ok := sourceKey(c, "ref")
	if !ok {
		return
	}
	dir, ok := readOptionalDirection(c)
	if !ok {
		return
	}
	row, err := s.links.Disconnect(c.Request.Context(), ref, dir)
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

// handleConnectRemote clears persisted pause and resumes link connections for a remote device.
//
//	@Summary		Connect a remote device
//	@Description	Administrator only. Clear persisted pause on outbound, inbound, or both link directions and resume dialing when configured.
//	@ID				connectRemote
//	@Tags			System
//	@Accept			json
//	@Produce		json
//	@Param			ref		path		string				true	"Instance ID, alias or name"
//	@Param			body	body		RemoteDirectionReq	false	"Optional direction filter"
//	@Success		200		{object}	SuccessResp[RemoteResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid direction"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administration required"
//	@Failure		404		{object}	basehttp.Response	"Unknown remote device"
//	@Failure		default	{object}	basehttp.Response	"Service or storage failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/remotes/{ref}/connect [post]
func (s *Service) handleConnectRemote(c *gin.Context) {
	ref, ok := sourceKey(c, "ref")
	if !ok {
		return
	}
	dir, ok := readOptionalDirection(c)
	if !ok {
		return
	}
	row, err := s.links.Connect(c.Request.Context(), ref, dir)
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

// handleReplaceRemotePreview probes a remote device without side effects to preview identity replacement and cleanable channels.
//
//	@Summary		Preview remote device identity replacement
//	@Description	Administrator only. Side-effect-free probe using the saved (or overridden) outbound URL and API key. Returns the discovered remote identity, key validity, probe status, matched channels, and cleanable exclusive old channels with impact counts.
//	@ID				previewReplaceRemote
//	@Tags			System
//	@Accept			json
//	@Produce		json
//	@Param			ref		path		string					true	"Previous instance ID, alias or name"
//	@Param			body	body		ReplaceRemotePreviewReq	false	"Optional override URL or API key"
//	@Success		200		{object}	SuccessResp[RemoteIdentityCandidateResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid input"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administration required"
//	@Failure		404		{object}	basehttp.Response	"Unknown remote device"
//	@Failure		409		{object}	basehttp.Response	"Protocol or self-link conflict"
//	@Failure		503		{object}	basehttp.Response	"Remote unavailable"
//	@Failure		default	{object}	basehttp.Response	"Service or storage failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/remotes/{ref}/replace-preview [post]
func (s *Service) handleReplaceRemotePreview(c *gin.Context) {
	ref, ok := sourceKey(c, "ref")
	if !ok {
		return
	}
	var req ReplaceRemotePreviewReq
	if c.Request.Body != nil && c.Request.ContentLength != 0 {
		if !readConfigJSON(c, &req) {
			return
		}
	} else if c.Request.Body != nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(c.Request.Body, 16))
	}
	cand, err := s.links.ReplacePreview(c.Request.Context(), ref, req.URL, req.Key)
	if err != nil {
		if protoErr, ok := errors.AsType[*model.LinkProtocolMismatchError](err); ok {
			basehttp.FailData(c, err, map[string]any{
				"localVersion":  protoErr.LocalVersion,
				"remoteVersion": protoErr.RemoteVersion,
			})
			return
		}
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, toRemoteIdentityCandidateResp(cand))
}

// handleReplaceRemote migrates an outbound link to a reinstalled instance's new morningID.
//
//	@Summary		Replace remote device identity
//	@Description	Administrator only. Dial the configured URL, verify the peer's morningID matches expectedMorningID, and migrate outbound link configuration without deleting channels.
//	@ID				replaceRemote
//	@Tags			System
//	@Accept			json
//	@Produce		json
//	@Param			ref		path		string				true	"Previous instance ID, alias or name"
//	@Param			body	body		ReplaceRemoteReq	true	"Replacement target morningID and optional URL, key, alias, or mode"
//	@Success		200		{object}	SuccessResp[RemoteResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid input or missing expectedMorningID"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administration required"
//	@Failure		404		{object}	basehttp.Response	"Unknown remote device"
//	@Failure		409		{object}	basehttp.Response	"Identity mismatch, unchanged identity, previous device still connected inbound, or duplicate outbound link"
//	@Failure		502		{object}	basehttp.Response	"Remote credentials refused"
//	@Failure		default	{object}	basehttp.Response	"Service or storage failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/remotes/{ref}/replace [post]
func (s *Service) handleReplaceRemote(c *gin.Context) {
	ref, ok := sourceKey(c, "ref")
	if !ok {
		return
	}
	var req ReplaceRemoteReq
	if !readConfigJSON(c, &req) {
		return
	}
	row, err := s.links.ReplaceIdentity(c.Request.Context(), ref, req.URL, req.Key, req.Alias, req.Mode, req.ExpectedMorningID)
	if err != nil {
		if dupErr, ok := errors.AsType[*model.LinkDuplicateError](err); ok {
			basehttp.FailData(c, err, map[string]any{
				"remoteID":   string(dupErr.RemoteID),
				"remoteName": dupErr.RemoteName,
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

// handleAllowShares toggles morningAccess on a remote device's dedicated inbound API key.
//
//	@Summary		Toggle inbound share permission
//	@Description	Administrator only. Enable or disable morningAccess on a remote device's dedicated normal inbound API key.
//	@ID				allowRemoteShares
//	@Tags			System
//	@Accept			json
//	@Produce		json
//	@Param			ref		path		string			true	"Instance ID, alias or name"
//	@Param			body	body		AllowSharesReq	true	"Allow flag"
//	@Success		200		{object}	SuccessResp[RemoteResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid input"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administration required"
//	@Failure		404		{object}	basehttp.Response	"Unknown remote device"
//	@Failure		409		{object}	basehttp.Response	"API key cannot be edited in place"
//	@Failure		default	{object}	basehttp.Response	"Service or storage failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/remotes/{ref}/allow-shares [post]
func (s *Service) handleAllowShares(c *gin.Context) {
	ref, ok := sourceKey(c, "ref")
	if !ok {
		return
	}
	var req AllowSharesReq
	if !readConfigJSON(c, &req) {
		return
	}
	row, err := s.links.SetAllowShares(c.Request.Context(), ref, *req.Allow)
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

// handleRemovalPreview computes exclusive channels, multi-path channels, cache/archive counts, and API key details before one-step removal.
//
//	@Summary		Get remote device removal preview
//	@Description	Administrator only. Calculate channels, directory caches, archived entities, explicit references, and inbound API key impact before removing a remote device.
//	@ID				previewRemoveRemote
//	@Tags			System
//	@Param			ref	path	string	true	"Instance ID, alias or name"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[RemoteRemovalPreviewResp]
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administration required"
//	@Failure		404		{object}	basehttp.Response	"Unknown remote device"
//	@Failure		default	{object}	basehttp.Response	"Service or storage failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/remotes/{ref}/removal-preview [get]
func (s *Service) handleRemovalPreview(c *gin.Context) {
	ref, ok := sourceKey(c, "ref")
	if !ok {
		return
	}
	preview, err := s.links.RemovalPreview(c.Request.Context(), ref)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	mapChannels := func(src []model.RemovalChannelPreview) []RemovalChannelPreviewResp {
		out := make([]RemovalChannelPreviewResp, 0, len(src))
		for _, item := range src {
			var peers []MorningSummaryResp
			for _, p := range item.OtherPeers {
				peers = append(peers, MorningSummaryResp{ID: string(p.ID), Name: p.Name})
			}
			out = append(out, RemovalChannelPreviewResp{
				ChannelID:         string(item.ChannelID),
				Name:              item.Name,
				Type:              item.ChannelType,
				OriginMorningID:   string(item.OriginMorningID),
				OriginMorningName: item.OriginMorningName,
				OtherPeers:        peers,
				OtherPathsOffline: item.OtherPathsOffline,
			})
		}
		return out
	}
	mapAffected := func(src []model.AffectedItem) []AffectedItemResp {
		if len(src) == 0 {
			return nil
		}
		out := make([]AffectedItemResp, 0, len(src))
		for _, item := range src {
			out = append(out, AffectedItemResp{
				ID:      item.ID,
				Name:    item.Name,
				Summary: item.Summary,
			})
		}
		return out
	}
	resp := RemoteRemovalPreviewResp{
		DeviceID:              string(preview.DeviceID),
		DeviceName:            preview.DeviceName,
		Revision:              preview.Revision,
		ExclusiveChannels:     mapChannels(preview.ExclusiveChannels),
		MultiPathChannels:     mapChannels(preview.MultiPathChannels),
		DirectoryCacheCount:   preview.DirectoryCacheCount,
		ArchivedEntitiesCount: preview.ArchivedEntitiesCount,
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
	if preview.APIKey != nil {
		otherDevs := make([]MorningSummaryResp, 0, len(preview.APIKey.OtherDevices))
		for _, d := range preview.APIKey.OtherDevices {
			otherDevs = append(otherDevs, MorningSummaryResp{ID: string(d.ID), Name: d.Name})
		}
		resp.APIKey = &RemovalAPIKeyPreviewResp{
			ID:           string(preview.APIKey.ID),
			Name:         preview.APIKey.Name,
			Admin:        preview.APIKey.Admin,
			ReadOnly:     preview.APIKey.ReadOnly,
			Dedicated:    preview.APIKey.Dedicated,
			OtherDevices: otherDevs,
		}
	}
	basehttp.Success(c, resp)
}

func claimResp(view model.ChannelOwnershipClaimView) ChannelOwnershipClaimResp {
	cl := view.Claim
	return ChannelOwnershipClaimResp{
		ID:                     cl.ID,
		ChannelID:              string(cl.ChannelID),
		Kind:                   cl.Kind,
		Status:                 cl.Status,
		Resolution:             cl.Resolution,
		CurrentMorningID:       string(cl.CurrentMorningID),
		CurrentMorningName:     cl.CurrentMorningName,
		CurrentName:            view.CurrentName,
		CurrentDisplayName:     view.CurrentDisplayName,
		CurrentReadOnly:        view.CurrentReadOnly,
		CurrentType:            cl.CurrentChannelType,
		CurrentSelfID:          cl.CurrentSelfID,
		CurrentAccountID:       cl.CurrentAccountID,
		CurrentOnline:          cl.CurrentOnline,
		IncomingMorningID:      string(cl.IncomingMorningID),
		IncomingMorningName:    cl.IncomingMorningName,
		IncomingPeerDeviceID:   string(cl.IncomingPeerDeviceID),
		IncomingType:           cl.IncomingChannelType,
		IncomingSelfID:         cl.IncomingSelfID,
		IncomingAccountID:      cl.IncomingAccountID,
		IncomingName:           cl.IncomingName,
		IncomingDisplayName:    cl.IncomingDisplayName,
		IncomingReadOnly:       view.IncomingReadOnly,
		IncomingAvatarURL:      cl.IncomingAvatarURL,
		IncomingHasOwnerBackup: cl.IncomingHasOwnerBackup,
		IncomingOnline:         cl.IncomingOnline,
		SelfIDUnverifiable:     cl.SelfIDUnverifiable,
		AssignedChannelID:      string(cl.AssignedChannelID),
		Revision:               cl.Revision,
		FirstReportedAt:        cl.FirstReportedAt,
		LastReportedAt:         cl.LastReportedAt,
		ResolvedAt:             cl.ResolvedAt,
		Impact: ChannelImpactCountsResp{
			Automations:      view.Impact.Automations,
			Webhooks:         view.Impact.Webhooks,
			PendingOutbox:    view.Impact.PendingOutbox,
			AutomationIDs:    view.Impact.AutomationIDs,
			WebhookIDs:       view.Impact.WebhookIDs,
			PendingOutboxIDs: view.Impact.PendingOutboxIDs,
		},
	}
}

func (s *Service) peerChannelsResp(c *gin.Context, views []model.RemoteChannelOfferView) RemoteChannelsResp {
	var dirStates map[base.ChannelID]model.ChannelDirectoryState
	if syncSvc, ok := s.channels.(channelDirectorySyncService); ok && len(views) > 0 {
		chs := make([]model.Channel, 0, len(views))
		for _, v := range views {
			chs = append(chs, model.Channel{
				ID:          v.Offer.ChannelID,
				MorningID:   v.Offer.OriginMorningID,
				ChannelType: v.Offer.ChannelType,
				Name:        v.Offer.Name,
			})
		}
		dirStates, _ = syncSvc.BatchDirectoryStates(c.Request.Context(), chs)
	}
	items := make([]RemoteChannelOfferResp, 0, len(views))
	for _, v := range views {
		o := v.Offer
		perm := "read_only"
		if o.Permission&2 != 0 {
			perm = "read_write"
		}
		var peers []MorningSummaryResp
		for _, p := range v.OtherPeers {
			peers = append(peers, MorningSummaryResp{ID: string(p.ID), Name: p.Name})
		}
		var pendingClaim *ChannelOwnershipClaimResp
		if v.PendingClaim != nil {
			cl := claimResp(model.ChannelOwnershipClaimView{Claim: *v.PendingClaim})
			pendingClaim = &cl
		}
		var dirState *DirectoryStateResp
		if st, ok := dirStates[o.ChannelID]; ok {
			ds := directoryStateResp(st)
			dirState = &ds
		}
		offerIcon, _ := o.DecodeIcon()
		items = append(items, RemoteChannelOfferResp{
			ChannelID:         string(o.ChannelID),
			OriginMorningID:   string(o.OriginMorningID),
			OriginMorningName: o.OriginMorningName,
			Type:              o.ChannelType,
			Name:              o.Name,
			DisplayName:       o.DisplayName,
			AvatarURL:         o.AvatarURL,
			Icon:              channelIconResp(offerIcon),
			SelfID:            o.SelfID,
			AccountID:         o.AccountID,
			Payload:           o.Payload.Bytes(),
			HasOwnerBackup:    o.HasOwnerBackup,
			Permission:        perm,
			Online:            o.Online,
			OwnerOffline:      o.OwnerOffline,
			Hops:              o.Hops,
			FirstSeenAt:       o.FirstSeenAt,
			Seen:              o.Seen,
			LastSeenAt:        o.LastSeenAt,
			EnablementState:   v.EnablementState,
			OtherPeers:        peers,
			PendingClaim:      pendingClaim,
			LiveOnline:        v.LiveOnline,
			EffectiveRouting:  v.EffectiveRouting,
			HasOtherLiveRoute: v.HasOtherLiveRoute,
			DirectoryState:    dirState,
		})
	}
	return RemoteChannelsResp{Items: items}
}

// handlePeerChannels lists all active Channels offered by a remote device.
//
//	@Summary		List Channels offered by a remote device
//	@Description	Administrator only. Return persisted catalog offers, enablement state, multi-path peers, and pending ownership claims for a remote device.
//	@ID				listRemoteChannels
//	@Tags			System
//	@Param			ref	path	string	true	"Instance ID, alias or name"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[RemoteChannelsResp]
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administration required"
//	@Failure		404		{object}	basehttp.Response	"Unknown remote device"
//	@Failure		default	{object}	basehttp.Response	"Service or storage failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/remotes/{ref}/channels [get]
func (s *Service) handlePeerChannels(c *gin.Context) {
	ref, ok := sourceKey(c, "ref")
	if !ok {
		return
	}
	views, err := s.links.PeerChannels(c.Request.Context(), ref)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, s.peerChannelsResp(c, views))
}

// handlePatchPeerChannels updates Channel enablement states, seen markers, and newChannelPolicy for a remote device.
//
//	@Summary		Update remote device Channel enablement
//	@Description	Administrator only. Batch enable or disable offered Channels (optionally purging L1 cache), mark offers seen, or update newChannelPolicy.
//	@ID				patchRemoteChannels
//	@Tags			System
//	@Accept			json
//	@Produce		json
//	@Param			ref		path		string					true	"Instance ID, alias or name"
//	@Param			body	body		PatchRemoteChannelsReq	true	"Enablement and policy updates"
//	@Success		200		{object}	SuccessResp[RemoteChannelsResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid input"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administration required"
//	@Failure		404		{object}	basehttp.Response	"Unknown remote device"
//	@Failure		default	{object}	basehttp.Response	"Service or storage failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/remotes/{ref}/channels [patch]
func (s *Service) handlePatchPeerChannels(c *gin.Context) {
	ref, ok := sourceKey(c, "ref")
	if !ok {
		return
	}
	var req PatchRemoteChannelsReq
	if !readConfigJSON(c, &req) {
		return
	}
	updates := make([]model.RemoteChannelUpdate, 0, len(req.Updates))
	for _, u := range req.Updates {
		updates = append(updates, model.RemoteChannelUpdate{
			ChannelID:  base.ChannelID(u.ChannelID),
			State:      u.State,
			PurgeCache: u.PurgeCache,
		})
	}
	markSeenIDs := make([]base.ChannelID, 0, len(req.MarkSeenIDs))
	for _, id := range req.MarkSeenIDs {
		markSeenIDs = append(markSeenIDs, base.ChannelID(id))
	}
	views, err := s.links.PatchPeerChannels(c.Request.Context(), ref, model.RemoteChannelsPatchRequest{
		Updates:          updates,
		MarkAllSeen:      req.MarkAllSeen,
		MarkSeenIDs:      markSeenIDs,
		NewChannelPolicy: req.NewChannelPolicy,
	})
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, s.peerChannelsResp(c, views))
}

// handleListChannelClaims lists Channel ownership claims.
//
//	@Summary		List Channel ownership claims
//	@Description	Administrator only. List pending or resolved Channel ownership conflicts enriched with affected automation, webhook, and outbox counts.
//	@ID				listChannelClaims
//	@Tags			System
//	@Param			status	query	string	false	"Filter status: pending, resolved, ignored, or all"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[ChannelOwnershipClaimsResp]
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administration required"
//	@Failure		default	{object}	basehttp.Response	"Service or storage failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/channel-claims [get]
func (s *Service) handleListChannelClaims(c *gin.Context) {
	status := c.DefaultQuery("status", model.ClaimStatusPending)
	if status == "all" {
		status = ""
	}
	views, err := s.links.ListClaims(c.Request.Context(), status)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	items := make([]ChannelOwnershipClaimResp, 0, len(views))
	for _, v := range views {
		items = append(items, claimResp(v))
	}
	basehttp.Success(c, ChannelOwnershipClaimsResp{Items: items})
}

// handleResolveChannelClaim resolves a pending Channel ownership claim.
//
//	@Summary		Resolve a Channel ownership claim
//	@Description	Administrator only. Resolve a pending claim with take_over, keep, or ignore using optimistic revision locking.
//	@ID				resolveChannelClaim
//	@Tags			System
//	@Accept			json
//	@Produce		json
//	@Param			id		path		string			true	"Claim ID"
//	@Param			body	body		ResolveClaimReq	true	"Resolution action and revision"
//	@Success		200		{object}	SuccessResp[ChannelOwnershipClaimResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid action"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administration required"
//	@Failure		404		{object}	basehttp.Response	"Claim not found"
//	@Failure		409		{object}	basehttp.Response	"Revision mismatch or takeover prohibited"
//	@Failure		default	{object}	basehttp.Response	"Service or storage failure"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/channel-claims/{id}/resolve [post]
func (s *Service) handleResolveChannelClaim(c *gin.Context) {
	claimID, ok := sourceKey(c, "id")
	if !ok {
		return
	}
	var req ResolveClaimReq
	if !readConfigJSON(c, &req) {
		return
	}
	view, err := s.links.ResolveClaim(c.Request.Context(), claimID, req.Action, req.Revision)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	basehttp.Success(c, claimResp(view))
}
