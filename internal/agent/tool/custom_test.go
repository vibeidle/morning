package tool

import (
	"context"
	"encoding/json/jsontext"
	"testing"

	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestRawParserCancellationPreventsExecution(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	wrote := false
	registry, err := NewRegistry([]Entry{{Definition: ToolDefinition{ID: "fs_apply_patch", Kind: llm.ToolCustom, TimeoutSeconds: 1}, ParseInput: func(string) error { cancel(); return nil }, Execute: func(context.Context, ResolvedTool, jsontext.Value) (string, error) {
		wrote = true
		return "committed", nil
	}}})
	if err != nil {
		t.Fatal(err)
	}
	selected, err := registry.Resolve("fs_apply_patch", "fs_apply_patch", "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = registry.Execute(ctx, selected, jsontext.Value(`"complete raw input"`), true, false)
	if wrote || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation crossed parser boundary: wrote=%v error=%v", wrote, err)
	}
}
