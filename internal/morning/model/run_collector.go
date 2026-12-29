package model

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"slices"
	"strings"
	"sync"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
)

// RunOutput records a workspace document or table created or modified by committed writes during a Run.
type RunOutput struct {
	NodeID   base.WorkspaceNodeID `json:"nodeID"`
	Kind     string               `json:"kind"`
	Path     string               `json:"path"`
	Inserted int                  `json:"inserted,omitzero"`
	Updated  int                  `json:"updated,omitzero"`
}

// MarshalJSONTo always emits "inserted" for table outputs (including 0) so callers and UI can distinguish 0-row table writes from documents.
func (o RunOutput) MarshalJSONTo(enc *jsontext.Encoder) error {
	if o.Kind == "table" {
		type tableRunOutput struct {
			NodeID   base.WorkspaceNodeID `json:"nodeID"`
			Kind     string               `json:"kind"`
			Path     string               `json:"path"`
			Inserted int                  `json:"inserted"`
			Updated  int                  `json:"updated,omitzero"`
		}
		return json.MarshalEncode(enc, tableRunOutput(o))
	}
	type alias RunOutput
	return json.MarshalEncode(enc, alias(o))
}

// RunGap records an unrecovered message-window failure (e.g. from analyze.map) for transparent coverage reporting.
type RunGap struct {
	ChannelID  base.ChannelID `json:"channelID,omitempty"`
	SessionID  string         `json:"sessionID,omitempty"`
	Start      string         `json:"start"`
	End        string         `json:"end"`
	StartMsgID string         `json:"startMsgID,omitempty"`
	EndMsgID   string         `json:"endMsgID,omitempty"`
	Error      string         `json:"error"`
}

// RunCoverageTotals summarizes deduplicated message coverage across all analyze.map calls within one Run.
type RunCoverageTotals struct {
	RawMessages       int `json:"rawMessages"`
	FilteredNoise     int `json:"filteredNoise"`
	SucceededMessages int `json:"succeededMessages"`
	FailedMessages    int `json:"failedMessages"`
}

// RunGapMessage identifies one message belonging to a failed chunk/sub-chunk for in-memory gap reduction.
type RunGapMessage struct {
	ID   string
	Time time.Time
}

// RunGapObservation carries a RunGap alongside its ordered message IDs (if message-scoped).
type RunGapObservation struct {
	Gap      RunGap
	Messages []RunGapMessage
}

// RunAnalyzeCoverageObservation reports one (channelID, sessionID) analyze.map pass to RunCollector.
type RunAnalyzeCoverageObservation struct {
	ChannelID    base.ChannelID
	SessionID    string
	RawMsgIDs    []string
	NoiseMsgIDs  []string
	SucceededIDs []string
	FailedGaps   []RunGapObservation
	Complete     bool
	RangeStart   time.Time
	RangeEnd     time.Time
}

// RunFacts holds authoritative system-collected facts persisted independently of business return values.
type RunFacts struct {
	Outputs            []RunOutput        `json:"outputs,omitempty"`
	InsertedRows       int64              `json:"insertedRows,omitzero"`
	Usage              *llm.Usage         `json:"usage,omitempty"`
	Gaps               []RunGap           `json:"gaps,omitempty"`
	CoverageTotals     *RunCoverageTotals `json:"runTotals,omitempty"`
	AgentLoopSessionID string             `json:"agentLoopSessionID,omitempty"`
}

// RunWriteObservation captures one committed workspace write item resolved against its node inside the write transaction.
type RunWriteObservation struct {
	NodeID  base.WorkspaceNodeID
	Kind    string
	Path    string
	Action  string
	Status  string
	RowID   base.WorkspaceRowID
	Deleted bool
}

type trackedRunGap struct {
	gap  RunGap
	msgs []RunGapMessage
}

type runSessionCoverage struct {
	rawIDs       map[string]struct{}
	noiseIDs     map[string]struct{}
	succeededIDs map[string]struct{}
	failedIDs    map[string]struct{}
	activeGaps   []trackedRunGap
}

func newRunSessionCoverage() *runSessionCoverage {
	return &runSessionCoverage{
		rawIDs:       make(map[string]struct{}),
		noiseIDs:     make(map[string]struct{}),
		succeededIDs: make(map[string]struct{}),
		failedIDs:    make(map[string]struct{}),
	}
}

// RunCollector aggregates committed workspace outputs, unique inserted rows, deduplicated analysis coverage, and cumulative LLM usage for a single Run.
type RunCollector struct {
	mu                 sync.Mutex
	order              []base.WorkspaceNodeID
	outputs            map[base.WorkspaceNodeID]*RunOutput
	seenInserted       map[[2]string]struct{}
	usage              *llm.Usage
	windowGaps         []RunGap
	sessionOrder       []SessionRef
	sessionCoverage    map[SessionRef]*runSessionCoverage
	agentLoopSessionID string
}

// NewRunCollector constructs an empty RunCollector.
func NewRunCollector() *RunCollector {
	return &RunCollector{
		outputs:         make(map[base.WorkspaceNodeID]*RunOutput),
		seenInserted:    make(map[[2]string]struct{}),
		sessionCoverage: make(map[SessionRef]*runSessionCoverage),
	}
}

type runCollectorKey struct{}

// WithRunCollector attaches a RunCollector to ctx for single commit-point fact collection.
func WithRunCollector(ctx context.Context, collector *RunCollector) context.Context {
	if collector == nil {
		return ctx
	}
	return context.WithValue(ctx, runCollectorKey{}, collector)
}

// RunCollectorFrom returns the RunCollector attached to ctx, or nil outside a Run.
func RunCollectorFrom(ctx context.Context) *RunCollector {
	v, _ := ctx.Value(runCollectorKey{}).(*RunCollector)
	return v
}

// Record incorporates committed write observations from a non-replayed receipt commit.
func (c *RunCollector) Record(observations []RunWriteObservation) {
	if c == nil || len(observations) == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	ensure := func(nodeID base.WorkspaceNodeID, kind, path string, bumpRecency bool) *RunOutput {
		entry, ok := c.outputs[nodeID]
		if !ok {
			entry = &RunOutput{NodeID: nodeID, Kind: kind, Path: path}
			c.outputs[nodeID] = entry
			c.order = append(c.order, nodeID)
			return entry
		}
		if kind != "" {
			entry.Kind = kind
		}
		if path != "" {
			entry.Path = path
		}
		if bumpRecency && len(c.order) > 0 && c.order[len(c.order)-1] != nodeID {
			c.order = slices.DeleteFunc(c.order, func(id base.WorkspaceNodeID) bool { return id == nodeID })
			c.order = append(c.order, nodeID)
		}
		return entry
	}

	removeNode := func(nodeID base.WorkspaceNodeID) {
		if _, ok := c.outputs[nodeID]; ok {
			delete(c.outputs, nodeID)
			c.order = slices.DeleteFunc(c.order, func(id base.WorkspaceNodeID) bool { return id == nodeID })
		}
	}

	for _, obs := range observations {
		if obs.NodeID == "" {
			continue
		}
		if obs.Deleted {
			if obs.RowID == "" {
				removeNode(obs.NodeID)
				if obs.Action == "deleteSubtree" && obs.Path != "" {
					dir := strings.TrimSuffix(obs.Path, "/")
					prefix := dir + "/"
					var doomed []base.WorkspaceNodeID
					for id, entry := range c.outputs {
						if entry.Path == dir || strings.HasPrefix(entry.Path, prefix) {
							doomed = append(doomed, id)
						}
					}
					for _, id := range doomed {
						removeNode(id)
					}
				}
			}
			continue
		}
		if obs.Action == "relocate" {
			if entry, ok := c.outputs[obs.NodeID]; ok && obs.Path != "" {
				entry.Path = obs.Path
			}
			continue
		}
		if obs.Kind != "document" && obs.Kind != "table" && obs.Kind != "dashboard" {
			continue
		}
		if obs.Status != "applied" && obs.Status != "unchanged" {
			continue
		}
		bump := obs.Status == "applied"
		switch obs.Action {
		case "insert":
			if obs.Kind != "table" || obs.Status != "applied" || obs.RowID == "" {
				continue
			}
			entry := ensure(obs.NodeID, obs.Kind, obs.Path, true)
			key := [2]string{string(obs.NodeID), string(obs.RowID)}
			if _, dup := c.seenInserted[key]; !dup {
				c.seenInserted[key] = struct{}{}
				entry.Inserted++
			}
		case "update":
			if obs.RowID != "" {
				if obs.Kind != "table" || obs.Status != "applied" {
					continue
				}
				entry := ensure(obs.NodeID, obs.Kind, obs.Path, true)
				entry.Updated++
			} else if obs.Kind == "document" {
				ensure(obs.NodeID, obs.Kind, obs.Path, bump)
			}
		case "delete":
			if obs.Kind == "table" && obs.Status == "applied" && obs.RowID != "" {
				ensure(obs.NodeID, obs.Kind, obs.Path, true)
			}
		case "deleteWhere":
			if obs.Kind == "table" && obs.Status == "applied" {
				ensure(obs.NodeID, obs.Kind, obs.Path, true)
			}
		case "write":
			if obs.Kind == "document" || obs.Kind == "dashboard" {
				ensure(obs.NodeID, obs.Kind, obs.Path, bump)
			}
		case "add":
			if obs.Kind == "document" {
				ensure(obs.NodeID, obs.Kind, obs.Path, bump)
			} else if obs.Kind == "table" && obs.Status == "applied" {
				ensure(obs.NodeID, obs.Kind, obs.Path, true)
			}
		case "createTable":
			if obs.Kind == "table" {
				ensure(obs.NodeID, obs.Kind, obs.Path, bump)
			}
		case "move":
			ensure(obs.NodeID, obs.Kind, obs.Path, bump)
		case "rename", "configure", "removeOption", "convertField", "removeField", "tableSettings",
			"createView", "updateView", "deleteView", "duplicateView":
			if obs.Kind == "table" && obs.Status == "applied" {
				ensure(obs.NodeID, obs.Kind, obs.Path, true)
			}
		}
	}
}

// RecordTableTarget ensures a targeted Library table appears in Outputs with explicit inserted: 0 even if 0 rows were written.
func (c *RunCollector) RecordTableTarget(nodeID base.WorkspaceNodeID, path string) {
	if c == nil || nodeID == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if entry, ok := c.outputs[nodeID]; ok {
		if entry.Kind == "" {
			entry.Kind = "table"
		}
		if path != "" {
			entry.Path = path
		}
		return
	}
	c.outputs[nodeID] = &RunOutput{NodeID: nodeID, Kind: "table", Path: path}
	c.order = append(c.order, nodeID)
}

// AddUsage accumulates token usage across turns and nested analysis calls.
func (c *RunCollector) AddUsage(u *llm.Usage) {
	if c == nil || u == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.usage = llm.AddUsage(c.usage, u)
}

// AddGaps records unrecovered window-level analysis failures for trace coverage reporting.
func (c *RunCollector) AddGaps(gaps ...RunGap) {
	if c == nil || len(gaps) == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, g := range gaps {
		c.appendWindowGapLocked(g)
	}
}

func sameGapBounds(a, b RunGap) bool {
	return a.ChannelID == b.ChannelID &&
		a.SessionID == b.SessionID &&
		a.Start == b.Start &&
		a.End == b.End &&
		a.StartMsgID == b.StartMsgID &&
		a.EndMsgID == b.EndMsgID
}

func (c *RunCollector) appendWindowGapLocked(g RunGap) {
	for i := range c.windowGaps {
		if sameGapBounds(c.windowGaps[i], g) {
			c.windowGaps[i] = g
			return
		}
	}
	c.windowGaps = append(c.windowGaps, g)
}

func subtractTrackedGap(g trackedRunGap, remove map[string]struct{}) []trackedRunGap {
	if len(g.msgs) == 0 || len(remove) == 0 {
		return []trackedRunGap{g}
	}
	var remaining []trackedRunGap
	var cur []RunGapMessage
	flush := func() {
		if len(cur) == 0 {
			return
		}
		nextGap := g.gap
		nextGap.StartMsgID = cur[0].ID
		nextGap.EndMsgID = cur[len(cur)-1].ID
		if !cur[0].Time.IsZero() {
			nextGap.Start = cur[0].Time.UTC().Format(time.RFC3339Nano)
		}
		if !cur[len(cur)-1].Time.IsZero() {
			nextGap.End = cur[len(cur)-1].Time.UTC().Format(time.RFC3339Nano)
		}
		remaining = append(remaining, trackedRunGap{
			gap:  nextGap,
			msgs: slices.Clone(cur),
		})
		cur = cur[:0]
	}
	for _, m := range g.msgs {
		if _, drop := remove[m.ID]; drop {
			flush()
			continue
		}
		cur = append(cur, m)
	}
	flush()
	return remaining
}

// RecordAnalyzeCoverage records deduplicated message-ID coverage and reduces net unrecovered gaps for one session pass.
func (c *RunCollector) RecordAnalyzeCoverage(obs RunAnalyzeCoverageObservation) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	ref := SessionRef{ChannelID: obs.ChannelID, SessionID: obs.SessionID}
	sc, ok := c.sessionCoverage[ref]
	if !ok {
		sc = newRunSessionCoverage()
		c.sessionCoverage[ref] = sc
		c.sessionOrder = append(c.sessionOrder, ref)
	}

	for _, id := range obs.RawMsgIDs {
		if id != "" {
			sc.rawIDs[id] = struct{}{}
		}
	}
	for _, id := range obs.NoiseMsgIDs {
		if id != "" {
			sc.rawIDs[id] = struct{}{}
			sc.noiseIDs[id] = struct{}{}
		}
	}
	for _, id := range obs.SucceededIDs {
		if id != "" {
			sc.rawIDs[id] = struct{}{}
			sc.succeededIDs[id] = struct{}{}
			delete(sc.failedIDs, id)
		}
	}

	pruneIDs := make(map[string]struct{}, len(sc.succeededIDs))
	for id := range sc.succeededIDs {
		pruneIDs[id] = struct{}{}
	}
	for _, fg := range obs.FailedGaps {
		for _, m := range fg.Messages {
			if m.ID == "" {
				continue
			}
			sc.rawIDs[m.ID] = struct{}{}
			if _, ok := sc.succeededIDs[m.ID]; !ok {
				sc.failedIDs[m.ID] = struct{}{}
				pruneIDs[m.ID] = struct{}{}
			}
		}
	}

	if len(sc.activeGaps) > 0 && len(pruneIDs) > 0 {
		nextActive := make([]trackedRunGap, 0, len(sc.activeGaps))
		for _, existing := range sc.activeGaps {
			nextActive = append(nextActive, subtractTrackedGap(existing, pruneIDs)...)
		}
		sc.activeGaps = nextActive
	}

	hasWindowFailure := false
	for _, fg := range obs.FailedGaps {
		if len(fg.Messages) == 0 {
			hasWindowFailure = true
			break
		}
	}
	if obs.Complete && !hasWindowFailure && !obs.RangeStart.IsZero() && !obs.RangeEnd.IsZero() && len(c.windowGaps) > 0 {
		s := obs.RangeStart.UTC()
		e := obs.RangeEnd.UTC()
		nextWindowGaps := make([]RunGap, 0, len(c.windowGaps))
		for _, g := range c.windowGaps {
			if g.ChannelID != obs.ChannelID || g.SessionID != obs.SessionID || g.StartMsgID != "" || g.EndMsgID != "" {
				nextWindowGaps = append(nextWindowGaps, g)
				continue
			}
			gs, errS := time.Parse(time.RFC3339Nano, g.Start)
			ge, errE := time.Parse(time.RFC3339Nano, g.End)
			if errS != nil || errE != nil {
				nextWindowGaps = append(nextWindowGaps, g)
				continue
			}
			gs = gs.UTC()
			ge = ge.UTC()
			if !s.After(gs) && !e.Before(ge) {
				continue
			}
			if !e.After(gs) || !s.Before(ge) {
				nextWindowGaps = append(nextWindowGaps, g)
				continue
			}
			if s.After(gs) {
				left := g
				left.End = s.Format(time.RFC3339Nano)
				nextWindowGaps = append(nextWindowGaps, left)
			}
			if e.Before(ge) {
				right := g
				right.Start = e.Format(time.RFC3339Nano)
				nextWindowGaps = append(nextWindowGaps, right)
			}
		}
		c.windowGaps = nextWindowGaps
	}

	for _, fg := range obs.FailedGaps {
		if len(fg.Messages) == 0 {
			c.appendWindowGapLocked(fg.Gap)
			continue
		}
		filtered := subtractTrackedGap(trackedRunGap{gap: fg.Gap, msgs: fg.Messages}, sc.succeededIDs)
		sc.activeGaps = append(sc.activeGaps, filtered...)
	}
}

func (c *RunCollector) coverageTotalsLocked() *RunCoverageTotals {
	if len(c.sessionCoverage) == 0 {
		return nil
	}
	var totals RunCoverageTotals
	for _, sc := range c.sessionCoverage {
		totals.RawMessages += len(sc.rawIDs)
		totals.FilteredNoise += len(sc.noiseIDs)
		totals.SucceededMessages += len(sc.succeededIDs)
		totals.FailedMessages += len(sc.failedIDs)
	}
	return &totals
}

func (c *RunCollector) netGapsLocked() []RunGap {
	total := len(c.windowGaps)
	for _, ref := range c.sessionOrder {
		if sc, ok := c.sessionCoverage[ref]; ok {
			total += len(sc.activeGaps)
		}
	}
	if total == 0 {
		return nil
	}
	out := make([]RunGap, 0, total)
	out = append(out, c.windowGaps...)
	for _, ref := range c.sessionOrder {
		if sc, ok := c.sessionCoverage[ref]; ok {
			for _, g := range sc.activeGaps {
				out = append(out, g.gap)
			}
		}
	}
	return out
}

// CoverageSnapshot returns the current deduplicated RunCoverageTotals and net unrecovered gaps.
func (c *RunCollector) CoverageSnapshot() (*RunCoverageTotals, []RunGap) {
	if c == nil {
		return nil, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.coverageTotalsLocked(), c.netGapsLocked()
}

// Gaps returns a snapshot of recorded net unrecovered gaps.
func (c *RunCollector) Gaps() []RunGap {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.netGapsLocked()
}

// SetAgentLoopSessionID records the underlying Agent session executing this Run's loop.
func (c *RunCollector) SetAgentLoopSessionID(id base.AgentSessionID) {
	if c == nil || id == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.agentLoopSessionID = string(id)
}

// AgentLoopSessionID returns the recorded Agent loop session ID, or empty if unset.
func (c *RunCollector) AgentLoopSessionID() string {
	if c == nil {
		return ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.agentLoopSessionID
}

// Usage returns a copy of the cumulative token usage, or nil if no usage was recorded.
func (c *RunCollector) Usage() *llm.Usage {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.usage == nil {
		return nil
	}
	cp := *c.usage
	return &cp
}

// InsertedRows returns the count of unique newly inserted workspace rows across all tables.
func (c *RunCollector) InsertedRows() int64 {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return int64(len(c.seenInserted))
}

// Outputs returns a snapshot of all recorded document and table outputs ordered by most recent mutation.
func (c *RunCollector) Outputs() []RunOutput {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.order) == 0 {
		return nil
	}
	out := make([]RunOutput, 0, len(c.order))
	for _, id := range c.order {
		if entry, ok := c.outputs[id]; ok {
			out = append(out, *entry)
		}
	}
	return out
}

// Facts returns a consistent authoritative snapshot of outputs, inserted row count, deduplicated coverage totals, net gaps, and cumulative LLM usage.
func (c *RunCollector) Facts() RunFacts {
	if c == nil {
		return RunFacts{}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	var outputs []RunOutput
	if len(c.order) > 0 {
		outputs = make([]RunOutput, 0, len(c.order))
		for _, id := range c.order {
			if entry, ok := c.outputs[id]; ok {
				outputs = append(outputs, *entry)
			}
		}
	}
	var usage *llm.Usage
	if c.usage != nil {
		cp := *c.usage
		usage = &cp
	}
	return RunFacts{
		Outputs:            outputs,
		InsertedRows:       int64(len(c.seenInserted)),
		Usage:              usage,
		Gaps:               c.netGapsLocked(),
		CoverageTotals:     c.coverageTotalsLocked(),
		AgentLoopSessionID: c.agentLoopSessionID,
	}
}
