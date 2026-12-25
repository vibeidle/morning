// Package events publishes and subscribes by event name and forwards raw events to WebSocket observers.
package events

import (
	"bufio"
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/vibeidle/morning/internal/base/channelclient"
	"github.com/vibeidle/morning/internal/base/event"
	basehttp "github.com/vibeidle/morning/internal/base/http"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/id"
)

// CloudEvent is the WebSocket JSON format; ID is the local instance's evt_ UUIDv7 stamped at Hub publish entry.
// Source locates the referenced resource: /channels/<channelID>, /runs/<runID>, /outbox/<outboxID>, /bots/<botID>, or /chat/sessions/<sessionID>.
// Data preserves the source's raw JSON payload.
type CloudEvent struct {
	SpecVersion     string         `json:"specversion"`
	ID              string         `json:"id"`
	Source          string         `json:"source"`
	Type            string         `json:"type"`
	Time            time.Time      `json:"time,omitzero"`
	DataContentType string         `json:"datacontenttype"`
	Data            jsontext.Value `json:"data" swaggertype:"object"`
}

// EventsGap tells a WebSocket client that its queue overflowed; data.dropped counts the discarded events.
const EventsGap = event.EventsGap

const (
	peerQueueSize     = 256
	observerQueueSize = 512
	subQueueSize      = 256
	subAllQueueSize   = 1024
)

// HubStats exposes lock-free publish and drop counters for diagnostics and health checks.
type HubStats struct {
	Published       uint64
	SubDropped      uint64
	ObserverDropped uint64
	WSDropped       uint64
}

type notification struct {
	// value is the raw event; read permission is checked against its referenced resource when dequeued.
	value event.Event
	data  []byte
	// nonAdminData, when non-nil, is the pre-serialized frame with admin-only fields stripped in struct form.
	nonAdminData []byte
}

// peer queues at most peerQueueSize notifications; a full queue discards its oldest entry and counts it in dropped.
type peer struct {
	channelID string
	admit     func(event.Event) bool
	queue     chan notification
	dropped   atomic.Int64
	cancel    context.CancelFunc
}

// subTable is an immutable fan-out snapshot swapped atomically on cold-path registration changes.
type subTable struct {
	byType    map[string][]*event.Subscription
	all       []*event.Subscription
	observers []*event.Subscription
	peers     []*peer
}

// Hub owns 1-hop lock-free subscriptions, live observers, and WebSocket connections.
type Hub struct {
	store          *db.Store
	convertMessage func(channelclient.MessageResp, base.ChannelID, string) (model.Message, error)

	mu        sync.Mutex
	subs      map[*event.Subscription]string
	observers map[*event.Subscription]bool
	peers     map[*peer]bool
	closed    atomic.Bool
	table     atomic.Pointer[subTable]

	published       atomic.Uint64
	subDropped      atomic.Uint64
	observerDropped atomic.Uint64
	wsDropped       atomic.Uint64

	typesMu    sync.RWMutex
	typesGen   uint64
	knownTypes map[string]uint64

	// appended holds at most one pending wake after a durable commit; the log stays authoritative.
	appended chan struct{}
	wg       sync.WaitGroup
}

// New creates the 1-hop event hub; business consumers Subscribe as needed while WebSockets observe raw envelopes.
func New() (*Hub, error) {
	h := &Hub{
		subs:       make(map[*event.Subscription]string),
		observers:  make(map[*event.Subscription]bool),
		peers:      make(map[*peer]bool),
		knownTypes: make(map[string]uint64),
		appended:   make(chan struct{}, 1),
	}
	h.table.Store(&subTable{})
	return h, nil
}

// RecordEventType records a newly observed durable event type in the hub's in-memory discovery set.
func (h *Hub) RecordEventType(name string) {
	if name == "" {
		return
	}
	h.typesMu.RLock()
	if gen, ok := h.knownTypes[name]; ok && gen == h.typesGen {
		h.typesMu.RUnlock()
		return
	}
	h.typesMu.RUnlock()
	h.typesMu.Lock()
	h.knownTypes[name] = h.typesGen
	h.typesMu.Unlock()
}

// BeginTypeSync advances the type-discovery generation before a DB refresh so types recorded
// concurrently during the refresh carry gen >= returned value and are never lost on swap.
func (h *Hub) BeginTypeSync() uint64 {
	h.typesMu.Lock()
	h.typesGen++
	gen := h.typesGen
	h.typesMu.Unlock()
	return gen
}

// FinishTypeSync atomically replaces knownTypes with dbTypes union any types recorded at or after syncGen,
// evicting pruned and unreferenced types cleanly without losing newly admitted types.
func (h *Hub) FinishTypeSync(syncGen uint64, dbTypes []string) {
	h.typesMu.Lock()
	next := make(map[string]uint64, len(dbTypes))
	for _, name := range dbTypes {
		if name != "" {
			next[name] = syncGen
		}
	}
	for name, recordedGen := range h.knownTypes {
		if recordedGen >= syncGen {
			next[name] = recordedGen
		}
	}
	h.knownTypes = next
	h.typesMu.Unlock()
}

// KnownEventTypes returns all durable event types currently tracked in memory (unsorted copy).
func (h *Hub) KnownEventTypes() []string {
	h.typesMu.RLock()
	out := make([]string, 0, len(h.knownTypes))
	for name := range h.knownTypes {
		out = append(out, name)
	}
	h.typesMu.RUnlock()
	return out
}

// Stats returns a snapshot of the hub's atomic publish and drop counters.
func (h *Hub) Stats() HubStats {
	return HubStats{
		Published:       h.published.Load(),
		SubDropped:      h.subDropped.Load(),
		ObserverDropped: h.observerDropped.Load(),
		WSDropped:       h.wsDropped.Load(),
	}
}

// Appended wakes the single durable log consumer after commits; wakes coalesce and only reduce scan latency.
func (h *Hub) Appended() <-chan struct{} { return h.appended }

// SetAdmission installs durable message admission before accepting Channel connections.
// Conversion stays owned by the Channel domain and is injected by assembly.
func (h *Hub) SetAdmission(store *db.Store, convert func(channelclient.MessageResp, base.ChannelID, string) (model.Message, error)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.store, h.convertMessage = store, convert
}

// HasAdmission reports whether durable event_log storage is attached to this hub.
func (h *Hub) HasAdmission() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.store != nil
}

func (h *Hub) rebuildTableLocked() {
	next := &subTable{
		byType:    make(map[string][]*event.Subscription),
		observers: make([]*event.Subscription, 0, len(h.observers)),
		peers:     make([]*peer, 0, len(h.peers)),
	}
	for sub, topic := range h.subs {
		if topic == "" {
			next.all = append(next.all, sub)
		} else {
			next.byType[topic] = append(next.byType[topic], sub)
		}
	}
	for obs := range h.observers {
		next.observers = append(next.observers, obs)
	}
	for p := range h.peers {
		next.peers = append(next.peers, p)
	}
	h.table.Store(next)
}

// Subscribe registers a 1-hop subscription for a single non-chat event type.
// Consumers must select on both sub.Events() and sub.Done(); data channels are never closed.
func (h *Hub) Subscribe(name, _ string) (*event.Subscription, error) {
	if name == "" {
		return nil, errors.ErrInvalidArgument.New("Event subscription name is required")
	}
	return h.addSubscription(name)
}

// SubscribeAll registers a 1-hop subscription receiving all published events.
func (h *Hub) SubscribeAll(_ string) (*event.Subscription, error) {
	return h.addSubscription("")
}

func (h *Hub) addSubscription(topic string) (*event.Subscription, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed.Load() {
		return nil, event.ErrClosed
	}
	capacity := subQueueSize
	if topic == "" {
		capacity = subAllQueueSize
	}
	var sub *event.Subscription
	sub = event.NewSubscription(capacity, func() {
		h.mu.Lock()
		if _, ok := h.subs[sub]; ok {
			delete(h.subs, sub)
			h.rebuildTableLocked()
		}
		h.mu.Unlock()
	})
	h.subs[sub] = topic
	h.rebuildTableLocked()
	return sub, nil
}

// Publish stamps a fresh local evt_ ID, commits any local durable Channel event, and fans out lock-free in 1 hop.
// A committed event is accepted even if volatile delivery has no subscribers or drops.
func (h *Hub) Publish(ctx context.Context, value event.Event) (result event.PublishResult, publishErr error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if h.closed.Load() {
		return "", event.ErrClosed
	}
	value.ID = id.NewTypeID("evt")
	committed, admittedAt, err := h.commit(ctx, value)
	if err != nil {
		return "", err
	}
	value.Durable = committed
	value.AdmittedAt = admittedAt
	result, err = h.fanout(value)
	if committed {
		return event.Accepted, nil
	}
	return result, err
}

// PublishBatch stamps local evt_ IDs on every item, commits all pre-validated durable references in a single
// AppendEventBatch transaction, updates the in-memory type discovery set, wakes the consumer once, and fans out lock-free.
// If the DB commit fails, no item in the batch is acknowledged or fanned out.
func (h *Hub) PublishBatch(ctx context.Context, items []model.EventBatchItem) ([]event.PublishResult, error) {
	if len(items) == 0 {
		return nil, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if h.closed.Load() {
		return nil, event.ErrClosed
	}
	h.mu.Lock()
	closed, store := h.closed.Load(), h.store
	h.mu.Unlock()
	if closed {
		return nil, event.ErrClosed
	}
	durable := make([]*model.EventLog, 0, len(items))
	for i := range items {
		items[i].Event.ID = id.NewTypeID("evt")
		if items[i].Reference != nil {
			items[i].Reference.EventID = items[i].Event.ID
			durable = append(durable, items[i].Reference)
		}
	}
	if len(durable) > 0 && store != nil {
		if err := store.AppendEventBatch(ctx, durable); err != nil {
			return nil, err
		}
		for _, ref := range durable {
			h.RecordEventType(ref.Type)
		}
		select {
		case h.appended <- struct{}{}:
		default:
		}
	}
	results := make([]event.PublishResult, len(items))
	for i := range items {
		if items[i].Reference != nil && store != nil {
			items[i].Event.Durable = true
			items[i].Event.AdmittedAt = items[i].Reference.AdmittedAt
		} else {
			items[i].Event.Durable = false
		}
		res, err := h.fanout(items[i].Event)
		if items[i].Reference != nil && store != nil {
			results[i] = event.Accepted
			continue
		}
		if err != nil {
			return results[:i], err
		}
		results[i] = res
	}
	return results, nil
}

// PublishRemote ingests a link-forwarded event: always regenerates a local evt_ ID, persists ONLY remote message.created
// (reading the latest Channel.SelfID from storage), and fans out lock-free.
func (h *Hub) PublishRemote(ctx context.Context, value event.Event) (event.PublishResult, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if h.closed.Load() {
		return "", event.ErrClosed
	}
	value.ID = id.NewTypeID("evt")
	committed := false
	if value.Type == model.MessageCreated && value.ChatSessionID == "" && value.ChannelID != "" {
		h.mu.Lock()
		closed, store, convertMessage := h.closed.Load(), h.store, h.convertMessage
		h.mu.Unlock()
		if closed {
			return "", event.ErrClosed
		}
		if store != nil && convertMessage != nil {
			channel, err := store.Channel(ctx, value.ChannelID)
			if err != nil {
				return "", err
			}
			var raw channelclient.MessageResp
			if err := json.Unmarshal(value.Data, &raw); err != nil {
				return "", errors.ErrInvalidArgument.New("Invalid message event")
			}
			converted, err := convertMessage(raw, channel.ID, channel.SelfID)
			if err != nil {
				return "", errors.ErrInvalidArgument.New("Invalid message event")
			}
			ref := model.MessageEventReference(converted)
			ref.EventID = value.ID
			if err := store.AppendEventBatch(ctx, []*model.EventLog{&ref}); err != nil {
				return "", err
			}
			h.RecordEventType(ref.Type)
			select {
			case h.appended <- struct{}{}:
			default:
			}
			committed = true
			value.AdmittedAt = ref.AdmittedAt
		}
	}
	value.Durable = committed
	result, err := h.fanout(value)
	if committed {
		return event.Accepted, nil
	}
	return result, err
}

// fanout delivers value to all subscribers, observers, and matching WebSocket peers without taking h.mu.
func (h *Hub) fanout(value event.Event) (event.PublishResult, error) {
	if h.closed.Load() {
		return "", event.ErrClosed
	}
	h.published.Add(1)
	tbl := h.table.Load()
	result := event.NoSubscribers

	deliverSub := func(sub *event.Subscription) {
		if sub.TrySend(value) {
			if result == event.NoSubscribers {
				result = event.Accepted
			}
			return
		}
		h.subDropped.Add(1)
		result = event.Dropped
	}
	if value.ChatSessionID == "" {
		for _, sub := range tbl.byType[value.Type] {
			deliverSub(sub)
		}
	}
	for _, sub := range tbl.all {
		deliverSub(sub)
	}

	for _, obs := range tbl.observers {
		if obs.TrySend(value) {
			if result == event.NoSubscribers {
				result = event.Accepted
			}
			continue
		}
		h.observerDropped.Add(1)
		result = event.Dropped
	}

	var data, nonAdminData []byte
	for _, p := range tbl.peers {
		if p.channelID != "" && (value.ChatSessionID != "" || p.channelID != value.ChannelID) {
			continue
		}
		if p.admit != nil && !p.admit(value) {
			continue
		}
		if data == nil {
			ce := CloudEvent{
				SpecVersion:     "1.0",
				ID:              value.ID,
				Source:          eventSource(value),
				Type:            value.Type,
				Time:            value.Time,
				DataContentType: "application/json",
				Data:            value.Data,
			}
			var err error
			data, err = json.Marshal(ce, base.LocalTimes)
			if err != nil {
				return result, err
			}
			if value.Type == event.PluginChanged {
				if stripped, changed := stripSourceSessionID(value.Data); changed {
					ce.Data = stripped
					if sanitized, sErr := json.Marshal(ce, base.LocalTimes); sErr == nil {
						nonAdminData = sanitized
					}
				}
			}
		}
		notice := notification{value: value, data: data, nonAdminData: nonAdminData}
		select {
		case p.queue <- notice:
			if result == event.NoSubscribers {
				result = event.Accepted
			}
			continue
		default:
		}
		select {
		case <-p.queue:
			p.dropped.Add(1)
			h.wsDropped.Add(1)
		default:
		}
		select {
		case p.queue <- notice:
		default:
			p.dropped.Add(1)
			h.wsDropped.Add(1)
		}
		result = event.Dropped
	}
	return result, nil
}

// PublishPluginEvent persists a plugin-emitted event (plugin.<pkg>.<name>) into event_log with depth,
// updates the in-memory type discovery set, wakes the scanEvents automation consumer, and fans out lock-free.
func (h *Hub) PublishPluginEvent(ctx context.Context, value event.Event, depth int) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if !strings.HasPrefix(value.Type, "plugin.") || !model.EventTriggerType(value.Type) || value.ChannelID != "" || value.ChatSessionID != "" || depth < 0 {
		return 0, errors.ErrInvalidArgument.New("Invalid plugin event")
	}
	data, err := sqltype.ParseJSON(value.Data)
	if err != nil || data.IsSQLNull() || len(data.Bytes()) == 0 || data.Bytes()[0] != '{' {
		return 0, errors.ErrInvalidArgument.New("Plugin event data must be a JSON object")
	}
	if value.Time.IsZero() {
		value.Time = time.Now().UTC()
	}
	if value.Visibility == "" {
		value.Visibility = model.PluginVisibilityAdmin
	}

	h.mu.Lock()
	closed, store := h.closed.Load(), h.store
	h.mu.Unlock()
	if closed {
		return 0, event.ErrClosed
	}

	value.ID = id.NewTypeID("evt")
	var seq int64
	if store != nil {
		ref := model.EventLog{
			EventID:   value.ID,
			Type:      value.Type,
			ChannelID: "",
			SessionID: model.EventSessionID(value.Data),
			Data:      data,
			Depth:     depth,
			Time:      value.Time,
		}
		if err := store.AppendEvent(ctx, &ref); err != nil {
			return 0, err
		}
		seq = ref.Sequence
		value.Durable = true
		value.AdmittedAt = ref.AdmittedAt
		h.RecordEventType(ref.Type)
		select {
		case h.appended <- struct{}{}:
		default:
		}
	}

	if h.closed.Load() {
		return seq, nil
	}
	_, _ = h.fanout(value)
	return seq, nil
}

// commit appends a durable event and reports whether it was committed along with its admitted_at timestamp; without admission storage events stay volatile.
func (h *Hub) commit(ctx context.Context, value event.Event) (bool, time.Time, error) {
	message := value.Type == model.MessageCreated && value.ChatSessionID == ""
	if !message && (value.ChatSessionID != "" || value.ChannelID == "" || len(value.Visited) > 0 || !model.DurableEventType(value.Type)) {
		return false, time.Time{}, nil
	}
	h.mu.Lock()
	closed, store, convertMessage := h.closed.Load(), h.store, h.convertMessage
	h.mu.Unlock()
	if closed {
		return false, time.Time{}, event.ErrClosed
	}
	if store == nil {
		return false, time.Time{}, nil
	}
	var reference model.EventLog
	if message {
		channel, err := store.Channel(ctx, value.ChannelID)
		if err != nil {
			return false, time.Time{}, err
		}
		var raw channelclient.MessageResp
		if err := json.Unmarshal(value.Data, &raw); err != nil {
			return false, time.Time{}, errors.ErrInvalidArgument.New("Invalid message event")
		}
		converted, err := convertMessage(raw, channel.ID, channel.SelfID)
		if err != nil {
			return false, time.Time{}, errors.ErrInvalidArgument.New("Invalid message event")
		}
		reference = model.MessageEventReference(converted)
	} else {
		var err error
		if reference, err = model.ChannelEventReference(value); err != nil {
			return false, time.Time{}, err
		}
	}
	reference.EventID = value.ID
	if err := store.AppendEventBatch(ctx, []*model.EventLog{&reference}); err != nil {
		return false, time.Time{}, err
	}
	h.RecordEventType(reference.Type)
	select {
	case h.appended <- struct{}{}:
	default:
	}
	return true, reference.AdmittedAt, nil
}

// stripSourceSessionID strips the admin-only sourceSessionID field from a plugin.changed data object before CloudEvent serialization.
func stripSourceSessionID(data jsontext.Value) (jsontext.Value, bool) {
	return model.StripSourceSessionID(data)
}

// Serve requires resource authorization before invocation. An empty channelID is only for authorized global operations subscriptions,
// which receive all readable events; connections with a channelID receive only that Channel's session events.
// authorize(ctx, force) validates credentials: force=true runs full revalidation on the 30s heartbeat (handling Cookie expiry),
// while force=false performs a zero-DB check against credential-change signals before every gap or event frame write.
// admit is a fast, non-blocking filter applied before queueing; readable remains authoritative at dequeue.
func (h *Hub) Serve(w http.ResponseWriter, r *http.Request, channelID string, authorize func(context.Context, bool) error, readable func(context.Context, event.Event) (bool, error), admit func(event.Event) bool) {
	ctx, cancel := context.WithCancel(r.Context())
	p := &peer{channelID: channelID, admit: admit, queue: make(chan notification, peerQueueSize), cancel: cancel}
	h.mu.Lock()
	if h.closed.Load() || len(h.peers) >= 128 {
		h.mu.Unlock()
		cancel()
		_ = basehttp.WriteError(w, r, errors.ErrUnavailable.New("WebSocket event capacity is unavailable."))
		return
	}
	h.peers[p] = true
	h.rebuildTableLocked()
	h.wg.Add(1)
	h.mu.Unlock()
	defer func() {
		cancel()
		h.mu.Lock()
		delete(h.peers, p)
		h.rebuildTableLocked()
		h.mu.Unlock()
		h.wg.Done()
	}()
	upgrade := &upgradeWriter{ResponseWriter: w, request: r, ctx: ctx}
	defer func() {
		if upgrade.stop != nil {
			upgrade.stop()
		}
	}()
	conn, err := websocket.Accept(upgrade, r.WithContext(ctx), nil)
	if err != nil {
		return
	}
	defer conn.CloseNow()
	if err := upgrade.conn.SetDeadline(time.Time{}); err != nil {
		return
	}
	conn.SetReadLimit(1024)
	readDone := make(chan struct{})
	go func() { defer close(readDone); defer cancel(); _, _, _ = conn.Read(ctx) }()
	defer func() { cancel(); _ = conn.CloseNow(); <-readDone }()
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if authorize != nil && authorize(ctx, true) != nil {
				return
			}
			pingCtx, stop := context.WithTimeout(ctx, 5*time.Second)
			err := conn.Ping(pingCtx)
			stop()
			if err != nil {
				return
			}
		case notice := <-p.queue:
			if dropped := p.dropped.Swap(0); dropped > 0 {
				if authorize != nil && authorize(ctx, false) != nil {
					return
				}
				if writeGap(ctx, conn, dropped) != nil {
					return
				}
			}
			if readable != nil {
				allowed, err := readable(ctx, notice.value)
				if err != nil {
					return
				}
				if !allowed {
					continue
				}
			}
			if authorize != nil && authorize(ctx, false) != nil {
				return
			}
			if readable != nil {
				allowed, err := readable(ctx, notice.value)
				if err != nil {
					return
				}
				if !allowed {
					continue
				}
			}
			frame := notice.data
			if notice.nonAdminData != nil {
				if isNonAdmin := event.NonAdminFilterFromContext(r.Context()); isNonAdmin != nil && isNonAdmin() {
					frame = notice.nonAdminData
				}
			}
			writeCtx, stop := context.WithTimeout(ctx, 5*time.Second)
			err := conn.Write(writeCtx, websocket.MessageText, frame)
			stop()
			if err != nil {
				return
			}
		}
	}
}

// writeGap reports events discarded since the previous frame; they are all older than the next delivered event, so the gap precedes it.
func writeGap(ctx context.Context, conn *websocket.Conn, dropped int64) error {
	data, err := json.Marshal(CloudEvent{SpecVersion: "1.0", ID: id.NewTypeID("evt"), Source: "/", Type: EventsGap, Time: time.Now(), DataContentType: "application/json", Data: jsontext.Value(fmt.Sprintf(`{"dropped":%d}`, dropped))}, base.LocalTimes)
	if err != nil {
		return err
	}
	writeCtx, stop := context.WithTimeout(ctx, 5*time.Second)
	defer stop()
	return conn.Write(writeCtx, websocket.MessageText, data)
}

// eventSource derives the CloudEvent source from the event's referenced resource, falling back to / without a Channel or locatable resource.
func eventSource(value event.Event) string {
	if value.ChatSessionID != "" {
		return "/chat/sessions/" + value.ChatSessionID
	}
	if value.ChannelID != "" {
		return "/channels/" + value.ChannelID
	}
	var kind, resID string
	switch {
	case value.Type == event.RunFinished:
		kind, resID = "runs", dataString(value.Data, "runID")
	case value.Type == event.RemoteUpdated:
		kind, resID = "remotes", dataString(value.Data, "remoteID")
	case strings.HasPrefix(value.Type, "outbox."):
		kind, resID = "outbox", dataString(value.Data, "outboxID")
	case strings.HasPrefix(value.Type, "pending_action."):
		kind, resID = "pending-actions", dataString(value.Data, "actionID")
	case value.Type == event.BotUpdated:
		kind, resID = "bots", dataString(value.Data, "botID")
	case value.Type == event.PluginChanged || value.Type == event.PluginConfigChanged:
		kind, resID = "plugins", dataString(value.Data, "name")
	case value.Type == event.PluginViewEvent:
		kind, resID = "plugins", dataString(value.Data, "plugin")
	case value.Type == event.ViewKVChanged:
		if rest, ok := strings.CutPrefix(dataString(value.Data, "scope"), "plugin:"); ok && rest != "" {
			pkg, _, _ := strings.Cut(rest, ":")
			if pkg != "" {
				kind, resID = "plugins", pkg
			} else {
				return "/views/kv"
			}
		} else {
			return "/views/kv"
		}
	}
	if resID == "" {
		return "/"
	}
	return "/" + kind + "/" + resID
}

// dataString reads a top-level string field, treating parse failures as absence.
func dataString(data jsontext.Value, name string) string {
	var fields map[string]jsontext.Value
	if err := json.Unmarshal(data, &fields); err != nil {
		return ""
	}
	var value string
	if err := json.Unmarshal(fields[name], &value); err != nil {
		return ""
	}
	return value
}

// Keep handshake errors in the application response format and explicitly own
// the hijacked socket deadline/cancellation; net/http no longer manages it.
type upgradeWriter struct {
	http.ResponseWriter
	request *http.Request
	ctx     context.Context
	conn    net.Conn
	stop    func() bool
	failed  bool
}

// WriteHeader preserves upgrade responses and emits consistent business JSON errors on handshake failure.
func (w *upgradeWriter) WriteHeader(status int) {
	if status == http.StatusSwitchingProtocols {
		w.ResponseWriter.WriteHeader(status)
		return
	}
	if w.failed {
		return
	}
	w.failed = true
	err := errors.ErrBadRequest.New("Invalid WebSocket upgrade request.")
	if status == http.StatusForbidden {
		err = errors.ErrPermissionDenied.New("WebSocket origin is not allowed.")
	}
	_ = basehttp.WriteError(w.ResponseWriter, w.request, err)
}

// Write discards duplicate library bodies after a handshake error has already been written.
func (w *upgradeWriter) Write(p []byte) (int, error) {
	if w.failed {
		return len(p), nil
	}
	return w.ResponseWriter.Write(p)
}

// Hijack hands over the connection, sets a handshake deadline, and binds connection cleanup to request cancellation.
func (w *upgradeWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if writer, ok := w.ResponseWriter.(interface{ WriteHeaderNow() }); ok {
		writer.WriteHeaderNow()
	}
	conn, rw, err := http.NewResponseController(w.ResponseWriter).Hijack()
	if err != nil {
		return nil, nil, err
	}
	w.conn = conn
	if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	w.stop = context.AfterFunc(w.ctx, func() { _ = conn.Close() })
	return conn, rw, nil
}

// Close stops admission, signals all subscriptions via Done(), closes observers and WebSocket connections, and waits for handlers to exit.
func (h *Hub) Close() error {
	h.mu.Lock()
	h.closed.Store(true)
	subs := make([]*event.Subscription, 0, len(h.subs))
	for sub := range h.subs {
		subs = append(subs, sub)
		delete(h.subs, sub)
	}
	observers := make([]*event.Subscription, 0, len(h.observers))
	for obs := range h.observers {
		observers = append(observers, obs)
		delete(h.observers, obs)
	}
	peers := make([]*peer, 0, len(h.peers))
	for p := range h.peers {
		peers = append(peers, p)
	}
	h.table.Store(&subTable{})
	h.mu.Unlock()

	for _, sub := range subs {
		sub.MarkDone()
	}
	for _, obs := range observers {
		obs.MarkDone()
	}
	for _, p := range peers {
		p.cancel()
	}
	h.wg.Wait()
	return nil
}

// Observe registers a live raw-envelope consumer with a 512-entry bounded queue.
// A full queue drops new events; stop/Close signals Done() without ever closing the data channel.
func (h *Hub) Observe() (*event.Subscription, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed.Load() {
		return nil, event.ErrClosed
	}
	var entry *event.Subscription
	entry = event.NewSubscription(observerQueueSize, func() {
		h.mu.Lock()
		if h.observers[entry] {
			delete(h.observers, entry)
			h.rebuildTableLocked()
		}
		h.mu.Unlock()
	})
	h.observers[entry] = true
	h.rebuildTableLocked()
	return entry, nil
}
