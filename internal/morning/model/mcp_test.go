package model

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/id"
)

func TestMCPServerID(t *testing.T) {
	t.Parallel()

	sid := base.NewMCPServerID()
	if err := sid.Validate(); err != nil {
		t.Fatalf("NewMCPServerID().Validate() = %v, want nil", err)
	}
	if !strings.HasPrefix(string(sid), string(base.MCPServerPrefix)+"_") {
		t.Fatalf("NewMCPServerID() = %q, want prefix %q_", sid, base.MCPServerPrefix)
	}

	invalid := []base.MCPServerID{
		"",
		"mcp_",
		base.MCPServerID(base.NewBotID()),
		base.MCPServerID(id.New(base.MCPServerPrefix)),
		"mcp_notavalidtypeid",
	}
	for _, raw := range invalid {
		if err := raw.Validate(); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Errorf("MCPServerID(%q).Validate() = %v, want ErrInvalidArgument", raw, err)
		}
	}
}

func TestValidMCPServerSlug(t *testing.T) {
	t.Parallel()

	valid := []string{
		"a",
		"0",
		"kb",
		"magpie-hub",
		"feishu_docs_1",
		"a" + strings.Repeat("b", 31),
	}
	for _, slug := range valid {
		if !ValidMCPServerSlug(slug) {
			t.Errorf("ValidMCPServerSlug(%q) = false, want true", slug)
		}
	}

	invalid := []string{
		"",
		"-kb",
		"_kb",
		"KB",
		"kb.docs",
		"kb/docs",
		"kb docs",
		"知识库",
		"a" + strings.Repeat("b", 32),
		"kb\x00",
	}
	for _, slug := range invalid {
		if ValidMCPServerSlug(slug) {
			t.Errorf("ValidMCPServerSlug(%q) = true, want false", slug)
		}
	}
}

func TestIsMCPServerToolAndParse(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		wantOK   bool
		wantSlug string
		wantRaw  string
	}{
		{name: "mcp.kb.search", wantOK: true, wantSlug: "kb", wantRaw: "search"},
		{name: "mcp.magpie-hub.doc.read", wantOK: true, wantSlug: "magpie-hub", wantRaw: "doc.read"},
		{name: "mcp.list", wantOK: false},
		{name: "mcp.resource_list", wantOK: false},
		{name: "mcp.resource_templates", wantOK: false},
		{name: "mcp.resource_read", wantOK: false},
		{name: "mcp.", wantOK: false},
		{name: "mcp..search", wantOK: false},
		{name: "mcp.kb.", wantOK: false},
		{name: "bot.save", wantOK: false},
		{name: "", wantOK: false},
	}
	for _, tc := range cases {
		if got := IsMCPServerTool(tc.name); got != tc.wantOK {
			t.Errorf("IsMCPServerTool(%q) = %v, want %v", tc.name, got, tc.wantOK)
		}
		slug, raw, ok := ParseMCPServerTool(tc.name)
		if ok != tc.wantOK || slug != tc.wantSlug || raw != tc.wantRaw {
			t.Errorf("ParseMCPServerTool(%q) = (%q, %q, %v), want (%q, %q, %v)",
				tc.name, slug, raw, ok, tc.wantSlug, tc.wantRaw, tc.wantOK)
		}
	}
}

func TestEffectiveMCPToolMode(t *testing.T) {
	t.Parallel()

	allModes := []string{MCPServerModeDisabled, MCPServerModeEnabled, MCPServerModeOnDemand}
	overrides := []string{"", MCPServerModeDisabled, MCPServerModeEnabled, MCPServerModeOnDemand, "invalid_override"}

	for _, serverMode := range allModes {
		for _, ov := range overrides {
			var tm map[string]string
			if ov != "" {
				tm = map[string]string{"tool_a": ov}
			}
			got := EffectiveMCPToolMode(serverMode, tm, "tool_a")
			var want string
			switch {
			case serverMode == MCPServerModeDisabled:
				want = MCPServerModeDisabled
			case ValidMCPServerMode(ov):
				want = ov
			default:
				want = serverMode
			}
			if got != want {
				t.Errorf("EffectiveMCPToolMode(%q, {%q}, tool_a) = %q, want %q", serverMode, ov, got, want)
			}
		}
	}

	if got := EffectiveMCPToolMode(MCPServerModeOnDemand, map[string]string{"other": MCPServerModeEnabled}, "missing"); got != MCPServerModeOnDemand {
		t.Fatalf("absent tool got %q, want %q", got, MCPServerModeOnDemand)
	}
}

func TestValidateMCPURL(t *testing.T) {
	t.Parallel()

	valid := []string{
		"http://127.0.0.1:3425/mcp/magpie/hub",
		"https://mcp.example.com/v1/mcp?foo=bar",
		"http://[::1]:8080/mcp",
	}
	for _, raw := range valid {
		if err := ValidateMCPURL(raw); err != nil {
			t.Errorf("ValidateMCPURL(%q) = %v, want nil", raw, err)
		}
	}

	invalid := []string{
		"",
		"   ",
		" https://mcp.example.com/mcp",
		"ftp://mcp.example.com/mcp",
		"stdio://npx",
		"http:///no-host",
		"http://:8080/no-hostname",
		"http:opaque",
		"https://user:pass@mcp.example.com/mcp",
		"https://user@mcp.example.com/mcp",
		"https://@mcp.example.com/mcp",
		"https://mcp.example.com/mcp\nX-Inject: 1",
		"https://mcp.example.com/mcp\x00",
	}
	for _, raw := range invalid {
		if err := ValidateMCPURL(raw); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Errorf("ValidateMCPURL(%q) = %v, want ErrInvalidArgument", raw, err)
		}
	}
}

func TestValidateMaskAndMergeMCPHeaders(t *testing.T) {
	t.Parallel()

	valid := map[string]string{
		"Authorization": "Bearer sk-1234567890abcdef",
		"X-Tenant-ID":   "acme",
	}
	if err := ValidateMCPHeaders(valid); err != nil {
		t.Fatalf("ValidateMCPHeaders(valid) = %v, want nil", err)
	}

	for _, forbidden := range []string{
		"Host",
		"host",
		"Content-Length",
		"Mcp-Session-Id",
		"MCP-SESSION-ID",
		"Mcp-Protocol-Version",
		"Origin",
		"Sec-Fetch-Site",
		"sec-fetch-mode",
	} {
		if err := ValidateMCPHeaders(map[string]string{forbidden: "x"}); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Errorf("ValidateMCPHeaders(%q) = %v, want ErrInvalidArgument", forbidden, err)
		}
	}

	for _, bad := range []map[string]string{
		{"": "val"},
		{"Bad Name": "val"},
		{"X-Test": "bad\r\nvalue"},
		{"X-Test": "bad\x00value"},
		{"Authorization": "a", "authorization": "b"},
	} {
		if err := ValidateMCPHeaders(bad); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Errorf("ValidateMCPHeaders(%v) = %v, want ErrInvalidArgument", bad, err)
		}
	}

	exact32 := make(map[string]string, 32)
	for i := range 32 {
		exact32[fmt.Sprintf("X-Header-%d", i)] = "v"
	}
	if err := ValidateMCPHeaders(exact32); err != nil {
		t.Fatalf("ValidateMCPHeaders(32) = %v, want nil", err)
	}
	exact32["X-Header-32"] = "v"
	if err := ValidateMCPHeaders(exact32); !errors.Is(err, errors.ErrInvalidArgument) {
		t.Fatalf("ValidateMCPHeaders(33) = %v, want ErrInvalidArgument", err)
	}

	masked := MaskMCPHeaders(valid)
	if masked["Authorization"] != MaskKey(valid["Authorization"]) {
		t.Fatalf("masked Authorization = %q, want %q", masked["Authorization"], MaskKey(valid["Authorization"]))
	}
	if masked["X-Tenant-ID"] != "****" {
		t.Fatalf("masked X-Tenant-ID = %q, want ****", masked["X-Tenant-ID"])
	}

	merged, err := MergeMCPHeaders(valid, map[string]string{
		"Authorization": masked["Authorization"],
		"X-New":         "fresh",
	}, false)
	if err != nil {
		t.Fatalf("MergeMCPHeaders(urlChanged=false) = %v", err)
	}
	if merged["Authorization"] != valid["Authorization"] || merged["X-New"] != "fresh" {
		t.Fatalf("unexpected merged headers: %+v", merged)
	}
	if _, ok := merged["X-Tenant-ID"]; ok {
		t.Fatalf("missing key X-Tenant-ID should have been removed: %+v", merged)
	}

	if _, err := MergeMCPHeaders(valid, map[string]string{
		"Authorization": masked["Authorization"],
	}, true); !errors.Is(err, errors.ErrInvalidArgument) {
		t.Fatalf("MergeMCPHeaders(urlChanged=true with mask) = %v, want ErrInvalidArgument", err)
	}

	reentered, err := MergeMCPHeaders(valid, map[string]string{
		"Authorization": "Bearer new-token-9876543210",
	}, true)
	if err != nil || reentered["Authorization"] != "Bearer new-token-9876543210" {
		t.Fatalf("MergeMCPHeaders(urlChanged=true reentered) = %+v, %v", reentered, err)
	}
	cleared, err := MergeMCPHeaders(valid, map[string]string{}, true)
	if err != nil || len(cleared) != 0 {
		t.Fatalf("MergeMCPHeaders(urlChanged=true cleared) = %+v, %v", cleared, err)
	}
}

func TestValidateMCPToolModes(t *testing.T) {
	t.Parallel()

	clean, err := ValidateMCPToolModes(map[string]string{
		"kb_search": MCPServerModeEnabled,
		"run_code":  MCPServerModeDisabled,
		"doc_write": MCPServerModeOnDemand,
	})
	if err != nil || len(clean) != 3 {
		t.Fatalf("ValidateMCPToolModes(valid) = %+v, %v", clean, err)
	}

	for _, bad := range []map[string]string{
		{"": MCPServerModeEnabled},
		{"   ": MCPServerModeEnabled},
		{"a\x00b": MCPServerModeEnabled},
		{"kb_search": "inherit"},
		{"kb_search": "unknown"},
	} {
		if _, err := ValidateMCPToolModes(bad); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Errorf("ValidateMCPToolModes(%v) = %v, want ErrInvalidArgument", bad, err)
		}
	}
}

func TestNormalizeMCPBindings(t *testing.T) {
	t.Parallel()

	s1 := base.NewMCPServerID()
	s2 := base.NewMCPServerID()

	empty, err := NormalizeMCPBindings(nil)
	if err != nil || empty == nil || len(empty) != 0 {
		t.Fatalf("NormalizeMCPBindings(nil) = %#v, %v", empty, err)
	}

	got, err := NormalizeMCPBindings([]MCPBinding{
		{ServerID: s1, AllTools: true, Tools: []string{"ignored"}},
		{ServerID: s2, AllTools: false, Tools: []string{"  kb_search ", "", "   ", "kb_search", "renamed_future_tool"}},
	})
	if err != nil {
		t.Fatalf("NormalizeMCPBindings(valid) = %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("len(got) = %d, want 2", len(got))
	}
	if !got[0].AllTools || got[0].Tools != nil {
		t.Fatalf("allTools binding should clear tools: %+v", got[0])
	}
	if got[1].AllTools || !slices.Equal(got[1].Tools, []string{"kb_search", "renamed_future_tool"}) {
		t.Fatalf("normalized tools = %+v", got[1])
	}

	badCases := [][]MCPBinding{
		{{ServerID: "", AllTools: true}},
		{{ServerID: "bot_bad", AllTools: true}},
		{{ServerID: s1, AllTools: true}, {ServerID: s1, AllTools: false, Tools: []string{"a"}}},
		{{ServerID: s1, AllTools: false, Tools: []string{"", "   "}}},
		{{ServerID: s1, AllTools: false}},
		{{ServerID: s1, AllTools: false, Tools: []string{"a\x00b"}}},
	}
	for i, tc := range badCases {
		if _, err := NormalizeMCPBindings(tc); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Errorf("badCase[%d] err = %v, want ErrInvalidArgument", i, err)
		}
	}
}

func TestBotAndAutomationDecodeMCPBindingsAndComparability(t *testing.T) {
	t.Parallel()

	// BotChanges must remain comparable with == (used by tool/bot.go).
	var zero BotChanges
	if zero != (BotChanges{}) {
		t.Fatal("zero BotChanges not equal to empty struct")
	}
	bindings := []MCPBinding{{ServerID: base.NewMCPServerID(), AllTools: true}}
	withBindings := BotChanges{MCPBindings: &bindings}
	if withBindings == (BotChanges{}) {
		t.Fatal("BotChanges with MCPBindings should not equal empty struct")
	}

	// Safe decoding on SQL NULL and invalid JSON shapes.
	var bot Bot
	if got := bot.DecodeMCPBindings(); got == nil || len(got) != 0 {
		t.Fatalf("zero Bot.DecodeMCPBindings() = %#v, want empty slice", got)
	}
	var auto Automation
	if got := auto.DecodeMCPBindings(); got == nil || len(got) != 0 {
		t.Fatalf("zero Automation.DecodeMCPBindings() = %#v, want empty slice", got)
	}
	badShape, err := sqltype.ParseJSON([]byte(`{"not":"an-array"}`))
	if err != nil {
		t.Fatal(err)
	}
	bot.MCPBindings = badShape
	auto.MCPBindings = badShape
	if got := bot.DecodeMCPBindings(); got == nil || len(got) != 0 {
		t.Fatalf("malformed Bot.DecodeMCPBindings() = %#v, want empty slice", got)
	}
	if got := auto.DecodeMCPBindings(); got == nil || len(got) != 0 {
		t.Fatalf("malformed Automation.DecodeMCPBindings() = %#v, want empty slice", got)
	}

	encoded, err := sqltype.EncodeJSON(bindings)
	if err != nil {
		t.Fatal(err)
	}
	bot.MCPBindings = encoded
	auto.MCPBindings = encoded
	if got := bot.DecodeMCPBindings(); len(got) != 1 || got[0].ServerID != bindings[0].ServerID || !got[0].AllTools {
		t.Fatalf("Bot.DecodeMCPBindings() = %+v", got)
	}
	if got := auto.DecodeMCPBindings(); len(got) != 1 || got[0].ServerID != bindings[0].ServerID || !got[0].AllTools {
		t.Fatalf("Automation.DecodeMCPBindings() = %+v", got)
	}
}
