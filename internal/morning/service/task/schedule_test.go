package task

import (
	"context"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	execution "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// TestCalendarSchedule guards against 24-hour calendar-day arithmetic, shifted week starts, and interval drift.
func TestCalendarSchedule(t *testing.T) {
	databasetest.Serial("changes process time.Local")
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	old := time.Local
	time.Local = loc
	t.Cleanup(func() { time.Local = old })
	for _, tc := range []struct{ cron, now, start, end string }{
		{"0 0 * * *", "2026-03-09T09:00:00-04:00", "2026-03-08T00:00:00-05:00", "2026-03-09T00:00:00-04:00"},
		{"0 0 * * *", "2026-11-02T09:00:00-05:00", "2026-11-01T00:00:00-04:00", "2026-11-02T00:00:00-05:00"},
		{"0 0 * * 1", "2026-03-11T12:00:00-04:00", "2026-03-02T00:00:00-05:00", "2026-03-09T00:00:00-04:00"},
		{"0 0 1 * *", "2024-03-01T12:00:00-05:00", "2024-02-01T00:00:00-05:00", "2024-03-01T00:00:00-05:00"},
	} {
		now, _ := time.Parse(time.RFC3339, tc.now)
		start, end, err := cronWindow(tc.cron, now)
		if err != nil {
			t.Fatal(err)
		}
		if start.Local().Format(time.RFC3339) != tc.start || end.Local().Format(time.RFC3339) != tc.end || start.Location() != time.UTC || end.Location() != time.UTC {
			t.Fatal(tc, start, end)
		}
	}
	after := time.Date(2026, 3, 7, 10, 0, 0, 0, loc)
	next, err := nextCron("0 9 * * *", after)
	if err != nil || next.Local().Format(time.RFC3339) != "2026-03-08T09:00:00-04:00" {
		t.Fatal("cron timezone", next, err)
	}
	for _, bad := range []string{"CRON_TZ=UTC 0 9 * * *", "@daily", "@every 5m", "0 0 9 * * *", "0 0 31 2 *"} {
		if _, err := nextCron(bad, after); err == nil {
			t.Fatal("accepted unsupported cron", bad)
		}
	}
	row := model.Automation{Trigger: "interval", EverySeconds: 10, NextRunAt: after}
	if err := advanceSchedule(&row, after.Add(35*time.Second)); err != nil || !row.NextRunAt.Equal(after.Add(40*time.Second)) {
		t.Fatal("interval lost planned phase", row, err)
	}
}

type slowSessionSource struct {
	Channels
	slow    base.ChannelID
	entered chan base.ChannelID
	release chan struct{}
}

func (s slowSessionSource) ListSessions(ctx context.Context, channel base.ChannelID, _, _, _ string, _ int) (model.SessionPage, error) {
	s.entered <- channel
	if channel == s.slow {
		select {
		case <-s.release:
		case <-ctx.Done():
			return model.SessionPage{}, ctx.Err()
		}
	}
	return model.SessionPage{Items: []model.Session{{ChannelID: channel, ID: "room"}}}, nil
}
func TestScheduleSlowEnumerationDoesNotBlockOtherAutomation(t *testing.T) {
	databasetest.Serial("synctest lifecycle kept serial")
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		synctest.Test(t, func(t *testing.T) {
			t.Cleanup(func() {
				if err := handle.Close(); err != nil {
					t.Error(err)
				}
			})
			service, _ := originFixture(t, handle, store)
			slow, fast := retryChannel(t, store, "slow"), retryChannel(t, store, "fast")
			source := slowSessionSource{Channels: emptyChannels{}, slow: slow, entered: make(chan base.ChannelID, 2), release: make(chan struct{})}
			service.channels = source
			for i, channel := range []base.ChannelID{slow, fast} {
				row := originTask(t, store, channel)
				rules, err := sqltype.EncodeJSON([]model.SessionRules{{ChannelID: channel}})
				if err != nil {
					t.Fatal(err)
				}
				if err := store.UpdateAutomation(t.Context(), row.ID, map[string]any{"trigger": "once", "next_run_at": time.Now().Add(time.Duration(i-2) * time.Hour), "session_rules": rules}); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan struct{})
			go func() { defer close(done); service.scheduleLoop(ctx) }()
			t.Cleanup(func() { cancel(); close(source.release); <-done; service.Close() })
			synctest.Wait()
			<-time.After(time.Second)
			synctest.Wait()
			seen := map[base.ChannelID]bool{}
			for len(seen) < 2 {
				select {
				case channel := <-source.entered:
					seen[channel] = true
				default:
					t.Fatalf("a slow source blocked another due automation: reached=%v", seen)
				}
			}
		})
	})
}

func TestTriggeredPreparationIsBoundedAndStopsOnClose(t *testing.T) {
	databasetest.Serial("synctest lifecycle kept serial")
	dbtest.Run(t, func(t *testing.T, store *db.Store, handle *database.Handle) {
		synctest.Test(t, func(t *testing.T) {
			t.Cleanup(func() {
				if err := handle.Close(); err != nil {
					t.Error(err)
				}
			})
			service, _ := originFixture(t, handle, store)
			t.Cleanup(service.Close)
			channel := retryChannel(t, store, "blocked-preparation")
			source := slowSessionSource{Channels: emptyChannels{}, slow: channel, entered: make(chan base.ChannelID, maxConcurrentPreparations), release: make(chan struct{})}
			service.channels = source
			rules, err := sqltype.EncodeJSON([]model.SessionRules{{ChannelID: channel}})
			if err != nil {
				t.Fatal(err)
			}
			for range maxConcurrentPreparations {
				row := originTask(t, store, channel)
				if err := store.UpdateAutomation(t.Context(), row.ID, map[string]any{"session_rules": rules}); err != nil {
					t.Fatal(err)
				}
				if err := service.startTriggered(t.Context(), row.ID, false); err != nil {
					t.Fatal(err)
				}
				if err := service.startTriggered(t.Context(), row.ID, false); !errors.Is(err, errors.ErrConflict) {
					t.Fatalf("duplicate preparation error = %v", err)
				}
			}
			if err := service.startTriggered(t.Context(), base.NewTaskID(), false); !errors.Is(err, errors.ErrUnavailable) {
				t.Fatalf("preparation capacity error = %v", err)
			}
			synctest.Wait()
			for range maxConcurrentPreparations {
				select {
				case <-source.entered:
				default:
					t.Fatal("preparation did not reach the source")
				}
			}
			closed := make(chan struct{})
			go func() { service.Close(); close(closed) }()
			synctest.Wait()
			select {
			case <-closed:
			default:
				t.Fatal("Close did not cancel and join blocked preparation")
			}
		})
	})
}

// A cron invocation freezes declared material independently of trigger sender selection;
// startup skips downtime schedules visibly instead of replaying speech.
func TestCronInvocationSourcesAndMissedSchedule(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		service, _ := originFixture(t, h, store)
		ch, err := store.EnsureChannel(ctx, "test", "cron-input")
		if err != nil {
			t.Fatal(err)
		}
		channels := &watermarkChannels{}
		service.channels = channels
		allowedURI := uri.FormatIdentityURI(string(ch.ID), model.IdentityKindContact, "alice")
		refs := []model.SessionRef{{ChannelID: ch.ID, SessionID: "X"}, {ChannelID: ch.ID, SessionID: "Y"}}
		row, err := service.Create(ctx, auth.LocalAdmin, model.AutomationChanges{Action: testFunctionAction(), Name: new("Nightly"), Trigger: new("cron"), Cron: new("0 21 * * *"), SessionRules: new([]model.SessionRules{{ChannelID: ch.ID, SessionIDs: []string{"X", "Y"}}}), Senders: &model.SenderSelection{Allow: []string{allowedURI}}})
		if err != nil {
			t.Fatal(err)
		}
		due := sqltype.NormalizeTime(time.Now().Add(-time.Minute))
		channels.addMessage(model.Message{ID: "mx_1", ChannelID: ch.ID, SessionID: "X", SenderID: "alice", Content: "hello X", Time: due})
		channels.addMessage(model.Message{ID: "my_1", ChannelID: ch.ID, SessionID: "Y", SenderID: "alice", Content: "hello Y", Time: due})
		if err := store.UpdateAutomation(ctx, row.ID, map[string]any{"next_run_at": due}); err != nil {
			t.Fatal(err)
		}
		run, err := service.startAt(ctx, row.ID, true, due.Add(time.Second))
		if err != nil {
			t.Fatal(err)
		}
		if err := service.engine.Wait(ctx, run.ID); err != nil {
			t.Fatal(err)
		}
		saved, err := service.records.Run(ctx, run.ID)
		if err != nil {
			t.Fatal(err)
		}
		cfg, err := saved.Config.Decode[model.RunConfig]()
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Invocation == nil || !cfg.Invocation.ScheduledAt.Equal(due) || !slices.Equal(model.InvocationSourceRefs(cfg.Invocation.Sources), refs) || !slices.Equal(cfg.Sessions, refs) || cfg.Invocation.Sender != nil || cfg.Invocation.MessageRef != nil {
			t.Fatalf("cron input=%+v sessions=%+v", cfg.Invocation, cfg.Sessions)
		}
		for _, src := range cfg.Invocation.Sources {
			if src.Window == nil || src.Window.Start.IsZero() || src.Window.End.IsZero() {
				t.Fatalf("expected per-source window on cron source %+v", src)
			}
		}
		if err := store.UpdateAutomation(ctx, row.ID, map[string]any{"next_run_at": due}); err != nil {
			t.Fatal(err)
		}
		if err := service.initializeSchedules(ctx); err != nil {
			t.Fatal(err)
		}
		row, err = service.Get(ctx, auth.LocalAdmin, row.ID)
		if err != nil {
			t.Fatal(err)
		}
		if !row.NextRunAt.After(time.Now()) || !strings.Contains(row.ScheduleError, "missed") {
			t.Fatalf("missed schedule=%+v", row)
		}
		if runs, err := service.records.Runs(ctx, execution.RunFilter{AutomationID: string(row.ID)}, "", "", 100); err != nil || len(runs) != 1 {
			t.Fatalf("startup replayed due schedule: %d", len(runs))
		}
	})
}
