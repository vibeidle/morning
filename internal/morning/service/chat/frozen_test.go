package chat

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/database"
)

func TestCapabilitySectionStaysWithinBudget(t *testing.T) {
	t.Parallel()
	capabilities := model.CapabilityMap{Channels: []model.CapabilityChannel{}}
	for i := range 80 {
		capabilities.Plugins = append(capabilities.Plugins, model.CapabilityPlugin{Name: fmt.Sprintf("plugin_%02d.run", i), Purpose: "Summarize the selected sessions into a weekly digest with owners and deadlines"})
	}
	text := capabilityText(capabilities)
	if tokens := llm.EstimateTokens(text); tokens > capabilityTokenBudget {
		t.Fatalf("capability section = %d tokens, budget %d", tokens, capabilityTokenBudget)
	}
	if !strings.Contains(text, "plugin_00.run") || strings.Contains(text, "plugin_79.run") || !strings.Contains(text, "find them with search") || !strings.HasSuffix(text, "prefer one execute script over repeated call.") {
		t.Fatalf("capability section:\n%s", text)
	}
	if empty := capabilityText(model.CapabilityMap{}); !strings.Contains(empty, "- none\n") || !strings.Contains(empty, "prefer one execute script") {
		t.Fatalf("empty capability section:\n%s", empty)
	}
	withMCP := capabilityText(model.CapabilityMap{
		MCP: []model.CapabilityMCP{
			{Slug: "kb", Name: "Knowledge Base", ToolCount: 3, HasResources: true, Summary: "Company docs"},
			{Slug: "notes", Name: "Notes", ToolCount: 1},
		},
	})
	for _, want := range []string{
		"- MCP Knowledge Base (mcp.kb.*, 3 tools, resources): Company docs\n",
		"- MCP Notes (mcp.notes.*, 1 tools)\n",
	} {
		if !strings.Contains(withMCP, want) {
			t.Fatalf("capability section missing %q:\n%s", want, withMCP)
		}
	}
}

func TestTurnContextIsTheDifferenceFromTheFrozenMap(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 3, 9, 0, 0, 0, time.Local)
	frozen := model.ChatFrozenContext{Capabilities: model.CapabilityMap{
		Plugins:  []model.CapabilityPlugin{{Name: "kept.run", Purpose: "kept"}, {Name: "gone.run", Purpose: "gone"}},
		Channels: []model.CapabilityChannel{{ID: "ch_same", Tools: []string{"x.list"}}, {ID: "ch_left", Tools: []string{"y.list"}}, {ID: "ch_changed", Tools: []string{"z.list"}}},
		MCP: []model.CapabilityMCP{
			{Slug: "same", Name: "Same", ToolCount: 2, Summary: "Unchanged"},
			{Slug: "gone", Name: "Gone", ToolCount: 1},
			{Slug: "changed", Name: "Changed", ToolCount: 1, HasResources: false, Summary: "Old"},
		},
	}}
	if got, want := turnContext(now, frozen, frozen.Capabilities, ""), "[morning host context]\nLocal date: "+now.Format("2006-01-02 (MST, -07:00)"); got != want {
		t.Fatalf("unchanged context = %q, want %q", got, want)
	}
	current := model.CapabilityMap{
		Plugins:  []model.CapabilityPlugin{{Name: "kept.run", Purpose: "kept"}, {Name: "new.run", Purpose: "fresh"}},
		Channels: []model.CapabilityChannel{{ID: "ch_same", Tools: []string{"x.list"}}, {ID: "ch_changed", Tools: []string{"z.list", "z.get"}}, {ID: "ch_new", Name: "Work", Tools: []string{"w.list"}}},
		MCP: []model.CapabilityMCP{
			{Slug: "same", Name: "Same", ToolCount: 2, Summary: "Unchanged"},
			{Slug: "changed", Name: "Changed", ToolCount: 3, HasResources: true, Summary: "Updated"},
			{Slug: "added", Name: "Added", ToolCount: 2, HasResources: true, Summary: "New server"},
		},
	}
	got := turnContext(now, frozen, current, "Skill body")
	for _, want := range []string{
		"Channel ch_changed tools are now: z.list, z.get",
		"Channel Work (ch_new) is now online with: w.list",
		"Channel ch_left is offline",
		"Plugin entry added: new.run: fresh",
		"Plugin entry removed: gone.run",
		"MCP server updated: Changed (mcp.changed.*, 3 tools, resources): Updated",
		"MCP server added: Added (mcp.added.*, 2 tools, resources): New server",
		"MCP server removed: Gone (mcp.gone.*)",
		"[invoked skills for this turn]\nSkill body",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("delta lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "ch_same") || strings.Contains(got, "kept.run") || strings.Contains(got, "mcp.same.*") {
		t.Fatalf("delta repeats unchanged capabilities:\n%s", got)
	}
}

func TestChatDefaultsToThirtyTwoModelSteps(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		requests, final := 0, false
		fixture := newTurnFixture(t, store, h, func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			requests++
			if req.DisableTools {
				final = true
				return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "Done.")}, nil
			}
			call := catalogCall(fmt.Sprintf("c%d", requests), "chat.list", []byte(`{"kind":"config"}`))
			return llm.Response{Status: "completed", ToolCalls: []llm.ToolCall{call}, Message: llm.Message{Role: llm.RoleAssistant, Parts: []llm.Part{{Type: llm.PartToolCall, ToolCall: &call}}}}, nil
		})
		fixture.service.settings = turnSettings{`{"timeoutSeconds":60}`}
		fixture.wait(t, fixture.send(t, "Keep checking"))
		if requests != 32 || !final {
			t.Fatalf("model requests = %d (final turn %v), want 32 ending with the tool-free final turn", requests, final)
		}
	})
}

func TestFrozenContextRefreshesOnVersionMismatch(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		var seenInstructions []string
		f := newTurnFixture(t, store, h, func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			seenInstructions = append(seenInstructions, req.Instructions)
			return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "ok")}, nil
		})
		f.service.settings = turnSettings{`{}`}
		staleJSON := `{"instructionsVersion":3,"instructions":"legacy prompt mentioning knowledge.query and analyze.watch","capabilities":{"plugins":[],"channels":[]},"workingDirectory":"/legacy"}`
		if err := store.SaveChatSessionFrozenContext(t.Context(), f.ref.SessionID, staleJSON); err != nil {
			t.Fatal(err)
		}
		f.wait(t, f.send(t, "hello"))
		if len(seenInstructions) != 1 {
			t.Fatalf("expected 1 model request, got %d", len(seenInstructions))
		}
		if strings.Contains(seenInstructions[0], "knowledge.query") || strings.Contains(seenInstructions[0], "analyze.watch") || strings.Contains(seenInstructions[0], "Chat working directory:") {
			t.Fatalf("stale frozen context was not refreshed: %s", seenInstructions[0])
		}
		for _, want := range []string{"automation.save", "morning.log", "analyze.map", "analyze.summarize", "/Temp/" + f.ref.SessionID + "/", "identity.get", "channel.sessions", "sourceID is not a sessionID", "/<skillID>"} {
			if !strings.Contains(seenInstructions[0], want) {
				t.Fatalf("refreshed instructions missing %q: %s", want, seenInstructions[0])
			}
		}
		persisted, err := store.ChatSession(t.Context(), f.ref.SessionID)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(persisted.FrozenContext, "knowledge.query") || !strings.Contains(persisted.FrozenContext, `"instructionsVersion":9`) {
			t.Fatalf("refreshed frozen_context was not persisted to DB: %s", persisted.FrozenContext)
		}
		sentinel := `{"instructionsVersion":9,"instructions":"persisted v9 sentinel","capabilities":{"plugins":[],"channels":[]}}`
		if err := store.SaveChatSessionFrozenContext(t.Context(), f.ref.SessionID, sentinel); err != nil {
			t.Fatal(err)
		}
		f.wait(t, f.send(t, "second"))
		if len(seenInstructions) != 2 || !strings.HasPrefix(seenInstructions[1], "persisted v9 sentinel") {
			t.Fatalf("expected second turn to use persisted v9 frozen context without recomputing, got: %q", seenInstructions[1])
		}

		v5JSON := `{"instructionsVersion":5,"instructions":"legacy v5 prompt: (always keep the .md suffix, default /bots/<slug>/SOUL.md)","capabilities":{"plugins":[],"channels":[]}}`
		if err := store.SaveChatSessionFrozenContext(t.Context(), f.ref.SessionID, v5JSON); err != nil {
			t.Fatal(err)
		}
		f.wait(t, f.send(t, "upgrade-v5"))
		if len(seenInstructions) != 3 {
			t.Fatalf("expected 3 model requests, got %d", len(seenInstructions))
		}
		if strings.Contains(seenInstructions[2], "keep the .md suffix") || !strings.Contains(seenInstructions[2], "default /bots/<dir>/SOUL") {
			t.Fatalf("v5 frozen context was not upgraded to v9: %s", seenInstructions[2])
		}

		v8JSON := `{"instructionsVersion":8,"instructions":"legacy v8 prompt without mcp.manage guidance","capabilities":{"plugins":[],"channels":[]}}`
		if err := store.SaveChatSessionFrozenContext(t.Context(), f.ref.SessionID, v8JSON); err != nil {
			t.Fatal(err)
		}
		f.wait(t, f.send(t, "upgrade-v8"))
		if len(seenInstructions) != 4 {
			t.Fatalf("expected 4 model requests, got %d", len(seenInstructions))
		}
		for _, want := range []string{"bot.ask({botID, prompt})", "morning://bots/{botID}", "writing /<skillID> in its SOUL", "the prompt field of an Automation's agent action", "mcp.<slug>.<tool>", "mcp.list({includeAll:true})", "mcp.manage", "MCP credentials are the exception to the secret-question rule"} {
			if !strings.Contains(seenInstructions[3], want) {
				t.Fatalf("v8→v9 upgraded instructions missing %q: %s", want, seenInstructions[3])
			}
		}
		persistedV9, err := store.ChatSession(t.Context(), f.ref.SessionID)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(persistedV9.FrozenContext, `"instructionsVersion":9`) {
			t.Fatalf("v9 frozen_context was not persisted after v8 upgrade: %s", persistedV9.FrozenContext)
		}
		f.wait(t, f.send(t, "reuse-v9"))
		if len(seenInstructions) != 5 || seenInstructions[4] != seenInstructions[3] {
			t.Fatalf("expected fifth turn to reuse persisted v9 instructions without recomputing")
		}
	})
}

// TestBuiltinMapIsFrozenBeforeDynamicCapabilities checks that a session's instructions carry the built-in
// domain map ahead of the dynamic section and that the second turn reuses the first turn's text exactly.
func TestBuiltinMapIsFrozenBeforeDynamicCapabilities(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		var instructions []string
		f := newTurnFixture(t, store, h, func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			instructions = append(instructions, req.Instructions)
			return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "ok")}, nil
		})
		f.service.settings = turnSettings{`{}`}
		f.wait(t, f.send(t, "first"))
		f.wait(t, f.send(t, "second"))
		if len(instructions) != 2 {
			t.Fatalf("model requests = %d, want 2", len(instructions))
		}
		first := instructions[0]
		mapAt := strings.Index(first, "Built-in tools (domain.action; * read-only):")
		dynamicAt := strings.Index(first, capabilityText(model.CapabilityMap{})[:24])
		if mapAt < 0 || dynamicAt < 0 || mapAt > dynamicAt {
			t.Fatalf("built-in map at %d, dynamic section at %d:\n%s", mapAt, dynamicAt, first)
		}
		builtins := f.service.builtinMap()
		if !strings.Contains(first, builtins) || len(builtins) > 1100 {
			t.Fatalf("frozen built-in map (%d bytes) missing or over 1100 bytes:\n%s", len(builtins), builtins)
		}
		if instructions[1] != first {
			t.Fatalf("second turn instructions differ from the frozen first turn:\n%s\n---\n%s", first, instructions[1])
		}
	})
}

type chatPromptOutboxChannels struct{ morningtool.OutboxChannels }

// TestChatPromptUsesV6ToolActionProtocol verifies the tool action protocol:
// chatPrompt instructs kind:"tool" + tool and never the retired kind:"function".
func TestChatPromptUsesV6ToolActionProtocol(t *testing.T) {
	t.Parallel()
	prompt := chatPrompt("sess_m10")
	if strings.Contains(prompt, `kind:"function"`) {
		t.Fatalf("chatPrompt still contains retired kind:\"function\": %s", prompt)
	}
	if !strings.Contains(prompt, `action {kind:"tool", tool, input}`) {
		t.Fatalf("chatPrompt missing v6 tool action guidance: %s", prompt)
	}
}

func (chatPromptOutboxChannels) ToolTimeoutMax() time.Duration { return time.Minute }

func TestChatPromptToolReferencesExistInBuiltins(t *testing.T) {
	t.Parallel()
	registry, err := agenttool.NewRegistry(nil)
	if err != nil {
		t.Fatal(err)
	}
	catalog := morningtool.NewCatalog(nil, nil, registry, nil)
	for _, entries := range [][]agenttool.Entry{
		morningtool.ChannelEntries(nil, nil, nil),
		morningtool.InboxEntries(nil, nil),
		morningtool.LocalAgentEntries(nil, nil),
		morningtool.MessageEntries(nil, nil),
		morningtool.EntityEntries(nil, nil),
		morningtool.OutboxEntries(nil, nil, chatPromptOutboxChannels{}),
		morningtool.FileEntries(nil, nil),
		morningtool.BotEntries(nil, nil),
		morningtool.AutomationEntries(nil, nil, nil),
		morningtool.AttentionEntries(nil, nil),
		morningtool.PendingActionEntries(nil, nil),
		morningtool.AnalyzeEntries(nil, nil, nil),
		morningtool.ModelEntries(nil, nil),
		morningtool.SkillEntries(nil, nil),
		morningtool.HTTPToolEntries(nil, nil),
		morningtool.MCPEntries(nil, nil),
		morningtool.StorageEntries(nil, nil),
		morningtool.APIKeyEntries(nil, nil),
		morningtool.RemoteEntries(nil, nil),
		morningtool.WebhookEntries(nil, nil),
		morningtool.ChatEntries(nil, nil),
		morningtool.WorkspaceEntries(nil, nil),
		morningtool.SystemEntries(nil, morningtool.SystemServices{}),
		catalog.Entries(),
	} {
		if err := registry.Register(entries...); err != nil {
			t.Fatal(err)
		}
	}
	registered := map[string]bool{}
	for _, def := range registry.Definitions() {
		registered[def.ID] = true
	}

	nonToolRefs := map[string]bool{
		"domain.action": true,
		"morning.call":  true,
		"morning.log":   true,
	}
	pattern := regexp.MustCompile(`\b[a-z][a-z0-9_]*\.[a-z][a-z0-9_]*\b`)
	prompt := chatPrompt("sess_contract")
	matches := pattern.FindAllString(prompt, -1)
	if len(matches) == 0 {
		t.Fatal("expected tool references in chatPrompt")
	}
	for _, id := range matches {
		if nonToolRefs[id] {
			continue
		}
		if !registered[id] {
			t.Errorf("chatPrompt references unregistered tool %q", id)
		}
	}
	for _, removed := range []string{"reset_circuit", "tools?", "outboundMode", "replyTarget", "actionApprovalMode", "toolsMode", "maxTokensPerRun", "budgetTokensPerHour", "allowedTools", "send directly", "by default; after confirmation", "dry-run it", "only after explicit user confirmation", "keep the .md suffix", "SOUL.md", "skillIDs?"} {
		if strings.Contains(prompt, removed) {
			t.Errorf("chatPrompt must not advertise removed contract token %q", removed)
		}
	}
	for _, required := range []string{"permissionMode", "read_only", "standard", "full_access", "enabled by default"} {
		if !strings.Contains(prompt, required) {
			t.Errorf("chatPrompt missing contract token %q", required)
		}
	}
}
