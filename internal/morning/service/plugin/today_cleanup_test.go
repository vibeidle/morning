package plugin

import (
	"io/fs"
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/plugins"
)

func TestInitializeRemovesLegacyBuiltinToday(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		f := setup(t, handle)
		poolID := base.NewWorkspaceNodeID()
		tableID := base.NewWorkspaceNodeID()
		manifestJSON, err := sqltype.EncodeJSON(model.PluginManifest{
			Name: "today", Description: "Test fixture",
			Version: "0.4.0",
			UI:      &model.PluginUI{Pages: []model.PluginUIPage{{ID: "main", Entry: "view.html", Title: "Today"}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		err = f.store.WorkspaceWrite(f.ctx, func(w *db.WorkspaceTx) error {
			emptyObj, _ := sqltype.ParseJSON([]byte("{}"))
			row := model.PluginPackage{
				Name:       "today",
				Builtin:    true,
				Epoch:      "builtin",
				Enabled:    true,
				Manifest:   manifestJSON,
				UserConfig: emptyObj,
				Digest:     "legacy-today-digest",
				PoolNodeID: poolID,
			}
			if err := w.SavePlugin(row, model.PluginBundle{}); err != nil {
				return err
			}
			if err := w.PutSearchObject(model.SearchObject{
				Key:    "plugin:today:doc:README.md",
				Kind:   "plugin",
				Title:  "Today legacy doc",
				Fields: emptyObj,
			}); err != nil {
				return err
			}
			if err := w.SavePluginPool("today", poolID); err != nil {
				return err
			}
			return w.SavePluginTemplate(model.PluginTemplateBinding{
				Package:     "today",
				PoolNodeID:  poolID,
				Template:    "items.data",
				TableNodeID: tableID,
			})
		})
		if err != nil {
			t.Fatal(err)
		}

		if err := f.service.Initialize(f.ctx); err != nil {
			t.Fatalf("Initialize failed: %v", err)
		}

		if _, err := f.store.PluginPackage(f.ctx, "today"); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("expected legacy builtin today package removed, got err=%v", err)
		}
		err = f.store.WorkspaceRead(f.ctx, func(w *db.WorkspaceTx) error {
			pool, err := w.PluginPool("today")
			if err != nil {
				return err
			}
			if pool != "" {
				t.Fatalf("expected plugin_pool_bindings for today removed, got %q", pool)
			}
			templates, err := w.PluginTemplates("today", "")
			if err != nil {
				return err
			}
			if len(templates) != 0 {
				t.Fatalf("expected plugin_template_bindings for today removed, got %d", len(templates))
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}

		matches, err := fs.Glob(plugins.Files, "today/*")
		if err != nil {
			t.Fatal(err)
		}
		if len(matches) != 0 {
			t.Fatalf("expected no embedded today files, got %v", matches)
		}
	})
}

func TestManifestRejectsTodayReplaceAndLenses(t *testing.T) {
	t.Parallel()
	replacesToday := model.PluginBundle{
		Manifest: model.PluginManifest{
			Name: "alt-today", Description: "Test fixture",
			Version: "1.0.0",
			UI: &model.PluginUI{
				Pages: []model.PluginUIPage{
					{ID: "main", Entry: "index.html", Title: "Alt Today", Replaces: "today"},
				},
			},
		},
		Files: map[string][]byte{"index.html": []byte("<h1>alt</h1>")},
	}
	if err := Validate(replacesToday); !errors.Is(err, errors.ErrInvalidArgument) {
		t.Fatalf("replaces=today must be rejected, got err=%v", err)
	}

	rawWithLenses := []byte(`{"name":"my-lens","version":"1.0.0","execution":"privileged","lenses":{"sales":{"description":"Sales","instructions":"Extract sales","targetKind":"collect"}}}`)
	var decoded model.PluginManifest
	if err := decodeManifest(rawWithLenses, &decoded); !errors.Is(err, errors.ErrInvalidArgument) {
		t.Fatalf("lenses manifest field must be rejected, got err=%v", err)
	}
}
