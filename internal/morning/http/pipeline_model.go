package http

import (
	"encoding/json/jsontext"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// WebhookAutomationScopeReq restricts automation-domain events by Bot IDs and/or Automation IDs (OR semantics).
type WebhookAutomationScopeReq struct {
	BotIDs        []string `json:"botIDs,omitempty"`
	AutomationIDs []string `json:"automationIDs,omitempty"`
}

// WebhookScopeReq configures domain-scoped source filters; omitted domains match all sources in that domain.
type WebhookScopeReq struct {
	Channels    *[]SessionRule             `json:"channels,omitempty"`
	Automations *WebhookAutomationScopeReq `json:"automations,omitempty"`
}

// WebhookAutomationScopeResp describes the active automation-domain scope filter.
type WebhookAutomationScopeResp struct {
	BotIDs        []string `json:"botIDs,omitempty"`
	AutomationIDs []string `json:"automationIDs,omitempty"`
}

// WebhookScopeResp describes the active domain-scoped source filters.
type WebhookScopeResp struct {
	Channels    []SessionRule               `json:"channels,omitempty"`
	Automations *WebhookAutomationScopeResp `json:"automations,omitempty"`
}

// WebhookDropResp describes a coalesced queue-overflow drop window for a Webhook target.
type WebhookDropResp struct {
	ID             string     `json:"id" binding:"required"`
	WebhookID      string     `json:"webhookID" binding:"required"`
	StartedAt      time.Time  `json:"startedAt" binding:"required" format:"date-time"`
	EndedAt        time.Time  `json:"endedAt" binding:"required" format:"date-time"`
	Dropped        int64      `json:"dropped" binding:"required"`
	AcknowledgedAt *time.Time `json:"acknowledgedAt,omitempty" format:"date-time"`
}

// WebhookDropsResp lists retained drop windows for a Webhook target.
type WebhookDropsResp struct {
	Items []WebhookDropResp `json:"items" binding:"required"`
}

// AckWebhookDropsReq acknowledges drop windows ending at or before until.
type AckWebhookDropsReq struct {
	Until time.Time `json:"until" binding:"required" format:"date-time"`
}

// AckWebhookDropsResp reports how many unacknowledged drop windows were marked handled.
type AckWebhookDropsResp struct {
	Acknowledged int64 `json:"acknowledged" binding:"required"`
}

// WebhookResp describes one event subscription, its fixed POST destination, and compact 24h delivery summary.
type WebhookResp struct {
	// ID server-generated webhook short ID.
	ID string `json:"id" binding:"required"`
	// Name optional human-readable display label.
	Name string `json:"name"`
	// URL fixed HTTP(S) POST destination; redirects are not followed.
	URL string `json:"url" binding:"required"`
	// Secret whsec_ plus Base64 signing key; keep confidential.
	Secret string `json:"secret" binding:"required"`
	// Scope domain-scoped source filters; omitted domains match all sources in that domain.
	Scope WebhookScopeResp `json:"scope" binding:"required"`
	// SessionNames maps "<channelID>:<sessionID>" for sessions referenced in scope.channels to local display names.
	SessionNames map[string]string `json:"sessionNames,omitempty"`
	// Events exact event names or Glob patterns, at least one.
	Events []string `json:"events" binding:"required"`
	// Status enabled accepts new events; disabled leaves in-flight calls unchanged.
	Status string `json:"status" binding:"required" enums:"enabled,disabled"`
	// Metadata local JSON object; never added to event payloads.
	Metadata jsontext.Value `json:"metadata" swaggertype:"object" binding:"required"`
	// Delivered24h succeeded deliveries in the last 24h (capped at 500).
	Delivered24h int64 `json:"delivered24h" binding:"required"`
	// Delivered24hCapped is true when succeeded deliveries reached the 500-row retention cap.
	Delivered24hCapped bool `json:"delivered24hCapped" binding:"required"`
	// Failed24h failed deliveries in the last 24h (capped at 500).
	Failed24h int64 `json:"failed24h" binding:"required"`
	// Failed24hCapped is true when failed deliveries reached the 500-row retention cap.
	Failed24hCapped bool `json:"failed24hCapped" binding:"required"`
	// UnackedDrops total events dropped in unacknowledged drop windows.
	UnackedDrops int64 `json:"unackedDrops" binding:"required"`
	// UnackedDropsUntil latest ended_at among unacknowledged drop windows, for use with POST /drops/ack.
	UnackedDropsUntil *time.Time `json:"unackedDropsUntil,omitempty" format:"date-time"`
	// Drops unacknowledged drop windows ordered newest first.
	Drops []WebhookDropResp `json:"drops" binding:"required"`
	// CreatedAt creation time in local time.
	CreatedAt time.Time `json:"createdAt" binding:"required" format:"date-time"`
	// UpdatedAt latest modification in local time.
	UpdatedAt time.Time `json:"updatedAt" binding:"required" format:"date-time"`
}

// CreateWebhookReq creates an independent event webhook.
type CreateWebhookReq struct {
	// Name optional display label.
	Name *string `json:"name"`
	// URL absolute HTTP(S) destination; fixed POST.
	URL *string `json:"url" binding:"required"`
	// Secret whsec_ plus Base64 of 24 to 64 random bytes; omitted generates a 32-byte key.
	Secret *string `json:"secret"`
	// Scope optional domain-scoped source filters; omitted matches all sources.
	Scope *WebhookScopeReq `json:"scope"`
	// Events distinct exact event names or Glob patterns (path.Match).
	Events *[]string `json:"events" binding:"required"`
	// Status defaults to enabled.
	Status *string `json:"status" enums:"enabled,disabled"`
	// Metadata optional JSON object, defaults to {}.
	Metadata *jsontext.Value `json:"metadata" swaggertype:"object"`
}

// UpdateWebhookReq replaces only supplied top-level fields; null is rejected.
type UpdateWebhookReq struct {
	// Name optional display label.
	Name *string `json:"name"`
	// URL fixed POST destination.
	URL *string `json:"url"`
	// Secret replacement signing key in whsec_ Base64 format.
	Secret *string `json:"secret"`
	// Scope replacement domain-scoped source filters; {} clears all filters.
	Scope *WebhookScopeReq `json:"scope"`
	// Events replacement nonempty exact names or Glob patterns.
	Events *[]string `json:"events"`
	// Status enabled or disabled.
	Status *string `json:"status" enums:"enabled,disabled"`
	// Metadata replacement JSON object.
	Metadata *jsontext.Value `json:"metadata" swaggertype:"object"`
}

// WebhooksResp lists webhook configurations.
type WebhooksResp struct {
	// Items empty when none are configured.
	Items []WebhookResp `json:"items" binding:"required"`
}

// WebhookURI selects an event webhook.
type WebhookURI struct {
	// WebhookID server-generated short ID.
	WebhookID string `uri:"webhookID" binding:"required"`
}

// WebhookCallURI selects a specific delivery call of an event webhook.
type WebhookCallURI struct {
	// WebhookID server-generated short ID.
	WebhookID string `uri:"webhookID" binding:"required"`
	// CallID server-generated delivery attempt ID.
	CallID string `uri:"callID" binding:"required"`
}

// WebhookCallResp is one completed POST attempt; it is never retried automatically.
type WebhookCallResp struct {
	// ID TypeID identifying this delivery attempt (whc_).
	ID string `json:"id" binding:"required"`
	// AttemptNo starts at 1 and increments on manual redelivery.
	AttemptNo int64 `json:"attemptNo" binding:"required"`
	// WebhookID configuration identity.
	WebhookID string `json:"webhookID" binding:"required"`
	// EventID event UUIDv7 sent as webhook-id header.
	EventID string `json:"eventID" binding:"required"`
	// EventType delivered event name.
	EventType string `json:"eventType" binding:"required"`
	// URL actual POST destination.
	URL string `json:"url" binding:"required"`
	// Event complete sent event envelope.
	Event jsontext.Value `json:"event" swaggertype:"object" binding:"required"`
	// Status succeeded or failed.
	Status string `json:"status" binding:"required" enums:"succeeded,failed"`
	// StatusCode HTTP response code, or zero when no response arrived.
	StatusCode int `json:"statusCode" binding:"required"`
	// ResponseBody at most 64 KiB; invalid UTF-8 is replaced.
	ResponseBody string `json:"responseBody"`
	// ResponseTruncated whether response exceeded 64 KiB.
	ResponseTruncated bool `json:"responseTruncated" binding:"required"`
	// Error failure details; omitted on success.
	Error string `json:"error,omitempty"`
	// DurationMs round-trip duration in milliseconds.
	DurationMs int64 `json:"durationMs" binding:"required"`
	// StartedAt request start in local time; Unix seconds is webhook-timestamp.
	StartedAt time.Time `json:"startedAt" binding:"required" format:"date-time"`
	// FinishedAt request completion in local time.
	FinishedAt time.Time `json:"finishedAt" binding:"required" format:"date-time"`
}

// WebhookTestResp summarizes a synchronous webhook.test diagnostic delivery.
type WebhookTestResp struct {
	CallID            string `json:"callID" binding:"required"`
	EventID           string `json:"eventID" binding:"required"`
	Status            string `json:"status" binding:"required" enums:"succeeded,failed"`
	StatusCode        int    `json:"statusCode" binding:"required"`
	DurationMs        int64  `json:"durationMs" binding:"required"`
	Error             string `json:"error,omitempty"`
	ResponseBody      string `json:"responseBody"`
	ResponseTruncated bool   `json:"responseTruncated" binding:"required"`
}

// WebhookProbeReq tests connectivity for an unsaved or edited webhook URL without persisting a call record.
type WebhookProbeReq struct {
	// URL absolute HTTP(S) destination to test.
	URL string `json:"url" binding:"required"`
	// Secret optional signing key (whsec_ Base64); when omitted with webhookID, reuses the saved webhook's secret.
	Secret string `json:"secret,omitempty"`
	// WebhookID optional existing webhook ID whose stored signing secret is reused when secret is omitted.
	WebhookID string `json:"webhookID,omitempty"`
}

// WebhookProbeResp reports the outcome of an inline unsaved webhook URL test probe.
type WebhookProbeResp struct {
	OK         bool   `json:"ok" binding:"required"`
	StatusCode int    `json:"statusCode" binding:"required"`
	LatencyMs  int64  `json:"latencyMs" binding:"required"`
	Error      string `json:"error,omitempty"`
}

// WebhookCallsResp lists recent call records (7 days, 500 succeeded + 500 failed, <= 64 MiB per webhook).
type WebhookCallsResp struct {
	// Pagination describes available paging directions; cursors are omitted for directions with no more records.
	Pagination PaginationResp `json:"pagination" binding:"required"`
	// Items is sorted by ID ascending; use pagination cursors to continue.
	Items []WebhookCallResp `json:"items" binding:"required"`
}

func webhookScopeInput(v *WebhookScopeReq) *model.WebhookScope {
	if v == nil {
		return nil
	}
	var out model.WebhookScope
	if v.Channels != nil {
		rules := make([]model.SessionRules, 0, len(*v.Channels))
		for _, r := range *v.Channels {
			rules = append(rules, model.SessionRules{
				ChannelID:  base.ChannelID(r.ChannelID),
				SessionIDs: r.SessionIDs,
				Labels:     r.Labels,
			})
		}
		out.Channels = rules
	}
	if v.Automations != nil {
		bots := make([]base.BotID, 0, len(v.Automations.BotIDs))
		for _, id := range v.Automations.BotIDs {
			bots = append(bots, base.BotID(id))
		}
		autos := make([]base.TaskID, 0, len(v.Automations.AutomationIDs))
		for _, id := range v.Automations.AutomationIDs {
			autos = append(autos, base.TaskID(id))
		}
		out.Automations = &model.WebhookAutomationScope{
			BotIDs:        bots,
			AutomationIDs: autos,
		}
	}
	return &out
}

func webhookScopeOutput(scope model.WebhookScope) WebhookScopeResp {
	var out WebhookScopeResp
	if len(scope.Channels) > 0 {
		out.Channels = sessionRulesOutput(scope.Channels)
	}
	if scope.Automations != nil && (len(scope.Automations.BotIDs) > 0 || len(scope.Automations.AutomationIDs) > 0) {
		bots := make([]string, 0, len(scope.Automations.BotIDs))
		for _, id := range scope.Automations.BotIDs {
			bots = append(bots, string(id))
		}
		autos := make([]string, 0, len(scope.Automations.AutomationIDs))
		for _, id := range scope.Automations.AutomationIDs {
			autos = append(autos, string(id))
		}
		out.Automations = &WebhookAutomationScopeResp{
			BotIDs:        bots,
			AutomationIDs: autos,
		}
	}
	return out
}

func webhookChangesFromInput(name, url, secret *string, scope *WebhookScopeReq, events *[]string, status *string, rawMeta *jsontext.Value) (model.WebhookChanges, error) {
	metadata, err := webhookMetadata(rawMeta)
	if err != nil {
		return model.WebhookChanges{}, errors.ErrInvalidArgument.Wrap(err, "Invalid metadata")
	}
	return model.WebhookChanges{
		Name:     name,
		URL:      url,
		Secret:   secret,
		Scope:    webhookScopeInput(scope),
		Events:   events,
		Status:   status,
		Metadata: metadata,
	}, nil
}

func sessionRulesOutput(v []model.SessionRules) []SessionRule {
	result := make([]SessionRule, 0, len(v))
	for _, r := range v {
		result = append(result, SessionRule{ChannelID: string(r.ChannelID), SessionIDs: r.SessionIDs, Labels: r.Labels})
	}
	return result
}

func webhookDropResp(d model.WebhookDrop) WebhookDropResp {
	var ackAt *time.Time
	if d.AcknowledgedAt != nil {
		t := d.AcknowledgedAt.Local()
		ackAt = &t
	}
	return WebhookDropResp{
		ID:             string(d.ID),
		WebhookID:      string(d.WebhookID),
		StartedAt:      d.StartedAt.Local(),
		EndedAt:        d.EndedAt.Local(),
		Dropped:        d.Dropped,
		AcknowledgedAt: ackAt,
	}
}

func webhookResp(row model.Webhook, sum model.WebhookSummary, resolvedNames map[string]string) (WebhookResp, error) {
	var scope model.WebhookScope
	if !row.Scope.IsSQLNull() && len(row.Scope.Bytes()) > 0 {
		var err error
		scope, err = row.Scope.Decode[model.WebhookScope]()
		if err != nil {
			return WebhookResp{}, err
		}
	}
	var sessionNames map[string]string
	if len(resolvedNames) > 0 && len(scope.Channels) > 0 {
		for _, r := range scope.Channels {
			for _, sid := range r.SessionIDs {
				key := string(r.ChannelID) + ":" + sid
				if name := resolvedNames[key]; name != "" {
					if sessionNames == nil {
						sessionNames = make(map[string]string)
					}
					sessionNames[key] = name
				}
			}
		}
	}
	drops := make([]WebhookDropResp, 0, len(sum.Drops))
	for _, d := range sum.Drops {
		drops = append(drops, webhookDropResp(d))
	}
	var until *time.Time
	if sum.UnackedDropsUntil != nil {
		t := sum.UnackedDropsUntil.Local()
		until = &t
	}
	return WebhookResp{
		ID:                 string(row.ID),
		Name:               row.Name,
		URL:                row.URL,
		Secret:             row.Secret,
		Scope:              webhookScopeOutput(scope),
		SessionNames:       sessionNames,
		Events:             row.Events,
		Status:             row.Status,
		Metadata:           row.Metadata.Bytes(),
		Delivered24h:       sum.Delivered24h,
		Delivered24hCapped: sum.Delivered24hCapped,
		Failed24h:          sum.Failed24h,
		Failed24hCapped:    sum.Failed24hCapped,
		UnackedDrops:       sum.UnackedDrops,
		UnackedDropsUntil:  until,
		Drops:              drops,
		CreatedAt:          row.CreatedAt.Local(),
		UpdatedAt:          row.UpdatedAt.Local(),
	}, nil
}

func webhookCallResp(row model.WebhookCall) WebhookCallResp {
	return WebhookCallResp{
		ID:                string(row.ID),
		AttemptNo:         row.AttemptNo,
		WebhookID:         string(row.WebhookID),
		EventID:           row.EventID,
		EventType:         row.EventType,
		URL:               row.URL,
		Event:             row.Event.Bytes(),
		Status:            row.Status,
		StatusCode:        row.StatusCode,
		ResponseBody:      row.ResponseBody,
		ResponseTruncated: row.ResponseTruncated,
		Error:             row.Error,
		DurationMs:        row.DurationMs,
		StartedAt:         row.StartedAt.Local(),
		FinishedAt:        row.FinishedAt.Local(),
	}
}

func webhookMetadata(v *jsontext.Value) (*sqltype.JSON, error) {
	if v == nil {
		return nil, nil
	}
	parsed, err := sqltype.ParseJSON(*v)
	return &parsed, err
}
