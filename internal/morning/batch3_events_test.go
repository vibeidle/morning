package morning_test

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	channelservice "github.com/vibeidle/morning/internal/morning/service/channel"
	eventservice "github.com/vibeidle/morning/internal/morning/service/events"
	"github.com/vibeidle/morning/internal/morning/service/execution"
	"github.com/vibeidle/morning/internal/morning/service/outbox"
	pipelineservice "github.com/vibeidle/morning/internal/morning/service/pipeline"
	taskservice "github.com/vibeidle/morning/internal/morning/service/task"
	runtime "github.com/vibeidle/morning/internal/script"
	"github.com/vibeidle/morning/internal/workflow"
	workflowdb "github.com/vibeidle/morning/internal/workflow/db"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

type batch3ScriptSpy struct {
	calls atomic.Int32
	hit   chan string
}

func (s *batch3ScriptSpy) Run(_ context.Context, req runtime.Request) (runtime.Result, error) {
	s.calls.Add(1)
	select {
	case s.hit <- string(req.Input):
	default:
	}
	return runtime.Result{Output: jsontext.Value(`{"ok":true}`)}, nil
}

type noopOutboxChannels struct{}

func (noopOutboxChannels) IsOnline(base.ChannelID) bool { return false }

func (noopOutboxChannels) CallTool(context.Context, model.ToolInvocation, func(model.ToolFrame) error) (jsontext.Value, error) {
	return jsontext.Value(`{}`), nil
}

// TestBatch3EventsEndToEndDeliveries verifies Deliverables 1, 3, and 4 end-to-end across Automations and Webhooks:
// channel.offline triggers both an event Automation and a Webhook, outbox.updated routes via scope.automations, and canceling a queued run delivers run.finished status="canceled".
func TestBatch3EventsEndToEndDeliveries(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		wfStore := workflowdb.New(h)
		if err := wfStore.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		engine, err := workflow.New(ctx, wfStore, 2, 2, func(error) {})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(engine.Close)

		hub, err := eventservice.New()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = hub.Close() })
		hub.SetAdmission(store, channelservice.MessageValue)

		chSvc, err := channelservice.New(4, channelservice.ToolConfig{Timeout: time.Second}, store, nil, hub)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = chSvc.Close() })
		chSvc.SetOfflineThreshold(60 * time.Millisecond)

		tasks := taskservice.New(store, stubHubAccounts{}, chSvc, engine, wfStore, hub, 30)
		spy := &batch3ScriptSpy{hit: make(chan string, 2)}
		tasks.SetScriptRunner(spy)
		if err := tasks.Listen(ctx, hub); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(tasks.Close)

		pipe := pipelineservice.New(store, hub)
		if err := pipe.Start(ctx); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pipe.Close)

		obSvc := outbox.New(store, noopOutboxChannels{}, time.Second, hub)
		execSvc := execution.New(store, wfStore, engine, nil)
		execSvc.SetEventPublisher(hub)

		ch, err := store.SaveInfo(ctx, model.Channel{ChannelType: "mock", AccountID: "b3-e2e-ch", Finger: "fixture"})
		if err != nil {
			t.Fatal(err)
		}
		now := sqltype.NormalizeTime(time.Now())
		botRow := &model.Bot{ID: base.NewBotID(), Slug: "b3-bot", Name: "B3 Bot", Enabled: true, CreatedAt: now, UpdatedAt: now}
		if err := store.CreateBot(ctx, botRow); err != nil {
			t.Fatal(err)
		}

		offlineRule, err := tasks.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:         new("Offline Alert"),
			BotID:        &botRow.ID,
			Trigger:      new("event"),
			Events:       &[]string{event.ChannelOffline},
			SessionRules: &[]model.SessionRules{{ChannelID: ch.ID}},
			Action:       &model.AutomationAction{Kind: "script", Code: `export default () => ({})`},
		})
		if err != nil {
			t.Fatalf("create channel.offline automation: %v", err)
		}

		type hookDelivery struct {
			Type      string         `json:"type"`
			ChannelID string         `json:"channelID"`
			Data      jsontext.Value `json:"data"`
		}
		var (
			mu         sync.Mutex
			deliveries []hookDelivery
		)
		gotCh := make(chan hookDelivery, 8)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			var d hookDelivery
			if json.Unmarshal(raw, &d) == nil {
				mu.Lock()
				deliveries = append(deliveries, d)
				mu.Unlock()
				gotCh <- d
			}
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(srv.Close)

		chHookEvents := []string{event.ChannelOffline}
		chHookScope := model.WebhookScope{Channels: []model.SessionRules{{ChannelID: ch.ID}}}
		if _, err := pipe.SaveWebhook(ctx, "", model.WebhookChanges{
			Name:   new("offline-hook"),
			URL:    &srv.URL,
			Events: &chHookEvents,
			Scope:  &chHookScope,
		}); err != nil {
			t.Fatal(err)
		}

		autoHookEvents := []string{event.OutboxUpdated, event.RunFinished}
		autoHookScope := model.WebhookScope{Automations: &model.WebhookAutomationScope{BotIDs: []base.BotID{botRow.ID}}}
		if _, err := pipe.SaveWebhook(ctx, "", model.WebhookChanges{
			Name:   new("auto-hook"),
			URL:    &srv.URL,
			Events: &autoHookEvents,
			Scope:  &autoHookScope,
		}); err != nil {
			t.Fatal(err)
		}

		if err := chSvc.Start(ctx); err != nil {
			t.Fatal(err)
		}
		chSvc.StartOfflineMonitoring(ctx)

		select {
		case input := <-spy.hit:
			if !strings.Contains(input, event.ChannelOffline) {
				t.Fatalf("automation input missing channel.offline: %s", input)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for channel.offline event automation to run")
		}

		draftTask, err := obSvc.CreateTask(ctx, model.OutboxDraft{
			Name:         "B3 Outbox",
			Requested:    model.OutboxRequestedDraft,
			AuthorKind:   model.OutboxAuthorRun,
			AuthorID:     "run_b3",
			Reason:       "approval needed",
			AutomationID: string(offlineRule.ID),
			BotID:        string(botRow.ID),
			ScheduledAt:  new(time.Now().Add(time.Hour)),
			Targets:      []model.OutboxTarget{{ChannelID: string(ch.ID), SessionID: "room-1"}},
			Candidates:   []model.OutboxCandidateDraft{{Contents: []model.OutboxContentItem{{Type: "text", Content: "PRIVATE_OUTBOX_BODY"}}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		detail, err := obSvc.GetTaskWithTargets(ctx, draftTask.ID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := obSvc.ApproveTask(ctx, draftTask.ID, model.OutboxApproveInput{
			Approver:         "admin",
			RequestID:        "b3-approve",
			CandidateIndex:   detail.Candidates[0].Position,
			ExpectedRevision: draftTask.Revision,
			CandidateDigest:  detail.Candidates[0].ContentDigest,
		}); err != nil {
			t.Fatal(err)
		}

		cfgJSON, err := sqltype.EncodeJSON(model.RunConfig{
			Name:  offlineRule.Name,
			BotID: botRow.ID,
			Origin: model.RunOrigin{
				Kind:      model.RunOriginEvent,
				ChannelID: ch.ID,
				SessionID: "room-1",
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		queued, err := store.AdmitAssignment(ctx, model.RunAssignment{
			ID:           base.NewRunID(),
			AutomationID: offlineRule.ID,
			BotID:        string(botRow.ID),
			Lane:         string(offlineRule.ID),
			OriginKind:   model.RunOriginEvent,
			Config:       cfgJSON,
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := execSvc.Cancel(ctx, queued.ID); err != nil {
			t.Fatal(err)
		}

		seenOffline := false
		seenOutboxUpdated := false
		seenRunCanceled := false
		deadline := time.After(3 * time.Second)
		for !(seenOffline && seenOutboxUpdated && seenRunCanceled) {
			select {
			case d := <-gotCh:
				switch d.Type {
				case event.ChannelOffline:
					if d.ChannelID == string(ch.ID) {
						seenOffline = true
					}
				case event.OutboxUpdated:
					if strings.Contains(string(d.Data), "PRIVATE_OUTBOX_BODY") {
						t.Fatalf("outbox.updated webhook leaked body: %s", d.Data)
					}
					if strings.Contains(string(d.Data), draftTask.ID) {
						seenOutboxUpdated = true
					}
				case event.RunFinished:
					var rf model.RunFinished
					if json.Unmarshal(d.Data, &rf) == nil && rf.RunID == queued.ID && rf.Status == "canceled" {
						seenRunCanceled = true
					}
				}
			case <-deadline:
				mu.Lock()
				got := append([]hookDelivery(nil), deliveries...)
				mu.Unlock()
				t.Fatalf("timed out waiting for webhooks: offline=%v outboxUpdated=%v runCanceled=%v got=%+v", seenOffline, seenOutboxUpdated, seenRunCanceled, got)
			}
		}
	})
}
