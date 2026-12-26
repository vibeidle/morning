package db_test

import (
	"os"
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

func runEventLogTypeDiscoveryAndRareType(t *testing.T, s *db.Store, h *database.Handle, total, rareSeqA, rareSeqB int, assertPGPerf bool) {
	t.Helper()
	ctx := t.Context()
	if err := s.InitializeEventConsumer(ctx, "tasks"); err != nil {
		t.Fatal(err)
	}
	ch := base.NewChannelID()
	now := sqltype.NormalizeTime(time.Now().UTC())
	const chunk = 1000
	for start := 1; start <= total; start += chunk {
		size := min(chunk, total-start+1)
		rows := make([]model.EventLog, 0, size)
		for i := range size {
			seq := int64(start + i)
			evType := model.MessageCreated
			if seq == int64(rareSeqA) || seq == int64(rareSeqB) {
				evType = "rpa.rare_event"
			} else if seq%50 == 0 {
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
	t.Logf("%d rows (%s): DistinctEventLogTypes=%v, RareTypeQuery=%v", total, backend, distinctElapsed, rareElapsed)
	if assertPGPerf && backend == "postgres" {
		if distinctElapsed > 50*time.Millisecond {
			t.Fatalf("PG18 DistinctEventLogTypes took %v > 50ms gate", distinctElapsed)
		}
		if rareElapsed > 50*time.Millisecond {
			t.Fatalf("PG18 RareTypeQuery took %v > 50ms gate", rareElapsed)
		}
	}
}

// TestEventLogTypeDiscoveryAndRareTypeSmallDataset verifies DistinctEventLogTypes and rare-type QueryEventLog correctness in default integration.
func TestEventLogTypeDiscoveryAndRareTypeSmallDataset(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, s *db.Store, h *database.Handle) {
		runEventLogTypeDiscoveryAndRareType(t, s, h, 200, 17, 183, false)
	})
}

// TestEventLog100kTypeDiscoveryAndRareTypePerfGate enforces SPEC §3.7 under MORNING_TEST_DATABASE_LOAD=1:
// on 100k event_log rows, SELECT DISTINCT type and rare-type type IN (...) LIMIT 50 must complete in <= 50ms on PG18.
func TestEventLog100kTypeDiscoveryAndRareTypePerfGate(t *testing.T) {
	if os.Getenv("MORNING_TEST_DATABASE_LOAD") != "1" {
		t.Skip("set MORNING_TEST_DATABASE_LOAD=1 for the 100k-row event_log discovery and rare-type benchmark")
	}
	dbtest.Run(t, func(t *testing.T, s *db.Store, h *database.Handle) {
		runEventLogTypeDiscoveryAndRareType(t, s, h, 100000, 12345, 87654, true)
	})
}
