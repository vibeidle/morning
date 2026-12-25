package task

import (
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
	"github.com/vibeidle/morning/pkg/database"
)

func TestEntityTriggerORAndBindingSelf(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		mention := []base.Mention{{ContactID: "self"}}
		cases := []struct {
			id, session, sender string
			mentions            []base.Mention
			status              string
		}{
			{"accepted", "X", "alice", mention, "succeeded"},
			{"denied", "X", "bob", mention, "not_recorded"},
			{"unselected", "X", "charlie", mention, "not_recorded"},
			{"unknown", "X", "", mention, "rejected"},
			{"other-session", "Y", "alice", mention, "not_recorded"},
			{"all", "X", "alice", []base.Mention{{All: true}}, "not_recorded"},
			{"nickname", "X", "alice", nil, "not_recorded"},
			{"echo", "X", "self", mention, "not_recorded"},
			{"own-input", "X", "self", mention, "succeeded"},
			{"other-echo", "Y", "self", mention, "not_recorded"},
			{"not-own", "X", "alice", mention, "not_recorded"},
			{"unresolved-open", "Y", "", mention, "rejected"},
		}
		messages := make([]channelclient.MessageResp, len(cases))
		for index, tc := range cases {
			messages[index] = channelclient.MessageResp{ID: tc.id, SessionID: tc.session, SenderID: tc.sender, SenderName: "Alice", Type: "text", Content: "self Alice", Mentions: tc.mentions, Time: time.Date(2026, 10, 21, 9, index, 0, 0, time.UTC)}
		}
		delivery := newMessageDelivery(t, store, messages...)
		aliceURI := uri.FormatIdentityURI(string(delivery.id), model.IdentityKindContact, "alice")
		bobURI := uri.FormatIdentityURI(string(delivery.id), model.IdentityKindContact, "bob")
		service := windowFixture(t, handle, store, delivery.channels, nil, nil)
		row, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{Action: testFunctionAction(),
			Name: new("Entity trigger"), Trigger: new("message"),
			SessionRules:   new([]model.SessionRules{{ChannelID: delivery.id, SessionIDs: []string{"X"}}}),
			Senders:        &model.SenderSelection{Allow: []string{aliceURI, bobURI}, Deny: []string{bobURI}},
			MessageFilters: new([]model.MessageFilter{{MentionSelf: true}, {MentionSelf: true}}),
		})
		if err != nil {
			t.Fatal(err)
		}
		delivery.listen(t, service)
		for index, tc := range cases {
			if tc.id == "own-input" {
				if _, err := service.Update(ctx, auth.LocalAdmin, row.ID, model.AutomationChanges{
					Senders:      &model.SenderSelection{},
					SessionRules: new([]model.SessionRules{{ChannelID: delivery.id, SessionIDs: []string{"X"}, Self: "only"}, {ChannelID: delivery.id, SessionIDs: []string{"Y"}}}),
				}); err != nil {
					t.Fatal(err)
				}
			}
			delivery.waitOutcome(t, delivery.deliver(t, messages[index]), tc.status)
			switch tc.id {
			case "accepted":
				runs := messageRuns(t, service, row.ID)
				if len(runs) != 1 {
					t.Fatalf("one event matching two OR entries produced %d Runs", len(runs))
				}
				cfg := runConfig(t, service, runs[0])
				if cfg.Subject != row.Subject {
					t.Fatalf("source sender replaced the Automation principal: subject=%q", cfg.Subject)
				}
				input := cfg.Invocation
				sender := model.InvocationSender{IdentityURI: aliceURI, ChannelID: delivery.id, SourceID: "alice"}
				if input == nil || input.Sender == nil || *input.Sender != sender || !slices.Equal(input.MatchedTriggers, []int{0, 1}) || input.MessageRef == nil || *input.MessageRef != (model.MessageRef{ChannelID: delivery.id, SessionID: "X", MessageID: "accepted"}) {
					t.Fatalf("wrong action input: %+v", input)
				}
			case "echo":
				if runs := messageRuns(t, service, row.ID); len(runs) != 1 {
					t.Fatalf("denied source created a Run: %+v", runs)
				}
			case "own-input":
				if runs := messageRuns(t, service, row.ID); len(runs) != 2 {
					t.Fatalf("explicit self binding did not invoke: %d", len(runs))
				}
			}
		}
		if runs := messageRuns(t, service, row.ID); len(runs) != 2 {
			t.Fatalf("self permission leaked to another binding: %d", len(runs))
		}
	})
}
