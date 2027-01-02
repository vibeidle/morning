package pipeline

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/id"
	"github.com/vibeidle/morning/pkg/xlog"
)

type webhookJob struct {
	cfg  model.Webhook
	ev   event.Event
	body []byte
}

// targetWorker isolates one enabled Webhook configuration generation's bounded queue (1024 items / 32 MiB)
// and shares a per-WebhookID 4-way concurrency semaphore across restarts/reloads so total concurrency for a target
// never exceeds targetWorkerConcurrency.
type targetWorker struct {
	svc          *Service
	id           base.WebhookID
	cfg          model.Webhook
	sem          chan struct{}
	mu           sync.Mutex
	queue        []webhookJob
	queuedByte   int
	pendingDrp   int64
	pendingFirst time.Time
	pendingLast  time.Time
	stopped      bool
	stopCh       chan struct{}
	stopOnce     sync.Once
	notify       chan struct{}
	dropNotify   chan struct{}
}

func newTargetWorker(svc *Service, row model.Webhook, sem chan struct{}) *targetWorker {
	return &targetWorker{
		svc:        svc,
		id:         row.ID,
		cfg:        row,
		sem:        sem,
		stopCh:     make(chan struct{}),
		notify:     make(chan struct{}, 1),
		dropNotify: make(chan struct{}, 1),
	}
}

func (w *targetWorker) start(ctx context.Context, wg *sync.WaitGroup) {
	concurrency := max(1, targetWorkerConcurrency)
	for range concurrency {
		wg.Go(func() { w.runDeliveryLoop(ctx) })
	}
	wg.Go(func() { w.runDropFlusher(ctx) })
}

func (w *targetWorker) stop() {
	w.stopOnce.Do(func() {
		w.mu.Lock()
		w.stopped = true
		w.queue = nil
		w.queuedByte = 0
		w.mu.Unlock()
		close(w.stopCh)
	})
}

func (w *targetWorker) enqueue(job webhookJob) {
	w.mu.Lock()
	if w.stopped {
		w.mu.Unlock()
		return
	}
	job.cfg = w.cfg
	maxItems := max(1, targetQueueMaxItems)
	maxBytes := max(1, targetQueueMaxBytes)
	if len(w.queue) >= maxItems || (len(w.queue) > 0 && w.queuedByte+len(job.body) > maxBytes) || len(job.body) > maxBytes {
		at := job.ev.AdmittedAt
		if at.IsZero() {
			at = job.ev.Time
		}
		if at.IsZero() {
			at = time.Now()
		}
		at = sqltype.NormalizeTime(at.UTC())
		if w.pendingDrp == 0 {
			w.pendingFirst = at
			w.pendingLast = at
		} else {
			if at.Before(w.pendingFirst) {
				w.pendingFirst = at
			}
			if at.After(w.pendingLast) {
				w.pendingLast = at
			}
		}
		w.pendingDrp++
		select {
		case w.dropNotify <- struct{}{}:
		default:
		}
		w.mu.Unlock()
		return
	}
	w.queue = append(w.queue, job)
	w.queuedByte += len(job.body)
	select {
	case w.notify <- struct{}{}:
	default:
	}
	w.mu.Unlock()
}

func (w *targetWorker) waitReady(ctx context.Context) bool {
	for {
		w.mu.Lock()
		stopped := w.stopped
		hasWork := len(w.queue) > 0
		w.mu.Unlock()
		if stopped {
			return false
		}
		if hasWork {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-w.stopCh:
			return false
		case <-w.notify:
		}
	}
}

func (w *targetWorker) popIfRunning() (webhookJob, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopped || len(w.queue) == 0 {
		return webhookJob{}, false
	}
	job := w.queue[0]
	w.queue[0] = webhookJob{}
	w.queue = w.queue[1:]
	if len(w.queue) == 0 {
		w.queue = nil
	} else {
		select {
		case w.notify <- struct{}{}:
		default:
		}
	}
	w.queuedByte -= len(job.body)
	return job, true
}

func (w *targetWorker) runDeliveryLoop(ctx context.Context) {
	for {
		if !w.waitReady(ctx) {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-w.stopCh:
			return
		case w.sem <- struct{}{}:
		}
		job, ok := w.popIfRunning()
		if !ok {
			<-w.sem
			continue
		}
		if _, err := w.svc.deliverOnce(ctx, job.cfg, job.ev, job.body, 1); err != nil {
			xlog.WithError(zerolog.Ctx(ctx).Error().Str("webhookID", string(job.cfg.ID)), err).Msg("Webhook call recording failed")
		}
		<-w.sem
	}
}

func (w *targetWorker) drainPendingDrops() (int64, time.Time, time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := w.pendingDrp
	first := w.pendingFirst
	last := w.pendingLast
	w.pendingDrp = 0
	w.pendingFirst = time.Time{}
	w.pendingLast = time.Time{}
	return n, first, last
}

func (w *targetWorker) flushDrops(ctx context.Context) {
	n, first, last := w.drainPendingDrops()
	if n <= 0 {
		return
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := w.svc.store.RecordWebhookDropWindow(writeCtx, w.id, first, last, n); err != nil {
		xlog.WithError(zerolog.Ctx(ctx).Warn().Str("webhookID", string(w.id)).Int64("dropped", n), err).Msg("Webhook drop recording failed")
		return
	}
	w.svc.notifyDropRecorded(writeCtx, w.id)
}

func (w *targetWorker) runDropFlusher(ctx context.Context) {
	defer w.flushDrops(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-w.stopCh:
			return
		case <-w.dropNotify:
			w.flushDrops(ctx)
		}
	}
}

type webhookEnvelope struct {
	ID        string         `json:"id,omitempty"`
	ChannelID string         `json:"channelID,omitempty"`
	Type      string         `json:"type"`
	Time      time.Time      `json:"time,omitzero"`
	Data      jsontext.Value `json:"data"`
}

type routingFields struct {
	SessionID    string `json:"sessionID"`
	BotID        string `json:"botID"`
	AutomationID string `json:"automationID"`
}

func sanitizePluginChangedEnvelope(raw []byte) []byte {
	if len(raw) == 0 {
		return raw
	}
	var fields map[string]jsontext.Value
	if err := json.Unmarshal(raw, &fields); err != nil {
		return raw
	}
	data, ok := fields["data"]
	if !ok {
		return raw
	}
	stripped, changed := model.StripSourceSessionID(data)
	if !changed {
		return raw
	}
	fields["data"] = stripped
	sanitized, err := json.Marshal(fields, json.Deterministic(true))
	if err != nil {
		return raw
	}
	return sanitized
}

func marshalWebhookBody(ev event.Event) ([]byte, error) {
	data := ev.Data
	if ev.Type == event.PluginChanged {
		if stripped, ok := model.StripSourceSessionID(data); ok {
			data = stripped
		}
	}
	return json.Marshal(webhookEnvelope{
		ID:        ev.ID,
		ChannelID: ev.ChannelID,
		Type:      ev.Type,
		Time:      ev.Time,
		Data:      data,
	}, base.LocalTimes)
}

// extractRoutingFields decodes only the fields required by domain, isolating each field
// so a type mismatch on an unrelated JSON member never aborts extraction of the needed field.
func extractRoutingFields(ev event.Event, domain event.Domain) routingFields {
	var f routingFields
	if len(ev.Data) == 0 || domain == event.DomainSystem {
		return f
	}
	var raw map[string]jsontext.Value
	if err := json.Unmarshal(ev.Data, &raw); err != nil {
		return f
	}
	switch domain {
	case event.DomainChannel:
		if v, ok := raw["sessionID"]; ok {
			_ = json.Unmarshal(v, &f.SessionID)
		}
	case event.DomainAutomation:
		if v, ok := raw["botID"]; ok {
			_ = json.Unmarshal(v, &f.BotID)
		}
		if v, ok := raw["automationID"]; ok {
			_ = json.Unmarshal(v, &f.AutomationID)
		}
	}
	return f
}

// MatchWebhookEvent evaluates whether an event matches a Webhook's exclusion policy, event patterns, and domain scope.
// Exported so the Events Hub drop-inference projection reuses the exact same matching semantics as live routing.
func (s *Service) MatchWebhookEvent(row model.Webhook, ev event.Event) bool {
	if event.WebhookExcluded(ev) {
		return false
	}
	domain := event.DomainOf(ev.Type)
	if domain == event.DomainChannel && ev.ChannelID == "" {
		return false
	}
	matchedEvent := false
	for _, p := range row.Events {
		if event.MatchPattern(p, ev.Type) {
			matchedEvent = true
			break
		}
	}
	if !matchedEvent {
		return false
	}
	var scope model.WebhookScope
	if !row.Scope.IsSQLNull() && len(row.Scope.Bytes()) > 0 {
		if decoded, err := row.Scope.Decode[model.WebhookScope](); err == nil {
			scope = decoded
		}
	}
	fields := extractRoutingFields(ev, domain)
	return s.matchesDomainScope(scope, ev, domain, fields)
}

func (s *Service) matchesDomainScope(scope model.WebhookScope, ev event.Event, domain event.Domain, fields routingFields) bool {
	switch domain {
	case event.DomainChannel:
		if scope.Channels == nil {
			return !event.CarriesContent(ev.Type) || fields.SessionID != ""
		}
		return model.MatchEventSessionRules(scope.Channels, ev.Type, base.ChannelID(ev.ChannelID), fields.SessionID, s.labelLookup(), s.sessionTargets, model.EmptyDeny)

	case event.DomainAutomation:
		if scope.Automations == nil {
			return true
		}
		if fields.BotID != "" && slices.Contains(scope.Automations.BotIDs, base.BotID(fields.BotID)) {
			return true
		}
		if fields.AutomationID != "" && slices.Contains(scope.Automations.AutomationIDs, base.TaskID(fields.AutomationID)) {
			return true
		}
		return false

	case event.DomainSystem:
		return true

	default:
		return false
	}
}

// dispatch matches ev against the pre-compiled routeTable with zero DB reads and enqueues non-blockingly
// into each matched Webhook's isolated per-target worker (deduplicated by WebhookID).
func (s *Service) dispatch(ctx context.Context, ev event.Event) {
	if event.WebhookExcluded(ev) {
		return
	}
	domain := event.DomainOf(ev.Type)
	if domain == event.DomainChannel && ev.ChannelID == "" {
		return
	}
	tbl := s.routes.Load()
	if tbl == nil || (len(tbl.exact) == 0 && len(tbl.globs) == 0) {
		return
	}

	var candidates []*compiledWebhook
	var seen map[base.WebhookID]struct{}
	if exactList := tbl.exact[ev.Type]; len(exactList) > 0 {
		candidates = append(candidates, exactList...)
		if len(tbl.globs) > 0 {
			seen = make(map[base.WebhookID]struct{}, len(exactList))
			for _, cw := range exactList {
				seen[cw.row.ID] = struct{}{}
			}
		}
	}
	for _, cw := range tbl.globs {
		if seen != nil {
			if _, dup := seen[cw.row.ID]; dup {
				continue
			}
		}
		matched := false
		for _, pattern := range cw.patterns {
			if event.MatchPattern(pattern, ev.Type) {
				matched = true
				break
			}
		}
		if matched {
			candidates = append(candidates, cw)
			if seen != nil {
				seen[cw.row.ID] = struct{}{}
			}
		}
	}
	if len(candidates) == 0 {
		return
	}

	fields := extractRoutingFields(ev, domain)
	var raw []byte
	for _, cw := range candidates {
		if !s.matchesDomainScope(cw.scope, ev, domain, fields) {
			continue
		}
		if raw == nil {
			if ev.ID == "" {
				ev.ID = id.NewTypeID("evt")
			}
			var err error
			raw, err = marshalWebhookBody(ev)
			if err != nil {
				xlog.WithError(zerolog.Ctx(ctx).Warn().Str("event", ev.Type), err).Msg("Webhook event marshaling failed")
				return
			}
		}
		if cw.worker != nil {
			cw.worker.enqueue(webhookJob{ev: ev, body: raw})
		}
	}
}

// deliverOnce executes a single HTTP POST without redirects or automatic retries, records the webhook_calls row directly,
// and emits event.outcome_updated only when the event was durably committed to event_log.
// Passing attemptNo == 0 assigns the next attempt_no atomically inside SaveWebhookCall.
func (s *Service) deliverOnce(ctx context.Context, row model.Webhook, ev event.Event, body []byte, attemptNo int64) (model.WebhookCall, error) {
	if ev.ID == "" {
		ev.ID = id.NewTypeID("evt")
	}
	now := time.Now().UTC()
	eventBody, err := sqltype.ParseJSON(body)
	if err != nil {
		return model.WebhookCall{}, err
	}
	call := model.WebhookCall{
		ID:           base.NewWebhookCallID(),
		AttemptNo:    attemptNo,
		WebhookID:    row.ID,
		EventID:      ev.ID,
		EventType:    ev.Type,
		EventDurable: ev.Durable,
		URL:          row.URL,
		Event:        eventBody,
		Status:       "failed",
		StartedAt:    now,
	}
	timestamp := strconv.FormatInt(now.Unix(), 10)
	key, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(row.Secret, "whsec_"))
	if err != nil {
		return model.WebhookCall{}, err
	}
	signature := hmac.New(sha256.New, key)
	fmt.Fprintf(signature, "%s.%s.", ev.ID, timestamp)
	signature.Write(body)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, row.URL, bytes.NewReader(body))
	if err != nil {
		return model.WebhookCall{}, err
	}
	req.GetBody = nil
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("webhook-id", ev.ID)
	req.Header.Set("webhook-timestamp", timestamp)
	req.Header.Set("webhook-signature", "v1,"+base64.StdEncoding.EncodeToString(signature.Sum(nil)))

	response, err := s.client.Do(req)
	if err == nil {
		call.StatusCode = response.StatusCode
		data, readErr := io.ReadAll(io.LimitReader(response.Body, (64<<10)+1))
		response.Body.Close()
		call.ResponseTruncated = len(data) > 64<<10
		call.ResponseBody = strings.ReplaceAll(strings.ToValidUTF8(string(data[:min(len(data), 64<<10)]), "?"), "\x00", "?")
		err = readErr
		if err == nil && (call.StatusCode < 200 || call.StatusCode >= 300) {
			err = fmt.Errorf("HTTP %d", call.StatusCode)
		}
	}
	if err != nil {
		call.Error = err.Error()
	} else {
		call.Status = "succeeded"
	}
	call.FinishedAt = time.Now().UTC()
	call.DurationMs = call.FinishedAt.Sub(call.StartedAt).Milliseconds()
	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if saveErr := s.store.SaveWebhookCall(recordCtx, &call); saveErr != nil {
		return call, saveErr
	}
	if s.events != nil && ev.ID != "" && ev.Durable {
		s.publishOutcomeUpdated(recordCtx, ev.ID)
	}
	return call, nil
}

func (s *Service) publishOutcomeUpdated(ctx context.Context, eventID string) {
	if s.events == nil || eventID == "" {
		return
	}
	data, err := json.Marshal(struct {
		EventIDs []string `json:"eventIDs"`
	}{EventIDs: []string{eventID}})
	if err != nil {
		return
	}
	_, _ = s.events.Publish(ctx, event.Event{
		Type: event.EventOutcomeUpdated,
		Time: time.Now(),
		Data: jsontext.Value(data),
	})
}

// TestWebhook sends a single synchronous webhook.test diagnostic event to webhookID without automatic retries.
func (s *Service) TestWebhook(ctx context.Context, webhookID base.WebhookID) (model.WebhookCall, error) {
	row, err := s.Webhook(ctx, webhookID)
	if err != nil {
		return model.WebhookCall{}, err
	}
	data, err := json.Marshal(map[string]any{
		"webhookID": string(row.ID),
		"test":      true,
	})
	if err != nil {
		return model.WebhookCall{}, err
	}
	ev := event.Event{
		ID:   id.NewTypeID("evt"),
		Type: "webhook.test",
		Time: time.Now(),
		Data: jsontext.Value(data),
	}
	body, err := marshalWebhookBody(ev)
	if err != nil {
		return model.WebhookCall{}, err
	}
	return s.deliverOnce(ctx, row, ev, body, 1)
}

// ProbeWebhookURL sends a single synchronous webhook.test diagnostic event to an unsaved or modified URL
// without writing a webhook_calls row. When webhookID is set and secret is empty, it reuses the saved webhook's secret;
// otherwise it validates secret or signs with an ephemeral 32-byte key.
func (s *Service) ProbeWebhookURL(ctx context.Context, rawURL, secret string, webhookID base.WebhookID) (model.WebhookProbeResult, error) {
	if err := validateWebhookURL(rawURL); err != nil {
		return model.WebhookProbeResult{}, err
	}
	var key []byte
	switch {
	case secret != "":
		var err error
		key, err = validateWebhookSecret(secret)
		if err != nil {
			return model.WebhookProbeResult{}, err
		}
	case webhookID != "":
		row, err := s.Webhook(ctx, webhookID)
		if err != nil {
			return model.WebhookProbeResult{}, err
		}
		key, err = validateWebhookSecret(row.Secret)
		if err != nil {
			return model.WebhookProbeResult{}, err
		}
	default:
		key = make([]byte, 32)
		if _, err := rand.Read(key); err != nil {
			return model.WebhookProbeResult{}, err
		}
	}

	payload := map[string]any{"test": true}
	if webhookID != "" {
		payload["webhookID"] = string(webhookID)
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return model.WebhookProbeResult{}, err
	}
	ev := event.Event{
		ID:   id.NewTypeID("evt"),
		Type: "webhook.test",
		Time: time.Now(),
		Data: jsontext.Value(data),
	}
	body, err := marshalWebhookBody(ev)
	if err != nil {
		return model.WebhookProbeResult{}, err
	}

	startedAt := time.Now().UTC()
	timestamp := strconv.FormatInt(startedAt.Unix(), 10)
	signature := hmac.New(sha256.New, key)
	fmt.Fprintf(signature, "%s.%s.", ev.ID, timestamp)
	signature.Write(body)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rawURL, bytes.NewReader(body))
	if err != nil {
		return model.WebhookProbeResult{}, err
	}
	req.GetBody = nil
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("webhook-id", ev.ID)
	req.Header.Set("webhook-timestamp", timestamp)
	req.Header.Set("webhook-signature", "v1,"+base64.StdEncoding.EncodeToString(signature.Sum(nil)))

	var res model.WebhookProbeResult
	response, err := s.client.Do(req)
	if err == nil {
		res.StatusCode = response.StatusCode
		_, readErr := io.ReadAll(io.LimitReader(response.Body, (64<<10)+1))
		response.Body.Close()
		err = readErr
		if err == nil && (res.StatusCode < 200 || res.StatusCode >= 300) {
			err = fmt.Errorf("HTTP %d", res.StatusCode)
		}
	}
	res.LatencyMs = time.Since(startedAt).Milliseconds()
	if err != nil {
		res.Error = err.Error()
	} else {
		res.OK = true
	}
	return res, nil
}

// RedeliverCall manually resends one prior delivery using the Webhook's current URL and Secret,
// preserving the original event_id (and webhook-id header) while incrementing attempt_no.
// Returns 409 Conflict if the Webhook is disabled or deleted.
func (s *Service) RedeliverCall(ctx context.Context, webhookID base.WebhookID, callID base.WebhookCallID) (model.WebhookCall, error) {
	if err := webhookID.Validate(); err != nil {
		return model.WebhookCall{}, err
	}
	if err := callID.Validate(); err != nil {
		return model.WebhookCall{}, err
	}
	row, err := s.store.Webhook(ctx, webhookID)
	if err != nil {
		if errors.Is(err, errors.ErrNotFound) {
			return model.WebhookCall{}, errors.ErrConflict.New("Webhook has been deleted")
		}
		return model.WebhookCall{}, err
	}
	if row.Status != "enabled" {
		return model.WebhookCall{}, errors.ErrConflict.New("Webhook is disabled")
	}
	orig, err := s.store.WebhookCall(ctx, webhookID, callID)
	if err != nil {
		return model.WebhookCall{}, err
	}
	eventID := orig.EventID
	if eventID == "" {
		eventID = id.NewTypeID("evt")
	}
	ev := event.Event{
		ID:      eventID,
		Type:    orig.EventType,
		Durable: orig.EventDurable,
	}
	raw := orig.Event.Bytes()
	if orig.EventType == event.PluginChanged {
		raw = sanitizePluginChangedEnvelope(raw)
	}
	return s.deliverOnce(ctx, row, ev, raw, 0)
}

// Calls returns retained deliveries even after deleting the webhook configuration.
func (s *Service) Calls(ctx context.Context, id base.WebhookID, status string, after base.WebhookCallID, before string, limit int) ([]model.WebhookCall, error) {
	if err := id.Validate(); err != nil {
		return nil, err
	}
	switch status {
	case "", "succeeded", "failed":
	default:
		return nil, errors.ErrInvalidArgument.Newf("Unsupported webhook call status %q", status)
	}
	if after != "" {
		if err := after.Validate(); err != nil {
			return nil, err
		}
	}
	if limit < 1 || limit > 500 {
		return nil, errors.ErrInvalidArgument
	}
	return s.store.WebhookCalls(ctx, id, status, after, before, limit)
}
