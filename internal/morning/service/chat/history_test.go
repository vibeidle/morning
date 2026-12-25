package chat

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/agent"
	agentdb "github.com/vibeidle/morning/internal/agent/db"
	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
)

type historyChannels struct {
	store *db.Store
}

func (c *historyChannels) ListMessages(ctx context.Context, id base.ChannelID, q model.MessageQuery) (model.MessagePage, error) {
	page, err := c.store.ChatMessages(ctx, q)
	out := model.MessagePage{Pagination: page.Pagination}
	for _, row := range page.Items {
		m := row.Message()
		m.ChannelID = id
		out.Items = append(out.Items, m)
	}
	return out, err
}

func (*historyChannels) ConvertMessage(channelclient.MessageResp, base.ChannelID, string) (model.Message, error) {
	panic("history must not convert source messages")
}

func TestHistoryBoundsSourceWindowBeforeSkippingInheritedMessages(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		_, err := store.EnsureChannel(t.Context(), "test", "history-window")
		if err != nil {
			t.Fatal(err)
		}
		start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		messages := make([]model.ChatMessage, 150)
		for i := range messages {
			messages[i] = model.ChatMessage{SessionID: "room", ID: fmt.Sprintf("m%03d", i), IsSelf: false, Status: model.MessageStatusSucceeded, Content: fmt.Sprintf("text-%03d", i), Time: start.Add(time.Duration(i) * time.Second)}
		}
		messages[0].Status = ""
		if err := h.Write().WithContext(t.Context()).Create(&messages).Error; err != nil {
			t.Fatal(err)
		}
		channels := &historyChannels{store: store}
		service := &Service{store: store, channels: channels}
		cfg := model.RunConfig{Sessions: []model.SessionRef{{SessionID: "room"}}, RecentMessages: 20, EndAt: start.Add(time.Hour), TriggerMessage: &model.MessageInput{ID: "new"}}
		input, err := service.history(t.Context(), cfg)
		if err != nil || len(input) != 0 {
			t.Fatalf("inherited context caused old history to be scanned: %s, %v", input, err)
		}

	})
}

func TestHistorySkipsInputsAnsweredByReplySegments(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		_, err := store.EnsureChannel(t.Context(), "test", "history-answered")
		if err != nil {
			t.Fatal(err)
		}
		start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		messages := []model.ChatMessage{
			{SessionID: "room", ID: "in-1", Content: "question", Time: start},
			{SessionID: "room", ID: "reply-1", IsSelf: false, Status: model.MessageStatusSucceeded, ReplyTo: "in-1", Content: "answer", Time: start.Add(time.Second)},
			{SessionID: "room", ID: "steer-1", Content: "late", Status: model.MessageStatusUnconsumed, Time: start.Add(2 * time.Second)},
			{SessionID: "room", ID: "plain", Content: "plain", Time: start.Add(3 * time.Second)},
		}
		if err := h.Write().WithContext(t.Context()).Create(&messages).Error; err != nil {
			t.Fatal(err)
		}
		agents := agent.NewService(agentdb.New(h))
		t.Cleanup(agents.Close)
		service := &Service{store: store, agents: agents, channels: &historyChannels{store: store}}
		cfg := model.RunConfig{Sessions: []model.SessionRef{{SessionID: "room"}}, RecentMessages: 10, EndAt: start.Add(time.Hour), TriggerMessage: &model.MessageInput{ID: "new"}}
		input, err := service.history(t.Context(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		if len(input) != 1 {
			t.Fatalf("answered inputs leaked into history: %s", input)
		}
		var item chatInput
		if err := json.Unmarshal(input[0], &item); err != nil || !strings.Contains(item.Content, "plain") {
			t.Fatalf("unexpected history %s %v", input[0], err)
		}
	})
}

// TestHistoryKeepsSystemWakeAsSourceMaterial verifies this contract: System wake-up messages remain source material without impersonating assistant speech.
func TestHistoryKeepsSystemWakeAsSourceMaterial(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		_, err := store.EnsureChannel(t.Context(), "test", "history-wake")
		if err != nil {
			t.Fatal(err)
		}
		start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		messages := []model.ChatMessage{
			{SessionID: "room", ID: "wake", SenderID: "system", SenderName: "Morning", Content: "Run run_1 已结束", Time: start},
			{SessionID: "room", ID: "delivery", SenderID: "assistant", SenderName: "Morning", Content: "旧交付", Time: start.Add(time.Second)},
		}
		if err := h.Write().WithContext(t.Context()).Create(&messages).Error; err != nil {
			t.Fatal(err)
		}
		agents := agent.NewService(agentdb.New(h))
		t.Cleanup(agents.Close)
		service := &Service{store: store, agents: agents, channels: &historyChannels{store: store}}
		cfg := model.RunConfig{Sessions: []model.SessionRef{{SessionID: "room"}}, RecentMessages: 10, EndAt: start.Add(time.Hour), TriggerMessage: &model.MessageInput{ID: "new"}}
		input, err := service.history(t.Context(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		if len(input) != 2 {
			t.Fatalf("history dropped the wake message: %s", input)
		}
		roles := []string{}
		for _, raw := range input {
			var item chatInput
			if err := json.Unmarshal(raw, &item); err != nil {
				t.Fatal(err)
			}
			roles = append(roles, item.Role)
		}
		if roles[0] != "user" || roles[1] != "assistant" {
			t.Fatalf("system wake was labelled as an assistant turn: %v", roles)
		}
	})
}

func (*historyChannels) NormalizeMessage(*model.Message, string) error {
	panic("history does not write messages")
}
