package db_test

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestPreparedSyncPublicationAndCleanup(t *testing.T) {
	databasetest.Serial("changes process environment")
	stageDir := t.TempDir()
	t.Setenv("TMPDIR", stageDir)
	dbtest.Run(t, func(t *testing.T, s *db.Store, _ *database.Handle) {
		resource, err := s.EnsureChannel(t.Context(), "mock", "prepared")
		if err != nil {
			t.Fatal(err)
		}
		checkClean := func() {
			t.Helper()
			files, err := filepath.Glob(filepath.Join(stageDir, "morning-sync-*"))
			if err != nil || len(files) != 0 {
				t.Fatal("staging files leaked", files, err)
			}
		}
		for _, failure := range []string{"source", "duplicate", "sequence", ""} {
			t.Run(failure, func(t *testing.T) {
				prepared, err := s.PrepareSync(t.Context(), resource.ID, []string{"contacts"}, func(add func(db.SyncChange) error) (int64, error) {
					change := db.SyncChange{Kind: "contacts", ID: "c", Contact: model.Contact{ID: "c", ChannelID: resource.ID, Name: "prepared"}}
					if err := add(change); err != nil {
						return 0, err
					}
					switch failure {
					case "source":
						return 0, errors.ErrUpstream
					case "duplicate":
						return 1, add(change)
					case "sequence":
						return 0, nil
					}
					return 1, nil
				})
				if _, err := s.Contact(t.Context(), string(resource.ID), "c"); !errors.Is(err, errors.ErrNotFound) {
					t.Fatal("preparation published data before Apply", err)
				}
				if failure != "" {
					if err == nil || prepared != nil {
						t.Fatal("invalid source prepared", prepared, err)
					}
					checkClean()
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				defer prepared.Close()
				if err := prepared.Apply(t.Context()); err != nil {
					t.Fatal(err)
				}
				row, err := s.Contact(t.Context(), string(resource.ID), "c")
				if err != nil || row.Name != "prepared" {
					t.Fatal(row, err)
				}
			})
			checkClean()
		}
	})
}

func TestSyncStreamAtomicity(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, _ *database.Handle) {
		ctx := t.Context()
		resource, err := s.SaveInfo(ctx, model.Channel{ChannelType: "mock", AccountID: "stream"})
		if err != nil {
			t.Fatal(err)
		}
		encode := func(items []db.SyncChange) func() (db.SyncChange, error) {
			i := 0
			return func() (db.SyncChange, error) {
				if i == len(items) {
					return db.SyncChange{}, io.EOF
				}
				v := items[i]
				v.Contact.ChannelID, v.Group.ChannelID, v.Member.ChannelID = resource.ID, resource.ID, resource.ID
				i++
				return v, nil
			}
		}

		items := []db.SyncChange{{Kind: "groups", ID: "g", Group: model.Group{ID: "g"}}, {Kind: "members", ID: "c", GroupID: "g", Member: model.GroupMember{GroupID: "g", ContactID: "c", NickName: "old"}}}
		for i := range 120 {
			id := fmt.Sprintf("c%03d", i)
			items = append(items, db.SyncChange{Kind: "contacts", ID: id, Contact: model.Contact{ID: id, Name: "old"}})
		}
		commit := db.SyncCommit{Full: true, Seq: 1, Scopes: []string{"contacts", "groups", "members"}, Count: int64(len(items))}
		if err := s.ApplySyncStream(ctx, resource.ID, commit, encode(items)); err != nil {
			t.Fatal(err)
		}
		check := func(seq int64, name string) {
			t.Helper()
			state, err := s.SyncState(ctx, resource.ID)
			if err != nil || state.LastAppliedSeq != seq {
				t.Fatal(state, err)
			}
			v, err := s.Contact(ctx, string(resource.ID), "c000")
			if err != nil || v.Name != name {
				t.Fatal(v, err)
			}
		}
		check(1, "old")
		if err := s.ResetSync(ctx, resource.ID); err != nil {
			t.Fatal(err)
		}
		state, err := s.SyncState(ctx, resource.ID)
		if err != nil || state.LastAppliedSeq != 0 || len(state.Scopes) != 3 || state.SyncedAt.IsZero() {
			t.Fatal("reset lost coverage or retained sequence", state, err)
		}
		if err := s.ApplySyncStream(ctx, resource.ID, commit, encode(items)); err != nil {
			t.Fatal(err)
		}
		broken := commit
		broken.Seq = 2
		broken.Count++
		items[2].Contact.Name = "changed"
		if err := s.ApplySyncStream(ctx, resource.ID, broken, encode(items)); err == nil {
			t.Fatal("count mismatch committed")
		}
		check(1, "old")
		duplicate := append(append([]db.SyncChange{}, items...), items[2])
		broken.Count = int64(len(duplicate))
		if err := s.ApplySyncStream(ctx, resource.ID, broken, encode(duplicate)); err == nil {
			t.Fatal("duplicate key committed")
		}
		check(1, "old")
		delta := db.SyncCommit{PreviousSeq: 1, Seq: 2, Scopes: commit.Scopes, Count: 2}
		changes := []db.SyncChange{{Kind: "contacts", ID: "c000", Contact: model.Contact{ID: "c000"}}, {Kind: "groups", ID: "g", Deleted: true}}
		if err := s.ApplySyncStream(ctx, resource.ID, delta, encode(changes)); err != nil {
			t.Fatal(err)
		}
		check(2, "")
		members, _, err := s.Members(ctx, string(resource.ID), "g", "", model.Page{})
		if err != nil || len(members) != 0 {
			t.Fatal("group removal left members", members, err)
		}
		if err := s.ApplySyncStream(ctx, resource.ID, delta, encode(changes)); err == nil {
			t.Fatal("stale delta committed")
		}
		check(2, "")

	})
}

// TestSyncPreparationDoesNotHoldDatabaseConnection uses one connection so a second write cannot bypass a held transaction.
func TestSyncPreparationDoesNotHoldDatabaseConnection(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, h *database.Handle) {
		pool, err := h.Write().DB()
		if err != nil {
			t.Fatal(err)
		}
		pool.SetMaxOpenConns(1)
		resource, err := s.EnsureChannel(t.Context(), "mock", "preparation")
		if err != nil {
			t.Fatal(err)
		}
		payload, err := sqltype.ParseJSON([]byte(`{"n":9007199254740993,"empty":[],"value":null,"huge":1e1000}`))
		if err != nil {
			t.Fatal(err)
		}
		wanted := model.Contact{ID: "prepared", ChannelID: resource.ID, Phones: sqltype.StringList{}, Emails: sqltype.StringList{}, Labels: sqltype.StringList{"001", "中文"}, Payload: payload}
		sent := false
		err = s.ApplySyncStream(t.Context(), resource.ID, db.SyncCommit{Full: true, Seq: 1, Scopes: []string{"contacts"}, Count: 1}, func() (db.SyncChange, error) {
			if sent {
				return db.SyncChange{}, io.EOF
			}
			sent = true
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			_, err := s.EnsureChannel(ctx, "mock", "independent")
			return db.SyncChange{Kind: "contacts", ID: wanted.ID, Contact: wanted}, err
		})
		if err != nil {
			t.Fatal("preparation occupied the database connection", err)
		}
		got, err := s.Contact(t.Context(), string(resource.ID), wanted.ID)
		if err != nil {
			t.Fatal(err)
		}
		left, err := wanted.Payload.Decode[map[string]any]()
		if err != nil {
			t.Fatal(err)
		}
		right, err := got.Payload.Decode[map[string]any]()
		if err != nil || !reflect.DeepEqual(left, right) {
			t.Fatal("staging changed SQL JSON", left, right, err)
		}
		got.Payload, wanted.Payload = sqltype.JSON{}, sqltype.JSON{}
		if !reflect.DeepEqual(got, wanted) {
			t.Fatalf("staging changed zero values or string lists: got=%#v want=%#v", got, wanted)
		}

		index := 0
		err = s.ApplySyncStream(t.Context(), resource.ID, db.SyncCommit{Full: true, Seq: 2, Scopes: []string{"contacts"}, Count: 102}, func() (db.SyncChange, error) {
			index++
			if index == 102 {
				return db.SyncChange{}, errors.ErrUpstream
			}
			key := fmt.Sprint(index)
			return db.SyncChange{Kind: "contacts", ID: key, Contact: model.Contact{ID: key, ChannelID: resource.ID}}, nil
		})
		if !errors.Is(err, errors.ErrUpstream) {
			t.Fatalf("incomplete source error = %v", err)
		}
		rows, total, err := s.Contacts(t.Context(), string(resource.ID), model.ContactFilter{})
		if err != nil || total != 1 || len(rows) != 1 || rows[0].ID != wanted.ID {
			t.Fatalf("preparation failure changed contacts: %+v total=%d err=%v", rows, total, err)
		}
		state, err := s.SyncState(t.Context(), resource.ID)
		if err != nil || state.LastAppliedSeq != 1 {
			t.Fatal("preparation failure changed baseline", state, err)
		}
	})
}

func TestSyncStreamPreservesUnsupportedMembers(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, _ *database.Handle) {
		ctx := t.Context()
		v, err := s.SaveInfo(ctx, model.Channel{ChannelType: "mock", AccountID: "partial"})
		if err != nil {
			t.Fatal(err)
		}
		if err := applyChanges(t, s, v.ID, true,
			db.SyncChange{Kind: "groups", ID: "g", Group: model.Group{ID: "g"}},
			db.SyncChange{Kind: "members", GroupID: "g", ID: "c", Member: model.GroupMember{GroupID: "g", ContactID: "c", NickName: "keep"}},
		); err != nil {
			t.Fatal(err)
		}
		emitted := false
		next := func() (db.SyncChange, error) {
			if emitted {
				return db.SyncChange{}, io.EOF
			}
			emitted = true
			return db.SyncChange{Kind: "groups", ID: "g", Group: model.Group{ID: "g", ChannelID: v.ID, Name: "new"}}, nil
		}
		if err := s.ApplySyncStream(ctx, v.ID, db.SyncCommit{Full: true, Seq: 1, Scopes: []string{"groups"}, Count: 1}, next); err != nil {
			t.Fatal(err)
		}

		rows, _, err := s.Members(ctx, string(v.ID), "g", "", model.Page{})
		if err != nil || len(rows) != 1 || rows[0].NickName != "keep" {
			t.Fatal(rows, err)
		}
	})
}

// applyChanges uses the production unified commit entry point, automatically assigning only this test's next Seq.
func applyChanges(t *testing.T, s *db.Store, id base.ChannelID, full bool, changes ...db.SyncChange) error {
	t.Helper()
	state, err := s.SyncState(t.Context(), id)
	if err != nil {
		return err
	}
	commit := db.SyncCommit{Seq: state.LastAppliedSeq + 1, PreviousSeq: state.LastAppliedSeq, Scopes: []string{"contacts", "groups", "members"}, Count: int64(len(changes))}
	if full || state.LastAppliedSeq == 0 {
		commit.Full = true
		commit.PreviousSeq = 0
	}
	i := 0
	return s.ApplySyncStream(t.Context(), id, commit, func() (db.SyncChange, error) {
		if i == len(changes) {
			return db.SyncChange{}, io.EOF
		}
		v := changes[i]
		v.Contact.ChannelID, v.Group.ChannelID, v.Member.ChannelID = id, id, id
		i++
		return v, nil
	})
}

func TestSyncStreamRejectsWrongChannelScope(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, _ *database.Handle) {
		resource, err := s.SaveInfo(t.Context(), model.Channel{ChannelType: "mock", AccountID: "scope"})
		if err != nil {
			t.Fatal(err)
		}
		if err := applyChanges(t, s, resource.ID, true, db.SyncChange{Kind: "contacts", ID: "keep", Contact: model.Contact{ID: "keep", Name: "original"}}); err != nil {
			t.Fatal(err)
		}
		state, err := s.SyncState(t.Context(), resource.ID)
		if err != nil {
			t.Fatal(err)
		}
		sent := 0
		err = s.ApplySyncStream(t.Context(), resource.ID, db.SyncCommit{Full: true, Seq: state.LastAppliedSeq + 1, Scopes: []string{"contacts"}, Count: 102}, func() (db.SyncChange, error) {
			if sent == 102 {
				return db.SyncChange{}, io.EOF
			}
			id := fmt.Sprintf("new%03d", sent)
			sent++
			scope := resource.ID
			if sent == 102 {
				scope = base.NewChannelID()
			}
			return db.SyncChange{Kind: "contacts", ID: id, Contact: model.Contact{ID: id, ChannelID: scope}}, nil
		})
		if err == nil {
			t.Fatal("foreign scope silently overwritten")
		}
		rows, _, err := s.Contacts(t.Context(), string(resource.ID), model.ContactFilter{})
		if err != nil || len(rows) != 1 || rows[0].Name != "original" {
			t.Fatal("failed stream changed sync", rows, err)
		}
		current, err := s.SyncState(t.Context(), resource.ID)
		if err != nil || current.LastAppliedSeq != state.LastAppliedSeq {
			t.Fatal("failed stream advanced baseline", current, err)
		}
	})
}

func TestFullSnapshotRestoresSourceSequence(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, _ *database.Handle) {
		c, err := s.EnsureChannel(t.Context(), "mock", "seq-regression")
		if err != nil {
			t.Fatal(err)
		}
		full := func(seq int64, name string) error {
			read := false
			return s.ApplySyncStream(t.Context(), c.ID, db.SyncCommit{Full: true, Seq: seq, Scopes: []string{"contacts"}, Count: 1}, func() (db.SyncChange, error) {
				if read {
					return db.SyncChange{}, io.EOF
				}
				read = true
				return db.SyncChange{Kind: "contacts", ID: "a", Contact: model.Contact{ID: "a", ChannelID: c.ID, Name: name}}, nil
			})
		}
		if err := full(20, "current"); err != nil {
			t.Fatal(err)
		}
		if err := full(10, "restored"); err != nil {
			t.Fatal("authoritative snapshot could not reset sequence", err)
		}
		state, err := s.SyncState(t.Context(), c.ID)
		if err != nil || state.LastAppliedSeq != 10 {
			t.Fatal(state, err)
		}
		row, err := s.Contact(t.Context(), string(c.ID), "a")
		if err != nil || row.Name != "restored" {
			t.Fatal(row, err)
		}
		if err := full(10, "restored"); err != nil {
			t.Fatal("same sequence reconciliation", err)
		}
		if err := s.ResetSync(t.Context(), c.ID); err != nil {
			t.Fatal(err)
		}
		if err := full(1, "restarted"); err != nil {
			t.Fatal("source restart baseline", err)
		}
	})
}
