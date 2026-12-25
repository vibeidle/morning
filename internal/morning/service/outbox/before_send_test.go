package outbox

import (
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/channelclient"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	channelservice "github.com/vibeidle/morning/internal/morning/service/channel"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

type beforeSendFunc func(context.Context, model.BeforeSendInput) (model.BeforeSendResult, error)

func (f beforeSendFunc) BeforeSend(ctx context.Context, input model.BeforeSendInput) (model.BeforeSendResult, error) {
	return f(ctx, input)
}

type preNetworkInspectSource struct {
	identity model.Channel
	calls    atomic.Int32
	mu       sync.Mutex
	lastReq  channelclient.SendReq
	onSend   func(ctx context.Context, req channelclient.SendReq)
}

func (s *preNetworkInspectSource) Info(context.Context) (model.Channel, error) {
	return s.identity, nil
}

func (s *preNetworkInspectSource) SendMessage(ctx context.Context, req channelclient.SendReq) (channelclient.SendResp, error) {
	s.calls.Add(1)
	s.mu.Lock()
	s.lastReq = req
	s.mu.Unlock()
	if s.onSend != nil {
		s.onSend(ctx, req)
	}
	return channelclient.SendResp{
		Messages: []channelclient.MessageResp{{
			ID:        "msg_1",
			SessionID: req.SessionID,
			Type:      req.Contents[0].Type,
			Content:   req.Contents[0].Content,
		}},
	}, nil
}

func waitForOutboxTerminal(t *testing.T, store *db.Store, id string) model.OutboxDetail {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		detail, err := store.OutboxTaskWithTargets(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		if model.IsTerminalOutboxStatus(detail.Task.Status) {
			return detail
		}
		time.Sleep(15 * time.Millisecond)
	}
	detail, err := store.OutboxTaskWithTargets(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	t.Fatalf("timed out waiting for outbox %s terminal status; got %+v", id, detail)
	return model.OutboxDetail{}
}

func TestOutboxBeforeSendFreezeBeforeNetworkDenyAndFailureBothBackends(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		t.Cleanup(func() { _ = handle.Close() })
		store := db.New(handle)
		if err := store.Migrate(t.Context()); err != nil {
			t.Fatal(err)
		}

		source := &preNetworkInspectSource{
			identity: model.Channel{ChannelType: "discord", AccountID: "outbox-hook-freeze"},
		}
		manager, err := channelservice.New(2, channelservice.ToolConfig{
			Timeout:        5 * time.Second,
			TimeoutMax:     30 * time.Second,
			RetentionDays:  7,
			RetentionCount: 1000,
		}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = manager.Close() })
		channeltest.Connect(t, manager, source, nil)

		channels, err := manager.ListChannels(t.Context(), model.Page{Limit: 10})
		if err != nil || len(channels) != 1 {
			t.Fatalf("ListChannels = (%+v, %v)", channels, err)
		}
		chID := string(channels[0].ID)

		svc := New(store, manager, 5*time.Second, nil)
		if err := svc.Initialize(t.Context()); err != nil {
			t.Fatal(err)
		}
		svc.Start(t.Context())
		t.Cleanup(func() { _ = svc.Close() })

		const expectedRevision = "a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4e5f6a1b2"
		var (
			seenOutboxID  atomic.Value
			preNetErr     atomic.Value
			preNetChecked atomic.Bool
		)
		manager.SetBeforeSendHook(beforeSendFunc(func(_ context.Context, input model.BeforeSendInput) (model.BeforeSendResult, error) {
			seenOutboxID.Store(input.OutboxID)
			rewritten, marshalErr := json.Marshal([]channelclient.SendContent{{
				Type:    "text",
				Content: "rewritten body",
			}})
			return model.BeforeSendResult{
				Contents:     rewritten,
				Replaced:     true,
				HookRevision: expectedRevision,
			}, marshalErr
		}))
		source.onSend = func(_ context.Context, _ channelclient.SendReq) {
			id, _ := seenOutboxID.Load().(string)
			detail, readErr := store.OutboxTaskWithTargets(t.Context(), id)
			if readErr != nil {
				preNetErr.Store(readErr.Error())
				return
			}
			if len(detail.Targets) != 1 {
				preNetErr.Store("expected 1 target")
				return
			}
			tgt := detail.Targets[0]
			if tgt.Status != model.OutboxTargetStatusRunning {
				preNetErr.Store("expected target still running inside Channel CallTool, got " + tgt.Status)
				return
			}
			if tgt.HookRevision != expectedRevision {
				preNetErr.Store("expected pre-network HookRevision=" + expectedRevision + ", got " + tgt.HookRevision)
				return
			}
			items, decErr := tgt.FinalContents.Decode[[]model.OutboxContentItem]()
			if decErr != nil || len(items) != 1 || items[0].Content != "rewritten body" {
				preNetErr.Store("expected pre-network FinalContents rewritten body, got " + string(tgt.FinalContents.Bytes()))
				return
			}
			preNetChecked.Store(true)
		}

		created1, err := svc.CreateTask(t.Context(), model.OutboxDraft{
			Requested:  model.OutboxRequestedSend,
			AuthorKind: model.OutboxAuthorPrincipal,
			AuthorID:   "local_admin",
			Subject:    "local_admin",
			Authorized: true,
			Targets:    []model.OutboxTarget{{ChannelID: chID, SessionID: "room-rewrite"}},
			Candidates: []model.OutboxCandidateDraft{{Contents: []model.OutboxContentItem{{Type: "text", Content: "original"}}}},
		})
		if err != nil {
			t.Fatal(err)
		}

		detail1 := waitForOutboxTerminal(t, store, created1.ID)
		if detail1.Task.Status != model.OutboxStatusDone || source.calls.Load() != 1 {
			t.Fatalf("rewrite delivery failed: task=%+v calls=%d", detail1.Task, source.calls.Load())
		}
		if errMsg, _ := preNetErr.Load().(string); errMsg != "" {
			t.Fatalf("pre-network DB check failed: %s", errMsg)
		}
		if !preNetChecked.Load() {
			t.Fatalf("expected pre-network DB assertion inside Channel SendMessage to execute")
		}
		if gotID, _ := seenOutboxID.Load().(string); gotID != created1.ID {
			t.Fatalf("outboxID passed to hook = %q, want %q", gotID, created1.ID)
		}
		if len(detail1.Targets) != 1 || detail1.Targets[0].Status != model.OutboxTargetStatusDone {
			t.Fatalf("unexpected target after done: %+v", detail1.Targets)
		}
		if detail1.Targets[0].HookRevision != expectedRevision {
			t.Fatalf("post-done HookRevision = %q, want %q", detail1.Targets[0].HookRevision, expectedRevision)
		}
		postItems, err := detail1.Targets[0].FinalContents.Decode[[]model.OutboxContentItem]()
		if err != nil || len(postItems) != 1 || postItems[0].Content != "rewritten body" {
			t.Fatalf("post-done FinalContents = %s (%v), want rewritten body", string(detail1.Targets[0].FinalContents.Bytes()), err)
		}
		if err := store.FreezeOutboxTarget(t.Context(), created1.ID, 0, sqltype.JSON{}, "rev"); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("FreezeOutboxTarget on done target = %v, want ErrConflict", err)
		}

		source.onSend = nil
		callsBeforeFreezeFail := source.calls.Load()
		manager.SetBeforeSendHook(beforeSendFunc(func(ctx context.Context, input model.BeforeSendInput) (model.BeforeSendResult, error) {
			if _, finishErr := store.FinishOutboxTarget(ctx, model.OutboxTarget{
				OutboxID:  input.OutboxID,
				Position:  0,
				Status:    model.OutboxTargetStatusCanceled,
				ErrorCode: "canceled",
			}); finishErr != nil {
				return model.BeforeSendResult{}, finishErr
			}
			rewritten, marshalErr := json.Marshal([]channelclient.SendContent{{
				Type:    "text",
				Content: "should never be sent",
			}})
			return model.BeforeSendResult{
				Contents:     rewritten,
				Replaced:     true,
				HookRevision: expectedRevision,
			}, marshalErr
		}))
		created2, err := svc.CreateTask(t.Context(), model.OutboxDraft{
			Requested:  model.OutboxRequestedSend,
			AuthorKind: model.OutboxAuthorPrincipal,
			AuthorID:   "local_admin",
			Subject:    "local_admin",
			Authorized: true,
			Targets:    []model.OutboxTarget{{ChannelID: chID, SessionID: "room-freeze-fail"}},
			Candidates: []model.OutboxCandidateDraft{{Contents: []model.OutboxContentItem{{Type: "text", Content: "abort before net"}}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		detail2 := waitForOutboxTerminal(t, store, created2.ID)
		if detail2.Task.Status != model.OutboxStatusCanceled {
			t.Fatalf("expected canceled task after freeze conflict, got %+v", detail2.Task)
		}
		if source.calls.Load() != callsBeforeFreezeFail {
			t.Fatalf("network was touched despite FreezeOutboxTarget failure: calls=%d want %d", source.calls.Load(), callsBeforeFreezeFail)
		}

		manager.SetBeforeSendHook(beforeSendFunc(func(_ context.Context, input model.BeforeSendInput) (model.BeforeSendResult, error) {
			return model.BeforeSendResult{Contents: input.Contents, Replaced: false, HookRevision: expectedRevision}, nil
		}))
		freezeErr := errors.ErrInternal.New("injected freeze failure")
		freezeCtx := model.WithBeforeSendFreeze(t.Context(), func(_ context.Context, _ jsontext.Value, _ string) error {
			return freezeErr
		})
		_, directErr := manager.SendMessage(freezeCtx, model.DirectSend{
			ChannelID:  channels[0].ID,
			SessionID:  "room-direct-freeze-fail",
			Contents:   []model.OutboxContentItem{{Type: "text", Content: "must not hit network"}},
			CallerKind: "direct_send",
			CallerID:   "admin",
		})
		if !errors.Is(directErr, freezeErr) {
			t.Fatalf("expected freeze error from SendMessage, got %v", directErr)
		}
		if source.calls.Load() != callsBeforeFreezeFail {
			t.Fatalf("network was touched despite freeze callback error: calls=%d want %d", source.calls.Load(), callsBeforeFreezeFail)
		}

		callsBeforeDeny := source.calls.Load()
		manager.SetBeforeSendHook(beforeSendFunc(func(_ context.Context, _ model.BeforeSendInput) (model.BeforeSendResult, error) {
			return model.BeforeSendResult{}, model.ErrPluginSendDenied.New("denied by policy-guard: blocked outbound")
		}))
		created3, err := svc.CreateTask(t.Context(), model.OutboxDraft{
			Requested:  model.OutboxRequestedSend,
			AuthorKind: model.OutboxAuthorPrincipal,
			AuthorID:   "local_admin",
			Subject:    "local_admin",
			Authorized: true,
			Targets:    []model.OutboxTarget{{ChannelID: chID, SessionID: "room-deny"}},
			Candidates: []model.OutboxCandidateDraft{{Contents: []model.OutboxContentItem{{Type: "text", Content: "blocked"}}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		detail3 := waitForOutboxTerminal(t, store, created3.ID)
		if detail3.Task.Status != model.OutboxStatusFailed || detail3.Task.FailedCount != 1 {
			t.Fatalf("deny task aggregate = %+v, want status=failed failedCount=1", detail3.Task)
		}
		if len(detail3.Targets) != 1 || detail3.Targets[0].Status != model.OutboxTargetStatusDeniedByPlugin {
			t.Fatalf("deny target = %+v, want denied_by_plugin", detail3.Targets)
		}
		if detail3.Targets[0].ErrorCode != "plugin.denied" || !strings.Contains(detail3.Targets[0].Error, "denied by policy-guard: blocked outbound") {
			t.Fatalf("deny target error = (%q, %q)", detail3.Targets[0].ErrorCode, detail3.Targets[0].Error)
		}
		if source.calls.Load() != callsBeforeDeny {
			t.Fatalf("network must not be touched on plugin deny: calls=%d want %d", source.calls.Load(), callsBeforeDeny)
		}
		filtered, _, err := svc.ListTargets(t.Context(), created3.ID, model.OutboxTargetStatusDeniedByPlugin, model.Page{Limit: 10})
		if err != nil || len(filtered) != 1 || filtered[0].Status != model.OutboxTargetStatusDeniedByPlugin {
			t.Fatalf("ListTargets(denied_by_plugin) = (%+v, %v)", filtered, err)
		}
	})
}
