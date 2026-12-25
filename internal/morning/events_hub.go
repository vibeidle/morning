package morning

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	channelservice "github.com/vibeidle/morning/internal/morning/service/channel"
	eventservice "github.com/vibeidle/morning/internal/morning/service/events"
	pipelineservice "github.com/vibeidle/morning/internal/morning/service/pipeline"
	taskservice "github.com/vibeidle/morning/internal/morning/service/task"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

const (
	eventsHealthCacheTTL    = 30 * time.Second
	maxExpandedTypeInParams = 500
	maxCoalesceChainHops    = 10000
)

var eventsTypesCacheTTL = 30 * time.Second

type eventsHubService struct {
	store    *db.Store
	events   *eventservice.Hub
	tasks    *taskservice.Service
	pipeline *pipelineservice.Service
	channels *channelservice.Service

	typesRefreshMu sync.Mutex
	typesMu        sync.Mutex
	typesCache     []string
	typesCacheTime time.Time

	healthMu        sync.Mutex
	healthCache     model.EventHealth
	healthCacheTime time.Time
}

// NewEventsHubService constructs the read-only Events Hub query, diagnostic, type discovery, and health service.
func NewEventsHubService(store *db.Store, events *eventservice.Hub, tasks *taskservice.Service, pipeline *pipelineservice.Service, channels *channelservice.Service) *eventsHubService {
	return &eventsHubService{
		store:    store,
		events:   events,
		tasks:    tasks,
		pipeline: pipeline,
		channels: channels,
	}
}

func (s *eventsHubService) cachedBaseEventTypes(ctx context.Context) ([]string, error) {
	s.typesMu.Lock()
	if !s.typesCacheTime.IsZero() && time.Since(s.typesCacheTime) < eventsTypesCacheTTL {
		out := slices.Clone(s.typesCache)
		s.typesMu.Unlock()
		return out, nil
	}
	s.typesMu.Unlock()

	s.typesRefreshMu.Lock()
	defer s.typesRefreshMu.Unlock()

	s.typesMu.Lock()
	if !s.typesCacheTime.IsZero() && time.Since(s.typesCacheTime) < eventsTypesCacheTTL {
		out := slices.Clone(s.typesCache)
		s.typesMu.Unlock()
		return out, nil
	}
	s.typesMu.Unlock()

	var syncGen uint64
	if s.events != nil {
		syncGen = s.events.BeginTypeSync()
	}

	dbTypes, err := s.store.DistinctEventLogTypes(ctx)
	if err != nil {
		return nil, err
	}
	refTypes, err := s.store.ReferencedEventTypes(ctx)
	if err != nil {
		return nil, err
	}
	if s.events != nil {
		s.events.FinishTypeSync(syncGen, dbTypes)
	}
	builtins := event.BuiltinEvents()
	set := make(map[string]struct{}, len(builtins)+len(dbTypes)+len(refTypes))
	for _, b := range builtins {
		set[b.Type] = struct{}{}
	}
	for _, name := range dbTypes {
		if name != "" {
			set[name] = struct{}{}
		}
	}
	for _, name := range refTypes {
		if name != "" && !event.HasGlobMeta(name) && !event.WebhookExcludedName(name) {
			set[name] = struct{}{}
		}
	}
	out := make([]string, 0, len(set))
	for name := range set {
		out = append(out, name)
	}
	slices.Sort(out)

	s.typesMu.Lock()
	s.typesCache = slices.Clone(out)
	s.typesCacheTime = time.Now()
	s.typesMu.Unlock()
	return out, nil
}

// EventTypes returns all discovered and built-in event types, merging newly appended in-memory types immediately.
func (s *eventsHubService) EventTypes(ctx context.Context) ([]model.EventTypeInfo, error) {
	baseTypes, err := s.cachedBaseEventTypes(ctx)
	if err != nil {
		return nil, err
	}
	set := make(map[string]struct{}, len(baseTypes)+8)
	for _, name := range baseTypes {
		set[name] = struct{}{}
	}
	if s.events != nil {
		for _, name := range s.events.KnownEventTypes() {
			if name != "" {
				set[name] = struct{}{}
			}
		}
	}
	builtins := event.BuiltinEvents()
	items := make([]model.EventTypeInfo, 0, len(set))
	for _, b := range builtins {
		delete(set, b.Type)
		items = append(items, model.EventTypeInfo{
			Type:               b.Type,
			Builtin:            true,
			Domain:             b.Domain,
			Durable:            b.Durable,
			WebhookEligible:    b.WebhookEligible,
			AutomationEligible: b.AutomationEligible,
		})
	}
	custom := make([]string, 0, len(set))
	for name := range set {
		custom = append(custom, name)
	}
	slices.Sort(custom)
	for _, name := range custom {
		items = append(items, model.EventTypeInfo{
			Type:               name,
			Builtin:            false,
			Domain:             event.DomainOf(name),
			Durable:            event.DurableEventType(name),
			WebhookEligible:    !event.WebhookExcludedName(name),
			AutomationEligible: !event.AutomationExcluded(name),
		})
	}
	return items, nil
}

func (s *eventsHubService) expandTypeFilter(ctx context.Context, rawPatterns []string) (exactTypes []string, fallbackPatterns []string, shortCircuitEmpty bool, err error) {
	if len(rawPatterns) == 0 {
		return nil, nil, false, nil
	}
	if len(rawPatterns) > 50 {
		return nil, nil, false, errors.ErrInvalidArgument.New("At most 50 type filters are allowed")
	}
	var hasGlob bool
	for _, p := range rawPatterns {
		if event.HasGlobMeta(p) {
			hasGlob = true
			if _, err := path.Match(p, ""); err != nil {
				return nil, nil, false, errors.ErrInvalidArgument.Newf("Invalid event type pattern %q", p)
			}
		}
	}
	if !hasGlob {
		seen := make(map[string]struct{}, len(rawPatterns))
		out := make([]string, 0, len(rawPatterns))
		for _, p := range rawPatterns {
			if _, ok := seen[p]; !ok {
				seen[p] = struct{}{}
				out = append(out, p)
			}
		}
		return out, nil, false, nil
	}
	known, err := s.EventTypes(ctx)
	if err != nil {
		return nil, nil, false, err
	}
	seen := make(map[string]struct{})
	var expanded []string
	for _, p := range rawPatterns {
		if !event.HasGlobMeta(p) {
			if _, ok := seen[p]; !ok {
				seen[p] = struct{}{}
				expanded = append(expanded, p)
			}
			continue
		}
		for _, info := range known {
			if event.MatchPattern(p, info.Type) {
				if _, ok := seen[info.Type]; !ok {
					seen[info.Type] = struct{}{}
					expanded = append(expanded, info.Type)
				}
			}
		}
	}
	if len(expanded) == 0 {
		return nil, nil, true, nil
	}
	if len(expanded) > maxExpandedTypeInParams {
		seenPat := make(map[string]struct{}, len(rawPatterns))
		pats := make([]string, 0, len(rawPatterns))
		for _, p := range rawPatterns {
			if _, ok := seenPat[p]; !ok {
				seenPat[p] = struct{}{}
				pats = append(pats, p)
			}
		}
		return nil, pats, false, nil
	}
	slices.Sort(expanded)
	return expanded, nil, false, nil
}

func routingEventForDropCheck(ev model.EventLog) event.Event {
	res := ev.Event()
	if ev.Type == model.MessageCreated && ev.SessionID != "" && len(res.Data) == 0 {
		if raw, err := json.Marshal(map[string]string{"sessionID": ev.SessionID}); err == nil {
			res.Data = jsontext.Value(raw)
		}
	}
	return res
}

func webhookDisplayName(w model.Webhook) string {
	if name := strings.TrimSpace(w.Name); name != "" {
		return name
	}
	if u, err := url.Parse(w.URL); err == nil && u.Host != "" {
		return u.Host
	}
	return w.URL
}

func dropOverlapsEvent(drop model.WebhookDrop, evTime time.Time) bool {
	if evTime.IsZero() {
		return false
	}
	return !evTime.Before(drop.StartedAt) && !evTime.After(drop.EndedAt)
}

// ListEventLog returns a descending-sequence page of durable events enriched with batch-loaded
// Automation outcomes, Webhook delivery outcomes, and inferred possible Webhook drops.
func (s *eventsHubService) ListEventLog(ctx context.Context, q model.EventLogQuery) (model.EventLogPage, error) {
	var page model.EventLogPage
	page.Items = []model.EventLogSummary{}

	coverageFrom, err := s.store.EventLogCoverageFrom(ctx)
	if err != nil {
		return page, err
	}
	page.CoverageFrom = coverageFrom

	if len(q.EventIDs) > 200 {
		return page, errors.ErrInvalidArgument.New("At most 200 ids are allowed")
	}
	if q.After != "" && q.Before != "" {
		return page, errors.ErrInvalidArgument.New("after and before cursors are mutually exclusive")
	}
	var afterSeq, beforeSeq int64
	if q.After != "" {
		v, pErr := strconv.ParseInt(q.After, 10, 64)
		if pErr != nil || v < 1 {
			return page, errors.ErrInvalidArgument.New("Invalid after cursor")
		}
		afterSeq = v
	}
	if q.Before != "" {
		v, pErr := strconv.ParseInt(q.Before, 10, 64)
		if pErr != nil || v < 1 {
			return page, errors.ErrInvalidArgument.New("Invalid before cursor")
		}
		beforeSeq = v
	}

	outcome := q.Outcome
	if outcome == "" {
		if len(q.EventIDs) > 0 {
			outcome = "any"
		} else {
			outcome = "acted"
		}
	}
	switch outcome {
	case "acted", "any", "triggered", "failed", "coalesced", "webhook_error", "no_action":
	default:
		return page, errors.ErrInvalidArgument.Newf("Unsupported outcome filter %q", outcome)
	}

	expandedTypes, fallbackPatterns, shortCircuitEmpty, err := s.expandTypeFilter(ctx, q.Types)
	if err != nil {
		return page, err
	}
	if shortCircuitEmpty {
		return page, nil
	}

	limit := q.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}

	rows, hasMore, err := s.store.QueryEventLog(ctx, model.EventLogFilter{
		ChannelID:    q.ChannelID,
		Types:        expandedTypes,
		TypePatterns: fallbackPatterns,
		EventIDs:     q.EventIDs,
		SessionID:    q.SessionID,
		MessageID:    q.MessageID,
		Query:        q.Query,
		Outcome:      outcome,
		AutomationID: q.AutomationID,
		From:         q.From,
		To:           q.To,
		AfterSeq:     afterSeq,
		BeforeSeq:    beforeSeq,
		Limit:        limit,
	})
	if err != nil {
		return page, err
	}
	if len(rows) == 0 {
		return page, nil
	}

	seqs := make([]int64, len(rows))
	eventIDs := make([]string, len(rows))
	var minAdmitted, maxAdmitted time.Time
	for i, r := range rows {
		seqs[i] = r.Sequence
		eventIDs[i] = r.EventID
		at := r.AdmittedAt
		if at.IsZero() {
			at = r.Time
		}
		if minAdmitted.IsZero() || at.Before(minAdmitted) {
			minAdmitted = at
		}
		if maxAdmitted.IsZero() || at.After(maxAdmitted) {
			maxAdmitted = at
		}
	}

	execs, err := s.store.EventExecutionSummariesBySequences(ctx, seqs)
	if err != nil {
		return page, err
	}
	calls, err := s.store.WebhookCallSummariesByEventIDs(ctx, eventIDs)
	if err != nil {
		return page, err
	}
	drops, err := s.store.WebhookDropsOverlappingWindow(ctx, minAdmitted, maxAdmitted)
	if err != nil {
		return page, err
	}

	autoIDSet := make(map[base.TaskID]struct{})
	execBySeq := make(map[int64][]model.EventExecution, len(rows))
	for _, ex := range execs {
		execBySeq[ex.Sequence] = append(execBySeq[ex.Sequence], ex)
		autoIDSet[ex.AutomationID] = struct{}{}
	}
	autoIDs := make([]base.TaskID, 0, len(autoIDSet))
	for id := range autoIDSet {
		autoIDs = append(autoIDs, id)
	}
	autoNames, err := s.store.AutomationNamesByIDs(ctx, autoIDs)
	if err != nil {
		return page, err
	}

	callsByEvent := make(map[string][]model.WebhookCall, len(rows))
	for _, c := range calls {
		callsByEvent[c.EventID] = append(callsByEvent[c.EventID], c)
	}

	var allWebhooks []model.Webhook
	whByID := make(map[base.WebhookID]model.Webhook)
	if len(calls) > 0 || len(drops) > 0 {
		allWebhooks, err = s.store.Webhooks(ctx, false)
		if err != nil {
			return page, err
		}
		for _, wh := range allWebhooks {
			whByID[wh.ID] = wh
		}
	}
	dropsByWH := make(map[base.WebhookID][]model.WebhookDrop)
	for _, d := range drops {
		dropsByWH[d.WebhookID] = append(dropsByWH[d.WebhookID], d)
	}

	items := make([]model.EventLogSummary, 0, len(rows))
	for _, row := range rows {
		autoSummaries := make([]model.EventAutomationSummary, 0, len(execBySeq[row.Sequence]))
		for _, ex := range execBySeq[row.Sequence] {
			var latestRunID base.RunID
			if attempts, decErr := ex.Attempts.Decode[[]model.EventAttempt](); decErr == nil {
				for _, attempt := range slices.Backward(attempts) {
					if attempt.RunID != "" {
						latestRunID = attempt.RunID
						break
					}
				}
			}
			autoSummaries = append(autoSummaries, model.EventAutomationSummary{
				AutomationID:   ex.AutomationID,
				Name:           autoNames[ex.AutomationID],
				Status:         ex.Status,
				Reason:         ex.Reason,
				RunID:          latestRunID,
				CoalescedToSeq: ex.CoalescedToSeq,
			})
		}

		// Group webhook calls by webhook_id keeping the latest call per webhook by highest attempt_no (tie-break by id asc).
		var whSummaries []model.EventWebhookSummary
		type whBest struct {
			idx       int
			attemptNo int64
			callID    base.WebhookCallID
		}
		whCallIdx := make(map[base.WebhookID]whBest)
		for _, c := range callsByEvent[row.EventID] {
			name := webhookDisplayName(whByID[c.WebhookID])
			if best, exists := whCallIdx[c.WebhookID]; exists {
				if c.AttemptNo > best.attemptNo || (c.AttemptNo == best.attemptNo && c.ID < best.callID) {
					whSummaries[best.idx].Status = c.Status
					whSummaries[best.idx].StatusCode = c.StatusCode
					whCallIdx[c.WebhookID] = whBest{idx: best.idx, attemptNo: c.AttemptNo, callID: c.ID}
				}
			} else {
				idx := len(whSummaries)
				whCallIdx[c.WebhookID] = whBest{idx: idx, attemptNo: c.AttemptNo, callID: c.ID}
				whSummaries = append(whSummaries, model.EventWebhookSummary{
					WebhookID:  c.WebhookID,
					Name:       name,
					Status:     c.Status,
					StatusCode: c.StatusCode,
				})
			}
		}

		if len(dropsByWH) > 0 && s.pipeline != nil {
			evAt := row.AdmittedAt
			if evAt.IsZero() {
				evAt = row.Time
			}
			routingEv := routingEventForDropCheck(row)
			for _, wh := range allWebhooks {
				if _, called := whCallIdx[wh.ID]; called {
					continue
				}
				whDrops := dropsByWH[wh.ID]
				if len(whDrops) == 0 {
					continue
				}
				overlapped := false
				for _, d := range whDrops {
					if dropOverlapsEvent(d, evAt) {
						overlapped = true
						break
					}
				}
				if !overlapped {
					continue
				}
				if s.pipeline.MatchWebhookEvent(wh, routingEv) {
					whSummaries = append(whSummaries, model.EventWebhookSummary{
						WebhookID:       wh.ID,
						Name:            webhookDisplayName(wh),
						Status:          "possibly_dropped",
						PossiblyDropped: true,
					})
				}
			}
		}
		if whSummaries == nil {
			whSummaries = []model.EventWebhookSummary{}
		}

		items = append(items, model.EventLogSummary{
			Sequence:      row.Sequence,
			EventID:       row.EventID,
			ChannelID:     row.ChannelID,
			Type:          row.Type,
			Domain:        event.DomainOf(row.Type),
			SessionID:     row.SessionID,
			SessionName:   row.SessionName,
			MessageID:     row.MessageID,
			SenderID:      row.SenderID,
			SenderName:    row.SenderName,
			IsSelf:        row.IsSelf,
			IsMentionSelf: row.IsMentionSelf,
			Time:          row.Time,
			AdmittedAt:    row.AdmittedAt,
			Automations:   autoSummaries,
			Webhooks:      whSummaries,
		})
	}

	page.Items = items
	page.HasMore = hasMore
	if len(items) > 0 {
		if hasMore {
			page.NextCursor = strconv.FormatInt(items[len(items)-1].Sequence, 10)
		}
		page.PrevCursor = strconv.FormatInt(items[0].Sequence, 10)
	}
	return page, nil
}

func deriveSourceResource(evType string, channelID base.ChannelID, data jsontext.Value) *model.EventSourceResource {
	var fields map[string]jsontext.Value
	_ = json.Unmarshal(data, &fields)
	str := func(key string) string {
		var s string
		if raw, ok := fields[key]; ok {
			_ = json.Unmarshal(raw, &s)
		}
		return s
	}
	switch {
	case evType == event.WebhookTest:
		if id := str("webhookID"); id != "" {
			return &model.EventSourceResource{Kind: "webhook", ID: id}
		}
	case evType == event.RunFinished:
		if id := str("runID"); id != "" {
			return &model.EventSourceResource{Kind: "run", ID: id}
		}
	case strings.HasPrefix(evType, "outbox."):
		if id := str("outboxID"); id != "" {
			return &model.EventSourceResource{Kind: "outbox", ID: id}
		}
	case strings.HasPrefix(evType, "pending_action."):
		if id := str("actionID"); id != "" {
			return &model.EventSourceResource{Kind: "pending_action", ID: id}
		}
	case evType == event.BotUpdated:
		if id := str("botID"); id != "" {
			return &model.EventSourceResource{Kind: "bot", ID: id}
		}
	case strings.HasPrefix(evType, "plugin."):
		if id := str("name"); id != "" {
			return &model.EventSourceResource{Kind: "plugin", ID: id}
		}
	case channelID != "":
		return &model.EventSourceResource{Kind: "channel", ID: string(channelID)}
	}
	return nil
}

// GetEventDetail returns full inspection details for eventID, gracefully handling pruned and non-durable events.
func (s *eventsHubService) GetEventDetail(ctx context.Context, eventID string) (model.EventDetail, error) {
	if eventID == "" {
		return model.EventDetail{}, errors.ErrInvalidArgument.New("eventID is required")
	}
	coverageFrom, err := s.store.EventLogCoverageFrom(ctx)
	if err != nil {
		return model.EventDetail{}, err
	}
	_, consumerSeq, err := s.store.EventDiagnosticState(ctx, "tasks")
	if err != nil {
		return model.EventDetail{}, err
	}

	evRow, evErr := s.store.EventLogByEventID(ctx, eventID)
	hasLog := evErr == nil
	if evErr != nil && !errors.Is(evErr, errors.ErrNotFound) {
		return model.EventDetail{}, evErr
	}

	var execRows []model.EventExecution
	if hasLog {
		execRows, err = s.store.EventExecutionsBySequences(ctx, []int64{evRow.Sequence})
	} else {
		execRows, err = s.store.EventExecutionsByEventID(ctx, eventID)
	}
	if err != nil {
		return model.EventDetail{}, err
	}
	calls, err := s.store.WebhookCallsByEventIDs(ctx, []string{eventID})
	if err != nil {
		return model.EventDetail{}, err
	}
	if !hasLog && len(execRows) == 0 && len(calls) == 0 {
		return model.EventDetail{}, errors.ErrNotFound.Newf("Event %q not found", eventID)
	}

	detail := model.EventDetail{
		EventID:              eventID,
		CoverageFrom:         coverageFrom,
		Executions:           []model.EventExecutionDetail{},
		WebhookCalls:         calls,
		PossibleWebhookDrops: []model.EventPossibleWebhookDrop{},
	}
	if detail.WebhookCalls == nil {
		detail.WebhookCalls = []model.WebhookCall{}
	}

	var evTime time.Time
	var routingEv event.Event
	if hasLog {
		detail.Sequence = evRow.Sequence
		detail.ChannelID = evRow.ChannelID
		detail.Type = evRow.Type
		detail.Domain = event.DomainOf(evRow.Type)
		detail.SessionID = evRow.SessionID
		detail.SessionName = evRow.SessionName
		detail.MessageID = evRow.MessageID
		detail.SenderID = evRow.SenderID
		detail.SenderName = evRow.SenderName
		detail.IsSelf = evRow.IsSelf
		detail.IsMentionSelf = evRow.IsMentionSelf
		t := evRow.Time
		a := evRow.AdmittedAt
		detail.Time = &t
		detail.AdmittedAt = &a
		if !event.CarriesContent(evRow.Type) && !evRow.Data.IsSQLNull() && len(evRow.Data.Bytes()) > 0 {
			detail.Data = jsontext.Value(slices.Clone(evRow.Data.Bytes()))
		}
		if evRow.Sequence > consumerSeq {
			detail.Evaluation = "pending"
		} else if len(execRows) > 0 {
			detail.Evaluation = "recorded"
		} else {
			detail.Evaluation = "not_recorded"
		}
		evTime = evRow.AdmittedAt
		if evTime.IsZero() {
			evTime = evRow.Time
		}
		routingEv = routingEventForDropCheck(evRow)
	} else {
		if len(execRows) > 0 {
			ex0 := execRows[0]
			detail.Sequence = ex0.Sequence
			detail.ChannelID = ex0.ChannelID
			detail.Type = ex0.Type
			detail.SessionID = ex0.SessionID
			detail.MessageID = ex0.MessageID
			evTime = ex0.UpdatedAt
		}
		if len(calls) > 0 {
			c0 := calls[0]
			if detail.Type == "" {
				detail.Type = c0.EventType
			}
			var env struct {
				ChannelID string         `json:"channelID"`
				Type      string         `json:"type"`
				Time      time.Time      `json:"time"`
				Data      jsontext.Value `json:"data"`
			}
			if json.Unmarshal(c0.Event.Bytes(), &env) == nil {
				if detail.ChannelID == "" && env.ChannelID != "" {
					detail.ChannelID = base.ChannelID(env.ChannelID)
				}
				if detail.Type == "" && env.Type != "" {
					detail.Type = env.Type
				}
				if !env.Time.IsZero() {
					t := env.Time
					detail.Time = &t
					evTime = t
				}
				if !event.CarriesContent(detail.Type) && len(env.Data) > 0 {
					detail.Data = env.Data
				}
				detail.SourceResource = deriveSourceResource(detail.Type, detail.ChannelID, env.Data)
			}
			if detail.SourceResource == nil && detail.Type == event.WebhookTest && c0.WebhookID != "" {
				detail.SourceResource = &model.EventSourceResource{Kind: "webhook", ID: string(c0.WebhookID)}
			}
		}
		detail.Domain = event.DomainOf(detail.Type)
		wasDurable := len(execRows) > 0
		if !wasDurable {
			for _, c := range calls {
				if c.EventDurable {
					wasDurable = true
					break
				}
			}
		}
		if wasDurable {
			detail.Evaluation = "pruned"
		} else {
			detail.Evaluation = "non_durable"
		}
	}

	if event.CarriesContent(detail.Type) {
		detail.Data = nil
		for i := range detail.WebhookCalls {
			detail.WebhookCalls[i].Event = sqltype.JSON{}
			detail.WebhookCalls[i].ResponseBody = ""
			detail.WebhookCalls[i].ResponseTruncated = false
		}
	} else {
		for i := range detail.WebhookCalls {
			if event.CarriesContent(detail.WebhookCalls[i].EventType) {
				detail.WebhookCalls[i].Event = sqltype.JSON{}
				detail.WebhookCalls[i].ResponseBody = ""
				detail.WebhookCalls[i].ResponseTruncated = false
			}
		}
	}

	if len(execRows) > 0 {
		autoIDs := make([]base.TaskID, 0, len(execRows))
		runIDSet := make(map[base.RunID]struct{})
		execDetails := make([]model.EventExecutionDetail, 0, len(execRows))

		for _, ex := range execRows {
			autoIDs = append(autoIDs, ex.AutomationID)
			attempts, _ := ex.Attempts.Decode[[]model.EventAttempt]()
			if attempts == nil {
				attempts = []model.EventAttempt{}
			}
			for _, a := range attempts {
				if a.RunID != "" {
					runIDSet[a.RunID] = struct{}{}
				}
			}
			d := model.EventExecutionDetail{
				Sequence:       ex.Sequence,
				AutomationID:   ex.AutomationID,
				Status:         ex.Status,
				Reason:         ex.Reason,
				Coalesce:       ex.Coalesce,
				CoalescedToSeq: ex.CoalescedToSeq,
				WindowStart:    ex.WindowStart,
				Attempts:       attempts,
				UpdatedAt:      ex.UpdatedAt,
			}
			if ex.CoalescedToSeq > 0 {
				curSeq := ex.CoalescedToSeq
				visited := map[int64]bool{ex.Sequence: true}
				var finalRow *model.EventExecution
				for range maxCoalesceChainHops {
					if curSeq <= 0 || visited[curSeq] {
						finalRow = nil
						break
					}
					visited[curSeq] = true
					nextRow, fErr := s.store.EventExecutionByKey(ctx, curSeq, ex.AutomationID)
					if fErr != nil {
						if errors.Is(fErr, errors.ErrNotFound) {
							finalRow = nil
							break
						}
						return model.EventDetail{}, fErr
					}
					if nextRow.CoalescedToSeq <= 0 {
						cp := nextRow
						finalRow = &cp
						break
					}
					curSeq = nextRow.CoalescedToSeq
				}
				if finalRow != nil {
					d.FinalSequence = finalRow.Sequence
					d.FinalEventID = finalRow.EventID
					if fAttempts, decErr := finalRow.Attempts.Decode[[]model.EventAttempt](); decErr == nil {
						for _, fAttempt := range slices.Backward(fAttempts) {
							if fAttempt.RunID != "" {
								d.FinalRunID = fAttempt.RunID
								at := fAttempt.StartedAt
								d.FinalRunAt = &at
								runIDSet[fAttempt.RunID] = struct{}{}
								break
							}
						}
					}
				}
			}
			execDetails = append(execDetails, d)
		}

		autoNames, err := s.store.AutomationNamesByIDs(ctx, autoIDs)
		if err != nil {
			return model.EventDetail{}, err
		}
		runIDs := make([]base.RunID, 0, len(runIDSet))
		for id := range runIDSet {
			runIDs = append(runIDs, id)
		}
		runSummaries, err := s.store.RunSummariesByIDs(ctx, runIDs)
		if err != nil {
			return model.EventDetail{}, err
		}
		for i := range execDetails {
			execDetails[i].AutomationName = autoNames[execDetails[i].AutomationID]
			seenRuns := make(map[base.RunID]bool)
			for _, a := range execDetails[i].Attempts {
				if a.RunID != "" && !seenRuns[a.RunID] {
					seenRuns[a.RunID] = true
					if sum, ok := runSummaries[a.RunID]; ok {
						execDetails[i].Runs = append(execDetails[i].Runs, sum)
					}
				}
			}
			if execDetails[i].FinalRunID != "" && !seenRuns[execDetails[i].FinalRunID] {
				if sum, ok := runSummaries[execDetails[i].FinalRunID]; ok {
					execDetails[i].Runs = append(execDetails[i].Runs, sum)
				}
			}
		}
		detail.Executions = execDetails
	}

	if hasLog && !evTime.IsZero() && s.pipeline != nil {
		drops, err := s.store.WebhookDropsOverlappingWindow(ctx, evTime, evTime)
		if err != nil {
			return model.EventDetail{}, err
		}
		if len(drops) > 0 {
			calledWH := make(map[base.WebhookID]bool, len(calls))
			for _, c := range calls {
				calledWH[c.WebhookID] = true
			}
			allWebhooks, err := s.store.Webhooks(ctx, false)
			if err != nil {
				return model.EventDetail{}, err
			}
			whMap := make(map[base.WebhookID]model.Webhook, len(allWebhooks))
			for _, wh := range allWebhooks {
				whMap[wh.ID] = wh
			}
			for _, d := range drops {
				if calledWH[d.WebhookID] || !dropOverlapsEvent(d, evTime) {
					continue
				}
				wh, exists := whMap[d.WebhookID]
				if !exists {
					continue
				}
				if s.pipeline.MatchWebhookEvent(wh, routingEv) {
					detail.PossibleWebhookDrops = append(detail.PossibleWebhookDrops, model.EventPossibleWebhookDrop{
						WebhookID:      wh.ID,
						WebhookName:    webhookDisplayName(wh),
						DropID:         d.ID,
						StartedAt:      d.StartedAt,
						EndedAt:        d.EndedAt,
						Dropped:        d.Dropped,
						AcknowledgedAt: d.AcknowledgedAt,
					})
				}
			}
		}
	}

	return detail, nil
}

// DiagnoseEvent evaluates all relevant Automations against eventID strictly read-only (zero DB writes, zero LLM calls).
func (s *eventsHubService) DiagnoseEvent(ctx context.Context, eventID string) (model.EventDiagnoseResult, error) {
	if eventID == "" {
		return model.EventDiagnoseResult{}, errors.ErrInvalidArgument.New("eventID is required")
	}
	if s.tasks == nil {
		return model.EventDiagnoseResult{}, errors.ErrUnavailable
	}
	ev, err := s.store.EventLogByEventID(ctx, eventID)
	if err != nil {
		return model.EventDiagnoseResult{}, err
	}
	items, err := s.tasks.DiagnoseEvent(ctx, ev)
	if err != nil {
		return model.EventDiagnoseResult{}, err
	}
	return model.EventDiagnoseResult{
		EventID: eventID,
		Items:   items,
	}, nil
}

// EventHealth returns a 30s-cached strictly read-only health snapshot of channels, consumer lag/gaps, and drop counters.
func (s *eventsHubService) EventHealth(ctx context.Context) (model.EventHealth, error) {
	s.healthMu.Lock()
	if !s.healthCacheTime.IsZero() && time.Since(s.healthCacheTime) < eventsHealthCacheTTL {
		cached := s.healthCache
		s.healthMu.Unlock()
		return cached, nil
	}
	s.healthMu.Unlock()

	snap, err := s.store.EventHealthRead(ctx)
	if err != nil {
		return model.EventHealth{}, err
	}
	chHealth := make([]model.EventChannelHealth, 0, len(snap.Channels))
	for _, ch := range snap.Channels {
		online := false
		if s.channels != nil {
			online = s.channels.IsOnline(ch.ID)
		}
		var lastAt *time.Time
		if t, ok := snap.LastEventByChannel[ch.ID]; ok {
			cp := t
			lastAt = &cp
		}
		chHealth = append(chHealth, model.EventChannelHealth{
			ChannelID:   ch.ID,
			ChannelType: ch.ChannelType,
			Name:        ch.Name,
			Online:      online,
			LastEventAt: lastAt,
		})
	}
	var stats eventservice.HubStats
	if s.events != nil {
		stats = s.events.Stats()
	}
	lag := max(int64(0), snap.State.TailSeq-snap.State.ConsumerSeq)
	result := model.EventHealth{
		CoverageFrom: snap.CoverageFrom,
		Channels:     chHealth,
		Consumer: model.EventConsumerHealth{
			Lag:         lag,
			TailSeq:     snap.State.TailSeq,
			FloorSeq:    snap.State.FloorSeq,
			ConsumerSeq: snap.State.ConsumerSeq,
			GapsCount:   snap.GapsCount,
		},
		Drops: model.EventDropsHealth{
			HubSubDropped:       stats.SubDropped,
			HubObserverDropped:  stats.ObserverDropped,
			HubWSDropped:        stats.WSDropped,
			WebhookUnackedDrops: snap.WebhookUnackedDrops,
		},
	}

	s.healthMu.Lock()
	s.healthCache = result
	s.healthCacheTime = time.Now()
	s.healthMu.Unlock()
	return result, nil
}
