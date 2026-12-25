package tool

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strings"
	"testing"
	"time"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/outbox"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

type operationSender struct {
	calls []model.DirectSend
	raw   jsontext.Value
	err   error
}

func (sender *operationSender) SendMessage(_ context.Context, request model.DirectSend) (jsontext.Value, error) {
	sender.calls = append(sender.calls, request)
	return sender.raw, sender.err
}

type operationTools struct {
	items  []model.ChannelTool
	calls  []model.ToolInvocation
	callFn func(context.Context, model.ToolInvocation) (jsontext.Value, error)
}

func (tools *operationTools) SearchTools(context.Context, base.ChannelID, string) ([]model.ChannelTool, error) {
	return tools.items, nil
}
func (tools *operationTools) ToolTimeoutMax() time.Duration { return 600 * time.Second }
func (tools *operationTools) CallTool(ctx context.Context, request model.ToolInvocation, _ func(model.ToolFrame) error) (jsontext.Value, error) {
	tools.calls = append(tools.calls, request)
	if tools.callFn != nil {
		return tools.callFn(ctx, request)
	}
	return jsontext.Value(`{"count":1}`), nil
}

// operationChannels joins the Channel tool fixture with a direct sender for the outbox domain.
type operationChannels struct {
	*operationTools
	*operationSender
}

// outboxFixtureEntries registers the outbox domain over the Channel tool fixture.
func outboxFixtureEntries(accounts Accounts, tools *operationTools, sender *operationSender) []agenttool.Entry {
	if sender == nil {
		sender = &operationSender{}
	}
	return OutboxEntries(accounts, nil, operationChannels{tools, sender})
}

func TestDirectSendOperation(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		ch, err := store.EnsureChannel(ctx, "mock", "outbox-send-queued")
		if err != nil {
			t.Fatal(err)
		}
		tools := &operationTools{}
		accounts := &testAccounts{user: auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin, Admin: true}}
		access := WithAccess(ctx, Access{Subject: accounts.user.Subject, Management: true, ExecutionID: "agent-session"})
		sender := &operationSender{}
		svc := outbox.New(store, nil, time.Second, nil)

		var send agenttool.Entry
		for _, entry := range OutboxEntries(accounts, svc, operationChannels{tools, sender}) {
			if entry.Definition.ID == "outbox.send" {
				send = entry
			}
		}
		if send.Definition.TimeoutSeconds != 605 {
			t.Fatal("send timeout changed")
		}
		if !strings.Contains(send.Definition.Description, "{outboxID, status, holdReason}") ||
			strings.Contains(send.Definition.Description, "{outboxID, status, mode}") ||
			strings.Contains(send.Definition.Description, "circuit breaker") ||
			strings.Contains(send.Definition.Description, "bot outbound policy") {
			t.Fatalf("outbox.send description contains stale contract: %q", send.Definition.Description)
		}
		sendArguments := jsontext.Value(`{"channelID":"` + string(ch.ID) + `","sessionID":"s","contents":[{"type":"text","content":"hello"}]}`)
		result, err := send.Execute(access, agenttool.ResolvedTool{}, sendArguments)
		if err != nil {
			t.Fatalf("outbox.send failed: %v", err)
		}
		if len(sender.calls) != 0 {
			t.Fatalf("outbox.send must not bypass Outbox with direct SendMessage, got %d calls", len(sender.calls))
		}
		var queuedObj map[string]any
		if err := json.Unmarshal([]byte(result), &queuedObj); err != nil {
			t.Fatalf("unmarshal outbox.send result %q: %v", result, err)
		}
		if _, hasMode := queuedObj["mode"]; hasMode {
			t.Fatalf("outbox.send receipt must not include removed mode field: %s", result)
		}
		holdVal, hasHoldReason := queuedObj["holdReason"]
		outboxID, _ := queuedObj["outboxID"].(string)
		if outboxID == "" || queuedObj["status"] != model.OutboxStatusPending || !hasHoldReason || holdVal != "" {
			t.Fatalf("unexpected outbox.send receipt: %s", result)
		}
		detail, err := store.OutboxTaskWithTargets(ctx, outboxID)
		if err != nil {
			t.Fatal(err)
		}
		if len(detail.Targets) != 1 || detail.Targets[0].ChannelID != string(ch.ID) || detail.Targets[0].SessionID != "s" {
			t.Fatalf("queued target mismatch: %+v", detail.Targets)
		}
		if detail.Task.AuthorKind != model.OutboxAuthorChatTurn || detail.Task.AuthorID != "agent-session" {
			t.Fatalf("queued author mismatch: %+v", detail.Task)
		}

		// When Outbox service is nil, outbox.send fails closed instead of falling back to direct send.
		var nilOutboxSend agenttool.Entry
		for _, entry := range outboxFixtureEntries(accounts, tools, sender) {
			if entry.Definition.ID == "outbox.send" {
				nilOutboxSend = entry
			}
		}
		if _, err := nilOutboxSend.Execute(access, agenttool.ResolvedTool{}, sendArguments); !errors.Is(err, errors.ErrUnavailable) {
			t.Fatalf("expected ErrUnavailable when outbox service is nil, got %v", err)
		}
		if len(sender.calls) != 0 {
			t.Fatalf("direct SendMessage must remain unused, got %d calls", len(sender.calls))
		}
	})
}

func (tools *operationTools) GetChannel(context.Context, string) (model.Channel, error) {
	return model.Channel{ChannelType: "mock", AccountID: "test"}, nil
}
