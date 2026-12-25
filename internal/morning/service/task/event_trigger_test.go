package task

import (
	"encoding/json/jsontext"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	entityservice "github.com/vibeidle/morning/internal/morning/service/entity"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

// TestEventTriggerRejectsFeedbackSources checks: Feedback events cannot trigger source execution, preventing Run results or outbound status from triggering another execution.
func TestEventTriggerRejectsFeedbackSources(t *testing.T) {
	t.Parallel()
	for _, valid := range []string{"custom.event", "slack.*", "rpa.invoice.*", "channel.updated", "subsession.updated"} {
		row := model.Automation{Trigger: "event", Events: sqltype.StringList{valid}}
		if err := validateEventOptions(row); err != nil {
			t.Fatalf("valid event pattern %q rejected: %v", valid, err)
		}
	}
	for _, name := range []string{
		"message.created", "message.*", "run.finished", "run.*", "automation.custom",
		"outbox.drafted", "outbox.finished", "system.*", "directory.*", "view.*", "morning.*", "webhook.*",
		"contact.updated", "group.updated", "session.updated", "submessage.updated",
		"*", "*.failed", "we*", "sync.delt[a]", "channel.statu[s]", "event.outcome_updated",
	} {
		row := model.Automation{Trigger: "event", Events: sqltype.StringList{name}}
		if err := validateEventOptions(row); err == nil {
			t.Fatalf("%s was accepted as a source event trigger", name)
		}
	}
}

func TestEventTriggerEnforcesSessionLabelsAndTargets(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		ch, err := store.EnsureChannel(ctx, "slack", "event-label-test")
		if err != nil {
			t.Fatal(err)
		}
		svc := windowFixture(t, h, store, &stubLabelChannels{}, &countingFunctions{coalesce: "latest"}, &recordingPublisher{})
		svc.SetSessionTargets(model.NewSessionTargets())
		entSvc := entityservice.New(store)
		entSvc.OnLabelsChanged(svc.InvalidateLabels)

		rule := eventAutomation(t, store, "slack.alert", []model.SessionRules{{
			ChannelID: ch.ID,
			Labels:    []string{"vip"},
		}})
		if err := svc.ReloadLabels(ctx); err != nil {
			t.Fatal(err)
		}

		unlabeledData, _ := sqltype.ParseJSON(jsontext.Value(`{"sessionID":"s_casual"}`))
		rows, err := svc.assignChannelEvent(ctx, model.EventLog{
			Sequence:  1,
			ChannelID: ch.ID,
			Type:      "slack.alert",
			SessionID: "s_casual",
			Data:      unlabeledData,
			Time:      time.Now(),
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 0 {
			t.Fatalf("unlabeled session matched event rule with Labels=[vip]: %+v", rows)
		}

		emptyData, _ := sqltype.ParseJSON(jsontext.Value(`{}`))
		rows, err = svc.assignChannelEvent(ctx, model.EventLog{
			Sequence:  2,
			ChannelID: ch.ID,
			Type:      "slack.alert",
			Data:      emptyData,
			Time:      time.Now(),
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 1 || rows[0].AutomationID != rule.ID {
			t.Fatalf("channel-level event (empty sessionID) must match rule by channelID (M6): %+v", rows)
		}

		grpURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindGroup, "grp_vip")
		if _, err := entSvc.Annotate(ctx, model.IdentityAnnotateInput{
			URIs:      []string{grpURI},
			AddLabels: []string{"vip"},
		}); err != nil {
			t.Fatal(err)
		}
		svc.sessionTargets.SetBackupEnabled(ch.ID, true)
		vipData, _ := sqltype.ParseJSON(jsontext.Value(`{"sessionID":"s_vip"}`))

		rows, err = svc.assignChannelEvent(ctx, model.EventLog{
			Sequence:  3,
			ChannelID: ch.ID,
			Type:      "slack.alert",
			SessionID: "s_vip",
			Data:      vipData,
			Time:      time.Now(),
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 0 {
			t.Fatalf("unconfirmed backup-enabled session matched: %+v", rows)
		}

		epoch, seq := svc.sessionTargets.BeginObservation(ch.ID)
		svc.sessionTargets.Observe(ch.ID, "s_vip", "grp_vip", "", true, epoch, seq)
		rows, err = svc.assignChannelEvent(ctx, model.EventLog{
			Sequence:  4,
			ChannelID: ch.ID,
			Type:      "slack.alert",
			SessionID: "s_vip",
			Data:      vipData,
			Time:      time.Now(),
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 1 || rows[0].AutomationID != rule.ID || rows[0].Status != "queued" {
			t.Fatalf("labeled resolved session did not match: %+v", rows)
		}
	})
}
