package tool

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

type memApprovalSecrets struct {
	mu   sync.Mutex
	data map[string]string
}

func (m *memApprovalSecrets) PutApprovalSecret(_ context.Context, id, payload string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.data == nil {
		m.data = map[string]string{}
	}
	m.data[id] = payload
	return nil
}

func (m *memApprovalSecrets) GetApprovalSecret(_ context.Context, id string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.data[id]
	if !ok {
		return "", errors.ErrNotFound
	}
	return v, nil
}

func (m *memApprovalSecrets) DeleteApprovalSecret(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.data, id)
	return nil
}

type hybridBotAndSecretStore struct {
	memApprovalSecrets
}

func (*hybridBotAndSecretStore) Bot(context.Context, base.BotID) (model.Bot, error) {
	return model.Bot{Enabled: true}, nil
}

func (*hybridBotAndSecretStore) HasSessionGrant(context.Context, ChatSessionGrantQuery) (bool, error) {
	return false, nil
}

func TestExecuteApprovedFullMatrix(t *testing.T) {
	t.Parallel()

	const argSecret = "synth-approved-exec-secret-888"

	type execBehavior func(ctx context.Context, raw jsontext.Value) (string, error)
	var currentBehavior atomic.Value
	var downstreamCalls atomic.Int64

	reg, err := agenttool.NewRegistry([]agenttool.Entry{{
		Definition: agenttool.ToolDefinition{
			ID:             "approved_probe",
			Name:           "Approved Probe",
			Description:    "Test tool for ExecuteApproved matrix",
			ReadOnly:       false,
			TimeoutSeconds: 15,
			InputSchema:    jsontext.Value(`{"type":"object","properties":{"text":{"type":"string"},"token":{"type":"string"}},"additionalProperties":false}`),
		},
		Execute: func(ctx context.Context, _ agenttool.ResolvedTool, raw jsontext.Value) (string, error) {
			downstreamCalls.Add(1)
			fn := currentBehavior.Load().(execBehavior)
			return fn(ctx, raw)
		},
	}})
	if err != nil {
		t.Fatal(err)
	}

	secrets := &memApprovalSecrets{}
	cat := NewCatalog(taskTestAccounts{}, policyTestResources{reg: reg}, reg, nil)
	cat.SetApprovalSecretStore(secrets)

	adminCtx := WithAccess(t.Context(), Access{
		Subject:       auth.LocalAdmin,
		Management:    true,
		ChatSessionID: "chat_1",
		ExecutionID:   "exec_1",
	})
	selected, err := cat.Resolve(adminCtx, "approved_probe")
	if err != nil {
		t.Fatal(err)
	}

	rawArgs := jsontext.Value(`{"text":"hello","token":"` + argSecret + `"}`)
	sanitized, secretsJSON, hasSecrets, err := IsolateSensitiveArgs(rawArgs)
	if err != nil || !hasSecrets {
		t.Fatalf("IsolateSensitiveArgs err=%v hasSecrets=%v", err, hasSecrets)
	}
	secretRef := NewApprovalSecretID()
	if err := secrets.PutApprovalSecret(adminCtx, secretRef, string(secretsJSON)); err != nil {
		t.Fatal(err)
	}

	hydrated, knownSecrets, err := cat.HydrateApprovalArgs(adminCtx, sanitized, secretRef)
	if err != nil {
		t.Fatalf("HydrateApprovalArgs err = %v", err)
	}
	if !strings.Contains(string(hydrated), argSecret) {
		t.Fatalf("hydrated args missing secret: %s", hydrated)
	}
	if len(knownSecrets) != 1 || knownSecrets[0] != argSecret {
		t.Fatalf("knownSecrets = %v, want [%q]", knownSecrets, argSecret)
	}
	validDigest, err := CanonicalArgsDigest(hydrated)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("include_status_true_vs_false_and_secret_redaction", func(t *testing.T) {
		currentBehavior.Store(execBehavior(func(_ context.Context, raw jsontext.Value) (string, error) {
			if !strings.Contains(string(raw), argSecret) {
				t.Errorf("downstream did not receive hydrated secret: %s", raw)
			}
			return "plain receipt echoing " + argSecret, nil
		}))

		paRes := cat.ExecuteApproved(adminCtx, ApprovedRequest{
			Selected:      selected,
			Args:          hydrated,
			CallID:        base.NewToolCallID(),
			ArgsDigest:    validDigest,
			KnownSecrets:  knownSecrets,
			IncludeStatus: false,
		})
		if paRes.Outcome != ApprovedOutcomeSucceeded {
			t.Fatalf("paRes outcome = %q, err = %v", paRes.Outcome, paRes.Err)
		}
		if strings.Contains(string(paRes.ResultJSON.Bytes()), argSecret) {
			t.Fatalf("paRes leaked secret: %s", paRes.ResultJSON.Bytes())
		}
		var paObj map[string]any
		if err := json.Unmarshal(paRes.ResultJSON.Bytes(), &paObj); err != nil {
			t.Fatal(err)
		}
		if _, hasStatus := paObj["status"]; hasStatus {
			t.Fatalf("IncludeStatus=false unexpectedly included status: %s", paRes.ResultJSON.Bytes())
		}
		if paObj["output"] != "plain receipt echoing [REDACTED]" {
			t.Fatalf("paObj.output = %v, want redacted text", paObj["output"])
		}

		chatRes := cat.ExecuteApproved(adminCtx, ApprovedRequest{
			Selected:      selected,
			Args:          hydrated,
			CallID:        base.NewToolCallID(),
			ArgsDigest:    validDigest,
			KnownSecrets:  knownSecrets,
			IncludeStatus: true,
		})
		if chatRes.Outcome != ApprovedOutcomeSucceeded {
			t.Fatalf("chatRes outcome = %q, err = %v", chatRes.Outcome, chatRes.Err)
		}
		var chatObj map[string]any
		if err := json.Unmarshal(chatRes.ChatReceiptJSON(), &chatObj); err != nil {
			t.Fatal(err)
		}
		if chatObj["status"] != "succeeded" || chatObj["output"] != "plain receipt echoing [REDACTED]" {
			t.Fatalf("IncludeStatus=true receipt = %s", chatRes.ChatReceiptJSON())
		}
	})

	t.Run("binary_receipt_via_invalid_encoding_hook", func(t *testing.T) {
		currentBehavior.Store(execBehavior(func(ctx context.Context, _ jsontext.Value) (string, error) {
			agenttool.MarkInvalidEncoding(ctx)
			return `{"note":"normalized","token":"` + argSecret + `"}`, nil
		}))

		res := cat.ExecuteApproved(adminCtx, ApprovedRequest{
			Selected:      selected,
			Args:          hydrated,
			CallID:        base.NewToolCallID(),
			ArgsDigest:    validDigest,
			KnownSecrets:  knownSecrets,
			IncludeStatus: false,
		})
		if res.Outcome != ApprovedOutcomeSucceeded {
			t.Fatalf("outcome = %q, want succeeded", res.Outcome)
		}
		got := string(res.ResultJSON.Bytes())
		if strings.Contains(got, argSecret) || got != string(SafeBinaryReceiptJSON().Bytes()) {
			t.Fatalf("binary receipt = %s, want %s", got, SafeBinaryReceiptJSON().Bytes())
		}
	})

	t.Run("panic_recovery_returns_uncertain_and_redacts_secret", func(t *testing.T) {
		currentBehavior.Store(execBehavior(func(_ context.Context, _ jsontext.Value) (string, error) {
			panic("boom " + argSecret)
		}))

		res := cat.ExecuteApproved(adminCtx, ApprovedRequest{
			Selected:      selected,
			Args:          hydrated,
			CallID:        base.NewToolCallID(),
			ArgsDigest:    validDigest,
			KnownSecrets:  knownSecrets,
			IncludeStatus: true,
		})
		if !res.Panicked || res.Outcome != ApprovedOutcomeUncertain {
			t.Fatalf("panic result = (panicked=%v, outcome=%q), want (true, uncertain)", res.Panicked, res.Outcome)
		}
		if strings.Contains(res.ErrorMessage, argSecret) || strings.Contains(string(res.ChatReceiptJSON()), argSecret) {
			t.Fatalf("panic output leaked secret: msg=%q receipt=%s", res.ErrorMessage, res.ChatReceiptJSON())
		}
		if !strings.Contains(string(res.ChatReceiptJSON()), `"status":"uncertain"`) {
			t.Fatalf("chat panic receipt = %s, want status=uncertain", res.ChatReceiptJSON())
		}
	})

	t.Run("error_message_and_err_redaction", func(t *testing.T) {
		currentBehavior.Store(execBehavior(func(_ context.Context, _ jsontext.Value) (string, error) {
			return "", errors.Define("test.secret_msg", errors.Upstream, "upstream failed for "+argSecret, "").New("detail " + argSecret)
		}))

		res := cat.ExecuteApproved(adminCtx, ApprovedRequest{
			Selected:      selected,
			Args:          hydrated,
			CallID:        base.NewToolCallID(),
			ArgsDigest:    validDigest,
			KnownSecrets:  knownSecrets,
			IncludeStatus: false,
		})
		if res.Outcome != ApprovedOutcomeUncertain {
			t.Fatalf("outcome = %q, want uncertain", res.Outcome)
		}
		if strings.Contains(res.ErrorMessage, argSecret) || !strings.Contains(res.ErrorMessage, "[REDACTED]") {
			t.Fatalf("ErrorMessage = %q, want redacted", res.ErrorMessage)
		}
		if got := errors.Describe(res.Err).Message; strings.Contains(got, argSecret) || !strings.Contains(got, "[REDACTED]") {
			t.Fatalf("errors.Describe(res.Err).Message = %q, want redacted", got)
		}
	})

	t.Run("frozen_args_digest_mismatch_zero_downstream_calls", func(t *testing.T) {
		currentBehavior.Store(execBehavior(func(_ context.Context, _ jsontext.Value) (string, error) {
			return `{"ok":true}`, nil
		}))
		before := downstreamCalls.Load()
		res := cat.ExecuteApproved(adminCtx, ApprovedRequest{
			Selected:      selected,
			Args:          hydrated,
			CallID:        base.NewToolCallID(),
			ArgsDigest:    "deadbeef-wrong-digest",
			KnownSecrets:  knownSecrets,
			IncludeStatus: true,
		})
		if downstreamCalls.Load() != before {
			t.Fatalf("downstream executed %d times on ArgsDigest mismatch, want 0", downstreamCalls.Load()-before)
		}
		if res.Outcome != ApprovedOutcomeFailedNoEffect {
			t.Fatalf("outcome = %q, want failed_no_effect", res.Outcome)
		}
		if !errors.Is(res.Err, errors.ErrPermissionDenied) {
			t.Fatalf("err = %v, want ErrPermissionDenied", res.Err)
		}
	})

	t.Run("seven_branch_outcome_classification", func(t *testing.T) {
		cases := []struct {
			name        string
			behavior    execBehavior
			wantOutcome ApprovedOutcome
		}{
			{
				name: "pre_dispatch_error_no_effect",
				behavior: func(_ context.Context, _ jsontext.Value) (string, error) {
					return "", agenttool.PreDispatchError(errors.ErrUpstream.New("not dispatched"))
				},
				wantOutcome: ApprovedOutcomeFailedNoEffect,
			},
			{
				name: "remote_error_always_uncertain",
				behavior: func(_ context.Context, _ jsontext.Value) (string, error) {
					return "", &channelclient.RemoteError{}
				},
				wantOutcome: ApprovedOutcomeUncertain,
			},
			{
				name: "effects_complete_without_write_no_effect",
				behavior: func(ctx context.Context, _ jsontext.Value) (string, error) {
					agenttool.ReportEffects(ctx, false)
					return "", errors.ErrUpstream.New("failed before remote write")
				},
				wantOutcome: ApprovedOutcomeFailedNoEffect,
			},
			{
				name: "correctable_error_no_effect",
				behavior: func(_ context.Context, _ jsontext.Value) (string, error) {
					return "", agenttool.Correctable(errors.ErrUpstream.New("retryable input"))
				},
				wantOutcome: ApprovedOutcomeFailedNoEffect,
			},
			{
				name: "invalid_argument_no_effect",
				behavior: func(_ context.Context, _ jsontext.Value) (string, error) {
					return "", errors.ErrInvalidArgument.New("bad arg")
				},
				wantOutcome: ApprovedOutcomeFailedNoEffect,
			},
			{
				name: "permission_denied_no_effect",
				behavior: func(_ context.Context, _ jsontext.Value) (string, error) {
					return "", errors.ErrPermissionDenied.New("denied")
				},
				wantOutcome: ApprovedOutcomeFailedNoEffect,
			},
			{
				name: "not_found_no_effect",
				behavior: func(_ context.Context, _ jsontext.Value) (string, error) {
					return "", errors.ErrNotFound.New("missing")
				},
				wantOutcome: ApprovedOutcomeFailedNoEffect,
			},
			{
				name: "upstream_error_after_write_started_uncertain",
				behavior: func(_ context.Context, _ jsontext.Value) (string, error) {
					return "", errors.ErrUpstream.New("connection reset after write")
				},
				wantOutcome: ApprovedOutcomeUncertain,
			},
			{
				name: "effects_write_attempted_uncertain",
				behavior: func(ctx context.Context, _ jsontext.Value) (string, error) {
					agenttool.ReportEffects(ctx, true)
					return "", errors.ErrUpstream.New("partial write")
				},
				wantOutcome: ApprovedOutcomeUncertain,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				currentBehavior.Store(tc.behavior)
				res := cat.ExecuteApproved(adminCtx, ApprovedRequest{
					Selected:      selected,
					Args:          hydrated,
					CallID:        base.NewToolCallID(),
					ArgsDigest:    validDigest,
					KnownSecrets:  knownSecrets,
					IncludeStatus: false,
				})
				if res.Outcome != tc.wantOutcome {
					t.Fatalf("case %s: outcome = %q (err=%v), want %q", tc.name, res.Outcome, res.Err, tc.wantOutcome)
				}
			})
		}

		ctxBefore, cursorBefore := agenttool.TrackWrite(t.Context())
		agenttool.PreWrite(ctxBefore)
		if !isApprovalNoEffectFailure(errors.ErrUpstream.New("before write"), cursorBefore, nil) {
			t.Fatal("expected BeforeWrite cursor to classify as no-effect")
		}
		ctxAfter, cursorAfter := agenttool.TrackWrite(t.Context())
		agenttool.PreWrite(ctxAfter)
		agenttool.MarkWriteStarted(ctxAfter)
		if isApprovalNoEffectFailure(errors.ErrUpstream.New("after write"), cursorAfter, nil) {
			t.Fatal("expected started write cursor with ErrUpstream to classify as uncertain")
		}
	})
}

func TestSetBotCheckerAndSessionGrantDoNotSniffApprovalSecretStore(t *testing.T) {
	t.Parallel()
	hybrid := &hybridBotAndSecretStore{}
	cat := NewCatalog(nil, nil, nil, nil)
	cat.SetBotChecker(hybrid)
	cat.SetChatSessionGrantChecker(hybrid)
	if cat.secrets != nil {
		t.Fatal("SetBotChecker / SetChatSessionGrantChecker must not implicitly wire ApprovalSecretStore")
	}
	if _, _, err := cat.HydrateApprovalArgs(t.Context(), jsontext.Value(`{"token":"[REDACTED]"}`), "asec_missing"); !errors.Is(err, errors.ErrUnavailable) {
		t.Fatalf("HydrateApprovalArgs without explicit SetApprovalSecretStore err = %v, want ErrUnavailable", err)
	}
	cat.SetApprovalSecretStore(hybrid)
	if cat.secrets == nil {
		t.Fatal("explicit SetApprovalSecretStore did not set secrets store")
	}
}

type lockRecorder struct {
	mu    sync.Mutex
	calls []string
}

func (l *lockRecorder) record(tag string) {
	l.mu.Lock()
	l.calls = append(l.calls, tag)
	l.mu.Unlock()
}

func (l *lockRecorder) take() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := append([]string(nil), l.calls...)
	l.calls = nil
	return out
}

type lockStubBase struct {
	tag string
	rec *lockRecorder
}

func (s *lockStubBase) WithAtomicApprovalLock(ctx context.Context, fn func(context.Context) error) error {
	s.rec.record("lock:" + s.tag)
	return fn(ctx)
}

func (s *lockStubBase) WithSkillAtomicApprovalLock(ctx context.Context, fn func(context.Context) error) error {
	s.rec.record("skillMu:" + s.tag)
	return fn(ctx)
}

type skillsIface = Skills

type (
	lockedAutomations struct {
		Automations
		*lockStubBase
	}
	lockedDefaults struct {
		Defaults
		*lockStubBase
	}
	lockedChatConfig struct {
		ChatConfiguration
		*lockStubBase
	}
	lockedPipeline struct {
		Pipeline
		*lockStubBase
	}
	lockedSkills struct {
		skillsIface
		*lockStubBase
	}
	lockedToolResources struct {
		ToolResources
		*lockStubBase
	}
	lockedModels struct {
		Models
		*lockStubBase
	}
	lockedEntities struct {
		Entities
		*lockStubBase
	}
	lockedWorkspace struct {
		Workspace
		*lockStubBase
	}
	lockedAPIKeys struct {
		APIKeys
		*lockStubBase
	}
	lockedBots struct {
		Bots
		*lockStubBase
	}
)

func TestRegistryAtomicMetadataCompleteMatrix(t *testing.T) {
	t.Parallel()
	rec := &lockRecorder{}
	base := func(tag string) *lockStubBase { return &lockStubBase{tag: tag, rec: rec} }

	var entries []agenttool.Entry
	entries = append(entries, AutomationEntries(nil, &lockedAutomations{lockStubBase: base("automations")}, nil)...)
	entries = append(entries, SystemEntries(nil, SystemServices{Defaults: &lockedDefaults{lockStubBase: base("defaults")}})...)
	entries = append(entries, ChatEntries(nil, &lockedChatConfig{lockStubBase: base("chat")})...)
	entries = append(entries, WebhookEntries(nil, &lockedPipeline{lockStubBase: base("pipeline")})...)
	entries = append(entries, SkillEntries(nil, &lockedSkills{lockStubBase: base("skills")})...)
	entries = append(entries, HTTPToolEntries(nil, &lockedToolResources{lockStubBase: base("resources")})...)
	entries = append(entries, ModelEntries(nil, &lockedModels{lockStubBase: base("models")})...)
	entries = append(entries, EntityEntries(nil, &lockedEntities{lockStubBase: base("entities")})...)
	entries = append(entries, WorkspaceEntries(nil, &lockedWorkspace{lockStubBase: base("workspace")})...)
	entries = append(entries, APIKeyEntries(nil, &lockedAPIKeys{lockStubBase: base("apikeys")})...)
	entries = append(entries, BotEntries(nil, &lockedBots{lockStubBase: base("bots")})...)

	reg, err := agenttool.NewRegistry(entries)
	if err != nil {
		t.Fatal(err)
	}
	cat := NewCatalog(nil, nil, reg, nil)

	type matrixCase struct {
		toolID       string
		atomicOps    []string
		nonAtomicOps []string
		allOpsAtomic bool
		expectedLock string // "" means NO mutex should be acquired
	}

	matrix := []matrixCase{
		{toolID: "automation.save", atomicOps: []string{"create", "upsert", "update", "delete"}, nonAtomicOps: []string{"trigger", "", "other"}, expectedLock: "lock:automations"},
		{toolID: "system.set", atomicOps: []string{"instance", "defaults", "reset_jwt"}, nonAtomicOps: []string{"lan_sharing", "", "other"}, expectedLock: "lock:defaults"},
		{toolID: "chat.session", atomicOps: []string{"create", "update"}, nonAtomicOps: []string{"cancel", "delete", ""}, expectedLock: "lock:chat"},
		{toolID: "webhook.manage", atomicOps: []string{"create", "update", "delete"}, nonAtomicOps: []string{"", "other"}, expectedLock: "lock:pipeline"},
		{toolID: "skill.save", atomicOps: []string{"create", "update", "delete"}, nonAtomicOps: []string{"", "other"}, expectedLock: "skillMu:skills"},
		{toolID: "httptool.save", atomicOps: []string{"create", "update", "delete"}, nonAtomicOps: []string{"", "other"}, expectedLock: "lock:resources"},
		{toolID: "model.provider", atomicOps: []string{"create", "update", "delete"}, nonAtomicOps: []string{"", "other"}, expectedLock: "lock:models"},
		{toolID: "chat.config", allOpsAtomic: true, expectedLock: "lock:chat"},
		{toolID: "identity.annotate", allOpsAtomic: true, expectedLock: "lock:entities"},
		{toolID: "doc.write", allOpsAtomic: true, expectedLock: "lock:workspace"},
		{toolID: "doc.edit", allOpsAtomic: true, expectedLock: "lock:workspace"},
		{toolID: "doc.manage", allOpsAtomic: true, expectedLock: "lock:workspace"},
		{toolID: "table.upsert", allOpsAtomic: true, expectedLock: "lock:workspace"},
		{toolID: "table.delete", allOpsAtomic: true, expectedLock: "lock:workspace"},
		{toolID: "table.create", allOpsAtomic: true, expectedLock: "lock:workspace"},
		{toolID: "table.column", allOpsAtomic: true, expectedLock: "lock:workspace"},
		{toolID: "table.view", allOpsAtomic: true, expectedLock: "lock:workspace"},
		{toolID: "table.batch", allOpsAtomic: true, expectedLock: "lock:workspace"},
		{toolID: "apikey.manage", atomicOps: []string{"create", "update", "rotate", "delete"}, nonAtomicOps: []string{"", "other"}, expectedLock: ""},
		{toolID: "identity.relations.mutate", atomicOps: []string{"add", "remove"}, nonAtomicOps: []string{"", "other"}, expectedLock: ""},
		{toolID: "person.mutate", atomicOps: []string{"link", "unlink", "dismiss", "undo_dismiss", "update"}, nonAtomicOps: []string{"", "other"}, expectedLock: ""},
		{toolID: "bot.save", nonAtomicOps: []string{"create", "update", "delete", ""}, expectedLock: ""},
		{toolID: "bot.lifecycle", nonAtomicOps: []string{"disable", "enable", ""}, expectedLock: ""},
		{toolID: "doc.read", nonAtomicOps: []string{""}, expectedLock: ""},
		{toolID: "table.query", nonAtomicOps: []string{""}, expectedLock: ""},
	}

	for _, tc := range matrix {
		if tc.allOpsAtomic {
			for _, raw := range []string{`{}`, `{"op":"anything"}`} {
				if !cat.IsMorningDBAtomic(tc.toolID, jsontext.Value(raw)) {
					t.Errorf("IsMorningDBAtomic(%q, %s) = false, want true", tc.toolID, raw)
				}
			}
		}
		for _, op := range tc.atomicOps {
			args := jsontext.Value(`{"op":"` + op + `"}`)
			if !cat.IsMorningDBAtomic(tc.toolID, args) {
				t.Errorf("IsMorningDBAtomic(%q, op=%q) = false, want true", tc.toolID, op)
			}
		}
		for _, op := range tc.nonAtomicOps {
			args := jsontext.Value(`{}`)
			if op != "" {
				args = jsontext.Value(`{"op":"` + op + `"}`)
			}
			if cat.IsMorningDBAtomic(tc.toolID, args) {
				t.Errorf("IsMorningDBAtomic(%q, op=%q) = true, want false", tc.toolID, op)
			}
		}

		rec.take()
		if err := cat.WithAtomicToolLock(t.Context(), tc.toolID, func(context.Context) error { return nil }); err != nil {
			t.Fatalf("WithAtomicToolLock(%q) err = %v", tc.toolID, err)
		}
		gotLocks := rec.take()
		if tc.expectedLock == "" {
			if len(gotLocks) != 0 {
				t.Errorf("tool %q unexpectedly acquired locks %v, want none", tc.toolID, gotLocks)
			}
		} else {
			if len(gotLocks) != 1 || gotLocks[0] != tc.expectedLock {
				t.Errorf("tool %q acquired locks %v, want [%q]", tc.toolID, gotLocks, tc.expectedLock)
			}
		}
	}

	customReg, err := agenttool.NewRegistry([]agenttool.Entry{{
		Definition: agenttool.ToolDefinition{
			ID:             "webhook.manage",
			Name:           "Custom Test Hook",
			Description:    "Non-atomic test stub",
			TimeoutSeconds: 10,
			InputSchema:    jsontext.Value(`{"type":"object"}`),
		},
		Execute: func(context.Context, agenttool.ResolvedTool, jsontext.Value) (string, error) {
			return `{}`, nil
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	customCat := NewCatalog(nil, nil, customReg, nil)
	if customCat.IsMorningDBAtomic("webhook.manage", jsontext.Value(`{"op":"create"}`)) {
		t.Fatal("custom webhook.manage without IsAtomic must return false from IsMorningDBAtomic")
	}
}

func TestNestedGovernanceStrictNarrowOnlyAndLazyMode(t *testing.T) {
	t.Parallel()
	baseCtx := t.Context()

	t.Run("background_read_only_nested_standard_still_denies_write", func(t *testing.T) {
		outer := WithBackgroundGovernance(baseCtx, RunPolicy{PermissionMode: model.ChatPermissionReadOnly})
		nested := WithBackgroundGovernance(outer, RunPolicy{PermissionMode: model.ChatPermissionStandard})

		if got := PermissionModeFrom(nested); got != model.ChatPermissionReadOnly {
			t.Fatalf("PermissionModeFrom(nested) = %q, want %q", got, model.ChatPermissionReadOnly)
		}
		for _, op := range []string{"doc.write", "webhook.manage", "outbox.draft"} {
			if err := CheckCall(nested, op, false); !errors.Is(err, errors.ErrPermissionDenied) {
				t.Fatalf("CheckCall(nested, %q) = %v, want ErrPermissionDenied", op, err)
			}
		}
		if err := CheckCall(nested, "doc.read", true); err != nil {
			t.Fatalf("CheckCall(nested, doc.read) = %v, want nil", err)
		}
	})

	t.Run("background_read_only_nested_chat_full_access_still_denies_write", func(t *testing.T) {
		outer := WithBackgroundGovernance(baseCtx, RunPolicy{PermissionMode: model.ChatPermissionReadOnly})
		nested := WithChatGovernance(outer, func(context.Context) string { return model.ChatPermissionFullAccess }, nil)

		if got := PermissionModeFrom(nested); got != model.ChatPermissionReadOnly {
			t.Fatalf("PermissionModeFrom(nested) = %q, want %q", got, model.ChatPermissionReadOnly)
		}
		if err := CheckCall(nested, "doc.write", false); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("CheckCall(nested, doc.write) = %v, want ErrPermissionDenied", err)
		}
	})

	t.Run("chat_read_only_nested_chat_standard_or_bg_standard_still_denies_write", func(t *testing.T) {
		outer := WithChatGovernance(baseCtx, func(context.Context) string { return model.ChatPermissionReadOnly }, nil)
		nestedChat := WithChatGovernance(outer, func(context.Context) string { return model.ChatPermissionStandard }, nil)
		nestedBG := WithBackgroundGovernance(outer, RunPolicy{PermissionMode: model.ChatPermissionStandard})

		if got := PermissionModeFrom(nestedChat); got != model.ChatPermissionReadOnly {
			t.Fatalf("PermissionModeFrom(nestedChat) = %q, want read_only", got)
		}
		if err := CheckCall(nestedChat, "doc.write", false); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("CheckCall(nestedChat, doc.write) = %v, want ErrPermissionDenied", err)
		}
		if got := PermissionModeFrom(nestedBG); got != model.ChatPermissionReadOnly {
			t.Fatalf("PermissionModeFrom(nestedBG) = %q, want read_only", got)
		}
		if err := CheckCall(nestedBG, "doc.write", false); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("CheckCall(nestedBG, doc.write) = %v, want ErrPermissionDenied", err)
		}
	})

	t.Run("chat_standard_nested_full_access_keeps_standard_restriction", func(t *testing.T) {
		outer := WithChatGovernance(baseCtx, func(context.Context) string { return model.ChatPermissionStandard }, nil)
		nested := WithChatGovernance(outer, func(context.Context) string { return model.ChatPermissionFullAccess }, nil)

		if got := PermissionModeFrom(nested); got != model.ChatPermissionStandard {
			t.Fatalf("PermissionModeFrom(nested) = %q, want standard", got)
		}
		if err := CheckCall(nested, "doc.write", false); err != nil {
			t.Fatalf("CheckCall(nested, doc.write) = %v, want nil", err)
		}
		if err := CheckCall(nested, "webhook.manage", false); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("CheckCall(nested, webhook.manage) = %v, want ErrPermissionDenied", err)
		}
	})

	t.Run("permission_mode_ceiling_strictly_narrows", func(t *testing.T) {
		outer := WithPermissionMode(baseCtx, model.ChatPermissionReadOnly)
		nested := WithPermissionMode(outer, model.ChatPermissionStandard)
		if got := PermissionModeFrom(nested); got != model.ChatPermissionReadOnly {
			t.Fatalf("PermissionModeFrom = %q, want read_only", got)
		}
	})

	t.Run("chat_governance_mode_fn_is_lazy", func(t *testing.T) {
		liveMode := model.ChatPermissionReadOnly
		ctx := WithChatGovernance(baseCtx, func(context.Context) string { return liveMode }, nil)
		if err := CheckCall(ctx, "doc.write", false); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("expected denial while liveMode=read_only, got %v", err)
		}
		liveMode = model.ChatPermissionStandard
		if err := CheckCall(ctx, "doc.write", false); err != nil {
			t.Fatalf("expected allow after liveMode=standard, got %v", err)
		}
	})

	t.Run("approved_dispatch_resets_outer_governance", func(t *testing.T) {
		outer := WithChatGovernance(baseCtx, func(context.Context) string { return model.ChatPermissionReadOnly }, nil)
		outer = WithCallGuard(outer, func(context.Context, string, bool) error {
			return errors.ErrPermissionDenied.New("outer guard")
		})
		bgReset := WithApprovedBackgroundGovernance(outer, &RunPolicy{PermissionMode: model.ChatPermissionStandard})
		if got := PermissionModeFrom(bgReset); got != model.ChatPermissionStandard {
			t.Fatalf("PermissionModeFrom(bgReset) = %q, want standard", got)
		}
		if err := CheckCall(bgReset, "doc.write", false); err != nil {
			t.Fatalf("CheckCall(bgReset, doc.write) = %v, want nil", err)
		}
		if err := CheckCall(bgReset, SecretQuestionOperation, false); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("CheckCall(bgReset, ask_user.secret) = %v, want ErrPermissionDenied", err)
		}

		chatReset := WithApprovedChatGovernance(outer, func(context.Context) string { return model.ChatPermissionFullAccess }, nil)
		if got := PermissionModeFrom(chatReset); got != model.ChatPermissionFullAccess {
			t.Fatalf("PermissionModeFrom(chatReset) = %q, want full_access", got)
		}
		if err := CheckCall(chatReset, "webhook.manage", false); err != nil {
			t.Fatalf("CheckCall(chatReset, webhook.manage) = %v, want nil", err)
		}
	})
}
