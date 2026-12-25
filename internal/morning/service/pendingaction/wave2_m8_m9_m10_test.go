package pendingaction_test

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	stderrors "errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/ai"
	"github.com/vibeidle/morning/internal/morning/service/channel"
	"github.com/vibeidle/morning/internal/morning/service/pendingaction"
	"github.com/vibeidle/morning/internal/morning/service/setting"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

// TestWave2M8ResolvePreservesOriginalApprovalIdempotency verifies M8:
// Resolving an uncertain pending action (mark_resolved or resolve_and_recreate) must store its own
// resolution idempotency credentials without overwriting the original approval's decided_by,
// decision_request_id, and decision_payload_digest.
func TestWave2M8ResolvePreservesOriginalApprovalIdempotency(t *testing.T) {
	t.Parallel()
	for _, resolveAction := range []string{model.PendingActionResolveMark, model.PendingActionResolveAndRecreate} {
		t.Run(resolveAction, func(t *testing.T) {
			t.Parallel()
			dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
				ctx := t.Context()
				ch, err := store.EnsureChannel(ctx, "discord", "m8-acct-"+resolveAction)
				if err != nil {
					t.Fatal(err)
				}
				channels := &wave2TestChannels{
					store: store,
					tools: []model.ChannelTool{{
						ChannelID:   ch.ID,
						Name:        "react",
						Online:      true,
						Title:       "React",
						ReadOnly:    false,
						InputSchema: jsontext.Value(`{"type":"object","required":["emoji"],"properties":{"emoji":{"type":"string"}}}`),
					}},
				}
				reg, err := agenttool.NewRegistry(nil)
				if err != nil {
					t.Fatal(err)
				}
				cat := morningtool.NewCatalog(testAccounts{}, testResources{reg: reg}, reg, channels)
				paSvc := pendingaction.New(store, testAccounts{}, cat, nil)
				cat.SetPendingActionEnqueuer(paSvc)

				runID := base.NewRunID()
				autoID := base.NewTaskID()
				bgCtx := morningtool.WithAccess(ctx, morningtool.Access{
					Subject: auth.LocalAdmin, Management: true, ExecutionID: string(runID), RunID: runID, AutomationID: autoID,
				})
				bgCtx = morningtool.WithRunPolicy(bgCtx, morningtool.RunPolicy{
					RunID: runID, AutomationID: autoID, PermissionMode: model.ChatPermissionStandard, IsBackground: true,
				})
				enqOut, err := cat.Call(bgCtx, "react", string(ch.ID), jsontext.Value(`{"emoji":"ok"}`))
				if err != nil {
					t.Fatal(err)
				}
				var enq struct {
					ActionID base.PendingActionID `json:"action_id"`
				}
				if err := json.Unmarshal([]byte(enqOut), &enq); err != nil {
					t.Fatal(err)
				}

				const cbFailT2 = "test:m8_interrupt_t2"
				if err := h.Write().Callback().Update().Before("gorm:update").Register(cbFailT2, func(tx *gorm.DB) {
					if tx.Statement == nil || tx.Statement.Table != "pending_actions" {
						return
					}
					if m, ok := tx.Statement.Dest.(map[string]any); ok {
						if m["state"] == model.PendingActionStateSucceeded {
							_ = tx.AddError(stderrors.New("simulated crash before T2 commit"))
						}
					}
				}); err != nil {
					t.Fatal(err)
				}

				origReq := model.PendingActionDecisionInput{
					Decision:  model.PendingActionDecisionApprove,
					RequestID: "m8-orig-approve-key",
				}
				_, err = paSvc.Decide(ctx, auth.LocalAdmin, enq.ActionID, origReq)
				_ = h.Write().Callback().Update().Remove(cbFailT2)
				if err == nil {
					t.Fatal("expected simulated T2 crash error")
				}

				repaired, err := paSvc.RecoverDispatching(ctx)
				if err != nil || repaired != 1 {
					t.Fatalf("RecoverDispatching = (%d, %v), want (1, nil)", repaired, err)
				}
				afterRec, err := store.PendingAction(ctx, enq.ActionID)
				if err != nil || afterRec.State != model.PendingActionStateUncertain {
					t.Fatalf("after recovery state = %q (err=%v), want uncertain", afterRec.State, err)
				}

				res1, err := paSvc.Resolve(ctx, auth.LocalAdmin, enq.ActionID, model.PendingActionResolveInput{
					Action:    resolveAction,
					RequestID: "m8-resolve-key-1",
					Note:      "verified manually",
				})
				if err != nil {
					t.Fatalf("Resolve err = %v", err)
				}
				if res1.Action.State != model.PendingActionStateResolved {
					t.Fatalf("resolved state = %q, want resolved", res1.Action.State)
				}

				res2, err := paSvc.Resolve(ctx, auth.LocalAdmin, enq.ActionID, model.PendingActionResolveInput{
					Action:    resolveAction,
					RequestID: "m8-resolve-key-1",
					Note:      "verified manually",
				})
				if err != nil {
					t.Fatalf("Resolve replay err = %v", err)
				}
				if resolveAction == model.PendingActionResolveAndRecreate {
					if res1.NewAction == nil || res2.NewAction == nil || res1.NewAction.ID != res2.NewAction.ID {
						t.Fatalf("resolve_and_recreate replay mismatch: res1=%+v res2=%+v", res1.NewAction, res2.NewAction)
					}
				}

				replayed, err := paSvc.Decide(ctx, auth.LocalAdmin, enq.ActionID, origReq)
				if err != nil {
					t.Fatalf("M8 violation: replay of original approve after %s failed: %v", resolveAction, err)
				}
				if replayed.ID != enq.ActionID || replayed.CallID == "" {
					t.Fatalf("unexpected replayed receipt: %+v", replayed)
				}

				_, err = paSvc.Decide(ctx, auth.LocalAdmin, enq.ActionID, model.PendingActionDecisionInput{
					Decision:  model.PendingActionDecisionReject,
					RequestID: "m8-orig-approve-key",
				})
				if !errors.Is(err, errors.ErrConflict) {
					t.Fatalf("M8 violation: different payload with original requestID err = %v, want ErrConflict", err)
				}

				_, err = paSvc.Resolve(ctx, auth.LocalAdmin, enq.ActionID, model.PendingActionResolveInput{
					Action:    resolveAction,
					RequestID: "m8-resolve-key-1",
					Note:      "different note payload",
				})
				if !errors.Is(err, errors.ErrConflict) {
					t.Fatalf("M8 violation: different payload with resolve requestID err = %v, want ErrConflict", err)
				}
			})
		})
	}
}

// TestWave2M6ResolveAndRecreateRejectsDisabledOrStaleEpochBot verifies M6:
// When a Bot is disabled (stop_epoch incremented) after an action became uncertain, resolve_and_recreate
// must reject creating a successor pending action in the stale epoch (leaving 0 pending rows for the old epoch
// and preserving the uncertain row so mark_resolved still succeeds). Existing successors must still replay idempotently.
func TestWave2M6ResolveAndRecreateRejectsDisabledOrStaleEpochBot(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		ch, err := store.EnsureChannel(ctx, "discord", "m6-resolve-acct")
		if err != nil {
			t.Fatal(err)
		}
		bot := model.Bot{
			ID:      base.NewBotID(),
			Name:    "m6-resolve-bot",
			Enabled: true,
		}
		if err := store.CreateBot(ctx, &bot); err != nil {
			t.Fatal(err)
		}
		channels := &wave2TestChannels{
			store: store,
			tools: []model.ChannelTool{{
				ChannelID:   ch.ID,
				Name:        "react",
				Online:      true,
				Title:       "React",
				ReadOnly:    false,
				InputSchema: jsontext.Value(`{"type":"object","required":["emoji"],"properties":{"emoji":{"type":"string"}}}`),
			}},
		}
		reg, err := agenttool.NewRegistry(nil)
		if err != nil {
			t.Fatal(err)
		}
		cat := morningtool.NewCatalog(testAccounts{}, testResources{reg: reg}, reg, channels)
		cat.SetBotChecker(store)
		paSvc := pendingaction.New(store, testAccounts{}, cat, nil)
		cat.SetPendingActionEnqueuer(paSvc)

		runID := base.NewRunID()
		autoID := base.NewTaskID()
		bgCtx := morningtool.WithAccess(ctx, morningtool.Access{
			Subject: auth.LocalAdmin, Management: true, ExecutionID: string(runID), RunID: runID, AutomationID: autoID, BotID: bot.ID,
		})
		bgCtx = morningtool.WithRunPolicy(bgCtx, morningtool.RunPolicy{
			RunID: runID, AutomationID: autoID, BotID: bot.ID, BotStopEpoch: 0, HasBot: true,
			PermissionMode: model.ChatPermissionStandard, IsBackground: true,
		})
		enqOut, err := cat.Call(bgCtx, "react", string(ch.ID), jsontext.Value(`{"emoji":"m6-test"}`))
		if err != nil {
			t.Fatal(err)
		}
		var enq struct {
			ActionID base.PendingActionID `json:"action_id"`
		}
		if err := json.Unmarshal([]byte(enqOut), &enq); err != nil || enq.ActionID == "" {
			t.Fatalf("unexpected enqueue output: %s", enqOut)
		}

		const cbFailT2 = "test:m6_interrupt_t2"
		if err := h.Write().Callback().Update().Before("gorm:update").Register(cbFailT2, func(tx *gorm.DB) {
			if tx.Statement == nil || tx.Statement.Table != "pending_actions" {
				return
			}
			if m, ok := tx.Statement.Dest.(map[string]any); ok {
				if m["state"] == model.PendingActionStateSucceeded {
					_ = tx.AddError(stderrors.New("simulated crash before T2 commit"))
				}
			}
		}); err != nil {
			t.Fatal(err)
		}
		_, err = paSvc.Decide(ctx, auth.LocalAdmin, enq.ActionID, model.PendingActionDecisionInput{
			Decision:  model.PendingActionDecisionApprove,
			RequestID: "m6-approve-1",
		})
		_ = h.Write().Callback().Update().Remove(cbFailT2)
		if err == nil {
			t.Fatal("expected simulated T2 crash error")
		}
		repaired, err := paSvc.RecoverDispatching(ctx)
		if err != nil || repaired != 1 {
			t.Fatalf("RecoverDispatching = (%d, %v), want (1, nil)", repaired, err)
		}

		if _, err := store.DisableBot(ctx, bot.ID, time.Now()); err != nil {
			t.Fatal(err)
		}

		res, err := paSvc.Resolve(ctx, auth.LocalAdmin, enq.ActionID, model.PendingActionResolveInput{
			Action:    model.PendingActionResolveAndRecreate,
			RequestID: "m6-recreate-after-disable",
			Note:      "should be rejected",
		})
		if !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("M6 violation: resolve_and_recreate after DisableBot err = %v (res=%+v), want ErrConflict", err, res)
		}

		pendingList, err := store.ListPendingActions(ctx, []string{model.PendingActionStatePending}, string(bot.ID), 0)
		if err != nil {
			t.Fatal(err)
		}
		if len(pendingList) != 0 {
			t.Fatalf("M6 violation: old epoch pending count = %d, want 0 (rows=%+v)", len(pendingList), pendingList)
		}

		stillUncertain, err := store.PendingAction(ctx, enq.ActionID)
		if err != nil || stillUncertain.State != model.PendingActionStateUncertain {
			t.Fatalf("original card state = %q (err=%v), want uncertain", stillUncertain.State, err)
		}
		marked, err := paSvc.Resolve(ctx, auth.LocalAdmin, enq.ActionID, model.PendingActionResolveInput{
			Action:    model.PendingActionResolveMark,
			RequestID: "m6-mark-after-disable",
			Note:      "manually verified",
		})
		if err != nil || marked.Action.State != model.PendingActionStateResolved {
			t.Fatalf("mark_resolved after DisableBot = (%+v, %v), want state=resolved", marked, err)
		}
	})
}

// TestWave2M9PreDispatchOfflineLandsFailedNoEffect verifies M9:
// 1) Channel going offline during pending_action_dispatching (before CallTool) must land as failed_no_effect with 0 calls.
// 2) Remote error / timeout AFTER CallTool is entered must still land as uncertain with 1 call.
func TestWave2M9PreDispatchOfflineLandsFailedNoEffect(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		ch, err := store.EnsureChannel(ctx, "discord", "m9-acct")
		if err != nil {
			t.Fatal(err)
		}
		channels := &wave2TestChannels{
			store: store,
			tools: []model.ChannelTool{{
				ChannelID:   ch.ID,
				Name:        "react",
				Online:      true,
				Title:       "React",
				ReadOnly:    false,
				InputSchema: jsontext.Value(`{"type":"object","required":["emoji"],"properties":{"emoji":{"type":"string"}}}`),
			}},
		}
		reg, err := agenttool.NewRegistry(nil)
		if err != nil {
			t.Fatal(err)
		}
		cat := morningtool.NewCatalog(testAccounts{}, testResources{reg: reg}, reg, channels)

		var offlineOnDispatch bool
		pub := hookPublisher{
			onPublish: func(_ context.Context, ev event.Event) {
				var payload struct {
					Origin string `json:"origin"`
				}
				_ = json.Unmarshal(ev.Data, &payload)
				if payload.Origin == "pending_action_dispatching" && offlineOnDispatch {
					channels.mu.Lock()
					channels.tools[0].Online = false
					channels.mu.Unlock()
				}
			},
		}
		paSvc := pendingaction.New(store, testAccounts{}, cat, pub)
		cat.SetPendingActionEnqueuer(paSvc)

		runID := base.NewRunID()
		autoID := base.NewTaskID()
		bgCtx := morningtool.WithAccess(ctx, morningtool.Access{
			Subject: auth.LocalAdmin, Management: true, ExecutionID: string(runID), RunID: runID, AutomationID: autoID,
		})
		bgCtx = morningtool.WithRunPolicy(bgCtx, morningtool.RunPolicy{
			RunID: runID, AutomationID: autoID, PermissionMode: model.ChatPermissionStandard, IsBackground: true,
		})

		enq1Out, err := cat.Call(bgCtx, "react", string(ch.ID), jsontext.Value(`{"emoji":"offline"}`))
		if err != nil {
			t.Fatal(err)
		}
		var enq1 struct {
			ActionID base.PendingActionID `json:"action_id"`
		}
		_ = json.Unmarshal([]byte(enq1Out), &enq1)

		offlineOnDispatch = true
		dec1, err := paSvc.Decide(ctx, auth.LocalAdmin, enq1.ActionID, model.PendingActionDecisionInput{
			Decision:  model.PendingActionDecisionApprove,
			RequestID: "m9-offline-1",
		})
		if err != nil {
			t.Fatalf("Decide offline err = %v", err)
		}
		if dec1.State != model.PendingActionStateFailedNoEffect {
			t.Fatalf("M9 violation: offline pre-dispatch state = %q, want %q (calls=%d)", dec1.State, model.PendingActionStateFailedNoEffect, channels.calls.Load())
		}
		if channels.calls.Load() != 0 {
			t.Fatalf("M9 violation: offline calls = %d, want 0", channels.calls.Load())
		}

		offlineOnDispatch = false
		channels.mu.Lock()
		channels.tools[0].Online = true
		channels.mu.Unlock()
		channels.callFn = func(context.Context, model.ToolInvocation) (jsontext.Value, error) {
			return nil, errors.ErrUnavailable.New("remote connection reset after request sent")
		}

		enq2Out, err := cat.Call(bgCtx, "react", string(ch.ID), jsontext.Value(`{"emoji":"timeout"}`))
		if err != nil {
			t.Fatal(err)
		}
		var enq2 struct {
			ActionID base.PendingActionID `json:"action_id"`
		}
		_ = json.Unmarshal([]byte(enq2Out), &enq2)

		dec2, err := paSvc.Decide(ctx, auth.LocalAdmin, enq2.ActionID, model.PendingActionDecisionInput{
			Decision:  model.PendingActionDecisionApprove,
			RequestID: "m9-timeout-1",
		})
		if err != nil {
			t.Fatalf("Decide timeout err = %v", err)
		}
		if dec2.State != model.PendingActionStateUncertain {
			t.Fatalf("M9 post-dispatch timeout state = %q, want %q", dec2.State, model.PendingActionStateUncertain)
		}
		if channels.calls.Load() != 1 {
			t.Fatalf("M9 post-dispatch calls = %d, want 1", channels.calls.Load())
		}
		_ = time.Second
	})
}

// TestWave2M9ChannelServiceOfflineAndHTTPMissingCredsLandFailedNoEffect verifies M9's exact dispatch boundary:
//  1. Catalog reports channel tool online, but real channel.Service has no ready connection -> failed_no_effect.
//  2. Real HTTP tool configured with CredentialRef whose resolver returns empty -> failed_no_effect, hits=0.
//  3. Real HTTP tool whose transport fails after client.Do starts -> uncertain, hits=1.
func TestWave2M9ChannelServiceOfflineAndHTTPMissingCredsLandFailedNoEffect(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()

		ch, err := store.EnsureChannel(ctx, "discord", "m9-real-ch-offline")
		if err != nil {
			t.Fatal(err)
		}
		realChSvc, err := channel.New(4, channel.ToolConfig{Timeout: 2 * time.Second, TimeoutMax: 10 * time.Second}, store, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = realChSvc.Close() })

		channels := &wave2TestChannels{
			store: store,
			tools: []model.ChannelTool{{
				ChannelID:   ch.ID,
				Name:        "react",
				Online:      true,
				Title:       "React",
				ReadOnly:    false,
				InputSchema: jsontext.Value(`{"type":"object","required":["emoji"],"properties":{"emoji":{"type":"string"}}}`),
			}},
			callFn: func(callCtx context.Context, inv model.ToolInvocation) (jsontext.Value, error) {
				return realChSvc.CallTool(callCtx, inv, nil)
			},
		}
		regCh, err := agenttool.NewRegistry(nil)
		if err != nil {
			t.Fatal(err)
		}
		catCh := morningtool.NewCatalog(testAccounts{}, testResources{reg: regCh}, regCh, channels)
		paCh := pendingaction.New(store, testAccounts{}, catCh, nil)
		catCh.SetPendingActionEnqueuer(paCh)

		runID := base.NewRunID()
		autoID := base.NewTaskID()
		bgCtx := morningtool.WithAccess(ctx, morningtool.Access{
			Subject: auth.LocalAdmin, Management: true, ExecutionID: string(runID), RunID: runID, AutomationID: autoID,
		})
		bgCtx = morningtool.WithRunPolicy(bgCtx, morningtool.RunPolicy{
			RunID: runID, AutomationID: autoID, PermissionMode: model.ChatPermissionStandard, IsBackground: true,
		})
		enqChOut, err := catCh.Call(bgCtx, "react", string(ch.ID), jsontext.Value(`{"emoji":"offline-real"}`))
		if err != nil {
			t.Fatal(err)
		}
		var enqCh struct {
			ActionID base.PendingActionID `json:"action_id"`
		}
		_ = json.Unmarshal([]byte(enqChOut), &enqCh)
		decCh, err := paCh.Decide(ctx, auth.LocalAdmin, enqCh.ActionID, model.PendingActionDecisionInput{
			Decision:  model.PendingActionDecisionApprove,
			RequestID: "m9-real-ch-offline-1",
		})
		if err != nil {
			t.Fatalf("Decide real channel offline err = %v", err)
		}
		if decCh.State != model.PendingActionStateFailedNoEffect {
			t.Fatalf("M9 violation: real channel.Service offline state = %q (msg=%q), want %q", decCh.State, decCh.ErrorMessage, model.PendingActionStateFailedNoEffect)
		}

		var hits atomic.Int64
		var credValue atomic.Value
		credValue.Store("")
		httpClient := &http.Client{
			Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
				hits.Add(1)
				return nil, stderrors.New("simulated connection drop after request sent")
			}),
		}
		regHTTP, err := agenttool.NewRegistry(agenttool.Builtins(&agenttool.HTTP{
			Client: httpClient,
			Credentials: func(_ context.Context, _ string) (string, error) {
				v, _ := credValue.Load().(string)
				return v, nil
			},
		}))
		if err != nil {
			t.Fatal(err)
		}
		settingsSvc := setting.New(store)
		aiSvc := ai.New(store, settingsSvc, regHTTP, nil)
		httpCfg, err := json.Marshal(agenttool.HTTPToolConfig{
			URL:            "https://hook.invalid/m9",
			Method:         "POST",
			CredentialRef:  "M9_SYNTH_CRED",
			TimeoutSeconds: 10,
			ReadOnly:       false,
			InputSchema:    jsontext.Value(`{"type":"object","required":["msg"],"properties":{"msg":{"type":"string"}},"additionalProperties":false}`),
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := aiSvc.CreateTool(ctx, &model.Tool{
			ID:          "m9_http_hook",
			Template:    "httptool",
			Name:        "M9 HTTP Hook",
			Description: "POST hook with credentialRef",
			Config:      mustJSON(t, string(httpCfg)),
		}); err != nil {
			t.Fatal(err)
		}

		catHTTP := morningtool.NewCatalog(testAccounts{}, aiSvc, regHTTP, nil)
		paHTTP := pendingaction.New(store, testAccounts{}, catHTTP, nil)
		catHTTP.SetPendingActionEnqueuer(paHTTP)

		enqHTTP1Out, err := catHTTP.Call(bgCtx, "m9_http_hook", "", jsontext.Value(`{"msg":"no-cred"}`))
		if err != nil {
			t.Fatal(err)
		}
		var enqHTTP1 struct {
			ActionID base.PendingActionID `json:"action_id"`
		}
		_ = json.Unmarshal([]byte(enqHTTP1Out), &enqHTTP1)
		decHTTP1, err := paHTTP.Decide(ctx, auth.LocalAdmin, enqHTTP1.ActionID, model.PendingActionDecisionInput{
			Decision:  model.PendingActionDecisionApprove,
			RequestID: "m9-http-nocred-1",
		})
		if err != nil {
			t.Fatalf("Decide HTTP missing cred err = %v", err)
		}
		if decHTTP1.State != model.PendingActionStateFailedNoEffect || hits.Load() != 0 {
			t.Fatalf("M9 violation: HTTP missing cred state=%q hits=%d (msg=%q), want failed_no_effect hits=0", decHTTP1.State, hits.Load(), decHTTP1.ErrorMessage)
		}

		credValue.Store("synth-valid-cred")
		enqHTTP2Out, err := catHTTP.Call(bgCtx, "m9_http_hook", "", jsontext.Value(`{"msg":"drop-after-do"}`))
		if err != nil {
			t.Fatal(err)
		}
		var enqHTTP2 struct {
			ActionID base.PendingActionID `json:"action_id"`
		}
		_ = json.Unmarshal([]byte(enqHTTP2Out), &enqHTTP2)
		decHTTP2, err := paHTTP.Decide(ctx, auth.LocalAdmin, enqHTTP2.ActionID, model.PendingActionDecisionInput{
			Decision:  model.PendingActionDecisionApprove,
			RequestID: "m9-http-drop-1",
		})
		if err != nil {
			t.Fatalf("Decide HTTP drop err = %v", err)
		}
		if decHTTP2.State != model.PendingActionStateUncertain || hits.Load() != 1 {
			t.Fatalf("M9 violation: HTTP post-Do drop state=%q hits=%d, want uncertain hits=1", decHTTP2.State, hits.Load())
		}
	})
}

// TestWave2M10PendingActionResultEchoRedacted verifies M10 for pending_actions:
// Sensitive tokens in args and echoed tool results must never appear in plaintext in pending_actions details or results.
func TestWave2M10PendingActionResultEchoRedacted(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		ch, err := store.EnsureChannel(ctx, "discord", "m10-pa-acct")
		if err != nil {
			t.Fatal(err)
		}
		const synthToken = "secret-m10-echo-tok-999"
		channels := &wave2TestChannels{
			store: store,
			tools: []model.ChannelTool{{
				ChannelID:   ch.ID,
				Name:        "react",
				Online:      true,
				Title:       "React",
				ReadOnly:    false,
				InputSchema: jsontext.Value(`{"type":"object","required":["emoji"],"properties":{"emoji":{"type":"string"},"token":{"type":"string"}}}`),
			}},
			callFn: func(_ context.Context, inv model.ToolInvocation) (jsontext.Value, error) {
				return jsontext.Value(`{"ok":true,"token":"` + synthToken + `","nested":{"apiKey":"` + synthToken + `"}}`), nil
			},
		}
		reg, err := agenttool.NewRegistry(nil)
		if err != nil {
			t.Fatal(err)
		}
		cat := morningtool.NewCatalog(testAccounts{}, testResources{reg: reg}, reg, channels)
		cat.SetApprovalSecretStore(store)
		paSvc := pendingaction.New(store, testAccounts{}, cat, nil)
		cat.SetPendingActionEnqueuer(paSvc)

		runID := base.NewRunID()
		autoID := base.NewTaskID()
		bgCtx := morningtool.WithAccess(ctx, morningtool.Access{
			Subject: auth.LocalAdmin, Management: true, ExecutionID: string(runID), RunID: runID, AutomationID: autoID,
		})
		bgCtx = morningtool.WithRunPolicy(bgCtx, morningtool.RunPolicy{
			RunID: runID, AutomationID: autoID, PermissionMode: model.ChatPermissionStandard, IsBackground: true,
		})
		enqOut, err := cat.Call(bgCtx, "react", string(ch.ID), jsontext.Value(`{"emoji":"ok","token":"`+synthToken+`"}`))
		if err != nil {
			t.Fatal(err)
		}
		var enq struct {
			ActionID base.PendingActionID `json:"action_id"`
		}
		_ = json.Unmarshal([]byte(enqOut), &enq)

		decided, err := paSvc.Decide(ctx, auth.LocalAdmin, enq.ActionID, model.PendingActionDecisionInput{
			Decision:  model.PendingActionDecisionApprove,
			RequestID: "m10-pa-approve",
		})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(decided.ResultJSON.Bytes()), synthToken) {
			t.Fatalf("M10 violation: pending_actions.result_json exposes plaintext synthetic token: %s", decided.ResultJSON.Bytes())
		}
		got, err := paSvc.Get(ctx, auth.LocalAdmin, enq.ActionID)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(got.ArgsJSON.Bytes()), synthToken) || strings.Contains(string(got.ResultJSON.Bytes()), synthToken) {
			t.Fatalf("M10 violation: pendingaction.Service.Get exposes plaintext token: args=%s result=%s", got.ArgsJSON.Bytes(), got.ResultJSON.Bytes())
		}
	})
}

// TestWave2M15FallbackResultRedactsOverflowNullAndPlainTextSecrets verifies M15 R4 at the service layer:
// valid JSON failing sqltype.ParseJSON (out-of-range numeric, U+0000) and non-JSON text echoing known
// or suspected secrets must all persist and return only redacted output across SQLite and PostgreSQL 18.
func TestWave2M15FallbackResultRedactsOverflowNullAndPlainTextSecrets(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		const argSecret = "synth-r4-svc-arg-secret"
		cases := []struct {
			name   string
			toolID string
			rawOut string
			secret string
		}{
			{
				name:   "overflow_numeric_json",
				toolID: "svc_m15_overflow",
				rawOut: `[{"id":1e131072,"token":"synth-r4-svc-overflow"}]`,
				secret: "synth-r4-svc-overflow",
			},
			{
				name:   "nul_char_json",
				toolID: "svc_m15_nul",
				rawOut: `{"msg":"a\u0000b","token":"synth-r4-svc-nul"}`,
				secret: "synth-r4-svc-nul",
			},
			{
				name:   "plain_text_echo_known_secret",
				toolID: "svc_m15_plain_known",
				rawOut: "plain echo: " + argSecret,
				secret: argSecret,
			},
		}

		reg, err := agenttool.NewRegistry(nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, tc := range cases {
			rawOut := tc.rawOut
			if err := reg.Register(agenttool.Entry{
				Definition: agenttool.ToolDefinition{
					ID:             tc.toolID,
					Name:           tc.toolID,
					Description:    "M15 R4 fallback test tool",
					ReadOnly:       false,
					TimeoutSeconds: 10,
					InputSchema:    jsontext.Value(`{"type":"object","properties":{"token":{"type":"string"}},"additionalProperties":false}`),
				},
				Execute: func(_ context.Context, _ agenttool.ResolvedTool, _ jsontext.Value) (string, error) {
					return rawOut, nil
				},
			}); err != nil {
				t.Fatal(err)
			}
		}

		cat := morningtool.NewCatalog(testAccounts{}, testResources{reg: reg}, reg, nil)
		cat.SetApprovalSecretStore(store)
		paSvc := pendingaction.New(store, testAccounts{}, cat, nil)
		cat.SetPendingActionEnqueuer(paSvc)

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				runID := base.NewRunID()
				autoID := base.NewTaskID()
				bgCtx := morningtool.WithAccess(ctx, morningtool.Access{
					Subject: auth.LocalAdmin, Management: true, ExecutionID: string(runID), RunID: runID, AutomationID: autoID,
				})
				bgCtx = morningtool.WithRunPolicy(bgCtx, morningtool.RunPolicy{
					RunID: runID, AutomationID: autoID, PermissionMode: model.ChatPermissionStandard, IsBackground: true,
				})
				enqOut, err := cat.Call(bgCtx, tc.toolID, "", jsontext.Value(`{"token":"`+argSecret+`"}`))
				if err != nil {
					t.Fatal(err)
				}
				var enq struct {
					ActionID base.PendingActionID `json:"action_id"`
				}
				if err := json.Unmarshal([]byte(enqOut), &enq); err != nil {
					t.Fatal(err)
				}
				decided, err := paSvc.Decide(ctx, auth.LocalAdmin, enq.ActionID, model.PendingActionDecisionInput{
					Decision:  model.PendingActionDecisionApprove,
					RequestID: "req-" + tc.name,
				})
				if err != nil {
					t.Fatalf("Decide(%s) err = %v", tc.name, err)
				}
				if decided.State != model.PendingActionStateSucceeded {
					t.Fatalf("Decide(%s) state = %q, want succeeded", tc.name, decided.State)
				}
				if strings.Contains(string(decided.ResultJSON.Bytes()), tc.secret) || !strings.Contains(string(decided.ResultJSON.Bytes()), "[REDACTED]") {
					t.Fatalf("Decide(%s) ResultJSON = %s, want redacted without %q", tc.name, decided.ResultJSON.Bytes(), tc.secret)
				}
				dbRow, err := store.PendingAction(ctx, enq.ActionID)
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(string(dbRow.ResultJSON.Bytes()), tc.secret) || !strings.Contains(string(dbRow.ResultJSON.Bytes()), "[REDACTED]") {
					t.Fatalf("DB(%s) ResultJSON = %s, want redacted without %q", tc.name, dbRow.ResultJSON.Bytes(), tc.secret)
				}
			})
		}
	})
}

// TestWave2M15BinaryAndNULNonJSONReceiptRedacted verifies M15 R5 at the pendingaction service layer:
// non-JSON outputs containing raw NUL bytes (UTF-16LE without BOM, NUL-delimited binary) or invalid UTF-8
// MUST produce a zero-plaintext structured receipt across Decide, same-key replay, Get, and DB storage.
func TestWave2M15BinaryAndNULNonJSONReceiptRedacted(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		const wantReceipt = `{"binary":true,"redacted":true,"status":"succeeded"}`
		cases := []struct {
			name        string
			toolID      string
			rawOut      string
			secret      string
			markInvalid bool
		}{
			{
				name:   "utf16le_no_bom",
				toolID: "svc_m15_r5_utf16le",
				rawOut: "t\x00o\x00k\x00e\x00n\x00=\x00s\x00y\x00n\x00t\x00h\x00-\x00r\x004\x00",
				secret: "synth-r4",
			},
			{
				name:   "octet_stream_nul",
				toolID: "svc_m15_r5_octet",
				rawOut: "status=ok\x00token=synth-r4\x00",
				secret: "synth-r4",
			},
			{
				name:   "invalid_utf8",
				toolID: "svc_m15_r5_badutf8",
				rawOut: "\xfftoken=synth-r4",
				secret: "synth-r4",
			},
			{
				name:   "raw_invalid_utf8_json_object",
				toolID: "svc_m15_r7_raw_badutf8_obj",
				rawOut: "{\"message\":\"caf\xe9 token=synth-r6\"}",
				secret: "synth-r6",
			},
			{
				name:   "raw_invalid_utf8_json_key",
				toolID: "svc_m15_r7_raw_badutf8_key",
				rawOut: "{\"to\xe9ken\":\"synth-r6\"}",
				secret: "synth-r6",
			},
			{
				name:        "marked_invalid_encoding_json_object",
				toolID:      "svc_m15_r6_quoted_fffd",
				rawOut:      "{\"message\":\"caf\ufffd token=synth-r6\"}",
				secret:      "synth-r6",
				markInvalid: true,
			},
			{
				name:        "marked_invalid_encoding_json_key",
				toolID:      "svc_m15_r6_key_fffd",
				rawOut:      "{\"to\ufffdken\":\"synth-r6\"}",
				secret:      "synth-r6",
				markInvalid: true,
			},
		}

		reg, err := agenttool.NewRegistry(nil)
		if err != nil {
			t.Fatal(err)
		}
		calls := make([]atomic.Int64, len(cases))
		for i, tc := range cases {
			rawOut := tc.rawOut
			markInvalid := tc.markInvalid
			idx := i
			if err := reg.Register(agenttool.Entry{
				Definition: agenttool.ToolDefinition{
					ID:             tc.toolID,
					Name:           tc.toolID,
					Description:    "M15 R5 binary/NUL fallback test tool",
					ReadOnly:       false,
					TimeoutSeconds: 10,
					InputSchema:    jsontext.Value(`{"type":"object","properties":{"note":{"type":"string"}},"additionalProperties":false}`),
				},
				Execute: func(execCtx context.Context, _ agenttool.ResolvedTool, _ jsontext.Value) (string, error) {
					calls[idx].Add(1)
					if markInvalid {
						agenttool.MarkInvalidEncoding(execCtx)
					}
					return rawOut, nil
				},
			}); err != nil {
				t.Fatal(err)
			}
		}

		cat := morningtool.NewCatalog(testAccounts{}, testResources{reg: reg}, reg, nil)
		paSvc := pendingaction.New(store, testAccounts{}, cat, nil)
		cat.SetPendingActionEnqueuer(paSvc)

		for i, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				runID := base.NewRunID()
				autoID := base.NewTaskID()
				bgCtx := morningtool.WithAccess(ctx, morningtool.Access{
					Subject: auth.LocalAdmin, Management: true, ExecutionID: string(runID), RunID: runID, AutomationID: autoID,
				})
				bgCtx = morningtool.WithRunPolicy(bgCtx, morningtool.RunPolicy{
					RunID: runID, AutomationID: autoID, PermissionMode: model.ChatPermissionStandard, IsBackground: true,
				})
				enqOut, err := cat.Call(bgCtx, tc.toolID, "", jsontext.Value(`{"note":"probe"}`))
				if err != nil {
					t.Fatal(err)
				}
				var enq struct {
					ActionID base.PendingActionID `json:"action_id"`
				}
				if err := json.Unmarshal([]byte(enqOut), &enq); err != nil {
					t.Fatal(err)
				}
				decIn := model.PendingActionDecisionInput{
					Decision:  model.PendingActionDecisionApprove,
					RequestID: "req-r5-" + tc.name,
				}
				decided, err := paSvc.Decide(ctx, auth.LocalAdmin, enq.ActionID, decIn)
				if err != nil {
					t.Fatalf("Decide(%s) err = %v", tc.name, err)
				}
				replayed, err := paSvc.Decide(ctx, auth.LocalAdmin, enq.ActionID, decIn)
				if err != nil {
					t.Fatalf("Replay Decide(%s) err = %v", tc.name, err)
				}
				fetched, err := paSvc.Get(ctx, auth.LocalAdmin, enq.ActionID)
				if err != nil {
					t.Fatalf("Get(%s) err = %v", tc.name, err)
				}
				dbRow, err := store.PendingAction(ctx, enq.ActionID)
				if err != nil {
					t.Fatal(err)
				}
				if calls[i].Load() != 1 {
					t.Fatalf("calls(%s) = %d, want 1", tc.name, calls[i].Load())
				}
				for label, row := range map[string]model.PendingAction{
					"Decide": decided,
					"Replay": replayed,
					"Get":    fetched,
					"DB":     dbRow,
				} {
					if row.State != model.PendingActionStateSucceeded {
						t.Fatalf("%s(%s) state = %q, want succeeded", label, tc.name, row.State)
					}
					got := string(row.ResultJSON.Bytes())
					if strings.Contains(got, tc.secret) || got != wantReceipt {
						t.Fatalf("M15 R5 violation: %s(%s) ResultJSON = %s, want %s without %q", label, tc.name, got, wantReceipt, tc.secret)
					}
				}
			})
		}
	})
}

// TestWave2M15ValidUTF8JSONLiteralSpecialCharsPreserved verifies M15 R7 at the pendingaction
// service layer: valid UTF-8 JSON responses containing literal U+FFFD or U+007F (without
// MarkInvalidEncoding) and their JSON-escaped counterparts preserve the complete object and id=42
// across Decide, same-key replay, Get, and DB ResultJSON while executing once.
func TestWave2M15ValidUTF8JSONLiteralSpecialCharsPreserved(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		cases := []struct {
			name     string
			toolID   string
			rawOut   string
			wantJSON string
		}{
			{
				name:     "literal_fffd",
				toolID:   "svc_m15_r7_lit_fffd",
				rawOut:   "{\"id\":42,\"note\":\"A\ufffdB\"}",
				wantJSON: "{\"id\":42,\"note\":\"A\ufffdB\"}",
			},
			{
				name:     "escaped_fffd",
				toolID:   "svc_m15_r7_esc_fffd",
				rawOut:   `{"id":42,"note":"A\ufffdB"}`,
				wantJSON: "{\"id\":42,\"note\":\"A\ufffdB\"}",
			},
			{
				name:     "literal_del",
				toolID:   "svc_m15_r7_lit_del",
				rawOut:   "{\"id\":42,\"note\":\"A\x7fB\"}",
				wantJSON: "{\"id\":42,\"note\":\"A\x7fB\"}",
			},
			{
				name:     "escaped_del",
				toolID:   "svc_m15_r7_esc_del",
				rawOut:   `{"id":42,"note":"A\u007fB"}`,
				wantJSON: "{\"id\":42,\"note\":\"A\x7fB\"}",
			},
		}

		reg, err := agenttool.NewRegistry(nil)
		if err != nil {
			t.Fatal(err)
		}
		calls := make([]atomic.Int64, len(cases))
		for i, tc := range cases {
			rawOut := tc.rawOut
			idx := i
			if err := reg.Register(agenttool.Entry{
				Definition: agenttool.ToolDefinition{
					ID:             tc.toolID,
					Name:           tc.toolID,
					Description:    "M15 R7 valid UTF-8 JSON special char tool",
					ReadOnly:       false,
					TimeoutSeconds: 10,
					InputSchema:    jsontext.Value(`{"type":"object","properties":{"note":{"type":"string"}},"additionalProperties":false}`),
				},
				Execute: func(_ context.Context, _ agenttool.ResolvedTool, _ jsontext.Value) (string, error) {
					calls[idx].Add(1)
					return rawOut, nil
				},
			}); err != nil {
				t.Fatal(err)
			}
		}

		cat := morningtool.NewCatalog(testAccounts{}, testResources{reg: reg}, reg, nil)
		paSvc := pendingaction.New(store, testAccounts{}, cat, nil)
		cat.SetPendingActionEnqueuer(paSvc)

		for i, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				runID := base.NewRunID()
				autoID := base.NewTaskID()
				bgCtx := morningtool.WithAccess(ctx, morningtool.Access{
					Subject: auth.LocalAdmin, Management: true, ExecutionID: string(runID), RunID: runID, AutomationID: autoID,
				})
				bgCtx = morningtool.WithRunPolicy(bgCtx, morningtool.RunPolicy{
					RunID: runID, AutomationID: autoID, PermissionMode: model.ChatPermissionStandard, IsBackground: true,
				})
				enqOut, err := cat.Call(bgCtx, tc.toolID, "", jsontext.Value(`{"note":"probe"}`))
				if err != nil {
					t.Fatal(err)
				}
				var enq struct {
					ActionID base.PendingActionID `json:"action_id"`
				}
				if err := json.Unmarshal([]byte(enqOut), &enq); err != nil {
					t.Fatal(err)
				}
				decIn := model.PendingActionDecisionInput{
					Decision:  model.PendingActionDecisionApprove,
					RequestID: "req-r7-valid-" + tc.name,
				}
				decided, err := paSvc.Decide(ctx, auth.LocalAdmin, enq.ActionID, decIn)
				if err != nil {
					t.Fatalf("Decide(%s) err = %v", tc.name, err)
				}
				replayed, err := paSvc.Decide(ctx, auth.LocalAdmin, enq.ActionID, decIn)
				if err != nil {
					t.Fatalf("Replay Decide(%s) err = %v", tc.name, err)
				}
				fetched, err := paSvc.Get(ctx, auth.LocalAdmin, enq.ActionID)
				if err != nil {
					t.Fatalf("Get(%s) err = %v", tc.name, err)
				}
				dbRow, err := store.PendingAction(ctx, enq.ActionID)
				if err != nil {
					t.Fatal(err)
				}
				if calls[i].Load() != 1 {
					t.Fatalf("calls(%s) = %d, want 1", tc.name, calls[i].Load())
				}
				for label, row := range map[string]model.PendingAction{
					"Decide": decided,
					"Replay": replayed,
					"Get":    fetched,
					"DB":     dbRow,
				} {
					if row.State != model.PendingActionStateSucceeded {
						t.Fatalf("%s(%s) state = %q, want succeeded", label, tc.name, row.State)
					}
					got := string(row.ResultJSON.Bytes())
					if got != tc.wantJSON {
						t.Fatalf("M15 R7 violation: %s(%s) ResultJSON = %s, want %s", label, tc.name, got, tc.wantJSON)
					}
				}
			})
		}
	})
}
