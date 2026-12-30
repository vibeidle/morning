package analyze

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"uuid"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/transcript"
	"github.com/vibeidle/morning/internal/workflow"
	"github.com/vibeidle/morning/pkg/errors"
)

const (
	ledgerEndTruncationMargin  = 10 * time.Minute
	ledgerUntrackedRowsWarning = "table_has_untracked_rows"
)

var ledgerRequiredTextFields = []string{
	"runID",
	"tableID",
	"channelID",
	"sessionID",
	"coverageRanges",
}

const ledgerOptionalPathField = "tablePath"

type timeInterval struct {
	start        time.Time
	endExclusive time.Time
}

func closedToHalfOpen(start, end time.Time) (timeInterval, bool) {
	if start.IsZero() || end.IsZero() || end.Before(start) {
		return timeInterval{}, false
	}
	s := start.UTC()
	e := end.UTC()
	return timeInterval{start: s, endExclusive: e.Add(time.Nanosecond)}, true
}

func halfOpenToClosed(iv timeInterval) (time.Time, time.Time, bool) {
	if !iv.endExclusive.After(iv.start) {
		return time.Time{}, time.Time{}, false
	}
	return iv.start.UTC(), iv.endExclusive.UTC().Add(-time.Nanosecond), true
}

func normalizeIntervals(in []timeInterval) []timeInterval {
	valid := make([]timeInterval, 0, len(in))
	for _, iv := range in {
		if iv.endExclusive.After(iv.start) {
			valid = append(valid, timeInterval{
				start:        iv.start.UTC(),
				endExclusive: iv.endExclusive.UTC(),
			})
		}
	}
	if len(valid) <= 1 {
		return valid
	}
	slices.SortFunc(valid, func(a, b timeInterval) int {
		if c := a.start.Compare(b.start); c != 0 {
			return c
		}
		return a.endExclusive.Compare(b.endExclusive)
	})
	out := make([]timeInterval, 0, len(valid))
	cur := valid[0]
	for _, nxt := range valid[1:] {
		if !nxt.start.After(cur.endExclusive) {
			if nxt.endExclusive.After(cur.endExclusive) {
				cur.endExclusive = nxt.endExclusive
			}
			continue
		}
		out = append(out, cur)
		cur = nxt
	}
	out = append(out, cur)
	return out
}

func subtractIntervals(base, holes []timeInterval) []timeInterval {
	normBase := normalizeIntervals(base)
	normHoles := normalizeIntervals(holes)
	if len(normBase) == 0 || len(normHoles) == 0 {
		return normBase
	}
	var out []timeInterval
	for _, b := range normBase {
		curStart := b.start
		for _, h := range normHoles {
			if !h.endExclusive.After(curStart) {
				continue
			}
			if !h.start.Before(b.endExclusive) {
				break
			}
			if h.start.After(curStart) {
				out = append(out, timeInterval{start: curStart, endExclusive: h.start})
			}
			if h.endExclusive.After(curStart) {
				curStart = h.endExclusive
			}
			if !curStart.Before(b.endExclusive) {
				break
			}
		}
		if curStart.Before(b.endExclusive) {
			out = append(out, timeInterval{start: curStart, endExclusive: b.endExclusive})
		}
	}
	return out
}

func intersectIntervals(a, b []timeInterval) []timeInterval {
	na := normalizeIntervals(a)
	nb := normalizeIntervals(b)
	var out []timeInterval
	i, j := 0, 0
	for i < len(na) && j < len(nb) {
		s := na[i].start
		if nb[j].start.After(s) {
			s = nb[j].start
		}
		e := na[i].endExclusive
		if nb[j].endExclusive.Before(e) {
			e = nb[j].endExclusive
		}
		if e.After(s) {
			out = append(out, timeInterval{start: s, endExclusive: e})
		}
		if na[i].endExclusive.Before(nb[j].endExclusive) {
			i++
		} else {
			j++
		}
	}
	return out
}

func parseCoverageRangesJSON(raw string) []timeInterval {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	var parsed []model.AnalyzeMapTimeRange
	if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
		return nil
	}
	var out []timeInterval
	for _, item := range parsed {
		st, err1 := time.Parse(time.RFC3339Nano, strings.TrimSpace(item.Start))
		en, err2 := time.Parse(time.RFC3339Nano, strings.TrimSpace(item.End))
		if err1 != nil || err2 != nil {
			continue
		}
		if iv, ok := closedToHalfOpen(st, en); ok {
			out = append(out, iv)
		}
	}
	return normalizeIntervals(out)
}

func intervalsToModelRanges(ivs []timeInterval) []model.AnalyzeMapTimeRange {
	norm := normalizeIntervals(ivs)
	if len(norm) == 0 {
		return nil
	}
	out := make([]model.AnalyzeMapTimeRange, 0, len(norm))
	for _, iv := range norm {
		st, en, ok := halfOpenToClosed(iv)
		if !ok {
			continue
		}
		out = append(out, model.AnalyzeMapTimeRange{
			Start: st.UTC().Format(time.RFC3339Nano),
			End:   en.UTC().Format(time.RFC3339Nano),
		})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (s *Service) now(ctx context.Context) time.Time {
	if s.rangeFetchPolicy.Now != nil {
		return s.rangeFetchPolicy.Now()
	}
	if ctxPolicy, ok := transcript.RangeFetchPolicyFrom(ctx); ok && ctxPolicy.Now != nil {
		return ctxPolicy.Now()
	}
	return time.Now()
}

func resolveLedgerRunID(ctx context.Context) string {
	if flow := workflow.FlowFrom(ctx); flow != nil && flow.RunID() != "" {
		return string(flow.RunID())
	}
	return "call_" + uuid.NewV7().String()
}

func isLedgerTextFieldCompatible(f model.TableFieldInfo) bool {
	return f.Writable && f.Kind == "text" && !f.Config.Multiple
}

func (s *Service) ensureLedgerSchema(ctx context.Context, ledgerTbl *resolvedTableInfo) (*resolvedTableInfo, bool, string) {
	if ledgerTbl == nil {
		return nil, false, "ledger table schema is unavailable"
	}
	var missingRequired []string
	for _, name := range ledgerRequiredTextFields {
		if f, ok := resolveTableField(ledgerTbl, name); ok {
			if !isLedgerTextFieldCompatible(f) {
				return ledgerTbl, false, fmt.Sprintf("ledger column %q must be a writable single-value text field (got kind=%q)", f.Name, f.Kind)
			}
			continue
		}
		missingRequired = append(missingRequired, name)
	}
	var missingOptional []string
	if _, ok := resolveTableField(ledgerTbl, ledgerOptionalPathField); !ok {
		missingOptional = append(missingOptional, ledgerOptionalPathField)
	}
	if len(missingRequired) == 0 && len(missingOptional) == 0 {
		return ledgerTbl, true, ""
	}
	editor, ok := s.workspace.(WorkspaceFieldEditor)
	if !ok {
		if len(missingRequired) > 0 {
			return ledgerTbl, false, fmt.Sprintf("ledger missing required columns (%s) and workspace field editor is unavailable", strings.Join(missingRequired, ", "))
		}
		return ledgerTbl, true, ""
	}

	requiredSet := make(map[string]bool, len(missingRequired))
	for _, name := range missingRequired {
		requiredSet[name] = true
	}
	toAdd := make([]string, 0, len(missingRequired)+len(missingOptional))
	toAdd = append(toAdd, missingRequired...)
	toAdd = append(toAdd, missingOptional...)

	defETag := ledgerTbl.definitionETag
	curTbl := ledgerTbl
	addedAny := false
	for _, colName := range toAdd {
		fieldRaw, _ := json.Marshal(map[string]any{
			"name": colName,
			"kind": "text",
		})
		reqIDRaw, _ := json.Marshal(uuid.NewV7().String())
		members := map[string]jsontext.Value{"field": fieldRaw}
		conditions := map[string]jsontext.Value{"requestID": reqIDRaw}
		if defETag != "" {
			etagRaw, _ := json.Marshal(defETag)
			conditions["ifDefinitionETag"] = etagRaw
		}
		_, receipt, err := editor.EditField(ctx, curTbl.target, "add", members, conditions, "")
		if err == nil && receipt != nil {
			err = checkTableWriteReceipt("edit_field", *receipt)
		}
		if err != nil {
			reloaded, rErr := s.loadTableSchema(ctx, curTbl.path)
			if rErr == nil {
				curTbl = reloaded
				defETag = reloaded.definitionETag
				if f, exists := resolveTableField(curTbl, colName); exists && isLedgerTextFieldCompatible(f) {
					addedAny = true
					continue
				}
			}
			if requiredSet[colName] {
				return curTbl, false, fmt.Sprintf("ledger auto-provision column %q failed: %v", colName, err)
			}
			continue
		}
		addedAny = true
		if receipt != nil && len(receipt.Items) > 0 && receipt.Items[0].DefinitionETag != "" {
			defETag = receipt.Items[0].DefinitionETag
		}
	}

	if addedAny {
		reloaded, err := s.loadTableSchema(ctx, curTbl.path)
		if err != nil {
			return curTbl, false, fmt.Sprintf("ledger schema reload after auto-provision failed: %v", err)
		}
		curTbl = reloaded
	}
	for _, name := range ledgerRequiredTextFields {
		f, exists := resolveTableField(curTbl, name)
		if !exists || !isLedgerTextFieldCompatible(f) {
			return curTbl, false, fmt.Sprintf("ledger required column %q unavailable after auto-provision", name)
		}
	}
	return curTbl, true, ""
}

type ledgerReadResult struct {
	historicalCovered []timeInterval
	sameKeyCovered    []timeInterval
	sameKeyMsgCount   int64
	tableStaleRowIDs  []base.WorkspaceRowID
}

func decodeLedgerTextCell(raw jsontext.Value) string {
	if len(raw) == 0 || raw.Kind() == 'n' {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return ""
	}
	return s
}

func decodeLedgerNumberCell(raw jsontext.Value) (int64, bool) {
	if len(raw) == 0 || raw.Kind() == 'n' {
		return 0, false
	}
	var v float64
	if err := json.Unmarshal(raw, &v); err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, false
	}
	return int64(math.Round(v)), true
}

func (s *Service) readLedgerCoverage(
	ctx context.Context,
	ledgerTbl *resolvedTableInfo,
	targetNodeID base.WorkspaceNodeID,
	channelID base.ChannelID,
	sessionID string,
	runID string,
) (ledgerReadResult, error) {
	runIDFld, _ := resolveTableField(ledgerTbl, "runID")
	tableIDFld, _ := resolveTableField(ledgerTbl, "tableID")
	channelIDFld, _ := resolveTableField(ledgerTbl, "channelID")
	sessionIDFld, _ := resolveTableField(ledgerTbl, "sessionID")
	covFld, _ := resolveTableField(ledgerTbl, "coverageRanges")
	msgCountFld, hasMsgCount := resolveTableField(ledgerTbl, "messageCount")

	var out ledgerReadResult
	after := ""
	seenCursors := map[string]bool{}
	for {
		if err := ctx.Err(); err != nil {
			return ledgerReadResult{}, err
		}
		req := map[string]any{
			"keys":    "id",
			"compact": false,
			"refs":    false,
			"limit":   500,
		}
		if after != "" {
			req["after"] = after
		}
		rawReq, _ := json.Marshal(req)
		page, err := s.workspace.Rows(ctx, ledgerTbl.target, rawReq)
		if err != nil {
			return ledgerReadResult{}, err
		}
		for _, item := range page.Items {
			rTableID := decodeLedgerTextCell(item.Values[string(tableIDFld.ID)])
			rChannelID := decodeLedgerTextCell(item.Values[string(channelIDFld.ID)])
			rSessionID := decodeLedgerTextCell(item.Values[string(sessionIDFld.ID)])
			rCov := decodeLedgerTextCell(item.Values[string(covFld.ID)])
			ivs := parseCoverageRangesJSON(rCov)
			if rTableID != "" && rTableID == string(targetNodeID) && len(ivs) > 0 && item.RowID != "" {
				out.tableStaleRowIDs = append(out.tableStaleRowIDs, item.RowID)
			}
			if rTableID == "" || rChannelID == "" || rSessionID == "" {
				continue
			}
			if rTableID != string(targetNodeID) || rChannelID != string(channelID) || rSessionID != sessionID {
				continue
			}
			if len(ivs) > 0 {
				out.historicalCovered = append(out.historicalCovered, ivs...)
			}
			rRunID := decodeLedgerTextCell(item.Values[string(runIDFld.ID)])
			if rRunID != "" && rRunID == runID {
				if len(ivs) > 0 {
					out.sameKeyCovered = append(out.sameKeyCovered, ivs...)
				}
				if hasMsgCount {
					if cnt, ok := decodeLedgerNumberCell(item.Values[string(msgCountFld.ID)]); ok {
						out.sameKeyMsgCount = cnt
					}
				}
			}
		}
		if !page.Pagination.HasMoreAfter {
			break
		}
		next := page.Pagination.AfterCursor
		if next == "" || len(page.Items) == 0 || next == after || seenCursors[next] {
			break
		}
		seenCursors[next] = true
		after = next
	}
	out.historicalCovered = normalizeIntervals(out.historicalCovered)
	out.sameKeyCovered = normalizeIntervals(out.sameKeyCovered)
	return out, nil
}

func formatLedgerBoundaryValue(f model.TableFieldInfo, t time.Time, loc *time.Location) (string, bool) {
	if !f.Writable || f.Config.Multiple {
		return "", false
	}
	if loc == nil {
		loc = time.UTC
	}
	switch f.Kind {
	case "date":
		if !f.Config.WithTime {
			return t.In(loc).Format(time.DateOnly), true
		}
		return t.In(loc).Format(time.RFC3339), true
	case "text":
		return t.In(loc).Format(time.RFC3339), true
	default:
		return "", false
	}
}

func (s *Service) clearLedgerTableCoverage(
	ctx context.Context,
	ledgerTbl *resolvedTableInfo,
	rowIDs []base.WorkspaceRowID,
) error {
	if ledgerTbl == nil || len(rowIDs) == 0 {
		return nil
	}
	covFld, ok := resolveTableField(ledgerTbl, "coverageRanges")
	if !ok {
		return nil
	}
	type ledgerCoverageClear struct {
		Row base.WorkspaceRowID `json:"row"`
		Set map[string]any      `json:"set"`
	}
	commitCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), commitWriteTimeout)
	defer cancel()
	for batch := range slices.Chunk(rowIDs, tableWriteBatchSize) {
		updates := make([]ledgerCoverageClear, 0, len(batch))
		for _, id := range batch {
			updates = append(updates, ledgerCoverageClear{
				Row: id,
				Set: map[string]any{covFld.Name: "[]"},
			})
		}
		raw, err := json.Marshal(map[string]any{
			"requestID": uuid.NewV7().String(),
			"updates":   updates,
		})
		if err != nil {
			return err
		}
		receipt, err := s.workspace.Update(commitCtx, ledgerTbl.target, raw, "")
		if err != nil {
			return err
		}
		if err := checkTableWriteReceipt("ledger_clear_coverage", receipt); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) upsertLedgerCoverage(
	ctx context.Context,
	ledgerTbl *resolvedTableInfo,
	targetTbl *resolvedTableInfo,
	ledgerKey model.AnalyzeMapLedgerKey,
	existingSameKey []timeInterval,
	existingMsgCount int64,
	newlyCovered []timeInterval,
	newRawMessages int64,
	loc *time.Location,
) error {
	runIDFld, _ := resolveTableField(ledgerTbl, "runID")
	tableIDFld, _ := resolveTableField(ledgerTbl, "tableID")
	channelIDFld, _ := resolveTableField(ledgerTbl, "channelID")
	sessionIDFld, _ := resolveTableField(ledgerTbl, "sessionID")
	covFld, _ := resolveTableField(ledgerTbl, "coverageRanges")

	merged := normalizeIntervals(append(slices.Clone(existingSameKey), newlyCovered...))
	modelRanges := intervalsToModelRanges(merged)
	rangesJSON, err := json.Marshal(modelRanges)
	if err != nil {
		return err
	}

	row := map[string]any{
		runIDFld.Name:     ledgerKey.RunID,
		tableIDFld.Name:   ledgerKey.TableID,
		channelIDFld.Name: ledgerKey.ChannelID,
		sessionIDFld.Name: ledgerKey.SessionID,
		covFld.Name:       string(rangesJSON),
	}
	if pathFld, ok := resolveTableField(ledgerTbl, ledgerOptionalPathField); ok && isLedgerTextFieldCompatible(pathFld) && targetTbl != nil {
		row[pathFld.Name] = cmp.Or(targetTbl.canonicalPath, targetTbl.path)
	}
	if msgCntFld, ok := resolveTableField(ledgerTbl, "messageCount"); ok && msgCntFld.Writable && msgCntFld.Kind == "number" && !msgCntFld.Config.Multiple {
		row[msgCntFld.Name] = existingMsgCount + newRawMessages
	}
	if len(merged) > 0 {
		overallStart := merged[0].start
		overallEnd := merged[len(merged)-1].endExclusive.Add(-time.Nanosecond)
		if startFld, ok := resolveTableField(ledgerTbl, "start"); ok {
			if formatted, okFmt := formatLedgerBoundaryValue(startFld, overallStart, loc); okFmt {
				row[startFld.Name] = formatted
			}
		}
		if endFld, ok := resolveTableField(ledgerTbl, "end"); ok {
			if formatted, okFmt := formatLedgerBoundaryValue(endFld, overallEnd, loc); okFmt {
				row[endFld.Name] = formatted
			}
		}
	}

	payload := map[string]any{
		"requestID": uuid.NewV7().String(),
		"match":     []string{runIDFld.Name, tableIDFld.Name, channelIDFld.Name, sessionIDFld.Name},
		"rows":      []map[string]any{row},
	}
	rawPayload, err := json.Marshal(payload)
	if err != nil {
		return err
	}

	commitCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), commitWriteTimeout)
	defer cancel()
	receipt, err := s.workspace.Insert(commitCtx, ledgerTbl.target, rawPayload, "")
	if err != nil {
		return err
	}
	return checkTableWriteReceipt("ledger_upsert", receipt)
}

func appendLedgerWarning(cur, add string) string {
	add = strings.TrimSpace(add)
	if add == "" {
		return cur
	}
	if cur == "" {
		return add
	}
	return cur + "; " + add
}

func computeSubrangeCoveredIntervals(
	subStart, subEnd, fetchedAt time.Time,
	allMsgs []model.Message,
	cov model.RangeCoverage,
	failedGaps []model.RunGapObservation,
) []timeInterval {
	if cov.FromBackup {
		return nil
	}
	var effectiveEnd time.Time
	if !subEnd.After(fetchedAt.Add(-ledgerEndTruncationMargin)) {
		effectiveEnd = subEnd
	} else {
		var maxMsgTS time.Time
		for _, m := range allMsgs {
			if !m.Time.IsZero() && m.Time.After(maxMsgTS) {
				maxMsgTS = m.Time
			}
		}
		if maxMsgTS.IsZero() {
			return nil
		}
		effectiveEnd = subEnd
		if maxMsgTS.Before(effectiveEnd) {
			effectiveEnd = maxMsgTS
		}
	}
	if effectiveEnd.Before(subStart) {
		return nil
	}

	var baseIV timeInterval
	if cov.Complete {
		var ok bool
		baseIV, ok = closedToHalfOpen(subStart, effectiveEnd)
		if !ok {
			return nil
		}
	} else {
		actualStart, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(cov.ActualStart))
		if err != nil || actualStart.IsZero() || !actualStart.After(subStart) || actualStart.After(effectiveEnd) {
			return nil
		}
		baseIV = timeInterval{
			start:        actualStart.UTC().Add(time.Nanosecond),
			endExclusive: effectiveEnd.UTC().Add(time.Nanosecond),
		}
		if !baseIV.endExclusive.After(baseIV.start) {
			return nil
		}
	}

	var holes []timeInterval
	for _, g := range failedGaps {
		gs, err1 := time.Parse(time.RFC3339Nano, strings.TrimSpace(g.Gap.Start))
		ge, err2 := time.Parse(time.RFC3339Nano, strings.TrimSpace(g.Gap.End))
		if err1 != nil || err2 != nil || gs.IsZero() || ge.IsZero() || ge.Before(gs) {
			return nil
		}
		holeIV, ok := closedToHalfOpen(gs, ge)
		if !ok {
			return nil
		}
		holes = append(holes, holeIV)
	}
	return subtractIntervals([]timeInterval{baseIV}, holes)
}

type fetchedLedgerSubrange struct {
	iv           timeInterval
	subStart     time.Time
	subEnd       time.Time
	fetchedAt    time.Time
	allMsgs      []model.Message
	msgs         []model.Message
	coverage     model.RangeCoverage
	contacts     map[string]contactProfile
	replyAnchors map[string]model.Message
	threadIndex  map[string]threadSignal
	chunks       []Chunk
	resolvedSet  map[string]any
}

type flatChunkEntry struct {
	subIdx   int
	localIdx int
	chunk    Chunk
}

func (s *Service) runIncrementalLedgerFreeMap(
	ctx context.Context,
	in MapInput,
	cfg *mapPreparedConfig,
	resolvedModel llm.ResolvedModel,
) (MapOutput, error) {
	runID := resolveLedgerRunID(ctx)
	ledgerKey := model.AnalyzeMapLedgerKey{
		RunID:     runID,
		TableID:   string(cfg.tbl.nodeID),
		ChannelID: string(in.ChannelID),
		SessionID: in.SessionID,
	}

	ledgerTbl, ledgerReady, ledgerWarning := s.ensureLedgerSchema(ctx, cfg.ledgerTbl)

	reqIV, ok := closedToHalfOpen(cfg.startTime, cfg.endTime)
	if !ok {
		return MapOutput{}, errors.ErrInvalidArgument.New("end must not precede start")
	}

	var readRes ledgerReadResult
	if ledgerReady {
		var rErr error
		readRes, rErr = s.readLedgerCoverage(ctx, ledgerTbl, cfg.tbl.nodeID, in.ChannelID, in.SessionID, runID)
		if rErr != nil {
			ledgerReady = false
			ledgerWarning = appendLedgerWarning(ledgerWarning, fmt.Sprintf("ledger read failed: %v", rErr))
		}
	}

	ignoredEmptyTable := false
	historicalCovered := readRes.historicalCovered
	if ledgerReady {
		targetRowsPage, rErr := s.workspace.Rows(ctx, cfg.tbl.target, jsontext.Value(`{"limit":1,"refs":false}`))
		if rErr != nil {
			historicalCovered = nil
			ledgerWarning = appendLedgerWarning(ledgerWarning, fmt.Sprintf("target table probe failed: %v", rErr))
		} else if len(targetRowsPage.Items) == 0 {
			historicalCovered = nil
			readRes.sameKeyCovered = nil
			ignoredEmptyTable = true
			if len(readRes.tableStaleRowIDs) > 0 {
				if cErr := s.clearLedgerTableCoverage(ctx, ledgerTbl, readRes.tableStaleRowIDs); cErr != nil {
					ledgerWarning = appendLedgerWarning(ledgerWarning, fmt.Sprintf("ledger stale coverage clear failed: %v", cErr))
				}
			}
		} else if !in.Force && len(historicalCovered) == 0 {
			ledgerWarning = appendLedgerWarning(ledgerWarning, ledgerUntrackedRowsWarning)
		}
	}

	var uncovered []timeInterval
	var reused []timeInterval
	if ledgerReady && !in.Force {
		uncovered = subtractIntervals([]timeInterval{reqIV}, historicalCovered)
		reused = intersectIntervals([]timeInterval{reqIV}, historicalCovered)
	} else {
		uncovered = []timeInterval{reqIV}
	}

	if ledgerReady && !in.Force && len(uncovered) == 0 {
		cov := model.RangeCoverage{Complete: true}
		out := MapOutput{
			Table:        cfg.tablePath,
			Coverage:     &cov,
			Chunks:       []MapChunkSummary{},
			FailedChunks: []MapFailedChunk{},
			Incremental: &model.AnalyzeMapIncremental{
				Ledger:        cfg.ledgerPath,
				Skipped:       true,
				LedgerKey:     ledgerKey,
				ReusedRanges:  intervalsToModelRanges(reused),
				LedgerUpdated: false,
				LedgerWarning: ledgerWarning,
			},
		}
		if collector := model.RunCollectorFrom(ctx); collector != nil {
			if cfg.tbl != nil && cfg.tbl.nodeID != "" {
				collector.RecordTableTarget(cfg.tbl.nodeID, cfg.tablePath)
			}
			out.RunTotals, out.NetGaps = collector.CoverageSnapshot()
		}
		return out, nil
	}

	ch, err := s.channels.GetChannel(ctx, string(in.ChannelID))
	if err != nil {
		return MapOutput{}, err
	}
	channelLabel := cmp.Or(strings.TrimSpace(ch.Alias), strings.TrimSpace(ch.Name), strings.TrimSpace(ch.DisplayName), ch.AccountID, string(ch.ID))
	sessionName := in.SessionID
	var sess model.Session
	if gotSess, sErr := s.channels.GetSession(ctx, in.ChannelID, in.SessionID); sErr == nil {
		sess = gotSess
		if strings.TrimSpace(sess.Name) != "" {
			sessionName = strings.TrimSpace(sess.Name)
		}
	}
	sessionURI := uri.FormatSessionURI(string(in.ChannelID), in.SessionID)
	sessionIdentityURI := s.resolveSessionIdentityURI(ctx, in.ChannelID, in.SessionID, sess, &sessionName)

	budget := s.resolveEffectiveChunkBudget(resolvedModel, in.Prompt, cfg)
	fetchBudget := transcript.NewRangeFetchBudget(ctx, s.rangeFetchPolicy)

	var fetchedSubs []fetchedLedgerSubrange
	hasUnfetchedSubrange := false
	partialFetchReason := ""
	for i, iv := range uncovered {
		subStart, subEnd, valid := halfOpenToClosed(iv)
		if !valid {
			continue
		}
		fetchedAt := s.now(ctx)
		allMsgs, msgs, cov, fErr := s.fetchRangeMessagesWithBudget(ctx, fetchBudget, in.ChannelID, in.SessionID, subStart, subEnd, "", "", "")
		if fErr != nil {
			if i == 0 {
				c := cov
				return MapOutput{Coverage: &c}, fErr
			}
			hasUnfetchedSubrange = true
			partialFetchReason = cmp.Or(cov.Reason, "fetch_error")
			break
		}
		fetchedSubs = append(fetchedSubs, fetchedLedgerSubrange{
			iv:        iv,
			subStart:  subStart,
			subEnd:    subEnd,
			fetchedAt: fetchedAt,
			allMsgs:   allMsgs,
			msgs:      msgs,
			coverage:  cov,
		})
	}

	execSubs := make([]fetchedLedgerSubrange, 0, len(fetchedSubs))
	totalUnits := 0
	workBudgetTruncated := false
	for i := range fetchedSubs {
		sub := &fetchedSubs[i]
		sub.contacts = s.preloadContacts(ctx, in.ChannelID, sub.allMsgs)
		sub.replyAnchors = buildReplyAnchors(sub.allMsgs)
		lookupContact := func(senderID string) string { return sub.contacts[senderID].preferred }
		sub.chunks = partitionMessagesWithAnchors(sub.msgs, budget, false, cfg.loc, sub.replyAnchors, lookupContact)
		if totalUnits+len(sub.chunks) > maxMapWorkUnits {
			if i == 0 {
				return MapOutput{}, errors.ErrInvalidArgument.Newf(
					"analyze.map work budget exceeded: estimated %d work units exceeds limit %d; split the call into smaller time windows",
					len(sub.chunks), maxMapWorkUnits,
				)
			}
			workBudgetTruncated = true
			break
		}
		totalUnits += len(sub.chunks)
		execSubs = append(execSubs, *sub)
	}

	combinedContacts := map[string]contactProfile{}
	var combinedAllMsgs []model.Message
	var combinedMsgs []model.Message
	mergedCov := model.RangeCoverage{Complete: true}
	for i := range execSubs {
		sub := &execSubs[i]
		maps.Copy(combinedContacts, sub.contacts)
		combinedAllMsgs = append(combinedAllMsgs, sub.allMsgs...)
		combinedMsgs = append(combinedMsgs, sub.msgs...)
		if sub.coverage.FromBackup {
			mergedCov.FromBackup = true
		}
		if !sub.coverage.Complete {
			mergedCov.Complete = false
			if mergedCov.Reason == "" {
				mergedCov.Reason = sub.coverage.Reason
			}
			if mergedCov.ActualStart == "" && sub.coverage.ActualStart != "" {
				mergedCov.ActualStart = sub.coverage.ActualStart
			}
		}
	}
	if hasUnfetchedSubrange {
		mergedCov.Complete = false
		if mergedCov.Reason == "" {
			mergedCov.Reason = partialFetchReason
		}
	}
	if workBudgetTruncated {
		mergedCov.Complete = false
		mergedCov.Reason = "work_budget"
	}

	overallStats := computeUnitStats(in.ChannelID, combinedAllMsgs, combinedContacts)
	topSenders := overallStats.topSenders

	if len(combinedMsgs) == 0 {
		var newlyCovered []timeInterval
		for i := range execSubs {
			sub := &execSubs[i]
			newlyCovered = append(newlyCovered, computeSubrangeCoveredIntervals(sub.subStart, sub.subEnd, sub.fetchedAt, sub.allMsgs, sub.coverage, nil)...)
		}
		newlyCovered = normalizeIntervals(newlyCovered)
		ledgerUpdated := false
		if ledgerReady && len(newlyCovered) > 0 {
			if uErr := s.upsertLedgerCoverage(ctx, ledgerTbl, cfg.tbl, ledgerKey, readRes.sameKeyCovered, readRes.sameKeyMsgCount, newlyCovered, int64(len(combinedAllMsgs)), cfg.loc); uErr != nil {
				ledgerWarning = appendLedgerWarning(ledgerWarning, fmt.Sprintf("ledger write failed: %v", uErr))
			} else {
				ledgerUpdated = true
			}
		}

		zero := 0
		cov := mergedCov
		out := MapOutput{
			Table:        cfg.tablePath,
			Stats:        MapStats{TotalMessages: len(combinedAllMsgs)},
			Coverage:     &cov,
			InsertedRows: &zero,
			UpdatedRows:  &zero,
			TotalRows:    &zero,
			Chunks:       []MapChunkSummary{},
			TopSenders:   topSenders,
			FailedChunks: []MapFailedChunk{},
			SampleItems:  []jsontext.Value{},
			Incremental: &model.AnalyzeMapIncremental{
				Ledger:            cfg.ledgerPath,
				Skipped:           false,
				IgnoredEmptyTable: ignoredEmptyTable,
				LedgerKey:         ledgerKey,
				ReusedRanges:      intervalsToModelRanges(reused),
				MappedRanges:      intervalsToModelRanges(newlyCovered),
				LedgerUpdated:     ledgerUpdated,
				LedgerWarning:     ledgerWarning,
			},
		}
		if collector := model.RunCollectorFrom(ctx); collector != nil {
			if cfg.tbl != nil && cfg.tbl.nodeID != "" {
				collector.RecordTableTarget(cfg.tbl.nodeID, cfg.tablePath)
			}
			var callCollector *model.RunCollector
			if len(reused) > 0 {
				callCollector = model.NewRunCollector()
			}
			for i := range execSubs {
				sub := &execSubs[i]
				rawIDs, noiseIDs := splitRawAndNoiseIDs(sub.allMsgs)
				obs := model.RunAnalyzeCoverageObservation{
					ChannelID:   in.ChannelID,
					SessionID:   in.SessionID,
					RawMsgIDs:   rawIDs,
					NoiseMsgIDs: noiseIDs,
					Complete:    sub.coverage.Complete,
					RangeStart:  sub.subStart,
					RangeEnd:    sub.subEnd,
				}
				collector.RecordAnalyzeCoverage(obs)
				if callCollector != nil {
					callCollector.RecordAnalyzeCoverage(obs)
				}
			}
			out.RunTotals, out.NetGaps = collector.CoverageSnapshot()
			if callCollector != nil {
				out.RunTotals, _ = callCollector.CoverageSnapshot()
			}
		}
		return out, nil
	}

	if sessionName == in.SessionID && strings.TrimSpace(combinedMsgs[0].SessionName) != "" {
		sessionName = strings.TrimSpace(combinedMsgs[0].SessionName)
	}

	unitHeader := formatUnitStatsHeader(overallStats)
	flatEntries := make([]flatChunkEntry, 0, totalUnits)
	flatChunks := make([]Chunk, 0, totalUnits)
	for subIdx := range execSubs {
		sub := &execSubs[subIdx]
		if len(cfg.threadSetFields) > 0 {
			sub.threadIndex = buildThreadIndex(in.ChannelID, in.SessionID, sub.allMsgs)
		}
		pctx := setPlaceholderContext{
			stats:              overallStats,
			bucketDate:         sub.subStart.In(cfg.loc).Format(time.DateOnly),
			bucketStart:        sub.subStart.In(cfg.loc),
			loc:                cfg.loc,
			sessionURI:         sessionURI,
			sessionIdentityURI: sessionIdentityURI,
		}
		sub.resolvedSet = resolveSetMap(cfg.setByFieldName, pctx)
		for localIdx, chSlice := range sub.chunks {
			flatEntries = append(flatEntries, flatChunkEntry{subIdx: subIdx, localIdx: localIdx, chunk: chSlice})
			flatChunks = append(flatChunks, chSlice)
		}
	}

	writeState := newTableWriteState(cfg.tbl, cfg.matchFields, cfg.matchFieldIDs, len(cfg.targetFieldIDs) > 0, cfg.endTime)
	writeState.setParticipantCountFields(cfg.participantCountFields)

	workBudget := newWorkUnitBudget(len(flatChunks), maxMapWorkUnits)
	var strictDowngraded atomic.Bool
	maxConc := resolveMapConcurrency(in.MaxConcurrency, len(flatChunks))
	parentID := parentTraceID(ctx)

	results := make([]chunkExecResult, len(flatChunks))
	chunkWrites := make([]writeCommitState, len(flatChunks))
	type ledgerPendingEntry struct {
		chunkIdx   int
		items      []map[string]jsontext.Value
		fallbackPC []bool
	}
	var pendingMu sync.Mutex
	var pendingEntries []ledgerPendingEntry
	var commitMu sync.Mutex
	var firstWriteErr error

	flushPending := func(force bool) {
		pendingMu.Lock()
		if len(pendingEntries) == 0 || (!force && len(pendingEntries) < incrementalWriteStep) {
			pendingMu.Unlock()
			return
		}
		entries := pendingEntries
		pendingEntries = nil
		pendingMu.Unlock()

		totalItems := 0
		for _, e := range entries {
			totalItems += len(e.items)
		}
		batch := make([]map[string]jsontext.Value, 0, totalItems)
		fallbackMask := make([]bool, 0, totalItems)
		for _, e := range entries {
			batch = append(batch, e.items...)
			for i := range e.items {
				fallbackMask = append(fallbackMask, i < len(e.fallbackPC) && e.fallbackPC[i])
			}
		}

		commitMu.Lock()
		defer commitMu.Unlock()
		err := s.commitTableItemsWithFallback(ctx, writeState, in.ChannelID, batch, fallbackMask, combinedContacts)
		if err != nil {
			if firstWriteErr == nil {
				firstWriteErr = err
			}
			for _, e := range entries {
				chunkWrites[e.chunkIdx] = writeCommitState{committed: false, err: err}
			}
			return
		}
		for _, e := range entries {
			chunkWrites[e.chunkIdx] = writeCommitState{committed: true}
		}
	}

	activePCFields := activeBucketPCFields(cfg)
	runChunk := func(chunkCtx context.Context, idx int) chunkExecResult {
		entry := flatEntries[idx]
		sub := &execSubs[entry.subIdx]
		var overlapMsgs []model.Message
		if entry.localIdx > 0 && cfg.overlap > 0 {
			prev := sub.chunks[entry.localIdx-1].Messages
			take := min(cfg.overlap, len(prev))
			overlapMsgs = prev[len(prev)-take:]
		}
		res := s.executeChunkWithSplit(
			chunkCtx,
			resolvedModel,
			in.Prompt,
			cfg.outputSchema,
			cfg.validationSchema,
			entry.chunk,
			overlapMsgs,
			sub.replyAnchors,
			nil,
			unitHeader,
			in.ChannelID,
			in.SessionID,
			channelLabel,
			sessionName,
			combinedContacts,
			cfg.loc,
			cfg.tbl,
			cfg.nonSetIdentityFlds,
			sub.resolvedSet,
			cfg.anchorDateFields,
			cfg.threadSetFields,
			sub.threadIndex,
			activePCFields,
			cfg.selectOptionGuidance,
			false,
			idx+1,
			maxChunkAttempts,
			true,
			workBudget,
			&strictDowngraded,
			nil,
			false,
			false,
		)
		if res.err == nil && len(res.items) > 0 {
			if countProjectableItems(res.items, in.ChannelID, cfg.tbl) == 0 {
				markZeroProjectionFailure(entry.chunk, &res, idx+1)
			} else {
				pendingMu.Lock()
				pendingEntries = append(pendingEntries, ledgerPendingEntry{chunkIdx: idx, items: res.items, fallbackPC: res.fallbackParticipantMask})
				pendingMu.Unlock()
				flushPending(false)
			}
		}
		return res
	}

	if flow := workflow.FlowFrom(ctx); flow != nil {
		s.executeChunksInFlow(ctx, flow, parentID, in, cfg.tablePath, flatChunks, maxConc, results, runChunk)
	} else {
		executeChunksInPool(ctx, len(flatChunks), maxConc, results, runChunk)
	}

	anyPhase1Succeeded := false
	for i := range results {
		if results[i].err == nil {
			anyPhase1Succeeded = true
			break
		}
	}
	poisonState := &poisonSplitState{
		hasSuccess:     anyPhase1Succeeded,
		probeRemaining: maxZeroSuccessPoisonSplitRequests,
	}
	for i, entry := range flatEntries {
		if ctx.Err() != nil {
			break
		}
		res := results[i]
		if res.err == nil || len(res.subFailures) > 0 || !isPoisonSplittableErr(res.err) || len(entry.chunk.Messages) <= minPoisonSplitMessages {
			continue
		}
		sub := &execSubs[entry.subIdx]
		recovered := s.bisectPoisonChunk(
			ctx,
			resolvedModel,
			in.Prompt,
			cfg.outputSchema,
			cfg.validationSchema,
			entry.chunk,
			res,
			nil,
			unitHeader,
			in.ChannelID,
			in.SessionID,
			channelLabel,
			sessionName,
			combinedContacts,
			cfg.loc,
			cfg.tbl,
			cfg.nonSetIdentityFlds,
			sub.resolvedSet,
			cfg.anchorDateFields,
			cfg.threadSetFields,
			sub.threadIndex,
			activePCFields,
			cfg.selectOptionGuidance,
			i+1,
			workBudget,
			&strictDowngraded,
			poisonState,
			0,
		)
		if recovered.err == nil && len(recovered.items) > 0 {
			if countProjectableItems(recovered.items, in.ChannelID, cfg.tbl) == 0 {
				markZeroProjectionFailure(entry.chunk, &recovered, i+1)
			} else {
				pendingMu.Lock()
				pendingEntries = append(pendingEntries, ledgerPendingEntry{chunkIdx: i, items: recovered.items, fallbackPC: recovered.fallbackParticipantMask})
				pendingMu.Unlock()
				flushPending(false)
			}
		}
		results[i] = recovered
	}

	flushPending(true)

	cov := mergedCov
	out := MapOutput{
		Table: cfg.tablePath,
		Stats: MapStats{
			TotalMessages:    len(combinedAllMsgs),
			FilteredMessages: len(combinedMsgs),
			TotalChunks:      len(flatChunks),
		},
		Coverage:     &cov,
		Chunks:       make([]MapChunkSummary, 0, len(flatChunks)),
		TopSenders:   topSenders,
		FailedChunks: []MapFailedChunk{},
	}

	subSucceededIDs := make([][]string, len(execSubs))
	subFailedGaps := make([][]model.RunGapObservation, len(execSubs))
	for i, entry := range flatEntries {
		chSlice := entry.chunk
		subIdx := entry.subIdx
		res := results[i]
		if res.droppedItems > 0 {
			writeState.droppedItems += res.droppedItems
		}
		startISO := chSlice.RangeStart.UTC().Format(time.RFC3339Nano)
		endISO := chSlice.RangeEnd.UTC().Format(time.RFC3339Nano)
		if res.usage != nil {
			out.Stats.Usage = addLLMUsage(out.Stats.Usage, res.usage)
		}
		fcStart := len(out.FailedChunks)
		gapObsStart := len(subFailedGaps[subIdx])
		subFailedMsgs := 0
		for si, sf := range res.subFailures {
			sf.Index = i + 1
			out.Stats.FailedChunks++
			out.Stats.FailedMessages += sf.MessageCount
			subFailedMsgs += sf.MessageCount
			out.FailedChunks = append(out.FailedChunks, sf)
			var gapMsgs []model.RunGapMessage
			if si < len(res.subFailureMsgs) {
				gapMsgs = res.subFailureMsgs[si]
			}
			subFailedGaps[subIdx] = append(subFailedGaps[subIdx], model.RunGapObservation{
				Gap: model.RunGap{
					ChannelID:  in.ChannelID,
					SessionID:  in.SessionID,
					Start:      sf.Start,
					End:        sf.End,
					StartMsgID: sf.StartMsgID,
					EndMsgID:   sf.EndMsgID,
					Error:      sf.Error,
				},
				Messages: gapMsgs,
			})
		}
		if res.err != nil {
			errMsg := formatChunkError(res.err)
			if len(res.subFailures) > 0 {
				errMsg = formatSubFailureError(res.subFailures)
			}
			out.Chunks = append(out.Chunks, MapChunkSummary{
				Index:        i + 1,
				Start:        startISO,
				End:          endISO,
				StartMsgID:   chSlice.StartMsgID,
				EndMsgID:     chSlice.EndMsgID,
				MessageCount: len(chSlice.Messages),
				Status:       "failed",
				Usage:        res.usage,
				Error:        errMsg,
			})
			if len(res.subFailures) == 0 {
				out.Stats.FailedChunks++
				out.Stats.FailedMessages += len(chSlice.Messages)
				out.FailedChunks = append(out.FailedChunks, MapFailedChunk{
					Index:        i + 1,
					Start:        startISO,
					End:          endISO,
					StartMsgID:   chSlice.StartMsgID,
					EndMsgID:     chSlice.EndMsgID,
					MessageCount: len(chSlice.Messages),
					Error:        errMsg,
				})
				subFailedGaps[subIdx] = append(subFailedGaps[subIdx], model.RunGapObservation{
					Gap: model.RunGap{
						ChannelID:  in.ChannelID,
						SessionID:  in.SessionID,
						Start:      startISO,
						End:        endISO,
						StartMsgID: chSlice.StartMsgID,
						EndMsgID:   chSlice.EndMsgID,
						Error:      errMsg,
					},
					Messages: extractGapMessages(chSlice.Messages),
				})
			}
			continue
		}
		if len(res.items) > 0 && (!chunkWrites[i].committed || chunkWrites[i].err != nil) {
			writeErrMsg := formatTableWriteError(chunkWrites[i].err)
			if len(res.subFailures) > 0 {
				allChunkGaps := extractGapMessages(chSlice.Messages)
				runs := splitContiguousUnpersistedRuns(allChunkGaps, res.subFailureMsgs, res.succeededMsgIDs)
				if len(runs) == 0 {
					unpersistedCount := max(len(chSlice.Messages)-subFailedMsgs, 0)
					out.Stats.FailedChunks++
					out.Stats.FailedMessages += unpersistedCount
					out.FailedChunks = append(out.FailedChunks, MapFailedChunk{
						Index:        i + 1,
						Start:        startISO,
						End:          endISO,
						StartMsgID:   chSlice.StartMsgID,
						EndMsgID:     chSlice.EndMsgID,
						MessageCount: unpersistedCount,
						Error:        writeErrMsg,
					})
					subFailedGaps[subIdx] = append(subFailedGaps[subIdx], model.RunGapObservation{
						Gap: model.RunGap{
							ChannelID:  in.ChannelID,
							SessionID:  in.SessionID,
							Start:      startISO,
							End:        endISO,
							StartMsgID: chSlice.StartMsgID,
							EndMsgID:   chSlice.EndMsgID,
							Error:      writeErrMsg,
						},
						Messages: allChunkGaps,
					})
				} else {
					for _, run := range runs {
						gapStart, gapEnd, gapStartID, gapEndID := gapBoundsFromMessages(run, startISO, endISO, chSlice.StartMsgID, chSlice.EndMsgID)
						out.Stats.FailedChunks++
						out.Stats.FailedMessages += len(run)
						out.FailedChunks = append(out.FailedChunks, MapFailedChunk{
							Index:        i + 1,
							Start:        gapStart,
							End:          gapEnd,
							StartMsgID:   gapStartID,
							EndMsgID:     gapEndID,
							MessageCount: len(run),
							Error:        writeErrMsg,
						})
						subFailedGaps[subIdx] = append(subFailedGaps[subIdx], model.RunGapObservation{
							Gap: model.RunGap{
								ChannelID:  in.ChannelID,
								SessionID:  in.SessionID,
								Start:      gapStart,
								End:        gapEnd,
								StartMsgID: gapStartID,
								EndMsgID:   gapEndID,
								Error:      writeErrMsg,
							},
							Messages: run,
						})
					}
					sortChunkFailureEntries(allChunkGaps, out.FailedChunks[fcStart:], subFailedGaps[subIdx][gapObsStart:])
				}
				out.Chunks = append(out.Chunks, MapChunkSummary{
					Index:        i + 1,
					Start:        startISO,
					End:          endISO,
					StartMsgID:   chSlice.StartMsgID,
					EndMsgID:     chSlice.EndMsgID,
					MessageCount: len(chSlice.Messages),
					Status:       "failed",
					Usage:        res.usage,
					Error:        formatSubFailureError(res.subFailures) + "; " + writeErrMsg,
				})
				continue
			}
			out.Stats.FailedChunks++
			out.Stats.FailedMessages += len(chSlice.Messages)
			out.Chunks = append(out.Chunks, MapChunkSummary{
				Index:        i + 1,
				Start:        startISO,
				End:          endISO,
				StartMsgID:   chSlice.StartMsgID,
				EndMsgID:     chSlice.EndMsgID,
				MessageCount: len(chSlice.Messages),
				Status:       "failed",
				Usage:        res.usage,
				Error:        writeErrMsg,
			})
			out.FailedChunks = append(out.FailedChunks, MapFailedChunk{
				Index:        i + 1,
				Start:        startISO,
				End:          endISO,
				StartMsgID:   chSlice.StartMsgID,
				EndMsgID:     chSlice.EndMsgID,
				MessageCount: len(chSlice.Messages),
				Error:        writeErrMsg,
			})
			subFailedGaps[subIdx] = append(subFailedGaps[subIdx], model.RunGapObservation{
				Gap: model.RunGap{
					ChannelID:  in.ChannelID,
					SessionID:  in.SessionID,
					Start:      startISO,
					End:        endISO,
					StartMsgID: chSlice.StartMsgID,
					EndMsgID:   chSlice.EndMsgID,
					Error:      writeErrMsg,
				},
				Messages: extractGapMessages(chSlice.Messages),
			})
			continue
		}
		if len(res.subFailures) > 0 {
			succCount := max(len(chSlice.Messages)-subFailedMsgs, 0)
			out.Stats.SucceededMessages += succCount
			subSucceededIDs[subIdx] = append(subSucceededIDs[subIdx], res.succeededMsgIDs...)
		} else {
			out.Stats.SucceededMessages += len(chSlice.Messages)
			subSucceededIDs[subIdx] = append(subSucceededIDs[subIdx], extractMsgIDs(chSlice.Messages)...)
		}
		out.Stats.SucceededChunks++
		out.Stats.ExtractedItems += len(res.rawItems)
		out.Chunks = append(out.Chunks, MapChunkSummary{
			Index:        i + 1,
			Start:        startISO,
			End:          endISO,
			StartMsgID:   chSlice.StartMsgID,
			EndMsgID:     chSlice.EndMsgID,
			MessageCount: len(chSlice.Messages),
			ItemCount:    len(res.rawItems),
			Status:       "succeeded",
			Summary:      res.summary,
			Usage:        res.usage,
		})
	}

	if firstWriteErr == nil {
		s.consolidateTableTaxonomy(ctx, resolvedModel, writeState, &out)
	}

	if collector := model.RunCollectorFrom(ctx); collector != nil {
		if cfg.tbl != nil && cfg.tbl.nodeID != "" {
			collector.RecordTableTarget(cfg.tbl.nodeID, cfg.tablePath)
		}
		if out.Stats.Usage != nil {
			collector.AddUsage(out.Stats.Usage)
		}
		var callCollector *model.RunCollector
		if len(reused) > 0 {
			callCollector = model.NewRunCollector()
		}
		for subIdx := range execSubs {
			sub := &execSubs[subIdx]
			rawIDs, noiseIDs := splitRawAndNoiseIDs(sub.allMsgs)
			obs := model.RunAnalyzeCoverageObservation{
				ChannelID:    in.ChannelID,
				SessionID:    in.SessionID,
				RawMsgIDs:    rawIDs,
				NoiseMsgIDs:  noiseIDs,
				SucceededIDs: subSucceededIDs[subIdx],
				FailedGaps:   subFailedGaps[subIdx],
				Complete:     sub.coverage.Complete,
				RangeStart:   sub.subStart,
				RangeEnd:     sub.subEnd,
			}
			collector.RecordAnalyzeCoverage(obs)
			if callCollector != nil {
				callCollector.RecordAnalyzeCoverage(obs)
			}
		}
		out.RunTotals, out.NetGaps = collector.CoverageSnapshot()
		if callCollector != nil {
			out.RunTotals, _ = callCollector.CoverageSnapshot()
		}
	}

	var newlyCovered []timeInterval
	if firstWriteErr == nil {
		for subIdx := range execSubs {
			sub := &execSubs[subIdx]
			newlyCovered = append(newlyCovered, computeSubrangeCoveredIntervals(sub.subStart, sub.subEnd, sub.fetchedAt, sub.allMsgs, sub.coverage, subFailedGaps[subIdx])...)
		}
		newlyCovered = normalizeIntervals(newlyCovered)
	}

	ledgerUpdated := false
	if ledgerReady && firstWriteErr == nil && len(newlyCovered) > 0 {
		if uErr := s.upsertLedgerCoverage(ctx, ledgerTbl, cfg.tbl, ledgerKey, readRes.sameKeyCovered, readRes.sameKeyMsgCount, newlyCovered, int64(len(combinedAllMsgs)), cfg.loc); uErr != nil {
			ledgerWarning = appendLedgerWarning(ledgerWarning, fmt.Sprintf("ledger write failed: %v", uErr))
		} else {
			ledgerUpdated = true
		}
	}

	out.Incremental = &model.AnalyzeMapIncremental{
		Ledger:            cfg.ledgerPath,
		Skipped:           false,
		IgnoredEmptyTable: ignoredEmptyTable,
		LedgerKey:         ledgerKey,
		ReusedRanges:      intervalsToModelRanges(reused),
		MappedRanges:      intervalsToModelRanges(newlyCovered),
		LedgerUpdated:     ledgerUpdated,
		LedgerWarning:     ledgerWarning,
	}

	applyWriteStateToOutput(&out, writeState)
	if firstWriteErr != nil {
		return out, firstWriteErr
	}
	return out, nil
}
