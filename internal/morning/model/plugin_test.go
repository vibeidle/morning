package model

import "testing"

func TestPluginDocumentReference(t *testing.T) {
	t.Parallel()
	if got := PluginDocumentReference("local-demo", "guides/hello world#%.md"); got != "morning://plugins/local-demo/docs/guides%2Fhello%20world%23%25.md" {
		t.Fatalf("plugin document reference: %s", got)
	}
}
