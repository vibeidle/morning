package task

import (
	"testing"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/admin"
	"github.com/vibeidle/morning/internal/morning/service/apikey"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

// A sender allowed to trigger never becomes an Automation manager.
func TestAllowedSenderCannotManageAutomation(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		ctx := t.Context()
		service, _ := originFixture(t, handle, store)
		ch, err := store.EnsureChannel(ctx, "test", "sender")
		if err != nil {
			t.Fatal(err)
		}
		aliceURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, "alice")
		row, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{Action: testFunctionAction(), Name: new("owned by admin"), Senders: &model.SenderSelection{Allow: []string{aliceURI}}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = service.Get(ctx, auth.LocalAdmin, row.ID); err != nil {
			t.Fatal(err)
		}
		if _, err = service.Update(ctx, "", row.ID, model.AutomationChanges{Name: new("hijacked")}); !errors.Is(err, errors.ErrUnauthenticated) {
			t.Fatalf("empty subject updated automation: %v", err)
		}
		if err = service.Delete(ctx, "", row.ID); !errors.Is(err, errors.ErrUnauthenticated) {
			t.Fatalf("empty subject deleted automation: %v", err)
		}
		if _, err = service.Start(ctx, "", row.ID); !errors.Is(err, errors.ErrUnauthenticated) {
			t.Fatalf("empty subject ran automation as manager: %v", err)
		}
		key, err := apikey.New(store).Create(ctx, &model.APIKey{Name: "Channel reader", Status: model.APIKeyStatusActive, AllChannels: true})
		if err != nil {
			t.Fatal(err)
		}
		service.accounts = admin.SubjectLookup(store.APIKey)
		if _, err = service.Start(ctx, string(key.ID), row.ID); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("ordinary key ran admin Automation: %v", err)
		}
		saved, err := service.Get(ctx, auth.LocalAdmin, row.ID)
		if err != nil || saved.Name != "owned by admin" {
			t.Fatalf("configuration changed: %+v %v", saved, err)
		}
	})
}
