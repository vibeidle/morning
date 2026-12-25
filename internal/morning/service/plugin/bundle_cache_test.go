package plugin

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/vibeidle/morning/internal/agent"
	agentdb "github.com/vibeidle/morning/internal/agent/db"
	agentmodel "github.com/vibeidle/morning/internal/agent/model"
	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestBundleCacheSameLengthOverwrite(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		var clockMu sync.Mutex
		now := time.Now()
		f.service.now = func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return now
		}
		advanceClock := func(d time.Duration) {
			clockMu.Lock()
			now = now.Add(d)
			clockMu.Unlock()
		}

		installed := todoBundle()
		installed.Manifest.Name = "local-installed"
		const scriptV1 = `export default () => ({text:"aaaa"});`
		const scriptV2 = `export default () => ({text:"bbbb"});`
		const scriptV3 = `export default () => ({text:"cccc"});`
		if len(scriptV1) != len(scriptV2) || len(scriptV2) != len(scriptV3) {
			t.Fatalf("test scripts must have equal length: %d %d %d", len(scriptV1), len(scriptV2), len(scriptV3))
		}
		installed.Files["add.js"] = []byte(scriptV1)
		install(t, f, installed)

		out, err := f.catalog.Call(f.ctx, "local-installed.add", "", jsontext.Value(`{"text":"x"}`))
		if err != nil || !strings.Contains(out, `"aaaa"`) {
			t.Fatalf("initial installed call = %q, %v", out, err)
		}
		advanceClock(10 * time.Second)
		out, err = f.catalog.Call(f.ctx, "local-installed.add", "", jsontext.Value(`{"text":"x"}`))
		if err != nil || !strings.Contains(out, `"aaaa"`) {
			t.Fatalf("warm installed call = %q, %v", out, err)
		}

		installedScript := filepath.Join(f.service.directory, "local-installed", "add.js")
		origInfo, err := os.Stat(installedScript)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(installedScript, []byte(scriptV2), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(installedScript, origInfo.ModTime(), origInfo.ModTime()); err != nil {
			t.Fatal(err)
		}
		if _, err := f.catalog.Call(f.ctx, "local-installed.add", "", jsontext.Value(`{"text":"x"}`)); !errors.Is(err, errBundleDigestMismatch) {
			t.Fatalf("installed same-length overwrite with restored mtime: err = %v; want %v", err, errBundleDigestMismatch)
		}

		devDir := t.TempDir()
		dev := todoBundle()
		dev.Manifest.Name = "local-dev-cache"
		dev.Files["add.js"] = []byte(scriptV1)
		if err := os.WriteFile(filepath.Join(devDir, "plugin.json"), raw(t, dev.Manifest), 0o600); err != nil {
			t.Fatal(err)
		}
		for name, data := range dev.Files {
			if err := os.WriteFile(filepath.Join(devDir, name), data, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := f.service.Install(f.ctx, model.PluginBundle{}, devDir); err != nil {
			t.Fatal(err)
		}

		advanceClock(10 * time.Second)
		out, err = f.catalog.Call(f.ctx, "local-dev-cache.add", "", jsontext.Value(`{"text":"x"}`))
		if err != nil || !strings.Contains(out, `"aaaa"`) {
			t.Fatalf("dev initial call = %q, %v", out, err)
		}
		out, err = f.catalog.Call(f.ctx, "local-dev-cache.add", "", jsontext.Value(`{"text":"x"}`))
		if err != nil || !strings.Contains(out, `"aaaa"`) {
			t.Fatalf("dev warm call = %q, %v", out, err)
		}

		devScript := filepath.Join(devDir, "add.js")
		devInfo, err := os.Stat(devScript)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(devScript, []byte(scriptV2), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(devScript, devInfo.ModTime(), devInfo.ModTime()); err != nil {
			t.Fatal(err)
		}
		out, err = f.catalog.Call(f.ctx, "local-dev-cache.add", "", jsontext.Value(`{"text":"x"}`))
		if err != nil || !strings.Contains(out, `"bbbb"`) {
			t.Fatalf("dev steady-state same-length overwrite = %q, %v; want bbbb", out, err)
		}

		if err := os.WriteFile(devScript, []byte(scriptV3), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(devScript, devInfo.ModTime(), devInfo.ModTime()); err != nil {
			t.Fatal(err)
		}
		out, err = f.catalog.Call(f.ctx, "local-dev-cache.add", "", jsontext.Value(`{"text":"x"}`))
		if err != nil || !strings.Contains(out, `"cccc"`) {
			t.Fatalf("dev racy-window same-length overwrite = %q, %v; want cccc", out, err)
		}
	})
}

func TestAdmissionUpdateRaceAndPreJournalPersistCancel(t *testing.T) {
	t.Parallel()

	t.Run("pre-journal persistCancel is safe and blocks later start", func(t *testing.T) {
		t.Parallel()
		var saved []agentmodel.HookRecord
		journal := &hookWrites{
			record: agentmodel.HookRecord{Package: "local-hook", Epoch: "e1", Revision: "r1", Point: model.HookBefore},
			save: func(_ context.Context, rec agentmodel.HookRecord) error {
				saved = append(saved, rec)
				return nil
			},
			started: time.Now(),
		}
		if err := journal.cancel(t.Context(), true); err != nil {
			t.Fatalf("pre-journal cancel returned error: %v", err)
		}
		if len(saved) != 0 {
			t.Fatalf("pre-journal cancel must not persist an unstarted record, got %d saves", len(saved))
		}
		if err := journal.start(t.Context()); !errors.Is(err, errUpdated) {
			t.Fatalf("start after pre-journal cancel = %v; want %v", err, errUpdated)
		}
		if len(saved) != 0 {
			t.Fatalf("start after pre-journal cancel must not save, got %d saves", len(saved))
		}

		nilJournal := &hookWrites{}
		if err := nilJournal.cancel(t.Context(), true); err != nil {
			t.Fatalf("nil-save pre-journal cancel returned error: %v", err)
		}
	})

	t.Run("stopForUpdate waits for admitting call without blocking other packages", func(t *testing.T) {
		t.Parallel()
		s := New(nil, nil, nil, nil, t.TempDir())
		t.Cleanup(s.Close)

		admitted, err := s.admitCall(t.Context(), "pkg-a", false)
		if err != nil {
			t.Fatalf("admitCall pkg-a: %v", err)
		}

		other, err := s.admitCall(t.Context(), "pkg-b", false)
		if err != nil {
			t.Fatalf("admitCall pkg-b: %v", err)
		}
		other.release()

		stopReturned := make(chan error, 1)
		var finish func()
		go func() {
			var stopErr error
			finish, stopErr = s.stopForUpdate(t.Context(), "pkg-a")
			stopReturned <- stopErr
		}()

		select {
		case <-admitted.ctx.Done():
			if cause := context.Cause(admitted.ctx); !errors.Is(cause, errUpdated) {
				t.Fatalf("admitting call cause = %v; want %v", cause, errUpdated)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("stopForUpdate did not cancel admitting call")
		}

		select {
		case err := <-stopReturned:
			t.Fatalf("stopForUpdate returned before admitting call released: %v", err)
		case <-time.After(30 * time.Millisecond):
		}

		admitted.release()
		select {
		case err := <-stopReturned:
			if err != nil {
				t.Fatalf("stopForUpdate failed: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("stopForUpdate did not finish after admitting call released")
		}
		finish()
	})

	t.Run("concurrent calls and installs stay race-free", func(t *testing.T) {
		t.Parallel()
		databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
			f := setup(t, h)
			b := todoBundle()
			b.Manifest.Name = "local-race"
			b.Files["add.js"] = []byte(`export default () => ({text:"v0"});`)
			install(t, f, b)

			ctx, cancel := context.WithCancel(f.ctx)
			defer cancel()

			var wg sync.WaitGroup
			errCh := make(chan error, 32)
			for range 6 {
				wg.Go(func() {
					for range 12 {
						out, err := f.catalog.Call(ctx, "local-race.add", "", jsontext.Value(`{"text":"ping"}`))
						if err != nil {
							if errors.Is(err, errUpdated) || errors.Is(err, errors.ErrUnavailable) {
								continue
							}
							errCh <- err
							return
						}
						var payload struct {
							Text string `json:"text"`
						}
						if uErr := json.Unmarshal([]byte(out), &payload); uErr != nil || !strings.HasPrefix(payload.Text, "v") {
							errCh <- errors.ErrInternal.Newf("unexpected output: %s (%v)", out, uErr)
							return
						}
					}
				})
			}

			for i := 1; i <= 4; i++ {
				next := todoBundle()
				next.Manifest.Name = "local-race"
				next.Files["add.js"] = []byte(`export default () => ({text:"v` + string(rune('0'+i)) + `"});`)
				if _, err := f.service.Install(f.ctx, next, ""); err != nil {
					t.Fatalf("install v%d: %v", i, err)
				}
			}

			wg.Wait()
			close(errCh)
			for err := range errCh {
				t.Fatalf("unexpected concurrent call error: %v", err)
			}
		})
	})
}

func TestConcurrentDevReloadSingleflight(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		devDir := t.TempDir()
		b := viewBundle()
		b.Manifest.Name = "local-dev-sf"
		b.Files["add.js"] = []byte(`export default input => ({requestID:"before:" + input.text});`)
		if err := os.WriteFile(filepath.Join(devDir, "plugin.json"), raw(t, b.Manifest), 0o600); err != nil {
			t.Fatal(err)
		}
		for name, data := range b.Files {
			if err := os.WriteFile(filepath.Join(devDir, name), data, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := f.service.Install(f.ctx, model.PluginBundle{}, devDir); err != nil {
			t.Fatal(err)
		}

		b.Manifest.Version = "1.0.1"
		b.Files["add.js"] = []byte(`export default input => ({requestID:"after:" + input.text});`)
		if err := os.WriteFile(filepath.Join(devDir, "plugin.json"), raw(t, b.Manifest), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(devDir, "add.js"), b.Files["add.js"], 0o600); err != nil {
			t.Fatal(err)
		}

		const workers = 10
		start := make(chan struct{})
		errs := make(chan error, workers)
		outputs := make(chan string, workers)
		var wg sync.WaitGroup
		for range workers {
			wg.Go(func() {
				<-start
				out, err := f.catalog.Call(f.ctx, "local-dev-sf.add", "", jsontext.Value(`{"text":"ok","requestID":"req-1"}`))
				if err != nil {
					errs <- err
					return
				}
				outputs <- out
			})
		}
		close(start)
		wg.Wait()
		close(errs)
		close(outputs)
		for err := range errs {
			t.Fatalf("concurrent dev reload call failed: %v", err)
		}
		for out := range outputs {
			if !strings.Contains(out, `"after:ok"`) {
				t.Fatalf("stale output after dev reload: %s", out)
			}
		}
	})
}

func TestManagementListCoalescedTemplatesAndCachedUIDigest(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		now := time.Now()
		f.service.now = func() time.Time { return now }

		b1 := viewBundle()
		b1.Manifest.Name = "local-list-one"
		install(t, f, b1)

		b2 := todoBundle()
		b2.Manifest.Name = "local-list-two"
		install(t, f, b2)

		wantSnap, err := uiSnapshot(b1)
		if err != nil {
			t.Fatal(err)
		}

		check := func(stage string) {
			t.Helper()
			items, err := f.service.ManagementList(f.ctx)
			if err != nil {
				t.Fatalf("%s: ManagementList: %v", stage, err)
			}
			idx1 := slices.IndexFunc(items, func(s model.PluginSummary) bool { return s.Name == "local-list-one" })
			idx2 := slices.IndexFunc(items, func(s model.PluginSummary) bool { return s.Name == "local-list-two" })
			if idx1 < 0 || idx2 < 0 {
				t.Fatalf("%s: missing plugins in ManagementList: %+v", stage, items)
			}
			if items[idx1].UI == nil || items[idx1].UI.Digest != wantSnap.digest {
				t.Fatalf("%s: local-list-one UI digest = %+v; want %s", stage, items[idx1].UI, wantSnap.digest)
			}
			if len(items[idx1].TemplateBindings) != 1 || items[idx1].TemplateBindings[0].Template != "items.data" {
				t.Fatalf("%s: local-list-one TemplateBindings = %+v; want items.data", stage, items[idx1].TemplateBindings)
			}
			if items[idx2].TemplateBindings == nil || len(items[idx2].TemplateBindings) != 0 {
				t.Fatalf("%s: local-list-two TemplateBindings = %#v; want non-nil empty slice", stage, items[idx2].TemplateBindings)
			}
		}

		check("cold")
		now = now.Add(10 * time.Second)
		check("warm-refresh")
		check("cached-hit")
	})
}

func setupBenchmarkInstalledBundle(b *testing.B) (*Service, model.PluginPackage) {
	b.Helper()
	dir := b.TempDir()
	pkg := viewBundle()
	pkg.Manifest.Name = "local-bench"
	pkg.Files["style.css"] = []byte(`body { color: var(--morning-foreground); }`)
	pkg.Files["README.md"] = []byte("# Benchmark plugin\n")
	pkg.Manifest.Docs = []string{"README.md"}

	pkgDir := filepath.Join(dir, pkg.Manifest.Name)
	if err := os.MkdirAll(pkgDir, 0o755); err != nil {
		b.Fatal(err)
	}
	manifestBytes, err := json.Marshal(pkg.Manifest)
	if err != nil {
		b.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkgDir, "plugin.json"), manifestBytes, 0o600); err != nil {
		b.Fatal(err)
	}
	for name, data := range pkg.Files {
		full := filepath.Join(pkgDir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			b.Fatal(err)
		}
		if err := os.WriteFile(full, data, 0o600); err != nil {
			b.Fatal(err)
		}
	}
	s := New(nil, nil, nil, nil, dir)
	b.Cleanup(s.Close)
	s.now = func() time.Time { return time.Now().Add(time.Minute) }
	row := model.PluginPackage{
		Name:    pkg.Manifest.Name,
		Epoch:   "bench-epoch",
		Enabled: true,
		Digest:  bundleDigest(pkg),
	}
	if _, _, err := s.acquireBundle(row, nil, 0); err != nil {
		b.Fatal(err)
	}
	hint, gen := s.peekBundleCache(row.Name)
	if _, hit, err := s.acquireBundle(row, hint, gen); err != nil || !hit {
		b.Fatalf("expected steady-state cache hit, got hit=%t err=%v", hit, err)
	}
	return s, row
}

func BenchmarkAcquireBundleCached(b *testing.B) {
	s, row := setupBenchmarkInstalledBundle(b)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		admitted, err := s.admitCall(b.Context(), row.Name, false)
		if err != nil {
			b.Fatal(err)
		}
		entry, hit, err := s.acquireBundle(row, admitted.cached, admitted.gen)
		admitted.release()
		if err != nil || !hit || entry == nil {
			b.Fatalf("cached acquisition failed: hit=%t err=%v", hit, err)
		}
	}
}

func BenchmarkAcquireBundleUncached(b *testing.B) {
	s, row := setupBenchmarkInstalledBundle(b)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		bundle, digest, err := s.readBundleWithDigest(row)
		if err != nil || digest == "" {
			b.Fatalf("uncached read failed: err=%v", err)
		}
		if _, err := uiSnapshot(bundle); err != nil {
			b.Fatal(err)
		}
	}
}

func TestBundleCacheFallbackWithoutCtimeOrInode(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		var clockMu sync.Mutex
		now := time.Now()
		f.service.now = func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return now
		}
		f.service.statMeta = func(os.FileInfo) (int64, uint64, bool) { return 0, 0, false }

		const scriptV1 = `export default () => ({text:"aaaa"});`
		const scriptV2 = `export default () => ({text:"bbbb"});`
		if len(scriptV1) != len(scriptV2) {
			t.Fatalf("scripts must have equal length")
		}

		installed := todoBundle()
		installed.Manifest.Name = "local-fallback-installed"
		installed.Files["add.js"] = []byte(scriptV1)
		install(t, f, installed)

		clockMu.Lock()
		now = now.Add(10 * time.Second)
		clockMu.Unlock()
		out, err := f.catalog.Call(f.ctx, "local-fallback-installed.add", "", jsontext.Value(`{"text":"x"}`))
		if err != nil || !strings.Contains(out, `"aaaa"`) {
			t.Fatalf("initial fallback installed call = %q, %v", out, err)
		}
		installedScript := filepath.Join(f.service.directory, "local-fallback-installed", "add.js")
		origInfo, err := os.Stat(installedScript)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(installedScript, []byte(scriptV2), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(installedScript, origInfo.ModTime(), origInfo.ModTime()); err != nil {
			t.Fatal(err)
		}
		if _, err := f.catalog.Call(f.ctx, "local-fallback-installed.add", "", jsontext.Value(`{"text":"x"}`)); !errors.Is(err, errBundleDigestMismatch) {
			t.Fatalf("fallback installed overwrite err = %v; want %v", err, errBundleDigestMismatch)
		}

		devDir := t.TempDir()
		dev := todoBundle()
		dev.Manifest.Name = "local-fallback-dev"
		dev.Files["add.js"] = []byte(scriptV1)
		if err := os.WriteFile(filepath.Join(devDir, "plugin.json"), raw(t, dev.Manifest), 0o600); err != nil {
			t.Fatal(err)
		}
		for name, data := range dev.Files {
			if err := os.WriteFile(filepath.Join(devDir, name), data, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := f.service.Install(f.ctx, model.PluginBundle{}, devDir); err != nil {
			t.Fatal(err)
		}
		clockMu.Lock()
		now = now.Add(10 * time.Second)
		clockMu.Unlock()
		out, err = f.catalog.Call(f.ctx, "local-fallback-dev.add", "", jsontext.Value(`{"text":"x"}`))
		if err != nil || !strings.Contains(out, `"aaaa"`) {
			t.Fatalf("initial fallback dev call = %q, %v", out, err)
		}
		devScript := filepath.Join(devDir, "add.js")
		devInfo, err := os.Stat(devScript)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(devScript, []byte(scriptV2), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(devScript, devInfo.ModTime(), devInfo.ModTime()); err != nil {
			t.Fatal(err)
		}
		out, err = f.catalog.Call(f.ctx, "local-fallback-dev.add", "", jsontext.Value(`{"text":"x"}`))
		if err != nil || !strings.Contains(out, `"bbbb"`) {
			t.Fatalf("fallback dev overwrite = %q, %v; want bbbb", out, err)
		}
	})
}

func TestAdmissionOrderingAcrossPromptResolveAndDevHookOrder(t *testing.T) {
	t.Parallel()

	t.Run("prompt_capability_map_admits_before_reading_and_update_waits", func(t *testing.T) {
		t.Parallel()
		databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
			f := setup(t, h)
			bundle := todoBundle()
			bundle.Manifest.Name = "local-prompt-race"
			entry := bundle.Manifest.Tools["add"]
			entry.ChatEntry = "Add v1"
			bundle.Manifest.Tools["add"] = entry
			install(t, f, bundle)

			entered := make(chan struct{})
			release := make(chan struct{})
			var paused atomic.Bool
			f.service.statMeta = func(info os.FileInfo) (int64, uint64, bool) {
				if info.Name() == "add.js" && paused.CompareAndSwap(false, true) {
					close(entered)
					<-release
				}
				return FileStatMeta(info)
			}

			type capResult struct {
				caps model.CapabilityMap
				err  error
			}
			capCh := make(chan capResult, 1)
			go func() {
				caps, err := f.catalog.CapabilityMap(f.ctx)
				capCh <- capResult{caps, err}
			}()

			select {
			case <-entered:
			case <-time.After(5 * time.Second):
				t.Fatal("CapabilityMap did not enter package stat")
			}

			updated := todoBundle()
			updated.Manifest.Name = "local-prompt-race"
			updated.Manifest.Version = "1.0.1"
			entry2 := updated.Manifest.Tools["add"]
			entry2.ChatEntry = "Add v2"
			updated.Manifest.Tools["add"] = entry2
			updated.Files["add.js"] = []byte(`export default input => ({text:"v2:" + input.text});`)

			installCh := make(chan error, 1)
			go func() {
				_, err := f.service.Install(f.ctx, updated, "")
				installCh <- err
			}()

			deadline := time.Now().Add(5 * time.Second)
			for !f.service.isUpdatingOrClosed("local-prompt-race") {
				if time.Now().After(deadline) {
					t.Fatal("Install did not set updating gate")
				}
				time.Sleep(time.Millisecond)
			}
			select {
			case err := <-installCh:
				t.Fatalf("Install finished before in-flight CapabilityMap released: %v", err)
			case <-time.After(25 * time.Millisecond):
			}

			close(release)
			if err := <-installCh; err != nil {
				t.Fatalf("Install failed: %v", err)
			}
			res := <-capCh
			if res.err != nil {
				t.Fatalf("CapabilityMap failed during concurrent update: %v", res.err)
			}
			idx := slices.IndexFunc(res.caps.Plugins, func(row model.CapabilityPlugin) bool { return row.Name == "local-prompt-race.add" })
			if idx < 0 || res.caps.Plugins[idx].Purpose != "Add v2" {
				t.Fatalf("CapabilityMap missing or stale updated plugin: %+v", res.caps.Plugins)
			}
		})
	})

	t.Run("resolve_waits_for_update_gate_before_reading_package", func(t *testing.T) {
		t.Parallel()
		databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
			f := setup(t, h)
			devDir := t.TempDir()
			b := todoBundle()
			b.Manifest.Name = "local-resolve-gate"
			if err := os.WriteFile(filepath.Join(devDir, "plugin.json"), raw(t, b.Manifest), 0o600); err != nil {
				t.Fatal(err)
			}
			for name, data := range b.Files {
				if err := os.WriteFile(filepath.Join(devDir, name), data, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := f.service.Install(f.ctx, model.PluginBundle{}, devDir); err != nil {
				t.Fatal(err)
			}

			finish, err := f.service.stopForUpdate(f.ctx, "local-resolve-gate")
			if err != nil {
				t.Fatal(err)
			}

			resolvedCh := make(chan error, 1)
			go func() {
				_, err := f.service.Resolve(f.ctx, "local-resolve-gate.add")
				resolvedCh <- err
			}()

			select {
			case err := <-resolvedCh:
				finish()
				t.Fatalf("Resolve bypassed active update gate: %v", err)
			case <-time.After(30 * time.Millisecond):
			}

			finish()
			select {
			case err := <-resolvedCh:
				if err != nil {
					t.Fatalf("Resolve failed after update gate released: %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("Resolve did not complete after update gate released")
			}
		})
	})

	t.Run("dev_hook_candidate_order_waits_for_update_gate", func(t *testing.T) {
		t.Parallel()
		databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
			f := setup(t, h)
			devDir := t.TempDir()
			b := model.PluginBundle{
				Manifest: model.PluginManifest{
					Name: "local-hook-order-gate", Description: "Test fixture",
					Version: "1.0.0",
					Hooks: map[string]model.PluginHook{
						model.HookBefore: {Script: "before.js", Order: 5, Tools: []string{"fixture_target"}, OnError: "allow"},
					},
				},
				Files: map[string][]byte{
					"before.js": []byte(`export default () => ({});`),
				},
			}
			if err := os.WriteFile(filepath.Join(devDir, "plugin.json"), raw(t, b.Manifest), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(devDir, "before.js"), b.Files["before.js"], 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := f.service.Install(f.ctx, model.PluginBundle{}, devDir); err != nil {
				t.Fatal(err)
			}

			finish, err := f.service.stopForUpdate(f.ctx, "local-hook-order-gate")
			if err != nil {
				t.Fatal(err)
			}

			hookDone := make(chan error, 1)
			go func() {
				_, err := f.service.AgentHooks(false).BeforeTool(f.ctx, agenttool.ResolvedTool{ID: "fixture_target"}, jsontext.Value(`{}`))
				hookDone <- err
			}()

			select {
			case err := <-hookDone:
				finish()
				t.Fatalf("BeforeTool bypassed active update gate during dev hook ordering: %v", err)
			case <-time.After(30 * time.Millisecond):
			}

			finish()
			select {
			case err := <-hookDone:
				if err != nil {
					t.Fatalf("BeforeTool failed after update gate released: %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("BeforeTool did not complete after update gate released")
			}
		})
	})
}

type hookTestModelFunc func(context.Context, llm.Request, func(llm.Event) error) (llm.Response, error)

func (fn hookTestModelFunc) Generate(ctx context.Context, req llm.Request, emit func(llm.Event) error) (llm.Response, error) {
	return fn(ctx, req, emit)
}

func TestDurableHookPreJournalUpdateMarksCanceledAndSkipsAllowReplay(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name            string
		onError         string
		wantDecision    string
		wantTargetCalls int32
	}{
		{name: "allow", onError: "allow", wantDecision: "error", wantTargetCalls: 1},
		{name: "deny", onError: "deny", wantDecision: "deny", wantTargetCalls: 0},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
				var hookCalls, targetCalls, modelCalls atomic.Int32
				hookTick := agenttool.Entry{
					Definition: agenttool.ToolDefinition{
						ID:             "hook_tick",
						Name:           "HookTick",
						Description:    "Count hook script execution",
						TimeoutSeconds: 10,
						ReadOnly:       true,
						InputSchema:    jsontext.Value(`{"type":"object","additionalProperties":false}`),
					},
					Execute: func(context.Context, agenttool.ResolvedTool, jsontext.Value) (string, error) {
						hookCalls.Add(1)
						return `{"ok":true}`, nil
					},
				}
				targetTool := agenttool.Entry{
					Definition: agenttool.ToolDefinition{
						ID:             "fixture_target",
						Name:           "FixtureTarget",
						Description:    "Count target tool execution",
						TimeoutSeconds: 10,
						ReadOnly:       true,
						InputSchema:    jsontext.Value(`{"type":"object","additionalProperties":false}`),
					},
					Execute: func(context.Context, agenttool.ResolvedTool, jsontext.Value) (string, error) {
						targetCalls.Add(1)
						return `{"ran":true}`, nil
					},
				}
				f := setup(t, h, hookTick, targetTool)
				agents := agent.NewService(agentdb.New(h))
				t.Cleanup(agents.Close)

				bundle := model.PluginBundle{
					Manifest: model.PluginManifest{
						Name:        "local-guard",
						Version:     "1.0.0",
						Description: "Uses hook_tick",
						Hooks: map[string]model.PluginHook{
							model.HookBefore: {Script: "before.js", TimeoutMs: new(10000), Tools: []string{"fixture_target"}, OnError: tc.onError},
						},
					},
					Files: map[string][]byte{
						"before.js": []byte(`export default () => { morning.call("hook_tick", {}); return {}; };`),
					},
				}
				install(t, f, bundle)

				entered := make(chan struct{})
				release := make(chan struct{})
				var paused atomic.Bool
				f.service.statMeta = func(info os.FileInfo) (int64, uint64, bool) {
					if info.Name() == "before.js" && paused.CompareAndSwap(false, true) {
						close(entered)
						<-release
					}
					return FileStatMeta(info)
				}

				var crashed atomic.Bool
				callbackName := "test:crash_after_prejournal_cancel_" + tc.name
				if err := h.Write().Callback().Update().After("gorm:update").Register(callbackName, func(tx *gorm.DB) {
					if tx.Statement.Table != "agent_session_entries" {
						return
					}
					fields, ok := tx.Statement.Dest.(map[string]any)
					if !ok {
						return
					}
					rawHooks, ok := fields["hooks"].(sqltype.JSON)
					if !ok {
						return
					}
					recs, err := rawHooks.Decode[[]agentmodel.HookRecord]()
					if err != nil {
						return
					}
					for _, rec := range recs {
						if rec.Package == "local-guard" && !rec.FinishedAt.IsZero() && crashed.CompareAndSwap(false, true) {
							goruntime.Goexit()
						}
					}
				}); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = h.Write().Callback().Update().Remove(callbackName) })

				resolvedTarget, err := f.catalog.Resolve(f.ctx, "fixture_target")
				if err != nil {
					t.Fatal(err)
				}
				modelFn := hookTestModelFunc(func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
					if modelCalls.Add(1) == 1 {
						return llm.Response{
							Status: "tool_calls",
							ToolCalls: []llm.ToolCall{{
								ID:        "call-1",
								Name:      req.Tools[0].Name,
								Arguments: jsontext.Value(`{}`),
							}},
						}, nil
					}
					return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "done")}, nil
				})

				call := agent.Call{
					CheckpointHost: jsontext.Value(`{"host":"test"}`),
					Model:          modelFn,
					Tools:          f.catalog,
					Request: agent.Request{
						Model: llm.Request{
							Model:    llm.ResolvedModel{ModelID: "fixture", Protocol: "openai-responses", ForwardID: "fixture", Info: llm.ModelInfo{ContextWindow: 32000}},
							Messages: []llm.Message{llm.TextMessage(llm.RoleUser, "run target")},
						},
						Tools:          []agenttool.ResolvedTool{resolvedTarget},
						Hooks:          f.service.AgentHooks(false),
						MaxSteps:       4,
						TimeoutSeconds: 15,
					},
				}

				handle, err := agents.Start(f.ctx, call, nil)
				if err != nil {
					t.Fatal(err)
				}
				select {
				case <-entered:
				case <-time.After(5 * time.Second):
					t.Fatal("durable hook did not reach pre-journal preparation barrier")
				}

				updated := bundle
				updated.Manifest.Version = "2.0.0"
				updated.Files = map[string][]byte{
					"before.js": []byte(`export default () => { morning.call("hook_tick", {}); return {deny: "v2 must not run"}; };`),
				}
				installCh := make(chan error, 1)
				go func() {
					_, err := f.service.Install(f.ctx, updated, "")
					installCh <- err
				}()

				deadline := time.Now().Add(5 * time.Second)
				for !f.service.isUpdatingOrClosed("local-guard") {
					if time.Now().After(deadline) {
						t.Fatal("Install did not acquire updating gate")
					}
					time.Sleep(time.Millisecond)
				}
				close(release)

				if err := <-installCh; err != nil {
					t.Fatalf("Install v2 failed: %v", err)
				}
				if err := agents.Wait(f.ctx, handle); err != nil {
					t.Fatalf("agents.Wait failed: %v", err)
				}
				if !crashed.Load() {
					t.Fatal("expected simulated crash right after pre-journal canceled hook record persisted")
				}
				if hookCalls.Load() != 0 || targetCalls.Load() != 0 {
					t.Fatalf("pre-recovery counts hook=%d target=%d; want 0, 0", hookCalls.Load(), targetCalls.Load())
				}

				entries, err := agents.Store().Entries(f.ctx, handle.SessionID, handle.InputEntryID, 0, 0, 30)
				if err != nil {
					t.Fatal(err)
				}
				var persisted []agentmodel.HookRecord
				for _, e := range entries {
					if e.Role == "tool" && !e.Hooks.IsSQLNull() {
						recs, err := e.Hooks.Decode[[]agentmodel.HookRecord]()
						if err != nil {
							t.Fatal(err)
						}
						persisted = append(persisted, recs...)
					}
				}
				if len(persisted) != 1 {
					t.Fatalf("expected 1 persisted hook record, got %+v", persisted)
				}
				if !persisted[0].Canceled || persisted[0].Decision != tc.wantDecision || persisted[0].FinishedAt.IsZero() {
					t.Fatalf("unexpected pre-journal canceled record: %+v (want Canceled=true Decision=%s)", persisted[0], tc.wantDecision)
				}

				f.service.statMeta = nil
				recovered := agent.NewService(agentdb.New(h))
				t.Cleanup(recovered.Close)
				resumeCall := call
				resumeCall.SessionID = handle.SessionID
				resumeCall.RestartEntryID = handle.InputEntryID
				resumeCall.Request.Model.Messages = nil
				resumeHandle, err := recovered.Start(f.ctx, resumeCall, nil)
				if err != nil {
					t.Fatal(err)
				}
				if err := recovered.Wait(f.ctx, resumeHandle); err != nil {
					t.Fatalf("recovery wait failed: %v", err)
				}
				if hookCalls.Load() != 0 {
					t.Fatalf("canceled hook re-executed during recovery: hookCalls=%d", hookCalls.Load())
				}
				if targetCalls.Load() != tc.wantTargetCalls {
					t.Fatalf("recovery targetCalls=%d; want %d", targetCalls.Load(), tc.wantTargetCalls)
				}
			})
		})
	}
}

func TestCachedManifestReturnedCopiesAreIsolated(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		now := time.Now()
		f.service.now = func() time.Time { return now }

		devDir := t.TempDir()
		b := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:         "local-immut",
				Version:      "1.0.0",
				Description:  "Immutability fixture",
				Config:       jsontext.Value(`{"mode":"fast"}`),
				ConfigSchema: jsontext.Value(`{"type":"object","properties":{"mode":{"type":"string"}}}`),
				Tools: map[string]model.PluginTool{
					"plain": {
						Script:       "plain.js",
						Description:  "No workspace params",
						InputSchema:  jsontext.Value(`{"type":"object","properties":{"q":{"type":"string"}}}`),
						OutputSchema: jsontext.Value(`{"type":"object","properties":{"ok":{"type":"boolean"}}}`),
					},
					"bound": {
						Script:       "bound.js",
						Description:  "With workspace param",
						Parameters:   map[string]string{"doc": "file"},
						InputSchema:  jsontext.Value(`{"type":"object","properties":{}}`),
						OutputSchema: jsontext.Value(`{"type":"object","properties":{"ok":{"type":"boolean"}}}`),
					},
				},
				Hooks: map[string]model.PluginHook{
					model.HookBefore: {Script: "hook.js", Tools: []string{"doc.read"}, OnError: "allow"},
				},
			},
			Files: map[string][]byte{
				"plain.js": []byte(`export default () => ({ok:true});`),
				"bound.js": []byte(`export default () => ({ok:true});`),
				"hook.js":  []byte(`export default () => ({});`),
			},
		}
		if err := os.WriteFile(filepath.Join(devDir, "plugin.json"), raw(t, b.Manifest), 0o600); err != nil {
			t.Fatal(err)
		}
		for name, data := range b.Files {
			if err := os.WriteFile(filepath.Join(devDir, name), data, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := f.service.Install(f.ctx, model.PluginBundle{}, devDir); err != nil {
			t.Fatal(err)
		}

		now = now.Add(10 * time.Second)
		if _, err := f.service.ManagementList(f.ctx); err != nil {
			t.Fatal(err)
		}

		list1, err := f.service.ManagementList(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		idx := slices.IndexFunc(list1, func(item model.PluginSummary) bool { return item.Name == "local-immut" })
		if idx < 0 {
			t.Fatalf("missing local-immut in ManagementList")
		}
		origPlainInput := string(list1[idx].Tools[slices.IndexFunc(list1[idx].Tools, func(fn model.PluginToolSummary) bool { return fn.Name == "local-immut.plain" })].InputSchema)
		for i := range list1[idx].Tools {
			if len(list1[idx].Tools[i].InputSchema) > 0 {
				list1[idx].Tools[i].InputSchema[0] = 'X'
			}
			if list1[idx].Tools[i].Parameters != nil {
				list1[idx].Tools[i].Parameters["doc"] = "mutated"
				list1[idx].Tools[i].Parameters["injected"] = "table"
			}
		}
		if len(list1[idx].Hooks) != 1 || len(list1[idx].Hooks[0].Tools) != 1 {
			t.Fatalf("unexpected hooks: %+v", list1[idx].Hooks)
		}
		list1[idx].Hooks[0].Tools[0] = "tampered.tool"

		execList1, err := f.service.List(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		eIdx := slices.IndexFunc(execList1, func(item model.PluginSummary) bool { return item.Name == "local-immut" })
		if eIdx < 0 {
			t.Fatalf("missing local-immut in List")
		}
		for i := range execList1[eIdx].Tools {
			if len(execList1[eIdx].Tools[i].InputSchema) > 0 {
				execList1[eIdx].Tools[i].InputSchema[0] = 'Y'
			}
			if execList1[eIdx].Tools[i].Parameters != nil {
				execList1[eIdx].Tools[i].Parameters["doc"] = "mutated-list"
			}
		}

		resolved1, err := f.service.Resolve(f.ctx, "local-immut.plain")
		if err != nil {
			t.Fatal(err)
		}
		resolved1.InputSchema[0] = 'Z'

		cat1, err := f.service.CatalogDeclarations(f.ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		cIdx := slices.IndexFunc(cat1, func(item model.CatalogTool) bool { return item.Name == "local-immut.plain" })
		if cIdx < 0 {
			t.Fatalf("missing local-immut.plain in CatalogDeclarations")
		}
		origPlainOutput := string(cat1[cIdx].OutputSchema)
		cat1[cIdx].InputSchema[0] = 'Q'
		cat1[cIdx].OutputSchema[0] = 'Q'

		cfg1, err := f.service.GetConfig(f.ctx, "local-immut")
		if err != nil {
			t.Fatal(err)
		}
		origConfigSchema := string(cfg1.Schema)
		cfg1.Schema[0] = 'W'

		list2, err := f.service.ManagementList(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		idx2 := slices.IndexFunc(list2, func(item model.PluginSummary) bool { return item.Name == "local-immut" })
		plainFn2 := list2[idx2].Tools[slices.IndexFunc(list2[idx2].Tools, func(fn model.PluginToolSummary) bool { return fn.Name == "local-immut.plain" })]
		boundFn2 := list2[idx2].Tools[slices.IndexFunc(list2[idx2].Tools, func(fn model.PluginToolSummary) bool { return fn.Name == "local-immut.bound" })]
		if string(plainFn2.InputSchema) != origPlainInput {
			t.Fatalf("ManagementList plain InputSchema mutated: got %q, want %q", plainFn2.InputSchema, origPlainInput)
		}
		if len(boundFn2.Parameters) != 1 || boundFn2.Parameters["doc"] != "file" {
			t.Fatalf("ManagementList bound Parameters mutated: %+v", boundFn2.Parameters)
		}
		if len(list2[idx2].Hooks[0].Tools) != 1 || list2[idx2].Hooks[0].Tools[0] != "doc.read" {
			t.Fatalf("ManagementList hook Tools mutated: %+v", list2[idx2].Hooks[0].Tools)
		}

		resolved2, err := f.service.Resolve(f.ctx, "local-immut.plain")
		if err != nil {
			t.Fatal(err)
		}
		if string(resolved2.InputSchema) != origPlainInput {
			t.Fatalf("Resolve plain InputSchema mutated: got %q, want %q", resolved2.InputSchema, origPlainInput)
		}

		cat2, err := f.service.CatalogDeclarations(f.ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		cIdx2 := slices.IndexFunc(cat2, func(item model.CatalogTool) bool { return item.Name == "local-immut.plain" })
		if string(cat2[cIdx2].InputSchema) != origPlainInput || string(cat2[cIdx2].OutputSchema) != origPlainOutput {
			t.Fatalf("CatalogDeclarations schemas mutated: in=%q out=%q", cat2[cIdx2].InputSchema, cat2[cIdx2].OutputSchema)
		}

		cfg2, err := f.service.GetConfig(f.ctx, "local-immut")
		if err != nil {
			t.Fatal(err)
		}
		if string(cfg2.Schema) != origConfigSchema {
			t.Fatalf("GetConfig Schema mutated: got %q, want %q", cfg2.Schema, origConfigSchema)
		}
	})
}

func TestBundleCacheAndActiveMapsStayBounded(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		now := time.Now()
		f.service.now = func() time.Time { return now }

		for i := range 20 {
			missing := fmt.Sprintf("missing-pkg-%02d", i)
			_, _ = f.service.Resolve(f.ctx, missing+".add")
			_, _ = f.service.CallView(f.ctx, missing, "op", "", nil)
			_, _ = f.service.ViewDocument(f.ctx, missing, "main", strings.Repeat("0", 64), "")
		}
		f.service.mu.Lock()
		activeAfterMissing := len(f.service.active)
		bundlesAfterMissing := len(f.service.bundles)
		f.service.mu.Unlock()
		if activeAfterMissing != 0 || bundlesAfterMissing != 0 {
			t.Fatalf("nonexistent queries leaked map entries: active=%d bundles=%d", activeAfterMissing, bundlesAfterMissing)
		}

		for i := range 5 {
			name := fmt.Sprintf("local-churn-%02d", i)
			b := todoBundle()
			b.Manifest.Name = name
			install(t, f, b)
			now = now.Add(10 * time.Second)
			if _, err := f.catalog.Call(f.ctx, name+".add", "", jsontext.Value(`{"text":"x"}`)); err != nil {
				t.Fatalf("call %s: %v", name, err)
			}
			if err := f.service.Uninstall(f.ctx, name); err != nil {
				t.Fatalf("uninstall %s: %v", name, err)
			}
		}

		f.service.mu.Lock()
		activeAfterChurn := len(f.service.active)
		bundlesAfterChurn := len(f.service.bundles)
		f.service.mu.Unlock()
		f.service.codeMu.Lock()
		compiledAfterChurn := len(f.service.compiled)
		f.service.codeMu.Unlock()
		if activeAfterChurn != 0 || bundlesAfterChurn != 0 || compiledAfterChurn != 0 {
			t.Fatalf("uninstall churn leaked map entries: active=%d bundles=%d compiled=%d", activeAfterChurn, bundlesAfterChurn, compiledAfterChurn)
		}

		_, oldGen := f.service.peekBundleCache("local-late-read")
		f.service.evictBundle("local-late-read")
		f.service.storeBundleCache("local-late-read", &cachedBundle{
			key: bundleCacheKey{name: "local-late-read", epoch: "e1", digest: "d1"},
		}, oldGen)
		f.service.mu.Lock()
		lateStored := f.service.bundles["local-late-read"]
		f.service.mu.Unlock()
		if lateStored != nil {
			t.Fatalf("late stale read bypassed generation eviction: %+v", lateStored)
		}
	})
}

func TestDocumentsAndConfigTargetAdmitBeforePackageLookup(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		b := todoBundle()
		b.Manifest.Name = "local-doc-cfg"
		b.Manifest.Docs = []string{"README.md"}
		b.Manifest.Config = jsontext.Value(`{"mode":"fast"}`)
		b.Manifest.ConfigSchema = jsontext.Value(`{"type":"object","properties":{"mode":{"type":"string"}}}`)
		b.Files["README.md"] = []byte("# Guide\n")
		install(t, f, b)

		finish, err := f.service.stopForUpdate(f.ctx, "local-doc-cfg")
		if err != nil {
			t.Fatal(err)
		}

		docsCh := make(chan error, 1)
		go func() {
			_, err := f.service.Documents(f.ctx, "local-doc-cfg")
			docsCh <- err
		}()
		cfgCh := make(chan error, 1)
		go func() {
			_, err := f.service.GetConfig(f.ctx, "local-doc-cfg")
			cfgCh <- err
		}()
		setCfgCh := make(chan error, 1)
		go func() {
			_, err := f.service.SetConfig(f.ctx, "local-doc-cfg", jsontext.Value(`{"mode":"safe"}`), false)
			setCfgCh <- err
		}()
		activeCh := make(chan error, 1)
		go func() {
			activeCh <- f.service.CheckActive(f.ctx, "local-doc-cfg")
		}()

		select {
		case err := <-docsCh:
			finish()
			t.Fatalf("Documents bypassed active update gate: %v", err)
		case err := <-cfgCh:
			finish()
			t.Fatalf("GetConfig bypassed active update gate: %v", err)
		case err := <-setCfgCh:
			finish()
			t.Fatalf("SetConfig bypassed active update gate: %v", err)
		case err := <-activeCh:
			finish()
			t.Fatalf("CheckActive bypassed active update gate: %v", err)
		case <-time.After(30 * time.Millisecond):
		}

		finish()
		for name, ch := range map[string]chan error{
			"Documents":   docsCh,
			"GetConfig":   cfgCh,
			"SetConfig":   setCfgCh,
			"CheckActive": activeCh,
		} {
			select {
			case err := <-ch:
				if err != nil {
					t.Fatalf("%s failed after update gate released: %v", name, err)
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("%s did not complete after update gate released", name)
			}
		}

		if err := f.service.SetEnabled(f.ctx, "local-doc-cfg", false); err != nil {
			t.Fatal(err)
		}
		finishDisabled, err := f.service.stopForUpdate(f.ctx, "local-doc-cfg")
		if err != nil {
			t.Fatal(err)
		}
		disabledDocsCh := make(chan error, 1)
		go func() {
			_, err := f.service.Documents(f.ctx, "local-doc-cfg")
			disabledDocsCh <- err
		}()
		select {
		case err := <-disabledDocsCh:
			finishDisabled()
			t.Fatalf("disabled Documents bypassed active update gate: %v", err)
		case <-time.After(30 * time.Millisecond):
		}
		finishDisabled()
		select {
		case err := <-disabledDocsCh:
			if err != nil {
				t.Fatalf("disabled Documents failed after update gate released: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("disabled Documents did not complete after update gate released")
		}

		entered := make(chan struct{})
		release := make(chan struct{})
		var paused atomic.Bool
		devDir := t.TempDir()
		dev := b
		dev.Manifest.Name = "local-doc-cfg-dev"
		if err := os.WriteFile(filepath.Join(devDir, "plugin.json"), raw(t, dev.Manifest), 0o600); err != nil {
			t.Fatal(err)
		}
		for name, data := range dev.Files {
			if err := os.WriteFile(filepath.Join(devDir, name), data, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := f.service.Install(f.ctx, model.PluginBundle{}, devDir); err != nil {
			t.Fatal(err)
		}
		f.service.statMeta = func(info os.FileInfo) (int64, uint64, bool) {
			if info.Name() == "README.md" && paused.CompareAndSwap(false, true) {
				close(entered)
				<-release
			}
			return FileStatMeta(info)
		}

		devCfgCh := make(chan error, 1)
		go func() {
			_, err := f.service.GetConfig(f.ctx, "local-doc-cfg-dev")
			devCfgCh <- err
		}()
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("GetConfig on dev package did not enter stat")
		}
		stopCh := make(chan error, 1)
		var stopFinish func()
		go func() {
			var stopErr error
			stopFinish, stopErr = f.service.stopForUpdate(f.ctx, "local-doc-cfg-dev")
			stopCh <- stopErr
		}()
		select {
		case err := <-stopCh:
			stopFinish()
			t.Fatalf("stopForUpdate returned before in-flight GetConfig released: %v", err)
		case <-time.After(30 * time.Millisecond):
		}
		close(release)
		if err := <-stopCh; err != nil {
			t.Fatalf("stopForUpdate failed: %v", err)
		}
		stopFinish()
		if err := <-devCfgCh; err != nil {
			t.Fatalf("GetConfig failed: %v", err)
		}
	})
}
