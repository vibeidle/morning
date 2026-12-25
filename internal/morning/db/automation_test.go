package db_test

import (
	"sync"
	"testing"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

// TestAutomationSessionStatesOrder verifies: AutomationSessionStates returns only the specified Automation's records in ascending (channel_id, session_id) order.
func TestAutomationSessionStatesOrder(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, h *database.Handle) {
		ctx := t.Context()
		automationID, otherID := base.NewTaskID(), base.NewTaskID()
		seedAutomation(t, s, automationID)
		seedAutomation(t, s, otherID)
		first, second := base.NewChannelID(), base.NewChannelID()
		if first > second {
			first, second = second, first
		}
		now := sqltype.NormalizeTime(time.Now())
		rows := []model.AutomationSessionState{
			{AutomationID: automationID, ChannelID: second, SessionID: "room-b", UpdatedAt: now},
			{AutomationID: automationID, ChannelID: first, SessionID: "room-a", UpdatedAt: now},
			{AutomationID: otherID, ChannelID: first, SessionID: "room-c", UpdatedAt: now},
		}
		if err := h.Write().WithContext(ctx).Create(&rows).Error; err != nil {
			t.Fatal(err)
		}
		values, err := s.AutomationSessionStates(ctx, automationID)
		if err != nil {
			t.Fatal(err)
		}
		if len(values) != 2 || values[0].ChannelID != first || values[0].SessionID != "room-a" || values[1].ChannelID != second || values[1].SessionID != "room-b" {
			t.Fatalf("session states = %+v", values)
		}
		empty, err := s.AutomationSessionStates(ctx, base.NewTaskID())
		if err != nil || len(empty) != 0 {
			t.Fatalf("unknown automation states = %+v %v", empty, err)
		}
	})
}

// TestAutomationSessionStateCounters verifies field-specific skip counter writes across sessions.
func TestAutomationSessionStateCounters(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, _ *database.Handle) {
		ctx := t.Context()
		automationID, channelID := base.NewTaskID(), base.NewChannelID()
		seedAutomation(t, s, automationID)
		missing, err := s.AutomationSessionState(ctx, automationID, channelID, "room")
		if err != nil {
			t.Fatal(err)
		}
		if missing.AutomationID != automationID || missing.ChannelID != channelID || missing.SessionID != "room" || missing.SkippedCount != 0 {
			t.Fatalf("missing state = %+v", missing)
		}
		hour := time.Date(2026, 10, 22, 9, 0, 0, 0, time.UTC)
		if err := s.AddAutomationSessionSkipped(ctx, automationID, channelID, "room", "run_failed", hour); err != nil {
			t.Fatal(err)
		}
		if err := s.AddAutomationSessionSkipped(ctx, automationID, channelID, "room", "run_failed", hour.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
		state, err := s.AutomationSessionState(ctx, automationID, channelID, "room")
		if err != nil {
			t.Fatal(err)
		}
		if state.SkippedCount != 2 || state.LastSkipReason != "run_failed" || state.LastSkipAt == nil || !state.LastSkipAt.Equal(hour.Add(time.Minute)) {
			t.Fatalf("state = %+v", state)
		}

		other, err := s.AutomationSessionState(ctx, automationID, channelID, "other")
		if err != nil || other.SkippedCount != 0 {
			t.Fatalf("other session state = %+v %v", other, err)
		}
		rows, err := s.AutomationSessionStatesBySession(ctx, channelID, "room")
		if err != nil || len(rows) != 1 || rows[0].AutomationID != automationID {
			t.Fatalf("session states = %+v %v", rows, err)
		}
	})
}

func seedAutomation(t *testing.T, store *db.Store, id base.TaskID) {
	t.Helper()
	row := model.Automation{ID: id, Name: "test", Trigger: "message", SessionRules: emptyRules(t), MessageFilters: emptyRules(t)}
	if err := store.CreateAutomation(t.Context(), &row); err != nil {
		t.Fatal(err)
	}
}

func TestDeleteAutomationCleansSessionState(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		id, otherID, channelID := base.NewTaskID(), base.NewTaskID(), base.NewChannelID()
		seedAutomation(t, store, id)
		seedAutomation(t, store, otherID)
		for _, automationID := range []base.TaskID{id, otherID} {
			if err := store.AddAutomationSessionSkipped(ctx, automationID, channelID, "room", "run_failed", time.Now().UTC().Truncate(time.Hour)); err != nil {
				t.Fatal(err)
			}
		}
		var callbacks sync.WaitGroup
		for range 8 {
			callbacks.Go(func() {
				if err := store.AddAutomationSessionSkipped(ctx, id, channelID, "room", "run_failed", time.Now().UTC().Truncate(time.Hour)); err != nil {
					t.Error(err)
				}
			})
		}
		err := store.DeleteAutomation(ctx, id)
		callbacks.Wait()
		if err != nil {
			t.Fatal(err)
		}
		var count int64
		if err := h.Read().Model(&model.AutomationSessionState{}).Where("automation_id = ?", id).Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("deleted automation retains %d states: %v", count, err)
		}
		at := time.Now().UTC().Truncate(time.Hour)
		if err := store.AddAutomationSessionSkipped(ctx, id, channelID, "room", "run_failed", at); err != nil {
			t.Fatal(err)
		}
		if err := h.Read().Model(&model.AutomationSessionState{}).Where("automation_id = ?", id).Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("late callbacks recreated %d states: %v", count, err)
		}
		rows, err := store.AutomationSessionStatesBySession(ctx, channelID, "room")
		if err != nil || len(rows) != 1 || rows[0].AutomationID != otherID {
			t.Fatalf("session-context states = %+v, %v", rows, err)
		}
		orphan := model.AutomationSessionState{AutomationID: id, ChannelID: channelID, SessionID: "room"}
		if err := h.Write().Create(&orphan).Error; err != nil {
			t.Fatal(err)
		}
		rows, err = store.AutomationSessionStatesBySession(ctx, channelID, "room")
		if err != nil || len(rows) != 1 || rows[0].AutomationID != otherID {
			t.Fatalf("orphan leaked into session-context: %+v, %v", rows, err)
		}
	})
}

func emptyRules(t *testing.T) sqltype.JSON {
	t.Helper()
	v, err := sqltype.ParseJSON([]byte(`[]`))
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestAdvanceAutomationSessionWatermarkMonotonicOrder(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, _ *database.Handle) {
		ctx := t.Context()
		automationID, channelID := base.NewTaskID(), base.NewChannelID()
		seedAutomation(t, s, automationID)

		t0 := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

		assertWatermark := func(sessionID string, wantAt time.Time, wantID string) {
			t.Helper()
			st, err := s.AutomationSessionState(ctx, automationID, channelID, sessionID)
			if err != nil {
				t.Fatalf("AutomationSessionState(%s): %v", sessionID, err)
			}
			if st.LastProcessedAt == nil || !st.LastProcessedAt.Equal(wantAt) || st.LastProcessedMsgID != wantID {
				t.Fatalf("session %s watermark = (%v, %q), want (%v, %q)", sessionID, st.LastProcessedAt, st.LastProcessedMsgID, wantAt, wantID)
			}
		}

		if err := s.AdvanceAutomationSessionWatermark(ctx, automationID, channelID, "rev", t0, "m3"); err != nil {
			t.Fatal(err)
		}
		if err := s.AdvanceAutomationSessionWatermark(ctx, automationID, channelID, "rev", t0, "m2"); err != nil {
			t.Fatal(err)
		}
		assertWatermark("rev", t0, "m3")

		if err := s.AdvanceAutomationSessionWatermark(ctx, automationID, channelID, "rev", t0, ""); err != nil {
			t.Fatal(err)
		}
		assertWatermark("rev", t0, "m3")

		if err := s.AdvanceAutomationSessionWatermark(ctx, automationID, channelID, "rev", t0, "m4"); err != nil {
			t.Fatal(err)
		}
		assertWatermark("rev", t0, "m4")

		if err := s.AdvanceAutomationSessionWatermark(ctx, automationID, channelID, "rev", t0.Add(-time.Second), "m99"); err != nil {
			t.Fatal(err)
		}
		assertWatermark("rev", t0, "m4")

		if err := s.AdvanceAutomationSessionWatermark(ctx, automationID, channelID, "empty", t0, ""); err != nil {
			t.Fatal(err)
		}
		assertWatermark("empty", t0, "")
		if err := s.AdvanceAutomationSessionWatermark(ctx, automationID, channelID, "empty", t0, "m2"); err != nil {
			t.Fatal(err)
		}
		assertWatermark("empty", t0, "m2")
		if err := s.AdvanceAutomationSessionWatermark(ctx, automationID, channelID, "empty", t0, "m1"); err != nil {
			t.Fatal(err)
		}
		assertWatermark("empty", t0, "m2")
		if err := s.AdvanceAutomationSessionWatermark(ctx, automationID, channelID, "empty", t0, "m3"); err != nil {
			t.Fatal(err)
		}
		assertWatermark("empty", t0, "m3")

		t1 := t0.Add(time.Second)
		if err := s.AdvanceAutomationSessionWatermark(ctx, automationID, channelID, "rev", t1, "m1"); err != nil {
			t.Fatal(err)
		}
		assertWatermark("rev", t1, "m1")

		t2 := t0.Add(2 * time.Second)
		if err := s.AdvanceAutomationSessionWatermark(ctx, automationID, channelID, "rev", t2, ""); err != nil {
			t.Fatal(err)
		}
		assertWatermark("rev", t2, "")
	})
}
