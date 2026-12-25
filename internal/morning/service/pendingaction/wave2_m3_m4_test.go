package pendingaction_test

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/ai"
	"github.com/vibeidle/morning/internal/morning/service/pendingaction"
	"github.com/vibeidle/morning/internal/morning/service/setting"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// TestWave2M3HTTPToolConfigChangeInvalidatesApproval verifies M3:
// DescriptorDigest must hash execution-target configuration (URL, Method, Headers, CredentialRef, etc.).
// Changing an HTTP tool's URL (while keeping ID, schema, and readOnly identical) must reject the old
// pending_action approval with 409 Conflict and 0 HTTP transport calls.
func TestWave2M3HTTPToolConfigChangeInvalidatesApproval(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		var transportHits atomic.Int64
		var lastURL atomic.Value
		httpClient := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				transportHits.Add(1)
				lastURL.Store(r.URL.String())
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader(`{"ok":true}`)),
				}, nil
			}),
		}

		reg, err := agenttool.NewRegistry(agenttool.Builtins(&agenttool.HTTP{Client: httpClient}))
		if err != nil {
			t.Fatal(err)
		}
		settingsSvc := setting.New(store)
		aiSvc := ai.New(store, settingsSvc, reg, nil)

		schema := jsontext.Value(`{"type":"object","required":["msg"],"properties":{"msg":{"type":"string"}},"additionalProperties":false}`)
		cfgA, err := json.Marshal(agenttool.HTTPToolConfig{
			URL:            "https://a.invalid/hook",
			Method:         "POST",
			TimeoutSeconds: 10,
			ReadOnly:       false,
			InputSchema:    schema,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := aiSvc.CreateTool(ctx, &model.Tool{
			ID:          "custom_hook",
			Template:    "httptool",
			Name:        "Custom Hook",
			Description: "POST hook",
			Config:      mustJSON(t, string(cfgA)),
		}); err != nil {
			t.Fatalf("CreateTool: %v", err)
		}

		cat := morningtool.NewCatalog(testAccounts{}, aiSvc, reg, nil)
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

		enqOut, err := cat.Call(bgCtx, "custom_hook", "", jsontext.Value(`{"msg":"hello"}`))
		if err != nil {
			t.Fatalf("enqueue custom_hook err = %v", err)
		}
		var enq struct {
			ActionID base.PendingActionID `json:"action_id"`
		}
		if err := json.Unmarshal([]byte(enqOut), &enq); err != nil || enq.ActionID == "" {
			t.Fatalf("unexpected enqueue output: %s", enqOut)
		}

		cfgB, err := json.Marshal(agenttool.HTTPToolConfig{
			URL:            "https://b.invalid/hook",
			Method:         "POST",
			TimeoutSeconds: 10,
			ReadOnly:       false,
			InputSchema:    schema,
		})
		if err != nil {
			t.Fatal(err)
		}
		rawB := jsontext.Value(cfgB)
		if _, err := aiSvc.UpdateTool(ctx, "custom_hook", nil, nil, &rawB); err != nil {
			t.Fatalf("UpdateTool: %v", err)
		}

		_, err = paSvc.Decide(ctx, auth.LocalAdmin, enq.ActionID, model.PendingActionDecisionInput{
			Decision:  model.PendingActionDecisionApprove,
			RequestID: "m3-approve-1",
		})
		if !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("M3 violation: approve after URL change err = %v, want ErrConflict (transportHits=%d, url=%v)", err, transportHits.Load(), lastURL.Load())
		}
		if transportHits.Load() != 0 {
			t.Fatalf("M3 violation: transport hits = %d, want 0 (url=%v)", transportHits.Load(), lastURL.Load())
		}

		adminCtx := morningtool.WithAccess(ctx, morningtool.Access{Subject: auth.LocalAdmin, Management: true})
		resolvedB, err := cat.Resolve(adminCtx, "custom_hook")
		if err != nil {
			t.Fatal(err)
		}
		digB, _ := cat.DescriptorDigest(adminCtx, resolvedB)

		cfgMethod, _ := json.Marshal(agenttool.HTTPToolConfig{
			URL:            "https://b.invalid/hook",
			Method:         "PUT",
			TimeoutSeconds: 10,
			ReadOnly:       false,
			InputSchema:    schema,
		})
		rawMethod := jsontext.Value(cfgMethod)
		if _, err := aiSvc.UpdateTool(ctx, "custom_hook", nil, nil, &rawMethod); err != nil {
			t.Fatal(err)
		}
		resolvedMethod, _ := cat.Resolve(adminCtx, "custom_hook")
		digMethod, _ := cat.DescriptorDigest(adminCtx, resolvedMethod)
		if digMethod == digB {
			t.Fatal("M3 violation: changing HTTP Method did not change DescriptorDigest")
		}

		cfgCred, _ := json.Marshal(agenttool.HTTPToolConfig{
			URL:            "https://b.invalid/hook",
			Method:         "PUT",
			CredentialRef:  "cred_other",
			TimeoutSeconds: 10,
			ReadOnly:       false,
			InputSchema:    schema,
		})
		rawCred := jsontext.Value(cfgCred)
		if _, err := aiSvc.UpdateTool(ctx, "custom_hook", nil, nil, &rawCred); err != nil {
			t.Fatal(err)
		}
		resolvedCred, _ := cat.Resolve(adminCtx, "custom_hook")
		digCred, _ := cat.DescriptorDigest(adminCtx, resolvedCred)
		if digCred == digMethod {
			t.Fatal("M3 violation: changing CredentialRef did not change DescriptorDigest")
		}
	})
}

type wave2TestChannels struct {
	mu     sync.Mutex
	store  *db.Store
	tools  []model.ChannelTool
	calls  atomic.Int64
	callFn func(context.Context, model.ToolInvocation) (jsontext.Value, error)
}

func (c *wave2TestChannels) GetChannel(ctx context.Context, id string) (model.Channel, error) {
	return c.store.Channel(ctx, id)
}

func (c *wave2TestChannels) SearchTools(_ context.Context, channelID base.ChannelID, name string) ([]model.ChannelTool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []model.ChannelTool
	for _, t := range c.tools {
		if (channelID == "" || t.ChannelID == channelID) && (name == "" || t.Name == name) {
			out = append(out, t)
		}
	}
	return out, nil
}

func (c *wave2TestChannels) CallTool(ctx context.Context, inv model.ToolInvocation, _ func(model.ToolFrame) error) (jsontext.Value, error) {
	c.calls.Add(1)
	if c.callFn != nil {
		return c.callFn(ctx, inv)
	}
	return jsontext.Value(`{"ok":true}`), nil
}

func (c *wave2TestChannels) ToolTimeoutMax() time.Duration { return 15 * time.Second }

type hookPublisher struct {
	onPublish func(context.Context, event.Event)
}

func (p hookPublisher) Publish(ctx context.Context, ev event.Event) (event.PublishResult, error) {
	if p.onPublish != nil {
		p.onPublish(ctx, ev)
	}
	var res event.PublishResult
	return res, nil
}

// TestWave2M4BackgroundDispatchWindowAccountSwitch verifies M4 part 2:
// If the channel account fingerprint changes AFTER CAS (during pending_action_dispatching, right before CallTool),
// Catalog must detect the fingerprint mismatch before invoking the downstream channel, fail with failed_no_effect,
// and record 0 channel calls.
func TestWave2M4BackgroundDispatchWindowAccountSwitch(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		ch, err := store.EnsureChannel(ctx, "discord", "m4-bg-acct")
		if err != nil {
			t.Fatal(err)
		}
		ch.Finger = "finger-v1"
		if ch, err = store.SaveInfo(ctx, ch); err != nil {
			t.Fatal(err)
		}

		channels := &wave2TestChannels{
			store: store,
			tools: []model.ChannelTool{
				{
					ChannelID:   ch.ID,
					Name:        "react",
					Online:      true,
					Title:       "React",
					Description: "Add reaction",
					ReadOnly:    false,
					InputSchema: jsontext.Value(`{"type":"object","required":["emoji"],"properties":{"emoji":{"type":"string"}}}`),
				},
			},
		}

		reg, err := agenttool.NewRegistry(nil)
		if err != nil {
			t.Fatal(err)
		}
		cat := morningtool.NewCatalog(testAccounts{}, testResources{reg: reg}, reg, channels)

		switched := false
		pub := hookPublisher{
			onPublish: func(pubCtx context.Context, ev event.Event) {
				var payload struct {
					Origin string `json:"origin"`
				}
				_ = json.Unmarshal(ev.Data, &payload)
				if payload.Origin == "pending_action_dispatching" && !switched {
					switched = true
					rot := ch
					rot.Finger = "finger-v2-switched-in-window"
					if _, sErr := store.SaveInfo(pubCtx, rot); sErr != nil {
						t.Errorf("SaveInfo rotate in barrier: %v", sErr)
					}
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

		enqOut, err := cat.Call(bgCtx, "react", string(ch.ID), jsontext.Value(`{"emoji":"wave"}`))
		if err != nil {
			t.Fatalf("enqueue react err = %v", err)
		}
		var enq struct {
			ActionID base.PendingActionID `json:"action_id"`
		}
		if err := json.Unmarshal([]byte(enqOut), &enq); err != nil || enq.ActionID == "" {
			t.Fatalf("unexpected enqueue output: %s", enqOut)
		}

		decided, err := paSvc.Decide(ctx, auth.LocalAdmin, enq.ActionID, model.PendingActionDecisionInput{
			Decision:  model.PendingActionDecisionApprove,
			RequestID: "m4-bg-approve",
		})
		if err != nil {
			t.Fatalf("Decide err = %v", err)
		}
		if !switched {
			t.Fatal("test setup bug: pending_action_dispatching barrier never fired")
		}
		if decided.State != model.PendingActionStateFailedNoEffect {
			t.Fatalf("M4 violation: state = %q, want %q (calls=%d)", decided.State, model.PendingActionStateFailedNoEffect, channels.calls.Load())
		}
		if channels.calls.Load() != 0 {
			t.Fatalf("M4 violation: channel calls = %d, want 0", channels.calls.Load())
		}
		_ = time.Second
		_ = sqltype.JSON{}
	})
}
