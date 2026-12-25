package tool

import (
	"context"
	"encoding/json/jsontext"
	"io"
	"os"
	"slices"
	"strings"
	"testing"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestCheckChatPermissionBuiltinRegistryMatrix(t *testing.T) {
	t.Parallel()
	registry, err := agenttool.NewRegistry(nil)
	if err != nil {
		t.Fatal(err)
	}
	catalog := NewCatalog(nil, nil, registry, nil)
	for _, entries := range [][]agenttool.Entry{
		ChannelEntries(nil, nil, nil),
		InboxEntries(nil, nil),
		LocalAgentEntries(nil, nil),
		MessageEntries(nil, nil),
		EntityEntries(nil, nil),
		OutboxEntries(nil, nil, contractOutboxChannels{}),
		FileEntries(nil, nil),
		BotEntries(nil, nil),
		AutomationEntries(nil, nil, nil),
		AttentionEntries(nil, nil),
		PendingActionEntries(nil, nil),
		AnalyzeEntries(nil, nil, nil),
		ModelEntries(nil, nil),
		SkillEntries(nil, nil),
		HTTPToolEntries(nil, nil),
		StorageEntries(nil, nil),
		APIKeyEntries(nil, nil),
		RemoteEntries(nil, nil),
		WebhookEntries(nil, nil),
		ChatEntries(nil, nil),
		WorkspaceEntries(nil, nil),
		SystemEntries(nil, SystemServices{}),
		catalog.Entries(),
	} {
		if err := registry.Register(entries...); err != nil {
			t.Fatal(err)
		}
	}

	defs := registry.Definitions()
	defs = append(defs,
		agenttool.ToolDefinition{ID: "execute", ReadOnly: false},
		agenttool.ToolDefinition{ID: "plugin.list", ReadOnly: true},
		agenttool.ToolDefinition{ID: "plugin.install", ReadOnly: false},
		agenttool.ToolDefinition{ID: "plugin.configure", ReadOnly: false},
		agenttool.ToolDefinition{ID: "plugin.control", ReadOnly: false},
	)

	expectedStandardWrites := []string{
		"analyze.map",
		"analyze.summarize",
		"automation.trial",
		"call",
		"chat.session",
		"doc.edit",
		"doc.manage",
		"doc.write",
		"execute",
		"file.save",
		"identity.annotate",
		"identity.relations.mutate",
		"outbox.draft",
		"person.mutate",
		"skill.save",
		"table.batch",
		"table.column",
		"table.create",
		"table.delete",
		"table.upsert",
		"table.view",
	}
	var actualStandardWrites []string

	for _, def := range defs {
		isContainer := def.ID == "search" || def.ID == "call" || def.ID == "execute"

		if err := CheckChatPermission(model.ChatPermissionFullAccess, def.ID, def.ReadOnly); err != nil {
			t.Errorf("full_access blocked %s (readOnly=%v): %v", def.ID, def.ReadOnly, err)
		}

		roErr := CheckChatPermission(model.ChatPermissionReadOnly, def.ID, def.ReadOnly)
		stdErr := CheckChatPermission(model.ChatPermissionStandard, def.ID, def.ReadOnly)
		if def.ReadOnly || isContainer {
			if roErr != nil {
				t.Errorf("read_only blocked allowed tool %s (readOnly=%v): %v", def.ID, def.ReadOnly, roErr)
			}
		} else {
			if !errors.Is(roErr, errors.ErrPermissionDenied) || !agenttool.IsCorrectable(roErr) || !agenttool.IsPolicyDenial(roErr) {
				t.Errorf("read_only must reject %s with Correctable ErrPermissionDenied, got %v", def.ID, roErr)
			} else {
				msg := roErr.Error()
				if !strings.Contains(msg, `"read_only"`) || !strings.Contains(msg, `"`+def.ID+`"`) || !strings.Contains(msg, "Full access") {
					t.Errorf("read_only denial for %s missing mode/op/Full access: %q", def.ID, msg)
				}
				if stdErr == nil {
					if !strings.Contains(msg, "Standard") {
						t.Errorf("read_only denial for standard-allowed %s must mention Standard: %q", def.ID, msg)
					}
				} else if strings.Contains(msg, "Standard") {
					t.Errorf("read_only denial for full_access-only %s must not recommend Standard: %q", def.ID, msg)
				}
			}
		}

		if def.ReadOnly {
			if stdErr != nil {
				t.Errorf("standard blocked read-only tool %s: %v", def.ID, stdErr)
			}
		} else if stdErr == nil {
			actualStandardWrites = append(actualStandardWrites, def.ID)
		} else if !errors.Is(stdErr, errors.ErrPermissionDenied) || !agenttool.IsCorrectable(stdErr) || !agenttool.IsPolicyDenial(stdErr) {
			t.Errorf("standard denial for %s must be Correctable ErrPermissionDenied, got %v", def.ID, stdErr)
		}
	}

	slices.Sort(actualStandardWrites)
	if !slices.Equal(actualStandardWrites, expectedStandardWrites) {
		t.Fatalf("standard non-read-only allowlist drift:\ngot:  %v\nwant: %v", actualStandardWrites, expectedStandardWrites)
	}

	for _, blocked := range []string{
		"outbox.send",
		"outbox.act",
		"bot.save",
		"bot.lifecycle",
		"pending_action.act",
		"automation.save",
		TriggerOperation,
		"run.manage",
		"run.start",
		"exec.start",
		"exec.kill",
		"httptool.save",
		"custom_webhook_post",
		"webhook.manage",
		"system.set",
		"model.provider",
		"chat.config",
		SecretQuestionOperation,
		"file.save.import_url",
		"file.save.delete",
		"channel.ch_1.send_email",
		"acme.write_external",
		"future.new_write_tool",
	} {
		for _, mode := range []string{"", model.ChatPermissionReadOnly, model.ChatPermissionStandard, "corrupted_mode"} {
			err := CheckChatPermission(mode, blocked, false)
			if !errors.Is(err, errors.ErrPermissionDenied) || !agenttool.IsCorrectable(err) {
				t.Errorf("mode=%q must deny %s with Correctable ErrPermissionDenied, got %v", mode, blocked, err)
				continue
			}
			msg := err.Error()
			if !strings.Contains(msg, `"`+blocked+`"`) || !strings.Contains(msg, "Full access") || strings.Contains(msg, "Standard") {
				t.Errorf("mode=%q denial for full_access-only %s has wrong guidance: %q", mode, blocked, msg)
			}
			if (mode == model.ChatPermissionReadOnly || mode == "corrupted_mode") && !strings.Contains(msg, `"read_only"`) {
				t.Errorf("mode=%q denial for %s missing read_only: %q", mode, blocked, msg)
			}
		}
		if err := CheckChatPermission(model.ChatPermissionFullAccess, blocked, false); err != nil {
			t.Errorf("full_access unexpectedly blocked %s: %v", blocked, err)
		}
	}

	for _, helper := range []string{"llm.generate", "agent.run", "text.markdownLinks", "schema.validate", "text.fold", "table.outputSchema", "views.post"} {
		for _, mode := range []string{model.ChatPermissionReadOnly, model.ChatPermissionStandard, model.ChatPermissionFullAccess} {
			if err := CheckChatPermission(mode, helper, true); err != nil {
				t.Errorf("mode=%q blocked read-only host helper %s: %v", mode, helper, err)
			}
		}
	}
}

type stubChatConfig struct {
	ChatConfiguration
	cfg           model.ChatConfig
	updateCalled  bool
	sessionCalled bool
}

func (s *stubChatConfig) Config(context.Context) (model.ChatConfig, error) { return s.cfg, nil }
func (s *stubChatConfig) UpdateConfig(_ context.Context, _ string, _ model.ChatChanges) (model.ChatConfig, error) {
	s.updateCalled = true
	return s.cfg, nil
}
func (s *stubChatConfig) CreateSession(_ context.Context, _, name string, _ ...model.ChatSessionUpdate) (model.ChatSession, error) {
	s.sessionCalled = true
	return model.ChatSession{ID: "s1", Name: name}, nil
}

type adminOnlyAccounts struct{}

func (adminOnlyAccounts) Get(_ context.Context, subject string) (*auth.Principal, error) {
	return &auth.Principal{Kind: auth.LocalAdmin, Subject: subject}, nil
}

func TestChatConfigAndSessionRejectPermissionModeSelfEscalation(t *testing.T) {
	t.Parallel()
	chatSvc := &stubChatConfig{cfg: model.ChatConfig{PermissionMode: model.ChatPermissionStandard}}
	entries := ChatEntries(adminOnlyAccounts{}, chatSvc)
	byID := map[string]agenttool.Entry{}
	for _, e := range entries {
		byID[e.Definition.ID] = e
	}
	ctx := WithAccess(t.Context(), Access{Subject: auth.LocalAdmin, Management: true, ChatSessionID: "s1", ChatMessageID: "m1"})

	out, err := byID["chat.list"].Execute(ctx, agenttool.ResolvedTool{ID: "chat.list", ReadOnly: true}, jsontext.Value(`{"kind":"config"}`))
	if err != nil || !strings.Contains(out, `"permissionMode":"standard"`) {
		t.Fatalf("chat.list config = (%s, %v), want permissionMode standard", out, err)
	}

	_, err = byID["chat.config"].Execute(ctx, agenttool.ResolvedTool{ID: "chat.config"}, jsontext.Value(`{"permissionMode":"full_access"}`))
	if !errors.Is(err, errors.ErrInvalidArgument) || !agenttool.IsCorrectable(err) {
		t.Fatalf("chat.config permissionMode err = %v (correctable=%v), want Correctable ErrInvalidArgument", err, agenttool.IsCorrectable(err))
	}
	if chatSvc.updateCalled {
		t.Fatal("chat.config should not call UpdateConfig when permissionMode is passed")
	}

	_, err = byID["chat.session"].Execute(ctx, agenttool.ResolvedTool{ID: "chat.session"}, jsontext.Value(`{"op":"create","permissionMode":"full_access"}`))
	if !errors.Is(err, errors.ErrInvalidArgument) || !agenttool.IsCorrectable(err) {
		t.Fatalf("chat.session permissionMode err = %v (correctable=%v), want Correctable ErrInvalidArgument", err, agenttool.IsCorrectable(err))
	}
	if chatSvc.sessionCalled {
		t.Fatal("chat.session should not call CreateSession when permissionMode is passed")
	}

	const askSecret = `{"questions":[{"id":"k","header":"Key","question":"Paste key","type":"secret","target":{"kind":"modelProviderAPIKey","providerID":"p1"}}]}`
	const askSingle = `{"questions":[{"id":"c","header":"Mode","question":"Continue?","type":"single","options":[{"id":"y","label":"Yes"},{"id":"n","label":"No"}]}]}`
	for _, mode := range []string{model.ChatPermissionReadOnly, model.ChatPermissionStandard} {
		guarded := WithCallGuard(ctx, ChatPermissionGuard(func(context.Context) string { return mode }))
		_, err = byID["ask_user"].Execute(guarded, agenttool.ResolvedTool{ID: "ask_user", ReadOnly: true}, jsontext.Value(askSecret))
		if !errors.Is(err, errors.ErrPermissionDenied) || !agenttool.IsCorrectable(err) {
			t.Fatalf("ask_user secret in %s: err=%v correctable=%v, want Correctable ErrPermissionDenied", mode, err, agenttool.IsCorrectable(err))
		}
		if !strings.Contains(err.Error(), `"`+mode+`"`) || !strings.Contains(err.Error(), `"`+SecretQuestionOperation+`"`) || !strings.Contains(err.Error(), "Full access") || strings.Contains(err.Error(), "Standard") {
			t.Fatalf("ask_user secret in %s returned misleading denial: %q", mode, err.Error())
		}
		_, err = byID["ask_user"].Execute(guarded, agenttool.ResolvedTool{ID: "ask_user", ReadOnly: true}, jsontext.Value(askSingle))
		if _, ok := errors.AsType[*agenttool.Deferred](err); !ok {
			t.Fatalf("ask_user single in %s: err=%v, want *Deferred", mode, err)
		}
	}
	fullCtx := WithCallGuard(ctx, ChatPermissionGuard(func(context.Context) string { return model.ChatPermissionFullAccess }))
	_, err = byID["ask_user"].Execute(fullCtx, agenttool.ResolvedTool{ID: "ask_user", ReadOnly: true}, jsontext.Value(askSecret))
	if _, ok := errors.AsType[*agenttool.Deferred](err); !ok {
		t.Fatalf("ask_user secret in full_access: err=%v, want *Deferred", err)
	}
}

type stubFiles struct {
	uploaded, imported, deleted int
}

func (s *stubFiles) Get(context.Context, base.FileID) (*model.File, error) { return &model.File{}, nil }
func (s *stubFiles) List(context.Context, model.FileFilter, model.Page) ([]model.File, int64, error) {
	return nil, 0, nil
}
func (s *stubFiles) Upload(_ context.Context, f *model.File, _ io.Reader) (*model.File, error) {
	s.uploaded++
	f.ID = base.NewFileID()
	return f, nil
}
func (s *stubFiles) UploadByURL(_ context.Context, f *model.File, _ string) (*model.File, error) {
	s.imported++
	f.ID = base.NewFileID()
	return f, nil
}
func (s *stubFiles) Delete(context.Context, base.FileID) error {
	s.deleted++
	return nil
}
func (s *stubFiles) OpenLocal(context.Context, *model.File) (*os.File, error) { return nil, nil }

func TestFileSaveSubOpPermissionGuards(t *testing.T) {
	t.Parallel()
	files := &stubFiles{}
	var fileSave agenttool.Entry
	for _, e := range FileEntries(adminOnlyAccounts{}, files) {
		if e.Definition.ID == "file.save" {
			fileSave = e
		}
	}
	baseCtx := WithAccess(t.Context(), Access{Subject: auth.LocalAdmin, Management: true})
	stdCtx := WithCallGuard(baseCtx, ChatPermissionGuard(func(context.Context) string { return model.ChatPermissionStandard }))

	if _, err := fileSave.Execute(stdCtx, agenttool.ResolvedTool{ID: "file.save"}, jsontext.Value(`{"op":"write","name":"note.txt","content":"hello"}`)); err != nil {
		t.Fatalf("file.save write in standard failed: %v", err)
	}
	if files.uploaded != 1 {
		t.Fatalf("uploaded = %d, want 1", files.uploaded)
	}
	for _, tc := range []struct {
		op, args string
	}{
		{"import_url", `{"op":"import_url","url":"https://example.com/a.txt"}`},
		{"delete", `{"op":"delete","fileID":"file_01j90000000000000000000001"}`},
	} {
		_, err := fileSave.Execute(stdCtx, agenttool.ResolvedTool{ID: "file.save"}, jsontext.Value(tc.args))
		if !errors.Is(err, errors.ErrPermissionDenied) || !agenttool.IsCorrectable(err) {
			t.Fatalf("file.save %s in standard: err=%v correctable=%v, want Correctable ErrPermissionDenied", tc.op, err, agenttool.IsCorrectable(err))
		}
	}
	if files.imported != 0 || files.deleted != 0 {
		t.Fatalf("blocked file.save ops executed: imported=%d deleted=%d", files.imported, files.deleted)
	}

	fullCtx := WithCallGuard(baseCtx, ChatPermissionGuard(func(context.Context) string { return model.ChatPermissionFullAccess }))
	if _, err := fileSave.Execute(fullCtx, agenttool.ResolvedTool{ID: "file.save"}, jsontext.Value(`{"op":"import_url","url":"https://example.com/a.txt"}`)); err != nil {
		t.Fatalf("file.save import_url in full_access failed: %v", err)
	}
	if _, err := fileSave.Execute(fullCtx, agenttool.ResolvedTool{ID: "file.save"}, jsontext.Value(`{"op":"delete","fileID":"file_01j90000000000000000000001"}`)); err != nil {
		t.Fatalf("file.save delete in full_access failed: %v", err)
	}
	if files.imported != 1 || files.deleted != 1 {
		t.Fatalf("full_access file.save ops: imported=%d deleted=%d, want 1, 1", files.imported, files.deleted)
	}
}

func TestCheckChatPermissionReadOnlyDenialTierGuidance(t *testing.T) {
	t.Parallel()
	for _, op := range []string{"doc.write", "outbox.draft"} {
		err := CheckChatPermission(model.ChatPermissionReadOnly, op, false)
		if !errors.Is(err, errors.ErrPermissionDenied) || !agenttool.IsCorrectable(err) {
			t.Fatalf("read_only %s: err=%v correctable=%v, want Correctable ErrPermissionDenied", op, err, agenttool.IsCorrectable(err))
		}
		msg := err.Error()
		if !strings.Contains(msg, `"read_only"`) || !strings.Contains(msg, `"`+op+`"`) || !strings.Contains(msg, "Standard") || !strings.Contains(msg, "Full access") {
			t.Fatalf("read_only %s denial = %q, want read_only, op, Standard, and Full access", op, msg)
		}
	}
	for _, op := range []string{SecretQuestionOperation, "outbox.send", "automation.save", "system.set", "file.save.delete"} {
		err := CheckChatPermission(model.ChatPermissionReadOnly, op, false)
		if !errors.Is(err, errors.ErrPermissionDenied) || !agenttool.IsCorrectable(err) {
			t.Fatalf("read_only %s: err=%v correctable=%v, want Correctable ErrPermissionDenied", op, err, agenttool.IsCorrectable(err))
		}
		msg := err.Error()
		if !strings.Contains(msg, `"read_only"`) || !strings.Contains(msg, `"`+op+`"`) || !strings.Contains(msg, "Full access") || strings.Contains(msg, "Standard") {
			t.Fatalf("read_only %s denial = %q, want read_only, op, Full access, and NO Standard", op, msg)
		}
	}
}
