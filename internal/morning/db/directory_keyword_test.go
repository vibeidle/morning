package db_test

import (
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
)

func TestContactAndGroupKeywordFilters(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		id := base.NewChannelID()
		for _, row := range []struct{ id, name, remark string }{
			{"name", "Needle%_ match", ""},
			{"remark", "other", "Needle%_ match"},
			{"case", "needle%_ mismatch", ""},
			{"wildcard", "NeedleXY mismatch", ""},
		} {
			if err := store.SaveContact(t.Context(), model.Contact{ChannelID: id, ID: row.id, Name: row.name, Remark: row.remark}); err != nil {
				t.Fatal(err)
			}
			if err := store.SaveGroup(t.Context(), model.Group{ChannelID: id, ID: row.id, Name: row.name, Remark: row.remark}, nil); err != nil {
				t.Fatal(err)
			}
		}
		contacts, count, err := store.Contacts(t.Context(), string(id), model.ContactFilter{Keyword: "Needle%_", Limit: 100})
		if err != nil || count != 2 || len(contacts) != 2 {
			t.Fatalf("contacts = %+v, count=%d, err=%v", contacts, count, err)
		}
		for _, row := range contacts {
			if row.ID != "name" && row.ID != "remark" {
				t.Fatalf("unexpected contact %s", row.ID)
			}
		}
		groups, count, err := store.Groups(t.Context(), string(id), model.GroupFilter{Keyword: "Needle%_", Limit: 100})
		if err != nil || count != 2 || len(groups) != 2 {
			t.Fatalf("groups = %+v, count=%d, err=%v", groups, count, err)
		}
		for _, row := range groups {
			if row.ID != "name" && row.ID != "remark" {
				t.Fatalf("unexpected group %s", row.ID)
			}
		}
	})
}
