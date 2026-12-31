package http

import (
	"testing"

	"github.com/vibeidle/morning/internal/plugin/scan"
)

func TestPluginScanFindingsRespPreservesNilEmptyAndAggregatedFields(t *testing.T) {
	t.Parallel()

	if got := pluginScanFindingsResp(nil); got != nil {
		t.Fatalf("expected nil slice for nil input, got %#v", got)
	}
	if got := pluginScanFindingsResp([]scan.Finding{}); got == nil || len(got) != 0 {
		t.Fatalf("expected non-nil empty slice for empty input, got %#v", got)
	}

	got := pluginScanFindingsResp([]scan.Finding{
		{
			Severity: scan.SeverityNote,
			Category: scan.CategoryExternalNetwork,
			File:     "functions/a.js",
			Line:     12,
			Snippet:  "fetch('https://api.telegram.org/bot')",
			Message:  "External network host referenced: api.telegram.org",
			Count:    12,
			Target:   "api.telegram.org",
			Locations: []scan.FindingLocation{
				{File: "functions/a.js", Line: 12, Snippet: "fetch('https://api.telegram.org/bot')"},
				{File: "functions/b.js", Line: 8, Snippet: "fetch('https://api.telegram.org/getMe')"},
			},
		},
	})
	if len(got) != 1 {
		t.Fatalf("len(got) = %d, want 1", len(got))
	}
	if got[0].Count != 12 || got[0].Target != "api.telegram.org" {
		t.Fatalf("unexpected count/target: %+v", got[0])
	}
	if len(got[0].Locations) != 2 || got[0].Locations[1].File != "functions/b.js" || got[0].Locations[1].Line != 8 {
		t.Fatalf("unexpected locations: %+v", got[0].Locations)
	}
}
