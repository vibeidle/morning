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
	morningmcp "github.com/vibeidle/morning/internal/morning/mcp"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/outbox"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// receiptChannels serves Channel lookups from a message fixture; it never calls or sends.
type receiptChannels struct{ *senderMessages }

func (receiptChannels) SearchTools(context.Context, base.ChannelID, string) ([]model.ChannelTool, error) {
	return nil, nil
}
func (receiptChannels) ToolTimeoutMax() time.Duration { return time.Minute }
func (receiptChannels) CallTool(context.Context, model.ToolInvocation, func(model.ToolFrame) error) (jsontext.Value, error) {
	return nil, errors.ErrUnavailable
}
func (receiptChannels) SendMessage(context.Context, model.DirectSend) (jsontext.Value, error) {
	return nil, errors.ErrUnavailable
}

func TestOutboxReceiptRequiresEveryTargetReadAndRetainsActualState(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		channel, err := store.EnsureChannel(t.Context(), "test", "fictional-receipt")
		if err != nil {
			t.Fatal(err)
		}
		service := outbox.New(store, nil, time.Second, nil)
		task, err := service.CreateTask(t.Context(), model.OutboxDraft{Targets: []model.OutboxTarget{{ChannelID: string(channel.ID), SessionID: "X"}, {ChannelID: string(channel.ID), SessionID: "Y"}}, Candidates: []model.OutboxCandidateDraft{{Contents: []model.OutboxContentItem{{Type: "text", Content: "private candidate body"}}}}, Requested: model.OutboxRequestedDraft, AuthorKind: model.OutboxAuthorPrincipal, AuthorID: "fixture", Reason: "fictional receipt"})
		if err != nil {
			t.Fatal(err)
		}
		accounts := &testAccounts{user: auth.Principal{Subject: "key", Kind: auth.APIKey, APIKeyID: "key", ChannelPermissions: []base.ChannelPermission{{ChannelID: string(channel.ID), ReadOnly: true}}}}
		op := entryByID(t, OutboxEntries(accounts, service, receiptChannels{&senderMessages{channel: channel}}), "outbox.list")
		input := jsontext.Value(`{"outboxID":"` + task.ID + `"}`)
		sessions := []model.SessionRef{{ChannelID: channel.ID, SessionID: "X"}, {ChannelID: channel.ID, SessionID: "Y"}}
		ctx := WithAccess(t.Context(), Access{Subject: "key", Sessions: sessions})
		call := func() string {
			t.Helper()
			raw, err := op.Execute(ctx, agenttool.ResolvedTool{}, input)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(raw, "private candidate body") {
				t.Fatal("candidate leaked")
			}
			return raw
		}
		raw := call()
		var receipt struct {
			Status  string `json:"status"`
			Targets []struct {
				Status      string   `json:"status"`
				MessageRefs []string `json:"messageRefs"`
				Unknown     bool     `json:"unknown"`
			} `json:"targets"`
		}
		if err := json.Unmarshal([]byte(raw), &receipt); err != nil {
			t.Fatal(err)
		}
		if receipt.Status != "draft" || len(receipt.Targets) != 2 || receipt.Targets[0].Status != "pending" || len(receipt.Targets[0].MessageRefs) != 0 {
			t.Fatalf("draft claimed sent: %s", raw)
		}
		confined := WithAccess(t.Context(), Access{Subject: "key", Sessions: sessions[:1]})
		confined = context.WithValue(RuntimeCallContext(confined, base.NewToolCallID()), runtimeKey{}, true)
		if leaked, err := op.Execute(confined, agenttool.ResolvedTool{}, input); !errors.Is(err, errors.ErrPermissionDenied) || leaked != "" {
			t.Fatalf("inaccessible Y receipt leaked: %q %v", leaked, err)
		}
		accounts.user.ChannelPermissions = nil
		if leaked, err := op.Execute(ctx, agenttool.ResolvedTool{}, input); !errors.Is(err, errors.ErrPermissionDenied) || leaked != "" {
			t.Fatalf("revoked target receipt leaked: %q %v", leaked, err)
		}
		accounts.user.ChannelPermissions = []base.ChannelPermission{{ChannelID: string(channel.ID), ReadOnly: true}}
		draftDetail, err := service.GetTaskWithTargets(t.Context(), task.ID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := service.ApproveTask(t.Context(), task.ID, model.OutboxApproveInput{
			ExpectedRevision: draftDetail.Task.Revision,
			RequestID:        "req-receipt-approve-1",
			CandidateIndex:   0,
			CandidateDigest:  draftDetail.Candidates[0].ContentDigest,
			Approver:         "fixture",
		}); err != nil {
			t.Fatal(err)
		}
		target, err := store.ClaimOutboxNext(t.Context(), string(channel.ID))
		if err != nil || target == nil {
			t.Fatalf("claim: %v %v", target, err)
		}
		target.Status = model.OutboxTargetStatusDone
		target.MessageIDs = sqltype.StringList{"actual-message"}
		if _, err := store.FinishOutboxTarget(t.Context(), *target); err != nil {
			t.Fatal(err)
		}
		target, err = store.ClaimOutboxNext(t.Context(), string(channel.ID))
		if err != nil || target == nil {
			t.Fatalf("claim second: %v %v", target, err)
		}
		target.Status = model.OutboxTargetStatusFailed
		target.MessageIDs = sqltype.StringList{"possibly-sent"}
		target.Error = "fictional interrupted result"
		if _, err := store.FinishOutboxTarget(t.Context(), *target); err != nil {
			t.Fatal(err)
		}
		raw = call()
		if err := json.Unmarshal([]byte(raw), &receipt); err != nil {
			t.Fatal(err)
		}
		if receipt.Status != "partial" || receipt.Targets[0].Status != "done" || receipt.Targets[0].Unknown || len(receipt.Targets[0].MessageRefs) != 1 || !strings.HasSuffix(receipt.Targets[0].MessageRefs[0], "/actual-message") || receipt.Targets[1].Status != "failed" || !receipt.Targets[1].Unknown {
			t.Fatalf("completion/unknown fabricated: %s", raw)
		}
	})
}

func TestOutboxReceiptMessageRefsMatchCanonicalMCPURI(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		channel, err := store.EnsureChannel(t.Context(), "test", "fictional-uri")
		if err != nil {
			t.Fatal(err)
		}
		sessionID := "room/12345@group"
		messageID := "msg:42/ok@v1"
		service := outbox.New(store, nil, time.Second, nil)
		task, err := service.CreateTask(t.Context(), model.OutboxDraft{
			Targets:    []model.OutboxTarget{{ChannelID: string(channel.ID), SessionID: sessionID}},
			Candidates: []model.OutboxCandidateDraft{{Contents: []model.OutboxContentItem{{Type: "text", Content: "hi"}}}},
			Requested:  model.OutboxRequestedDraft,
			AuthorKind: model.OutboxAuthorPrincipal,
			AuthorID:   "fixture",
			Reason:     "uri parity",
		})
		if err != nil {
			t.Fatal(err)
		}
		draftDetail, err := service.GetTaskWithTargets(t.Context(), task.ID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := service.ApproveTask(t.Context(), task.ID, model.OutboxApproveInput{
			ExpectedRevision: draftDetail.Task.Revision,
			RequestID:        "req-receipt-approve-1",
			CandidateIndex:   0,
			CandidateDigest:  draftDetail.Candidates[0].ContentDigest,
			Approver:         "fixture",
		}); err != nil {
			t.Fatal(err)
		}
		target, err := store.ClaimOutboxNext(t.Context(), string(channel.ID))
		if err != nil || target == nil {
			t.Fatalf("claim: %v %v", target, err)
		}
		target.Status = model.OutboxTargetStatusDone
		target.MessageIDs = sqltype.StringList{messageID}
		if _, err := store.FinishOutboxTarget(t.Context(), *target); err != nil {
			t.Fatal(err)
		}
		accounts := &testAccounts{user: auth.Principal{Subject: "key", Kind: auth.APIKey, APIKeyID: "key", ChannelPermissions: []base.ChannelPermission{{ChannelID: string(channel.ID), ReadOnly: true}}}}
		op := entryByID(t, OutboxEntries(accounts, service, receiptChannels{&senderMessages{channel: channel}}), "outbox.list")
		ctx := WithAccess(t.Context(), Access{Subject: "key", Sessions: []model.SessionRef{{ChannelID: channel.ID, SessionID: sessionID}}})
		raw, err := op.Execute(ctx, agenttool.ResolvedTool{}, jsontext.Value(`{"outboxID":"`+task.ID+`"}`))
		if err != nil {
			t.Fatal(err)
		}
		var receipt struct {
			Targets []struct {
				MessageRefs []string `json:"messageRefs"`
			} `json:"targets"`
		}
		if err := json.Unmarshal([]byte(raw), &receipt); err != nil {
			t.Fatal(err)
		}
		want := morningmcp.FormatMessageURI(string(channel.ID), sessionID, messageID)
		if len(receipt.Targets) != 1 || len(receipt.Targets[0].MessageRefs) != 1 || receipt.Targets[0].MessageRefs[0] != want {
			t.Fatalf("outbox messageRef = %v, want canonical %q", receipt.Targets, want)
		}
	})
}
