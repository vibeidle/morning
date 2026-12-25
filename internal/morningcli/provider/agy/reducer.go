package agy

import (
	"cmp"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vibeidle/morning/internal/morningcli/provider"
	"github.com/vibeidle/morning/internal/morningcli/scan"
	"github.com/vibeidle/morning/internal/morningcli/store"
)

// flexStepIndex decodes Antigravity step_index encoded as either JSON integer or JSON numeric string.
type flexStepIndex struct {
	Value int
	Set   bool
}

func (f *flexStepIndex) UnmarshalJSON(data []byte) error {
	raw := strings.TrimSpace(string(data))
	if raw == "" || raw == "null" {
		return nil
	}
	if len(raw) >= 2 && raw[0] == '"' && raw[len(raw)-1] == '"' {
		var s string
		if err := json.Unmarshal(data, &s); err != nil {
			return err
		}
		n, err := strconv.Atoi(strings.TrimSpace(s))
		if err != nil || n < 0 {
			return fmt.Errorf("agy: invalid step_index %q", s)
		}
		f.Value, f.Set = n, true
		return nil
	}
	var n int
	if err := json.Unmarshal(data, &n); err != nil || n < 0 {
		return fmt.Errorf("agy: invalid step_index %s", raw)
	}
	f.Value, f.Set = n, true
	return nil
}

type transcriptToolCall struct {
	Name string         `json:"name"`
	Args jsontext.Value `json:"args"`
}

type transcriptLine struct {
	StepIndex       flexStepIndex        `json:"step_index"`
	Source          string               `json:"source"`
	Type            string               `json:"type"`
	Status          string               `json:"status"`
	CreatedAt       string               `json:"created_at"`
	Model           string               `json:"model"`
	InputTokens     *int64               `json:"input_tokens"`
	CacheReadTokens *int64               `json:"cache_read_tokens"`
	OutputTokens    *int64               `json:"output_tokens"`
	Thinking        string               `json:"thinking"`
	Content         string               `json:"content"`
	ToolCalls       []transcriptToolCall `json:"tool_calls"`
}

type stepRecord struct {
	StepIndex       int
	Source          string
	Type            string
	Status          string
	CreatedAt       time.Time
	Model           string
	InputTokens     *int64
	CacheReadTokens *int64
	OutputTokens    *int64
	Thinking        string
	Content         string
	ToolCalls       []transcriptToolCall
	Ref             store.SourceRef
}

type chunkState struct {
	path           string
	fileID         string
	generation     int64
	state          scan.JSONLState
	modifiedNS     int64
	ordinal        int
	skippedRecords int
	parseError     string
}

// convReducer is the SINGLE unified reducer for one Antigravity conversation (C11):
// handles both full scans from offset 0 and warm trailing-append continuations across
// single-file and multi-chunk JSONL transcripts with idempotent step_index overwrite.
type convReducer struct {
	convID      string
	files       []string
	chunks      map[string]*chunkState
	steps       map[int]*stepRecord
	maxStep     int
	breakAfter  map[int]bool
	approxBytes int64
}

func newConvReducer(convID string, files []string) *convReducer {
	return &convReducer{
		convID:     convID,
		files:      slices.Clone(files),
		chunks:     make(map[string]*chunkState, len(files)),
		steps:      make(map[int]*stepRecord),
		maxStep:    -1,
		breakAfter: make(map[int]bool),
	}
}

func (r *convReducer) cloneForAppend() *convReducer {
	cp := &convReducer{
		convID:      r.convID,
		files:       slices.Clone(r.files),
		chunks:      make(map[string]*chunkState, len(r.chunks)),
		steps:       make(map[int]*stepRecord, len(r.steps)),
		maxStep:     r.maxStep,
		breakAfter:  maps.Clone(r.breakAfter),
		approxBytes: r.approxBytes,
	}
	for k, cs := range r.chunks {
		csc := *cs
		csc.state.HeadTailHash = slices.Clone(cs.state.HeadTailHash)
		cp.chunks[k] = &csc
	}
	for k, rec := range r.steps {
		rc := *rec
		cp.steps[k] = &rc
	}
	return cp
}

func (r *convReducer) reset(files []string) {
	r.files = slices.Clone(files)
	r.chunks = make(map[string]*chunkState, len(files))
	r.steps = make(map[int]*stepRecord)
	r.maxStep = -1
	r.breakAfter = make(map[int]bool)
	r.approxBytes = 0
}

// Feed consumes one JSONLLine from fileID, idempotently overwriting by step_index
// and recording turn-break barriers when >64 MiB or malformed lines are skipped (M14/D4).
// It returns overwritten=true when an existing step_index was replaced so callers disable
// incremental row-skip and refresh block_refs even on identical-content rewrites (M10).
func (r *convReducer) Feed(fileID string, generation int64, line scan.JSONLLine) (overwritten bool, err error) {
	if line.Skipped {
		if r.maxStep >= 0 {
			r.breakAfter[r.maxStep] = true
		}
		return false, nil
	}
	var parsed transcriptLine
	if err := json.Unmarshal(line.Value, &parsed); err != nil || !parsed.StepIndex.Set {
		return false, nil
	}
	idx := parsed.StepIndex.Value
	stepNative := "step:" + strconv.Itoa(idx)
	rec := &stepRecord{
		StepIndex:       idx,
		Source:          strings.TrimSpace(parsed.Source),
		Type:            strings.TrimSpace(parsed.Type),
		Status:          strings.TrimSpace(parsed.Status),
		CreatedAt:       provider.ParseTime(parsed.CreatedAt),
		Model:           strings.TrimSpace(parsed.Model),
		InputTokens:     parsed.InputTokens,
		CacheReadTokens: parsed.CacheReadTokens,
		OutputTokens:    parsed.OutputTokens,
		Thinking:        parsed.Thinking,
		Content:         parsed.Content,
		ToolCalls:       parsed.ToolCalls,
		Ref: store.SourceRef{
			FileID:     fileID,
			Generation: generation,
			Offset:     line.Offset,
			Length:     line.Length,
			Ordinal:    line.Ordinal,
			NativeID:   stepNative,
			Digest:     provider.SourceDigest8(line.Value),
		},
	}
	if prev, exists := r.steps[idx]; exists {
		r.approxBytes -= approxStepBytes(prev)
		overwritten = true
	}
	r.steps[idx] = rec
	r.approxBytes += approxStepBytes(rec)
	if idx > r.maxStep {
		r.maxStep = idx
	}
	return overwritten, nil
}

func approxStepBytes(rec *stepRecord) int64 {
	n := int64(256 + len(rec.Content) + len(rec.Thinking))
	for _, tc := range rec.ToolCalls {
		n += int64(len(tc.Name) + len(tc.Args) + 32)
	}
	return n
}

func (r *convReducer) sourceFiles(expectedFP string) []store.SourceFile {
	out := make([]store.SourceFile, 0, len(r.files))
	for _, p := range r.files {
		cs := r.chunks[p]
		if cs == nil {
			continue
		}
		out = append(out, store.SourceFile{
			LogicalID:      cs.fileID,
			Path:           cs.path,
			Format:         "jsonl",
			NativeID:       r.convID,
			Generation:     cs.generation,
			Identity:       cs.state.Identity,
			Size:           cs.state.Size,
			ModifiedNS:     cs.modifiedNS,
			AcceptedOffset: cs.state.Offset,
			HeadTailHash:   slices.Clone(cs.state.HeadTailHash),
			Fingerprint:    expectedFP,
			SkippedRecords: cs.skippedRecords,
			ParseError:     cs.parseError,
		})
	}
	return out
}

func (r *convReducer) sessionSourceRefs() []store.SourceRef {
	out := make([]store.SourceRef, 0, len(r.files))
	for _, p := range r.files {
		cs := r.chunks[p]
		if cs == nil {
			continue
		}
		out = append(out, store.SourceRef{
			FileID:     cs.fileID,
			Generation: cs.generation,
			Role:       "session",
			Ordinal:    1,
			NativeID:   r.convID,
		})
	}
	return out
}

// projectedTurnSteps returns the set of MODEL/PLANNER_RESPONSE step indices whose enclosing
// turn emits at least one visible block (and is therefore not dropped by closeTurn) (M9).
func (r *convReducer) projectedTurnSteps(isSubagent bool) map[int]bool {
	visible := make(map[int]bool)
	if len(r.steps) == 0 {
		return visible
	}
	stepIdxs := make([]int, 0, len(r.steps))
	for idx := range r.steps {
		stepIdxs = append(stepIdxs, idx)
	}
	slices.Sort(stepIdxs)

	var turnOpen, turnHasBlock, hasInputs, hasTurns bool
	var turnPlannerSteps []int
	closeTurn := func() {
		if !turnOpen {
			return
		}
		if turnHasBlock {
			hasTurns = true
			for _, s := range turnPlannerSteps {
				visible[s] = true
			}
		}
		turnOpen, turnHasBlock, turnPlannerSteps = false, false, nil
	}

	for _, idx := range stepIdxs {
		rec := r.steps[idx]
		switch {
		case isUserStep(rec):
			closeTurn()
			if extractUserRequest(rec.Content) != "" {
				hasInputs = true
			}
		case rec.Source == "MODEL" && rec.Type == "PLANNER_RESPONSE":
			turnOpen = true
			turnPlannerSteps = append(turnPlannerSteps, idx)
			if rec.Thinking != "" || rec.Content != "" || len(rec.ToolCalls) > 0 {
				turnHasBlock = true
			}
		case rec.Source == "SYSTEM" || rec.Type == "SYSTEM_MESSAGE":
			if strings.TrimSpace(rec.Content) != "" {
				if isSubagent && !hasInputs && !hasTurns && !turnOpen {
					hasInputs = true
				} else {
					turnOpen = true
					turnHasBlock = true
				}
			}
		}
		if r.breakAfter[idx] {
			closeTurn()
		}
	}
	closeTurn()
	return visible
}

// buildThread projects the reducer's deduplicated step map (ordered by step_index ASC) into a provider.Thread,
// fusing optional .db supplement fields (M9: JSONL primary, .db supplements missing cache_write/served_model/ms/usage,
// turn.durationMs = lastStep.f7 - firstStep.f1).
func (r *convReducer) buildThread(dbData *convDBData, isSubagent bool) (thread *provider.Thread, firstPrompt, preview string, firstAt, lastAt time.Time) {
	thread = &provider.Thread{
		NativeID:   r.convID,
		SourceRefs: r.sessionSourceRefs(),
	}
	if len(r.steps) == 0 {
		return thread, "", "", time.Time{}, time.Time{}
	}

	stepIdxs := make([]int, 0, len(r.steps))
	for idx := range r.steps {
		stepIdxs = append(stepIdxs, idx)
	}
	slices.Sort(stepIdxs)

	type openTurn struct {
		turn           provider.Turn
		pendingTools   []int
		hasFirstStep   bool
		firstStepStart time.Time
		lastStepEnd    time.Time
		lastRawStatus  string
	}

	var cur *openTurn
	var lastInputID string
	var previewTime time.Time
	var previewFromTurn bool

	noteTime := func(at time.Time) {
		if at.IsZero() {
			return
		}
		if firstAt.IsZero() || at.Before(firstAt) {
			firstAt = at
		}
		if at.After(lastAt) {
			lastAt = at
		}
	}
	notePreview := func(text string, at time.Time, fromTurn bool) {
		if text == "" || at.Before(previewTime) || (at.Equal(previewTime) && previewFromTurn && !fromTurn) {
			return
		}
		preview = strings.Clone(provider.FitText(text, provider.SessionContentBytes))
		previewTime = at
		previewFromTurn = fromTurn
	}
	noteTurnStep := func(rec *stepRecord, dbs *stepDBInfo) {
		if cur == nil {
			return
		}
		var dbStart, dbEnd time.Time
		if dbs != nil {
			dbStart, dbEnd = dbs.CreatedAt, dbs.FinishedAt
		}
		if !cur.hasFirstStep {
			cur.hasFirstStep = true
			cur.firstStepStart = firstNonZeroTime(dbStart, rec.CreatedAt)
		}
		if end := firstNonZeroTime(dbEnd, rec.CreatedAt, dbStart); !end.IsZero() && end.After(cur.lastStepEnd) {
			cur.lastStepEnd = end
		}
	}

	closeTurn := func(forceComplete bool) {
		if cur == nil {
			return
		}
		if !cur.firstStepStart.IsZero() && !cur.lastStepEnd.IsZero() && !cur.lastStepEnd.Before(cur.firstStepStart) {
			cur.turn.DurationMS = cur.lastStepEnd.Sub(cur.firstStepStart).Milliseconds()
		}
		cur.turn.Status = resolveTurnStatus(cur.lastRawStatus, len(cur.pendingTools) > 0, forceComplete)
		if cur.turn.Status == provider.StatusInterrupted {
			for _, pos := range cur.pendingTools {
				if t := cur.turn.Blocks[pos].Tool; t != nil && (t.Status == "running" || t.Status == "pending") {
					t.Status = provider.StatusInterrupted
				}
			}
		}
		if len(cur.turn.Blocks) > 0 {
			var pb provider.PreviewBuilder
			for _, b := range cur.turn.Blocks {
				pb.AddBlock(b)
			}
			notePreview(pb.String(), cur.turn.Time, true)
			thread.Turns = append(thread.Turns, cur.turn)
		}
		cur = nil
	}

	ensureTurn := func(stepIdx int, stepStart time.Time) {
		if cur != nil {
			return
		}
		msgKey := provider.ScopedKey(r.convID, "step:"+strconv.Itoa(stepIdx))
		cur = &openTurn{
			turn: provider.Turn{
				NativeID:      msgKey,
				Time:          stepStart,
				StartedAt:     stepStart,
				ReplyToNative: lastInputID,
				InputMissing:  lastInputID == "",
				Status:        provider.StatusRunning,
			},
		}
	}

	for _, idx := range stepIdxs {
		rec := r.steps[idx]
		var dbs *stepDBInfo
		if dbData != nil {
			dbs = dbData.Steps[idx]
		}
		stepStart := rec.CreatedAt
		if dbs != nil && !dbs.CreatedAt.IsZero() {
			stepStart = dbs.CreatedAt
		}
		noteTime(stepStart)
		if dbs != nil && !dbs.FinishedAt.IsZero() {
			noteTime(dbs.FinishedAt)
		}

		stepStr := strconv.Itoa(idx)
		msgKey := provider.ScopedKey(r.convID, "step:"+stepStr)

		switch {
		case isUserStep(rec):
			closeTurn(true)
			text := extractUserRequest(rec.Content)
			if text == "" {
				break
			}
			ref := rec.Ref
			ref.Role = "input"
			thread.Inputs = append(thread.Inputs, provider.Input{
				NativeID:   msgKey,
				Text:       text,
				Time:       stepStart,
				SourceRefs: []store.SourceRef{ref},
			})
			lastInputID = msgKey
			if firstPrompt == "" {
				firstPrompt = text
			}
			notePreview(text, stepStart, false)

		case rec.Source == "MODEL" && rec.Type == "PLANNER_RESPONSE":
			ensureTurn(idx, stepStart)
			noteTurnStep(rec, dbs)
			if m := cmp.Or(stripModelEffort(rec.Model), dbServedModel(dbs)); m != "" {
				cur.turn.Model = m
			}
			cur.lastRawStatus = rec.Status

			if dbs == nil || !dbs.Deduped {
				if u := mergeStepUsage(rec, dbs); u != nil {
					if cur.turn.Usage == nil {
						cur.turn.Usage = &provider.Usage{}
					}
					cur.turn.Usage.Input += u.Input
					cur.turn.Usage.Output += u.Output
					cur.turn.Usage.CacheRead += u.CacheRead
					cur.turn.Usage.CacheWrite += u.CacheWrite
				}
			}

			addBlock := func(block provider.Block) int {
				pos := len(cur.turn.Blocks)
				block.Position = pos
				block.Step = "step:" + stepStr
				block.NativeID = provider.ContentKey(cur.turn.NativeID, pos)
				block.Time = stepStart
				cur.turn.Blocks = append(cur.turn.Blocks, block)
				return pos
			}
			if rec.Thinking != "" {
				ref := rec.Ref
				ref.Role = "thinking"
				addBlock(provider.Block{Type: "reasoning", Text: rec.Thinking, SourceRefs: []store.SourceRef{ref}})
			}
			if rec.Content != "" {
				ref := rec.Ref
				ref.Role = "text"
				addBlock(provider.Block{Type: "text", Text: rec.Content, SourceRefs: []store.SourceRef{ref}})
			}
			for ti, tc := range rec.ToolCalls {
				ref := rec.Ref
				ref.Role = "tool"
				ref.Selector = ti
				pos := addBlock(provider.Block{
					Type:       "tool",
					Tool:       buildToolCall(idx, ti, tc),
					SourceRefs: []store.SourceRef{ref},
				})
				cur.pendingTools = append(cur.pendingTools, pos)
			}

		case rec.Source == "MODEL" && rec.Type == "GENERIC":
			if cur != nil {
				noteTurnStep(rec, dbs)
				if len(cur.pendingTools) > 0 {
					pos := cur.pendingTools[0]
					cur.pendingTools = cur.pendingTools[1:]
					applyToolResult(cur.turn.Blocks[pos].Tool, rec.Content, rec.Status)
					ref := rec.Ref
					ref.Role = "result"
					cur.turn.Blocks[pos].SourceRefs = append(cur.turn.Blocks[pos].SourceRefs, ref)
				}
			}

		case rec.Source == "SYSTEM" || rec.Type == "SYSTEM_MESSAGE":
			cleaned := strings.TrimSpace(rec.Content)
			if cleaned == "" {
				break
			}
			if isSubagent && len(thread.Inputs) == 0 && len(thread.Turns) == 0 && cur == nil {
				ref := rec.Ref
				ref.Role = "system_input"
				thread.Inputs = append(thread.Inputs, provider.Input{
					NativeID:   msgKey,
					Text:       cleaned,
					Time:       stepStart,
					SourceRefs: []store.SourceRef{ref},
				})
				lastInputID = msgKey
				if firstPrompt == "" {
					firstPrompt = cleaned
				}
				notePreview(cleaned, stepStart, false)
			} else {
				ensureTurn(idx, stepStart)
				noteTurnStep(rec, dbs)
				pos := len(cur.turn.Blocks)
				ref := rec.Ref
				ref.Role = "system"
				cur.turn.Blocks = append(cur.turn.Blocks, provider.Block{
					Position:   pos,
					Step:       "step:" + stepStr,
					NativeID:   provider.ContentKey(cur.turn.NativeID, pos),
					Type:       "notice",
					Text:       cleaned,
					Time:       stepStart,
					SourceRefs: []store.SourceRef{ref},
				})
			}
		}

		if r.breakAfter[idx] {
			closeTurn(true)
			lastInputID = ""
		}
	}
	closeTurn(false)
	thread.CreatedAt = firstAt
	return thread, firstPrompt, preview, firstAt, lastAt
}

func firstNonZeroTime(times ...time.Time) time.Time {
	for _, t := range times {
		if !t.IsZero() {
			return t
		}
	}
	return time.Time{}
}

func buildToolCall(stepIdx, selector int, tc transcriptToolCall) *provider.Tool {
	args := strings.TrimSpace(string(tc.Args))
	if args == "" {
		args = "{}"
	}
	return &provider.Tool{
		CallID:    fmt.Sprintf("step:%d:%d", stepIdx, selector),
		Name:      strings.TrimSpace(tc.Name),
		Arguments: args,
		Kind:      provider.KindForTool(tc.Name),
		Status:    "running",
	}
}

func applyToolResult(tool *provider.Tool, content, status string) {
	tool.Output = stripGenericResultHeaders(content)
	if isFailedStatus(status) {
		tool.Failed = true
		tool.Status = "failed"
		tool.Error = cmp.Or(tool.Output, "The tool reported an error")
	} else {
		tool.Status = "succeeded"
	}
}

func isUserStep(rec *stepRecord) bool {
	return (rec.Source == "USER_EXPLICIT" || rec.Source == "USER") &&
		(rec.Type == "USER_INPUT" || rec.Type == "REQUEST")
}

// extractUserRequest strips <ADDITIONAL_METADATA>...</ADDITIONAL_METADATA> and extracts the outermost
// <USER_REQUEST>...</USER_REQUEST> block (falling back to trimmed content when tags are absent).
func extractUserRequest(content string) string {
	cleaned := stripTagBlock(content, "<ADDITIONAL_METADATA>", "</ADDITIONAL_METADATA>")
	const opener, closer = "<USER_REQUEST>", "</USER_REQUEST>"
	start := strings.Index(cleaned, opener)
	if start < 0 {
		return strings.TrimSpace(cleaned)
	}
	bodyStart := start + len(opener)
	end := strings.LastIndex(cleaned, closer)
	if end >= bodyStart {
		return strings.TrimSpace(cleaned[bodyStart:end])
	}
	return strings.TrimSpace(cleaned[bodyStart:])
}

func stripTagBlock(s, openTag, closeTag string) string {
	for {
		start := strings.Index(s, openTag)
		if start < 0 {
			return s
		}
		rest := s[start+len(openTag):]
		_, after, ok := strings.Cut(rest, closeTag)
		if !ok {
			return s[:start]
		}
		s = s[:start] + after
	}
}

// stripGenericResultHeaders strips leading "Created At:" and "Completed At:" header lines from GENERIC tool results.
func stripGenericResultHeaders(content string) string {
	text := strings.ReplaceAll(content, "\r\n", "\n")
	for {
		trimmed := strings.TrimLeft(text, " \t")
		if strings.HasPrefix(trimmed, "Created At:") || strings.HasPrefix(trimmed, "Completed At:") {
			if _, after, ok := strings.Cut(trimmed, "\n"); ok {
				text = after
				continue
			}
			return ""
		}
		break
	}
	return strings.TrimSpace(text)
}

var agyEffortSuffixes = []string{"-minimal", "-low", "-medium", "-high", "-xhigh", "-max"}

// stripModelEffort extracts base model ID from JSONL model strings (e.g. "gemini-4-neon-high" -> "gemini-4-neon");
// unused effort levels are intentionally not collected (C9).
func stripModelEffort(raw string) string {
	m := strings.TrimSpace(raw)
	for _, suf := range agyEffortSuffixes {
		if base, ok := strings.CutSuffix(m, suf); ok && base != "" {
			return base
		}
	}
	return m
}

func dbServedModel(dbs *stepDBInfo) string {
	if dbs == nil {
		return ""
	}
	return dbs.ServedModel
}

func mergeStepUsage(rec *stepRecord, dbs *stepDBInfo) *provider.Usage {
	var u provider.Usage
	hasAny := false
	if rec.InputTokens != nil {
		u.Input = *rec.InputTokens
		hasAny = true
	} else if dbs != nil && dbs.HasUsage {
		u.Input = dbs.Input
		hasAny = true
	}
	if rec.OutputTokens != nil {
		u.Output = *rec.OutputTokens
		hasAny = true
	} else if dbs != nil && dbs.HasUsage {
		u.Output = dbs.Output
		hasAny = true
	}
	if rec.CacheReadTokens != nil {
		u.CacheRead = *rec.CacheReadTokens
		hasAny = true
	} else if dbs != nil && dbs.HasUsage {
		u.CacheRead = dbs.CacheRead
		hasAny = true
	}
	if dbs != nil && dbs.HasUsage && dbs.CacheWrite > 0 {
		u.CacheWrite = dbs.CacheWrite
		hasAny = true
	}
	if !hasAny || (u.Input == 0 && u.Output == 0 && u.CacheRead == 0 && u.CacheWrite == 0) {
		return nil
	}
	return &u
}

func isFailedStatus(status string) bool {
	switch strings.ToUpper(strings.TrimSpace(status)) {
	case "ERROR", "FAILED", "ERRORED":
		return true
	}
	return false
}

func resolveTurnStatus(raw string, hasPendingTools, forceComplete bool) string {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case "ERROR", "FAILED", "ERRORED":
		return provider.StatusFailed
	case "CANCELED", "CANCELLED", "ABORTED":
		return provider.StatusCanceled
	case "INTERRUPTED":
		return provider.StatusInterrupted
	case "RUNNING":
		if !forceComplete {
			return provider.StatusRunning
		}
		return provider.StatusInterrupted
	case "DONE", "COMPLETED", "COMPLETE", "SUCCESS", "SUCCEEDED":
		if hasPendingTools {
			if !forceComplete {
				return provider.StatusRunning
			}
			return provider.StatusInterrupted
		}
		return provider.StatusSucceeded
	default:
		if hasPendingTools {
			if !forceComplete {
				return provider.StatusRunning
			}
			return provider.StatusInterrupted
		}
		return provider.StatusSucceeded
	}
}
