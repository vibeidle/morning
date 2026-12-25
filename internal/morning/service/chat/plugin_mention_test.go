package chat

import (
	"context"
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/morning/model"
)

func TestExpandPluginMentionsInjectsMetadataAndErrors(t *testing.T) {
	t.Parallel()
	svc := &Service{}
	svc.SetPluginMentionResolver(func(_ context.Context, name string) (model.PluginMentionContext, bool, error) {
		if name != "weekly-stats" {
			return model.PluginMentionContext{}, false, nil
		}
		return model.PluginMentionContext{
			Name:         "weekly-stats",
			Origin:       model.PluginOriginLocal,
			Version:      "0.1.0-local",
			RiskLevel:    model.PluginRiskSandboxed,
			Enabled:      true,
			Digest:       "abc123",
			Description:  "Weekly KPI summary",
			Pages:        []string{"main"},
			ViewError:    "index.html:12:4: syntax error",
			RecentErrors: []string{"index.html:12:4: Unexpected token"},
		}, true, nil
	})

	expanded, err := svc.expandPluginMentions(t.Context(), "Please fix @[Weekly Stats](morning://plugins/weekly-stats) and ignore @[Missing](morning://plugins/does-not-exist)")
	if err != nil {
		t.Fatalf("expandPluginMentions: %v", err)
	}
	for _, want := range []string{`"name":"weekly-stats"`, `"origin":"local"`, `"digest":"abc123"`, `Unexpected token`, `syntax error`} {
		if !strings.Contains(expanded, want) {
			t.Fatalf("expected expanded plugin context to contain %s, got: %s", want, expanded)
		}
	}
	if strings.Contains(expanded, "does-not-exist") {
		t.Fatalf("unexpected missing plugin in expanded context: %s", expanded)
	}
}
