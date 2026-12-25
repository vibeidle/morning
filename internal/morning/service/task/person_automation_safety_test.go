package task

import (
	"slices"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/channelclient"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
)

// TestPersonLinkNeverSilentlyEscalatesAutomationSenders verifies the Wave 4 security invariant:
// Automation.Senders stores ONLY frozen account-level identity_uri[] snapshots.
// Linking account B to Person(A) MUST NEVER silently authorize account B to trigger an automation
// that only allows account A until the user explicitly opts account B in.
func TestPersonLinkNeverSilentlyEscalatesAutomationSenders(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		t0 := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)

		msgs := []channelclient.MessageResp{
			{ID: "msg-a-1", SessionID: "room", SenderID: "alice_a", SenderName: "Alice A", Type: "text", Content: "ping from A", Time: t0},
			{ID: "msg-b-1", SessionID: "room", SenderID: "alice_b", SenderName: "Alice B", Type: "text", Content: "ping from B before opt-in", Time: t0.Add(time.Minute)},
			{ID: "msg-b-2", SessionID: "room", SenderID: "alice_b", SenderName: "Alice B", Type: "text", Content: "ping from B after opt-in", Time: t0.Add(2 * time.Minute)},
		}
		delivery := newMessageDelivery(t, store, msgs...)

		uriA := uri.FormatIdentityURI(string(delivery.id), model.IdentityKindContact, "alice_a")
		uriB := uri.FormatIdentityURI(string(delivery.id), model.IdentityKindContact, "alice_b")

		service := windowFixture(t, handle, store, delivery.channels, nil, nil)
		rule, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Action:       testFunctionAction(),
			Name:         new("Allow Alice A Only"),
			Trigger:      new("message"),
			SessionRules: new([]model.SessionRules{{ChannelID: delivery.id, SessionIDs: []string{"room"}}}),
			Senders:      &model.SenderSelection{Allow: []string{uriA}},
		})
		if err != nil {
			t.Fatal(err)
		}

		if _, _, err := store.LinkPersonAccounts(ctx, []string{uriA, uriB}, "Alice"); err != nil {
			t.Fatalf("LinkPersonAccounts: %v", err)
		}

		delivery.listen(t, service)

		waitStatus := func(seq int64, want ...string) {
			t.Helper()
			deadline := time.Now().Add(3 * time.Second)
			for time.Now().Before(deadline) {
				rows, err := delivery.outcomes(ctx, seq)
				if err != nil {
					t.Fatal(err)
				}
				for _, row := range rows {
					if row.AutomationID != rule.ID && !(row.AutomationID == "" && slices.Contains(want, "not_recorded")) {
						continue
					}
					if slices.Contains(want, row.Status) {
						return
					}
				}
				time.Sleep(5 * time.Millisecond)
			}
			rows, _ := delivery.outcomes(ctx, seq)
			t.Fatalf("sequence %d did not reach %v; rows=%+v", seq, want, rows)
		}

		seqA := delivery.deliver(t, msgs[0])
		waitStatus(seqA, "queued", "running", "succeeded")

		seqB1 := delivery.deliver(t, msgs[1])
		waitStatus(seqB1, "not_recorded")

		if _, err := service.Update(ctx, auth.LocalAdmin, rule.ID, model.AutomationChanges{
			Senders: &model.SenderSelection{Allow: []string{uriA, uriB}},
		}); err != nil {
			t.Fatalf("Update automation senders: %v", err)
		}
		seqB2 := delivery.deliver(t, msgs[2])
		waitStatus(seqB2, "queued", "running", "succeeded")
	})
}
