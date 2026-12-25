package chat

import (
	"context"
	"encoding/json/v2"
	"strings"
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestCreateSessionEmptyNameAndAutoTitle(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := newTurnFixture(t, store, h, func(_ context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			return llm.Response{Status: "completed", Text: "Done", Message: llm.TextMessage(llm.RoleAssistant, "Done")}, nil
		})
		created, err := f.service.CreateSession(t.Context(), f.subject, "")
		if err != nil {
			t.Fatal(err)
		}
		if created.Name != "" {
			t.Fatalf("empty create stored %q, want empty string", created.Name)
		}
		f.ref = model.SessionRef{SessionID: created.ID}
		prompt := "# **Summarize**   weekly   project status for all team members right now"
		f.wait(t, f.send(t, prompt))
		got, err := store.ChatSession(t.Context(), created.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Name == "" || got.Name == "New conversation" || len([]rune(got.Name)) > 32 || strings.ContainsAny(got.Name, "#*") {
			t.Fatalf("auto-title = %q, want cleaned <= 32 runes", got.Name)
		}
		wantTitle := got.Name
		f.wait(t, f.send(t, "Second message must not overwrite title"))
		after, err := store.ChatSession(t.Context(), created.ID)
		if err != nil {
			t.Fatal(err)
		}
		if after.Name != wantTitle {
			t.Fatalf("second message overwrote title: got %q want %q", after.Name, wantTitle)
		}
		turn := turnMessage(t, f)
		var payload map[string]any
		if err := json.Unmarshal(turn.Payload.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		if v, ok := payload["projectionVersion"].(float64); !ok || int(v) != 2 {
			t.Fatalf("projectionVersion = %v, want 2 in %s", payload["projectionVersion"], turn.Payload.Bytes())
		}
	})
}

func TestChatSessionRenameSearchRunningAndDeleteRetainsAgentSessions(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		started := make(chan struct{}, 1)
		release := make(chan struct{})
		f := newTurnFixture(t, store, h, func(ctx context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			select {
			case started <- struct{}{}:
			default:
			}
			select {
			case <-release:
			case <-ctx.Done():
				return llm.Response{}, ctx.Err()
			}
			return llm.Response{Status: "completed", Text: "Finished reply", Message: llm.TextMessage(llm.RoleAssistant, "Finished reply")}, nil
		})
		session, err := f.service.CreateSession(t.Context(), f.subject, "")
		if err != nil {
			t.Fatal(err)
		}
		f.ref = model.SessionRef{SessionID: session.ID}
		run := f.send(t, "Track active turn status")
		<-started

		liveSession, err := f.service.Session(t.Context(), session.ID)
		if err != nil || !liveSession.Running {
			t.Fatalf("active session running = %+v %v", liveSession, err)
		}
		livePage, err := f.service.Sessions(t.Context(), "", "", "Track active", 20)
		if err != nil || len(livePage.Items) != 1 || !livePage.Items[0].Running {
			t.Fatalf("active sessions list = %+v %v", livePage, err)
		}
		close(release)
		f.wait(t, run)

		doneSession, err := f.service.Session(t.Context(), session.ID)
		if err != nil || doneSession.Running {
			t.Fatalf("completed session running = %+v %v", doneSession, err)
		}
		renamed := "Quarterly Operations"
		updated, err := f.service.UpdateSession(t.Context(), f.subject, session.ID, model.ChatSessionUpdate{Name: &renamed})
		if err != nil || updated.Name != renamed {
			t.Fatalf("UpdateSession rename = %+v %v", updated, err)
		}
		found, err := f.service.Sessions(t.Context(), "", "", "operations", 20)
		if err != nil || len(found.Items) != 1 || found.Items[0].ID != session.ID {
			t.Fatalf("keyword search after rename = %+v %v", found, err)
		}
		agentSessionsBefore, err := f.agents.Store().Sessions(t.Context(), "", "", 50)
		if err != nil || len(agentSessionsBefore) == 0 {
			t.Fatalf("expected agent_sessions audit record before delete: %+v %v", agentSessionsBefore, err)
		}

		if err := f.service.DeleteSession(t.Context(), f.subject, session.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := f.service.Session(t.Context(), session.ID); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("deleted chat_session still readable: %v", err)
		}
		msgs, err := store.ChatMessages(t.Context(), model.MessageQuery{SessionID: session.ID, Limit: 50})
		if err != nil || len(msgs.Items) != 0 {
			t.Fatalf("deleted chat_messages still exist: %+v %v", msgs, err)
		}
		agentSessionsAfter, err := f.agents.Store().Sessions(t.Context(), "", "", 50)
		if err != nil || len(agentSessionsAfter) != len(agentSessionsBefore) {
			t.Fatalf("agent_sessions audit rows were not preserved: before=%d after=%d err=%v", len(agentSessionsBefore), len(agentSessionsAfter), err)
		}
	})
}

func TestTurnProjectionVersion2CallCardsAndNotices(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		rows := []model.Submessage{
			{ID: "e1.0", Step: "e1", Type: model.SubmessageTypeNotice, Status: model.MessageStatusSucceeded, Content: "Resumed after restart"},
			{ID: "e1.1", Step: "e1", Type: model.SubmessageTypeTool, Status: model.MessageStatusSucceeded, Data: builtinJSON(t, model.SubmessageData{
				CallID: "c1", Name: "current_time", Output: `{"now":"2026-12-01"}`,
			})},
			{ID: "e1.2", Step: "e1", Type: model.SubmessageTypeTool, Status: model.MessageStatusSucceeded, Data: builtinJSON(t, model.SubmessageData{
				CallID: "c2", Name: "call", Arguments: []byte(`{"name":"table.upsert","args":{"table":"node_1"}}`), Output: `{"requestID":"req_1","status":"committed","items":[]}`,
				Targets: []model.ExecutionTarget{{Ref: model.WorkspaceBinding{NodeID: base.WorkspaceNodeID("node_1"), AdmissionPath: "/Tasks.data"}}},
			})},
			{ID: "e1.3", Step: "e1", Type: model.SubmessageTypeTool, Status: model.MessageStatusSucceeded, Data: builtinJSON(t, model.SubmessageData{
				CallID: "c3", Name: "doc.read", Output: `{"kind":"document","id":"node_doc","path":"/Note.md","content":"` + strings.Repeat("x", 4096) + `"}`,
			})},
		}
		notices, cards, summary := (*Service)(nil).projectPayloadSummary(t.Context(), rows)
		if len(notices) != 1 || notices[0] != "Resumed after restart" {
			t.Fatalf("notices = %+v", notices)
		}
		if summary == nil || summary.TotalTools != 3 || summary.FailedTools != 0 || len(summary.Items) != 3 || summary.Items[0].Name != "current_time" || summary.Items[1].Name != "table.upsert" || summary.Items[2].Name != "doc.read" {
			t.Fatalf("toolSummary = %+v", summary)
		}
		if len(cards) != 2 {
			t.Fatalf("cards = %+v, want 2 (table.upsert + doc.read, excluding current_time)", cards)
		}
		if cards[0].Name != "table.upsert" || cards[0].BlockID != "e1.2" || len(cards[0].Targets) != 1 {
			t.Fatalf("card[0] = %+v", cards[0])
		}
		if cards[1].Name != "doc.read" || len(cards[1].Output) > 256 || !strings.Contains(cards[1].Output, "node_doc") {
			t.Fatalf("card[1] should project minimal doc.read summary, got %+v", cards[1])
		}
	})
}

func TestMessagesLazyProjectsLegacyTurnToVersion2PreservingCustomPayload(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		f := newTurnFixture(t, store, h, func(_ context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			return llm.Response{Status: "completed", Text: "unused", Message: llm.TextMessage(llm.RoleAssistant, "unused")}, nil
		})
		session, err := f.service.CreateSession(t.Context(), f.subject, "Legacy Session")
		if err != nil {
			t.Fatal(err)
		}
		msgID := string(base.NewBuiltinMessageID())
		legacyPayload := builtinJSON(t, map[string]any{
			"runIDs":     []string{"run_legacy001"},
			"customFlag": "keep-me",
			"turn": map[string]any{
				"durationMs":       900,
				"changedFileCount": 0,
				"stats": map[string]any{
					"steps":       3,
					"texts":       1,
					"reasoning":   0,
					"tools":       2,
					"failedTools": 0,
					"kinds":       map[string]int{"edit": 1, "read": 1},
				},
			},
		})
		if err := store.AppendChatMessage(t.Context(), model.ChatMessage{
			ID:              msgID,
			SessionID:       session.ID,
			SenderID:        "assistant",
			SenderName:      "morning",
			IsSelf:          false,
			Type:            base.MessageTypeText,
			Content:         "Legacy final reply",
			Status:          model.MessageStatusSucceeded,
			SubmessageCount: 2,
			Payload:         legacyPayload,
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.ReplaceSubmessages(t.Context(), session.ID, msgID, []model.Submessage{
			{SessionID: session.ID, MessageID: msgID, Position: 0, ID: "e1.0", Step: "e1", Type: model.SubmessageTypeNotice, Status: model.MessageStatusSucceeded, Content: "Recovered legacy turn"},
			{SessionID: session.ID, MessageID: msgID, Position: 1, ID: "e1.1", Step: "e1", Type: model.SubmessageTypeTool, Status: model.MessageStatusSucceeded, Data: builtinJSON(t, model.SubmessageData{
				CallID: "c1", Name: "table.upsert", Output: `{"requestID":"req_legacy","status":"committed","items":[]}`,
			})},
		}); err != nil {
			t.Fatal(err)
		}

		page, err := f.service.Messages(t.Context(), model.MessageQuery{SessionID: session.ID, Limit: 20})
		if err != nil {
			t.Fatal(err)
		}
		if len(page.Items) != 1 {
			t.Fatalf("messages len = %d, want 1", len(page.Items))
		}
		var got map[string]any
		if err := json.Unmarshal(page.Items[0].Payload.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if v, ok := got["projectionVersion"].(float64); !ok || int(v) != 2 {
			t.Fatalf("projectionVersion = %v, want 2 in %s", got["projectionVersion"], page.Items[0].Payload.Bytes())
		}
		if got["customFlag"] != "keep-me" {
			t.Fatalf("custom payload key lost: %+v", got)
		}
		runIDs, _ := got["runIDs"].([]any)
		if len(runIDs) != 1 || runIDs[0] != "run_legacy001" {
			t.Fatalf("runIDs lost: %+v", got["runIDs"])
		}
		notices, _ := got["notices"].([]any)
		if len(notices) != 1 || notices[0] != "Recovered legacy turn" {
			t.Fatalf("notices = %+v", got["notices"])
		}
		cards, _ := got["callCards"].([]any)
		if len(cards) != 1 {
			t.Fatalf("callCards = %+v, want 1", got["callCards"])
		}
		card, _ := cards[0].(map[string]any)
		if card["name"] != "table.upsert" || card["blockID"] != "e1.1" {
			t.Fatalf("card[0] = %+v", card)
		}
	})
}
