package model

import (
	"slices"
	"testing"
)

func TestLocalAgentSpecs(t *testing.T) {
	t.Parallel()
	specs := LocalAgentSpecs()
	if len(specs) != 4 {
		t.Fatalf("len(LocalAgentSpecs()) = %d, want 4", len(specs))
	}
	want := []LocalAgentSpec{
		{Agent: "claude", ChannelType: "claude-code", Title: "Claude Code"},
		{Agent: "codex", ChannelType: "codex", Title: "Codex"},
		{Agent: "pi", ChannelType: "pi", Title: "Pi"},
		{Agent: "agy", ChannelType: "antigravity", Title: "Antigravity"},
	}
	for i, spec := range want {
		if specs[i] != spec {
			t.Fatalf("specs[%d] = %+v, want %+v", i, specs[i], spec)
		}
		got, ok := LookupLocalAgent(spec.Agent)
		if !ok || got != spec {
			t.Fatalf("LookupLocalAgent(%q) = (%+v, %v), want (%+v, true)", spec.Agent, got, ok, spec)
		}
		byType, ok := LookupLocalAgentByChannelType(spec.ChannelType)
		if !ok || byType != spec {
			t.Fatalf("LookupLocalAgentByChannelType(%q) = (%+v, %v), want (%+v, true)", spec.ChannelType, byType, ok, spec)
		}
		if !IsLocalAgentChannelType(spec.ChannelType) {
			t.Fatalf("IsLocalAgentChannelType(%q) = false, want true", spec.ChannelType)
		}
	}
	if _, ok := LookupLocalAgent("opencode"); ok {
		t.Fatal("LookupLocalAgent(opencode) succeeded, want false for retired agent")
	}
	if _, ok := LookupLocalAgentByChannelType(ChannelTypeOpenCode); ok {
		t.Fatal("LookupLocalAgentByChannelType(opencode) succeeded, want false for retired agent")
	}
	if !IsLocalAgentChannelType(ChannelTypeOpenCode) {
		t.Fatal("IsLocalAgentChannelType(opencode) = false, want true for historical channel isolation")
	}
	channelTypes := LocalAgentChannelTypes()
	for _, wantType := range []string{ChannelTypeClaudeCode, ChannelTypeCodex, ChannelTypeOpenCode, ChannelTypePi, ChannelTypeAntigravity} {
		if !slices.Contains(channelTypes, wantType) {
			t.Fatalf("LocalAgentChannelTypes() = %v, missing %q", channelTypes, wantType)
		}
	}
	if _, ok := LookupLocalAgent("unknown"); ok {
		t.Fatal("LookupLocalAgent(unknown) succeeded")
	}
	if IsLocalAgentChannelType("morning-cli") || IsLocalAgentChannelType("discord") {
		t.Fatal("unexpected local agent channel type match")
	}
}
