package task

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	entityservice "github.com/vibeidle/morning/internal/morning/service/entity"
	"github.com/vibeidle/morning/pkg/database"
)

type stubLabelChannels struct {
	sessions []model.Session
}

func (c *stubLabelChannels) GetMessage(context.Context, base.ChannelID, string, string) (model.Message, error) {
	return model.Message{}, nil
}

func (c *stubLabelChannels) GetSessionReadOnly(context.Context, base.ChannelID, string) (model.Session, bool, error) {
	return model.Session{}, false, nil
}

func (c *stubLabelChannels) ListSessions(_ context.Context, _ base.ChannelID, _, _, _ string, _ int) (model.SessionPage, error) {
	return model.SessionPage{Items: c.sessions}, nil
}

func (c *stubLabelChannels) ListMessages(context.Context, base.ChannelID, model.MessageQuery) (model.MessagePage, error) {
	return model.MessagePage{}, nil
}

func (c *stubLabelChannels) Tools(context.Context, base.ChannelID) ([]model.ChannelTool, bool, string, error) {
	return nil, false, "", nil
}

func TestSessionRulesLabelsMessageAdmissionAndZeroLazyMinting(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		t0 := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)

		msgs := []channelclient.MessageResp{
			{ID: "m1", SessionID: "presales-1@group", SenderID: "customer1", SenderName: "Customer 1", Type: "text", Content: "before label", Time: t0},
			{ID: "m2", SessionID: "presales-1@group", SenderID: "customer2", SenderName: "Customer 2", Type: "text", Content: "after label", Time: t0.Add(time.Minute)},
			{ID: "m3", SessionID: "casual@group", SenderID: "customer3", SenderName: "Customer 3", Type: "text", Content: "casual msg", Time: t0.Add(2 * time.Minute)},
		}
		del := newMessageDelivery(t, store, msgs...)

		service := windowFixture(t, handle, store, del.channels, nil, nil)
		entSvc := entityservice.New(store)
		entSvc.OnLabelsChanged(service.InvalidateLabels)

		rule, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Action:       testFunctionAction(),
			Name:         new("Presales Label Watch"),
			Trigger:      new("message"),
			SessionRules: new([]model.SessionRules{{ChannelID: del.id, Labels: []string{" 售前 "}}}),
		})
		if err != nil {
			t.Fatal(err)
		}
		del.listen(t, service)

		waitStatus := func(seq int64, want string) {
			t.Helper()
			deadline := time.Now().Add(3 * time.Second)
			for time.Now().Before(deadline) {
				rows, err := del.outcomes(ctx, seq)
				if err != nil {
					t.Fatal(err)
				}
				for _, row := range rows {
					if (row.AutomationID == rule.ID || (want == "not_recorded" && row.AutomationID == "")) && row.Status == want {
						return
					}
				}
				time.Sleep(5 * time.Millisecond)
			}
			rows, _ := del.outcomes(ctx, seq)
			t.Fatalf("seq %d did not reach %q: %+v", seq, want, rows)
		}

		seq1 := del.deliver(t, msgs[0])
		waitStatus(seq1, "not_recorded")
		if n := countIdentityRows(t, handle, del.id, "presales-1@group"); n != 0 {
			t.Fatalf("expected 0 identity rows before label, got %d", n)
		}

		grpURI := uri.FormatIdentityURI(string(del.id), model.IdentityKindGroup, "presales-1@group")
		if _, err := entSvc.Annotate(ctx, model.IdentityAnnotateInput{
			URIs:      []string{grpURI},
			AddLabels: []string{"售前"},
		}); err != nil {
			t.Fatal(err)
		}
		if n := countIdentityRows(t, handle, del.id, "presales-1@group"); n != 0 {
			t.Fatalf("label-only annotate must not create identity row, got %d", n)
		}

		seq2 := del.deliver(t, msgs[1])
		waitStatus(seq2, "succeeded")

		seq3 := del.deliver(t, msgs[2])
		waitStatus(seq3, "not_recorded")
		if n := countIdentityRows(t, handle, del.id, "casual@group"); n != 0 {
			t.Fatalf("expected 0 identity rows for casual group, got %d", n)
		}
	})
}

func TestSessionRulesLabelsCronExpansion(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		ch, err := store.EnsureChannel(ctx, "discord", "cron-labels")
		if err != nil {
			t.Fatal(err)
		}
		channels := &stubLabelChannels{
			sessions: []model.Session{
				{ChannelID: ch.ID, ID: "s_grp1", GroupID: "grp1@group", Name: "Presales 1"},
				{ChannelID: ch.ID, ID: "s_grp2", GroupID: "grp2@group", Name: "Casual 2"},
				{ChannelID: ch.ID, ID: "s_dm1", ContactID: "alice", Name: "Alice"},
			},
		}
		svc := windowFixture(t, handle, store, channels, nil, nil)
		entSvc := entityservice.New(store)
		entSvc.OnLabelsChanged(svc.InvalidateLabels)

		grp1URI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindGroup, "grp1@group")
		grp2URI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindGroup, "grp2@group")
		aliceURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, "alice")

		if _, err := entSvc.Annotate(ctx, model.IdentityAnnotateInput{
			URIs:      []string{grp1URI, aliceURI},
			AddLabels: []string{"售前"},
		}); err != nil {
			t.Fatal(err)
		}

		rules := []model.SessionRules{{ChannelID: ch.ID, Labels: []string{"售前"}}}
		got, err := svc.sessions(ctx, rules)
		if err != nil {
			t.Fatal(err)
		}
		want := []model.SessionRef{
			{ChannelID: ch.ID, SessionID: "s_grp1"},
			{ChannelID: ch.ID, SessionID: "s_dm1"},
		}
		if !slices.Equal(got, want) {
			t.Fatalf("sessions(labels=[售前]) = %+v, want %+v", got, want)
		}

		if _, err := entSvc.Annotate(ctx, model.IdentityAnnotateInput{
			URIs:      []string{grp2URI},
			AddLabels: []string{"售前"},
		}); err != nil {
			t.Fatal(err)
		}
		got2, err := svc.sessions(ctx, rules)
		if err != nil {
			t.Fatal(err)
		}
		if len(got2) != 3 {
			t.Fatalf("sessions after adding label = %+v, want 3 sessions", got2)
		}
	})
}
