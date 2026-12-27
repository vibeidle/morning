package link

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"maps"
	"math"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/channelclient"
	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// advertisement is one route in a complete connection snapshot. Aliases, comments and credentials never cross the link.
type advertisement struct {
	ID                 base.ChannelID             `json:"id"`
	Permission         uint64                     `json:"permission"`
	Degree             int                        `json:"degree"`
	OwnerTimestamp     time.Time                  `json:"ownerTimestamp"`
	MorningName        string                     `json:"morningName"`
	MorningID          base.MorningID             `json:"morningID"`
	Type               string                     `json:"type"`
	AccountID          string                     `json:"accountID"`
	SelfID             string                     `json:"selfID,omitempty"`
	Name               string                     `json:"name"`
	DisplayName        string                     `json:"displayName"`
	AvatarURL          string                     `json:"avatarURL"`
	Icon               *channelclient.ChannelIcon `json:"icon,omitempty"`
	Payload            jsontext.Value             `json:"payload,omitzero"`
	HasOwnerBackup     bool                       `json:"hasOwnerBackup,omitempty"`
	Online             bool                       `json:"online"`
	Visited            []base.MorningID           `json:"visited,omitempty"`
	DirectoryOwnerID   base.MorningID             `json:"directoryOwnerID,omitempty"`
	DirectorySyncEpoch int64                      `json:"directorySyncEpoch,omitempty"`
	DirectorySeq       int64                      `json:"directorySeq,omitempty"`
	ToolsError         string                     `json:"toolsError,omitempty"`
	Tools              []channelclient.ToolSpec   `json:"tools"`
}

func linkPrincipal(k *model.APIKey) (*auth.Principal, error) {
	grants, err := k.ChannelPermissions.Decode[[]base.ChannelPermission]()
	if err != nil {
		return nil, err
	}
	return auth.NewAPIKeyPrincipal(auth.APIKeyGrant{
		ID:                  string(k.ID),
		Admin:               k.Admin,
		AllChannels:         k.AllChannels,
		AllChannelsReadOnly: k.AllChannelsReadOnly,
		ChannelAccess:       k.ChannelAccess,
		MorningAccess:       k.MorningAccess,
		WorkspaceRead:       k.WorkspaceRead,
		ChannelPermissions:  grants,
	}), nil
}

// notifyAdvertisements broadcasts under mu; each watch sends only its latest changed snapshot.
func (s *Service) notifyAdvertisements() {
	close(s.advertisementChanged)
	s.advertisementChanged = make(chan struct{})
}

func (s *Service) fetchLocalAdvertisements(ctx context.Context, principal *auth.Principal) ([]model.RemoteChannel, error) {
	if channels := s.channelSource(); channels != nil {
		return channels.Advertisements(auth.WithPrincipal(ctx, principal))
	}
	return []model.RemoteChannel{}, nil
}

func (s *Service) advertisement(ctx context.Context, principal *auth.Principal, neighbour base.MorningID) ([]byte, error) {
	localRows, err := s.fetchLocalAdvertisements(ctx, principal)
	if err != nil {
		return nil, err
	}
	return s.advertisementWithLocal(ctx, principal, neighbour, localRows)
}

func (s *Service) advertisementWithLocal(ctx context.Context, principal *auth.Principal, neighbour base.MorningID, localRows []model.RemoteChannel) ([]byte, error) {
	return s.advertisementWithLocalForPeer(ctx, principal, neighbour, localRows, true)
}

func (s *Service) advertisementWithLocalForPeer(ctx context.Context, principal *auth.Principal, neighbour base.MorningID, localRows []model.RemoteChannel, includeIcon bool) ([]byte, error) {
	rows, err := s.advertisementEntriesWithLocal(ctx, principal, neighbour, localRows)
	if err != nil {
		return nil, err
	}
	items := make([]advertisement, 0, len(rows))
	for _, item := range rows {
		row := item.Channel
		tools := make([]channelclient.ToolSpec, 0, len(item.Tools))
		for _, t := range item.Tools {
			tools = append(tools, channelclient.ToolSpec{Name: t.Name, Title: t.Title, Description: t.Description, InputSchema: t.InputSchema, OutputSchema: t.OutputSchema, TimeoutSeconds: t.TimeoutSeconds, ReadOnly: t.ReadOnly, Stream: t.Stream})
		}
		var icon *channelclient.ChannelIcon
		if includeIcon {
			decoded, _ := row.DecodeIcon()
			icon = wireChannelIcon(decoded)
		}
		items = append(items, advertisement{Permission: item.Permission, Degree: item.Degree, OwnerTimestamp: item.OwnerTimestamp, MorningName: item.MorningName, ID: row.ID, MorningID: row.MorningID, Type: row.ChannelType, AccountID: row.AccountID, SelfID: row.SelfID, Name: row.Name, DisplayName: row.DisplayName, AvatarURL: row.AvatarURL, Icon: icon, Payload: row.Payload.Bytes(), HasOwnerBackup: item.HasOwnerBackup, Online: item.Online, Visited: item.Visited, DirectoryOwnerID: item.DirectoryOwnerID, DirectorySyncEpoch: item.DirectorySyncEpoch, DirectorySeq: item.DirectorySeq, Tools: tools, ToolsError: item.ToolsError})
	}
	return json.Marshal(struct {
		Items []advertisement `json:"items"`
	}{items})
}

// advertisementEntries keeps permission, distance, tools and generation from the same source.
// Reverse sharing advertises only the sharer's explicitly selected local Channels.
func (s *Service) advertisementEntries(ctx context.Context, principal *auth.Principal, neighbour base.MorningID) ([]model.RemoteChannel, error) {
	localRows, err := s.fetchLocalAdvertisements(ctx, principal)
	if err != nil {
		return nil, err
	}
	return s.advertisementEntriesWithLocal(ctx, principal, neighbour, localRows)
}

func (s *Service) advertisementEntriesWithLocal(ctx context.Context, principal *auth.Principal, neighbour base.MorningID, localRows []model.RemoteChannel) ([]model.RemoteChannel, error) {
	rows := slices.Clone(localRows)
	var syncStates map[base.ChannelID]model.ChannelSyncState
	var localCounts map[base.ChannelID]model.DirectoryCounts
	if s.store != nil {
		if st, err := s.store.AllChannelSyncStates(ctx); err == nil {
			syncStates = st
		}
		if len(rows) > 0 {
			localIDs := make([]base.ChannelID, 0, len(rows))
			for _, r := range rows {
				if !r.Channel.DirectoryReconcileRequired {
					if st := syncStates[r.Channel.ID]; st.LastAppliedSeq == 0 {
						localIDs = append(localIDs, r.Channel.ID)
					}
				}
			}
			if len(localIDs) > 0 {
				if cnt, err := s.store.BatchChannelDirectoryCounts(ctx, localIDs); err == nil {
					localCounts = cnt
				}
			}
		}
	}
	var enablements map[base.ChannelID]string
	if principal.Kind != auth.InstanceLink && s.store != nil {
		if en, err := s.store.AllChannelEnablements(ctx); err == nil {
			enablements = en
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	localID := s.localID
	for i := range rows {
		rows[i].Degree = 0
		rows[i].Permission = permissionAll
		rows[i].OwnerTimestamp = s.ownerTimestamp
		rows[i].Visited = []base.MorningID{localID}
		if !rows[i].Channel.DirectoryReconcileRequired {
			if st := syncStates[rows[i].Channel.ID]; st.LastAppliedSeq > 0 && (st.OwnerMorningID == "" || st.OwnerMorningID == rows[i].Channel.MorningID) {
				rows[i].DirectoryOwnerID = cmp.Or(st.OwnerMorningID, rows[i].Channel.MorningID)
				rows[i].DirectorySyncEpoch = max(st.SyncEpoch, 1)
				rows[i].DirectorySeq = st.LastAppliedSeq
			} else if c := localCounts[rows[i].Channel.ID]; c.Contacts+c.Groups+c.Members > 0 {
				rows[i].DirectoryOwnerID = rows[i].Channel.MorningID
				rows[i].DirectorySyncEpoch = 1
				rows[i].DirectorySeq = 1
			}
		}
	}
	if principal.Kind != auth.InstanceLink {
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
				if enablements != nil && enablements[e.Channel.ID] != model.ChannelEnablementEnabled {
					continue
				}
				baseVisited := e.Visited
				if len(baseVisited) == 0 {
					baseVisited = dedupeMornings(e.Channel.MorningID, c.row.ID)
				}
				e.Visited = dedupeMornings(append(slices.Clone(baseVisited), localID)...)
				e.DirectoryOwnerID = ""
				e.DirectorySyncEpoch = 0
				e.DirectorySeq = 0
				if st := syncStates[e.Channel.ID]; st.OwnerMorningID == e.Channel.MorningID && st.SyncEpoch > 0 && st.LastAppliedSeq > 0 {
					e.DirectoryOwnerID = st.OwnerMorningID
					e.DirectorySyncEpoch = st.SyncEpoch
					e.DirectorySeq = st.LastAppliedSeq
				}
				rows = append(rows, e)
			}
		}
	}
	filtered := make([]model.RemoteChannel, 0, len(rows))
	for _, e := range rows {
		id := string(e.Channel.ID)
		if !principal.CanReadChannel(id) {
			continue
		}
		grant := permissionRead
		if principal.CanWriteChannel(id) {
			grant = permissionAll
		}
		e.Permission &= grant
		if e.Permission == 0 {
			continue
		}
		e.Tools = slices.DeleteFunc(slices.Clone(e.Tools), func(t model.ChannelTool) bool { return !t.ReadOnly && e.Permission&permissionWrite == 0 })
		if !principal.IsAdmin() && len(e.Tools) == 0 {
			continue
		}
		filtered = append(filtered, e)
	}
	return pruneEntries(filtered), nil
}

func containsTools(have, need []model.ChannelTool) bool {
	for _, tool := range need {
		if !slices.ContainsFunc(have, func(t model.ChannelTool) bool { return t.Name == tool.Name && t.ReadOnly == tool.ReadOnly }) {
			return false
		}
	}
	return true
}

// Only equivalent-generation capabilities dominate each other; newer narrow paths must survive.
func pruneEntries(rows []model.RemoteChannel) []model.RemoteChannel {
	slices.SortStableFunc(rows, func(a, b model.RemoteChannel) int {
		return cmp.Or(cmp.Compare(a.Channel.ID, b.Channel.ID), b.OwnerTimestamp.Compare(a.OwnerTimestamp), cmp.Compare(a.Degree, b.Degree), cmp.Compare(b.Permission, a.Permission))
	})
	result := make([]model.RemoteChannel, 0, len(rows))
	for _, e := range rows {
		if slices.ContainsFunc(result, func(other model.RemoteChannel) bool {
			return other.Channel.ID == e.Channel.ID && other.OwnerTimestamp.Equal(e.OwnerTimestamp) && other.Degree <= e.Degree && other.Permission&e.Permission == e.Permission && (!e.Online || other.Online) && containsTools(other.Tools, e.Tools)
		}) {
			continue
		}
		result = append(result, e)
	}
	return result
}

// receiveChannels cannot revive a withdrawn route with a late snapshot. An interrupted snapshot does not withdraw cached declarations.
func (s *Service) receiveChannels(w http.ResponseWriter, r *http.Request, c *connection, inbound bool) {
	var input struct {
		Items    *[]advertisement `json:"items"`
		Channels []base.ChannelID `json:"channels,omitempty"`
	}
	if !isJSONContentType(r) || json.UnmarshalRead(http.MaxBytesReader(w, r.Body, 16<<20), &input, json.RejectUnknownMembers(true)) != nil || input.Items == nil {
		http.Error(w, "Invalid advertisement", http.StatusBadRequest)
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
	entries := make([]model.RemoteChannel, 0, len(*input.Items))

	for _, item := range *input.Items {
		if err := base.ValidateObject(item.Payload); err != nil {
			http.Error(w, "Invalid Channel payload", http.StatusBadRequest)
			return
		}
		payload, err := model.ParsePayload(item.Payload)
		if err != nil {
			http.Error(w, "Invalid Channel payload", http.StatusBadRequest)
			return
		}
		iconJSON, err := model.EncodeChannelIcon(modelChannelIcon(item.Icon))
		if err != nil {
			http.Error(w, "Invalid Channel icon", http.StatusBadRequest)
			return
		}
		row := model.Channel{ID: item.ID, MorningID: item.MorningID, ChannelType: item.Type, AccountID: item.AccountID, SelfID: item.SelfID, Name: item.Name, DisplayName: item.DisplayName, AvatarURL: item.AvatarURL, IconJSON: iconJSON, Payload: payload, HasOwnerBackup: item.HasOwnerBackup}
		if r.Method == http.MethodPatch && !changed[row.ID] || row.ID.Validate() != nil || row.MorningID.Validate() != nil || !model.ValidReferenceName(item.MorningName) || item.Degree < 0 || item.Degree == math.MaxInt || item.Degree == 0 && row.MorningID != c.row.ID || item.Permission != permissionRead && item.Permission != permissionAll || item.OwnerTimestamp.IsZero() || inbound && row.MorningID != c.row.ID || len(item.ToolsError) > 4096 || row.ChannelType == "morning" || row.Validate() != nil || !model.ValidReferenceName(row.Name) {
			http.Error(w, "Invalid Channel advertisement", http.StatusBadRequest)
			return
		}
		if row.MorningID == local.ID {
			continue
		}
		visited := item.Visited
		if len(visited) == 0 {
			visited = dedupeMornings(row.MorningID, c.row.ID)
		} else {
			visited = dedupeMornings(append(slices.Clone(visited), c.row.ID)...)
		}
		entry := model.RemoteChannel{Channel: row, MorningName: item.MorningName, Degree: item.Degree + 1, Permission: item.Permission, OwnerTimestamp: item.OwnerTimestamp.UTC(), Online: item.Online, HasOwnerBackup: item.HasOwnerBackup, Visited: visited, DirectoryOwnerID: item.DirectoryOwnerID, DirectorySyncEpoch: item.DirectorySyncEpoch, DirectorySeq: item.DirectorySeq, Tools: []model.ChannelTool{}, ToolsError: item.ToolsError}
		names := map[string]bool{}
		for _, tool := range item.Tools {
			spec, _, err := channelclient.CompileTool(tool)
			if err != nil || names[spec.Name] || !spec.ReadOnly && item.Permission&permissionWrite == 0 {
				http.Error(w, "Invalid tool advertisement", http.StatusBadRequest)
				return
			}
			names[spec.Name] = true
			entry.Tools = append(entry.Tools, model.ChannelTool{ChannelID: row.ID, Name: spec.Name, Title: spec.Title, Description: spec.Description, InputSchema: spec.InputSchema, OutputSchema: spec.OutputSchema, TimeoutSeconds: spec.TimeoutSeconds, ReadOnly: spec.ReadOnly, Stream: spec.Stream, Online: item.Online})
		}
		entries = append(entries, entry)
	}
	syncStatus := false
	defer func() {
		if syncStatus {
			s.syncStatuses()
		}
	}()
	peerLock := s.peerOfferLock(c.row.ID)
	peerLock.Lock()
	defer peerLock.Unlock()
	c.opMu.Lock()
	defer c.opMu.Unlock()
	s.admitMu.Lock()
	defer s.admitMu.Unlock()

	s.mu.Lock()
	closed := c.ctx.Err() != nil || c.session.IsClosed() || s.removing[c.row.ID] != nil
	s.mu.Unlock()
	if closed {
		http.Error(w, "Link closed", http.StatusServiceUnavailable)
		return
	}
	if inbound {
		key, err := s.requestKey(r.Context(), c)
		if err != nil || !key.Admin && !key.MorningAccess {
			s.mu.Lock()
			if c.channelsReady || len(c.advertised) > 0 {
				c.advertised = nil
				c.channelsReady = false
				s.notifyAdvertisements()
			}
			s.mu.Unlock()
			syncStatus = true
			http.Error(w, "Morning access is required for sharing", http.StatusForbidden)
			return
		}
	}
	slices.SortStableFunc(entries, func(a, b model.RemoteChannel) int { return a.OwnerTimestamp.Compare(b.OwnerTimestamp) })
	var incomingDirectNewest time.Time
	incomingDirectChannelNewest := make(map[base.ChannelID]time.Time)
	for _, e := range entries {
		if !c.isDirect(e) {
			continue
		}
		if incomingDirectNewest.IsZero() || e.OwnerTimestamp.After(incomingDirectNewest) {
			incomingDirectNewest = e.OwnerTimestamp
		}
		if cur, ok := incomingDirectChannelNewest[e.Channel.ID]; !ok || e.OwnerTimestamp.After(cur) {
			incomingDirectChannelNewest[e.Channel.ID] = e.OwnerTimestamp
		}
	}
	staleDirect := false
	staleDirectChannels := make(map[base.ChannelID]bool)
	s.mu.Lock()
	if r.Method == http.MethodPatch {
		for id, stamp := range incomingDirectChannelNewest {
			if !c.directGeneration.IsZero() && stamp.Before(c.directGeneration) {
				staleDirectChannels[id] = true
				continue
			}
			if prev, ok := c.directChannelGenerations[id]; ok && stamp.Before(prev) {
				staleDirectChannels[id] = true
			}
		}
	} else {
		if !incomingDirectNewest.IsZero() && !c.directGeneration.IsZero() && incomingDirectNewest.Before(c.directGeneration) {
			staleDirect = true
		}
		for id, stamp := range incomingDirectChannelNewest {
			if prev, ok := c.directChannelGenerations[id]; ok && stamp.Before(prev) {
				staleDirectChannels[id] = true
			}
		}
	}
	entries = slices.DeleteFunc(entries, func(e model.RemoteChannel) bool {
		if c.isDirect(e) && (staleDirect || staleDirectChannels[e.Channel.ID]) {
			return true
		}
		g := s.generations[e.Channel.MorningID]
		return g != nil && !e.OwnerTimestamp.After(g.newest) && !s.valid(e)
	})
	s.mu.Unlock()

	saveRes, err := s.store.SaveRemoteChannelsV2(r.Context(), c.row.ID, entries, s.isChannelCurrentlyOnline)
	if err != nil {
		if r.Context().Err() != nil || c.ctx.Err() != nil || c.session.IsClosed() {
			http.Error(w, "Link closed", http.StatusServiceUnavailable)
			return
		}
		s.logFailure(r.Context(), err)
		http.Error(w, "Cannot save advertisement", http.StatusInternalServerError)
		return
	}
	if !inbound {
		if err := s.store.SetRemoteState(r.Context(), c.row.ID, true, "", ""); err != nil {
			s.logFailure(r.Context(), err)
			http.Error(w, "Cannot save advertisement", http.StatusInternalServerError)
			return
		}
	}
	acceptedEntries := make([]model.RemoteChannel, 0, len(entries))
	for _, e := range entries {
		if saveRes.Statuses[e.Channel.ID] == model.LinkChannelStatusAccepted {
			acceptedEntries = append(acceptedEntries, e)
		}
	}
	s.mu.Lock()
	if r.Context().Err() != nil || c.ctx.Err() != nil || c.session.IsClosed() {
		s.mu.Unlock()
		http.Error(w, "Link closed", http.StatusServiceUnavailable)
		return
	}
	if s.confirmedOwners == nil {
		s.confirmedOwners = make(map[base.ChannelID]base.MorningID)
	}
	for _, e := range acceptedEntries {
		s.confirmedOwners[e.Channel.ID] = e.Channel.MorningID
	}
	previous, ready := c.advertised, c.channelsReady
	admitted := slices.DeleteFunc(acceptedEntries, func(e model.RemoteChannel) bool { return !s.admitGeneration(e.Channel.MorningID, e.OwnerTimestamp) })
	for _, e := range admitted {
		if !c.isDirect(e) {
			continue
		}
		if c.directChannelGenerations == nil {
			c.directChannelGenerations = make(map[base.ChannelID]time.Time)
		}
		if e.OwnerTimestamp.After(c.directGeneration) {
			c.directGeneration = e.OwnerTimestamp
		}
		if prev, ok := c.directChannelGenerations[e.Channel.ID]; !ok || e.OwnerTimestamp.After(prev) {
			c.directChannelGenerations[e.Channel.ID] = e.OwnerTimestamp
		}
	}
	if r.Method == http.MethodPatch {
		for _, e := range c.advertised {
			if !changed[e.Channel.ID] || c.isDirect(e) && staleDirectChannels[e.Channel.ID] {
				admitted = append(admitted, e)
			}
		}
	} else if staleDirect || len(staleDirectChannels) > 0 {
		for _, e := range c.advertised {
			if c.isDirect(e) && (staleDirect || staleDirectChannels[e.Channel.ID]) {
				admitted = append(admitted, e)
			}
		}
	}
	c.advertised = admitted
	c.channelsReady = true
	if ready != c.channelsReady || !reflect.DeepEqual(previous, c.advertised) {
		s.notifyAdvertisements()
	}
	evHub := s.events
	s.mu.Unlock()
	if evHub != nil && len(saveRes.PayloadChanged) > 0 {
		now := time.Now().UTC()
		for _, chID := range saveRes.PayloadChanged {
			if ch, chErr := s.store.Channel(r.Context(), string(chID)); chErr == nil {
				icon, _ := ch.DecodeIcon()
				if data, mErr := json.Marshal(struct {
					DisplayName string                     `json:"displayName"`
					AvatarURL   string                     `json:"avatarURL"`
					SelfID      string                     `json:"selfID,omitempty"`
					Icon        *channelclient.ChannelIcon `json:"icon,omitempty"`
					Payload     jsontext.Value             `json:"payload,omitzero"`
				}{ch.DisplayName, ch.AvatarURL, ch.SelfID, wireChannelIcon(icon), ch.Payload.Bytes()}); mErr == nil {
					_, _ = evHub.Publish(context.Background(), event.Event{ChannelID: string(chID), Type: event.ChannelUpdated, Time: now, Data: data})
				}
			}
		}
	}
	if len(saveRes.Claims) > 0 {
		s.publishRemoteUpdated(c.row.ID, "claims_updated")
	}
	if saveRes.AutoEnabled {
		s.mu.Lock()
		s.notifySubscriptions()
		s.notifyAdvertisements()
		trigger := s.directorySyncTrigger
		s.mu.Unlock()
		if trigger != nil {
			for _, chID := range saveRes.Accepted {
				trigger(chID, false)
			}
		}
	}
	s.mu.Lock()
	subGen := s.subGen + 1
	dirTrigger := s.directorySyncTrigger
	wmTrigger := s.directoryWatermarkTrigger
	s.mu.Unlock()
	var subscribed []base.ChannelID
	hasSubscribed := false
	enablements, enErr := s.store.AllChannelEnablements(r.Context())
	if enErr == nil {
		hasSubscribed = true
		subscribed = make([]base.ChannelID, 0, len(enablements))
		for chID, st := range enablements {
			if st == model.ChannelEnablementEnabled {
				subscribed = append(subscribed, chID)
			}
		}
		slices.Sort(subscribed)
	}
	if (wmTrigger != nil || dirTrigger != nil) && len(acceptedEntries) > 0 && enErr == nil {
		localStates, _ := s.store.AllChannelSyncStates(r.Context())
		for _, e := range acceptedEntries {
			if enablements[e.Channel.ID] != model.ChannelEnablementEnabled {
				continue
			}
			if e.DirectorySeq <= 0 || e.DirectoryOwnerID != e.Channel.MorningID {
				continue
			}
			st := localStates[e.Channel.ID]
			needSync := st.LastAppliedSeq == 0 ||
				st.OwnerMorningID != e.DirectoryOwnerID ||
				e.DirectorySyncEpoch > st.SyncEpoch ||
				(e.DirectorySyncEpoch == st.SyncEpoch && e.DirectorySeq > st.LastAppliedSeq)
			if needSync {
				if wmTrigger != nil {
					wmTrigger(e.Channel.ID, e.DirectoryOwnerID, e.DirectorySyncEpoch, e.DirectorySeq)
				} else {
					dirTrigger(e.Channel.ID, true)
				}
			}
		}
	}
	syncStatus = true
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.MarshalWrite(w, struct {
		Statuses      map[base.ChannelID]string `json:"statuses"`
		Subscribed    []base.ChannelID          `json:"subscribed,omitempty"`
		SubscribedGen uint64                    `json:"subscribedGen,omitempty"`
		HasSubscribed bool                      `json:"hasSubscribed,omitempty"`
	}{Statuses: saveRes.Statuses, Subscribed: subscribed, SubscribedGen: subGen, HasSubscribed: hasSubscribed})
}

func direction(c *connection) int {
	if c.inbound {
		return 1
	}
	return 0
}

// connections returns both directions under mu. Each connection owns an independent snapshot.
func (s *Service) connections() []*connection {
	result := make([]*connection, 0, len(s.outbound)+len(s.inbound))
	for _, c := range s.outbound {
		result = append(result, c)
	}
	for _, c := range s.inbound {
		result = append(result, c)
	}
	slices.SortFunc(result, func(a, b *connection) int {
		return cmp.Or(cmp.Compare(a.row.ID, b.row.ID), cmp.Compare(direction(a), direction(b)))
	})
	return result
}

func (s *Service) live(c *connection) bool {
	return c != nil && c.channelsReady && !s.closed && c.ctx.Err() == nil && c.session != nil && !c.session.IsClosed()
}

// RemoteCatalog merges one row per Channel and unions declarations from independent sources.
func (s *Service) RemoteCatalog() []model.RemoteChannel {
	s.mu.Lock()
	defer s.mu.Unlock()
	merged := map[base.ChannelID]model.RemoteChannel{}
	for _, c := range s.connections() {
		for _, item := range c.advertised {
			if s.live(c) && !s.valid(item) {
				continue
			}
			if owner, ok := s.confirmedOwners[item.Channel.ID]; ok && owner != item.Channel.MorningID {
				continue
			}
			online := item.Online && s.live(c) && s.valid(item)
			row, exists := merged[item.Channel.ID]
			if !exists {
				row = model.RemoteChannel{Channel: item.Channel, MorningName: item.MorningName, HasOwnerBackup: item.HasOwnerBackup, Tools: []model.ChannelTool{}}
			}
			row.Online = row.Online || online
			row.HasOwnerBackup = row.HasOwnerBackup || item.HasOwnerBackup
			if s.live(c) && s.valid(item) && item.ToolsError != "" && !slices.Contains(strings.Split(row.ToolsError, "\n"), item.ToolsError) {
				if row.ToolsError != "" {
					row.ToolsError += "\n"
				}
				row.ToolsError += item.ToolsError
			}
			for _, tool := range item.Tools {
				tool.Online = online
				i := slices.IndexFunc(row.Tools, func(v model.ChannelTool) bool { return v.Name == tool.Name })
				if i < 0 {
					row.Tools = append(row.Tools, tool)
				} else if online {
					row.Tools[i] = tool
				}
			}
			merged[item.Channel.ID] = row
		}
	}
	rows := slices.Collect(maps.Values(merged))
	slices.SortFunc(rows, func(a, b model.RemoteChannel) int { return cmp.Compare(a.Channel.ID, b.Channel.ID) })
	for i := range rows {
		if source, entry := s.routeEntry(routeKey{channel: rows[i].Channel.ID}); source != nil {
			rows[i].Degree = entry.Degree
			rows[i].Permission = entry.Permission
			rows[i].OwnerTimestamp = entry.OwnerTimestamp
		}
		for j, tool := range rows[i].Tools {
			if source, e := s.routeEntry(routeKey{channel: rows[i].Channel.ID, tool: tool.Name}); source != nil {
				for _, selected := range e.Tools {
					if selected.Name == tool.Name {
						selected.Online = true
						rows[i].Tools[j] = selected
						break
					}
				}
			}
		}
		slices.SortFunc(rows[i].Tools, func(a, b model.ChannelTool) int { return cmp.Compare(a.Name, b.Name) })
	}
	return rows
}

type routeKey struct {
	channel base.ChannelID
	tool    string
}

// RemoteRequest chooses one eligible source and never replays a failed request.
// An empty tool selects an ordinary Channel read, including an owner's offline directory cache.
func (s *Service) RemoteRequest(ctx context.Context, id base.ChannelID, tool string, r *http.Request) (*http.Response, error) {
	s.mu.Lock()
	source := s.route(routeKey{id, tool})
	var transport http.RoundTripper
	if source != nil {
		transport = source.transport
	}
	status := http.StatusServiceUnavailable
	if transport == nil && tool != "" {
		if source := s.route(routeKey{channel: id}); source != nil {
			for _, row := range source.advertised {
				if row.Channel.ID == id && row.Online && s.valid(row) {
					status = http.StatusForbidden
					break
				}
			}
		}
	}
	s.mu.Unlock()
	if transport == nil {
		if tool != "" {
			return refusalResponse(status), nil
		}
		return nil, errors.ErrUnavailable.New("Remote Channel is offline or does not offer this tool.")
	}
	req, err := s.forwardRequest(ctx, r, source.row.ID)
	if errors.Is(err, errors.ErrUnavailable) {
		return refusalResponse(http.StatusServiceUnavailable), nil
	}
	if err != nil {
		return nil, err
	}
	req.Header.Del("Authorization")
	req.Header.Del("Cookie")
	return transport.RoundTrip(req)
}

// RemotePinnedSession pins a single live link connection for a cross-device L1 directory sync.
// Mid-sync disconnection fails immediately without switching to another route.
func (s *Service) RemotePinnedSession(_ context.Context, id base.ChannelID) (base.MorningID, func(*http.Request) (*http.Response, error), error) {
	s.mu.Lock()
	source, entry := s.routeEntry(routeKey{channel: id})
	var transport http.RoundTripper
	var ownerID base.MorningID
	var peerID base.MorningID
	if source != nil && source.transport != nil {
		transport = source.transport
		ownerID = entry.Channel.MorningID
		peerID = source.row.ID
	}
	s.mu.Unlock()
	if source == nil || transport == nil {
		return "", nil, model.ErrChannelOffline.Wrap(errors.ErrUnavailable, "Remote Channel owner is offline.")
	}
	do := func(r *http.Request) (*http.Response, error) {
		s.mu.Lock()
		alive := !s.closed && source.connected() && source.transport == transport
		s.mu.Unlock()
		if !alive {
			return nil, errors.ErrUnavailable.New("Pinned remote directory route disconnected.")
		}
		req, err := s.forwardRequest(r.Context(), r, peerID)
		if err != nil {
			return nil, err
		}
		req.Header.Del("Authorization")
		req.Header.Del("Cookie")
		return transport.RoundTrip(req)
	}
	return ownerID, do, nil
}

func pushAdvertisement(ctx context.Context, client *http.Client, data []byte) error {
	return pushChannelState(ctx, client, http.MethodPut, data)
}

func pushChannelState(ctx context.Context, client *http.Client, method string, data []byte) error {
	return pushChannelStateWithAck(ctx, nil, nil, client, method, data)
}

func pushChannelStateWithAck(ctx context.Context, s *Service, c *connection, client *http.Client, method string, data []byte) error {
	req, err := http.NewRequestWithContext(ctx, method, "http://link/channels", bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	response, err := client.Do(req)
	if err != nil {
		return errors.ErrUnavailable.New("Cannot advertise Channels.")
	}
	var ack struct {
		Statuses      map[base.ChannelID]string `json:"statuses"`
		Subscribed    []base.ChannelID          `json:"subscribed"`
		SubscribedGen uint64                    `json:"subscribedGen"`
		HasSubscribed bool                      `json:"hasSubscribed"`
	}
	if response.StatusCode == http.StatusOK && s != nil && c != nil {
		_ = json.UnmarshalRead(io.LimitReader(response.Body, 1<<20), &ack)
	}
	drainResponseBody(response.Body)
	if response.StatusCode == 403 {
		return errors.ErrPermissionDenied.New("Remote refused sharing (HTTP 403): morning access is required.")
	}
	if response.StatusCode == 409 {
		return errors.ErrConflict.New("Remote Channel claim refused (HTTP 409).")
	}
	if response.StatusCode != http.StatusOK && response.StatusCode != http.StatusNoContent {
		return errors.ErrUnavailable.New("Remote refused Channel advertisement.")
	}
	if s != nil && c != nil {
		if ack.HasSubscribed {
			s.applyPeerSubscribed(c, ack.SubscribedGen, ack.Subscribed)
		}
		if ack.Statuses != nil {
			s.mu.Lock()
			prevNil := c.peerShareStatuses == nil
			var next map[base.ChannelID]string
			if method == http.MethodPut || prevNil {
				next = maps.Clone(ack.Statuses)
			} else {
				next = maps.Clone(c.peerShareStatuses)
				maps.Copy(next, ack.Statuses)
			}
			changed := !maps.Equal(c.peerShareStatuses, next) || (prevNil && len(next) > 0)
			c.peerShareStatuses = next
			peerID := c.row.ID
			s.mu.Unlock()
			if changed && peerID != "" {
				s.publishRemoteUpdated(peerID, "peer_state")
			}
		}
	}
	return nil
}

// DeleteRemoteChannel serializes offline-row removal with advertisement admission.
func (s *Service) DeleteRemoteChannel(ctx context.Context, id base.ChannelID) error {
	return s.DeleteRemoteChannelWithOptions(ctx, id, model.DeleteRemoteChannelOptions{})
}

// DeleteRemoteChannelWithOptions serializes remote Channel removal with advertisement admission.
// When opts.RequireDetached is true, any live route in memory rejects deletion with 409 Conflict before entering DB tx.
func (s *Service) DeleteRemoteChannelWithOptions(ctx context.Context, id base.ChannelID, opts model.DeleteRemoteChannelOptions) error {
	s.admitMu.Lock()
	defer s.admitMu.Unlock()
	s.mu.Lock()
	for _, c := range s.connections() {
		if c.channelsReady && !s.closed && c.ctx.Err() == nil && c.session != nil && !c.session.IsClosed() {
			for _, row := range c.advertised {
				if row.Channel.ID == id && row.Online && s.valid(row) {
					s.mu.Unlock()
					return errors.ErrConflict.New("Remote Channel is online.")
				}
			}
		}
	}
	if opts.RequireDetached {
		if src, _ := s.routeEntry(routeKey{channel: id}); src != nil {
			s.mu.Unlock()
			return errors.ErrConflict.New("Remote Channel is no longer detached.")
		}
	}
	s.mu.Unlock()
	if err := s.store.DeleteRemoteChannelWithOptions(ctx, id, opts); err != nil {
		return err
	}
	s.mu.Lock()
	delete(s.online, id)
	delete(s.confirmedOwners, id)
	s.notifyAdvertisements()
	for _, c := range s.connections() {
		c.advertised = slices.DeleteFunc(c.advertised, func(row model.RemoteChannel) bool { return row.Channel.ID == id })
	}
	s.mu.Unlock()
	return nil
}

// pushSnapshot sends changed Channels as replacements, including explicit empty withdrawals.
func pushSnapshot(ctx context.Context, client *http.Client, previous, current []byte, full bool) error {
	return pushSnapshotWithAck(ctx, nil, nil, client, previous, current, full)
}

func (s *Service) pushSnapshot(ctx context.Context, c *connection, client *http.Client, previous, current []byte, full bool) error {
	return pushSnapshotWithAck(ctx, s, c, client, previous, current, full)
}

func pushSnapshotWithAck(ctx context.Context, s *Service, c *connection, client *http.Client, previous, current []byte, full bool) error {
	if full || previous == nil {
		return pushChannelStateWithAck(ctx, s, c, client, http.MethodPut, current)
	}
	var old, next struct {
		Items []advertisement `json:"items"`
	}
	if err := json.Unmarshal(previous, &old); err != nil {
		return err
	}
	if err := json.Unmarshal(current, &next); err != nil {
		return err
	}
	before, after := map[base.ChannelID][]advertisement{}, map[base.ChannelID][]advertisement{}
	for _, e := range old.Items {
		before[e.ID] = append(before[e.ID], e)
	}
	for _, e := range next.Items {
		after[e.ID] = append(after[e.ID], e)
	}
	changed := make(map[base.ChannelID]bool)
	for id, entries := range before {
		if !reflect.DeepEqual(entries, after[id]) {
			changed[id] = true
		}
	}
	for id, entries := range after {
		if !reflect.DeepEqual(entries, before[id]) {
			changed[id] = true
		}
	}
	if len(changed) == 0 {
		return nil
	}
	delta := struct {
		Items    []advertisement  `json:"items"`
		Channels []base.ChannelID `json:"channels"`
	}{Items: []advertisement{}, Channels: slices.Sorted(maps.Keys(changed))}
	for _, e := range next.Items {
		if changed[e.ID] {
			delta.Items = append(delta.Items, e)
		}
	}
	raw, err := json.Marshal(delta)
	if err != nil {
		return err
	}
	return pushChannelStateWithAck(ctx, s, c, client, http.MethodPatch, raw)
}
