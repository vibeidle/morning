package http

import (
	"context"
	"sync/atomic"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/event"
	basehttp "github.com/vibeidle/morning/internal/base/http"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// handleReportEvent reports real-time events.
//
//	@Summary		Report real-time events
//	@Description	Registration is required; HTTP requests use the accessing API key with X-Channel-ID and X-Finger, or the bound tunnel identity. Local socket requests need no credential. events contains 1–200 facts and unknown envelope fields are ignored for forward compatibility. Event names use 2–4 dot-separated lowercase segments (<= 128 bytes); standard prefixes (message., subsession., channel., sync., tools., resources., contact., group., session., submessage.) are closed to the 8 standard channel events, and Morning-owned prefixes (run., outbox., pending_action., automation., bot., plugin., system., chat., view., event., morning., webhook., remote., directory.) plus channel.status, channel.offline, channel.directory.updated, and channel.removed are reserved. Individual events failing validation return notification="rejected" with reason without aborting remaining valid events in the batch. The sync service consumes sync.delta and returns accepted/duplicate/conflict/rejected per item without broadcasting to WebSocket or webhook. message.created validates the source message and commits its reference (filling envelope time from data.time when omitted); subsession.updated strips content/payload before committing to event_log; other durable channel events commit their JSON data before returning accepted. Only batch-level auth/identity mismatches, batch size/rate limits (429), or storage failures (5xx) abort the batch (preserving processed prefix results on failure). Each Channel may send 30 batches per second; an over-limit batch returns 429 and none of its events run.
//	@ID				reportEvent
//	@Tags			Channel access
//	@Accept			json
//	@Param			body	body	EventsReq	true	"Operation request; at most 1 MiB; unknown envelope fields are ignored; reject extra JSON values"
//	@Produce		json
//	@Failure		400		{object}	basehttp.Response	"Input or capabilities violate the contract"
//	@Failure		401		{object}	basehttp.Response	"Missing or invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Principal lacks resource permission"
//	@Failure		404		{object}	basehttp.Response	"Resource not found"
//	@Failure		409		{object}	basehttp.Response	"Binding or sync baseline conflict"
//	@Failure		429		{object}	basehttp.Response	"This Channel exceeded its batch rate; nothing in the batch ran"
//	@Failure		503		{object}	basehttp.Response	"Source offline, timeout, or service unavailable"
//	@Failure		default	{object}	basehttp.Response	"Business or storage failure; do not blindly retry writes"
//	@Produce		json
//	@Success		200	{object}	SuccessResp[EventsResp]
//	@Router			/api/channel/events [post]
//
//	@Security		BearerAuth
//	@Param			X-Channel-ID	header	string	true	"Registered Channel ID; the authenticated tunnel supplies identity without headers"
//	@Param			X-Finger		header	string	true	"Registered client fingerprint"
func (s *Service) handleReportEvent(c *gin.Context) {
	var request rawEventsReq
	if !readJSONAllowUnknown(c, &request) {
		return
	}
	results, err := s.channels.ReportRawEventBatch(c.Request.Context(), request.Events)
	if err != nil {
		if results != nil {
			basehttp.FailData(c, err, eventsResp(results))
			return
		}
		basehttp.Fail(c, err)
		return
	}
	basehttp.JSON(c, 200, eventsResp(results))
}

func eventsResp(results []model.EventReportResult) EventsResp {
	out := make([]EventResp, len(results))
	for i, result := range results {
		out[i] = EventResp{Notification: string(result.Notification), Reason: result.Reason}
	}
	return EventsResp{Events: out}
}

// handleEvents subscribes to real-time WebSocket notifications.
//
//	@Summary		Subscribe to real-time WebSocket notifications
//	@Description	Require a standard WebSocket handshake and same-origin Origin. Callers can omit channelID to subscribe to events they may read, or specify one Channel. Only administrators receive morning chat and Run/outbox/pending-action events; API keys receive only events for Channels they may currently read; specifying a Channel receives only its session events. Frames use CloudEvents 1.0 JSON; source locates the referenced resource: /channels/<channelID> for channel events, /runs/<runID> for run.finished, /outbox/<outboxID> for outbox events, /pending-actions/<actionID> for pending_action.updated, /bots/<botID> for bot.updated, /plugins/<name> for plugin events, /views/kv for view.kv_changed, and /chat/sessions/<sessionID> for morning chat; data is the event's named payload. Publish channel.status when a Channel connection becomes ready, disconnects, its heartbeat expires, or Close is called, with data {"online":true|false}; do not repeat the same status. No persistence or replay; events the caller cannot read are filtered before queueing. Each connection queues 256 events; when a slow client lets it overflow, the oldest events are discarded and the next frame is a morning.events.gap CloudEvent with source / and data {"dropped":N}, after which the client should query state again. Slow clients are not disconnected.
//	@ID				subscribeEvents
//	@Tags			Webhook
//	@Param			channelID				query	string	false	"Optional filter for one Channel"
//	@Param			Connection				header	string	true	"Upgrade"
//	@Param			Upgrade					header	string	true	"websocket"
//	@Param			Sec-WebSocket-Key		header	string	true	"Base64-encoded standard 16-byte random handshake key"
//	@Param			Sec-WebSocket-Version	header	string	true	"13"
//	@Produce		json
//	@Failure		400		{object}	basehttp.Response	"Input or capabilities violate the contract"
//	@Failure		401		{object}	basehttp.Response	"Missing or invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Principal lacks resource permission"
//	@Failure		404		{object}	basehttp.Response	"Resource not found"
//	@Failure		409		{object}	basehttp.Response	"Binding or sync baseline conflict"
//	@Failure		503		{object}	basehttp.Response	"Source offline, timeout, or service unavailable"
//	@Failure		default	{object}	basehttp.Response	"Business or storage failure; do not blindly retry writes"
//	@Success		101		"Protocol upgrade succeeded; this response has no JSON body"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/events [get]
func (s *Service) handleEvents(c *gin.Context) {
	var query EventsQuery
	if c.ShouldBindQuery(&query) != nil {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("Invalid event scope."))
		return
	}
	request := c.Request.Clone(c.Request.Context())
	initChanges := s.keyChanges()
	principal := auth.FromContext(c.Request.Context())
	if s.auth != nil {
		p, err := s.auth.Revalidate(request)
		if err != nil {
			basehttp.Fail(c, err)
			return
		}
		principal = p
	}
	if !principal.IsAdmin() && !principal.CanReadWorkspace() && !principal.AllChannels && len(principal.ChannelPermissions) == 0 {
		basehttp.Fail(c, errors.ErrPermissionDenied)
		return
	}
	channelID := query.ChannelID
	if channelID != "" {
		resource, err := s.channels.GetChannel(c.Request.Context(), channelID)
		if err != nil {
			basehttp.Fail(c, err)
			return
		}
		if !principal.CanReadChannel(string(resource.ID)) {
			basehttp.Fail(c, errors.ErrPermissionDenied)
			return
		}
		channelID = string(resource.ID)
	}
	var current atomic.Pointer[eventPrincipal]
	current.Store(&eventPrincipal{principal: principal, changes: initChanges})
	revalidate := func(ctx context.Context) (*auth.Principal, error) {
		changes := s.keyChanges()
		p, err := s.auth.Revalidate(request.WithContext(ctx))
		if err == nil {
			current.Store(&eventPrincipal{principal: p, changes: changes})
		}
		return p, err
	}
	freshPrincipal := func(ctx context.Context, force bool) (*auth.Principal, error) {
		state := current.Load()
		if force || state == nil || state.principal == nil {
			return revalidate(ctx)
		}
		if state.changes != nil {
			select {
			case <-state.changes:
				return revalidate(ctx)
			default:
			}
		}
		return state.principal, nil
	}
	serveReq := c.Request.WithContext(event.WithNonAdminFilter(c.Request.Context(), func() bool {
		state := current.Load()
		return state == nil || state.principal == nil || !state.principal.IsAdmin()
	}))
	s.events.Serve(c.Writer, serveReq, channelID, func(ctx context.Context, force bool) error {
		p, err := freshPrincipal(ctx, force)
		if err != nil {
			return err
		}
		if channelID != "" && !p.IsAdmin() && !p.CanReadChannel(channelID) {
			return errors.ErrPermissionDenied
		}
		if !p.IsAdmin() && !p.CanReadWorkspace() && !p.AllChannels && len(p.ChannelPermissions) == 0 {
			return errors.ErrPermissionDenied
		}
		return nil
	}, func(ctx context.Context, ev event.Event) (bool, error) {
		p, err := freshPrincipal(ctx, false)
		if err != nil {
			return false, err
		}
		if channelID != "" && !p.IsAdmin() && !p.CanReadChannel(channelID) {
			return false, errors.ErrPermissionDenied
		}
		if ev.ChatSessionID != "" {
			return p.IsAdmin(), nil
		}
		if ev.ChannelID != "" {
			if p.IsAdmin() {
				return true, nil
			}
			return p.CanReadChannel(ev.ChannelID), nil
		}
		return canDeliverNonChannelEvent(p, ev), nil
	}, admitEvents(&current))
}

// eventPrincipal is the latest revalidated principal of an event connection and the credential-change signal it was read under.
type eventPrincipal struct {
	principal *auth.Principal
	changes   <-chan struct{}
}

// canDeliverNonChannelEvent enforces zero-I/O visibility and :u:<viewerKey> isolation for plugin/view events.
func canDeliverNonChannelEvent(p *auth.Principal, ev event.Event) bool {
	if p == nil {
		return false
	}
	if ev.ViewerKey != "" {
		if auth.ViewerKey(p) != ev.ViewerKey {
			return false
		}
		if p.IsAdmin() {
			return true
		}
		return ev.Visibility == model.PluginVisibilityWorkspace && p.CanViewWorkspacePlugins()
	}
	if p.IsAdmin() {
		return true
	}
	if ev.Type == event.PluginViewEvent {
		return false
	}
	return ev.Visibility == model.PluginVisibilityWorkspace && p.CanViewWorkspacePlugins()
}

// admitEvents is Gate 2: the connection's queue-time zero-I/O filter. It reads the cached principal and
// internal Event metadata without touching the database, and is never stricter than current credentials.
func admitEvents(current *atomic.Pointer[eventPrincipal]) func(event.Event) bool {
	return func(ev event.Event) bool {
		state := current.Load()
		select {
		case <-state.changes:
			return true
		default:
		}
		p := state.principal
		if p == nil {
			return false
		}
		if ev.ChatSessionID != "" {
			return p.IsAdmin()
		}
		if ev.ChannelID != "" {
			return p.IsAdmin() || p.CanReadChannel(ev.ChannelID)
		}
		return canDeliverNonChannelEvent(p, ev)
	}
}

// keyChanges is nil without a key service, so the cached principal never goes stale.
func (s *Service) keyChanges() <-chan struct{} {
	if s.keys == nil {
		return nil
	}
	return s.keys.Changes()
}
