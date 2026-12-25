package mention

import (
	"slices"
	"testing"
)

func TestPluginMentionParsingAndPlainText(t *testing.T) {
	t.Parallel()
	input := "Fix @[Weekly Stats](morning://plugins/weekly-stats) and compare with @[CRM](morning://plugins/crm-tracker) and @[Dup](morning://plugins/weekly-stats)"
	got := PluginNames(input)
	want := []string{"weekly-stats", "crm-tracker"}
	if !slices.Equal(got, want) {
		t.Fatalf("PluginNames=%v, want %v", got, want)
	}
	plain := FormatPlainText(input)
	if plain != "Fix @Weekly Stats and compare with @CRM and @Dup" {
		t.Fatalf("FormatPlainText=%q", plain)
	}
	if bad := PluginNames("Ignore @[Bad](morning://plugins/a/b) and @[Query](morning://plugins/foo?x=1)"); len(bad) != 0 {
		t.Fatalf("expected invalid plugin URIs to be ignored, got %v", bad)
	}
}
