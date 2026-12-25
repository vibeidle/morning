package workflow

import (
	"context"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/workflow/db"
	"github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// TestProbeP7GroupKeysConcurrencyLimitsAndWakeSignal verifies Probe P7:
// opaque groupKeys + groupLimits bound per-group concurrency independently of total slots,
// foreground slots stay reserved for MaxConcurrent >= 2, MaxConcurrent == 1 yields to pending foreground,
// and Released() broadcasts a coalesced wake signal immediately on slot release.
func TestProbeP7GroupKeysConcurrencyLimitsAndWakeSignal(t *testing.T) {
	t.Parallel()
	handle := databasetest.Open(t, database.SQLite)
	store := db.New(handle)
	engine, err := New(t.Context(), store, 6, 4, func(err error) { t.Errorf("engine error: %v", err) })
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()

	cfg, err := sqltype.ParseJSON([]byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	input := model.Run{Config: cfg}

	release1 := make(chan struct{})
	release2 := make(chan struct{})
	started1 := make(chan struct{})
	started2 := make(chan struct{})

	optsBotA := StartOptions{
		Background:  true,
		GroupLimits: map[string]int{"bot:a": 2},
	}
	r1, err := engine.StartWithOptions(t.Context(), input, optsBotA, func(ctx context.Context, _ model.Run, _ *Flow) (Outcome, error) {
		close(started1)
		<-release1
		return Outcome{Status: "succeeded"}, nil
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	r2, err := engine.StartWithOptions(t.Context(), input, optsBotA, func(ctx context.Context, _ model.Run, _ *Flow) (Outcome, error) {
		close(started2)
		<-release2
		return Outcome{Status: "succeeded"}, nil
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	<-started1
	<-started2

	if _, err := engine.StartWithOptions(t.Context(), input, optsBotA, func(context.Context, model.Run, *Flow) (Outcome, error) {
		return Outcome{Status: "succeeded"}, nil
	}, nil); !errors.Is(err, errors.ErrUnavailable) {
		t.Fatalf("3rd run in bot:a err = %v, want ErrUnavailable", err)
	}

	releaseB := make(chan struct{})
	startedB := make(chan struct{})
	rB, err := engine.StartWithOptions(t.Context(), input, StartOptions{
		Background:  true,
		GroupLimits: map[string]int{"bot:b": 2},
	}, func(ctx context.Context, _ model.Run, _ *Flow) (Outcome, error) {
		close(startedB)
		<-releaseB
		return Outcome{Status: "succeeded"}, nil
	}, nil)
	if err != nil {
		t.Fatalf("bot:b should use remaining background slot: %v", err)
	}
	<-startedB

	if _, err := engine.StartWithOptions(t.Context(), input, StartOptions{
		Background:  true,
		GroupLimits: map[string]int{"bot:c": 2},
	}, func(context.Context, model.Run, *Flow) (Outcome, error) {
		return Outcome{Status: "succeeded"}, nil
	}, nil); !errors.Is(err, errors.ErrUnavailable) {
		t.Fatalf("4th background run exceeded half cap: err = %v", err)
	}

	fgRun, err := engine.Start(t.Context(), input, func(context.Context, model.Run, *Flow) (Outcome, error) {
		return Outcome{Status: "succeeded"}, nil
	}, nil)
	if err != nil {
		t.Fatalf("foreground run blocked by background: %v", err)
	}
	if err := engine.Wait(t.Context(), fgRun.ID); err != nil {
		t.Fatal(err)
	}

	woke := engine.Released()
	close(release1)
	select {
	case <-woke:
	case <-time.After(2 * time.Second):
		t.Fatal("Released() did not wake when r1 completed")
	}
	if err := engine.Wait(t.Context(), r1.ID); err != nil {
		t.Fatal(err)
	}
	r3, err := engine.StartWithOptions(t.Context(), input, optsBotA, func(context.Context, model.Run, *Flow) (Outcome, error) {
		return Outcome{Status: "succeeded"}, nil
	}, nil)
	if err != nil {
		t.Fatalf("bot:a after release err = %v", err)
	}
	close(release2)
	close(releaseB)
	for _, id := range []model.Run{r2, rB, r3} {
		if err := engine.Wait(t.Context(), id.ID); err != nil {
			t.Fatal(err)
		}
	}

	eng1, err := New(t.Context(), store, 1, 2, func(err error) { t.Errorf("eng1 error: %v", err) })
	if err != nil {
		t.Fatal(err)
	}
	defer eng1.Close()
	eng1.SetForegroundPending(true)
	if _, err := eng1.StartBackground(t.Context(), input, func(context.Context, model.Run, *Flow) (Outcome, error) {
		return Outcome{Status: "succeeded"}, nil
	}, nil); !errors.Is(err, errors.ErrUnavailable) {
		t.Fatalf("MaxConcurrent==1 background should yield while foreground pending: err = %v", err)
	}
	fg1, err := eng1.Start(t.Context(), input, func(context.Context, model.Run, *Flow) (Outcome, error) {
		return Outcome{Status: "succeeded"}, nil
	}, nil)
	if err != nil {
		t.Fatalf("MaxConcurrent==1 foreground admission err = %v", err)
	}
	eng1.SetForegroundPending(false)
	if err := eng1.Wait(t.Context(), fg1.ID); err != nil {
		t.Fatal(err)
	}
	idleWake := eng1.Released()
	eng1.SetForegroundPending(false)
	select {
	case <-idleWake:
		t.Fatal("SetForegroundPending(false) spuriously closed Released() when fgPending was already false")
	default:
	}
}
