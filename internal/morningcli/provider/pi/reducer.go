package pi

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vibeidle/morning/internal/morningcli/provider"
	"github.com/vibeidle/morning/internal/morningcli/scan"
	"github.com/vibeidle/morning/internal/morningcli/store"
)

type sessionHeader struct {
	Type             string `json:"type"`
	Version          int    `json:"version"`
	ID               string `json:"id"`
	Timestamp        string `json:"timestamp"`
	CWD              string `json:"cwd"`
	ParentSession    string `json:"parentSession"`
	ParentSessionID  string `json:"parentSessionId"`
	ParentToolCallID string `json:"parentToolCallId"`
	ToolCallID       string `json:"toolCallId"`
	Agent            string `json:"agent"`
}

func (h sessionHeader) supported() bool {
	return h.Type == "session" && (h.Version == 2 || h.Version == 3)
}

type entry struct {
	skipped   bool
	ref       store.SourceRef
	Type      string         `json:"type"`
	ID        string         `json:"id"`
	ParentID  string         `json:"parentId"`
	Timestamp string         `json:"timestamp"`
	Message   jsontext.Value `json:"message"`
	Summary   string         `json:"summary"`
	Name      string         `json:"name"`
}

type message struct {
	Role       string         `json:"role"`
	Content    jsontext.Value `json:"content"`
	Timestamp  int64          `json:"timestamp"`
	Model      string         `json:"model"`
	StopReason string         `json:"stopReason"`
	ToolCallID string         `json:"toolCallId"`
	IsError    bool           `json:"isError"`
	Usage      *usage         `json:"usage"`
	Details    *toolDetails   `json:"details"`
	DurationMS int64          `json:"durationMs"`
	Error      jsontext.Value `json:"error"`
}

type toolDetails struct {
	SessionFile string `json:"sessionFile"`
	SessionID   string `json:"sessionId"`
	Agent       string `json:"agent"`
	Usage       *usage `json:"usage"`
	Results     []struct {
		Agent       string `json:"agent"`
		SessionFile string `json:"sessionFile"`
		SessionID   string `json:"sessionId"`
		Usage       *usage `json:"usage"`
	} `json:"results"`
}

type usage struct {
	Input      int64 `json:"input"`
	Output     int64 `json:"output"`
	CacheRead  int64 `json:"cacheRead"`
	CacheWrite int64 `json:"cacheWrite"`
	Reasoning  int64 `json:"reasoning"`
}

type contentBlock struct {
	Type      string         `json:"type"`
	Text      string         `json:"text"`
	Thinking  string         `json:"thinking"`
	ID        string         `json:"id"`
	Name      string         `json:"name"`
	Arguments jsontext.Value `json:"arguments"`
	Data      string         `json:"data"`
	MimeType  string         `json:"mimeType"`
	URL       string         `json:"url"`
}

type spawnLink struct {
	TurnNativeID, CallID, SessionFile, SessionID, Agent string
}

type toolRollup struct {
	TurnNativeID, CallID, SessionFile, SessionID string
	Usage                                        usage
}

// fileReducer is the SINGLE unified Pi reducer (C11) used identically for full scans,
// branched active-chain replays, and warm ByteLRU trailing appends.
type fileReducer struct {
	path, fileID        string
	generation          int64
	isRoot              bool
	state               scan.JSONLState
	modifiedNS          int64
	ordinal             int
	skippedRecords      int
	parseError          string
	approxBytes         int64
	header              sessionHeader
	hasHeader           bool
	since               time.Time // parentSession fork timestamp cutoff
	linear, branched    bool
	leaf                string
	nodes               map[string]string // nodeID -> parentID
	pendingSkipID       string
	pendingSkipAfter    string
	title, preview      string
	previewTime         time.Time
	previewTurn         bool
	previewOrder        int
	updatedAt           time.Time
	inputs              []provider.Input
	turns               []provider.Turn
	current             *provider.Turn
	currentEnd          time.Time
	lastInput           string
	inputTime           time.Time
	tools               map[string]int // callID -> turn index (-1 for current)
	spawnLinks          []spawnLink
	toolRollups         []toolRollup
	earliestMutatedTurn int
}

func newFileReducer(path, fileID string, generation int64, isRoot bool) *fileReducer {
	return &fileReducer{
		path: path, fileID: fileID, generation: generation, isRoot: isRoot, linear: true,
		nodes: make(map[string]string), tools: make(map[string]int),
	}
}

func (r *fileReducer) reset(generation int64) {
	*r = *newFileReducer(r.path, r.fileID, generation, r.isRoot)
}
func (r *fileReducer) nativeID() string       { return sessionID(r.header.ID, r.path) }
func (r *fileReducer) hasNode(id string) bool { _, ok := r.nodes[id]; return ok }

func (r *fileReducer) turnIDForCall(callID string) string {
	idx, ok := r.tools[callID]
	if !ok {
		return ""
	}
	if idx == -1 && r.current != nil {
		return r.current.NativeID
	}
	if idx >= 0 && idx < len(r.turns) {
		return r.turns[idx].NativeID
	}
	return ""
}

func (r *fileReducer) sessionRef(nativeID string) store.SourceRef {
	return store.SourceRef{FileID: r.fileID, Generation: r.generation, NativeID: nativeID, Role: "session", Ordinal: 1}
}

func (r *fileReducer) sourceFile(nativeID string) store.SourceFile {
	return store.SourceFile{
		LogicalID: r.fileID, Path: r.path, Format: "jsonl", NativeID: nativeID,
		Generation: r.generation, Identity: r.state.Identity, Size: r.state.Size,
		ModifiedNS: r.modifiedNS, AcceptedOffset: r.state.Offset, HeadTailHash: r.state.HeadTailHash,
		Fingerprint: r.leaf, SkippedRecords: r.skippedRecords, ParseError: r.parseError,
	}
}

func (r *fileReducer) cloneForAppend() *fileReducer {
	cp := *r
	cp.state.HeadTailHash = slices.Clone(r.state.HeadTailHash)
	cp.nodes, cp.tools = maps.Clone(r.nodes), maps.Clone(r.tools)
	cp.inputs, cp.turns = slices.Clone(r.inputs), slices.Clone(r.turns)
	cp.spawnLinks, cp.toolRollups = slices.Clone(r.spawnLinks), slices.Clone(r.toolRollups)
	cp.earliestMutatedTurn = len(r.turns)
	if r.current != nil {
		cp.current = cloneTurn(r.current)
	}
	return &cp
}

func (r *fileReducer) snapshot() *fileReducer {
	view := *r
	view.inputs, view.turns = slices.Clone(r.inputs), slices.Clone(r.turns)
	view.tools, view.toolRollups = maps.Clone(r.tools), slices.Clone(r.toolRollups)
	if r.current != nil {
		view.current = cloneTurn(r.current)
		endAt := view.currentEnd
		if endAt.IsZero() {
			endAt = view.current.Time
		}
		view.finalize(provider.StatusRunning, endAt)
	}
	return &view
}

func cloneTurn(t *provider.Turn) *provider.Turn {
	cp := *t
	cp.Blocks = make([]provider.Block, len(t.Blocks))
	for i, b := range t.Blocks {
		b.SourceRefs = slices.Clone(b.SourceRefs)
		if b.Tool != nil {
			tc := *b.Tool
			b.Tool = &tc
		}
		cp.Blocks[i] = b
	}
	if t.Usage != nil {
		u := *t.Usage
		cp.Usage = &u
	}
	return &cp
}

// Feed consumes one JSONLLine (valid or >64 MiB / malformed Skipped line) into the unified reducer.
func (r *fileReducer) Feed(line scan.JSONLLine) error {
	r.ordinal = line.Ordinal
	item, ok := r.parseLine(line)
	if !ok {
		return nil
	}
	_, dup := r.nodes[item.ID]
	isLinear := r.linear && !dup && ((r.leaf == "" && item.ParentID == "") || item.ParentID == r.leaf)
	r.nodes[item.ID], r.leaf = item.ParentID, item.ID
	if isLinear {
		r.reduceEntry(item)
	} else {
		r.linear, r.branched = false, true
	}
	return nil
}

func (r *fileReducer) parseLine(line scan.JSONLLine) (entry, bool) {
	if line.Skipped {
		r.skippedRecords++
		if line.SkipReason == "record_too_large" {
			r.parseError = "One or more JSONL records exceeded the 64 MiB limit"
		} else {
			r.parseError = "One or more JSONL records are not valid JSON"
		}
		return r.syntheticSkip(line.Ordinal), true
	}
	var item entry
	if json.Unmarshal(line.Value, &item) != nil {
		r.skippedRecords++
		r.parseError = "One or more Pi records have invalid field types"
		var id struct {
			Type     string `json:"type"`
			ID       string `json:"id"`
			ParentID string `json:"parentId"`
		}
		if json.Unmarshal(line.Value, &id) != nil || id.Type == "" || id.Type == "session" || id.ID == "" {
			return r.syntheticSkip(line.Ordinal), true
		}
		item = entry{ID: id.ID, ParentID: id.ParentID, skipped: true}
	}
	if item.Type == "session" {
		if r.hasHeader {
			r.linear, r.branched = false, true
		}
		var hdr sessionHeader
		if json.Unmarshal(line.Value, &hdr) == nil {
			r.header, r.hasHeader = hdr, true
			if hdr.ParentSession != "" && r.isRoot {
				r.since = provider.ParseTime(hdr.Timestamp)
			}
		}
		return entry{}, false
	}
	rawID := item.ID
	if rawID == "" && item.Type != "message" && item.Type != "compaction" && item.Type != "branch_summary" {
		return entry{}, false
	}
	item.ID = provider.RecordKey(rawID, r.fileID, line.Ordinal)
	if item.ParentID != "" {
		item.ParentID = provider.NativeKey(item.ParentID)
	}
	if r.pendingSkipID != "" {
		if item.ParentID == r.pendingSkipAfter || (item.ParentID != "" && !r.hasNode(item.ParentID)) {
			item.ParentID = r.pendingSkipID
		}
		r.pendingSkipID, r.pendingSkipAfter = "", ""
	}
	item.ref = store.SourceRef{
		FileID: r.fileID, Generation: r.generation, NativeID: rawID, Ordinal: line.Ordinal,
		Offset: line.Offset, Length: line.Length, Digest: provider.SourceDigest8(line.Value),
	}
	if item.Type == "message" && len(item.Message) > 0 {
		var payload message
		if json.Unmarshal(item.Message, &payload) != nil {
			r.skippedRecords++
			r.parseError = "One or more Pi messages have invalid field types"
			item = entry{ID: item.ID, ParentID: item.ParentID, ref: item.ref, skipped: true}
		}
	}
	r.approxBytes += int64(len(line.Value))
	return item, true
}

func (r *fileReducer) syntheticSkip(ordinal int) entry {
	prev, skipID := r.leaf, fmt.Sprintf("~skip.%d", ordinal)
	if r.pendingSkipID == "" {
		r.pendingSkipAfter = prev
	}
	r.pendingSkipID = skipID
	return entry{ID: skipID, ParentID: prev, skipped: true}
}

func replayActiveChain(ctx context.Context, sr *scan.StreamReader, path, fileID string, gen int64, isRoot bool, chain []string) (*fileReducer, scan.JSONLResult, error) {
	inChain := make(map[string]bool, len(chain))
	for _, id := range chain {
		inChain[id] = true
	}
	red, active := newFileReducer(path, fileID, gen, isRoot), make(map[string]entry, len(chain))
	res, err := sr.ReadStream(ctx, path, scan.JSONLState{}, 0, func(line scan.JSONLLine) error {
		red.ordinal = line.Ordinal
		if item, ok := red.parseLine(line); ok {
			red.nodes[item.ID], red.leaf = item.ParentID, item.ID
			if inChain[item.ID] {
				active[item.ID] = item
			}
		}
		return nil
	})
	if err != nil {
		return nil, res, err
	}
	for _, id := range chain {
		if item, ok := active[id]; ok {
			red.reduceEntry(item)
		}
	}
	red.linear, red.branched = true, false
	return red, res, nil
}

func (r *fileReducer) messageKey(recKey string) string {
	if r.isRoot {
		return recKey
	}
	return provider.ScopedKey(r.nativeID(), recKey)
}

func (r *fileReducer) finalize(status string, endAt time.Time) {
	if r.current == nil {
		return
	}
	turn := r.current
	if turn.Status != provider.StatusFailed {
		turn.Status = status
	}
	if turn.Status == provider.StatusInterrupted {
		for i := range turn.Blocks {
			if t := turn.Blocks[i].Tool; t != nil && (t.Status == "running" || t.Status == "pending") {
				t.Status = provider.StatusInterrupted
			}
		}
	}
	if !turn.StartedAt.IsZero() && !endAt.IsZero() && endAt.After(turn.StartedAt) {
		turn.DurationMS = endAt.Sub(turn.StartedAt).Milliseconds()
	}
	idx := len(r.turns)
	r.turns = append(r.turns, *turn)
	for _, b := range turn.Blocks {
		if b.Tool != nil && b.Tool.CallID != "" {
			r.tools[b.Tool.CallID] = idx
		}
	}
	var pb provider.PreviewBuilder
	for _, b := range turn.Blocks {
		pb.AddBlock(b)
	}
	r.rememberPreview(pb.String(), turn.Time, true, idx)
	if turn.Time.After(r.updatedAt) {
		r.updatedAt = turn.Time
	}
	r.current, r.currentEnd = nil, time.Time{}
}

func (r *fileReducer) rememberPreview(text string, at time.Time, turn bool, order int) {
	if text != "" && (at.After(r.previewTime) || (at.Equal(r.previewTime) && (!r.previewTurn || (turn && order >= r.previewOrder)))) {
		r.preview = strings.Clone(provider.FitText(text, provider.SessionContentBytes))
		r.previewTime, r.previewTurn, r.previewOrder = at, turn, order
	}
}

func (r *fileReducer) reduceEntry(item entry) {
	if item.skipped {
		r.finalize(provider.StatusInterrupted, r.currentEnd)
		r.lastInput, r.inputTime = "", time.Time{}
		return
	}
	at := provider.ParseTime(item.Timestamp)
	switch item.Type {
	case "session_info":
		if item.Name != "" {
			r.title = item.Name
		}
	case "message":
		var payload message
		if len(item.Message) == 0 || json.Unmarshal(item.Message, &payload) != nil {
			if len(item.Message) > 0 {
				r.finalize(provider.StatusInterrupted, r.currentEnd)
				r.lastInput, r.inputTime = "", time.Time{}
			}
			return
		}
		if payload.Timestamp > 0 && at.IsZero() {
			at = provider.ParseMillis(payload.Timestamp)
		}
		if !r.since.IsZero() && !at.IsZero() && at.Before(r.since) {
			return
		}
		recKey := provider.RecordKey(item.ref.NativeID, item.ref.FileID, item.ref.Ordinal)
		msgKey := r.messageKey(recKey)
		switch payload.Role {
		case "user":
			r.finalize(provider.StatusInterrupted, r.currentEnd)
			text, media := userText(payload.Content), piMedia(cmp.Or(item.ref.NativeID, item.ID), payload.Content)
			if text == "" && len(media) == 0 {
				return
			}
			r.inputs = append(r.inputs, provider.Input{SourceRefs: item.references("input", 0), NativeID: msgKey, Text: text, Time: at, Media: media})
			if at.After(r.updatedAt) {
				r.updatedAt = at
			}
			r.lastInput, r.inputTime = msgKey, at
			r.title = cmp.Or(r.title, provider.FirstLine(text))
			r.rememberPreview(text, at, false, 0)
		case "assistant":
			if r.current == nil {
				started := at
				if !r.inputTime.IsZero() {
					started = r.inputTime
				}
				r.current = &provider.Turn{
					SourceRefs: item.references("turn", 0), NativeID: msgKey, Time: at, StartedAt: started,
					Status: provider.StatusRunning, ReplyToNative: r.lastInput, Model: payload.Model, DurationMS: payload.DurationMS,
				}
				r.currentEnd = at
			}
			turn := r.current
			turn.Model = cmp.Or(turn.Model, payload.Model)
			turn.Usage = addUsage(turn.Usage, payload.Usage)
			if payload.DurationMS > 0 {
				turn.DurationMS = payload.DurationMS
			}
			if !at.IsZero() && at.After(r.currentEnd) {
				r.currentEnd = at
			}
			start := len(turn.Blocks)
			appendContent(turn, item, payload.Content, at)
			for i := start; i < len(turn.Blocks); i++ {
				turn.Blocks[i].Position = i
				if b := turn.Blocks[i]; b.Tool != nil && b.Tool.CallID != "" {
					r.tools[b.Tool.CallID] = -1
				}
			}
			hasErr := len(payload.Error) > 0 && string(payload.Error) != "null" && string(payload.Error) != `""`
			if hasErr || strings.EqualFold(payload.StopReason, "error") {
				turn.Status, turn.Error = provider.StatusFailed, "The source reported an error"
				r.finalize(provider.StatusFailed, r.currentEnd)
				return
			}
			switch strings.ToLower(payload.StopReason) {
			case "", "tooluse":
			case "aborted", "cancelled", "canceled", "interrupted":
				r.finalize(provider.StatusInterrupted, r.currentEnd)
			default:
				r.finalize(provider.StatusSucceeded, r.currentEnd)
			}
		case "toolResult":
			idx, ok := r.tools[payload.ToolCallID]
			if !ok {
				return
			}
			var target *provider.Turn
			if idx == -1 {
				target = r.current
				if !at.IsZero() && at.After(r.currentEnd) {
					r.currentEnd = at
				}
			} else if idx >= 0 && idx < len(r.turns) {
				r.turns[idx] = *cloneTurn(&r.turns[idx])
				target, r.earliestMutatedTurn = &r.turns[idx], min(r.earliestMutatedTurn, idx)
			}
			if target != nil {
				attachResult(target, payload.Content, payload.ToolCallID, payload.IsError, item.references("result", 0))
				r.recordToolSubagentMeta(target.NativeID, payload)
			}
		}
	case "compaction", "branch_summary":
		if !r.since.IsZero() && !at.IsZero() && at.Before(r.since) {
			return
		}
		if item.Type == "compaction" {
			r.finalize(provider.StatusInterrupted, r.currentEnd)
		} else if item.Summary == "" {
			return
		}
		recKey := provider.RecordKey(item.ref.NativeID, item.ref.FileID, item.ref.Ordinal)
		turn := provider.Turn{
			SourceRefs: item.references("turn", 0), NativeID: r.messageKey(recKey), Time: at, StartedAt: at,
			Status: provider.StatusSucceeded, ReplyToNative: r.lastInput, InputMissing: r.lastInput == "",
			Blocks: []provider.Block{{
				SourceRefs: item.references("summary", 0), NativeID: provider.ContentKey(recKey, 0),
				Step: cmp.Or(item.ref.NativeID, item.ID), Type: "compaction",
				Text: cmp.Or(item.Summary, "Context compacted"), Time: at,
			}},
		}
		r.turns = append(r.turns, turn)
		if at.After(r.updatedAt) {
			r.updatedAt = at
		}
	}
}

func (r *fileReducer) recordToolSubagentMeta(turnID string, payload message) {
	add := func(sf, sid, agent string, u *usage) {
		if sf != "" || sid != "" {
			r.spawnLinks = append(r.spawnLinks, spawnLink{turnID, payload.ToolCallID, sf, sid, agent})
		}
		if u != nil {
			r.toolRollups = append(r.toolRollups, toolRollup{turnID, payload.ToolCallID, sf, sid, *u})
		}
	}
	if payload.Usage != nil {
		add("", "", "", payload.Usage)
	}
	if d := payload.Details; d != nil {
		add(d.SessionFile, d.SessionID, d.Agent, d.Usage)
		for _, res := range d.Results {
			add(res.SessionFile, res.SessionID, res.Agent, res.Usage)
		}
	}
}

func (item entry) references(role string, selector int) []store.SourceRef {
	ref := item.ref
	ref.Role, ref.Selector = role, selector
	return []store.SourceRef{ref}
}

func ancestry(nodes map[string]string, leaf string) ([]string, bool) {
	var chain []string
	seen, complete := make(map[string]bool), false
	for id := leaf; id != ""; {
		if seen[id] {
			return chain, false
		}
		seen[id] = true
		parent, ok := nodes[id]
		if !ok {
			return chain, false
		}
		chain = append(chain, id)
		id = parent
		complete = id == ""
	}
	slices.Reverse(chain)
	return chain, complete
}

func piMedia(entryID string, raw jsontext.Value) []provider.Media {
	var blocks []contentBlock
	if len(raw) == 0 || json.Unmarshal(raw, &blocks) != nil {
		return nil
	}
	var result []provider.Media
	for index, block := range blocks {
		if !strings.EqualFold(block.Type, "image") {
			continue
		}
		native := entryID + ".image." + strconv.Itoa(index)
		media, ok := provider.Base64Media(native, "", block.MimeType, block.Data)
		if !ok {
			media, ok = provider.DataURLMedia(native, "", block.URL)
		}
		if !ok {
			media, ok = provider.FileMedia(native, "", block.URL)
		}
		if ok {
			result = append(result, media)
		}
	}
	return result
}

func appendContent(turn *provider.Turn, item entry, raw jsontext.Value, at time.Time) {
	if len(raw) == 0 {
		return
	}
	entryID := cmp.Or(item.ref.NativeID, provider.RecordKey("", item.ref.FileID, item.ref.Ordinal))
	key := provider.RecordKey(item.ref.NativeID, item.ref.FileID, item.ref.Ordinal)
	var blocks []contentBlock
	if json.Unmarshal(raw, &blocks) != nil {
		var text string
		if json.Unmarshal(raw, &text) == nil && text != "" {
			turn.Blocks = append(turn.Blocks, provider.Block{SourceRefs: item.references("block", 0), NativeID: provider.ContentKey(key, 0), Step: entryID, Type: "text", Text: text, Time: at})
		}
		return
	}
	for index, block := range blocks {
		native, refs := provider.ContentKey(key, index), item.references("block", index)
		switch strings.ToLower(block.Type) {
		case "text":
			if block.Text != "" {
				turn.Blocks = append(turn.Blocks, provider.Block{SourceRefs: refs, NativeID: native, Step: entryID, Type: "text", Text: block.Text, Time: at})
			}
		case "thinking":
			if block.Thinking != "" {
				turn.Blocks = append(turn.Blocks, provider.Block{SourceRefs: refs, NativeID: native, Step: entryID, Type: "reasoning", Text: block.Thinking, Time: at})
			}
		case "image":
			media, ok := provider.DataURLMedia(native, "", block.URL)
			if !ok {
				media, ok = provider.Base64Media(native, "", block.MimeType, block.Data)
			}
			if ok {
				turn.Blocks = append(turn.Blocks, provider.Block{SourceRefs: refs, NativeID: native, Step: entryID, Type: "image", Time: at, Media: []provider.Media{media}})
			}
		case "toolcall":
			if block.ID != "" {
				native = provider.NativeKey(block.ID)
			}
			turn.Blocks = append(turn.Blocks, provider.Block{
				SourceRefs: refs, NativeID: native, Step: entryID, Type: "tool", Time: at,
				Tool: &provider.Tool{CallID: block.ID, Name: block.Name, Kind: provider.KindForTool(block.Name), Arguments: stringOrRaw(block.Arguments), Status: "running"},
			})
		}
	}
}

func attachResult(turn *provider.Turn, raw jsontext.Value, callID string, isError bool, refs []store.SourceRef) {
	if turn == nil || len(raw) == 0 || callID == "" {
		return
	}
	text := userText(raw)
	for index := len(turn.Blocks) - 1; index >= 0; index-- {
		b := &turn.Blocks[index]
		if b.Type != "tool" || b.Tool == nil || b.Tool.CallID != callID {
			continue
		}
		b.Tool.Output, b.SourceRefs, b.Tool.Status = text, append(b.SourceRefs, refs...), "succeeded"
		if isError {
			b.Tool.Error, b.Tool.Failed, b.Tool.Status = "The tool reported an error", true, "failed"
		}
		return
	}
}

func userText(raw jsontext.Value) string {
	if len(raw) == 0 {
		return ""
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	var blocks []contentBlock
	if json.Unmarshal(raw, &blocks) != nil {
		return ""
	}
	var parts []string
	for _, b := range blocks {
		if b.Text != "" {
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, "\n\n")
}

func sessionID(header, path string) string {
	if header != "" {
		return header
	}
	base := strings.TrimSuffix(filepath.Base(path), ".jsonl")
	if i := strings.LastIndex(base, "_"); i >= 0 && i+1 < len(base) {
		return base[i+1:]
	}
	return base
}

func addUsage(cur *provider.Usage, v *usage) *provider.Usage {
	if v == nil {
		return cur
	}
	if cur == nil {
		return &provider.Usage{Input: v.Input, Output: v.Output, CacheRead: v.CacheRead, CacheWrite: v.CacheWrite, Reasoning: v.Reasoning}
	}
	cur.Input += v.Input
	cur.Output += v.Output
	cur.CacheRead += v.CacheRead
	cur.CacheWrite += v.CacheWrite
	cur.Reasoning += v.Reasoning
	return cur
}

func stringOrRaw(raw jsontext.Value) string {
	if len(raw) == 0 {
		return ""
	}
	if raw.Kind() == '"' {
		var text string
		if json.Unmarshal(raw, &text) == nil {
			if jsontext.Value(text).IsValid() {
				return text
			}
			encoded, _ := json.Marshal(text)
			return string(encoded)
		}
	}
	return string(raw)
}
