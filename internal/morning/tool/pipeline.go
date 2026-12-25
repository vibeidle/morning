package tool

import (
	"context"
	"encoding/json/jsontext"
	"time"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

// Pipeline reuses independent storage and forwarding domains without calling itself over HTTP.
type Pipeline interface {
	Webhooks(context.Context) ([]model.Webhook, error)
	Webhook(context.Context, base.WebhookID) (model.Webhook, error)
	SaveWebhook(context.Context, base.WebhookID, model.WebhookChanges) (model.Webhook, error)
	DeleteWebhook(context.Context, base.WebhookID) error
	Calls(context.Context, base.WebhookID, string, base.WebhookCallID, string, int) ([]model.WebhookCall, error)
}

// WebhookEntries manages parallel forwarding branches without putting callback configuration in Automations.
func WebhookEntries(accounts Accounts, pipeline Pipeline) []agenttool.Entry {
	return []agenttool.Entry{
		entry(accounts, builtin("webhook.list", "List webhooks", "Without webhookID, return every forwarding rule with its masked secret and domain-scoped filter. With webhookID, read that rule; calls:true instead pages its delivery records (status, statusCode, error) in ascending ID order. Destinations run in isolated per-target worker pools and failed calls are not retried automatically.", true, true, 15, object(`"webhookID":{"type":"string"},"calls":{"type":"boolean"},`+page), "forwarding", "callback", "deliveries", "events", "http"), func(ctx context.Context, _ Access, in webhookInput) (any, error) {
			if in.WebhookID == "" {
				if in.Calls || in.Cursor != "" {
					return nil, agenttool.ArgumentFailure("calls requires webhookID")
				}
				rows, err := pipeline.Webhooks(ctx)
				out := []webhookView{}
				for _, row := range rows {
					out = append(out, webhookOutput(row))
				}
				return out, err
			}
			if !in.Calls {
				row, err := pipeline.Webhook(ctx, in.WebhookID)
				return webhookOutput(row), err
			}
			if _, err := pipeline.Webhook(ctx, in.WebhookID); err != nil {
				return nil, err
			}
			rows, pagination, err := discoveryList("webhook_calls", in.Cursor, "", in.Limit, func(p model.Page) ([]model.WebhookCall, error) {
				return pipeline.Calls(ctx, in.WebhookID, "", base.WebhookCallID(p.After), p.Before, p.Limit)
			}, func(v model.WebhookCall) string { return string(v.ID) })
			if err != nil {
				return nil, err
			}
			items := make([]webhookCallView, 0, len(rows))
			for _, row := range rows {
				items = append(items, webhookCallView{ID: row.ID, AttemptNo: row.AttemptNo, EventID: row.EventID, EventType: row.EventType, Status: row.Status, StatusCode: row.StatusCode, Error: row.Error, DurationMs: row.DurationMs, StartedAt: row.StartedAt.Local(), FinishedAt: row.FinishedAt.Local()})
			}
			return discoveryPage[webhookCallView]{Items: items, Pagination: pagination}, nil
		}),
		withAtomicLock(entry(accounts, builtin("webhook.manage", "Create, update or delete webhook", "op create POSTs matching events to url with Standard Webhooks signatures; needs url and events (exact event names or path.Match Glob patterns like message.*, slack.*, run.*, *); secret is generated when omitted; name is an optional display label. op update replaces only supplied fields of webhookID; disabling does not cancel in-flight callbacks or replay history. op delete stops future forwarding and keeps call records. status disabled pauses; scope {channels?: [{channelID, sessionIDs?, labels?}], automations?: {botIDs?, automationIDs?}} restricts each event domain independently (omit a domain or pass {} to match all sources; empty channels or empty automations are rejected).", false, true, 15, object(`"op":`+enum("create", "update", "delete")+`,"webhookID":{"type":"string"},"name":{"type":"string"},"url":{"type":"string"},"secret":{"type":"string"},"status":`+enum("enabled", "disabled")+`,"metadata":{"type":"object"},"scope":{"type":"object","properties":{"channels":{"type":"array","items":{"type":"object"}},"automations":{"type":"object","properties":{"botIDs":{"type":"array","items":{"type":"string"}},"automationIDs":{"type":"array","items":{"type":"string"}}}}}},"events":`+strList, "op"), "forwarding", "callback", "create", "subscribe", "http"), func(ctx context.Context, _ Access, in webhookInput) (any, error) {
			changes, err := in.changes()
			if err != nil {
				return nil, err
			}
			switch in.Op {
			case "create":
				if in.WebhookID != "" || in.URL == nil || in.Events == nil {
					return nil, agenttool.ArgumentFailure("create needs url and events and no webhookID")
				}
				row, err := pipeline.SaveWebhook(ctx, "", changes)
				return webhookOutput(row), err
			case "update":
				if in.WebhookID == "" || changes == (model.WebhookChanges{}) {
					return nil, agenttool.ArgumentFailure("update needs webhookID and at least one field")
				}
				row, err := pipeline.SaveWebhook(ctx, in.WebhookID, changes)
				return webhookOutput(row), err
			case "delete":
				if in.WebhookID == "" || changes != (model.WebhookChanges{}) {
					return nil, agenttool.ArgumentFailure("delete takes webhookID only")
				}
				return map[string]any{"webhookID": in.WebhookID, "deleted": true}, pipeline.DeleteWebhook(ctx, in.WebhookID)
			}
			return nil, invalidOp(in.Op)
		}), pipeline, "create", "update", "delete"),
	}
}

type webhookCallView struct {
	ID         base.WebhookCallID `json:"id"`
	AttemptNo  int64              `json:"attemptNo"`
	EventID    string             `json:"eventID"`
	EventType  string             `json:"eventType"`
	Status     string             `json:"status"`
	StatusCode int                `json:"statusCode"`
	Error      string             `json:"error,omitempty"`
	DurationMs int64              `json:"durationMs"`
	StartedAt  time.Time          `json:"startedAt"`
	FinishedAt time.Time          `json:"finishedAt"`
}

type webhookInput struct {
	// Op selects the webhook.manage action.
	Op string `json:"op"`
	// Calls pages delivery records of webhookID in webhook.list.
	Calls bool `json:"calls"`
	// Cursor continues a call page.
	Cursor string `json:"cursor"`
	// Limit bounds a call page.
	Limit int `json:"limit"`
	// WebhookID is the saved server rule ID, not accepted on creation.
	WebhookID base.WebhookID `json:"webhookID"`
	// Name is the optional human-readable display label.
	Name *string `json:"name"`
	// URL is the fixed POST destination.
	URL *string `json:"url"`
	// Secret is the signing key, generated automatically when omitted on creation.
	Secret *string `json:"secret"`
	// Status is enabled or disabled.
	Status *string `json:"status"`
	// Metadata is a local notes object.
	Metadata *jsontext.Value `json:"metadata"`
	// Scope restricts sources by domain; omitted domains match all sources.
	Scope *model.WebhookScope `json:"scope"`
	// Events contains exact event names or Glob patterns.
	Events *[]string `json:"events"`
}

func (in webhookInput) changes() (model.WebhookChanges, error) {
	c := model.WebhookChanges{Name: in.Name, URL: in.URL, Secret: in.Secret, Status: in.Status, Scope: in.Scope, Events: in.Events}
	if in.Metadata != nil {
		value, err := sqltype.ParseJSON(*in.Metadata)
		if err != nil {
			return c, err
		}
		c.Metadata = &value
	}
	return c, nil
}

type webhookView struct {
	// ID is the server rule ID.
	ID base.WebhookID `json:"id"`
	// Name is the optional display label.
	Name string `json:"name"`
	// URL is the POST destination.
	URL string `json:"url"`
	// Secret is the masked signing key; the full value is never returned to models.
	Secret string `json:"secret"`
	// Status is the current enabled/disabled state.
	Status string `json:"status"`
	// Metadata is a local notes object.
	Metadata jsontext.Value `json:"metadata"`
	// Scope holds domain-scoped source filters.
	Scope jsontext.Value `json:"scope"`
	// Events contains exact event names or Glob patterns.
	Events []string `json:"events"`
	// UpdatedAt is the last modification time in the service TZ.
	UpdatedAt time.Time `json:"updatedAt"`
}

func webhookOutput(row model.Webhook) webhookView {
	scopeBytes := row.Scope.Bytes()
	if len(scopeBytes) == 0 {
		scopeBytes = []byte("{}")
	}
	return webhookView{
		ID:        row.ID,
		Name:      row.Name,
		URL:       row.URL,
		Secret:    model.MaskKey(row.Secret),
		Status:    row.Status,
		Metadata:  row.Metadata.Bytes(),
		Scope:     scopeBytes,
		Events:    row.Events,
		UpdatedAt: row.UpdatedAt.Local(),
	}
}
