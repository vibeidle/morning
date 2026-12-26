package model

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"maps"
	"slices"
	"strings"

	agentmodel "github.com/vibeidle/morning/internal/agent/model"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	scriptmodel "github.com/vibeidle/morning/internal/script/model"
	"github.com/vibeidle/morning/internal/trace"
	workflowmodel "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

type ExecutionTarget struct {
	Ref   WorkspaceBinding    `json:"ref"`
	RowID base.WorkspaceRowID `json:"rowID,omitempty"`
}

type ExecutionFacts struct {
	ScriptReceiptID string            `json:"scriptReceiptID,omitempty"`
	Targets         []ExecutionTarget `json:"targets,omitempty"`
	Outcome         string            `json:"outcome,omitempty"`
	TruncatedBytes  int               `json:"truncatedBytes,omitempty"`
}

func (snapshot PluginSnapshot) ExecutionTargets(invocation *InvocationInput) []ExecutionTarget {
	var targets []ExecutionTarget
	seen := map[[2]string]bool{}
	add := func(ref WorkspaceBinding) {
		key := [2]string{string(ref.NodeID), string(ref.RowID)}
		if ref.NodeID == "" || seen[key] {
			return
		}
		seen[key] = true
		target := ExecutionTarget{Ref: ref, RowID: ref.RowID}
		target.Ref.RowID = ""
		targets = append(targets, target)
	}
	for _, name := range slices.Sorted(maps.Keys(snapshot.Bindings)) {
		add(snapshot.Bindings[name])
	}
	add(snapshot.Pool)
	if invocation != nil {
		args := invocation.Arguments
		for _, target := range []*WorkspaceTarget{args.Table, args.File, args.OutputDir} {
			if target != nil && target.Ref != nil {
				add(*target.Ref)
			}
		}
	}
	return targets
}

func RunExecutionTargets(config sqltype.JSON) ([]ExecutionTarget, error) {
	if config.IsSQLNull() {
		return nil, nil
	}
	cfg, err := config.Decode[RunConfig]()
	if err != nil || cfg.Plugin == nil {
		return nil, err
	}
	return cfg.Plugin.ExecutionTargets(cfg.Invocation), nil
}

func StepScriptReceipt(raw string) (string, error) {
	var result struct {
		ReceiptID string `json:"receiptID"`
	}
	err := json.Unmarshal(jsontext.Value(raw), &result)
	return result.ReceiptID, err
}

// IsSegmentedReadStep reports whether a step name is a segmented message-reading step
// (read_messages_N, read_wave_N, or read_recent) distinct from the aggregated read_messages step.
func IsSegmentedReadStep(name string) bool {
	return strings.HasPrefix(name, "read_messages_") || strings.HasPrefix(name, "read_wave_") || name == "read_recent"
}

// IsReadMessagesStep reports whether a step name outputs a paginated message manifest
// (read_messages, read_messages_N, read_wave_N, or read_recent).
func IsReadMessagesStep(name string) bool {
	return name == "read_messages" || IsSegmentedReadStep(name)
}

// IsTerminalRunStatus reports whether a Run status is no longer queued, claimed, or running.
func IsTerminalRunStatus(status string) bool {
	switch status {
	case "queued", "claimed", "running":
		return false
	default:
		return true
	}
}

// ScriptCallRefFromExecution extracts the scriptCall reference ID from an Agent input Execution JSON blob.
func ScriptCallRefFromExecution(raw []byte) string {
	var exec struct {
		Config struct {
			References []struct {
				Ref string `json:"ref"`
				ID  string `json:"id"`
			} `json:"references"`
		} `json:"config"`
	}
	if json.Unmarshal(raw, &exec) != nil {
		return ""
	}
	for _, ref := range exec.Config.References {
		if ref.Ref == "scriptCall" && ref.ID != "" {
			return ref.ID
		}
	}
	return ""
}

// RunListQuery captures domain filter and pagination parameters for listing Runs.
type RunListQuery struct {
	Filter workflowmodel.RunFilter
	View   string
	Cursor base.RunID
	After  base.RunID
	Before string
	Limit  int
}

// RunListResult holds the fused Workbench and legacy Run list, hydration maps, and pagination bounds.
type RunListResult struct {
	Items                    []workflowmodel.Run
	Queued                   []workflowmodel.Run
	QueuedTotal              int64
	Runs                     []workflowmodel.Run
	RunsTotal                int64
	UnrecordedTerminals      []workflowmodel.Run
	UnrecordedTerminalsTotal int64
	NextCursor               string
	HasMoreBefore            bool
	HasMoreAfter             bool
	BeforeKey                string
	AfterKey                 string
	BotNames                 map[string]string
	ProducedAttentionCounts  map[base.RunID]int64
}

// StepAgentInput identifies an Agent loop input attached to a workflow step.
type StepAgentInput struct {
	SessionID    base.AgentSessionID
	InputEntryID base.AgentEntryID
	Status       string
}

// StepMessagesPage is one expanded output page of a message-reading workflow step.
type StepMessagesPage struct {
	Messages   int64
	Page       int
	TotalPages int
	Items      jsontext.Value
}

// StepDetail holds a workflow step with its attached Agent inputs and optional input/output bodies.
type StepDetail struct {
	Step         workflowmodel.StepRun
	AgentInputs  []StepAgentInput
	Input        jsontext.Value
	Output       jsontext.Value
	MessagesPage *StepMessagesPage
}

// StepListResult holds a paginated slice of workflow step summaries with pagination bounds.
type StepListResult struct {
	Items         []StepDetail
	HasMoreBefore bool
	HasMoreAfter  bool
	BeforeKey     string
	AfterKey      string
}

// RunDetail holds the hydrated domain detail for a single Run, including authoritative facts, targets, and first page of steps.
type RunDetail struct {
	Run                workflowmodel.Run
	Hydration          RunHydration
	ScriptReceiptID    string
	ContinuesRunID     base.RunID
	AgentLoopSessionID string
	Usage              *llm.Usage
	Targets            []ExecutionTarget
	Input              jsontext.Value
	Result             jsontext.Value
	Steps              []StepDetail
	HasMoreSteps       bool
}

// RunArtifact represents a projected Library document, table, or dashboard output of a Run,
// optionally hydrated with single-read primary-document preview content and links for terminal Runs.
type RunArtifact struct {
	Kind         string
	NodeID       string
	Path         string
	Name         string
	RowCount     int
	InsertedRows int
	UpdatedRows  int
	IsPrimary    bool
	Deleted      bool
	Content      string
	Links        []WorkspaceLink
	Refs         *WorkspaceRefs
}

// TraceStep carries a workflow StepRun and its already-loaded JSON input and output payloads.
type TraceStep struct {
	Step   workflowmodel.StepRun
	Input  jsontext.Value
	Output jsontext.Value
}

// RunTrace carries the authoritative domain facts, projected artifacts, and loaded trace records
// needed to assemble a Run's unified execution timeline.
type RunTrace struct {
	Run                workflowmodel.Run
	Config             RunConfig
	Result             jsontext.Value
	ScriptReceiptID    string
	AgentLoopSessionID string
	Facts              *RunFacts
	Artifacts          []RunArtifact
	Steps              []TraceStep
	AgentEntries       []agentmodel.Entry
	AgentContents      map[base.TraceContentID]trace.Content
	ScriptRecords      map[string][]scriptmodel.Record
}

// ContinueRunTarget holds the loaded Run, optional RunAssignment, and strictly resolved
// resumable Agent session and prompt cache key for continuing a terminal Agent Run.
type ContinueRunTarget struct {
	Run        workflowmodel.Run
	Assignment *RunAssignment
	SessionID  base.AgentSessionID
	CacheKey   string
}
