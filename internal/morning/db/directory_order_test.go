package db_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
)

func TestDirectorySortPositions(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, h *database.Handle) {
		id := base.NewChannelID()
		rows := []model.Contact{{ChannelID: id, ID: "z", SortName: "a"}, {ChannelID: id, ID: "b", SortName: "same"}, {ChannelID: id, ID: "a", SortName: "same"}, {ChannelID: id, ID: "c", SortName: "🙂"}}
		for _, row := range rows {
			if err := h.Write().Create(&row).Error; err != nil {
				t.Fatal(err)
			}
		}
		first, _, err := s.Contacts(t.Context(), string(id), model.ContactFilter{Limit: 2})
		if err != nil || len(first) != 2 || first[0].ID != "z" || first[1].ID != "a" {
			t.Fatal(first, err)
		}
		anchor := model.DirectoryPosition(first[1].SortName, first[1].ID)
		if err := h.Write().Model(&model.Contact{}).Where("channel_id = ? AND id = ?", id, "a").Update("sort_name", "zzz").Error; err != nil {
			t.Fatal(err)
		}
		next, _, err := s.Contacts(t.Context(), string(id), model.ContactFilter{After: anchor, Limit: 1})
		if err != nil || len(next) != 1 || next[0].ID != "b" {
			t.Fatal("anchor rename changed stored position", next, err)
		}
		end, _, err := s.Contacts(t.Context(), string(id), model.ContactFilter{Before: database.KeyPageEnd, Limit: 2})
		if err != nil || len(end) != 2 || end[0].ID != "a" || end[1].ID != "c" {
			t.Fatal(end, err)
		}
	})
}

func TestSessionNewestAndTies(t *testing.T) {
	t.Parallel()
	runBackupStore(t, func(t *testing.T, s *db.Store, h *database.Handle) {
		id := base.NewChannelID()
		at := time.Date(2026, 1, 2, 0, 0, 0, 123456000, time.UTC)
		rows := []model.Session{{ChannelID: id, ID: "unknown"}, {ChannelID: id, ID: "z", LastMessageTime: at.Add(time.Second)}, {ChannelID: id, ID: "b", LastMessageTime: at}, {ChannelID: id, ID: "a", LastMessageTime: at}}
		for _, row := range rows {
			if err := s.CreateSession(t.Context(), row); err != nil {
				t.Fatal(err)
			}
		}
		var got []string
		after := ""
		for range 4 {
			p, err := s.Sessions(t.Context(), id, after, "", 1)
			if err != nil || len(p.Items) != 1 {
				t.Fatal(p, err)
			}
			got = append(got, p.Items[0].ID)
			after = p.Pagination.AfterCursor
		}
		if !slices.Equal(got, []string{"z", "a", "b", "unknown"}) || after != "" {
			t.Fatal(got, after)
		}
		p, err := s.Sessions(t.Context(), id, "", "END", 2)
		if err != nil || len(p.Items) != 2 || p.Items[0].ID != "b" || p.Items[1].ID != "unknown" {
			t.Fatal(p, err)
		}
		back, err := s.Sessions(t.Context(), id, "", p.Pagination.BeforeCursor, 2)
		if err != nil || len(back.Items) != 2 || back.Items[0].ID != "z" || back.Items[1].ID != "a" {
			t.Fatal(back, err)
		}
	})
}

func TestSessionCursorLongIdentity(t *testing.T) {
	t.Parallel()
	runBackupStore(t, func(t *testing.T, s *db.Store, h *database.Handle) {
		id := base.NewChannelID()
		rows := []model.Session{{ChannelID: id, ID: strings.Repeat("a", 512)}, {ChannelID: id, ID: "z"}}
		for _, row := range rows {
			if err := s.CreateSession(t.Context(), row); err != nil {
				t.Fatal(err)
			}
		}
		first, err := s.Sessions(t.Context(), id, "", "", 1)
		if err != nil || len(first.Items) != 1 || first.Pagination.AfterCursor == "" {
			t.Fatal(first, err)
		}
		next, err := s.Sessions(t.Context(), id, first.Pagination.AfterCursor, "", 1)
		if err != nil || len(next.Items) != 1 || next.Items[0].ID != "z" {
			t.Fatal("server rejected its emitted session position", next, err)
		}
	})
}

// TestDirectoryLongNamesAndPaging includes source names too large to fit in a PostgreSQL btree index entry.
func TestDirectoryLongNamesAndPaging(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, h *database.Handle) {
		channelID := base.NewChannelID()
		rows := make([]model.Contact, 12)
		for i := range rows {
			rows[i] = model.Contact{ChannelID: channelID, ID: fmt.Sprintf("id-%04d", i+1500), SortName: fmt.Sprintf("name-%04d", i+1500)}
		}
		rows[11].SortName = strings.Repeat("长名称🙂", 2048)
		if err := h.Write().CreateInBatches(rows, 100).Error; err != nil {
			t.Fatal(err)
		}
		if err := s.Migrate(t.Context()); err != nil {
			t.Fatal("repeat initialization", err)
		}
		for _, index := range []struct{ table, name string }{{"contacts", "idx_contacts_order"}, {"groups", "idx_groups_order"}, {"group_members", "idx_group_members_order"}, {"chat_sessions", "idx_chat_sessions_order"}, {"chat_messages", "idx_chat_message_timeline"}, {"chat_messages", "idx_chat_message_running"}} {
			if !h.Read().Migrator().HasIndex(index.table, index.name) {
				t.Fatal("missing", index.name)
			}
		}
		page, _, err := s.Contacts(t.Context(), string(channelID), model.ContactFilter{After: model.DirectoryPosition("name-1500", "id-1500"), Limit: 10})
		if err != nil || len(page) != 10 || page[0].ID != "id-1501" || page[9].ID != "id-1510" {
			t.Fatal(page, err)
		}
		long, err := s.Contact(t.Context(), string(channelID), "id-1511")
		if err != nil || long.SortName != rows[11].SortName {
			t.Fatalf("long source name did not survive migration: %+v, %v", long, err)
		}
	})
}
