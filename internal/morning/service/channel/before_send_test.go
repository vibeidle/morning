package channel_test

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strings"
	"sync/atomic"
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

type beforeSendHookFunc func(context.Context, model.BeforeSendInput) (model.BeforeSendResult, error)

func (f beforeSendHookFunc) BeforeSend(ctx context.Context, input model.BeforeSendInput) (model.BeforeSendResult, error) {
	return f(ctx, input)
}

type sendCaptureSource struct {
	identity model.Channel
	calls    atomic.Int32
	lastReq  channelclient.SendReq
}

func (s *sendCaptureSource) Info(context.Context) (model.Channel, error) { return s.identity, nil }

func (s *sendCaptureSource) SendMessage(_ context.Context, req channelclient.SendReq) (channelclient.SendResp, error) {
	s.calls.Add(1)
	s.lastReq = req
	return channelclient.SendResp{
		Messages: []channelclient.MessageResp{{ID: "m1", SessionID: req.SessionID, Type: req.Contents[0].Type, Content: req.Contents[0].Content}},
	}, nil
}

func TestCallToolMessageBeforeSendInterceptsRewriteDenyViaAndReentrancy(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		source := &sendCaptureSource{identity: model.Channel{ChannelType: "discord", AccountID: "hook-acct"}}
		manager, err := service.New(2, service.ToolConfig{Timeout: 5 * time.Second, TimeoutMax: 30 * time.Second, RetentionDays: 7, RetentionCount: 1000}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = manager.Close() })
		channeltest.Connect(t, manager, source, nil)
		resources, err := manager.ListChannels(t.Context(), model.Page{Limit: 10})
		if err != nil || len(resources) != 1 {
			t.Fatal(resources, err)
		}
		channelID := resources[0].ID

		var seenInput model.BeforeSendInput
		manager.SetBeforeSendHook(beforeSendHookFunc(func(ctx context.Context, input model.BeforeSendInput) (model.BeforeSendResult, error) {
			seenInput = input
			var items []channelclient.SendContent
			if err := json.Unmarshal(input.Contents, &items); err != nil {
				return model.BeforeSendResult{}, err
			}
			if strings.Contains(items[0].Content, "BLOCK") {
				return model.BeforeSendResult{}, model.ErrPluginSendDenied.New("denied by guard-pkg: forbidden")
			}
			if strings.Contains(items[0].Content, "RECURSE") {
				_, recErr := manager.SendMessage(model.WithBeforeSendHook(ctx), model.DirectSend{
					ChannelID:  channelID,
					SessionID:  input.SessionID,
					Contents:   []model.OutboxContentItem{{Type: "text", Content: "nested"}},
					CallerKind: "direct_send",
					CallerID:   "admin",
				})
				return model.BeforeSendResult{}, recErr
			}
			rewritten, err := json.Marshal([]channelclient.SendContent{{Type: "text", Content: items[0].Content + " [rewritten]"}})
			return model.BeforeSendResult{Contents: rewritten, Replaced: true, HookRevision: "rev-test-1"}, err
		}))

		_, err = manager.SendMessage(t.Context(), model.DirectSend{
			ChannelID:  channelID,
			SessionID:  "s1",
			Contents:   []model.OutboxContentItem{{Type: "text", Content: "BLOCK this"}},
			CallerKind: "direct_send",
			CallerID:   "admin",
		})
		if !errors.Is(err, model.ErrPluginSendDenied) || source.calls.Load() != 0 {
			t.Fatalf("deny failed: err=%v calls=%d", err, source.calls.Load())
		}

		callID := base.NewToolCallID()
		linkCtx := model.WithToolVia(t.Context(), "link")
		raw, err := manager.SendMessage(linkCtx, model.DirectSend{
			CallID:     callID,
			ChannelID:  channelID,
			SessionID:  "s1",
			Contents:   []model.OutboxContentItem{{Type: "text", Content: "hello"}},
			CallerKind: "instance_link",
			CallerID:   "mo_peer",
		})
		if err != nil {
			t.Fatalf("rewrite send failed: %v", err)
		}
		if seenInput.ChannelType != "discord" || seenInput.Via != "link" || seenInput.CallerKind != "instance_link" {
			t.Fatalf("unexpected hook input: %+v", seenInput)
		}
		if source.calls.Load() != 1 || source.lastReq.Contents[0].Content != "hello [rewritten]" {
			t.Fatalf("source did not receive rewritten content: calls=%d req=%+v", source.calls.Load(), source.lastReq)
		}
		var resp channelclient.SendResp
		if err := json.Unmarshal(raw, &resp); err != nil || len(resp.Messages) != 1 || resp.Messages[0].Content != "hello [rewritten]" {
			t.Fatalf("unexpected send response: %s %v", raw, err)
		}
		auditRow, err := manager.ToolCall(t.Context(), callID)
		if err != nil || !strings.Contains(auditRow.Arguments, "hello [rewritten]") {
			t.Fatalf("tool_calls audit row did not record rewritten arguments: %+v %v", auditRow, err)
		}

		_, err = manager.SendMessage(t.Context(), model.DirectSend{
			ChannelID:  channelID,
			SessionID:  "s1",
			Contents:   []model.OutboxContentItem{{Type: "text", Content: "RECURSE"}},
			CallerKind: "direct_send",
			CallerID:   "admin",
		})
		if !errors.Is(err, errors.ErrPermissionDenied) || !strings.Contains(err.Error(), "unavailable inside message.before_send") {
			t.Fatalf("re-entrancy was not blocked: %v", err)
		}
		_ = jsontext.Value(nil)
	})
}

func TestCallToolMessageBeforeSendFailsClosedOnInvalidJSONArguments(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		source := &sendCaptureSource{identity: model.Channel{ChannelType: "discord", AccountID: "hook-invalid-json"}}
		manager, err := service.New(2, service.ToolConfig{Timeout: 5 * time.Second, TimeoutMax: 30 * time.Second, RetentionDays: 7, RetentionCount: 1000}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = manager.Close() })
		channeltest.Connect(t, manager, source, nil)
		resources, err := manager.ListChannels(t.Context(), model.Page{Limit: 10})
		if err != nil || len(resources) != 1 {
			t.Fatal(resources, err)
		}
		channelID := resources[0].ID

		var hookCalls atomic.Int32
		manager.SetBeforeSendHook(beforeSendHookFunc(func(_ context.Context, _ model.BeforeSendInput) (model.BeforeSendResult, error) {
			hookCalls.Add(1)
			return model.BeforeSendResult{}, nil
		}))

		for _, args := range []jsontext.Value{
			jsontext.Value(`{"sessionID": 123}`),
			jsontext.Value(`{invalid`),
		} {
			_, err := manager.CallTool(t.Context(), model.ToolInvocation{
				ChannelID:  channelID,
				Name:       channelclient.ToolMessageSend,
				Arguments:  args,
				CallerKind: "direct_send",
				CallerID:   "admin",
			}, nil)
			if !errors.Is(err, errors.ErrInvalidArgument) || !strings.Contains(err.Error(), "Invalid message.send arguments") {
				t.Fatalf("args=%s: err=%v, want ErrInvalidArgument(Invalid message.send arguments)", args, err)
			}
		}
		if hookCalls.Load() != 0 || source.calls.Load() != 0 {
			t.Fatalf("expected fail-closed before hook/source: hookCalls=%d sourceCalls=%d", hookCalls.Load(), source.calls.Load())
		}
	})
}
