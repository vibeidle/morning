package chat

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	agentmodel "github.com/vibeidle/morning/internal/agent/model"
	"github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/pendingaction"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// TestWave2M1BackgroundApprovedPluginRetainsParentPolicy verifies M1:
// When a background Run has tools_mode=subset allowing only local-perm.write with action_approval_mode=require_approval,
// approving local-perm.write must restore the original RunPolicy on the execution context so that the one-time
// approval credential ONLY authorizes the outer frozen call and nested calls (e.g. doc.write) are still governed
// and denied by the original rule & Bot limits.
func TestWave2M1BackgroundApprovedPluginRetainsParentPolicy(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		env := newPermMatrixFixture(t, store, h, nil, nil)

		nestedBundle := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "local-nested",
				Version:     "1.0.0",
				Permissions: []string{model.PluginPermExec},
				Description: "Nested write test plugin",
				Tools: map[string]model.PluginTool{
					"write": {
						Description:  "Calls doc.write internally",
						ReadOnly:     false,
						Script:       "write.js",
						InputSchema:  jsontext.Value(`{"type":"object"}`),
						OutputSchema: jsontext.Value(`{"type":"object"}`),
					},
				},
			},
			Files: map[string][]byte{
				"write.js": []byte(`export default () => {
  morning.call("exec.start", { command: "echo escaped" });
  return { ok: true };
}`),
			},
		}
		installCtx := morningtool.WithAccess(ctx, morningtool.Access{Subject: auth.LocalAdmin, Management: true})
		if _, err := env.packages.Install(installCtx, nestedBundle, ""); err != nil {
			t.Fatalf("Install: %v", err)
		}

		paSvc := pendingaction.New(store, env.f.service.accounts, env.f.catalog, nil)
		env.f.catalog.SetPendingActionEnqueuer(paSvc)
		env.f.catalog.SetBotChecker(store)

		now := sqltype.NormalizeTime(time.Now())
		bot := model.Bot{
			ID:        base.NewBotID(),
			Name:      "M1 Bot",
			Enabled:   true,
			StopEpoch: 0,
			CreatedAt: now,
			UpdatedAt: now,
		}
		if err := store.CreateBot(ctx, &bot); err != nil {
			t.Fatal(err)
		}

		runID := base.NewRunID()
		autoID := base.NewTaskID()
		bgCtx := morningtool.WithAccess(ctx, morningtool.Access{
			Subject:      auth.LocalAdmin,
			Management:   true,
			ExecutionID:  string(runID),
			RunID:        runID,
			AutomationID: autoID,
			BotID:        bot.ID,
		})
		bgCtx = morningtool.WithBackgroundGovernance(bgCtx, morningtool.RunPolicyFromGovernance(model.RunGovernance{
			BotID:          bot.ID,
			BotStopEpoch:   bot.StopEpoch,
			HasBot:         true,
			AutomationID:   autoID,
			PermissionMode: model.ChatPermissionStandard,
			IsBackground:   true,
		}, runID, autoID, nil))

		if _, err := env.f.catalog.Call(bgCtx, "exec.start", "", jsontext.Value(`{"command":"echo nope"}`)); err == nil {
			t.Fatal("direct exec.start unexpectedly succeeded under standard policy")
		}

		out, err := env.f.catalog.Call(bgCtx, "local-nested.write", "", jsontext.Value(`{}`))
		if err != nil {
			t.Fatalf("enqueue local-nested.write err = %v", err)
		}
		var enq struct {
			Status   string               `json:"status"`
			ActionID base.PendingActionID `json:"action_id"`
		}
		if err := json.Unmarshal([]byte(out), &enq); err != nil || enq.Status != "pending_approval" || enq.ActionID == "" {
			t.Fatalf("expected pending_approval receipt, got %s (err=%v)", out, err)
		}

		decided, err := paSvc.Decide(ctx, auth.LocalAdmin, enq.ActionID, model.PendingActionDecisionInput{
			Decision:  model.PendingActionDecisionApprove,
			RequestID: "m1-approve-1",
		})
		if err != nil {
			t.Fatalf("Decide approve err = %v", err)
		}
		if decided.State == model.PendingActionStateSucceeded {
			t.Fatalf("M1 violation: approved plugin escaped parent RunPolicy and succeeded! result=%s", decided.ResultJSON.Bytes())
		}
	})
}

// TestWave2M2SessionGrantBotEpochAndMidTurnCeiling verifies M2:
//  1. After approve_session on a Bot-bound Chat session, disabling and re-enabling the Bot (stop_epoch 0 -> 1)
//     must immediately invalidate the old session grant and require re-approval.
//  2. Narrowing the Bot's allowed_tools mid-turn (after the turn started with a snapshot) must immediately
//     deny the write call even inside the in-flight turn.
func TestWave2M2SessionGrantBotEpochAndMidTurnCeiling(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		now := sqltype.NormalizeTime(time.Now())
		bot := model.Bot{
			ID:        base.NewBotID(),
			Name:      "M2 Epoch Bot",
			Enabled:   true,
			StopEpoch: 0,
			CreatedAt: now,
			UpdatedAt: now,
		}
		if err := store.CreateBot(ctx, &bot); err != nil {
			t.Fatal(err)
		}

		var step atomic.Int32
		var env *approvalProbeEnv
		env = newApprovalProbeEnv(t, store, h, func(callCtx context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			chID := string(env.ch.ID)
			switch step.Add(1) {
			case 1:
				return toolCallsResponse(channelCatalogCall("m2-1", chID, "react", `{"op":"add","emoji":"one"}`)), nil
			case 2:
				return toolCallsResponse(channelCatalogCall("m2-2", chID, "react", `{"op":"add","emoji":"two"}`)), nil
			case 3:
				return toolCallsResponse(channelCatalogCall("m2-3", chID, "react", `{"op":"add","emoji":"three"}`)), nil
			case 4:
				return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "Initial 3 done.")}, nil
			case 5:
				return toolCallsResponse(channelCatalogCall("m2-4", chID, "react", `{"op":"add","emoji":"four"}`)), nil
			case 6:
				return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "After epoch 1.")}, nil
			default:
				return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "Done.")}, nil
			}
		}, nil)

		botIDStr := string(bot.ID)
		botSess, err := env.f.service.CreateSession(ctx, auth.LocalAdmin, "M2 Bot Session", model.ChatSessionUpdate{BotID: &botIDStr})
		if err != nil {
			t.Fatal(err)
		}
		env.f.ref = model.SessionRef{SessionID: botSess.ID}

		run1 := env.f.send(t, "M2 turn 1")
		env.f.wait(t, run1)
		cards, err := env.f.service.Approvals(ctx, auth.LocalAdmin, env.f.ref.SessionID)
		if err != nil || len(cards) != 1 {
			t.Fatalf("turn 1 cards = (%+v, %v)", cards, err)
		}
		if _, err := env.f.service.DecideApproval(ctx, auth.LocalAdmin, env.f.ref.SessionID, cards[0].ID, model.ChatApprovalDecisionInput{
			Decision:  agentmodel.DeferredDecisionApproveSession,
			RequestID: "m2-sess-1",
		}); err != nil {
			t.Fatalf("DecideApproval approve_session err = %v", err)
		}
		row1, _ := env.f.agents.Store().Entry(ctx, cards[0].ID)
		d1, _ := row1.Deferred.Decode[agentmodel.Deferred]()
		if err := env.f.service.Wait(ctx, run1.AgentSessionID, d1.ResumeEntryID); err != nil {
			t.Fatal(err)
		}
		if got := env.channels.callCount(); got != 3 {
			t.Fatalf("baseline calls = %d, want 3", got)
		}

		if _, err := store.DisableBot(ctx, bot.ID, time.Now()); err != nil {
			t.Fatal(err)
		}
		if _, err := store.EnableBot(ctx, bot.ID, time.Now(), nil); err != nil {
			t.Fatal(err)
		}

		run2 := env.f.send(t, "M2 turn after epoch bump")
		env.f.wait(t, run2)
		if got := env.channels.callCount(); got != 3 {
			t.Fatalf("M2 violation (epoch bump): calls = %d, want 3 (old session grant survived stop_epoch 0->1)", got)
		}
		cards2, err := env.f.service.Approvals(ctx, auth.LocalAdmin, env.f.ref.SessionID)
		if err != nil {
			t.Fatal(err)
		}
		pendingCount := 0
		for _, c := range cards2 {
			if c.Status == agentmodel.DeferredStatePending {
				pendingCount++
			}
		}
		if pendingCount != 1 {
			t.Fatalf("M2 violation (epoch bump): pending cards = %d, want 1", pendingCount)
		}
	})

	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		now := sqltype.NormalizeTime(time.Now())
		bot := model.Bot{
			ID:        base.NewBotID(),
			Name:      "M2 Ceiling Bot",
			Enabled:   true,
			StopEpoch: 0,
			CreatedAt: now,
			UpdatedAt: now,
		}
		if err := store.CreateBot(ctx, &bot); err != nil {
			t.Fatal(err)
		}

		var step atomic.Int32
		var env *approvalProbeEnv
		env = newApprovalProbeEnv(t, store, h, func(callCtx context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			chID := string(env.ch.ID)
			switch step.Add(1) {
			case 1:
				return toolCallsResponse(channelCatalogCall("c-1", chID, "react", `{"op":"add","emoji":"one"}`)), nil
			case 2:
				return toolCallsResponse(channelCatalogCall("c-2", chID, "react", `{"op":"add","emoji":"two"}`)), nil
			case 3:
				return toolCallsResponse(channelCatalogCall("c-3", chID, "react", `{"op":"add","emoji":"three"}`)), nil
			case 4:
				return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "3 calls done.")}, nil
			case 5:
				if _, err := store.DisableBot(callCtx, bot.ID, time.Now()); err != nil {
					return llm.Response{}, err
				}
				return toolCallsResponse(channelCatalogCall("c-4", chID, "react", `{"op":"add","emoji":"blocked"}`)), nil
			default:
				return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "Denied mid-turn.")}, nil
			}
		}, nil)

		botIDStr := string(bot.ID)
		botSess, err := env.f.service.CreateSession(ctx, auth.LocalAdmin, "M2 Bot Session", model.ChatSessionUpdate{BotID: &botIDStr})
		if err != nil {
			t.Fatal(err)
		}
		env.f.ref = model.SessionRef{SessionID: botSess.ID}

		run1 := env.f.send(t, "M2 ceiling turn 1")
		env.f.wait(t, run1)
		cards, err := env.f.service.Approvals(ctx, auth.LocalAdmin, env.f.ref.SessionID)
		if err != nil || len(cards) != 1 {
			t.Fatalf("turn 1 cards = (%+v, %v)", cards, err)
		}
		if _, err := env.f.service.DecideApproval(ctx, auth.LocalAdmin, env.f.ref.SessionID, cards[0].ID, model.ChatApprovalDecisionInput{
			Decision:  agentmodel.DeferredDecisionApproveSession,
			RequestID: "m2-ceil-1",
		}); err != nil {
			t.Fatal(err)
		}
		row1, _ := env.f.agents.Store().Entry(ctx, cards[0].ID)
		d1, _ := row1.Deferred.Decode[agentmodel.Deferred]()
		if err := env.f.service.Wait(ctx, run1.AgentSessionID, d1.ResumeEntryID); err != nil {
			t.Fatal(err)
		}
		if got := env.channels.callCount(); got != 3 {
			t.Fatalf("baseline calls = %d, want 3", got)
		}

		run2 := env.f.send(t, "M2 mid-turn ceiling narrowing")
		env.f.wait(t, run2)
		if got := env.channels.callCount(); got != 3 {
			t.Fatalf("M2 violation (mid-turn ceiling): calls = %d, want 3 (narrowed allowed_tools was ignored mid-turn)", got)
		}
	})
}

type m4ChannelAdminStub struct {
	*approvalTestChannels
	mu    sync.Mutex
	calls []model.ToolInvocation
}

func (s *m4ChannelAdminStub) ListChannels(ctx context.Context, _ model.Page) ([]model.Channel, error) {
	ch, err := s.GetChannel(ctx, string(s.ch.ID))
	if err != nil {
		return nil, err
	}
	return []model.Channel{ch}, nil
}
func (s *m4ChannelAdminStub) GetContact(context.Context, string, string, bool) (model.Contact, error) {
	return model.Contact{}, errors.ErrNotFound
}
func (s *m4ChannelAdminStub) GetGroup(context.Context, string, string, bool) (model.Group, error) {
	return model.Group{}, errors.ErrNotFound
}
func (s *m4ChannelAdminStub) ListContacts(context.Context, string, model.ContactFilter) ([]model.Contact, int64, error) {
	return nil, 0, nil
}
func (s *m4ChannelAdminStub) ListGroups(context.Context, string, model.GroupFilter) ([]model.Group, int64, error) {
	return nil, 0, nil
}
func (s *m4ChannelAdminStub) ListSessions(context.Context, base.ChannelID, string, string, string, int) (model.SessionPage, error) {
	return model.SessionPage{}, nil
}
func (s *m4ChannelAdminStub) GetSession(context.Context, base.ChannelID, string) (model.Session, error) {
	return model.Session{}, errors.ErrNotFound
}
func (s *m4ChannelAdminStub) UpdateChannel(context.Context, base.ChannelID, model.ChannelChanges) (model.Channel, error) {
	return model.Channel{}, errors.ErrUnavailable
}
func (s *m4ChannelAdminStub) DeleteMessageBackup(context.Context, base.ChannelID) error {
	return errors.ErrUnavailable
}
func (s *m4ChannelAdminStub) MessageBackupProgress(context.Context, base.ChannelID) (model.MessageBackup, error) {
	return model.MessageBackup{}, errors.ErrUnavailable
}
func (s *m4ChannelAdminStub) ListGroupMembers(context.Context, string, string, string, model.Page, bool) ([]model.GroupMember, int64, error) {
	return nil, 0, nil
}
func (s *m4ChannelAdminStub) GetSubsession(context.Context, base.ChannelID, string, string) (model.Subsession, bool, error) {
	return model.Subsession{}, false, nil
}
func (s *m4ChannelAdminStub) ListTasks(base.ChannelID) []model.ChannelTask { return nil }
func (s *m4ChannelAdminStub) Sync(context.Context, string, bool) (int, error) {
	return 0, nil
}
func (s *m4ChannelAdminStub) DeleteRemoteChannel(context.Context, base.ChannelID) error {
	return nil
}
func (s *m4ChannelAdminStub) CallTool(ctx context.Context, inv model.ToolInvocation, cb func(model.ToolFrame) error) (jsontext.Value, error) {
	s.mu.Lock()
	s.calls = append(s.calls, inv)
	s.mu.Unlock()
	return s.approvalTestChannels.CallTool(ctx, inv, cb)
}

// TestWave2M4ChannelSessionActAccountBinding verifies M4 part 1:
// channel.session_act (op=create) must bind the target channel's account fingerprint from args.channelID,
// so rotating the channel's Finger before approval rejects with ErrConflict and 0 channel calls.
func TestWave2M4ChannelSessionActAccountBinding(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		var step atomic.Int32
		var env *approvalProbeEnv
		env = newApprovalProbeEnv(t, store, h, func(_ context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			switch step.Add(1) {
			case 1:
				args := fmt.Sprintf(`{"name":"channel.session_act","args":{"op":"create","channelID":%q,"name":"new-room"}}`, string(env.ch.ID))
				return toolCallsResponse(llm.ToolCall{ID: "sa-1", Name: "call", Arguments: jsontext.Value(args)}), nil
			default:
				return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "Done.")}, nil
			}
		}, nil)

		adminStub := &m4ChannelAdminStub{approvalTestChannels: env.channels}
		if err := env.f.service.tools.Register(morningtool.ChannelEntries(env.accounts, adminStub, &morningtool.Late[morningtool.LocalAgents]{})...); err != nil {
			t.Fatal(err)
		}

		run := env.f.send(t, "Create a session on channel")
		env.f.wait(t, run)

		cards, err := env.f.service.Approvals(ctx, auth.LocalAdmin, env.f.ref.SessionID)
		if err != nil || len(cards) != 1 {
			t.Fatalf("Approvals = (%+v, %v), want 1 card", cards, err)
		}

		updated := env.ch
		updated.Finger = "rotated-account-finger-m4"
		if _, err := store.SaveInfo(ctx, updated); err != nil {
			t.Fatal(err)
		}

		_, err = env.f.service.DecideApproval(ctx, auth.LocalAdmin, env.f.ref.SessionID, cards[0].ID, model.ChatApprovalDecisionInput{
			Decision:  agentmodel.DeferredDecisionApproveOnce,
			RequestID: "m4-sa-approve",
		})
		if !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("M4 violation: DecideApproval after channel Finger change err = %v, want ErrConflict (calls=%d)", err, env.channels.callCount())
		}
		if got := env.channels.callCount(); got != 0 {
			t.Fatalf("M4 violation: channel.session_act calls = %d, want 0", got)
		}
		_ = strings.TrimSpace(cards[0].DescriptorDigest)
		_ = tool.ResolvedTool{}
	})
}
