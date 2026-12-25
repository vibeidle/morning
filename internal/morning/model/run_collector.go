package model

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"slices"
	"strings"
	"sync"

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

// RunFacts holds authoritative system-collected facts persisted independently of business return values.
type RunFacts struct {
	Outputs            []RunOutput `json:"outputs,omitempty"`
	InsertedRows       int64       `json:"insertedRows,omitzero"`
	Usage              *llm.Usage  `json:"usage,omitempty"`
	Gaps               []RunGap    `json:"gaps,omitempty"`
	AgentLoopSessionID string      `json:"agentLoopSessionID,omitempty"`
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

// RunCollector aggregates committed workspace outputs, unique inserted rows, and cumulative LLM usage for a single Run.
type RunCollector struct {
	mu                 sync.Mutex
	order              []base.WorkspaceNodeID
	outputs            map[base.WorkspaceNodeID]*RunOutput
	seenInserted       map[[2]string]struct{}
	usage              *llm.Usage
	gaps               []RunGap
	agentLoopSessionID string
}

// NewRunCollector constructs an empty RunCollector.
func NewRunCollector() *RunCollector {
	return &RunCollector{
		outputs:      make(map[base.WorkspaceNodeID]*RunOutput),
		seenInserted: make(map[[2]string]struct{}),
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

// AddGaps records unrecovered analysis chunk/unit failures for trace coverage reporting.
func (c *RunCollector) AddGaps(gaps ...RunGap) {
	if c == nil || len(gaps) == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gaps = append(c.gaps, gaps...)
}

// Gaps returns a snapshot of recorded unrecovered gaps.
func (c *RunCollector) Gaps() []RunGap {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.gaps) == 0 {
		return nil
	}
	return slices.Clone(c.gaps)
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

// Facts returns a consistent authoritative snapshot of outputs, inserted row count, and cumulative LLM usage.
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
	var gaps []RunGap
	if len(c.gaps) > 0 {
		gaps = slices.Clone(c.gaps)
	}
	return RunFacts{
		Outputs:            outputs,
		InsertedRows:       int64(len(c.seenInserted)),
		Usage:              usage,
		Gaps:               gaps,
		AgentLoopSessionID: c.agentLoopSessionID,
	}
}
