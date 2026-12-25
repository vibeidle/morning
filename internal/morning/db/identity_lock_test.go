package db

import (
	"testing"

	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

func TestUpsertIdentityNoteFreeEditHumanAndAI(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		ctx := t.Context()
		store := New(handle)
		ch, err := store.EnsureChannel(ctx, "discord", "acct-free-note")
		if err != nil {
			t.Fatal(err)
		}
		personURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, "u_free_1")

		det1, err := store.UpsertIdentityNote(ctx, personURI, "Initial AI note", model.IdentityNoteSourceAI)
		if err != nil {
			t.Fatalf("initial AI upsert: %v", err)
		}
		if det1.Note != "Initial AI note" || det1.NoteSource != model.IdentityNoteSourceAI {
			t.Fatalf("initial AI = %+v", det1)
		}

		det2, err := store.UpsertIdentityNote(ctx, personURI, "Human note", model.IdentityNoteSourceHuman)
		if err != nil {
			t.Fatalf("human note upsert: %v", err)
		}
		if det2.Note != "Human note" || det2.NoteSource != model.IdentityNoteSourceHuman {
			t.Fatalf("human note = %+v", det2)
		}

		det3, err := store.UpsertIdentityNote(ctx, personURI, "Updated AI note", model.IdentityNoteSourceAI)
		if err != nil {
			t.Fatalf("AI update after human note: %v", err)
		}
		if det3.Note != "Updated AI note" || det3.NoteSource != model.IdentityNoteSourceAI {
			t.Fatalf("AI update = %+v, want overwritten note with ai source", det3)
		}
	})
}
