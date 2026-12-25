package claude

import (
	"cmp"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vibeidle/morning/internal/morningcli/provider"
	"github.com/vibeidle/morning/internal/morningcli/scan"
	"github.com/vibeidle/morning/internal/morningcli/store"
)

type envelope struct {
	Type            string         `json:"type"`
	UUID            string         `json:"uuid"`
	ParentUUID      string         `json:"parentUuid"`
	RequestID       string         `json:"requestId"`
	SessionID       string         `json:"sessionId"`
	CWD             string         `json:"cwd"`
	Timestamp       string         `json:"timestamp"`
	IsSidechain     bool           `json:"isSidechain"`
	IsMeta          bool           `json:"isMeta"`
	AgentID         string         `json:"agentId"`
	Subtype         string         `json:"subtype"`
	CustomTitle     string         `json:"customTitle"`
	AITitle         string         `json:"aiTitle"`
	Message         jsontext.Value `json:"message"`
	CompactMetadata jsontext.Value `json:"compactMetadata"`
}

type message struct {
	ID                string         `json:"id"`
	Role              string         `json:"role"`
	Model             string         `json:"model"`
	Content           jsontext.Value `json:"content"`
	StopReason        string         `json:"stop_reason"`
	IsAPIErrorMessage bool           `json:"isApiErrorMessage"`
	Usage             *usage         `json:"usage"`
}

type usage struct {
	InputTokens              int64          `json:"input_tokens"`
	OutputTokens             int64          `json:"output_tokens"`
	CacheReadInputTokens     int64          `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int64          `json:"cache_creation_input_tokens"`
	CacheCreation            *cacheCreation `json:"cache_creation"`
}

type cacheCreation struct {
	Ephemeral5mInputTokens int64 `json:"ephemeral_5m_input_tokens"`
	Ephemeral1hInputTokens int64 `json:"ephemeral_1h_input_tokens"`
}

func (u usage) cacheWriteTokens() int64 {
	if u.CacheCreationInputTokens > 0 {
		return u.CacheCreationInputTokens
	}
	if u.CacheCreation != nil {
		return u.CacheCreation.Ephemeral5mInputTokens + u.CacheCreation.Ephemeral1hInputTokens
	}
	return 0
}

type contentBlock struct {
	Type      string         `json:"type"`
	Text      string         `json:"text"`
	Thinking  string         `json:"thinking"`
	ID        string         `json:"id"`
	Name      string         `json:"name"`
	Input     jsontext.Value `json:"input"`
	ToolUseID string         `json:"tool_use_id"`
	Content   jsontext.Value `json:"content"`
	IsError   bool           `json:"is_error"`
	Source    imageSource    `json:"source"`
}

type imageSource struct {
	Type      string `json:"type"`
	MediaType string `json:"media_type"`
	Data      string `json:"data"`
	URL       string `json:"url"`
}

type agentMeta struct {
	AgentType     string `json:"agentType"`
	Description   string `json:"description"`
	ParentAgentID string `json:"parentAgentId"`
	ToolUseID     string `json:"toolUseId"`
	SpawnDepth    int    `json:"spawnDepth"`
}

const maxMetaFileBytes = 4 << 20

// readMeta reads optional <transcript>.meta.json safely (M7):
// absent files and non-regular special files (e.g. FIFOs) return empty metadata without blocking;
// real read/permission errors on existing regular metadata files are propagated so the owner group is blocked.
func readMeta(path string) (agentMeta, error) {
	metaPath := strings.TrimSuffix(path, ".jsonl") + ".meta.json"
	info, err := os.Lstat(metaPath)
	if provider.IsNotExist(metaPath, err) {
		return agentMeta{}, nil
	}
	if err != nil {
		return agentMeta{}, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		info, err = os.Stat(metaPath)
		if provider.IsNotExist(metaPath, err) {
			return agentMeta{}, nil
		}
		if err != nil {
			return agentMeta{}, err
		}
	}
	if !info.Mode().IsRegular() {
		return agentMeta{}, nil
	}
	f, err := scan.OpenRegularFile(metaPath)
	if provider.IsNotExist(metaPath, err) {
		return agentMeta{}, nil
	}
	if err != nil {
		return agentMeta{}, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxMetaFileBytes))
	if err != nil {
		return agentMeta{}, err
	}
	var meta agentMeta
	_ = json.Unmarshal(raw, &meta)
	return meta, nil
}

type transcript struct {
	Source      store.SourceRef
	Path        string
	RootNative  string
	NativeID    string
	IsRoot      bool
	CWD         string
	Title       string
	FirstTime   time.Time
	LastTime    time.Time
	Inputs      []provider.Input
	Turns       []provider.Turn
	Anchors     map[string]string // toolUseID -> turn.NativeID
	UUIDAnchors map[string]string // record UUID -> turn.NativeID
	ParentUUID  string            // first non-empty parentUuid on subagent
	Preview     string
	PreviewTime time.Time
	PreviewTurn bool
	Meta        agentMeta
}

func (t *transcript) identity() (native, root string) {
	native = t.NativeID
	if native == "" {
		base := strings.TrimSuffix(filepath.Base(t.Path), ".jsonl")
		if t.IsRoot {
			native = base
		} else {
			native = strings.TrimPrefix(base, "agent-")
		}
	}
	return native, cmp.Or(t.RootNative, native)
}

func (t *transcript) observe(item envelope) {
	if t.RootNative == "" && item.SessionID != "" {
		t.RootNative = item.SessionID
	}
	if item.AgentID != "" {
		t.NativeID = item.AgentID
	}
	if item.CWD != "" {
		t.CWD = item.CWD
	}
	if !t.IsRoot && t.ParentUUID == "" && item.ParentUUID != "" {
		t.ParentUUID = item.ParentUUID
	}
	base := filepath.Base(t.Path)
	if strings.HasPrefix(base, "agent-") {
		t.IsRoot = false
	} else if t.NativeID == "" && item.SessionID != "" {
		t.NativeID = item.SessionID
		t.IsRoot = true
	}
	at := provider.ParseTime(item.Timestamp)
	if at.IsZero() {
		return
	}
	if t.FirstTime.IsZero() || at.Before(t.FirstTime) {
		t.FirstTime = at
	}
	if at.After(t.LastTime) {
		t.LastTime = at
	}
}

func (t *transcript) rememberPreview(text string, at time.Time, turn bool) {
	if text == "" || at.Before(t.PreviewTime) || (at.Equal(t.PreviewTime) && t.PreviewTurn && !turn) {
		return
	}
	t.Preview = strings.Clone(provider.FitText(text, provider.SessionContentBytes))
	t.PreviewTime = at
	t.PreviewTurn = turn
}

func (t *transcript) rememberTurn(turn provider.Turn) {
	var preview provider.PreviewBuilder
	for _, block := range turn.Blocks {
		preview.AddBlock(block)
	}
	t.rememberPreview(preview.String(), turn.Time, true)
}

// fileReducer is the SINGLE unified Claude reducer (C11):
// used identically for full scans from offset 0 AND warm LRU trailing-append continuation.
type fileReducer struct {
	path           string
	fileID         string
	generation     int64
	state          scan.JSONLState
	modifiedNS     int64
	metaStamp      string
	ordinal        int
	skippedRecords int
	parseError     string
	approxBytes    int64

	t         *transcript
	ref       store.SourceRef
	current   *provider.Turn
	inputID   string
	inputTime time.Time
	pending   map[string]int
	usage     usageSet
	stop      *stopMark
	lastAt    time.Time
}

type stopMark struct {
	Status string
	Failed bool
	Key    string
}

func newFileReducer(path, fileID string, generation int64) *fileReducer {
	isRoot := !strings.HasPrefix(filepath.Base(path), "agent-")
	t := &transcript{
		Path:        path,
		IsRoot:      isRoot,
		Anchors:     make(map[string]string),
		UUIDAnchors: make(map[string]string),
		Source:      store.SourceRef{FileID: fileID, Generation: generation, Role: "session", Ordinal: 1},
	}
	return &fileReducer{
		path:       path,
		fileID:     fileID,
		generation: generation,
		t:          t,
		pending:    make(map[string]int),
	}
}

func (r *fileReducer) reset(generation int64) {
	fresh := newFileReducer(r.path, r.fileID, generation)
	fresh.t.Meta = r.t.Meta
	*r = *fresh
}

// cloneForAppend creates an isolated copy of r so warm trailing appends never mutate committed LRU state
// before SQLite CommitBatch succeeds (M3/M5). Finalized Inputs/Turns slices are shallow-cloned with exact
// capacity so appending new records never aliases the committed cache.
func (r *fileReducer) cloneForAppend() *fileReducer {
	tCopy := *r.t
	tCopy.Inputs = slices.Clone(r.t.Inputs)
	tCopy.Turns = slices.Clone(r.t.Turns)
	tCopy.Anchors = maps.Clone(r.t.Anchors)
	tCopy.UUIDAnchors = maps.Clone(r.t.UUIDAnchors)

	cp := *r
	cp.state.HeadTailHash = slices.Clone(r.state.HeadTailHash)
	cp.t = &tCopy
	cp.pending = maps.Clone(r.pending)
	if len(r.usage.entries) > 0 {
		entries := make([]*usageEntry, len(r.usage.entries))
		for i, e := range r.usage.entries {
			ec := *e
			entries[i] = &ec
		}
		cp.usage.entries = entries
	}
	if r.current != nil {
		curCopy := *r.current
		curCopy.Blocks = make([]provider.Block, len(r.current.Blocks))
		for i, b := range r.current.Blocks {
			bCopy := b
			bCopy.SourceRefs = slices.Clone(b.SourceRefs)
			if b.Tool != nil {
				toolCopy := *b.Tool
				bCopy.Tool = &toolCopy
			}
			curCopy.Blocks[i] = bCopy
		}
		cp.current = &curCopy
	}
	if r.stop != nil {
		sCopy := *r.stop
		cp.stop = &sCopy
	}
	return &cp
}

// Feed consumes one JSONLLine (either valid JSON or a Skipped >64 MiB / malformed line).
// On Skipped lines (M14/D4), ordinal stays continuous and any active turn is broken so subsequent
// assistant replies cannot mistakenly attach to the previous turn.
func (r *fileReducer) Feed(line scan.JSONLLine) error {
	r.ordinal = line.Ordinal
	if line.Skipped {
		r.skippedRecords++
		if line.SkipReason == "record_too_large" {
			r.parseError = "One or more JSONL records exceeded the 64 MiB limit"
		} else {
			r.parseError = "One or more JSONL records are not valid JSON"
		}
		r.breakTurn()
		return nil
	}

	var item envelope
	if err := json.Unmarshal(line.Value, &item); err != nil {
		// Tolerant decode skip: keep ordinal continuous and record diagnostic.
		var partial struct {
			SessionID string `json:"sessionId"`
			AgentID   string `json:"agentId"`
		}
		if json.Unmarshal(line.Value, &partial) == nil {
			r.t.observe(envelope{SessionID: partial.SessionID, AgentID: partial.AgentID})
		}
		r.skippedRecords++
		r.parseError = "One or more Claude records have invalid field types"
		r.breakTurn()
		return nil
	}

	if item.Type == "fork-context-ref" || item.Subtype == "fork-context-ref" {
		return nil
	}

	r.ref = store.SourceRef{
		Ordinal:    line.Ordinal,
		FileID:     r.fileID,
		Generation: r.generation,
		Offset:     line.Offset,
		Length:     line.Length,
		NativeID:   item.UUID,
		Digest:     provider.SourceDigest8(line.Value),
	}
	recUUID := provider.RecordKey(item.UUID, r.fileID, line.Ordinal)

	var payload message
	if !(r.t.IsRoot && item.IsSidechain) &&
		(item.Type == "assistant" || (item.Type == "user" && !item.IsMeta && len(item.Message) > 0 && item.Message[0] == '{')) {
		if len(item.Message) > 0 && json.Unmarshal(item.Message, &payload) != nil {
			r.t.observe(item)
			r.skippedRecords++
			r.parseError = "One or more Claude messages have invalid field types"
			r.breakTurn()
			return nil
		}
	}

	r.t.observe(item)
	r.approxBytes += int64(len(line.Value))

	switch item.Type {
	case "user":
		if item.IsMeta || (r.t.IsRoot && item.IsSidechain) {
			return nil
		}
		r.user(item, recUUID)
	case "assistant":
		if r.t.IsRoot && item.IsSidechain {
			return nil
		}
		r.assistant(item, recUUID, payload)
	case "system":
		switch item.Subtype {
		case "compact_boundary":
			r.compaction(item, recUUID)
		case "stop_hook_summary":
			r.closeStop(false)
		}
	case "custom-title":
		if item.CustomTitle != "" {
			r.t.Title = strings.Clone(provider.FitText(item.CustomTitle, 200))
		}
	case "ai-title":
		if item.AITitle != "" {
			r.t.Title = strings.Clone(provider.FitText(item.AITitle, 200))
		}
	}
	return nil
}

func (r *fileReducer) breakTurn() {
	if r.stop != nil {
		r.closeStop(false)
	} else if r.current != nil {
		r.finalize(provider.StatusInterrupted, r.lastAt, false)
	}
	r.inputID = ""
	r.inputTime = time.Time{}
}

func (r *fileReducer) user(item envelope, recUUID string) {
	text, blocks := parseContent(item.Message)
	media := claudeMedia(r.ref.NativeID, blocks)
	at := provider.ParseTime(item.Timestamp)

	if text == "" && len(media) == 0 {
		for index, block := range blocks {
			if block.Type == "tool_result" {
				r.toolResult(block, index, at)
			}
		}
		return
	}

	if r.stop != nil {
		r.closeStop(false)
	} else if r.current != nil {
		r.finalize(provider.StatusInterrupted, r.lastAt, false)
	}
	for index, block := range blocks {
		if block.Type == "tool_result" {
			r.toolResult(block, index, at)
		}
	}
	msgKey := r.messageKey(recUUID)
	r.t.Inputs = append(r.t.Inputs, provider.Input{
		SourceRefs: r.references("input", 0),
		NativeID:   msgKey,
		Text:       text,
		Time:       at,
		Media:      media,
	})
	r.t.rememberPreview(text, at, false)
	r.inputID = msgKey
	r.inputTime = at
	if r.t.Title == "" {
		r.t.Title = provider.FirstLine(text)
	}
}

func (r *fileReducer) assistant(item envelope, recUUID string, payload message) {
	_, blocks := parseContent(item.Message)
	key := cmp.Or(payload.ID, recUUID)
	if r.stop != nil && r.stop.Key != key {
		r.closeStop(false)
	}
	at := provider.ParseTime(item.Timestamp)
	model := payload.Model
	if model == "<synthetic>" {
		model = ""
	}
	if r.current == nil {
		started := r.inputTime
		if started.IsZero() {
			started = at
		}
		r.current = &provider.Turn{
			NativeID:      r.messageKey(recUUID),
			Time:          at,
			Status:        provider.StatusRunning,
			ReplyToNative: r.inputID,
			InputMissing:  r.inputID == "",
			StartedAt:     started,
			Model:         model,
		}
		r.pending = make(map[string]int)
		r.usage = usageSet{}
	}
	if r.current.Time.IsZero() {
		r.current.Time = at
	}
	if !at.IsZero() && at.After(r.lastAt) {
		r.lastAt = at
	}
	if model != "" {
		r.current.Model = cmp.Or(r.current.Model, model)
	}
	if item.UUID != "" {
		r.t.UUIDAnchors[item.UUID] = r.current.NativeID
	}
	if payload.Usage != nil && payload.Model != "<synthetic>" {
		r.usage.add(payload.ID, item.RequestID, at, *payload.Usage)
	}

	for sourceIndex, block := range blocks {
		switch block.Type {
		case "text":
			if block.Text == "" {
				continue
			}
			r.current.Blocks = append(r.current.Blocks, provider.Block{
				SourceRefs: r.references("block", sourceIndex),
				NativeID:   provider.ContentKey(recUUID, sourceIndex),
				Step:       r.ref.NativeID,
				Type:       "text",
				Text:       block.Text,
				Time:       at,
			})
		case "thinking":
			if block.Thinking == "" {
				continue
			}
			r.current.Blocks = append(r.current.Blocks, provider.Block{
				SourceRefs: r.references("block", sourceIndex),
				NativeID:   provider.ContentKey(recUUID, sourceIndex),
				Step:       r.ref.NativeID,
				Type:       "reasoning",
				Text:       block.Thinking,
				Time:       at,
			})
		case "image":
			if media := claudeMedia(r.ref.NativeID, []contentBlock{block}); len(media) > 0 {
				r.current.Blocks = append(r.current.Blocks, provider.Block{
					SourceRefs: r.references("block", sourceIndex),
					NativeID:   provider.ContentKey(recUUID, sourceIndex),
					Step:       r.ref.NativeID,
					Type:       "image",
					Time:       at,
					Media:      media,
				})
			}
		case "tool_use":
			idx := len(r.current.Blocks)
			toolKey := provider.NativeKey(block.ID)
			if block.ID == "" {
				toolKey = provider.ContentKey(recUUID, sourceIndex)
			}
			r.current.Blocks = append(r.current.Blocks, provider.Block{
				SourceRefs: r.references("block", sourceIndex),
				NativeID:   toolKey,
				Step:       r.ref.NativeID,
				Type:       "tool",
				Time:       at,
				Tool: &provider.Tool{
					CallID:    block.ID,
					Name:      block.Name,
					Arguments: string(block.Input),
					Kind:      provider.KindForTool(block.Name),
					Status:    "running",
				},
			})
			r.pending[block.ID] = idx
			if block.ID != "" {
				r.t.Anchors[block.ID] = r.current.NativeID
			}
		case "tool_result":
			r.toolResult(block, sourceIndex, at)
		}
	}

	if payload.StopReason != "" && payload.StopReason != "tool_use" {
		failed := payload.IsAPIErrorMessage || payload.StopReason == "error"
		status := provider.StatusSucceeded
		if failed {
			status = provider.StatusFailed
		}
		r.stop = &stopMark{Status: status, Failed: failed, Key: key}
	}
}

func (r *fileReducer) toolResult(block contentBlock, selector int, at time.Time) {
	if r.current == nil {
		return
	}
	idx, ok := r.pending[block.ToolUseID]
	if !ok {
		return
	}
	delete(r.pending, block.ToolUseID)
	if !at.IsZero() && at.After(r.lastAt) {
		r.lastAt = at
	}
	if idx < 0 || idx >= len(r.current.Blocks) {
		return
	}
	tool := r.current.Blocks[idx].Tool
	if tool == nil {
		return
	}
	r.current.Blocks[idx].SourceRefs = append(r.current.Blocks[idx].SourceRefs, r.references("result", selector)...)
	tool.Output = parseResultContent(block.Content)
	tool.Status = "succeeded"
	if block.IsError {
		tool.Error = "The tool reported an error"
		tool.Failed = true
		tool.Status = "failed"
	}
}

func (r *fileReducer) compaction(item envelope, recUUID string) {
	if recUUID == "" {
		return
	}
	r.closeStop(false)
	if r.current != nil {
		r.finalize(provider.StatusInterrupted, r.lastAt, false)
	}
	at := provider.ParseTime(item.Timestamp)
	if !r.t.LastTime.IsZero() && at.IsZero() {
		at = r.t.LastTime
	}
	text := "Context compacted"
	var metadata struct {
		Summary string `json:"summary"`
	}
	if len(item.CompactMetadata) > 0 && json.Unmarshal(item.CompactMetadata, &metadata) == nil && metadata.Summary != "" {
		text = metadata.Summary
	}
	turn := provider.Turn{
		SourceRefs:   r.references("turn", 0),
		NativeID:     r.messageKey(recUUID),
		Time:         at,
		StartedAt:    at,
		Status:       provider.StatusSucceeded,
		InputMissing: true,
		Blocks: []provider.Block{{
			SourceRefs: r.references("compaction", 0),
			NativeID:   provider.ContentKey(recUUID, 0),
			Step:       r.ref.NativeID,
			Type:       "compaction",
			Text:       text,
			Time:       at,
		}},
	}
	r.t.Turns = append(r.t.Turns, turn)
	r.t.rememberTurn(turn)
}

func (r *fileReducer) closeStop(atEOF bool) {
	mark := r.stop
	if mark == nil {
		return
	}
	if r.current != nil && mark.Failed {
		r.current.Error = "The source reported an API error"
	}
	r.finalize(mark.Status, r.lastAt, atEOF)
}

func (r *fileReducer) finalize(status string, at time.Time, atEOF bool) {
	r.stop = nil
	if r.current == nil {
		return
	}
	r.current.Usage = r.usage.total()
	if len(r.pending) > 0 && status == provider.StatusSucceeded {
		if atEOF {
			status = provider.StatusRunning
		} else {
			status = provider.StatusInterrupted
		}
	}
	if status == provider.StatusInterrupted {
		for i := range r.current.Blocks {
			if t := r.current.Blocks[i].Tool; t != nil && (t.Status == "running" || t.Status == "pending") {
				t.Status = provider.StatusInterrupted
			}
		}
	}
	r.current.Status = status
	if !r.current.StartedAt.IsZero() && !at.IsZero() && at.After(r.current.StartedAt) {
		r.current.DurationMS = at.Sub(r.current.StartedAt).Milliseconds()
	}
	r.t.Turns = append(r.t.Turns, *r.current)
	r.t.rememberTurn(*r.current)
	r.current = nil
	r.inputID = ""
	r.inputTime = time.Time{}
	r.lastAt = time.Time{}
	r.pending = make(map[string]int)
}

func (r *fileReducer) references(role string, selector int) []store.SourceRef {
	ref := r.ref
	ref.Role = role
	ref.Selector = selector
	return []store.SourceRef{ref}
}

func (r *fileReducer) messageKey(key string) string {
	if r.t.IsRoot {
		return key
	}
	thread, _ := r.t.identity()
	return provider.ScopedKey(thread, key)
}

// Snapshot returns a deep copy of the transcript with any in-progress turn finalized on the copy,
// without mutating the live reducer so subsequent trailing appends produce byte-identical results (C11).
func (r *fileReducer) Snapshot() *transcript {
	tCopy := *r.t
	tCopy.Inputs = slices.Clone(r.t.Inputs)
	tCopy.Turns = slices.Clone(r.t.Turns)
	tCopy.Anchors = maps.Clone(r.t.Anchors)
	tCopy.UUIDAnchors = maps.Clone(r.t.UUIDAnchors)

	view := *r
	view.t = &tCopy
	if r.current != nil {
		curCopy := *r.current
		curCopy.Blocks = make([]provider.Block, len(r.current.Blocks))
		for i, b := range r.current.Blocks {
			bCopy := b
			bCopy.SourceRefs = slices.Clone(b.SourceRefs)
			if b.Tool != nil {
				toolCopy := *b.Tool
				bCopy.Tool = &toolCopy
			}
			curCopy.Blocks[i] = bCopy
		}
		view.current = &curCopy
		view.pending = maps.Clone(r.pending)
		if r.stop != nil {
			sCopy := *r.stop
			view.stop = &sCopy
		}
	}
	if view.stop != nil {
		view.closeStop(true)
	} else if view.current != nil {
		endAt := view.lastAt
		if endAt.IsZero() {
			endAt = view.t.LastTime
		}
		view.finalize(provider.StatusRunning, endAt, true)
	}
	tCopy.NativeID, tCopy.RootNative = tCopy.identity()
	tCopy.Source = store.SourceRef{FileID: r.fileID, Generation: r.generation, Role: "session", Ordinal: 1, NativeID: tCopy.NativeID}
	return &tCopy
}

// usageSet deduplicates Claude streaming incremental usage records by (message.id, requestId).
type usageSet struct {
	entries []*usageEntry
}

type usageEntry struct {
	id      string
	request string
	at      time.Time
	value   usage
}

func (s *usageSet) add(id, request string, at time.Time, value usage) {
	entry := s.findOrCreate(id, request)
	if entry == nil {
		s.entries = append(s.entries, &usageEntry{at: at, value: value})
		return
	}
	if entry.value == value || at.Before(entry.at) {
		return
	}
	entry.at, entry.value = at, value
}

func (s *usageSet) findOrCreate(id, request string) *usageEntry {
	if id == "" && request == "" {
		return nil
	}
	var branches []*usageEntry
	for _, e := range s.entries {
		if e.id == id && (id != "" || e.request == request) {
			branches = append(branches, e)
		}
	}
	for _, e := range branches {
		if e.request == request {
			return e
		}
	}
	if len(branches) == 1 {
		if request == "" {
			return branches[0]
		}
		if branches[0].request == "" {
			branches[0].request = request
			return branches[0]
		}
	}
	e := &usageEntry{id: id, request: request}
	s.entries = append(s.entries, e)
	return e
}

func (s *usageSet) total() *provider.Usage {
	if len(s.entries) == 0 {
		return nil
	}
	out := &provider.Usage{}
	for _, e := range s.entries {
		out.Input += e.value.InputTokens
		out.Output += e.value.OutputTokens
		out.CacheRead += e.value.CacheReadInputTokens
		out.CacheWrite += e.value.cacheWriteTokens()
	}
	return out
}

func claudeMedia(uuid string, blocks []contentBlock) []provider.Media {
	var result []provider.Media
	for index, block := range blocks {
		if block.Type != "image" {
			continue
		}
		native := uuid + ".image." + strconv.Itoa(index)
		var media provider.Media
		var ok bool
		switch block.Source.Type {
		case "base64":
			media, ok = provider.Base64Media(native, "", block.Source.MediaType, block.Source.Data)
		case "url":
			media, ok = provider.DataURLMedia(native, "", block.Source.URL)
		}
		if ok {
			result = append(result, media)
		}
	}
	return result
}

func parseContent(raw jsontext.Value) (string, []contentBlock) {
	if len(raw) == 0 {
		return "", nil
	}
	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		return text, []contentBlock{{Type: "text", Text: text}}
	}
	var payload struct {
		Role    string         `json:"role"`
		Content jsontext.Value `json:"content"`
	}
	if len(raw) > 0 && raw[0] == '{' {
		if err := json.Unmarshal(raw, &payload); err != nil {
			return "", nil
		}
		raw = payload.Content
	}
	if len(raw) > 0 && raw[0] == '"' {
		var inner string
		if err := json.Unmarshal(raw, &inner); err == nil {
			return inner, []contentBlock{{Type: "text", Text: inner}}
		}
	}
	var blocks []contentBlock
	if err := json.Unmarshal(raw, &blocks); err != nil {
		return "", nil
	}
	var texts []string
	for _, block := range blocks {
		if block.Type == "text" && block.Text != "" {
			texts = append(texts, block.Text)
		}
	}
	return strings.Join(texts, "\n\n"), blocks
}

func parseResultContent(raw jsontext.Value) string {
	if len(raw) == 0 {
		return ""
	}
	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		return text
	}
	var blocks []contentBlock
	if err := json.Unmarshal(raw, &blocks); err == nil {
		var parts []string
		for _, block := range blocks {
			if block.Type == "text" && block.Text != "" {
				parts = append(parts, block.Text)
			}
		}
		return strings.Join(parts, "")
	}
	return ""
}
