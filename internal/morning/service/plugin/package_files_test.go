package plugin

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"gorm.io/gorm"

	"github.com/vibeidle/morning/internal/agent"
	agentdb "github.com/vibeidle/morning/internal/agent/db"
	agentmodel "github.com/vibeidle/morning/internal/agent/model"
	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/model"
	scriptservice "github.com/vibeidle/morning/internal/morning/service/script"
	runtime "github.com/vibeidle/morning/internal/script"
	scriptdb "github.com/vibeidle/morning/internal/script/db"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestPackageStagingAndFilePermissions(t *testing.T) {
	t.Parallel()
	refRoot := t.TempDir()
	refDir := filepath.Join(refRoot, "dir")
	if err := os.Mkdir(refDir, 0755); err != nil {
		t.Fatal(err)
	}
	refFile := filepath.Join(refRoot, "file")
	if err := os.WriteFile(refFile, nil, 0644); err != nil {
		t.Fatal(err)
	}
	wantDir, err := os.Stat(refDir)
	if err != nil {
		t.Fatal(err)
	}
	wantFile, err := os.Stat(refFile)
	if err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	svc := &Service{directory: dir}
	b := model.PluginBundle{
		Manifest: model.PluginManifest{
			Name: "permcheck", Description: "Test fixture",
			Version: "1.0.0",
			Tools: map[string]model.PluginTool{
				"add": {
					Script:       "sub/add.js",
					InputSchema:  jsontext.Value(`{"type":"object"}`),
					OutputSchema: jsontext.Value(`{"type":"object"}`),
				},
			},
		},
		Files: map[string][]byte{
			"sub/add.js": []byte(`export default () => ({ok:true})`),
		},
	}
	manifestJSON, err := sqltype.EncodeJSON(b.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	row := model.PluginPackage{Name: b.Manifest.Name, Epoch: "e1", Enabled: true, Manifest: manifestJSON}
	stageDir, err := svc.stage(row, b, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(stageDir) })

	for _, dirPath := range []string{
		filepath.Join(dir, ".tmp"),
		filepath.Join(stageDir, "new"),
		filepath.Join(stageDir, "new", "sub"),
	} {
		info, err := os.Stat(dirPath)
		if err != nil {
			t.Fatalf("stat %s: %v", dirPath, err)
		}
		if info.Mode().Perm() != wantDir.Mode().Perm() {
			t.Errorf("%s mode = %04o, want %04o", dirPath, info.Mode().Perm(), wantDir.Mode().Perm())
		}
	}
	for _, filePath := range []string{
		filepath.Join(stageDir, "new", "sub", "add.js"),
		filepath.Join(stageDir, "new", "plugin.json"),
		filepath.Join(stageDir, "metadata.ready.json"),
	} {
		info, err := os.Stat(filePath)
		if err != nil {
			t.Fatalf("stat %s: %v", filePath, err)
		}
		if info.Mode().Perm() != wantFile.Mode().Perm() {
			t.Errorf("%s mode = %04o, want %04o", filePath, info.Mode().Perm(), wantFile.Mode().Perm())
		}
	}
}

func TestLargePackageImports(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		b := todoBundle()
		b.Files["add.js"] = []byte(`import {value} from "./lib/value.js"; export default () => ({text:value});`)
		b.Files["lib/value.js"] = []byte(`export const value = "computed";` + strings.Repeat("\n// module padding", 5000))
		for i := range 300 {
			b.Files[fmt.Sprintf("assets/%03d.txt", i)] = []byte(strings.Repeat("x", 7000))
		}
		install(t, f, b)
		files, err := os.ReadDir(filepath.Join(f.service.directory, b.Manifest.Name, "assets"))
		if err != nil || len(files) != 300 {
			t.Fatalf("files not installed: %d %v", len(files), err)
		}
		if h.Read().Migrator().HasColumn(&model.PluginPackage{}, "bundle") {
			t.Fatal("database still stores package bundle")
		}
		selected, err := f.service.Resolve(f.ctx, "local-todo.add")
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(selected.Config), `"files":`) || strings.Contains(string(selected.Config), `"code":`) {
			t.Fatal("selected config contains package code")
		}
		output, err := f.service.Execute(f.ctx, selected, []byte(`{"text":"input"}`))
		if err != nil || output != `{"text":"computed"}` {
			t.Fatalf("import result %s: %v", output, err)
		}
	})
}

// TestPackageUpdateWaitsAndRevalidates holds the call between writes so the first can commit before the package changes.
func TestPackageUpdateWaitsAndRevalidates(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		entered, canceled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
		f := setup(t, h, agenttool.Entry{Definition: agenttool.ToolDefinition{ID: "text.pause_update", Name: "Pause update", Description: "Wait for update cancellation", TimeoutSeconds: 120, ReadOnly: true, InputSchema: []byte(`{"type":"object"}`)}, Execute: func(ctx context.Context, _ agenttool.ResolvedTool, _ jsontext.Value) (string, error) {
			close(entered)
			<-ctx.Done()
			close(canceled)
			<-release
			return `{}`, nil
		}})
		releaseCall := sync.OnceFunc(func() { close(release) })
		defer releaseCall()
		b := tableBundle()
		b.Manifest.Description += " text.pause_update"
		b.Files["add.js"] = []byte(`export default () => {const write=text=>morning.call("table.upsert",{table:"/Plugins/local-todo/items.data",rows:[{text}]});write("old write");morning.call('text.pause_update',{});return write("forbidden late write");}`)
		directory := t.TempDir()
		sourceFixtureDirectory(t, directory, b)
		if _, err := f.service.InstallSource(f.ctx, directory); err != nil {
			t.Fatal(err)
		}
		running, err := f.service.Accept(f.ctx, "local-todo.add", []byte(`{"text":"old","requestID":"old"}`))
		if err != nil {
			t.Fatal(err)
		}
		queued, err := f.service.Accept(f.ctx, running.Name, []byte(`{"text":"queued","requestID":"queued","newInput":true}`))
		if err != nil {
			t.Fatal(err)
		}
		invalid, err := f.service.Accept(f.ctx, running.Name, []byte(`{"text":"invalid","requestID":"invalid"}`))
		if err != nil {
			t.Fatal(err)
		}
		type outcome struct {
			result runtime.Result
			err    error
		}
		finished := make(chan outcome, 1)
		go func() { r, e := f.service.Run(f.ctx, running, nil); finished <- outcome{r, e} }()
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("running call did not reach barrier")
		}
		b.Files["add.js"] = []byte(`export default () => ({version:"new"});`)
		fn := b.Manifest.Tools["add"]
		fn.InputSchema = []byte(`{"type":"object","required":["newInput"],"properties":{"newInput":{"const":true}}}`)
		b.Manifest.Tools["add"] = fn
		sourceFixtureDirectory(t, directory, b)
		offers, err := f.service.CheckUpdates(f.ctx)
		if err != nil || offers[b.Manifest.Name].State != "available" {
			t.Fatalf("update not offered: %+v %v", offers, err)
		}
		update := make(chan error, 1)
		go func() {
			update <- f.service.ApplyUpdates(f.ctx, []string{b.Manifest.Name})
		}()
		select {
		case <-canceled:
		case <-time.After(5 * time.Second):
			t.Fatal("update did not cancel running call")
		}
		disk, err := os.ReadFile(filepath.Join(f.service.directory, b.Manifest.Name, "add.js"))
		if err != nil || !strings.Contains(string(disk), "forbidden late write") {
			t.Fatalf("published before old call stopped: %v", err)
		}
		queuedDone := make(chan outcome, 1)
		go func() { r, e := f.service.Run(f.ctx, queued, nil); queuedDone <- outcome{r, e} }()
		releaseCall()
		old := <-finished
		if errors.Describe(old.err).Kind != errors.Canceled {
			t.Fatalf("old result: %+v", old)
		}
		if err := <-update; err != nil {
			t.Fatal(err)
		}
		next := <-queuedDone
		if next.err != nil || string(next.result.Output) != `{"version":"new"}` {
			t.Fatalf("queued call: %+v", next)
		}
		if _, err := f.service.Run(f.ctx, invalid, nil); err == nil {
			t.Fatal("invalid queued input executed")
		}
		if got := rows(t, f, "/Plugins/local-todo/items.data"); len(got.Items) != 1 || string(got.Items[0].Values[string(got.Fields[0].ID)]) != `"old write"` {
			t.Fatalf("writes were lost or continued: %+v", got)
		}
		receipts, err := scriptdb.New(h).Receipt(f.ctx, old.result.ReceiptID, "principal:"+auth.LocalAdmin)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, r := range receipts {
			if r.ID == old.result.ReceiptID {
				found = true
				if r.Status != "canceled" || !strings.Contains(r.Error, "plugin was updated") || !strings.Contains(r.Error, "outcome unknown") || !strings.Contains(r.Input, "forbidden late write") {
					t.Fatalf("cancellation receipt: %+v", r)
				}
			}
		}
		if !found {
			t.Fatal("original script receipt missing")
		}
	})
}

func TestPackagePublicationRecovery(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		for _, point := range []string{"staged", "renaming", "published", "committed"} {
			t.Run(point, func(t *testing.T) {
				f := setup(t, h)
				old := todoBundle()
				old.Manifest.Name = "crash-" + point
				old.Files["old.txt"] = []byte("old")
				install(t, f, old)
				row, err := f.store.PluginPackage(f.ctx, old.Manifest.Name)
				if err != nil {
					t.Fatal(err)
				}
				next := todoBundle()
				next.Manifest.Name = old.Manifest.Name
				next.Manifest.Version = "2.0.0"
				next.Files["new.txt"] = []byte("new")
				next.Files["add.js"] = []byte(`export default () => ({text:"new"});`)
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
				switch point {
				case "renaming":
					if err := os.Rename(filepath.Join(f.service.directory, row.Name), filepath.Join(stage, "old")); err != nil {
						t.Fatal(err)
					}
				case "published", "committed":
					if err := f.service.publishFiles(stage, row.Name); err != nil {
						t.Fatal(err)
					}
				}
				if point == "committed" {
					if err := f.service.savePackage(auth.WithPrincipal(f.ctx, &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin}), row, next, true); err != nil {
						t.Fatal(err)
					}
				}
				restarted := New(f.store, f.catalog, f.runtime, f.workspace, f.service.directory)
				restarted.SetAutoApprove(true)
				if err := restarted.Initialize(auth.WithPrincipal(f.ctx, &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})); err != nil {
					t.Fatal(err)
				}
				persisted, err := f.store.PluginPackage(f.ctx, row.Name)
				if err != nil {
					t.Fatal(err)
				}
				actual, err := restarted.readBundle(persisted)
				if err != nil {
					t.Fatal(err)
				}
				want := old
				if point == "published" || point == "committed" {
					want = next
				}
				if bundleDigest(actual) != bundleDigest(want) {
					t.Fatalf("mixed or wrong package after %s", point)
				}
				remaining, err := os.ReadDir(filepath.Join(f.service.directory, ".tmp"))
				if err != nil || len(remaining) != 0 {
					t.Fatalf("staging not cleaned: %v %v", remaining, err)
				}
			})
		}
	})
}

func TestPackageSizeAndImportErrors(t *testing.T) {
	t.Parallel()
	b := todoBundle()
	b.Files["large.bin"] = make([]byte, 33<<20)
	if err := Validate(b); err == nil || !strings.Contains(err.Error(), "32 MiB") {
		t.Fatalf("33 MiB result: %v", err)
	}
	b = todoBundle()
	b.Files["add.js"] = []byte(`import "lodash";export default () => ({});`)
	if _, err := bundleFunctions(t.Context(), b); err == nil || !strings.Contains(err.Error(), "lodash") {
		t.Fatalf("bare import: %v", err)
	}
	b.Files["add.js"] = []byte(`import "../outside.js";export default () => ({});`)
	if _, err := bundleFunctions(t.Context(), b); err == nil || !strings.Contains(err.Error(), "escapes package") {
		t.Fatalf("escaping import: %v", err)
	}
}

func TestUpdateWaitBound(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancelCause(t.Context())
		call := &activeCall{cancel: cancel, done: make(chan struct{})}
		s := &Service{active: map[string]map[string]*activeCall{"fixture": {"call": call}}, updating: map[string]chan struct{}{}}
		stopped := make(chan error, 1)
		go func() { finish, err := s.stopForUpdate(t.Context(), "fixture"); finish(); stopped <- err }()
		<-ctx.Done()
		if context.Cause(ctx) != errUpdated {
			t.Fatal(context.Cause(ctx))
		}
		admission := make(chan error, 1)
		go func() {
			admitted, err := s.admitCall(t.Context(), "fixture", false)
			if err == nil {
				admitted.release()
			}
			admission <- err
		}()
		synctest.Wait()
		select {
		case <-admission:
			t.Fatal("new call did not wait for update")
		default:
		}
		time.Sleep(UpdateWait)
		if err := <-stopped; err == nil || !strings.Contains(err.Error(), "old version retained") {
			t.Fatalf("stuck call permitted publication: %v", err)
		}
		<-admission
		close(call.done)
	})
}

type updateModel struct{ entered, canceled, release chan struct{} }

func (m updateModel) Generate(ctx context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
	close(m.entered)
	<-ctx.Done()
	close(m.canceled)
	<-m.release
	return llm.Response{}, context.Cause(ctx)
}

type updateModels struct{}

func (updateModels) SelectModel(context.Context, string, llm.Requirements) (llm.ResolvedModel, error) {
	return llm.ResolvedModel{ModelID: "fixture", Protocol: "openai-responses", ForwardID: "fixture", Info: llm.ModelInfo{ContextWindow: 32000}}, nil
}

func TestUpdateCancelsAgent(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		agents := agent.NewService(agentdb.New(h))
		t.Cleanup(agents.Close)
		model := updateModel{make(chan struct{}), make(chan struct{}), make(chan struct{})}
		engine := scriptservice.New(f.catalog, updateModels{}, model, agents, scriptdb.New(h))
		t.Cleanup(engine.Close)
		f.service.runtime = engine
		b := todoBundle()
		b.Manifest.Permissions = append(b.Manifest.Permissions, "llm")
		b.Manifest.Description += " agent.run"
		b.Files["add.js"] = []byte(`export default () => morning.agent.run({prompt:"Wait for update",maxSteps:1});`)
		install(t, f, b)
		snapshot, err := f.service.Accept(f.ctx, "local-todo.add", []byte(`{"text":"test"}`))
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { _, err := f.service.Run(f.ctx, snapshot, nil); done <- err }()
		select {
		case <-model.entered:
		case <-time.After(5 * time.Second):
			t.Fatal("agent did not start")
		}
		b.Files["add.js"] = []byte(`export default () => ({text:"new"});`)
		updated := make(chan error, 1)
		go func() { _, err := f.service.Install(f.ctx, b, ""); updated <- err }()
		select {
		case <-model.canceled:
		case <-time.After(5 * time.Second):
			t.Fatal("agent was not canceled")
		}
		source, err := os.ReadFile(filepath.Join(f.service.directory, b.Manifest.Name, "add.js"))
		if err != nil || !strings.Contains(string(source), "morning.agent.run") {
			t.Fatal("published before agent stopped", err)
		}
		close(model.release)
		if err := <-done; errors.Describe(err).Kind != errors.Canceled {
			t.Fatalf("agent parent: %v", err)
		}
		if err := <-updated; err != nil {
			t.Fatal(err)
		}
		entries, err := gorm.G[agentmodel.Entry](h.Read()).Where("source = ?", "input").Find(f.ctx)
		if err != nil || len(entries) != 1 {
			t.Fatalf("agent receipts: %d %v", len(entries), err)
		}
		_, execution, err := agents.Execution(f.ctx, agent.Handle{SessionID: entries[0].SessionID, InputEntryID: entries[0].ID})
		if err != nil || execution.Status != "canceled" {
			t.Fatalf("agent not settled before publication: %+v %v", execution, err)
		}
	})
}

func TestMissingPackageStaysManageable(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		b := todoBundle()
		install(t, f, b)
		if err := os.RemoveAll(filepath.Join(f.service.directory, b.Manifest.Name)); err != nil {
			t.Fatal(err)
		}
		restarted := New(f.store, f.catalog, f.runtime, f.workspace, f.service.directory)
		restarted.SetAutoApprove(true)
		if err := restarted.Initialize(auth.WithPrincipal(f.ctx, &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})); err != nil {
			t.Fatal(err)
		}
		listed, err := restarted.ManagementList(f.ctx)
		if err != nil || !slices.ContainsFunc(listed, func(item model.PluginSummary) bool { return item.Name == b.Manifest.Name }) {
			t.Fatalf("missing installation disappeared: %+v %v", listed, err)
		}
		if _, err := restarted.Resolve(f.ctx, "local-todo.add"); err == nil || !strings.Contains(err.Error(), "missing or unreadable") {
			t.Fatalf("missing file error: %v", err)
		}
		if err := restarted.SetEnabled(f.ctx, b.Manifest.Name, false); err != nil {
			t.Fatal(err)
		}
		if err := restarted.Uninstall(f.ctx, b.Manifest.Name); err != nil {
			t.Fatal(err)
		}
	})
}

func TestNestedInstalledReceiptContainsLoadedCode(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		b := todoBundle()
		b.Files["add.js"] = []byte(`export default input=>({text:"executed package code:"+input.text});`)
		install(t, f, b)
		output, err := f.catalog.Call(f.ctx, "execute", "", []byte(`{"code":"export default () => morning.call(\"local-todo.add\",{text:\"nested\"});"}`))
		if err != nil {
			t.Fatal(err)
		}
		var result runtime.Result
		if err := json.Unmarshal([]byte(output), &result); err != nil {
			t.Fatal(err)
		}
		receipts, err := scriptdb.New(h).Receipt(f.ctx, result.ReceiptID, "principal:"+auth.LocalAdmin)
		if err != nil {
			t.Fatal(err)
		}
		for _, receipt := range receipts {
			if receipt.Name == "installed_function" {
				if receipt.Status != "succeeded" || !strings.Contains(receipt.Input, "executed package code:") {
					t.Fatalf("nested installed code receipt lost: %+v", receipt)
				}
				return
			}
		}
		t.Fatal("nested installed function has no code receipt")
	})
}
