package db_test

import (
	"encoding/base64"
	json "encoding/json/v2"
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
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestMessageUpsertClearsZeroValues(t *testing.T) {
	t.Parallel()
	runBackupStore(t, func(t *testing.T, s *db.Store, _ *database.Handle) {
		ch := model.Channel{ID: base.NewChannelID()}
		jsonValue := func(raw string) sqltype.JSON {
			value, err := sqltype.ParseJSON([]byte(raw))
			if err != nil {
				t.Fatal(err)
			}
			return value
		}
		full := model.Message{
			ChannelID:       ch.ID,
			SessionID:       "s",
			ID:              "m",
			ReplyTo:         "m0",
			Status:          model.MessageStatusRunning,
			SubsessionID:    "t1",
			Subsessions:     jsonValue(`[{"id":"t1","replyCount":2}]`),
			SubmessageCount: 2,
			Submessages:     jsonValue(`[{"type":"text","content":"hi"}]`),
			Media:           jsonValue(`[{"url":"media://file_01m52snccgfg4azjswpbf4qm4f","type":"image"}]`),
			Mentions:        jsonValue(`[{"contactID":"c1","name":"C"}]`),
			Payload:         jsonValue(`{"localID":1}`),
			Content:         "hello",
		}
		if err := s.SaveMessage(t.Context(), full); err != nil {
			t.Fatal(err)
		}
		if err := s.SaveMessage(t.Context(), model.Message{ChannelID: ch.ID, SessionID: "s", ID: "m"}); err != nil {
			t.Fatal(err)
		}
		got, err := s.Message(t.Context(), ch.ID, "s", "m")
		if err != nil {
			t.Fatal(err)
		}
		if got.ReplyTo != "" || got.Status != "" || got.SubsessionID != "" || got.SubmessageCount != 0 || got.Content != "" {
			t.Fatalf("second upsert kept old columns: %+v", got)
		}
		for name, value := range map[string]sqltype.JSON{"subsessions": got.Subsessions, "submessages": got.Submessages, "media": got.Media, "mentions": got.Mentions, "payload": got.Payload} {
			if !value.IsSQLNull() {
				t.Fatalf("%s was not cleared to SQL NULL", name)
			}
		}
	})
}

func TestMessageSubsessionFilterAndCursorVersion(t *testing.T) {
	t.Parallel()
	runBackupStore(t, func(t *testing.T, s *db.Store, _ *database.Handle) {
		ch := model.Channel{ID: base.NewChannelID()}
		at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
		for _, row := range []model.Message{
			{ChannelID: ch.ID, SessionID: "s", ID: "main", Time: at, Content: "main"},
			{ChannelID: ch.ID, SessionID: "s", ID: "thread", SubsessionID: "t1", Time: at.Add(time.Second), Content: "thread"},
			{ChannelID: ch.ID, SessionID: "s", ID: "other", SubsessionID: "t2", Time: at.Add(2 * time.Second), Content: "other"},
		} {
			if err := s.SaveMessage(t.Context(), row); err != nil {
				t.Fatal(err)
			}
		}
		read := func(q model.MessageQuery) []string {
			t.Helper()
			q.SessionID = "s"
			page, err := s.StoredMessages(t.Context(), ch.ID, q)
			if err != nil {
				t.Fatal(err)
			}
			ids := []string{}
			for _, item := range page.Items {
				ids = append(ids, item.ID)
			}
			return ids
		}
		if got := read(model.MessageQuery{}); !slices.Equal(got, []string{"main"}) {
			t.Fatalf("main timeline = %v", got)
		}
		if got := read(model.MessageQuery{SubsessionID: "t1"}); !slices.Equal(got, []string{"thread"}) {
			t.Fatalf("thread = %v", got)
		}
		page, err := s.StoredMessages(t.Context(), ch.ID, model.MessageQuery{SessionID: "s", SubsessionID: "t1", Limit: 1})
		if err != nil || page.Pagination.AfterCursor != "" {
			t.Fatal("single thread message should not offer an after cursor", page.Pagination, err)
		}
		if err := s.SaveMessage(t.Context(), model.Message{ChannelID: ch.ID, SessionID: "s", ID: "thread-2", SubsessionID: "t1", Time: at.Add(3 * time.Second), Content: "later"}); err != nil {
			t.Fatal(err)
		}
		page, err = s.StoredMessages(t.Context(), ch.ID, model.MessageQuery{SessionID: "s", SubsessionID: "t1", Start: at.Format(time.RFC3339), Limit: 1})
		if err != nil || page.Pagination.AfterCursor == "" {
			t.Fatal("thread page lost its cursor", page.Pagination, err)
		}
		cursor := page.Pagination.AfterCursor
		for _, wrong := range []model.MessageQuery{{SessionID: "s", After: cursor}, {SessionID: "s", SubsessionID: "t2", After: cursor}} {
			if _, err := s.StoredMessages(t.Context(), ch.ID, wrong); !errors.Is(err, errors.ErrInvalidArgument) {
				t.Fatalf("cursor accepted for another subsession: %+v %v", wrong, err)
			}
		}
		legacy, err := json.Marshal(struct {
			Version   int            `json:"v"`
			ChannelID base.ChannelID `json:"c"`
			SessionID string         `json:"s"`
			Time      time.Time      `json:"time"`
			ID        string         `json:"id"`
		}{1, ch.ID, "s", at, "main"})
		if err != nil {
			t.Fatal(err)
		}
		token := base64.RawURLEncoding.EncodeToString(legacy)
		for _, q := range []model.MessageQuery{{After: token}, {Before: token, SubsessionID: "t1"}} {
			q.SessionID = "s"
			if _, err := s.StoredMessages(t.Context(), ch.ID, q); !errors.Is(err, errors.ErrInvalidArgument) {
				t.Fatalf("version 1 cursor accepted: %+v %v", q, err)
			}
		}
	})
}

func TestMessagePageByteBudget(t *testing.T) {
	t.Parallel()
	runBackupStore(t, func(t *testing.T, s *db.Store, _ *database.Handle) {
		ch := model.Channel{ID: base.NewChannelID()}
		at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
		content := make([]byte, 1<<20)
		for i := range content {
			content[i] = 'x'
		}
		for i := range 4 {
			row := model.Message{ChannelID: ch.ID, SessionID: "s", ID: fmt.Sprintf("m%d", i), Time: at.Add(time.Duration(i) * time.Second), Content: string(content)}
			if err := s.SaveMessage(t.Context(), row); err != nil {
				t.Fatal(err)
			}
		}
		latest, err := s.StoredMessages(t.Context(), ch.ID, model.MessageQuery{SessionID: "s", Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		if len(latest.Items) != 3 || latest.Items[0].ID != "m1" || latest.Items[2].ID != "m3" || !latest.Pagination.HasMoreBefore || latest.Pagination.HasMoreAfter {
			t.Fatalf("latest page = %v %+v", ids(latest.Items), latest.Pagination)
		}
		first, err := s.StoredMessages(t.Context(), ch.ID, model.MessageQuery{SessionID: "s", Start: at.Format(time.RFC3339), Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		if len(first.Items) != 3 || first.Items[0].ID != "m0" || !first.Pagination.HasMoreAfter || first.Pagination.HasMoreBefore {
			t.Fatalf("first page = %v %+v", ids(first.Items), first.Pagination)
		}
	})
}

func TestThreadMessagesDoNotAdvanceSession(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, _ *database.Handle) {
		ctx := t.Context()
		at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
		session := model.ChatSession{ID: "s", Content: "seed", LastMessageTime: at}
		if err := s.CreateChatSession(ctx, session); err != nil {
			t.Fatal(err)
		}
		main := model.ChatMessage{SessionID: "s", ID: "main", Time: at.Add(time.Second), Content: "preview"}
		if err := s.AppendChatMessage(ctx, main); err != nil {
			t.Fatal(err)
		}
		thread := model.ChatMessage{SessionID: "s", ID: "thread", SubsessionID: "t1", Time: at.Add(2 * time.Second), Content: "thread reply", Media: nullJSON(t), Mentions: nullJSON(t)}
		if err := s.AppendChatMessage(ctx, thread); err != nil {
			t.Fatal(err)
		}
		got, err := s.ChatSession(ctx, "s")
		if err != nil || got.Content != "preview" || !got.LastMessageTime.Equal(at.Add(time.Second)) {
			t.Fatalf("thread advanced the session: %+v %v", got, err)
		}
		thread.Content = "edited"
		if err := s.UpdateChatMessage(ctx, thread); err != nil {
			t.Fatal(err)
		}
		if got, err = s.ChatSession(ctx, "s"); err != nil || got.Content != "preview" {
			t.Fatalf("thread update advanced the session: %+v %v", got, err)
		}
	})
}

// nullJSON is the stored value for an empty source attachment list, matching the conversion path.
func nullJSON(t *testing.T) sqltype.JSON {
	t.Helper()
	value, err := sqltype.EncodeJSON([]base.Media(nil))
	if err != nil {
		t.Fatal(err)
	}
	return value
}

func ids(items []model.Message) []string {
	out := make([]string, len(items))
	for i, item := range items {
		out[i] = item.ID
	}
	return out
}

func TestP18MessagePageStopsAtByteBudget(t *testing.T) {
	t.Parallel()
	runBackupStore(t, func(t *testing.T, s *db.Store, _ *database.Handle) {
		ch := model.Channel{ID: base.NewChannelID()}
		at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
		content := strings.Repeat("x", 2<<20)
		for i := range 4 {
			row := model.Message{ChannelID: ch.ID, SessionID: "s", ID: fmt.Sprintf("m%d", i), Time: at.Add(time.Duration(i) * time.Second), Content: content}
			if err := s.SaveMessage(t.Context(), row); err != nil {
				t.Fatal(err)
			}
		}
		latest, err := s.StoredMessages(t.Context(), ch.ID, model.MessageQuery{SessionID: "s", Limit: 500})
		if err != nil {
			t.Fatal(err)
		}
		if len(latest.Items) != 1 || latest.Items[0].ID != "m3" || !latest.Pagination.HasMoreBefore || latest.Pagination.HasMoreAfter {
			t.Fatalf("latest page = %v %+v", ids(latest.Items), latest.Pagination)
		}
		first, err := s.StoredMessages(t.Context(), ch.ID, model.MessageQuery{SessionID: "s", Start: at.Format(time.RFC3339), Limit: 500})
		if err != nil {
			t.Fatal(err)
		}
		if len(first.Items) != 1 || first.Items[0].ID != "m0" || !first.Pagination.HasMoreAfter || first.Pagination.HasMoreBefore {
			t.Fatalf("first page = %v %+v", ids(first.Items), first.Pagination)
		}
	})
}
