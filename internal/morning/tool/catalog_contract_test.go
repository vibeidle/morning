package tool

import (
	"bytes"
	"encoding/json/jsontext"
	"slices"
	"strings"
	"testing"
	"time"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/id"
)

type contractOutboxChannels struct{ OutboxChannels }

func (contractOutboxChannels) ToolTimeoutMax() time.Duration { return time.Minute }

func TestBuiltinToolCatalogContract(t *testing.T) {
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
		MCPEntries(nil, nil),
		WorkspaceEntries(nil, nil),
		SystemEntries(nil, SystemServices{}),
		catalog.Entries(),
	} {
		if err := registry.Register(entries...); err != nil {
			t.Fatal(err)
		}
	}

	defs := registry.Definitions()
	if len(defs) == 0 {
		t.Fatal("expected registered built-in tool definitions")
	}

	for _, def := range defs {
		raw := bytes.TrimSpace(def.InputSchema)
		if len(raw) == 0 {
			t.Errorf("%s: missing input schema", def.ID)
			continue
		}
		compact := jsontext.Value(append([]byte(nil), raw...))
		if err := compact.Compact(); err != nil {
			t.Errorf("%s: invalid JSON schema: %v", def.ID, err)
			continue
		}
		if strings.Contains(string(compact), "$defs") {
			t.Errorf("%s: compact input schema must not contain $defs: %s", def.ID, compact)
		}

		if slices.Contains(model.ChatTools, base.ToolID(def.ID)) {
			continue
		}
		domain, action, ok := strings.Cut(def.ID, ".")
		if !ok || domain == "" || action == "" || !id.ValidToolName(def.ID) {
			t.Errorf("%s: non-direct built-in tool must match <domain>.<action>", def.ID)
			continue
		}
		if def.Domain != domain {
			t.Errorf("%s: Domain = %q, want %q", def.ID, def.Domain, domain)
		}
		if !model.ReservedPackageNamespace(domain) {
			t.Errorf("%s: domain %q is not reserved in model.ReservedPackageNamespace", def.ID, domain)
		}
	}

	builtinMap := BuiltinCapabilityText(defs)
	if len(builtinMap) > 1100 {
		t.Errorf("BuiltinCapabilityText is %d bytes (want <= 1100):\n%s", len(builtinMap), builtinMap)
	}
	if !strings.Contains(builtinMap, "\nmcp: list* manage resource_list* resource_read* resource_templates*") {
		t.Errorf("BuiltinCapabilityText missing mcp domain actions:\n%s", builtinMap)
	}
}
