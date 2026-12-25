package db_test

import (
	"slices"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestChatPagination(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, _ *database.Handle) {
		at := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
		for _, id := range []string{"a", "b", "c"} {
			if err := s.CreateChatSession(t.Context(), model.ChatSession{ID: id, LastMessageTime: at}); err != nil {
				t.Fatal(err)
			}
		}
		first, err := s.ChatSessions(t.Context(), "", "", "", 2)
		if err != nil || len(first.Items) != 2 || first.Items[0].ID != "a" || first.Items[1].ID != "b" || !first.Pagination.HasMoreAfter {
			t.Fatalf("session first page: %+v %v", first, err)
		}
		last, err := s.ChatSessions(t.Context(), first.Pagination.AfterCursor, "", "", 2)
		if err != nil || len(last.Items) != 1 || last.Items[0].ID != "c" || !last.Pagination.HasMoreBefore {
			t.Fatalf("session last page: %+v %v", last, err)
		}
		back, err := s.ChatSessions(t.Context(), "", last.Pagination.BeforeCursor, "", 2)
		if err != nil || len(back.Items) != 2 || back.Items[0].ID != "a" || back.Items[1].ID != "b" {
			t.Fatalf("session backward page: %+v %v", back, err)
		}
		for i, id := range []string{"m0", "m1", "m2", "m3"} {
			if err := s.AppendChatMessage(t.Context(), model.ChatMessage{ID: id, SessionID: "a", Type: "text", Content: id, Time: at.Add(time.Duration(i) * time.Second)}); err != nil {
				t.Fatal(err)
			}
		}
		read := func(q model.MessageQuery, want []string) model.ChatMessagePage {
			t.Helper()
			q.SessionID = "a"
			q.Limit = 2
			page, err := s.ChatMessages(t.Context(), q)
			if err != nil {
				t.Fatal(err)
			}
			ids := []string{}
			for _, m := range page.Items {
				ids = append(ids, m.ID)
			}
			if !slices.Equal(ids, want) {
				t.Fatalf("chat page %+v: %v want %v", q, ids, want)
			}
			return page
		}
		latest := read(model.MessageQuery{}, []string{"m2", "m3"})
		older := read(model.MessageQuery{Before: latest.Pagination.BeforeCursor}, []string{"m0", "m1"})
		read(model.MessageQuery{After: older.Pagination.AfterCursor}, []string{"m2", "m3"})
		if _, err := s.ChatMessages(t.Context(), model.MessageQuery{SessionID: "b", Before: latest.Pagination.BeforeCursor}); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("cursor crossed chat sessions: %v", err)
		}
		if _, err := s.ChatMessage(t.Context(), "b", "m0"); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("message crossed chat sessions: %v", err)
		}
	})
}

func TestChatSessionKeywordUpdateAndDelete(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, _ *database.Handle) {
		at := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
		for _, row := range []model.ChatSession{
			{ID: "s1", Name: "Weekly Sync", Content: "alpha notes", LastMessageTime: at},
			{ID: "s2", Name: "100% Budget", Content: "quarterly review", LastMessageTime: at.Add(time.Minute)},
			{ID: "s3", Name: "", Content: "hello world", LastMessageTime: at.Add(2 * time.Minute)},
		} {
			if err := s.CreateChatSession(t.Context(), row); err != nil {
				t.Fatal(err)
			}
		}
		if err := s.AppendChatMessage(t.Context(), model.ChatMessage{ID: "m1", SessionID: "s1", Type: "text", Content: "alpha notes", Time: at}); err != nil {
			t.Fatal(err)
		}
		if err := s.SaveSubmessage(t.Context(), model.Submessage{SessionID: "s1", MessageID: "m1", Position: 0, ID: "b1", Type: model.SubmessageTypeText, Status: model.MessageStatusSucceeded, Content: "block"}); err != nil {
			t.Fatal(err)
		}

		matched, err := s.ChatSessions(t.Context(), "", "", "weekly", 10)
		if err != nil || len(matched.Items) != 1 || matched.Items[0].ID != "s1" {
			t.Fatalf("case-insensitive name search = %+v %v", matched, err)
		}
		literal, err := s.ChatSessions(t.Context(), "", "", "100%", 10)
		if err != nil || len(literal.Items) != 1 || literal.Items[0].ID != "s2" {
			t.Fatalf("literal percent search = %+v %v", literal, err)
		}
		contentMatch, err := s.ChatSessions(t.Context(), "", "", "WORLD", 10)
		if err != nil || len(contentMatch.Items) != 1 || contentMatch.Items[0].ID != "s3" {
			t.Fatalf("content search = %+v %v", contentMatch, err)
		}

		renamed := "Renamed Sync"
		if err := s.UpdateChatSession(t.Context(), "s1", model.ChatSessionUpdate{Name: &renamed}); err != nil {
			t.Fatal(err)
		}
		got, err := s.ChatSession(t.Context(), "s1")
		if err != nil || got.Name != renamed || !got.LastMessageTime.Equal(at) {
			t.Fatalf("rename changed timestamp or failed: %+v %v", got, err)
		}
		set, err := s.SetChatSessionNameIfEmpty(t.Context(), "s1", "Should Not Overwrite")
		if err != nil || set {
			t.Fatalf("SetChatSessionNameIfEmpty overwrote named session: set=%v err=%v", set, err)
		}
		set, err = s.SetChatSessionNameIfEmpty(t.Context(), "s3", "Auto Title")
		if err != nil || !set {
			t.Fatalf("SetChatSessionNameIfEmpty failed on unnamed session: set=%v err=%v", set, err)
		}
		got3, err := s.ChatSession(t.Context(), "s3")
		if err != nil || got3.Name != "Auto Title" {
			t.Fatalf("auto title = %+v %v", got3, err)
		}
		if err := s.SetChatSessionProvider(t.Context(), "s1", "p1"); err != nil {
			t.Fatalf("SetChatSessionProvider: %v", err)
		}
		got, err = s.ChatSession(t.Context(), "s1")
		if err != nil || got.ProviderID != "p1" || got.Name != renamed || !got.LastMessageTime.Equal(at) {
			t.Fatalf("provider pin changed unrelated fields or failed: %+v %v", got, err)
		}
		if err := s.SetChatSessionProvider(t.Context(), "missing", "p1"); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("SetChatSessionProvider missing = %v, want ErrNotFound", err)
		}
		for _, frozen := range []string{`{"instructions":"first"}`, `{"instructions":"second"}`} {
			if err := s.SaveChatSessionFrozenContext(t.Context(), "s1", frozen); err != nil {
				t.Fatalf("SaveChatSessionFrozenContext: %v", err)
			}
		}
		got, err = s.ChatSession(t.Context(), "s1")
		if err != nil || got.FrozenContext != `{"instructions":"second"}` || got.ProviderID != "p1" || got.Name != renamed {
			t.Fatalf("frozen context was not updated or changed other fields: %+v %v", got, err)
		}
		if err := s.SaveChatSessionFrozenContext(t.Context(), "missing", `{"instructions":"nope"}`); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("SaveChatSessionFrozenContext missing = %v, want ErrNotFound", err)
		}

		if err := s.DeleteChatSession(t.Context(), "s1"); err != nil {
			t.Fatal(err)
		}
		if _, err := s.ChatSession(t.Context(), "s1"); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("deleted session still exists: %v", err)
		}
		msgs, err := s.ChatMessages(t.Context(), model.MessageQuery{SessionID: "s1", Limit: 10})
		if err != nil || len(msgs.Items) != 0 {
			t.Fatalf("orphan chat_messages remained: %+v %v", msgs, err)
		}
		subs, err := s.Submessages(t.Context(), model.SubmessageQuery{SessionID: "s1", MessageID: "m1", Limit: 10})
		if err != nil || len(subs.Items) != 0 {
			t.Fatalf("orphan chat_submessages remained: %+v %v", subs, err)
		}
		if err := s.DeleteChatSession(t.Context(), "s1"); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("repeat delete returned %v, want ErrNotFound", err)
		}
		remaining, err := s.ChatSessions(t.Context(), "", "", "", 10)
		if err != nil || len(remaining.Items) != 2 {
			t.Fatalf("delete affected sibling sessions: %+v %v", remaining, err)
		}
	})
}
