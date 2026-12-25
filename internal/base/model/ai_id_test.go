package model

import (
	"testing"
)

func TestSkillIDValidationAndParsing(t *testing.T) {
	t.Parallel()
	chID := string(NewChannelID())
	fileID := string(NewFileID())

	validBare := []SkillID{"triage", "analyze-summary", "reply_style", "a1"}
	for _, raw := range validBare {
		if err := raw.Validate(); err != nil {
			t.Errorf("bare SkillID(%q).Validate() = %v, want nil", raw, err)
		}
		if !raw.IsBare() {
			t.Errorf("bare SkillID(%q).IsBare() = false, want true", raw)
		}
		if src, origin, local, ok := ParseExternalSkillID(raw); ok {
			t.Errorf("ParseExternalSkillID(%q) = (%q, %q, %q, true), want ok=false", raw, src, origin, local)
		}
	}

	validPlugin := []struct {
		id     SkillID
		origin string
		local  string
	}{
		{SkillID("acme.triage"), "acme", "triage"},
		{SkillID("my-pkg.analyze-summary"), "my-pkg", "analyze-summary"},
		{SkillID("pkg_1.rule_2"), "pkg_1", "rule_2"},
	}
	for _, tc := range validPlugin {
		if err := tc.id.Validate(); err != nil {
			t.Errorf("plugin SkillID(%q).Validate() = %v, want nil", tc.id, err)
		}
		if tc.id.IsBare() {
			t.Errorf("plugin SkillID(%q).IsBare() = true, want false", tc.id)
		}
		src, origin, local, ok := ParseExternalSkillID(tc.id)
		if !ok || src != "plugin" || origin != tc.origin || local != tc.local {
			t.Errorf("ParseExternalSkillID(%q) = (%q, %q, %q, %t), want (plugin, %q, %q, true)", tc.id, src, origin, local, ok, tc.origin, tc.local)
		}
	}

	chSkill := SkillID("channel." + chID + ".triage")
	if err := chSkill.Validate(); err != nil {
		t.Errorf("channel SkillID(%q).Validate() = %v, want nil", chSkill, err)
	}
	for _, shortCh := range []string{"ch_a3k9m2", "ch_a3k9m2p"} {
		shortSkill := SkillID("channel." + shortCh + ".triage")
		if err := shortSkill.Validate(); err != nil {
			t.Errorf("short channel SkillID(%q).Validate() = %v, want nil", shortSkill, err)
		}
		if src, origin, local, ok := ParseExternalSkillID(shortSkill); !ok || src != "channel" || origin != shortCh || local != "triage" {
			t.Errorf("ParseExternalSkillID(%q) = (%q, %q, %q, %t), want (channel, %q, triage, true)", shortSkill, src, origin, local, ok, shortCh)
		}
	}
	if chSkill.IsBare() {
		t.Errorf("channel SkillID(%q).IsBare() = true, want false", chSkill)
	}
	if src, origin, local, ok := ParseExternalSkillID(chSkill); !ok || src != "channel" || origin != chID || local != "triage" {
		t.Errorf("ParseExternalSkillID(%q) = (%q, %q, %q, %t), want (channel, %q, triage, true)", chSkill, src, origin, local, ok, chID)
	}

	invalid := []SkillID{
		"",
		"Triage",
		"1bad",
		"acme/triage",
		"acme:triage",
		".triage",
		"acme.",
		"acme.sub.triage",
		"channel.triage",
		"doc.triage",
		"skill.triage",
		"llm.triage",
		"agent.triage",
		"channel..triage",
		"channel.not_a_channel.triage",
		SkillID("channel." + fileID + ".triage"),
		SkillID("channel." + chID + "."),
		SkillID("channel." + chID + ".Bad"),
		SkillID("channel." + chID + ".sub.triage"),
		"acme.Bad",
		"Bad.triage",
	}
	for _, raw := range invalid {
		if err := raw.Validate(); err == nil {
			t.Errorf("invalid SkillID(%q).Validate() = nil, want error", raw)
		}
		if raw.IsBare() {
			t.Errorf("invalid SkillID(%q).IsBare() = true, want false", raw)
		}
		if src, origin, local, ok := ParseExternalSkillID(raw); ok {
			t.Errorf("ParseExternalSkillID(%q) = (%q, %q, %q, true), want ok=false", raw, src, origin, local)
		}
	}
}
