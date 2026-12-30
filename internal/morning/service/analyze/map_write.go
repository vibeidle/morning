package analyze

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
	"uuid"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/model"
)

const (
	maxSampleItems       = 5
	maxSampleFieldRunes  = 120
	maxSelectEnumOptions = 50
	maxSelectLabelRunes  = 24
	maxFieldStatOptions  = 20
	tableWriteBatchSize  = 500
	incrementalWriteStep = 10
	commitWriteTimeout   = 30 * time.Second
)

type writeCommitState struct {
	committed bool
	err       error
}

func formatTableWriteError(err error) string {
	if err == nil {
		return "table write failed: batch not committed"
	}
	return "table write failed: " + formatChunkError(err)
}

func splitContiguousUnpersistedRuns(
	allChunkMsgs []model.RunGapMessage,
	subFailureMsgs [][]model.RunGapMessage,
	succeededMsgIDs []string,
) [][]model.RunGapMessage {
	if len(allChunkMsgs) == 0 {
		return nil
	}
	covered := make(map[string]struct{})
	for _, list := range subFailureMsgs {
		for _, m := range list {
			if m.ID != "" {
				covered[m.ID] = struct{}{}
			}
		}
	}
	want := make(map[string]struct{}, len(succeededMsgIDs))
	for _, id := range succeededMsgIDs {
		if id != "" {
			want[id] = struct{}{}
		}
	}
	collect := func(include func(model.RunGapMessage) bool) [][]model.RunGapMessage {
		var runs [][]model.RunGapMessage
		var cur []model.RunGapMessage
		for _, m := range allChunkMsgs {
			if include(m) {
				cur = append(cur, m)
				continue
			}
			if len(cur) > 0 {
				runs = append(runs, cur)
				cur = nil
			}
		}
		if len(cur) > 0 {
			runs = append(runs, cur)
		}
		return runs
	}
	if len(want) > 0 {
		if runs := collect(func(m model.RunGapMessage) bool {
			if _, failed := covered[m.ID]; failed {
				return false
			}
			_, ok := want[m.ID]
			return ok
		}); len(runs) > 0 {
			return runs
		}
	}
	if len(covered) > 0 {
		if runs := collect(func(m model.RunGapMessage) bool {
			_, failed := covered[m.ID]
			return !failed
		}); len(runs) > 0 {
			return runs
		}
	}
	return [][]model.RunGapMessage{allChunkMsgs}
}

func sortChunkFailureEntries(allChunkMsgs []model.RunGapMessage, failedChunks []MapFailedChunk, gapObs []model.RunGapObservation) {
	if len(allChunkMsgs) == 0 || (len(failedChunks) <= 1 && len(gapObs) <= 1) {
		return
	}
	msgPos := make(map[string]int, len(allChunkMsgs))
	for idx, m := range allChunkMsgs {
		if m.ID != "" {
			msgPos[m.ID] = idx
		}
	}
	posOf := func(startID string, msgs []model.RunGapMessage) int {
		if p, ok := msgPos[startID]; ok {
			return p
		}
		if len(msgs) > 0 {
			if p, ok := msgPos[msgs[0].ID]; ok {
				return p
			}
		}
		return len(allChunkMsgs)
	}
	if len(failedChunks) > 1 {
		slices.SortStableFunc(failedChunks, func(a, b MapFailedChunk) int {
			return cmp.Compare(posOf(a.StartMsgID, nil), posOf(b.StartMsgID, nil))
		})
	}
	if len(gapObs) > 1 {
		slices.SortStableFunc(gapObs, func(a, b model.RunGapObservation) int {
			return cmp.Compare(posOf(a.Gap.StartMsgID, a.Messages), posOf(b.Gap.StartMsgID, b.Messages))
		})
	}
}

func gapBoundsFromMessages(msgs []model.RunGapMessage, fallbackStart, fallbackEnd, fallbackStartID, fallbackEndID string) (string, string, string, string) {
	if len(msgs) == 0 {
		return fallbackStart, fallbackEnd, fallbackStartID, fallbackEndID
	}
	first, last := msgs[0], msgs[len(msgs)-1]
	return first.Time.UTC().Format(time.RFC3339Nano), last.Time.UTC().Format(time.RFC3339Nano), first.ID, last.ID
}

type fieldStatAccum struct {
	filled        int
	total         int
	unmatched     int
	coerced       int
	convergedFrom int
	addedOptions  []string
	rawLabels     map[string]int
	options       map[string]int
}

type sampleRowEntry struct {
	rowID    base.WorkspaceRowID
	row      map[string]jsontext.Value
	contacts map[string]contactProfile
}

type rowSelectStageAState struct {
	rawNew    []string
	coerced   int
	unmatched int
}

type tableWriteState struct {
	tbl                    *resolvedTableInfo
	matchFields            []string
	matchFieldIDs          []base.WorkspaceFieldID
	participantCountFields map[string]bool
	updateOnly             bool
	existingByURI          map[string]base.WorkspaceRowID
	existingByMatchKey     map[string]bool
	insertedRows           int
	updatedRows            int
	skippedUnmatched       int
	droppedItems           int
	totalItems             int
	sampleItems            []jsontext.Value
	sampleEntries          []sampleRowEntry
	fieldStats             map[string]*fieldStatAccum
	pendingRawLabels       map[base.WorkspaceRowID]map[string][]string
	pendingRowOrder        []base.WorkspaceRowID
	pendingRowSeen         map[base.WorkspaceRowID]bool
	stageASelectValues     map[base.WorkspaceRowID]map[string][]string
	stageASelectUnmatched  map[base.WorkspaceRowID]map[string]int
	stageASelectMeta       map[base.WorkspaceRowID]map[string]rowSelectStageAState
	consolidationApplied   bool
	consolidationDegraded  bool
	endTime                time.Time
}

func newTableWriteState(tbl *resolvedTableInfo, matchFields []string, matchFieldIDs []base.WorkspaceFieldID, updateOnly bool, endTime time.Time) *tableWriteState {
	return &tableWriteState{
		tbl:                   tbl,
		matchFields:           matchFields,
		matchFieldIDs:         matchFieldIDs,
		updateOnly:            updateOnly,
		existingByURI:         map[string]base.WorkspaceRowID{},
		existingByMatchKey:    map[string]bool{},
		fieldStats:            map[string]*fieldStatAccum{},
		pendingRawLabels:      map[base.WorkspaceRowID]map[string][]string{},
		pendingRowSeen:        map[base.WorkspaceRowID]bool{},
		stageASelectValues:    map[base.WorkspaceRowID]map[string][]string{},
		stageASelectUnmatched: map[base.WorkspaceRowID]map[string]int{},
		stageASelectMeta:      map[base.WorkspaceRowID]map[string]rowSelectStageAState{},
		endTime:               endTime,
	}
}

func (st *tableWriteState) setParticipantCountFields(fields []string) {
	if st == nil || len(fields) == 0 {
		return
	}
	st.participantCountFields = make(map[string]bool, len(fields))
	for _, f := range fields {
		st.participantCountFields[f] = true
	}
}

func hasAnyNonSetIdentityValue(tbl *resolvedTableInfo, values map[string]jsontext.Value) bool {
	if tbl == nil || len(values) == 0 {
		return false
	}
	for _, f := range tbl.identityFields {
		if tbl.setFieldIDs[f.ID] {
			continue
		}
		if val, ok := values[f.Name]; ok && isNonEmptyTableValue(val) {
			return true
		}
	}
	return false
}

func isZeroJSONNumber(val jsontext.Value) bool {
	if len(val) == 0 || val.Kind() == 'n' {
		return false
	}
	var n float64
	return json.Unmarshal(val, &n) == nil && n == 0
}

func stripFallbackParticipantCountValues(st *tableWriteState, values map[string]jsontext.Value, isFallback bool) map[string]jsontext.Value {
	if st == nil || len(st.participantCountFields) == 0 || len(values) == 0 {
		return values
	}
	hasIdentity := hasAnyNonSetIdentityValue(st.tbl, values)
	var cleaned map[string]jsontext.Value
	for pcField := range st.participantCountFields {
		val, ok := values[pcField]
		if !ok {
			continue
		}
		if isFallback || !hasIdentity || isZeroJSONNumber(val) {
			if cleaned == nil {
				cleaned = maps.Clone(values)
			}
			delete(cleaned, pcField)
		}
	}
	if cleaned != nil {
		return cleaned
	}
	return values
}

func needsFallbackParticipantStrip(st *tableWriteState, values map[string]jsontext.Value, isFallback bool) bool {
	if st == nil || len(st.participantCountFields) == 0 || len(values) == 0 {
		return false
	}
	hasIdentity := hasAnyNonSetIdentityValue(st.tbl, values)
	for pcField := range st.participantCountFields {
		val, ok := values[pcField]
		if !ok {
			continue
		}
		if isFallback || !hasIdentity || isZeroJSONNumber(val) {
			return true
		}
	}
	return false
}

func normalizeMatchCellKey(f model.TableFieldInfo, raw jsontext.Value) (string, bool) {
	if len(raw) == 0 || raw.Kind() == 'n' {
		return "", false
	}
	switch f.Kind {
	case "number":
		var n float64
		if json.Unmarshal(raw, &n) == nil {
			return strconv.FormatFloat(n, 'g', -1, 64), true
		}
		return "", false
	case "checkbox":
		var b bool
		if json.Unmarshal(raw, &b) == nil {
			if b {
				return "true", true
			}
			return "false", true
		}
		return "", false
	case "select":
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return "", false
		}
		trimmed := strings.TrimSpace(s)
		if trimmed == "" {
			return "", false
		}
		lower := strings.ToLower(trimmed)
		for _, opt := range f.Config.Options {
			if string(opt.ID) == trimmed || strings.ToLower(strings.TrimSpace(opt.Name)) == lower {
				return string(opt.ID), true
			}
		}
		return lower, true
	case "message":
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return "", false
		}
		trimmed := strings.TrimSpace(s)
		if trimmed == "" {
			return "", false
		}
		if ref, err := uri.ParseMessageURI(trimmed); err == nil {
			return uri.FormatMessageURI(ref.ChannelID, ref.SessionID, ref.MessageID), true
		}
		return trimmed, true
	case "identity":
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return "", false
		}
		trimmed := strings.TrimSpace(s)
		if trimmed == "" {
			return "", false
		}
		if canonical, _, err := uri.NormalizeIdentityURI(trimmed); err == nil {
			return canonical, true
		}
		return trimmed, true
	case "session":
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return "", false
		}
		trimmed := strings.TrimSpace(s)
		if trimmed == "" {
			return "", false
		}
		if ref, err := uri.ParseSessionURI(trimmed); err == nil {
			return uri.FormatSessionURI(ref.ChannelID, ref.SessionID), true
		}
		return trimmed, true
	case "date":
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return "", false
		}
		trimmed := strings.TrimSpace(s)
		if trimmed == "" {
			return "", false
		}
		if f.Config.WithTime {
			if t, err := time.Parse(time.RFC3339Nano, trimmed); err == nil {
				return t.UTC().Format(time.RFC3339Nano), true
			}
		}
		return trimmed, true
	default:
		if raw.Kind() == '"' {
			var s string
			if json.Unmarshal(raw, &s) == nil {
				trimmed := strings.TrimSpace(s)
				if trimmed == "" {
					return "", false
				}
				return trimmed, true
			}
		}
		trimmed := strings.TrimSpace(string(raw))
		if trimmed == "" {
			return "", false
		}
		return trimmed, true
	}
}

func buildMatchKeyFromRowValues(tbl *resolvedTableInfo, matchFields []string, values map[string]jsontext.Value, byFieldID bool) (string, bool) {
	if tbl == nil || len(matchFields) == 0 || len(values) == 0 {
		return "", false
	}
	parts := make([]string, len(matchFields))
	for i, ref := range matchFields {
		f, ok := resolveTableField(tbl, ref)
		if !ok {
			return "", false
		}
		lookupKey := f.Name
		if byFieldID {
			lookupKey = string(f.ID)
		}
		rawVal, present := values[lookupKey]
		if !present {
			return "", false
		}
		norm, valid := normalizeMatchCellKey(f, rawVal)
		if !valid {
			return "", false
		}
		parts[i] = norm
	}
	encoded, err := json.Marshal(parts)
	if err != nil {
		return "", false
	}
	return string(encoded), true
}

func (s *Service) lookupExistingMatchKeys(ctx context.Context, st *tableWriteState, tuples []map[string]jsontext.Value) error {
	if st == nil || st.tbl == nil || len(st.matchFields) == 0 || len(tuples) == 0 {
		return nil
	}
	matchInfos := make([]model.TableFieldInfo, 0, len(st.matchFields))
	fieldIDs := make([]string, 0, len(st.matchFields))
	for _, ref := range st.matchFields {
		f, ok := resolveTableField(st.tbl, ref)
		if !ok {
			return nil
		}
		matchInfos = append(matchInfos, f)
		fieldIDs = append(fieldIDs, string(f.ID))
	}

	var unknown []map[string]jsontext.Value
	seenUnknown := map[string]bool{}
	for _, vals := range tuples {
		mk, ok := buildMatchKeyFromRowValues(st.tbl, st.matchFields, vals, false)
		if !ok || st.existingByMatchKey[mk] || seenUnknown[mk] {
			continue
		}
		seenUnknown[mk] = true
		unknown = append(unknown, vals)
	}
	if len(unknown) == 0 {
		return nil
	}

	queryFilter := func(filter any) error {
		after := ""
		seenCursors := map[string]bool{}
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			req := map[string]any{
				"fields": fieldIDs,
				"filter": filter,
				"limit":  500,
				"keys":   "id",
				"refs":   false,
			}
			if after != "" {
				req["after"] = after
			}
			body, err := json.Marshal(req)
			if err != nil {
				return err
			}
			page, err := s.workspace.Rows(ctx, st.tbl.target, body)
			if err != nil {
				return err
			}
			for _, row := range page.Items {
				if mk, ok := buildMatchKeyFromRowValues(st.tbl, st.matchFields, row.Values, true); ok {
					st.existingByMatchKey[mk] = true
				}
			}
			if !page.Pagination.HasMoreAfter || page.Pagination.AfterCursor == "" || seenCursors[page.Pagination.AfterCursor] {
				break
			}
			seenCursors[page.Pagination.AfterCursor] = true
			after = page.Pagination.AfterCursor
		}
		return nil
	}

	if len(matchInfos) == 1 {
		f := matchInfos[0]
		for chunk := range slices.Chunk(unknown, 100) {
			vals := make([]jsontext.Value, 0, len(chunk))
			for _, rowVals := range chunk {
				vals = append(vals, rowVals[f.Name])
			}
			if err := queryFilter(map[string]any{
				"op":     "in",
				"field":  string(f.ID),
				"values": vals,
			}); err != nil {
				return err
			}
		}
		return nil
	}

	batchSize := max(1, 80/(1+len(matchInfos)))
	for chunk := range slices.Chunk(unknown, batchSize) {
		orArgs := make([]any, 0, len(chunk))
		for _, rowVals := range chunk {
			andArgs := make([]any, 0, len(matchInfos))
			for _, f := range matchInfos {
				andArgs = append(andArgs, map[string]any{
					"op":    "eq",
					"field": string(f.ID),
					"value": rowVals[f.Name],
				})
			}
			orArgs = append(orArgs, map[string]any{
				"op":   "and",
				"args": andArgs,
			})
		}
		var filter any
		if len(orArgs) == 1 {
			filter = orArgs[0]
		} else {
			filter = map[string]any{
				"op":   "or",
				"args": orArgs,
			}
		}
		if err := queryFilter(filter); err != nil {
			return err
		}
	}
	return nil
}

func isNonEmptyTableValue(val jsontext.Value) bool {
	return len(val) > 0 && val.Kind() != 'n' && string(val) != `""` && string(val) != `[]`
}

func (st *tableWriteState) clearRowFieldPending(rowID base.WorkspaceRowID, field string) {
	if rowID == "" {
		return
	}
	if byField, ok := st.stageASelectMeta[rowID]; ok {
		if prev, hasPrev := byField[field]; hasPrev {
			if acc := st.fieldStats[field]; acc != nil {
				acc.coerced = max(0, acc.coerced-prev.coerced)
				acc.unmatched = max(0, acc.unmatched-prev.unmatched)
				for _, lbl := range prev.rawNew {
					if acc.rawLabels[lbl] > 1 {
						acc.rawLabels[lbl]--
					} else {
						delete(acc.rawLabels, lbl)
					}
				}
			}
			delete(byField, field)
			if len(byField) == 0 {
				delete(st.stageASelectMeta, rowID)
			}
		}
	}
	if pendingFields, ok := st.pendingRawLabels[rowID]; ok {
		delete(pendingFields, field)
		if len(pendingFields) == 0 {
			delete(st.pendingRawLabels, rowID)
		}
	}
	if unmFields, ok := st.stageASelectUnmatched[rowID]; ok {
		delete(unmFields, field)
		if len(unmFields) == 0 {
			delete(st.stageASelectUnmatched, rowID)
		}
	}
}

func (st *tableWriteState) ensureStat(fieldName string) *fieldStatAccum {
	acc, ok := st.fieldStats[fieldName]
	if !ok {
		acc = &fieldStatAccum{}
		st.fieldStats[fieldName] = acc
	}
	return acc
}

func topHistogram(counts map[string]int, limit int) map[string]int {
	if len(counts) == 0 {
		return nil
	}
	type pair struct {
		k string
		n int
	}
	pairs := make([]pair, 0, len(counts))
	for k, n := range counts {
		if n > 0 {
			pairs = append(pairs, pair{k: k, n: n})
		}
	}
	if len(pairs) == 0 {
		return nil
	}
	slices.SortFunc(pairs, func(a, b pair) int {
		if a.n != b.n {
			return cmp.Compare(b.n, a.n)
		}
		return cmp.Compare(a.k, b.k)
	})
	if len(pairs) > limit {
		pairs = pairs[:limit]
	}
	top := make(map[string]int, len(pairs))
	for _, p := range pairs {
		top[p.k] = p.n
	}
	return top
}

func (st *tableWriteState) buildFieldStats() map[string]model.AnalyzeMapFieldStat {
	if len(st.fieldStats) == 0 {
		return nil
	}
	out := make(map[string]model.AnalyzeMapFieldStat, len(st.fieldStats))
	for name, acc := range st.fieldStats {
		stat := model.AnalyzeMapFieldStat{
			Filled:        acc.filled,
			Total:         acc.total,
			Unmatched:     acc.unmatched,
			Coerced:       acc.coerced,
			ConvergedFrom: acc.convergedFrom,
			AddedOptions:  slices.Clone(acc.addedOptions),
			Options:       topHistogram(acc.options, maxFieldStatOptions),
		}
		if (!st.consolidationApplied || st.consolidationDegraded) && len(acc.rawLabels) > 0 {
			stat.RawLabels = topHistogram(acc.rawLabels, maxFieldStatOptions)
		}
		out[name] = stat
	}
	return out
}

func (st *tableWriteState) hasPendingRawLabels() bool {
	if len(st.pendingRawLabels) == 0 {
		return false
	}
	for _, acc := range st.fieldStats {
		if len(acc.rawLabels) > 0 {
			return true
		}
	}
	return false
}

func (st *tableWriteState) recordRowStats(row map[string]jsontext.Value) {
	if st.tbl == nil {
		return
	}
	for _, f := range st.tbl.fields {
		if !f.Writable || (st.tbl.messageField != nil && f.ID == st.tbl.messageField.ID) {
			continue
		}
		acc := st.ensureStat(f.Name)
		acc.total++
		val, ok := row[f.Name]
		if !ok || len(val) == 0 || val.Kind() == 'n' || string(val) == `""` || string(val) == `[]` {
			continue
		}
		acc.filled++
		if f.Kind == "select" || f.Kind == "multiSelect" {
			if acc.options == nil {
				acc.options = map[string]int{}
			}
			for _, v := range DecodeStringOrSlice(val) {
				if trimmed := strings.TrimSpace(v); trimmed != "" {
					acc.options[trimmed]++
				}
			}
		}
	}
}

func sanitizeSelectLabel(raw string) (string, bool) {
	if strings.ContainsAny(raw, "\r\n") {
		return "", false
	}
	cleaned := strings.Join(strings.Fields(strings.TrimSpace(raw)), " ")
	if cleaned == "" {
		return "", false
	}
	if utf8.RuneCountInString(cleaned) > maxSelectLabelRunes {
		return "", false
	}
	for _, r := range cleaned {
		if r < 0x20 || r == 0x7f {
			return "", false
		}
	}
	return cleaned, true
}

func findFallbackOption(f model.TableFieldInfo) string {
	for _, opt := range f.Config.Options {
		optLower := strings.ToLower(strings.TrimSpace(opt.Name))
		if optLower == "\u5176\u4ed6" || optLower == "other" {
			return opt.Name
		}
	}
	return ""
}

func matchExistingSelectOption(f model.TableFieldInfo, raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", false
	}
	lower := strings.ToLower(trimmed)
	for _, opt := range f.Config.Options {
		if string(opt.ID) == trimmed || strings.ToLower(strings.TrimSpace(opt.Name)) == lower {
			return opt.Name, true
		}
	}
	return "", false
}

type projectedSelectMeta struct {
	coerced   map[string]int
	unmatched map[string]int
	rawNew    map[string][]string // fieldName -> unmatched valid raw labels emitted by this item
	pending   map[string][]string // fieldName -> full ordered label slice for Stage B rewrite
}

func (m *projectedSelectMeta) addCoerced(field string) {
	if m.coerced == nil {
		m.coerced = map[string]int{}
	}
	m.coerced[field]++
}

func (m *projectedSelectMeta) addUnmatched(field string) {
	if m.unmatched == nil {
		m.unmatched = map[string]int{}
	}
	m.unmatched[field]++
}

func (m *projectedSelectMeta) addRawNew(field, label string) {
	if m.rawNew == nil {
		m.rawNew = map[string][]string{}
	}
	m.rawNew[field] = append(m.rawNew[field], label)
}

func (m *projectedSelectMeta) setPending(field string, labels []string) {
	if m.pending == nil {
		m.pending = map[string][]string{}
	}
	m.pending[field] = labels
}

func mergeProjectedSelectMeta(dst, src *projectedSelectMeta, srcValues map[string]jsontext.Value) {
	if dst == nil {
		return
	}
	fields := map[string]struct{}{}
	for k := range dst.coerced {
		fields[k] = struct{}{}
	}
	for k := range dst.unmatched {
		fields[k] = struct{}{}
	}
	for k := range dst.rawNew {
		fields[k] = struct{}{}
	}
	for k := range dst.pending {
		fields[k] = struct{}{}
	}
	if src != nil {
		for k := range src.coerced {
			fields[k] = struct{}{}
		}
		for k := range src.unmatched {
			fields[k] = struct{}{}
		}
		for k := range src.rawNew {
			fields[k] = struct{}{}
		}
		for k := range src.pending {
			fields[k] = struct{}{}
		}
	}
	for k := range fields {
		srcHasVal := isNonEmptyTableValue(srcValues[k])
		var srcPending, srcRawNew []string
		var srcCoerced, srcUnmatched int
		if src != nil {
			srcPending = src.pending[k]
			srcRawNew = src.rawNew[k]
			srcCoerced = src.coerced[k]
			srcUnmatched = src.unmatched[k]
		}
		if srcHasVal || len(srcPending) > 0 {
			if srcCoerced > 0 {
				if dst.coerced == nil {
					dst.coerced = map[string]int{}
				}
				dst.coerced[k] = srcCoerced
			} else {
				delete(dst.coerced, k)
			}
			if srcUnmatched > 0 {
				if dst.unmatched == nil {
					dst.unmatched = map[string]int{}
				}
				dst.unmatched[k] = srcUnmatched
			} else {
				delete(dst.unmatched, k)
			}
			if len(srcRawNew) > 0 {
				if dst.rawNew == nil {
					dst.rawNew = map[string][]string{}
				}
				dst.rawNew[k] = slices.Clone(srcRawNew)
			} else {
				delete(dst.rawNew, k)
			}
			if len(srcPending) > 0 {
				if dst.pending == nil {
					dst.pending = map[string][]string{}
				}
				dst.pending[k] = slices.Clone(srcPending)
			} else {
				delete(dst.pending, k)
			}
			continue
		}
		if srcCoerced > 0 {
			if dst.coerced == nil {
				dst.coerced = map[string]int{}
			}
			dst.coerced[k] += srcCoerced
		}
		if srcUnmatched > 0 {
			if dst.unmatched == nil {
				dst.unmatched = map[string]int{}
			}
			dst.unmatched[k] += srcUnmatched
		}
		if len(srcRawNew) > 0 {
			if dst.rawNew == nil {
				dst.rawNew = map[string][]string{}
			}
			dst.rawNew[k] = append(dst.rawNew[k], srcRawNew...)
		}
	}
}

func projectItemToTableRowWithOptions(
	item map[string]jsontext.Value,
	channelID base.ChannelID,
	tbl *resolvedTableInfo,
) (map[string]jsontext.Value, string, projectedSelectMeta) {
	row := map[string]jsontext.Value{}
	var selMeta projectedSelectMeta
	readMsgCandidate := func(v jsontext.Value) string {
		if v.Kind() == '"' {
			var s string
			if json.Unmarshal(v, &s) == nil {
				return strings.TrimSpace(s)
			}
		}
		if v.Kind() == '[' {
			for _, s := range DecodeStringOrSlice(v) {
				trimmed := strings.TrimSpace(s)
				if trimmed == "" {
					continue
				}
				if tbl.messageField != nil && tbl.messageField.Kind == "message" {
					if _, err := uri.ParseMessageURI(trimmed); err != nil {
						continue
					}
				}
				return trimmed
			}
		}
		return ""
	}
	var msgURI string
	if tbl.messageField != nil {
		for k, v := range item {
			if k == tbl.messageField.Name || strings.EqualFold(k, tbl.messageField.Name) || k == string(tbl.messageField.ID) {
				if cand := readMsgCandidate(v); cand != "" {
					msgURI = cand
					break
				}
			}
		}
	}
	if msgURI == "" && canFallbackMessageKey(tbl) {
		if rawMsg, ok := item["message"]; ok {
			msgURI = readMsgCandidate(rawMsg)
		}
	}
	if msgURI == "" && canUseLegacyMessageAnchorAlias(tbl) {
		if rawMsg, ok := item["messageAnchor"]; ok {
			msgURI = readMsgCandidate(rawMsg)
		}
	}
	if msgURI != "" {
		if ref, err := uri.ParseMessageURI(msgURI); err == nil {
			msgURI = uri.FormatMessageURI(ref.ChannelID, ref.SessionID, ref.MessageID)
		} else if tbl.messageField != nil && tbl.messageField.Kind == "message" {
			msgURI = ""
		}
	}

	for key, val := range item {
		f, ok := tbl.byExactName[key]
		if !ok {
			f, ok = tbl.byLowerName[strings.ToLower(key)]
		}
		if !ok {
			f, ok = tbl.byID[key]
		}
		if !ok || !f.Writable {
			continue
		}
		isExtraMsg := tbl.extraMessageFieldIDs[f.ID]
		if val.Kind() == 'n' && !isExtraMsg {
			continue
		}
		if tbl.messageField != nil && f.ID == tbl.messageField.ID {
			if f.Config.Multiple {
				coerced, keep := coerceTableCellValue(f, channelID, val, false)
				if keep {
					row[f.Name] = coerced
				}
				continue
			}
			if msgURI == "" {
				continue
			}
			row[f.Name], _ = json.Marshal(msgURI)
			continue
		}
		coerced, keep := coerceTableCellValue(f, channelID, val, isExtraMsg)
		if !keep {
			continue
		}
		if f.Kind == "select" || f.Kind == "multiSelect" {
			fb := findFallbackOption(f)
			if f.Kind == "select" {
				var s string
				if json.Unmarshal(coerced, &s) == nil {
					if strings.TrimSpace(s) == "" {
						continue
					}
					if matched, ok := matchExistingSelectOption(f, s); ok {
						row[f.Name], _ = json.Marshal(matched)
						continue
					}
					selMeta.addCoerced(f.Name)
					if cleaned, valid := sanitizeSelectLabel(s); valid {
						selMeta.addRawNew(f.Name, cleaned)
						selMeta.setPending(f.Name, []string{cleaned})
					}
					if fb != "" {
						row[f.Name], _ = json.Marshal(fb)
					} else {
						selMeta.addUnmatched(f.Name)
					}
				}
				continue
			}
			var list []string
			if json.Unmarshal(coerced, &list) == nil {
				kept := make([]string, 0, len(list))
				seenKept := map[string]bool{}
				fullOrdered := make([]string, 0, len(list))
				seenFull := map[string]bool{}
				hasNewValid := false
				for _, entry := range list {
					if strings.TrimSpace(entry) == "" {
						continue
					}
					if matched, ok := matchExistingSelectOption(f, entry); ok {
						if !seenKept[matched] {
							seenKept[matched] = true
							kept = append(kept, matched)
						}
						if !seenFull[matched] {
							seenFull[matched] = true
							fullOrdered = append(fullOrdered, matched)
						}
						continue
					}
					selMeta.addCoerced(f.Name)
					if cleaned, valid := sanitizeSelectLabel(entry); valid {
						hasNewValid = true
						if !seenFull[cleaned] {
							seenFull[cleaned] = true
							fullOrdered = append(fullOrdered, cleaned)
							selMeta.addRawNew(f.Name, cleaned)
						}
						if fb != "" {
							if !seenKept[fb] {
								seenKept[fb] = true
								kept = append(kept, fb)
							}
						} else {
							selMeta.addUnmatched(f.Name)
						}
					} else {
						if fb != "" {
							if !seenKept[fb] {
								seenKept[fb] = true
								kept = append(kept, fb)
							}
							if !seenFull[fb] {
								seenFull[fb] = true
								fullOrdered = append(fullOrdered, fb)
							}
						} else {
							selMeta.addUnmatched(f.Name)
						}
					}
				}
				if len(kept) > 0 {
					row[f.Name], _ = json.Marshal(kept)
				}
				if hasNewValid && len(fullOrdered) > 0 {
					selMeta.setPending(f.Name, fullOrdered)
				}
			}
			continue
		}
		row[f.Name] = coerced
	}
	return row, msgURI, selMeta
}

func countProjectableItems(items []map[string]jsontext.Value, channelID base.ChannelID, tbl *resolvedTableInfo) int {
	if tbl == nil {
		return len(items)
	}
	count := 0
	for _, item := range items {
		rowMap, _, _ := projectItemToTableRowWithOptions(item, channelID, tbl)
		if len(rowMap) > 0 {
			count++
		}
	}
	return count
}

func (s *Service) commitTableItems(
	ctx context.Context,
	st *tableWriteState,
	channelID base.ChannelID,
	items []map[string]jsontext.Value,
	contacts map[string]contactProfile,
) error {
	return s.commitTableItemsWithFallback(ctx, st, channelID, items, nil, contacts)
}

func (s *Service) commitTableItemsWithFallback(
	ctx context.Context,
	st *tableWriteState,
	channelID base.ChannelID,
	items []map[string]jsontext.Value,
	fallbackPCMask []bool,
	contacts map[string]contactProfile,
) error {
	if len(items) == 0 || st == nil || st.tbl == nil {
		return nil
	}
	commitCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), commitWriteTimeout)
	defer cancel()

	type projectedRow struct {
		values     map[string]jsontext.Value
		msgURI     string
		selMeta    projectedSelectMeta
		fallbackPC bool
	}
	projected := make([]projectedRow, 0, len(items))
	for i, item := range items {
		rowMap, msgURI, selMeta := projectItemToTableRowWithOptions(item, channelID, st.tbl)
		if len(rowMap) == 0 {
			st.droppedItems++
			continue
		}
		isFallback := i < len(fallbackPCMask) && fallbackPCMask[i]
		projected = append(projected, projectedRow{values: rowMap, msgURI: msgURI, selMeta: selMeta, fallbackPC: isFallback})
	}
	if len(projected) == 0 {
		return nil
	}

	recordCommittedSample := func(rowID base.WorkspaceRowID, row map[string]jsontext.Value, selMeta projectedSelectMeta) {
		st.totalItems++
		st.recordRowStats(row)
		if rowID == "" {
			for field, n := range selMeta.coerced {
				st.ensureStat(field).coerced += n
			}
			for field, n := range selMeta.unmatched {
				st.ensureStat(field).unmatched += n
			}
			for field, labels := range selMeta.rawNew {
				acc := st.ensureStat(field)
				if acc.rawLabels == nil {
					acc.rawLabels = map[string]int{}
				}
				for _, lbl := range labels {
					acc.rawLabels[lbl]++
				}
			}
		} else {
			for _, f := range st.tbl.fields {
				if !f.Writable || (f.Kind != "select" && f.Kind != "multiSelect") {
					continue
				}
				field := f.Name
				val, hasVal := row[field]
				hasNonEmptyVal := hasVal && isNonEmptyTableValue(val)
				pendingLabels := selMeta.pending[field]
				hasPending := len(pendingLabels) > 0
				coercedN := selMeta.coerced[field]
				unmatchedN := selMeta.unmatched[field]
				rawNewLabels := selMeta.rawNew[field]

				if hasNonEmptyVal || hasPending {
					st.clearRowFieldPending(rowID, field)
					if hasNonEmptyVal {
						if st.stageASelectValues[rowID] == nil {
							st.stageASelectValues[rowID] = map[string][]string{}
						}
						st.stageASelectValues[rowID][field] = DecodeStringOrSlice(val)
					}
					if hasPending {
						if st.pendingRawLabels[rowID] == nil {
							st.pendingRawLabels[rowID] = map[string][]string{}
						}
						if !st.pendingRowSeen[rowID] {
							st.pendingRowSeen[rowID] = true
							st.pendingRowOrder = append(st.pendingRowOrder, rowID)
						}
						st.pendingRawLabels[rowID][field] = slices.Clone(pendingLabels)
						if unmatchedN > 0 {
							if st.stageASelectUnmatched[rowID] == nil {
								st.stageASelectUnmatched[rowID] = map[string]int{}
							}
							st.stageASelectUnmatched[rowID][field] = unmatchedN
						}
					}
					if coercedN > 0 || unmatchedN > 0 || len(rawNewLabels) > 0 {
						if st.stageASelectMeta[rowID] == nil {
							st.stageASelectMeta[rowID] = map[string]rowSelectStageAState{}
						}
						st.stageASelectMeta[rowID][field] = rowSelectStageAState{
							rawNew:    slices.Clone(rawNewLabels),
							coerced:   coercedN,
							unmatched: unmatchedN,
						}
					}
				} else if coercedN > 0 || unmatchedN > 0 || len(rawNewLabels) > 0 {
					if st.stageASelectMeta[rowID] == nil {
						st.stageASelectMeta[rowID] = map[string]rowSelectStageAState{}
					}
					prev := st.stageASelectMeta[rowID][field]
					prev.coerced += coercedN
					prev.unmatched += unmatchedN
					prev.rawNew = append(prev.rawNew, rawNewLabels...)
					st.stageASelectMeta[rowID][field] = prev
				}

				if coercedN > 0 {
					st.ensureStat(field).coerced += coercedN
				}
				if unmatchedN > 0 {
					st.ensureStat(field).unmatched += unmatchedN
				}
				if len(rawNewLabels) > 0 {
					acc := st.ensureStat(field)
					if acc.rawLabels == nil {
						acc.rawLabels = map[string]int{}
					}
					for _, lbl := range rawNewLabels {
						acc.rawLabels[lbl]++
					}
				}
			}
		}
		if len(st.sampleItems) < maxSampleItems {
			rowCopy := maps.Clone(row)
			if raw, err := json.Marshal(compactSampleItem(rowCopy, contacts, st.tbl)); err == nil {
				st.sampleItems = append(st.sampleItems, raw)
				st.sampleEntries = append(st.sampleEntries, sampleRowEntry{
					rowID:    rowID,
					row:      rowCopy,
					contacts: contacts,
				})
			}
		}
	}

	type rowUpdate struct {
		Row base.WorkspaceRowID       `json:"row"`
		Set map[string]jsontext.Value `json:"set"`
	}

	if len(st.matchFields) > 0 {
		if st.updateOnly {
			// Update-Only targeted backfill with match: delegate directly to set-based matchMode="update_only".
			var validProjected []projectedRow
			for _, pr := range projected {
				if hasAllMatchValues(st.tbl, st.matchFields, pr.values) {
					validProjected = append(validProjected, pr)
				} else {
					st.skippedUnmatched++
				}
			}
			for batch := range slices.Chunk(validProjected, tableWriteBatchSize) {
				rowsToWrite := make([]map[string]jsontext.Value, len(batch))
				for i, pr := range batch {
					rowsToWrite[i] = stripFallbackParticipantCountValues(st, pr.values, pr.fallbackPC)
				}
				reqID := uuid.NewV7().String()
				body, err := json.Marshal(map[string]any{
					"rows":          rowsToWrite,
					"match":         st.matchFields,
					"matchMode":     "update_only",
					"createOptions": false,
					"requestID":     reqID,
				})
				if err != nil {
					return err
				}
				receipt, err := s.workspace.Insert(commitCtx, st.tbl.target, body, "")
				if err != nil {
					return err
				}
				if err := checkTableWriteReceipt("upsert", receipt); err != nil {
					return err
				}
				for i, it := range receipt.Items {
					if it.RowID == "" {
						st.skippedUnmatched++
						continue
					}
					if it.Status == "applied" || it.Status == "unchanged" {
						st.updatedRows++
						if i < len(batch) {
							recordCommittedSample(it.RowID, rowsToWrite[i], batch[i].selMeta)
						}
					}
				}
			}
			return nil
		}

		if len(st.participantCountFields) > 0 {
			var lookupTuples []map[string]jsontext.Value
			for _, pr := range projected {
				if needsFallbackParticipantStrip(st, pr.values, pr.fallbackPC) && hasAllMatchValues(st.tbl, st.matchFields, pr.values) {
					lookupTuples = append(lookupTuples, pr.values)
				}
			}
			if len(lookupTuples) > 0 {
				if err := s.lookupExistingMatchKeys(commitCtx, st, lookupTuples); err != nil {
					return err
				}
			}
		}

		seenInBatch := map[string]bool{}
		for batch := range slices.Chunk(projected, tableWriteBatchSize) {
			rowsToWrite := make([]map[string]jsontext.Value, len(batch))
			batchMatchKeys := make([]string, len(batch))
			for i, pr := range batch {
				rowVals := pr.values
				if len(st.participantCountFields) > 0 {
					if mk, hasMK := buildMatchKeyFromRowValues(st.tbl, st.matchFields, pr.values, false); hasMK {
						batchMatchKeys[i] = mk
						if st.existingByMatchKey[mk] || seenInBatch[mk] {
							rowVals = stripFallbackParticipantCountValues(st, pr.values, pr.fallbackPC)
						}
						seenInBatch[mk] = true
					}
				}
				rowsToWrite[i] = rowVals
			}
			reqID := uuid.NewV7().String()
			body, err := json.Marshal(map[string]any{
				"rows":          rowsToWrite,
				"match":         st.matchFields,
				"createOptions": false,
				"requestID":     reqID,
			})
			if err != nil {
				return err
			}
			receipt, err := s.workspace.Insert(commitCtx, st.tbl.target, body, "")
			if err != nil {
				return err
			}
			if err := checkTableWriteReceipt("upsert", receipt); err != nil {
				return err
			}
			for _, it := range receipt.Items {
				switch it.Action {
				case "update":
					if it.Status == "applied" || it.Status == "unchanged" {
						st.updatedRows++
					}
				default:
					if it.Status == "applied" {
						st.insertedRows++
					}
				}
			}
			for i, pr := range batch {
				if batchMatchKeys[i] != "" {
					st.existingByMatchKey[batchMatchKeys[i]] = true
				}
				var rowID base.WorkspaceRowID
				if i < len(receipt.Items) {
					rowID = receipt.Items[i].RowID
				}
				recordCommittedSample(rowID, rowsToWrite[i], pr.selMeta)
			}
		}
		return nil
	}

	if st.tbl.messageField != nil {
		var unknownURIs []string
		seenUnknown := map[string]bool{}
		for _, pr := range projected {
			if pr.msgURI == "" {
				continue
			}
			if _, known := st.existingByURI[pr.msgURI]; known || seenUnknown[pr.msgURI] {
				continue
			}
			seenUnknown[pr.msgURI] = true
			unknownURIs = append(unknownURIs, pr.msgURI)
		}
		if len(unknownURIs) > 0 {
			if err := s.lookupMessageAnchorsByURIs(commitCtx, st.tbl, unknownURIs, st.existingByURI); err != nil {
				return err
			}
		}
	}
	var inserts []projectedRow
	pendingInsertIdx := map[string]int{}
	updatesByRow := map[base.WorkspaceRowID]*projectedRow{}
	var updateOrder []base.WorkspaceRowID

	for _, pr := range projected {
		if pr.msgURI != "" {
			if existingRowID, ok := st.existingByURI[pr.msgURI]; ok {
				updateVals := stripFallbackParticipantCountValues(st, pr.values, pr.fallbackPC)
				if cur, exists := updatesByRow[existingRowID]; exists {
					maps.Copy(cur.values, updateVals)
					mergeProjectedSelectMeta(&cur.selMeta, &pr.selMeta, updateVals)
				} else {
					prCopy := projectedRow{values: maps.Clone(updateVals), msgURI: pr.msgURI, selMeta: pr.selMeta}
					updatesByRow[existingRowID] = &prCopy
					updateOrder = append(updateOrder, existingRowID)
				}
				continue
			}
			if st.updateOnly {
				st.skippedUnmatched++
				continue
			}
			if idx, exists := pendingInsertIdx[pr.msgURI]; exists {
				mergeVals := stripFallbackParticipantCountValues(st, pr.values, pr.fallbackPC)
				maps.Copy(inserts[idx].values, mergeVals)
				mergeProjectedSelectMeta(&inserts[idx].selMeta, &pr.selMeta, mergeVals)
				continue
			}
			pendingInsertIdx[pr.msgURI] = len(inserts)
		} else if st.updateOnly {
			st.skippedUnmatched++
			continue
		}
		inserts = append(inserts, pr)
	}

	if len(updateOrder) > 0 {
		updates := make([]rowUpdate, 0, len(updateOrder))
		for _, rowID := range updateOrder {
			updates = append(updates, rowUpdate{Row: rowID, Set: updatesByRow[rowID].values})
		}
		if err := s.execUpdateBatchesWithOptions(commitCtx, st, updates, false, true); err != nil {
			return err
		}
		for _, rowID := range updateOrder {
			pr := updatesByRow[rowID]
			recordCommittedSample(rowID, pr.values, pr.selMeta)
		}
	}

	if len(inserts) > 0 {
		for batch := range slices.Chunk(inserts, tableWriteBatchSize) {
			rowsToWrite := make([]map[string]jsontext.Value, len(batch))
			for i, pr := range batch {
				rowsToWrite[i] = pr.values
			}
			reqID := uuid.NewV7().String()
			body, err := json.Marshal(map[string]any{
				"rows":          rowsToWrite,
				"createOptions": false,
				"requestID":     reqID,
			})
			if err != nil {
				return err
			}
			receipt, err := s.workspace.Insert(commitCtx, st.tbl.target, body, "")
			if err != nil {
				return err
			}
			if err := checkTableWriteReceipt("insert", receipt); err != nil {
				return err
			}
			for i, it := range receipt.Items {
				if it.Status == "applied" {
					st.insertedRows++
					if i < len(batch) && batch[i].msgURI != "" && it.RowID != "" {
						st.existingByURI[batch[i].msgURI] = it.RowID
					}
				}
			}
			for i, pr := range batch {
				var rowID base.WorkspaceRowID
				if i < len(receipt.Items) {
					rowID = receipt.Items[i].RowID
				}
				recordCommittedSample(rowID, pr.values, pr.selMeta)
			}
		}
	}
	return nil
}

func (s *Service) execUpdateBatchesWithOptions(commitCtx context.Context, st *tableWriteState, updates any, createOptions, countUpdates bool) error {
	rawAll, err := json.Marshal(updates)
	if err != nil {
		return err
	}
	var list []jsontext.Value
	if err := json.Unmarshal(rawAll, &list); err != nil {
		return err
	}
	for batch := range slices.Chunk(list, tableWriteBatchSize) {
		reqID := uuid.NewV7().String()
		body, err := json.Marshal(map[string]any{
			"updates":       batch,
			"createOptions": createOptions,
			"requestID":     reqID,
		})
		if err != nil {
			return err
		}
		receipt, err := s.workspace.Update(commitCtx, st.tbl.target, body, "")
		if err != nil {
			return err
		}
		if err := checkTableWriteReceipt("update", receipt); err != nil {
			return err
		}
		if countUpdates {
			for _, it := range receipt.Items {
				if it.Status == "applied" || it.Status == "unchanged" {
					st.updatedRows++
				}
			}
		}
	}
	return nil
}

func hasAllMatchValues(tbl *resolvedTableInfo, matchFields []string, rowValues map[string]jsontext.Value) bool {
	for _, ref := range matchFields {
		f, ok := resolveTableField(tbl, ref)
		if !ok {
			return false
		}
		rawVal, present := rowValues[f.Name]
		if !present || len(rawVal) == 0 || rawVal.Kind() == 'n' || string(rawVal) == `""` {
			return false
		}
	}
	return true
}

func (s *Service) lookupExistingSessionRowHint(
	ctx context.Context,
	tbl *resolvedTableInfo,
	matchFields []string,
	resolvedSet map[string]any,
	setFieldIDs map[base.WorkspaceFieldID]bool,
) []OpenRowHint {
	if tbl == nil || len(matchFields) == 0 || len(resolvedSet) == 0 {
		return nil
	}
	args := make([]map[string]any, 0, len(matchFields))
	for _, ref := range matchFields {
		f, ok := resolveTableField(tbl, ref)
		if !ok {
			return nil
		}
		v, ok := resolvedSet[f.Name]
		if !ok || v == nil || v == "" {
			return nil
		}
		args = append(args, map[string]any{
			"op":    "eq",
			"field": string(f.ID),
			"value": v,
		})
	}
	var filter any
	if len(args) == 1 {
		filter = args[0]
	} else {
		filter = map[string]any{"op": "and", "args": args}
	}
	queryBody, err := json.Marshal(map[string]any{
		"filter": filter,
		"limit":  2,
		"keys":   "name",
		"refs":   false,
	})
	if err != nil {
		return nil
	}
	page, err := s.workspace.Rows(ctx, tbl.target, queryBody)
	if err != nil || len(page.Items) != 1 {
		return nil
	}
	row := page.Items[0]
	var parts []string
	for _, f := range tbl.fields {
		if !f.Writable || setFieldIDs[f.ID] || f.Kind == "message" || (tbl.messageField != nil && f.ID == tbl.messageField.ID) {
			continue
		}
		raw, ok := row.Values[f.Name]
		if !ok || len(raw) == 0 || raw.Kind() == 'n' || string(raw) == `""` || string(raw) == `[]` {
			continue
		}
		valStr := strings.TrimSpace(string(raw))
		if raw.Kind() == '"' {
			var s string
			if json.Unmarshal(raw, &s) == nil {
				valStr = s
			}
		}
		parts = append(parts, f.Name+"="+TruncateText(valStr, 80))
	}
	if len(parts) == 0 {
		return nil
	}
	return []OpenRowHint{{
		RowID: row.RowID,
		Title: strings.Join(parts, "; "),
	}}
}

func resolveTableField(tbl *resolvedTableInfo, ref string) (model.TableFieldInfo, bool) {
	if tbl == nil {
		return model.TableFieldInfo{}, false
	}
	if f, ok := tbl.byExactName[ref]; ok {
		return f, true
	}
	if f, ok := tbl.byLowerName[strings.ToLower(ref)]; ok {
		return f, true
	}
	if f, ok := tbl.byID[ref]; ok {
		return f, true
	}
	return model.TableFieldInfo{}, false
}

func compactSampleItem(item map[string]jsontext.Value, contacts map[string]contactProfile, tbl *resolvedTableInfo) map[string]jsontext.Value {
	out := make(map[string]jsontext.Value, len(item))
	formatIdentity := func(u string) string {
		if _, ref, err := uri.NormalizeIdentityURI(u); err == nil {
			if prof, ok := contacts[ref.SourceID]; ok && prof.preferred != "" {
				return prof.preferred
			}
			return ref.SourceID
		}
		return TruncateText(u, maxSampleFieldRunes)
	}
	for k, v := range item {
		var fieldKind string
		if tbl != nil {
			if f, ok := resolveTableField(tbl, k); ok {
				fieldKind = f.Kind
			}
		}
		if fieldKind == "message" || k == "message" {
			if v.Kind() == '"' {
				var s string
				if json.Unmarshal(v, &s) == nil {
					if ref, err := uri.ParseMessageURI(s); err == nil {
						out[k], _ = json.Marshal("msg:" + ref.MessageID)
						continue
					}
				}
			}
			if v.Kind() == '[' {
				var list []string
				if json.Unmarshal(v, &list) == nil {
					readable := make([]string, 0, len(list))
					for _, u := range list {
						if ref, err := uri.ParseMessageURI(u); err == nil {
							readable = append(readable, "msg:"+ref.MessageID)
						} else {
							readable = append(readable, TruncateText(u, maxSampleFieldRunes))
						}
					}
					out[k], _ = json.Marshal(readable)
					continue
				}
			}
		}
		if fieldKind == "identity" {
			if v.Kind() == '"' {
				var s string
				if json.Unmarshal(v, &s) == nil {
					out[k], _ = json.Marshal(formatIdentity(s))
					continue
				}
			}
			if v.Kind() == '[' {
				var list []string
				if json.Unmarshal(v, &list) == nil {
					readable := make([]string, 0, len(list))
					for _, u := range list {
						readable = append(readable, formatIdentity(u))
					}
					out[k], _ = json.Marshal(readable)
					continue
				}
			}
		}
		if v.Kind() == '"' {
			var s string
			if json.Unmarshal(v, &s) == nil {
				trimmed := TruncateText(s, maxSampleFieldRunes)
				if encoded, err := json.Marshal(trimmed); err == nil {
					out[k] = encoded
					continue
				}
			}
		}
		out[k] = v
	}
	return out
}
