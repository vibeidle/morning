package plugin

import (
	"context"
	"encoding/json/jsontext"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/morning/model"

	"gorm.io/gorm"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/morning/db"
	scriptmodel "github.com/vibeidle/morning/internal/script/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestReworkCrashDuringMetadataWrite(t *testing.T) {
	t.Parallel()
	for _, partial := range []string{"", `{"name":"local-todo"`} {
		t.Run(map[bool]string{true: "created", false: "partial"}[partial == ""], func(t *testing.T) {
			databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
				f := setup(t, h)
				b := todoBundle()
				install(t, f, b)
				stage := filepath.Join(f.service.directory, ".tmp", "interrupted")
				if err := writePackageFile(filepath.Join(stage, "new", "plugin.json"), raw(t, b.Manifest)); err != nil {
					t.Fatal(err)
				}
				if err := writePackageFile(filepath.Join(stage, "new", "add.js"), b.Files["add.js"]); err != nil {
					t.Fatal(err)
				}
				if err := writePackageFile(filepath.Join(stage, "metadata.json"), []byte(partial)); err != nil {
					t.Fatal(err)
				}
				restarted := New(f.store, f.catalog, f.runtime, f.workspace, f.service.directory)
				restarted.SetAutoApprove(true)
				if err := restarted.Initialize(auth.WithPrincipal(f.ctx, &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})); err != nil {
					t.Fatalf("interrupted metadata write blocks startup: %v", err)
				}
				selected, err := restarted.Resolve(f.ctx, "local-todo.add")
				if err != nil {
					t.Fatal(err)
				}
				output, err := restarted.Execute(f.ctx, selected, []byte(`{"text":"old remains callable"}`))
				if err != nil || output != `{"text":"old remains callable"}` {
					t.Fatalf("old function lost: %s %v", output, err)
				}
				entries, err := os.ReadDir(filepath.Dir(stage))
				if err != nil || len(entries) != 0 {
					t.Fatalf("unclean staging: %v %v", entries, err)
				}
			})
		})
	}
}

func TestReworkCrashBeforeRejectedCommit(t *testing.T) {
	t.Parallel()
	for _, failure := range []string{"template", "search"} {
		t.Run(failure, func(t *testing.T) {
			databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
				f := setup(t, h)
				old := searchBundle()
				install(t, f, old)
				ctx := searchContext(f)
				if err := f.store.WorkspaceWrite(ctx, func(w *db.WorkspaceTx) error {
					_, err := w.CreateNode("/Plugins/local-todo/items.data", "document", "user document retained")
					return err
				}); err != nil {
					t.Fatal(err)
				}
				next := searchBundle()
				next.Manifest.Version = "2.0.0"
				next.Files["README.md"] = []byte("南京 API replacementword")
				if failure == "template" {
					next.Manifest.Templates = []string{"items.data"}
					next.Files["items.data"] = tableBundle().Files["items.data"]
				}
				if err := f.service.ValidatePackage(f.ctx, next); failure == "template" && (!errors.Is(err, errors.ErrConflict) || !strings.Contains(err.Error(), "/Plugins/local-todo/items.data")) || failure != "template" && err != nil {
					t.Fatalf("validate candidate before publication: %v", err)
				}
				if got := pluginSearch(t, f, ctx, "oldword", 100); len(got.Items) != 1 {
					t.Fatal("missing original search control")
				}
				var reject atomic.Bool
				reject.Store(true)
				if failure == "search" {
					if err := h.Write().Callback().Create().After("gorm:create").Register("test:recovery-index-failure", func(tx *gorm.DB) {
						if tx.Statement.Table == "search_fragments" && reject.CompareAndSwap(true, false) {
							_ = tx.AddError(errors.ErrInternal.New("Injected search publication failure"))
						}
					}); err != nil {
						t.Fatal(err)
					}
				}
				if _, err := f.service.Install(f.ctx, next, ""); err == nil {
					t.Fatal("normal Install accepted rejected transaction")
				}
				row, err := f.store.PluginPackage(f.ctx, old.Manifest.Name)
				if err != nil {
					t.Fatal(err)
				}
				if row.Digest != bundleDigest(old) {
					t.Fatal("normal Install changed metadata")
				}
				row.Manifest, err = sqltype.EncodeJSON(next.Manifest)
				if err != nil {
					t.Fatal(err)
				}
				row.Digest = bundleDigest(next)
				row.UpdatedAt = row.UpdatedAt.Add(time.Second)
				stage, err := f.service.stage(row, next, true)
				if err != nil {
					t.Fatal(err)
				}
				if err := f.service.publishFiles(stage, row.Name); err != nil {
					t.Fatal(err)
				}
				restarted := New(f.store, f.catalog, f.runtime, f.workspace, f.service.directory)
				restarted.SetAutoApprove(true)
				reject.Store(true)
				if err := restarted.Initialize(ctx); err != nil {
					t.Fatalf("rejected recovery publication blocks startup: %v", err)
				}
				reject.Store(false)
				persisted, err := f.store.PluginPackage(ctx, old.Manifest.Name)
				if err != nil {
					t.Fatal(err)
				}
				content, err := restarted.readBundle(persisted)
				if err != nil || bundleDigest(content) != bundleDigest(old) {
					t.Fatalf("complete old package not restored: %v", err)
				}
				var document model.WorkspaceNode
				if err := f.store.WorkspaceRead(ctx, func(w *db.WorkspaceTx) error {
					var err error
					document, err = w.Node(model.WorkspaceTarget{Path: "/Plugins/local-todo/items.data"})
					return err
				}); err != nil || document.Kind != "document" || document.Content != "user document retained" {
					t.Fatalf("business document altered: %+v %v", document, err)
				}
				if got := pluginSearch(t, f, ctx, "oldword", 100); len(got.Items) != 1 {
					t.Fatalf("old index lost: %+v", got)
				}
				if got := pluginSearch(t, f, ctx, "replacementword", 100); len(got.Items) != 0 {
					t.Fatalf("new index leaked: %+v", got)
				}
				entries, err := os.ReadDir(filepath.Dir(stage))
				if err != nil || len(entries) != 0 {
					t.Fatalf("unclean staging: %v %v", entries, err)
				}
			})
		})
	}
}

// TestReworkViewUpdateCancellation lets the view's registered AfterFunc run before active-call cancellation.
func TestReworkViewUpdateCancellation(t *testing.T) {
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		entered, canceled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
		f := setup(t, h, agenttool.Entry{Definition: agenttool.ToolDefinition{ID: "text.review_pause", Name: "Pause", Description: "Review cancellation barrier", ReadOnly: true, TimeoutSeconds: 120, InputSchema: []byte(`{"type":"object"}`)}, Execute: func(ctx context.Context, _ agenttool.ResolvedTool, _ jsontext.Value) (string, error) {
			close(entered)
			<-ctx.Done()
			close(canceled)
			<-release
			return `{}`, nil
		}})
		b := viewBundle()
		b.Manifest.Description += " review_pause"
		b.Files["server.js"] = []byte(`export function add() {morning.call('text.review_pause',{});return {text:"old"};}`)
		install(t, f, b)
		releaseCall := sync.OnceFunc(func() { close(release) })
		defer releaseCall()
		digest := viewDigest(t, f, b.Manifest.Name)
		done := make(chan error, 1)
		go func() {
			_, err := f.service.CallView(f.ctx, b.Manifest.Name, "add", "", []byte(`{"text":"old","requestID":"old"}`))
			done <- err
		}()
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("not entered")
		}
		f.service.mu.Lock()
		if len(f.service.active[b.Manifest.Name]) == 0 {
			f.service.mu.Unlock()
			t.Fatal("view call was not registered as an active call")
		}
		for _, call := range f.service.active[b.Manifest.Name] {
			cancel := call.cancel
			call.cancel = func(err error) { cancel(err); <-canceled }
		}
		f.service.mu.Unlock()
		b.Files["add.js"] = []byte(`export default () => ({text:"new"})`)
		updated := make(chan error, 1)
		go func() { _, err := f.service.Install(f.ctx, b, ""); updated <- err }()
		<-canceled
		releaseCall()
		callErr := <-done
		if err := <-updated; err != nil {
			t.Fatal(err)
		}
		if _, err := f.service.ViewDocument(f.ctx, b.Manifest.Name, "main", digest, ""); err != nil {
			t.Errorf("a function-only update must keep the unchanged view document: %v", err)
		}
		if callErr == nil || errors.Describe(callErr).Kind != errors.Canceled || !strings.Contains(callErr.Error(), "outcome unknown") || !strings.Contains(callErr.Error(), "no retry") {
			t.Errorf("view-origin running call must be canceled due to update, got %v", callErr)
		}
		records, err := gorm.G[scriptmodel.Record](h.Read()).Where("name = ?", "execute").Find(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(records) == 0 {
			t.Fatal("missing execute receipt")
		}
		for _, r := range records {
			if r.Status != "canceled" || !strings.Contains(r.Error, "outcome unknown") || !strings.Contains(r.Error, "plugin was updated") || !strings.Contains(r.Error, "no retry") {
				t.Errorf("update receipt must be canceled with unknown outcome, got %s: %s", r.Status, r.Error)
			}
		}
	})
}

func TestReworkPathOnlyBindingSchema(t *testing.T) {
	t.Parallel()
	for _, update := range []bool{false, true} {
		t.Run(map[bool]string{false: "no-update", true: "unchanged-schema-update"}[update], func(t *testing.T) {
			databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
				f := setup(t, h)
				b := tableBundle()
				fn := b.Manifest.Tools["add"]
				fn.Parameters = map[string]string{"table": "table"}
				fn.InputSchema = []byte(`{"type":"object","required":["table"],"additionalProperties":false}`)
				b.Manifest.Tools["add"] = fn
				b.Files["add.js"] = []byte(`export default input => {const table=input.table.ref;const {table:{definitionETag}}=morning.call("table.schema",{table});return morning.call("table.upsert",{table,ifDefinitionETag:definitionETag,requestID:morning.context.requestID,rows:[{text:"original bound table"}]})}`)
				install(t, f, b)
				accepted, err := f.service.Accept(f.ctx, "local-todo.add", []byte(`{"table":{"path":"/Plugins/local-todo/items.data"}}`))
				if err != nil {
					t.Fatal(err)
				}
				if update {
					b.Manifest.Version = "2.0.0"
					install(t, f, b)
				}
				ctx := auth.WithPrincipal(f.ctx, &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})
				if err := f.store.WorkspaceWrite(ctx, func(w *db.WorkspaceTx) error {
					node, err := w.Node(model.WorkspaceTarget{Path: "/Plugins/local-todo/items.data"})
					if err != nil {
						return err
					}
					_, err = w.SaveNode(node, node.Content, "/Plugins/local-todo/moved.data")
					if err != nil {
						return err
					}
					_, err = w.CreateNode("/Plugins/local-todo/items.data", "document", "replacement must not be rebound")
					return err
				}); err != nil {
					t.Fatal(err)
				}
				result, err := f.service.Run(f.ctx, accepted, nil)
				if err != nil {
					t.Fatalf("valid path input failed after host binding rewrite: %s %v", result.Output, err)
				}
				if got := rows(t, f, "/Plugins/local-todo/moved.data"); len(got.Items) != 1 || !strings.Contains(string(raw(t, got.Items[0].Values)), "original bound table") {
					t.Fatalf("accepted node was not followed: %+v", got)
				}
			})
		})
	}
}
