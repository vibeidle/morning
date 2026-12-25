package db_test

import (
	"context"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"gorm.io/gorm"

	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

func TestEventAssignmentRecovery(t *testing.T) {
	t.Parallel()
	databasetest.RunConfig(t, func(t *testing.T, cfg database.Config) {
		h, err := database.Open(t.Context(), cfg, zerolog.Nop())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := h.Close(); err != nil {
				t.Error(err)
			}
		})
		s := db.New(h)
		if err := s.Migrate(t.Context()); err != nil {
			t.Fatal(err)
		}
		ctx := t.Context()
		channel := base.NewChannelID()
		automation := base.NewTaskID()
		seedAutomation(t, s, automation)
		if err := s.UpdateAutomation(ctx, automation, map[string]any{"enabled": true}); err != nil {
			t.Fatal(err)
		}
		if err := s.InitializeEventConsumer(ctx, "tasks"); err != nil {
			t.Fatal(err)
		}
		e := model.EventLog{ChannelID: channel, SessionID: "room", MessageID: "first"}
		if err := s.AppendEvent(ctx, &e); err != nil {
			t.Fatal(err)
		}
		if err := h.Close(); err != nil {
			t.Fatal(err)
		}
		h, err = database.Open(ctx, cfg, zerolog.Nop())
		if err != nil {
			t.Fatal(err)
		}
		restarted := db.New(h)
		if err := restarted.InitializeEventConsumer(ctx, "tasks"); err != nil {
			t.Fatal(err)
		}
		next, err := restarted.NextEvent(ctx, "tasks")
		if err != nil || next == nil || next.MessageID != "first" {
			t.Fatalf("accepted append lost: %+v %v", next, err)
		}
		input, err := sqltype.EncodeJSON(model.MessageInput{ID: "first", Content: "frozen input"})
		if err != nil {
			t.Fatal(err)
		}
		attempts, err := sqltype.EncodeJSON([]model.EventAttempt{})
		if err != nil {
			t.Fatal(err)
		}
		row := model.EventExecution{Sequence: e.Sequence, AutomationID: automation, ChannelID: channel, SessionID: "room", MessageID: e.MessageID, Status: "queued", Coalesce: "latest", Input: input, Attempts: attempts}
		if err := restarted.AssignEvent(ctx, "tasks", e.Sequence, []model.EventExecution{row}); err != nil {
			t.Fatal(err)
		}
		if err := restarted.AssignEvent(ctx, "tasks", e.Sequence, []model.EventExecution{row}); err != nil {
			t.Fatal(err)
		}
		pending, err := restarted.PendingEventExecutions(ctx)
		if err != nil || len(pending) != 1 {
			t.Fatalf("assignment is not once: %+v %v", pending, err)
		}
		if err := restarted.PruneEvents(ctx, time.Now().Add(8*24*time.Hour)); err != nil {
			t.Fatal(err)
		}
		pending, err = restarted.PendingEventExecutions(ctx)
		if err != nil || len(pending) != 1 {
			t.Fatal(pending, err)
		}
		frozen, err := pending[0].Input.Decode[model.MessageInput]()
		if err != nil || frozen.Content != "frozen input" {
			t.Fatalf("retention damaged input: %+v %v", frozen, err)
		}
		started, err := restarted.StartEventAttempt(ctx, e.Sequence, automation)
		if err != nil || !started {
			t.Fatal(started, err)
		}
		if _, err := db.New(h).RecoverEventExecutions(ctx); err != nil {
			t.Fatal(err)
		}
		pending, err = restarted.PendingEventExecutions(ctx)
		if err != nil || len(pending) != 0 {
			t.Fatalf("unknown started work would rerun: %+v %v", pending, err)
		}
		outcomes, err := restarted.EventExecutionResults(ctx, channel, e.Sequence)
		if err != nil || len(outcomes) != 1 || outcomes[0].Status != "interrupted" {
			t.Fatal(outcomes, err)
		}
	})
}

func TestEventRetentionGap(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, _ *database.Handle) {
		ctx := t.Context()
		if err := s.InitializeEventConsumer(ctx, "tasks"); err != nil {
			t.Fatal(err)
		}
		channel := base.NewChannelID()
		var sequences []int64
		for _, id := range []string{"first", "second"} {
			expired := model.EventLog{ChannelID: channel, SessionID: "room", MessageID: id}
			if err := s.AppendEvent(ctx, &expired); err != nil {
				t.Fatal(err)
			}
			if err := s.PruneEvents(ctx, time.Now().Add(8*24*time.Hour)); err != nil {
				t.Fatal(err)
			}
			if next, err := s.NextEvent(ctx, "tasks"); err != nil || next != nil {
				t.Fatal(next, err)
			}
			sequences = append(sequences, expired.Sequence)
		}
		page := model.Page{Limit: 1}
		var after int64
		for _, through := range sequences {
			gaps, err := s.ListEventGaps(ctx, page)
			if err != nil || len(gaps) != 1 || gaps[0].After != after || gaps[0].Through != through {
				t.Fatalf("gap after %d = %+v, %v", after, gaps, err)
			}
			after = gaps[0].Through
			page.After = strconv.FormatInt(after, 10)
		}
		if gaps, err := s.ListEventGaps(ctx, page); err != nil || len(gaps) != 0 {
			t.Fatalf("extra gaps after %d: %+v, %v", after, gaps, err)
		}
	})
}

// TestEventCommitOrderDoesNotSkipHeldAppend uses independent stores so a shared Go mutex cannot provide the ordering.
func TestEventCommitOrderDoesNotSkipHeldAppend(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, h *database.Handle) {
		ctx := t.Context()
		if err := s.InitializeEventConsumer(ctx, "tasks"); err != nil {
			t.Fatal(err)
		}
		held, release := make(chan struct{}), make(chan struct{})
		var once sync.Once
		hook := "hold_admission_before_commit"
		if err := h.Write().Callback().Create().After("gorm:create").Register(hook, func(tx *gorm.DB) {
			if tx.Statement.Table == "event_log" {
				once.Do(func() {
					close(held)
					select {
					case <-release:
					case <-ctx.Done():
					}
				})
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := h.Write().Callback().Create().Remove(hook); err != nil {
				t.Error(err)
			}
		})
		lower := model.EventLog{ChannelID: base.NewChannelID(), SessionID: "x", MessageID: "lower"}
		upper := model.EventLog{ChannelID: lower.ChannelID, SessionID: "y", MessageID: "upper"}
		done := make(chan error, 2)
		go func() { done <- s.AppendEvent(ctx, &lower) }()
		<-held
		other := db.New(h)
		entered := make(chan struct{})
		go func() { close(entered); done <- other.AppendEvent(ctx, &upper) }()
		<-entered
		close(release)
		for range 2 {
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		}
		if lower.Sequence >= upper.Sequence {
			t.Fatal("held append did not retain first position", lower.Sequence, upper.Sequence)
		}
		for _, want := range []string{"lower", "upper"} {
			next, err := other.NextEvent(ctx, "tasks")
			if err != nil || next == nil || next.MessageID != want {
				t.Fatalf("commit ordering skipped %s: %+v %v", want, next, err)
			}
			if err := other.AssignEvent(ctx, "tasks", next.Sequence, nil); err != nil {
				t.Fatal(err)
			}
		}
	})
}

func TestEventFIFOAndLatestAdmission(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, _ *database.Handle) {
		ctx := t.Context()
		channel := base.NewChannelID()
		automation := base.NewTaskID()
		seedAutomation(t, s, automation)
		if err := s.UpdateAutomation(ctx, automation, map[string]any{"enabled": true}); err != nil {
			t.Fatal(err)
		}
		if err := s.InitializeEventConsumer(ctx, "tasks"); err != nil {
			t.Fatal(err)
		}
		input, err := sqltype.EncodeJSON(model.MessageInput{Content: "frozen"})
		if err != nil {
			t.Fatal(err)
		}
		attempts, err := sqltype.EncodeJSON([]model.EventAttempt{})
		if err != nil {
			t.Fatal(err)
		}
		var dispatched model.EventExecution
		appendWork := func(mode, session string) int64 {
			t.Helper()
			ev := model.EventLog{ChannelID: channel, SessionID: session, MessageID: "input"}
			if err := s.AppendEvent(ctx, &ev); err != nil {
				t.Fatal(err)
			}
			work := model.EventExecution{Sequence: ev.Sequence, AutomationID: automation, ChannelID: channel, SessionID: session, MessageID: ev.MessageID, Coalesce: mode, Status: "queued", Input: input, Attempts: attempts}
			assignments := []model.EventExecution{work}
			if err := s.AssignEvent(ctx, "tasks", ev.Sequence, assignments); err != nil {
				t.Fatal(err)
			}
			dispatched = assignments[0]
			return ev.Sequence
		}
		first := appendWork("none", "fifo")
		second := appendWork("none", "fifo")
		old := appendWork("latest", "latest")
		latest := appendWork("latest", "latest")
		rows, err := s.PendingEventExecutions(ctx)
		if err != nil || len(rows) != 3 || rows[0].Sequence != first || rows[1].Sequence != second || rows[2].Sequence != latest {
			t.Fatal(rows, err)
		}
		if started, err := s.StartEventAttempt(ctx, old, automation); err != nil || started {
			t.Fatalf("coalesced work started: %v %v", started, err)
		}
		if started, err := s.StartEventAttempt(ctx, second, automation); err != nil || started {
			t.Fatalf("FIFO skipped earlier pending: %v %v", started, err)
		}
		if started, err := s.StartEventAttempt(ctx, first, automation); err != nil || !started {
			t.Fatal(started, err)
		}
		if started, err := s.StartEventAttempt(ctx, second, automation); err != nil || started {
			t.Fatalf("FIFO overlapped active work: %v %v", started, err)
		}
		if err := s.FinishEventAttempt(ctx, first, automation, "succeeded", "", model.EventAttempt{}); err != nil {
			t.Fatal(err)
		}
		if started, err := s.StartEventAttempt(ctx, second, automation); err != nil || !started {
			t.Fatal(started, err)
		}
		if err := s.FinishEventAttempt(ctx, second, automation, "succeeded", "", model.EventAttempt{}); err != nil {
			t.Fatal(err)
		}
		for range db.EventQueueLimit {
			appendWork("none", "fifo")
		}
		rejected := appendWork("none", "fifo")
		if dispatched.Status != "rejected" || dispatched.Reason != "queue_full" {
			t.Fatalf("dispatch was told to enqueue rejected work: status=%s reason=%s", dispatched.Status, dispatched.Reason)
		}
		results, err := s.EventExecutionResults(ctx, channel, rejected)
		if err != nil || len(results) != 1 || results[0].Status != "rejected" || results[0].Reason != "queue_full" {
			t.Fatal(results, err)
		}
	})
}

func TestEventAssignmentRollback(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, h *database.Handle) {
		ctx := t.Context()
		channel := base.NewChannelID()
		id := base.NewTaskID()
		seedAutomation(t, s, id)
		if err := s.InitializeEventConsumer(ctx, "tasks"); err != nil {
			t.Fatal(err)
		}
		ev := model.EventLog{ChannelID: channel, SessionID: "room", MessageID: "rollback"}
		if err := s.AppendEvent(ctx, &ev); err != nil {
			t.Fatal(err)
		}
		work := model.EventExecution{Sequence: ev.Sequence, AutomationID: id, ChannelID: channel, SessionID: "room", MessageID: ev.MessageID, Status: "not_matched", Coalesce: "latest"}
		hook := "fail_watermark_write"
		if err := h.Write().Callback().Update().After("gorm:update").Register(hook, func(tx *gorm.DB) {
			if tx.Statement.Table == "event_state" {
				if m, ok := tx.Statement.Dest.(map[string]any); ok {
					if _, has := m["consumer_seq"]; has {
						tx.AddError(errors.ErrUnavailable)
					}
				} else if tx.Statement.SQL.String() != "" && stringContains(tx.Statement.SQL.String(), "consumer_seq") {
					tx.AddError(errors.ErrUnavailable)
				}
			}
		}); err != nil {
			t.Fatal(err)
		}
		if err := s.AssignEvent(ctx, "tasks", ev.Sequence, []model.EventExecution{work}); err == nil {
			t.Fatal("injected watermark failure succeeded")
		}
		if err := h.Write().Callback().Update().Remove(hook); err != nil {
			t.Fatal(err)
		}
		fresh := db.New(h)
		results, err := fresh.EventExecutionResults(ctx, channel, ev.Sequence)
		if err != nil || len(results) != 0 {
			t.Fatalf("partial assignment leaked: %+v %v", results, err)
		}
		next, err := fresh.NextEvent(ctx, "tasks")
		if err != nil || next == nil || next.Sequence != ev.Sequence {
			t.Fatalf("watermark advanced across rollback: %+v %v", next, err)
		}
		if err := fresh.AssignEvent(ctx, "tasks", ev.Sequence, []model.EventExecution{work}); err != nil {
			t.Fatal(err)
		}
		results, err = fresh.EventExecutionResults(ctx, channel, ev.Sequence)
		if err != nil || len(results) != 1 {
			t.Fatal(results, err)
		}
	})
}

// TestEventScanWaitsForUncommittedLowerSequence models the PostgreSQL sequence race
// explicitly: a larger log row is visible while the earlier append still owns the commit fence.
// Read-only NextEventsBatch filters sequence <= tail_seq so it never skips uncommitted lower sequences.
func TestEventScanWaitsForUncommittedLowerSequence(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, h *database.Handle) {
		ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
		defer cancel()
		if err := s.InitializeEventConsumer(ctx, "tasks"); err != nil {
			t.Fatal(err)
		}
		tx := h.Write().WithContext(ctx).Begin()
		if tx.Error != nil {
			t.Fatal(tx.Error)
		}
		defer tx.Rollback()
		if err := tx.Model(&model.EventState{}).Where("id = ?", 1).Update("tail_seq", int64(10)).Error; err != nil {
			t.Fatal(err)
		}
		channel := base.NewChannelID()
		lower := model.EventLog{Sequence: 10, EventID: "evt_lower_10", ChannelID: channel, SessionID: "x", MessageID: "lower", AdmittedAt: time.Now()}
		if err := tx.Create(&lower).Error; err != nil {
			t.Fatal(err)
		}
		postgres := h.Write().Dialector.Name() == "postgres"
		if postgres {
			upper := model.EventLog{Sequence: 11, EventID: "evt_upper_11", ChannelID: channel, SessionID: "y", MessageID: "upper", AdmittedAt: time.Now()}
			if err := h.Write().WithContext(ctx).Create(&upper).Error; err != nil {
				t.Fatal(err)
			}
			got, _, err := db.New(h).NextEventsBatch(ctx, 10)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != 0 {
				t.Fatalf("scanner passed uncommitted lower sequence: %+v", got)
			}
		}
		if err := tx.Commit().Error; err != nil {
			t.Fatal(err)
		}
		got, err := db.New(h).NextEvent(ctx, "tasks")
		if err != nil || got == nil || got.Sequence != 10 {
			t.Fatalf("lower append skipped after commit: %+v %v", got, err)
		}
		if err := s.AssignEvent(ctx, "tasks", 10, nil); err != nil {
			t.Fatal(err)
		}
		if postgres {
			if err := h.Write().WithContext(ctx).Model(&model.EventState{}).Where("id = ?", 1).Update("tail_seq", int64(11)).Error; err != nil {
				t.Fatal(err)
			}
		} else {
			upper := model.EventLog{ChannelID: channel, SessionID: "y", MessageID: "upper"}
			if err := s.AppendEvent(ctx, &upper); err != nil {
				t.Fatal(err)
			}
		}
		next, err := s.NextEvent(ctx, "tasks")
		if err != nil || next == nil || next.Sequence != 11 {
			t.Fatal(next, err)
		}
		_ = runtime.Gosched
	})
}

// TestEventRetentionCapAdvancesFloor starts the allocator at the cap so one more append + PruneEvents evicts sequence one.
func TestEventRetentionCapAdvancesFloor(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, h *database.Handle) {
		ctx := t.Context()
		if err := s.InitializeEventConsumer(ctx, "tasks"); err != nil {
			t.Fatal(err)
		}
		first := model.EventLog{ChannelID: base.NewChannelID(), SessionID: "room", MessageID: "oldest"}
		if err := s.AppendEvent(ctx, &first); err != nil {
			t.Fatal(err)
		}
		if err := h.Write().WithContext(ctx).Model(&model.EventState{}).Where("id = ?", 1).Update("tail_seq", db.EventRetentionCount).Error; err != nil {
			t.Fatal(err)
		}
		latest := model.EventLog{ChannelID: first.ChannelID, SessionID: "room", MessageID: "latest"}
		if err := s.AppendEvent(ctx, &latest); err != nil {
			t.Fatal(err)
		}
		if err := s.PruneEvents(ctx, time.Now()); err != nil {
			t.Fatal(err)
		}
		rows, err := s.ListEventAdmissions(ctx, first.ChannelID, model.Page{Limit: 10})
		if err != nil || len(rows) != 1 || rows[0].MessageID != "latest" {
			t.Fatal(rows, err)
		}
		next, err := s.NextEvent(ctx, "tasks")
		if err != nil || next == nil || next.Sequence != db.EventRetentionCount+1 {
			t.Fatal(next, err)
		}
		gaps, err := s.ListEventGaps(ctx, model.Page{Limit: 10})
		if err != nil || len(gaps) != 1 || gaps[0].Through != 1 {
			t.Fatal(gaps, err)
		}
	})
}

func TestEventPruneQueryPlanUsesCoveringIndex(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, _ *db.Store, h *database.Handle) {
		if h.Write().Dialector.Name() == "postgres" {
			var lines []string
			rows, err := h.Write().WithContext(t.Context()).Raw(
				"EXPLAIN (FORMAT TEXT) SELECT COALESCE(MAX(+sequence), 0) FROM event_log WHERE admitted_at < ?",
				time.Now().Add(-7*24*time.Hour),
			).Rows()
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			for rows.Next() {
				var line string
				if err := rows.Scan(&line); err != nil {
					t.Fatal(err)
				}
				lines = append(lines, line)
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			t.Logf("PG18 EXPLAIN prune query: %v", lines)
			return
		}
		if h.Write().Dialector.Name() != "sqlite" {
			return
		}
		var details []string
		rows, err := h.Write().WithContext(t.Context()).Raw(
			"EXPLAIN QUERY PLAN SELECT COALESCE(MAX(+sequence), 0) FROM event_log WHERE admitted_at < ?",
			time.Now().Add(-7*24*time.Hour),
		).Rows()
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var id, parent, notused int
			var detail string
			if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
				t.Fatal(err)
			}
			details = append(details, detail)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		foundCovering := false
		for _, d := range details {
			if containsAll(d, "COVERING INDEX", "idx_event_admitted") {
				foundCovering = true
			}
		}
		if !foundCovering {
			t.Fatalf("prune query plan did not use covering index idx_event_admitted: %v", details)
		}
	})
}

func containsAll(s string, subs ...string) bool {
	for _, sub := range subs {
		if !stringContains(s, sub) {
			return false
		}
	}
	return true
}

func stringContains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

func TestEventPrune100kSyntheticRowsFast(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, h *database.Handle) {
		ctx := t.Context()
		ch := base.NewChannelID()
		now := sqltype.NormalizeTime(time.Now())
		const total = 100000
		if err := h.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			insertSQL := `
				WITH RECURSIVE cnt(x) AS (
					SELECT 1
					UNION ALL
					SELECT x + 1 FROM cnt WHERE x < ?
				)
				INSERT INTO event_log (sequence, event_id, channel_id, type, session_id, message_id, sender_id, is_self, is_mention_self, time, admitted_at)
				SELECT x, 'evt_synth_' || CAST(x AS TEXT), ?, ?, 'room', 'm' || CAST(x AS TEXT), 'u1', ?, ?, ?, ?
				FROM cnt
			`
			if err := tx.Exec(insertSQL, total, string(ch), model.MessageCreated, false, false, now, now).Error; err != nil {
				return err
			}
			return tx.Save(&model.EventState{ID: 1, TailSeq: total, FloorSeq: 0, ConsumerSeq: 0}).Error
		}); err != nil {
			t.Fatal(err)
		}
		if h.Write().Dialector.Name() == "postgres" {
			if err := h.Write().WithContext(ctx).Exec("ANALYZE event_log").Error; err != nil {
				t.Fatal(err)
			}
			var plan []string
			rows, err := h.Write().WithContext(ctx).Raw(
				"EXPLAIN (FORMAT TEXT) SELECT COALESCE(MAX(+sequence), 0) FROM event_log WHERE admitted_at < ?",
				now.Add(-7*24*time.Hour),
			).Rows()
			if err != nil {
				t.Fatal(err)
			}
			for rows.Next() {
				var line string
				if err := rows.Scan(&line); err != nil {
					rows.Close()
					t.Fatal(err)
				}
				plan = append(plan, line)
			}
			rows.Close()
			t.Logf("PG18 100k EXPLAIN prune query: %v", plan)
		}
		start := time.Now()
		if err := s.PruneEvents(ctx, now); err != nil {
			t.Fatal(err)
		}
		elapsed := time.Since(start)
		t.Logf("PruneEvents on %d rows (%s) took %v", total, h.Write().Dialector.Name(), elapsed)
		if h.Write().Dialector.Name() == "sqlite" && elapsed > 5*time.Millisecond {
			t.Fatalf("PruneEvents on %d SQLite rows took %v, want < 5ms", total, elapsed)
		}

		batch := make([]*model.EventLog, 200)
		for i := range batch {
			batch[i] = &model.EventLog{
				ChannelID: ch,
				Type:      model.MessageCreated,
				SessionID: "room",
				MessageID: "batch-" + strconv.Itoa(i),
				SenderID:  "u1",
				Time:      now,
			}
		}
		batchStart := time.Now()
		if err := s.AppendEventBatch(ctx, batch); err != nil {
			t.Fatal(err)
		}
		batchElapsed := time.Since(batchStart)
		t.Logf("AppendEventBatch(200) on %d rows (%s) took %v", total, h.Write().Dialector.Name(), batchElapsed)
		if batch[0].Sequence != total+1 || batch[199].Sequence != total+200 {
			t.Fatalf("unexpected batch sequences: first=%d last=%d", batch[0].Sequence, batch[199].Sequence)
		}
		if batch[0].EventID == "" || batch[0].EventID == batch[1].EventID {
			t.Fatalf("batch EventIDs not unique: %q vs %q", batch[0].EventID, batch[1].EventID)
		}
	})
}

func TestEventConcurrentGlobalLockOrderNoDeadlock(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, h *database.Handle) {
		ctx := t.Context()
		if err := s.InitializeEventConsumer(ctx, "tasks"); err != nil {
			t.Fatal(err)
		}
		ch := base.NewChannelID()
		botRow := &model.Bot{
			ID:        base.NewBotID(),
			Slug:      "lock-bot",
			Name:      "Lock Bot",
			Enabled:   true,
			StopEpoch: 1,
			CreatedAt: sqltype.NormalizeTime(time.Now()),
			UpdatedAt: sqltype.NormalizeTime(time.Now()),
		}
		if err := s.CreateBot(ctx, botRow); err != nil {
			t.Fatal(err)
		}
		autoID := base.NewTaskID()
		seedAutomation(t, s, autoID)
		if err := s.UpdateAutomation(ctx, autoID, map[string]any{"enabled": true, "bot_id": botRow.ID}); err != nil {
			t.Fatal(err)
		}
		input, _ := sqltype.EncodeJSON(model.MessageInput{ID: "m", Content: "ok"})
		attempts, _ := sqltype.EncodeJSON([]model.EventAttempt{})

		var wg sync.WaitGroup
		errCh := make(chan error, 16)
		readyExecs := make(chan model.EventExecution, 256)
		var startedCount atomic.Int64
		firstStarted := make(chan struct{})
		var markFirst sync.Once

		wg.Go(func() {
			for round := range 20 {
				batch := make([]*model.EventLog, 10)
				for i := range batch {
					batch[i] = &model.EventLog{
						ChannelID: ch,
						Type:      model.MessageCreated,
						SessionID: "room",
						MessageID: "c-" + strconv.Itoa(round*10+i),
						SenderID:  "u1",
						Time:      time.Now(),
					}
				}
				if err := s.AppendEventBatch(ctx, batch); err != nil {
					errCh <- err
					return
				}
			}
		})

		wg.Go(func() {
			defer close(readyExecs)
			for range 60 {
				events, startSeq, err := s.NextEventsBatch(ctx, 25)
				if err != nil {
					errCh <- err
					return
				}
				if len(events) == 0 {
					time.Sleep(2 * time.Millisecond)
					continue
				}
				rows := make([]model.EventExecution, len(events))
				for i, ev := range events {
					rows[i] = model.EventExecution{
						Sequence:     ev.Sequence,
						AutomationID: autoID,
						EventID:      ev.EventID,
						BotID:        string(botRow.ID),
						BotStopEpoch: 1,
						ChannelID:    ch,
						SessionID:    "room",
						Type:         ev.Type,
						MessageID:    ev.MessageID,
						Coalesce:     "latest",
						Status:       "queued",
						Input:        input,
						Attempts:     attempts,
					}
				}
				committed, _, _, err := s.AssignEventsBatch(ctx, startSeq, events[len(events)-1].Sequence, rows)
				if err != nil {
					if errors.Is(err, errors.ErrConflict) {
						continue
					}
					errCh <- err
					return
				}
				for _, w := range committed {
					if w.Status == "queued" {
						readyExecs <- w
					}
				}
			}
		})

		wg.Go(func() {
			for w := range readyExecs {
				cfgJSON, encErr := sqltype.EncodeJSON(model.RunConfig{
					Name:          "Lock Bot Run",
					Subject:       "local",
					BotID:         botRow.ID,
					BotStopEpoch:  1,
					EventSequence: w.Sequence,
					EventID:       w.EventID,
					MaxParallel:   1,
				})
				if encErr != nil {
					errCh <- encErr
					return
				}
				runID := base.NewRunID()
				_, admitErr := s.AdmitImmediate(ctx, model.RunAssignment{
					ID:           runID,
					AutomationID: autoID,
					BotID:        string(botRow.ID),
					BotStopEpoch: 1,
					Subject:      "local",
					Lane:         "automation:" + string(autoID),
					OriginKind:   model.RunOriginMessage,
					Config:       cfgJSON,
				}, nil)
				if admitErr != nil {
					if errors.Is(admitErr, db.ErrAttemptUnavailable) || errors.Is(admitErr, errors.ErrConflict) || errors.Is(admitErr, errors.ErrUnavailable) {
						continue
					}
					errCh <- admitErr
					return
				}
				startedCount.Add(1)
				markFirst.Do(func() { close(firstStarted) })
				if err := s.FinishEventAttempt(ctx, w.Sequence, w.AutomationID, "succeeded", "", model.EventAttempt{RunID: runID, Outcome: "succeeded"}); err != nil {
					errCh <- err
					return
				}
			}
		})

		wg.Go(func() {
			for range 15 {
				if err := s.PruneEvents(ctx, time.Now()); err != nil {
					errCh <- err
					return
				}
				if _, err := s.PruneEventExecutions(ctx, time.Now()); err != nil {
					errCh <- err
					return
				}
			}
		})

		wg.Go(func() {
			select {
			case <-firstStarted:
			case <-time.After(3 * time.Second):
			}
			if _, err := s.DisableBot(ctx, botRow.ID, time.Now()); err != nil {
				errCh <- err
			}
		})

		wg.Wait()
		close(errCh)
		for err := range errCh {
			t.Fatalf("concurrent global lock-order workload failed (possible deadlock): %v", err)
		}
		if startedCount.Load() == 0 {
			t.Fatalf("expected at least 1 real AdmitImmediate Run execution, got 0")
		}
		_ = h
	})
}

func TestNextEventsBatchConcurrentPruneNeverDropsGap(t *testing.T) {
	t.Parallel()
	databasetest.RunConfig(t, func(t *testing.T, cfg database.Config) {
		if cfg.Backend == database.SQLite && cfg.SQLite.Reader.MaxOpen == 0 {
			cfg.SQLite.Reader.MaxOpen = 4
		}
		h, err := database.Open(t.Context(), cfg, zerolog.Nop())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := h.Close(); err != nil {
				t.Error(err)
			}
		})
		s := db.New(h)
		ctx := t.Context()
		if err := s.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		if err := s.InitializeEventConsumer(ctx, "tasks"); err != nil {
			t.Fatal(err)
		}
		ch := base.NewChannelID()
		oldTime := time.Now().Add(-10 * 24 * time.Hour)
		now := time.Now()
		batch := []*model.EventLog{
			{ChannelID: ch, Type: model.MessageCreated, SessionID: "r", MessageID: "m1", SenderID: "u1", Time: oldTime},
			{ChannelID: ch, Type: model.MessageCreated, SessionID: "r", MessageID: "m2", SenderID: "u1", Time: now},
			{ChannelID: ch, Type: model.MessageCreated, SessionID: "r", MessageID: "m3", SenderID: "u1", Time: now},
		}
		if err := s.AppendEventBatch(ctx, batch); err != nil {
			t.Fatal(err)
		}
		if err := h.Write().WithContext(ctx).Model(&model.EventLog{}).Where("sequence = ?", 1).Update("admitted_at", sqltype.NormalizeTime(oldTime)).Error; err != nil {
			t.Fatal(err)
		}

		var pruned atomic.Bool
		hook := "test:prune_between_state_and_log"
		if err := h.Read().Callback().Query().After("gorm:query").Register(hook, func(tx *gorm.DB) {
			if tx.Statement != nil && tx.Statement.Table == "event_state" && pruned.CompareAndSwap(false, true) {
				if err := s.PruneEvents(ctx, time.Now()); err != nil {
					t.Errorf("concurrent PruneEvents failed: %v", err)
				}
			}
		}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = h.Read().Callback().Query().Remove(hook) })

		rows, startSeq, err := s.NextEventsBatch(ctx, 10)
		if err != nil {
			t.Fatal(err)
		}
		if startSeq == 0 {
			if len(rows) != 3 || rows[0].Sequence != 1 {
				t.Fatalf("consistent snapshot missed pruned seq 1 without recording gap: startSeq=%d rows=%v", startSeq, rows)
			}
		} else {
			gaps, err := s.ListEventGaps(ctx, model.Page{Limit: 10})
			if err != nil {
				t.Fatal(err)
			}
			if len(gaps) == 0 || gaps[0].After != 0 || gaps[0].Through != 1 {
				t.Fatalf("expected explicit gap (0, 1], got %+v", gaps)
			}
		}
	})
}

func TestAssignEventsBatchChunkedAndRollback(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, h *database.Handle) {
		ctx := t.Context()
		if err := s.InitializeEventConsumer(ctx, "tasks"); err != nil {
			t.Fatal(err)
		}
		ch := base.NewChannelID()
		const ruleCount = 30
		const eventCount = 200
		autoIDs := make([]base.TaskID, ruleCount)
		for i := range ruleCount {
			id := base.NewTaskID()
			seedAutomation(t, s, id)
			if err := s.UpdateAutomation(ctx, id, map[string]any{"enabled": true}); err != nil {
				t.Fatal(err)
			}
			autoIDs[i] = id
		}
		evs := make([]*model.EventLog, eventCount)
		baseTime := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
		payloadN, _ := sqltype.ParseJSON([]byte(`{"n":1}`))
		emptyObj, _ := sqltype.ParseJSON([]byte(`{}`))
		for i := range eventCount {
			evs[i] = &model.EventLog{
				ChannelID: ch,
				Type:      "rpa.burst",
				SessionID: "room",
				Data:      payloadN,
				Time:      baseTime.Add(time.Duration(i) * time.Millisecond),
			}
		}
		if err := s.AppendEventBatch(ctx, evs); err != nil {
			t.Fatal(err)
		}
		fetched, startSeq, err := s.NextEventsBatch(ctx, eventCount)
		if err != nil || len(fetched) != eventCount {
			t.Fatalf("NextEventsBatch = %d, %v", len(fetched), err)
		}
		attempts, _ := sqltype.EncodeJSON([]model.EventAttempt{})
		rows := make([]model.EventExecution, 0, ruleCount*eventCount)
		for _, ev := range fetched {
			for _, autoID := range autoIDs {
				rows = append(rows, model.EventExecution{
					Sequence:     ev.Sequence,
					AutomationID: autoID,
					EventID:      ev.EventID,
					ChannelID:    ch,
					SessionID:    "room",
					Type:         ev.Type,
					Coalesce:     "latest",
					Status:       "queued",
					Input:        emptyObj,
					Attempts:     attempts,
				})
			}
		}
		committed, _, _, err := s.AssignEventsBatch(ctx, startSeq, fetched[len(fetched)-1].Sequence, rows)
		if err != nil {
			t.Fatalf("AssignEventsBatch(6000 rows) failed: %v", err)
		}
		if len(committed) != ruleCount*eventCount {
			t.Fatalf("committed = %d, want %d", len(committed), ruleCount*eventCount)
		}
		var winners int
		for _, c := range committed {
			if c.Status == "queued" {
				winners++
			}
		}
		if winners != ruleCount {
			t.Fatalf("winners = %d, want %d", winners, ruleCount)
		}
		var totalRows int64
		if err := h.Read().WithContext(ctx).Model(&model.EventExecution{}).Count(&totalRows).Error; err != nil {
			t.Fatal(err)
		}
		if totalRows != ruleCount*eventCount {
			t.Fatalf("persisted event_executions = %d, want %d", totalRows, ruleCount*eventCount)
		}

		nextEv := &model.EventLog{ChannelID: ch, Type: "rpa.next", SessionID: "room", Data: emptyObj, Time: baseTime.Add(time.Second)}
		if err := s.AppendEvent(ctx, nextEv); err != nil {
			t.Fatal(err)
		}
		nextBatch, nextStart, err := s.NextEventsBatch(ctx, 10)
		if err != nil || len(nextBatch) != 1 || nextStart != eventCount {
			t.Fatalf("subsequent NextEventsBatch = (%d, start=%d, err=%v)", len(nextBatch), nextStart, err)
		}
		dupRows := make([]model.EventExecution, 0, 505)
		for i := range 502 {
			dupRows = append(dupRows, model.EventExecution{
				Sequence:     nextBatch[0].Sequence,
				AutomationID: base.TaskID("fake_" + strconv.Itoa(i)),
				EventID:      nextBatch[0].EventID,
				ChannelID:    ch,
				SessionID:    "room",
				Type:         nextBatch[0].Type,
				Coalesce:     "latest",
				Status:       "rejected",
				Attempts:     attempts,
			})
		}
		dupRows[501].AutomationID = dupRows[0].AutomationID
		if _, _, _, err := s.AssignEventsBatch(ctx, nextStart, nextBatch[0].Sequence, dupRows); err == nil {
			t.Fatal("expected PK collision in chunk 2 to fail transaction")
		}
		var afterRollback int64
		if err := h.Read().WithContext(ctx).Model(&model.EventExecution{}).Count(&afterRollback).Error; err != nil {
			t.Fatal(err)
		}
		if afterRollback != totalRows {
			t.Fatalf("chunk 2 failure did not roll back chunk 1: rows=%d, want %d", afterRollback, totalRows)
		}
		_, consumerAfter, err := s.EventDiagnosticState(ctx, "tasks")
		if err != nil || consumerAfter != eventCount {
			t.Fatalf("consumer_seq moved after rollback: %d (err=%v)", consumerAfter, err)
		}
	})
}
