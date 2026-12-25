package db_test

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"gorm.io/gorm"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestSyncAndIdentity(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, _ *database.Handle) {
		ctx := t.Context()
		identity := model.Channel{ChannelType: "mock", AccountID: "account-A"}
		const n = 12
		ids := make(chan string, n)
		var wg sync.WaitGroup
		for range n {
			wg.Go(func() {
				c, err := s.EnsureChannel(ctx, identity.ChannelType, identity.AccountID)
				if err != nil {
					t.Error(err)
					return
				}
				ids <- string(c.ID)
			})
		}
		wg.Wait()
		close(ids)
		var channelID string
		for key := range ids {
			if channelID != "" && key != channelID {
				t.Fatal("concurrent creation split identity")
			}
			channelID = key
		}
		if channelID == "" {
			t.Fatal("no channel created")
		}
		other, err := s.EnsureChannel(ctx, "mock", "account-B")
		if err != nil {
			t.Fatal(err)
		}
		if string(other.ID) == channelID {
			t.Fatal("account switch reused identity")
		}
		contact := model.Contact{ID: "0001", Name: "Alice", Remark: "remark", Phones: []string{"00123", "456"}, Emails: []string{"a@example.test"}, Company: "Example", IsContact: true, Payload: mustJSON(t, `{"number":9007199254740993}`)}
		put := func(v model.Contact) {
			t.Helper()
			if err := applyChanges(t, s, base.ChannelID(channelID), false, db.SyncChange{Kind: "contacts", ID: v.ID, Contact: v}); err != nil {
				t.Fatal(err)
			}
		}
		put(contact)
		got, err := s.Contact(ctx, channelID, "0001")
		if err != nil || got.Name != "Alice" || string(got.Payload.Bytes()) != `{"number":9007199254740993}` {
			t.Fatal(got, err)
		}
		put(model.Contact{ID: "0001"})
		got, err = s.Contact(ctx, channelID, "0001")
		if err != nil || got.Name != "" || got.Remark != "" || got.IsContact || len(got.Phones) != 0 || len(got.Emails) != 0 || !got.Payload.IsSQLNull() {
			t.Fatal("zero values not replaced", got, err)
		}
		for _, payload := range []string{`{"nested":{"replace":true}}`, `{}`} {
			contact.Payload = mustJSON(t, payload)
			put(contact)
			got, err = s.Contact(ctx, channelID, "0001")
			if err != nil || string(got.Payload.Bytes()) != payload || got.Name != "Alice" {
				t.Fatal(got, err)
			}
		}
		found, _, err := s.Contacts(ctx, channelID, model.ContactFilter{Phone: "00123", Company: "Example"})
		if err != nil || len(found) != 1 {
			t.Fatal("exact phone lookup", found, err)
		}
		found, _, err = s.Contacts(ctx, channelID, model.ContactFilter{Phone: "123"})
		if err != nil || len(found) != 0 {
			t.Fatal("substring matched", found, err)
		}
		if _, err := s.Contact(ctx, string(other.ID), "0001"); !errors.Is(err, errors.ErrNotFound) {
			t.Fatal("cross-account lookup", err)
		}
		if err := applyChanges(t, s, base.ChannelID(channelID), true); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Contact(ctx, channelID, "0001"); !errors.Is(err, errors.ErrNotFound) {
			t.Fatal("empty snapshot retained absent contact", err)
		}
		if err := s.Migrate(ctx); err != nil {
			t.Fatal("repeat migration", err)
		}
	})
}

func TestChannelInfoOwnershipAndMemberReplacement(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, h *database.Handle) {
		ctx := t.Context()
		ch, err := s.SaveInfo(ctx, model.Channel{ChannelType: "mock", AccountID: "ownership", SelfID: "old-self", DisplayName: "old", AvatarURL: "old-avatar"})
		if err != nil {
			t.Fatal(err)
		}
		if err := h.Write().Model(&model.Channel{}).Where("id = ?", ch.ID).Update("comment", "server note").Error; err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"new", ""} {
			got, err := s.SaveInfo(ctx, model.Channel{ChannelType: "mock", AccountID: "ownership", SelfID: name, DisplayName: name, AvatarURL: name, Comment: "source must not win"})
			if err != nil || got.ID != ch.ID || got.SelfID != name || got.DisplayName != name || got.Name != "ownership" || got.AvatarURL != name || got.Comment != "server note" {
				t.Fatalf("source overwrote server metadata or failed to clear source values: %+v %v", got, err)
			}
		}
		if err := applyChanges(t, s, ch.ID, false, db.SyncChange{Kind: "groups", ID: "g", Group: model.Group{ID: "g"}}, db.SyncChange{Kind: "members", GroupID: "g", ID: "c", Member: model.GroupMember{GroupID: "g", ContactID: "c", NickName: "old nickname"}}); err != nil {
			t.Fatal(err)
		}
		members, _, err := s.Members(ctx, string(ch.ID), "g", "", model.Page{})
		if err != nil || len(members) != 1 || members[0].NickName != "old nickname" {
			t.Fatal("member nickname not saved", err)
		}
		if err := applyChanges(t, s, ch.ID, false, db.SyncChange{Kind: "members", GroupID: "g", ID: "c", Member: model.GroupMember{GroupID: "g", ContactID: "c"}}); err != nil {
			t.Fatal(err)
		}
		members, _, err = s.Members(ctx, string(ch.ID), "g", "", model.Page{})
		if err != nil || len(members) != 1 || members[0].NickName != "" {
			t.Fatal("full member record failed to clear nickname", err)
		}
	})
}

func TestExplicitJSONColumnTypes(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, h *database.Handle) {
		columns, err := h.Read().Migrator().ColumnTypes(&model.Contact{})
		if err != nil {
			t.Fatal(err)
		}
		want := "text"
		if h.Backend() == database.PostgreSQL {
			want = "jsonb"
		}
		for _, column := range columns {
			switch column.Name() {
			case "phones", "emails", "labels", "payload":
				if !strings.EqualFold(column.DatabaseTypeName(), want) {
					t.Fatalf("%s: got %s, want %s", column.Name(), column.DatabaseTypeName(), want)
				}
			}
		}
		ch, err := s.EnsureChannel(t.Context(), "mock", "typed-lists")
		if err != nil {
			t.Fatal(err)
		}
		c := model.Contact{ChannelID: ch.ID, ID: "native", Phones: sqltype.StringList{"00123"}}
		c.Phones = append(c.Phones, "456")
		if err := h.Write().Create(&c).Error; err != nil {
			t.Fatal(err)
		}
		got, err := s.Contact(t.Context(), string(ch.ID), "native")
		if err != nil || !slices.Equal(got.Phones, c.Phones) {
			t.Fatalf("typed list: %+v %v", got, err)
		}
		c.Phones = sqltype.StringList{}
		if err := h.Write().Model(&model.Contact{}).Where("channel_id = ? AND id = ?", string(ch.ID), c.ID).Update("phones", c.Phones).Error; err != nil {
			t.Fatal(err)
		}
		got, err = s.Contact(t.Context(), string(ch.ID), "native")
		if err != nil || len(got.Phones) != 0 {
			t.Fatalf("empty list: %+v %v", got, err)
		}
		columns, err = h.Read().Migrator().ColumnTypes(&model.Channel{})
		if err != nil {
			t.Fatal(err)
		}
		for _, column := range columns {
			if column.Name() == "created_at" {
				kind := strings.ToLower(column.DatabaseTypeName())
				if h.Backend() == database.SQLite && kind != "datetime" || h.Backend() == database.PostgreSQL && kind != "timestamptz" {
					t.Fatalf("timestamp mapping: %s", kind)
				}
			}
		}
	})
}

func mustJSON(t *testing.T, raw string) sqltype.JSON {
	t.Helper()
	v, err := sqltype.ParseJSON([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// TestSyncBatchRollback checks committed state on a new connection that does not share the injected GORM callback.
func TestSyncBatchRollback(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}

	t.Parallel()
	databasetest.RunConfig(t, func(t *testing.T, cfg database.Config) {
		h, err := database.Open(t.Context(), cfg, zerolog.Nop())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := h.Close(); err != nil {
				t.Error(err)
			}
		})
		s := db.New(h)
		if err := s.Migrate(t.Context()); err != nil {
			t.Fatal(err)
		}
		ch, err := s.EnsureChannel(t.Context(), "mock", "bulk")
		if err != nil {
			t.Fatal(err)
		}
		original := model.Contact{ID: "kept", Name: "before"}
		if err := applyChanges(t, s, ch.ID, true, db.SyncChange{Kind: "contacts", ID: original.ID, Contact: original}); err != nil {
			t.Fatal(err)
		}
		rows := make([]db.SyncChange, 605)
		for i := range rows {
			id := fmt.Sprintf("native-%03d", i)
			rows[i] = db.SyncChange{Kind: "contacts", ID: id, Contact: model.Contact{ID: id, Name: "bulk"}}
		}
		calls := 0
		fail := true
		if err := h.Write().Callback().Create().Before("gorm:create").Register("test:bulk", func(tx *gorm.DB) {
			if tx.Statement.Table == "contacts" {
				calls++
				if fail && calls == 2 {
					_ = tx.AddError(errors.ErrInternal)
				}
			}
		}); err != nil {
			t.Fatal(err)
		}
		if err := applyChanges(t, s, ch.ID, true, rows...); err == nil {
			t.Fatal("accepted second-batch failure")
		}
		reader, err := database.Open(t.Context(), cfg, zerolog.Nop())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := reader.Close(); err != nil {
				t.Error(err)
			}
		})
		observed := db.New(reader)
		got, _, err := observed.Contacts(t.Context(), string(ch.ID), model.ContactFilter{Limit: 500})
		if err != nil || len(got) != 1 || got[0].ID != "kept" {
			t.Fatal("failure committed partial writes or pruned snapshot", err)
		}
		if state, err := observed.SyncState(t.Context(), ch.ID); err != nil || state.LastAppliedSeq != 1 {
			t.Fatal("failure advanced baseline")
		}
		fail = false
		if err := applyChanges(t, s, ch.ID, true, rows...); err != nil {
			t.Fatal(err)
		}
		got, total, err := observed.Contacts(t.Context(), string(ch.ID), model.ContactFilter{Limit: 500})
		if err != nil || len(got) != 500 || total != 605 {
			t.Fatal("batch lost records", err)
		}
		tail, tailTotal, err := observed.Contacts(t.Context(), string(ch.ID), model.ContactFilter{After: model.DirectoryPosition("", "native-499"), Limit: 500})
		if err != nil || tailTotal != 605 || len(tail) != 105 {
			t.Fatalf("tail batch = %d total=%d err=%v", len(tail), tailTotal, err)
		}
		for i, row := range append(got, tail...) {
			if row.ID != fmt.Sprintf("native-%03d", i) || row.Name != "bulk" || row.ChannelID != ch.ID {
				t.Fatalf("recovered record %d = %+v", i, row)
			}
		}
		if err := applyChanges(t, s, ch.ID, true, rows[0]); err != nil {
			t.Fatal(err)
		}
		got, _, err = s.Contacts(t.Context(), string(ch.ID), model.ContactFilter{Limit: 500})
		if err != nil || len(got) != 1 || got[0].ID != rows[0].ID {
			t.Fatal("pruning skipped rows after a deletion batch", got, err)
		}

	})
}

func TestSyncTotalsIgnoreCursor(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, h *database.Handle) {
		channel, err := s.EnsureChannel(t.Context(), "mock", "totals")
		if err != nil {
			t.Fatal(err)
		}
		contacts := []model.Contact{{ID: "a", ChannelID: channel.ID, Company: "same"}, {ID: "b", ChannelID: channel.ID, Company: "same"}, {ID: "c", ChannelID: channel.ID, Company: "different"}}
		groups := []model.Group{{ID: "g1", ChannelID: channel.ID}, {ID: "g2", ChannelID: channel.ID}}
		members := []model.GroupMember{{ChannelID: channel.ID, GroupID: "g1", ContactID: "a"}, {ChannelID: channel.ID, GroupID: "g1", ContactID: "b"}}
		for _, values := range []any{&contacts, &groups, &members} {
			if err := h.Write().Create(values).Error; err != nil {
				t.Fatal(err)
			}
		}
		id := string(channel.ID)
		for _, after := range []string{"", "a", "b", "z"} {
			rows, total, err := s.Contacts(t.Context(), id, model.ContactFilter{After: func() string {
				if after == "" {
					return ""
				}
				return model.DirectoryPosition("", after)
			}(), Limit: 1, Company: "same"})
			if err != nil || total != 2 || len(rows) > 1 {
				t.Fatal(rows, total, err)
			}
			want := map[string]string{"": "a", "a": "b", "b": "", "z": ""}[after]
			if want == "" {
				if len(rows) != 0 {
					t.Fatalf("after %q: unexpected contacts %+v", after, rows)
				}
			} else if len(rows) != 1 || rows[0].ID != want {
				t.Fatalf("after %q: contacts %+v, want %q", after, rows, want)
			}
		}
		rows, total, err := s.Contacts(t.Context(), id, model.ContactFilter{Company: "missing"})
		if err != nil || total != 0 || len(rows) != 0 {
			t.Fatal(rows, total, err)
		}
		g, total, err := s.Groups(t.Context(), id, model.GroupFilter{After: model.DirectoryPosition("", "g1"), Limit: 1})
		if err != nil || total != 2 || len(g) != 1 || g[0].ID != "g2" {
			t.Fatal(g, total, err)
		}
		m, total, err := s.Members(t.Context(), id, "g1", "", model.Page{After: model.DirectoryPosition("", "a"), Limit: 1})
		if err != nil || total != 2 || len(m) != 1 || m[0].ContactID != "b" {
			t.Fatal(m, total, err)
		}
		m, total, err = s.Members(t.Context(), id, "g1", "b", model.Page{After: model.DirectoryPosition("", "b"), Limit: 1})
		if err != nil || total != 1 || len(m) != 0 {
			t.Fatal(m, total, err)
		}
	})
}

func TestSessionIndexingStatePersistence(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, h *database.Handle) {
		ctx := t.Context()
		if err := db.InitBackup(ctx, h); err != nil {
			t.Fatal(err)
		}
		channel, err := s.EnsureChannel(ctx, "synthetic", "indexing")
		if err != nil {
			t.Fatal(err)
		}
		for _, state := range []string{"indexing", "indexed", ""} {
			row := model.Session{ChannelID: channel.ID, ID: "s", IndexingState: state}
			if err := db.SaveBackupSession(ctx, h, row, time.Now()); err != nil {
				t.Fatal(err)
			}
			got, err := db.ReadBackupSession(ctx, h, "s")
			if err != nil || got.Session.IndexingState != state {
				t.Fatalf("stored indexing state %q: %+v %v", state, got, err)
			}
		}
	})
}

func TestEnsureChannelAndSaveInfoInvalidAccountDetail(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, _ *database.Handle) {
		ctx := t.Context()
		const want = "channelType and accountID must be nonempty valid source keys"
		_, err := s.EnsureChannel(ctx, "", "acct")
		if !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("EnsureChannel expected ErrInvalidArgument, got %v", err)
		}
		if got := errors.Describe(err).Detail; got != want {
			t.Fatalf("EnsureChannel Detail = %q, want %q", got, want)
		}
		_, err = s.SaveInfo(ctx, model.Channel{ChannelType: "", AccountID: "acct"})
		if !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("SaveInfo expected ErrInvalidArgument, got %v", err)
		}
		if got := errors.Describe(err).Detail; got != want {
			t.Fatalf("SaveInfo Detail = %q, want %q", got, want)
		}
	})
}
