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
	"github.com/vibeidle/morning/pkg/errors"
)

func TestMessageBidirectionalPagination(t *testing.T) {
	t.Parallel()
	runBackupStore(t, func(t *testing.T, s *db.Store, h *database.Handle) {
		ch := model.Channel{ID: base.NewChannelID()}
		at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
		for i := 1; i <= 8; i++ {
			row := model.Message{ChannelID: ch.ID, SessionID: "s", ID: fmt.Sprint(i), Time: at.Add(time.Duration((i-1)/2) * time.Second), Content: "match", SenderID: "a"}
			if err := s.SaveMessage(t.Context(), row); err != nil {
				t.Fatal(err)
			}
		}
		if err := s.SaveMessage(t.Context(), model.Message{ChannelID: ch.ID, SessionID: "s", ID: "unknown", Content: "match"}); err != nil {
			t.Fatal(err)
		}
		read := func(q model.MessageQuery, want []string, before, after bool) model.MessagePage {
			t.Helper()
			q.SessionID = "s"
			p, e := s.StoredMessages(t.Context(), ch.ID, q)
			if e != nil {
				t.Fatal(e)
			}
			ids := []string{}
			for _, v := range p.Items {
				ids = append(ids, v.ID)
			}
			if !slices.Equal(ids, want) || p.Pagination.HasMoreBefore != before || p.Pagination.HasMoreAfter != after {
				t.Fatalf("query %+v: ids=%v metadata=%+v", q, ids, p.Pagination)
			}
			if (p.Pagination.BeforeCursor != "") != before || (p.Pagination.AfterCursor != "") != after {
				t.Fatal("missing boundary")
			}
			return p
		}
		latest := read(model.MessageQuery{Limit: 3}, []string{"6", "7", "8"}, true, false)
		read(model.MessageQuery{Before: latest.Pagination.BeforeCursor, Limit: 3}, []string{"3", "4", "5"}, true, true)
		first := read(model.MessageQuery{Start: at.Format(time.RFC3339), Limit: 3}, []string{"1", "2", "3"}, false, true)
		read(model.MessageQuery{Start: at.Format(time.RFC3339), Before: "END", Limit: 3}, []string{"6", "7", "8"}, true, false)
		read(model.MessageQuery{End: at.Add(3 * time.Second).Format(time.RFC3339), Limit: 2}, []string{"5", "6"}, true, false)
		read(model.MessageQuery{Start: at.Add(time.Second).Format(time.RFC3339), End: at.Add(3 * time.Second).Format(time.RFC3339), After: first.Pagination.AfterCursor, Limit: 5}, []string{"4", "5", "6"}, true, false)
		if err := s.DeleteMessage(t.Context(), ch.ID, "s", "3"); err != nil {
			t.Fatal(err)
		}
		read(model.MessageQuery{Start: at.Format(time.RFC3339), After: first.Pagination.AfterCursor, Limit: 2}, []string{"4", "5"}, true, true)
		edge := read(model.MessageQuery{Limit: 1}, []string{"8"}, true, false)
		empty := read(model.MessageQuery{After: edge.Pagination.BeforeCursor}, nil, true, false)
		if empty.Pagination.BeforeCursor != edge.Pagination.BeforeCursor {
			t.Fatal("empty page lost position")
		}
		for _, q := range []model.MessageQuery{{After: "END"}, {After: "bad"}, {After: first.Pagination.AfterCursor, Before: "END"}, {Limit: 501}} {
			q.SessionID = "s"
			if _, e := s.StoredMessages(t.Context(), ch.ID, q); e == nil {
				t.Fatalf("accepted %+v", q)
			}
		}
	})
}

func TestKeyPageBothDirections(t *testing.T) {
	t.Parallel()
	runBackupStore(t, func(t *testing.T, s *db.Store, h *database.Handle) {
		for i := 1; i <= 8; i++ {
			if err := s.CreateSession(t.Context(), model.Session{ChannelID: "ch_page", ID: fmt.Sprint(i)}); err != nil {
				t.Fatal(err)
			}
		}
		read := func(after, before string, want []string) {
			t.Helper()
			q := h.Read().Where("channel_id = ?", "ch_page")
			rows, e := database.ReadKeyPage[model.Session](q, "id", after, before, 3)
			if e != nil {
				t.Fatal(e)
			}
			ids := []string{}
			for _, r := range rows {
				ids = append(ids, r.ID)
			}
			if !slices.Equal(ids, want) {
				t.Fatal(after, before, ids, want)
			}
		}
		read("", "", []string{"1", "2", "3"})
		read("3", "", []string{"4", "5", "6"})
		read("", "6", []string{"3", "4", "5"})
		read("", database.KeyPageEnd, []string{"6", "7", "8"})
		read("8", "", nil)
	})
}

func TestSessionPaginationDirections(t *testing.T) {
	t.Parallel()
	runBackupStore(t, func(t *testing.T, s *db.Store, h *database.Handle) {
		for _, id := range []string{"a", "b", "c"} {
			if err := s.CreateSession(t.Context(), model.Session{ChannelID: "ch_page", ID: id}); err != nil {
				t.Fatal(err)
			}
		}
		read := func(after, before string, limit int, want []string, moreBefore, moreAfter bool) model.SessionPage {
			t.Helper()
			page, err := s.Sessions(t.Context(), "ch_page", after, before, limit)
			if err != nil {
				t.Fatal(err)
			}
			var ids []string
			for _, row := range page.Items {
				ids = append(ids, row.ID)
			}
			p := page.Pagination
			if !slices.Equal(ids, want) || p.HasMoreBefore != moreBefore || p.HasMoreAfter != moreAfter || (p.BeforeCursor != "") != moreBefore || (p.AfterCursor != "") != moreAfter {
				t.Fatalf("ids=%v pagination=%+v", ids, p)
			}
			return page
		}
		first := read("", "", 1, []string{"a"}, false, true)
		middle := read(first.Pagination.AfterCursor, "", 1, []string{"b"}, true, true)
		last := read(middle.Pagination.AfterCursor, "", 1, []string{"c"}, true, false)
		read("", "", 100, []string{"a", "b", "c"}, false, false)
		read("", "END", 1, []string{"c"}, true, false)
		read(last.Pagination.BeforeCursor, "", 1, nil, true, false)
		read("", first.Pagination.AfterCursor, 1, nil, false, true)
		if err := h.Write().Where("channel_id = ? AND id = ?", "ch_page", "b").Delete(&model.Session{}).Error; err != nil {
			t.Fatal(err)
		}
		read(middle.Pagination.AfterCursor, "", 1, []string{"c"}, true, false)
		if err := h.Write().Where("channel_id = ?", "ch_page").Delete(&model.Session{}).Error; err != nil {
			t.Fatal(err)
		}
		read("", "END", 1, nil, false, false)
		read(last.Pagination.BeforeCursor, "", 1, nil, false, false)
	})
}

func TestMultiBatchTieBreakAndOversizedPagination(t *testing.T) {
	t.Parallel()
	t.Run("backup messages and sessions", func(t *testing.T) {
		runBackupStore(t, func(t *testing.T, s *db.Store, _ *database.Handle) {
			ctx := t.Context()
			ch := model.Channel{ID: base.NewChannelID()}
			at := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
			wantIDs := make([]string, 0, 25)
			for i := range 25 {
				id := fmt.Sprintf("id-%02d", i)
				wantIDs = append(wantIDs, id)
				if err := s.SaveMessage(ctx, model.Message{ChannelID: ch.ID, SessionID: "s", ID: id, Time: at, Content: "tie"}); err != nil {
					t.Fatal(err)
				}
				if err := s.CreateSession(ctx, model.Session{ChannelID: ch.ID, ID: id, LastMessageTime: at, Content: "tie"}); err != nil {
					t.Fatal(err)
				}
			}

			msgForward, err := s.StoredMessages(ctx, ch.ID, model.MessageQuery{SessionID: "s", Start: at.Format(time.RFC3339), Limit: 25})
			if err != nil {
				t.Fatal(err)
			}
			gotMsg := make([]string, 0, len(msgForward.Items))
			for _, m := range msgForward.Items {
				gotMsg = append(gotMsg, m.ID)
			}
			if !slices.Equal(gotMsg, wantIDs) || msgForward.Pagination.HasMoreBefore || msgForward.Pagination.HasMoreAfter {
				t.Fatalf("stored messages multi-batch = %v %+v", gotMsg, msgForward.Pagination)
			}
			msgBackward, err := s.StoredMessages(ctx, ch.ID, model.MessageQuery{SessionID: "s", Before: "END", Limit: 25})
			if err != nil {
				t.Fatal(err)
			}
			gotMsgBack := make([]string, 0, len(msgBackward.Items))
			for _, m := range msgBackward.Items {
				gotMsgBack = append(gotMsgBack, m.ID)
			}
			if !slices.Equal(gotMsgBack, wantIDs) || msgBackward.Pagination.HasMoreBefore || msgBackward.Pagination.HasMoreAfter {
				t.Fatalf("stored messages backward multi-batch = %v %+v", gotMsgBack, msgBackward.Pagination)
			}

			sessForward, err := s.Sessions(ctx, ch.ID, "", "", 25)
			if err != nil {
				t.Fatal(err)
			}
			gotSess := make([]string, 0, len(sessForward.Items))
			for _, item := range sessForward.Items {
				gotSess = append(gotSess, item.ID)
			}
			if !slices.Equal(gotSess, wantIDs) || sessForward.Pagination.HasMoreBefore || sessForward.Pagination.HasMoreAfter {
				t.Fatalf("sessions multi-batch = %v %+v", gotSess, sessForward.Pagination)
			}
			sessBackward, err := s.Sessions(ctx, ch.ID, "", "END", 25)
			if err != nil {
				t.Fatal(err)
			}
			gotSessBack := make([]string, 0, len(sessBackward.Items))
			for _, item := range sessBackward.Items {
				gotSessBack = append(gotSessBack, item.ID)
			}
			if !slices.Equal(gotSessBack, wantIDs) || sessBackward.Pagination.HasMoreBefore || sessBackward.Pagination.HasMoreAfter {
				t.Fatalf("sessions backward multi-batch = %v %+v", gotSessBack, sessBackward.Pagination)
			}
		})
	})

	t.Run("chat messages and sessions", func(t *testing.T) {
		dbtest.Run(t, func(t *testing.T, s *db.Store, _ *database.Handle) {
			ctx := t.Context()
			at := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
			wantIDs := make([]string, 0, 25)
			for i := range 25 {
				id := fmt.Sprintf("chat-%02d", i)
				wantIDs = append(wantIDs, id)
				if err := s.CreateChatSession(ctx, model.ChatSession{ID: id, LastMessageTime: at, Content: "tie"}); err != nil {
					t.Fatal(err)
				}
			}
			for _, id := range wantIDs {
				if err := s.AppendChatMessage(ctx, model.ChatMessage{SessionID: "chat-00", ID: id, Type: "text", Content: "tie", Time: at}); err != nil {
					t.Fatal(err)
				}
			}

			sessPage, err := s.ChatSessions(ctx, "", "", "", 25)
			if err != nil {
				t.Fatal(err)
			}
			gotSess := make([]string, 0, len(sessPage.Items))
			for _, item := range sessPage.Items {
				gotSess = append(gotSess, item.ID)
			}
			if !slices.Equal(gotSess, wantIDs) || sessPage.Pagination.HasMoreBefore || sessPage.Pagination.HasMoreAfter {
				t.Fatalf("chat sessions multi-batch = %v %+v", gotSess, sessPage.Pagination)
			}
			sessTail, err := s.ChatSessions(ctx, "", "END", "", 25)
			if err != nil {
				t.Fatal(err)
			}
			gotSessTail := make([]string, 0, len(sessTail.Items))
			for _, item := range sessTail.Items {
				gotSessTail = append(gotSessTail, item.ID)
			}
			if !slices.Equal(gotSessTail, wantIDs) || sessTail.Pagination.HasMoreBefore || sessTail.Pagination.HasMoreAfter {
				t.Fatalf("chat sessions backward multi-batch = %v %+v", gotSessTail, sessTail.Pagination)
			}
			if _, err := s.ChatSessions(ctx, "END", "", "", 10); !errors.Is(err, errors.ErrInvalidArgument) {
				t.Fatalf("chat sessions accepted after=END: %v", err)
			}
			if _, err := s.ChatSessions(ctx, "bad-cursor", "", "", 10); !errors.Is(err, errors.ErrInvalidArgument) {
				t.Fatalf("chat sessions accepted invalid cursor: %v", err)
			}

			msgPage, err := s.ChatMessages(ctx, model.MessageQuery{SessionID: "chat-00", Start: at.Format(time.RFC3339), Limit: 25})
			if err != nil {
				t.Fatal(err)
			}
			gotMsg := make([]string, 0, len(msgPage.Items))
			for _, m := range msgPage.Items {
				gotMsg = append(gotMsg, m.ID)
			}
			if !slices.Equal(gotMsg, wantIDs) || msgPage.Pagination.HasMoreBefore || msgPage.Pagination.HasMoreAfter {
				t.Fatalf("chat messages multi-batch = %v %+v", gotMsg, msgPage.Pagination)
			}

			if err := s.CreateChatSession(ctx, model.ChatSession{ID: "oversized", LastMessageTime: at.Add(time.Hour), Content: strings.Repeat("x", model.MaxPageBytes+1024)}); err != nil {
				t.Fatal(err)
			}
			overSess, err := s.ChatSessions(ctx, "", "", "", 10)
			if err != nil || len(overSess.Items) != 1 || overSess.Items[0].ID != "oversized" || overSess.Pagination.HasMoreBefore || !overSess.Pagination.HasMoreAfter {
				t.Fatalf("oversized chat session page = %d %+v %v", len(overSess.Items), overSess.Pagination, err)
			}
			if err := s.AppendChatMessage(ctx, model.ChatMessage{SessionID: "oversized", ID: "big-1", Type: "text", Content: strings.Repeat("y", model.MaxPageBytes+1024), Time: at.Add(time.Hour)}); err != nil {
				t.Fatal(err)
			}
			if err := s.AppendChatMessage(ctx, model.ChatMessage{SessionID: "oversized", ID: "big-2", Type: "text", Content: "small", Time: at.Add(2 * time.Hour)}); err != nil {
				t.Fatal(err)
			}
			overMsg, err := s.ChatMessages(ctx, model.MessageQuery{SessionID: "oversized", Start: at.Format(time.RFC3339), Limit: 10})
			if err != nil || len(overMsg.Items) != 1 || overMsg.Items[0].ID != "big-1" || overMsg.Pagination.HasMoreBefore || !overMsg.Pagination.HasMoreAfter {
				t.Fatalf("oversized chat message page = %d %+v %v", len(overMsg.Items), overMsg.Pagination, err)
			}
			nextMsg, err := s.ChatMessages(ctx, model.MessageQuery{SessionID: "oversized", After: overMsg.Pagination.AfterCursor, Limit: 10})
			if err != nil || len(nextMsg.Items) != 1 || nextMsg.Items[0].ID != "big-2" || !nextMsg.Pagination.HasMoreBefore || nextMsg.Pagination.HasMoreAfter {
				t.Fatalf("after oversized chat message page = %d %+v %v", len(nextMsg.Items), nextMsg.Pagination, err)
			}
		})
	})
}

func TestPaginationWireCursorGoldenCompatibility(t *testing.T) {
	t.Parallel()
	const (
		goldenChannelID            = base.ChannelID("ch_01m8ke40q5fwk98dw2a609xjca")
		goldenChannelMessageBefore = "eyJ2IjoyLCJjIjoiY2hfMDFtOGtlNDBxNWZ3azk4ZHcyYTYwOXhqY2EiLCJzIjoiYSIsInRpbWUiOiIyMDI2LTExLTAxVDAwOjAwOjAyWiIsImlkIjoibTIifQ"
		goldenChatMessageBefore    = "eyJ2IjoyLCJzIjoiYSIsInRpbWUiOiIyMDI2LTExLTAxVDAwOjAwOjAyWiIsImlkIjoibTIifQ"
		goldenChannelSessionAfter  = "WyIxIiwiY2hfMDFtOGtlNDBxNWZ3azk4ZHcyYTYwOXhqY2EiLCJXeUl5TURJMkxURXhMVEF4VkRBd09qQXdPakF5V2lJc0luTXlJbDAiXQ"
		goldenChatSessionAfter     = "WyIxIiwiV3lJeU1ESTJMVEV4TFRBeFZEQXdPakF3T2pFeVdpSXNJbk15SWwwIl0"
	)

	t.Run("channel messages and sessions golden wire cursors", func(t *testing.T) {
		runBackupStore(t, func(t *testing.T, s *db.Store, _ *database.Handle) {
			ctx := t.Context()
			t0 := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
			for i := range 4 {
				id := fmt.Sprintf("m%d", i)
				if err := s.SaveMessage(ctx, model.Message{ChannelID: goldenChannelID, SessionID: "a", ID: id, Time: t0.Add(time.Duration(i) * time.Second), Content: id, SenderID: "u"}); err != nil {
					t.Fatal(err)
				}
				sid := fmt.Sprintf("s%d", i)
				if err := s.CreateSession(ctx, model.Session{ChannelID: goldenChannelID, ID: sid, LastMessageTime: t0.Add(time.Duration(i) * time.Second)}); err != nil {
					t.Fatal(err)
				}
			}

			latest, err := s.StoredMessages(ctx, goldenChannelID, model.MessageQuery{SessionID: "a", Limit: 2})
			if err != nil {
				t.Fatal(err)
			}
			if latest.Pagination.BeforeCursor != goldenChannelMessageBefore {
				t.Fatalf("channel message beforeCursor = %q, want %q", latest.Pagination.BeforeCursor, goldenChannelMessageBefore)
			}
			prev, err := s.StoredMessages(ctx, goldenChannelID, model.MessageQuery{SessionID: "a", Before: goldenChannelMessageBefore, Limit: 2})
			if err != nil {
				t.Fatalf("consume baseline channel message cursor: %v", err)
			}
			if len(prev.Items) != 2 || prev.Items[0].ID != "m0" || prev.Items[1].ID != "m1" {
				t.Fatalf("channel messages from baseline cursor = %+v, want [m0 m1]", prev.Items)
			}

			sessHead, err := s.Sessions(ctx, goldenChannelID, "", "", 2)
			if err != nil {
				t.Fatal(err)
			}
			if sessHead.Pagination.AfterCursor != goldenChannelSessionAfter {
				t.Fatalf("channel session afterCursor = %q, want %q", sessHead.Pagination.AfterCursor, goldenChannelSessionAfter)
			}
			sessNext, err := s.Sessions(ctx, goldenChannelID, goldenChannelSessionAfter, "", 2)
			if err != nil {
				t.Fatalf("consume baseline channel session cursor: %v", err)
			}
			if len(sessNext.Items) != 2 || sessNext.Items[0].ID != "s1" || sessNext.Items[1].ID != "s0" {
				t.Fatalf("channel sessions from baseline cursor = %+v, want [s1 s0]", sessNext.Items)
			}
		})
	})

	t.Run("chat messages and sessions golden wire cursors", func(t *testing.T) {
		dbtest.Run(t, func(t *testing.T, s *db.Store, _ *database.Handle) {
			ctx := t.Context()
			t0 := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
			if err := s.CreateChatSession(ctx, model.ChatSession{ID: "a", LastMessageTime: t0}); err != nil {
				t.Fatal(err)
			}
			for i := range 4 {
				id := fmt.Sprintf("m%d", i)
				if err := s.AppendChatMessage(ctx, model.ChatMessage{SessionID: "a", ID: id, Type: "text", Content: id, Time: t0.Add(time.Duration(i) * time.Second)}); err != nil {
					t.Fatal(err)
				}
			}
			for i := range 4 {
				sid := fmt.Sprintf("s%d", i)
				if err := s.CreateChatSession(ctx, model.ChatSession{ID: sid, LastMessageTime: t0.Add(10*time.Second + time.Duration(i)*time.Second)}); err != nil {
					t.Fatal(err)
				}
			}

			latest, err := s.ChatMessages(ctx, model.MessageQuery{SessionID: "a", Limit: 2})
			if err != nil {
				t.Fatal(err)
			}
			if latest.Pagination.BeforeCursor != goldenChatMessageBefore {
				t.Fatalf("chat message beforeCursor = %q, want %q", latest.Pagination.BeforeCursor, goldenChatMessageBefore)
			}
			prev, err := s.ChatMessages(ctx, model.MessageQuery{SessionID: "a", Before: goldenChatMessageBefore, Limit: 2})
			if err != nil {
				t.Fatalf("consume baseline chat message cursor: %v", err)
			}
			if len(prev.Items) != 2 || prev.Items[0].ID != "m0" || prev.Items[1].ID != "m1" {
				t.Fatalf("chat messages from baseline cursor = %+v, want [m0 m1]", prev.Items)
			}

			sessHead, err := s.ChatSessions(ctx, "", "", "", 2)
			if err != nil {
				t.Fatal(err)
			}
			if sessHead.Pagination.AfterCursor != goldenChatSessionAfter {
				t.Fatalf("chat session afterCursor = %q, want %q", sessHead.Pagination.AfterCursor, goldenChatSessionAfter)
			}
			sessNext, err := s.ChatSessions(ctx, goldenChatSessionAfter, "", "", 2)
			if err != nil {
				t.Fatalf("consume baseline chat session cursor: %v", err)
			}
			if len(sessNext.Items) != 2 || sessNext.Items[0].ID != "s1" || sessNext.Items[1].ID != "s0" {
				t.Fatalf("chat sessions from baseline cursor = %+v, want [s1 s0]", sessNext.Items)
			}
		})
	})
}
