package channel_test

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strings"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	service "github.com/vibeidle/morning/internal/morning/service/channel"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

type streamSource struct {
	identity model.Channel
	send     func(context.Context, func(event, data string) error) error
}

func (s *streamSource) Info(context.Context) (model.Channel, error) { return s.identity, nil }

func (s *streamSource) SendMessageStream(ctx context.Context, _ channelclient.SendReq, emit func(channelclient.ToolFrame) error) error {
	return s.send(ctx, func(event, data string) error {
		return emit(channelclient.ToolFrame{Event: event, Data: jsontext.Value(data)})
	})
}

func connectStreamSource(t *testing.T, source *streamSource, timeout time.Duration, store *db.Store) (*service.Service, base.ChannelID) {
	t.Helper()
	manager, err := service.New(2, service.ToolConfig{Timeout: timeout, TimeoutMax: 600 * time.Second, RetentionDays: 7, RetentionCount: 100000}, store, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = manager.Close() })
	channeltest.Connect(t, manager, source, nil)
	resources, err := manager.ListChannels(t.Context(), model.Page{Limit: 100})
	if err != nil || len(resources) != 1 {
		t.Fatal(resources, err)
	}
	return manager, resources[0].ID
}

func streamRequest(channelID base.ChannelID, callID base.ToolCallID) model.DirectSend {
	return model.DirectSend{CallID: callID, ChannelID: channelID, SessionID: "s", Contents: []model.OutboxContentItem{{Type: "text", Content: "hello"}}, CallerKind: "direct_send", CallerID: "test"}
}

func TestSendMessageStreamForwardsFrames(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		source := &streamSource{
			identity: model.Channel{ChannelType: "mock", AccountID: "stream"},
			send: func(_ context.Context, emit func(event, data string) error) error {
				if err := emit("sent", `{"messages":[{"id":"m1","sessionID":"s","type":"text","content":"hello"}],"data":{"ok":true}}`); err != nil {
					return err
				}
				if err := emit("message", `{"message":{"id":"r1","sessionID":"s","type":"text","content":"reply"}}`); err != nil {
					return err
				}
				return emit("done", `{}`)
			},
		}
		manager, channelID := connectStreamSource(t, source, time.Second, store)
		var frames []model.ToolFrame
		callID := base.NewToolCallID()
		result, err := manager.SendMessageStream(t.Context(), streamRequest(channelID, callID), func(frame model.ToolFrame) error {
			frames = append(frames, frame)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(result), `"messages"`) || len(frames) != 3 || frames[0].Event != "sent" || frames[1].Event != "message" || frames[2].Event != "done" {
			t.Fatal("stream frames", string(result), frames)
		}
		for _, raw := range []jsontext.Value{result, frames[0].Data} {
			var sent channelclient.SendResp
			if err := json.Unmarshal(raw, &sent); err != nil || len(sent.Messages) != 1 || sent.Messages[0].ID != "m1" || sent.Messages[0].SessionID != "s" || sent.Messages[0].Type != "text" || sent.Messages[0].Content != "hello" || string(sent.Data) != `{"ok":true}` {
				t.Fatalf("sent result = %s, %v", raw, err)
			}
		}
		var message struct {
			Message channelclient.MessageResp `json:"message"`
		}
		if err := json.Unmarshal(frames[1].Data, &message); err != nil || message.Message.ID != "r1" || message.Message.SessionID != "s" || message.Message.Type != "text" || message.Message.Content != "reply" {
			t.Fatalf("message frame = %s, %v", frames[1].Data, err)
		}
		row, err := manager.ToolCall(t.Context(), callID)
		if err != nil || row.Status != "succeeded" || !row.Stream || !strings.Contains(row.Result, `"frames":3`) {
			t.Fatal(row, err)
		}
	})
}

func TestSendMessageStreamIgnoresCallerCancellationAndRequiresSent(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	source := &streamSource{
		identity: model.Channel{ChannelType: "mock", AccountID: "stream"},
		send: func(_ context.Context, emit func(event, data string) error) error {
			cancel()
			if err := emit("sent", `{"messages":[{"id":"m1","sessionID":"s","type":"text","content":"hello"}]}`); err != nil {
				return err
			}
			return emit("done", `{}`)
		},
	}
	manager, channelID := connectStreamSource(t, source, time.Second, channeltest.Store(t))
	if _, err := manager.SendMessageStream(ctx, streamRequest(channelID, base.NewToolCallID()), nil); err != nil {
		t.Fatal("caller cancellation stopped the side effect", err)
	}

	missing := &streamSource{
		identity: model.Channel{ChannelType: "mock", AccountID: "missing"},
		send: func(_ context.Context, emit func(event, data string) error) error {
			return emit("done", `{}`)
		},
	}
	channeltest.Connect(t, manager, missing, nil)
	resources, err := manager.ListChannels(t.Context(), model.Page{Limit: 100})
	if err != nil || len(resources) != 2 {
		t.Fatal(resources, err)
	}
	missingID := base.ChannelID("")
	for _, resource := range resources {
		if resource.AccountID == "missing" {
			missingID = resource.ID
		}
	}
	callID := base.NewToolCallID()
	if missingID == "" {
		t.Fatal("missing channel not found", resources)
	}
	if _, err := manager.SendMessageStream(t.Context(), streamRequest(missingID, callID), nil); !errors.Is(err, errors.ErrUpstream) {
		t.Fatal(err)
	}
	row, err := manager.ToolCall(t.Context(), callID)
	if err != nil || row.Status != "failed" || row.ErrorCode != errors.Describe(errors.ErrUpstream).Code {
		t.Fatal(row, err)
	}
}
