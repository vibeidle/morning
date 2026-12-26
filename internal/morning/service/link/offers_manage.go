package link

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"maps"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// KeyManager is optionally implemented by KeyVerifier (e.g., apikey.Service) so in-place key updates
// immediately trigger credential change notifications.
type KeyManager interface {
	Get(context.Context, base.APIKeyID) (*model.APIKey, error)
	Update(context.Context, *model.APIKey) (*model.APIKey, error)
}

// channelOfferWire is one catalog offer entry exchanged over PUT/PATCH /offers.
// Unlike route advertisements, catalog offers include ownerOffline channels and are not aged out by 60s TTL.
type channelOfferWire struct {
	ID             base.ChannelID             `json:"id"`
	Permission     uint64                     `json:"permission"`
	Hops           int                        `json:"hops"`
	MorningID      base.MorningID             `json:"morningID"`
	MorningName    string                     `json:"morningName"`
	Type           string                     `json:"type"`
	AccountID      string                     `json:"accountID"`
	SelfID         string                     `json:"selfID,omitempty"`
	Name           string                     `json:"name"`
	DisplayName    string                     `json:"displayName"`
	AvatarURL      string                     `json:"avatarURL"`
	Icon           *channelclient.ChannelIcon `json:"icon,omitempty"`
	Payload        jsontext.Value             `json:"payload,omitzero"`
	HasOwnerBackup bool                       `json:"hasOwnerBackup,omitempty"`
	Online         bool                       `json:"online"`
	OwnerOffline   bool                       `json:"ownerOffline,omitempty"`
	Visited        []base.MorningID           `json:"visited"`
}

func wireChannelIcon(icon *model.ChannelIcon) *channelclient.ChannelIcon {
	if icon == nil {
		return nil
	}
	return &channelclient.ChannelIcon{Name: icon.Name, Path: icon.Path, ViewBox: icon.ViewBox, Mode: icon.Mode}
}

func modelChannelIcon(icon *channelclient.ChannelIcon) *model.ChannelIcon {
	if icon == nil {
		return nil
	}
	return &model.ChannelIcon{Name: icon.Name, Path: icon.Path, ViewBox: icon.ViewBox, Mode: icon.Mode}
}

// SetDirectorySyncTrigger registers a non-blocking callback invoked when a remote Channel
// becomes enabled, comes online, or changes confirmed owner via claim takeover.
func (s *Service) SetDirectorySyncTrigger(fn func(base.ChannelID, bool)) {
	s.mu.Lock()
	s.directorySyncTrigger = fn
	s.mu.Unlock()
}

// SetDirectoryWatermarkTrigger registers a watermark-aware sync callback invoked when upstream
// advertisements report a newer (ownerMorningID, syncEpoch, seq).
func (s *Service) SetDirectoryWatermarkTrigger(fn func(base.ChannelID, base.MorningID, int64, int64)) {
	s.mu.Lock()
	s.directoryWatermarkTrigger = fn
	s.mu.Unlock()
}

// NotifyDirectoryUpdated wakes link advertisement loops so updated L1 watermarks propagate downstream.
func (s *Service) NotifyDirectoryUpdated(_ base.ChannelID) {
	s.mu.Lock()
	if !s.closed && s.advertisementChanged != nil {
		s.notifyAdvertisements()
	}
	s.mu.Unlock()
}

func (s *Service) peerOfferLock(peerID base.MorningID) *sync.Mutex {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.peerOfferMu == nil {
		s.peerOfferMu = make(map[base.MorningID]*sync.Mutex)
	}
	mu := s.peerOfferMu[peerID]
	if mu == nil {
		mu = &sync.Mutex{}
		s.peerOfferMu[peerID] = mu
	}
	return mu
}

func toVisitedStringList(ids []base.MorningID) sqltype.StringList {
	out := make(sqltype.StringList, 0, len(ids))
	for _, id := range ids {
		if id != "" {
			out = append(out, string(id))
		}
	}
	return out
}

func fromVisitedStringList(raw sqltype.StringList) []base.MorningID {
	out := make([]base.MorningID, 0, len(raw))
	for _, s := range raw {
		if id := base.MorningID(s); id.Validate() == nil {
			out = append(out, id)
		}
	}
	return out
}

func (s *Service) notifySubscriptions() {
	s.subGen++
	if s.subscriptionChanged != nil {
		close(s.subscriptionChanged)
	}
	s.subscriptionChanged = make(chan struct{})
}

func (s *Service) applyPeerSubscribed(c *connection, gen uint64, channels []base.ChannelID) {
	if c == nil {
		return
	}
	set := make(map[base.ChannelID]bool, len(channels))
	for _, chID := range channels {
		if chID.Validate() == nil {
			set[chID] = true
		}
	}
	s.mu.Lock()
	if gen == 0 || gen >= c.peerSubscribedGen {
		c.peerSubscribed = set
		c.peerSubscribedKnown = true
		if gen > c.peerSubscribedGen {
			c.peerSubscribedGen = gen
		}
	}
	s.mu.Unlock()
}

// PeerSubscribed reports whether any live connection to peerID has acknowledged a subscription for channelID.
func (s *Service) PeerSubscribed(peerID base.MorningID, channelID base.ChannelID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	for _, c := range []*connection{s.outbound[peerID], s.inbound[peerID]} {
		if c.connected() && c.peerSubscribedKnown && c.peerSubscribed[channelID] {
			return true
		}
	}
	return false
}

func (s *Service) isChannelCurrentlyOnline(id base.ChannelID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.connections() {
		if !s.live(c) {
			continue
		}
		for _, row := range c.advertised {
			if row.Channel.ID == id && row.Online && s.valid(row) {
				if owner, ok := s.confirmedOwners[id]; ok && owner != row.Channel.MorningID {
					continue
				}
				return true
			}
		}
	}
	return false
}

// catalogOffersPayload builds the complete catalog offer snapshot for neighbour.
// Local channels plus enabled remote channels (both live and owner-offline) are included,
// carrying visited lists for loop prevention.
func (s *Service) catalogOffersPayload(ctx context.Context, principal *auth.Principal, neighbour base.MorningID) ([]byte, error) {
	localRows, err := s.fetchLocalAdvertisements(ctx, principal)
	if err != nil {
		return nil, err
	}
	return s.catalogOffersPayloadWithLocal(ctx, principal, neighbour, localRows)
}

func (s *Service) catalogOffersPayloadWithLocal(ctx context.Context, principal *auth.Principal, neighbour base.MorningID, localRows []model.RemoteChannel) ([]byte, error) {
	return s.catalogOffersPayloadWithLocalForPeer(ctx, principal, neighbour, localRows, true)
}

func (s *Service) catalogOffersPayloadWithLocalForPeer(ctx context.Context, principal *auth.Principal, neighbour base.MorningID, localRows []model.RemoteChannel, includeIcon bool) ([]byte, error) {
	local, err := s.store.Morning(ctx)
	if err != nil {
		return nil, err
	}
	byID := make(map[base.ChannelID]channelOfferWire)

	seenLocal := make(map[base.ChannelID]bool, len(localRows))
	for _, item := range localRows {
		row := item.Channel
		seenLocal[row.ID] = true
		id := string(row.ID)
		if !principal.CanReadChannel(id) {
			continue
		}
		perm := permissionRead
		if principal.CanWriteChannel(id) {
			perm = permissionAll
		}
		if !principal.IsAdmin() && principal.Kind != auth.InstanceLink {
			hasUsableTool := false
			for _, t := range item.Tools {
				if t.ReadOnly || perm&permissionWrite != 0 {
					hasUsableTool = true
					break
				}
			}
			if !hasUsableTool {
				continue
			}
		}
		var wireIcon *channelclient.ChannelIcon
		if includeIcon {
			icon, _ := row.DecodeIcon()
			wireIcon = wireChannelIcon(icon)
		}
		byID[row.ID] = channelOfferWire{
			ID:             row.ID,
			Permission:     perm,
			Hops:           0,
			MorningID:      row.MorningID,
			MorningName:    local.Name,
			Type:           row.ChannelType,
			AccountID:      row.AccountID,
			SelfID:         row.SelfID,
			Name:           row.Name,
			DisplayName:    row.DisplayName,
			AvatarURL:      row.AvatarURL,
			Icon:           wireIcon,
			Payload:        row.Payload.Bytes(),
			HasOwnerBackup: item.HasOwnerBackup,
			Online:         item.Online,
			OwnerOffline:   false,
			Visited:        []base.MorningID{local.ID},
		}
	}
	if allChannels, err := s.store.AllChannels(ctx); err == nil {
		for _, row := range allChannels {
			if row.MorningID != local.ID {
				continue
			}
			if seenLocal[row.ID] {
				continue
			}
			id := string(row.ID)
			if !principal.CanReadChannel(id) {
				continue
			}
			if !principal.IsAdmin() && principal.Kind != auth.InstanceLink && len(bytes.TrimSpace(row.ToolsSnapshot.Bytes())) <= 2 {
				continue
			}
			perm := permissionRead
			if principal.CanWriteChannel(id) {
				perm = permissionAll
			}
			var wireIcon *channelclient.ChannelIcon
			if includeIcon {
				icon, _ := row.DecodeIcon()
				wireIcon = wireChannelIcon(icon)
			}
			byID[row.ID] = channelOfferWire{
				ID:             row.ID,
				Permission:     perm,
				Hops:           0,
				MorningID:      row.MorningID,
				MorningName:    local.Name,
				Type:           row.ChannelType,
				AccountID:      row.AccountID,
				SelfID:         row.SelfID,
				Name:           row.Name,
				DisplayName:    row.DisplayName,
				AvatarURL:      row.AvatarURL,
				Icon:           wireIcon,
				Payload:        row.Payload.Bytes(),
				HasOwnerBackup: row.HasOwnerBackup,
				Online:         false,
				OwnerOffline:   false,
				Visited:        []base.MorningID{local.ID},
			}
		}
	}

	if principal.Kind != auth.InstanceLink {
		enablements, err := s.store.AllChannelEnablements(ctx)
		if err != nil {
			return nil, err
		}
		s.mu.Lock()
		for _, c := range s.connections() {
			if c.row.ID == neighbour || !s.live(c) {
				continue
			}
			for _, e := range c.advertised {
				if !s.valid(e) {
					continue
				}
				if owner, ok := s.confirmedOwners[e.Channel.ID]; ok && owner != e.Channel.MorningID {
					continue
				}
				if enablements[e.Channel.ID] != model.ChannelEnablementEnabled {
					continue
				}
				if e.Channel.MorningID == neighbour {
					continue
				}
				chIDStr := string(e.Channel.ID)
				if !principal.CanReadChannel(chIDStr) {
					continue
				}
				grant := permissionRead
				if principal.CanWriteChannel(chIDStr) {
					grant = permissionAll
				}
				perm := e.Permission & grant
				if perm == 0 {
					continue
				}
				baseVisited := e.Visited
				if len(baseVisited) == 0 {
					baseVisited = dedupeMornings(e.Channel.MorningID, c.row.ID)
				}
				if slices.Contains(baseVisited, neighbour) {
					continue
				}
				visited := dedupeMornings(append(slices.Clone(baseVisited), local.ID)...)
				var wireIcon *channelclient.ChannelIcon
				if includeIcon {
					icon, _ := e.Channel.DecodeIcon()
					wireIcon = wireChannelIcon(icon)
				}
				cand := channelOfferWire{
					ID:             e.Channel.ID,
					Permission:     perm,
					Hops:           e.Degree,
					MorningID:      e.Channel.MorningID,
					MorningName:    e.MorningName,
					Type:           e.Channel.ChannelType,
					AccountID:      e.Channel.AccountID,
					SelfID:         e.Channel.SelfID,
					Name:           e.Channel.Name,
					DisplayName:    e.Channel.DisplayName,
					AvatarURL:      e.Channel.AvatarURL,
					Icon:           wireIcon,
					Payload:        e.Channel.Payload.Bytes(),
					HasOwnerBackup: e.HasOwnerBackup,
					Online:         e.Online,
					OwnerOffline:   false,
					Visited:        visited,
				}
				if prev, exists := byID[e.Channel.ID]; !exists || betterOfferWire(cand, prev) {
					byID[e.Channel.ID] = cand
				}
			}
		}
		s.mu.Unlock()

		persistedOffers, err := s.store.AllActivePeerChannelOffers(ctx)
		if err == nil {
			for _, po := range persistedOffers {
				if po.PeerDeviceID == neighbour || po.OriginMorningID == neighbour || po.OriginMorningID == local.ID {
					continue
				}
				if enablements[po.ChannelID] != model.ChannelEnablementEnabled {
					continue
				}
				if _, alreadyLive := byID[po.ChannelID]; alreadyLive {
					continue
				}
				chIDStr := string(po.ChannelID)
				if !principal.CanReadChannel(chIDStr) {
					continue
				}
				grant := permissionRead
				if principal.CanWriteChannel(chIDStr) {
					grant = permissionAll
				}
				perm := po.Permission & grant
				if perm == 0 {
					continue
				}
				baseVisited := fromVisitedStringList(po.Visited)
				if len(baseVisited) == 0 {
					baseVisited = dedupeMornings(po.OriginMorningID, po.PeerDeviceID)
				}
				if slices.Contains(baseVisited, neighbour) {
					continue
				}
				visited := dedupeMornings(append(slices.Clone(baseVisited), local.ID)...)
				var wireIcon *channelclient.ChannelIcon
				if includeIcon {
					icon, _ := po.DecodeIcon()
					wireIcon = wireChannelIcon(icon)
				}
				byID[po.ChannelID] = channelOfferWire{
					ID:             po.ChannelID,
					Permission:     perm,
					Hops:           po.Hops,
					MorningID:      po.OriginMorningID,
					MorningName:    po.OriginMorningName,
					Type:           po.ChannelType,
					AccountID:      po.AccountID,
					SelfID:         po.SelfID,
					Name:           po.Name,
					DisplayName:    po.DisplayName,
					AvatarURL:      po.AvatarURL,
					Icon:           wireIcon,
					Payload:        po.Payload.Bytes(),
					HasOwnerBackup: po.HasOwnerBackup,
					Online:         false,
					OwnerOffline:   true,
					Visited:        visited,
				}
			}
		}
	}

	items := slices.Collect(maps.Values(byID))
	slices.SortFunc(items, func(a, b channelOfferWire) int { return cmp.Compare(a.ID, b.ID) })
	return json.Marshal(struct {
		Items []channelOfferWire `json:"items"`
	}{Items: items})
}

func dedupeMornings(ids ...base.MorningID) []base.MorningID {
	out := make([]base.MorningID, 0, len(ids))
	for _, id := range ids {
		if id == "" || slices.Contains(out, id) {
			continue
		}
		out = append(out, id)
	}
	return out
}

func betterOfferWire(a, b channelOfferWire) bool {
	if a.Online != b.Online {
		return a.Online
	}
	if a.OwnerOffline != b.OwnerOffline {
		return !a.OwnerOffline
	}
	if a.Permission != b.Permission {
		return a.Permission > b.Permission
	}
	return a.Hops < b.Hops
}

func pushOffersSnapshot(ctx context.Context, client *http.Client, previous, current []byte, full bool) error {
	if full || previous == nil {
		return pushOffersState(ctx, client, http.MethodPut, current)
	}
	var old, next struct {
		Items []channelOfferWire `json:"items"`
	}
	if err := json.Unmarshal(previous, &old); err != nil {
		return err
	}
	if err := json.Unmarshal(current, &next); err != nil {
		return err
	}
	before := make(map[base.ChannelID]channelOfferWire, len(old.Items))
	after := make(map[base.ChannelID]channelOfferWire, len(next.Items))
	for _, item := range old.Items {
		before[item.ID] = item
	}
	for _, item := range next.Items {
		after[item.ID] = item
	}
	changed := make(map[base.ChannelID]bool)
	for id, item := range before {
		if !reflect.DeepEqual(item, after[id]) {
			changed[id] = true
		}
	}
	for id, item := range after {
		if !reflect.DeepEqual(item, before[id]) {
			changed[id] = true
		}
	}
	if len(changed) == 0 {
		return nil
	}
	delta := struct {
		Items    []channelOfferWire `json:"items"`
		Channels []base.ChannelID   `json:"channels"`
	}{Items: []channelOfferWire{}, Channels: slices.Sorted(maps.Keys(changed))}
	for _, item := range next.Items {
		if changed[item.ID] {
			delta.Items = append(delta.Items, item)
		}
	}
	raw, err := json.Marshal(delta)
	if err != nil {
		return err
	}
	return pushOffersState(ctx, client, http.MethodPatch, raw)
}

func pushOffersState(ctx context.Context, client *http.Client, method string, data []byte) error {
	req, err := http.NewRequestWithContext(ctx, method, "http://link/offers", bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	response, err := client.Do(req)
	if err != nil {
		return errors.ErrUnavailable.New("Cannot push Channel catalog offers.")
	}
	drainResponseBody(response.Body)
	if response.StatusCode == http.StatusForbidden {
		return errors.ErrPermissionDenied.New("Remote refused offers (HTTP 403): morning access is required.")
	}
	if response.StatusCode != http.StatusNoContent && response.StatusCode != http.StatusOK {
		return errors.ErrUnavailable.New("Remote refused Channel catalog offers.")
	}
	return nil
}

// receiveOffers handles PUT/PATCH /offers, rejecting looped offers whose visited list contains local.ID,
// merging both directions for the same peer device, persisting to peer_channel_offers, and applying new_channel_policy.
func (s *Service) receiveOffers(w http.ResponseWriter, r *http.Request, c *connection, inbound bool) {
	var input struct {
		Items    *[]channelOfferWire `json:"items"`
		Channels []base.ChannelID    `json:"channels,omitempty"`
	}
	if !isJSONContentType(r) || json.UnmarshalRead(http.MaxBytesReader(w, r.Body, 16<<20), &input, json.RejectUnknownMembers(true)) != nil || input.Items == nil {
		http.Error(w, "Invalid catalog offers", http.StatusBadRequest)
		return
	}
	changed := map[base.ChannelID]bool{}
	if r.Method == http.MethodPatch {
		if len(input.Channels) == 0 {
			http.Error(w, "Missing changed Channels", http.StatusBadRequest)
			return
		}
		for _, id := range input.Channels {
			if id.Validate() != nil || changed[id] {
				http.Error(w, "Invalid changed Channels", http.StatusBadRequest)
				return
			}
			changed[id] = true
		}
	} else if len(input.Channels) != 0 {
		http.Error(w, "Unexpected changed Channels", http.StatusBadRequest)
		return
	}
	local, err := s.identity(r.Context())
	if err != nil {
		http.Error(w, "Cannot read local identity", http.StatusInternalServerError)
		return
	}
	if inbound {
		key, err := s.requestKey(r.Context(), c)
		if err != nil || !key.Admin && !key.MorningAccess {
			s.recordPendingShareRequest(r.Context(), c.row.ID, *input.Items)
			http.Error(w, "Morning access is required for sharing", http.StatusForbidden)
			return
		}
		_ = s.store.SetPendingShareRequest(r.Context(), c.row.ID, nil)
	}

	now := time.Now().UTC()
	incomingOffers := make([]model.PeerChannelOffer, 0, len(*input.Items))
	for _, item := range *input.Items {
		if err := base.ValidateObject(item.Payload); err != nil {
			http.Error(w, "Invalid offer payload", http.StatusBadRequest)
			return
		}
		payload, err := model.ParsePayload(item.Payload)
		if err != nil {
			http.Error(w, "Invalid offer payload", http.StatusBadRequest)
			return
		}
		iconJSON, err := model.EncodeChannelIcon(modelChannelIcon(item.Icon))
		if err != nil {
			http.Error(w, "Invalid offer icon", http.StatusBadRequest)
			return
		}
		if r.Method == http.MethodPatch && !changed[item.ID] || item.ID.Validate() != nil || item.MorningID.Validate() != nil || !model.ValidReferenceName(item.MorningName) || item.Hops < 0 || (item.Permission != permissionRead && item.Permission != permissionAll) || !model.ValidReferenceName(item.Name) || item.Type == "" || item.Type == "morning" {
			http.Error(w, "Invalid catalog offer", http.StatusBadRequest)
			return
		}
		if item.MorningID == local.ID || slices.Contains(item.Visited, local.ID) {
			continue
		}
		storedVisited := dedupeMornings(append(slices.Clone(item.Visited), c.row.ID)...)
		incomingOffers = append(incomingOffers, model.PeerChannelOffer{
			PeerDeviceID:      c.row.ID,
			ChannelID:         item.ID,
			OriginMorningID:   item.MorningID,
			OriginMorningName: item.MorningName,
			ChannelType:       item.Type,
			Name:              item.Name,
			DisplayName:       item.DisplayName,
			AvatarURL:         item.AvatarURL,
			IconJSON:          iconJSON,
			SelfID:            item.SelfID,
			AccountID:         item.AccountID,
			Payload:           payload,
			HasOwnerBackup:    item.HasOwnerBackup,
			Permission:        item.Permission,
			Online:            item.Online,
			OwnerOffline:      item.OwnerOffline,
			Hops:              item.Hops + 1,
			Visited:           toVisitedStringList(storedVisited),
			FirstSeenAt:       now,
			LastSeenAt:        now,
		})
	}

	peerLock := s.peerOfferLock(c.row.ID)
	peerLock.Lock()
	defer peerLock.Unlock()

	c.opMu.Lock()
	defer c.opMu.Unlock()

	s.mu.Lock()
	if r.Context().Err() != nil || c.ctx.Err() != nil || s.removing[c.row.ID] != nil {
		s.mu.Unlock()
		http.Error(w, "Link closed", http.StatusServiceUnavailable)
		return
	}
	prevMerged := s.mergePeerOffersLocked(c.row.ID)
	if r.Method == http.MethodPatch {
		next := make([]model.PeerChannelOffer, 0, len(c.offers)+len(incomingOffers))
		for _, prev := range c.offers {
			if !changed[prev.ChannelID] {
				next = append(next, prev)
			}
		}
		next = append(next, incomingOffers...)
		c.offers = next
	} else {
		c.offers = incomingOffers
	}
	merged := s.mergePeerOffersLocked(c.row.ID)
	offersChanged := !peerOffersEqual(prevMerged, merged)
	s.mu.Unlock()

	if err := s.store.UpsertPeerChannelOffers(r.Context(), c.row.ID, merged, true, nil); err != nil {
		s.logFailure(r.Context(), err)
		http.Error(w, "Cannot persist catalog offers", http.StatusInternalServerError)
		return
	}

	var autoEnabledIDs []base.ChannelID
	if peer, pErr := s.store.MorningByID(r.Context(), c.row.ID); pErr == nil && peer.NewChannelPolicy == model.NewChannelPolicyEnable {
		for _, offer := range merged {
			if changed, err := s.store.AutoEnableUndecidedChannel(r.Context(), offer.ChannelID); err == nil && changed {
				s.materializeEnabledOffer(r.Context(), c.row.ID, offer)
				autoEnabledIDs = append(autoEnabledIDs, offer.ChannelID)
			}
		}
		if len(autoEnabledIDs) > 0 {
			_ = s.store.MarkPeerChannelOffersSeen(r.Context(), c.row.ID, autoEnabledIDs)
		}
	}
	var trigger func(base.ChannelID, bool)
	if len(autoEnabledIDs) > 0 || offersChanged {
		s.mu.Lock()
		if len(autoEnabledIDs) > 0 {
			s.notifySubscriptions()
			trigger = s.directorySyncTrigger
		}
		s.notifyAdvertisements()
		s.mu.Unlock()
		if len(autoEnabledIDs) > 0 {
			s.syncStatuses()
		}
		s.publishRemoteUpdated(c.row.ID, "offers_updated")
	}
	if trigger != nil {
		for _, chID := range autoEnabledIDs {
			trigger(chID, false)
		}
	}

	w.WriteHeader(http.StatusNoContent)
}

func (s *Service) recordPendingShareRequest(ctx context.Context, peerID base.MorningID, items []channelOfferWire) {
	if len(items) == 0 {
		_ = s.store.SetPendingShareRequest(ctx, peerID, nil)
		return
	}
	channels := make([]model.PendingShareChannel, 0, len(items))
	for _, item := range items {
		if item.ID.Validate() != nil || item.Type == "" || item.Type == "morning" {
			continue
		}
		perm := "read_only"
		if item.Permission&permissionWrite != 0 {
			perm = "read_write"
		}
		channels = append(channels, model.PendingShareChannel{
			ChannelID:   item.ID,
			Name:        item.Name,
			DisplayName: item.DisplayName,
			ChannelType: item.Type,
			Permission:  perm,
		})
	}
	if len(channels) == 0 {
		_ = s.store.SetPendingShareRequest(ctx, peerID, nil)
		return
	}
	slices.SortFunc(channels, func(a, b model.PendingShareChannel) int { return cmp.Compare(a.ChannelID, b.ChannelID) })
	var b strings.Builder
	for _, ch := range channels {
		b.WriteString(string(ch.ChannelID))
		b.WriteByte(':')
		b.WriteString(ch.Permission)
		b.WriteByte('|')
	}
	sum := sha256.Sum256([]byte(b.String()))
	digest := hex.EncodeToString(sum[:8])
	if peer, err := s.store.MorningByID(ctx, peerID); err == nil && !peer.PendingShareRequest.IsSQLNull() && len(peer.PendingShareRequest.Bytes()) > 0 {
		if existing, decErr := peer.PendingShareRequest.Decode[model.PendingShareRequest](); decErr == nil {
			if existing.Dismissed && existing.Digest == digest {
				return
			}
		}
	}
	_ = s.store.SetPendingShareRequest(ctx, peerID, &model.PendingShareRequest{
		Channels:    channels,
		Count:       len(channels),
		RequestedAt: time.Now().UTC(),
		Digest:      digest,
	})
	s.publishRemoteUpdated(peerID, "share_request")
}

func (s *Service) materializeEnabledOffer(ctx context.Context, peerID base.MorningID, offer model.PeerChannelOffer) {
	if _, chErr := s.store.Channel(ctx, string(offer.ChannelID)); !errors.Is(chErr, errors.ErrNotFound) {
		return
	}
	res, saveErr := s.store.SaveRemoteChannelsV2(ctx, peerID, []model.RemoteChannel{{
		Channel: model.Channel{
			ID:             offer.ChannelID,
			MorningID:      offer.OriginMorningID,
			ChannelType:    offer.ChannelType,
			AccountID:      offer.AccountID,
			SelfID:         offer.SelfID,
			Name:           offer.Name,
			DisplayName:    offer.DisplayName,
			AvatarURL:      offer.AvatarURL,
			IconJSON:       offer.IconJSON,
			Payload:        offer.Payload,
			HasOwnerBackup: offer.HasOwnerBackup,
		},
		MorningName:    offer.OriginMorningName,
		HasOwnerBackup: offer.HasOwnerBackup,
	}}, s.isChannelCurrentlyOnline)
	if saveErr == nil && res.Statuses[offer.ChannelID] == model.LinkChannelStatusAccepted {
		s.mu.Lock()
		if s.confirmedOwners == nil {
			s.confirmedOwners = make(map[base.ChannelID]base.MorningID)
		}
		s.confirmedOwners[offer.ChannelID] = offer.OriginMorningID
		s.mu.Unlock()
	}
}

func peerOffersEqual(a, b []model.PeerChannelOffer) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		x, y := a[i], b[i]
		if x.ChannelID != y.ChannelID ||
			x.OriginMorningID != y.OriginMorningID ||
			x.OriginMorningName != y.OriginMorningName ||
			x.ChannelType != y.ChannelType ||
			x.Name != y.Name ||
			x.DisplayName != y.DisplayName ||
			x.AvatarURL != y.AvatarURL ||
			x.SelfID != y.SelfID ||
			x.AccountID != y.AccountID ||
			x.HasOwnerBackup != y.HasOwnerBackup ||
			x.Permission != y.Permission ||
			x.Online != y.Online ||
			x.OwnerOffline != y.OwnerOffline ||
			x.Hops != y.Hops ||
			!slices.Equal(x.Visited, y.Visited) ||
			!bytes.Equal(bytes.TrimSpace(x.IconJSON.Bytes()), bytes.TrimSpace(y.IconJSON.Bytes())) ||
			!bytes.Equal(bytes.TrimSpace(x.Payload.Bytes()), bytes.TrimSpace(y.Payload.Bytes())) {
			return false
		}
	}
	return true
}

// mergePeerOffersLocked merges offers across outbound and inbound connections for the same peer device.
func (s *Service) mergePeerOffersLocked(peerID base.MorningID) []model.PeerChannelOffer {
	byID := make(map[base.ChannelID]model.PeerChannelOffer)
	for _, conn := range []*connection{s.outbound[peerID], s.inbound[peerID]} {
		if conn == nil {
			continue
		}
		for _, o := range conn.offers {
			prev, exists := byID[o.ChannelID]
			if !exists {
				byID[o.ChannelID] = o
				continue
			}
			combined := prev
			if o.Online && !prev.Online || (!o.OwnerOffline && prev.OwnerOffline) || o.Hops < prev.Hops {
				combined = o
			}
			combined.Permission = prev.Permission | o.Permission
			combined.Online = prev.Online || o.Online
			combined.OwnerOffline = prev.OwnerOffline && o.OwnerOffline
			combined.HasOwnerBackup = prev.HasOwnerBackup || o.HasOwnerBackup
			combined.Hops = min(prev.Hops, o.Hops)
			byID[o.ChannelID] = combined
		}
	}
	out := slices.Collect(maps.Values(byID))
	slices.SortFunc(out, func(a, b model.PeerChannelOffer) int { return cmp.Compare(a.ChannelID, b.ChannelID) })
	return out
}

// syncSubscriptions pushes the locally enabled remote channel ID set so the upstream peer
// only forwards events for enabled channels.
func (s *Service) syncSubscriptions(ctx context.Context, _ *connection, client *http.Client, last []byte) ([]byte, error) {
	readCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	s.mu.Lock()
	gen := s.subGen + 1
	s.mu.Unlock()
	enablements, err := s.store.AllChannelEnablements(readCtx)
	if err != nil {
		return last, err
	}
	enabled := make([]base.ChannelID, 0, len(enablements))
	for chID, state := range enablements {
		if state == model.ChannelEnablementEnabled {
			enabled = append(enabled, chID)
		}
	}
	slices.Sort(enabled)
	fingerprint, err := json.Marshal(enabled)
	if err != nil {
		return last, err
	}
	if last != nil && bytes.Equal(fingerprint, last) {
		return last, nil
	}
	data, err := json.Marshal(struct {
		Channels []base.ChannelID `json:"channels"`
		Gen      uint64           `json:"gen,omitempty"`
	}{Channels: enabled, Gen: gen})
	if err != nil {
		return last, err
	}
	req, err := http.NewRequestWithContext(readCtx, http.MethodPut, "http://link/subscriptions", bytes.NewReader(data))
	if err != nil {
		return last, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return last, err
	}
	drainResponseBody(resp.Body)
	if resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusOK {
		return last, errors.ErrUnavailable.New("Peer refused subscription update.")
	}
	return fingerprint, nil
}

func (s *Service) receiveSubscriptions(w http.ResponseWriter, r *http.Request, c *connection) {
	var body struct {
		Channels []base.ChannelID `json:"channels"`
		Gen      uint64           `json:"gen,omitempty"`
	}
	if !isJSONContentType(r) || json.UnmarshalRead(http.MaxBytesReader(w, r.Body, 1<<20), &body, json.RejectUnknownMembers(true)) != nil {
		http.Error(w, "Invalid subscriptions", http.StatusBadRequest)
		return
	}
	for _, chID := range body.Channels {
		if chID.Validate() != nil {
			http.Error(w, "Invalid channel ID in subscriptions", http.StatusBadRequest)
			return
		}
	}
	s.applyPeerSubscribed(c, body.Gen, body.Channels)
	w.WriteHeader(http.StatusNoContent)
}

func pushPeerState(ctx context.Context, client *http.Client, acceptsShares bool) error {
	data, err := json.Marshal(struct {
		AcceptsShares bool `json:"acceptsShares"`
	}{AcceptsShares: acceptsShares})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, "http://link/peer-state", bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	drainResponseBody(resp.Body)
	if resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusOK {
		return errors.ErrUnavailable.New("Peer refused peer-state update.")
	}
	return nil
}

func pushPeerChannelStatuses(ctx context.Context, client *http.Client, statuses map[base.ChannelID]string) error {
	if len(statuses) == 0 {
		return nil
	}
	data, err := json.Marshal(struct {
		ChannelStatuses map[base.ChannelID]string `json:"channelStatuses"`
	}{ChannelStatuses: statuses})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, "http://link/peer-state", bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	drainResponseBody(resp.Body)
	if resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusOK {
		return errors.ErrUnavailable.New("Peer refused channel-status update.")
	}
	return nil
}

func (s *Service) receivePeerState(w http.ResponseWriter, r *http.Request, c *connection) {
	var body struct {
		AcceptsShares   *bool                     `json:"acceptsShares,omitempty"`
		ChannelStatuses map[base.ChannelID]string `json:"channelStatuses,omitempty"`
	}
	if !isJSONContentType(r) || json.UnmarshalRead(http.MaxBytesReader(w, r.Body, 1<<20), &body, json.RejectUnknownMembers(true)) != nil || (body.AcceptsShares == nil && len(body.ChannelStatuses) == 0) {
		http.Error(w, "Invalid peer state", http.StatusBadRequest)
		return
	}
	for chID, st := range body.ChannelStatuses {
		if chID.Validate() != nil || (st != model.LinkChannelStatusAccepted && st != model.LinkChannelStatusPending && st != model.LinkChannelStatusRefused) {
			http.Error(w, "Invalid channel status in peer state", http.StatusBadRequest)
			return
		}
	}
	s.mu.Lock()
	peerStateChanged := false
	if body.AcceptsShares != nil {
		v := *body.AcceptsShares
		changed := c.peerAcceptsShares == nil || *c.peerAcceptsShares != v
		c.peerAcceptsShares = &v
		if changed {
			peerStateChanged = true
			if v {
				s.notifyAdvertisements()
			}
		}
	}
	if len(body.ChannelStatuses) > 0 {
		if c.peerShareStatuses == nil {
			c.peerShareStatuses = make(map[base.ChannelID]string, len(body.ChannelStatuses))
		}
		needReadvertise := false
		for chID, st := range body.ChannelStatuses {
			if c.peerShareStatuses[chID] != st {
				c.peerShareStatuses[chID] = st
				peerStateChanged = true
				if st == model.LinkChannelStatusAccepted {
					needReadvertise = true
				}
			}
		}
		if needReadvertise {
			s.notifyAdvertisements()
		}
	}
	s.mu.Unlock()
	if peerStateChanged {
		s.publishRemoteUpdated(c.row.ID, "peer_state")
	}
	w.WriteHeader(http.StatusNoContent)
}

type peerKeyModeInfo struct {
	mode         string
	otherDevices []model.MorningSummary
}

func (s *Service) loadKeyModes(ctx context.Context, directPeers []model.Morning) map[base.MorningID]peerKeyModeInfo {
	out := make(map[base.MorningID]peerKeyModeInfo, len(directPeers))
	peersByKey := make(map[base.APIKeyID][]model.Morning)
	for _, p := range directPeers {
		if p.Accessor != "" {
			peersByKey[p.Accessor] = append(peersByKey[p.Accessor], p)
		}
	}
	for _, p := range directPeers {
		if p.Accessor == "" {
			out[p.ID] = peerKeyModeInfo{mode: model.RemoteKeyModeNone}
			continue
		}
		key, err := s.store.APIKey(ctx, p.Accessor)
		if err != nil {
			out[p.ID] = peerKeyModeInfo{mode: model.RemoteKeyModeNone}
			continue
		}
		var others []model.MorningSummary
		for _, other := range peersByKey[key.ID] {
			if other.ID != p.ID {
				others = append(others, model.MorningSummary{ID: other.ID, Name: other.Name})
			}
		}
		mode := model.RemoteKeyModeDedicated
		switch {
		case key.ReadOnly:
			mode = model.RemoteKeyModeReadOnly
		case key.Admin:
			mode = model.RemoteKeyModeAdmin
		case len(others) > 0:
			mode = model.RemoteKeyModeShared
		}
		out[p.ID] = peerKeyModeInfo{mode: mode, otherDevices: others}
	}
	return out
}

// GetRemote resolves a direct remote device by ID, alias, or name and returns its live link view.
func (s *Service) GetRemote(ctx context.Context, ref string) (model.InstanceLink, error) {
	row, err := s.resolve(ctx, ref)
	if err != nil {
		return model.InstanceLink{}, err
	}
	if row.Local || !row.DirectLink {
		return model.InstanceLink{}, errors.ErrNotFound
	}
	return s.get(ctx, row.ID)
}

// Disconnect persists a pause on the specified direction ("outbound", "inbound", or "both") and closes live sessions.
func (s *Service) Disconnect(ctx context.Context, ref, direction string) (model.InstanceLink, error) {
	if direction == "" {
		direction = "both"
	}
	if direction != "outbound" && direction != "inbound" && direction != "both" {
		return model.InstanceLink{}, errors.ErrInvalidArgument.New("Direction must be outbound, inbound, or both.")
	}
	s.manage.Lock()
	defer s.manage.Unlock()
	row, err := s.resolve(ctx, ref)
	if err != nil {
		return model.InstanceLink{}, err
	}
	if row.Local || !row.DirectLink {
		return model.InstanceLink{}, errors.ErrInvalidArgument.New("Only direct remote devices can be disconnected.")
	}
	if err := s.store.SetRemotePaused(ctx, row.ID, direction, true); err != nil {
		return model.InstanceLink{}, err
	}

	var outConn, inConn *connection
	s.mu.Lock()
	if direction == "outbound" || direction == "both" {
		outConn = s.outbound[row.ID]
		if outConn != nil {
			outConn.cancel()
		}
	}
	if direction == "inbound" || direction == "both" {
		inConn = s.inbound[row.ID]
		if inConn != nil {
			inConn.cancel()
		}
	}
	s.mu.Unlock()

	if outConn != nil {
		<-outConn.done
		s.mu.Lock()
		if s.outbound[row.ID] == outConn {
			delete(s.outbound, row.ID)
		}
		s.mu.Unlock()
	}
	if inConn != nil {
		<-inConn.done
	}
	s.mu.Lock()
	s.notifyAdvertisements()
	s.mu.Unlock()
	s.syncStatuses()
	s.publishRemoteUpdated(row.ID, "disconnected")
	return s.get(ctx, row.ID)
}

// Connect clears persisted pause on the specified direction ("outbound", "inbound", or "both") and resumes outbound dialing if configured.
func (s *Service) Connect(ctx context.Context, ref, direction string) (model.InstanceLink, error) {
	if direction == "" {
		direction = "both"
	}
	if direction != "outbound" && direction != "inbound" && direction != "both" {
		return model.InstanceLink{}, errors.ErrInvalidArgument.New("Direction must be outbound, inbound, or both.")
	}
	s.manage.Lock()
	defer s.manage.Unlock()
	row, err := s.resolve(ctx, ref)
	if err != nil {
		return model.InstanceLink{}, err
	}
	if row.Local || !row.DirectLink {
		return model.InstanceLink{}, errors.ErrInvalidArgument.New("Only direct remote devices can be connected.")
	}
	if err := s.store.SetRemotePaused(ctx, row.ID, direction, false); err != nil {
		return model.InstanceLink{}, err
	}
	updated, err := s.store.MorningByID(ctx, row.ID)
	if err != nil {
		return model.InstanceLink{}, err
	}
	if (direction == "outbound" || direction == "both") && updated.URL != "" && updated.Enabled && !updated.OutboundPaused {
		s.mu.Lock()
		if !s.closed && s.ctx != nil && s.ctx.Err() == nil {
			if existing := s.outbound[updated.ID]; existing.exited() {
				s.startOutbound(updated, nil)
			}
		}
		s.mu.Unlock()
	}
	return s.get(ctx, row.ID)
}

type probedRemoteChannel struct {
	ID          base.ChannelID `json:"id"`
	Name        string         `json:"name"`
	DisplayName string         `json:"displayName"`
	Type        string         `json:"type"`
	SelfID      string         `json:"selfID"`
	Online      bool           `json:"online"`
}

func probeReplacementDeviceChannels(ctx context.Context, baseURL, key string) ([]probedRemoteChannel, error) {
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	transport := &http.Transport{MaxResponseHeaderBytes: 16 << 10}
	defer transport.CloseIdleConnections()
	client := &http.Client{
		Transport:     transport,
		Timeout:       5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}

	const maxPageBytes = 4 << 20
	const maxPages = 200

	var all []probedRemoteChannel
	after := ""
	completed := false
	for range maxPages {
		endpoint := baseURL + "/api/v1/channels?limit=500"
		if after != "" {
			endpoint += "&after=" + url.QueryEscape(after)
		}
		req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, endpoint, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+key)
		resp, err := client.Do(req)
		if err != nil {
			return nil, errors.ErrUnavailable.Wrap(err, "Failed to reach replacement device.")
		}
		if resp.StatusCode == http.StatusUnauthorized {
			drainResponseBody(resp.Body)
			return nil, errors.ErrUnauthenticated.New("Replacement device rejected the API key.")
		}
		if resp.StatusCode == http.StatusForbidden {
			drainResponseBody(resp.Body)
			return nil, errors.ErrPermissionDenied.New("Replacement device denied channel listing.")
		}
		if resp.StatusCode != http.StatusOK {
			drainResponseBody(resp.Body)
			return nil, errors.ErrUnavailable.New("Failed to list replacement device channels.")
		}
		raw, readErr := io.ReadAll(io.LimitReader(resp.Body, maxPageBytes+1))
		_ = resp.Body.Close()
		if readErr != nil || len(raw) > maxPageBytes {
			return nil, errors.ErrUnavailable.New("Replacement device channel response exceeded limit or was interrupted.")
		}
		var env struct {
			Data struct {
				Items      []probedRemoteChannel `json:"items"`
				Pagination struct {
					HasMoreAfter bool   `json:"has_more_after"`
					AfterCursor  string `json:"after_cursor"`
				} `json:"pagination"`
			} `json:"data"`
		}
		if err := json.Unmarshal(raw, &env); err != nil {
			return nil, errors.ErrUnavailable.Wrap(err, "Failed to decode replacement device channels.")
		}
		all = append(all, env.Data.Items...)
		if !env.Data.Pagination.HasMoreAfter || env.Data.Pagination.AfterCursor == "" || env.Data.Pagination.AfterCursor == after {
			completed = true
			break
		}
		after = env.Data.Pagination.AfterCursor
	}
	if !completed {
		return nil, errors.ErrUnavailable.New("Replacement device channel listing exceeded page limit.")
	}
	return all, nil
}

func (s *Service) otherLiveProtectedChannelsLocked(peerID base.MorningID) map[base.ChannelID]bool {
	protected := make(map[base.ChannelID]bool)
	for _, other := range s.connections() {
		if other.row.ID == peerID || !s.live(other) {
			continue
		}
		for _, e := range other.advertised {
			if s.valid(e) {
				protected[e.Channel.ID] = true
			}
		}
	}
	return protected
}

func (s *Service) buildIdentityCandidate(ctx context.Context, old model.Morning, address, key string, remote Identity, identityUnchanged bool) (model.RemoteIdentityCandidate, error) {
	s.mu.Lock()
	prevStillConnected := s.inbound[old.ID].connected()
	protected := s.otherLiveProtectedChannelsLocked(old.ID)
	s.mu.Unlock()

	cand := model.RemoteIdentityCandidate{
		PreviousMorningID:      old.ID,
		PreviousMorningName:    old.Name,
		NewMorningID:           remote.ID,
		NewMorningName:         remote.Name,
		URL:                    address,
		IdentityUnchanged:      identityUnchanged,
		KeyValid:               remote.AcceptsShares != nil,
		KeyRestricted:          remote.KeyRestricted != nil && *remote.KeyRestricted,
		ProbeStatus:            model.ReplaceProbeStatusUnreachable,
		PreviousStillConnected: prevStillConnected,
		PreviousHasInbound:     old.Accessor != "",
		MatchedChannels:        []model.RemoteIdentityMatchedChannel{},
		CleanableChannels:      []model.RemoteIdentityCleanableChannel{},
	}
	if identityUnchanged {
		if cand.KeyValid {
			cand.ProbeStatus = model.ReplaceProbeStatusOK
		} else {
			cand.ProbeStatus = model.ReplaceProbeStatusAuthFailed
		}
		return cand, nil
	}

	var remoteItems []probedRemoteChannel
	if !cand.KeyValid {
		cand.ProbeStatus = model.ReplaceProbeStatusAuthFailed
	} else {
		var probeErr error
		remoteItems, probeErr = probeReplacementDeviceChannels(ctx, address, key)
		switch {
		case probeErr == nil:
			cand.ProbeStatus = model.ReplaceProbeStatusOK
		case errors.Is(probeErr, errors.ErrUnauthenticated) || errors.Is(probeErr, errors.ErrPermissionDenied):
			cand.ProbeStatus = model.ReplaceProbeStatusAuthFailed
		default:
			cand.ProbeStatus = model.ReplaceProbeStatusUnreachable
		}
	}

	oldByID := make(map[base.ChannelID]model.RemoteIdentityMatchedChannel)
	if offers, err := s.store.PeerChannelOffers(ctx, old.ID, false); err == nil {
		for _, o := range offers {
			oldByID[o.ChannelID] = model.RemoteIdentityMatchedChannel{
				ChannelID:   o.ChannelID,
				Name:        o.Name,
				DisplayName: o.DisplayName,
				ChannelType: o.ChannelType,
				SelfID:      o.SelfID,
				Online:      o.Online,
			}
		}
	}
	if allChs, err := s.store.AllChannels(ctx); err == nil {
		for _, ch := range allChs {
			if ch.MorningID != old.ID {
				continue
			}
			if _, exists := oldByID[ch.ID]; !exists {
				oldByID[ch.ID] = model.RemoteIdentityMatchedChannel{
					ChannelID:   ch.ID,
					Name:        ch.Name,
					DisplayName: ch.DisplayName,
					ChannelType: ch.ChannelType,
					SelfID:      ch.SelfID,
					Online:      s.isChannelCurrentlyOnline(ch.ID),
				}
			}
		}
	}

	matchedAccountMatch := make(map[base.ChannelID]string)
	if cand.ProbeStatus == model.ReplaceProbeStatusOK {
		seen := make(map[base.ChannelID]bool)
		for _, rc := range remoteItems {
			if rc.ID.Validate() != nil || seen[rc.ID] {
				continue
			}
			oldCh, ok := oldByID[rc.ID]
			if !ok {
				continue
			}
			seen[rc.ID] = true
			accountMatch := "unverifiable"
			if oldCh.ChannelType != rc.Type {
				accountMatch = model.CleanableReasonTypeMismatch
			} else if oldCh.SelfID != "" && rc.SelfID != "" {
				if oldCh.SelfID == rc.SelfID {
					accountMatch = "matched"
				} else {
					accountMatch = model.CleanableReasonAccountMismatch
				}
			}
			matchedAccountMatch[rc.ID] = accountMatch
			cand.MatchedChannels = append(cand.MatchedChannels, model.RemoteIdentityMatchedChannel{
				ChannelID:    rc.ID,
				Name:         cmp.Or(rc.Name, oldCh.Name),
				DisplayName:  cmp.Or(rc.DisplayName, oldCh.DisplayName),
				ChannelType:  rc.Type,
				SelfID:       rc.SelfID,
				Online:       rc.Online,
				AccountMatch: accountMatch,
			})
			if accountMatch == "matched" || accountMatch == "unverifiable" {
				protected[rc.ID] = true
			}
		}
		slices.SortFunc(cand.MatchedChannels, func(a, b model.RemoteIdentityMatchedChannel) int { return cmp.Compare(a.ChannelID, b.ChannelID) })
	}

	cleanable, err := s.store.RemoteReplacePreviewChannels(ctx, old.ID, protected)
	if err != nil {
		return model.RemoteIdentityCandidate{}, err
	}

	type typeSelfKey struct {
		channelType string
		selfID      string
	}
	unmatchedByTypeSelf := make(map[typeSelfKey][]probedRemoteChannel)
	if cand.ProbeStatus == model.ReplaceProbeStatusOK {
		seenRemote := make(map[base.ChannelID]bool)
		for _, rc := range remoteItems {
			if rc.ID.Validate() != nil || seenRemote[rc.ID] {
				continue
			}
			seenRemote[rc.ID] = true
			if _, isMatched := matchedAccountMatch[rc.ID]; isMatched || rc.SelfID == "" {
				continue
			}
			k := typeSelfKey{channelType: rc.Type, selfID: rc.SelfID}
			unmatchedByTypeSelf[k] = append(unmatchedByTypeSelf[k], rc)
		}
	}

	for i := range cleanable {
		ch := &cleanable[i]
		if am, ok := matchedAccountMatch[ch.ChannelID]; ok && (am == model.CleanableReasonAccountMismatch || am == model.CleanableReasonTypeMismatch) {
			ch.CleanableReason = am
			ch.DefaultChecked = false
			continue
		}
		ch.CleanableReason = model.CleanableReasonUnmatched
		if cand.ProbeStatus == model.ReplaceProbeStatusOK && ch.SelfID != "" {
			k := typeSelfKey{channelType: ch.ChannelType, selfID: ch.SelfID}
			var repls []probedRemoteChannel
			for _, rc := range unmatchedByTypeSelf[k] {
				if rc.ID != ch.ChannelID {
					repls = append(repls, rc)
				}
			}
			if len(repls) == 1 {
				ch.LikelyReplacedBy = &model.RemoteIdentityReplacementMatch{
					ChannelID:   repls[0].ID,
					Name:        repls[0].Name,
					DisplayName: repls[0].DisplayName,
				}
			}
		}
		ch.DefaultChecked = cand.ProbeStatus == model.ReplaceProbeStatusOK &&
			!cand.KeyRestricted &&
			ch.CleanableReason == model.CleanableReasonUnmatched &&
			ch.OwnedByPrevious &&
			ch.LikelyReplacedBy != nil
	}
	slices.SortFunc(cleanable, func(a, b model.RemoteIdentityCleanableChannel) int { return cmp.Compare(a.ChannelID, b.ChannelID) })
	cand.CleanableChannels = cleanable
	return cand, nil
}

// ReplacePreview probes a remote device's configured (or overridden) URL and key without side effects
// (never holding manage across network I/O, never canceling existing outbound connections, and never creating peer sessions).
func (s *Service) ReplacePreview(ctx context.Context, ref, rawURL, key string) (model.RemoteIdentityCandidate, error) {
	old, err := s.resolve(ctx, ref)
	if err != nil {
		return model.RemoteIdentityCandidate{}, err
	}
	if old.Local {
		return model.RemoteIdentityCandidate{}, errors.ErrInvalidArgument.New("The local instance cannot be replaced.")
	}
	if !old.DirectLink {
		return model.RemoteIdentityCandidate{}, errors.ErrNotFound
	}
	address := old.URL
	if rawURL != "" {
		address, err = normalizeURL(rawURL)
		if err != nil {
			return model.RemoteIdentityCandidate{}, err
		}
	}
	if address == "" {
		return model.RemoteIdentityCandidate{}, errors.ErrInvalidArgument.New("An outbound URL is required to preview device replacement.")
	}
	useKey := key
	if useKey == "" {
		useKey = old.Key
	}
	if err := model.ValidateAPIKey(useKey); err != nil {
		return model.RemoteIdentityCandidate{}, errors.ErrInvalidArgument.New("Invalid API key.")
	}

	remote, err := s.probeHandshake(ctx, old.ID, address, useKey)
	if err != nil {
		return model.RemoteIdentityCandidate{}, err
	}
	return s.buildIdentityCandidate(ctx, old, address, useKey, remote, remote.ID == old.ID)
}

// ReplaceIdentity handles a reinstalled remote instance appearing at the same outbound URL with a new morningID.
// mode="replace" (default) migrates link settings, retires the old device (including closing offline inbound state),
// and GCs the old ghost row if zero channels remain; mode="keep_separate" keeps the old device disconnected while connecting the new one.
// Channels are never deleted inside ReplaceIdentity; callers clean detached channels via DELETE /api/v1/channels/{id}?requireDetached=true.
func (s *Service) ReplaceIdentity(ctx context.Context, ref, rawURL, key string, alias *string, mode, expectedMorningID string) (model.InstanceLink, error) {
	expectedID := base.MorningID(expectedMorningID)
	if err := expectedID.Validate(); err != nil {
		return model.InstanceLink{}, errors.ErrInvalidArgument.New("Valid expectedMorningID is required.")
	}
	if mode == "" {
		mode = "replace"
	}
	if mode != "replace" && mode != "keep_separate" {
		return model.InstanceLink{}, errors.ErrInvalidArgument.New("Replace mode must be replace or keep_separate.")
	}
	s.manage.Lock()
	defer s.manage.Unlock()
	old, err := s.resolve(ctx, ref)
	if err != nil {
		return model.InstanceLink{}, err
	}
	if old.Local {
		return model.InstanceLink{}, errors.ErrInvalidArgument.New("The local instance cannot be replaced.")
	}
	if expectedID == old.ID {
		return model.InstanceLink{}, errors.ErrConflict.New("Remote device identity has not changed; reconnect directly.")
	}
	address := old.URL
	if rawURL != "" {
		address, err = normalizeURL(rawURL)
		if err != nil {
			return model.InstanceLink{}, err
		}
	}
	if address == "" {
		return model.InstanceLink{}, errors.ErrInvalidArgument.New("An outbound URL is required to replace device identity.")
	}
	useKey := key
	if useKey == "" {
		useKey = old.Key
	}
	if err := model.ValidateAPIKey(useKey); err != nil {
		return model.InstanceLink{}, err
	}
	if alias != nil && !model.ValidAlias(*alias) {
		return model.InstanceLink{}, errors.ErrInvalidArgument.New("Invalid instance alias.")
	}

	if targetRow, tErr := s.store.MorningByID(ctx, expectedID); tErr == nil && targetRow.URL != "" {
		return model.InstanceLink{}, &model.LinkDuplicateError{
			RemoteID:   targetRow.ID,
			RemoteName: targetRow.Name,
			Cause:      model.ErrLinkDuplicate.Wrap(errors.ErrConflict, "This instance already has an outbound URL."),
		}
	}

	s.mu.Lock()
	if s.closed || s.ctx == nil || s.ctx.Err() != nil {
		s.mu.Unlock()
		return model.InstanceLink{}, errors.ErrUnavailable
	}
	if existingTargetOut := s.outbound[expectedID]; existingTargetOut != nil && !existingTargetOut.exited() {
		targetName := existingTargetOut.row.Name
		s.mu.Unlock()
		return model.InstanceLink{}, &model.LinkDuplicateError{
			RemoteID:   expectedID,
			RemoteName: targetName,
			Cause:      model.ErrLinkDuplicate.Wrap(errors.ErrConflict, "This instance already has an outbound URL."),
		}
	}
	if mode == "replace" {
		if inb := s.inbound[old.ID]; inb.connected() {
			s.mu.Unlock()
			return model.InstanceLink{}, errors.ErrConflict.New("The previous remote device is still connected inbound; keep it separate instead of replacing.")
		} else if inb != nil && inb.session == nil && inb.ctx.Err() == nil {
			s.mu.Unlock()
			return model.InstanceLink{}, errors.ErrConflict.New("An inbound link upgrade is in progress for the previous device.")
		}
	}
	prev := s.outbound[old.ID]
	wasRunning := prev != nil && !prev.exited()
	if prev != nil {
		prev.cancel()
	}
	lifetime := s.ctx
	s.mu.Unlock()
	if prev != nil {
		<-prev.done
		s.mu.Lock()
		if s.outbound[old.ID] == prev {
			delete(s.outbound, old.ID)
		}
		s.mu.Unlock()
	}

	committed := false
	defer func() {
		if !committed && (wasRunning || (prev != nil && old.Enabled && !old.OutboundPaused)) {
			s.mu.Lock()
			defer s.mu.Unlock()
			if !s.closed && lifetime.Err() == nil && s.outbound[old.ID].exited() {
				s.startOutbound(old, nil)
			}
		}
	}()

	attempt, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(lifetime, cancel)
	defer stop()

	probeRow := model.Morning{ID: expectedID, URL: address, Key: useKey}
	session, remote, err := s.dial(attempt, probeRow)
	if err != nil {
		if errors.Is(err, model.ErrLinkIdentityChanged) {
			if remote.ID == old.ID {
				return model.InstanceLink{}, errors.ErrConflict.New("Remote device identity has not changed; reconnect directly.")
			}
			return model.InstanceLink{}, model.ErrLinkIdentityChanged.Wrap(errors.ErrConflict, "Remote device identity changed since preview; refresh preview and retry.")
		}
		return model.InstanceLink{}, err
	}
	if remote.ID == old.ID {
		_ = session.Close()
		return model.InstanceLink{}, errors.ErrConflict.New("Remote device identity has not changed; reconnect directly.")
	}
	if remote.ID != expectedID {
		_ = session.Close()
		return model.InstanceLink{}, errors.ErrConflict.New("Remote device identity changed since preview; refresh preview and retry.")
	}

	s.mu.Lock()
	existingOut := s.outbound[remote.ID]
	duplicateActive := existingOut != nil && !existingOut.exited()
	s.mu.Unlock()
	if duplicateActive {
		_ = session.Close()
		return model.InstanceLink{}, &model.LinkDuplicateError{
			RemoteID:   remote.ID,
			RemoteName: remote.Name,
			Cause:      model.ErrLinkDuplicate.Wrap(errors.ErrConflict, "This instance already has an outbound URL."),
		}
	}
	if targetRow, tErr := s.store.MorningByID(attempt, remote.ID); tErr == nil && targetRow.URL != "" {
		_ = session.Close()
		return model.InstanceLink{}, &model.LinkDuplicateError{
			RemoteID:   targetRow.ID,
			RemoteName: targetRow.Name,
			Cause:      model.ErrLinkDuplicate.Wrap(errors.ErrConflict, "This instance already has an outbound URL."),
		}
	}

	if mode == "keep_separate" {
		newAlias := ""
		if alias != nil {
			newAlias = *alias
		}
		newRow := model.Morning{
			ID:               remote.ID,
			Name:             remote.Name,
			Alias:            newAlias,
			URL:              address,
			Key:              useKey,
			Enabled:          true,
			DirectLink:       true,
			NewChannelPolicy: model.NewChannelPolicyAsk,
		}
		if err := s.store.SeparateRemoteIdentity(attempt, old.ID, newRow); err != nil {
			_ = session.Close()
			return model.InstanceLink{}, err
		}
		s.mu.Lock()
		if s.closed || lifetime.Err() != nil {
			s.mu.Unlock()
			_ = session.Close()
			return model.InstanceLink{}, errors.ErrUnavailable
		}
		s.startOutbound(newRow, session)
		applyRemoteHandshakeLocked(s.outbound[newRow.ID], remote)
		committed = true
		s.mu.Unlock()
		s.syncStatuses()
		return s.get(ctx, newRow.ID)
	}

	s.mu.Lock()
	if s.closed || lifetime.Err() != nil {
		s.mu.Unlock()
		_ = session.Close()
		return model.InstanceLink{}, errors.ErrUnavailable
	}
	if inb := s.inbound[old.ID]; inb.connected() {
		s.mu.Unlock()
		_ = session.Close()
		return model.InstanceLink{}, errors.ErrConflict.New("The previous remote device is still connected inbound; keep it separate instead of replacing.")
	} else if inb != nil && inb.session == nil && inb.ctx.Err() == nil {
		s.mu.Unlock()
		_ = session.Close()
		return model.InstanceLink{}, errors.ErrConflict.New("An inbound link upgrade is in progress for the previous device.")
	}
	if s.removing == nil {
		s.removing = make(map[base.MorningID]chan struct{})
	}
	removingDone := make(chan struct{})
	s.removing[old.ID] = removingDone
	inConn := s.inbound[old.ID]
	if inConn != nil {
		inConn.cancel()
	}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.removing, old.ID)
		s.mu.Unlock()
		close(removingDone)
	}()

	if inConn != nil {
		<-inConn.done
		if inConn.handlersDone != nil {
			<-inConn.handlersDone
		}
	}

	newRow := model.Morning{
		ID:                       remote.ID,
		Name:                     remote.Name,
		URL:                      address,
		Key:                      useKey,
		Enabled:                  true,
		DirectLink:               true,
		SharedChannelPermissions: old.SharedChannelPermissions,
		NewChannelPolicy:         old.NewChannelPolicy,
	}
	if err := s.store.ReplaceRemoteIdentity(attempt, old.ID, newRow, alias); err != nil {
		_ = session.Close()
		return model.InstanceLink{}, err
	}

	s.mu.Lock()
	if s.closed || lifetime.Err() != nil {
		s.mu.Unlock()
		_ = session.Close()
		return model.InstanceLink{}, errors.ErrUnavailable
	}
	if s.inbound[old.ID] == inConn {
		delete(s.inbound, old.ID)
	}
	s.startOutbound(newRow, session)
	applyRemoteHandshakeLocked(s.outbound[newRow.ID], remote)
	s.notifyAdvertisements()
	committed = true
	s.mu.Unlock()
	s.syncStatuses()
	s.publishRemoteUpdatedWithPrevious(newRow.ID, old.ID, "identity_replaced")
	return s.get(ctx, newRow.ID)
}

// RemovalPreview computes exclusive channels, multi-path channels, cache/archive counts, impact, and API key details.
func (s *Service) RemovalPreview(ctx context.Context, ref string) (model.RemoteRemovalPreview, error) {
	row, err := s.resolve(ctx, ref)
	if err != nil {
		return model.RemoteRemovalPreview{}, err
	}
	if row.Local {
		return model.RemoteRemovalPreview{}, errors.ErrInvalidArgument.New("The local instance cannot be removed.")
	}
	s.mu.Lock()
	protected := s.otherLiveProtectedChannelsLocked(row.ID)
	s.mu.Unlock()
	isPeerOnline := func(peerID base.MorningID) bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.outbound[peerID].connected() || s.inbound[peerID].connected()
	}
	return s.store.RemoteRemovalPreview(ctx, row.ID, isPeerOnline, protected)
}

// RemoveWithOptions atomically disconnects both directions and runs one-step removal with tombstone creation.
func (s *Service) RemoveWithOptions(ctx context.Context, ref string, opts model.RemoteRemovalOptions) error {
	s.manage.Lock()
	defer s.manage.Unlock()
	row, err := s.resolve(ctx, ref)
	if err != nil {
		return err
	}
	if row.Local {
		return errors.ErrInvalidArgument.New("The local instance cannot be removed.")
	}

	peerLock := s.peerOfferLock(row.ID)
	peerLock.Lock()
	peerLocked := true
	unlockPeer := func() {
		if peerLocked {
			peerLocked = false
			peerLock.Unlock()
		}
	}
	defer unlockPeer()

	removedCommitted := false
	s.mu.Lock()
	inConn := s.inbound[row.ID]
	if inConn != nil && inConn.session == nil && inConn.ctx.Err() == nil {
		s.mu.Unlock()
		return errors.ErrConflict.New("An inbound link upgrade is in progress.")
	}
	protected := s.otherLiveProtectedChannelsLocked(row.ID)
	if s.removing == nil {
		s.removing = make(map[base.MorningID]chan struct{})
	}
	if s.removingPending == nil {
		s.removingPending = make(map[base.MorningID]*removingPendingEvents)
	}
	done := make(chan struct{})
	s.removing[row.ID] = done
	s.removingPending[row.ID] = &removingPendingEvents{}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.removing, row.ID)
		var pending *removingPendingEvents
		if !removedCommitted {
			pending = s.removingPending[row.ID]
		}
		delete(s.removingPending, row.ID)
		s.mu.Unlock()
		close(done)
		unlockPeer()
		if pending != nil {
			if pending.syncStatuses {
				s.syncStatuses()
			}
			for _, reason := range pending.reasons {
				s.publishRemoteUpdated(row.ID, reason)
			}
		}
	}()

	if len(protected) > 0 {
		if opts.ProtectedChannels == nil {
			opts.ProtectedChannels = protected
		} else {
			for chID := range protected {
				opts.ProtectedChannels[chID] = true
			}
		}
	}

	if err := s.store.RemoveRemoteDevice(ctx, row.ID, opts); err != nil {
		return err
	}

	allChannels, _ := s.store.AllChannels(ctx)
	var removedChannels []base.ChannelID
	s.mu.Lock()
	removedCommitted = true
	delete(s.removingPending, row.ID)
	if allChannels != nil {
		nextOwners := make(map[base.ChannelID]base.MorningID, len(allChannels))
		for _, ch := range allChannels {
			nextOwners[ch.ID] = ch.MorningID
		}
		for chID := range s.confirmedOwners {
			if _, stillExists := nextOwners[chID]; !stillExists {
				removedChannels = append(removedChannels, chID)
				delete(s.online, chID)
			}
		}
		s.confirmedOwners = nextOwners
	}
	outConn := s.outbound[row.ID]
	inConn = s.inbound[row.ID]
	if outConn != nil {
		outConn.removed = true
		outConn.cancel()
	}
	if inConn != nil {
		inConn.removed = true
		inConn.cancel()
	}
	s.mu.Unlock()
	unlockPeer()

	slices.Sort(removedChannels)
	for _, chID := range removedChannels {
		s.publishChannelRemoved(chID)
	}

	if outConn != nil {
		<-outConn.done
	}
	if inConn != nil && inConn.handlersDone != nil {
		<-inConn.handlersDone
	}

	if opts.DisableAPIKey && row.Accessor != "" {
		if km, ok := s.keys.(KeyManager); ok {
			if k, gErr := km.Get(ctx, row.Accessor); gErr == nil && k != nil && !k.ReadOnly {
				k.Status = model.APIKeyStatusDisabled
				_, _ = km.Update(ctx, k)
			}
		}
	}

	s.mu.Lock()
	if s.outbound[row.ID] == outConn {
		delete(s.outbound, row.ID)
	}
	if s.inbound[row.ID] == inConn {
		delete(s.inbound, row.ID)
	}
	s.notifyAdvertisements()
	s.notifySubscriptions()
	s.mu.Unlock()
	s.syncStatuses()
	s.publishRemoteUpdated(row.ID, "removed")
	return nil
}

// PeerChannels returns all active catalog offers from peer ref enriched with enablement, multi-path peers, and pending claims.
func (s *Service) PeerChannels(ctx context.Context, ref string) ([]model.RemoteChannelOfferView, error) {
	row, err := s.resolve(ctx, ref)
	if err != nil {
		return nil, err
	}
	if row.Local || !row.DirectLink {
		return nil, errors.ErrNotFound
	}
	offers, err := s.store.PeerChannelOffers(ctx, row.ID, false)
	if err != nil {
		return nil, err
	}
	allOffers, err := s.store.AllActivePeerChannelOffers(ctx)
	if err != nil {
		return nil, err
	}
	allMornings, err := s.store.Mornings(ctx)
	if err != nil {
		return nil, err
	}
	morningNames := make(map[base.MorningID]string, len(allMornings))
	for _, m := range allMornings {
		morningNames[m.ID] = m.Name
	}
	enablements, err := s.store.AllChannelEnablements(ctx)
	if err != nil {
		return nil, err
	}
	pendingClaims, err := s.store.ListOwnershipClaims(ctx, model.ClaimStatusPending)
	if err != nil {
		return nil, err
	}
	claimByCh := make(map[base.ChannelID]*model.ChannelOwnershipClaim)
	for i := range pendingClaims {
		cl := pendingClaims[i]
		if _, exists := claimByCh[cl.ChannelID]; !exists {
			claimByCh[cl.ChannelID] = &cl
		}
	}
	otherPeersByCh := make(map[base.ChannelID][]model.MorningSummary)
	for _, o := range allOffers {
		if o.PeerDeviceID != row.ID {
			otherPeersByCh[o.ChannelID] = append(otherPeersByCh[o.ChannelID], model.MorningSummary{
				ID:   o.PeerDeviceID,
				Name: morningNames[o.PeerDeviceID],
			})
		}
	}

	s.mu.Lock()
	liveOnline := make(map[base.ChannelID]bool)
	effectiveRoute := make(map[base.ChannelID]bool)
	hasOtherLiveRoute := make(map[base.ChannelID]bool)
	for _, other := range s.connections() {
		if other.row.ID == row.ID || !s.live(other) {
			continue
		}
		for _, entry := range other.advertised {
			if entry.Online && s.valid(entry) {
				hasOtherLiveRoute[entry.Channel.ID] = true
			}
		}
	}
	for _, o := range offers {
		src, entry := s.routeEntry(routeKey{channel: o.ChannelID})
		if src != nil {
			liveOnline[o.ChannelID] = entry.Online
			effectiveRoute[o.ChannelID] = src.row.ID == row.ID
		}
	}
	s.mu.Unlock()

	views := make([]model.RemoteChannelOfferView, 0, len(offers))
	for _, o := range offers {
		state := enablements[o.ChannelID]
		if state == "" {
			state = model.ChannelEnablementUndecided
		}
		views = append(views, model.RemoteChannelOfferView{
			Offer:             o,
			EnablementState:   state,
			OtherPeers:        otherPeersByCh[o.ChannelID],
			PendingClaim:      claimByCh[o.ChannelID],
			LiveOnline:        liveOnline[o.ChannelID],
			EffectiveRouting:  effectiveRoute[o.ChannelID],
			HasOtherLiveRoute: hasOtherLiveRoute[o.ChannelID],
		})
	}
	return views, nil
}

// PatchPeerChannels updates channel enablement states (optionally purging L1 cache), marks offers seen, and updates new_channel_policy.
func (s *Service) PatchPeerChannels(ctx context.Context, ref string, req model.RemoteChannelsPatchRequest) ([]model.RemoteChannelOfferView, error) {
	row, err := s.resolve(ctx, ref)
	if err != nil {
		return nil, err
	}
	if row.Local || !row.DirectLink {
		return nil, errors.ErrNotFound
	}
	if req.NewChannelPolicy != nil {
		if err := s.store.SetRemoteNewChannelPolicy(ctx, row.ID, *req.NewChannelPolicy); err != nil {
			return nil, err
		}
	}
	if req.MarkAllSeen {
		if err := s.store.MarkPeerChannelOffersSeen(ctx, row.ID, nil); err != nil {
			return nil, err
		}
	} else if len(req.MarkSeenIDs) > 0 {
		if err := s.store.MarkPeerChannelOffersSeen(ctx, row.ID, req.MarkSeenIDs); err != nil {
			return nil, err
		}
	}

	offers, err := s.store.PeerChannelOffers(ctx, row.ID, false)
	if err != nil {
		return nil, err
	}
	offerMap := make(map[base.ChannelID]model.PeerChannelOffer, len(offers))
	for _, o := range offers {
		offerMap[o.ChannelID] = o
	}

	stateChanged := false
	var newlyEnabled []base.ChannelID
	for _, upd := range req.Updates {
		if err := upd.ChannelID.Validate(); err != nil {
			return nil, err
		}
		if !model.ValidChannelEnablementState(upd.State) {
			return nil, errors.ErrInvalidArgument.New("Invalid enablement state.")
		}
		if err := s.store.SetChannelEnablement(ctx, upd.ChannelID, upd.State); err != nil {
			return nil, err
		}
		stateChanged = true
		if upd.State == model.ChannelEnablementEnabled {
			newlyEnabled = append(newlyEnabled, upd.ChannelID)
			if offer, ok := offerMap[upd.ChannelID]; ok {
				s.materializeEnabledOffer(ctx, row.ID, offer)
			}
			_ = s.store.MarkPeerChannelOffersSeen(ctx, row.ID, []base.ChannelID{upd.ChannelID})
		} else if upd.State == model.ChannelEnablementDisabled && upd.PurgeCache {
			if err := s.store.PurgeChannelDirectoryCache(ctx, upd.ChannelID, model.ArchiveReasonChannelDisabled); err != nil && !errors.Is(err, errors.ErrNotFound) {
				return nil, err
			}
		}
	}

	if req.NewChannelPolicy != nil && *req.NewChannelPolicy == model.NewChannelPolicyEnable {
		seenCandidates := make(map[base.ChannelID]bool, len(offers))
		candidates := make([]base.ChannelID, 0, len(offers))
		for _, o := range offers {
			if !seenCandidates[o.ChannelID] {
				seenCandidates[o.ChannelID] = true
				candidates = append(candidates, o.ChannelID)
			}
		}
		s.mu.Lock()
		for _, c := range s.connections() {
			if c.row.ID != row.ID {
				continue
			}
			for _, e := range c.advertised {
				if !seenCandidates[e.Channel.ID] {
					seenCandidates[e.Channel.ID] = true
					candidates = append(candidates, e.Channel.ID)
				}
			}
		}
		s.mu.Unlock()
		for _, chID := range candidates {
			if changed, err := s.store.AutoEnableUndecidedChannel(ctx, chID); err == nil && changed {
				if offer, ok := offerMap[chID]; ok {
					s.materializeEnabledOffer(ctx, row.ID, offer)
				}
				stateChanged = true
				newlyEnabled = append(newlyEnabled, chID)
			}
		}
		if len(newlyEnabled) > 0 {
			_ = s.store.MarkPeerChannelOffersSeen(ctx, row.ID, newlyEnabled)
		}
	}

	var trigger func(base.ChannelID, bool)
	if stateChanged {
		s.mu.Lock()
		s.notifySubscriptions()
		s.notifyAdvertisements()
		trigger = s.directorySyncTrigger
		s.mu.Unlock()
		s.syncStatuses()
	}
	if trigger != nil {
		for _, chID := range newlyEnabled {
			trigger(chID, false)
		}
	}
	s.publishRemoteUpdated(row.ID, "channels_patched")
	return s.PeerChannels(ctx, ref)
}

// UpdateShares unifies outbound sharing (shared_channel_permissions) and inbound dedicated-key editing.
func (s *Service) UpdateShares(ctx context.Context, ref string, req model.RemoteShareUpdate) (model.InstanceLink, error) {
	row, err := s.resolve(ctx, ref)
	if err != nil {
		return model.InstanceLink{}, err
	}
	if row.Local || !row.DirectLink {
		return model.InstanceLink{}, errors.ErrInvalidArgument.New("Sharing requires a direct remote device.")
	}
	dir := req.Direction
	if dir == "" {
		if row.URL != "" {
			dir = "outbound"
		} else {
			dir = "inbound"
		}
	}
	if dir == "outbound" {
		if req.ChannelPermissions == nil || req.AllChannels != nil || req.AllChannelsReadOnly != nil || req.MorningAccess != nil {
			return model.InstanceLink{}, errors.ErrInvalidArgument.New("Outbound shares accept only channelPermissions.")
		}
		return s.SetShares(ctx, ref, *req.ChannelPermissions)
	}
	if dir != "inbound" {
		return model.InstanceLink{}, errors.ErrInvalidArgument.New("Direction must be outbound or inbound.")
	}
	return s.updateInboundDedicatedKey(ctx, row, func(key *model.APIKey) error {
		if req.AllChannels != nil {
			key.AllChannels = *req.AllChannels
			if key.AllChannels {
				empty, _ := sqltype.EncodeJSON([]base.ChannelPermission{})
				key.ChannelPermissions = empty
			}
		}
		if req.AllChannelsReadOnly != nil {
			key.AllChannelsReadOnly = *req.AllChannelsReadOnly
		}
		if req.ChannelPermissions != nil {
			encoded, err := sqltype.EncodeJSON(*req.ChannelPermissions)
			if err != nil {
				return err
			}
			key.ChannelPermissions = encoded
			if len(*req.ChannelPermissions) > 0 {
				key.AllChannels = false
				key.AllChannelsReadOnly = false
			}
		}
		if req.MorningAccess != nil {
			key.MorningAccess = *req.MorningAccess
		}
		return nil
	})
}

// SetAllowShares toggles morningAccess on an inbound peer's dedicated normal API key,
// or dismisses an unapproved pending share request when allow is false.
func (s *Service) SetAllowShares(ctx context.Context, ref string, allow bool) (model.InstanceLink, error) {
	row, err := s.resolve(ctx, ref)
	if err != nil {
		return model.InstanceLink{}, err
	}
	if row.Local || !row.DirectLink {
		return model.InstanceLink{}, errors.ErrInvalidArgument.New("Allow-shares requires a direct remote device.")
	}
	if allow {
		res, err := s.updateInboundDedicatedKey(ctx, row, func(key *model.APIKey) error {
			key.MorningAccess = true
			return nil
		})
		if err != nil {
			return model.InstanceLink{}, err
		}
		_ = s.store.SetPendingShareRequest(ctx, row.ID, nil)
		s.publishRemoteUpdated(row.ID, "share_request")
		return s.get(ctx, res.Instance.ID)
	}
	dismissedPending := false
	if !row.PendingShareRequest.IsSQLNull() && len(row.PendingShareRequest.Bytes()) > 0 {
		if existing, decErr := row.PendingShareRequest.Decode[model.PendingShareRequest](); decErr == nil && !existing.Dismissed && existing.Count > 0 {
			existing.Dismissed = true
			_ = s.store.SetPendingShareRequest(ctx, row.ID, &existing)
			dismissedPending = true
		}
	}
	res, err := s.updateInboundDedicatedKey(ctx, row, func(key *model.APIKey) error {
		key.MorningAccess = false
		return nil
	})
	if err != nil {
		if dismissedPending && errors.Is(err, model.ErrLinkKeyNotEditable) {
			s.publishRemoteUpdated(row.ID, "share_request")
			return s.get(ctx, row.ID)
		}
		return model.InstanceLink{}, err
	}
	s.publishRemoteUpdated(row.ID, "share_request")
	return s.get(ctx, res.Instance.ID)
}

func (s *Service) updateInboundDedicatedKey(ctx context.Context, row model.Morning, mutate func(*model.APIKey) error) (model.InstanceLink, error) {
	if row.Accessor == "" {
		return model.InstanceLink{}, model.ErrLinkKeyNotEditable.Wrap(errors.ErrConflict, "This remote device has no inbound API key.")
	}
	directPeers, err := s.store.DirectLinkMornings(ctx)
	if err != nil {
		return model.InstanceLink{}, err
	}
	kmInfo := s.loadKeyModes(ctx, directPeers)[row.ID]
	if kmInfo.mode != model.RemoteKeyModeDedicated {
		return model.InstanceLink{}, model.ErrLinkKeyNotEditable.Wrap(errors.ErrConflict, "API key cannot be modified in place (mode: "+kmInfo.mode+"); switch this device to a dedicated normal key.")
	}
	km, ok := s.keys.(KeyManager)
	if !ok {
		return model.InstanceLink{}, errors.ErrUnavailable.New("API key management is not available.")
	}
	key, err := km.Get(ctx, row.Accessor)
	if err != nil {
		return model.InstanceLink{}, err
	}
	if err := mutate(key); err != nil {
		return model.InstanceLink{}, err
	}
	if _, err := km.Update(ctx, key); err != nil {
		return model.InstanceLink{}, err
	}
	s.publishRemoteUpdated(row.ID, "shares_updated")
	return s.get(ctx, row.ID)
}

func (s *Service) enrichClaimView(ctx context.Context, cl model.ChannelOwnershipClaim, impact model.ChannelImpactCounts) model.ChannelOwnershipClaimView {
	view := model.ChannelOwnershipClaimView{
		Claim:  cl,
		Impact: impact,
	}
	if ch, err := s.store.Channel(ctx, string(cl.ChannelID)); err == nil {
		view.CurrentName = ch.Name
		view.CurrentDisplayName = cmp.Or(ch.DisplayName, ch.Name)
		meta := s.ChannelMetadataViews(ctx, []model.Channel{ch})[ch.ID]
		view.CurrentReadOnly = meta.EffectivePermission == "read_only"
	}
	if cl.IncomingPeerDeviceID != "" {
		if offers, err := s.store.PeerChannelOffers(ctx, cl.IncomingPeerDeviceID, false); err == nil {
			for _, o := range offers {
				if o.ChannelID == cl.ChannelID {
					view.IncomingReadOnly = o.Permission&permissionWrite == 0
					break
				}
			}
		}
	}
	return view
}

// ListClaims returns ownership claims enriched with live impact counts and current/incoming metadata.
func (s *Service) ListClaims(ctx context.Context, status string) ([]model.ChannelOwnershipClaimView, error) {
	claims, err := s.store.ListOwnershipClaims(ctx, status)
	if err != nil {
		return nil, err
	}
	views := make([]model.ChannelOwnershipClaimView, 0, len(claims))
	for _, cl := range claims {
		impact, err := s.store.ChannelImpactCounts(ctx, []base.ChannelID{cl.ChannelID})
		if err != nil {
			return nil, err
		}
		views = append(views, s.enrichClaimView(ctx, cl, impact))
	}
	return views, nil
}

// ResolveClaim resolves a pending ownership claim with optimistic locking and updates live routing state.
func (s *Service) ResolveClaim(ctx context.Context, claimID, action string, revision int64) (model.ChannelOwnershipClaimView, error) {
	s.admitMu.Lock()
	defer s.admitMu.Unlock()
	resolved, err := s.store.ResolveOwnershipClaim(ctx, claimID, action, revision)
	if err != nil {
		return model.ChannelOwnershipClaimView{}, err
	}
	if action == model.ClaimActionTakeOver {
		s.mu.Lock()
		if s.confirmedOwners == nil {
			s.confirmedOwners = make(map[base.ChannelID]base.MorningID)
		}
		s.confirmedOwners[resolved.ChannelID] = resolved.IncomingMorningID
		for _, c := range s.connections() {
			c.advertised = slices.DeleteFunc(c.advertised, func(e model.RemoteChannel) bool {
				return e.Channel.ID == resolved.ChannelID && e.Channel.MorningID != resolved.IncomingMorningID
			})
		}
		s.notifyAdvertisements()
		s.notifySubscriptions()
		trigger := s.directorySyncTrigger
		s.mu.Unlock()
		s.syncStatuses()
		if trigger != nil {
			trigger(resolved.ChannelID, true)
		}
	} else if action == model.ClaimActionAssignNewID {
		s.mu.Lock()
		s.notifyAdvertisements()
		s.mu.Unlock()
	}
	if resolved.IncomingPeerDeviceID != "" {
		nextStatus := model.LinkChannelStatusRefused
		if action == model.ClaimActionTakeOver {
			nextStatus = model.LinkChannelStatusAccepted
		}
		var transports []http.RoundTripper
		s.mu.Lock()
		for _, c := range []*connection{s.outbound[resolved.IncomingPeerDeviceID], s.inbound[resolved.IncomingPeerDeviceID]} {
			if c != nil && c.connected() && c.transport != nil {
				transports = append(transports, c.transport)
			}
		}
		s.mu.Unlock()
		for _, tr := range transports {
			pushCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
			client := &http.Client{Transport: tr, Timeout: 3 * time.Second}
			_ = pushPeerChannelStatuses(pushCtx, client, map[base.ChannelID]string{resolved.ChannelID: nextStatus})
			cancel()
		}
	}
	impact, err := s.store.ChannelImpactCounts(ctx, []base.ChannelID{resolved.ChannelID})
	if err != nil {
		return model.ChannelOwnershipClaimView{}, err
	}
	s.publishRemoteUpdated(resolved.IncomingPeerDeviceID, "claim_resolved")
	return s.enrichClaimView(ctx, resolved, impact), nil
}

// ChannelMetadataEntry bundles source, effectivePermission, ownershipState, and owner identity for one Channel.
type ChannelMetadataEntry = model.ChannelMetadataEntry

// ChannelMetadataViews batch-computes source, effectivePermission, and ownershipState for a page of Channels
// using minimal DB queries instead of per-channel N+1 queries.
func (s *Service) ChannelMetadataViews(ctx context.Context, channels []model.Channel) map[base.ChannelID]ChannelMetadataEntry {
	out := make(map[base.ChannelID]ChannelMetadataEntry, len(channels))
	if len(channels) == 0 {
		return out
	}
	allMornings, err := s.store.Mornings(ctx)
	if err != nil {
		for _, ch := range channels {
			out[ch.ID] = ChannelMetadataEntry{EffectivePermission: "read_write", OwnershipState: "confirmed"}
		}
		return out
	}
	var localID base.MorningID
	morningByID := make(map[base.MorningID]model.Morning, len(allMornings))
	for _, m := range allMornings {
		morningByID[m.ID] = m
		if m.Local {
			localID = m.ID
		}
	}
	claimState := make(map[base.ChannelID]string)
	if claims, err := s.store.ListOwnershipClaims(ctx, model.ClaimStatusPending); err == nil {
		for _, cl := range claims {
			if _, exists := claimState[cl.ChannelID]; !exists {
				if cl.Kind == model.ClaimKindMovedToLocal {
					claimState[cl.ChannelID] = "moved_to_local"
				} else {
					claimState[cl.ChannelID] = "pending_claim"
				}
			}
		}
	}
	enablements, _ := s.store.AllChannelEnablements(ctx)
	remoteEnablement := func(id base.ChannelID) string {
		if enablements == nil {
			return ""
		}
		return cmp.Or(enablements[id], model.ChannelEnablementUndecided)
	}

	var unroutedRemote []model.Channel
	s.mu.Lock()
	for _, ch := range channels {
		ownState := cmp.Or(claimState[ch.ID], "confirmed")
		ownerRow, hasOwner := morningByID[ch.MorningID]
		if ch.MorningID == localID {
			out[ch.ID] = ChannelMetadataEntry{
				OwnerName:           ownerRow.Name,
				OwnerLocal:          true,
				HasOwnerInfo:        hasOwner,
				EffectivePermission: "read_write",
				OwnershipState:      ownState,
			}
			continue
		}
		if srcConn, entry := s.routeEntry(routeKey{channel: ch.ID}); srcConn != nil {
			perm := "read_only"
			if entry.Permission&permissionWrite != 0 {
				perm = "read_write"
			}
			connState := "channel_offline"
			historyReadable := ch.HasOwnerBackup || entry.HasOwnerBackup
			if entry.Online {
				connState = "connected"
				historyReadable = true
			}
			viaID := srcConn.row.ID
			viaName := cmp.Or(morningByID[viaID].Name, srcConn.row.Name)
			out[ch.ID] = ChannelMetadataEntry{
				OwnerName:    ownerRow.Name,
				OwnerLocal:   false,
				HasOwnerInfo: hasOwner,
				Source: &model.ChannelSourceInfo{
					OwnerMorningID:   ch.MorningID,
					OwnerMorningName: cmp.Or(entry.MorningName, ownerRow.Name),
					ViaMorningID:     viaID,
					ViaMorningName:   viaName,
					Hops:             entry.Degree,
					ConnectionState:  connState,
					HistoryReadable:  historyReadable,
				},
				EffectivePermission: perm,
				OwnershipState:      ownState,
				Enablement:          remoteEnablement(ch.ID),
			}
			continue
		}
		unroutedRemote = append(unroutedRemote, ch)
	}
	s.mu.Unlock()

	if len(unroutedRemote) == 0 {
		return out
	}

	unroutedIDs := make([]base.ChannelID, 0, len(unroutedRemote))
	for _, ch := range unroutedRemote {
		unroutedIDs = append(unroutedIDs, ch.ID)
	}
	activeOffersByCh := make(map[base.ChannelID][]model.PeerChannelOffer)
	revokedDirectByCh := make(map[base.ChannelID]bool)
	if allOffers, err := s.store.PeerChannelOffersForChannels(ctx, unroutedIDs); err == nil {
		for _, o := range allOffers {
			peerRow, hasPeer := morningByID[o.PeerDeviceID]
			if !hasPeer || peerRow.Local || !peerRow.DirectLink {
				continue
			}
			if o.RevokedAt == nil {
				activeOffersByCh[o.ChannelID] = append(activeOffersByCh[o.ChannelID], o)
			} else {
				revokedDirectByCh[o.ChannelID] = true
			}
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	for _, ch := range unroutedRemote {
		ownState := cmp.Or(claimState[ch.ID], "confirmed")
		ownerRow, hasOwner := morningByID[ch.MorningID]
		if offers := activeOffersByCh[ch.ID]; len(offers) > 0 {
			best := offers[0]
			for _, o := range offers[1:] {
				if o.Hops < best.Hops {
					best = o
				}
			}
			perm := "read_only"
			if best.Permission&permissionWrite != 0 {
				perm = "read_write"
			}
			connState := "disconnected"
			historyReadable := false
			if s.outbound[best.PeerDeviceID].connected() || s.inbound[best.PeerDeviceID].connected() {
				if best.PeerDeviceID == ch.MorningID && !best.OwnerOffline {
					connState = "channel_offline"
					historyReadable = ch.HasOwnerBackup || best.HasOwnerBackup
				} else {
					connState = "owner_offline"
				}
			}
			out[ch.ID] = ChannelMetadataEntry{
				OwnerName:    ownerRow.Name,
				OwnerLocal:   false,
				HasOwnerInfo: hasOwner,
				Source: &model.ChannelSourceInfo{
					OwnerMorningID:   ch.MorningID,
					OwnerMorningName: cmp.Or(best.OriginMorningName, ownerRow.Name),
					ViaMorningID:     best.PeerDeviceID,
					ViaMorningName:   morningByID[best.PeerDeviceID].Name,
					Hops:             best.Hops,
					ConnectionState:  connState,
					HistoryReadable:  historyReadable,
				},
				EffectivePermission: perm,
				OwnershipState:      ownState,
				Enablement:          remoteEnablement(ch.ID),
			}
			continue
		}
		detachedReason := ""
		if revokedDirectByCh[ch.ID] {
			detachedReason = model.ChannelDetachedWithdrawn
		} else if !hasOwner || ownerRow.Local || !ownerRow.DirectLink {
			detachedReason = model.ChannelDetachedSourceRemoved
		}
		out[ch.ID] = ChannelMetadataEntry{
			OwnerName:    ownerRow.Name,
			OwnerLocal:   false,
			HasOwnerInfo: hasOwner,
			Source: &model.ChannelSourceInfo{
				OwnerMorningID:   ch.MorningID,
				OwnerMorningName: ownerRow.Name,
				Hops:             1,
				ConnectionState:  "disconnected",
				HistoryReadable:  false,
				DetachedReason:   detachedReason,
			},
			EffectivePermission: "read_only",
			OwnershipState:      ownState,
			Enablement:          remoteEnablement(ch.ID),
		}
	}
	return out
}

// DetachedRemoteChannelIDs returns the set of remote Channel IDs that currently have a non-empty detachedReason,
// regardless of enablement state (enabled, disabled, or undecided).
func (s *Service) DetachedRemoteChannelIDs(ctx context.Context) (map[base.ChannelID]bool, error) {
	allChannels, err := s.store.AllChannels(ctx)
	if err != nil {
		return nil, err
	}
	views := s.ChannelMetadataViews(ctx, allChannels)
	out := make(map[base.ChannelID]bool)
	for _, ch := range allChannels {
		entry := views[ch.ID]
		if !entry.OwnerLocal && entry.Source != nil && entry.Source.DetachedReason != "" {
			out[ch.ID] = true
		}
	}
	return out, nil
}

// ChannelMetadataView computes source, effectivePermission, and ownershipState for ChannelResp.
func (s *Service) ChannelMetadataView(ctx context.Context, ch model.Channel) (*model.ChannelSourceInfo, string, string) {
	entry := s.ChannelMetadataViews(ctx, []model.Channel{ch})[ch.ID]
	return entry.Source, entry.EffectivePermission, entry.OwnershipState
}

// ChannelAccess returns all remote devices and API keys with access to channelID.
func (s *Service) ChannelAccess(ctx context.Context, channelID base.ChannelID) ([]model.ChannelAccessEntry, error) {
	return s.store.ChannelAccessSummary(ctx, channelID)
}
