package codex

import (
	"cmp"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vibeidle/morning/internal/morningcli/provider"
	"github.com/vibeidle/morning/internal/morningcli/scan"
	"github.com/vibeidle/morning/internal/morningcli/store"
	"github.com/vibeidle/morning/pkg/errors"
)

type rolloutEnvelope struct {
	Timestamp string         `json:"timestamp"`
	Ordinal   *int64         `json:"ordinal"`
	Type      string         `json:"type"`
	ThreadID  string         `json:"thread_id"`
	TurnID    string         `json:"turn_id"`
	Payload   jsontext.Value `json:"payload"`
}

// threadMeta holds shared thread attributes merged across state*.sqlite and rollout headers.
type threadMeta struct {
	threadID, parent, forkedFrom, cwd, title  string
	nickname, role, historyMode, sessionModel string
	created, updated                          time.Time
	archived, subagent                        bool
}

func (m *threadMeta) mergeFrom(src threadMeta, dbPriority bool) {
	if dbPriority {
		m.parent = cmp.Or(src.parent, m.parent)
		m.created = firstTime(m.created, src.created)
		m.updated = firstTime(m.updated, src.updated)
	} else {
		m.parent = cmp.Or(m.parent, src.parent)
		if m.created.IsZero() || (!src.created.IsZero() && src.created.Before(m.created)) {
			m.created = src.created
		}
		if src.updated.After(m.updated) {
			m.updated = src.updated
		}
	}
	m.forkedFrom = cmp.Or(m.forkedFrom, src.forkedFrom)
	m.cwd = cmp.Or(m.cwd, src.cwd)
	m.title = cmp.Or(m.title, src.title)
	m.nickname = cmp.Or(m.nickname, src.nickname)
	m.role = cmp.Or(m.role, src.role)
	m.historyMode = cmp.Or(m.historyMode, src.historyMode)
	m.sessionModel = cmp.Or(m.sessionModel, src.sessionModel)
	m.archived = m.archived || src.archived
	m.subagent = m.subagent || src.subagent
}

type sourceInfo struct {
	parent, nickname, role string
	subagent               bool
}

type threadAnchor struct {
	Turn, Evidence string
}

type turnRecord struct {
	ID, Key, Status, Model, ResponseModel string
	Order                                 int
	Sources                               []store.SourceRef
	StatusAt, Started, Completed          time.Time
	FirstEvent, LastEvent                 time.Time
	Usage                                 *provider.Usage
	OldArchive                            bool
	Items                                 []itemEntry
	ItemCount                             int
}

func (t *turnRecord) clone() *turnRecord {
	cp := *t
	cp.Sources, cp.Items = slices.Clone(t.Sources), slices.Clone(t.Items)
	if t.Usage != nil {
		u := *t.Usage
		cp.Usage = &u
	}
	return &cp
}

type itemPos struct {
	Turn  string
	Index int
}

// tokenUsage holds one set of Codex token_count values: input_tokens includes cached and cache_write,
// and reasoning_output_tokens is already included in output_tokens.
type tokenUsage struct {
	Input      int64 `json:"input_tokens"`
	Cached     int64 `json:"cached_input_tokens"`
	CacheWrite int64 `json:"cache_write_input_tokens"`
	Output     int64 `json:"output_tokens"`
	Reasoning  int64 `json:"reasoning_output_tokens"`
}

func (u tokenUsage) covers(v tokenUsage) bool {
	return u.Input >= v.Input && u.Cached >= v.Cached && u.CacheWrite >= v.CacheWrite && u.Output >= v.Output && u.Reasoning >= v.Reasoning
}

func (u tokenUsage) less(v tokenUsage) tokenUsage {
	return tokenUsage{u.Input - v.Input, u.Cached - v.Cached, u.CacheWrite - v.CacheWrite, u.Output - v.Output, u.Reasoning - v.Reasoning}
}

func (u tokenUsage) toProviderUsage() *provider.Usage {
	if u == (tokenUsage{}) {
		return nil
	}
	return &provider.Usage{
		Input: max(0, u.Input-u.Cached-u.CacheWrite), Output: u.Output,
		CacheRead: u.Cached, CacheWrite: u.CacheWrite, Reasoning: u.Reasoning,
	}
}

// cxCheckpoint is one parent token_count (total, last) checkpoint for forked_from_id deduction (M7).
type cxCheckpoint struct{ Total, Last tokenUsage }

type parentCheckpoints struct {
	marks     map[cxCheckpoint]bool
	totals    map[tokenUsage]bool
	turns     map[string]bool
	lastTotal *tokenUsage
}

// tokenCounter implements the 6-state Codex cumulative-to-delta counter (M7):
// filters stale out-of-order regressions and resets baseline only (delta=0) on valid resets without last_token_usage.
type tokenCounter struct {
	High   *tokenUsage
	HighAt time.Time
}

func (c tokenCounter) clone() tokenCounter {
	if c.High == nil {
		return tokenCounter{HighAt: c.HighAt}
	}
	h := *c.High
	return tokenCounter{High: &h, HighAt: c.HighAt}
}

func looksLikeStaleRegression(curr, prev tokenUsage, last *tokenUsage) bool {
	prevSum := prev.Input + prev.Output
	if prevSum <= 0 {
		return false
	}
	currSum := curr.Input + curr.Output
	if currSum*100 >= prevSum*98 {
		return true
	}
	return last != nil && currSum+2*(last.Input+last.Output) >= prevSum
}

func (c *tokenCounter) observe(total, last *tokenUsage, at time.Time) (*provider.Usage, bool) {
	if total == nil {
		if last == nil {
			return nil, false
		}
		return last.toProviderUsage(), false
	}
	if c.High == nil {
		h := *total
		c.High = &h
		c.HighAt = at
		if last != nil {
			return last.toProviderUsage(), false
		}
		return total.toProviderUsage(), false
	}
	if !at.IsZero() && !c.HighAt.IsZero() && at.Before(c.HighAt) {
		return nil, true
	}
	if *total == *c.High {
		return nil, false
	}
	if total.covers(*c.High) {
		delta := total.less(*c.High)
		h := *total
		c.High = &h
		if !at.IsZero() && (c.HighAt.IsZero() || at.After(c.HighAt)) {
			c.HighAt = at
		}
		if last != nil {
			return last.toProviderUsage(), false
		}
		return delta.toProviderUsage(), false
	}
	if looksLikeStaleRegression(*total, *c.High, last) {
		return nil, true
	}
	h := *total
	c.High = &h
	if !at.IsZero() {
		c.HighAt = at
	}
	if last != nil {
		return last.toProviderUsage(), false
	}
	return nil, false
}

func parseTokenInfo(raw jsontext.Value) (*tokenUsage, *tokenUsage) {
	if len(raw) == 0 {
		return nil, nil
	}
	var info struct {
		Total *tokenUsage `json:"total_token_usage"`
		Last  *tokenUsage `json:"last_token_usage"`
		Info  *struct {
			Total *tokenUsage `json:"total_token_usage"`
			Last  *tokenUsage `json:"last_token_usage"`
		} `json:"info"`
	}
	if json.Unmarshal(raw, &info) != nil {
		return nil, nil
	}
	if info.Total != nil || info.Last != nil {
		return info.Total, info.Last
	}
	if info.Info != nil {
		return info.Info.Total, info.Info.Last
	}
	return nil, nil
}

func addUsage(current, next *provider.Usage) *provider.Usage {
	if next == nil {
		return current
	}
	if current == nil {
		cp := *next
		return &cp
	}
	current.Input += next.Input
	current.Output += next.Output
	current.CacheRead += next.CacheRead
	current.CacheWrite += next.CacheWrite
	current.Reasoning += next.Reasoning
	return current
}

// rolloutReducer is the single unified C11 reducer for one Codex rollout file (.jsonl or .jsonl.zst).
// Both offset-0 full scans and warm ByteLRU trailing-append continuations execute the exact same Feed() path.
type rolloutReducer struct {
	threadMeta
	path, fileID, fileKey, format string
	generation, modifiedNS        int64
	state                         scan.JSONLState
	ordinal, generated            int
	approxBytes                   int64
	identified                    bool
	current, lastModel            string
	counter                       tokenCounter
	pendingUsage                  *provider.Usage

	forkLoaded, forkHistoryActive, forkTokenActive bool
	forkParent                                     *parentCheckpoints
	lookupFork                                     func(parentID, childPath string) *parentCheckpoints

	turns               map[string]*turnRecord
	order               []string
	turnIdx             map[string]int
	outputs             *outputMaps
	itemPos             map[string]itemPos
	callTurns           map[string]string
	skippedRecords      int
	parseError          string
	earliestMutatedTurn int
}

func newRolloutReducer(path, fileID, format string, gen int64, lookupFork func(string, string) *parentCheckpoints) *rolloutReducer {
	r := &rolloutReducer{path: path, fileID: fileID, fileKey: sourceFileKey(path), format: format, lookupFork: lookupFork}
	r.reset(gen)
	return r
}

func (r *rolloutReducer) reset(gen int64) {
	r.threadMeta = threadMeta{archived: isArchivedPath(r.path)}
	r.generation, r.state, r.ordinal, r.generated, r.approxBytes = gen, scan.JSONLState{}, 0, 0, 0
	r.identified, r.current, r.lastModel, r.counter, r.pendingUsage = false, "", "", tokenCounter{}, nil
	r.forkLoaded, r.forkHistoryActive, r.forkTokenActive, r.forkParent = false, false, false, nil
	r.turns, r.order, r.turnIdx = make(map[string]*turnRecord), nil, make(map[string]int)
	r.outputs, r.itemPos, r.callTurns = newOutputMaps(), make(map[string]itemPos), make(map[string]string)
	r.skippedRecords, r.parseError, r.earliestMutatedTurn = 0, "", 0
}

func (r *rolloutReducer) cloneForAppend() *rolloutReducer {
	cp := *r
	cp.state.HeadTailHash = slices.Clone(r.state.HeadTailHash)
	cp.counter = r.counter.clone()
	if r.pendingUsage != nil {
		u := *r.pendingUsage
		cp.pendingUsage = &u
	}
	cp.turns = make(map[string]*turnRecord, len(r.turns))
	for k, v := range r.turns {
		cp.turns[k] = v.clone()
	}
	cp.order, cp.turnIdx, cp.outputs = slices.Clone(r.order), maps.Clone(r.turnIdx), r.outputs.clone()
	cp.itemPos, cp.callTurns, cp.earliestMutatedTurn = maps.Clone(r.itemPos), maps.Clone(r.callTurns), len(r.order)
	return &cp
}

func (r *rolloutReducer) markTurnMutated(turnID string) {
	if idx, ok := r.turnIdx[turnID]; ok && idx < r.earliestMutatedTurn {
		r.earliestMutatedTurn = idx
	}
}

func (r *rolloutReducer) ensureTurn(turnID, native string, ref store.SourceRef, ordinal int) *turnRecord {
	if turnID == "" {
		turnID = "r" + strconv.Itoa(r.generated)
	}
	t := r.turns[turnID]
	if t == nil {
		if len(r.order) > 0 {
			prevID := r.order[len(r.order)-1]
			if prev := r.turns[prevID]; prev != nil && !isTerminal(prev.Status) {
				r.markTurnMutated(prevID)
			}
		}
		t = &turnRecord{ID: turnID, Order: len(r.order) + 1, OldArchive: r.forkHistoryActive}
		r.turnIdx[turnID], r.turns[turnID] = len(r.order), t
		r.order = append(r.order, turnID)
	} else if r.forkHistoryActive {
		t.OldArchive = true
	}
	r.markTurnMutated(turnID)
	if t.Key == "" {
		if native != "" {
			t.Key = provider.NativeKey(native)
		} else {
			t.Key = provider.PositionKey(r.fileKey, ordinal)
		}
		t.Sources = []store.SourceRef{ref}
	}
	if r.pendingUsage != nil {
		t.Usage = addUsage(t.Usage, r.pendingUsage)
		r.pendingUsage = nil
	}
	return t
}

func (r *rolloutReducer) checkOwnTurn(turnID string) {
	if (!r.forkHistoryActive && !r.forkTokenActive) || turnID == "" || strings.HasPrefix(turnID, "rollout-") {
		return
	}
	if r.forkParent != nil && r.forkParent.turns[turnID] {
		return
	}
	r.forkHistoryActive = false
	r.forkTokenActive = false
	if r.counter.High == nil && r.forkParent != nil && r.forkParent.lastTotal != nil {
		h := *r.forkParent.lastTotal
		r.counter.High = &h
	}
}

func (r *rolloutReducer) initFork() {
	if r.forkLoaded || r.forkedFrom == "" {
		return
	}
	r.forkLoaded = true
	r.forkHistoryActive = true
	if r.lookupFork == nil {
		return
	}
	if parent := r.lookupFork(r.forkedFrom, r.path); parent != nil {
		r.forkParent = parent
		r.forkTokenActive = len(parent.marks) > 0 || len(parent.totals) > 0 || len(parent.turns) > 0 || parent.lastTotal != nil
	}
}

func (r *rolloutReducer) Feed(line scan.JSONLLine) error {
	r.ordinal = line.Ordinal
	if line.Skipped {
		r.skippedRecords++
		r.parseError = cmp.Or(r.parseError, line.SkipReason)
		r.current = ""
		return nil
	}
	r.approxBytes += int64(len(line.Value))
	ref := store.SourceRef{
		FileID: r.fileID, Generation: r.generation, Offset: line.Offset,
		Length: line.Length, Ordinal: line.Ordinal, Digest: provider.SourceDigest8(line.Value),
	}
	var env rolloutEnvelope
	if err := json.Unmarshal(line.Value, &env); err != nil {
		if r.identified {
			r.skippedRecords++
			r.current = ""
			return nil
		}
		return provider.ErrSourceDecode.New("A Codex record has invalid field types")
	}
	if err := r.feedEnvelope(env, ref, line.Ordinal); err != nil {
		if errors.Is(err, provider.ErrSourceDecode) && r.identified && env.Type != "" && env.Type != "session_meta" {
			r.skippedRecords++
			r.current = ""
			return nil
		}
		return err
	}
	if at := provider.ParseTime(env.Timestamp); !at.IsZero() {
		if r.created.IsZero() || at.Before(r.created) {
			r.created = at
		}
		if at.After(r.updated) {
			r.updated = at
		}
	}
	return nil
}

func (r *rolloutReducer) feedEnvelope(env rolloutEnvelope, ref store.SourceRef, ordinal int) error {
	at := provider.ParseTime(env.Timestamp)
	touchEvent := func(t *turnRecord) {
		if t == nil || at.IsZero() {
			return
		}
		if t.FirstEvent.IsZero() || at.Before(t.FirstEvent) {
			t.FirstEvent = at
		}
		if at.After(t.LastEvent) {
			t.LastEvent = at
		}
	}
	switch env.Type {
	case "history_base":
		return provider.ErrUnsupportedFormat.New("Codex shared history_base lineage is not supported")

	case "session_meta":
		if err := r.applyMeta(env.Payload); err != nil {
			return err
		}
		r.threadID = cmp.Or(r.threadID, fallbackThreadID(r.path))
		if r.forkedFrom != "" {
			r.initFork()
		}

	case "turn_context":
		var p struct {
			TurnID string `json:"turn_id"`
			Model  string `json:"model"`
			CWD    string `json:"cwd"`
		}
		_ = json.Unmarshal(env.Payload, &p)
		r.cwd, r.lastModel = cmp.Or(r.cwd, p.CWD), cmp.Or(p.Model, r.lastModel)
		explicit := cmp.Or(env.TurnID, p.TurnID)
		r.checkOwnTurn(explicit)
		if explicit != "" {
			r.current = explicit
		}
		turn := r.ensureTurn(r.current, env.TurnID, ref, ordinal)
		if p.Model != "" {
			turn.Model = p.Model
		}
		touchEvent(turn)

	case "response_item":
		var payload codexItem
		if err := json.Unmarshal(env.Payload, &payload); err != nil {
			return provider.ErrSourceDecode.New("A Codex response item has invalid field types")
		}
		r.checkOwnTurn(env.TurnID)
		turnID := cmp.Or(env.TurnID, r.current)
		if turnID == "" {
			r.generated++
			turnID = "r" + strconv.Itoa(r.generated)
		}
		r.current = turnID
		turn := r.ensureTurn(turnID, env.TurnID, ref, ordinal)
		turn.ResponseModel = cmp.Or(turn.ResponseModel, payload.Model)
		touchEvent(turn)
		r.addItem(turn, r.makeEntry(&payload, turnID, env.Ordinal, ordinal, at, ref, "response"))

	case "compacted":
		var p struct {
			TurnID      string `json:"turn_id"`
			Message     string `json:"message"`
			Summary     string `json:"summary"`
			SummaryText string `json:"summary_text"`
			Text        string `json:"text"`
		}
		_ = json.Unmarshal(env.Payload, &p)
		explicit := cmp.Or(p.TurnID, env.TurnID)
		r.checkOwnTurn(explicit)
		turnID := cmp.Or(explicit, r.current)
		if turnID == "" {
			r.generated++
			turnID = "r" + strconv.Itoa(r.generated)
		}
		turn := r.ensureTurn(turnID, explicit, ref, ordinal)
		touchEvent(turn)
		item := &codexItem{Type: "contextCompaction", Message: cmp.Or(p.Message, p.Summary, p.SummaryText, p.Text, "Context compacted")}
		r.addItem(turn, r.makeEntry(item, turnID, env.Ordinal, ordinal, at, ref, "compacted"))

	case "token_usage_record":
		var p struct {
			TurnID string `json:"turn_id"`
		}
		_ = json.Unmarshal(env.Payload, &p)
		explicit := cmp.Or(p.TurnID, env.TurnID)
		r.checkOwnTurn(explicit)
		r.observeTokens(env.Payload, cmp.Or(explicit, r.current), explicit, at, ref, ordinal)

	case "event_msg":
		var p struct {
			Type   string         `json:"type"`
			TurnID string         `json:"turn_id"`
			Model  string         `json:"model"`
			Item   jsontext.Value `json:"item"`
			Info   jsontext.Value `json:"info"`
			Reason string         `json:"reason"`
		}
		if len(env.Payload) > 0 {
			if err := json.Unmarshal(env.Payload, &p); err != nil {
				return provider.ErrSourceDecode.New("A Codex event has invalid field types")
			}
		}
		explicit := cmp.Or(p.TurnID, env.TurnID)
		r.checkOwnTurn(explicit)
		turnID := cmp.Or(explicit, r.current)
		switch p.Type {
		case "task_started":
			if explicit == "" && r.current != "" && r.turns[r.current] != nil && isTerminal(r.turns[r.current].Status) {
				r.current, turnID = "", ""
			}
			if turnID == "" {
				r.generated++
				turnID = "r" + strconv.Itoa(r.generated)
			}
			r.current = turnID
			turn := r.ensureTurn(turnID, explicit, ref, ordinal)
			turn.Model = cmp.Or(turn.Model, p.Model)
			applyStatus(turn, provider.StatusRunning, at)
			if turn.Started.IsZero() && !at.IsZero() {
				turn.Started = at
			}
			touchEvent(turn)
		case "task_complete", "turn_aborted", "error":
			turn := r.ensureTurn(turnID, explicit, ref, ordinal)
			status := provider.StatusSucceeded
			if p.Type == "error" {
				status = provider.StatusFailed
			} else if p.Type == "turn_aborted" {
				status = provider.StatusInterrupted
				if p.Reason == "replaced" {
					status = provider.StatusCanceled
				}
				r.current = ""
			}
			applyStatus(turn, status, at)
			if turn.Completed.IsZero() && !at.IsZero() {
				turn.Completed = at
			}
			touchEvent(turn)
		case "item_completed":
			var completed codexItem
			if len(p.Item) > 0 {
				if err := json.Unmarshal(p.Item, &completed); err != nil {
					return provider.ErrSourceDecode.New("A completed Codex item has invalid field types")
				}
			}
			if turnID == "" {
				r.generated++
				turnID = "r" + strconv.Itoa(r.generated)
			}
			turn := r.ensureTurn(turnID, explicit, ref, ordinal)
			turn.ResponseModel = cmp.Or(turn.ResponseModel, completed.Model)
			touchEvent(turn)
			if len(p.Item) > 0 {
				r.addItem(turn, r.makeEntry(&completed, turnID, env.Ordinal, ordinal, at, ref, "completed"))
			}
		case "token_count":
			r.observeTokens(p.Info, turnID, explicit, at, ref, ordinal)
		}
	}
	return nil
}

func (r *rolloutReducer) observeTokens(raw jsontext.Value, turnID, explicit string, at time.Time, ref store.SourceRef, ordinal int) {
	touchTurnTime := func(t *turnRecord) {
		if t == nil || at.IsZero() {
			return
		}
		if t.FirstEvent.IsZero() || at.Before(t.FirstEvent) {
			t.FirstEvent = at
		}
		if at.After(t.LastEvent) {
			t.LastEvent = at
		}
	}
	total, last := parseTokenInfo(raw)
	if total == nil && last == nil {
		if t := r.turns[turnID]; t != nil {
			touchTurnTime(t)
			r.markTurnMutated(turnID)
		}
		return
	}
	if r.forkTokenActive && r.forkParent != nil {
		copied := (total != nil && last != nil && r.forkParent.marks[cxCheckpoint{*total, *last}]) ||
			(total != nil && last == nil && r.forkParent.totals[*total])
		if copied {
			h := *total
			r.counter.High = &h
			if !at.IsZero() {
				r.counter.HighAt = at
			}
			if t := r.turns[turnID]; t != nil {
				t.OldArchive = true
				touchTurnTime(t)
				r.markTurnMutated(turnID)
			}
			return
		}
		if len(r.forkParent.turns) == 0 && total != nil && r.forkParent.lastTotal != nil &&
			total.covers(*r.forkParent.lastTotal) && *total != *r.forkParent.lastTotal {
			r.forkTokenActive = false
			r.forkHistoryActive = false
			if r.counter.High == nil {
				h := *r.forkParent.lastTotal
				r.counter.High = &h
			}
		}
	}
	usage, stale := r.counter.observe(total, last, at)
	if !stale && turnID != "" {
		if t := r.turns[turnID]; t != nil {
			touchTurnTime(t)
			r.markTurnMutated(turnID)
		}
	}
	if usage == nil {
		return
	}
	if turnID == "" {
		r.pendingUsage = addUsage(r.pendingUsage, usage)
		return
	}
	if t := r.turns[turnID]; t != nil {
		t.Usage = addUsage(t.Usage, usage)
		touchTurnTime(t)
		r.markTurnMutated(turnID)
		return
	}
	t := r.ensureTurn(turnID, explicit, ref, ordinal)
	touchTurnTime(t)
	t.Usage = addUsage(t.Usage, usage)
}

func (r *rolloutReducer) makeEntry(payload *codexItem, turnID string, envOrd *int64, line int, at time.Time, ref store.SourceRef, role string) itemEntry {
	id := provider.RecordKey(payload.ID, r.fileKey, line)
	ref.NativeID, ref.Role, ref.Kind = id, role, payload.Type
	entry := itemEntry{
		ID: id, Typ: payload.Type, Step: stepKey(payload.ID, turnID, r.fileKey, envOrd, line),
		Ordinal: ordinalValue(envOrd), Time: at, CallID: payload.CallID, Ref: ref,
		Anchor: store.SourceRef{FileID: ref.FileID, Ordinal: ref.Ordinal}, Payload: payload,
	}
	entry.User = isUserItem(entry)
	entry.Input = entry.User && hasUserInput(payload)
	return entry
}

func (r *rolloutReducer) addItem(turn *turnRecord, entry itemEntry) {
	collectOutput(r.outputs, entry)
	if isOutputOnly(entry) {
		if entry.CallID != "" {
			if prevTurn, ok := r.callTurns[provider.NativeKey(entry.CallID)]; ok {
				r.markTurnMutated(prevTurn)
			}
		}
		return
	}
	switch strings.ToLower(entry.Typ) {
	case "function_call", "custom_tool_call", "commandexecution":
		key := entry.ID
		if entry.CallID != "" {
			key = provider.NativeKey(entry.CallID)
		}
		r.callTurns[key] = turn.ID
	}
	if mutTurn, ok := insertTurnItem(r.turns, r.itemPos, turn, entry); ok {
		r.markTurnMutated(mutTurn)
	}
}

func insertTurnItem(turns map[string]*turnRecord, itemPositions map[string]itemPos, turn *turnRecord, entry itemEntry) (string, bool) {
	if entry.ID != "" {
		if pos, ok := itemPositions[entry.ID]; ok {
			if ex := turns[pos.Turn]; ex != nil && pos.Index < len(ex.Items) {
				entry.Anchor, entry.Position = ex.Items[pos.Index].Anchor, ex.Items[pos.Index].Position
				ex.Items[pos.Index] = entry
				return pos.Turn, true
			}
		}
		entry.Position = turn.ItemCount
		turn.ItemCount++
		itemPositions[entry.ID] = itemPos{Turn: turn.ID, Index: len(turn.Items)}
	}
	turn.Items = append(turn.Items, entry)
	return turn.ID, true
}

func (r *rolloutReducer) applyMeta(raw jsontext.Value) error {
	var p struct {
		ID           string         `json:"id"`
		SessionID    string         `json:"session_id"`
		ForkedFromID string         `json:"forked_from_id"`
		CWD          string         `json:"cwd"`
		Title        string         `json:"title"`
		Model        string         `json:"model"`
		Timestamp    string         `json:"timestamp"`
		History      string         `json:"history_mode"`
		Source       jsontext.Value `json:"source"`
		Parent       string         `json:"parent_thread_id"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return provider.ErrSourceDecode.New("Codex session metadata has invalid field types")
	}
	r.threadID = cmp.Or(r.threadID, p.ID, p.SessionID)
	r.identified = r.identified || (p.ID != "" && p.ID == r.threadID) || (p.SessionID != "" && p.SessionID == r.threadID)
	info := parseSource(p.Source)
	r.mergeFrom(threadMeta{
		parent: cmp.Or(p.Parent, info.parent), forkedFrom: p.ForkedFromID, cwd: p.CWD,
		title: provider.FitText(p.Title, 200), nickname: info.nickname, role: info.role,
		historyMode: p.History, sessionModel: p.Model, created: provider.ParseTime(p.Timestamp),
		subagent: info.subagent,
	}, false)
	return nil
}

func (r *rolloutReducer) effectiveThreadID() string {
	return cmp.Or(r.threadID, fallbackThreadID(r.path))
}

func (r *rolloutReducer) sessionRef() store.SourceRef {
	return store.SourceRef{FileID: r.fileID, Generation: r.generation, Role: "session", NativeID: r.effectiveThreadID(), Ordinal: 1}
}

func (r *rolloutReducer) sourceFile() store.SourceFile {
	nativeID := ""
	if r.identified {
		nativeID = r.threadID
	}
	return store.SourceFile{
		LogicalID: r.fileID, Path: r.path, Format: r.format, NativeID: nativeID,
		Generation: r.generation, Identity: r.state.Identity, Size: r.state.Size,
		ModifiedNS: r.modifiedNS, AcceptedOffset: r.state.Offset, HeadTailHash: r.state.HeadTailHash,
		SkippedRecords: r.skippedRecords, ParseError: r.parseError,
	}
}

func parseSource(raw jsontext.Value) sourceInfo {
	if len(raw) == 0 {
		return sourceInfo{}
	}
	var typed struct {
		ParentThreadID string `json:"parent_thread_id"`
		Subagent       *struct {
			ThreadSpawn *struct {
				ParentThreadID string `json:"parent_thread_id"`
				AgentNickname  string `json:"agent_nickname"`
				AgentRole      string `json:"agent_role"`
			} `json:"thread_spawn"`
			Review string `json:"review"`
		} `json:"subagent"`
	}
	if json.Unmarshal(raw, &typed) != nil {
		return sourceInfo{}
	}
	info := sourceInfo{parent: typed.ParentThreadID}
	if typed.Subagent != nil {
		info.subagent = true
		if ts := typed.Subagent.ThreadSpawn; ts != nil {
			info.parent, info.nickname, info.role = cmp.Or(info.parent, ts.ParentThreadID), ts.AgentNickname, ts.AgentRole
		}
	}
	return info
}

func applyStatus(turn *turnRecord, status string, at time.Time) {
	if status == "" || (turn.Status != "" && isTerminal(turn.Status) && !isTerminal(status)) {
		return
	}
	if turn.Status != "" && !at.IsZero() && !turn.StatusAt.IsZero() && at.Before(turn.StatusAt) {
		return
	}
	turn.Status = status
	if !at.IsZero() {
		turn.StatusAt = at
	}
}

func isTerminal(status string) bool {
	return status == provider.StatusSucceeded || status == provider.StatusFailed || status == provider.StatusCanceled || status == provider.StatusInterrupted
}

func normalizeStatus(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "completed", "complete", "succeeded", "success":
		return provider.StatusSucceeded
	case "failed", "error", "errored":
		return provider.StatusFailed
	case "interrupted":
		return provider.StatusInterrupted
	case "cancelled", "canceled", "aborted":
		return provider.StatusCanceled
	default:
		return provider.StatusRunning
	}
}

func ordinalValue(value *int64) int64 {
	if value == nil {
		return 0
	}
	return *value
}

func stepKey(native, turn, segment string, ordinal *int64, line int) string {
	if native != "" {
		return native
	}
	if ordinal == nil {
		return segment + ":" + turn + ":line:" + strconv.Itoa(line)
	}
	generated := len(turn) > 1 && strings.HasPrefix(turn, "r")
	for _, c := range strings.TrimPrefix(turn, "r") {
		if c < '0' || c > '9' {
			generated = false
		}
	}
	if generated {
		return segment + ":" + turn + ":ordinal:" + strconv.FormatInt(*ordinal, 10)
	}
	return turn + ":ordinal:" + strconv.FormatInt(*ordinal, 10)
}

func turnKey(thread, key string) string {
	return "~t." + strings.TrimPrefix(provider.ScopedKey(thread, key), "~s.")
}

func sourceFileKey(path string) string {
	base := filepath.Base(path)
	lower := strings.ToLower(base)
	if strings.HasSuffix(lower, ".zst") {
		base, lower = base[:len(base)-4], lower[:len(lower)-4]
	}
	if strings.HasSuffix(lower, ".jsonl") {
		base = base[:len(base)-6]
	}
	return base
}

func rolloutFileID(path string) string { return "rollout:" + sourceFileKey(path) }

func isArchivedPath(path string) bool {
	return strings.Contains(filepath.ToSlash(path), "/archived_sessions/")
}

func fallbackThreadID(path string) string {
	parts := strings.Split(sourceFileKey(path), "-")
	if len(parts) >= 6 {
		return strings.Join(parts[len(parts)-5:], "-")
	}
	return sourceFileKey(path)
}
