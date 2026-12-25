package link

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http"
	"slices"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/linkcontext"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

func forwardedEvent(value event.Event) bool {
	if value.ChatSessionID != "" || base.ChannelID(value.ChannelID).Validate() != nil || !event.IsAllowedChannelEvent(value.Type) {
		return false
	}
	if value.Type == event.SyncDelta || value.Type == event.ToolsChanged || value.Type == event.ResourcesChanged {
		return false
	}
	return true
}

// forwardEvents checks the current advertisement visibility at dequeue, never replaying a failed send.
func (s *Service) forwardEvents(ctx context.Context, c *connection, inbound bool, client *http.Client, sub *event.Subscription) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-sub.Done():
			return
		case value := <-sub.Events():
			if !forwardedEvent(value) {
				continue
			}
			operation, cancel := context.WithTimeout(ctx, 5*time.Second)
			s.forwardEvent(operation, c, inbound, client, value)
			cancel()
		}
	}
}

func (s *Service) forwardEvent(ctx context.Context, c *connection, inbound bool, client *http.Client, value event.Event) {
	var principal *auth.Principal
	if inbound {
		key, err := s.keys.Verify(ctx, c.row.Key)
		if err != nil {
			return
		}
		principal, err = linkPrincipal(key)
		if err != nil {
			return
		}
	} else {
		var err error
		principal, err = s.sharePrincipal(ctx, c)
		if err != nil {
			return
		}
	}
	if !principal.CanReadChannel(value.ChannelID) || s.channelSource() == nil {
		return
	}
	s.mu.Lock()
	subscribedKnown := c.peerSubscribedKnown
	subscribed := c.peerSubscribed[base.ChannelID(value.ChannelID)]
	s.mu.Unlock()
	if subscribedKnown && !subscribed {
		return
	}
	rows, err := s.advertisementEntries(ctx, principal, c.row.ID)
	if err != nil {
		s.logFailure(ctx, err)
		return
	}
	if !slices.ContainsFunc(rows, func(row model.RemoteChannel) bool {
		return string(row.Channel.ID) == value.ChannelID
	}) {
		return
	}
	data, err := json.Marshal(value)
	if err != nil {
		s.logFailure(ctx, err)
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://link/events", bytes.NewReader(data))
	if err != nil {
		s.logFailure(ctx, err)
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req, err = s.forwardRequest(linkcontext.WithVisited(ctx, value.Visited), req, c.row.ID)
	if err != nil {
		return
	}
	response, err := client.Do(req)
	if err != nil {
		return
	}
	drainResponseBody(response.Body)
}

func (s *Service) receiveEvent(w http.ResponseWriter, r *http.Request, c *connection, inbound bool) {
	transit, err := s.receiveVisited(r, c.row.ID)
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, errors.ErrUnavailable) {
			status = http.StatusServiceUnavailable
		}
		http.Error(w, "Invalid event ancestry", status)
		return
	}
	var value event.Event
	if !isJSONContentType(r) || json.UnmarshalRead(http.MaxBytesReader(w, r.Body, (1<<20)+8192), &value, json.RejectUnknownMembers(true)) != nil || !forwardedEvent(value) || base.ValidateTime(&value.Time) != nil {
		http.Error(w, "Invalid forwarded event", http.StatusBadRequest)
		return
	}
	value.Visited = linkcontext.Visited(transit)
	data := bytes.TrimSpace(value.Data)
	if len(data) == 0 || len(data) > 1<<20 || data[0] != '{' {
		http.Error(w, "Event data must be a JSON object of at most 1 MiB", http.StatusBadRequest)
		return
	}
	if inbound {
		key, err := s.requestKey(r.Context(), c)
		if err != nil || !key.Admin && !key.MorningAccess {
			http.Error(w, "Morning access is required for sharing", http.StatusForbidden)
			return
		}
	}
	s.mu.Lock()
	allowed := s.route(routeKey{channel: base.ChannelID(value.ChannelID)}) == c && s.live(c)
	events := s.events
	s.mu.Unlock()
	if !allowed {
		http.Error(w, "Event source is not the current route", http.StatusConflict)
		return
	}
	if s.store != nil {
		if state, err := s.store.ChannelEnablementState(r.Context(), base.ChannelID(value.ChannelID)); err == nil && state != model.ChannelEnablementEnabled {
			w.WriteHeader(http.StatusNoContent)
			return
		}
	}
	if events != nil {
		if _, err := events.PublishRemote(r.Context(), value); err != nil {
			s.logFailure(r.Context(), err)
			http.Error(w, "Cannot publish event", http.StatusServiceUnavailable)
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// syncStatuses computes aggregate online transitions under mu and publishes them serially outside mu.
func (s *Service) syncStatuses() {
	s.statusMu.Lock()
	defer s.statusMu.Unlock()
	var enablements map[base.ChannelID]string
	if s.store != nil {
		if rows, err := s.store.AllChannelEnablements(context.Background()); err == nil {
			enablements = rows
		}
	}
	s.mu.Lock()
	events := s.events
	if events == nil {
		s.mu.Unlock()
		return
	}
	current := make(map[base.ChannelID]bool)
	for _, c := range s.connections() {
		for _, row := range c.advertised {
			if owner, ok := s.confirmedOwners[row.Channel.ID]; ok && owner != row.Channel.MorningID {
				continue
			}
			if enablements != nil && enablements[row.Channel.ID] != model.ChannelEnablementEnabled {
				continue
			}
			current[row.Channel.ID] = current[row.Channel.ID] || row.Online && s.live(c) && s.valid(row)
		}
	}
	for id, online := range s.online {
		if online && !current[id] {
			current[id] = false
		}
	}
	now := time.Now()
	var changes []event.Event
	var cameOnline []base.ChannelID
	for id, online := range current {
		if s.online[id] == online {
			continue
		}
		s.online[id] = online
		data := jsontext.Value(`{"online":false}`)
		if online {
			data = jsontext.Value(`{"online":true}`)
			cameOnline = append(cameOnline, id)
		}
		changes = append(changes, event.Event{ChannelID: string(id), Type: event.ChannelStatus, Time: now, Data: data})
	}
	logCtx := s.ctx
	trigger := s.directorySyncTrigger
	s.mu.Unlock()
	for _, ev := range changes {
		if _, err := events.Publish(context.Background(), ev); err != nil {
			s.logFailure(logCtx, err)
		}
	}
	if trigger != nil {
		for _, id := range cameOnline {
			trigger(id, false)
		}
	}
}

// publishRemoteUpdated notifies admin WebSocket clients whenever link status, pending share requests,
// per-channel ACKs, offers, or ownership claims change so views stay live without polling.
func (s *Service) publishRemoteUpdated(remoteID base.MorningID, reason string) {
	s.publishRemoteUpdatedWithPrevious(remoteID, "", reason)
}

func (s *Service) publishRemoteUpdatedWithPrevious(remoteID, previousRemoteID base.MorningID, reason string) {
	s.mu.Lock()
	events := s.events
	logCtx := s.ctx
	s.mu.Unlock()
	if events == nil {
		return
	}
	payload := struct {
		RemoteID         string `json:"remoteID,omitempty"`
		PreviousRemoteID string `json:"previousRemoteID,omitempty"`
		Reason           string `json:"reason"`
	}{
		RemoteID:         string(remoteID),
		PreviousRemoteID: string(previousRemoteID),
		Reason:           reason,
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return
	}
	if _, err := events.Publish(context.Background(), event.Event{
		Type: event.RemoteUpdated,
		Time: time.Now(),
		Data: jsontext.Value(data),
	}); err != nil {
		s.logFailure(logCtx, err)
	}
}

func (s *Service) publishChannelRemoved(channelID base.ChannelID) {
	if channelID == "" {
		return
	}
	s.mu.Lock()
	events := s.events
	logCtx := s.ctx
	s.mu.Unlock()
	if events == nil {
		return
	}
	data, err := json.Marshal(struct {
		ChannelID string `json:"channelID"`
	}{ChannelID: string(channelID)})
	if err != nil {
		return
	}
	if _, err := events.Publish(context.Background(), event.Event{
		ChannelID: string(channelID),
		Type:      event.ChannelRemoved,
		Time:      time.Now().UTC(),
		Data:      jsontext.Value(data),
	}); err != nil {
		s.logFailure(logCtx, err)
	}
}
