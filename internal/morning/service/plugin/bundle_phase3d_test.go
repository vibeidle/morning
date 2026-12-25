package plugin

import (
	"context"
	"encoding/json/jsontext"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/vibeidle/morning/internal/morning/model"
	runtime "github.com/vibeidle/morning/internal/script"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestManifestAllowsTSAndTSXUIEntries(t *testing.T) {
	t.Parallel()
	counterTSX := `import { useState } from "react";
export default function Counter() {
  const [n, setN] = useState(0);
  return <button onClick={() => setN(n + 1)}>{n}</button>;
}
`
	panelTS := `const root = document.getElementById("root");
if (root) {
  root.textContent = "panel";
}
`
	bundle := model.PluginBundle{
		Manifest: model.PluginManifest{
			Name:        "tsx-demo",
			Version:     "0.1.0",
			Description: "TSX entry demo",
			UI: &model.PluginUI{
				Pages: []model.PluginUIPage{{
					ID:    "main",
					Entry: "src/counter.tsx",
					Title: "Counter",
				}},
				Panels: []model.PluginUIPanel{{
					ID:    "side",
					Slot:  "channel.aside",
					Entry: "src/panel.ts",
					Title: "Panel",
				}},
			},
		},
		Files: map[string][]byte{
			"src/counter.tsx": []byte(counterTSX),
			"src/panel.ts":    []byte(panelTS),
		},
	}
	res, err := ValidateLocalBundle(t.Context(), bundle)
	if err != nil {
		t.Fatalf("ValidateLocalBundle rejected valid .ts/.tsx UI entries: %v", err)
	}
	if !res.Valid || len(res.UIEntries) != 2 {
		t.Fatalf("unexpected validation result: %+v", res)
	}
	for _, entry := range res.UIEntries {
		if entry.BundleBytes == 0 {
			t.Fatalf("expected non-empty bundle for %s", entry.ID)
		}
	}

	invalidBundle := bundle
	invalidBundle.Manifest.UI = &model.PluginUI{
		Pages: []model.PluginUIPage{{
			ID:    "main",
			Entry: "src/main.txt",
			Title: "Bad",
		}},
	}
	invalidBundle.Files = map[string][]byte{"src/main.txt": []byte("nope")}
	if err := Validate(invalidBundle); err == nil {
		t.Fatal("expected error for unsupported .txt UI entry")
	}
}

func TestBackendScriptBundleErrorIncludesFileLineCol(t *testing.T) {
	t.Parallel()
	brokenBackend := strings.Join([]string{
		`export default function run(input: { x: number }) {`,
		`  const total = input.x + ;`,
		`  return { total };`,
		`}`,
	}, "\n")
	bundle := model.PluginBundle{
		Manifest: model.PluginManifest{
			Name:        "broken-fn",
			Version:     "0.1.0",
			Description: "Broken function",
			Tools: map[string]model.PluginTool{
				"calc": {
					Description:  "Calc",
					Script:       "src/calc.ts",
					InputSchema:  jsontext.Value(`{"type":"object"}`),
					OutputSchema: jsontext.Value(`{"type":"object"}`),
					ReadOnly:     true,
				},
			},
		},
		Files: map[string][]byte{
			"src/calc.ts": []byte(brokenBackend),
		},
	}
	_, err := bundleFunctions(t.Context(), bundle)
	if err == nil {
		t.Fatal("expected syntax error when bundling broken backend script")
	}
	locPattern := regexp.MustCompile(`src/calc\.ts:2:\d+:`)
	if !locPattern.MatchString(err.Error()) {
		t.Fatalf("expected file:line:col (src/calc.ts:2:<col>:) in backend bundle error, got: %v", err)
	}
}

type countingTestRuntime struct {
	inner Runtime
	runs  atomic.Int64
}

func (c *countingTestRuntime) Run(ctx context.Context, req runtime.Request) (runtime.Result, error) {
	c.runs.Add(1)
	return c.inner.Run(ctx, req)
}

func TestPhase3DM1CallViewReadOnlyScopeBlocksNonReadOnlyBeforeRuntime(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		f := setup(t, handle)
		counter := &countingTestRuntime{inner: f.service.runtime}
		f.service.runtime = counter
		bundle := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "ro-callview",
				Version:     "0.1.0",
				Description: "ReadOnly CallView test",
				UI: &model.PluginUI{
					Pages: []model.PluginUIPage{{ID: "main", Entry: "index.html", Title: "Main"}},
					Server: &model.PluginUIServer{
						Entry: "server.js",
						Handlers: map[string]model.PluginUIServerHandler{
							"mutate": {ReadOnly: false},
							"peek":   {ReadOnly: true},
						},
					},
				},
			},
			Files: map[string][]byte{
				"index.html": []byte("<h1>View</h1>"),
				"server.js":  []byte("export function mutate() { return { ok: true }; }\nexport function peek() { return { ok: true }; }\n"),
			},
		}
		install(t, f, bundle)

		roCtx := model.WithViewScope(f.ctx, &model.ViewScope{
			Kind: model.ViewScopeKindPlugin,
			ID:   "ro-callview",
			SlotScope: model.ViewSlotScope{
				HasWrite: true,
				Writable: false,
			},
		})
		if _, err := f.service.CallView(roCtx, "ro-callview", "mutate", "", jsontext.Value(`{}`)); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("expected permission denied for non-read-only function under write=0, got: %v", err)
		}
		if counter.runs.Load() != 0 {
			t.Fatalf("blocked non-read-only function must not enter script runtime, runs=%d", counter.runs.Load())
		}
		if _, err := f.service.CallView(roCtx, "ro-callview", "peek", "", jsontext.Value(`{}`)); err != nil {
			t.Fatalf("read-only function under write=0 should succeed: %v", err)
		}
		if counter.runs.Load() != 1 {
			t.Fatalf("expected 1 script run for peek, got %d", counter.runs.Load())
		}
	})
}
