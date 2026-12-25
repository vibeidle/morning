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

func submessageFixture(t *testing.T, s *db.Store) (string, string) {
	t.Helper()
	session := model.ChatSession{ID: string(base.NewBuiltinSessionID()), Name: "blocks"}
	if err := s.CreateChatSession(t.Context(), session); err != nil {
		t.Fatal(err)
	}
	message := model.ChatMessage{SessionID: session.ID, ID: string(base.NewBuiltinMessageID()), IsSelf: true, Status: model.MessageStatusRunning, Type: base.MessageTypeText, Time: time.Now()}
	if err := s.AppendChatMessage(t.Context(), message); err != nil {
		t.Fatal(err)
	}
	return session.ID, message.ID
}

func block(position int64, id, kind, status string) model.Submessage {
	return model.Submessage{Position: position, ID: id, Step: "entry-1", Type: kind, Status: status, Content: kind}
}

func TestSubmessagePaginationAndCount(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, _ *database.Handle) {
		sessionID, messageID := submessageFixture(t, s)
		for i := range 8 {
			row := block(int64(i), "entry-1."+string(rune('a'+i)), model.SubmessageTypeText, model.MessageStatusSucceeded)
			row.SessionID, row.MessageID = sessionID, messageID
			if err := s.SaveSubmessage(t.Context(), row); err != nil {
				t.Fatal(err)
			}
		}
		count, err := s.SubmessageCount(t.Context(), sessionID, messageID)
		if err != nil || count != 8 {
			t.Fatalf("count %d %v", count, err)
		}
		first, err := s.Submessages(t.Context(), model.SubmessageQuery{SessionID: sessionID, MessageID: messageID, Limit: 3})
		if err != nil || len(first.Items) != 3 || first.Items[0].Position != 0 || first.Items[2].Position != 2 || !first.Pagination.HasMoreAfter || first.Pagination.HasMoreBefore || first.Pagination.BeforeCursor != "" {
			t.Fatalf("first page %+v %v", first, err)
		}
		second, err := s.Submessages(t.Context(), model.SubmessageQuery{SessionID: sessionID, MessageID: messageID, After: first.Pagination.AfterCursor, Limit: 3})
		if err != nil || len(second.Items) != 3 || second.Items[0].Position != 3 || second.Items[2].Position != 5 || !second.Pagination.HasMoreAfter || !second.Pagination.HasMoreBefore {
			t.Fatalf("second page %+v %v", second, err)
		}
		middle, err := s.Submessages(t.Context(), model.SubmessageQuery{SessionID: sessionID, MessageID: messageID, Before: second.Pagination.BeforeCursor, Limit: 3})
		if err != nil || len(middle.Items) != 3 || middle.Items[0].Position != 0 || middle.Items[2].Position != 2 {
			t.Fatalf("before page %+v %v", middle, err)
		}
		last, err := s.Submessages(t.Context(), model.SubmessageQuery{SessionID: sessionID, MessageID: messageID, Before: "END", Limit: 3})
		if err != nil || len(last.Items) != 3 || last.Items[0].Position != 5 || last.Items[2].Position != 7 || last.Pagination.HasMoreAfter {
			t.Fatalf("end page %+v %v", last, err)
		}
		if _, err := s.Submessages(t.Context(), model.SubmessageQuery{SessionID: sessionID, MessageID: messageID, After: "END"}); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatal("END after accepted", err)
		}
		if _, err := s.Submessages(t.Context(), model.SubmessageQuery{SessionID: sessionID, MessageID: messageID, After: "bad"}); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatal("bad cursor accepted", err)
		}
		moved := block(0, "entry-1.a", model.SubmessageTypeText, model.MessageStatusSucceeded)
		moved.SessionID, moved.MessageID = sessionID, messageID
		if err := s.SaveSubmessage(t.Context(), moved); err != nil {
			t.Fatal(err)
		}
		if count, err = s.SubmessageCount(t.Context(), sessionID, messageID); err != nil || count != 8 {
			t.Fatalf("moved block duplicated: %d %v", count, err)
		}
		steps, err := s.SubmessageSteps(t.Context(), sessionID, messageID)
		if err != nil || len(steps) != 1 || steps[0] != "entry-1" {
			t.Fatalf("steps %v %v", steps, err)
		}
	})

	t.Run("replace", func(t *testing.T) {
		dbtest.Run(t, func(t *testing.T, s *db.Store, _ *database.Handle) {
			sessionID, messageID := submessageFixture(t, s)
			for i := range 3 {
				row := block(int64(i), "entry-1."+string(rune('a'+i)), model.SubmessageTypeText, model.MessageStatusSucceeded)
				row.SessionID, row.MessageID = sessionID, messageID
				if err := s.SaveSubmessage(t.Context(), row); err != nil {
					t.Fatal(err)
				}
			}
			replacement := block(0, "entry-2.a", model.SubmessageTypeText, model.MessageStatusSucceeded)
			replacement.SessionID, replacement.MessageID = sessionID, messageID
			if err := s.ReplaceSubmessages(t.Context(), sessionID, messageID, []model.Submessage{replacement}); err != nil {
				t.Fatal(err)
			}
			if count, err := s.SubmessageCount(t.Context(), sessionID, messageID); err != nil || count != 1 {
				t.Fatalf("replace count %d %v", count, err)
			}
			page, err := s.Submessages(t.Context(), model.SubmessageQuery{SessionID: sessionID, MessageID: messageID, Limit: 10})
			if err != nil || len(page.Items) != 1 || page.Items[0].ID != "entry-2.a" || page.Items[0].Content != "text" || page.Items[0].Position != 0 {
				t.Fatalf("replacement block = %+v, err=%v", page.Items, err)
			}
			for _, old := range []string{"entry-1.a", "entry-1.b", "entry-1.c"} {
				if _, err := s.Submessage(t.Context(), sessionID, messageID, old); !errors.Is(err, errors.ErrNotFound) {
					t.Fatalf("old block %s survived replacement: %v", old, err)
				}
			}
		})
	})
}

func TestSubmessageCascadeDelete(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, _ *database.Handle) {
		sessionID, messageID := submessageFixture(t, s)
		otherSessionID := string(base.NewBuiltinSessionID())
		for _, session := range []model.ChatSession{
			{ID: otherSessionID, Name: "other session"},
		} {
			if err := s.CreateChatSession(t.Context(), session); err != nil {
				t.Fatal(err)
			}
		}
		others := []struct {
			name      string
			sessionID string
			messageID string
		}{
			{"other message", sessionID, string(base.NewBuiltinMessageID())},
			{"other session", otherSessionID, messageID},
		}
		row := block(0, "entry-1.a", model.SubmessageTypeText, model.MessageStatusSucceeded)
		row.SessionID, row.MessageID = sessionID, messageID
		if err := s.SaveSubmessage(t.Context(), row); err != nil {
			t.Fatal(err)
		}
		if saved, err := s.Submessage(t.Context(), sessionID, messageID, row.ID); err != nil || saved.ID != row.ID || saved.Content != "text" {
			t.Fatalf("target block before delete = %+v, err=%v", saved, err)
		}
		for _, other := range others {
			message := model.ChatMessage{SessionID: other.sessionID, ID: other.messageID, Type: base.MessageTypeText, Time: time.Now()}
			if err := s.AppendChatMessage(t.Context(), message); err != nil {
				t.Fatal(err)
			}
			kept := row
			kept.SessionID, kept.MessageID = other.sessionID, other.messageID
			kept.Content = other.name
			if err := s.SaveSubmessage(t.Context(), kept); err != nil {
				t.Fatal(err)
			}
			if saved, err := s.Submessage(t.Context(), other.sessionID, other.messageID, row.ID); err != nil || saved.ID != row.ID || saved.Content != other.name {
				t.Fatalf("%s block before delete = %+v, err=%v", other.name, saved, err)
			}
		}
		if err := s.DeleteChatMessage(t.Context(), sessionID, messageID); err != nil {
			t.Fatal(err)
		}
		if count, err := s.SubmessageCount(t.Context(), sessionID, messageID); err != nil || count != 0 {
			t.Fatalf("message delete left blocks: %d %v", count, err)
		}
		if _, err := s.Submessage(t.Context(), sessionID, messageID, row.ID); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("target block survived delete: %v", err)
		}
		for _, other := range others {
			t.Run(other.name, func(t *testing.T) {
				if saved, err := s.Submessage(t.Context(), other.sessionID, other.messageID, row.ID); err != nil || saved.ID != row.ID || saved.Content != other.name {
					t.Fatalf("%s block changed after delete = %+v, err=%v", other.name, saved, err)
				}
			})
		}
	})
}

func TestUpdateMessageFinalizesBlocks(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, _ *database.Handle) {
		sessionID, messageID := submessageFixture(t, s)
		for i, status := range []string{model.MessageStatusRunning, model.MessageStatusSucceeded} {
			row := block(int64(i), "entry-1."+string(rune('a'+i)), model.SubmessageTypeTool, status)
			row.SessionID, row.MessageID = sessionID, messageID
			if err := s.SaveSubmessage(t.Context(), row); err != nil {
				t.Fatal(err)
			}
		}
		message, err := s.ChatMessage(t.Context(), sessionID, messageID)
		if err != nil {
			t.Fatal(err)
		}
		message.Status = model.MessageStatusInterrupted
		if err := s.UpdateChatMessage(t.Context(), message); err != nil {
			t.Fatal(err)
		}
		page, err := s.Submessages(t.Context(), model.SubmessageQuery{SessionID: sessionID, MessageID: messageID, Limit: 10})
		if err != nil || len(page.Items) != 2 {
			t.Fatal(err)
		}
		if page.Items[0].Status != model.MessageStatusInterrupted || page.Items[1].Status != model.MessageStatusSucceeded {
			t.Fatalf("block statuses %+v", page.Items)
		}
	})
}

// TestSubmessageIndexes reads the PostgreSQL index definition because GORM's GetIndexes loses column order.
func TestSubmessageIndexes(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, _ *db.Store, h *database.Handle) {
		for _, name := range []string{"idx_submessage_id"} {
			if !h.Write().Migrator().HasIndex(&model.Submessage{}, name) {
				t.Fatalf("missing index %s", name)
			}
		}
		columnsSQL := `SELECT name FROM pragma_index_info('idx_submessage_id') ORDER BY seqno`
		uniqueSQL := `SELECT "unique" FROM pragma_index_list('chat_submessages') WHERE name = 'idx_submessage_id'`
		if h.Backend() == database.PostgreSQL {
			columnsSQL = `SELECT pg_get_indexdef(indexrelid, position, true) FROM pg_index CROSS JOIN LATERAL generate_series(1, indnkeyatts) AS position WHERE indexrelid = 'idx_submessage_id'::regclass ORDER BY position`
			uniqueSQL = `SELECT indisunique FROM pg_index WHERE indexrelid = 'idx_submessage_id'::regclass`
		}
		var columns []string
		if err := h.Read().Raw(columnsSQL).Scan(&columns).Error; err != nil {
			t.Fatal(err)
		}
		var unique bool
		if err := h.Read().Raw(uniqueSQL).Scan(&unique).Error; err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(columns, []string{"session_id", "message_id", "id"}) || !unique {
			t.Fatalf("submessage identity index: columns=%v unique=%v", columns, unique)
		}
	})
}

func TestP18SubmessagePageStopsAtByteBudget(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, _ *database.Handle) {
		sessionID, messageID := submessageFixture(t, s)
		content := strings.Repeat("x", 2<<20)
		for i := range 4 {
			row := model.Submessage{SessionID: sessionID, MessageID: messageID, Position: int64(i), ID: fmt.Sprintf("block.%d", i), Type: model.SubmessageTypeText, Status: model.MessageStatusSucceeded, Content: content}
			if err := s.SaveSubmessage(t.Context(), row); err != nil {
				t.Fatal(err)
			}
		}
		page, err := s.Submessages(t.Context(), model.SubmessageQuery{SessionID: sessionID, MessageID: messageID, Limit: 500})
		if err != nil {
			t.Fatal(err)
		}
		if len(page.Items) != 1 || page.Items[0].Position != 0 || !page.Pagination.HasMoreAfter || page.Pagination.HasMoreBefore {
			t.Fatalf("submessage page = %d %+v", len(page.Items), page.Pagination)
		}
	})
}
