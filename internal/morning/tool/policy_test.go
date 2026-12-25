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

type policyTestInstalled struct {
	executed int
	tools    map[string]agenttool.ResolvedTool
}

func (p *policyTestInstalled) SearchDocuments(context.Context) ([]model.SearchObject, error) {
	return nil, nil
}
func (p *policyTestInstalled) CatalogDeclarations(context.Context, bool) ([]model.CatalogTool, error) {
	return nil, nil
}
func (p *policyTestInstalled) Resolve(_ context.Context, name string) (agenttool.ResolvedTool, error) {
	if t, ok := p.tools[name]; ok {
		return t, nil
	}
	return agenttool.ResolvedTool{}, base.ErrToolNotFound
}
func (p *policyTestInstalled) ValidateCall(context.Context, agenttool.ResolvedTool, jsontext.Value) error {
	return nil
}
func (p *policyTestInstalled) Execute(context.Context, agenttool.ResolvedTool, jsontext.Value) (string, error) {
	p.executed++
	return `{"ok":true}`, nil
}

type policyTestResources struct {
	reg *agenttool.Registry
}

func (r policyTestResources) Tools(context.Context, model.Page) ([]model.ToolResource, error) {
	defs := r.reg.Definitions()
	out := make([]model.ToolResource, 0, len(defs))
	for _, d := range defs {
		out = append(out, model.ToolResource{
			Tool:           model.Tool{ID: base.ToolID(d.ID), Description: d.Description},
			Builtin:        true,
			Domain:         d.Domain,
			ReadOnly:       d.ReadOnly,
			ManagementOnly: d.ManagementOnly,
			InputSchema:    d.InputSchema,
		})
	}
	return out, nil
}

func (r policyTestResources) ResolveTool(_ context.Context, id base.ToolID) (agenttool.ResolvedTool, error) {
	for _, d := range r.reg.Definitions() {
		if d.ID == string(id) {
			return agenttool.ResolvedTool{
				ID:             d.ID,
				DefinitionID:   d.ID,
				Name:           d.Name,
				Description:    d.Description,
				InputSchema:    d.InputSchema,
				ReadOnly:       d.ReadOnly,
				ManagementOnly: d.ManagementOnly,
				TimeoutSeconds: d.TimeoutSeconds,
			}, nil
		}
	}
	return agenttool.ResolvedTool{}, base.ErrToolNotFound
}

type policyTestChannels struct {
	ChannelAdmin
	operationSender
	sessionActCalls int
	store           *db.Store
}

func (c *policyTestChannels) GetChannel(ctx context.Context, id string) (model.Channel, error) {
	return c.store.Channel(ctx, id)
}

func (c *policyTestChannels) CallTool(_ context.Context, inv model.ToolInvocation, _ func(model.ToolFrame) error) (jsontext.Value, error) {
	c.sessionActCalls++
	return jsontext.Value(`{"sessionID":"new-sess"}`), nil
}

func (c *policyTestChannels) IsOnline(base.ChannelID) bool { return true }
func (c *policyTestChannels) ToolTimeoutMax() time.Duration {
	return 15 * time.Second
}
func (c *policyTestChannels) SearchTools(context.Context, base.ChannelID, string) ([]model.ChannelTool, error) {
	return nil, nil
}

func setupPolicyCatalog(t *testing.T, store *db.Store) (*Catalog, *outbox.Service, *policyTestChannels, *policyTestInstalled, *int) {
	t.Helper()
	chans := &policyTestChannels{store: store}
	obSvc := outbox.New(store, nil, time.Second, nil)
	reg, err := agenttool.NewRegistry(nil)
	if err != nil {
		t.Fatal(err)
	}
	writeCount := 0
	if err := reg.Register(OutboxEntries(taskTestAccounts{}, obSvc, chans)...); err != nil {
		t.Fatal(err)
	}
	if err := reg.Register(ChannelEntries(taskTestAccounts{}, chans, nil)...); err != nil {
		t.Fatal(err)
	}
	if err := reg.Register(
		entry(taskTestAccounts{}, builtin("doc.write", "Write doc", "Write doc", false, false, 15, object(`"path":{"type":"string"},"content":{"type":"string"}`, "path", "content")), func(_ context.Context, _ Access, _ map[string]any) (any, error) {
			writeCount++
			return map[string]any{"written": true}, nil
		}),
		entry(taskTestAccounts{}, builtin("doc.read", "Read doc", "Read doc", true, false, 15, object(`"path":{"type":"string"}`, "path")), func(_ context.Context, _ Access, _ map[string]any) (any, error) {
			return map[string]any{"content": "hello"}, nil
		}),
		entry(taskTestAccounts{}, builtin("ask_user", "Ask user", "Ask user", true, false, 15, object(`"question":{"type":"string"}`)), func(_ context.Context, _ Access, _ map[string]any) (any, error) {
			return map[string]any{"asked": true}, nil
		}),
	); err != nil {
		t.Fatal(err)
	}
	cat := NewCatalog(taskTestAccounts{}, policyTestResources{reg: reg}, reg, chans)
	if err := reg.Register(cat.Entries()...); err != nil {
		t.Fatal(err)
	}
	installed := &policyTestInstalled{
		tools: map[string]agenttool.ResolvedTool{
			"acme.write": {ID: "acme.write", DefinitionID: "plugin", Name: "acme.write", ReadOnly: false},
			"acme.read":  {ID: "acme.read", DefinitionID: "plugin", Name: "acme.read", ReadOnly: true},
		},
	}
	cat.SetInstalledFunctions(installed)
	cat.SetOutboxReader(obSvc)
	cat.SetBotChecker(store)
	return cat, obSvc, chans, installed, &writeCount
}

func TestPolicyOutboundGovernanceDirectNestedAndByOutboxID(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		ch, err := store.EnsureChannel(ctx, "test", "policy-outbound")
		if err != nil {
			t.Fatal(err)
		}
		cat, obSvc, _, _, _ := setupPolicyCatalog(t, store)
		autoID := base.NewTaskID()
		otherAutoID := base.NewTaskID()
		runID := base.NewRunID()

		baseCtx := WithAccess(ctx, Access{
			Subject:      auth.LocalAdmin,
			Management:   true,
			ExecutionID:  string(runID),
			RunID:        runID,
			AutomationID: autoID,
			Sessions:     []model.SessionRef{{ChannelID: ch.ID, SessionID: "room-a"}, {ChannelID: ch.ID, SessionID: "room-b"}},
		})

		readOnlyCtx := WithRunPolicy(baseCtx, RunPolicy{
			AutomationID:   autoID,
			RunID:          runID,
			PermissionMode: model.ChatPermissionReadOnly,
			IsBackground:   true,
		})
		sendArgs := jsontext.Value(`{"channelID":"` + string(ch.ID) + `","sessionID":"room-a","text":"hi"}`)
		if _, err := cat.Call(readOnlyCtx, "outbox.send", "", sendArgs); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("read_only direct outbox.send err = %v, want ErrPermissionDenied", err)
		}
		nestedArgs := jsontext.Value(`{"name":"outbox.send","args":` + string(sendArgs) + `}`)
		var callEntry agenttool.Entry
		for _, e := range cat.Entries() {
			if e.Definition.ID == "call" {
				callEntry = e
				break
			}
		}
		if _, err := callEntry.Execute(readOnlyCtx, agenttool.ResolvedTool{ID: "call"}, nestedArgs); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("read_only nested call(outbox.send) err = %v, want ErrPermissionDenied", err)
		}

		standardCtx := WithRunPolicy(baseCtx, RunPolicy{
			AutomationID:   autoID,
			RunID:          runID,
			PermissionMode: model.ChatPermissionStandard,
			IsBackground:   true,
		})
		assertOutboxReceipt := func(rawJSON, wantStatus, wantHoldReason string) {
			t.Helper()
			var obj map[string]any
			if err := json.Unmarshal([]byte(rawJSON), &obj); err != nil {
				t.Fatalf("unmarshal outbox receipt %q: %v", rawJSON, err)
			}
			if _, hasMode := obj["mode"]; hasMode {
				t.Fatalf("outbox receipt must not contain mode field: %s", rawJSON)
			}
			holdVal, hasHoldReason := obj["holdReason"]
			if !hasHoldReason {
				t.Fatalf("outbox receipt missing holdReason key: %s", rawJSON)
			}
			if obj["outboxID"] == "" || obj["status"] != wantStatus || holdVal != wantHoldReason {
				t.Fatalf("outbox receipt = %s, want status=%q holdReason=%q", rawJSON, wantStatus, wantHoldReason)
			}
		}

		raw, err := cat.Call(standardCtx, "outbox.send", "", sendArgs)
		if err != nil {
			t.Fatalf("standard outbox.send err = %v", err)
		}
		assertOutboxReceipt(raw, model.OutboxStatusDraft, model.OutboxHoldPolicyDraft)

		draftArgs := jsontext.Value(`{"to":[{"channelID":"` + string(ch.ID) + `","sessionID":"room-a"}],"text":"draft hi","reason":"test"}`)
		rawDraft, err := cat.Call(standardCtx, "outbox.draft", "", draftArgs)
		if err != nil {
			t.Fatalf("standard outbox.draft err = %v", err)
		}
		assertOutboxReceipt(rawDraft, model.OutboxStatusDraft, model.OutboxHoldApprovalRequired)

		fullAccessCtx := WithRunPolicy(baseCtx, RunPolicy{
			AutomationID:   autoID,
			RunID:          runID,
			PermissionMode: model.ChatPermissionFullAccess,
			IsBackground:   true,
		})
		rawFull, err := cat.Call(fullAccessCtx, "outbox.send", "", sendArgs)
		if err != nil {
			t.Fatalf("full_access outbox.send err = %v", err)
		}
		assertOutboxReceipt(rawFull, model.OutboxStatusPending, "")

		otherOwnerDraft, err := obSvc.CreateTask(ctx, model.OutboxDraft{
			Targets:      []model.OutboxTarget{{ChannelID: string(ch.ID), SessionID: "room-a"}},
			Candidates:   []model.OutboxCandidateDraft{{Contents: []model.OutboxContentItem{{Type: base.MessageTypeText, Content: "other owner"}}}},
			Requested:    model.OutboxRequestedDraft,
			Reason:       "other owner",
			AuthorKind:   model.OutboxAuthorRun,
			AuthorID:     string(base.NewRunID()),
			AutomationID: string(otherAutoID),
			Authorized:   true,
			Subject:      auth.LocalAdmin,
		})
		if err != nil {
			t.Fatal(err)
		}
		appendOtherOwner := jsontext.Value(`{"outboxID":"` + otherOwnerDraft.ID + `","text":"hijack"}`)
		if _, err := cat.Call(standardCtx, "outbox.draft", "", appendOtherOwner); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("cross-automation append via existing outboxID err = %v, want ErrPermissionDenied", err)
		}
		rescheduleOtherOwner := jsontext.Value(`{"outboxID":"` + otherOwnerDraft.ID + `","scheduledAt":"` + time.Now().Add(time.Hour).UTC().Format(time.RFC3339) + `"}`)
		if _, err := cat.Call(standardCtx, "outbox.draft", "", rescheduleOtherOwner); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("cross-automation reschedule via existing outboxID err = %v, want ErrPermissionDenied", err)
		}
	})
}

func TestPolicyPluginActionApprovalAndHostCallID(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		ch, err := store.EnsureChannel(ctx, "test", "policy-actions")
		if err != nil {
			t.Fatal(err)
		}
		cat, _, chans, installed, writeCount := setupPolicyCatalog(t, store)
		runID := base.NewRunID()
		autoID := base.NewTaskID()

		baseCtx := WithAccess(ctx, Access{
			Subject:      auth.LocalAdmin,
			Management:   true,
			ExecutionID:  string(runID),
			RunID:        runID,
			AutomationID: autoID,
		})

		standardCtx := WithRunPolicy(baseCtx, RunPolicy{
			AutomationID:   autoID,
			RunID:          runID,
			PermissionMode: model.ChatPermissionStandard,
			IsBackground:   true,
		})
		pluginWriteTool := agenttool.ResolvedTool{ID: "acme.write", DefinitionID: "plugin", Name: "acme.write", ReadOnly: false}
		if _, err := cat.Execute(standardCtx, pluginWriteTool, jsontext.Value(`{}`)); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("plugin write under standard (no enqueuer) err = %v, want ErrPermissionDenied", err)
		} else if !strings.Contains(strings.ToLower(err.Error()), "approval") {
			t.Fatalf("expected clear approval message, got %q", err.Error())
		}
		if installed.executed != 0 {
			t.Fatalf("plugin was executed %d times despite policy block", installed.executed)
		}

		sessionActArgs := jsontext.Value(`{"op":"create","channelID":"` + string(ch.ID) + `","name":"new"}`)
		readOnlyCtx := WithRunPolicy(baseCtx, RunPolicy{
			AutomationID:   autoID,
			RunID:          runID,
			PermissionMode: model.ChatPermissionReadOnly,
			IsBackground:   true,
		})
		if _, err := cat.Call(readOnlyCtx, "channel.session_act", "", sessionActArgs); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("channel.session_act under read_only err = %v, want ErrPermissionDenied", err)
		}
		if _, err := cat.Call(standardCtx, "channel.session_act", "", sessionActArgs); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("channel.session_act under standard (no enqueuer) err = %v, want ErrPermissionDenied", err)
		}
		if chans.sessionActCalls != 0 {
			t.Fatalf("channel.session_act executed %d times despite block", chans.sessionActCalls)
		}
		fullAccessCtx := WithRunPolicy(baseCtx, RunPolicy{
			AutomationID:   autoID,
			RunID:          runID,
			PermissionMode: model.ChatPermissionFullAccess,
			IsBackground:   true,
		})
		if _, err := cat.Call(fullAccessCtx, "channel.session_act", "", sessionActArgs); err != nil {
			t.Fatalf("channel.session_act under full_access err = %v", err)
		}
		if chans.sessionActCalls != 1 {
			t.Fatalf("channel.session_act calls = %d, want 1", chans.sessionActCalls)
		}

		if _, err := cat.Call(readOnlyCtx, "doc.read", "", jsontext.Value(`{"path":"/a.md"}`)); err != nil {
			t.Fatalf("read_only should allow doc.read: %v", err)
		}
		if _, err := cat.Call(readOnlyCtx, "doc.write", "", jsontext.Value(`{"path":"/a.md","content":"x"}`)); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("read_only must block doc.write: %v", err)
		}
		if _, err := cat.Call(standardCtx, "doc.write", "", jsontext.Value(`{"path":"/a.md","content":"x"}`)); err != nil {
			t.Fatalf("standard must allow doc.write (in standardWriteAllowlist): %v", err)
		}

		parentNarrow := WithRunPolicy(baseCtx, RunPolicy{
			PermissionMode: model.ChatPermissionReadOnly,
			IsBackground:   true,
		})
		childWide := WithRunPolicy(parentNarrow, RunPolicy{
			PermissionMode: model.ChatPermissionFullAccess,
			IsBackground:   true,
		})
		if _, err := cat.Call(childWide, "doc.write", "", jsontext.Value(`{"path":"/a.md","content":"x"}`)); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("parent read_only ∩ child full_access must keep strictest read_only and deny doc.write: %v", err)
		}

		chatCtx := WithAccess(ctx, Access{Subject: auth.LocalAdmin, Management: true, ChatSessionID: "chat-1", ExecutionID: "chat-1"})
		if _, err := cat.Call(chatCtx, "ask_user", "", jsontext.Value(`{"question":"ok?"}`)); err != nil {
			t.Fatalf("non-bot global Chat must preserve ask_user: %v", err)
		}

		frozenArgs := jsontext.Value(`{"op":"create","channelID":"` + string(ch.ID) + `","name":"approved"}`)
		sessionActTool, err := cat.Resolve(baseCtx, "channel.session_act")
		if err != nil {
			t.Fatal(err)
		}
		digest, err := CanonicalArgsDigest(frozenArgs)
		if err != nil {
			t.Fatal(err)
		}
		callID := base.NewToolCallID()
		if _, err := cat.ExecuteWithCallID(standardCtx, sessionActTool, jsontext.Value(`{"op":"create","channelID":"`+string(ch.ID)+`","name":"tampered"}`), callID, digest); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("ExecuteWithCallID with tampered args err = %v, want ErrPermissionDenied", err)
		}
		before := chans.sessionActCalls
		if _, err := cat.ExecuteWithCallID(standardCtx, sessionActTool, frozenArgs, callID, digest); err != nil {
			t.Fatalf("ExecuteWithCallID with matching frozen args err = %v", err)
		}
		if chans.sessionActCalls != before+1 {
			t.Fatalf("expected sessionActCalls=%d, got %d", before+1, chans.sessionActCalls)
		}
		grant := &approvedCallGrant{callID: callID, toolID: sessionActTool.ID, argsDigest: digest}
		reusedCtx := context.WithValue(standardCtx, approvedCallGrantKey{}, grant)
		if _, err := cat.execute(reusedCtx, sessionActTool, frozenArgs, nil); err != nil {
			t.Fatalf("first use of grant err = %v", err)
		}
		if _, err := cat.execute(reusedCtx, sessionActTool, frozenArgs, nil); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("second use of same one-time grant err = %v, want ErrPermissionDenied", err)
		}
		_ = writeCount
	})
}

func TestCheckPolicyOperationHostWriteMessage(t *testing.T) {
	ctx := WithRunPolicy(t.Context(), RunPolicy{
		RunID:          base.NewRunID(),
		AutomationID:   base.NewTaskID(),
		PermissionMode: model.ChatPermissionStandard,
		IsBackground:   true,
	})
	for _, op := range []string{"run.start", "exec.start", "exec.kill", TriggerOperation} {
		err := CheckPolicyOperation(ctx, op, false)
		if !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("CheckPolicyOperation(%q) err = %v, want ErrPermissionDenied", op, err)
		}
		if strings.Contains(err.Error(), "Wave 2") {
			t.Fatalf("CheckPolicyOperation(%q) returned stale Wave 2 text: %q", op, err.Error())
		}
		if !strings.Contains(strings.ToLower(err.Error()), "blocks") {
			t.Fatalf("CheckPolicyOperation(%q) message should clearly explain denial, got %q", op, err.Error())
		}
	}
}

func TestPolicyBotLivenessAndEpochEnforcement(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		ch, err := store.EnsureChannel(ctx, "test", "policy-bot-live")
		if err != nil {
			t.Fatal(err)
		}
		cat, _, _, _, _ := setupPolicyCatalog(t, store)
		now := time.Now().UTC()
		botRow := model.Bot{
			ID:        base.NewBotID(),
			Slug:      "policy-live-bot",
			Name:      "Policy Live Bot",
			Enabled:   true,
			StopEpoch: 1,
			CreatedAt: now,
			UpdatedAt: now,
		}
		if err := store.CreateBot(ctx, &botRow); err != nil {
			t.Fatal(err)
		}
		runID := base.NewRunID()
		autoID := base.NewTaskID()
		baseCtx := WithAccess(ctx, Access{
			Subject:      auth.LocalAdmin,
			Management:   true,
			ExecutionID:  string(runID),
			RunID:        runID,
			AutomationID: autoID,
			BotID:        botRow.ID,
			Sessions:     []model.SessionRef{{ChannelID: ch.ID, SessionID: "room-a"}},
		})
		sendA := jsontext.Value(`{"channelID":"` + string(ch.ID) + `","sessionID":"room-a","text":"hi"}`)
		botFullCtx := WithRunPolicy(baseCtx, RunPolicy{
			BotID:          botRow.ID,
			BotStopEpoch:   botRow.StopEpoch,
			HasBot:         true,
			AutomationID:   autoID,
			RunID:          runID,
			PermissionMode: model.ChatPermissionFullAccess,
			IsBackground:   true,
		})
		if _, err := cat.Call(botFullCtx, "outbox.send", "", sendA); err != nil {
			t.Fatalf("active bot under full_access should allow outbox.send: %v", err)
		}
		if _, err := store.DisableBot(ctx, botRow.ID, time.Now()); err != nil {
			t.Fatal(err)
		}
		if _, err := cat.Call(botFullCtx, "outbox.send", "", sendA); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("disabled bot must block outbox.send: %v", err)
		}
		if _, err := store.EnableBot(ctx, botRow.ID, time.Now(), nil); err != nil {
			t.Fatal(err)
		}
		if _, err := cat.Call(botFullCtx, "outbox.send", "", sendA); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("stale bot stop_epoch must block outbox.send: %v", err)
		}
	})
}

// TestBackgroundPermissionDecisionMatrix exhaustively verifies every cell of the
// SPEC §3.3 three-tier permission matrix (read_only / standard / full_access).
func TestBackgroundPermissionDecisionMatrix(t *testing.T) {
	t.Parallel()
	type row struct {
		tool     string
		readOnly bool
		ro       BackgroundDecision
		std      BackgroundDecision
		full     BackgroundDecision
	}
	rows := []row{
		{tool: "doc.read", readOnly: true, ro: BackgroundDecisionAllow, std: BackgroundDecisionAllow, full: BackgroundDecisionAllow},
		{tool: "search", readOnly: false, ro: BackgroundDecisionAllow, std: BackgroundDecisionAllow, full: BackgroundDecisionAllow},
		{tool: "call", readOnly: false, ro: BackgroundDecisionAllow, std: BackgroundDecisionAllow, full: BackgroundDecisionAllow},
		{tool: "doc.write", readOnly: false, ro: BackgroundDecisionDeny, std: BackgroundDecisionAllow, full: BackgroundDecisionAllow},
		{tool: "outbox.draft", readOnly: false, ro: BackgroundDecisionDeny, std: BackgroundDecisionAllow, full: BackgroundDecisionAllow},
		{tool: "automation.trial", readOnly: false, ro: BackgroundDecisionDeny, std: BackgroundDecisionAllow, full: BackgroundDecisionAllow},
		{tool: "person.mutate", readOnly: false, ro: BackgroundDecisionDeny, std: BackgroundDecisionAllow, full: BackgroundDecisionAllow},
		{tool: "identity.annotate", readOnly: false, ro: BackgroundDecisionDeny, std: BackgroundDecisionAllow, full: BackgroundDecisionAllow},
		{tool: "outbox.send", readOnly: false, ro: BackgroundDecisionDeny, std: BackgroundDecisionDraft, full: BackgroundDecisionAllow},
		{tool: "run.start", readOnly: false, ro: BackgroundDecisionDeny, std: BackgroundDecisionDeny, full: BackgroundDecisionAllow},
		{tool: "exec.start", readOnly: false, ro: BackgroundDecisionDeny, std: BackgroundDecisionDeny, full: BackgroundDecisionAllow},
		{tool: "exec.kill", readOnly: false, ro: BackgroundDecisionDeny, std: BackgroundDecisionDeny, full: BackgroundDecisionAllow},
		{tool: TriggerOperation, readOnly: false, ro: BackgroundDecisionDeny, std: BackgroundDecisionDeny, full: BackgroundDecisionAllow},
		{tool: "automation.save", readOnly: false, ro: BackgroundDecisionDeny, std: BackgroundDecisionPending, full: BackgroundDecisionAllow},
		{tool: "bot.save", readOnly: false, ro: BackgroundDecisionDeny, std: BackgroundDecisionPending, full: BackgroundDecisionAllow},
		{tool: "webhook.manage", readOnly: false, ro: BackgroundDecisionDeny, std: BackgroundDecisionPending, full: BackgroundDecisionAllow},
		{tool: "channel.session_act", readOnly: false, ro: BackgroundDecisionDeny, std: BackgroundDecisionPending, full: BackgroundDecisionAllow},
		{tool: "acme.write", readOnly: false, ro: BackgroundDecisionDeny, std: BackgroundDecisionPending, full: BackgroundDecisionAllow},
		{tool: "ask_user", readOnly: false, ro: BackgroundDecisionDeny, std: BackgroundDecisionDeny, full: BackgroundDecisionDeny},
		{tool: "pending_action.act", readOnly: false, ro: BackgroundDecisionDeny, std: BackgroundDecisionDeny, full: BackgroundDecisionDeny},
	}

	for _, r := range rows {
		for _, tc := range []struct {
			mode string
			want BackgroundDecision
		}{
			{model.ChatPermissionReadOnly, r.ro},
			{model.ChatPermissionStandard, r.std},
			{"", r.std},
			{model.ChatPermissionFullAccess, r.full},
		} {
			got := BackgroundPermissionDecision(tc.mode, r.tool, r.readOnly)
			if got != tc.want {
				t.Errorf("BackgroundPermissionDecision(%q, %q, readOnly=%v) = %q, want %q", tc.mode, r.tool, r.readOnly, got, tc.want)
			}
			bgCtx := WithBackgroundGovernance(t.Context(), RunPolicy{PermissionMode: tc.mode, IsBackground: true})
			guardErr := CheckCall(bgCtx, r.tool, r.readOnly)
			if tc.want == BackgroundDecisionDeny && !errors.Is(guardErr, errors.ErrPermissionDenied) {
				t.Errorf("CheckCall(WithBackgroundGovernance(%q), %q) = %v, want ErrPermissionDenied", tc.mode, r.tool, guardErr)
			}
			if tc.want != BackgroundDecisionDeny && guardErr != nil {
				t.Errorf("CheckCall(WithBackgroundGovernance(%q), %q) = %v, want nil (non-deny passes to Evaluate)", tc.mode, r.tool, guardErr)
			}
		}
	}
}
