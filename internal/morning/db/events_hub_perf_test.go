package db_test

import (
	"strconv"
	"testing"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/id"
)

// TestEventLog100kTypeDiscoveryAndRareTypePerfGate enforces SPEC §3.7:
// on 100k event_log rows, SELECT DISTINCT type and rare-type type IN (...) LIMIT 50 must complete in <= 50ms on PG18.
func TestEventLog100kTypeDiscoveryAndRareTypePerfGate(t *testing.T) {
	if testing.Short() {
		t.Skip("100k row perf benchmark skipped in short mode")
	}
	dbtest.Run(t, func(t *testing.T, s *db.Store, h *database.Handle) {
		ctx := t.Context()
		if err := s.InitializeEventConsumer(ctx, "tasks"); err != nil {
			t.Fatal(err)
		}
		ch := base.NewChannelID()
		now := sqltype.NormalizeTime(time.Now().UTC())
		const total = 100000
		const chunk = 1000
		for start := 1; start <= total; start += chunk {
			rows := make([]model.EventLog, 0, chunk)
			for i := range chunk {
				seq := int64(start + i)
				evType := model.MessageCreated
				if seq == 12345 || seq == 87654 {
					evType = "rpa.rare_event"
				} else if seq%500 == 0 {
					evType = "slack.database.changed"
				}
				rows = append(rows, model.EventLog{
					Sequence:   seq,
					EventID:    id.NewTypeID("evt"),
					ChannelID:  ch,
					Type:       evType,
					SessionID:  "room",
					MessageID:  "m-" + strconv.FormatInt(seq, 10),
					SenderID:   "u1",
					Time:       now,
					AdmittedAt: now,
				})
			}
			if err := h.Write().WithContext(ctx).CreateInBatches(&rows, 500).Error; err != nil {
				t.Fatal(err)
			}
		}

		_, _ = s.DistinctEventLogTypes(ctx)

		tDistinct := time.Now()
		types, err := s.DistinctEventLogTypes(ctx)
		distinctElapsed := time.Since(tDistinct)
		if err != nil {
			t.Fatal(err)
		}
		if len(types) != 3 {
			t.Fatalf("DistinctEventLogTypes = %v, want 3 types", types)
		}

		tRare := time.Now()
		rareRows, _, err := s.QueryEventLog(ctx, model.EventLogFilter{
			Types:   []string{"rpa.rare_event"},
			Outcome: "any",
			Limit:   50,
		})
		rareElapsed := time.Since(tRare)
		if err != nil {
			t.Fatal(err)
		}
		if len(rareRows) != 2 {
			t.Fatalf("QueryEventLog(rpa.rare_event) = %d rows, want 2", len(rareRows))
		}

		backend := h.Write().Dialector.Name()
		t.Logf("100k rows (%s): DistinctEventLogTypes=%v, RareTypeQuery=%v", backend, distinctElapsed, rareElapsed)
		if backend == "postgres" {
			if distinctElapsed > 50*time.Millisecond {
				t.Fatalf("PG18 DistinctEventLogTypes took %v > 50ms gate", distinctElapsed)
			}
			if rareElapsed > 50*time.Millisecond {
				t.Fatalf("PG18 RareTypeQuery took %v > 50ms gate", rareElapsed)
			}
		}
	})
}
