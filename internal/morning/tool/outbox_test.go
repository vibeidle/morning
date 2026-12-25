package tool

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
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

// outboxEntry retrieves a management tool by ID.
func outboxEntry(t *testing.T, id string, outbox Outbox) agenttool.Entry {
	t.Helper()
	for _, entry := range OutboxEntries(taskTestAccounts{}, outbox, operationChannels{&operationTools{}, &operationSender{}}) {
		if entry.Definition.ID == id {
			return entry
		}
	}
	t.Fatalf("tool %s is not registered", id)
	return agenttool.Entry{}
}

// TestProposeMessageDefaultsToDraft verifies this contract: outbox.draft creates a draft; outbox.act approve moves it to pending.
func TestProposeMessageDefaultsToDraft(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		channel, err := store.EnsureChannel(ctx, "test", "outbox-tools")
		if err != nil {
			t.Fatal(err)
		}
		service := outbox.New(store, nil, time.Second, nil)
		subject := auth.LocalAdmin
		access := WithAccess(ctx, Access{Subject: subject, Management: true, ExecutionID: "agent-session"})
		arguments := `{"to":[{"channelID":"` + string(channel.ID) + `","sessionID":"room"}],"candidates":[{"contents":[{"type":"text","content":"hello"}]}],"reason":"answer the user"}`
		raw, err := outboxEntry(t, "outbox.draft", service).Execute(access, agenttool.ResolvedTool{}, jsontext.Value(arguments))
		if err != nil {
			t.Fatal(err)
		}
		var proposed struct {
			OutboxID   string `json:"outboxID"`
			Status     string `json:"status"`
			HoldReason string `json:"holdReason"`
		}
		if err := json.Unmarshal([]byte(raw), &proposed); err != nil {
			t.Fatal(err)
		}
		if proposed.Status != model.OutboxStatusDraft || proposed.HoldReason != model.OutboxHoldApprovalRequired {
			t.Fatalf("outbox.draft did not create a draft: %s", raw)
		}
		raw, err = outboxEntry(t, "outbox.act", service).Execute(access, agenttool.ResolvedTool{}, jsontext.Value(`{"op":"approve","outboxID":"`+proposed.OutboxID+`","candidate":0}`))
		if err != nil {
			t.Fatal(err)
		}
		var approved struct {
			Status string `json:"status"`
		}
		if err := json.Unmarshal([]byte(raw), &approved); err != nil {
			t.Fatal(err)
		}
		if approved.Status != model.OutboxStatusPending {
			t.Fatalf("approved draft did not become pending: %s", raw)
		}
		detail, err := store.OutboxTaskWithTargets(ctx, proposed.OutboxID)
		if err != nil {
			t.Fatal(err)
		}
		if detail.Task.AuthorKind != model.OutboxAuthorChatTurn || detail.Task.AuthorID != "agent-session" || detail.Task.ApprovedBy != string(subject) || detail.Task.SelectedCandidate == nil || *detail.Task.SelectedCandidate != 0 {
			t.Fatalf("approval audit fields are incomplete: %+v", detail.Task)
		}
		if _, err := outboxEntry(t, "outbox.act", service).Execute(access, agenttool.ResolvedTool{}, jsontext.Value(`{"op":"discard","outboxID":"`+proposed.OutboxID+`"}`)); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("discarding a sent task was not rejected: %v", err)
		}
	})
}

// stubOutbox returns records after drafting, approval, and discard.
type stubOutbox struct{}

func (o *stubOutbox) CreateTask(context.Context, model.OutboxDraft) (*model.Outbox, error) {
	return &model.Outbox{ID: "created", Status: model.OutboxStatusDraft}, nil
}

func (o *stubOutbox) ApproveTask(context.Context, string, model.OutboxApproveInput) (*model.Outbox, error) {
	return &model.Outbox{ID: "approved", Status: model.OutboxStatusPending}, nil
}

func (o *stubOutbox) DiscardTask(context.Context, string) (*model.Outbox, error) {
	return &model.Outbox{ID: "discarded", Status: model.OutboxStatusCanceled}, nil
}

func (o *stubOutbox) GetTaskWithTargets(_ context.Context, id string) (model.OutboxDetail, error) {
	if id == "draft" {
		return model.OutboxDetail{
			Task:       model.Outbox{ID: "draft", Status: model.OutboxStatusDraft, Revision: 1},
			Candidates: []model.OutboxCandidate{{OutboxID: "draft", Position: 0, EditVersion: 1, ContentDigest: "sha256:stub"}},
		}, nil
	}
	return model.OutboxDetail{}, errors.ErrNotFound
}

func (o *stubOutbox) ListTasks(context.Context, model.OutboxFilter) ([]model.Outbox, int64, error) {
	return nil, 0, nil
}

func (o *stubOutbox) CancelTask(context.Context, string) (int64, *model.Outbox, error) {
	return 0, nil, errors.ErrNotFound
}

func (o *stubOutbox) RetryTask(context.Context, string) (*model.Outbox, error) {
	return nil, errors.ErrNotFound
}

func (o *stubOutbox) AddCandidate(context.Context, string, []model.OutboxContentItem, string, string, string) (*model.OutboxCandidate, error) {
	return nil, errors.ErrNotFound
}

func (o *stubOutbox) UpdateScheduledTask(context.Context, string, *time.Time, *string) error {
	return errors.ErrNotFound
}

func (o *stubOutbox) ResolveTask(context.Context, string, model.OutboxResolveInput) (model.OutboxResolveResult, error) {
	return model.OutboxResolveResult{}, errors.ErrNotFound
}

// Incoming Entity identities and nonmanagement callers cannot use management Outbox tools.
func TestOutboxToolsRequireBuiltinManagement(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	type call struct{ name, tool, args string }
	calls := []call{
		{"draft", "outbox.draft", `{"to":[{"channelID":"` + string(base.NewChannelID()) + `","sessionID":"room"}],"candidates":[{"contents":[{"type":"text","content":"hi"}]}],"reason":"answer"}`},
		{"approve", "outbox.act", `{"op":"approve","outboxID":"draft","candidate":0}`},
		{"discard", "outbox.act", `{"op":"discard","outboxID":"draft"}`},
	}
	outbox := &stubOutbox{}

	external := WithAccess(ctx, Access{Management: true, ExecutionID: "agent-session"})
	for _, c := range calls {
		if _, err := outboxEntry(t, c.tool, outbox).Execute(external, agenttool.ResolvedTool{}, jsontext.Value(c.args)); !errors.Is(err, errors.ErrUnauthenticated) {
			t.Fatalf("empty subject was allowed to %s: %v", c.name, err)
		}
	}

	builtin := WithAccess(ctx, Access{Subject: auth.LocalAdmin, Management: true, ExecutionID: "agent-session"})
	for i, tc := range []struct{ id, status string }{
		{"created", model.OutboxStatusDraft},
		{"approved", model.OutboxStatusPending},
		{"discarded", model.OutboxStatusCanceled},
	} {
		c := calls[i]
		raw, err := outboxEntry(t, c.tool, outbox).Execute(builtin, agenttool.ResolvedTool{}, jsontext.Value(c.args))
		if err != nil {
			t.Fatalf("built-in management chat could not %s: %v", c.name, err)
		}
		var result struct {
			OutboxID string `json:"outboxID"`
			Status   string `json:"status"`
		}
		if err := json.Unmarshal([]byte(raw), &result); err != nil || result.OutboxID != tc.id || result.Status != tc.status {
			t.Fatalf("%s result = %s, err=%v", c.name, raw, err)
		}
	}
	if _, err := outboxEntry(t, "outbox.draft", outbox).Execute(WithAccess(ctx, Access{Subject: auth.LocalAdmin}), agenttool.ResolvedTool{}, jsontext.Value(calls[0].args)); !errors.Is(err, errors.ErrPermissionDenied) {
		t.Fatalf("non-management execution was allowed to propose: %v", err)
	}
}

func TestOutboxRunAttributionCreateAppendAndActGuard(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		ch, err := store.EnsureChannel(ctx, "discord", "dc-run-attr")
		if err != nil {
			t.Fatal(err)
		}
		svc := outbox.New(store, nil, time.Second, nil)
		runID := base.NewRunID()
		autoID := base.NewTaskID()
		botID := base.NewBotID()
		snapTime := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
		runAccess := WithAccess(ctx, Access{
			Subject:      auth.LocalAdmin,
			Management:   true,
			ExecutionID:  string(runID),
			RunID:        runID,
			AutomationID: autoID,
			BotID:        botID,
			Trigger:      model.OutboxTrigger{ChannelID: string(ch.ID), SessionID: "room-run", MessageID: "msg-1"},
			TriggerSnapshot: &model.OutboxTriggerSnapshot{
				SenderName: "Alice",
				Time:       snapTime,
				Preview:    "Need update",
			},
		})

		draftEntry := outboxEntry(t, "outbox.draft", svc)
		raw, err := draftEntry.Execute(runAccess, agenttool.ResolvedTool{}, jsontext.Value(`{"to":[{"channelID":"`+string(ch.ID)+`","sessionID":"room-run"}],"candidates":[{"contents":[{"type":"text","content":"Run reply v1"}]}],"reason":"reply to trigger"}`))
		if err != nil {
			t.Fatalf("outbox.draft create failed: %v", err)
		}
		var created struct {
			OutboxID string `json:"outboxID"`
		}
		if err := json.Unmarshal([]byte(raw), &created); err != nil || created.OutboxID == "" {
			t.Fatalf("parse created draft %q: %v", raw, err)
		}
		detail, err := store.OutboxTaskWithTargets(ctx, created.OutboxID)
		if err != nil {
			t.Fatal(err)
		}
		if detail.Task.AuthorKind != model.OutboxAuthorRun || detail.Task.AuthorID != string(runID) || detail.Task.RunID != string(runID) || detail.Task.AutomationID != string(autoID) || detail.Task.BotID != string(botID) {
			t.Fatalf("create attribution mismatch: %+v", detail.Task)
		}
		if detail.Task.TriggerChannelID != string(ch.ID) || detail.Task.TriggerSessionID != "room-run" || detail.Task.TriggerMessageID != "msg-1" {
			t.Fatalf("trigger mismatch: %+v", detail.Task)
		}
		snap, err := detail.Task.TriggerSnapshot.Decode[model.OutboxTriggerSnapshot]()
		if err != nil || snap.SenderName != "Alice" || snap.Preview != "Need update" {
			t.Fatalf("trigger snapshot mismatch: %+v err=%v", snap, err)
		}

		if _, err := draftEntry.Execute(runAccess, agenttool.ResolvedTool{}, jsontext.Value(`{"outboxID":"`+created.OutboxID+`","text":"Run reply v2"}`)); err != nil {
			t.Fatalf("outbox.draft append failed: %v", err)
		}
		detail, err = store.OutboxTaskWithTargets(ctx, created.OutboxID)
		if err != nil {
			t.Fatal(err)
		}
		if len(detail.Candidates) != 2 || detail.Candidates[1].AuthorKind != model.OutboxAuthorRun || detail.Candidates[1].AuthorID != string(runID) {
			t.Fatalf("append candidate attribution mismatch: %+v", detail.Candidates)
		}

		actEntry := outboxEntry(t, "outbox.act", svc)
		if _, err := actEntry.Execute(runAccess, agenttool.ResolvedTool{}, jsontext.Value(`{"op":"approve","outboxID":"`+created.OutboxID+`","candidate":0}`)); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("expected ErrPermissionDenied for background run approve, got %v", err)
		}
		if _, err := actEntry.Execute(runAccess, agenttool.ResolvedTool{}, jsontext.Value(`{"op":"retry","outboxID":"`+created.OutboxID+`"}`)); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("expected ErrPermissionDenied for background run retry, got %v", err)
		}
	})
}
