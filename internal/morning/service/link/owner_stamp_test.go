package link

import (
	"context"
	"testing"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/service/apikey"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

// An owner whose wall clock steps back, within a process or across a restart, still issues generations its neighbours accept.
func TestOwnerTimestampSurvivesClockRollback(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		store := db.New(h)
		keys := apikey.New(store)
		t.Cleanup(func() { _ = keys.Shutdown(context.Background()) })
		real := time.Date(2030, 1, 1, 12, 0, 0, 0, time.UTC)
		wall := real.Add(time.Hour)
		start := func() *Service {
			t.Helper()
			s, err := New(store, keys, Config{Now: func() time.Time { return wall }})
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Start(t.Context()); err != nil {
				t.Fatal(err)
			}
			return s
		}
		issued := func(s *Service) time.Time {
			s.mu.Lock()
			defer s.mu.Unlock()
			return s.ownerTimestamp
		}
		owner := base.NewMorningID()
		var elapsed time.Duration
		neighbour := &Service{generations: make(map[base.MorningID]*ownerGenerations), config: Config{Elapsed: func() time.Duration { return elapsed }}}

		first := start()
		ahead := issued(first)
		if !ahead.Equal(wall) || !neighbour.admitGeneration(owner, ahead) {
			t.Fatalf("first generation %v not admitted", ahead)
		}
		wall = real
		first.stampOwner(t.Context())
		inProcess := issued(first)
		elapsed = 30 * time.Second
		if !inProcess.After(ahead) || !neighbour.admitGeneration(owner, inProcess) {
			t.Fatalf("generation after an in-process rollback = %v, previous %v", inProcess, ahead)
		}
		if err := first.Close(); err != nil {
			t.Fatal(err)
		}

		restarted := start()
		t.Cleanup(func() { _ = restarted.Close() })
		afterRestart := issued(restarted)
		elapsed = 60 * time.Second
		if !afterRestart.After(inProcess) || !neighbour.admitGeneration(owner, afterRestart) {
			t.Fatalf("generation after restart with a rolled-back clock = %v, previous %v", afterRestart, inProcess)
		}
		wall = real.Add(2 * time.Hour)
		restarted.stampOwner(t.Context())
		if got := issued(restarted); !got.Equal(wall) {
			t.Fatalf("a correct clock is not used again: %v, want %v", got, wall)
		}
	})
}
