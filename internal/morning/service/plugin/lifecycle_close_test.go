package plugin

import (
	"context"
	"encoding/json/jsontext"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
)

func blockingViewBundle() model.PluginBundle {
	b := todoBundle()
	b.Manifest.Description += " text.blocking_probe"
	b.Manifest.UI = &model.PluginUI{
		Pages: []model.PluginUIPage{{ID: "main", Title: "Todo View", Entry: "view.html"}},
	}
	b.Files["view.html"] = []byte(`<!doctype html><html><body>ok</body></html>`)
	b.Files["add.js"] = []byte(`export default () => morning.call("text.blocking_probe", {})`)
	fn := b.Manifest.Tools["add"]
	fn.InputSchema = jsontext.Value(`{"type":"object"}`)
	b.Manifest.Tools["add"] = fn
	return b
}

func TestServiceCloseDrainsActiveCallsInvalidatesViewsAndStopsUpdateChecks(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, _ *db.Store, h *database.Handle) {
		entered := make(chan struct{})
		canceled := make(chan struct{})
		release := make(chan struct{})
		var callFinished atomic.Bool

		probe := agenttool.Entry{
			Definition: agenttool.ToolDefinition{
				ID:             "text.blocking_probe",
				Name:           "Blocking probe",
				Description:    "Blocks until canceled and released",
				InputSchema:    jsontext.Value(`{"type":"object"}`),
				ReadOnly:       true,
				TimeoutSeconds: 30,
			},
			Execute: func(ctx context.Context, _ agenttool.ResolvedTool, _ jsontext.Value) (string, error) {
				close(entered)
				<-ctx.Done()
				close(canceled)
				<-release
				callFinished.Store(true)
				return `{}`, context.Cause(ctx)
			},
		}

		f := setup(t, h, probe)
		install(t, f, blockingViewBundle())

		digest := viewDigest(t, f, "local-todo")
		if _, err := f.service.ViewDocument(f.ctx, "local-todo", "main", digest, ""); err != nil {
			t.Fatalf("ViewDocument before Close: %v", err)
		}

		f.service.StartUpdateChecks(f.ctx)

		selected, err := f.service.Resolve(f.ctx, "local-todo.add")
		if err != nil {
			t.Fatalf("Resolve: %v", err)
		}
		callCtx, cancelCall := context.WithCancel(f.ctx)
		defer cancelCall()
		execDone := make(chan error, 1)
		go func() {
			_, execErr := f.service.Execute(callCtx, selected, jsontext.Value(`{}`))
			execDone <- execErr
		}()

		select {
		case <-entered:
		case err := <-execDone:
			t.Fatalf("Execute exited before entering probe: %v", err)
		case <-time.After(5 * time.Second):
			t.Fatal("Execute did not enter blocking probe")
		}

		closeDone := make(chan struct{})
		go func() {
			f.service.Close()
			close(closeDone)
		}()

		select {
		case <-canceled:
		case <-closeDone:
			cancelCall()
			close(release)
			<-execDone
			t.Fatal("Close returned without canceling and waiting for active call")
		case <-time.After(5 * time.Second):
			cancelCall()
			close(release)
			<-execDone
			t.Fatal("Close did not cancel active call")
		}

		if _, err := f.service.ViewDocument(f.ctx, "local-todo", "main", digest, ""); err == nil {
			cancelCall()
			close(release)
			<-closeDone
			<-execDone
			t.Fatal("ViewDocument succeeded after Close started")
		}

		select {
		case <-closeDone:
			cancelCall()
			close(release)
			<-execDone
			t.Fatal("Close returned while active call was still running")
		case <-time.After(50 * time.Millisecond):
		}

		close(release)

		select {
		case <-closeDone:
		case <-time.After(5 * time.Second):
			t.Fatal("Close did not finish after active call exited")
		}
		if !callFinished.Load() {
			t.Fatal("Close returned before active call finished")
		}
		<-execDone
	})
}

func TestServiceStartUpdateChecksAndCloseConcurrentRace(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, _ *db.Store, h *database.Handle) {
		f := setup(t, h)
		var wg sync.WaitGroup
		start := make(chan struct{})
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			f.service.StartUpdateChecks(f.ctx)
		}()
		go func() {
			defer wg.Done()
			<-start
			f.service.Close()
		}()
		close(start)
		wg.Wait()
		f.service.Close()
	})
}

func TestLifecycleWorkspaceWriteDoesNotHoldMemoryLock(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, _ *db.Store, h *database.Handle) {
		f := setup(t, h)
		install(t, f, blockingViewBundle())

		digest := viewDigest(t, f, "local-todo")

		inWrite := make(chan struct{})
		releaseWrite := make(chan struct{})
		var hooked atomic.Bool
		var pauseOnce sync.Once
		hooked.Store(true)
		t.Cleanup(func() {
			hooked.Store(false)
			select {
			case <-releaseWrite:
			default:
				close(releaseWrite)
			}
		})

		cbName := "test:pause_plugin_lifecycle_write"
		if err := h.Write().Callback().Create().Before("gorm:create").Register(cbName, func(tx *gorm.DB) {
			if !hooked.Load() || tx.Statement == nil || tx.Statement.Table != "plugin_packages" {
				return
			}
			pauseOnce.Do(func() {
				close(inWrite)
				<-releaseWrite
			})
		}); err != nil {
			t.Fatalf("register create callback: %v", err)
		}
		if err := h.Write().Callback().Update().Before("gorm:update").Register(cbName, func(tx *gorm.DB) {
			if !hooked.Load() || tx.Statement == nil || tx.Statement.Table != "plugin_packages" {
				return
			}
			pauseOnce.Do(func() {
				close(inWrite)
				<-releaseWrite
			})
		}); err != nil {
			t.Fatalf("register update callback: %v", err)
		}

		disableDone := make(chan error, 1)
		go func() {
			disableDone <- f.service.SetEnabled(f.ctx, "local-todo", false)
		}()

		select {
		case <-inWrite:
		case err := <-disableDone:
			t.Fatalf("SetEnabled finished before reaching WorkspaceWrite callback: %v", err)
		case <-time.After(5 * time.Second):
			t.Fatal("SetEnabled did not reach WorkspaceWrite")
		}

		listDone := make(chan error, 1)
		go func() {
			_, listErr := f.service.ListJobs(f.ctx)
			listDone <- listErr
		}()

		select {
		case err := <-listDone:
			if err != nil {
				close(releaseWrite)
				<-disableDone
				t.Fatalf("ListJobs failed during lifecycle WorkspaceWrite: %v", err)
			}
		case <-time.After(500 * time.Millisecond):
			close(releaseWrite)
			<-disableDone
			t.Fatal("ListJobs blocked on s.mu while lifecycle held WorkspaceWrite")
		}

		close(releaseWrite)
		if err := <-disableDone; err != nil {
			t.Fatalf("SetEnabled: %v", err)
		}
		if _, err := f.service.ViewDocument(f.ctx, "local-todo", "main", digest, ""); err == nil {
			t.Fatal("ViewDocument still succeeded after SetEnabled(false)")
		}
	})
}
