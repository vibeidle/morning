package model

import (
	"encoding/json/jsontext"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
)

// SkillAnalyzeSummaryID is the built-in editable Skill ID for one-off and recurring session analysis summaries.
const SkillAnalyzeSummaryID = base.SkillID("analyze-summary")

// MaxMapSessions bounds the number of sessions processed in a single multi-session analyze.map call.
const MaxMapSessions = 100

// MapSessionRef identifies one (channelID, sessionID) target in a multi-session analyze.map call.
type MapSessionRef struct {
	ChannelID base.ChannelID `json:"channelID"`
	SessionID string         `json:"sessionID"`
}

// AnalyzeMapFailedSession records one session that failed to fetch or had failed units during multi-session analyze.map.
type AnalyzeMapFailedSession struct {
	ChannelID base.ChannelID `json:"channelID"`
	SessionID string         `json:"sessionID"`
	Error     string         `json:"error"`
}

// AnalyzeMapInput configures one atomic chunked analysis pass over a single session or multiple sessions in [start, end].
type AnalyzeMapInput struct {
	ChannelID      base.ChannelID  `json:"channelID,omitempty"`
	SessionID      string          `json:"sessionID,omitempty"`
	Sessions       []MapSessionRef `json:"sessions,omitempty"`
	Start          string          `json:"start"`
	End            string          `json:"end"`
	StartMsgID     string          `json:"startMsgID,omitempty"`
	AfterMsgID     string          `json:"afterMsgID,omitempty"`
	EndMsgID       string          `json:"endMsgID,omitempty"`
	Grain          string          `json:"grain,omitempty"`
	Timezone       string          `json:"timezone,omitempty"`
	Prompt         string          `json:"prompt"`
	Schema         jsontext.Value  `json:"schema,omitempty"`
	Table          string          `json:"table,omitempty"`
	Fields         []string        `json:"fields,omitempty"`
	Set            map[string]any  `json:"set,omitempty"`
	Match          []string        `json:"match,omitempty"`
	Ledger         string          `json:"ledger,omitempty"`
	Force          bool            `json:"force,omitempty"`
	Model          string          `json:"model,omitempty"`
	MaxConcurrency int             `json:"maxConcurrency,omitempty"`
	ContextOverlap *int            `json:"contextOverlap,omitempty"`
}

// RangeCoverage reports whether a time-window message read reached the source's declared start boundary.
// Complete=true only means the source declared no older messages in the requested range.
type RangeCoverage struct {
	Complete    bool   `json:"complete"`
	ActualStart string `json:"actualStart,omitempty"`
	Reason      string `json:"reason,omitempty"`
	FromBackup  bool   `json:"-"`
}

// AnalyzeMapSessionCoverage reports per-session range coverage for a multi-session analyze.map call.
type AnalyzeMapSessionCoverage struct {
	ChannelID base.ChannelID `json:"channelID"`
	SessionID string         `json:"sessionID"`
	Coverage  RangeCoverage  `json:"coverage"`
}

// AnalyzeMapStats summarizes message, chunk, item, and token counts for an analyze.map call.
type AnalyzeMapStats struct {
	TotalMessages     int        `json:"totalMessages"`
	FilteredMessages  int        `json:"filteredMessages"`
	SucceededMessages int        `json:"succeededMessages"`
	FailedMessages    int        `json:"failedMessages"`
	TotalChunks       int        `json:"totalChunks"`
	SucceededChunks   int        `json:"succeededChunks"`
	FailedChunks      int        `json:"failedChunks"`
	ExtractedItems    int        `json:"extractedItems"`
	Usage             *llm.Usage `json:"usage,omitempty"`
}

// AnalyzeMapChunkSummary records the per-chunk bounds, item count, summary, and outcome.
type AnalyzeMapChunkSummary struct {
	Index        int            `json:"index"`
	ChannelID    base.ChannelID `json:"channelID,omitempty"`
	SessionID    string         `json:"sessionID,omitempty"`
	Start        string         `json:"start"`
	End          string         `json:"end"`
	StartMsgID   string         `json:"startMsgID"`
	EndMsgID     string         `json:"endMsgID"`
	MessageCount int            `json:"messageCount"`
	ItemCount    int            `json:"itemCount"`
	Status       string         `json:"status"`
	Summary      string         `json:"summary,omitempty"`
	Usage        *llm.Usage     `json:"usage,omitempty"`
	Error        string         `json:"error,omitempty"`
}

// AnalyzeMapFailedChunk records a chunk whose LLM extraction failed, never disguised as empty data.
type AnalyzeMapFailedChunk struct {
	Index        int            `json:"index"`
	ChannelID    base.ChannelID `json:"channelID,omitempty"`
	SessionID    string         `json:"sessionID,omitempty"`
	Start        string         `json:"start"`
	End          string         `json:"end"`
	StartMsgID   string         `json:"startMsgID"`
	EndMsgID     string         `json:"endMsgID"`
	MessageCount int            `json:"messageCount"`
	Error        string         `json:"error"`
}

// AnalyzeMapSenderStat summarizes one active participant's message volume within the analyzed range.
type AnalyzeMapSenderStat struct {
	SenderID     string `json:"senderID"`
	DisplayName  string `json:"displayName"`
	Kind         string `json:"kind,omitempty"`
	IdentityURI  string `json:"identityURI"`
	MessageCount int    `json:"messageCount"`
}

// AnalyzeMapFieldStat reports per-field fill rates, Top 20 option histograms, unmatched/coerced counts,
// Stage B consolidation summary, and raw divergent label histograms on fallback/degradation.
type AnalyzeMapFieldStat struct {
	Filled        int            `json:"filled"`
	Total         int            `json:"total"`
	Unmatched     int            `json:"unmatched,omitempty"`
	Coerced       int            `json:"coerced,omitempty"`
	ConvergedFrom int            `json:"convergedFrom,omitempty"`
	AddedOptions  []string       `json:"addedOptions,omitempty"`
	RawLabels     map[string]int `json:"rawLabels,omitempty"`
	Options       map[string]int `json:"options,omitempty"`
}

// AnalyzeMapTimeRange represents one inclusive RFC3339Nano time range in incremental ledger receipts.
type AnalyzeMapTimeRange struct {
	Start string `json:"start"`
	End   string `json:"end"`
}

// AnalyzeMapLedgerKey identifies the four-dimensional ledger row key written by host auto-bookkeeping.
type AnalyzeMapLedgerKey struct {
	RunID     string `json:"runID"`
	TableID   string `json:"tableID"`
	ChannelID string `json:"channelID"`
	SessionID string `json:"sessionID"`
}

// AnalyzeMapIncremental reports host-managed ledger range diffing, fast-path skip, and auto-bookkeeping status.
type AnalyzeMapIncremental struct {
	Ledger            string                `json:"ledger"`
	Skipped           bool                  `json:"skipped"`
	IgnoredEmptyTable bool                  `json:"ignoredEmptyTable,omitzero"`
	LedgerKey         AnalyzeMapLedgerKey   `json:"ledgerKey"`
	ReusedRanges      []AnalyzeMapTimeRange `json:"reusedRanges,omitempty"`
	MappedRanges      []AnalyzeMapTimeRange `json:"mappedRanges,omitempty"`
	LedgerUpdated     bool                  `json:"ledgerUpdated"`
	LedgerWarning     string                `json:"ledgerWarning,omitempty"`
}

// AnalyzeMapOutput is returned by analyze.map. When Table is set, full items are written directly to the table
// and per-chunk summaries, top senders, bounded compact sampleItems (up to 5), fieldStats, and row counts are returned
// to support rich synthesis without bloating Agent context.
type AnalyzeMapOutput struct {
	Table            string                         `json:"table,omitempty"`
	Stats            AnalyzeMapStats                `json:"stats"`
	Coverage         *RangeCoverage                 `json:"coverage,omitempty"`
	SessionCoverages []AnalyzeMapSessionCoverage    `json:"sessionCoverages,omitempty"`
	Incremental      *AnalyzeMapIncremental         `json:"incremental,omitempty"`
	RunTotals        *RunCoverageTotals             `json:"runTotals,omitempty"`
	NetGaps          []RunGap                       `json:"netGaps,omitempty"`
	InsertedRows     *int                           `json:"insertedRows,omitempty"`
	UpdatedRows      *int                           `json:"updatedRows,omitempty"`
	TotalRows        *int                           `json:"totalRows,omitempty"`
	SampleTruncated  bool                           `json:"sampleTruncated,omitempty"`
	SampleHint       string                         `json:"sampleHint,omitempty"`
	SkippedUnmatched int                            `json:"skippedUnmatched,omitempty"`
	DroppedItems     int                            `json:"droppedItems,omitempty"`
	FieldStats       map[string]AnalyzeMapFieldStat `json:"fieldStats,omitempty"`
	Chunks           []AnalyzeMapChunkSummary       `json:"chunks"`
	TopSenders       []AnalyzeMapSenderStat         `json:"topSenders,omitempty"`
	FailedChunks     []AnalyzeMapFailedChunk        `json:"failedChunks"`
	FailedSessions   []AnalyzeMapFailedSession      `json:"failedSessions,omitempty"`
	SampleItems      []jsontext.Value               `json:"sampleItems,omitempty"`
	Items            []jsontext.Value               `json:"items,omitempty"`
}

// AnalyzeSummarizeInput configures a one-off agent-backed analysis summary Run.
type AnalyzeSummarizeInput struct {
	ChannelID base.ChannelID `json:"channelID"`
	SessionID string         `json:"sessionID"`
	Start     string         `json:"start,omitempty"`
	End       string         `json:"end,omitempty"`
	Focus     string         `json:"focus,omitempty"`
	Model     string         `json:"model,omitempty"`
	Language  string         `json:"language,omitempty"`
}

// AnalyzeReduceInput configures host-orchestrated hierarchical semantic reduction over a Library table.
type AnalyzeReduceInput struct {
	Table           string         `json:"table"`
	Prompt          string         `json:"prompt"`
	Filter          jsontext.Value `json:"filter,omitempty"`
	GroupByField    string         `json:"groupByField,omitempty"`
	WeightField     string         `json:"weightField,omitempty"`
	MaxEvents       int            `json:"maxEvents,omitempty"`
	TopClusterAudit *int           `json:"topClusterAudit,omitempty"`
	Model           string         `json:"model,omitempty"`
}

// AnalyzeReduceOutput is returned by analyze.reduce.
// Coverage is serialized first so agent tool-output tail truncation never drops coverage metadata.
type AnalyzeReduceOutput struct {
	Coverage           AnalyzeReduceCoverage         `json:"coverage"`
	Table              string                        `json:"table"`
	Events             []AnalyzeReduceEvent          `json:"events"`
	OmittedTopClusters []AnalyzeReduceOmittedCluster `json:"omittedTopClusters"`
	Usage              *llm.Usage                    `json:"usage,omitempty"`
}

// AnalyzeReduceCoverage reports host-authoritative read, batching, pruning, consolidation, and Top-N audit coverage.
type AnalyzeReduceCoverage struct {
	TotalRows           int  `json:"totalRows"`
	RowsRead            int  `json:"rowsRead"`
	RowsCited           int  `json:"rowsCited"`
	BatchCount          int  `json:"batchCount"`
	FailedBatches       int  `json:"failedBatches"`
	FailedRowCount      int  `json:"failedRowCount"`
	EmptyBatches        int  `json:"emptyBatches"`
	TruncatedRows       int  `json:"truncatedRows"`
	CandidatesCondensed int  `json:"candidatesCondensed,omitzero"`
	CandidatesDropped   int  `json:"candidatesDropped"`
	TreeLevels          int  `json:"treeLevels"`
	EffectiveMaxEvents  int  `json:"effectiveMaxEvents"`
	TotalClusters       int  `json:"totalClusters"`
	TopClustersAudited  int  `json:"topClustersAudited"`
	TopClustersCovered  int  `json:"topClustersCovered"`
	TopClustersOmitted  int  `json:"topClustersOmitted"`
	Consolidated        bool `json:"consolidated"`
	Complete            bool `json:"complete"`
}

// AnalyzeReduceEvent represents one consolidated Event Card backed by host-resolved row citations and evidence URIs.
type AnalyzeReduceEvent struct {
	ID                         string   `json:"id"`
	Title                      string   `json:"title"`
	Category                   string   `json:"category,omitempty"`
	Pool                       string   `json:"pool"`
	DateRange                  string   `json:"dateRange,omitempty"`
	ClusterKeys                []string `json:"clusterKeys,omitempty"`
	RowCount                   int      `json:"rowCount"`
	PeakWindowWeight           int      `json:"peakWindowWeight,omitzero"`
	Facts                      []string `json:"facts"`
	DisagreementsOrCorrections string   `json:"disagreementsOrCorrections,omitempty"`
	CurrentStatus              string   `json:"currentStatus,omitempty"`
	Evidence                   []string `json:"evidence"`
}

// AnalyzeReduceOmittedCluster records a Top-N ranked cluster not covered by any consolidated Event Card.
type AnalyzeReduceOmittedCluster struct {
	ClusterKey       string `json:"clusterKey,omitempty"`
	SampleTitle      string `json:"sampleTitle"`
	PeakWindowWeight int    `json:"peakWindowWeight,omitzero"`
	RowCount         int    `json:"rowCount"`
	AnchorURI        string `json:"anchorURI,omitempty"`
	Reason           string `json:"reason"`
}
