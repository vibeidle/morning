package db_test

import (
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	channelclient "github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/channel"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestSessionStorageBoundary(t *testing.T) {
	t.Parallel()
	runBackupStore(t, func(t *testing.T, _ *db.Store, h *database.Handle) {
		if !h.Read().Migrator().HasTable(&model.Session{}) {
			t.Fatal("builtin session table missing")
		}
		if !h.Read().Migrator().HasColumn(&model.Session{}, "content") || h.Read().Migrator().HasColumn(&model.Session{}, "summary") {
			t.Fatal("session schema must use content")
		}
		record := channelclient.SessionResp{ID: "native-session", AvatarURL: "https://example.test/avatar.png", GroupID: "room", Content: "source content", LastMessageTime: time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC), Payload: jsontext.Value(`{"native":true}`)}
		if _, err := channel.SessionValue(record, ""); err == nil {
			t.Fatal("storage accepted missing channel scope")
		}
		for range 2 {
			row, err := channel.SessionValue(record, base.NewChannelID())
			if err != nil {
				t.Fatal(err)
			}
			if err := db.SaveBackupSession(t.Context(), h, row, time.Time{}); err != nil {
				t.Fatal("same native session must be isolated by channel", err)
			}
			stored, err := gorm.G[model.Session](h.Read()).Where("channel_id = ? AND id = ?", row.ChannelID, row.ID).First(t.Context())
			if err != nil || stored.GroupID != record.GroupID || stored.AvatarURL != record.AvatarURL || stored.Content != record.Content || !stored.LastMessageTime.Equal(record.LastMessageTime) {
				t.Fatal("session without archived messages did not round trip", err)
			}
			payload, err := stored.Payload.Decode[map[string]bool]()
			if err != nil || !payload["native"] {
				t.Fatal("session payload did not round trip", err)
			}
		}
	})
}

func TestSessionCursorRejectsInvalidKeys(t *testing.T) {
	t.Parallel()
	runBackupStore(t, func(t *testing.T, s *db.Store, _ *database.Handle) {
		channelID := base.NewChannelID()
		for _, key := range []string{"", "\x00", "a\x00b", " "} {
			raw, _ := json.Marshal([3]string{"1", string(channelID), key})
			token := base64.RawURLEncoding.EncodeToString(raw)
			for _, before := range []bool{false, true} {
				after, upper := token, ""
				if before {
					after, upper = "", token
				}
				if _, err := s.Sessions(t.Context(), channelID, after, upper, 1); !errors.Is(err, errors.ErrInvalidArgument) {
					t.Fatal(key, before, err)
				}
			}
		}
	})
}

func TestSessionCursorScopedToChannel(t *testing.T) {
	t.Parallel()
	runBackupStore(t, func(t *testing.T, s *db.Store, _ *database.Handle) {
		ctx := t.Context()
		owner, other := base.NewChannelID(), base.NewChannelID()
		for _, row := range []model.Session{
			{ChannelID: owner, ID: "a"}, {ChannelID: owner, ID: "b"}, {ChannelID: owner, ID: "c"},
			{ChannelID: other, ID: "x"}, {ChannelID: other, ID: "y"},
		} {
			if err := s.CreateSession(ctx, row); err != nil {
				t.Fatal(err)
			}
		}
		ids := func(page model.SessionPage) []string {
			out := []string{}
			for _, row := range page.Items {
				out = append(out, row.ID)
			}
			return out
		}
		head, err := s.Sessions(ctx, owner, "", "", 1)
		if err != nil || !slices.Equal(ids(head), []string{"a"}) || head.Pagination.AfterCursor == "" || head.Pagination.BeforeCursor != "" {
			t.Fatalf("owner first page: %v %+v %v", ids(head), head.Pagination, err)
		}
		tail, err := s.Sessions(ctx, owner, "", "END", 1)
		if err != nil || !slices.Equal(ids(tail), []string{"c"}) || tail.Pagination.BeforeCursor == "" || tail.Pagination.AfterCursor != "" {
			t.Fatalf("owner last page: %v %+v %v", ids(tail), tail.Pagination, err)
		}
		if next, err := s.Sessions(ctx, owner, head.Pagination.AfterCursor, "", 2); err != nil || !slices.Equal(ids(next), []string{"b", "c"}) {
			t.Fatalf("owner next page: %v %v", ids(next), err)
		}
		if prev, err := s.Sessions(ctx, owner, "", tail.Pagination.BeforeCursor, 2); err != nil || !slices.Equal(ids(prev), []string{"a", "b"}) {
			t.Fatalf("owner previous page: %v %v", ids(prev), err)
		}
		for _, page := range []struct{ name, after, before string }{
			{"after", head.Pagination.AfterCursor, ""},
			{"before", "", tail.Pagination.BeforeCursor},
		} {
			if _, err := s.Sessions(ctx, other, page.after, page.before, 1); !errors.Is(err, errors.ErrInvalidArgument) {
				t.Fatalf("other channel accepted owner %s cursor: %v", page.name, err)
			}
		}
		own, err := s.Sessions(ctx, other, "", "", 1)
		if err != nil || !slices.Equal(ids(own), []string{"x"}) {
			t.Fatalf("other first page: %v %v", ids(own), err)
		}
		if ownNext, err := s.Sessions(ctx, other, own.Pagination.AfterCursor, "", 1); err != nil || !slices.Equal(ids(ownNext), []string{"y"}) {
			t.Fatalf("other next page: %v %v", ids(ownNext), err)
		}
	})
}

func TestUpdateMessageAndRunningTurns(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, _ *database.Handle) {
		ctx := t.Context()
		session := model.ChatSession{ID: string(base.NewBuiltinSessionID()), Name: "s"}
		if err := s.CreateChatSession(ctx, session); err != nil {
			t.Fatal(err)
		}
		at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		payload := func() sqltype.JSON {
			v, err := sqltype.EncodeJSON(model.BuiltinMessageData{TaskIDs: []base.TaskID{}, ResultFiles: []base.FileID{}, Turn: &model.TurnSummary{StartedAt: at}})
			if err != nil {
				t.Fatal(err)
			}
			return v
		}
		running := model.ChatMessage{SessionID: session.ID, ID: string(base.NewBuiltinMessageID()), IsSelf: true, Status: model.MessageStatusRunning, Type: "text", Time: at, Payload: payload()}
		done := model.ChatMessage{SessionID: session.ID, ID: string(base.NewBuiltinMessageID()), IsSelf: true, Status: model.MessageStatusSucceeded, Type: "text", Content: "ok", Time: at.Add(time.Second), Payload: payload()}
		plain := model.ChatMessage{SessionID: session.ID, ID: string(base.NewBuiltinMessageID()), Type: "text", Content: "hi", Time: at.Add(-time.Second)}
		for _, m := range []model.ChatMessage{plain, running, done} {
			if err := s.AppendChatMessage(ctx, m); err != nil {
				t.Fatal(err)
			}
		}
		rows, err := s.RunningChatTurns(ctx)
		if err != nil || len(rows) != 1 || rows[0].ID != running.ID {
			t.Fatalf("running turns: %v %v", rows, err)
		}
		running.Content, running.Status, running.Payload = "final", model.MessageStatusSucceeded, payload()
		if err := s.UpdateChatMessage(ctx, running); err != nil {
			t.Fatal(err)
		}
		saved, err := s.ChatMessage(ctx, session.ID, running.ID)
		if err != nil || saved.Content != "final" {
			t.Fatal("update not saved", saved.Content, err)
		}
		if rows, err := s.RunningChatTurns(ctx); err != nil || len(rows) != 0 {
			t.Fatal("terminal turn still running", rows, err)
		}
		got, err := s.ChatSession(ctx, session.ID)
		if err != nil || got.Content != "ok" {
			t.Fatal("older turn overwrote preview", got.Content, err)
		}
		done.Content = "latest"
		if err := s.UpdateChatMessage(ctx, done); err != nil {
			t.Fatal(err)
		}
		if got, err = s.ChatSession(ctx, session.ID); err != nil || got.Content != "latest" {
			t.Fatal("latest turn did not update preview", got.Content, err)
		}
		done.Content, done.Status = "", model.MessageStatusCanceled
		if err := s.UpdateChatMessage(ctx, done); err != nil {
			t.Fatal(err)
		}
		if got, err = s.ChatSession(ctx, session.ID); err != nil || got.Content != "hi" {
			t.Fatal("status line used as preview", got.Content, err)
		}
		missing := done
		missing.ID = string(base.NewBuiltinMessageID())
		if err := s.UpdateChatMessage(ctx, missing); !errors.Is(err, errors.ErrNotFound) {
			t.Fatal("missing message updated", err)
		}
		thread := model.ChatMessage{SessionID: session.ID, ID: string(base.NewBuiltinMessageID()), SubsessionID: "thread", Type: "text", Content: "reply", Time: at.Add(2 * time.Second)}
		if err := s.AppendChatMessage(ctx, thread); err != nil {
			t.Fatal("thread reply to an existing session must be accepted:", err)
		}
		if got, err := s.ChatSession(ctx, session.ID); err != nil || got.Content != "hi" || !got.LastMessageTime.Equal(done.Time) {
			t.Fatal("thread reply moved the main timeline preview", got.Content, got.LastMessageTime, err)
		}
		orphan := thread
		orphan.ID = string(base.NewBuiltinMessageID())
		orphan.SessionID = string(base.NewBuiltinSessionID())
		if err := s.AppendChatMessage(ctx, orphan); !errors.Is(err, errors.ErrNotFound) {
			t.Fatal("thread reply created its session", err)
		}
	})
}

func TestP18SessionPageStopsAtByteBudget(t *testing.T) {
	t.Parallel()
	runBackupStore(t, func(t *testing.T, s *db.Store, _ *database.Handle) {
		ch := model.Channel{ID: base.NewChannelID()}
		at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
		for i := range 4 {
			row := model.Session{ChannelID: ch.ID, ID: fmt.Sprintf("s%d", i), Content: strings.Repeat("x", 2<<20), LastMessageTime: at.Add(time.Duration(i) * time.Second)}
			if err := s.CreateSession(t.Context(), row); err != nil {
				t.Fatal(err)
			}
		}
		page, err := s.Sessions(t.Context(), ch.ID, "", "", 500)
		if err != nil {
			t.Fatal(err)
		}
		if len(page.Items) != 1 || page.Items[0].ID != "s3" || page.Pagination.HasMoreBefore || !page.Pagination.HasMoreAfter {
			t.Fatalf("session page = %d %+v", len(page.Items), page.Pagination)
		}
	})
}
