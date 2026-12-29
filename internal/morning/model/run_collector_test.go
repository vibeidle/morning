package model_test

import (
	"encoding/json/v2"
	"fmt"
	"strings"
	"testing"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
)

func TestRunCollectorDeduplicatedTotalsAndNetGapsProbe3(t *testing.T) {
	t.Parallel()
	collector := model.NewRunCollector()
	chID := base.NewChannelID()
	const sessID = "tg_long_group"
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

	rawIDs := make([]string, 0, 10464)
	noiseIDs := []string{"noise_1", "noise_2"}
	rawIDs = append(rawIDs, noiseIDs...)

	succInit := make([]string, 0, 10052)
	for i := 1; i <= 10052; i++ {
		id := fmt.Sprintf("ok_%05d", i)
		rawIDs = append(rawIDs, id)
		succInit = append(succInit, id)
	}

	fail410 := make([]model.RunGapMessage, 0, 410)
	for i := 1; i <= 410; i++ {
		id := fmt.Sprintf("blk_%03d", i)
		rawIDs = append(rawIDs, id)
		fail410 = append(fail410, model.RunGapMessage{
			ID:   id,
			Time: t0.Add(time.Duration(i) * time.Second),
		})
	}

	collector.RecordAnalyzeCoverage(model.RunAnalyzeCoverageObservation{
		ChannelID:    chID,
		SessionID:    sessID,
		RawMsgIDs:    rawIDs,
		NoiseMsgIDs:  noiseIDs,
		SucceededIDs: succInit,
		FailedGaps: []model.RunGapObservation{{
			Gap: model.RunGap{
				ChannelID:  chID,
				SessionID:  sessID,
				Start:      fail410[0].Time.Format(time.RFC3339Nano),
				End:        fail410[409].Time.Format(time.RFC3339Nano),
				StartMsgID: "blk_001",
				EndMsgID:   "blk_410",
				Error:      "upstream 400",
			},
			Messages: fail410,
		}},
		Complete:   true,
		RangeStart: t0,
		RangeEnd:   t0.Add(time.Hour),
	})

	totals, netGaps := collector.CoverageSnapshot()
	if totals == nil || *totals != (model.RunCoverageTotals{RawMessages: 10464, FilteredNoise: 2, SucceededMessages: 10052, FailedMessages: 410}) {
		t.Fatalf("pass 1 totals = %+v, want 10464/2/10052/410", totals)
	}
	if len(netGaps) != 1 || netGaps[0].StartMsgID != "blk_001" || netGaps[0].EndMsgID != "blk_410" {
		t.Fatalf("pass 1 netGaps = %+v", netGaps)
	}

	retry410IDs := make([]string, len(fail410))
	for i, m := range fail410 {
		retry410IDs[i] = m.ID
	}
	collector.RecordAnalyzeCoverage(model.RunAnalyzeCoverageObservation{
		ChannelID: chID,
		SessionID: sessID,
		RawMsgIDs: retry410IDs,
		FailedGaps: []model.RunGapObservation{{
			Gap: model.RunGap{
				ChannelID:  chID,
				SessionID:  sessID,
				Start:      fail410[0].Time.Format(time.RFC3339Nano),
				End:        fail410[409].Time.Format(time.RFC3339Nano),
				StartMsgID: "blk_001",
				EndMsgID:   "blk_410",
				Error:      "upstream 400 retry",
			},
			Messages: fail410,
		}},
		Complete: true,
	})
	totals, netGaps = collector.CoverageSnapshot()
	if totals == nil || *totals != (model.RunCoverageTotals{RawMessages: 10464, FilteredNoise: 2, SucceededMessages: 10052, FailedMessages: 410}) {
		t.Fatalf("pass 2 totals = %+v, want 10464/2/10052/410 (no double count)", totals)
	}
	if len(netGaps) != 1 || netGaps[0].StartMsgID != "blk_001" || netGaps[0].EndMsgID != "blk_410" || netGaps[0].Error != "upstream 400 retry" {
		t.Fatalf("pass 2 netGaps = %+v, want single updated 410 gap", netGaps)
	}

	succ211 := make([]string, 0, 211)
	for _, m := range fail410[199:] {
		succ211 = append(succ211, m.ID)
	}
	collector.RecordAnalyzeCoverage(model.RunAnalyzeCoverageObservation{
		ChannelID:    chID,
		SessionID:    sessID,
		RawMsgIDs:    retry410IDs,
		SucceededIDs: succ211,
		FailedGaps: []model.RunGapObservation{{
			Gap: model.RunGap{
				ChannelID:  chID,
				SessionID:  sessID,
				Start:      fail410[0].Time.Format(time.RFC3339Nano),
				End:        fail410[198].Time.Format(time.RFC3339Nano),
				StartMsgID: "blk_001",
				EndMsgID:   "blk_199",
				Error:      "poison 199",
			},
			Messages: fail410[:199],
		}},
		Complete: true,
	})

	totals, netGaps = collector.CoverageSnapshot()
	wantTotals := model.RunCoverageTotals{RawMessages: 10464, FilteredNoise: 2, SucceededMessages: 10263, FailedMessages: 199}
	if totals == nil || *totals != wantTotals {
		t.Fatalf("pass 3 totals = %+v, want %+v", totals, wantTotals)
	}
	if len(netGaps) != 1 || netGaps[0].StartMsgID != "blk_001" || netGaps[0].EndMsgID != "blk_199" {
		t.Fatalf("pass 3 netGaps = %+v, want single 199-msg gap blk_001..blk_199", netGaps)
	}

	facts := collector.Facts()
	if facts.CoverageTotals == nil || *facts.CoverageTotals != wantTotals {
		t.Fatalf("RunFacts.CoverageTotals = %+v, want %+v", facts.CoverageTotals, wantTotals)
	}
	if len(facts.Gaps) != 1 || facts.Gaps[0].StartMsgID != "blk_001" || facts.Gaps[0].EndMsgID != "blk_199" {
		t.Fatalf("RunFacts.Gaps = %+v, want single 199-msg gap", facts.Gaps)
	}
	rawFacts, err := json.Marshal(facts)
	if err != nil {
		t.Fatalf("marshal RunFacts: %v", err)
	}
	if len(rawFacts) > 2048 || strings.Contains(string(rawFacts), "ok_00001") {
		t.Fatalf("RunFacts bloated or leaked message IDs (%d bytes): %s", len(rawFacts), rawFacts)
	}

	succ199 := make([]string, 0, 199)
	for _, m := range fail410[:199] {
		succ199 = append(succ199, m.ID)
	}
	collector.RecordAnalyzeCoverage(model.RunAnalyzeCoverageObservation{
		ChannelID:    chID,
		SessionID:    sessID,
		RawMsgIDs:    succ199,
		SucceededIDs: succ199,
		Complete:     true,
	})
	totals, netGaps = collector.CoverageSnapshot()
	if totals == nil || *totals != (model.RunCoverageTotals{RawMessages: 10464, FilteredNoise: 2, SucceededMessages: 10462, FailedMessages: 0}) {
		t.Fatalf("pass 4 totals = %+v, want 10464/2/10462/0", totals)
	}
	if len(netGaps) != 0 {
		t.Fatalf("pass 4 expected 0 netGaps, got %+v", netGaps)
	}
}

func TestRunCollectorScopesMessageIDsByChannelAndSession(t *testing.T) {
	t.Parallel()
	collector := model.NewRunCollector()
	ch1 := base.NewChannelID()
	ch2 := base.NewChannelID()

	collector.RecordAnalyzeCoverage(model.RunAnalyzeCoverageObservation{
		ChannelID:    ch1,
		SessionID:    "sess_a",
		RawMsgIDs:    []string{"1", "2"},
		SucceededIDs: []string{"1", "2"},
		Complete:     true,
	})
	collector.RecordAnalyzeCoverage(model.RunAnalyzeCoverageObservation{
		ChannelID:    ch2,
		SessionID:    "sess_a",
		RawMsgIDs:    []string{"1", "2"},
		SucceededIDs: []string{"1", "2"},
		Complete:     true,
	})
	totals, _ := collector.CoverageSnapshot()
	if totals == nil || totals.RawMessages != 4 || totals.SucceededMessages != 4 {
		t.Fatalf("expected separate (channelID, sessionID) dedup = 4, got %+v", totals)
	}
}

func TestRunCollectorPartialRecoveryShrinksExistingGapWithoutReFailing(t *testing.T) {
	t.Parallel()
	collector := model.NewRunCollector()
	chID := base.NewChannelID()
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

	msgs := []model.RunGapMessage{
		{ID: "m1", Time: t0.Add(1 * time.Second)},
		{ID: "m2", Time: t0.Add(2 * time.Second)},
		{ID: "m3", Time: t0.Add(3 * time.Second)},
		{ID: "m4", Time: t0.Add(4 * time.Second)},
	}
	collector.RecordAnalyzeCoverage(model.RunAnalyzeCoverageObservation{
		ChannelID: chID,
		SessionID: "room",
		RawMsgIDs: []string{"m1", "m2", "m3", "m4"},
		FailedGaps: []model.RunGapObservation{{
			Gap: model.RunGap{
				ChannelID: chID, SessionID: "room",
				Start: msgs[0].Time.Format(time.RFC3339Nano), End: msgs[3].Time.Format(time.RFC3339Nano),
				StartMsgID: "m1", EndMsgID: "m4", Error: "fail",
			},
			Messages: msgs,
		}},
		Complete: true,
	})
	collector.RecordAnalyzeCoverage(model.RunAnalyzeCoverageObservation{
		ChannelID:    chID,
		SessionID:    "room",
		RawMsgIDs:    []string{"m3", "m4"},
		SucceededIDs: []string{"m3", "m4"},
		Complete:     true,
	})
	totals, netGaps := collector.CoverageSnapshot()
	if totals == nil || totals.SucceededMessages != 2 || totals.FailedMessages != 2 {
		t.Fatalf("expected 2 succeeded / 2 failed, got %+v", totals)
	}
	if len(netGaps) != 1 || netGaps[0].StartMsgID != "m1" || netGaps[0].EndMsgID != "m2" {
		t.Fatalf("expected gap shrunken to m1..m2, got %+v", netGaps)
	}
}

func TestRunCollectorWindowGapIntervalSubtraction(t *testing.T) {
	t.Parallel()
	chID := base.NewChannelID()
	t1000 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	t1020 := t1000.Add(20 * time.Minute)
	t1030 := t1000.Add(30 * time.Minute)
	t1040 := t1000.Add(40 * time.Minute)
	t1100 := t1000.Add(60 * time.Minute)

	t.Run("split_left_then_right_shrinks_and_clears", func(t *testing.T) {
		t.Parallel()
		c := model.NewRunCollector()
		c.RecordAnalyzeCoverage(model.RunAnalyzeCoverageObservation{
			ChannelID: chID,
			SessionID: "s1",
			FailedGaps: []model.RunGapObservation{{
				Gap: model.RunGap{
					ChannelID: chID,
					SessionID: "s1",
					Start:     t1000.Format(time.RFC3339Nano),
					End:       t1100.Format(time.RFC3339Nano),
					Error:     "channel offline",
				},
			}},
			Complete:   false,
			RangeStart: t1000,
			RangeEnd:   t1100,
		})

		c.RecordAnalyzeCoverage(model.RunAnalyzeCoverageObservation{
			ChannelID:  chID,
			SessionID:  "s1",
			Complete:   true,
			RangeStart: t1000,
			RangeEnd:   t1030,
		})
		_, gaps := c.CoverageSnapshot()
		if len(gaps) != 1 || gaps[0].Start != t1030.Format(time.RFC3339Nano) || gaps[0].End != t1100.Format(time.RFC3339Nano) {
			t.Fatalf("after 10:00-10:30 expected [10:30, 11:00], got %+v", gaps)
		}

		c.RecordAnalyzeCoverage(model.RunAnalyzeCoverageObservation{
			ChannelID:  chID,
			SessionID:  "s1",
			Complete:   true,
			RangeStart: t1030,
			RangeEnd:   t1100,
		})
		_, gaps = c.CoverageSnapshot()
		if len(gaps) != 0 || len(c.Facts().Gaps) != 0 {
			t.Fatalf("after 10:30-11:00 expected empty gaps, got snapshot=%+v facts=%+v", gaps, c.Facts().Gaps)
		}
	})

	t.Run("middle_coverage_splits_into_two_remaining_intervals", func(t *testing.T) {
		t.Parallel()
		c := model.NewRunCollector()
		c.AddGaps(model.RunGap{
			ChannelID: chID,
			SessionID: "s2",
			Start:     t1000.Format(time.RFC3339Nano),
			End:       t1100.Format(time.RFC3339Nano),
			Error:     "offline",
		})
		c.RecordAnalyzeCoverage(model.RunAnalyzeCoverageObservation{
			ChannelID:  chID,
			SessionID:  "s2",
			Complete:   true,
			RangeStart: t1020,
			RangeEnd:   t1040,
		})
		gaps := c.Gaps()
		if len(gaps) != 2 ||
			gaps[0].Start != t1000.Format(time.RFC3339Nano) || gaps[0].End != t1020.Format(time.RFC3339Nano) ||
			gaps[1].Start != t1040.Format(time.RFC3339Nano) || gaps[1].End != t1100.Format(time.RFC3339Nano) {
			t.Fatalf("expected split [10:00,10:20] and [10:40,11:00], got %+v", gaps)
		}
	})
}
