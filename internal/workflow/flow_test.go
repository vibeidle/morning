package workflow

import (
	"context"
	stderrors "errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/workflow/db"
	"github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

func testFlow(t *testing.T, parallel int) (*Flow, *db.Store) {
	t.Helper()
	return testFlowBackend(t, parallel, database.SQLite)
}

func testFlowBackend(t *testing.T, parallel int, backend database.Backend) (*Flow, *db.Store) {
	t.Helper()
	handle := databasetest.Open(t, backend)
	store := db.New(handle)
	config, err := sqltype.ParseJSON([]byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	run := model.Run{ID: base.NewRunID(), Config: config, Status: "running", StartedAt: time.Now(), DeadlineAt: time.Now().Add(time.Minute)}
	if err := store.CreateRun(t.Context(), run); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	flow := newFlow(ctx, store, run.ID, parallel, make(chan struct{}, parallel))
	t.Cleanup(func() {
		cancel()
		if err := flow.close(); err != nil {
			t.Error(err)
		}
	})
	return flow, store
}

func TestFlowDynamicWindowsAndJoin(t *testing.T) {
	t.Parallel()
	for _, parallel := range []int{1, 3} {
		t.Run(fmt.Sprint(parallel), func(t *testing.T) {
			f, store := testFlow(t, parallel)
			count, err := f.Call(t.Context(), StepSpec{Name: "plan"}, func(ctx context.Context, s *Step) (int, error) {
				output := db.NewContent(f.scope.runID, "json", `{"windows":5}`)
				return 5, s.Result(nil, &output)
			})
			if err != nil {
				t.Fatal(err)
			}
			var state int
			for i := range count {
				if err := f.Do(t.Context(), StepSpec{Name: fmt.Sprintf("window_%d", i)}, func(ctx context.Context, s *Step) error {
					if state != i {
						return fmt.Errorf("stale state: %d != %d", state, i)
					}
					state++
					output := db.NewContent(f.scope.runID, "json", fmt.Sprint(state))
					return s.Result(nil, &output)
				}); err != nil {
					t.Fatal(err)
				}
			}
			ready := make(chan struct{}, parallel)
			release := make(chan struct{})
			go func() {
				for range parallel {
					select {
					case <-ready:
					case <-f.scope.ctx.Done():
						return
					}
				}
				close(release)
			}()
			values := make([]int, count)
			errs := f.Parallel(t.Context(), count, func(ctx context.Context, branch *Flow, i int) error {
				return branch.Do(ctx, StepSpec{Name: fmt.Sprintf("map_%d", i)}, func(ctx context.Context, s *Step) error {
					if i < parallel {
						ready <- struct{}{}
						select {
						case <-release:
						case <-ctx.Done():
							return ctx.Err()
						}
					}
					if i == 1 {
						return stderrors.New("one independent window failed")
					}
					values[i] = state + i
					return nil
				})
			})
			if errs[1] == nil || values[0] != 5 || values[4] != 9 {
				t.Fatal(errs, values)
			}
			if err := f.Do(t.Context(), StepSpec{Name: "summary"}, func(ctx context.Context, s *Step) error {
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			rows, err := store.Steps(t.Context(), f.scope.runID, "", "", 200)
			if err != nil {
				t.Fatal(err)
			}
			if len(rows) != 12 {
				t.Fatal("missing steps", len(rows))
			}
			byName := map[string]model.StepRun{}
			for _, row := range rows {
				byName[row.Name] = row
				if row.StartedAt.IsZero() || row.FinishedAt.IsZero() {
					t.Fatal(row)
				}
			}
			if len(byName["summary"].Needs) != 5 {
				t.Fatal("join lost branches", byName["summary"])
			}
			for i := range count {
				prev := "plan"
				if i > 0 {
					prev = fmt.Sprintf("window_%d", i-1)
				}
				row := byName[fmt.Sprintf("window_%d", i)]
				if !slices.Contains(row.Needs, string(byName[prev].ID)) || row.OutputContentID == "" {
					t.Fatal("lost rolling dependency or output", row)
				}
			}
			if byName["map_1"].Status != "failed" || byName["summary"].Status != "succeeded" {
				t.Fatal(byName)
			}
		})
	}
}

func TestFlowDependencyFailureAndScope(t *testing.T) {
	t.Parallel()
	for _, backend := range []database.Backend{database.SQLite, database.PostgreSQL} {
		t.Run(string(backend), func(t *testing.T) {
			f, store := testFlowBackend(t, 1, backend)
			failed, err := f.Submit(t.Context(), StepSpec{Name: "failed"}, func(context.Context, *Step) error { return stderrors.New("failure") })
			if err != nil {
				t.Fatal(err)
			}
			strict, err := f.Submit(t.Context(), StepSpec{Name: "strict", Needs: []*Future{failed}}, func(context.Context, *Step) error { t.Error("failed dependency executed"); return nil })
			if err != nil {
				t.Fatal(err)
			}
			tolerant, err := f.Submit(t.Context(), StepSpec{Name: "tolerant", After: []*Future{failed}}, func(context.Context, *Step) error { return nil })
			if err != nil {
				t.Fatal(err)
			}
			if _, err := strict.Wait(t.Context()); err == nil {
				t.Fatal("strict dependency succeeded")
			}
			if _, err := tolerant.Wait(t.Context()); err != nil {
				t.Fatal(err)
			}
			other, _ := testFlowBackend(t, 1, backend)
			if _, err := other.Submit(t.Context(), StepSpec{Name: "foreign", Needs: []*Future{failed}}, func(context.Context, *Step) error { return nil }); err == nil {
				t.Fatal("foreign dependency accepted")
			}
			rows, err := store.Steps(t.Context(), f.scope.runID, "", "", 200)
			if err != nil {
				t.Fatal(err)
			}
			strictRows := 0
			for _, r := range rows {
				if r.Name == "strict" {
					strictRows++
				}
				if r.Name == "strict" && (r.Status != "skipped" || !r.StartedAt.IsZero()) {
					t.Fatal(r)
				}
			}
			if strictRows != 1 {
				t.Fatalf("strict rows = %d, want 1: %+v", strictRows, rows)
			}
		})
	}
}

func TestFlowCancellationDrainsAndRejects(t *testing.T) {
	t.Parallel()
	for _, backend := range []database.Backend{database.SQLite, database.PostgreSQL} {
		t.Run(string(backend), func(t *testing.T) {
			f, store := testFlowBackend(t, 1, backend)
			ctx, cancel := context.WithCancel(t.Context())
			started := make(chan struct{})
			stopped := make(chan struct{})
			first, err := f.Submit(ctx, StepSpec{Name: "running"}, func(ctx context.Context, s *Step) error {
				close(started)
				<-ctx.Done()
				close(stopped)
				return ctx.Err()
			})
			if err != nil {
				t.Fatal(err)
			}
			<-started
			second, err := f.Submit(ctx, StepSpec{Name: "waiting", After: []*Future{first}}, func(context.Context, *Step) error { t.Error("canceled step executed"); return nil })
			if err != nil {
				t.Fatal(err)
			}
			cancel()
			if _, err := second.Wait(t.Context()); err == nil {
				t.Fatal("canceled dependency succeeded")
			}
			if err := f.close(); err != nil {
				t.Fatal(err)
			}
			select {
			case <-stopped:
			default:
				t.Fatal("returned without draining")
			}
			if _, err := f.Submit(t.Context(), StepSpec{Name: "late"}, func(context.Context, *Step) error { return nil }); err == nil {
				t.Fatal("closed flow accepted work")
			}
			rows, err := store.Steps(t.Context(), f.scope.runID, "", "", 200)
			if err != nil {
				t.Fatal(err)
			}
			if len(rows) != 2 {
				t.Fatalf("canceled rows = %d, want running and waiting: %+v", len(rows), rows)
			}
			names := []string{rows[0].Name, rows[1].Name}
			slices.Sort(names)
			if !slices.Equal(names, []string{"running", "waiting"}) {
				t.Fatalf("canceled step identities = %v", names)
			}
			for _, row := range rows {
				if row.Status != "canceled" {
					t.Fatal(row)
				}
			}
		})
	}
}

// TestFlowStageDeadline verifies: If the stage budget expires before the Run, cancellation propagation races must not misclassify it as user cancellation.
func TestFlowStageDeadline(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f, store := testFlow(t, 1)
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		defer cancel()
		err := f.Do(ctx, StepSpec{Name: "deadline"}, func(ctx context.Context, s *Step) error {
			<-ctx.Done()
			return ctx.Err()
		})
		if !stderrors.Is(err, context.DeadlineExceeded) {
			t.Fatal("deadline changed to cancellation", err)
		}
		rows, err := store.Steps(t.Context(), f.scope.runID, "", "", 10)
		if err != nil || len(rows) != 1 || rows[0].Status != "failed" {
			t.Fatal(rows, err)
		}
	})
}

func TestFiftyWindowsTenSlotsOrderedMerge(t *testing.T) {
	t.Parallel()
	f, store := testFlow(t, 10)
	first := make(chan struct{})
	wave := make(chan struct{})
	started := make(chan int, 50)
	merged := 0
	go func() {
		seen, total := 0, 0
		for i := range started {
			total++
			if total == 10 {
				close(wave)
			}
			if i != 0 {
				seen++
			}
			if seen == 49 {
				close(first)
				return
			}
		}
	}()
	results := f.Ordered(t.Context(), 50, func(ctx context.Context, b *Flow, i int) error {
		return b.Do(ctx, StepSpec{Name: fmt.Sprintf("extract_%d", i)}, func(ctx context.Context, s *Step) error {
			started <- i
			if i < 10 {
				select {
				case <-wave:
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			if i == 0 {
				select {
				case <-first:
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			output := db.NewContent(f.scope.runID, "json", fmt.Sprint(i))
			return s.Result(nil, &output)
		})
	}, func(ctx context.Context, b *Flow, i int, prepareErr error) error {
		if prepareErr != nil {
			return prepareErr
		}
		return b.Do(ctx, StepSpec{Name: fmt.Sprintf("merge_%d", i)}, func(ctx context.Context, s *Step) error {
			if i != merged {
				return fmt.Errorf("out of order %d != %d", i, merged)
			}
			merged++
			return nil
		})
	})
	for _, err := range results {
		if err != nil {
			t.Fatal(err)
		}
	}
	if merged != 50 {
		t.Fatal("wrong merge count", merged)
	}
	rows, err := store.Steps(t.Context(), f.scope.runID, "", "", 200)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 100 {
		t.Fatal("missing steps", len(rows))
	}
	var previous base.StepRunID
	for _, row := range rows {
		if strings.HasPrefix(row.Name, "merge_") {
			if len(row.Needs) == 0 || previous != "" && !slices.Contains(row.Needs, string(previous)) {
				t.Fatal("missing needs", row)
			}
			previous = row.ID
		}
	}
}
