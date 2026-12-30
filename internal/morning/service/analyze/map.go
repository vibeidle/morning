package analyze

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"maps"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/rs/zerolog"
	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/vibeidle/morning/internal/agent"
	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/transcript"
	"github.com/vibeidle/morning/internal/trace"
	"github.com/vibeidle/morning/internal/workflow"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/xlog"
)

const (
	maxMapConcurrency                 = 8
	maxMapWorkUnits                   = 200
	defaultContextOverlap             = 8
	maxContextOverlap                 = 16
	minSafeModelChunkBudget           = 4000
	chunkPromptBaseOverhead           = 1500
	overlapMessageTokenReserve        = 320
	maxTopSenders                     = 10
	maxChunkAttempts                  = 3
	minSplitChunkMessages             = 4
	minPoisonSplitMessages            = 16
	maxZeroSuccessPoisonSplitDepth    = 2
	maxZeroSuccessPoisonSplitRequests = 6
	messagePageLimit                  = 500
	maxMessagePages                   = 200
	maxRowEvidenceAnchors             = 5
	sampleTruncatedHint               = "Use table.query for full rows"
)

// MapInput aliases model.AnalyzeMapInput for package callers.
type MapInput = model.AnalyzeMapInput

// MapStats aliases model.AnalyzeMapStats for package callers.
type MapStats = model.AnalyzeMapStats

// MapChunkSummary aliases model.AnalyzeMapChunkSummary for package callers.
type MapChunkSummary = model.AnalyzeMapChunkSummary

// MapFailedChunk aliases model.AnalyzeMapFailedChunk for package callers.
type MapFailedChunk = model.AnalyzeMapFailedChunk

// MapOutput aliases model.AnalyzeMapOutput for package callers.
type MapOutput = model.AnalyzeMapOutput

// MapSenderStat aliases model.AnalyzeMapSenderStat for package callers.
type MapSenderStat = model.AnalyzeMapSenderStat

// MapSessionRef aliases model.MapSessionRef for package callers.
type MapSessionRef = model.MapSessionRef

// MapFailedSession aliases model.AnalyzeMapFailedSession for package callers.
type MapFailedSession = model.AnalyzeMapFailedSession

// RangeCoverage aliases model.RangeCoverage for package callers.
type RangeCoverage = model.RangeCoverage

// MapSessionCoverage aliases model.AnalyzeMapSessionCoverage for package callers.
type MapSessionCoverage = model.AnalyzeMapSessionCoverage

type chunkStepInput struct {
	ParentID     string `json:"parentID,omitempty"`
	ChunkIndex   int    `json:"chunkIndex"`
	TotalChunks  int    `json:"totalChunks"`
	UnitKey      string `json:"unitKey,omitempty"`
	Phase        string `json:"phase,omitempty"`
	ChannelID    string `json:"channelID"`
	SessionID    string `json:"sessionID"`
	Start        string `json:"start"`
	End          string `json:"end"`
	StartMsgID   string `json:"startMsgID"`
	EndMsgID     string `json:"endMsgID"`
	MessageCount int    `json:"messageCount"`
	Table        string `json:"table,omitempty"`
}

type chunkStepOutput struct {
	ChunkIndex int              `json:"chunkIndex"`
	ItemCount  int              `json:"itemCount"`
	Summary    string           `json:"summary,omitempty"`
	Items      []jsontext.Value `json:"items,omitempty"`
	Usage      *llm.Usage       `json:"usage,omitempty"`
	Error      string           `json:"error,omitempty"`
}

type chunkExecResult struct {
	items                   []map[string]jsontext.Value
	fallbackParticipantMask []bool
	itemSummaries           []string
	rawItems                []jsontext.Value
	summary                 string
	usage                   *llm.Usage
	stepOutput              chunkStepOutput
	subFailures             []MapFailedChunk
	subFailureMsgs          [][]model.RunGapMessage
	succeededMsgIDs         []string
	reduceReserved          bool
	droppedItems            int
	err                     error
}

func extractMsgIDs(msgs []model.Message) []string {
	if len(msgs) == 0 {
		return nil
	}
	ids := make([]string, 0, len(msgs))
	for _, m := range msgs {
		if m.ID != "" {
			ids = append(ids, m.ID)
		}
	}
	return ids
}

func extractGapMessages(msgs []model.Message) []model.RunGapMessage {
	if len(msgs) == 0 {
		return nil
	}
	out := make([]model.RunGapMessage, 0, len(msgs))
	for _, m := range msgs {
		if m.ID != "" {
			out = append(out, model.RunGapMessage{ID: m.ID, Time: m.Time})
		}
	}
	return out
}

func splitRawAndNoiseIDs(allMsgs []model.Message) (rawIDs, noiseIDs []string) {
	if len(allMsgs) == 0 {
		return nil, nil
	}
	rawIDs = make([]string, 0, len(allMsgs))
	for _, m := range allMsgs {
		if m.ID == "" {
			continue
		}
		rawIDs = append(rawIDs, m.ID)
		if IsNoiseMessage(m) {
			noiseIDs = append(noiseIDs, m.ID)
		}
	}
	return rawIDs, noiseIDs
}

type workUnitBudget struct {
	limit int64
	used  atomic.Int64
}

func newWorkUnitBudget(initial, limit int) *workUnitBudget {
	b := &workUnitBudget{limit: int64(limit)}
	b.used.Store(int64(initial))
	return b
}

// TryReserve atomically reserves n additional work units without exceeding limit.
func (b *workUnitBudget) TryReserve(n int) bool {
	if b == nil || n <= 0 {
		return true
	}
	delta := int64(n)
	for {
		cur := b.used.Load()
		if cur+delta > b.limit {
			return false
		}
		if b.used.CompareAndSwap(cur, cur+delta) {
			return true
		}
	}
}

// Release returns n previously reserved but unexecuted work units.
func (b *workUnitBudget) Release(n int) {
	if b == nil || n <= 0 {
		return
	}
	delta := int64(n)
	for {
		cur := b.used.Load()
		next := max(cur-delta, 0)
		if b.used.CompareAndSwap(cur, next) {
			return
		}
	}
}

func (b *workUnitBudget) Used() int64 {
	if b == nil {
		return 0
	}
	return b.used.Load()
}

type resolvedTableInfo struct {
	nodeID               base.WorkspaceNodeID
	path                 string
	canonicalPath        string
	definitionETag       string
	target               jsontext.Value
	fields               []model.TableFieldInfo
	byExactName          map[string]model.TableFieldInfo
	byLowerName          map[string]model.TableFieldInfo
	byID                 map[string]model.TableFieldInfo
	setFieldIDs          map[base.WorkspaceFieldID]bool
	messageField         *model.TableFieldInfo
	extraMessageFields   []model.TableFieldInfo
	extraMessageFieldIDs map[base.WorkspaceFieldID]bool
	identityFields       []model.TableFieldInfo
}

// selectTableMessageFields selects the primary anchor column using strict four-tier priority
// after setFieldIDs are known, and collects all remaining writable non-set kind:"message" columns
// as auxiliary message columns.
func selectTableMessageFields(tbl *resolvedTableInfo, setFieldIDs map[base.WorkspaceFieldID]bool) {
	if tbl == nil {
		return
	}
	tbl.setFieldIDs = setFieldIDs
	tbl.messageField = nil
	tbl.extraMessageFields = nil
	tbl.extraMessageFieldIDs = nil

	var tier1, tier2, tier3 *model.TableFieldInfo
	hasNonSetMessageKind := false
	for i := range tbl.fields {
		f := tbl.fields[i]
		if !f.Writable || f.Kind != "message" || setFieldIDs[f.ID] {
			continue
		}
		hasNonSetMessageKind = true
		if !f.Config.Multiple {
			if tier1 == nil && strings.EqualFold(f.Name, "message") {
				cp := f
				tier1 = &cp
			}
			if tier2 == nil {
				cp := f
				tier2 = &cp
			}
		} else if tier3 == nil {
			cp := f
			tier3 = &cp
		}
	}

	switch {
	case tier1 != nil:
		tbl.messageField = tier1
	case tier2 != nil:
		tbl.messageField = tier2
	case tier3 != nil:
		tbl.messageField = tier3
	case !hasNonSetMessageKind:
		if f, ok := tbl.byLowerName["message"]; ok && f.Writable && f.Kind == "text" && !setFieldIDs[f.ID] {
			cp := f
			tbl.messageField = &cp
		}
	}

	for i := range tbl.fields {
		f := tbl.fields[i]
		if !f.Writable || f.Kind != "message" || setFieldIDs[f.ID] {
			continue
		}
		if tbl.messageField != nil && f.ID == tbl.messageField.ID {
			continue
		}
		tbl.extraMessageFields = append(tbl.extraMessageFields, f)
		if tbl.extraMessageFieldIDs == nil {
			tbl.extraMessageFieldIDs = map[base.WorkspaceFieldID]bool{}
		}
		tbl.extraMessageFieldIDs[f.ID] = true
	}
}

// canFallbackMessageKey reports whether reading, deleting, or emitting an implicit "message"
// primary anchor key is safe without colliding with another real table column named "message".
func canFallbackMessageKey(tbl *resolvedTableInfo) bool {
	if tbl == nil {
		return true
	}
	f, ok := tbl.byLowerName["message"]
	if !ok {
		return true
	}
	return tbl.messageField != nil && f.ID == tbl.messageField.ID
}

// canUseLegacyMessageAnchorAlias reports whether "messageAnchor" can be treated as a legacy
// alias for the primary anchor column without colliding with a real writable field named "messageAnchor".
func canUseLegacyMessageAnchorAlias(tbl *resolvedTableInfo) bool {
	if tbl == nil {
		return true
	}
	f, ok := tbl.byLowerName["messageanchor"]
	return !ok || !f.Writable
}

func legacyAnchorAliasTarget(tbl *resolvedTableInfo) string {
	if !canUseLegacyMessageAnchorAlias(tbl) {
		return ""
	}
	if tbl != nil && tbl.messageField != nil {
		return tbl.messageField.Name
	}
	if canFallbackMessageKey(tbl) {
		return "message"
	}
	return ""
}

type contactProfile struct {
	preferred string
	aliases   []string
	kind      string
}

func resolveSenderIdentityKind(sid string, contacts map[string]contactProfile) string {
	if prof, ok := contacts[sid]; ok && prof.kind == model.IdentityKindGroup {
		return model.IdentityKindGroup
	}
	return model.IdentityKindContact
}

func buildReplyAnchors(msgs []model.Message) map[string]model.Message {
	if len(msgs) == 0 {
		return nil
	}
	anchors := make(map[string]model.Message, len(msgs))
	for _, m := range msgs {
		if m.ID != "" {
			anchors[m.ID] = m
		}
	}
	return anchors
}

// analysisInputBudget returns the safe model input token budget after subtracting prompt/schema overhead.
// When ContextWindow is unknown (<= 0), fallbackBudget is returned unchanged.
func analysisInputBudget(resolvedModel llm.ResolvedModel, overheadTokens, fallbackBudget int64) int64 {
	if resolvedModel.Info.ContextWindow <= 0 {
		return fallbackBudget
	}
	modelInputLimit := resolvedModel.Info.AnalysisInputLimit()
	return max(int64(minSafeModelChunkBudget), modelInputLimit-overheadTokens)
}

func (s *Service) resolveEffectiveChunkBudget(resolvedModel llm.ResolvedModel, prompt string, cfg *mapPreparedConfig) int64 {
	budget := s.chunkBudget
	if budget <= 0 {
		budget = defaultChunkBudget
	}
	if resolvedModel.Info.ContextWindow <= 0 {
		return budget
	}
	overhead := int64(chunkPromptBaseOverhead) + llm.EstimateTokens(prompt)
	if cfg != nil {
		overhead += llm.EstimateTokens(string(cfg.outputSchema))
		overhead += llm.EstimateTokens(cfg.selectOptionGuidance)
		overhead += int64(cfg.overlap) * overlapMessageTokenReserve
	}
	return min(budget, analysisInputBudget(resolvedModel, overhead, budget))
}

type mapPreparedConfig struct {
	sessions               []model.MapSessionRef
	loc                    *time.Location
	startTime              time.Time
	endTime                time.Time
	bucketizer             unitBucketizer
	overlap                int
	tablePath              string
	tbl                    *resolvedTableInfo
	ledgerPath             string
	ledgerTbl              *resolvedTableInfo
	setFieldIDs            map[base.WorkspaceFieldID]bool
	setByFieldName         map[string]any
	anchorDateFields       []string
	threadSetFields        map[string]any
	participantCountFields []string
	writeParticipantCount  bool
	selectOptionGuidance   string
	targetFieldIDs         map[base.WorkspaceFieldID]bool
	matchFields            []string
	matchFieldIDs          []base.WorkspaceFieldID
	matchFieldIDSet        map[base.WorkspaceFieldID]bool
	nonSetIdentityFlds     []model.TableFieldInfo
	outputSchema           jsontext.Value
	validationSchema       *jsonschema.Schema
}

func (s *Service) prepareMapConfig(ctx context.Context, in MapInput) (*mapPreparedConfig, error) {
	if s.channels == nil || s.models == nil || s.llmClient == nil {
		return nil, errors.ErrUnavailable.New("Analyze service is not fully configured")
	}
	hasSingle := strings.TrimSpace(string(in.ChannelID)) != "" || strings.TrimSpace(in.SessionID) != ""
	hasMulti := len(in.Sessions) > 0
	if hasSingle && hasMulti {
		return nil, errors.ErrInvalidArgument.New("channelID/sessionID and sessions are mutually exclusive")
	}
	if !hasSingle && !hasMulti {
		return nil, errors.ErrInvalidArgument.New("either channelID+sessionID or sessions is required")
	}
	var dedupSessions []model.MapSessionRef
	if hasMulti {
		if len(in.Sessions) > model.MaxMapSessions {
			return nil, errors.ErrInvalidArgument.Newf("sessions supports at most %d entries", model.MaxMapSessions)
		}
		seen := make(map[model.MapSessionRef]bool, len(in.Sessions))
		dedupSessions = make([]model.MapSessionRef, 0, len(in.Sessions))
		for _, ref := range in.Sessions {
			if err := ref.ChannelID.Validate(); err != nil {
				return nil, err
			}
			if !base.ValidKey(ref.SessionID) {
				return nil, errors.ErrInvalidArgument.New("each session entry requires a valid sessionID")
			}
			if !seen[ref] {
				seen[ref] = true
				dedupSessions = append(dedupSessions, ref)
			}
		}
		if strings.TrimSpace(in.StartMsgID) != "" || strings.TrimSpace(in.AfterMsgID) != "" || strings.TrimSpace(in.EndMsgID) != "" {
			return nil, errors.ErrInvalidArgument.New("startMsgID, afterMsgID, and endMsgID are not supported with sessions")
		}
	} else {
		if err := in.ChannelID.Validate(); err != nil {
			return nil, err
		}
		if !base.ValidKey(in.SessionID) {
			return nil, errors.ErrInvalidArgument.New("sessionID is required")
		}
		if strings.TrimSpace(in.StartMsgID) != "" && strings.TrimSpace(in.AfterMsgID) != "" {
			return nil, errors.ErrInvalidArgument.New("startMsgID and afterMsgID are mutually exclusive")
		}
	}
	if strings.TrimSpace(in.Prompt) == "" {
		return nil, errors.ErrInvalidArgument.New("prompt is required")
	}

	loc := time.Local
	if tz := strings.TrimSpace(in.Timezone); tz != "" {
		loaded, err := time.LoadLocation(tz)
		if err != nil {
			return nil, errors.ErrInvalidArgument.Wrap(err, "Invalid timezone")
		}
		loc = loaded
	}

	startTime, endTime, err := parseTimeBoundsInLocation(in.Start, in.End, loc)
	if err != nil {
		return nil, err
	}

	bucketizer, err := resolveUnitBucketizer(in.Grain)
	if err != nil {
		return nil, err
	}

	tablePath := strings.TrimSpace(in.Table)
	ledgerPath := strings.TrimSpace(in.Ledger)
	hasCustomSchema := len(in.Schema) > 0 && in.Schema.Kind() != 'n'
	if ledgerPath != "" {
		if tablePath == "" {
			return nil, agenttool.ArgumentFailure("table is required when ledger is specified")
		}
		if hasMulti {
			return nil, agenttool.ArgumentFailure("ledger is only supported in single-session mode (omit sessions)")
		}
		if bucketizer != nil {
			return nil, agenttool.ArgumentFailure("ledger is only supported in free-extraction mode (omit grain)")
		}
		if strings.TrimSpace(in.StartMsgID) != "" || strings.TrimSpace(in.AfterMsgID) != "" || strings.TrimSpace(in.EndMsgID) != "" {
			return nil, agenttool.ArgumentFailure("ledger cannot be combined with startMsgID, afterMsgID, or endMsgID")
		}
		if len(in.Fields) > 0 {
			return nil, agenttool.ArgumentFailure("ledger cannot be combined with fields backfill")
		}
	}
	if hasMulti {
		if hasCustomSchema {
			return nil, errors.ErrInvalidArgument.New("custom schema is not allowed when sessions is specified")
		}
		if tablePath == "" {
			return nil, errors.ErrInvalidArgument.New("table is required when sessions is specified")
		}
	}
	if bucketizer != nil {
		if hasCustomSchema {
			return nil, errors.ErrInvalidArgument.New("custom schema is not allowed when grain is specified")
		}
		if tablePath == "" {
			return nil, errors.ErrInvalidArgument.New("table is required when grain is specified")
		}
	}

	if err := validateSetPlaceholders(in.Set); err != nil {
		return nil, err
	}

	overlap := defaultContextOverlap
	if in.ContextOverlap != nil {
		overlap = min(max(*in.ContextOverlap, 0), maxContextOverlap)
	}

	var tbl *resolvedTableInfo
	var ledgerTbl *resolvedTableInfo
	if tablePath != "" {
		if s.workspace == nil {
			return nil, errors.ErrUnavailable.New("Library workspace service is unavailable")
		}
		tbl, err = s.loadTableSchema(ctx, tablePath)
		if err != nil {
			return nil, wrapPreWriteTableSchemaError("table", tablePath, err)
		}
		if ledgerPath != "" {
			ledgerTbl, err = s.loadTableSchema(ctx, ledgerPath)
			if err != nil {
				return nil, wrapPreWriteTableSchemaError("ledger", ledgerPath, err)
			}
			if ledgerTbl.nodeID != "" && tbl.nodeID != "" && ledgerTbl.nodeID == tbl.nodeID {
				return nil, agenttool.ArgumentFailure("ledger cannot reference the same table as target table")
			}
		}
	} else {
		if len(in.Match) > 0 {
			return nil, errors.ErrInvalidArgument.New("table is required when match is specified")
		}
		if len(in.Fields) > 0 {
			return nil, errors.ErrInvalidArgument.New("table is required when fields is specified")
		}
		if len(in.Set) > 0 {
			return nil, errors.ErrInvalidArgument.New("table is required when set is specified")
		}
	}

	setFieldIDs := map[base.WorkspaceFieldID]bool{}
	setByFieldName := map[string]any{}
	var anchorDateFields []string
	var threadSetFields map[string]any
	var participantCountFields []string
	for k, v := range in.Set {
		f, ok := resolveTableField(tbl, k)
		if !ok || !f.Writable {
			return nil, errors.ErrInvalidArgument.Newf("Unknown or non-writable set column %q", k)
		}
		setFieldIDs[f.ID] = true
		setByFieldName[f.Name] = v
		if sVal, ok := v.(string); ok {
			trimmed := strings.TrimSpace(sVal)
			switch {
			case trimmed == "$anchor.date":
				anchorDateFields = append(anchorDateFields, f.Name)
			case trimmed == "$row.participantCount":
				if f.Kind != "number" {
					return nil, errors.ErrInvalidArgument.Newf("set placeholder %q requires a number column, got %q (kind=%q)", trimmed, f.Name, f.Kind)
				}
				participantCountFields = append(participantCountFields, f.Name)
			case strings.HasPrefix(trimmed, "$thread."):
				if bucketizer != nil {
					return nil, errors.ErrInvalidArgument.Newf("set placeholder %q is only supported in free-extraction mode (omit grain)", trimmed)
				}
				switch trimmed {
				case "$thread.root":
					if f.Kind != "message" || f.Config.Multiple {
						return nil, errors.ErrInvalidArgument.Newf("set placeholder %q requires a single-value message column, got %q (kind=%q, multiple=%v)", trimmed, f.Name, f.Kind, f.Config.Multiple)
					}
				case "$thread.messageCount", "$thread.senderCount":
					if f.Kind != "number" {
						return nil, errors.ErrInvalidArgument.Newf("set placeholder %q requires a number column, got %q (kind=%q)", trimmed, f.Name, f.Kind)
					}
				}
				if threadSetFields == nil {
					threadSetFields = map[string]any{}
				}
				threadSetFields[f.Name] = trimmed
			}
		}
	}
	slices.Sort(anchorDateFields)
	slices.Sort(participantCountFields)

	if tbl != nil {
		selectTableMessageFields(tbl, setFieldIDs)
	}
	if len(threadSetFields) > 0 && (tbl == nil || tbl.messageField == nil || tbl.messageField.Kind != "message") {
		return nil, errors.ErrInvalidArgument.New("set placeholders $thread.* require a non-set message anchor column on the target table")
	}

	var matchFields []string
	var matchFieldIDs []base.WorkspaceFieldID
	matchFieldIDSet := map[base.WorkspaceFieldID]bool{}
	if len(in.Match) > 0 {
		for _, ref := range in.Match {
			f, ok := resolveTableField(tbl, ref)
			if !ok {
				return nil, errors.ErrInvalidArgument.Newf("Unknown match column %q", ref)
			}
			if !f.Writable || f.Kind == "multiSelect" || f.Kind == "attachment" || f.Config.Multiple {
				return nil, errors.ErrInvalidArgument.Newf("Match column %q must be a single-value writable field", f.Name)
			}
			if matchFieldIDSet[f.ID] {
				return nil, errors.ErrInvalidArgument.Newf("Duplicate match column %q", f.Name)
			}
			matchFieldIDSet[f.ID] = true
			matchFields = append(matchFields, f.Name)
			matchFieldIDs = append(matchFieldIDs, f.ID)
		}
	}

	targetFieldIDs := map[base.WorkspaceFieldID]bool{}
	if len(in.Fields) > 0 {
		if len(matchFields) == 0 && (tbl == nil || tbl.messageField == nil) {
			return nil, errors.ErrInvalidArgument.New("fields backfill requires match or a message anchor column on the target table")
		}
		for _, ref := range in.Fields {
			f, ok := resolveTableField(tbl, ref)
			if !ok || !f.Writable {
				return nil, errors.ErrInvalidArgument.Newf("Unknown or non-writable backfill field %q", ref)
			}
			targetFieldIDs[f.ID] = true
		}
	}

	var nonSetIdentityFlds []model.TableFieldInfo
	if tbl != nil {
		for _, f := range tbl.identityFields {
			if !setFieldIDs[f.ID] {
				nonSetIdentityFlds = append(nonSetIdentityFlds, f)
			}
		}
	}

	writeParticipantCount := false
	if len(participantCountFields) > 0 {
		hasMultiIdentity := false
		for _, f := range nonSetIdentityFlds {
			if f.Config.Multiple {
				hasMultiIdentity = true
				break
			}
		}
		if !hasMultiIdentity {
			return nil, errors.ErrInvalidArgument.New("set placeholder $row.participantCount requires at least one non-set writable multiple identity column on the target table")
		}
		writeParticipantCount = true
		if len(targetFieldIDs) > 0 {
			for _, f := range nonSetIdentityFlds {
				if !targetFieldIDs[f.ID] {
					writeParticipantCount = false
					break
				}
			}
		}
	}

	outputSchema, err := buildMapOutputSchema(in.Schema, tbl, setFieldIDs, targetFieldIDs, matchFieldIDSet, bucketizer != nil, true, true)
	if err != nil {
		return nil, err
	}
	valSchemaRaw := outputSchema
	if tbl != nil {
		if hasCustomSchema {
			if relaxed, rErr := buildMapOutputSchema(in.Schema, tbl, setFieldIDs, targetFieldIDs, matchFieldIDSet, bucketizer != nil, true, false); rErr == nil {
				valSchemaRaw = relaxed
			}
		} else {
			if relaxed, rErr := buildMapOutputSchema(in.Schema, tbl, setFieldIDs, targetFieldIDs, matchFieldIDSet, bucketizer != nil, false, true); rErr == nil {
				valSchemaRaw = relaxed
			}
		}
	}
	compiledValSchema, err := agenttool.CompileSchema(valSchemaRaw)
	if err != nil {
		return nil, err
	}

	return &mapPreparedConfig{
		sessions:               dedupSessions,
		loc:                    loc,
		startTime:              startTime,
		endTime:                endTime,
		bucketizer:             bucketizer,
		overlap:                overlap,
		tablePath:              tablePath,
		tbl:                    tbl,
		ledgerPath:             ledgerPath,
		ledgerTbl:              ledgerTbl,
		setFieldIDs:            setFieldIDs,
		setByFieldName:         setByFieldName,
		anchorDateFields:       anchorDateFields,
		threadSetFields:        threadSetFields,
		participantCountFields: participantCountFields,
		writeParticipantCount:  writeParticipantCount,
		selectOptionGuidance:   buildSelectOptionGuidance(tbl, setFieldIDs, targetFieldIDs),
		targetFieldIDs:         targetFieldIDs,
		matchFields:            matchFields,
		matchFieldIDs:          matchFieldIDs,
		matchFieldIDSet:        matchFieldIDSet,
		nonSetIdentityFlds:     nonSetIdentityFlds,
		outputSchema:           outputSchema,
		validationSchema:       compiledValSchema,
	}, nil
}

// Map partitions [start, end] messages into Transcript v2 chunks or calendar/session buckets (grain),
// runs parallel LLM extraction with clean cache-preserving retries, resolves deterministic set placeholders,
// and commits results incrementally to the target Library table.
func (s *Service) Map(ctx context.Context, in MapInput) (MapOutput, error) {
	cfg, err := s.prepareMapConfig(ctx, in)
	if err != nil {
		return MapOutput{}, err
	}

	resolvedModel, err := s.models.SelectModel(ctx, strings.TrimSpace(in.Model), llm.Requirements{Kind: llm.KindLLM})
	if err != nil {
		return MapOutput{}, err
	}

	if len(cfg.sessions) > 0 {
		return s.runMultiSessionMap(ctx, in, cfg, resolvedModel)
	}
	if cfg.ledgerPath != "" {
		return s.runIncrementalLedgerFreeMap(ctx, in, cfg, resolvedModel)
	}

	ch, err := s.channels.GetChannel(ctx, string(in.ChannelID))
	if err != nil {
		return MapOutput{}, err
	}
	channelLabel := cmp.Or(strings.TrimSpace(ch.Alias), strings.TrimSpace(ch.Name), strings.TrimSpace(ch.DisplayName), ch.AccountID, string(ch.ID))
	sessionName := in.SessionID
	var sess model.Session
	if gotSess, sErr := s.channels.GetSession(ctx, in.ChannelID, in.SessionID); sErr == nil {
		sess = gotSess
		if strings.TrimSpace(sess.Name) != "" {
			sessionName = strings.TrimSpace(sess.Name)
		}
	}
	sessionURI := uri.FormatSessionURI(string(in.ChannelID), in.SessionID)
	sessionIdentityURI := s.resolveSessionIdentityURI(ctx, in.ChannelID, in.SessionID, sess, &sessionName)

	fetchStart, fetchEnd := cfg.startTime, cfg.endTime
	startMsgID, afterMsgID, endMsgID := strings.TrimSpace(in.StartMsgID), strings.TrimSpace(in.AfterMsgID), strings.TrimSpace(in.EndMsgID)
	if cfg.bucketizer != nil {
		fetchStart, fetchEnd = cfg.bucketizer.ExpandRange(cfg.startTime, cfg.endTime, cfg.loc)
		if cfg.bucketizer.Name() != "session" {
			startMsgID, afterMsgID, endMsgID = "", "", ""
		}
	}

	allMsgs, msgs, coverage, err := s.fetchRangeMessages(ctx, in.ChannelID, in.SessionID, fetchStart, fetchEnd, startMsgID, afterMsgID, endMsgID)
	if err != nil {
		cov := coverage
		return MapOutput{Coverage: &cov}, err
	}
	contacts := s.preloadContacts(ctx, in.ChannelID, allMsgs)
	overallStats := computeUnitStats(in.ChannelID, allMsgs, contacts)
	topSenders := overallStats.topSenders

	if len(msgs) == 0 {
		cov := coverage
		out := MapOutput{
			Table:        cfg.tablePath,
			Stats:        MapStats{TotalMessages: len(allMsgs)},
			Coverage:     &cov,
			Chunks:       []MapChunkSummary{},
			TopSenders:   topSenders,
			FailedChunks: []MapFailedChunk{},
		}
		if collector := model.RunCollectorFrom(ctx); collector != nil {
			if cfg.tbl != nil && cfg.tbl.nodeID != "" {
				collector.RecordTableTarget(cfg.tbl.nodeID, cfg.tablePath)
			}
			rawIDs, noiseIDs := splitRawAndNoiseIDs(allMsgs)
			collector.RecordAnalyzeCoverage(model.RunAnalyzeCoverageObservation{
				ChannelID:   in.ChannelID,
				SessionID:   in.SessionID,
				RawMsgIDs:   rawIDs,
				NoiseMsgIDs: noiseIDs,
				Complete:    coverage.Complete,
				RangeStart:  fetchStart,
				RangeEnd:    fetchEnd,
			})
			out.RunTotals, out.NetGaps = collector.CoverageSnapshot()
		}
		if cfg.tablePath != "" {
			zero := 0
			out.InsertedRows = &zero
			out.UpdatedRows = &zero
			out.TotalRows = &zero
			out.SampleItems = []jsontext.Value{}
		} else {
			out.Items = []jsontext.Value{}
		}
		return out, nil
	}

	if sessionName == in.SessionID && strings.TrimSpace(msgs[0].SessionName) != "" {
		sessionName = strings.TrimSpace(msgs[0].SessionName)
	}

	budget := s.resolveEffectiveChunkBudget(resolvedModel, in.Prompt, cfg)

	var writeState *tableWriteState
	if cfg.tablePath != "" {
		writeState = newTableWriteState(cfg.tbl, cfg.matchFields, cfg.matchFieldIDs, len(cfg.targetFieldIDs) > 0, fetchEnd)
		writeState.setParticipantCountFields(cfg.participantCountFields)
	}

	if cfg.bucketizer != nil {
		return s.runBucketedMap(ctx, in, cfg, resolvedModel, channelLabel, sessionName, sessionURI, sessionIdentityURI, allMsgs, msgs, coverage, fetchStart, fetchEnd, contacts, topSenders, budget, writeState)
	}
	return s.runFreeMap(ctx, in, cfg, resolvedModel, channelLabel, sessionName, sessionURI, sessionIdentityURI, allMsgs, msgs, coverage, fetchStart, fetchEnd, contacts, overallStats, topSenders, budget, writeState)
}

func (s *Service) resolveSessionIdentityURI(ctx context.Context, channelID base.ChannelID, sessionID string, sess model.Session, sessionName *string) string {
	switch {
	case sess.GroupID != "":
		return uri.FormatIdentityURI(string(channelID), model.IdentityKindGroup, sess.GroupID)
	case sess.ContactID != "":
		return uri.FormatIdentityURI(string(channelID), model.IdentityKindContact, sess.ContactID)
	}
	if ldr, ok := s.channels.(LocalDirectoryReader); ok {
		if hasLocal, err := ldr.HasLocalDirectory(ctx, channelID); err == nil && hasLocal {
			if grp, gErr := ldr.LocalGroup(ctx, channelID, sessionID); gErr == nil && grp.ID != "" {
				if sessionName != nil && *sessionName == sessionID && strings.TrimSpace(grp.Name) != "" {
					*sessionName = strings.TrimSpace(grp.Name)
				}
				return uri.FormatIdentityURI(string(channelID), model.IdentityKindGroup, grp.ID)
			}
			if ct, cErr := ldr.LocalContact(ctx, channelID, sessionID); cErr == nil && ct.ID != "" {
				if sessionName != nil && *sessionName == sessionID {
					if name := cmp.Or(strings.TrimSpace(ct.Remark), strings.TrimSpace(ct.DisplayName), strings.TrimSpace(ct.Name)); name != "" {
						*sessionName = name
					}
				}
				return uri.FormatIdentityURI(string(channelID), model.IdentityKindContact, ct.ID)
			}
			return ""
		}
	}
	if gl, ok := s.channels.(GroupLookup); ok {
		if grp, gErr := gl.GetGroup(ctx, string(channelID), sessionID, false); gErr == nil && grp.ID != "" {
			if sessionName != nil && *sessionName == sessionID && strings.TrimSpace(grp.Name) != "" {
				*sessionName = strings.TrimSpace(grp.Name)
			}
			return uri.FormatIdentityURI(string(channelID), model.IdentityKindGroup, grp.ID)
		}
	}
	if cl, ok := s.channels.(ContactLookup); ok {
		if ct, cErr := cl.GetContact(ctx, string(channelID), sessionID, false); cErr == nil && ct.ID != "" {
			if sessionName != nil && *sessionName == sessionID {
				if name := cmp.Or(strings.TrimSpace(ct.Remark), strings.TrimSpace(ct.DisplayName), strings.TrimSpace(ct.Name)); name != "" {
					*sessionName = name
				}
			}
			return uri.FormatIdentityURI(string(channelID), model.IdentityKindContact, ct.ID)
		}
	}
	return ""
}

func (s *Service) runFreeMap(
	ctx context.Context,
	in MapInput,
	cfg *mapPreparedConfig,
	resolvedModel llm.ResolvedModel,
	channelLabel, sessionName, sessionURI, sessionIdentityURI string,
	allMsgs, msgs []model.Message,
	coverage model.RangeCoverage,
	fetchStart, fetchEnd time.Time,
	contacts map[string]contactProfile,
	overallStats unitStats,
	topSenders []MapSenderStat,
	budget int64,
	writeState *tableWriteState,
) (MapOutput, error) {
	replyAnchors := buildReplyAnchors(allMsgs)
	var threadIndex map[string]threadSignal
	if len(cfg.threadSetFields) > 0 {
		threadIndex = buildThreadIndex(in.ChannelID, in.SessionID, allMsgs)
	}
	lookupContact := func(senderID string) string { return contacts[senderID].preferred }
	chunks := partitionMessagesWithAnchors(msgs, budget, false, cfg.loc, replyAnchors, lookupContact)
	if len(chunks) > maxMapWorkUnits {
		return MapOutput{}, errors.ErrInvalidArgument.Newf(
			"analyze.map work budget exceeded: estimated %d work units exceeds limit %d; split the call into smaller time windows",
			len(chunks), maxMapWorkUnits,
		)
	}
	workBudget := newWorkUnitBudget(len(chunks), maxMapWorkUnits)
	var strictDowngraded atomic.Bool

	maxConc := resolveMapConcurrency(in.MaxConcurrency, len(chunks))
	parentID := parentTraceID(ctx)
	unitHeader := formatUnitStatsHeader(overallStats)
	pctx := setPlaceholderContext{
		stats:              overallStats,
		bucketDate:         cfg.startTime.In(cfg.loc).Format(time.DateOnly),
		bucketStart:        cfg.startTime.In(cfg.loc),
		loc:                cfg.loc,
		sessionURI:         sessionURI,
		sessionIdentityURI: sessionIdentityURI,
	}
	resolvedSet := resolveSetMap(cfg.setByFieldName, pctx)

	results := make([]chunkExecResult, len(chunks))
	chunkWrites := make([]writeCommitState, len(chunks))
	type freePendingEntry struct {
		chunkIdx   int
		items      []map[string]jsontext.Value
		fallbackPC []bool
	}
	var pendingMu sync.Mutex
	var pendingEntries []freePendingEntry
	var commitMu sync.Mutex
	var firstWriteErr error

	flushPending := func(force bool) {
		if writeState == nil {
			return
		}
		pendingMu.Lock()
		if len(pendingEntries) == 0 || (!force && len(pendingEntries) < incrementalWriteStep) {
			pendingMu.Unlock()
			return
		}
		entries := pendingEntries
		pendingEntries = nil
		pendingMu.Unlock()

		totalItems := 0
		for _, e := range entries {
			totalItems += len(e.items)
		}
		batch := make([]map[string]jsontext.Value, 0, totalItems)
		fallbackMask := make([]bool, 0, totalItems)
		for _, e := range entries {
			batch = append(batch, e.items...)
			for i := range e.items {
				fallbackMask = append(fallbackMask, i < len(e.fallbackPC) && e.fallbackPC[i])
			}
		}

		commitMu.Lock()
		defer commitMu.Unlock()
		err := s.commitTableItemsWithFallback(ctx, writeState, in.ChannelID, batch, fallbackMask, contacts)
		if err != nil {
			if firstWriteErr == nil {
				firstWriteErr = err
			}
			for _, e := range entries {
				chunkWrites[e.chunkIdx] = writeCommitState{committed: false, err: err}
			}
			return
		}
		for _, e := range entries {
			chunkWrites[e.chunkIdx] = writeCommitState{committed: true}
		}
	}

	activePCFields := activeBucketPCFields(cfg)
	runChunk := func(chunkCtx context.Context, idx int) chunkExecResult {
		chSlice := chunks[idx]
		var overlapMsgs []model.Message
		if idx > 0 && cfg.overlap > 0 {
			prev := chunks[idx-1].Messages
			take := min(cfg.overlap, len(prev))
			overlapMsgs = prev[len(prev)-take:]
		}
		res := s.executeChunkWithSplit(
			chunkCtx,
			resolvedModel,
			in.Prompt,
			cfg.outputSchema,
			cfg.validationSchema,
			chSlice,
			overlapMsgs,
			replyAnchors,
			nil,
			unitHeader,
			in.ChannelID,
			in.SessionID,
			channelLabel,
			sessionName,
			contacts,
			cfg.loc,
			cfg.tbl,
			cfg.nonSetIdentityFlds,
			resolvedSet,
			cfg.anchorDateFields,
			cfg.threadSetFields,
			threadIndex,
			activePCFields,
			cfg.selectOptionGuidance,
			false,
			idx+1,
			maxChunkAttempts,
			true,
			workBudget,
			&strictDowngraded,
			nil,
			false,
			false,
		)
		if res.err == nil && len(res.items) > 0 && writeState != nil {
			if countProjectableItems(res.items, in.ChannelID, cfg.tbl) == 0 {
				markZeroProjectionFailure(chSlice, &res, idx+1)
			} else {
				pendingMu.Lock()
				pendingEntries = append(pendingEntries, freePendingEntry{chunkIdx: idx, items: res.items, fallbackPC: res.fallbackParticipantMask})
				pendingMu.Unlock()
				flushPending(false)
			}
		}
		return res
	}

	if flow := workflow.FlowFrom(ctx); flow != nil {
		s.executeChunksInFlow(ctx, flow, parentID, in, cfg.tablePath, chunks, maxConc, results, runChunk)
	} else {
		executeChunksInPool(ctx, len(chunks), maxConc, results, runChunk)
	}

	anyPhase1Succeeded := false
	for i := range results {
		if results[i].err == nil {
			anyPhase1Succeeded = true
			break
		}
	}
	poisonState := &poisonSplitState{
		hasSuccess:     anyPhase1Succeeded,
		probeRemaining: maxZeroSuccessPoisonSplitRequests,
	}
	for i, chSlice := range chunks {
		if ctx.Err() != nil {
			break
		}
		res := results[i]
		if res.err == nil || len(res.subFailures) > 0 || !isPoisonSplittableErr(res.err) || len(chSlice.Messages) <= minPoisonSplitMessages {
			continue
		}
		recovered := s.bisectPoisonChunk(
			ctx,
			resolvedModel,
			in.Prompt,
			cfg.outputSchema,
			cfg.validationSchema,
			chSlice,
			res,
			nil,
			unitHeader,
			in.ChannelID,
			in.SessionID,
			channelLabel,
			sessionName,
			contacts,
			cfg.loc,
			cfg.tbl,
			cfg.nonSetIdentityFlds,
			resolvedSet,
			cfg.anchorDateFields,
			cfg.threadSetFields,
			threadIndex,
			activePCFields,
			cfg.selectOptionGuidance,
			i+1,
			workBudget,
			&strictDowngraded,
			poisonState,
			0,
		)
		if recovered.err == nil && len(recovered.items) > 0 && writeState != nil {
			if countProjectableItems(recovered.items, in.ChannelID, cfg.tbl) == 0 {
				markZeroProjectionFailure(chSlice, &recovered, i+1)
			} else {
				pendingMu.Lock()
				pendingEntries = append(pendingEntries, freePendingEntry{chunkIdx: i, items: recovered.items, fallbackPC: recovered.fallbackParticipantMask})
				pendingMu.Unlock()
				flushPending(false)
			}
		}
		results[i] = recovered
	}

	flushPending(true)

	cov := coverage
	out := MapOutput{
		Table: cfg.tablePath,
		Stats: MapStats{
			TotalMessages:    len(allMsgs),
			FilteredMessages: len(msgs),
			TotalChunks:      len(chunks),
		},
		Coverage:     &cov,
		Chunks:       make([]MapChunkSummary, 0, len(chunks)),
		TopSenders:   topSenders,
		FailedChunks: []MapFailedChunk{},
	}

	var allRawItems []jsontext.Value
	var succeededIDs []string
	var failedGapObs []model.RunGapObservation
	for i, chSlice := range chunks {
		res := results[i]
		if res.droppedItems > 0 && writeState != nil {
			writeState.droppedItems += res.droppedItems
		}
		startISO := chSlice.RangeStart.UTC().Format(time.RFC3339Nano)
		endISO := chSlice.RangeEnd.UTC().Format(time.RFC3339Nano)
		if res.usage != nil {
			out.Stats.Usage = addLLMUsage(out.Stats.Usage, res.usage)
		}
		fcStart := len(out.FailedChunks)
		gapObsStart := len(failedGapObs)
		subFailedMsgs := 0
		for si, sf := range res.subFailures {
			sf.Index = i + 1
			out.Stats.FailedChunks++
			out.Stats.FailedMessages += sf.MessageCount
			subFailedMsgs += sf.MessageCount
			out.FailedChunks = append(out.FailedChunks, sf)
			var gapMsgs []model.RunGapMessage
			if si < len(res.subFailureMsgs) {
				gapMsgs = res.subFailureMsgs[si]
			}
			failedGapObs = append(failedGapObs, model.RunGapObservation{
				Gap: model.RunGap{
					ChannelID:  in.ChannelID,
					SessionID:  in.SessionID,
					Start:      sf.Start,
					End:        sf.End,
					StartMsgID: sf.StartMsgID,
					EndMsgID:   sf.EndMsgID,
					Error:      sf.Error,
				},
				Messages: gapMsgs,
			})
		}
		if res.err != nil {
			errMsg := formatChunkError(res.err)
			if len(res.subFailures) > 0 {
				errMsg = formatSubFailureError(res.subFailures)
			}
			out.Chunks = append(out.Chunks, MapChunkSummary{
				Index:        i + 1,
				Start:        startISO,
				End:          endISO,
				StartMsgID:   chSlice.StartMsgID,
				EndMsgID:     chSlice.EndMsgID,
				MessageCount: len(chSlice.Messages),
				Status:       "failed",
				Usage:        res.usage,
				Error:        errMsg,
			})
			if len(res.subFailures) == 0 {
				out.Stats.FailedChunks++
				out.Stats.FailedMessages += len(chSlice.Messages)
				out.FailedChunks = append(out.FailedChunks, MapFailedChunk{
					Index:        i + 1,
					Start:        startISO,
					End:          endISO,
					StartMsgID:   chSlice.StartMsgID,
					EndMsgID:     chSlice.EndMsgID,
					MessageCount: len(chSlice.Messages),
					Error:        errMsg,
				})
				failedGapObs = append(failedGapObs, model.RunGapObservation{
					Gap: model.RunGap{
						ChannelID:  in.ChannelID,
						SessionID:  in.SessionID,
						Start:      startISO,
						End:        endISO,
						StartMsgID: chSlice.StartMsgID,
						EndMsgID:   chSlice.EndMsgID,
						Error:      errMsg,
					},
					Messages: extractGapMessages(chSlice.Messages),
				})
			}
			continue
		}
		if writeState != nil && len(res.items) > 0 && (!chunkWrites[i].committed || chunkWrites[i].err != nil) {
			writeErrMsg := formatTableWriteError(chunkWrites[i].err)
			if len(res.subFailures) > 0 {
				allChunkGaps := extractGapMessages(chSlice.Messages)
				runs := splitContiguousUnpersistedRuns(allChunkGaps, res.subFailureMsgs, res.succeededMsgIDs)
				if len(runs) == 0 {
					unpersistedCount := max(len(chSlice.Messages)-subFailedMsgs, 0)
					out.Stats.FailedChunks++
					out.Stats.FailedMessages += unpersistedCount
					out.FailedChunks = append(out.FailedChunks, MapFailedChunk{
						Index:        i + 1,
						Start:        startISO,
						End:          endISO,
						StartMsgID:   chSlice.StartMsgID,
						EndMsgID:     chSlice.EndMsgID,
						MessageCount: unpersistedCount,
						Error:        writeErrMsg,
					})
					failedGapObs = append(failedGapObs, model.RunGapObservation{
						Gap: model.RunGap{
							ChannelID:  in.ChannelID,
							SessionID:  in.SessionID,
							Start:      startISO,
							End:        endISO,
							StartMsgID: chSlice.StartMsgID,
							EndMsgID:   chSlice.EndMsgID,
							Error:      writeErrMsg,
						},
						Messages: allChunkGaps,
					})
				} else {
					for _, run := range runs {
						gapStart, gapEnd, gapStartID, gapEndID := gapBoundsFromMessages(run, startISO, endISO, chSlice.StartMsgID, chSlice.EndMsgID)
						out.Stats.FailedChunks++
						out.Stats.FailedMessages += len(run)
						out.FailedChunks = append(out.FailedChunks, MapFailedChunk{
							Index:        i + 1,
							Start:        gapStart,
							End:          gapEnd,
							StartMsgID:   gapStartID,
							EndMsgID:     gapEndID,
							MessageCount: len(run),
							Error:        writeErrMsg,
						})
						failedGapObs = append(failedGapObs, model.RunGapObservation{
							Gap: model.RunGap{
								ChannelID:  in.ChannelID,
								SessionID:  in.SessionID,
								Start:      gapStart,
								End:        gapEnd,
								StartMsgID: gapStartID,
								EndMsgID:   gapEndID,
								Error:      writeErrMsg,
							},
							Messages: run,
						})
					}
					sortChunkFailureEntries(allChunkGaps, out.FailedChunks[fcStart:], failedGapObs[gapObsStart:])
				}
				out.Chunks = append(out.Chunks, MapChunkSummary{
					Index:        i + 1,
					Start:        startISO,
					End:          endISO,
					StartMsgID:   chSlice.StartMsgID,
					EndMsgID:     chSlice.EndMsgID,
					MessageCount: len(chSlice.Messages),
					Status:       "failed",
					Usage:        res.usage,
					Error:        formatSubFailureError(res.subFailures) + "; " + writeErrMsg,
				})
				continue
			}
			out.Stats.FailedChunks++
			out.Stats.FailedMessages += len(chSlice.Messages)
			out.Chunks = append(out.Chunks, MapChunkSummary{
				Index:        i + 1,
				Start:        startISO,
				End:          endISO,
				StartMsgID:   chSlice.StartMsgID,
				EndMsgID:     chSlice.EndMsgID,
				MessageCount: len(chSlice.Messages),
				Status:       "failed",
				Usage:        res.usage,
				Error:        writeErrMsg,
			})
			out.FailedChunks = append(out.FailedChunks, MapFailedChunk{
				Index:        i + 1,
				Start:        startISO,
				End:          endISO,
				StartMsgID:   chSlice.StartMsgID,
				EndMsgID:     chSlice.EndMsgID,
				MessageCount: len(chSlice.Messages),
				Error:        writeErrMsg,
			})
			failedGapObs = append(failedGapObs, model.RunGapObservation{
				Gap: model.RunGap{
					ChannelID:  in.ChannelID,
					SessionID:  in.SessionID,
					Start:      startISO,
					End:        endISO,
					StartMsgID: chSlice.StartMsgID,
					EndMsgID:   chSlice.EndMsgID,
					Error:      writeErrMsg,
				},
				Messages: extractGapMessages(chSlice.Messages),
			})
			continue
		}
		if len(res.subFailures) > 0 {
			succCount := max(len(chSlice.Messages)-subFailedMsgs, 0)
			out.Stats.SucceededMessages += succCount
			succeededIDs = append(succeededIDs, res.succeededMsgIDs...)
		} else {
			out.Stats.SucceededMessages += len(chSlice.Messages)
			succeededIDs = append(succeededIDs, extractMsgIDs(chSlice.Messages)...)
		}
		out.Stats.SucceededChunks++
		out.Stats.ExtractedItems += len(res.rawItems)
		allRawItems = append(allRawItems, res.rawItems...)
		out.Chunks = append(out.Chunks, MapChunkSummary{
			Index:        i + 1,
			Start:        startISO,
			End:          endISO,
			StartMsgID:   chSlice.StartMsgID,
			EndMsgID:     chSlice.EndMsgID,
			MessageCount: len(chSlice.Messages),
			ItemCount:    len(res.rawItems),
			Status:       "succeeded",
			Summary:      res.summary,
			Usage:        res.usage,
		})
	}

	if writeState != nil && firstWriteErr == nil {
		s.consolidateTableTaxonomy(ctx, resolvedModel, writeState, &out)
	}

	if collector := model.RunCollectorFrom(ctx); collector != nil {
		if cfg.tbl != nil && cfg.tbl.nodeID != "" {
			collector.RecordTableTarget(cfg.tbl.nodeID, cfg.tablePath)
		}
		if out.Stats.Usage != nil {
			collector.AddUsage(out.Stats.Usage)
		}
		rawIDs, noiseIDs := splitRawAndNoiseIDs(allMsgs)
		collector.RecordAnalyzeCoverage(model.RunAnalyzeCoverageObservation{
			ChannelID:    in.ChannelID,
			SessionID:    in.SessionID,
			RawMsgIDs:    rawIDs,
			NoiseMsgIDs:  noiseIDs,
			SucceededIDs: succeededIDs,
			FailedGaps:   failedGapObs,
			Complete:     coverage.Complete,
			RangeStart:   fetchStart,
			RangeEnd:     fetchEnd,
		})
		out.RunTotals, out.NetGaps = collector.CoverageSnapshot()
	}

	if writeState != nil {
		applyWriteStateToOutput(&out, writeState)
		if firstWriteErr != nil {
			return out, firstWriteErr
		}
	} else {
		if allRawItems == nil {
			allRawItems = []jsontext.Value{}
		}
		out.Items = allRawItems
	}
	return out, nil
}

func (s *Service) runBucketedMap(
	ctx context.Context,
	in MapInput,
	cfg *mapPreparedConfig,
	resolvedModel llm.ResolvedModel,
	channelLabel, sessionName, sessionURI, sessionIdentityURI string,
	allMsgs, msgs []model.Message,
	coverage model.RangeCoverage,
	fetchStart, fetchEnd time.Time,
	contacts map[string]contactProfile,
	topSenders []MapSenderStat,
	budget int64,
	writeState *tableWriteState,
) (MapOutput, error) {
	units := cfg.bucketizer.Bucketize(in.ChannelID, cfg.startTime, cfg.endTime, allMsgs, msgs, cfg.loc, contacts)
	if len(units) == 0 {
		cov := coverage
		zero := 0
		out := MapOutput{
			Table:        cfg.tablePath,
			Stats:        MapStats{TotalMessages: len(allMsgs), FilteredMessages: len(msgs)},
			Coverage:     &cov,
			InsertedRows: &zero,
			UpdatedRows:  &zero,
			TotalRows:    &zero,
			Chunks:       []MapChunkSummary{},
			TopSenders:   topSenders,
			FailedChunks: []MapFailedChunk{},
			SampleItems:  []jsontext.Value{},
		}
		if collector := model.RunCollectorFrom(ctx); collector != nil {
			if cfg.tbl != nil && cfg.tbl.nodeID != "" {
				collector.RecordTableTarget(cfg.tbl.nodeID, cfg.tablePath)
			}
			rawIDs, noiseIDs := splitRawAndNoiseIDs(allMsgs)
			collector.RecordAnalyzeCoverage(model.RunAnalyzeCoverageObservation{
				ChannelID:   in.ChannelID,
				SessionID:   in.SessionID,
				RawMsgIDs:   rawIDs,
				NoiseMsgIDs: noiseIDs,
				Complete:    coverage.Complete,
				RangeStart:  fetchStart,
				RangeEnd:    fetchEnd,
			})
			out.RunTotals, out.NetGaps = collector.CoverageSnapshot()
		}
		return out, nil
	}

	replyAnchors := buildReplyAnchors(allMsgs)
	lookupContact := func(senderID string) string { return contacts[senderID].preferred }
	estimatedWorkUnits := 0
	totalChunks := 0
	for i := range units {
		units[i].chunks = partitionMessagesWithAnchors(units[i].filteredMsgs, budget, false, cfg.loc, replyAnchors, lookupContact)
		totalChunks += len(units[i].chunks)
		estimatedWorkUnits += len(units[i].chunks)
		if len(units[i].chunks) > 1 {
			estimatedWorkUnits++
		}
	}
	if estimatedWorkUnits > maxMapWorkUnits {
		return MapOutput{}, errors.ErrInvalidArgument.Newf(
			"analyze.map work budget exceeded: estimated %d work units (%d buckets, %d chunks) exceeds limit %d; split the call into smaller time windows",
			estimatedWorkUnits, len(units), totalChunks, maxMapWorkUnits,
		)
	}
	workBudget := newWorkUnitBudget(estimatedWorkUnits, maxMapWorkUnits)
	var strictDowngraded atomic.Bool

	// For grain == "session", if match hits an existing row in target table, inject previous business state via OpenRowHint.
	var sessionOpenRows []OpenRowHint
	if cfg.bucketizer.Name() == "session" && len(cfg.matchFields) > 0 && len(units) == 1 {
		pctx := setPlaceholderContext{
			stats:              units[0].stats,
			bucketDate:         units[0].bucketDate,
			bucketStart:        units[0].bucketStart,
			loc:                cfg.loc,
			sessionURI:         sessionURI,
			sessionIdentityURI: sessionIdentityURI,
		}
		resolvedSet := resolveSetMap(cfg.setByFieldName, pctx)
		sessionOpenRows = s.lookupExistingSessionRowHint(ctx, cfg.tbl, cfg.matchFields, resolvedSet, cfg.setFieldIDs)
	}

	type unitState struct {
		unit         workUnit
		resolvedSet  map[string]any
		unitHeader   string
		chunkResults []chunkExecResult
		chunksDone   int
		reduceResult *chunkExecResult
		finalItem    map[string]jsontext.Value
		finalSummary string
		finalErr     error
		commitOK     bool
		commitErr    error
		finished     bool
	}

	states := make([]*unitState, len(units))
	for i, u := range units {
		pctx := setPlaceholderContext{
			stats:              u.stats,
			bucketDate:         u.bucketDate,
			bucketStart:        u.bucketStart,
			loc:                cfg.loc,
			sessionURI:         sessionURI,
			sessionIdentityURI: sessionIdentityURI,
		}
		states[i] = &unitState{
			unit:         u,
			resolvedSet:  resolveSetMap(cfg.setByFieldName, pctx),
			unitHeader:   formatUnitStatsHeader(u.stats),
			chunkResults: make([]chunkExecResult, len(u.chunks)),
		}
	}

	maxConc := resolveMapConcurrency(in.MaxConcurrency, estimatedWorkUnits)
	flow := workflow.FlowFrom(ctx)
	parentID := parentTraceID(ctx)
	if flow != nil {
		_ = flow.SetStage(ctx, "analyze.map", 0, int64(estimatedWorkUnits))
	}

	type chunkTask struct {
		unitIdx  int
		chunkIdx int
	}
	var chunkQueue []chunkTask
	for ui, st := range states {
		for ci := range st.unit.chunks {
			chunkQueue = append(chunkQueue, chunkTask{unitIdx: ui, chunkIdx: ci})
		}
	}
	var reduceQueue []int

	type taskCompletion struct {
		isReduce bool
		unitIdx  int
		chunkIdx int
		res      chunkExecResult
	}
	doneCh := make(chan taskCompletion, maxConc*2+4)
	var completedSteps atomic.Int64
	var plannedSteps atomic.Int64
	plannedSteps.Store(int64(estimatedWorkUnits))
	var stageMu sync.Mutex
	recordProgress := func() {
		if flow == nil {
			return
		}
		stageMu.Lock()
		defer stageMu.Unlock()
		_ = flow.SetStage(context.WithoutCancel(ctx), "analyze.map", completedSteps.Add(1), plannedSteps.Load())
	}

	submitLeaf := func(name string, inputObj chunkStepInput, fn func(context.Context) chunkExecResult, onDone func(chunkExecResult)) {
		if flow != nil {
			inputRaw, _ := json.Marshal(inputObj)
			inputData := string(inputRaw)
			runID := flow.RunID()
			var stepRes chunkExecResult
			future, err := flow.Submit(ctx, workflow.StepSpec{
				Name: name,
				Input: &trace.Content{
					ID:        base.NewTraceContentID(),
					RunID:     runID,
					Format:    "json",
					Data:      inputData,
					Bytes:     int64(len(inputData)),
					CreatedAt: sqltype.NormalizeTime(time.Now()),
				},
			}, func(stepCtx context.Context, step *workflow.Step) error {
				stepRes = fn(stepCtx)
				outRaw, _ := json.Marshal(stepRes.stepOutput)
				outData := string(outRaw)
				return step.Result(stepRes.err, &trace.Content{
					ID:        base.NewTraceContentID(),
					RunID:     runID,
					Format:    "json",
					Data:      outData,
					Bytes:     int64(len(outData)),
					CreatedAt: sqltype.NormalizeTime(time.Now()),
				})
			})
			if err != nil {
				recordProgress()
				go onDone(chunkExecResult{err: err})
				return
			}
			go func() {
				_, waitErr := future.Wait(context.WithoutCancel(ctx))
				if waitErr != nil && stepRes.err == nil {
					stepRes.err = waitErr
				}
				recordProgress()
				onDone(stepRes)
			}()
			return
		}
		go func() {
			res := fn(ctx)
			onDone(res)
		}()
	}

	type bucketPendingWrite struct {
		st         *unitState
		item       map[string]jsontext.Value
		fallbackPC bool
	}
	var pendingWrites []bucketPendingWrite
	var firstWriteErr error
	flushBucketWrites := func(force bool) {
		if writeState == nil || len(pendingWrites) == 0 {
			return
		}
		if !force && len(pendingWrites) < incrementalWriteStep {
			return
		}
		entries := pendingWrites
		pendingWrites = nil
		batch := make([]map[string]jsontext.Value, len(entries))
		fallbackMask := make([]bool, len(entries))
		for i, e := range entries {
			batch[i] = e.item
			fallbackMask[i] = e.fallbackPC
		}
		err := s.commitTableItemsWithFallback(ctx, writeState, in.ChannelID, batch, fallbackMask, contacts)
		if err != nil {
			if firstWriteErr == nil {
				firstWriteErr = err
			}
			for _, e := range entries {
				e.st.commitOK = false
				e.st.commitErr = err
			}
			return
		}
		for _, e := range entries {
			e.st.commitOK = true
			e.st.commitErr = nil
		}
	}

	finalizeSingleRow := func(st *unitState, res chunkExecResult) {
		st.finished = true
		if res.err != nil {
			st.finalErr = res.err
			return
		}
		if len(res.subFailures) > 0 {
			st.finalErr = errors.ErrInvalidArgument.Newf("bucket %s has %d failed split sub-chunk(s)", st.unit.key, len(res.subFailures))
			return
		}
		if len(res.items) == 0 {
			st.finalErr = errors.ErrInvalidArgument.Newf("bucket %s produced 0 rows (expected strictly 1 row)", st.unit.key)
			return
		}
		item := maps.Clone(res.items[0])
		applySetToItem(item, cfg.tbl, st.resolvedSet)
		if writeState != nil && countProjectableItems([]map[string]jsontext.Value{item}, in.ChannelID, cfg.tbl) == 0 {
			writeState.droppedItems += len(res.items)
			st.finalErr = errors.ErrInvalidArgument.Newf("0 of %d items matched target table columns", len(res.items))
			return
		}
		st.finalItem = item
		st.finalSummary = res.summary
		fallbackPC := len(res.fallbackParticipantMask) > 0 && res.fallbackParticipantMask[0]
		pendingWrites = append(pendingWrites, bucketPendingWrite{st: st, item: item, fallbackPC: fallbackPC})
	}

	inFlight := 0
	for {
		flushBucketWrites(false)

		for inFlight < maxConc && len(reduceQueue) > 0 && ctx.Err() == nil {
			ui := reduceQueue[0]
			reduceQueue = reduceQueue[1:]
			st := states[ui]
			firstCh := st.unit.chunks[0]
			lastCh := st.unit.chunks[len(st.unit.chunks)-1]
			inFlight++
			inputObj := chunkStepInput{
				ParentID:     parentID,
				ChunkIndex:   ui + 1,
				TotalChunks:  len(states),
				UnitKey:      st.unit.key,
				Phase:        "unit_reduce",
				ChannelID:    string(in.ChannelID),
				SessionID:    in.SessionID,
				Start:        firstCh.RangeStart.UTC().Format(time.RFC3339Nano),
				End:          lastCh.RangeEnd.UTC().Format(time.RFC3339Nano),
				StartMsgID:   firstCh.StartMsgID,
				EndMsgID:     lastCh.EndMsgID,
				MessageCount: len(st.unit.filteredMsgs),
				Table:        cfg.tablePath,
			}
			unitIdx := ui
			submitLeaf(fmt.Sprintf("analyze.map/unit_reduce_%s", st.unit.key), inputObj, func(stepCtx context.Context) chunkExecResult {
				return s.executeUnitReduce(stepCtx, resolvedModel, in.Prompt, cfg, st.unit, st.unitHeader, st.chunkResults, st.resolvedSet, sessionOpenRows, unitIdx+1, workBudget, &strictDowngraded)
			}, func(res chunkExecResult) {
				doneCh <- taskCompletion{isReduce: true, unitIdx: unitIdx, res: res}
			})
		}

		for inFlight < maxConc && len(chunkQueue) > 0 && ctx.Err() == nil {
			task := chunkQueue[0]
			chunkQueue = chunkQueue[1:]
			st := states[task.unitIdx]
			chSlice := st.unit.chunks[task.chunkIdx]
			var overlapMsgs []model.Message
			if task.chunkIdx > 0 && cfg.overlap > 0 {
				prev := st.unit.chunks[task.chunkIdx-1].Messages
				take := min(cfg.overlap, len(prev))
				overlapMsgs = prev[len(prev)-take:]
			}
			inFlight++
			inputObj := chunkStepInput{
				ParentID:     parentID,
				ChunkIndex:   task.chunkIdx + 1,
				TotalChunks:  len(st.unit.chunks),
				UnitKey:      st.unit.key,
				Phase:        "chunk",
				ChannelID:    string(in.ChannelID),
				SessionID:    in.SessionID,
				Start:        chSlice.RangeStart.UTC().Format(time.RFC3339Nano),
				End:          chSlice.RangeEnd.UTC().Format(time.RFC3339Nano),
				StartMsgID:   chSlice.StartMsgID,
				EndMsgID:     chSlice.EndMsgID,
				MessageCount: len(chSlice.Messages),
				Table:        cfg.tablePath,
			}
			uIdx, cIdx := task.unitIdx, task.chunkIdx
			submitLeaf(fmt.Sprintf("analyze.map/unit_%s_chunk_%d_%d", st.unit.key, cIdx+1, len(st.unit.chunks)), inputObj, func(stepCtx context.Context) chunkExecResult {
				return s.executeChunkWithSplit(
					stepCtx,
					resolvedModel,
					in.Prompt,
					cfg.outputSchema,
					cfg.validationSchema,
					chSlice,
					overlapMsgs,
					replyAnchors,
					sessionOpenRows,
					st.unitHeader,
					in.ChannelID,
					in.SessionID,
					channelLabel,
					sessionName,
					contacts,
					cfg.loc,
					cfg.tbl,
					cfg.nonSetIdentityFlds,
					st.resolvedSet,
					cfg.anchorDateFields,
					nil,
					nil,
					activeBucketPCFields(cfg),
					cfg.selectOptionGuidance,
					true,
					cIdx+1,
					maxChunkAttempts,
					true,
					workBudget,
					&strictDowngraded,
					nil,
					len(st.unit.chunks) == 1,
					false,
				)
			}, func(res chunkExecResult) {
				doneCh <- taskCompletion{isReduce: false, unitIdx: uIdx, chunkIdx: cIdx, res: res}
			})
		}

		if inFlight == 0 {
			break
		}

		comp := <-doneCh
		inFlight--
		st := states[comp.unitIdx]
		if comp.isReduce {
			resCopy := comp.res
			st.reduceResult = &resCopy
			finalizeSingleRow(st, comp.res)
			continue
		}
		st.chunkResults[comp.chunkIdx] = comp.res
		st.chunksDone++
		if st.chunksDone == len(st.unit.chunks) {
			hasFailure := false
			for _, cr := range st.chunkResults {
				if cr.err != nil || len(cr.subFailures) > 0 {
					hasFailure = true
					break
				}
			}
			if hasFailure {
				for i := range st.chunkResults {
					if st.chunkResults[i].reduceReserved {
						workBudget.Release(1)
						st.chunkResults[i].reduceReserved = false
					}
				}
				st.finished = true
				if len(st.unit.chunks) == 1 && comp.res.err != nil {
					st.finalErr = comp.res.err
				}
			} else if len(st.unit.chunks) == 1 {
				if len(comp.res.items) > 1 {
					canReduce := comp.res.reduceReserved
					if !canReduce {
						canReduce = workBudget.TryReserve(1)
					}
					if canReduce {
						plannedSteps.Add(1)
						reduceQueue = append(reduceQueue, comp.unitIdx)
					} else {
						st.finished = true
						st.finalErr = errors.ErrInvalidArgument.Newf(
							"bucket %s requires unit_reduce after split recovery, but analyze.map work budget (%d units) is exhausted",
							st.unit.key, maxMapWorkUnits,
						)
					}
				} else {
					if comp.res.reduceReserved {
						workBudget.Release(1)
					}
					finalizeSingleRow(st, comp.res)
				}
			} else {
				anyItems := false
				for _, cr := range st.chunkResults {
					if len(cr.items) > 0 {
						anyItems = true
						break
					}
				}
				if anyItems {
					reduceQueue = append(reduceQueue, comp.unitIdx)
				} else {
					st.finished = true
					st.finalErr = errors.ErrInvalidArgument.Newf("bucket %s produced 0 rows (expected strictly 1 row)", st.unit.key)
				}
			}
		}
	}

	if ctx.Err() != nil {
		for _, task := range chunkQueue {
			states[task.unitIdx].chunkResults[task.chunkIdx] = chunkExecResult{err: ctx.Err()}
		}
		for _, ui := range reduceQueue {
			st := states[ui]
			if !st.finished {
				st.finished = true
				st.finalErr = ctx.Err()
			}
		}
		for _, st := range states {
			if !st.finished {
				st.finished = true
				st.finalErr = ctx.Err()
			}
		}
	}

	flushBucketWrites(true)

	cov := coverage
	out := MapOutput{
		Table: cfg.tablePath,
		Stats: MapStats{
			TotalMessages:    len(allMsgs),
			FilteredMessages: len(msgs),
			TotalChunks:      totalChunks,
		},
		Coverage:     &cov,
		Chunks:       make([]MapChunkSummary, 0, totalChunks),
		TopSenders:   topSenders,
		FailedChunks: []MapFailedChunk{},
	}

	var succeededIDs []string
	var failedGapObs []model.RunGapObservation
	chunkSeq := 0
	for _, st := range states {
		if st.reduceResult != nil && st.reduceResult.usage != nil {
			out.Stats.Usage = addLLMUsage(out.Stats.Usage, st.reduceResult.usage)
		}
		unitFailedLogged := false
		unitWriteFailed := writeState != nil && st.finalItem != nil && (!st.commitOK || st.commitErr != nil)
		unitWriteErrMsg := ""
		if unitWriteFailed {
			unitWriteErrMsg = formatTableWriteError(st.commitErr)
		}
		var unitSucceededIDs []string
		unitSucceededCount := 0
		for ci, chSlice := range st.unit.chunks {
			chunkSeq++
			res := st.chunkResults[ci]
			startISO := chSlice.RangeStart.UTC().Format(time.RFC3339Nano)
			endISO := chSlice.RangeEnd.UTC().Format(time.RFC3339Nano)
			if res.usage != nil {
				out.Stats.Usage = addLLMUsage(out.Stats.Usage, res.usage)
			}
			if unitWriteFailed {
				unitFailedLogged = true
				out.Stats.FailedChunks++
				out.Stats.FailedMessages += len(chSlice.Messages)
				out.Chunks = append(out.Chunks, MapChunkSummary{
					Index:        chunkSeq,
					Start:        startISO,
					End:          endISO,
					StartMsgID:   chSlice.StartMsgID,
					EndMsgID:     chSlice.EndMsgID,
					MessageCount: len(chSlice.Messages),
					Status:       "failed",
					Usage:        res.usage,
					Error:        unitWriteErrMsg,
				})
				out.FailedChunks = append(out.FailedChunks, MapFailedChunk{
					Index:        chunkSeq,
					Start:        startISO,
					End:          endISO,
					StartMsgID:   chSlice.StartMsgID,
					EndMsgID:     chSlice.EndMsgID,
					MessageCount: len(chSlice.Messages),
					Error:        unitWriteErrMsg,
				})
				failedGapObs = append(failedGapObs, model.RunGapObservation{
					Gap: model.RunGap{
						ChannelID:  in.ChannelID,
						SessionID:  in.SessionID,
						Start:      startISO,
						End:        endISO,
						StartMsgID: chSlice.StartMsgID,
						EndMsgID:   chSlice.EndMsgID,
						Error:      unitWriteErrMsg,
					},
					Messages: extractGapMessages(chSlice.Messages),
				})
				continue
			}
			subFailedMsgs := 0
			for si, sf := range res.subFailures {
				sf.Index = chunkSeq
				out.Stats.FailedChunks++
				out.Stats.FailedMessages += sf.MessageCount
				subFailedMsgs += sf.MessageCount
				out.FailedChunks = append(out.FailedChunks, sf)
				var gapMsgs []model.RunGapMessage
				if si < len(res.subFailureMsgs) {
					gapMsgs = res.subFailureMsgs[si]
				}
				failedGapObs = append(failedGapObs, model.RunGapObservation{
					Gap: model.RunGap{
						ChannelID:  in.ChannelID,
						SessionID:  in.SessionID,
						Start:      sf.Start,
						End:        sf.End,
						StartMsgID: sf.StartMsgID,
						EndMsgID:   sf.EndMsgID,
						Error:      sf.Error,
					},
					Messages: gapMsgs,
				})
			}
			if len(res.subFailures) > 0 {
				unitFailedLogged = true
				unitSucceededCount += max(len(chSlice.Messages)-subFailedMsgs, 0)
				unitSucceededIDs = append(unitSucceededIDs, res.succeededMsgIDs...)
				out.Chunks = append(out.Chunks, MapChunkSummary{
					Index:        chunkSeq,
					Start:        startISO,
					End:          endISO,
					StartMsgID:   chSlice.StartMsgID,
					EndMsgID:     chSlice.EndMsgID,
					MessageCount: len(chSlice.Messages),
					Status:       "failed",
					Summary:      res.summary,
					Usage:        res.usage,
					Error:        formatSubFailureError(res.subFailures),
				})
				continue
			}
			chunkErr := res.err
			if chunkErr == nil && len(st.unit.chunks) == 1 && st.finalErr != nil {
				chunkErr = st.finalErr
			}
			if chunkErr != nil {
				unitFailedLogged = true
				errMsg := formatChunkError(chunkErr)
				out.Stats.FailedChunks++
				out.Stats.FailedMessages += len(chSlice.Messages)
				out.Chunks = append(out.Chunks, MapChunkSummary{
					Index:        chunkSeq,
					Start:        startISO,
					End:          endISO,
					StartMsgID:   chSlice.StartMsgID,
					EndMsgID:     chSlice.EndMsgID,
					MessageCount: len(chSlice.Messages),
					Status:       "failed",
					Usage:        res.usage,
					Error:        errMsg,
				})
				out.FailedChunks = append(out.FailedChunks, MapFailedChunk{
					Index:        chunkSeq,
					Start:        startISO,
					End:          endISO,
					StartMsgID:   chSlice.StartMsgID,
					EndMsgID:     chSlice.EndMsgID,
					MessageCount: len(chSlice.Messages),
					Error:        errMsg,
				})
				failedGapObs = append(failedGapObs, model.RunGapObservation{
					Gap: model.RunGap{
						ChannelID:  in.ChannelID,
						SessionID:  in.SessionID,
						Start:      startISO,
						End:        endISO,
						StartMsgID: chSlice.StartMsgID,
						EndMsgID:   chSlice.EndMsgID,
						Error:      errMsg,
					},
					Messages: extractGapMessages(chSlice.Messages),
				})
				continue
			}
			out.Stats.SucceededChunks++
			unitSucceededCount += len(chSlice.Messages)
			unitSucceededIDs = append(unitSucceededIDs, extractMsgIDs(chSlice.Messages)...)
			itemCount := 0
			if len(st.unit.chunks) == 1 && st.finalItem != nil {
				itemCount = 1
			} else if len(res.rawItems) > 0 {
				itemCount = 1
			}
			chunkSummary := res.summary
			if len(st.unit.chunks) == 1 && st.finalSummary != "" {
				chunkSummary = st.finalSummary
			}
			out.Chunks = append(out.Chunks, MapChunkSummary{
				Index:        chunkSeq,
				Start:        startISO,
				End:          endISO,
				StartMsgID:   chSlice.StartMsgID,
				EndMsgID:     chSlice.EndMsgID,
				MessageCount: len(chSlice.Messages),
				ItemCount:    itemCount,
				Status:       "succeeded",
				Summary:      chunkSummary,
				Usage:        res.usage,
			})
		}
		if unitWriteFailed {
			continue
		}
		if st.finalItem != nil {
			out.Stats.ExtractedItems++
			out.Stats.SucceededMessages += unitSucceededCount
			succeededIDs = append(succeededIDs, unitSucceededIDs...)
		} else if st.finalErr != nil && !unitFailedLogged && len(st.unit.chunks) > 1 {
			firstCh := st.unit.chunks[0]
			lastCh := st.unit.chunks[len(st.unit.chunks)-1]
			startISO := firstCh.RangeStart.UTC().Format(time.RFC3339Nano)
			endISO := lastCh.RangeEnd.UTC().Format(time.RFC3339Nano)
			errMsg := formatChunkError(st.finalErr)
			out.Stats.FailedChunks++
			out.Stats.FailedMessages += len(st.unit.filteredMsgs)
			out.FailedChunks = append(out.FailedChunks, MapFailedChunk{
				Index:        chunkSeq,
				Start:        startISO,
				End:          endISO,
				StartMsgID:   firstCh.StartMsgID,
				EndMsgID:     lastCh.EndMsgID,
				MessageCount: len(st.unit.filteredMsgs),
				Error:        errMsg,
			})
			failedGapObs = append(failedGapObs, model.RunGapObservation{
				Gap: model.RunGap{
					ChannelID:  in.ChannelID,
					SessionID:  in.SessionID,
					Start:      startISO,
					End:        endISO,
					StartMsgID: firstCh.StartMsgID,
					EndMsgID:   lastCh.EndMsgID,
					Error:      errMsg,
				},
				Messages: extractGapMessages(st.unit.filteredMsgs),
			})
		} else {
			out.Stats.SucceededMessages += unitSucceededCount
			succeededIDs = append(succeededIDs, unitSucceededIDs...)
		}
	}

	if writeState != nil && firstWriteErr == nil {
		s.consolidateTableTaxonomy(ctx, resolvedModel, writeState, &out)
	}

	if collector := model.RunCollectorFrom(ctx); collector != nil {
		if cfg.tbl != nil && cfg.tbl.nodeID != "" {
			collector.RecordTableTarget(cfg.tbl.nodeID, cfg.tablePath)
		}
		if out.Stats.Usage != nil {
			collector.AddUsage(out.Stats.Usage)
		}
		rawIDs, noiseIDs := splitRawAndNoiseIDs(allMsgs)
		collector.RecordAnalyzeCoverage(model.RunAnalyzeCoverageObservation{
			ChannelID:    in.ChannelID,
			SessionID:    in.SessionID,
			RawMsgIDs:    rawIDs,
			NoiseMsgIDs:  noiseIDs,
			SucceededIDs: succeededIDs,
			FailedGaps:   failedGapObs,
			Complete:     coverage.Complete,
			RangeStart:   fetchStart,
			RangeEnd:     fetchEnd,
		})
		out.RunTotals, out.NetGaps = collector.CoverageSnapshot()
	}

	applyWriteStateToOutput(&out, writeState)
	if firstWriteErr != nil {
		return out, firstWriteErr
	}
	return out, nil
}

func applyWriteStateToOutput(out *MapOutput, st *tableWriteState) {
	if st == nil {
		return
	}
	ins := st.insertedRows
	upd := st.updatedRows
	total := st.totalItems
	out.InsertedRows = &ins
	out.UpdatedRows = &upd
	out.TotalRows = &total
	out.SkippedUnmatched = st.skippedUnmatched
	out.DroppedItems = st.droppedItems
	out.FieldStats = st.buildFieldStats()
	if st.sampleItems == nil {
		out.SampleItems = []jsontext.Value{}
	} else {
		out.SampleItems = st.sampleItems
	}
	if st.totalItems > len(out.SampleItems) {
		out.SampleTruncated = true
		out.SampleHint = sampleTruncatedHint
	}
}

func resolveSetMap(setByFieldName map[string]any, pctx setPlaceholderContext) map[string]any {
	if len(setByFieldName) == 0 {
		return nil
	}
	out := make(map[string]any, len(setByFieldName))
	for name, rawVal := range setByFieldName {
		if v, ok := resolveSetValue(rawVal, pctx); ok {
			out[name] = v
		}
	}
	return out
}

func stripSetFieldsFromItem(item map[string]jsontext.Value, tbl *resolvedTableInfo) {
	if tbl == nil || len(tbl.setFieldIDs) == 0 || len(item) == 0 {
		return
	}
	for _, f := range tbl.fields {
		if !tbl.setFieldIDs[f.ID] {
			continue
		}
		for k := range item {
			if k == f.Name || strings.EqualFold(k, f.Name) || k == string(f.ID) {
				delete(item, k)
			}
		}
	}
}

func applySetToItem(item map[string]jsontext.Value, tbl *resolvedTableInfo, resolvedSet map[string]any) {
	if len(resolvedSet) == 0 {
		return
	}
	for name, val := range resolvedSet {
		encoded, err := json.Marshal(val)
		if err != nil {
			continue
		}
		if tbl != nil {
			if f, ok := resolveTableField(tbl, name); ok {
				for k := range item {
					if k != f.Name && (strings.EqualFold(k, f.Name) || k == string(f.ID)) {
						delete(item, k)
					}
				}
				item[f.Name] = encoded
				continue
			}
		}
		item[name] = encoded
	}
}

func (s *Service) executeUnitReduce(
	ctx context.Context,
	resolved llm.ResolvedModel,
	prompt string,
	cfg *mapPreparedConfig,
	u workUnit,
	unitHeader string,
	chunkResults []chunkExecResult,
	resolvedSet map[string]any,
	openRows []OpenRowHint,
	unitIndex int,
	workBudget *workUnitBudget,
	strictDowngraded *atomic.Bool,
) chunkExecResult {
	var sb strings.Builder
	fmt.Fprintf(&sb, "Reduce and merge the partial chunk extractions below for bucket %s (%s) into ONE unified final record.\n", u.key, cfg.bucketizer.Name())
	if unitHeader != "" {
		fmt.Fprintf(&sb, "unit_stats: %s\n", unitHeader)
	}
	if len(openRows) > 0 {
		sb.WriteString("previous_state:\n")
		for _, row := range openRows {
			fmt.Fprintf(&sb, "- %s: %s\n", row.RowID, row.Title)
		}
	}
	fmt.Fprintf(&sb, "Original extraction instructions: %s\n\nPartial chunk outputs:\n", prompt)
	allowedURIs := map[string]bool{}
	fallbackPrimaryURI := ""
	collectAllowedFromItem := func(item map[string]jsontext.Value) {
		if cfg.tbl == nil {
			return
		}
		for _, f := range cfg.tbl.fields {
			if !f.Writable || f.Kind != "message" {
				continue
			}
			_, val, ok := findItemFieldValue(item, f)
			if !ok {
				continue
			}
			for _, raw := range DecodeStringOrSlice(val) {
				if ref, err := uri.ParseMessageURI(strings.TrimSpace(raw)); err == nil {
					canonical := uri.FormatMessageURI(ref.ChannelID, ref.SessionID, ref.MessageID)
					allowedURIs[canonical] = true
					if fallbackPrimaryURI == "" && cfg.tbl.messageField != nil && f.ID == cfg.tbl.messageField.ID {
						fallbackPrimaryURI = canonical
					}
				}
			}
		}
	}

	partIdx := 0
	for i, cr := range chunkResults {
		if cr.err != nil {
			continue
		}
		for _, item := range cr.items {
			collectAllowedFromItem(item)
		}
		if len(cr.items) <= 1 {
			partIdx++
			fmt.Fprintf(&sb, "--- Chunk %d ---\nSummary: %s\n", partIdx, cr.summary)
			if len(cr.items) == 1 {
				raw, _ := json.Marshal(cr.items[0])
				fmt.Fprintf(&sb, "Partial Record: %s\n", raw)
			}
			continue
		}
		for j, item := range cr.items {
			partIdx++
			subSummary := cr.summary
			if j < len(cr.itemSummaries) && cr.itemSummaries[j] != "" {
				subSummary = cr.itemSummaries[j]
			}
			fmt.Fprintf(&sb, "--- Chunk %d (part %d.%d) ---\nSummary: %s\n", partIdx, i+1, j+1, subSummary)
			raw, _ := json.Marshal(item)
			fmt.Fprintf(&sb, "Partial Record: %s\n", raw)
		}
	}

	instructions := "You are merging multiple partial chunk extractions from one time/session bucket into ONE consolidated JSON record. " +
		"Return a JSON object with \"items\" containing strictly 1 merged object matching the schema and \"chunkSummary\" containing 3-5 concrete sentences retaining specific entities, numbers, disagreements, and conclusions. " +
		"For any message anchor or message evidence columns, copy valid morning://... message URIs verbatim from the Partial Records above; NEVER output local anchors like ⟦12⟧ or invent new URIs. " +
		cfg.selectOptionGuidance +
		"Return valid JSON only."

	legacyTarget := legacyAnchorAliasTarget(cfg.tbl)
	items, summary, usage, err, _ := s.callLLMWithCleanRetry(ctx, resolved, instructions, sb.String(), cfg.outputSchema, cfg.validationSchema, legacyTarget, maxChunkAttempts, mapCallControls{
		strictDowngraded: strictDowngraded,
		workBudget:       workBudget,
	})
	if err != nil {
		return chunkExecResult{
			usage: usage,
			err:   err,
			stepOutput: chunkStepOutput{
				ChunkIndex: unitIndex,
				Usage:      usage,
				Error:      formatChunkError(err),
			},
		}
	}
	if len(items) == 0 {
		zeroErr := errors.ErrInvalidArgument.Newf("unit_reduce for bucket %s returned 0 items", u.key)
		return chunkExecResult{
			usage: usage,
			err:   zeroErr,
			stepOutput: chunkStepOutput{
				ChunkIndex: unitIndex,
				Usage:      usage,
				Error:      zeroErr.Error(),
			},
		}
	}
	merged := maps.Clone(items[0])
	verifyReducedItemMessageFields(merged, cfg.tbl, cfg.setFieldIDs, allowedURIs, fallbackPrimaryURI)
	sanitizeItemLocalAnchors(merged, cfg.tbl)
	stripSetFieldsFromItem(merged, cfg.tbl)
	applySetToItem(merged, cfg.tbl, resolvedSet)
	if len(cfg.anchorDateFields) > 0 {
		if anchorTime := resolveReducedAnchorTime(merged, cfg.tbl, u); !anchorTime.IsZero() {
			anchorLoc := cfg.loc
			if anchorLoc == nil {
				anchorLoc = time.Local
			}
			anchorDate := anchorTime.In(anchorLoc).Format(time.DateOnly)
			anchorSet := make(map[string]any, len(cfg.anchorDateFields))
			for _, fieldName := range cfg.anchorDateFields {
				anchorSet[fieldName] = anchorDate
			}
			applySetToItem(merged, cfg.tbl, anchorSet)
		}
	}
	var fallbackMask []bool
	if cfg.writeParticipantCount && len(cfg.participantCountFields) > 0 {
		count := countValidIdentityURIs(merged, cfg.nonSetIdentityFlds)
		isFallback := false
		if count == 0 {
			for _, cr := range chunkResults {
				if cr.err != nil {
					continue
				}
				for _, chItem := range cr.items {
					if n, ok := extractParticipantCountValue(chItem, cfg.participantCountFields); ok && n > count {
						count = n
					}
				}
			}
			if count == 0 {
				isFallback = true
			}
		}
		pcSet := make(map[string]any, len(cfg.participantCountFields))
		for _, fieldName := range cfg.participantCountFields {
			pcSet[fieldName] = count
		}
		applySetToItem(merged, cfg.tbl, pcSet)
		fallbackMask = []bool{isFallback}
	}
	summary = sanitizeLocalAnchorsInText(summary)
	raw, _ := json.Marshal(merged)
	return chunkExecResult{
		items:                   []map[string]jsontext.Value{merged},
		fallbackParticipantMask: fallbackMask,
		rawItems:                []jsontext.Value{raw},
		summary:                 summary,
		usage:                   usage,
		stepOutput: chunkStepOutput{
			ChunkIndex: unitIndex,
			ItemCount:  1,
			Summary:    summary,
			Items:      []jsontext.Value{raw},
			Usage:      usage,
		},
	}
}

func resolveReducedAnchorTime(merged map[string]jsontext.Value, tbl *resolvedTableInfo, u workUnit) time.Time {
	msgTimeByURI := map[string]time.Time{}
	recordMsgs := func(msgs []model.Message) {
		for _, m := range msgs {
			if m.ID == "" || m.Time.IsZero() {
				continue
			}
			uStr := uri.FormatMessageURI(string(m.ChannelID), m.SessionID, m.ID)
			if _, exists := msgTimeByURI[uStr]; !exists {
				msgTimeByURI[uStr] = m.Time
			}
		}
	}
	recordMsgs(u.allMsgs)
	recordMsgs(u.filteredMsgs)
	for _, ch := range u.chunks {
		recordMsgs(ch.Messages)
	}

	firstFieldTime := func(f model.TableFieldInfo) time.Time {
		_, rawVal, ok := findItemFieldValue(merged, f)
		if !ok {
			return time.Time{}
		}
		for _, cand := range DecodeStringOrSlice(rawVal) {
			ref, err := uri.ParseMessageURI(strings.TrimSpace(cand))
			if err != nil {
				continue
			}
			canonical := uri.FormatMessageURI(ref.ChannelID, ref.SessionID, ref.MessageID)
			if t, found := msgTimeByURI[canonical]; found && !t.IsZero() {
				return t
			}
		}
		return time.Time{}
	}

	if tbl != nil && tbl.messageField != nil {
		if t := firstFieldTime(*tbl.messageField); !t.IsZero() {
			return t
		}
	}
	if tbl != nil {
		for _, ef := range tbl.extraMessageFields {
			if t := firstFieldTime(ef); !t.IsZero() {
				return t
			}
		}
	}
	for _, ch := range u.chunks {
		for _, m := range ch.Messages {
			if !m.Time.IsZero() {
				return m.Time
			}
		}
		if !ch.RangeStart.IsZero() {
			return ch.RangeStart
		}
	}
	for _, m := range u.filteredMsgs {
		if !m.Time.IsZero() {
			return m.Time
		}
	}
	for _, m := range u.allMsgs {
		if !m.Time.IsZero() {
			return m.Time
		}
	}
	return time.Time{}
}

func resolveMapConcurrency(requested, chunkCount int) int {
	if requested <= 0 {
		return max(min(chunkCount, maxMapConcurrency), 1)
	}
	return min(requested, maxMapConcurrency)
}

func (s *Service) executeChunksInFlow(
	ctx context.Context,
	flow *workflow.Flow,
	parentID string,
	in MapInput,
	tablePath string,
	chunks []Chunk,
	maxConc int,
	results []chunkExecResult,
	runChunk func(context.Context, int) chunkExecResult,
) {
	total := int64(len(chunks))
	_ = flow.SetStage(ctx, "analyze.map", 0, total)
	sem := make(chan struct{}, maxConc)
	var completed atomic.Int64
	var stageMu sync.Mutex
	var wg sync.WaitGroup
	recordProgress := func(progressCtx context.Context) {
		stageMu.Lock()
		defer stageMu.Unlock()
		done := completed.Add(1)
		_ = flow.SetStage(progressCtx, "analyze.map", done, total)
	}

	for i, chSlice := range chunks {
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			results[i] = chunkExecResult{err: ctx.Err()}
			recordProgress(context.WithoutCancel(ctx))
			continue
		}

		inputObj := chunkStepInput{
			ParentID:     parentID,
			ChunkIndex:   i + 1,
			TotalChunks:  len(chunks),
			ChannelID:    string(in.ChannelID),
			SessionID:    in.SessionID,
			Start:        chSlice.RangeStart.UTC().Format(time.RFC3339Nano),
			End:          chSlice.RangeEnd.UTC().Format(time.RFC3339Nano),
			StartMsgID:   chSlice.StartMsgID,
			EndMsgID:     chSlice.EndMsgID,
			MessageCount: len(chSlice.Messages),
			Table:        tablePath,
		}
		inputRaw, _ := json.Marshal(inputObj)
		inputData := string(inputRaw)
		runID := flow.RunID()
		idx := i
		future, err := flow.Submit(ctx, workflow.StepSpec{
			Name: fmt.Sprintf("analyze.map/chunk_%d_%d", idx+1, len(chunks)),
			Input: &trace.Content{
				ID:        base.NewTraceContentID(),
				RunID:     runID,
				Format:    "json",
				Data:      inputData,
				Bytes:     int64(len(inputData)),
				CreatedAt: sqltype.NormalizeTime(time.Now()),
			},
		}, func(stepCtx context.Context, step *workflow.Step) error {
			res := runChunk(stepCtx, idx)
			results[idx] = res
			outRaw, _ := json.Marshal(res.stepOutput)
			outData := string(outRaw)
			return step.Result(res.err, &trace.Content{
				ID:        base.NewTraceContentID(),
				RunID:     runID,
				Format:    "json",
				Data:      outData,
				Bytes:     int64(len(outData)),
				CreatedAt: sqltype.NormalizeTime(time.Now()),
			})
		})
		if err != nil {
			<-sem
			results[idx] = chunkExecResult{err: err}
			recordProgress(context.WithoutCancel(ctx))
			continue
		}

		wg.Go(func() {
			defer func() { <-sem }()
			_, waitErr := future.Wait(context.WithoutCancel(ctx))
			if waitErr != nil && results[idx].err == nil {
				results[idx].err = waitErr
			}
			recordProgress(context.WithoutCancel(ctx))
		})
	}
	wg.Wait()
}

func executeChunksInPool(
	ctx context.Context,
	count int,
	maxConc int,
	results []chunkExecResult,
	runChunk func(context.Context, int) chunkExecResult,
) {
	sem := make(chan struct{}, maxConc)
	var wg sync.WaitGroup
	for i := range count {
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			results[i] = chunkExecResult{err: ctx.Err()}
			continue
		}
		idx := i
		wg.Go(func() {
			defer func() { <-sem }()
			results[idx] = runChunk(ctx, idx)
		})
	}
	wg.Wait()
}

func (s *Service) retryBackoff(attempt int) time.Duration {
	if len(s.retryBackoffs) == 0 {
		return 0
	}
	if attempt < len(s.retryBackoffs) {
		return s.retryBackoffs[attempt]
	}
	return s.retryBackoffs[len(s.retryBackoffs)-1]
}

func isStrictUnsupportedErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, llm.ErrStrictSchemaUnsupported) {
		return true
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) ||
		errors.Is(err, llm.ErrTransient) || errors.Is(err, llm.ErrContextOverflow) ||
		errors.Is(err, llm.ErrContentFilter) || errors.Is(err, llm.ErrLength) ||
		errors.Is(err, llm.ErrOutputSchema) || errors.Is(err, llm.ErrStructuredOutputStalled) ||
		errors.Is(err, errors.ErrInvalidArgument) || errors.Is(err, errors.ErrResourceExhausted) {
		return false
	}
	detail := errors.Describe(err).Detail
	if detail == "" {
		detail = err.Error()
	}
	return llm.IsStrictSchemaUnsupportedMessage(detail)
}

func isIncompleteResponseErr(err error) bool {
	if !errors.Is(err, llm.ErrResponse) {
		return false
	}
	if meta, ok := llm.ErrorMeta(err); ok && meta.HTTPStatus > 0 {
		return false
	}
	rep := errors.Describe(err)
	return rep != nil && strings.Contains(rep.Detail, "Model response did not complete")
}

func isNonPoisonBadRequestCode(code string) bool {
	switch strings.ToLower(strings.TrimSpace(code)) {
	case "authentication_error", "permission_error", "invalid_api_key",
		"unauthorized", "forbidden", "access_denied", "unauthenticated", "permission_denied",
		"insufficient_quota", "billing_hard_limit_reached", "quota_exceeded", "rate_limit_exceeded",
		"account_deactivated", "invalid_organization",
		"context_length_exceeded", "context_window_exceeded", "model_context_window_exceeded", "prompt_too_long",
		"model_not_found", "not_found_error":
		return true
	}
	return false
}

// isPoisonSplittableErr reports whether err is a content-filter rejection or a non-auth/non-overflow HTTP 400
// eligible for Phase 2 poison bisection in free-extraction mode.
func isPoisonSplittableErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	if errors.Is(err, llm.ErrContentFilter) {
		return true
	}
	if errors.Is(err, llm.ErrContextOverflow) || errors.Is(err, llm.ErrStrictSchemaUnsupported) ||
		errors.Is(err, llm.ErrTransient) || errors.Is(err, llm.ErrLength) ||
		errors.Is(err, llm.ErrOutputSchema) || errors.Is(err, llm.ErrStructuredOutputStalled) {
		return false
	}
	meta, ok := llm.ErrorMeta(err)
	if !ok || meta.HTTPStatus != http.StatusBadRequest {
		return false
	}
	if isNonPoisonBadRequestCode(meta.Code) || isNonPoisonBadRequestCode(meta.Type) {
		return false
	}
	return true
}

func normalizeForSchemaValidation(raw jsontext.Value, anchorFieldName string) jsontext.Value {
	if raw.Kind() != '{' {
		return raw
	}
	var obj map[string]jsontext.Value
	if err := json.Unmarshal(raw, &obj); err != nil {
		return raw
	}
	changed := false
	if _, hasChunkSummary := obj["chunkSummary"]; !hasChunkSummary {
		if sumRaw, hasSummary := obj["summary"]; hasSummary && sumRaw.Kind() == '"' {
			obj["chunkSummary"] = sumRaw
			delete(obj, "summary")
			changed = true
		}
	}
	if anchorFieldName != "" {
		if itemsRaw, hasItems := obj["items"]; hasItems && itemsRaw.Kind() == '[' {
			var arr []map[string]jsontext.Value
			if json.Unmarshal(itemsRaw, &arr) == nil {
				itemsChanged := false
				for _, item := range arr {
					if anchorRaw, hasLegacy := item["messageAnchor"]; hasLegacy {
						if _, hasTarget := item[anchorFieldName]; !hasTarget {
							item[anchorFieldName] = anchorRaw
						}
						delete(item, "messageAnchor")
						itemsChanged = true
					}
				}
				if itemsChanged {
					if encoded, err := json.Marshal(arr); err == nil {
						obj["items"] = encoded
						changed = true
					}
				}
			}
		}
	}
	if !changed {
		return raw
	}
	encoded, err := json.Marshal(obj)
	if err != nil {
		return raw
	}
	return encoded
}

// callLLMWithCleanRetry executes up to maxAttempts calls while preserving prompt cache:
//   - Instructions are never mutated across retries.
//   - Bad/partial resp.Text is never appended as RoleAssistant.
//   - Schema/parse retries append a single concise corrective UserMessage after the original UserMessage.
//   - Transient/single-call-timeout errors wait backoff (respecting ctx.Done()) and retry with unchanged messages.
//   - Strict: true is enabled by default; if an upstream gateway explicitly rejects strict/schema mode
//     (llm.ErrStrictSchemaUnsupported), it logs a warning and retries once with Strict: false.
type mapCallControls struct {
	strictDowngraded *atomic.Bool
	workBudget       *workUnitBudget
	probeState       *poisonSplitState
}

var errProbeBudgetExhausted = errors.Define(
	"analyze.probe_budget_exhausted",
	errors.ResourceExhausted,
	"Poison split probe request budget exhausted",
	"",
)

func (s *Service) callLLMWithCleanRetry(
	ctx context.Context,
	resolved llm.ResolvedModel,
	instructions string,
	userContent string,
	outputSchema jsontext.Value,
	validationSchema *jsonschema.Schema,
	anchorFieldName string,
	maxAttempts int,
	ctrl mapCallControls,
) ([]map[string]jsontext.Value, string, *llm.Usage, error, bool) {
	if maxAttempts < 1 {
		maxAttempts = 1
	}
	if validationSchema == nil && len(outputSchema) > 0 {
		if compiled, err := agenttool.CompileSchema(outputSchema); err == nil {
			validationSchema = compiled
		}
	}
	sum := sha256.Sum256([]byte(userContent))
	cacheKey := "analyze-map:" + hex.EncodeToString(sum[:8])
	baseMsg := llm.UserMessage(userContent, nil)
	messages := []llm.Message{baseMsg}
	var totalUsage *llm.Usage
	useStrict := ctrl.strictDowngraded == nil || !ctrl.strictDowngraded.Load()
	strictDowngraded := !useStrict
	incompleteRetried := false

	for attempt := 0; attempt < maxAttempts; attempt++ {
		if !ctrl.probeState.tryConsumeProbeCall() {
			return nil, "", totalUsage, errProbeBudgetExhausted, false
		}
		req := llm.Request{
			Model:        resolved,
			Instructions: instructions,
			Messages:     messages,
			OutputSchema: outputSchema,
			Strict:       useStrict,
			DisableTools: true,
			CacheKey:     cacheKey,
		}
		resp, err := s.llmClient.Generate(ctx, req, nil)
		if resp.Usage != nil {
			totalUsage = addLLMUsage(totalUsage, resp.Usage)
		}
		if err != nil {
			if useStrict && !strictDowngraded && ctx.Err() == nil && isStrictUnsupportedErr(err) {
				xlog.WithError(zerolog.Ctx(ctx).Warn().Str("model", resolved.ModelID).Str("protocol", resolved.Protocol), err).Msg("analyze.map strict structured output rejected; retrying with strict=false")
				useStrict = false
				strictDowngraded = true
				if ctrl.strictDowngraded != nil {
					ctrl.strictDowngraded.Store(true)
				}
				attempt--
				continue
			}
			isSchemaErr := errors.Is(err, llm.ErrOutputSchema) || errors.Is(err, llm.ErrStructuredOutputStalled)
			isTransient := errors.Is(err, llm.ErrTransient) || (errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil)
			isIncompleteRetry := !incompleteRetried && isIncompleteResponseErr(err)
			if attempt+1 < maxAttempts {
				if isSchemaErr {
					messages = []llm.Message{
						baseMsg,
						llm.UserMessage("Your previous response violated the required JSON schema ("+formatChunkError(err)+"). Reply again with one valid compact JSON object matching the schema only.", nil),
					}
					continue
				}
				if isTransient || isIncompleteRetry {
					if isIncompleteRetry {
						if ctrl.workBudget != nil && !ctrl.workBudget.TryReserve(1) {
							return nil, "", totalUsage, err, false
						}
						incompleteRetried = true
					}
					if wait := s.retryBackoff(attempt); wait > 0 {
						timer := time.NewTimer(wait)
						select {
						case <-timer.C:
						case <-ctx.Done():
							timer.Stop()
							return nil, "", totalUsage, ctx.Err(), false
						}
					}
					continue
				}
			}
			return nil, "", totalUsage, err, isSchemaErr
		}

		cleaned := stripCodeFence(strings.TrimSpace(resp.Text))
		if validationSchema != nil {
			rawVal := jsontext.Value(cleaned)
			if cleaned == "" || !rawVal.IsValid() {
				valErr := llm.ErrOutputSchema.New("Response is not valid JSON")
				if attempt+1 < maxAttempts {
					messages = []llm.Message{
						baseMsg,
						llm.UserMessage("Your previous response could not be parsed as valid JSON. Reply again with a single valid JSON object {\"items\": [...], \"chunkSummary\": \"...\"} matching the schema and no extra prose.", nil),
					}
					continue
				}
				return nil, "", totalUsage, valErr, true
			}
			candidate := normalizeForSchemaValidation(rawVal, anchorFieldName)
			if valErr := agenttool.ValidateJSON(validationSchema, candidate); valErr != nil {
				schemaErr := llm.ErrOutputSchema.Wrap(valErr, "Model output violated analyze.map schema: "+errors.Describe(valErr).Detail)
				if attempt+1 < maxAttempts {
					messages = []llm.Message{
						baseMsg,
						llm.UserMessage("Your previous response violated the required JSON schema ("+formatChunkError(schemaErr)+"). Reply again with a single valid JSON object {\"items\": [...], \"chunkSummary\": \"...\"} using the exact schema property names only.", nil),
					}
					continue
				}
				return nil, "", totalUsage, schemaErr, true
			}
		}

		items, summary, parseErr := parseChunkResponse(cleaned)
		if parseErr != nil {
			if attempt+1 < maxAttempts {
				messages = []llm.Message{
					baseMsg,
					llm.UserMessage("Your previous response violated the required JSON format ("+parseErr.Error()+"). Reply again with a single valid JSON object {\"items\": [...], \"chunkSummary\": \"...\"} and no extra prose.", nil),
				}
				continue
			}
			return nil, "", totalUsage, parseErr, true
		}
		return items, summary, totalUsage, nil, false
	}
	return nil, "", totalUsage, errors.ErrInternal.New("Chunk extraction exhausted retries"), false
}

func (s *Service) executeChunkWithSplit(
	ctx context.Context,
	resolved llm.ResolvedModel,
	prompt string,
	outputSchema jsontext.Value,
	validationSchema *jsonschema.Schema,
	chSlice Chunk,
	overlapMsgs []model.Message,
	replyAnchors map[string]model.Message,
	openRows []OpenRowHint,
	unitHeader string,
	channelID base.ChannelID,
	sessionID string,
	channelLabel string,
	sessionName string,
	contacts map[string]contactProfile,
	loc *time.Location,
	tbl *resolvedTableInfo,
	nonSetIdentityFields []model.TableFieldInfo,
	resolvedSet map[string]any,
	anchorDateFields []string,
	threadSetFields map[string]any,
	threadIndex map[string]threadSignal,
	participantCountFields []string,
	selectOptionGuidance string,
	singleRow bool,
	chunkIndex int,
	maxAttempts int,
	allowSplit bool,
	workBudget *workUnitBudget,
	strictDowngraded *atomic.Bool,
	probeState *poisonSplitState,
	splitNeedsExtraReduce bool,
	suppressExternalQuote bool,
) chunkExecResult {
	transcript, meta := BuildChunkTranscript(TranscriptInput{
		ChannelID:             channelID,
		SessionID:             sessionID,
		ChannelLabel:          channelLabel,
		SessionName:           sessionName,
		Messages:              chSlice.Messages,
		Overlap:               overlapMsgs,
		ReplyAnchors:          replyAnchors,
		OpenRows:              openRows,
		UnitStats:             unitHeader,
		LookupContact:         func(senderID string) string { return contacts[senderID].preferred },
		Location:              loc,
		UseLocalAnchors:       true,
		SuppressExternalQuote: suppressExternalQuote,
	})
	var idResolver *chunkIdentityResolver
	if tbl != nil && len(nonSetIdentityFields) > 0 {
		idResolver = buildIdentityResolver(channelID, meta, chSlice.Messages, contacts)
	}

	anchorFieldName := ""
	if tbl != nil && tbl.messageField != nil {
		anchorFieldName = tbl.messageField.Name
	} else if canFallbackMessageKey(tbl) {
		anchorFieldName = "message"
	}

	var extraMultiMsgNames []string
	if tbl != nil {
		for _, ef := range tbl.extraMessageFields {
			if ef.Config.Multiple {
				extraMultiMsgNames = append(extraMultiMsgNames, fmt.Sprintf("%q", ef.Name))
			}
		}
	}

	instructions := "You are analyzing one chronological chunk of a chat transcript (<transcript v=2>). " +
		"Messages in 'context (read-only, not citable)' are background overlap only; do not extract records solely from overlap context or cite overlap messages. " +
		"Messages under 'messages:' are prefixed with local anchors ⟦1⟧, ⟦2⟧, etc. "
	if anchorFieldName != "" {
		instructions += "When an extracted record comes from one specific source message, put its local anchor (e.g. \"⟦12⟧\") in the \"" + anchorFieldName + "\" field. " +
			"If a record spans multiple messages, pick the single most representative initiating or concluding message anchor like ⟦12⟧ (leave empty only if truly no single message applies) — never invent or guess anchors. "
	}
	if len(extraMultiMsgNames) > 0 {
		instructions += "For the multi-anchor evidence column(s) " + strings.Join(extraMultiMsgNames, ", ") + ", put up to 5 local anchors like [\"⟦12⟧\", \"⟦45⟧\"] pointing directly to messages with key numbers, counter-evidence, or corrections (empty array [] if none). "
	}
	instructions += "NEVER write local anchor markers like ⟦1⟧ or ⟦12⟧, chunk sequence references like \"\u672c\u6bb5\u7b2c83\u6761\" or \"#83\", or raw message IDs like \"\u6d88\u606fID: 302\" inside any text field or \"chunkSummary\" (use plain prose or participant names instead). " +
		"Always include a concrete 3-5 sentence \"chunkSummary\" retaining specific entities, numbers, disagreements, and conclusions in this chunk. "
	if singleRow {
		instructions += "Output strictly 1 item in \"items\" summarizing this unit. "
		if len(openRows) > 0 {
			instructions += "An existing profile is given under 'open_records'; merge the previous state with the new messages to output an updated complete profile. "
		}
	} else {
		instructions += "Merge follow-ups, replies, and conclusions belonging to the same continuous discussion thread into one comprehensive record instead of splitting every few messages into micro-records. "
		instructions += "Return a single JSON object {\"items\": [...], \"chunkSummary\": \"...\"} where each element in \"items\" uses the exact schema property names (return \"items\": [] if nothing matches). "
	}
	if selectOptionGuidance != "" {
		instructions += selectOptionGuidance
	}
	if tbl != nil && len(nonSetIdentityFields) > 0 {
		instructions += "For participant/identity fields, output exact display names or IDs from the 'people:' roster (matching string or string[] in the schema); leave empty if none apply. "
	}
	instructions += "Return valid JSON only."

	userContent := prompt + "\n\n" + transcript
	legacyTarget := legacyAnchorAliasTarget(tbl)
	items, summary, totalUsage, err, isSchemaErr := s.callLLMWithCleanRetry(ctx, resolved, instructions, userContent, outputSchema, validationSchema, legacyTarget, maxAttempts, mapCallControls{
		strictDowngraded: strictDowngraded,
		workBudget:       workBudget,
		probeState:       probeState,
	})
	if err != nil {
		if isSchemaErr && allowSplit && len(chSlice.Messages) >= minSplitChunkMessages && ctx.Err() == nil {
			splitUnits := 2
			if splitNeedsExtraReduce {
				splitUnits = 3
			}
			if workBudget != nil && !workBudget.TryReserve(splitUnits) {
				budgetErr := errors.ErrInvalidArgument.Wrap(
					err,
					fmt.Sprintf("half-split skipped: analyze.map work budget (%d units) exhausted (used %d, need %d)", workBudget.limit, workBudget.Used(), splitUnits),
				)
				return chunkExecResult{
					usage: totalUsage,
					err:   budgetErr,
					stepOutput: chunkStepOutput{
						ChunkIndex: chunkIndex,
						Usage:      totalUsage,
						Error:      formatChunkError(budgetErr),
					},
				}
			}
			mid := len(chSlice.Messages) / 2
			leftCh := makeSubChunkFromMessages(chSlice.Messages[:mid], chSlice.Degraded)
			rightCh := makeSubChunkFromMessages(chSlice.Messages[mid:], chSlice.Degraded)
			leftRes := s.executeChunkWithSplit(ctx, resolved, prompt, outputSchema, validationSchema, leftCh, overlapMsgs, replyAnchors, openRows, unitHeader, channelID, sessionID, channelLabel, sessionName, contacts, loc, tbl, nonSetIdentityFields, resolvedSet, anchorDateFields, threadSetFields, threadIndex, participantCountFields, selectOptionGuidance, singleRow, chunkIndex, 1, false, workBudget, strictDowngraded, probeState, false, suppressExternalQuote)
			var rightOverlap []model.Message
			if len(leftCh.Messages) > 0 && len(overlapMsgs) > 0 {
				take := min(len(overlapMsgs), len(leftCh.Messages))
				rightOverlap = leftCh.Messages[len(leftCh.Messages)-take:]
			}
			rightRes := s.executeChunkWithSplit(ctx, resolved, prompt, outputSchema, validationSchema, rightCh, rightOverlap, replyAnchors, openRows, unitHeader, channelID, sessionID, channelLabel, sessionName, contacts, loc, tbl, nonSetIdentityFields, resolvedSet, anchorDateFields, threadSetFields, threadIndex, participantCountFields, selectOptionGuidance, singleRow, chunkIndex, 1, false, workBudget, strictDowngraded, probeState, false, suppressExternalQuote)
			if singleRow {
				if leftRes.err == nil && len(leftRes.items) == 0 {
					leftRes.err = errors.ErrInvalidArgument.New("split sub-chunk produced 0 rows (expected strictly 1 row)")
				}
				if rightRes.err == nil && len(rightRes.items) == 0 {
					rightRes.err = errors.ErrInvalidArgument.New("split sub-chunk produced 0 rows (expected strictly 1 row)")
				}
			}
			combinedUsage := addLLMUsage(addLLMUsage(totalUsage, leftRes.usage), rightRes.usage)
			return mergeSplitChunkResults(err, combinedUsage, leftCh, leftRes, rightCh, rightRes, chunkIndex, splitNeedsExtraReduce, workBudget)
		}

		return chunkExecResult{
			usage: totalUsage,
			err:   err,
			stepOutput: chunkStepOutput{
				ChunkIndex: chunkIndex,
				Usage:      totalUsage,
				Error:      formatChunkError(err),
			},
		}
	}

	normalized := make([]map[string]jsontext.Value, 0, len(items))
	fallbackMask := make([]bool, 0, len(items))
	rawItems := make([]jsontext.Value, 0, len(items))
	anchorLoc := loc
	if anchorLoc == nil {
		anchorLoc = time.Local
	}
	summary = sanitizeLocalAnchorsInText(summary)
	for _, item := range items {
		resolvedItem, anchorSenderURI, anchorMsg, firstExtraMsg := resolveItemMessageFields(item, meta, tbl, contacts)
		hadExplicitIdentity := false
		if tbl != nil && len(nonSetIdentityFields) > 0 {
			hadExplicitIdentity = resolveItemIdentities(resolvedItem, nonSetIdentityFields, idResolver, anchorSenderURI)
		}
		sanitizeItemLocalAnchors(resolvedItem, tbl)
		stripSetFieldsFromItem(resolvedItem, tbl)
		applySetToItem(resolvedItem, tbl, resolvedSet)
		if len(anchorDateFields) > 0 {
			anchorTime := anchorMsg.Time
			if anchorTime.IsZero() {
				anchorTime = firstExtraMsg.Time
			}
			if anchorTime.IsZero() {
				for _, m := range chSlice.Messages {
					if !m.Time.IsZero() {
						anchorTime = m.Time
						break
					}
				}
			}
			if anchorTime.IsZero() {
				anchorTime = chSlice.RangeStart
			}
			if !anchorTime.IsZero() {
				anchorDate := anchorTime.In(anchorLoc).Format(time.DateOnly)
				anchorSet := make(map[string]any, len(anchorDateFields))
				for _, fieldName := range anchorDateFields {
					anchorSet[fieldName] = anchorDate
				}
				applySetToItem(resolvedItem, tbl, anchorSet)
			}
		}
		if len(threadSetFields) > 0 && anchorMsg.ID != "" && threadIndex != nil {
			if sig, ok := threadIndex[anchorMsg.ID]; ok {
				threadCtx := setPlaceholderContext{
					threadRoot:         sig.rootURI,
					threadMessageCount: sig.messageCount,
					threadSenderCount:  sig.senderCount,
					hasThread:          true,
				}
				applySetToItem(resolvedItem, tbl, resolveSetMap(threadSetFields, threadCtx))
			}
		}
		isFallbackPC := false
		if len(participantCountFields) > 0 {
			count := 0
			if hadExplicitIdentity {
				count = countValidIdentityURIs(resolvedItem, nonSetIdentityFields)
			}
			if count == 0 {
				isFallbackPC = true
				if anchorSenderURI != "" {
					count = 1
				}
			}
			pcSet := make(map[string]any, len(participantCountFields))
			for _, fieldName := range participantCountFields {
				pcSet[fieldName] = count
			}
			applySetToItem(resolvedItem, tbl, pcSet)
		}
		raw, mErr := json.Marshal(resolvedItem)
		if mErr != nil {
			continue
		}
		normalized = append(normalized, resolvedItem)
		fallbackMask = append(fallbackMask, isFallbackPC)
		rawItems = append(rawItems, raw)
	}
	return chunkExecResult{
		items:                   normalized,
		fallbackParticipantMask: fallbackMask,
		rawItems:                rawItems,
		summary:                 summary,
		usage:                   totalUsage,
		succeededMsgIDs:         extractMsgIDs(chSlice.Messages),
		stepOutput: chunkStepOutput{
			ChunkIndex: chunkIndex,
			ItemCount:  len(rawItems),
			Summary:    summary,
			Items:      rawItems,
			Usage:      totalUsage,
		},
	}
}

func makeSubChunkFromMessages(slice []model.Message, degraded bool) Chunk {
	return Chunk{
		Messages:    slice,
		RangeStart:  slice[0].Time.UTC(),
		RangeEnd:    slice[len(slice)-1].Time.UTC(),
		StartMsgID:  slice[0].ID,
		EndMsgID:    slice[len(slice)-1].ID,
		ContentHash: HashMessages(slice),
		Degraded:    degraded,
	}
}

func mergeSplitChunkResults(
	origErr error,
	combinedUsage *llm.Usage,
	leftCh Chunk,
	leftRes chunkExecResult,
	rightCh Chunk,
	rightRes chunkExecResult,
	chunkIndex int,
	splitNeedsExtraReduce bool,
	workBudget *workUnitBudget,
) chunkExecResult {
	var combinedItems []map[string]jsontext.Value
	var combinedFallbackPC []bool
	var itemSummaries []string
	var combinedRaw []jsontext.Value
	var summaries []string
	var subFailures []MapFailedChunk
	var subFailureMsgs [][]model.RunGapMessage
	var combinedSucceededIDs []string

	appendChild := func(childCh Chunk, childRes chunkExecResult) {
		if childRes.err == nil {
			combinedItems = append(combinedItems, childRes.items...)
			for i := range childRes.items {
				combinedFallbackPC = append(combinedFallbackPC, i < len(childRes.fallbackParticipantMask) && childRes.fallbackParticipantMask[i])
				if i < len(childRes.itemSummaries) && childRes.itemSummaries[i] != "" {
					itemSummaries = append(itemSummaries, childRes.itemSummaries[i])
				} else {
					itemSummaries = append(itemSummaries, childRes.summary)
				}
			}
			combinedRaw = append(combinedRaw, childRes.rawItems...)
			if childRes.summary != "" {
				summaries = append(summaries, childRes.summary)
			}
			combinedSucceededIDs = append(combinedSucceededIDs, childRes.succeededMsgIDs...)
			if len(childRes.subFailures) > 0 {
				subFailures = append(subFailures, childRes.subFailures...)
				subFailureMsgs = append(subFailureMsgs, childRes.subFailureMsgs...)
			}
			return
		}
		if len(childRes.subFailures) > 0 {
			subFailures = append(subFailures, childRes.subFailures...)
			subFailureMsgs = append(subFailureMsgs, childRes.subFailureMsgs...)
			return
		}
		subFailures = append(subFailures, MapFailedChunk{
			Index:        chunkIndex,
			Start:        childCh.RangeStart.UTC().Format(time.RFC3339Nano),
			End:          childCh.RangeEnd.UTC().Format(time.RFC3339Nano),
			StartMsgID:   childCh.StartMsgID,
			EndMsgID:     childCh.EndMsgID,
			MessageCount: len(childCh.Messages),
			Error:        formatChunkError(childRes.err),
		})
		subFailureMsgs = append(subFailureMsgs, extractGapMessages(childCh.Messages))
	}

	appendChild(leftCh, leftRes)
	appendChild(rightCh, rightRes)

	reduceReserved := false
	if splitNeedsExtraReduce {
		if len(subFailures) == 0 && len(combinedItems) > 1 {
			reduceReserved = true
		} else {
			workBudget.Release(1)
		}
	}
	var splitErr error
	if leftRes.err != nil && rightRes.err != nil {
		splitErr = origErr
	}
	mergedSummary := strings.Join(summaries, " ")
	stepErr := formatSubFailureError(subFailures)
	return chunkExecResult{
		items:                   combinedItems,
		fallbackParticipantMask: combinedFallbackPC,
		itemSummaries:           itemSummaries,
		rawItems:                combinedRaw,
		summary:                 mergedSummary,
		usage:                   combinedUsage,
		subFailures:             subFailures,
		subFailureMsgs:          subFailureMsgs,
		succeededMsgIDs:         combinedSucceededIDs,
		reduceReserved:          reduceReserved,
		err:                     splitErr,
		stepOutput: chunkStepOutput{
			ChunkIndex: chunkIndex,
			ItemCount:  len(combinedRaw),
			Summary:    mergedSummary,
			Items:      combinedRaw,
			Usage:      combinedUsage,
			Error:      stepErr,
		},
	}
}

func markZeroProjectionFailure(chSlice Chunk, res *chunkExecResult, chunkIndex int) {
	dropped := len(res.items)
	zeroErr := errors.ErrInvalidArgument.Newf("0 of %d items matched target table columns", dropped)
	res.droppedItems += dropped
	res.items = nil
	res.rawItems = nil
	res.succeededMsgIDs = nil
	res.err = zeroErr
	if len(res.subFailures) == 0 {
		res.stepOutput.Error = formatChunkError(zeroErr)
		return
	}

	covered := make(map[string]struct{}, len(chSlice.Messages))
	for _, msgs := range res.subFailureMsgs {
		for _, m := range msgs {
			if m.ID != "" {
				covered[m.ID] = struct{}{}
			}
		}
	}
	msgPos := make(map[string]int, len(chSlice.Messages))
	for idx, m := range chSlice.Messages {
		if m.ID != "" {
			msgPos[m.ID] = idx
		}
	}

	type indexedSubFailure struct {
		pos  int
		fc   MapFailedChunk
		msgs []model.RunGapMessage
	}
	all := make([]indexedSubFailure, 0, len(res.subFailures)+2)
	for i, sf := range res.subFailures {
		var gapMsgs []model.RunGapMessage
		if i < len(res.subFailureMsgs) {
			gapMsgs = res.subFailureMsgs[i]
		}
		pos := len(chSlice.Messages)
		if p, ok := msgPos[sf.StartMsgID]; ok {
			pos = p
		} else if len(gapMsgs) > 0 {
			if p, ok := msgPos[gapMsgs[0].ID]; ok {
				pos = p
			}
		}
		all = append(all, indexedSubFailure{pos: pos, fc: sf, msgs: gapMsgs})
	}

	zeroErrStr := formatChunkError(zeroErr)
	flushRun := func(run []model.Message, startPos int) {
		if len(run) == 0 {
			return
		}
		all = append(all, indexedSubFailure{
			pos: startPos,
			fc: MapFailedChunk{
				Index:        chunkIndex,
				Start:        run[0].Time.UTC().Format(time.RFC3339Nano),
				End:          run[len(run)-1].Time.UTC().Format(time.RFC3339Nano),
				StartMsgID:   run[0].ID,
				EndMsgID:     run[len(run)-1].ID,
				MessageCount: len(run),
				Error:        zeroErrStr,
			},
			msgs: extractGapMessages(run),
		})
	}

	var cur []model.Message
	curStartPos := -1
	for idx, m := range chSlice.Messages {
		if _, alreadyFailed := covered[m.ID]; alreadyFailed {
			flushRun(cur, curStartPos)
			cur = cur[:0]
			curStartPos = -1
			continue
		}
		if len(cur) == 0 {
			curStartPos = idx
		}
		cur = append(cur, m)
	}
	flushRun(cur, curStartPos)

	slices.SortFunc(all, func(a, b indexedSubFailure) int {
		return cmp.Compare(a.pos, b.pos)
	})
	res.subFailures = make([]MapFailedChunk, len(all))
	res.subFailureMsgs = make([][]model.RunGapMessage, len(all))
	for i, item := range all {
		res.subFailures[i] = item.fc
		res.subFailureMsgs[i] = item.msgs
	}
	res.stepOutput.Error = formatSubFailureError(res.subFailures)
}

type poisonSplitState struct {
	hasSuccess     bool
	probeRemaining int
}

func (p *poisonSplitState) tryConsumeProbeCall() bool {
	if p == nil || p.hasSuccess {
		return true
	}
	if p.probeRemaining <= 0 {
		return false
	}
	p.probeRemaining--
	return true
}

// bisectPoisonChunk recursively bisects a poison-failed free-extraction chunk until failing leaves are <= minPoisonSplitMessages (16).
// When Phase 1 had zero successes (state.hasSuccess == false), probing is capped at maxZeroSuccessPoisonSplitDepth (2)
// and maxZeroSuccessPoisonSplitRequests (6) actual LLM requests across the call; any succeeding sub-chunk promotes to full bisection.
// Overlap, cross-chunk ReplyAnchors, and external payload.quote are omitted during bisection so a poison message in one half
// cannot contaminate the clean half via reply or quote snippets.
func (s *Service) bisectPoisonChunk(
	ctx context.Context,
	resolved llm.ResolvedModel,
	prompt string,
	outputSchema jsontext.Value,
	validationSchema *jsonschema.Schema,
	chSlice Chunk,
	origRes chunkExecResult,
	openRows []OpenRowHint,
	unitHeader string,
	channelID base.ChannelID,
	sessionID string,
	channelLabel string,
	sessionName string,
	contacts map[string]contactProfile,
	loc *time.Location,
	tbl *resolvedTableInfo,
	nonSetIdentityFields []model.TableFieldInfo,
	resolvedSet map[string]any,
	anchorDateFields []string,
	threadSetFields map[string]any,
	threadIndex map[string]threadSignal,
	participantCountFields []string,
	selectOptionGuidance string,
	chunkIndex int,
	workBudget *workUnitBudget,
	strictDowngraded *atomic.Bool,
	state *poisonSplitState,
	depth int,
) chunkExecResult {
	if ctx.Err() != nil || !isPoisonSplittableErr(origRes.err) || len(chSlice.Messages) <= minPoisonSplitMessages {
		return origRes
	}
	nextDepth := depth + 1
	if !state.hasSuccess {
		if nextDepth > maxZeroSuccessPoisonSplitDepth || state.probeRemaining < 2 {
			return origRes
		}
	}
	if workBudget != nil && !workBudget.TryReserve(2) {
		return origRes
	}

	mid := len(chSlice.Messages) / 2
	leftCh := makeSubChunkFromMessages(chSlice.Messages[:mid], chSlice.Degraded)
	rightCh := makeSubChunkFromMessages(chSlice.Messages[mid:], chSlice.Degraded)

	leftRes := s.executeChunkWithSplit(
		ctx, resolved, prompt, outputSchema, validationSchema,
		leftCh, nil, nil, openRows, unitHeader,
		channelID, sessionID, channelLabel, sessionName,
		contacts, loc, tbl, nonSetIdentityFields, resolvedSet,
		anchorDateFields, threadSetFields, threadIndex, participantCountFields, selectOptionGuidance,
		false, chunkIndex, 1, false, workBudget, strictDowngraded, state, false, true,
	)
	if leftRes.err == nil {
		state.hasSuccess = true
	}

	var rightRes chunkExecResult
	if ctx.Err() != nil {
		rightRes = chunkExecResult{err: ctx.Err()}
	} else {
		rightRes = s.executeChunkWithSplit(
			ctx, resolved, prompt, outputSchema, validationSchema,
			rightCh, nil, nil, openRows, unitHeader,
			channelID, sessionID, channelLabel, sessionName,
			contacts, loc, tbl, nonSetIdentityFields, resolvedSet,
			anchorDateFields, threadSetFields, threadIndex, participantCountFields, selectOptionGuidance,
			false, chunkIndex, 1, false, workBudget, strictDowngraded, state, false, true,
		)
		if rightRes.err == nil {
			state.hasSuccess = true
		}
	}

	if leftRes.err != nil && ctx.Err() == nil && !errors.Is(leftRes.err, errProbeBudgetExhausted) {
		leftRes = s.bisectPoisonChunk(
			ctx, resolved, prompt, outputSchema, validationSchema,
			leftCh, leftRes, openRows, unitHeader,
			channelID, sessionID, channelLabel, sessionName,
			contacts, loc, tbl, nonSetIdentityFields, resolvedSet,
			anchorDateFields, threadSetFields, threadIndex, participantCountFields, selectOptionGuidance,
			chunkIndex, workBudget, strictDowngraded, state, nextDepth,
		)
	}
	if rightRes.err != nil && ctx.Err() == nil && !errors.Is(rightRes.err, errProbeBudgetExhausted) {
		rightRes = s.bisectPoisonChunk(
			ctx, resolved, prompt, outputSchema, validationSchema,
			rightCh, rightRes, openRows, unitHeader,
			channelID, sessionID, channelLabel, sessionName,
			contacts, loc, tbl, nonSetIdentityFields, resolvedSet,
			anchorDateFields, threadSetFields, threadIndex, participantCountFields, selectOptionGuidance,
			chunkIndex, workBudget, strictDowngraded, state, nextDepth,
		)
	}

	combinedUsage := addLLMUsage(addLLMUsage(origRes.usage, leftRes.usage), rightRes.usage)
	if leftRes.err != nil && rightRes.err != nil && len(leftRes.succeededMsgIDs) == 0 && len(rightRes.succeededMsgIDs) == 0 && !state.hasSuccess {
		collapsed := origRes
		collapsed.usage = combinedUsage
		collapsed.stepOutput.Usage = combinedUsage
		return collapsed
	}
	return mergeSplitChunkResults(
		origRes.err, combinedUsage,
		leftCh, leftRes,
		rightCh, rightRes,
		chunkIndex, false, workBudget,
	)
}

func parseChunkResponse(text string) ([]map[string]jsontext.Value, string, error) {
	cleaned := stripCodeFence(strings.TrimSpace(text))
	if cleaned == "" {
		return nil, "", llm.ErrOutputSchema.New("Empty LLM response")
	}
	raw := jsontext.Value(cleaned)
	if !raw.IsValid() {
		return nil, "", llm.ErrOutputSchema.New("Response is not valid JSON")
	}
	switch raw.Kind() {
	case '[':
		return nil, "", llm.ErrOutputSchema.New("Expected JSON object with items and non-empty chunkSummary")
	case '{':
		var obj map[string]jsontext.Value
		if err := json.Unmarshal(raw, &obj); err != nil {
			return nil, "", llm.ErrOutputSchema.Wrap(err, "Expected JSON object")
		}
		var summary string
		if sumRaw, ok := obj["chunkSummary"]; ok && sumRaw.Kind() == '"' {
			_ = json.Unmarshal(sumRaw, &summary)
		}
		if strings.TrimSpace(summary) == "" {
			if sumRaw, ok := obj["summary"]; ok && sumRaw.Kind() == '"' {
				_ = json.Unmarshal(sumRaw, &summary)
			}
		}
		summary = strings.TrimSpace(summary)
		if summary == "" {
			return nil, "", llm.ErrOutputSchema.New("Missing required non-empty chunkSummary")
		}
		itemsRaw, hasItems := obj["items"]
		if !hasItems {
			return nil, "", llm.ErrOutputSchema.New("Missing required items array")
		}
		if itemsRaw.Kind() != '[' {
			return nil, "", llm.ErrOutputSchema.New("Field items must be an array of JSON objects")
		}
		var arr []map[string]jsontext.Value
		if err := json.Unmarshal(itemsRaw, &arr); err != nil {
			return nil, "", llm.ErrOutputSchema.Wrap(err, "Field items must be an array of JSON objects")
		}
		return arr, summary, nil
	default:
		return nil, "", llm.ErrOutputSchema.New("Expected JSON object with items and non-empty chunkSummary")
	}
}

func stripCodeFence(s string) string {
	if !strings.HasPrefix(s, "```") {
		return s
	}
	rest := strings.TrimPrefix(s, "```")
	if nl := strings.IndexByte(rest, '\n'); nl >= 0 {
		rest = rest[nl+1:]
	}
	if idx := strings.LastIndex(rest, "```"); idx >= 0 {
		rest = rest[:idx]
	}
	return strings.TrimSpace(rest)
}

var reLeakedLocalAnchor = regexp.MustCompile(`[\(（\[]\s*⟦\d+⟧(?:\s*[,，、\-–—~]\s*⟦\d+⟧)*\s*[\)）\]]|⟦\d+⟧(?:\s*[-–—~]\s*⟦\d+⟧)*`)

func isHorizSpaceByte(b byte) bool {
	return b == ' ' || b == '\t'
}

func isFollowingPunctRune(r rune) bool {
	switch r {
	case ',', '.', ';', ':', '!', '?', ')', ']', '，', '。', '；', '：', '！', '？', '、', '）', '】':
		return true
	}
	return false
}

// sanitizeLocalAnchorsInText surgically removes leaked ⟦n⟧ local anchors (and enclosing brackets/single adjacent separator)
// without touching unrelated lines, indentation, or internal spacing.
// It NEVER strips #n patterns so genuine references like "PR #39" or "issue #12" remain intact.
func sanitizeLocalAnchorsInText(s string) string {
	if !strings.Contains(s, "⟦") {
		return s
	}
	matches := reLeakedLocalAnchor.FindAllStringIndex(s, -1)
	if len(matches) == 0 {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	cursor := 0
	atLineStart := true
	for _, m := range matches {
		start, end := m[0], m[1]
		if start < cursor {
			continue
		}
		seg := s[cursor:start]
		if len(seg) > 0 {
			last := seg[len(seg)-1]
			atLineStart = last == '\n' || last == '\r'
		}
		hasLeftSpace := len(seg) > 0 && isHorizSpaceByte(seg[len(seg)-1])
		hasRightSpace := end < len(s) && isHorizSpaceByte(s[end])
		rightIsLineEndOrPunct := end == len(s) || s[end] == '\n' || s[end] == '\r'
		if !rightIsLineEndOrPunct && end < len(s) {
			r, _ := utf8.DecodeRuneInString(s[end:])
			rightIsLineEndOrPunct = isFollowingPunctRune(r)
		}

		switch {
		case hasLeftSpace && hasRightSpace:
			b.WriteString(seg)
			cursor = end + 1
		case hasLeftSpace && rightIsLineEndOrPunct:
			b.WriteString(seg[:len(seg)-1])
			cursor = end
		case atLineStart && hasRightSpace:
			b.WriteString(seg)
			cursor = end + 1
		default:
			b.WriteString(seg)
			cursor = end
		}
	}
	b.WriteString(s[cursor:])
	return b.String()
}

func sanitizeItemLocalAnchors(item map[string]jsontext.Value, tbl *resolvedTableInfo) {
	for k, v := range item {
		if v.Kind() != '"' {
			continue
		}
		if tbl != nil {
			f, ok := resolveTableField(tbl, k)
			if !ok || f.Kind != "text" || (tbl.messageField != nil && f.ID == tbl.messageField.ID) {
				continue
			}
		} else if k == "message" {
			continue
		}
		var s string
		if json.Unmarshal(v, &s) != nil {
			continue
		}
		if cleaned := sanitizeLocalAnchorsInText(s); cleaned != s {
			if encoded, err := json.Marshal(cleaned); err == nil {
				item[k] = encoded
			}
		}
	}
}

func isASCIIPositiveDigits(s string) bool {
	if s == "" || s[0] == '0' {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func findItemFieldValue(item map[string]jsontext.Value, f model.TableFieldInfo) (string, jsontext.Value, bool) {
	if v, ok := item[f.Name]; ok {
		return f.Name, v, true
	}
	for k, v := range item {
		if strings.EqualFold(k, f.Name) || k == string(f.ID) {
			return k, v, true
		}
	}
	return "", nil, false
}

func deleteFieldAliasKeys(item map[string]jsontext.Value, f model.TableFieldInfo) {
	for k := range item {
		if k != f.Name && (strings.EqualFold(k, f.Name) || k == string(f.ID)) {
			delete(item, k)
		}
	}
}

func resolveItemMessageFields(
	item map[string]jsontext.Value,
	meta TranscriptMeta,
	tbl *resolvedTableInfo,
	contacts map[string]contactProfile,
) (map[string]jsontext.Value, string, model.Message, model.Message) {
	out := maps.Clone(item)
	if out == nil {
		out = map[string]jsontext.Value{}
	}
	var msgField *model.TableFieldInfo
	if tbl != nil {
		msgField = tbl.messageField
	}
	allowFallbackMsg := canFallbackMessageKey(tbl)
	allowLegacyAlias := canUseLegacyMessageAnchorAlias(tbl)

	extractFirstString := func(v jsontext.Value) string {
		if v.Kind() == '"' {
			var s string
			if json.Unmarshal(v, &s) == nil {
				return strings.TrimSpace(s)
			}
		}
		if v.Kind() == '[' {
			for _, s := range DecodeStringOrSlice(v) {
				if trimmed := strings.TrimSpace(s); trimmed != "" {
					return trimmed
				}
			}
		}
		return ""
	}
	resolveMultiAnchors := func(raw jsontext.Value, limit int) ([]string, model.Message) {
		var uris []string
		var firstMsg model.Message
		seen := map[string]bool{}
		for _, cand := range DecodeStringOrSlice(raw) {
			u, m := resolveSingleMessageAnchorWithMessage(cand, meta)
			if u == "" || seen[u] {
				continue
			}
			seen[u] = true
			if len(uris) == 0 || (firstMsg.Time.IsZero() && !m.Time.IsZero()) {
				firstMsg = m
			}
			uris = append(uris, u)
			if limit > 0 && len(uris) >= limit {
				break
			}
		}
		return uris, firstMsg
	}

	var rawPrimaryVal jsontext.Value
	hasPrimaryVal := false
	if msgField != nil {
		if _, v, ok := findItemFieldValue(out, *msgField); ok {
			rawPrimaryVal = v
			hasPrimaryVal = true
		}
	}
	if (!hasPrimaryVal || len(DecodeStringOrSlice(rawPrimaryVal)) == 0) && allowFallbackMsg {
		if v, ok := out["message"]; ok && len(DecodeStringOrSlice(v)) > 0 {
			rawPrimaryVal = v
			hasPrimaryVal = true
		}
	}
	if allowLegacyAlias {
		if !hasPrimaryVal || len(DecodeStringOrSlice(rawPrimaryVal)) == 0 {
			if v, ok := out["messageAnchor"]; ok && len(DecodeStringOrSlice(v)) > 0 {
				rawPrimaryVal = v
				hasPrimaryVal = true
			}
		}
		delete(out, "messageAnchor")
	}

	var anchorMsg model.Message
	if msgField != nil {
		deleteFieldAliasKeys(out, *msgField)
		if msgField.Config.Multiple {
			uris, firstMsg := resolveMultiAnchors(rawPrimaryVal, maxRowEvidenceAnchors)
			anchorMsg = firstMsg
			if len(uris) > 0 {
				out[msgField.Name], _ = json.Marshal(uris)
			} else {
				delete(out, msgField.Name)
			}
		} else {
			resolvedURI, m := resolveSingleMessageAnchorWithMessage(extractFirstString(rawPrimaryVal), meta)
			anchorMsg = m
			out[msgField.Name], _ = json.Marshal(resolvedURI)
		}
		if msgField.Name != "message" && allowFallbackMsg {
			delete(out, "message")
		}
	} else if allowFallbackMsg {
		resolvedURI, m := resolveSingleMessageAnchorWithMessage(extractFirstString(rawPrimaryVal), meta)
		anchorMsg = m
		out["message"], _ = json.Marshal(resolvedURI)
	}

	var firstExtraMsg model.Message
	if tbl != nil {
		for _, ef := range tbl.extraMessageFields {
			_, rawVal, present := findItemFieldValue(out, ef)
			if !present {
				continue
			}
			deleteFieldAliasKeys(out, ef)
			if ef.Config.Multiple {
				uris, firstMsg := resolveMultiAnchors(rawVal, maxRowEvidenceAnchors)
				if firstExtraMsg.Time.IsZero() && !firstMsg.Time.IsZero() {
					firstExtraMsg = firstMsg
				}
				if len(uris) == 0 {
					out[ef.Name] = jsontext.Value("[]")
				} else {
					out[ef.Name], _ = json.Marshal(uris)
				}
			} else {
				resolvedURI, m := resolveSingleMessageAnchorWithMessage(extractFirstString(rawVal), meta)
				if firstExtraMsg.Time.IsZero() && !m.Time.IsZero() {
					firstExtraMsg = m
				}
				if resolvedURI != "" {
					out[ef.Name], _ = json.Marshal(resolvedURI)
				} else {
					out[ef.Name] = jsontext.Value("null")
				}
			}
		}
	}

	var senderURI string
	if sid := strings.TrimSpace(anchorMsg.SenderID); sid != "" {
		kind := resolveSenderIdentityKind(sid, contacts)
		senderURI = uri.FormatIdentityURI(string(meta.ChannelID), kind, sid)
	}
	return out, senderURI, anchorMsg, firstExtraMsg
}

func verifyReducedItemMessageFields(
	item map[string]jsontext.Value,
	tbl *resolvedTableInfo,
	setFieldIDs map[base.WorkspaceFieldID]bool,
	allowedURIs map[string]bool,
	fallbackPrimaryURI string,
) {
	if tbl == nil || item == nil {
		return
	}
	allowLegacyAlias := canUseLegacyMessageAnchorAlias(tbl)
	var legacyAliasVal jsontext.Value
	if allowLegacyAlias {
		legacyAliasVal = item["messageAnchor"]
		delete(item, "messageAnchor")
	}
	allowFallbackMsg := canFallbackMessageKey(tbl)
	filterAllowed := func(raw jsontext.Value, limit int) []string {
		var kept []string
		seen := map[string]bool{}
		for _, cand := range DecodeStringOrSlice(raw) {
			ref, err := uri.ParseMessageURI(strings.TrimSpace(cand))
			if err != nil {
				continue
			}
			canonical := uri.FormatMessageURI(ref.ChannelID, ref.SessionID, ref.MessageID)
			if !allowedURIs[canonical] || seen[canonical] {
				continue
			}
			seen[canonical] = true
			kept = append(kept, canonical)
			if limit > 0 && len(kept) >= limit {
				break
			}
		}
		return kept
	}

	if tbl.messageField != nil && tbl.messageField.Kind == "message" && !setFieldIDs[tbl.messageField.ID] {
		mf := *tbl.messageField
		_, rawVal, _ := findItemFieldValue(item, mf)
		deleteFieldAliasKeys(item, mf)
		if len(DecodeStringOrSlice(rawVal)) == 0 && allowFallbackMsg && mf.Name != "message" {
			if fallbackVal, ok := item["message"]; ok && len(DecodeStringOrSlice(fallbackVal)) > 0 {
				rawVal = fallbackVal
			}
			delete(item, "message")
		}
		if len(DecodeStringOrSlice(rawVal)) == 0 && allowLegacyAlias && len(DecodeStringOrSlice(legacyAliasVal)) > 0 {
			rawVal = legacyAliasVal
		}
		limit := 1
		if mf.Config.Multiple {
			limit = maxRowEvidenceAnchors
		}
		kept := filterAllowed(rawVal, limit)
		if len(kept) == 0 && fallbackPrimaryURI != "" {
			kept = []string{fallbackPrimaryURI}
		}
		if mf.Config.Multiple {
			if len(kept) > 0 {
				item[mf.Name], _ = json.Marshal(kept)
			} else {
				delete(item, mf.Name)
			}
		} else {
			if len(kept) > 0 {
				item[mf.Name], _ = json.Marshal(kept[0])
			} else {
				item[mf.Name], _ = json.Marshal("")
			}
		}
	}

	for _, ef := range tbl.extraMessageFields {
		if setFieldIDs[ef.ID] {
			continue
		}
		_, rawVal, present := findItemFieldValue(item, ef)
		if !present {
			continue
		}
		deleteFieldAliasKeys(item, ef)
		if ef.Config.Multiple {
			kept := filterAllowed(rawVal, maxRowEvidenceAnchors)
			if len(kept) == 0 {
				item[ef.Name] = jsontext.Value("[]")
			} else {
				item[ef.Name], _ = json.Marshal(kept)
			}
		} else {
			kept := filterAllowed(rawVal, 1)
			if len(kept) == 0 {
				item[ef.Name] = jsontext.Value("null")
			} else {
				item[ef.Name], _ = json.Marshal(kept[0])
			}
		}
	}
}

func resolveSingleMessageAnchorWithMessage(raw string, meta TranscriptMeta) (string, model.Message) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", model.Message{}
	}
	if strings.ContainsAny(s, ",;~ \t\r\n") || strings.Contains(s, "..") {
		return "", model.Message{}
	}
	if strings.HasPrefix(s, "⟦") || strings.HasSuffix(s, "⟧") {
		if !strings.HasPrefix(s, "⟦") || !strings.HasSuffix(s, "⟧") || strings.Count(s, "⟦") != 1 || strings.Count(s, "⟧") != 1 {
			return "", model.Message{}
		}
		inner := strings.TrimSuffix(strings.TrimPrefix(s, "⟦"), "⟧")
		if !isASCIIPositiveDigits(inner) {
			return "", model.Message{}
		}
		if m, ok := meta.LocalAnchors[s]; ok && m.ID != "" {
			return uri.FormatMessageURI(string(meta.ChannelID), meta.SessionID, m.ID), m
		}
		if m, ok := meta.LocalAnchors["#"+inner]; ok && m.ID != "" {
			return uri.FormatMessageURI(string(meta.ChannelID), meta.SessionID, m.ID), m
		}
		return "", model.Message{}
	}
	if strings.HasPrefix(s, "#") {
		if strings.Count(s, "#") != 1 || strings.Contains(s, "-") {
			return "", model.Message{}
		}
		inner := s[1:]
		if isASCIIPositiveDigits(inner) {
			if m, ok := meta.LocalAnchors["⟦"+inner+"⟧"]; ok && m.ID != "" {
				return uri.FormatMessageURI(string(meta.ChannelID), meta.SessionID, m.ID), m
			}
		}
		if m, ok := meta.LocalAnchors[s]; ok && m.ID != "" {
			return uri.FormatMessageURI(string(meta.ChannelID), meta.SessionID, m.ID), m
		}
		return "", model.Message{}
	}
	if m, ok := meta.ChunkMsgs[s]; ok && m.ID != "" {
		return uri.FormatMessageURI(string(meta.ChannelID), meta.SessionID, m.ID), m
	}
	if ref, err := uri.ParseMessageURI(s); err == nil {
		if ref.ChannelID == string(meta.ChannelID) && ref.SessionID == meta.SessionID {
			if m, ok := meta.ChunkMsgs[ref.MessageID]; ok && m.ID != "" {
				return uri.FormatMessageURI(ref.ChannelID, ref.SessionID, m.ID), m
			}
		}
	}
	return "", model.Message{}
}

type chunkIdentityResolver struct {
	channelID base.ChannelID
	selfID    string
	byExactID map[string]string   // exact case-sensitive senderID -> canonical identityURI
	byLowerID map[string][]string // lower senderID -> deduplicated canonical identityURIs
	byName    map[string][]string // lower alias/name -> deduplicated canonical identityURIs
}

func buildIdentityResolver(channelID base.ChannelID, meta TranscriptMeta, chunkMsgs []model.Message, contacts map[string]contactProfile) *chunkIdentityResolver {
	r := &chunkIdentityResolver{
		channelID: channelID,
		selfID:    strings.TrimSpace(meta.SelfID),
		byExactID: map[string]string{},
		byLowerID: map[string][]string{},
		byName:    map[string][]string{},
	}
	addID := func(senderID string) string {
		sid := strings.TrimSpace(senderID)
		if sid == "" {
			return ""
		}
		kind := resolveSenderIdentityKind(sid, contacts)
		canonical := uri.FormatIdentityURI(string(channelID), kind, sid)
		r.byExactID[sid] = canonical
		lower := strings.ToLower(sid)
		if !slices.Contains(r.byLowerID[lower], canonical) {
			r.byLowerID[lower] = append(r.byLowerID[lower], canonical)
		}
		return canonical
	}
	addAlias := func(name, canonical string) {
		key := strings.ToLower(strings.TrimSpace(name))
		if key == "" || canonical == "" {
			return
		}
		if !slices.Contains(r.byName[key], canonical) {
			r.byName[key] = append(r.byName[key], canonical)
		}
	}

	for id, display := range meta.Roster {
		canonical := addID(id)
		addAlias(display, canonical)
	}
	for name, ids := range meta.NameToIDs {
		for _, id := range ids {
			canonical := addID(id)
			addAlias(name, canonical)
		}
	}
	for _, m := range chunkMsgs {
		if sid := strings.TrimSpace(m.SenderID); sid != "" {
			canonical := addID(sid)
			addAlias(m.SenderName, canonical)
		}
		if !m.Mentions.IsSQLNull() {
			if ms, err := m.Mentions.Decode[[]base.Mention](); err == nil {
				for _, mn := range ms {
					if cid := strings.TrimSpace(mn.ContactID); cid != "" {
						canonical := addID(cid)
						addAlias(mn.Name, canonical)
					}
				}
			}
		}
	}
	if r.selfID != "" {
		selfURI := addID(r.selfID)
		addAlias("me", selfURI)
	}
	for id, canonical := range r.byExactID {
		if profile, ok := contacts[id]; ok {
			addAlias(profile.preferred, canonical)
			for _, alias := range profile.aliases {
				addAlias(alias, canonical)
			}
		}
	}
	return r
}

func (r *chunkIdentityResolver) lookupID(id, anchorSenderURI string) string {
	if u, ok := r.byExactID[id]; ok {
		return u
	}
	if cands := r.byLowerID[strings.ToLower(id)]; len(cands) > 0 {
		if len(cands) == 1 {
			return cands[0]
		}
		if anchorSenderURI != "" && slices.Contains(cands, anchorSenderURI) {
			return anchorSenderURI
		}
	}
	return ""
}

func (r *chunkIdentityResolver) resolveOne(raw, anchorSenderURI string) string {
	if r == nil {
		return ""
	}
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(strings.ToLower(s), "morning://") {
		if canonical, ref, err := uri.NormalizeIdentityURI(s); err == nil {
			if ref.ChannelID == string(r.channelID) && (ref.Kind == model.IdentityKindContact || ref.Kind == model.IdentityKindGroup) {
				return canonical
			}
		}
		return ""
	}
	s = strings.TrimPrefix(s, "@")
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if u := r.lookupID(s, anchorSenderURI); u != "" {
		return u
	}
	if left, right, hasEq := strings.Cut(s, "="); hasEq {
		rhs := strings.TrimSpace(strings.Split(strings.TrimSpace(right), " ")[0])
		if u := r.lookupID(rhs, anchorSenderURI); u != "" {
			return u
		}
		s = strings.TrimSpace(left)
	}
	if cands := r.byName[strings.ToLower(s)]; len(cands) > 0 {
		if len(cands) == 1 {
			return cands[0]
		}
		if anchorSenderURI != "" && slices.Contains(cands, anchorSenderURI) {
			return anchorSenderURI
		}
	}
	return ""
}

func activeBucketPCFields(cfg *mapPreparedConfig) []string {
	if cfg == nil || !cfg.writeParticipantCount {
		return nil
	}
	return cfg.participantCountFields
}

func countValidIdentityURIs(item map[string]jsontext.Value, fields []model.TableFieldInfo) int {
	if len(item) == 0 || len(fields) == 0 {
		return 0
	}
	seen := map[string]bool{}
	for _, f := range fields {
		_, rawVal, ok := findItemFieldValue(item, f)
		if !ok {
			continue
		}
		for _, entry := range DecodeStringOrSlice(rawVal) {
			canonical, _, err := uri.NormalizeIdentityURI(strings.TrimSpace(entry))
			if err != nil {
				continue
			}
			seen[canonical] = true
		}
	}
	return len(seen)
}

func extractParticipantCountValue(item map[string]jsontext.Value, fields []string) (int, bool) {
	for _, name := range fields {
		raw, ok := item[name]
		if !ok || len(raw) == 0 || raw.Kind() == 'n' {
			continue
		}
		var n float64
		if json.Unmarshal(raw, &n) == nil {
			return int(n), true
		}
	}
	return 0, false
}

func resolveItemIdentities(item map[string]jsontext.Value, fields []model.TableFieldInfo, resolver *chunkIdentityResolver, anchorSenderURI string) bool {
	hadExplicit := false
	for _, f := range fields {
		matchedKey := ""
		var rawVal jsontext.Value
		for k, v := range item {
			if k == f.Name || strings.EqualFold(k, f.Name) || k == string(f.ID) {
				matchedKey = k
				rawVal = v
				break
			}
		}

		var candidates []string
		for _, entry := range DecodeStringOrSlice(rawVal) {
			trimmed := strings.TrimSpace(entry)
			if trimmed == "" {
				continue
			}
			if f.Config.Multiple && resolver.resolveOne(trimmed, anchorSenderURI) == "" && strings.ContainsAny(trimmed, ",，、;；") {
				for part := range strings.FieldsFuncSeq(trimmed, func(r rune) bool {
					return r == ',' || r == '，' || r == '、' || r == ';' || r == '；'
				}) {
					if p := strings.TrimSpace(part); p != "" {
						candidates = append(candidates, p)
					}
				}
				continue
			}
			candidates = append(candidates, trimmed)
		}

		resolved := make([]string, 0, len(candidates))
		seen := map[string]bool{}
		for _, cand := range candidates {
			if u := resolver.resolveOne(cand, anchorSenderURI); u != "" && !seen[u] {
				seen[u] = true
				resolved = append(resolved, u)
			}
		}
		if len(resolved) > 0 {
			hadExplicit = true
		}
		if len(fields) == 1 && len(candidates) == 0 && anchorSenderURI != "" {
			resolved = append(resolved, anchorSenderURI)
		}

		if matchedKey != "" && matchedKey != f.Name {
			delete(item, matchedKey)
		}
		if len(resolved) == 0 {
			delete(item, f.Name)
			continue
		}
		if f.Config.Multiple {
			if encoded, err := json.Marshal(resolved); err == nil {
				item[f.Name] = encoded
			}
		} else {
			if encoded, err := json.Marshal(resolved[0]); err == nil {
				item[f.Name] = encoded
			}
		}
	}
	return hadExplicit
}

// fetchRangeMessages loads messages in the inclusive [start, end] window using backward Before:"END" paging.
// Upstream channels may truncate timestamps to millisecond precision and enforce strict query-range checks,
// so the outbound query aligns Start downward and End upward to millisecond boundaries while Go enforces exact [start, end] filtering.
func (s *Service) fetchRangeMessages(
	ctx context.Context,
	channelID base.ChannelID,
	sessionID string,
	start, end time.Time,
	startMsgID, afterMsgID, endMsgID string,
) ([]model.Message, []model.Message, model.RangeCoverage, error) {
	budget := transcript.NewRangeFetchBudget(ctx, s.rangeFetchPolicy)
	return s.fetchRangeMessagesWithBudget(ctx, budget, channelID, sessionID, start, end, startMsgID, afterMsgID, endMsgID)
}

func (s *Service) fetchRangeMessagesWithBudget(
	ctx context.Context,
	budget *transcript.RangeFetchBudget,
	channelID base.ChannelID,
	sessionID string,
	start, end time.Time,
	startMsgID, afterMsgID, endMsgID string,
) ([]model.Message, []model.Message, model.RangeCoverage, error) {
	queryStart := start.UTC().Truncate(time.Millisecond)
	queryEnd := end.UTC().Truncate(time.Millisecond).Add(time.Millisecond)
	startISO := queryStart.Format(time.RFC3339Nano)
	endISO := queryEnd.Format(time.RFC3339Nano)

	fetched, err := transcript.FetchRange(ctx, func(callCtx context.Context, q model.MessageQuery) (model.MessagePage, error) {
		return s.channels.ListMessages(callCtx, channelID, q)
	}, transcript.RangeFetchOptions{
		Query: model.MessageQuery{
			SessionID: sessionID,
			Start:     startISO,
			End:       endISO,
		},
		Limit:    messagePageLimit,
		MaxPages: maxMessagePages,
		Budget:   budget,
		Policy:   s.rangeFetchPolicy,
		FilterMessage: func(m model.Message) bool {
			return m.Time.IsZero() || (!m.Time.Before(start) && !m.Time.After(end))
		},
	})
	if err != nil {
		return nil, nil, fetched.Coverage, err
	}
	if fetched.Coverage.Reason == "max_pages_exceeded" {
		return nil, nil, fetched.Coverage, errors.ErrInvalidArgument.Newf(
			"Message range exceeds the maximum of %d pages; narrow start/end and retry",
			maxMessagePages,
		)
	}

	allMsgs := fetched.Messages
	cov := fetched.Coverage
	if startMsgID != "" || afterMsgID != "" || endMsgID != "" {
		lo := 0
		hi := len(allMsgs)
		if startMsgID != "" {
			found := slices.IndexFunc(allMsgs, func(m model.Message) bool { return m.ID == startMsgID })
			if found < 0 {
				if cov.Complete {
					return nil, nil, cov, nil
				}
				strictIdx := slices.IndexFunc(allMsgs, func(m model.Message) bool {
					return !m.Time.IsZero() && m.Time.After(start)
				})
				if strictIdx < 0 {
					return nil, nil, cov, nil
				}
				lo = strictIdx
			} else {
				lo = found
			}
		} else if afterMsgID != "" {
			if found := slices.IndexFunc(allMsgs, func(m model.Message) bool { return m.ID == afterMsgID }); found >= 0 {
				lo = found + 1
			} else if !cov.Complete {
				strictIdx := slices.IndexFunc(allMsgs, func(m model.Message) bool {
					return !m.Time.IsZero() && m.Time.After(start)
				})
				if strictIdx < 0 {
					return nil, nil, cov, nil
				}
				lo = strictIdx
			}
		}
		if endMsgID != "" {
			found := slices.IndexFunc(allMsgs[lo:], func(m model.Message) bool { return m.ID == endMsgID })
			if found < 0 {
				return nil, nil, cov, nil
			}
			hi = lo + found + 1
		}
		allMsgs = allMsgs[lo:hi]
		if !cov.Complete && len(allMsgs) > 0 {
			for _, m := range allMsgs {
				if !m.Time.IsZero() {
					cov.ActualStart = m.Time.UTC().Format(time.RFC3339Nano)
					break
				}
			}
		}
	}

	filtered := make([]model.Message, 0, len(allMsgs))
	for _, m := range allMsgs {
		if IsNoiseMessage(m) {
			continue
		}
		filtered = append(filtered, m)
	}
	return allMsgs, filtered, cov, nil
}

func (s *Service) preloadContacts(ctx context.Context, channelID base.ChannelID, msgs []model.Message) map[string]contactProfile {
	profiles := map[string]contactProfile{}
	seen := map[string]bool{}
	var ids []string
	addID := func(sid string) {
		sid = strings.TrimSpace(sid)
		if sid == "" || seen[sid] {
			return
		}
		seen[sid] = true
		ids = append(ids, sid)
	}
	for _, m := range msgs {
		addID(m.SenderID)
		if !m.Mentions.IsSQLNull() {
			if ms, err := m.Mentions.Decode[[]base.Mention](); err == nil {
				for _, mn := range ms {
					addID(mn.ContactID)
				}
			}
		}
	}
	if len(ids) == 0 {
		return profiles
	}
	recordContact := func(c model.Contact) {
		remark := strings.TrimSpace(c.Remark)
		display := strings.TrimSpace(c.DisplayName)
		nick := strings.TrimSpace(c.Name)
		pref := cmp.Or(remark, display, nick)
		var aliases []string
		for _, a := range []string{remark, display, nick} {
			if a != "" && !slices.Contains(aliases, a) {
				aliases = append(aliases, a)
			}
		}
		if pref != "" || len(aliases) > 0 {
			profiles[c.ID] = contactProfile{preferred: pref, aliases: aliases, kind: model.IdentityKindContact}
		}
	}
	recordGroup := func(sid string, g model.Group) {
		name := strings.TrimSpace(g.Name)
		var aliases []string
		if name != "" {
			aliases = []string{name}
		}
		key := cmp.Or(strings.TrimSpace(g.ID), sid)
		if key != "" {
			profiles[key] = contactProfile{preferred: name, aliases: aliases, kind: model.IdentityKindGroup}
		}
	}
	if ldr, ok := s.channels.(LocalDirectoryReader); ok {
		if hasLocal, err := ldr.HasLocalDirectory(ctx, channelID); err == nil && hasLocal {
			if contacts, err := ldr.LocalContactsByIDs(ctx, channelID, ids); err == nil {
				foundContact := make(map[string]bool, len(contacts))
				for _, c := range contacts {
					foundContact[c.ID] = true
					recordContact(c)
				}
				for _, sid := range ids {
					if foundContact[sid] {
						continue
					}
					if grp, gErr := ldr.LocalGroup(ctx, channelID, sid); gErr == nil && grp.ID != "" {
						recordGroup(sid, grp)
					}
				}
				return profiles
			}
		}
	}
	contactLookup, hasContactLookup := s.channels.(ContactLookup)
	groupLookup, hasGroupLookup := s.channels.(GroupLookup)
	if !hasContactLookup && !hasGroupLookup {
		return profiles
	}
	for _, sid := range ids {
		if hasContactLookup {
			if c, err := contactLookup.GetContact(ctx, string(channelID), sid, false); err == nil && c.ID != "" {
				recordContact(c)
				continue
			}
		}
		if hasGroupLookup {
			if grp, gErr := groupLookup.GetGroup(ctx, string(channelID), sid, false); gErr == nil && grp.ID != "" {
				recordGroup(sid, grp)
			}
		}
	}
	return profiles
}

func wrapPreWriteTableSchemaError(kind, targetPath string, err error) error {
	if err == nil {
		return nil
	}
	if failure, ok := model.WorkspacePublicError(err).(*model.WorkspaceError); ok {
		if failure.Code == "not_found" {
			if kind == "ledger" {
				return agenttool.Correctable(errors.ErrNotFound.Newf("ledger table %q not found; create it first via table.create or omit ledger", targetPath))
			}
			return agenttool.Correctable(errors.ErrNotFound.Newf("table %q not found; create it first via table.create", targetPath))
		}
		return agenttool.Correctable(failure.ToolError())
	}
	return err
}

func (s *Service) loadTableSchema(ctx context.Context, tablePath string) (*resolvedTableInfo, error) {
	target, err := json.Marshal(tablePath)
	if err != nil {
		return nil, err
	}
	var tableNodeID base.WorkspaceNodeID
	var tableDefETag string
	var tableCanonicalPath string
	var allFields []model.TableFieldInfo
	cursor := ""
	seen := map[string]bool{}
	for range 32 {
		args := map[string]any{}
		if cursor != "" {
			args["cursor"] = cursor
		}
		rawArgs, _ := json.Marshal(args)
		page, err := s.workspace.TableSchema(ctx, target, rawArgs)
		if err != nil {
			return nil, err
		}
		if tableNodeID == "" && page.Table.ID != "" {
			tableNodeID = page.Table.ID
		}
		if tableDefETag == "" && page.Table.DefinitionETag != "" {
			tableDefETag = page.Table.DefinitionETag
		}
		if tableCanonicalPath == "" && page.Table.Path != "" {
			tableCanonicalPath = page.Table.Path
		}
		allFields = append(allFields, page.Fields...)
		if page.Complete || page.NextCursor == "" || seen[page.NextCursor] {
			break
		}
		seen[page.NextCursor] = true
		cursor = page.NextCursor
	}
	info := &resolvedTableInfo{
		nodeID:         tableNodeID,
		path:           tablePath,
		canonicalPath:  cmp.Or(tableCanonicalPath, tablePath),
		definitionETag: tableDefETag,
		target:         target,
		fields:         allFields,
		byExactName:    make(map[string]model.TableFieldInfo, len(allFields)),
		byLowerName:    make(map[string]model.TableFieldInfo, len(allFields)),
		byID:           make(map[string]model.TableFieldInfo, len(allFields)),
	}
	for i := range allFields {
		f := allFields[i]
		info.byExactName[f.Name] = f
		info.byLowerName[strings.ToLower(f.Name)] = f
		info.byID[string(f.ID)] = f
		if f.Writable && f.Kind == "identity" {
			info.identityFields = append(info.identityFields, f)
		}
	}
	selectTableMessageFields(info, nil)
	return info, nil
}

func checkTableWriteReceipt(op string, receipt model.WorkspaceWriteResult) error {
	if receipt.Status != "committed" {
		if receipt.Error != nil && strings.TrimSpace(receipt.Error.Message) != "" {
			return errors.ErrInvalidArgument.Newf("table %s rejected (%s): %s", op, receipt.Status, receipt.Error.Message)
		}
		for _, it := range receipt.Items {
			if it.Status == "failed" && it.Error != nil && strings.TrimSpace(it.Error.Message) != "" {
				return errors.ErrInvalidArgument.Newf("table %s failed (%s): %s", op, receipt.Status, it.Error.Message)
			}
		}
		return errors.ErrInvalidArgument.Newf("table %s did not commit (status=%q)", op, receipt.Status)
	}
	for _, it := range receipt.Items {
		if it.Status == "failed" {
			msg := "item failed"
			if it.Error != nil && strings.TrimSpace(it.Error.Message) != "" {
				msg = it.Error.Message
			}
			return errors.ErrInvalidArgument.Newf("table %s item failed: %s", op, msg)
		}
	}
	return nil
}

func (s *Service) lookupMessageAnchorsByURIs(ctx context.Context, tbl *resolvedTableInfo, uris []string, out map[string]base.WorkspaceRowID) error {
	if tbl == nil || tbl.messageField == nil || len(uris) == 0 {
		return nil
	}
	op := "in"
	if tbl.messageField.Config.Multiple {
		op = "hasAny"
	}
	for chunk := range slices.Chunk(uris, 100) {
		after := ""
		seenCursors := map[string]bool{}
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			req := map[string]any{
				"fields": []string{string(tbl.messageField.ID)},
				"filter": map[string]any{
					"op":     op,
					"field":  string(tbl.messageField.ID),
					"values": chunk,
				},
				"limit": 500,
				"refs":  false,
			}
			if after != "" {
				req["after"] = after
			}
			body, err := json.Marshal(req)
			if err != nil {
				return err
			}
			page, err := s.workspace.Rows(ctx, tbl.target, body)
			if err != nil {
				return err
			}
			for _, row := range page.Items {
				raw, ok := row.Values[string(tbl.messageField.ID)]
				if !ok {
					continue
				}
				for _, u := range DecodeStringOrSlice(raw) {
					canonical := strings.TrimSpace(u)
					if ref, pErr := uri.ParseMessageURI(canonical); pErr == nil {
						canonical = uri.FormatMessageURI(ref.ChannelID, ref.SessionID, ref.MessageID)
					} else if tbl.messageField.Kind == "message" {
						continue
					}
					if canonical != "" {
						out[canonical] = row.RowID
						break
					}
				}
			}
			if !page.Pagination.HasMoreAfter {
				break
			}
			next := page.Pagination.AfterCursor
			if next == "" || len(page.Items) == 0 || next == after || seenCursors[next] {
				return errors.ErrInternal.New("Table anchor lookup pagination stalled")
			}
			seenCursors[next] = true
			after = next
		}
	}
	return nil
}

var analyzeDateTimedSyntax = regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d{1,9})?(Z|[+-]([01]\d|2[0-3]):[0-5]\d)$`)

type orderedProp struct {
	key string
	val any
}

type orderedObject []orderedProp

func (o orderedObject) MarshalJSONTo(enc *jsontext.Encoder) error {
	if err := enc.WriteToken(jsontext.BeginObject); err != nil {
		return err
	}
	for _, p := range o {
		if err := enc.WriteToken(jsontext.String(p.key)); err != nil {
			return err
		}
		if err := json.MarshalEncode(enc, p.val, json.Deterministic(true)); err != nil {
			return err
		}
	}
	return enc.WriteToken(jsontext.EndObject)
}

func coerceReferenceList(val jsontext.Value, multiple bool, normalize func(string) (string, bool)) (jsontext.Value, bool) {
	list := DecodeStringOrSlice(val)
	valid := make([]string, 0, len(list))
	seen := map[string]bool{}
	for _, candidate := range list {
		if norm, ok := normalize(candidate); ok && !seen[norm] {
			seen[norm] = true
			valid = append(valid, norm)
		}
	}
	if len(valid) == 0 {
		return nil, false
	}
	if multiple {
		raw, _ := json.Marshal(valid)
		return raw, true
	}
	raw, _ := json.Marshal(valid[0])
	return raw, true
}

func isValidFileRef(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", false
	}
	if base.WorkspaceNodeID(s).Validate() == nil {
		return s, true
	}
	if rest, ok := strings.CutPrefix(s, "morning://files/"); ok && base.WorkspaceNodeID(rest).Validate() == nil {
		return s, true
	}
	return "", false
}

func isValidRelationRef(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", false
	}
	if base.WorkspaceRowID(s).Validate() == nil {
		return s, true
	}
	if rest, ok := strings.CutPrefix(s, "morning://tables/"); ok {
		tablePart, rowPart, hasRows := strings.Cut(rest, "/rows/")
		if hasRows && base.WorkspaceNodeID(tablePart).Validate() == nil && base.WorkspaceRowID(rowPart).Validate() == nil {
			return s, true
		}
	}
	return "", false
}

func coerceTableCellValue(f model.TableFieldInfo, channelID base.ChannelID, val jsontext.Value, allowExplicitClear bool) (jsontext.Value, bool) {
	if len(val) == 0 {
		return nil, false
	}
	if val.Kind() == 'n' {
		if allowExplicitClear && f.Kind == "message" {
			if f.Config.Multiple {
				return jsontext.Value("[]"), true
			}
			return jsontext.Value("null"), true
		}
		return nil, false
	}
	switch f.Kind {
	case "text", "url":
		if val.Kind() == '"' {
			return val, true
		}
		raw, _ := json.Marshal(strings.TrimSpace(string(val)))
		return raw, true
	case "number":
		var decimal string
		switch val.Kind() {
		case '0':
			decimal = strings.TrimSpace(string(val))
		case '"':
			var s string
			if json.Unmarshal(val, &s) == nil {
				decimal = strings.TrimSpace(s)
			}
		default:
			return nil, false
		}
		if decimal == "" || jsontext.Value(decimal).Kind() != '0' {
			return nil, false
		}
		num, err := strconv.ParseFloat(decimal, 64)
		if err != nil || math.IsNaN(num) || math.IsInf(num, 0) {
			return nil, false
		}
		if math.Trunc(num) == num && math.Abs(num) > 9007199254740991 {
			return nil, false
		}
		if f.Config.Format == "integer" && math.Trunc(num) != num {
			return nil, false
		}
		if num == 0 {
			num = 0
		}
		return jsontext.Value(strconv.FormatFloat(num, 'g', -1, 64)), true
	case "checkbox":
		if val.Kind() == 't' {
			return jsontext.Value("true"), true
		}
		if val.Kind() == 'f' {
			return jsontext.Value("false"), true
		}
		return nil, false
	case "select":
		if val.Kind() == '"' {
			var s string
			if json.Unmarshal(val, &s) == nil {
				if trimmed := strings.TrimSpace(s); trimmed != "" {
					raw, _ := json.Marshal(trimmed)
					return raw, true
				}
			}
			return nil, false
		}
		for _, entry := range DecodeStringOrSlice(val) {
			if trimmed := strings.TrimSpace(entry); trimmed != "" {
				raw, _ := json.Marshal(trimmed)
				return raw, true
			}
		}
		return nil, false
	case "multiSelect":
		list := DecodeStringOrSlice(val)
		if len(list) == 0 {
			return nil, false
		}
		dedup := make([]string, 0, len(list))
		seen := make(map[string]bool, len(list))
		for _, entry := range list {
			trimmed := strings.TrimSpace(entry)
			if trimmed == "" || seen[trimmed] {
				continue
			}
			seen[trimmed] = true
			dedup = append(dedup, trimmed)
		}
		if len(dedup) == 0 {
			return nil, false
		}
		raw, _ := json.Marshal(dedup)
		return raw, true
	case "date":
		if val.Kind() != '"' {
			return nil, false
		}
		var s string
		if json.Unmarshal(val, &s) != nil {
			return nil, false
		}
		s = strings.TrimSpace(s)
		if s == "" {
			return nil, false
		}
		if !f.Config.WithTime {
			if _, err := time.Parse(time.DateOnly, s); err == nil {
				raw, _ := json.Marshal(s)
				return raw, true
			}
			if len(s) >= 10 {
				if _, err := time.Parse(time.RFC3339Nano, s); err == nil {
					if _, dErr := time.Parse(time.DateOnly, s[:10]); dErr == nil {
						raw, _ := json.Marshal(s[:10])
						return raw, true
					}
				}
			}
			return nil, false
		}
		if !analyzeDateTimedSyntax.MatchString(s) {
			return nil, false
		}
		stamp, err := time.Parse(time.RFC3339Nano, s)
		if err != nil {
			return nil, false
		}
		const maxOffset = 23*time.Hour + 59*time.Minute
		utc := stamp.UTC()
		if utc.Add(-maxOffset).Year() < 0 || utc.Add(maxOffset).Year() > 9999 {
			return nil, false
		}
		raw, _ := json.Marshal(s)
		return raw, true
	case "identity":
		return coerceReferenceList(val, f.Config.Multiple, func(candidate string) (string, bool) {
			canonical, ref, err := uri.NormalizeIdentityURI(candidate)
			if err != nil || ref.ChannelID != string(channelID) || (ref.Kind != model.IdentityKindContact && ref.Kind != model.IdentityKindGroup) {
				return "", false
			}
			return canonical, true
		})
	case "message":
		coerced, ok := coerceReferenceList(val, f.Config.Multiple, func(candidate string) (string, bool) {
			ref, err := uri.ParseMessageURI(strings.TrimSpace(candidate))
			if err != nil {
				return "", false
			}
			return uri.FormatMessageURI(ref.ChannelID, ref.SessionID, ref.MessageID), true
		})
		if !ok && allowExplicitClear {
			if f.Config.Multiple {
				return jsontext.Value("[]"), true
			}
			return jsontext.Value("null"), true
		}
		return coerced, ok
	case "session":
		return coerceReferenceList(val, f.Config.Multiple, func(candidate string) (string, bool) {
			ref, err := uri.ParseSessionURI(strings.TrimSpace(candidate))
			if err != nil {
				return "", false
			}
			return uri.FormatSessionURI(ref.ChannelID, ref.SessionID), true
		})
	case "file":
		return coerceReferenceList(val, f.Config.Multiple, isValidFileRef)
	case "relation":
		return coerceReferenceList(val, f.Config.Multiple, isValidRelationRef)
	default:
		return val, true
	}
}

func stripSetFieldsFromItemSchema(
	itemSchemaRaw jsontext.Value,
	tbl *resolvedTableInfo,
	setFieldIDs map[base.WorkspaceFieldID]bool,
	stripProperties bool,
) jsontext.Value {
	if tbl == nil || len(setFieldIDs) == 0 || len(itemSchemaRaw) == 0 || itemSchemaRaw.Kind() != '{' {
		return itemSchemaRaw
	}
	var obj map[string]jsontext.Value
	if json.Unmarshal(itemSchemaRaw, &obj) != nil {
		return itemSchemaRaw
	}
	isSetKey := func(k string) bool {
		f, ok := resolveTableField(tbl, k)
		return ok && setFieldIDs[f.ID]
	}
	changed := false
	if propsRaw, ok := obj["properties"]; ok && propsRaw.Kind() == '{' {
		var props map[string]jsontext.Value
		if json.Unmarshal(propsRaw, &props) == nil {
			propsChanged := false
			for k := range props {
				if isSetKey(k) {
					if stripProperties {
						delete(props, k)
					} else {
						props[k] = jsontext.Value("{}")
					}
					propsChanged = true
				}
			}
			if propsChanged {
				if encoded, err := json.Marshal(props, json.Deterministic(true)); err == nil {
					obj["properties"] = encoded
					changed = true
				}
			}
		}
	}
	if reqRaw, ok := obj["required"]; ok && reqRaw.Kind() == '[' {
		var req []string
		if json.Unmarshal(reqRaw, &req) == nil {
			filtered := make([]string, 0, len(req))
			reqChanged := false
			for _, r := range req {
				if isSetKey(r) {
					reqChanged = true
					continue
				}
				filtered = append(filtered, r)
			}
			if reqChanged {
				if len(filtered) == 0 {
					delete(obj, "required")
					changed = true
				} else if encoded, err := json.Marshal(filtered); err == nil {
					obj["required"] = encoded
					changed = true
				}
			}
		}
	}
	if !changed {
		return itemSchemaRaw
	}
	encoded, err := json.Marshal(obj, json.Deterministic(true))
	if err != nil {
		return itemSchemaRaw
	}
	return encoded
}

func buildMapOutputSchema(
	userSchema jsontext.Value,
	tbl *resolvedTableInfo,
	setFieldIDs map[base.WorkspaceFieldID]bool,
	targetFieldIDs map[base.WorkspaceFieldID]bool,
	matchFieldIDSet map[base.WorkspaceFieldID]bool,
	singleRow bool,
	includeSelectEnums bool,
	stripCustomSetProps bool,
) (jsontext.Value, error) {
	if len(userSchema) > 0 && userSchema.Kind() != 'n' {
		var root map[string]jsontext.Value
		if err := json.Unmarshal(userSchema, &root); err != nil {
			return nil, errors.ErrInvalidArgument.Wrap(err, "schema must be a valid JSON Schema object")
		}
		var typ string
		if tRaw, ok := root["type"]; ok && tRaw.Kind() == '"' {
			_ = json.Unmarshal(tRaw, &typ)
		}
		if typ == "array" {
			if itemsRaw, ok := root["items"]; ok && itemsRaw.Kind() == '{' {
				stripped := stripSetFieldsFromItemSchema(itemsRaw, tbl, setFieldIDs, stripCustomSetProps)
				if string(stripped) != string(itemsRaw) {
					root["items"] = stripped
					if reencoded, mErr := json.Marshal(root, json.Deterministic(true)); mErr == nil {
						userSchema = reencoded
					}
				}
			}
			return wrapItemsEnvelope(userSchema)
		}
		if propsRaw, ok := root["properties"]; ok && propsRaw.Kind() == '{' {
			var props map[string]jsontext.Value
			if json.Unmarshal(propsRaw, &props) == nil {
				if itemsProp, hasItems := props["items"]; hasItems && itemsProp.Kind() == '{' {
					var ip map[string]jsontext.Value
					if json.Unmarshal(itemsProp, &ip) == nil {
						var itemType string
						if t, ok := ip["type"]; ok && t.Kind() == '"' {
							_ = json.Unmarshal(t, &itemType)
						}
						if itemType == "array" {
							if innerItems, ok := ip["items"]; ok && innerItems.Kind() == '{' {
								stripped := stripSetFieldsFromItemSchema(innerItems, tbl, setFieldIDs, stripCustomSetProps)
								if string(stripped) != string(innerItems) {
									ip["items"] = stripped
									if encIP, mErr := json.Marshal(ip, json.Deterministic(true)); mErr == nil {
										props["items"] = encIP
										if encProps, pErr := json.Marshal(props, json.Deterministic(true)); pErr == nil {
											root["properties"] = encProps
										}
									}
								}
							}
							return ensureEnvelopeChunkSummary(root, props)
						}
					}
				}
			}
		}
		cleanedUserSchema := stripSetFieldsFromItemSchema(userSchema, tbl, setFieldIDs, stripCustomSetProps)
		arrSchema, err := json.Marshal(orderedObject{
			{key: "type", val: "array"},
			{key: "items", val: cleanedUserSchema},
		})
		if err != nil {
			return nil, err
		}
		return wrapItemsEnvelope(arrSchema)
	}

	if tbl != nil {
		props := make(orderedObject, 0, len(tbl.fields)+1)
		var required []string
		hasBackfillFilter := len(targetFieldIDs) > 0
		for _, f := range tbl.fields {
			if !f.Writable || setFieldIDs[f.ID] {
				continue
			}
			if (f.Kind == "file" || f.Kind == "relation") && !targetFieldIDs[f.ID] {
				continue
			}
			if hasBackfillFilter {
				isTarget := targetFieldIDs[f.ID]
				isMatch := matchFieldIDSet[f.ID]
				isAnchor := len(matchFieldIDSet) == 0 && tbl.messageField != nil && f.ID == tbl.messageField.ID
				if !isTarget && !isMatch && !isAnchor {
					continue
				}
			}
			isMessageAnchorField := tbl.messageField != nil && f.ID == tbl.messageField.ID
			props = append(props, orderedProp{
				key: f.Name,
				val: fieldToJSONSchema(f, includeSelectEnums, isMessageAnchorField),
			})
			if f.Primary {
				required = append(required, f.Name)
			}
		}
		if tbl.messageField == nil && !singleRow && !hasBackfillFilter && canFallbackMessageKey(tbl) {
			props = append(props, orderedProp{
				key: "message",
				val: map[string]any{
					"type":        "string",
					"description": "Representative single local message anchor like ⟦12⟧, or empty string",
				},
			})
		}
		itemObj := orderedObject{
			{key: "type", val: "object"},
			{key: "properties", val: props},
		}
		if len(required) > 0 {
			itemObj = append(itemObj, orderedProp{key: "required", val: required})
		}
		itemObj = append(itemObj, orderedProp{key: "additionalProperties", val: false})
		arrObj := orderedObject{
			{key: "type", val: "array"},
			{key: "items", val: itemObj},
		}
		arrSchema, err := json.Marshal(arrObj)
		if err != nil {
			return nil, err
		}
		return wrapItemsEnvelope(arrSchema)
	}

	defaultArr := jsontext.Value(`{"type":"array","items":{"type":"object","properties":{"title":{"type":"string"},"content":{"type":"string"},"category":{"type":"string"},"message":{"type":"string","description":"Representative single local message anchor like ⟦12⟧, or empty string"}},"required":["content"]}}`)
	return wrapItemsEnvelope(defaultArr)
}

func ensureEnvelopeChunkSummary(root, props map[string]jsontext.Value) (jsontext.Value, error) {
	summaryKey := "chunkSummary"
	if _, hasChunkSummary := props["chunkSummary"]; !hasChunkSummary {
		if _, hasSummary := props["summary"]; hasSummary {
			summaryKey = "summary"
		} else {
			summaryProp, err := json.Marshal(map[string]any{
				"type":        "string",
				"description": "3-5 concrete sentences retaining specific entities, numbers, disagreements, and conclusions in this chunk",
			})
			if err != nil {
				return nil, err
			}
			props["chunkSummary"] = summaryProp
			propsRaw, err := json.Marshal(props, json.Deterministic(true))
			if err != nil {
				return nil, err
			}
			root["properties"] = propsRaw
		}
	}
	var reqFields []string
	if reqRaw, ok := root["required"]; ok && reqRaw.Kind() == '[' {
		_ = json.Unmarshal(reqRaw, &reqFields)
	}
	if !slices.Contains(reqFields, "items") {
		reqFields = append(reqFields, "items")
	}
	if !slices.Contains(reqFields, summaryKey) {
		reqFields = append(reqFields, summaryKey)
	}
	reqEncoded, err := json.Marshal(reqFields)
	if err != nil {
		return nil, err
	}
	root["required"] = reqEncoded
	return json.Marshal(root, json.Deterministic(true))
}

func wrapItemsEnvelope(itemsArraySchema jsontext.Value) (jsontext.Value, error) {
	return json.Marshal(orderedObject{
		{key: "type", val: "object"},
		{key: "properties", val: orderedObject{
			{key: "items", val: itemsArraySchema},
			{key: "chunkSummary", val: orderedObject{
				{key: "type", val: "string"},
				{key: "description", val: "3-5 concrete sentences retaining specific entities, numbers, disagreements, and conclusions in this chunk"},
			}},
		}},
		{key: "required", val: []string{"items", "chunkSummary"}},
		{key: "additionalProperties", val: false},
	})
}

func buildSelectOptionGuidance(tbl *resolvedTableInfo, setFieldIDs, targetFieldIDs map[base.WorkspaceFieldID]bool) string {
	if tbl == nil {
		return ""
	}
	hasBackfill := len(targetFieldIDs) > 0
	var parts []string
	for _, f := range tbl.fields {
		if !f.Writable || setFieldIDs[f.ID] || (f.Kind != "select" && f.Kind != "multiSelect") {
			continue
		}
		if hasBackfill && !targetFieldIDs[f.ID] {
			continue
		}
		if len(f.Config.Options) == 0 {
			continue
		}
		opts := make([]string, 0, min(len(f.Config.Options), maxSelectEnumOptions))
		for _, o := range f.Config.Options {
			opts = append(opts, o.Name)
			if len(opts) >= maxSelectEnumOptions {
				break
			}
		}
		parts = append(parts, fmt.Sprintf(`"%s": [%s]`, f.Name, strings.Join(opts, ", ")))
	}
	if len(parts) == 0 {
		return ""
	}
	return "For select fields, prefer existing options when fitting (" + strings.Join(parts, "; ") + "); if no existing option fits well, emit a concise new label (<= 24 chars). "
}

func fieldToJSONSchema(f model.TableFieldInfo, includeSelectEnums, isMessageAnchorField bool) map[string]any {
	var schema map[string]any
	switch f.Kind {
	case "number":
		if f.Config.Format == "integer" {
			schema = map[string]any{"type": "integer"}
		} else {
			schema = map[string]any{"type": "number"}
		}
	case "checkbox":
		schema = map[string]any{"type": "boolean"}
	case "select":
		schema = map[string]any{"type": "string"}
		if len(f.Config.Options) > 0 {
			opts := make([]string, 0, min(len(f.Config.Options), maxSelectEnumOptions))
			for _, o := range f.Config.Options {
				opts = append(opts, o.Name)
				if len(opts) >= maxSelectEnumOptions {
					break
				}
			}
			schema["description"] = "Prefer existing options when fitting: [" + strings.Join(opts, ", ") + "]; if no existing option fits well, emit a concise new label (<= 24 chars)"
		} else {
			schema["description"] = "Emit a concise category label (<= 24 chars)"
		}
	case "multiSelect":
		itemSchema := map[string]any{"type": "string"}
		schema = map[string]any{"type": "array", "items": itemSchema}
		if len(f.Config.Options) > 0 {
			opts := make([]string, 0, min(len(f.Config.Options), maxSelectEnumOptions))
			for _, o := range f.Config.Options {
				opts = append(opts, o.Name)
				if len(opts) >= maxSelectEnumOptions {
					break
				}
			}
			schema["description"] = "Prefer existing options when fitting: [" + strings.Join(opts, ", ") + "]; if no existing option fits well, emit a concise new label (<= 24 chars)"
		} else {
			schema["description"] = "Emit concise category labels (<= 24 chars each)"
		}
	case "date":
		dateDesc := "ISO date formatted as YYYY-MM-DD, or empty string"
		if f.Config.WithTime {
			dateDesc = "RFC3339 timestamp with explicit timezone offset (e.g. 2026-01-02T15:04:05Z), or empty string"
		}
		schema = map[string]any{
			"type":        "string",
			"description": dateDesc,
		}
	case "identity":
		if f.Config.Multiple {
			schema = map[string]any{
				"type":        "array",
				"items":       map[string]any{"type": "string"},
				"description": "Participant display names or IDs from the transcript people list (array of strings)",
			}
		} else {
			schema = map[string]any{
				"type":        "string",
				"description": "Single participant display name or ID from the transcript people list, or empty string",
			}
		}
	case "message":
		if f.Config.Multiple {
			schema = map[string]any{
				"type":        "array",
				"items":       map[string]any{"type": "string"},
				"description": `Up to 5 local message anchors like ["⟦12⟧", "⟦45⟧"] pointing directly to key numbers, counter-evidence, or corrections (empty array if none)`,
			}
		} else {
			schema = map[string]any{
				"type":        "string",
				"description": "Representative single local message anchor like ⟦12⟧, or empty string",
			}
		}
	case "session", "file", "relation":
		if f.Config.Multiple {
			schema = map[string]any{
				"type":  "array",
				"items": map[string]any{"type": "string"},
			}
		} else {
			schema = map[string]any{"type": "string"}
		}
	default:
		schema = map[string]any{"type": "string"}
	}

	if isMessageAnchorField && f.Kind != "message" {
		const anchorHint = "Representative single local message anchor like ⟦12⟧, or empty string"
		if existing, ok := schema["description"].(string); ok && existing != "" {
			schema["description"] = existing + " (" + anchorHint + ")"
		} else {
			schema["description"] = anchorHint
		}
	}

	if desc := strings.TrimSpace(f.Description); desc != "" {
		if existing, ok := schema["description"].(string); ok && existing != "" {
			schema["description"] = desc + " (" + existing + ")"
		} else {
			schema["description"] = desc
		}
	}
	return schema
}

func parseTimeBoundsInLocation(startRaw, endRaw string, loc *time.Location) (time.Time, time.Time, error) {
	start, err := parseISOTimeInLocation(startRaw, false, loc)
	if err != nil {
		return time.Time{}, time.Time{}, errors.ErrInvalidArgument.Wrap(err, "Invalid start time")
	}
	end, err := parseISOTimeInLocation(endRaw, true, loc)
	if err != nil {
		return time.Time{}, time.Time{}, errors.ErrInvalidArgument.Wrap(err, "Invalid end time")
	}
	if end.Before(start) {
		return time.Time{}, time.Time{}, errors.ErrInvalidArgument.New("end must not precede start")
	}
	return start, end, nil
}

func parseISOTime(raw string, endOfDay bool) (time.Time, error) {
	return parseISOTimeInLocation(raw, endOfDay, time.Local)
}

func parseISOTimeInLocation(raw string, endOfDay bool, loc *time.Location) (time.Time, error) {
	if loc == nil {
		loc = time.Local
	}
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, errors.ErrInvalidArgument.New("time value is required")
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t, nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	if d, err := time.ParseInLocation(time.DateOnly, s, loc); err == nil {
		if endOfDay {
			nextDay := time.Date(d.Year(), d.Month(), d.Day()+1, 0, 0, 0, 0, loc)
			return nextDay.Add(-time.Nanosecond), nil
		}
		return d, nil
	}
	return time.Time{}, errors.ErrInvalidArgument.New("Expected RFC3339 timestamp or YYYY-MM-DD date")
}

func parentTraceID(ctx context.Context) string {
	if caller := model.ToolCallerFrom(ctx); caller.Kind == "script_call" && caller.ID != "" {
		return caller.ID
	}
	if entryID := agent.EntryIDFrom(ctx); entryID != "" {
		return string(entryID)
	}
	return ""
}

func addLLMUsage(dst, src *llm.Usage) *llm.Usage {
	if src == nil {
		return dst
	}
	if dst == nil {
		cp := *src
		return &cp
	}
	dst.Input += src.Input
	dst.Output += src.Output
	dst.CacheRead += src.CacheRead
	dst.CacheWrite += src.CacheWrite
	dst.Reasoning += src.Reasoning
	dst.Total += src.Total
	return dst
}

func formatChunkError(err error) string {
	if err == nil {
		return ""
	}
	return TruncateText(err.Error(), 300)
}

func formatSubFailureError(subFailures []MapFailedChunk) string {
	if len(subFailures) == 0 {
		return ""
	}
	if len(subFailures) == 1 {
		return subFailures[0].Error
	}
	parts := make([]string, 0, len(subFailures))
	for _, sf := range subFailures {
		if sf.Error != "" {
			parts = append(parts, sf.Error)
		}
	}
	return TruncateText(strings.Join(parts, "; "), 300)
}
