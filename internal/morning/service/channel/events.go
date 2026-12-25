package channel

import (
	"bytes"
	"container/list"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"slices"
	"sync"
	"time"

	"github.com/vibeidle/morning/internal/base/channelclient"
	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// Each Channel may report eventBatchRate batches per second with bursts of eventBatchBurst; an over-limit batch is rejected whole.
const (
	eventBatchRate        = 30
	eventBatchBurst       = 30
	maxEventBatchSize     = 200
	maxEventLimiterBucket = 10000
)

type eventBatchLimiter struct {
	mu      sync.Mutex
	rate    float64
	burst   float64
	buckets map[base.ChannelID]*eventBatchBucket
	lru     *list.List
	now     func() time.Time
}

type eventBatchBucket struct {
	id     base.ChannelID
	tokens float64
	last   time.Time
	elem   *list.Element
}

func newEventBatchLimiter(rate, burst float64) *eventBatchLimiter {
	return &eventBatchLimiter{
		rate:    rate,
		burst:   burst,
		buckets: make(map[base.ChannelID]*eventBatchBucket),
		lru:     list.New(),
		now:     time.Now,
	}
}

func (l *eventBatchLimiter) allow(id base.ChannelID) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	b := l.buckets[id]
	if b == nil {
		if len(l.buckets) >= maxEventLimiterBucket {
			if back := l.lru.Back(); back != nil {
				entry := back.Value.(*eventBatchBucket)
				delete(l.buckets, entry.id)
				l.lru.Remove(back)
			}
		}
		b = &eventBatchBucket{id: id, tokens: l.burst, last: now}
		b.elem = l.lru.PushFront(b)
		l.buckets[id] = b
	} else {
		l.lru.MoveToFront(b.elem)
	}
	if elapsed := now.Sub(b.last).Seconds(); elapsed > 0 {
		b.tokens = min(l.burst, b.tokens+elapsed*l.rate)
		b.last = now
	}
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// SetEventBatchLimit replaces the per-Channel event batch rate limiter parameters and clock; intended for tests.
func (s *Service) SetEventBatchLimit(rate, burst float64, now func() time.Time) {
	l := newEventBatchLimiter(rate, burst)
	if now != nil {
		l.now = now
	}
	s.eventLimit.Store(l)
}

// EventService publishes and subscribes by event name; actual consumers interpret the payload.
type EventService interface {
	Publish(context.Context, event.Event) (event.PublishResult, error)
	PublishBatch(context.Context, []model.EventBatchItem) ([]event.PublishResult, error)
	Subscribe(string, string) (*event.Subscription, error)
}

type parsedMessageEvent struct {
	channelclient.MessageResp
	GroupID   string `json:"groupID"`
	ContactID string `json:"contactID"`
}

type stagedEvent struct {
	incoming  base.ChannelEvent
	fact      event.Event
	parsedMsg *parsedMessageEvent
	ref       *model.EventLog
}

type rawOrParsedEvent struct {
	raw    jsontext.Value
	parsed *base.ChannelEvent
}

type segmentEntry struct {
	rejected *model.EventReportResult
	staged   stagedEvent
}

func rejectedEvent(reason string) model.EventReportResult {
	return model.EventReportResult{Notification: event.Rejected, Reason: reason}
}

func isControlEvent(eventType string) bool {
	return eventType == event.SyncDelta || eventType == event.ChannelUpdated || eventType == event.ToolsChanged || eventType == event.ResourcesChanged
}

func (s *Service) hasEventAdmission() bool {
	if s.events == nil {
		return false
	}
	if checker, ok := s.events.(interface{ HasAdmission() bool }); ok {
		return checker.HasAdmission()
	}
	return true
}

// ReportEventBatch validates batch bounds, enforces the per-Channel batch rate limit, verifies
// source identity ownership, and admits events in segmented batches. Individual events that fail
// validation are returned as rejected with a concise reason without aborting the batch. Control
// events (sync.delta, channel.updated, tools.changed, resources.changed) flush preceding normal
// events first and channel.updated refreshes SelfID before subsequent events convert messages.
// Each normal segment executes inside one ApplySession: batch identity activity updates,
// single-transaction AppendEventBatch, batch backup enqueue, and 1-hop fanout.
func (s *Service) ReportEventBatch(ctx context.Context, incoming []base.ChannelEvent) ([]model.EventReportResult, error) {
	if len(incoming) == 0 || len(incoming) > maxEventBatchSize {
		return nil, errors.ErrInvalidArgument.New("Expected 1 to 200 events.")
	}
	info, ok := s.GetBoundInfo(ctx)
	if !ok {
		return nil, errors.ErrUnauthenticated
	}
	if limiter := s.eventLimit.Load(); limiter != nil && !limiter.allow(info.ID) {
		return nil, errors.ErrResourceExhausted.New("Channel event batch rate exceeded; resend the whole batch later.")
	}
	items := make([]rawOrParsedEvent, len(incoming))
	for i := range incoming {
		items[i] = rawOrParsedEvent{parsed: &incoming[i]}
	}
	return s.reportEventItems(ctx, info, items)
}

// ReportRawEventBatch decodes each raw event JSON object individually so a single malformed
// envelope field (e.g. invalid time string or non-string type) rejects only that item while
// remaining valid events in the batch continue processing normally.
func (s *Service) ReportRawEventBatch(ctx context.Context, incoming []jsontext.Value) ([]model.EventReportResult, error) {
	if len(incoming) == 0 || len(incoming) > maxEventBatchSize {
		return nil, errors.ErrInvalidArgument.New("Expected 1 to 200 events.")
	}
	info, ok := s.GetBoundInfo(ctx)
	if !ok {
		return nil, errors.ErrUnauthenticated
	}
	if limiter := s.eventLimit.Load(); limiter != nil && !limiter.allow(info.ID) {
		return nil, errors.ErrResourceExhausted.New("Channel event batch rate exceeded; resend the whole batch later.")
	}
	items := make([]rawOrParsedEvent, len(incoming))
	for i, raw := range incoming {
		items[i] = rawOrParsedEvent{raw: raw}
	}
	return s.reportEventItems(ctx, info, items)
}

func checkRawEventIdentity(trimmed []byte, info model.Channel) error {
	var fields map[string]jsontext.Value
	if err := json.Unmarshal(trimmed, &fields); err != nil {
		return nil
	}
	if rawCT, ok := fields["channelType"]; ok {
		var ct string
		if json.Unmarshal(rawCT, &ct) == nil && ct != "" && ct != info.ChannelType {
			return errors.ErrPermissionDenied
		}
	}
	if rawAcct, ok := fields["accountID"]; ok {
		var acct string
		if json.Unmarshal(rawAcct, &acct) == nil && acct != "" && acct != info.AccountID {
			return errors.ErrPermissionDenied
		}
	}
	return nil
}

func (s *Service) reportEventItems(ctx context.Context, info model.Channel, items []rawOrParsedEvent) ([]model.EventReportResult, error) {
	results := make([]model.EventReportResult, 0, len(items))
	entries := make([]segmentEntry, 0, len(items))

	reject := func(reason string) {
		r := rejectedEvent(reason)
		entries = append(entries, segmentEntry{rejected: &r})
	}

	flushSegment := func() error {
		if len(entries) == 0 {
			return nil
		}
		valid := make([]stagedEvent, 0, len(entries))
		for _, entry := range entries {
			if entry.rejected == nil {
				valid = append(valid, entry.staged)
			}
		}
		var segResults []event.PublishResult
		if len(valid) > 0 {
			var err error
			segResults, err = s.commitNormalSegment(ctx, info, valid)
			if err != nil {
				entries = entries[:0]
				return err
			}
		}
		vi := 0
		for _, entry := range entries {
			if entry.rejected != nil {
				results = append(results, *entry.rejected)
			} else {
				results = append(results, model.EventReportResult{Notification: segResults[vi]})
				vi++
			}
		}
		entries = entries[:0]
		return nil
	}

	for _, item := range items {
		var ev base.ChannelEvent
		if item.parsed != nil {
			ev = *item.parsed
		} else {
			trimmed := bytes.TrimSpace(item.raw)
			if len(trimmed) == 0 || trimmed[0] != '{' {
				reject("Event must be a JSON object.")
				continue
			}
			if err := checkRawEventIdentity(trimmed, info); err != nil {
				if flushErr := flushSegment(); flushErr != nil {
					return results, flushErr
				}
				return results, err
			}
			if err := json.Unmarshal(trimmed, &ev, jsontext.AllowDuplicateNames(false)); err != nil {
				reject("Invalid event envelope.")
				continue
			}
		}

		if ev.ChannelType != "" && ev.ChannelType != info.ChannelType || ev.AccountID != "" && ev.AccountID != info.AccountID {
			if err := flushSegment(); err != nil {
				return results, err
			}
			return results, errors.ErrPermissionDenied
		}
		ev.ChannelType, ev.AccountID = info.ChannelType, info.AccountID

		if reason := event.ChannelEventRejectionReason(ev.Type); reason != "" {
			reject(reason)
			continue
		}
		if err := base.ValidateTime(ev.Time); err != nil {
			report := errors.Describe(err)
			reason := report.Detail
			if reason == "" {
				reason = report.Message
			}
			reject(reason)
			continue
		}
		data := bytes.TrimSpace(ev.Data)
		if len(data) == 0 || len(data) > 1<<20 || !ev.Data.IsValid() || data[0] != '{' {
			reject("Event data must be a JSON object of at most 1 MiB.")
			continue
		}

		if isControlEvent(ev.Type) {
			if err := flushSegment(); err != nil {
				return results, err
			}
			res, updatedInfo, err := s.handleControlEvent(ctx, info, ev)
			if err != nil {
				return results, err
			}
			info = updatedInfo
			results = append(results, res)
			continue
		}

		fact := event.Event{ChannelID: string(info.ID), Type: ev.Type, Data: slices.Clone(ev.Data)}
		if ev.Time != nil {
			fact.Time = *ev.Time
		}
		staged := stagedEvent{incoming: ev, fact: fact}
		switch ev.Type {
		case model.MessageCreated:
			var parsed parsedMessageEvent
			if err := json.Unmarshal(ev.Data, &parsed); err != nil {
				reject("Invalid message.created payload.")
				continue
			}
			converted, err := MessageValue(parsed.MessageResp, info.ID, info.SelfID)
			if err != nil {
				reject("Invalid message.created payload.")
				continue
			}
			if staged.fact.Time.IsZero() && !converted.Time.IsZero() {
				staged.fact.Time = converted.Time
			}
			staged.parsedMsg = &parsed
		case "message.updated":
			var parsed channelclient.MessageResp
			if err := json.Unmarshal(ev.Data, &parsed); err != nil {
				reject("Invalid message.updated payload.")
				continue
			}
			if _, err := MessageValue(parsed, info.ID, info.SelfID); err != nil {
				reject("Invalid message.updated payload.")
				continue
			}
		case "message.removed":
			var ref channelclient.MessageRemoved
			if err := json.Unmarshal(ev.Data, &ref); err != nil || !base.ValidKey(ref.SessionID) || !base.ValidKey(ref.ID) {
				reject("Invalid message.removed payload.")
				continue
			}
		case event.SubsessionUpdated:
			var thread channelclient.SubsessionResp
			if err := json.Unmarshal(ev.Data, &thread); err != nil || !base.ValidKey(thread.ID) || !base.ValidKey(thread.SessionID) || !base.ValidKey(thread.AnchorMessageID) {
				reject("Invalid subsession.updated payload.")
				continue
			}
			if _, err := SubsessionValue(thread, info.ID); err != nil {
				reject("Invalid subsession.updated payload.")
				continue
			}
		}
		if ev.Type != model.MessageCreated && model.DurableEventType(ev.Type) {
			ref, err := model.ChannelEventReference(staged.fact)
			if err != nil {
				reject("Event data is not storable.")
				continue
			}
			staged.ref = &ref
		}
		entries = append(entries, segmentEntry{staged: staged})
	}
	if err := flushSegment(); err != nil {
		return results, err
	}
	return results, nil
}

func (s *Service) commitNormalSegment(ctx context.Context, info model.Channel, segment []stagedEvent) ([]event.PublishResult, error) {
	var segResults []event.PublishResult
	err := s.ApplySession(ctx, func() error {
		cur := info
		if bound, ok := s.GetBoundInfo(ctx); ok {
			cur = bound
		}
		batchItems := make([]model.EventBatchItem, len(segment))
		backupItems := make([]*backupEvent, len(segment))
		var activities []model.IdentityActivity

		durableAdmission := s.hasEventAdmission()
		for i, st := range segment {
			item := model.EventBatchItem{Event: st.fact}
			switch st.fact.Type {
			case model.MessageCreated:
				converted, err := MessageValue(st.parsedMsg.MessageResp, cur.ID, cur.SelfID)
				if err != nil {
					return errors.ErrInvalidArgument.New("Invalid message event")
				}
				if item.Event.Time.IsZero() && !converted.Time.IsZero() {
					item.Event.Time = converted.Time
				}
				if durableAdmission {
					ref := model.MessageEventReference(converted)
					item.Reference = &ref
				}

				ts := time.Now().UTC()
				if !st.parsedMsg.Time.IsZero() {
					ts = st.parsedMsg.Time.UTC()
				} else if st.incoming.Time != nil && !st.incoming.Time.IsZero() {
					ts = st.incoming.Time.UTC()
				}
				if cands := s.observeMessageActivity(ctx, cur, st.parsedMsg.SessionID, st.parsedMsg.GroupID, st.parsedMsg.ContactID, st.parsedMsg.SenderID, st.parsedMsg.SenderName, st.parsedMsg.SessionName, ts); len(cands) > 0 {
					activities = append(activities, cands...)
				}
				if s.backups != nil {
					backupItems[i] = &backupEvent{channelID: cur.ID, kind: model.MessageCreated, message: converted}
				}
			default:
				if durableAdmission && st.ref != nil {
					refCopy := *st.ref
					item.Reference = &refCopy
				}
				if s.backups != nil && (st.fact.Type == "message.updated" || st.fact.Type == "message.removed" || st.fact.Type == event.SubsessionUpdated) {
					if decoded, err := decodeBackupEvent(cur.ID, cur.SelfID, st.fact.Type, st.fact.Data); err == nil {
						backupItems[i] = &decoded
					}
				}
			}
			batchItems[i] = item
		}

		pubResults := make([]event.PublishResult, len(segment))
		for i := range pubResults {
			pubResults[i] = event.NoSubscribers
		}
		if s.events != nil {
			res, err := s.events.PublishBatch(ctx, batchItems)
			if err != nil {
				return err
			}
			pubResults = res
		}
		s.flushMessageActivities(ctx, cur.ID, activities)
		if s.backups != nil {
			for i, bItem := range backupItems {
				if bItem == nil {
					continue
				}
				bRes := s.backups.enqueueDecoded(*bItem)
				if bRes == event.Accepted || pubResults[i] == event.NoSubscribers {
					pubResults[i] = bRes
				}
			}
		}
		segResults = pubResults
		return nil
	})
	if err != nil {
		return nil, err
	}
	return segResults, nil
}

func (s *Service) handleControlEvent(ctx context.Context, info model.Channel, incoming base.ChannelEvent) (model.EventReportResult, model.Channel, error) {
	switch incoming.Type {
	case event.SyncDelta:
		res, err := s.reportSyncDelta(ctx, info.ID, incoming.Data)
		return res, info, err
	case event.ToolsChanged, event.ResourcesChanged:
		if err := s.ApplySession(ctx, func() error { return nil }); err != nil {
			return model.EventReportResult{}, info, err
		}
		s.refreshToolsAsync(info.ID)
		return model.EventReportResult{Notification: event.Accepted}, info, nil
	case event.ChannelUpdated:
		var source channelclient.InfoResp
		if json.Unmarshal(incoming.Data, &source) != nil {
			return rejectedEvent("Invalid channel.updated payload."), info, nil
		}
		fact := event.Event{ChannelID: string(info.ID), Type: incoming.Type, Data: slices.Clone(incoming.Data)}
		if incoming.Time != nil {
			fact.Time = *incoming.Time
		}
		preRef, err := model.ChannelEventReference(fact)
		if err != nil {
			return rejectedEvent("Event data is not storable."), info, nil
		}
		updatedInfo := info
		invalidPayload := false
		if err := s.ApplySession(ctx, func() error {
			current, ok := s.GetBoundInfo(ctx)
			if !ok {
				return errors.ErrUnauthenticated
			}
			updated, err := withInfo(current, source)
			if err != nil || updated.Validate() != nil {
				invalidPayload = true
				return nil
			}
			saved, err := s.store.SaveInfo(ctx, updated)
			if err == nil {
				updatedInfo = saved
				s.mu.Lock()
				if binding := s.bindings[info.ID]; binding != nil {
					binding.info = saved
					s.notifyAdvertisements()
				}
				s.mu.Unlock()
			}
			return err
		}); err != nil {
			return model.EventReportResult{}, info, err
		}
		if invalidPayload {
			return rejectedEvent("Invalid channel.updated payload."), info, nil
		}
		var ref *model.EventLog
		if s.hasEventAdmission() {
			refCopy := preRef
			ref = &refCopy
		}
		result := event.NoSubscribers
		if err := s.ApplySession(ctx, func() error {
			if s.events == nil {
				return nil
			}
			res, err := s.events.PublishBatch(ctx, []model.EventBatchItem{{Event: fact, Reference: ref}})
			if err != nil {
				return err
			}
			if len(res) > 0 {
				result = res[0]
			}
			return nil
		}); err != nil {
			return model.EventReportResult{}, updatedInfo, err
		}
		return model.EventReportResult{Notification: result}, updatedInfo, nil
	default:
		return model.EventReportResult{Notification: event.NoSubscribers}, info, nil
	}
}

// ReportEvent handles a single Channel event through the same segmented admission pipeline.
func (s *Service) ReportEvent(ctx context.Context, incoming base.ChannelEvent) (event.PublishResult, error) {
	info, ok := s.GetBoundInfo(ctx)
	if !ok || info.ChannelType != incoming.ChannelType || info.AccountID != incoming.AccountID {
		return "", errors.ErrUnauthenticated
	}
	results, err := s.reportEventItems(ctx, info, []rawOrParsedEvent{{parsed: &incoming}})
	if err != nil {
		return "", err
	}
	return results[0].Notification, nil
}

func (s *Service) reportSyncDelta(ctx context.Context, id base.ChannelID, raw []byte) (model.EventReportResult, error) {
	if err := s.requireTool(id, channelclient.ToolSyncPull); err != nil {
		if errors.Is(err, errors.ErrUnavailable) {
			return model.EventReportResult{Notification: "conflict"}, nil
		}
		return rejectedEvent("Channel does not declare sync.pull."), nil
	}
	var wire channelclient.SyncDelta
	if json.Unmarshal(raw, &wire) != nil || wire.Seq < 1 && !wire.FullSyncRequired {
		return rejectedEvent("Invalid sync.delta payload."), nil
	}
	if !wire.FullSyncRequired {
		contacts, groups, members := map[string]bool{}, map[string]bool{}, map[string]bool{}
		for _, contact := range wire.Contacts {
			if contacts[contact.ID] {
				return rejectedEvent("Duplicate contact ID in sync.delta."), nil
			}
			contacts[contact.ID] = true
		}
		for _, id := range wire.RemovedContactIDs {
			if !base.ValidKey(id) || contacts[id] {
				return rejectedEvent("Invalid removed contact ID in sync.delta."), nil
			}
			contacts[id] = true
		}
		for _, group := range wire.Groups {
			if groups[group.ID] {
				return rejectedEvent("Duplicate group ID in sync.delta."), nil
			}
			groups[group.ID] = true
			for _, member := range group.Members {
				key := group.ID + "\x00" + member.ContactID
				if members[key] {
					return rejectedEvent("Duplicate group member in sync.delta."), nil
				}
				members[key] = true
			}
		}
		for _, id := range wire.RemovedGroupIDs {
			if !base.ValidKey(id) || groups[id] {
				return rejectedEvent("Invalid removed group ID in sync.delta."), nil
			}
			groups[id] = true
		}
	}
	delta := model.SyncDelta{Seq: wire.Seq, RemovedContactIDs: wire.RemovedContactIDs, RemovedGroupIDs: wire.RemovedGroupIDs, FullSyncRequired: wire.FullSyncRequired}
	if !wire.FullSyncRequired {
		for _, source := range wire.Contacts {
			value, err := ContactValue(source, id)
			if err != nil {
				return rejectedEvent("Invalid contact in sync.delta."), nil
			}
			delta.Contacts = append(delta.Contacts, value)
		}
		for _, source := range wire.Groups {
			value, err := GroupValue(source, id)
			if err != nil {
				return rejectedEvent("Invalid group in sync.delta."), nil
			}
			delta.Groups = append(delta.Groups, value)
			for _, member := range source.Members {
				value, err := GroupMemberValue(member, id, source.ID)
				if err != nil {
					return rejectedEvent("Invalid group member in sync.delta."), nil
				}
				delta.Members = append(delta.Members, value)
			}
		}
	}
	err := s.applySyncDelta(ctx, string(id), delta)
	switch {
	case errors.Is(err, errSyncDuplicate):
		return model.EventReportResult{Notification: "duplicate"}, nil
	case errors.Is(err, base.ErrSyncInvalid), errors.Is(err, errors.ErrConflict):
		return model.EventReportResult{Notification: "conflict"}, nil
	case errors.Is(err, errors.ErrInvalidArgument):
		return rejectedEvent("Invalid sync.delta payload."), nil
	case err != nil:
		return model.EventReportResult{}, err
	default:
		return model.EventReportResult{Notification: event.Accepted}, nil
	}
}
