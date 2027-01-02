package http

import (
	"encoding/json/jsontext"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/base/event"
	basehttp "github.com/vibeidle/morning/internal/base/http"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

func (s *Service) initEventsHubRouter(api *gin.RouterGroup) {
	r := api.Group("/events", s.requireEventsHub)
	r.GET("/types", s.handleEventTypes)
	r.GET("/log", s.handleEventLog)
	r.GET("/log/:eventID", s.handleEventDetail)
	r.POST("/log/:eventID/diagnose", s.handleDiagnoseEvent)
	r.GET("/health", s.handleEventHealth)
}

func (s *Service) requireEventsHub(c *gin.Context) {
	if s.eventsHub == nil {
		basehttp.Fail(c, errors.ErrUnavailable)
		return
	}
	c.Next()
}

// EventTypeResp describes a discovered or built-in event type.
type EventTypeResp struct {
	Type               string `json:"type" binding:"required"`
	Builtin            bool   `json:"builtin" binding:"required"`
	Domain             string `json:"domain" binding:"required" enums:"channel,automation,system"`
	Durable            bool   `json:"durable" binding:"required"`
	WebhookEligible    bool   `json:"webhookEligible" binding:"required"`
	AutomationEligible bool   `json:"automationEligible" binding:"required"`
}

// EventTypesResp lists known event types.
type EventTypesResp struct {
	Items []EventTypeResp `json:"items" binding:"required"`
}

// EventAutomationSummaryResp summarizes one Automation's outcome on an event row.
type EventAutomationSummaryResp struct {
	AutomationID   string `json:"automationID" binding:"required"`
	Name           string `json:"name"`
	Status         string `json:"status" binding:"required"`
	Reason         string `json:"reason,omitempty"`
	RunID          string `json:"runID,omitempty"`
	CoalescedToSeq int64  `json:"coalescedToSeq,omitempty"`
}

// EventWebhookSummaryResp summarizes one Webhook's outcome on an event row.
type EventWebhookSummaryResp struct {
	WebhookID       string `json:"webhookID" binding:"required"`
	Name            string `json:"name"`
	Status          string `json:"status" binding:"required"`
	StatusCode      int    `json:"statusCode,omitempty"`
	PossiblyDropped bool   `json:"possiblyDropped,omitempty"`
}

// EventLogSummaryResp is a lightweight row in GET /api/v1/events/log.
type EventLogSummaryResp struct {
	Sequence      int64                        `json:"sequence" binding:"required"`
	EventID       string                       `json:"eventID" binding:"required"`
	ChannelID     string                       `json:"channelID" binding:"required"`
	Type          string                       `json:"type" binding:"required"`
	Domain        string                       `json:"domain" binding:"required" enums:"channel,automation,system"`
	SessionID     string                       `json:"sessionID,omitempty"`
	SessionName   string                       `json:"sessionName,omitempty"`
	MessageID     string                       `json:"messageID,omitempty"`
	SenderID      string                       `json:"senderID,omitempty"`
	SenderName    string                       `json:"senderName,omitempty"`
	IsSelf        bool                         `json:"isSelf,omitempty"`
	IsMentionSelf bool                         `json:"isMentionSelf,omitempty"`
	Time          time.Time                    `json:"time" binding:"required" format:"date-time"`
	AdmittedAt    time.Time                    `json:"admittedAt" binding:"required" format:"date-time"`
	Automations   []EventAutomationSummaryResp `json:"automations" binding:"required"`
	Webhooks      []EventWebhookSummaryResp    `json:"webhooks" binding:"required"`
}

// EventLogPageResp is the descending-sequence paginated event log response.
type EventLogPageResp struct {
	Items        []EventLogSummaryResp `json:"items" binding:"required"`
	NextCursor   string                `json:"nextCursor,omitempty"`
	PrevCursor   string                `json:"prevCursor,omitempty"`
	HasMore      bool                  `json:"hasMore" binding:"required"`
	CoverageFrom *time.Time            `json:"coverageFrom,omitempty" format:"date-time"`
}

// EventAttemptResp describes one execution attempt recorded on an EventExecution.
type EventAttemptResp struct {
	StartedAt  time.Time  `json:"startedAt" binding:"required" format:"date-time"`
	FinishedAt *time.Time `json:"finishedAt,omitempty" format:"date-time"`
	RunID      string     `json:"runID,omitempty"`
	Outcome    string     `json:"outcome,omitempty"`
}

// EventRunSummaryResp summarizes a Run and its Outbox counts linked from an EventExecution.
type EventRunSummaryResp struct {
	RunID        string     `json:"runID" binding:"required"`
	Status       string     `json:"status" binding:"required"`
	Title        string     `json:"title,omitempty"`
	OutboxTotal  int64      `json:"outboxTotal,omitempty"`
	OutboxDone   int64      `json:"outboxDone,omitempty"`
	OutboxFailed int64      `json:"outboxFailed,omitempty"`
	CreatedAt    time.Time  `json:"createdAt" binding:"required" format:"date-time"`
	FinishedAt   *time.Time `json:"finishedAt,omitempty" format:"date-time"`
}

// EventExecutionDetailResp details one Automation's execution and coalescing chain for an event.
type EventExecutionDetailResp struct {
	Sequence       int64                 `json:"sequence" binding:"required"`
	AutomationID   string                `json:"automationID" binding:"required"`
	AutomationName string                `json:"automationName"`
	Status         string                `json:"status" binding:"required"`
	Reason         string                `json:"reason,omitempty"`
	Coalesce       string                `json:"coalesce" binding:"required"`
	CoalescedToSeq int64                 `json:"coalescedToSeq,omitempty"`
	FinalSequence  int64                 `json:"finalSequence,omitempty"`
	FinalEventID   string                `json:"finalEventID,omitempty"`
	FinalRunID     string                `json:"finalRunID,omitempty"`
	FinalRunAt     *time.Time            `json:"finalRunAt,omitempty" format:"date-time"`
	WindowStart    *time.Time            `json:"windowStart,omitempty" format:"date-time"`
	Attempts       []EventAttemptResp    `json:"attempts" binding:"required"`
	Runs           []EventRunSummaryResp `json:"runs,omitempty"`
	UpdatedAt      time.Time             `json:"updatedAt" binding:"required" format:"date-time"`
}

// EventPossibleWebhookDropResp describes an inferred possible Webhook queue drop overlapping an event.
type EventPossibleWebhookDropResp struct {
	WebhookID      string     `json:"webhookID" binding:"required"`
	WebhookName    string     `json:"webhookName"`
	DropID         string     `json:"dropID" binding:"required"`
	StartedAt      time.Time  `json:"startedAt" binding:"required" format:"date-time"`
	EndedAt        time.Time  `json:"endedAt" binding:"required" format:"date-time"`
	Dropped        int64      `json:"dropped" binding:"required"`
	AcknowledgedAt *time.Time `json:"acknowledgedAt,omitempty" format:"date-time"`
}

// EventSourceResourceResp identifies the source object of a non-durable event.
type EventSourceResourceResp struct {
	Kind string `json:"kind" binding:"required"`
	ID   string `json:"id" binding:"required"`
}

// EventDetailWebhookCallResp represents one Webhook delivery in GET /api/v1/events/log/:eventID.
// For message.* events, request event payload and responseBody are always omitted to protect message privacy;
// full payloads are available only through /api/v1/webhooks/:webhookID/calls.
type EventDetailWebhookCallResp struct {
	ID                string         `json:"id" binding:"required"`
	AttemptNo         int64          `json:"attemptNo" binding:"required"`
	WebhookID         string         `json:"webhookID" binding:"required"`
	EventID           string         `json:"eventID" binding:"required"`
	EventType         string         `json:"eventType" binding:"required"`
	URL               string         `json:"url" binding:"required"`
	Event             jsontext.Value `json:"event,omitempty" swaggertype:"object"`
	Status            string         `json:"status" binding:"required" enums:"succeeded,failed"`
	StatusCode        int            `json:"statusCode" binding:"required"`
	ResponseBody      string         `json:"responseBody,omitempty"`
	ResponseTruncated bool           `json:"responseTruncated,omitempty"`
	Error             string         `json:"error,omitempty"`
	DurationMs        int64          `json:"durationMs" binding:"required"`
	StartedAt         time.Time      `json:"startedAt" binding:"required" format:"date-time"`
	FinishedAt        time.Time      `json:"finishedAt" binding:"required" format:"date-time"`
}

// EventDetailResp is the full event detail payload for GET /api/v1/events/log/:eventID.
type EventDetailResp struct {
	EventID              string                         `json:"eventID" binding:"required"`
	Evaluation           string                         `json:"evaluation" binding:"required" enums:"pending,recorded,not_recorded,pruned,non_durable"`
	Sequence             int64                          `json:"sequence,omitempty"`
	ChannelID            string                         `json:"channelID,omitempty"`
	Type                 string                         `json:"type,omitempty"`
	Domain               string                         `json:"domain,omitempty"`
	SessionID            string                         `json:"sessionID,omitempty"`
	SessionName          string                         `json:"sessionName,omitempty"`
	MessageID            string                         `json:"messageID,omitempty"`
	SenderID             string                         `json:"senderID,omitempty"`
	SenderName           string                         `json:"senderName,omitempty"`
	IsSelf               bool                           `json:"isSelf,omitempty"`
	IsMentionSelf        bool                           `json:"isMentionSelf,omitempty"`
	Time                 *time.Time                     `json:"time,omitempty" format:"date-time"`
	AdmittedAt           *time.Time                     `json:"admittedAt,omitempty" format:"date-time"`
	Data                 jsontext.Value                 `json:"data,omitempty" swaggertype:"object"`
	SourceResource       *EventSourceResourceResp       `json:"sourceResource,omitempty"`
	CoverageFrom         *time.Time                     `json:"coverageFrom,omitempty" format:"date-time"`
	Executions           []EventExecutionDetailResp     `json:"executions" binding:"required"`
	WebhookCalls         []EventDetailWebhookCallResp   `json:"webhookCalls" binding:"required"`
	PossibleWebhookDrops []EventPossibleWebhookDropResp `json:"possibleWebhookDrops" binding:"required"`
}

// EventRuleDiagnosticResp is one read-only rule evaluation result from POST /api/v1/events/log/:eventID/diagnose.
type EventRuleDiagnosticResp struct {
	AutomationID          string    `json:"automationID" binding:"required"`
	Name                  string    `json:"name"`
	Enabled               bool      `json:"enabled" binding:"required"`
	RuleUpdatedAt         time.Time `json:"ruleUpdatedAt" binding:"required" format:"date-time"`
	RuleUpdatedAfterEvent bool      `json:"ruleUpdatedAfterEvent" binding:"required"`
	Matched               bool      `json:"matched" binding:"required"`
	NeedsContentCheck     bool      `json:"needsContentCheck,omitempty"`
	Reason                string    `json:"reason" binding:"required"`
	Detail                string    `json:"detail,omitempty"`
}

// EventDiagnoseResp lists read-only rule diagnostics for an event.
type EventDiagnoseResp struct {
	EventID string                    `json:"eventID" binding:"required"`
	Items   []EventRuleDiagnosticResp `json:"items" binding:"required"`
}

// EventChannelHealthResp reports channel online status and last durable event timestamp.
type EventChannelHealthResp struct {
	ChannelID   string     `json:"channelID" binding:"required"`
	ChannelType string     `json:"channelType" binding:"required"`
	Name        string     `json:"name"`
	Online      bool       `json:"online" binding:"required"`
	LastEventAt *time.Time `json:"lastEventAt,omitempty" format:"date-time"`
}

// EventConsumerHealthResp reports durable consumer sequence lag and gap count.
type EventConsumerHealthResp struct {
	Lag         int64 `json:"lag" binding:"required"`
	TailSeq     int64 `json:"tailSeq" binding:"required"`
	FloorSeq    int64 `json:"floorSeq" binding:"required"`
	ConsumerSeq int64 `json:"consumerSeq" binding:"required"`
	GapsCount   int64 `json:"gapsCount" binding:"required"`
}

// EventDropsHealthResp reports in-memory hub drop counts and unacknowledged webhook drops.
type EventDropsHealthResp struct {
	HubSubDropped       uint64 `json:"hubSubDropped" binding:"required"`
	HubObserverDropped  uint64 `json:"hubObserverDropped" binding:"required"`
	HubWSDropped        uint64 `json:"hubWSDropped" binding:"required"`
	WebhookUnackedDrops int64  `json:"webhookUnackedDrops" binding:"required"`
}

// EventHealthResp is the 30s-cached health summary for GET /api/v1/events/health.
type EventHealthResp struct {
	CoverageFrom *time.Time               `json:"coverageFrom,omitempty" format:"date-time"`
	Channels     []EventChannelHealthResp `json:"channels" binding:"required"`
	Consumer     EventConsumerHealthResp  `json:"consumer" binding:"required"`
	Drops        EventDropsHealthResp     `json:"drops" binding:"required"`
}

func splitQueryList(values []string) []string {
	var out []string
	for _, raw := range values {
		for part := range strings.SplitSeq(raw, ",") {
			part = strings.TrimSpace(part)
			if part != "" {
				out = append(out, part)
			}
		}
	}
	return out
}

func parseOptionalRFC3339(raw string) (*time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	t, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return nil, errors.ErrInvalidArgument.New("Invalid RFC3339 timestamp")
	}
	return &t, nil
}

// handleEventTypes discovers known event types.
//
//	@Summary		List known event types
//	@Description	Administrator only; 30s cached discovery set from event_log merged immediately with newly admitted event types, built-in types, and referenced subscription names.
//	@ID				listEventTypes
//	@Tags			Webhook
//	@Produce		json
//	@Success		200		{object}	SuccessResp[EventTypesResp]
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administrator permission required"
//	@Failure		default	{object}	basehttp.Response	"Storage or component unavailable"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/events/types [get]
func (s *Service) handleEventTypes(c *gin.Context) {
	rows, err := s.eventsHub.EventTypes(c.Request.Context())
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	items := make([]EventTypeResp, 0, len(rows))
	for _, r := range rows {
		items = append(items, EventTypeResp{
			Type:               r.Type,
			Builtin:            r.Builtin,
			Domain:             string(r.Domain),
			Durable:            r.Durable,
			WebhookEligible:    r.WebhookEligible,
			AutomationEligible: r.AutomationEligible,
		})
	}
	basehttp.Success(c, EventTypesResp{Items: items})
}

// handleEventLog queries the durable event log with aggregated automation and webhook summaries.
//
//	@Summary		List durable events
//	@Description	Administrator only; descending sequence cursor pagination with Glob type expansion, outcome filtering (default acted), and batch-enriched automation/webhook dot summaries. Never returns message bodies.
//	@ID				listEventLog
//	@Tags			Webhook
//	@Param			channelID		query	string	false	"Filter by Channel ID"
//	@Param			type			query	string	false	"Repeatable or comma-separated exact event types or path.Match Glob patterns (max 50)"
//	@Param			ids				query	string	false	"Repeatable or comma-separated event IDs for in-place refresh (max 200)"
//	@Param			sessionID		query	string	false	"Filter by session ID"
//	@Param			messageID		query	string	false	"Filter by source message ID"
//	@Param			q				query	string	false	"Case-insensitive substring search across eventID, sessionID, sessionName, messageID, senderID, and senderName"
//	@Param			outcome			query	string	false	"Outcome filter (default acted, or any when ids is set)"	Enums(acted, any, triggered, failed, coalesced, webhook_error, no_action)
//	@Param			automationID	query	string	false	"Filter by Automation ID"
//	@Param			from			query	string	false	"Inclusive RFC3339 lower bound on admittedAt"
//	@Param			to				query	string	false	"Exclusive RFC3339 upper bound on admittedAt"
//	@Param			after			query	string	false	"Descending pagination cursor for older events"
//	@Param			before			query	string	false	"Descending pagination cursor for newer events"
//	@Param			limit			query	int		false	"Maximum number of items (default 50, max 200)"	default(50)	minimum(1)	maximum(200)
//	@Produce		json
//	@Success		200		{object}	SuccessResp[EventLogPageResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid query parameters"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administrator permission required"
//	@Failure		default	{object}	basehttp.Response	"Storage or component unavailable"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/events/log [get]
func (s *Service) handleEventLog(c *gin.Context) {
	fromTime, err := parseOptionalRFC3339(c.Query("from"))
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	toTime, err := parseOptionalRFC3339(c.Query("to"))
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	if fromTime != nil && toTime != nil && !toTime.After(*fromTime) {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("to must be strictly after from"))
		return
	}
	limit := 50
	if rawLimit := strings.TrimSpace(c.Query("limit")); rawLimit != "" {
		v, pErr := strconv.Atoi(rawLimit)
		if pErr != nil || v < 1 || v > 200 {
			basehttp.Fail(c, errors.ErrInvalidArgument.New("limit must be between 1 and 200"))
			return
		}
		limit = v
	}
	q := model.EventLogQuery{
		ChannelID:    base.ChannelID(strings.TrimSpace(c.Query("channelID"))),
		Types:        splitQueryList(c.QueryArray("type")),
		EventIDs:     splitQueryList(c.QueryArray("ids")),
		SessionID:    strings.TrimSpace(c.Query("sessionID")),
		MessageID:    strings.TrimSpace(c.Query("messageID")),
		Query:        strings.TrimSpace(c.Query("q")),
		Outcome:      strings.TrimSpace(c.Query("outcome")),
		AutomationID: base.TaskID(strings.TrimSpace(c.Query("automationID"))),
		From:         fromTime,
		To:           toTime,
		After:        strings.TrimSpace(c.Query("after")),
		Before:       strings.TrimSpace(c.Query("before")),
		Limit:        limit,
	}
	if q.ChannelID != "" {
		if err := q.ChannelID.Validate(); err != nil {
			basehttp.Fail(c, err)
			return
		}
	}
	if q.AutomationID != "" {
		if err := q.AutomationID.Validate(); err != nil {
			basehttp.Fail(c, err)
			return
		}
	}
	page, err := s.eventsHub.ListEventLog(c.Request.Context(), q)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	items := make([]EventLogSummaryResp, 0, len(page.Items))
	for _, row := range page.Items {
		autos := make([]EventAutomationSummaryResp, 0, len(row.Automations))
		for _, a := range row.Automations {
			autos = append(autos, EventAutomationSummaryResp{
				AutomationID:   string(a.AutomationID),
				Name:           a.Name,
				Status:         a.Status,
				Reason:         a.Reason,
				RunID:          string(a.RunID),
				CoalescedToSeq: a.CoalescedToSeq,
			})
		}
		whs := make([]EventWebhookSummaryResp, 0, len(row.Webhooks))
		for _, w := range row.Webhooks {
			whs = append(whs, EventWebhookSummaryResp{
				WebhookID:       string(w.WebhookID),
				Name:            w.Name,
				Status:          w.Status,
				StatusCode:      w.StatusCode,
				PossiblyDropped: w.PossiblyDropped,
			})
		}
		items = append(items, EventLogSummaryResp{
			Sequence:      row.Sequence,
			EventID:       row.EventID,
			ChannelID:     string(row.ChannelID),
			Type:          row.Type,
			Domain:        string(row.Domain),
			SessionID:     row.SessionID,
			SessionName:   row.SessionName,
			MessageID:     row.MessageID,
			SenderID:      row.SenderID,
			SenderName:    row.SenderName,
			IsSelf:        row.IsSelf,
			IsMentionSelf: row.IsMentionSelf,
			Time:          row.Time.Local(),
			AdmittedAt:    row.AdmittedAt.Local(),
			Automations:   autos,
			Webhooks:      whs,
		})
	}
	var cov *time.Time
	if page.CoverageFrom != nil {
		t := page.CoverageFrom.Local()
		cov = &t
	}
	basehttp.Success(c, EventLogPageResp{
		Items:        items,
		NextCursor:   page.NextCursor,
		PrevCursor:   page.PrevCursor,
		HasMore:      page.HasMore,
		CoverageFrom: cov,
	})
}

// handleEventDetail returns full detail for one event including executions, coalescing chain, and webhook calls.
//
//	@Summary		Get event detail
//	@Description	Administrator only; returns evaluation state (pending|recorded|not_recorded|pruned|non_durable), metadata (never message bodies), executions with coalescing chain and Run/Outbox summaries, webhook calls, and possible webhook drops.
//	@ID				getEventDetail
//	@Tags			Webhook
//	@Param			eventID	path	string	true	"Event ID (evt_...)"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[EventDetailResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid eventID"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administrator permission required"
//	@Failure		404		{object}	basehttp.Response	"Event not found"
//	@Failure		default	{object}	basehttp.Response	"Storage or component unavailable"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/events/log/{eventID} [get]
func (s *Service) handleEventDetail(c *gin.Context) {
	eventID := strings.TrimSpace(c.Param("eventID"))
	if eventID == "" {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("eventID is required"))
		return
	}
	detail, err := s.eventsHub.GetEventDetail(c.Request.Context(), eventID)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	execs := make([]EventExecutionDetailResp, 0, len(detail.Executions))
	for _, ex := range detail.Executions {
		attempts := make([]EventAttemptResp, 0, len(ex.Attempts))
		for _, a := range ex.Attempts {
			var fin *time.Time
			if !a.FinishedAt.IsZero() {
				t := a.FinishedAt.Local()
				fin = &t
			}
			attempts = append(attempts, EventAttemptResp{
				StartedAt:  a.StartedAt.Local(),
				FinishedAt: fin,
				RunID:      string(a.RunID),
				Outcome:    a.Outcome,
			})
		}
		var runs []EventRunSummaryResp
		for _, r := range ex.Runs {
			var fin *time.Time
			if r.FinishedAt != nil {
				t := r.FinishedAt.Local()
				fin = &t
			}
			runs = append(runs, EventRunSummaryResp{
				RunID:        string(r.RunID),
				Status:       r.Status,
				Title:        r.Title,
				OutboxTotal:  r.OutboxTotal,
				OutboxDone:   r.OutboxDone,
				OutboxFailed: r.OutboxFailed,
				CreatedAt:    r.CreatedAt.Local(),
				FinishedAt:   fin,
			})
		}
		var finalAt, winStart *time.Time
		if ex.FinalRunAt != nil {
			t := ex.FinalRunAt.Local()
			finalAt = &t
		}
		if ex.WindowStart != nil {
			t := ex.WindowStart.Local()
			winStart = &t
		}
		execs = append(execs, EventExecutionDetailResp{
			Sequence:       ex.Sequence,
			AutomationID:   string(ex.AutomationID),
			AutomationName: ex.AutomationName,
			Status:         ex.Status,
			Reason:         ex.Reason,
			Coalesce:       ex.Coalesce,
			CoalescedToSeq: ex.CoalescedToSeq,
			FinalSequence:  ex.FinalSequence,
			FinalEventID:   ex.FinalEventID,
			FinalRunID:     string(ex.FinalRunID),
			FinalRunAt:     finalAt,
			WindowStart:    winStart,
			Attempts:       attempts,
			Runs:           runs,
			UpdatedAt:      ex.UpdatedAt.Local(),
		})
	}
	carriesContent := event.CarriesContent(detail.Type)
	calls := make([]EventDetailWebhookCallResp, 0, len(detail.WebhookCalls))
	for _, call := range detail.WebhookCalls {
		hideBody := carriesContent || event.CarriesContent(call.EventType)
		item := EventDetailWebhookCallResp{
			ID:         string(call.ID),
			AttemptNo:  call.AttemptNo,
			WebhookID:  string(call.WebhookID),
			EventID:    call.EventID,
			EventType:  call.EventType,
			URL:        call.URL,
			Status:     call.Status,
			StatusCode: call.StatusCode,
			Error:      call.Error,
			DurationMs: call.DurationMs,
			StartedAt:  call.StartedAt.Local(),
			FinishedAt: call.FinishedAt.Local(),
		}
		if !hideBody {
			if !call.Event.IsSQLNull() && len(call.Event.Bytes()) > 0 {
				item.Event = call.Event.Bytes()
			}
			item.ResponseBody = call.ResponseBody
			item.ResponseTruncated = call.ResponseTruncated
		}
		calls = append(calls, item)
	}
	drops := make([]EventPossibleWebhookDropResp, 0, len(detail.PossibleWebhookDrops))
	for _, d := range detail.PossibleWebhookDrops {
		var ackAt *time.Time
		if d.AcknowledgedAt != nil {
			t := d.AcknowledgedAt.Local()
			ackAt = &t
		}
		drops = append(drops, EventPossibleWebhookDropResp{
			WebhookID:      string(d.WebhookID),
			WebhookName:    d.WebhookName,
			DropID:         string(d.DropID),
			StartedAt:      d.StartedAt.Local(),
			EndedAt:        d.EndedAt.Local(),
			Dropped:        d.Dropped,
			AcknowledgedAt: ackAt,
		})
	}
	var evTime, admittedAt, cov *time.Time
	if detail.Time != nil {
		t := detail.Time.Local()
		evTime = &t
	}
	if detail.AdmittedAt != nil {
		t := detail.AdmittedAt.Local()
		admittedAt = &t
	}
	if detail.CoverageFrom != nil {
		t := detail.CoverageFrom.Local()
		cov = &t
	}
	var src *EventSourceResourceResp
	if detail.SourceResource != nil {
		src = &EventSourceResourceResp{Kind: detail.SourceResource.Kind, ID: detail.SourceResource.ID}
	}
	basehttp.Success(c, EventDetailResp{
		EventID:              detail.EventID,
		Evaluation:           detail.Evaluation,
		Sequence:             detail.Sequence,
		ChannelID:            string(detail.ChannelID),
		Type:                 detail.Type,
		Domain:               string(detail.Domain),
		SessionID:            detail.SessionID,
		SessionName:          detail.SessionName,
		MessageID:            detail.MessageID,
		SenderID:             detail.SenderID,
		SenderName:           detail.SenderName,
		IsSelf:               detail.IsSelf,
		IsMentionSelf:        detail.IsMentionSelf,
		Time:                 evTime,
		AdmittedAt:           admittedAt,
		Data:                 detail.Data,
		SourceResource:       src,
		CoverageFrom:         cov,
		Executions:           execs,
		WebhookCalls:         calls,
		PossibleWebhookDrops: drops,
	})
}

// handleDiagnoseEvent evaluates current automation rules strictly read-only against a historical event.
//
//	@Summary		Diagnose event against current rules
//	@Description	Administrator only; strictly read-only rule evaluation using EvaluateRule (never writes to DB, never triggers plugin reloads, never invokes LLMs).
//	@ID				diagnoseEvent
//	@Tags			Webhook
//	@Param			eventID	path	string	true	"Event ID (evt_...)"
//	@Produce		json
//	@Success		200		{object}	SuccessResp[EventDiagnoseResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid eventID"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administrator permission required"
//	@Failure		404		{object}	basehttp.Response	"Event not found"
//	@Failure		default	{object}	basehttp.Response	"Storage or component unavailable"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/events/log/{eventID}/diagnose [post]
func (s *Service) handleDiagnoseEvent(c *gin.Context) {
	eventID := strings.TrimSpace(c.Param("eventID"))
	if eventID == "" {
		basehttp.Fail(c, errors.ErrInvalidArgument.New("eventID is required"))
		return
	}
	res, err := s.eventsHub.DiagnoseEvent(c.Request.Context(), eventID)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	items := make([]EventRuleDiagnosticResp, 0, len(res.Items))
	for _, it := range res.Items {
		items = append(items, EventRuleDiagnosticResp{
			AutomationID:          string(it.AutomationID),
			Name:                  it.Name,
			Enabled:               it.Enabled,
			RuleUpdatedAt:         it.RuleUpdatedAt.Local(),
			RuleUpdatedAfterEvent: it.RuleUpdatedAfterEvent,
			Matched:               it.Matched,
			NeedsContentCheck:     it.NeedsContentCheck,
			Reason:                it.Reason,
			Detail:                it.Detail,
		})
	}
	basehttp.Success(c, EventDiagnoseResp{
		EventID: res.EventID,
		Items:   items,
	})
}

// handleEventHealth returns a 30s-cached read-only health summary of the events subsystem.
//
//	@Summary		Get event subsystem health
//	@Description	Administrator only; 30s-cached read-only snapshot of retention coverage, per-channel liveness and last event time, consumer lag/gaps, and drop counters (unacknowledged webhook drops only).
//	@ID				getEventHealth
//	@Tags			Webhook
//	@Produce		json
//	@Success		200		{object}	SuccessResp[EventHealthResp]
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Administrator permission required"
//	@Failure		default	{object}	basehttp.Response	"Storage or component unavailable"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/events/health [get]
func (s *Service) handleEventHealth(c *gin.Context) {
	health, err := s.eventsHub.EventHealth(c.Request.Context())
	if err != nil {
		basehttp.Fail(c, err)
		return
	}
	channels := make([]EventChannelHealthResp, 0, len(health.Channels))
	for _, ch := range health.Channels {
		var lastAt *time.Time
		if ch.LastEventAt != nil {
			t := ch.LastEventAt.Local()
			lastAt = &t
		}
		channels = append(channels, EventChannelHealthResp{
			ChannelID:   string(ch.ChannelID),
			ChannelType: ch.ChannelType,
			Name:        ch.Name,
			Online:      ch.Online,
			LastEventAt: lastAt,
		})
	}
	var cov *time.Time
	if health.CoverageFrom != nil {
		t := health.CoverageFrom.Local()
		cov = &t
	}
	basehttp.Success(c, EventHealthResp{
		CoverageFrom: cov,
		Channels:     channels,
		Consumer: EventConsumerHealthResp{
			Lag:         health.Consumer.Lag,
			TailSeq:     health.Consumer.TailSeq,
			FloorSeq:    health.Consumer.FloorSeq,
			ConsumerSeq: health.Consumer.ConsumerSeq,
			GapsCount:   health.Consumer.GapsCount,
		},
		Drops: EventDropsHealthResp{
			HubSubDropped:       health.Drops.HubSubDropped,
			HubObserverDropped:  health.Drops.HubObserverDropped,
			HubWSDropped:        health.Drops.HubWSDropped,
			WebhookUnackedDrops: health.Drops.WebhookUnackedDrops,
		},
	})
}
