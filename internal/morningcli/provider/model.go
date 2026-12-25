// Package provider parses native history from local coding agents as read-only data and projects it directly into
// typed store.SessionWrite projections (Index-Only, Body-From-Source).
package provider

import (
	"time"

	"github.com/vibeidle/morning/internal/morningcli/store"
)

// Usage is internal source usage for a turn or step: Input excludes cache reads/writes, Reasoning is already included in Output.
// project.go maps this onto Morning's public wire contract (wire.input = Input + CacheRead + CacheWrite, wire.total = wire.input + Output).
type Usage struct {
	Input      int64
	Output     int64
	CacheRead  int64
	CacheWrite int64
	Reasoning  int64
}

// Input is a real user input; pseudo-user messages carrying only tool results do not enter this structure.
type Input struct {
	IdentityRef *store.SourceRef
	SourceRefs  []store.SourceRef
	NativeID    string
	Text        string
	Time        time.Time
	Media       []Media
	OldArchive  bool
}

// Block is an on-demand content block: text/reasoning/tool/compaction/notice/image.
type Block struct {
	Position    int
	IdentityRef *store.SourceRef
	SourceRefs  []store.SourceRef
	NativeID    string
	Step        string
	Type        string
	Text        string
	Time        time.Time
	Tool        *Tool
	Usage       *Usage
	Media       []Media
}

// Tool holds source facts for a tool block; Arguments preserves raw JSON, and Output is the version seen by the model.
type Tool struct {
	CallID     string
	Name       string
	Arguments  string
	Output     string
	Error      string
	Kind       string
	Title      string
	SessionID  string
	Failed     bool
	Status     string
	DurationMS int64
	ExitCode   *int64
}

// Turn is one assistant turn, or an independent compaction message.
type Turn struct {
	SourceRefs       []store.SourceRef
	NativeID         string
	Time             time.Time
	Status           string
	ReplyToNative    string
	InputMissing     bool
	Model            string
	Usage            *Usage
	Error            string
	StartedAt        time.Time
	DurationMS       int64
	ChangedFileCount int
	OldArchive       bool
	Blocks           []Block
}

// Thread is a message thread: Threads[0] is the root timeline, and others represent subagents.
type Thread struct {
	SourceRefs     []store.SourceRef
	NativeID       string
	ParentNativeID string
	Name           string
	AnchorNativeID string
	Evidence       string
	OrphanReason   string
	CreatedAt      time.Time
	Inputs         []Input
	Turns          []Turn
}

// Session is a root session and its subagent threads; Threads[0] must be the root thread.
type Session struct {
	SourceRefs    []store.SourceRef
	Agent         string
	NativeID      string
	CWD           string
	Title         string
	Content       string
	CreatedAt     time.Time
	UpdatedAt     time.Time
	ParentSession string
	IsFork        bool
	OldArchive    bool
	Extra         map[string]string
	Threads       []*Thread
}

// Root returns the root thread, or nil when there are no threads.
func (s *Session) Root() *Thread {
	if len(s.Threads) == 0 {
		return nil
	}
	return s.Threads[0]
}

// Turn states express only source facts; retain running without evidence of completion.
const (
	StatusRunning     = "running"
	StatusSucceeded   = "succeeded"
	StatusFailed      = "failed"
	StatusCanceled    = "canceled"
	StatusInterrupted = "interrupted"
)

// Orphan reasons: missing parent session or immediate parent agent, parent not yet scanned, or no association key saved by the source.
const (
	OrphanParentMissing   = "parent_missing"
	OrphanParentUnscanned = "parent_not_scanned"
	OrphanLinkMissing     = "link_key_missing"
)

// Subagent association evidence names.
const (
	EvidenceMetaToolUse   = "meta-tool-use"
	EvidenceActivityStart = "activity-start"
	EvidenceSpawnResult   = "spawn-result"
	EvidenceCollabAgent   = "collab-agent"
	EvidenceTaskMetadata  = "task-metadata"
)
