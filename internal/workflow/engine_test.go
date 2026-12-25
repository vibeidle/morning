package workflow

import (
	"context"
	"encoding/json/jsontext"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/workflow/db"
	"github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestRunCancellationAndCapacity(t *testing.T) {
	t.Parallel()
	handle := databasetest.Open(t, database.SQLite)
	store := db.New(handle)
	errors := make(chan error, 2)
	engine, err := New(t.Context(), store, 2, 10, func(err error) { errors <- err })
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	config, err := sqltype.ParseJSON([]byte(`{"goal":"frozen"}`))
	if err != nil {
		t.Fatal(err)
	}
	input := model.Run{Config: config, DeadlineAt: time.Now().Add(time.Minute)}
	started := make(chan struct{})
	caller, cancel := context.WithCancel(t.Context())
	run, err := engine.StartBackground(caller, input, func(ctx context.Context, run model.Run, flow *Flow) (Outcome, error) {
		close(started)
		<-ctx.Done()
		return Outcome{Status: "succeeded", Result: jsontext.Value(`{"partial":"retained"}`)}, ctx.Err()
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	<-started
	cancel()
	if _, err := engine.ClaimBackground(t.Context(), func() (model.Run, error) { t.Fatal("claimed without background capacity"); return input, nil }, func(context.Context, model.Run, *Flow) (Outcome, error) {
		t.Error("unclaimed work executed")
		return Outcome{}, nil
	}, nil); err == nil {
		t.Fatal("reserved unavailable background capacity")
	}
	if _, err := engine.StartBackground(t.Context(), input, func(context.Context, model.Run, *Flow) (Outcome, error) {
		t.Error("busy work executed")
		return Outcome{}, nil
	}, nil); err == nil {
		t.Fatal("background execution consumed the reserved interactive slot")
	}
	interactive, err := engine.Start(t.Context(), input, func(ctx context.Context, run model.Run, flow *Flow) (Outcome, error) {
		<-ctx.Done()
		return Outcome{}, ctx.Err()
	}, nil)
	if err != nil {
		t.Fatal("background work blocked interactive admission", err)
	}
	if _, err := engine.Start(t.Context(), input, func(context.Context, model.Run, *Flow) (Outcome, error) {
		t.Error("work exceeded total capacity")
		return Outcome{}, nil
	}, nil); err == nil {
		t.Fatal("total capacity was not enforced")
	}
	if err := engine.Cancel(interactive.ID); err != nil {
		t.Fatal(err)
	}
	if err := engine.Cancel(run.ID); err != nil {
		t.Fatal(err)
	}
	for _, id := range []base.RunID{run.ID, interactive.ID} {
		if err := engine.Wait(t.Context(), id); err != nil {
			t.Fatal(err)
		}
	}
	released, err := engine.StartBackground(t.Context(), input, func(context.Context, model.Run, *Flow) (Outcome, error) {
		return Outcome{Status: "succeeded"}, nil
	}, nil)
	if err != nil {
		t.Fatal("terminal background retained capacity", err)
	}
	if err := engine.Wait(t.Context(), released.ID); err != nil {
		t.Fatal(err)
	}
	engine.Close()
	select {
	case err := <-errors:
		t.Fatal(err)
	default:
	}
	saved, err := store.Run(t.Context(), run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Status != "canceled" || saved.ResultContentID == "" {
		t.Fatalf("invalid cancellation state %+v", saved)
	}
	if _, err := engine.Start(t.Context(), input, func(context.Context, model.Run, *Flow) (Outcome, error) {
		t.Fatal("closed engine executed work")
		return Outcome{}, nil
	}, nil); err == nil {
		t.Fatal("closed engine accepted run")
	}
	orphan := model.Run{ID: base.NewRunID(), Config: config, Status: "running", StartedAt: time.Now(), DeadlineAt: time.Now().Add(time.Minute)}
	if err := store.CreateRun(t.Context(), orphan); err != nil {
		t.Fatal(err)
	}
	if err := store.InterruptRunning(t.Context()); err != nil {
		t.Fatal(err)
	}
	interrupted, err := store.Run(t.Context(), orphan.ID)
	if err != nil {
		t.Fatal(err)
	}
	if interrupted.Status != "failed" || interrupted.FinishedAt.IsZero() {
		t.Fatal("orphan execution not marked failed")
	}
	saved, err = store.Run(t.Context(), run.ID)
	if err != nil || saved.Status != "canceled" {
		t.Fatal("startup changed an already terminal run")
	}
}

// TestCompletionCallbackLifecycle verifies: One terminal callback must not consume the only main slot, but shutdown still owns it.
func TestCompletionCallbackLifecycle(t *testing.T) {
	t.Parallel()
	handle := databasetest.Open(t, database.SQLite)
	store := db.New(handle)
	engine, err := New(t.Context(), store, 1, 10, func(err error) { t.Error(err) })
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	config, err := sqltype.ParseJSON([]byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	input := model.Run{Config: config, DeadlineAt: time.Now().Add(time.Minute)}
	entered := make(chan struct{})
	finished := make(chan struct{})
	first, err := engine.Start(t.Context(), input, func(context.Context, model.Run, *Flow) (Outcome, error) {
		return Outcome{Status: "partial", Result: jsontext.Value(`{"text":"available portion"}`)}, nil
	}, func(ctx context.Context, run model.Run) error {
		if run.Status != "partial" || run.ResultContentID == "" || run.FinishedAt.IsZero() {
			t.Error("callback did not receive persisted terminal state", run)
		}
		close(entered)
		<-ctx.Done()
		close(finished)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("callback did not start")
	}
	if err := engine.Wait(ctx, first.ID); err != nil {
		t.Fatal("Wait blocked on callback", err)
	}
	if !engine.Active(first.ID) {
		t.Fatal("cleanup protection ended before callback")
	}
	second, err := engine.Start(ctx, input, func(context.Context, model.Run, *Flow) (Outcome, error) { return Outcome{Status: "succeeded"}, nil }, nil)
	if err != nil {
		t.Fatal("terminal callback occupied main capacity", err)
	}
	if err := engine.Wait(ctx, second.ID); err != nil {
		t.Fatal(err)
	}
	engine.Close()
	select {
	case <-finished:
	default:
		t.Fatal("shutdown did not cancel/join callback")
	}
	if engine.Active(first.ID) {
		t.Fatal("finished callback retained active state")
	}
}

// TestShutdownSkipsCompletionCallback verifies: Shutdown and cancellation do not invoke completion callbacks, so publishers cannot emit terminal events during shutdown.
func TestShutdownSkipsCompletionCallback(t *testing.T) {
	t.Parallel()
	handle := databasetest.Open(t, database.SQLite)
	store := db.New(handle)
	parent, cancelParent := context.WithCancel(t.Context())
	defer cancelParent()
	engine, err := New(parent, store, 1, 2, func(err error) { t.Error(err) })
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	config, err := sqltype.ParseJSON([]byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{})
	callback := false
	run, err := engine.Start(t.Context(), model.Run{Config: config}, func(ctx context.Context, _ model.Run, _ *Flow) (Outcome, error) {
		close(entered)
		<-ctx.Done()
		return Outcome{}, ctx.Err()
	}, func(context.Context, model.Run) error {
		callback = true
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	<-entered
	cancelParent()
	ctx, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	if err := engine.Wait(ctx, run.ID); err != nil {
		t.Fatal(err)
	}
	if callback {
		t.Fatal("completion callback ran after shutdown")
	}
	saved, err := store.Run(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Status != "canceled" || saved.FinishedAt.IsZero() {
		t.Fatalf("terminal state = %+v", saved)
	}
}

// TestShutdownCancellationIsNotReportedAsCompletionError verifies: Failures from shutdown canceling in-flight completion callbacks belong to shutdown and are not execution errors reported through onError;
// the same observer must report real completion callback failures while the service context is alive.
func TestShutdownCancellationIsNotReportedAsCompletionError(t *testing.T) {
	t.Parallel()
	handle := databasetest.Open(t, database.SQLite)
	store := db.New(handle)
	config, err := sqltype.ParseJSON([]byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	reported := make(chan error, 4)
	live, err := New(t.Context(), store, 1, 1, func(err error) { reported <- err })
	if err != nil {
		t.Fatal(err)
	}
	sentinel := errors.ErrInternal.New("completion callback failed")
	if _, err := live.Start(t.Context(), model.Run{Config: config}, func(context.Context, model.Run, *Flow) (Outcome, error) {
		return Outcome{Status: "succeeded"}, nil
	}, func(context.Context, model.Run) error { return sentinel }); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-reported:
		if !errors.Is(err, sentinel) {
			t.Fatalf("reported completion failure = %v, want the callback error", err)
		}
	case <-ctx.Done():
		t.Fatal("a live completion callback failure was not reported")
	}
	live.Close()

	shutdown := make(chan error, 4)
	parent, cancelParent := context.WithCancel(t.Context())
	defer cancelParent()
	closing, err := New(parent, store, 1, 1, func(err error) { shutdown <- err })
	if err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{})
	if _, err := closing.Start(t.Context(), model.Run{Config: config}, func(context.Context, model.Run, *Flow) (Outcome, error) {
		return Outcome{Status: "succeeded"}, nil
	}, func(callbackCtx context.Context, _ model.Run) error {
		close(entered)
		<-callbackCtx.Done()
		return callbackCtx.Err()
	}); err != nil {
		t.Fatal(err)
	}
	<-entered
	cancelParent()
	closing.Close()
	select {
	case err := <-shutdown:
		t.Fatalf("shutdown cancellation was reported as an execution error: %v", err)
	default:
	}
}

// pauseReadback pauses the engine's Run readback at the GORM query boundary: the first runs query closes entered and delegates to pause,
// while later test queries reading persisted state proceed directly. pause releases only on a signal or its owning context ending,
// never using fixed durations to infer ordering.
func pauseReadback(t *testing.T, handle *database.Handle, pause func(*gorm.DB)) <-chan struct{} {
	t.Helper()
	const callback = "test:pause_run_readback"
	entered := make(chan struct{})
	var once sync.Once
	if err := handle.Read().Callback().Query().Before("gorm:query").Register(callback, func(tx *gorm.DB) {
		if tx.Statement.Table != "runs" {
			return
		}
		paused := false
		once.Do(func() {
			paused = true
			close(entered)
		})
		if paused {
			pause(tx)
		}
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := handle.Read().Callback().Query().Remove(callback); err != nil {
			t.Error(err)
		}
	})
	return entered
}

// TestLiveReadbackFailureIsReported verifies: Readback failure while the service is alive must reach onError; this positive control proves the shutdown scenario's observer can see real failures.
func TestLiveReadbackFailureIsReported(t *testing.T) {
	t.Parallel()
	handle := databasetest.Open(t, database.SQLite)
	store := db.New(handle)
	reported := make(chan error, 4)
	engine, err := New(t.Context(), store, 1, 1, func(err error) { reported <- err })
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	config, err := sqltype.ParseJSON([]byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	sentinel := errors.ErrInternal.New("run readback query failed")
	entered := pauseReadback(t, handle, func(tx *gorm.DB) { tx.AddError(sentinel) })
	callbackRan := false
	if _, err := engine.Start(t.Context(), model.Run{Config: config}, func(context.Context, model.Run, *Flow) (Outcome, error) {
		return Outcome{Status: "succeeded"}, nil
	}, func(context.Context, model.Run) error {
		callbackRan = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("回读没有开始")
	}
	select {
	case err := <-reported:
		if !errors.Is(err, sentinel) {
			t.Fatalf("上报的回读失败 = %v, want the readback error", err)
		}
	case <-ctx.Done():
		t.Fatal("服务存活时回读失败没有上报")
	}
	engine.Close()
	if callbackRan {
		t.Fatal("回读失败后仍调用了完成回调")
	}
}

// TestShutdownReadbackCancellationIsNotReported pauses readback after the terminal state is saved.
// Either context can release the fixture so a query that misses shutdown fails the assertions rather than deadlocking.
// Cancellation must not reach onError, invoke completion or rewrite the terminal state.
func TestShutdownReadbackCancellationIsNotReported(t *testing.T) {
	t.Parallel()
	handle := databasetest.Open(t, database.SQLite)
	store := db.New(handle)
	parent, cancelParent := context.WithCancel(t.Context())
	defer cancelParent()
	reported := make(chan error, 4)
	engine, err := New(parent, store, 1, 1, func(err error) { reported <- err })
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	config, err := sqltype.ParseJSON([]byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	entered := pauseReadback(t, handle, func(tx *gorm.DB) {
		select {
		case <-tx.Statement.Context.Done():
		case <-engine.ctx.Done():
		}
	})
	callbackRan := false
	run, err := engine.Start(t.Context(), model.Run{Config: config}, func(context.Context, model.Run, *Flow) (Outcome, error) {
		return Outcome{Status: "succeeded"}, nil
	}, func(context.Context, model.Run) error {
		callbackRan = true
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("回读没有开始")
	}
	if err := engine.Wait(ctx, run.ID); err != nil {
		t.Fatal("回读开始时终态尚未落库", err)
	}
	before, err := store.Run(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if before.Status != "succeeded" || before.FinishedAt.IsZero() {
		t.Fatalf("回读前终态未落库: %+v", before)
	}
	closed := make(chan struct{})
	go func() {
		engine.Close()
		close(closed)
	}()
	select {
	case <-closed:
	case <-ctx.Done():
		t.Fatal("关闭没有结束：在途回读没有被服务 context 取消")
	}
	select {
	case err := <-reported:
		t.Fatalf("停机时取消的回读被报成执行错误: %v", err)
	default:
	}
	if callbackRan {
		t.Fatal("停机时仍调用了完成回调")
	}
	after, err := store.Run(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Status != before.Status || after.Error != before.Error || !after.FinishedAt.Equal(before.FinishedAt) {
		t.Fatalf("停机改写了已落库的终态: before=%+v after=%+v", before, after)
	}
}

func TestPanicsFinishRunAndReleaseCapacity(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"work", "step", "parallel", "ordered"} {
		t.Run(kind, func(t *testing.T) {
			_, store := testFlow(t, 1)
			engine, err := New(t.Context(), store, 1, 1, func(err error) { t.Error(err) })
			if err != nil {
				t.Fatal(err)
			}
			defer engine.Close()
			config, err := sqltype.EncodeJSON(map[string]any{})
			if err != nil {
				t.Fatal(err)
			}
			completed := make(chan model.Run, 1)
			run, err := engine.Start(t.Context(), model.Run{Config: config}, func(ctx context.Context, _ model.Run, f *Flow) (Outcome, error) {
				switch kind {
				case "work":
					panic("private panic data")
				case "step":
					return Outcome{}, f.Do(ctx, StepSpec{Name: "panic"}, func(context.Context, *Step) error { panic("private panic data") })
				case "parallel":
					return Outcome{}, f.Parallel(ctx, 1, func(context.Context, *Flow, int) error { panic("private panic data") })[0]
				default:
					return Outcome{}, f.Ordered(ctx, 1, func(context.Context, *Flow, int) error { panic("private panic data") }, func(_ context.Context, _ *Flow, _ int, err error) error { return err })[0]
				}
			}, func(_ context.Context, run model.Run) error { completed <- run; return nil })
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			if err := engine.Wait(ctx, run.ID); err != nil {
				t.Fatal(err)
			}
			select {
			case saved := <-completed:
				if saved.Status != "failed" || saved.Error == "" || strings.Contains(saved.Error, "private panic data") {
					t.Fatalf("panic run=%+v", saved)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if kind == "step" {
				steps, err := store.Steps(ctx, run.ID, "", "", 10)
				if err != nil || len(steps) != 1 || steps[0].Status != "failed" {
					t.Fatalf("panic step=%+v %v", steps, err)
				}
			}
			next, err := engine.Start(ctx, model.Run{Config: config}, func(context.Context, model.Run, *Flow) (Outcome, error) { return Outcome{Status: "succeeded"}, nil }, nil)
			if err != nil {
				t.Fatal("capacity not released", err)
			}
			if err := engine.Wait(ctx, next.ID); err != nil {
				t.Fatal(err)
			}
		})
	}
}
