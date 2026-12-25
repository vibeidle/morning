package chat

import (
	"context"
	"encoding/json/jsontext"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/plugin"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/internal/testutil"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

// echoPromptEntries replies with the entries the model can know this turn: the session's frozen capability map
// adjusted by the host context delta at the tail of the latest user message.
func echoPromptEntries(names ...string) compactionModel {
	return func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
		var delta []string
		for _, m := range slices.Backward(req.Messages) {
			if m.Role == llm.RoleUser {
				delta = strings.Split(m.Text(), "\n")
				break
			}
		}
		var visible []string
		for _, name := range names {
			known := strings.Contains(req.Instructions, "- "+name+": ")
			for _, line := range delta {
				switch {
				case strings.HasPrefix(line, "Plugin entry added: "+name+": "):
					known = true
				case line == "Plugin entry removed: "+name:
					known = false
				}
			}
			if known {
				visible = append(visible, name)
			}
		}
		return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, strings.Join(visible, ", "))}, nil
	}
}

func (f *turnFixture) checkPromptEntries(t *testing.T, status, entries string) model.ChatMessage {
	t.Helper()
	turn := f.send(t, "Which entries can I use?")
	f.wait(t, turn)
	reply, err := f.store.ChatMessage(t.Context(), f.ref.SessionID, turn.MessageID)
	if err != nil {
		t.Fatal(err)
	}
	if reply.Status != status || reply.Content != entries {
		t.Errorf("Chat replied %s with %q; want %s with %q", reply.Status, reply.Content, status, entries)
	}
	return reply
}

func installPromptControl(t *testing.T, ctx context.Context, packages *plugin.Service) {
	t.Helper()
	entry := model.PluginTool{Script: "read.js", Description: "Read a value", ChatEntry: "Read a value", ReadOnly: true, InputSchema: jsontext.Value(`{"type":"object"}`), OutputSchema: jsontext.Value(`true`)}
	bundle := model.PluginBundle{Manifest: model.PluginManifest{Name: "control", Version: "1.0.0", Description: "Control plugin", Tools: map[string]model.PluginTool{"read": entry}}, Files: map[string][]byte{"read.js": []byte(`export default () => 1`)}}
	if _, err := packages.Install(ctx, bundle, ""); err != nil {
		t.Fatal(err)
	}
}

func TestChatPromptIsolatesInvalidDevTemplate(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		fixture := newTurnFixture(t, store, handle, echoPromptEntries("control.read", "draft-target.read"))
		packages, catalog := installChatRuntime(t, fixture, handle, t.TempDir())
		fixture.service.SetAgentHooks(packages.AgentHooks)
		ctx := morningtool.WithAccess(t.Context(), morningtool.Access{Subject: fixture.subject, Management: true})
		installPromptControl(t, ctx, packages)
		directory := t.TempDir()
		write := func(t *testing.T, name, contents string) {
			t.Helper()
			if err := os.WriteFile(filepath.Join(directory, name), []byte(contents), 0600); err != nil {
				t.Fatal(err)
			}
		}
		const valid = `{"name":"Items","fields":[{"name":"Label","kind":"text","primary":true}],"initialView":{"name":"List","fieldOrder":["Label"]}}`
		write(t, "plugin.json", `{"name":"draft-target","version":"1.0.0","description":"Draft target","templates":["items.data"],"tools":{"read":{"script":"read.js","description":"Read a draft","chatEntry":"Read a draft","inputSchema":{"type":"object"},"outputSchema":true,"readOnly":true}}}`)
		write(t, "read.js", `export default () => 1`)
		write(t, "items.data", valid)
		if _, err := packages.Install(ctx, model.PluginBundle{}, directory); err != nil {
			t.Fatal(err)
		}
		fixture.checkPromptEntries(t, model.MessageStatusSucceeded, "control.read, draft-target.read")
		for _, item := range []struct{ name, template, code, field string }{
			{"kind", strings.Replace(valid, `"kind":"text"`, `"kind":"texxt"`, 1), "invalid_config", "/fields/0/kind"},
			{"relation", strings.Replace(valid, `"primary":true}`, `"primary":true},{"name":"Related","kind":"relation","config":{"table":"/data/missing.data"}}`, 1), "not_found", "/fields/1/config/table"},
		} {
			t.Run(item.name, func(t *testing.T) {
				write(t, "items.data", item.template)
				_, err := catalog.Resolve(ctx, "draft-target.read")
				diagnostic := model.WorkspaceBusinessError(err)
				if diagnostic == nil || diagnostic.Code != item.code || diagnostic.FieldPath != item.field {
					t.Fatalf("explicit lookup: got %v; want %s at %s", err, item.code, item.field)
				}
				fixture.checkPromptEntries(t, model.MessageStatusSucceeded, "control.read")
				write(t, "items.data", valid)
				fixture.checkPromptEntries(t, model.MessageStatusSucceeded, "control.read, draft-target.read")
			})
		}
	})
}

func TestChatPromptReportsUnreadablePluginStorage(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		names := []string{"control.read", "storage-first.read", "storage-second.read"}
		fixture := newTurnFixture(t, store, handle, echoPromptEntries(names...))
		root := t.TempDir()
		packages, catalog := installChatRuntime(t, fixture, handle, root)
		fixture.service.SetAgentHooks(packages.AgentHooks)
		ctx := morningtool.WithAccess(t.Context(), morningtool.Access{Subject: fixture.subject, Management: true})
		installPromptControl(t, ctx, packages)
		for _, name := range []string{"storage-first", "storage-second"} {
			entry := model.PluginTool{Script: "read.js", Description: "Read a value", ChatEntry: "Read a value", ReadOnly: true, InputSchema: jsontext.Value(`{"type":"object"}`), OutputSchema: jsontext.Value(`true`)}
			bundle := model.PluginBundle{Manifest: model.PluginManifest{Name: name, Version: "1.0.0", Description: name + " storage", Tools: map[string]model.PluginTool{"read": entry}}, Files: map[string][]byte{"read.js": []byte(`export default () => 1`)}}
			if _, err := packages.Install(ctx, bundle, ""); err != nil {
				t.Fatal(err)
			}
		}
		checkReadable := func() {
			t.Helper()
			for _, name := range names[1:] {
				if value, err := catalog.Call(ctx, name, "", jsontext.Value(`{}`)); err != nil || value != "1" {
					t.Fatalf("%s returned %q, %v; want 1", name, value, err)
				}
			}
			fixture.checkPromptEntries(t, model.MessageStatusSucceeded, strings.Join(names, ", "))
		}
		checkReadable()
		restore := testutil.DenyRead(t, root)
		if _, err := os.ReadDir(root); !errors.Is(err, fs.ErrPermission) {
			t.Fatalf("shared directory: want permission error, got %v", err)
		}
		for _, name := range names[1:] {
			if _, err := catalog.Resolve(ctx, name); !errors.Is(err, fs.ErrPermission) {
				t.Fatalf("explicit lookup of %s: want permission error, got %v", name, err)
			}
		}
		before := len(fixture.messages(t))
		_, err := fixture.service.Start(t.Context(), fixture.subject, fixture.ref, model.OutboxContentItem{Type: "text", Content: "Which entries can I use?"}, nil)
		if message := errors.Describe(err).Message; !errors.Is(err, errors.ErrUnavailable) || message == "" || strings.Contains(message, root) {
			t.Errorf("expected an unavailable Chat start without the storage path, got %q (%v)", message, err)
		}
		if after := len(fixture.messages(t)); after != before {
			t.Errorf("rejected start wrote %d messages", after-before)
		}
		restore()
		checkReadable()
	})
}
