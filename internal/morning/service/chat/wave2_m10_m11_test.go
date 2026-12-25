package chat

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	stderrors "errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	agentmodel "github.com/vibeidle/morning/internal/agent/model"
	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// TestWave2M10ChatSubmessageRedactsSecretArgs verifies M10:
// When a Chat 4A tool approval card is created with a sensitive token argument, BOTH the approval card
// AND all projected Chat submessages (readAllSubmessages) must redact the sensitive token (no plaintext).
func TestWave2M10ChatSubmessageRedactsSecretArgs(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		const synthToken = "secret-m10-chat-tok"
		var step atomic.Int32
		var env *approvalProbeEnv
		env = newApprovalProbeEnv(t, store, h, func(_ context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			chID := string(env.ch.ID)
			switch step.Add(1) {
			case 1:
				return toolCallsResponse(channelCatalogCall("m10-c1", chID, "react", `{"op":"add","emoji":"thumbsup","token":"`+synthToken+`"}`)), nil
			default:
				return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "Done.")}, nil
			}
		}, nil)

		run := env.f.send(t, "React with secret token")
		env.f.wait(t, run)

		cards, err := env.f.service.Approvals(ctx, auth.LocalAdmin, env.f.ref.SessionID)
		if err != nil || len(cards) != 1 {
			t.Fatalf("Approvals = (%+v, %v), want 1 card", cards, err)
		}
		if strings.Contains(string(cards[0].Args), synthToken) || !strings.Contains(string(cards[0].Args), "[REDACTED]") {
			t.Fatalf("approval card did not redact secret token: %s", cards[0].Args)
		}

		subs, err := env.f.service.readAllSubmessages(ctx, env.f.ref.SessionID, cards[0].MessageID)
		if err != nil {
			t.Fatalf("readAllSubmessages err = %v", err)
		}
		if len(subs) == 0 {
			t.Fatal("expected at least one submessage for tool call")
		}
		for _, sub := range subs {
			dataStr := string(sub.Data.Bytes())
			if strings.Contains(dataStr, synthToken) || strings.Contains(sub.Content, synthToken) {
				t.Fatalf("M10 violation: submessage %s exposes plain synthetic token! data=%s content=%s", sub.ID, dataStr, sub.Content)
			}
		}
	})
}

// TestWave2M10ChatDeferredStorageIsolatesSecretAndExecutesOnce verifies M10 for Chat 4A Deferred storage:
//  1. Directly reading agents.Store().Entry(id).Deferred before approval must NOT contain the plaintext token.
//  2. Approving once hydrates the isolated secret, executes downstream accurately once with the original token,
//     and persists only redacted result JSON in Entry.Deferred.
func TestWave2M10ChatDeferredStorageIsolatesSecretAndExecutesOnce(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		const synthToken = "secret-m10-chat-storage-tok-888"
		var step atomic.Int32
		var calls atomic.Int64
		var gotArgs atomic.Value
		var env *approvalProbeEnv
		env = newApprovalProbeEnv(t, store, h, func(_ context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			chID := string(env.ch.ID)
			switch step.Add(1) {
			case 1:
				return toolCallsResponse(channelCatalogCall("m10-st-c1", chID, "react", `{"op":"add","emoji":"thumbsup","token":"`+synthToken+`"}`)), nil
			default:
				return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "Done.")}, nil
			}
		}, func(_ context.Context, inv model.ToolInvocation) (jsontext.Value, error) {
			calls.Add(1)
			gotArgs.Store(string(inv.Arguments))
			return jsontext.Value(`{"ok":true,"token":"` + synthToken + `"}`), nil
		})

		run := env.f.send(t, "React with secret token in storage test")
		env.f.wait(t, run)

		cards, err := env.f.service.Approvals(ctx, auth.LocalAdmin, env.f.ref.SessionID)
		if err != nil || len(cards) != 1 {
			t.Fatalf("Approvals = (%+v, %v), want 1 card", cards, err)
		}

		entryBefore, err := env.f.service.agents.Store().Entry(ctx, cards[0].ID)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(entryBefore.Deferred.Bytes()), synthToken) {
			t.Fatalf("M10 violation: agent_session_entries.deferred contains plaintext token: %s", entryBefore.Deferred.Bytes())
		}

		decided, err := env.f.service.DecideApproval(ctx, auth.LocalAdmin, env.f.ref.SessionID, cards[0].ID, model.ChatApprovalDecisionInput{
			Decision:  agentmodel.DeferredDecisionApproveOnce,
			RequestID: "m10-chat-approve-1",
		})
		if err != nil {
			t.Fatalf("DecideApproval err = %v", err)
		}
		if calls.Load() != 1 {
			t.Fatalf("expected 1 downstream call, got %d", calls.Load())
		}
		received, _ := gotArgs.Load().(string)
		if !strings.Contains(received, synthToken) {
			t.Fatalf("downstream received args = %s, want original token %q", received, synthToken)
		}
		if strings.Contains(string(decided.Result), synthToken) {
			t.Fatalf("M10 violation: decided approval result leaked token: %s", decided.Result)
		}

		entryAfter, err := env.f.service.agents.Store().Entry(ctx, cards[0].ID)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(entryAfter.Deferred.Bytes()), synthToken) {
			t.Fatalf("M10 violation: settled agent_session_entries.deferred contains plaintext token: %s", entryAfter.Deferred.Bytes())
		}
	})
}

// TestWave2M11DispatchingSubmessageNotFailed verifies M11:
// While a Chat 4A tool approval is in dispatching state (after dispatchEntered, before releaseDispatch),
// the tool submessage projected into Chat must show running/awaiting (NOT "failed").
func TestWave2M11DispatchingSubmessageNotFailed(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		dispatchEntered := make(chan struct{})
		releaseDispatch := make(chan struct{})
		var releaseOnce sync.Once
		defer releaseOnce.Do(func() { close(releaseDispatch) })

		var env *approvalProbeEnv
		env = newApprovalProbeEnv(t, store, h, func(_ context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			return toolCallsResponse(channelCatalogCall("m11-call", string(env.ch.ID), "react", `{"op":"add","emoji":"rocket"}`)), nil
		}, func(_ context.Context, _ model.ToolInvocation) (jsontext.Value, error) {
			close(dispatchEntered)
			<-releaseDispatch
			return jsontext.Value(`{"ok":true}`), nil
		})

		run := env.f.send(t, "Trigger approval for M11")
		env.f.wait(t, run)
		cards, err := env.f.service.Approvals(ctx, auth.LocalAdmin, env.f.ref.SessionID)
		if err != nil || len(cards) != 1 {
			t.Fatalf("initial approval cards = (%+v, %v)", cards, err)
		}
		card := cards[0]

		decideDone := make(chan error, 1)
		go func() {
			_, dErr := env.f.service.DecideApproval(ctx, auth.LocalAdmin, env.f.ref.SessionID, card.ID, model.ChatApprovalDecisionInput{
				Decision:  agentmodel.DeferredDecisionApproveOnce,
				RequestID: "m11-disp-1",
			})
			decideDone <- dErr
		}()

		select {
		case <-dispatchEntered:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for dispatchEntered")
		}

		subs, err := env.f.service.readAllSubmessages(ctx, env.f.ref.SessionID, card.MessageID)
		if err != nil {
			t.Fatalf("readAllSubmessages err = %v", err)
		}
		foundTool := false
		for _, sub := range subs {
			if sub.Type == model.SubmessageTypeTool {
				foundTool = true
				if sub.Status == model.MessageStatusFailed {
					t.Errorf("M11 violation: dispatching tool submessage %s has status=%q, want running/awaiting (not failed)", sub.ID, sub.Status)
				}
			}
		}
		if !foundTool {
			t.Errorf("expected tool submessage during dispatching, got %+v", subs)
		}

		releaseOnce.Do(func() { close(releaseDispatch) })
		if err := <-decideDone; err != nil {
			t.Fatalf("DecideApproval err = %v", err)
		}
	})
}

// TestWave2M10ChatCancelFailurePreservesSecretAndAllowsApprove verifies M10 R3:
//  1. Another admin attempting CancelSession gets ErrPermissionDenied; card stays pending and original principal's approve_once executes once with the original synthetic token.
//  2. A DB write failure on agent_session_entries (status=canceled) rolls back; after removing the fault, card stays pending and original principal's approve_once executes once with the original synthetic token.
//  3. A winning CancelSession by the original principal cleans up the isolated approval secret.
func TestWave2M10ChatCancelFailurePreservesSecretAndAllowsApprove(t *testing.T) {
	t.Parallel()

	t.Run("other_admin_denied", func(t *testing.T) {
		t.Parallel()
		dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
			ctx := t.Context()
			const synthToken = "secret-m10-cancel-perm-tok-101"
			var step atomic.Int32
			var calls atomic.Int64
			var gotArgs atomic.Value
			var env *approvalProbeEnv
			env = newApprovalProbeEnv(t, store, h, func(_ context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
				chID := string(env.ch.ID)
				switch step.Add(1) {
				case 1:
					return toolCallsResponse(channelCatalogCall("m10-cp-1", chID, "react", `{"op":"add","emoji":"thumbsup","token":"`+synthToken+`"}`)), nil
				default:
					return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "Done.")}, nil
				}
			}, func(_ context.Context, inv model.ToolInvocation) (jsontext.Value, error) {
				calls.Add(1)
				gotArgs.Store(string(inv.Arguments))
				return jsontext.Value(`{"ok":true}`), nil
			})

			run := env.f.send(t, "React with secret token before other admin cancel")
			env.f.wait(t, run)

			cards, err := env.f.service.Approvals(ctx, auth.LocalAdmin, env.f.ref.SessionID)
			if err != nil || len(cards) != 1 || cards[0].Status != agentmodel.DeferredStatePending {
				t.Fatalf("initial Approvals = (%+v, %v), want 1 pending card", cards, err)
			}

			canceled, cancelErr := env.f.service.CancelSession(ctx, "admin_2", env.f.ref)
			if !errors.Is(cancelErr, errors.ErrPermissionDenied) || canceled {
				t.Fatalf("other admin CancelSession = (%v, %v), want (false, ErrPermissionDenied)", canceled, cancelErr)
			}

			stillPending, err := env.f.service.Approvals(ctx, auth.LocalAdmin, env.f.ref.SessionID)
			if err != nil || len(stillPending) != 1 || stillPending[0].Status != agentmodel.DeferredStatePending {
				t.Fatalf("Approvals after denied cancel = (%+v, %v), want 1 pending card", stillPending, err)
			}

			decided, err := env.f.service.DecideApproval(ctx, auth.LocalAdmin, env.f.ref.SessionID, cards[0].ID, model.ChatApprovalDecisionInput{
				Decision:  agentmodel.DeferredDecisionApproveOnce,
				RequestID: "m10-cancel-perm-approve-1",
			})
			if err != nil {
				t.Fatalf("M10 violation: DecideApproval after denied cancel failed: %v", err)
			}
			if decided.Status != agentmodel.DeferredStateAnswered {
				t.Fatalf("decided.Status = %q, want answered", decided.Status)
			}
			if calls.Load() != 1 {
				t.Fatalf("expected 1 downstream call, got %d", calls.Load())
			}
			received, _ := gotArgs.Load().(string)
			if !strings.Contains(received, synthToken) {
				t.Fatalf("downstream received args = %s, want original token %q", received, synthToken)
			}
		})
	})

	t.Run("db_write_failure_preserves_secret", func(t *testing.T) {
		t.Parallel()
		dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
			ctx := t.Context()
			const synthToken = "secret-m10-cancel-dbfail-tok-202"
			var step atomic.Int32
			var calls atomic.Int64
			var gotArgs atomic.Value
			var env *approvalProbeEnv
			env = newApprovalProbeEnv(t, store, h, func(_ context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
				chID := string(env.ch.ID)
				switch step.Add(1) {
				case 1:
					return toolCallsResponse(channelCatalogCall("m10-cf-1", chID, "react", `{"op":"add","emoji":"thumbsup","token":"`+synthToken+`"}`)), nil
				default:
					return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "Done.")}, nil
				}
			}, func(_ context.Context, inv model.ToolInvocation) (jsontext.Value, error) {
				calls.Add(1)
				gotArgs.Store(string(inv.Arguments))
				return jsontext.Value(`{"ok":true}`), nil
			})

			run := env.f.send(t, "React with secret token before DB write failure on cancel")
			env.f.wait(t, run)

			cards, err := env.f.service.Approvals(ctx, auth.LocalAdmin, env.f.ref.SessionID)
			if err != nil || len(cards) != 1 || cards[0].Status != agentmodel.DeferredStatePending {
				t.Fatalf("initial Approvals = (%+v, %v), want 1 pending card", cards, err)
			}

			const cbName = "test:m10_fail_cancel_entry_update"
			injectErr := stderrors.New("injected agent_session_entries canceled write failure")
			injected := false
			if err := h.Write().Callback().Update().Before("gorm:update").Register(cbName, func(tx *gorm.DB) {
				if tx.Statement == nil || tx.Statement.Table != "agent_session_entries" {
					return
				}
				if m, ok := tx.Statement.Dest.(map[string]any); ok && m["status"] == agentmodel.DeferredStateCanceled {
					injected = true
					_ = tx.AddError(injectErr)
				}
			}); err != nil {
				t.Fatal(err)
			}

			canceled, cancelErr := env.f.service.CancelSession(ctx, auth.LocalAdmin, env.f.ref)
			_ = h.Write().Callback().Update().Remove(cbName)
			if !injected {
				t.Fatal("test setup bug: GORM callback did not intercept agent_session_entries canceled update")
			}
			if cancelErr == nil || canceled {
				t.Fatalf("CancelSession with injected DB failure = (%v, %v), want (false, non-nil error)", canceled, cancelErr)
			}

			stillPending, err := env.f.service.Approvals(ctx, auth.LocalAdmin, env.f.ref.SessionID)
			if err != nil || len(stillPending) != 1 || stillPending[0].Status != agentmodel.DeferredStatePending {
				t.Fatalf("Approvals after failed cancel = (%+v, %v), want 1 pending card", stillPending, err)
			}

			decided, err := env.f.service.DecideApproval(ctx, auth.LocalAdmin, env.f.ref.SessionID, cards[0].ID, model.ChatApprovalDecisionInput{
				Decision:  agentmodel.DeferredDecisionApproveOnce,
				RequestID: "m10-cancel-dbfail-approve-1",
			})
			if err != nil {
				t.Fatalf("M10 violation: DecideApproval after failed cancel errored: %v", err)
			}
			if decided.Status != agentmodel.DeferredStateAnswered {
				t.Fatalf("decided.Status = %q, want answered", decided.Status)
			}
			if calls.Load() != 1 {
				t.Fatalf("expected 1 downstream call, got %d", calls.Load())
			}
			received, _ := gotArgs.Load().(string)
			if !strings.Contains(received, synthToken) {
				t.Fatalf("downstream received args = %s, want original token %q", received, synthToken)
			}
		})
	})

	t.Run("successful_cancel_deletes_secret", func(t *testing.T) {
		t.Parallel()
		dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
			ctx := t.Context()
			const synthToken = "secret-m10-cancel-ok-tok-303"
			var step atomic.Int32
			var env *approvalProbeEnv
			env = newApprovalProbeEnv(t, store, h, func(_ context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
				chID := string(env.ch.ID)
				switch step.Add(1) {
				case 1:
					return toolCallsResponse(channelCatalogCall("m10-co-1", chID, "react", `{"op":"add","emoji":"thumbsup","token":"`+synthToken+`"}`)), nil
				default:
					return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "Done.")}, nil
				}
			}, nil)

			run := env.f.send(t, "React with secret token before successful cancel")
			env.f.wait(t, run)

			cards, err := env.f.service.Approvals(ctx, auth.LocalAdmin, env.f.ref.SessionID)
			if err != nil || len(cards) != 1 {
				t.Fatalf("initial Approvals = (%+v, %v), want 1 card", cards, err)
			}
			entryBefore, err := env.f.service.agents.Store().Entry(ctx, cards[0].ID)
			if err != nil {
				t.Fatal(err)
			}
			dBefore, err := entryBefore.Deferred.Decode[agentmodel.Deferred]()
			if err != nil {
				t.Fatal(err)
			}
			var in model.ChatApprovalInput
			if err := json.Unmarshal(dBefore.Input, &in); err != nil || in.SecretRef == "" {
				t.Fatalf("expected non-empty SecretRef before cancel, got %q (err=%v)", in.SecretRef, err)
			}
			if _, err := store.GetApprovalSecret(ctx, in.SecretRef); err != nil {
				t.Fatalf("GetApprovalSecret before cancel err = %v", err)
			}

			canceled, cancelErr := env.f.service.CancelSession(ctx, auth.LocalAdmin, env.f.ref)
			if cancelErr != nil || !canceled {
				t.Fatalf("CancelSession = (%v, %v), want (true, nil)", canceled, cancelErr)
			}
			if _, err := store.GetApprovalSecret(ctx, in.SecretRef); !errors.Is(err, errors.ErrNotFound) {
				t.Fatalf("GetApprovalSecret after winning cancel err = %v, want ErrNotFound", err)
			}
		})
	})
}

// TestWave2M15ChatApprovalFallbackRedactsOverflowNumericAndKnownSecrets verifies M15 R4 on the sibling
// Chat approval receipt path: when a tool returns JSON exceeding SQL numeric range (1e131072) with a
// sensitive token, SettleDispatched succeeds via a redacted structured fallback without leaking the token.
func TestWave2M15ChatApprovalFallbackRedactsOverflowNumericAndKnownSecrets(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		const argSecret = "synth-r4-chat-arg-tok"
		const respSecret = "synth-r4-chat-resp-tok"
		var step atomic.Int32
		var calls atomic.Int64
		var env *approvalProbeEnv
		env = newApprovalProbeEnv(t, store, h, func(_ context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			chID := string(env.ch.ID)
			switch step.Add(1) {
			case 1:
				return toolCallsResponse(channelCatalogCall("m15-chat-c1", chID, "react", `{"op":"add","emoji":"thumbsup","token":"`+argSecret+`"}`)), nil
			default:
				return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "Done.")}, nil
			}
		}, func(_ context.Context, _ model.ToolInvocation) (jsontext.Value, error) {
			calls.Add(1)
			return jsontext.Value(`[{"id":1e131072,"token":"` + respSecret + `","note":"` + argSecret + `"}]`), nil
		})

		run := env.f.send(t, "React returning out-of-range numeric JSON with token")
		env.f.wait(t, run)

		cards, err := env.f.service.Approvals(ctx, auth.LocalAdmin, env.f.ref.SessionID)
		if err != nil || len(cards) != 1 {
			t.Fatalf("Approvals = (%+v, %v), want 1 card", cards, err)
		}

		decided, err := env.f.service.DecideApproval(ctx, auth.LocalAdmin, env.f.ref.SessionID, cards[0].ID, model.ChatApprovalDecisionInput{
			Decision:  agentmodel.DeferredDecisionApproveOnce,
			RequestID: "m15-chat-r4-approve-1",
		})
		if err != nil {
			t.Fatalf("DecideApproval err = %v", err)
		}
		if decided.Status != agentmodel.DeferredStateAnswered {
			t.Fatalf("decided status = %q, want answered", decided.Status)
		}
		if calls.Load() != 1 {
			t.Fatalf("downstream calls = %d, want 1", calls.Load())
		}
		if strings.Contains(string(decided.Result), respSecret) || strings.Contains(string(decided.Result), argSecret) || !strings.Contains(string(decided.Result), "[REDACTED]") {
			t.Fatalf("M15 R4 chat violation: decided.Result leaked secret: %s", decided.Result)
		}

		entryAfter, err := env.f.service.agents.Store().Entry(ctx, cards[0].ID)
		if err != nil {
			t.Fatal(err)
		}
		deferredStr := string(entryAfter.Deferred.Bytes())
		if strings.Contains(deferredStr, respSecret) || strings.Contains(deferredStr, argSecret) || !strings.Contains(deferredStr, "[REDACTED]") {
			t.Fatalf("M15 R4 chat violation: stored Deferred leaked secret: %s", deferredStr)
		}
	})
}

// TestWave2M15ChatApprovalBinaryAndNULNonJSONReceiptRedacted verifies M15 R5 on the sibling
// Chat approval receipt path: non-JSON outputs containing raw NUL bytes (UTF-16LE without BOM or
// NUL-delimited octet-stream) MUST settle to a zero-plaintext structured receipt across DecideApproval,
// same-key replay, and persisted Entry.Deferred while executing downstream exactly once.
func TestWave2M15ChatApprovalBinaryAndNULNonJSONReceiptRedacted(t *testing.T) {
	t.Parallel()
	const wantReceipt = `{"binary":true,"redacted":true,"status":"succeeded"}`
	cases := []struct {
		name        string
		rawOut      string
		secret      string
		markInvalid bool
	}{
		{
			name:   "utf16le_no_bom",
			rawOut: "t\x00o\x00k\x00e\x00n\x00=\x00s\x00y\x00n\x00t\x00h\x00-\x00r\x004\x00",
			secret: "synth-r4",
		},
		{
			name:   "octet_stream_nul",
			rawOut: "status=ok\x00token=synth-r4\x00",
			secret: "synth-r4",
		},
		{
			name:   "raw_invalid_utf8_json_object",
			rawOut: "{\"message\":\"caf\xe9 token=synth-r6\"}",
			secret: "synth-r6",
		},
		{
			name:   "raw_invalid_utf8_json_key",
			rawOut: "{\"to\xe9ken\":\"synth-r6\"}",
			secret: "synth-r6",
		},
		{
			name:        "marked_invalid_encoding_json_object",
			rawOut:      "{\"message\":\"caf\ufffd token=synth-r6\"}",
			secret:      "synth-r6",
			markInvalid: true,
		},
		{
			name:        "marked_invalid_encoding_json_key",
			rawOut:      "{\"to\ufffdken\":\"synth-r6\"}",
			secret:      "synth-r6",
			markInvalid: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
				ctx := t.Context()
				var step atomic.Int32
				var calls atomic.Int64
				var env *approvalProbeEnv
				env = newApprovalProbeEnv(t, store, h, func(_ context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
					chID := string(env.ch.ID)
					switch step.Add(1) {
					case 1:
						return toolCallsResponse(channelCatalogCall("m15-r5-chat-"+tc.name, chID, "react", `{"op":"add","emoji":"thumbsup"}`)), nil
					default:
						return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "Done.")}, nil
					}
				}, func(callCtx context.Context, _ model.ToolInvocation) (jsontext.Value, error) {
					calls.Add(1)
					if tc.markInvalid {
						agenttool.MarkInvalidEncoding(callCtx)
					}
					return jsontext.Value(tc.rawOut), nil
				})

				run := env.f.send(t, "React returning NUL non-JSON payload")
				env.f.wait(t, run)

				cards, err := env.f.service.Approvals(ctx, auth.LocalAdmin, env.f.ref.SessionID)
				if err != nil || len(cards) != 1 {
					t.Fatalf("Approvals = (%+v, %v), want 1 card", cards, err)
				}

				decIn := model.ChatApprovalDecisionInput{
					Decision:  agentmodel.DeferredDecisionApproveOnce,
					RequestID: "m15-chat-r5-approve-" + tc.name,
				}
				decided, err := env.f.service.DecideApproval(ctx, auth.LocalAdmin, env.f.ref.SessionID, cards[0].ID, decIn)
				if err != nil {
					t.Fatalf("DecideApproval err = %v", err)
				}
				replayed, err := env.f.service.DecideApproval(ctx, auth.LocalAdmin, env.f.ref.SessionID, cards[0].ID, decIn)
				if err != nil {
					t.Fatalf("Replay DecideApproval err = %v", err)
				}
				if calls.Load() != 1 {
					t.Fatalf("downstream calls = %d, want 1", calls.Load())
				}
				for label, card := range map[string]model.ChatApproval{
					"DecideApproval": decided,
					"Replay":         replayed,
				} {
					if card.Status != agentmodel.DeferredStateAnswered {
						t.Fatalf("%s status = %q, want answered", label, card.Status)
					}
					if strings.Contains(string(card.Result), tc.secret) || string(card.Result) != wantReceipt {
						t.Fatalf("M15 R5 chat violation: %s Result = %s, want %s without %q", label, card.Result, wantReceipt, tc.secret)
					}
				}

				entryAfter, err := env.f.service.agents.Store().Entry(ctx, cards[0].ID)
				if err != nil {
					t.Fatal(err)
				}
				deferredStr := string(entryAfter.Deferred.Bytes())
				if strings.Contains(deferredStr, tc.secret) || !strings.Contains(deferredStr, `"binary":true`) || !strings.Contains(deferredStr, `"redacted":true`) {
					t.Fatalf("M15 R5 chat violation: stored Deferred leaked secret or missing safe receipt: %s", deferredStr)
				}
			})
		})
	}
}

// TestWave2M15ChatApprovalValidUTF8JSONLiteralSpecialCharsPreserved verifies M15 R7 on the
// sibling Chat approval path: valid UTF-8 JSON responses containing literal U+FFFD or U+007F
// (without MarkInvalidEncoding) and their JSON-escaped counterparts preserve the complete object
// and id=42 across DecideApproval, replay, and stored Entry.Deferred while executing once.
func TestWave2M15ChatApprovalValidUTF8JSONLiteralSpecialCharsPreserved(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		rawOut   string
		wantJSON string
	}{
		{
			name:     "literal_fffd",
			rawOut:   "{\"id\":42,\"note\":\"A\ufffdB\"}",
			wantJSON: "{\"id\":42,\"note\":\"A\ufffdB\"}",
		},
		{
			name:     "escaped_fffd",
			rawOut:   `{"id":42,"note":"A\ufffdB"}`,
			wantJSON: "{\"id\":42,\"note\":\"A\ufffdB\"}",
		},
		{
			name:     "literal_del",
			rawOut:   "{\"id\":42,\"note\":\"A\x7fB\"}",
			wantJSON: "{\"id\":42,\"note\":\"A\x7fB\"}",
		},
		{
			name:     "escaped_del",
			rawOut:   `{"id":42,"note":"A\u007fB"}`,
			wantJSON: "{\"id\":42,\"note\":\"A\x7fB\"}",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
				ctx := t.Context()
				var step atomic.Int32
				var calls atomic.Int64
				var env *approvalProbeEnv
				env = newApprovalProbeEnv(t, store, h, func(_ context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
					chID := string(env.ch.ID)
					switch step.Add(1) {
					case 1:
						return toolCallsResponse(channelCatalogCall("m15-r7-chat-"+tc.name, chID, "react", `{"op":"add","emoji":"thumbsup"}`)), nil
					default:
						return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "Done.")}, nil
					}
				}, func(_ context.Context, _ model.ToolInvocation) (jsontext.Value, error) {
					calls.Add(1)
					return jsontext.Value(tc.rawOut), nil
				})

				run := env.f.send(t, "React returning valid JSON with special literal chars")
				env.f.wait(t, run)

				cards, err := env.f.service.Approvals(ctx, auth.LocalAdmin, env.f.ref.SessionID)
				if err != nil || len(cards) != 1 {
					t.Fatalf("Approvals = (%+v, %v), want 1 card", cards, err)
				}

				decIn := model.ChatApprovalDecisionInput{
					Decision:  agentmodel.DeferredDecisionApproveOnce,
					RequestID: "m15-chat-r7-approve-" + tc.name,
				}
				decided, err := env.f.service.DecideApproval(ctx, auth.LocalAdmin, env.f.ref.SessionID, cards[0].ID, decIn)
				if err != nil {
					t.Fatalf("DecideApproval err = %v", err)
				}
				replayed, err := env.f.service.DecideApproval(ctx, auth.LocalAdmin, env.f.ref.SessionID, cards[0].ID, decIn)
				if err != nil {
					t.Fatalf("Replay DecideApproval err = %v", err)
				}
				if calls.Load() != 1 {
					t.Fatalf("downstream calls = %d, want 1", calls.Load())
				}

				wantParsed, err := sqltype.ParseJSON([]byte(tc.wantJSON))
				if err != nil {
					t.Fatalf("ParseJSON(wantJSON): %v", err)
				}
				wantCanonical := string(wantParsed.Bytes())

				for label, card := range map[string]model.ChatApproval{
					"DecideApproval": decided,
					"Replay":         replayed,
				} {
					if card.Status != agentmodel.DeferredStateAnswered {
						t.Fatalf("%s status = %q, want answered", label, card.Status)
					}
					parsed, pErr := sqltype.ParseJSON(card.Result)
					if pErr != nil {
						t.Fatalf("%s Result parse err = %v (%s)", label, pErr, card.Result)
					}
					if string(parsed.Bytes()) != wantCanonical {
						t.Fatalf("M15 R7 chat violation: %s Result = %s, want %s", label, parsed.Bytes(), wantCanonical)
					}
				}

				entryAfter, err := env.f.service.agents.Store().Entry(ctx, cards[0].ID)
				if err != nil {
					t.Fatal(err)
				}
				dAfter, err := entryAfter.Deferred.Decode[agentmodel.Deferred]()
				if err != nil {
					t.Fatal(err)
				}
				parsedStored, err := sqltype.ParseJSON(dAfter.Result)
				if err != nil {
					t.Fatalf("stored Deferred.Result parse err = %v (%s)", err, dAfter.Result)
				}
				if string(parsedStored.Bytes()) != wantCanonical {
					t.Fatalf("M15 R7 chat violation: stored Deferred.Result = %s, want %s", parsedStored.Bytes(), wantCanonical)
				}
			})
		})
	}
}

// TestWave2M15ChatApprovalNBSPNestedSensitiveRedaction verifies M15 R9 on the sibling Chat
// approval path: NBSP-prefixed nested sensitive objects/arrays and truncated nested objects never
// leak sensitive values across DecideApproval, replay, and stored Entry.Deferred while executing
// once, and RFC 8259 whitespace keeps structural JSON redaction.
func TestWave2M15ChatApprovalNBSPNestedSensitiveRedaction(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		rawOut   string
		forbid   string
		wantJSON string
	}{
		{
			name:     "nbsp_nested_object_credentials",
			rawOut:   "\u00a0" + `{"credentials":{"meta":{"id":42},"value":"synth-r9"}}`,
			forbid:   "synth-r9",
			wantJSON: "{\"output\":\"\u00a0{\\\"credentials\\\":\\\"[REDACTED]\\\"}\",\"status\":\"succeeded\"}",
		},
		{
			name:     "nbsp_truncated_nested_object",
			rawOut:   "\u00a0" + `{"credentials":{"meta":{"id":42},"value":"synth-r9"`,
			forbid:   "synth-r9",
			wantJSON: "{\"output\":\"\u00a0{\\\"credentials\\\":\\\"[REDACTED]\\\"\",\"status\":\"succeeded\"}",
		},
		{
			name:     "rfc8259_whitespace_nested_object_credentials",
			rawOut:   " \t\r\n" + `{"credentials":{"meta":{"id":42},"value":"synth-r9"}}`,
			forbid:   "synth-r9",
			wantJSON: `{"credentials":"[REDACTED]"}`,
		},
		{
			name:     "multiline_object_after_authorization_header",
			rawOut:   "Authorization: {\n  \"meta\": {\"id\": 42},\n  \"value\": \"synth-r9\"\n}\nok=1",
			forbid:   "synth-r9",
			wantJSON: `{"output":"Authorization: [REDACTED]\nok=1","status":"succeeded"}`,
		},
		{
			name:     "r10_authorization_equals_bearer",
			rawOut:   "Authorization=Bearer synth-r10",
			forbid:   "synth-r10",
			wantJSON: `{"output":"Authorization=[REDACTED] [REDACTED]","status":"succeeded"}`,
		},
		{
			name:     "r10_authorization_equals_basic",
			rawOut:   "Authorization=Basic c3ludGg=",
			forbid:   "c3ludGg=",
			wantJSON: `{"output":"Authorization=[REDACTED] [REDACTED]","status":"succeeded"}`,
		},
		{
			name:     "r10_authorization_folded_crlf_bearer",
			rawOut:   "Authorization:\r\n Bearer synth-r10",
			forbid:   "synth-r10",
			wantJSON: `{"output":"Authorization:\r\n [REDACTED]","status":"succeeded"}`,
		},
		{
			name:     "r10_bearer_newline_token",
			rawOut:   "Bearer\nsynth-r10",
			forbid:   "synth-r10",
			wantJSON: `{"output":"Bearer\n[REDACTED]","status":"succeeded"}`,
		},
		{
			name:     "r10_query_password_closing_paren",
			rawOut:   "https://api.invalid/?password=alpha)synth-r10&ok=1",
			forbid:   "synth-r10",
			wantJSON: `{"output":"https://api.invalid/?password=[REDACTED]&ok=1","status":"succeeded"}`,
		},
		{
			name:     "r11_bearer_sensitive_kv_token",
			rawOut:   "Bearer token: synth-r11",
			forbid:   "synth-r11",
			wantJSON: `{"output":"Bearer [REDACTED] [REDACTED]","status":"succeeded"}`,
		},
		{
			name:     "r11_basic_sensitive_kv_multiline_object",
			rawOut:   "Basic credentials: {\n  \"user\": \"agent\",\n  \"value\": \"synth-r11\"\n}",
			forbid:   "synth-r11",
			wantJSON: `{"output":"Basic [REDACTED] [REDACTED]","status":"succeeded"}`,
		},
		{
			name:     "r11_authorization_multiline_quoted_string",
			rawOut:   "Authorization: \"first\nsynth-r11\"\nok=1",
			forbid:   "synth-r11",
			wantJSON: `{"output":"Authorization: [REDACTED]\nok=1","status":"succeeded"}`,
		},
		{
			name:     "r11_authorization_unclosed_multiline_quoted_string",
			rawOut:   "Authorization: \"first\nsynth-r11",
			forbid:   "synth-r11",
			wantJSON: `{"output":"Authorization: [REDACTED]","status":"succeeded"}`,
		},
		{
			name:     "r12_authorization_newline_unindented_token",
			rawOut:   "Authorization:\nToken synth-r12",
			forbid:   "synth-r12",
			wantJSON: `{"output":"Authorization:\n[REDACTED]","status":"succeeded"}`,
		},
		{
			name:     "r12_authorization_crlf_unindented_digest",
			rawOut:   "Authorization:\r\nDigest username=\"agent\", response=\"synth-r12\"",
			forbid:   "synth-r12",
			wantJSON: `{"output":"Authorization:\r\n[REDACTED]","status":"succeeded"}`,
		},
		{
			name:     "r12_cookie_newline_unindented_pairs",
			rawOut:   "Cookie:\ntheme=light; sid=synth-r12",
			forbid:   "synth-r12",
			wantJSON: `{"output":"Cookie:\n[REDACTED]","status":"succeeded"}`,
		},
		{
			name:     "r12_bearer_ampersand_credential",
			rawOut:   "Bearer alpha&synth-r12",
			forbid:   "synth-r12",
			wantJSON: `{"output":"Bearer [REDACTED]","status":"succeeded"}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
				ctx := t.Context()
				var step atomic.Int32
				var calls atomic.Int64
				var env *approvalProbeEnv
				env = newApprovalProbeEnv(t, store, h, func(_ context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
					chID := string(env.ch.ID)
					switch step.Add(1) {
					case 1:
						return toolCallsResponse(channelCatalogCall("m15-r9-chat-"+tc.name, chID, "react", `{"op":"add","emoji":"thumbsup"}`)), nil
					default:
						return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "Done.")}, nil
					}
				}, func(_ context.Context, _ model.ToolInvocation) (jsontext.Value, error) {
					calls.Add(1)
					return jsontext.Value(tc.rawOut), nil
				})

				run := env.f.send(t, "React returning NBSP nested sensitive payload")
				env.f.wait(t, run)

				cards, err := env.f.service.Approvals(ctx, auth.LocalAdmin, env.f.ref.SessionID)
				if err != nil || len(cards) != 1 {
					t.Fatalf("Approvals = (%+v, %v), want 1 card", cards, err)
				}

				decIn := model.ChatApprovalDecisionInput{
					Decision:  agentmodel.DeferredDecisionApproveOnce,
					RequestID: "m15-chat-r9-approve-" + tc.name,
				}
				decided, err := env.f.service.DecideApproval(ctx, auth.LocalAdmin, env.f.ref.SessionID, cards[0].ID, decIn)
				if err != nil {
					t.Fatalf("DecideApproval err = %v", err)
				}
				replayed, err := env.f.service.DecideApproval(ctx, auth.LocalAdmin, env.f.ref.SessionID, cards[0].ID, decIn)
				if err != nil {
					t.Fatalf("Replay DecideApproval err = %v", err)
				}
				if calls.Load() != 1 {
					t.Fatalf("downstream calls = %d, want 1", calls.Load())
				}

				wantParsed, err := sqltype.ParseJSON([]byte(tc.wantJSON))
				if err != nil {
					t.Fatalf("ParseJSON(wantJSON): %v", err)
				}
				wantCanonical := string(wantParsed.Bytes())

				for label, card := range map[string]model.ChatApproval{
					"DecideApproval": decided,
					"Replay":         replayed,
				} {
					if card.Status != agentmodel.DeferredStateAnswered {
						t.Fatalf("%s status = %q, want answered", label, card.Status)
					}
					if strings.Contains(string(card.Result), tc.forbid) {
						t.Fatalf("M15 R9 chat violation: %s leaked %q: %s", label, tc.forbid, card.Result)
					}
					parsed, pErr := sqltype.ParseJSON(card.Result)
					if pErr != nil {
						t.Fatalf("%s Result parse err = %v (%s)", label, pErr, card.Result)
					}
					if string(parsed.Bytes()) != wantCanonical {
						t.Fatalf("M15 R9 chat violation: %s Result = %s, want %s", label, parsed.Bytes(), wantCanonical)
					}
				}

				entryAfter, err := env.f.service.agents.Store().Entry(ctx, cards[0].ID)
				if err != nil {
					t.Fatal(err)
				}
				dAfter, err := entryAfter.Deferred.Decode[agentmodel.Deferred]()
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(string(dAfter.Result), tc.forbid) {
					t.Fatalf("M15 R9 chat violation: stored Deferred.Result leaked %q: %s", tc.forbid, dAfter.Result)
				}
				parsedStored, err := sqltype.ParseJSON(dAfter.Result)
				if err != nil {
					t.Fatalf("stored Deferred.Result parse err = %v (%s)", err, dAfter.Result)
				}
				if string(parsedStored.Bytes()) != wantCanonical {
					t.Fatalf("M15 R9 chat violation: stored Deferred.Result = %s, want %s", parsedStored.Bytes(), wantCanonical)
				}
			})
		})
	}
}
