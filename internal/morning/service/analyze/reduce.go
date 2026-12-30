package analyze

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"math"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/rs/zerolog"
	"github.com/santhosh-tekuri/jsonschema/v6"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/trace"
	"github.com/vibeidle/morning/internal/workflow"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/xlog"
)

// ReduceInput aliases model.AnalyzeReduceInput for package callers.
type ReduceInput = model.AnalyzeReduceInput

// ReduceOutput aliases model.AnalyzeReduceOutput for package callers.
type ReduceOutput = model.AnalyzeReduceOutput

const (
	reduceBatchConcurrency      = 4
	minReduceContextWindow      = 32000
	maxReduceRows               = 10000
	maxReduceSchemaPages        = 512
	reduceRowPageLimit          = 500
	defaultReduceMaxEvents      = 20
	minReduceMaxEvents          = 5
	maxReduceMaxEvents          = 40
	defaultReduceTopAudit       = 30
	maxReduceTopAudit           = 50
	defaultReduceStage1Cap      = 20000
	defaultReduceStage2Fallback = 64000
	maxReduceBatchCandidates    = 12
	maxReduceKeyFacts           = 5
	maxReduceKeyFactRunes       = 200
	maxReduceSampleTitleRunes   = 120
	maxReduceEventEvidence      = 3
	maxReduceBisectDepth        = 3
	minReduceBisectRows         = 4
	reduceSoftDeadlineReserve   = 5 * time.Minute
	reduceEnvelopeMarginTokens  = 800
	defaultOmittedReason        = "not_selected_within_event_budget"
)

var (
	reducePools              = []string{"hot", "disagreement", "low_freq_high_impact", "evolving"}
	morningMessageURIPattern = regexp.MustCompile(`morning://channels/[A-Za-z0-9._~%:@+!$&*=-]+/sessions/[A-Za-z0-9._~%:@+!$&*=-]+/messages/[A-Za-z0-9._~%:@+!$&*=-]+`)
)

const reduceStage1OutputSchema = `{"type":"object","properties":{"candidates":{"type":"array","items":{"type":"object","properties":{"pool":{"type":"string","enum":["hot","disagreement","low_freq_high_impact","evolving"]},"title":{"type":"string"},"rowRefs":{"type":"array","items":{"type":"string"}},"dateRange":{"type":"string"},"keyFacts":{"type":"array","items":{"type":"string"}},"counterEvidence":{"type":"string"},"currentStatus":{"type":"string"}},"required":["pool","title","rowRefs","keyFacts"],"additionalProperties":false}}},"required":["candidates"],"additionalProperties":false}`

const reduceMergeOutputSchema = `{"type":"object","properties":{"candidates":{"type":"array","items":{"type":"object","properties":{"pool":{"type":"string","enum":["hot","disagreement","low_freq_high_impact","evolving"]},"title":{"type":"string"},"candidateRefs":{"type":"array","items":{"type":"string"}},"rowRefs":{"type":"array","items":{"type":"string"}},"dateRange":{"type":"string"},"keyFacts":{"type":"array","items":{"type":"string"}},"counterEvidence":{"type":"string"},"currentStatus":{"type":"string"}},"required":["pool","title","keyFacts"],"additionalProperties":false}}},"required":["candidates"],"additionalProperties":false}`

const reduceConsolidateOutputSchema = `{"type":"object","properties":{"events":{"type":"array","items":{"type":"object","properties":{"title":{"type":"string"},"category":{"type":"string"},"pool":{"type":"string","enum":["hot","disagreement","low_freq_high_impact","evolving"]},"dateRange":{"type":"string"},"candidateRefs":{"type":"array","items":{"type":"string"}},"rowRefs":{"type":"array","items":{"type":"string"}},"facts":{"type":"array","items":{"type":"string"}},"disagreementsOrCorrections":{"type":"string"},"currentStatus":{"type":"string"}},"required":["title","pool","facts"],"additionalProperties":false}},"omittedTopClusters":{"type":"array","items":{"type":"object","properties":{"clusterRef":{"type":"string"},"reason":{"type":"string"}},"required":["clusterRef","reason"],"additionalProperties":false}}},"required":["events","omittedTopClusters"],"additionalProperties":false}`

var (
	reduceStage1CompiledSchema      = mustCompileReduceSchema(reduceStage1OutputSchema)
	reduceMergeCompiledSchema       = mustCompileReduceSchema(reduceMergeOutputSchema)
	reduceConsolidateCompiledSchema = mustCompileReduceSchema(reduceConsolidateOutputSchema)
)

func mustCompileReduceSchema(raw string) *jsonschema.Schema {
	compiled, err := agenttool.CompileSchema(jsontext.Value(raw))
	if err != nil {
		panic("analyze.reduce invalid built-in schema: " + err.Error())
	}
	return compiled
}

func scrubMorningMessageURIs(s string) string {
	if !strings.Contains(s, "morning://") {
		return s
	}
	return morningMessageURIPattern.ReplaceAllString(s, "[message-ref]")
}

func estimateEncodedTextTokens(text string) int64 {
	if text == "" {
		return 0
	}
	raw, err := json.Marshal(text)
	if err != nil {
		return llm.EstimateTokens(text)
	}
	return llm.EstimateTokens(string(raw))
}

func formatReduceGroupLabel(field *model.TableFieldInfo, key string) string {
	trimmed := strings.TrimSpace(key)
	if field == nil || trimmed == "" {
		return ""
	}
	switch field.Kind {
	case "identity":
		if ref, err := uri.ParseIdentityURI(trimmed); err == nil && ref.SourceID != "" {
			return ref.SourceID
		}
		if strings.HasPrefix(trimmed, "morning://") {
			return ""
		}
		return scrubMorningMessageURIs(trimmed)
	case "session":
		if ref, err := uri.ParseSessionURI(trimmed); err == nil && ref.SessionID != "" {
			return ref.SessionID
		}
		if strings.HasPrefix(trimmed, "morning://") {
			return ""
		}
		return scrubMorningMessageURIs(trimmed)
	default:
		return scrubMorningMessageURIs(trimmed)
	}
}

func pastReduceSoftDeadline(ctx context.Context) bool {
	deadline, ok := ctx.Deadline()
	return ok && time.Until(deadline) < reduceSoftDeadlineReserve
}

type reduceSchemaInfo struct {
	target            jsontext.Value
	tablePath         string
	fields            []model.TableFieldInfo
	optionNames       map[base.WorkspaceFieldID]map[string]string
	primaryField      *model.TableFieldInfo
	groupByField      *model.TableFieldInfo
	weightField       *model.TableFieldInfo
	dateFields        []model.TableFieldInfo
	primaryMsgField   *model.TableFieldInfo
	extraMsgFields    []model.TableFieldInfo
	renderFields      []model.TableFieldInfo
	messageFieldIDSet map[base.WorkspaceFieldID]bool
}

type reduceRowField struct {
	name string
	text string
}

type reduceRow struct {
	handle       string
	rowID        string
	title        string
	earliestDate string
	groupKey     string
	hasWeight    bool
	weight       int
	anchorURI    string
	evidenceURIs []string
	fields       []reduceRowField
	clusterIdx   int
}

type reduceCluster struct {
	handle           string
	clusterKey       string
	groupFieldName   string
	groupLabel       string
	weightFieldName  string
	rows             []*reduceRow
	hasWeight        bool
	peakWindowWeight int
	earliestDate     string
	latestDate       string
	sampleTitle      string
	anchorURI        string
}

type reduceBatch struct {
	index    int
	segments []reduceBatchSegment
	rows     []*reduceRow
	rowSet   map[string]bool
	tokens   int64
}

type reduceBatchSegment struct {
	cluster *reduceCluster
	rows    []*reduceRow
}

type reduceCandidate struct {
	handle           string
	pool             string
	title            string
	rowRefs          []string
	dateRange        string
	keyFacts         []string
	counterEvidence  string
	currentStatus    string
	weightFieldName  string
	hasWeight        bool
	peakWindowWeight int
	sourceOrder      int
}

type reduceStage1Raw struct {
	Candidates []struct {
		Pool            string   `json:"pool"`
		Title           string   `json:"title"`
		RowRefs         []string `json:"rowRefs"`
		DateRange       string   `json:"dateRange,omitempty"`
		KeyFacts        []string `json:"keyFacts"`
		CounterEvidence string   `json:"counterEvidence,omitempty"`
		CurrentStatus   string   `json:"currentStatus,omitempty"`
	} `json:"candidates"`
}

type reduceMergeRaw struct {
	Candidates []struct {
		Pool            string   `json:"pool"`
		Title           string   `json:"title"`
		CandidateRefs   []string `json:"candidateRefs,omitempty"`
		RowRefs         []string `json:"rowRefs,omitempty"`
		DateRange       string   `json:"dateRange,omitempty"`
		KeyFacts        []string `json:"keyFacts"`
		CounterEvidence string   `json:"counterEvidence,omitempty"`
		CurrentStatus   string   `json:"currentStatus,omitempty"`
	} `json:"candidates"`
}

type reduceConsolidateRaw struct {
	Events []struct {
		Title                      string   `json:"title"`
		Category                   string   `json:"category,omitempty"`
		Pool                       string   `json:"pool"`
		DateRange                  string   `json:"dateRange,omitempty"`
		CandidateRefs              []string `json:"candidateRefs,omitempty"`
		RowRefs                    []string `json:"rowRefs,omitempty"`
		Facts                      []string `json:"facts"`
		DisagreementsOrCorrections string   `json:"disagreementsOrCorrections,omitempty"`
		CurrentStatus              string   `json:"currentStatus,omitempty"`
	} `json:"events"`
	OmittedTopClusters []struct {
		ClusterRef string `json:"clusterRef"`
		Reason     string `json:"reason"`
	} `json:"omittedTopClusters"`
}

type reduceStepInput struct {
	ParentID   string `json:"parentID,omitempty"`
	Phase      string `json:"phase"`
	BatchIndex int    `json:"batchIndex,omitempty"`
	TotalBatch int    `json:"totalBatches,omitempty"`
	RowCount   int    `json:"rowCount,omitempty"`
	Table      string `json:"table,omitempty"`
}

type reduceStepOutput struct {
	Status     string `json:"status"`
	Candidates int    `json:"candidates,omitempty"`
	Events     int    `json:"events,omitempty"`
	Error      string `json:"error,omitempty"`
}

// Reduce executes host-orchestrated hierarchical semantic reduction over a Library table.
func (s *Service) Reduce(ctx context.Context, in ReduceInput) (ReduceOutput, error) {
	if s.workspace == nil || s.models == nil || s.llmClient == nil {
		return ReduceOutput{}, errors.ErrUnavailable.New("Analyze reduce service is not fully configured")
	}
	tablePath := strings.TrimSpace(in.Table)
	if tablePath == "" {
		return ReduceOutput{}, errors.ErrInvalidArgument.New("table is required")
	}
	prompt := strings.TrimSpace(in.Prompt)
	if prompt == "" {
		return ReduceOutput{}, errors.ErrInvalidArgument.New("prompt is required")
	}

	maxEvents := in.MaxEvents
	if maxEvents == 0 {
		maxEvents = defaultReduceMaxEvents
	}
	if maxEvents < minReduceMaxEvents || maxEvents > maxReduceMaxEvents {
		return ReduceOutput{}, errors.ErrInvalidArgument.Newf("maxEvents must be between %d and %d", minReduceMaxEvents, maxReduceMaxEvents)
	}

	topClusterAudit := defaultReduceTopAudit
	if in.TopClusterAudit != nil {
		topClusterAudit = *in.TopClusterAudit
	}
	if topClusterAudit < 0 || topClusterAudit > maxReduceTopAudit {
		return ReduceOutput{}, errors.ErrInvalidArgument.Newf("topClusterAudit must be between 0 and %d", maxReduceTopAudit)
	}

	if len(in.Filter) > 0 && in.Filter.Kind() != 'n' {
		if !in.Filter.IsValid() || in.Filter.Kind() != '{' {
			return ReduceOutput{}, errors.ErrInvalidArgument.New("filter must be a valid JSON object")
		}
	}

	resolvedModel, err := s.models.SelectModel(ctx, strings.TrimSpace(in.Model), llm.Requirements{Kind: llm.KindLLM})
	if err != nil {
		return ReduceOutput{}, err
	}
	if resolvedModel.Info.ContextWindow > 0 && resolvedModel.Info.ContextWindow < minReduceContextWindow {
		return ReduceOutput{}, errors.ErrInvalidArgument.Newf(
			"analyze.reduce requires a model with at least %d context window (got %d); choose a model with >= 32k context",
			minReduceContextWindow, resolvedModel.Info.ContextWindow,
		)
	}

	effectiveMaxEvents := maxEvents
	if outLimit := resolvedModel.OutputLimit(); outLimit > 0 {
		capped := max(minReduceMaxEvents, int(float64(outLimit)*0.8/700.0))
		effectiveMaxEvents = min(effectiveMaxEvents, capped)
	}

	schema, rawRows, err := s.loadReduceSchemaAndRows(ctx, tablePath, in)
	if err != nil {
		return ReduceOutput{}, err
	}

	if len(rawRows) == 0 {
		return ReduceOutput{
			Coverage: model.AnalyzeReduceCoverage{
				TotalRows:          0,
				RowsRead:           0,
				EffectiveMaxEvents: effectiveMaxEvents,
				Consolidated:       true,
				Complete:           true,
			},
			Table:              tablePath,
			Events:             []model.AnalyzeReduceEvent{},
			OmittedTopClusters: []model.AnalyzeReduceOmittedCluster{},
		}, nil
	}

	clusters, rowByHandle := buildReduceClusters(schema, rawRows)

	weightFieldName := ""
	if schema.weightField != nil {
		weightFieldName = schema.weightField.Name
	}

	var topAuditList []*reduceCluster
	if topClusterAudit > 0 {
		if schema.groupByField != nil {
			if hasNonDegenerateClusters(clusters) {
				limit := min(topClusterAudit, len(clusters))
				topAuditList = clusters[:limit]
			}
		} else if schema.weightField != nil {
			for _, c := range clusters {
				if c.hasWeight && c.peakWindowWeight > 1 {
					topAuditList = append(topAuditList, c)
					if len(topAuditList) >= topClusterAudit {
						break
					}
				}
			}
		}
	}

	stage1Cap := int64(defaultReduceStage1Cap)
	if s.chunkBudget > 0 && s.chunkBudget < stage1Cap {
		stage1Cap = s.chunkBudget
	}
	stage1Overhead := int64(reduceEnvelopeMarginTokens) +
		estimateEncodedTextTokens(prompt) +
		estimateEncodedTextTokens(buildReduceStage1Instructions()) +
		estimateEncodedTextTokens(reduceStage1OutputSchema)
	stage1Budget := min(stage1Cap, analysisInputBudget(resolvedModel, stage1Overhead, stage1Cap))

	stage2Overhead := int64(reduceEnvelopeMarginTokens) +
		estimateEncodedTextTokens(prompt) +
		estimateEncodedTextTokens(buildReduceConsolidateInstructions(false, weightFieldName)) +
		estimateEncodedTextTokens(reduceConsolidateOutputSchema)
	stage2Budget := analysisInputBudget(resolvedModel, stage2Overhead, defaultReduceStage2Fallback)

	batches, truncatedRows, truncatedSet := packReduceBatches(clusters, stage1Budget)

	plannedUnits := len(batches)
	if len(batches) > 1 {
		plannedUnits++
	}
	if plannedUnits > maxMapWorkUnits {
		return ReduceOutput{}, errors.ErrInvalidArgument.Newf(
			"analyze.reduce requires %d work units (limit %d); narrow rows using filter",
			plannedUnits, maxMapWorkUnits,
		)
	}
	workBudget := newWorkUnitBudget(plannedUnits, maxMapWorkUnits)

	var (
		usageMu          sync.Mutex
		totalUsage       *llm.Usage
		strictDowngraded atomic.Bool
	)
	recordUsage := func(u *llm.Usage) {
		if u == nil {
			return
		}
		usageMu.Lock()
		totalUsage = addLLMUsage(totalUsage, u)
		usageMu.Unlock()
	}

	flow := workflow.FlowFrom(ctx)
	parentID := parentTraceID(ctx)
	progress := newReduceStageProgress(ctx, flow, int64(plannedUnits))

	var (
		failedBatches       int
		failedRowCount      int
		emptyBatches        int
		candidatesCondensed int
		candidatesDropped   int
		treeLevels          = 1
		candidates          []reduceCandidate
	)

	if len(batches) > 1 {
		stage1Results := s.runReduceStage1(
			ctx, flow, progress, parentID, tablePath, prompt, resolvedModel,
			batches, workBudget, &strictDowngraded, recordUsage,
		)
		nextSourceOrder := 0
		for _, res := range stage1Results {
			failedBatches += res.failedBatches
			failedRowCount += res.failedRowCount
			emptyBatches += res.emptyBatches
			for _, cand := range res.candidates {
				cand.weightFieldName = weightFieldName
				cand.peakWindowWeight, cand.hasWeight = maxClusterWeightForRows(cand.rowRefs, rowByHandle, clusters)
				cand.sourceOrder = nextSourceOrder
				nextSourceOrder++
				candidates = append(candidates, cand)
			}
		}
		assignCandidateHandles(candidates)

		presentedForAudit := collectPresentedRowsFromCandidates(candidates, rowByHandle)
		auditTokens := estimateEncodedTextTokens(boundedTopAuditBlock(topAuditList, presentedForAudit, stage2Budget, weightFieldName))
		if len(candidates) > 0 && estimateCandidatesTokens(candidates)+auditTokens > stage2Budget {
			treeLevels = 2
			merged, mergeCondensed, mergeDropped := s.runReduceStage2Merge(
				ctx, flow, progress, parentID, tablePath, prompt, resolvedModel,
				candidates, stage2Budget, rowByHandle, clusters, weightFieldName, workBudget, &strictDowngraded, recordUsage,
			)
			candidates = merged
			candidatesCondensed += mergeCondensed
			candidatesDropped += mergeDropped
			assignCandidateHandles(candidates)
			presentedForAudit = collectPresentedRowsFromCandidates(candidates, rowByHandle)
			auditTokens = estimateEncodedTextTokens(boundedTopAuditBlock(topAuditList, presentedForAudit, stage2Budget, weightFieldName))
		}

		if len(candidates) > 0 && estimateCandidatesTokens(candidates)+auditTokens > stage2Budget {
			before := len(candidates)
			candBudget := max(int64(256), stage2Budget-auditTokens)
			candidates = pruneCandidatesByPoolAndWeight(candidates, candBudget)
			candidatesDropped += before - len(candidates)
			assignCandidateHandles(candidates)
		}
	}

	candByHandle := make(map[string]reduceCandidate, len(candidates))
	for _, c := range candidates {
		candByHandle[c.handle] = c
	}

	var presentedRows map[string]*reduceRow
	if len(batches) == 1 {
		presentedRows = make(map[string]*reduceRow, len(batches[0].rows))
		for _, r := range batches[0].rows {
			presentedRows[r.handle] = r
		}
	} else {
		presentedRows = collectPresentedRowsFromCandidates(candidates, rowByHandle)
	}

	hasValidInput := (len(batches) == 1 && len(batches[0].rows) > 0) || len(candidates) > 0
	var (
		omittedReasons    = map[string]string{}
		consolidated      = true
		finalEvents       []model.AnalyzeReduceEvent
		citedRowSet       map[string]bool
		coveredClusterSet map[string]bool
	)

	if !hasValidInput {
		consolidated = false
		citedRowSet = map[string]bool{}
		coveredClusterSet = map[string]bool{}
		progress.advance(1)
	} else {
		runConsolidate := func(targetMaxEvents int) (reduceConsolidateRaw, []model.AnalyzeReduceEvent, map[string]bool, map[string]bool, error) {
			auditBlock := boundedTopAuditBlock(topAuditList, presentedRows, stage2Budget, weightFieldName)
			instructions := buildReduceConsolidateInstructions(len(batches) == 1, weightFieldName)
			var userBody string
			if len(batches) == 1 {
				fitFastPathBatchToBudget(
					resolvedModel, instructions, prompt, targetMaxEvents,
					&batches[0], auditBlock, stage2Budget, &truncatedRows, truncatedSet,
				)
				userBody = buildReduceFastPathConsolidatePrompt(prompt, targetMaxEvents, batches[0], auditBlock)
			} else {
				userBody = buildReduceConsolidatePrompt(prompt, targetMaxEvents, candidates, auditBlock)
			}
			var (
				parsed  reduceConsolidateRaw
				evs     []model.AnalyzeReduceEvent
				cited   map[string]bool
				covered map[string]bool
			)
			stepFn := func(stepCtx context.Context) error {
				raw, u, callErr := s.callReduceStructuredLLM(
					stepCtx, resolvedModel, instructions, userBody,
					jsontext.Value(reduceConsolidateOutputSchema), reduceConsolidateCompiledSchema,
					2, workBudget, &strictDowngraded,
				)
				recordUsage(u)
				if callErr != nil {
					return callErr
				}
				if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
					return llm.ErrOutputSchema.Wrap(err, "failed to decode consolidate response")
				}
				evs, cited, covered = materializeEventsWithAudit(
					parsed, candByHandle, presentedRows, clusters, targetMaxEvents,
				)
				if len(evs) == 0 {
					return llm.ErrOutputSchema.New("consolidate returned zero grounded events citing presented handles")
				}
				return nil
			}
			if flow != nil {
				err := runReduceFlowStep(ctx, flow, "analyze.reduce/consolidate", reduceStepInput{
					ParentID: parentID,
					Phase:    "consolidate",
					RowCount: len(rawRows),
					Table:    tablePath,
				}, func(stepCtx context.Context) (reduceStepOutput, error) {
					err := stepFn(stepCtx)
					if err != nil {
						return reduceStepOutput{Status: "failed", Error: formatChunkError(err)}, err
					}
					return reduceStepOutput{Status: "ok", Events: len(evs)}, nil
				})
				return parsed, evs, cited, covered, err
			}
			err := stepFn(ctx)
			return parsed, evs, cited, covered, err
		}

		consolidateParsed, evs, cited, covered, consolidateErr := runConsolidate(effectiveMaxEvents)
		if consolidateErr != nil && ctx.Err() == nil && workBudget.TryReserve(1) {
			effectiveMaxEvents = max(minReduceMaxEvents, effectiveMaxEvents/2)
			consolidateParsed, evs, cited, covered, consolidateErr = runConsolidate(effectiveMaxEvents)
		}
		progress.advance(1)

		if consolidateErr == nil {
			for _, om := range consolidateParsed.OmittedTopClusters {
				ref := strings.TrimSpace(om.ClusterRef)
				reason := strings.TrimSpace(scrubMorningMessageURIs(om.Reason))
				if ref != "" && reason != "" {
					if _, exists := omittedReasons[ref]; !exists {
						omittedReasons[ref] = reason
					}
				}
			}
			finalEvents, citedRowSet, coveredClusterSet = evs, cited, covered
		} else {
			consolidated = false
			finalEvents, citedRowSet, coveredClusterSet = buildDeterministicFallbackEventsWithAudit(
				candidates, clusters, rowByHandle, effectiveMaxEvents,
			)
		}
	}

	if finalEvents == nil {
		finalEvents = []model.AnalyzeReduceEvent{}
	}

	omitted := make([]model.AnalyzeReduceOmittedCluster, 0, len(topAuditList))
	topCovered := 0
	topOmitted := 0
	for _, c := range topAuditList {
		if coveredClusterSet[c.handle] {
			topCovered++
			continue
		}
		topOmitted++
		reason := omittedReasons[c.handle]
		if reason == "" {
			reason = defaultOmittedReason
		}
		peak := 0
		if c.hasWeight {
			peak = c.peakWindowWeight
		}
		clusterKey := c.clusterKey
		if schema.groupByField == nil {
			clusterKey = ""
		}
		omitted = append(omitted, model.AnalyzeReduceOmittedCluster{
			ClusterKey:       clusterKey,
			SampleTitle:      c.sampleTitle,
			PeakWindowWeight: peak,
			RowCount:         len(c.rows),
			AnchorURI:        c.anchorURI,
			Reason:           reason,
		})
	}

	complete := failedBatches == 0 && emptyBatches == 0 && truncatedRows == 0 && candidatesDropped == 0 && consolidated

	if collector := model.RunCollectorFrom(ctx); collector != nil && totalUsage != nil {
		collector.AddUsage(totalUsage)
	}

	return ReduceOutput{
		Coverage: model.AnalyzeReduceCoverage{
			TotalRows:           len(rawRows),
			RowsRead:            len(rawRows),
			RowsCited:           len(citedRowSet),
			BatchCount:          len(batches),
			FailedBatches:       failedBatches,
			FailedRowCount:      failedRowCount,
			EmptyBatches:        emptyBatches,
			TruncatedRows:       truncatedRows,
			CandidatesCondensed: candidatesCondensed,
			CandidatesDropped:   candidatesDropped,
			TreeLevels:          treeLevels,
			EffectiveMaxEvents:  effectiveMaxEvents,
			TotalClusters:       len(clusters),
			TopClustersAudited:  len(topAuditList),
			TopClustersCovered:  topCovered,
			TopClustersOmitted:  topOmitted,
			Consolidated:        consolidated,
			Complete:            complete,
		},
		Table:              tablePath,
		Events:             finalEvents,
		OmittedTopClusters: omitted,
		Usage:              totalUsage,
	}, nil
}

type reduceStageProgress struct {
	flow      *workflow.Flow
	ctx       context.Context
	mu        sync.Mutex
	completed int64
	total     int64
}

func newReduceStageProgress(ctx context.Context, flow *workflow.Flow, initialTotal int64) *reduceStageProgress {
	p := &reduceStageProgress{
		flow:  flow,
		ctx:   context.WithoutCancel(ctx),
		total: initialTotal,
	}
	if flow != nil && initialTotal > 0 {
		_ = flow.SetStage(p.ctx, "analyze.reduce", 0, initialTotal)
	}
	return p
}

func (p *reduceStageProgress) addTotal(delta int64) {
	if p == nil || p.flow == nil || delta <= 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.total += delta
	_ = p.flow.SetStage(p.ctx, "analyze.reduce", p.completed, p.total)
}

func (p *reduceStageProgress) advance(delta int64) {
	if p == nil || p.flow == nil || delta <= 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.completed = min(p.completed+delta, p.total)
	_ = p.flow.SetStage(p.ctx, "analyze.reduce", p.completed, p.total)
}

func formatReduceWeightAttr(weightFieldName string, weight int) string {
	if weightFieldName != "" {
		return fmt.Sprintf("weight(%s)=%d", weightFieldName, weight)
	}
	return fmt.Sprintf("peakWindowWeight=%d", weight)
}

func collectPresentedRowsFromCandidates(candidates []reduceCandidate, rowByHandle map[string]*reduceRow) map[string]*reduceRow {
	out := make(map[string]*reduceRow, len(candidates))
	for _, c := range candidates {
		for _, rh := range c.rowRefs {
			if r, ok := rowByHandle[rh]; ok {
				out[rh] = r
			}
		}
	}
	return out
}

func boundedTopAuditBlock(topAuditList []*reduceCluster, presentedRows map[string]*reduceRow, stage2Budget int64, weightFieldName string) string {
	block := renderTopAuditList(topAuditList, presentedRows, weightFieldName)
	maxAuditTokens := max(int64(256), stage2Budget/3)
	if estimateEncodedTextTokens(block) <= maxAuditTokens {
		return block
	}
	var sb strings.Builder
	if weightFieldName != "" {
		fmt.Fprintf(&sb, "TOP_CLUSTERS_TO_AUDIT (weightField: %s):\n", weightFieldName)
	} else {
		sb.WriteString("TOP_CLUSTERS_TO_AUDIT:\n")
	}
	for _, c := range topAuditList {
		line := renderSingleAuditLine(c, presentedRows, 48)
		if estimateEncodedTextTokens(sb.String()+line) > maxAuditTokens {
			break
		}
		sb.WriteString(line)
	}
	return sb.String()
}

func fitFastPathBatchToBudget(
	resolved llm.ResolvedModel,
	instructions string,
	prompt string,
	targetMaxEvents int,
	batch *reduceBatch,
	auditBlock string,
	stage2Budget int64,
	truncatedRows *int,
	truncatedSet map[string]bool,
) {
	if batch == nil || len(batch.rows) == 0 {
		return
	}
	for range 16 {
		userBody := buildReduceFastPathConsolidatePrompt(prompt, targetMaxEvents, *batch, auditBlock)
		var excess int64
		if resolved.Info.ContextWindow > 0 {
			req := llm.Request{
				Model:        resolved,
				Instructions: instructions,
				Messages:     []llm.Message{llm.UserMessage(userBody, nil)},
				OutputSchema: jsontext.Value(reduceConsolidateOutputSchema),
				Strict:       true,
				DisableTools: true,
			}
			if used, limit, err := req.InputBudget(); err == nil && used > limit {
				excess = used - limit + 128
			}
		}
		if excess == 0 {
			if bodyTok := estimateEncodedTextTokens(userBody); bodyTok > stage2Budget {
				excess = bodyTok - stage2Budget + 64
			}
		}
		if excess <= 0 {
			return
		}
		var longestRow *reduceRow
		var longestTok int64
		for _, r := range batch.rows {
			if tok := estimateEncodedTextTokens(renderReduceRowLine(r)); tok > longestTok {
				longestTok = tok
				longestRow = r
			}
		}
		if longestRow == nil || longestTok <= 32 {
			return
		}
		targetTok := max(int64(32), longestTok-excess)
		if truncateRowToBudget(longestRow, targetTok) && !truncatedSet[longestRow.handle] {
			truncatedSet[longestRow.handle] = true
			*truncatedRows++
		}
	}
}

func (s *Service) loadReduceSchemaAndRows(ctx context.Context, tablePath string, in ReduceInput) (*reduceSchemaInfo, []model.TableRowValue, error) {
	target, err := json.Marshal(tablePath)
	if err != nil {
		return nil, nil, err
	}

	for attempt := range 2 {
		schema, err := s.loadReduceSchema(ctx, target, tablePath, in.GroupByField, in.WeightField)
		if err != nil {
			if attempt == 0 && isCursorStaleErr(err) {
				continue
			}
			return nil, nil, err
		}
		rows, err := s.readAllReduceRows(ctx, target, in.Filter)
		if err != nil {
			if attempt == 0 && isCursorStaleErr(err) {
				continue
			}
			if isCursorStaleErr(err) {
				return nil, nil, errors.ErrConflict.Wrap(err, "table changed repeatedly during analyze.reduce read; retry")
			}
			return nil, nil, err
		}
		return schema, rows, nil
	}
	return nil, nil, errors.ErrConflict.New("table changed repeatedly during analyze.reduce read; retry")
}

func isCursorStaleErr(err error) bool {
	if err == nil {
		return false
	}
	we, ok := errors.AsType[*model.WorkspaceError](err)
	return ok && we.Code == "cursor_stale"
}

func (s *Service) loadReduceSchema(ctx context.Context, target jsontext.Value, tablePath, groupByName, weightName string) (*reduceSchemaInfo, error) {
	var orderedIDs []base.WorkspaceFieldID
	fieldByID := map[base.WorkspaceFieldID]*model.TableFieldInfo{}
	optionSeenByField := map[base.WorkspaceFieldID]map[base.WorkspaceOptionID]bool{}

	cursor := ""
	seenCursors := map[string]bool{}
	schemaCompleted := false
	for range maxReduceSchemaPages {
		args := map[string]any{}
		if cursor != "" {
			args["cursor"] = cursor
		}
		rawArgs, _ := json.Marshal(args)
		page, err := s.workspace.TableSchema(ctx, target, rawArgs)
		if err != nil {
			return nil, err
		}
		for i := range page.Fields {
			f := page.Fields[i]
			existing, exists := fieldByID[f.ID]
			if !exists {
				cp := f
				cp.Config.Options = slices.Clone(f.Config.Options)
				fieldByID[f.ID] = &cp
				orderedIDs = append(orderedIDs, f.ID)
				seenOpts := make(map[base.WorkspaceOptionID]bool, len(cp.Config.Options))
				for _, opt := range cp.Config.Options {
					seenOpts[opt.ID] = true
				}
				optionSeenByField[f.ID] = seenOpts
				continue
			}
			seenOpts := optionSeenByField[f.ID]
			for _, opt := range f.Config.Options {
				if !seenOpts[opt.ID] {
					seenOpts[opt.ID] = true
					existing.Config.Options = append(existing.Config.Options, opt)
				}
			}
			existing.OptionsPage = f.OptionsPage
		}
		if page.Complete || page.NextCursor == "" {
			schemaCompleted = page.Complete || page.NextCursor == ""
			break
		}
		if seenCursors[page.NextCursor] {
			return nil, errors.ErrInternal.Newf("table %s schema pagination repeated cursor before completion", tablePath)
		}
		seenCursors[page.NextCursor] = true
		cursor = page.NextCursor
	}
	if !schemaCompleted {
		return nil, errors.ErrInternal.Newf("table %s schema pagination did not complete within %d pages", tablePath, maxReduceSchemaPages)
	}

	for _, id := range orderedIDs {
		f := fieldByID[id]
		if f.OptionsPage != nil && !f.OptionsPage.Complete && len(f.Config.Options) < f.OptionsPage.Total {
			rawArgs, _ := json.Marshal(map[string]any{
				"fields": []string{f.Name},
				"full":   true,
			})
			fullPage, err := s.workspace.TableSchema(ctx, target, rawArgs)
			if err == nil && len(fullPage.Fields) > 0 {
				seenOpts := optionSeenByField[id]
				for _, opt := range fullPage.Fields[0].Config.Options {
					if !seenOpts[opt.ID] {
						seenOpts[opt.ID] = true
						f.Config.Options = append(f.Config.Options, opt)
					}
				}
			}
		}
	}

	fields := make([]model.TableFieldInfo, 0, len(orderedIDs))
	optionNames := make(map[base.WorkspaceFieldID]map[string]string)
	byExact := make(map[string]*model.TableFieldInfo, len(orderedIDs))
	byLower := make(map[string]*model.TableFieldInfo, len(orderedIDs))

	for _, id := range orderedIDs {
		f := *fieldByID[id]
		fields = append(fields, f)
	}
	for i := range fields {
		f := &fields[i]
		byExact[f.Name] = f
		byLower[strings.ToLower(f.Name)] = f
		if len(f.Config.Options) > 0 {
			m := make(map[string]string, len(f.Config.Options))
			for _, opt := range f.Config.Options {
				m[string(opt.ID)] = opt.Name
			}
			optionNames[f.ID] = m
		}
	}

	resolveField := func(name string) *model.TableFieldInfo {
		trimmed := strings.TrimSpace(name)
		if trimmed == "" {
			return nil
		}
		if f, ok := byExact[trimmed]; ok {
			return f
		}
		return byLower[strings.ToLower(trimmed)]
	}

	var groupByField *model.TableFieldInfo
	if strings.TrimSpace(groupByName) != "" {
		groupByField = resolveField(groupByName)
		if groupByField == nil {
			return nil, errors.ErrInvalidArgument.Newf("groupByField %q does not exist in table %s", groupByName, tablePath)
		}
	}

	var weightField *model.TableFieldInfo
	if strings.TrimSpace(weightName) != "" {
		weightField = resolveField(weightName)
		if weightField == nil {
			return nil, errors.ErrInvalidArgument.Newf("weightField %q does not exist in table %s", weightName, tablePath)
		}
		if weightField.Kind != "number" {
			return nil, errors.ErrInvalidArgument.Newf("weightField %q must have kind \"number\" (got %q)", weightName, weightField.Kind)
		}
	}

	info := &reduceSchemaInfo{
		target:            target,
		tablePath:         tablePath,
		fields:            fields,
		optionNames:       optionNames,
		groupByField:      groupByField,
		weightField:       weightField,
		messageFieldIDSet: make(map[base.WorkspaceFieldID]bool),
	}

	for i := range fields {
		if fields[i].Primary {
			info.primaryField = &fields[i]
			break
		}
	}
	if info.primaryField == nil {
		for i := range fields {
			if fields[i].Kind == "text" {
				info.primaryField = &fields[i]
				break
			}
		}
	}
	if info.primaryField == nil && len(fields) > 0 {
		info.primaryField = &fields[0]
	}

	var candidateMsgFields []*model.TableFieldInfo
	for i := range fields {
		f := &fields[i]
		if f.Kind == "date" {
			info.dateFields = append(info.dateFields, *f)
		}
		if f.Kind == "message" {
			info.messageFieldIDSet[f.ID] = true
			if groupByField != nil && f.ID == groupByField.ID {
				continue
			}
			candidateMsgFields = append(candidateMsgFields, f)
		}
	}

	for _, f := range candidateMsgFields {
		if !f.Config.Multiple && strings.EqualFold(f.Name, "message") {
			info.primaryMsgField = f
			break
		}
	}
	if info.primaryMsgField == nil {
		for _, f := range candidateMsgFields {
			if !f.Config.Multiple {
				info.primaryMsgField = f
				break
			}
		}
	}
	if info.primaryMsgField == nil && len(candidateMsgFields) > 0 {
		info.primaryMsgField = candidateMsgFields[0]
	}
	for _, f := range candidateMsgFields {
		if info.primaryMsgField != nil && f.ID == info.primaryMsgField.ID {
			continue
		}
		info.extraMsgFields = append(info.extraMsgFields, *f)
	}

	for i := range fields {
		f := fields[i]
		if info.primaryField != nil && f.ID == info.primaryField.ID {
			continue
		}
		if groupByField != nil && f.ID == groupByField.ID {
			continue
		}
		if weightField != nil && f.ID == weightField.ID {
			continue
		}
		if f.Kind == "message" {
			continue
		}
		info.renderFields = append(info.renderFields, f)
	}

	return info, nil
}

func (s *Service) readAllReduceRows(ctx context.Context, target, filter jsontext.Value) ([]model.TableRowValue, error) {
	seenRowIDs := make(map[base.WorkspaceRowID]bool)
	rows := make([]model.TableRowValue, 0, 256)
	after := ""
	seenCursors := map[string]bool{}

	for {
		req := map[string]any{
			"keys":        "id",
			"compact":     false,
			"refs":        false,
			"previewText": true,
			"limit":       reduceRowPageLimit,
		}
		if len(filter) > 0 && filter.Kind() != 'n' {
			req["filter"] = filter
		}
		if after != "" {
			req["after"] = after
		}
		rawReq, err := json.Marshal(req)
		if err != nil {
			return nil, err
		}
		page, err := s.workspace.Rows(ctx, target, rawReq)
		if err != nil {
			return nil, err
		}
		for _, item := range page.Items {
			if item.RowID != "" {
				if seenRowIDs[item.RowID] {
					continue
				}
				seenRowIDs[item.RowID] = true
			}
			rows = append(rows, item)
			if len(rows) > maxReduceRows {
				return nil, errors.ErrInvalidArgument.Newf(
					"table exceeds analyze.reduce maximum of %d rows; narrow scope with filter",
					maxReduceRows,
				)
			}
		}
		if !page.Pagination.HasMoreAfter || page.Pagination.AfterCursor == "" || seenCursors[page.Pagination.AfterCursor] {
			break
		}
		seenCursors[page.Pagination.AfterCursor] = true
		after = page.Pagination.AfterCursor
	}
	return rows, nil
}

func buildReduceClusters(schema *reduceSchemaInfo, rawRows []model.TableRowValue) ([]*reduceCluster, map[string]*reduceRow) {
	rows := make([]*reduceRow, 0, len(rawRows))
	for _, raw := range rawRows {
		r := extractReduceRow(schema, raw)
		rows = append(rows, r)
	}

	initialOrder := make([]string, 0, len(rows))
	initialMap := make(map[string][]*reduceRow)
	for _, r := range rows {
		if _, exists := initialMap[r.groupKey]; !exists {
			initialOrder = append(initialOrder, r.groupKey)
		}
		initialMap[r.groupKey] = append(initialMap[r.groupKey], r)
	}
	slices.Sort(initialOrder)

	type initGroup struct {
		key          string
		rows         []*reduceRow
		earliestDate string
	}
	groups := make([]initGroup, len(initialOrder))
	keyToIdx := make(map[string]int, len(initialOrder))
	for i, k := range initialOrder {
		grpRows := initialMap[k]
		earliest := ""
		for _, r := range grpRows {
			if r.earliestDate != "" && (earliest == "" || r.earliestDate < earliest) {
				earliest = r.earliestDate
			}
		}
		groups[i] = initGroup{key: k, rows: grpRows, earliestDate: earliest}
		if !strings.HasPrefix(k, "row:") {
			keyToIdx[k] = i
		}
	}

	parent := make([]int, len(groups))
	for i := range parent {
		parent[i] = i
	}
	find := func(x int) int {
		for parent[x] != x {
			parent[x] = parent[parent[x]]
			x = parent[x]
		}
		return x
	}
	union := func(a, b int) {
		ra, rb := find(a), find(b)
		if ra != rb {
			if ra < rb {
				parent[rb] = ra
			} else {
				parent[ra] = rb
			}
		}
	}

	if schema.groupByField != nil && schema.groupByField.Kind == "message" {
		for b, grp := range groups {
			for _, r := range grp.rows {
				for _, u := range r.evidenceURIs {
					if a, ok := keyToIdx[u]; ok && a != b {
						union(a, b)
					}
				}
			}
		}
	}

	compMembers := make(map[int][]int)
	for i := range groups {
		root := find(i)
		compMembers[root] = append(compMembers[root], i)
	}

	showGroupLabel := schema.groupByField != nil && schema.groupByField.Kind != "message"
	groupFieldName := ""
	if showGroupLabel {
		groupFieldName = schema.groupByField.Name
	}
	weightFieldName := ""
	if schema.weightField != nil {
		weightFieldName = schema.weightField.Name
	}

	clusters := make([]*reduceCluster, 0, len(compMembers))
	for _, memberIdxs := range compMembers {
		bestIdx := memberIdxs[0]
		for _, idx := range memberIdxs[1:] {
			if compareDatesNonEmptyFirst(groups[idx].earliestDate, groups[bestIdx].earliestDate) < 0 ||
				(groups[idx].earliestDate == groups[bestIdx].earliestDate && groups[idx].key < groups[bestIdx].key) {
				bestIdx = idx
			}
		}
		var mergedRows []*reduceRow
		for _, idx := range memberIdxs {
			mergedRows = append(mergedRows, groups[idx].rows...)
		}
		slices.SortFunc(mergedRows, func(a, b *reduceRow) int {
			if c := compareDatesNonEmptyFirst(a.earliestDate, b.earliestDate); c != 0 {
				return c
			}
			return strings.Compare(a.rowID, b.rowID)
		})

		hasWeight := false
		peakWeight := 0
		earliest := ""
		latest := ""
		anchorURI := ""
		for _, r := range mergedRows {
			if r.hasWeight {
				if !hasWeight || r.weight > peakWeight {
					peakWeight = r.weight
					hasWeight = true
				}
			}
			if r.earliestDate != "" {
				if earliest == "" || r.earliestDate < earliest {
					earliest = r.earliestDate
				}
				if latest == "" || r.earliestDate > latest {
					latest = r.earliestDate
				}
			}
			if anchorURI == "" && r.anchorURI != "" {
				anchorURI = r.anchorURI
			}
		}
		sampleTitle := ""
		if len(mergedRows) > 0 {
			sampleTitle = TruncateText(scrubMorningMessageURIs(mergedRows[0].title), maxReduceSampleTitleRunes)
		}
		canonicalKey := groups[bestIdx].key
		groupLabel := ""
		if showGroupLabel && !strings.HasPrefix(canonicalKey, "row:") {
			groupLabel = TruncateText(formatReduceGroupLabel(schema.groupByField, canonicalKey), maxReduceSampleTitleRunes)
		}
		clusters = append(clusters, &reduceCluster{
			clusterKey:       canonicalKey,
			groupFieldName:   groupFieldName,
			groupLabel:       groupLabel,
			weightFieldName:  weightFieldName,
			rows:             mergedRows,
			hasWeight:        hasWeight,
			peakWindowWeight: peakWeight,
			earliestDate:     earliest,
			latestDate:       latest,
			sampleTitle:      sampleTitle,
			anchorURI:        anchorURI,
		})
	}

	slices.SortFunc(clusters, func(a, b *reduceCluster) int {
		if a.hasWeight != b.hasWeight {
			if a.hasWeight {
				return -1
			}
			return 1
		}
		if a.hasWeight {
			if c := cmp.Compare(b.peakWindowWeight, a.peakWindowWeight); c != 0 {
				return c
			}
		}
		if c := cmp.Compare(len(b.rows), len(a.rows)); c != 0 {
			return c
		}
		if c := compareDatesNonEmptyFirst(a.earliestDate, b.earliestDate); c != 0 {
			return c
		}
		return strings.Compare(a.clusterKey, b.clusterKey)
	})

	rowByHandle := make(map[string]*reduceRow, len(rows))
	rowSeq := 1
	for ci, c := range clusters {
		c.handle = fmt.Sprintf("C%d", ci+1)
		for _, r := range c.rows {
			r.handle = fmt.Sprintf("R%d", rowSeq)
			r.clusterIdx = ci
			rowByHandle[r.handle] = r
			rowSeq++
		}
	}
	return clusters, rowByHandle
}

func compareDatesNonEmptyFirst(a, b string) int {
	if a == b {
		return 0
	}
	if a == "" {
		return 1
	}
	if b == "" {
		return -1
	}
	return strings.Compare(a, b)
}

func hasNonDegenerateClusters(clusters []*reduceCluster) bool {
	for _, c := range clusters {
		if len(c.rows) > 1 || (c.hasWeight && c.peakWindowWeight > 1) {
			return true
		}
	}
	return false
}

func extractReduceRow(schema *reduceSchemaInfo, raw model.TableRowValue) *reduceRow {
	rowID := string(raw.RowID)
	r := &reduceRow{
		rowID:    rowID,
		groupKey: "row:" + rowID,
	}

	if schema.primaryField != nil {
		if val, ok := raw.Values[string(schema.primaryField.ID)]; ok {
			r.title = renderReduceCellValue(schema, *schema.primaryField, val)
		}
	}
	if r.title == "" {
		for _, f := range schema.fields {
			if f.Kind != "text" || (schema.primaryField != nil && f.ID == schema.primaryField.ID) {
				continue
			}
			if val, ok := raw.Values[string(f.ID)]; ok {
				if txt := renderReduceCellValue(schema, f, val); txt != "" {
					r.title = txt
					break
				}
			}
		}
	}
	if r.title == "" {
		r.title = rowID
	}

	for _, df := range schema.dateFields {
		if val, ok := raw.Values[string(df.ID)]; ok {
			if d := normalizeReduceDate(val); d != "" {
				if r.earliestDate == "" || d < r.earliestDate {
					r.earliestDate = d
				}
			}
		}
	}

	if schema.groupByField != nil {
		if val, ok := raw.Values[string(schema.groupByField.ID)]; ok {
			gk := extractGroupKeyValue(schema, *schema.groupByField, val)
			if gk != "" {
				r.groupKey = gk
			}
		}
	}

	if schema.weightField != nil {
		if val, ok := raw.Values[string(schema.weightField.ID)]; ok {
			r.weight, r.hasWeight = extractWeightValue(val)
		}
	}

	seenEvidence := map[string]bool{}
	appendMsgURIs := func(f model.TableFieldInfo, isPrimary bool) {
		val, ok := raw.Values[string(f.ID)]
		if !ok {
			return
		}
		for _, item := range DecodeStringOrSlice(val) {
			trimmed := strings.TrimSpace(item)
			if trimmed == "" || seenEvidence[trimmed] {
				continue
			}
			if _, err := uri.ParseMessageURI(trimmed); err != nil {
				continue
			}
			seenEvidence[trimmed] = true
			r.evidenceURIs = append(r.evidenceURIs, trimmed)
			if isPrimary && r.anchorURI == "" {
				r.anchorURI = trimmed
			}
		}
	}
	if schema.primaryMsgField != nil {
		appendMsgURIs(*schema.primaryMsgField, true)
	}
	for _, ef := range schema.extraMsgFields {
		appendMsgURIs(ef, false)
	}
	if r.anchorURI == "" && len(r.evidenceURIs) > 0 {
		r.anchorURI = r.evidenceURIs[0]
	}

	for _, f := range schema.renderFields {
		val, ok := raw.Values[string(f.ID)]
		if !ok || len(val) == 0 || val.Kind() == 'n' {
			continue
		}
		rendered := renderReduceCellValue(schema, f, val)
		if rendered != "" {
			r.fields = append(r.fields, reduceRowField{name: f.Name, text: rendered})
		}
	}

	return r
}

func normalizeReduceDate(val jsontext.Value) string {
	if len(val) == 0 || val.Kind() == 'n' {
		return ""
	}
	var s string
	if json.Unmarshal(val, &s) != nil {
		return ""
	}
	s = strings.TrimSpace(s)
	if len(s) >= 10 && s[4] == '-' && s[7] == '-' {
		return s[:10]
	}
	return s
}

func extractGroupKeyValue(schema *reduceSchemaInfo, f model.TableFieldInfo, val jsontext.Value) string {
	if len(val) == 0 || val.Kind() == 'n' {
		return ""
	}
	if f.Kind == "select" || f.Kind == "multiSelect" {
		items := DecodeStringOrSlice(val)
		if len(items) == 0 {
			return ""
		}
		optMap := schema.optionNames[f.ID]
		if name, ok := optMap[items[0]]; ok && strings.TrimSpace(name) != "" {
			return strings.TrimSpace(name)
		}
		return strings.TrimSpace(items[0])
	}
	switch val.Kind() {
	case '"':
		var s string
		if json.Unmarshal(val, &s) != nil {
			return ""
		}
		return strings.TrimSpace(s)
	case '[':
		var list []string
		if json.Unmarshal(val, &list) == nil {
			for _, item := range list {
				if t := strings.TrimSpace(item); t != "" {
					return t
				}
			}
		}
		return ""
	case '0':
		var n float64
		if json.Unmarshal(val, &n) == nil && !math.IsNaN(n) && !math.IsInf(n, 0) {
			if n == math.Trunc(n) {
				return strconv.FormatInt(int64(n), 10)
			}
			return strconv.FormatFloat(n, 'f', -1, 64)
		}
		return ""
	case 't':
		return "true"
	case 'f':
		return "false"
	default:
		return ""
	}
}

func extractWeightValue(val jsontext.Value) (int, bool) {
	if len(val) == 0 || val.Kind() == 'n' {
		return 0, false
	}
	var n float64
	if json.Unmarshal(val, &n) == nil {
		if math.IsNaN(n) || math.IsInf(n, 0) {
			return 0, false
		}
		return int(math.Round(n)), true
	}
	var s string
	if json.Unmarshal(val, &s) == nil {
		if f, err := strconv.ParseFloat(strings.TrimSpace(s), 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
			return int(math.Round(f)), true
		}
	}
	return 0, false
}

func renderReduceCellValue(schema *reduceSchemaInfo, f model.TableFieldInfo, val jsontext.Value) string {
	if len(val) == 0 || val.Kind() == 'n' {
		return ""
	}
	switch f.Kind {
	case "select", "multiSelect":
		items := DecodeStringOrSlice(val)
		if len(items) == 0 {
			return ""
		}
		optMap := schema.optionNames[f.ID]
		out := make([]string, 0, len(items))
		for _, id := range items {
			if name, ok := optMap[id]; ok && name != "" {
				out = append(out, scrubMorningMessageURIs(name))
			} else if !strings.HasPrefix(id, "opt_") {
				out = append(out, scrubMorningMessageURIs(id))
			}
		}
		return strings.Join(out, ", ")
	case "identity":
		items := DecodeStringOrSlice(val)
		if len(items) == 0 {
			return ""
		}
		out := make([]string, 0, len(items))
		for _, rawURI := range items {
			if ref, err := uri.ParseIdentityURI(strings.TrimSpace(rawURI)); err == nil && ref.SourceID != "" {
				out = append(out, ref.SourceID)
			} else {
				trimmed := strings.TrimSpace(rawURI)
				if !strings.HasPrefix(trimmed, "morning://") && trimmed != "" {
					out = append(out, trimmed)
				}
			}
		}
		return strings.Join(out, ", ")
	case "session":
		items := DecodeStringOrSlice(val)
		if len(items) == 0 {
			return ""
		}
		out := make([]string, 0, len(items))
		for _, rawURI := range items {
			trimmed := strings.TrimSpace(rawURI)
			if trimmed == "" {
				continue
			}
			if ref, err := uri.ParseSessionURI(trimmed); err == nil && ref.SessionID != "" {
				out = append(out, ref.SessionID)
			} else if !strings.HasPrefix(trimmed, "morning://") {
				out = append(out, trimmed)
			}
		}
		return strings.Join(out, ", ")
	case "checkbox":
		var b bool
		if json.Unmarshal(val, &b) == nil {
			if b {
				return "true"
			}
			return "false"
		}
		return strings.TrimSpace(string(val))
	case "number":
		var n float64
		if json.Unmarshal(val, &n) == nil {
			if n == math.Trunc(n) {
				return strconv.FormatInt(int64(n), 10)
			}
			return strconv.FormatFloat(n, 'f', -1, 64)
		}
		return strings.TrimSpace(string(val))
	default:
		if items := DecodeStringOrSlice(val); len(items) > 0 {
			cleaned := make([]string, 0, len(items))
			for _, it := range items {
				s := collapseWhitespace(scrubMorningMessageURIs(it))
				if s != "" {
					cleaned = append(cleaned, s)
				}
			}
			return strings.Join(cleaned, "; ")
		}
		rawStr := strings.TrimSpace(string(val))
		if rawStr == "" || rawStr == `""` || rawStr == "null" || rawStr == "[]" || rawStr == "{}" {
			return ""
		}
		return collapseWhitespace(scrubMorningMessageURIs(rawStr))
	}
}

func collapseWhitespace(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	return strings.Join(strings.Fields(s), " ")
}

func renderClusterHeader(c *reduceCluster) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "### %s", c.handle)
	if c.groupLabel != "" {
		if c.groupFieldName != "" {
			fmt.Fprintf(&sb, " [%s: %s]", c.groupFieldName, c.groupLabel)
		} else {
			fmt.Fprintf(&sb, " [%s]", c.groupLabel)
		}
	}
	fmt.Fprintf(&sb, " (rows=%d", len(c.rows))
	if c.hasWeight {
		fmt.Fprintf(&sb, ", %s", formatReduceWeightAttr(c.weightFieldName, c.peakWindowWeight))
	}
	if c.earliestDate != "" {
		if c.latestDate != "" && c.latestDate != c.earliestDate {
			fmt.Fprintf(&sb, ", dates=%s..%s", c.earliestDate, c.latestDate)
		} else {
			fmt.Fprintf(&sb, ", date=%s", c.earliestDate)
		}
	}
	sb.WriteString(")\n")
	return sb.String()
}

func renderReduceRowLine(r *reduceRow) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "- [%s] %s", r.handle, r.title)
	for _, f := range r.fields {
		if f.text != "" {
			fmt.Fprintf(&sb, " | %s: %s", f.name, f.text)
		}
	}
	sb.WriteByte('\n')
	return sb.String()
}

func truncateRowToBudget(r *reduceRow, maxRowTokens int64) bool {
	if maxRowTokens < 32 {
		maxRowTokens = 32
	}
	if estimateEncodedTextTokens(renderReduceRowLine(r)) <= maxRowTokens {
		return false
	}

	getSlot := func(idx int) string {
		if idx < 0 {
			return r.title
		}
		return r.fields[idx].text
	}
	setSlot := func(idx int, val string) {
		if idx < 0 {
			r.title = val
			return
		}
		r.fields[idx].text = val
	}

	for range 64 {
		if estimateEncodedTextTokens(renderReduceRowLine(r)) <= maxRowTokens {
			return true
		}
		longestIdx := -1
		longestLen := utf8.RuneCountInString(r.title)
		for i, f := range r.fields {
			n := utf8.RuneCountInString(f.text)
			if n > longestLen {
				longestLen = n
				longestIdx = i
			}
		}
		if longestLen == 0 {
			return true
		}
		orig := []rune(getSlot(longestIdx))
		setSlot(longestIdx, "")
		if estimateEncodedTextTokens(renderReduceRowLine(r)) >= maxRowTokens {
			continue
		}
		hi := max(sort.Search(len(orig)+1, func(k int) bool {
			if k == 0 {
				setSlot(longestIdx, "")
			} else {
				setSlot(longestIdx, string(orig[:k])+"…")
			}
			return estimateEncodedTextTokens(renderReduceRowLine(r)) > maxRowTokens
		})-1, 0)
		if hi == 0 {
			setSlot(longestIdx, "")
		} else {
			setSlot(longestIdx, string(orig[:hi])+"…")
		}
		return true
	}
	return true
}

func packReduceBatches(clusters []*reduceCluster, stage1Budget int64) ([]reduceBatch, int, map[string]bool) {
	if stage1Budget < 200 {
		stage1Budget = 200
	}
	var batches []reduceBatch
	truncatedRows := 0
	truncatedSet := map[string]bool{}

	var cur reduceBatch
	flush := func() {
		if len(cur.rows) == 0 {
			return
		}
		cur.index = len(batches)
		cur.rowSet = make(map[string]bool, len(cur.rows))
		for _, r := range cur.rows {
			cur.rowSet[r.handle] = true
		}
		batches = append(batches, cur)
		cur = reduceBatch{}
	}

	for _, c := range clusters {
		hdr := renderClusterHeader(c)
		hdrTok := estimateEncodedTextTokens(hdr)
		rowBudget := max(int64(64), stage1Budget-hdrTok)

		rowTokens := make([]int64, len(c.rows))
		totalClusterTok := hdrTok
		for i, r := range c.rows {
			if truncateRowToBudget(r, rowBudget) {
				truncatedRows++
				truncatedSet[r.handle] = true
			}
			rowTokens[i] = estimateEncodedTextTokens(renderReduceRowLine(r))
			totalClusterTok += rowTokens[i]
		}

		if totalClusterTok <= stage1Budget {
			if len(cur.rows) > 0 && cur.tokens+totalClusterTok > stage1Budget {
				flush()
			}
			cur.segments = append(cur.segments, reduceBatchSegment{cluster: c, rows: slices.Clone(c.rows)})
			cur.rows = append(cur.rows, c.rows...)
			cur.tokens += totalClusterTok
			continue
		}

		if len(cur.rows) > 0 {
			flush()
		}
		var segRows []*reduceRow
		segTok := hdrTok
		for i, r := range c.rows {
			if len(segRows) > 0 && segTok+rowTokens[i] > stage1Budget {
				cur.segments = append(cur.segments, reduceBatchSegment{cluster: c, rows: segRows})
				cur.rows = append(cur.rows, segRows...)
				cur.tokens += segTok
				flush()
				segRows = nil
				segTok = hdrTok
			}
			segRows = append(segRows, r)
			segTok += rowTokens[i]
		}
		if len(segRows) > 0 {
			cur.segments = append(cur.segments, reduceBatchSegment{cluster: c, rows: segRows})
			cur.rows = append(cur.rows, segRows...)
			cur.tokens += segTok
			flush()
		}
	}
	flush()
	return batches, truncatedRows, truncatedSet
}

type reduceStage1Result struct {
	candidates     []reduceCandidate
	failedBatches  int
	failedRowCount int
	emptyBatches   int
}

func (s *Service) runReduceStage1(
	ctx context.Context,
	flow *workflow.Flow,
	progress *reduceStageProgress,
	parentID string,
	tablePath string,
	prompt string,
	resolved llm.ResolvedModel,
	batches []reduceBatch,
	workBudget *workUnitBudget,
	strictDowngraded *atomic.Bool,
	recordUsage func(*llm.Usage),
) []reduceStage1Result {
	results := make([]reduceStage1Result, len(batches))
	sem := make(chan struct{}, reduceBatchConcurrency)
	var wg sync.WaitGroup

	for i := range batches {
		batch := batches[i]
		if pastReduceSoftDeadline(ctx) {
			results[i] = reduceStage1Result{failedBatches: 1, failedRowCount: len(batch.rows)}
			progress.advance(1)
			continue
		}
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			results[i] = reduceStage1Result{failedBatches: 1, failedRowCount: len(batch.rows)}
			progress.advance(1)
			continue
		}
		if pastReduceSoftDeadline(ctx) {
			<-sem
			results[i] = reduceStage1Result{failedBatches: 1, failedRowCount: len(batch.rows)}
			progress.advance(1)
			continue
		}

		idx := i
		results[idx] = reduceStage1Result{failedBatches: 1, failedRowCount: len(batch.rows)}
		runBatch := func(stepCtx context.Context) reduceStage1Result {
			return s.executeReduceStage1Batch(stepCtx, prompt, resolved, batch, 0, workBudget, strictDowngraded, recordUsage)
		}

		if flow != nil {
			stepName := fmt.Sprintf("analyze.reduce/batch_%d_%d", idx+1, len(batches))
			inRaw, _ := json.Marshal(reduceStepInput{
				ParentID:   parentID,
				Phase:      "batch",
				BatchIndex: idx + 1,
				TotalBatch: len(batches),
				RowCount:   len(batch.rows),
				Table:      tablePath,
			})
			inData := string(inRaw)
			runID := flow.RunID()
			future, submitErr := flow.Submit(ctx, workflow.StepSpec{
				Name: stepName,
				Input: &trace.Content{
					ID:        base.NewTraceContentID(),
					RunID:     runID,
					Format:    "json",
					Data:      inData,
					Bytes:     int64(len(inData)),
					CreatedAt: sqltype.NormalizeTime(time.Now()),
				},
			}, func(stepCtx context.Context, step *workflow.Step) error {
				res := runBatch(stepCtx)
				results[idx] = res
				var stepErr error
				outObj := reduceStepOutput{Status: "ok", Candidates: len(res.candidates)}
				if res.failedBatches > 0 {
					outObj.Status = "failed"
					stepErr = errors.ErrInternal.Newf("batch %d had %d failed sub-batch(es)", idx+1, res.failedBatches)
					outObj.Error = stepErr.Error()
				}
				outRaw, _ := json.Marshal(outObj)
				outData := string(outRaw)
				return step.Result(stepErr, &trace.Content{
					ID:        base.NewTraceContentID(),
					RunID:     runID,
					Format:    "json",
					Data:      outData,
					Bytes:     int64(len(outData)),
					CreatedAt: sqltype.NormalizeTime(time.Now()),
				})
			})
			if submitErr != nil {
				<-sem
				results[idx] = reduceStage1Result{failedBatches: 1, failedRowCount: len(batch.rows)}
				progress.advance(1)
				continue
			}
			wg.Go(func() {
				defer func() { <-sem }()
				defer progress.advance(1)
				_, _ = future.Wait(context.WithoutCancel(ctx))
			})
		} else {
			wg.Go(func() {
				defer func() { <-sem }()
				results[idx] = runBatch(ctx)
			})
		}
	}
	wg.Wait()
	return results
}

func isReduceBisectableErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	if errors.Is(err, llm.ErrContextOverflow) ||
		errors.Is(err, llm.ErrLength) ||
		errors.Is(err, llm.ErrOutputSchema) ||
		errors.Is(err, llm.ErrStructuredOutputStalled) {
		return true
	}
	return isPoisonSplittableErr(err)
}

func splitReduceBatchHalf(batch reduceBatch) (reduceBatch, reduceBatch) {
	mid := len(batch.rows) / 2
	buildHalf := func(rows []*reduceRow) reduceBatch {
		b := reduceBatch{
			index:  batch.index,
			rows:   rows,
			rowSet: make(map[string]bool, len(rows)),
		}
		for _, r := range rows {
			b.rowSet[r.handle] = true
		}
		for _, seg := range batch.segments {
			var kept []*reduceRow
			for _, r := range seg.rows {
				if b.rowSet[r.handle] {
					kept = append(kept, r)
				}
			}
			if len(kept) > 0 {
				b.segments = append(b.segments, reduceBatchSegment{cluster: seg.cluster, rows: kept})
			}
		}
		return b
	}
	return buildHalf(batch.rows[:mid]), buildHalf(batch.rows[mid:])
}

func (s *Service) executeReduceStage1Batch(
	ctx context.Context,
	prompt string,
	resolved llm.ResolvedModel,
	batch reduceBatch,
	depth int,
	workBudget *workUnitBudget,
	strictDowngraded *atomic.Bool,
	recordUsage func(*llm.Usage),
) reduceStage1Result {
	if len(batch.rows) == 0 {
		return reduceStage1Result{}
	}
	if pastReduceSoftDeadline(ctx) {
		return reduceStage1Result{failedBatches: 1, failedRowCount: len(batch.rows)}
	}
	instructions := buildReduceStage1Instructions()
	userBody := buildReduceStage1Prompt(prompt, batch)

	callOnce := func(extraNote string) ([]reduceCandidate, error) {
		body := userBody
		if extraNote != "" {
			body += "\n\n" + extraNote
		}
		raw, u, err := s.callReduceStructuredLLM(
			ctx, resolved, instructions, body,
			jsontext.Value(reduceStage1OutputSchema), reduceStage1CompiledSchema,
			2, workBudget, strictDowngraded,
		)
		recordUsage(u)
		if err != nil {
			return nil, err
		}
		var parsed reduceStage1Raw
		if decErr := json.Unmarshal([]byte(raw), &parsed); decErr != nil {
			return nil, llm.ErrOutputSchema.Wrap(decErr, "failed to decode Stage 1 candidates")
		}
		return sanitizeStage1Candidates(parsed, batch.rowSet), nil
	}

	cands, err := callOnce("")
	if err == nil && len(cands) == 0 && len(batch.rows) > 0 {
		if pastReduceSoftDeadline(ctx) || !workBudget.TryReserve(1) {
			return reduceStage1Result{emptyBatches: 1}
		}
		cands, err = callOnce("IMPORTANT: This batch is non-empty and returned zero valid candidates. Extract at least one grounded candidate citing valid R<n> handles from the input above.")
		if err == nil && len(cands) == 0 {
			return reduceStage1Result{emptyBatches: 1}
		}
	}
	if err == nil {
		return reduceStage1Result{candidates: cands}
	}

	if !pastReduceSoftDeadline(ctx) && isReduceBisectableErr(err) && len(batch.rows) >= minReduceBisectRows && depth < maxReduceBisectDepth && workBudget.TryReserve(2) {
		leftBatch, rightBatch := splitReduceBatchHalf(batch)
		var leftRes, rightRes reduceStage1Result
		if pastReduceSoftDeadline(ctx) {
			workBudget.Release(2)
			return reduceStage1Result{failedBatches: 1, failedRowCount: len(batch.rows)}
		}
		leftRes = s.executeReduceStage1Batch(ctx, prompt, resolved, leftBatch, depth+1, workBudget, strictDowngraded, recordUsage)
		if pastReduceSoftDeadline(ctx) {
			workBudget.Release(1)
			rightRes = reduceStage1Result{failedBatches: 1, failedRowCount: len(rightBatch.rows)}
		} else {
			rightRes = s.executeReduceStage1Batch(ctx, prompt, resolved, rightBatch, depth+1, workBudget, strictDowngraded, recordUsage)
		}
		return reduceStage1Result{
			candidates:     append(leftRes.candidates, rightRes.candidates...),
			failedBatches:  leftRes.failedBatches + rightRes.failedBatches,
			failedRowCount: leftRes.failedRowCount + rightRes.failedRowCount,
			emptyBatches:   leftRes.emptyBatches + rightRes.emptyBatches,
		}
	}

	return reduceStage1Result{failedBatches: 1, failedRowCount: len(batch.rows)}
}

func sanitizeStage1Candidates(parsed reduceStage1Raw, batchRowSet map[string]bool) []reduceCandidate {
	out := make([]reduceCandidate, 0, min(len(parsed.Candidates), maxReduceBatchCandidates))
	for _, raw := range parsed.Candidates {
		if len(out) >= maxReduceBatchCandidates {
			break
		}
		validRefs := filterRowHandleSet(raw.RowRefs, batchRowSet)
		if len(validRefs) == 0 {
			continue
		}
		out = append(out, reduceCandidate{
			pool:            normalizeReducePool(raw.Pool),
			title:           strings.TrimSpace(scrubMorningMessageURIs(raw.Title)),
			rowRefs:         validRefs,
			dateRange:       strings.TrimSpace(scrubMorningMessageURIs(raw.DateRange)),
			keyFacts:        sanitizeKeyFacts(raw.KeyFacts),
			counterEvidence: strings.TrimSpace(scrubMorningMessageURIs(raw.CounterEvidence)),
			currentStatus:   strings.TrimSpace(scrubMorningMessageURIs(raw.CurrentStatus)),
		})
	}
	return out
}

func (s *Service) runReduceStage2Merge(
	ctx context.Context,
	flow *workflow.Flow,
	progress *reduceStageProgress,
	parentID string,
	tablePath string,
	prompt string,
	resolved llm.ResolvedModel,
	candidates []reduceCandidate,
	stage2Budget int64,
	rowByHandle map[string]*reduceRow,
	clusters []*reduceCluster,
	weightFieldName string,
	workBudget *workUnitBudget,
	strictDowngraded *atomic.Bool,
	recordUsage func(*llm.Usage),
) ([]reduceCandidate, int, int) {
	groupBudget := max(int64(minSafeModelChunkBudget), stage2Budget/2)
	var groups [][]reduceCandidate
	var cur []reduceCandidate
	var curTok int64
	for _, c := range candidates {
		ct := estimateEncodedTextTokens(renderCandidateBlock(c))
		if len(cur) > 0 && curTok+ct > groupBudget {
			groups = append(groups, cur)
			cur = nil
			curTok = 0
		}
		cur = append(cur, c)
		curTok += ct
	}
	if len(cur) > 0 {
		groups = append(groups, cur)
	}
	if len(groups) == 1 && len(candidates) >= 2 {
		mid := len(candidates) / 2
		groups = [][]reduceCandidate{candidates[:mid], candidates[mid:]}
	}

	progress.addTotal(int64(len(groups)))

	mergedByGroup := make([][]reduceCandidate, len(groups))
	condensedByGroup := make([]int, len(groups))
	droppedByGroup := make([]int, len(groups))
	sem := make(chan struct{}, reduceBatchConcurrency)
	var wg sync.WaitGroup

	instructions := buildReduceMergeInstructions()

	for i := range groups {
		grp := groups[i]
		if pastReduceSoftDeadline(ctx) {
			mergedByGroup[i] = grp
			progress.advance(1)
			continue
		}
		if !workBudget.TryReserve(1) {
			mergedByGroup[i] = grp
			progress.advance(1)
			continue
		}
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			workBudget.Release(1)
			mergedByGroup[i] = grp
			progress.advance(1)
			continue
		}
		if pastReduceSoftDeadline(ctx) {
			<-sem
			workBudget.Release(1)
			mergedByGroup[i] = grp
			progress.advance(1)
			continue
		}
		idx := i
		runMerge := func(stepCtx context.Context) ([]reduceCandidate, int, int, error) {
			candMap := make(map[string]reduceCandidate, len(grp))
			allowedRows := make(map[string]bool)
			for _, c := range grp {
				candMap[c.handle] = c
				for _, r := range c.rowRefs {
					allowedRows[r] = true
				}
			}
			body := buildReduceMergePrompt(prompt, grp)
			raw, u, err := s.callReduceStructuredLLM(
				stepCtx, resolved, instructions, body,
				jsontext.Value(reduceMergeOutputSchema), reduceMergeCompiledSchema,
				2, workBudget, strictDowngraded,
			)
			recordUsage(u)
			if err != nil {
				return nil, 0, 0, err
			}
			var parsed reduceMergeRaw
			if decErr := json.Unmarshal([]byte(raw), &parsed); decErr != nil {
				return nil, 0, 0, llm.ErrOutputSchema.Wrap(decErr, "failed to decode merge response")
			}
			out := make([]reduceCandidate, 0, min(len(parsed.Candidates), maxReduceBatchCandidates))
			citedCandHandles := make(map[string]bool, len(grp))
			outputRowSet := make(map[string]bool)
			truncatedCandHandles := make(map[string]bool)
			truncatedRowSet := make(map[string]bool)
			truncatedByHost := 0
			for _, mc := range parsed.Candidates {
				var resolvedRows []string
				seenR := map[string]bool{}
				var validCrefs []string
				for _, cref := range mc.CandidateRefs {
					trimmed := strings.TrimSpace(cref)
					if orig, ok := candMap[trimmed]; ok {
						validCrefs = append(validCrefs, trimmed)
						for _, r := range orig.rowRefs {
							if !seenR[r] {
								seenR[r] = true
								resolvedRows = append(resolvedRows, r)
							}
						}
					}
				}
				for _, rref := range mc.RowRefs {
					r := strings.TrimSpace(rref)
					if allowedRows[r] && !seenR[r] {
						seenR[r] = true
						resolvedRows = append(resolvedRows, r)
					}
				}
				if len(resolvedRows) == 0 {
					continue
				}
				if len(out) >= maxReduceBatchCandidates {
					truncatedByHost++
					for _, cref := range validCrefs {
						truncatedCandHandles[cref] = true
					}
					for _, r := range resolvedRows {
						truncatedRowSet[r] = true
					}
					continue
				}
				for _, cref := range validCrefs {
					citedCandHandles[cref] = true
				}
				for _, r := range resolvedRows {
					outputRowSet[r] = true
				}
				peakW, hasW := maxClusterWeightForRows(resolvedRows, rowByHandle, clusters)
				out = append(out, reduceCandidate{
					pool:             normalizeReducePool(mc.Pool),
					title:            strings.TrimSpace(scrubMorningMessageURIs(mc.Title)),
					rowRefs:          resolvedRows,
					dateRange:        strings.TrimSpace(scrubMorningMessageURIs(mc.DateRange)),
					keyFacts:         sanitizeKeyFacts(mc.KeyFacts),
					counterEvidence:  strings.TrimSpace(scrubMorningMessageURIs(mc.CounterEvidence)),
					currentStatus:    strings.TrimSpace(scrubMorningMessageURIs(mc.CurrentStatus)),
					weightFieldName:  weightFieldName,
					hasWeight:        hasW,
					peakWindowWeight: peakW,
				})
			}
			if len(out) == 0 {
				return grp, 0, 0, nil
			}
			condensed := 0
			for _, orig := range grp {
				if citedCandHandles[orig.handle] || truncatedCandHandles[orig.handle] {
					continue
				}
				coveredByOut := false
				coveredByTruncated := false
				for _, r := range orig.rowRefs {
					if outputRowSet[r] {
						coveredByOut = true
						break
					}
					if truncatedRowSet[r] {
						coveredByTruncated = true
					}
				}
				if !coveredByOut && !coveredByTruncated {
					condensed++
				}
			}
			return out, condensed, truncatedByHost, nil
		}

		wg.Go(func() {
			defer func() { <-sem }()
			defer progress.advance(1)
			var out []reduceCandidate
			var condensed, dropped int
			var err error
			if flow != nil {
				stepName := fmt.Sprintf("analyze.reduce/merge_%d_%d", idx+1, len(groups))
				err = runReduceFlowStep(ctx, flow, stepName, reduceStepInput{
					ParentID:   parentID,
					Phase:      "merge",
					BatchIndex: idx + 1,
					TotalBatch: len(groups),
					RowCount:   len(grp),
					Table:      tablePath,
				}, func(stepCtx context.Context) (reduceStepOutput, error) {
					out, condensed, dropped, err = runMerge(stepCtx)
					if err != nil {
						return reduceStepOutput{Status: "failed", Error: formatChunkError(err)}, err
					}
					return reduceStepOutput{Status: "ok", Candidates: len(out)}, nil
				})
			} else {
				out, condensed, dropped, err = runMerge(ctx)
			}
			if err != nil || len(out) == 0 {
				mergedByGroup[idx] = grp
				return
			}
			mergedByGroup[idx] = out
			condensedByGroup[idx] = condensed
			droppedByGroup[idx] = dropped
		})
	}
	wg.Wait()

	var combined []reduceCandidate
	totalCondensed := 0
	totalDropped := 0
	order := 0
	for i, grp := range mergedByGroup {
		totalCondensed += condensedByGroup[i]
		totalDropped += droppedByGroup[i]
		for _, c := range grp {
			c.sourceOrder = order
			order++
			combined = append(combined, c)
		}
	}
	return combined, totalCondensed, totalDropped
}

func pruneCandidatesByPoolAndWeight(candidates []reduceCandidate, budgetTokens int64) []reduceCandidate {
	if len(candidates) <= 1 {
		return candidates
	}
	byPool := make(map[string][]reduceCandidate, len(reducePools))
	for _, c := range candidates {
		p := normalizeReducePool(c.pool)
		byPool[p] = append(byPool[p], c)
	}
	for p := range byPool {
		slices.SortFunc(byPool[p], compareReduceCandidatesDesc)
	}

	cursors := make(map[string]int, len(reducePools))
	selected := make([]reduceCandidate, 0, len(candidates))
	var usedTok int64
	for {
		progressed := false
		for _, p := range reducePools {
			list := byPool[p]
			for cursors[p] < len(list) {
				cand := list[cursors[p]]
				cursors[p]++
				tok := estimateEncodedTextTokens(renderCandidateBlock(cand))
				if len(selected) == 0 || usedTok+tok <= budgetTokens {
					selected = append(selected, cand)
					usedTok += tok
					progressed = true
					break
				}
			}
		}
		if !progressed {
			break
		}
	}
	slices.SortFunc(selected, func(a, b reduceCandidate) int {
		return cmp.Compare(a.sourceOrder, b.sourceOrder)
	})
	return selected
}

func compareReduceCandidatesDesc(a, b reduceCandidate) int {
	if a.hasWeight != b.hasWeight {
		if a.hasWeight {
			return -1
		}
		return 1
	}
	if a.hasWeight {
		if c := cmp.Compare(b.peakWindowWeight, a.peakWindowWeight); c != 0 {
			return c
		}
	}
	if c := cmp.Compare(len(b.rowRefs), len(a.rowRefs)); c != 0 {
		return c
	}
	return cmp.Compare(a.sourceOrder, b.sourceOrder)
}

func assignCandidateHandles(candidates []reduceCandidate) {
	for i := range candidates {
		candidates[i].handle = fmt.Sprintf("K%d", i+1)
	}
}

func maxClusterWeightForRows(rowRefs []string, rowByHandle map[string]*reduceRow, clusters []*reduceCluster) (int, bool) {
	hasWeight := false
	maxW := 0
	for _, ref := range rowRefs {
		if r, ok := rowByHandle[ref]; ok && r.clusterIdx >= 0 && r.clusterIdx < len(clusters) {
			c := clusters[r.clusterIdx]
			if c.hasWeight {
				if !hasWeight || c.peakWindowWeight > maxW {
					maxW = c.peakWindowWeight
					hasWeight = true
				}
			}
		}
	}
	return maxW, hasWeight
}

func resolveEventRowRefs(
	candidateRefs []string,
	directRowRefs []string,
	candByHandle map[string]reduceCandidate,
	allowedRows map[string]*reduceRow,
) []*reduceRow {
	seen := map[string]bool{}
	var out []*reduceRow
	addHandle := func(h string) {
		h = strings.TrimSpace(h)
		if h == "" || seen[h] {
			return
		}
		if r, ok := allowedRows[h]; ok {
			seen[h] = true
			out = append(out, r)
		}
	}
	for _, cref := range candidateRefs {
		if c, ok := candByHandle[strings.TrimSpace(cref)]; ok {
			for _, rh := range c.rowRefs {
				addHandle(rh)
			}
		}
	}
	for _, rh := range directRowRefs {
		addHandle(rh)
	}
	return out
}

func materializeReduceEvent(
	seq int,
	title, category, pool, dateRange string,
	facts []string,
	disagreements, status string,
	citedRows []*reduceRow,
	clusters []*reduceCluster,
) model.AnalyzeReduceEvent {
	clusterIdxSet := map[int]bool{}
	var clusterIdxs []int
	hasWeight := false
	peakWeight := 0
	earliest := ""
	latest := ""
	evidence := make([]string, 0, maxReduceEventEvidence)
	seenEv := map[string]bool{}

	for _, r := range citedRows {
		if r.clusterIdx >= 0 && r.clusterIdx < len(clusters) && !clusterIdxSet[r.clusterIdx] {
			clusterIdxSet[r.clusterIdx] = true
			clusterIdxs = append(clusterIdxs, r.clusterIdx)
			c := clusters[r.clusterIdx]
			if c.hasWeight {
				if !hasWeight || c.peakWindowWeight > peakWeight {
					peakWeight = c.peakWindowWeight
					hasWeight = true
				}
			}
		}
		if r.earliestDate != "" {
			if earliest == "" || r.earliestDate < earliest {
				earliest = r.earliestDate
			}
			if latest == "" || r.earliestDate > latest {
				latest = r.earliestDate
			}
		}
	}

	evQueue := orderEvidenceRows(citedRows)
	maxEvDepth := 0
	for _, r := range evQueue {
		if len(r.evidenceURIs) > maxEvDepth {
			maxEvDepth = len(r.evidenceURIs)
		}
	}
	for d := 0; d < maxEvDepth && len(evidence) < maxReduceEventEvidence; d++ {
		for _, r := range evQueue {
			if len(evidence) >= maxReduceEventEvidence {
				break
			}
			if d >= len(r.evidenceURIs) {
				continue
			}
			u := r.evidenceURIs[d]
			if !seenEv[u] {
				seenEv[u] = true
				evidence = append(evidence, u)
			}
		}
	}

	slices.Sort(clusterIdxs)
	clusterKeys := make([]string, 0, len(clusterIdxs))
	for _, ci := range clusterIdxs {
		clusterKeys = append(clusterKeys, clusters[ci].clusterKey)
	}

	dr := strings.TrimSpace(scrubMorningMessageURIs(dateRange))
	if dr == "" && earliest != "" {
		if latest != "" && latest != earliest {
			dr = earliest + ".." + latest
		} else {
			dr = earliest
		}
	}

	cleanFacts := make([]string, 0, len(facts))
	for _, f := range facts {
		if t := strings.TrimSpace(scrubMorningMessageURIs(f)); t != "" {
			cleanFacts = append(cleanFacts, t)
		}
	}
	if len(cleanFacts) == 0 && len(citedRows) > 0 {
		cleanFacts = []string{scrubMorningMessageURIs(citedRows[0].title)}
	}

	cleanTitle := strings.TrimSpace(scrubMorningMessageURIs(title))
	if cleanTitle == "" && len(citedRows) > 0 {
		cleanTitle = scrubMorningMessageURIs(citedRows[0].title)
	}

	finalPeak := 0
	if hasWeight {
		finalPeak = peakWeight
	}

	return model.AnalyzeReduceEvent{
		ID:                         fmt.Sprintf("evt_%02d", seq),
		Title:                      cleanTitle,
		Category:                   strings.TrimSpace(scrubMorningMessageURIs(category)),
		Pool:                       normalizeReducePool(pool),
		DateRange:                  dr,
		ClusterKeys:                clusterKeys,
		RowCount:                   len(citedRows),
		PeakWindowWeight:           finalPeak,
		Facts:                      cleanFacts,
		DisagreementsOrCorrections: strings.TrimSpace(scrubMorningMessageURIs(disagreements)),
		CurrentStatus:              strings.TrimSpace(scrubMorningMessageURIs(status)),
		Evidence:                   evidence,
	}
}

func materializeEventsWithAudit(
	parsed reduceConsolidateRaw,
	candByHandle map[string]reduceCandidate,
	allowedRows map[string]*reduceRow,
	clusters []*reduceCluster,
	maxEvents int,
) ([]model.AnalyzeReduceEvent, map[string]bool, map[string]bool) {
	events := make([]model.AnalyzeReduceEvent, 0, min(len(parsed.Events), maxEvents))
	citedRows := make(map[string]bool)
	coveredClusters := make(map[string]bool)

	for _, ev := range parsed.Events {
		if len(events) >= maxEvents {
			break
		}
		validRows := resolveEventRowRefs(ev.CandidateRefs, ev.RowRefs, candByHandle, allowedRows)
		if len(validRows) == 0 {
			continue
		}
		for _, r := range validRows {
			citedRows[r.handle] = true
			if r.clusterIdx >= 0 && r.clusterIdx < len(clusters) {
				coveredClusters[clusters[r.clusterIdx].handle] = true
			}
		}
		events = append(events, materializeReduceEvent(
			len(events)+1,
			ev.Title,
			ev.Category,
			ev.Pool,
			ev.DateRange,
			ev.Facts,
			ev.DisagreementsOrCorrections,
			ev.CurrentStatus,
			validRows,
			clusters,
		))
	}
	return events, citedRows, coveredClusters
}

func buildDeterministicFallbackEventsWithAudit(
	candidates []reduceCandidate,
	clusters []*reduceCluster,
	rowByHandle map[string]*reduceRow,
	maxEvents int,
) ([]model.AnalyzeReduceEvent, map[string]bool, map[string]bool) {
	citedRows := make(map[string]bool)
	coveredClusters := make(map[string]bool)
	events := make([]model.AnalyzeReduceEvent, 0, maxEvents)

	if len(candidates) > 0 {
		byPool := make(map[string][]reduceCandidate, len(reducePools))
		for _, c := range candidates {
			p := normalizeReducePool(c.pool)
			byPool[p] = append(byPool[p], c)
		}
		for p := range byPool {
			slices.SortFunc(byPool[p], compareReduceCandidatesDesc)
		}
		cursors := make(map[string]int, len(reducePools))
		for len(events) < maxEvents {
			progressed := false
			for _, p := range reducePools {
				if len(events) >= maxEvents {
					break
				}
				list := byPool[p]
				if cursors[p] >= len(list) {
					continue
				}
				cand := list[cursors[p]]
				cursors[p]++
				progressed = true
				validRows := resolveEventRowRefs(nil, cand.rowRefs, nil, rowByHandle)
				if len(validRows) == 0 {
					continue
				}
				for _, r := range validRows {
					citedRows[r.handle] = true
					if r.clusterIdx >= 0 && r.clusterIdx < len(clusters) {
						coveredClusters[clusters[r.clusterIdx].handle] = true
					}
				}
				events = append(events, materializeReduceEvent(
					len(events)+1,
					cand.title,
					"",
					cand.pool,
					cand.dateRange,
					cand.keyFacts,
					cand.counterEvidence,
					cand.currentStatus,
					validRows,
					clusters,
				))
			}
			if !progressed {
				break
			}
		}
		return events, citedRows, coveredClusters
	}

	for _, c := range clusters {
		if len(events) >= maxEvents {
			break
		}
		if len(c.rows) == 0 {
			continue
		}
		for _, r := range c.rows {
			citedRows[r.handle] = true
		}
		coveredClusters[c.handle] = true
		facts := make([]string, 0, min(maxReduceKeyFacts, len(c.rows)))
		for _, r := range c.rows[:min(maxReduceKeyFacts, len(c.rows))] {
			facts = append(facts, TruncateText(scrubMorningMessageURIs(r.title), maxReduceKeyFactRunes))
		}
		events = append(events, materializeReduceEvent(
			len(events)+1,
			c.sampleTitle,
			"",
			"hot",
			"",
			facts,
			"",
			"",
			c.rows,
			clusters,
		))
	}
	return events, citedRows, coveredClusters
}

func (s *Service) callReduceStructuredLLM(
	ctx context.Context,
	resolved llm.ResolvedModel,
	instructions string,
	userContent string,
	outputSchema jsontext.Value,
	validationSchema *jsonschema.Schema,
	maxAttempts int,
	workBudget *workUnitBudget,
	strictDowngraded *atomic.Bool,
) (string, *llm.Usage, error) {
	if maxAttempts < 1 {
		maxAttempts = 1
	}
	sum := sha256.Sum256([]byte(userContent))
	cacheKey := "analyze-reduce:" + hex.EncodeToString(sum[:8])
	baseMsg := llm.UserMessage(userContent, nil)
	messages := []llm.Message{baseMsg}
	var totalUsage *llm.Usage
	useStrict := strictDowngraded == nil || !strictDowngraded.Load()
	localStrictDowngraded := !useStrict
	var lastErr error

	for attempt := 0; attempt < maxAttempts; attempt++ {
		if attempt > 0 && workBudget != nil && !workBudget.TryReserve(1) {
			if lastErr != nil {
				return "", totalUsage, lastErr
			}
			return "", totalUsage, errors.ErrResourceExhausted.New("analyze.reduce work unit budget exhausted")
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
			lastErr = err
			if useStrict && !localStrictDowngraded && ctx.Err() == nil && isStrictUnsupportedErr(err) {
				if workBudget != nil && !workBudget.TryReserve(1) {
					return "", totalUsage, err
				}
				xlog.WithError(zerolog.Ctx(ctx).Warn().Str("model", resolved.ModelID).Str("protocol", resolved.Protocol), err).Msg("analyze.reduce strict structured output rejected; retrying with strict=false")
				useStrict = false
				localStrictDowngraded = true
				if strictDowngraded != nil {
					strictDowngraded.Store(true)
				}
				attempt--
				continue
			}
			isSchemaErr := errors.Is(err, llm.ErrOutputSchema) || errors.Is(err, llm.ErrStructuredOutputStalled)
			isTransient := errors.Is(err, llm.ErrTransient) || (errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil)
			if attempt+1 < maxAttempts {
				if isSchemaErr {
					messages = []llm.Message{
						baseMsg,
						llm.UserMessage("Your previous response violated the required JSON schema ("+formatChunkError(err)+"). Reply with one valid compact JSON object matching the schema only.", nil),
					}
					continue
				}
				if isTransient {
					if wait := s.retryBackoff(attempt); wait > 0 {
						timer := time.NewTimer(wait)
						select {
						case <-timer.C:
						case <-ctx.Done():
							timer.Stop()
							return "", totalUsage, ctx.Err()
						}
					}
					continue
				}
			}
			return "", totalUsage, err
		}

		cleaned := stripCodeFence(strings.TrimSpace(resp.Text))
		rawVal := jsontext.Value(cleaned)
		if cleaned == "" || !rawVal.IsValid() {
			valErr := llm.ErrOutputSchema.New("Response is not valid JSON")
			lastErr = valErr
			if attempt+1 < maxAttempts {
				messages = []llm.Message{
					baseMsg,
					llm.UserMessage("Your previous response was not valid JSON. Reply with one valid compact JSON object matching the required schema only.", nil),
				}
				continue
			}
			return "", totalUsage, valErr
		}
		if validationSchema != nil {
			if valErr := agenttool.ValidateJSON(validationSchema, rawVal); valErr != nil {
				schemaErr := llm.ErrOutputSchema.Wrap(valErr, "Model output violated analyze.reduce schema: "+errors.Describe(valErr).Detail)
				lastErr = schemaErr
				if attempt+1 < maxAttempts {
					messages = []llm.Message{
						baseMsg,
						llm.UserMessage("Your previous response violated the required JSON schema ("+formatChunkError(schemaErr)+"). Reply with one valid compact JSON object using exact property names only.", nil),
					}
					continue
				}
				return "", totalUsage, schemaErr
			}
		}
		return cleaned, totalUsage, nil
	}
	return "", totalUsage, errors.ErrInternal.New("analyze.reduce LLM call exhausted retries")
}

func runReduceFlowStep(
	ctx context.Context,
	flow *workflow.Flow,
	stepName string,
	input reduceStepInput,
	fn func(context.Context) (reduceStepOutput, error),
) error {
	inRaw, _ := json.Marshal(input)
	inData := string(inRaw)
	runID := flow.RunID()
	future, err := flow.Submit(ctx, workflow.StepSpec{
		Name: stepName,
		Input: &trace.Content{
			ID:        base.NewTraceContentID(),
			RunID:     runID,
			Format:    "json",
			Data:      inData,
			Bytes:     int64(len(inData)),
			CreatedAt: sqltype.NormalizeTime(time.Now()),
		},
	}, func(stepCtx context.Context, step *workflow.Step) error {
		outObj, runErr := fn(stepCtx)
		outRaw, _ := json.Marshal(outObj)
		outData := string(outRaw)
		return step.Result(runErr, &trace.Content{
			ID:        base.NewTraceContentID(),
			RunID:     runID,
			Format:    "json",
			Data:      outData,
			Bytes:     int64(len(outData)),
			CreatedAt: sqltype.NormalizeTime(time.Now()),
		})
	})
	if err != nil {
		return err
	}
	_, waitErr := future.Wait(context.WithoutCancel(ctx))
	return waitErr
}

func normalizeReducePool(pool string) string {
	switch strings.ToLower(strings.TrimSpace(pool)) {
	case "hot", "disagreement", "low_freq_high_impact", "evolving":
		return strings.ToLower(strings.TrimSpace(pool))
	default:
		return "hot"
	}
}

func filterRowHandleSet(refs []string, allowed map[string]bool) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(refs))
	for _, r := range refs {
		h := strings.TrimSpace(r)
		if allowed[h] && !seen[h] {
			seen[h] = true
			out = append(out, h)
		}
	}
	return out
}

func sanitizeKeyFacts(facts []string) []string {
	out := make([]string, 0, min(len(facts), maxReduceKeyFacts))
	for _, f := range facts {
		if len(out) >= maxReduceKeyFacts {
			break
		}
		t := strings.TrimSpace(scrubMorningMessageURIs(f))
		if t == "" {
			continue
		}
		out = append(out, TruncateText(t, maxReduceKeyFactRunes))
	}
	return out
}

func orderEvidenceRows(citedRows []*reduceRow) []*reduceRow {
	if len(citedRows) <= maxReduceEventEvidence {
		return citedRows
	}
	sorted := slices.Clone(citedRows)
	slices.SortStableFunc(sorted, func(a, b *reduceRow) int {
		return compareDatesNonEmptyFirst(a.earliestDate, b.earliestDate)
	})
	firstIdx := 0
	midIdx := len(sorted) / 2
	lastIdx := len(sorted) - 1
	queue := make([]*reduceRow, 0, len(sorted))
	queue = append(queue, sorted[firstIdx], sorted[midIdx], sorted[lastIdx])
	for i, r := range sorted {
		if i == firstIdx || i == midIdx || i == lastIdx {
			continue
		}
		queue = append(queue, r)
	}
	return queue
}

func renderCandidateBlock(c reduceCandidate) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "- [%s] (%s", c.handle, c.pool)
	if c.hasWeight {
		fmt.Fprintf(&sb, ", %s", formatReduceWeightAttr(c.weightFieldName, c.peakWindowWeight))
	}
	fmt.Fprintf(&sb, ", rows=%d", len(c.rowRefs))
	if c.dateRange != "" {
		fmt.Fprintf(&sb, ", dates=%s", c.dateRange)
	}
	fmt.Fprintf(&sb, ") %s\n", c.title)
	if len(c.rowRefs) > 0 {
		fmt.Fprintf(&sb, "  rowRefs: %s\n", strings.Join(c.rowRefs, ", "))
	}
	for _, f := range c.keyFacts {
		fmt.Fprintf(&sb, "  * %s\n", f)
	}
	if c.counterEvidence != "" {
		fmt.Fprintf(&sb, "  counter: %s\n", c.counterEvidence)
	}
	if c.currentStatus != "" {
		fmt.Fprintf(&sb, "  status: %s\n", c.currentStatus)
	}
	return sb.String()
}

func estimateCandidatesTokens(candidates []reduceCandidate) int64 {
	var total int64
	for _, c := range candidates {
		total += estimateEncodedTextTokens(renderCandidateBlock(c))
	}
	return total
}

func renderSingleAuditLine(c *reduceCluster, presentedRows map[string]*reduceRow, maxTitleRunes int) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "- [%s]", c.handle)
	if c.groupLabel != "" {
		if c.groupFieldName != "" {
			fmt.Fprintf(&sb, " (%s: %s)", c.groupFieldName, TruncateText(c.groupLabel, maxTitleRunes))
		} else {
			fmt.Fprintf(&sb, " (%s)", TruncateText(c.groupLabel, maxTitleRunes))
		}
	}
	if c.hasWeight {
		fmt.Fprintf(&sb, " %s", formatReduceWeightAttr(c.weightFieldName, c.peakWindowWeight))
	}
	fmt.Fprintf(&sb, " rows=%d sample=%q", len(c.rows), TruncateText(c.sampleTitle, maxTitleRunes))
	if presentedRows != nil {
		rowHandles := make([]string, 0, min(8, len(c.rows)))
		for _, r := range c.rows {
			if _, ok := presentedRows[r.handle]; ok {
				rowHandles = append(rowHandles, r.handle)
				if len(rowHandles) >= 8 {
					break
				}
			}
		}
		if len(rowHandles) > 0 {
			fmt.Fprintf(&sb, " rows=[%s]", strings.Join(rowHandles, ","))
		}
	}
	sb.WriteByte('\n')
	return sb.String()
}

func renderTopAuditList(topAuditList []*reduceCluster, presentedRows map[string]*reduceRow, weightFieldName string) string {
	if len(topAuditList) == 0 {
		return ""
	}
	var sb strings.Builder
	if weightFieldName != "" {
		fmt.Fprintf(&sb, "TOP_CLUSTERS_TO_AUDIT (weightField: %s):\n", weightFieldName)
	} else {
		sb.WriteString("TOP_CLUSTERS_TO_AUDIT:\n")
	}
	for _, c := range topAuditList {
		sb.WriteString(renderSingleAuditLine(c, presentedRows, maxReduceSampleTitleRunes))
	}
	return sb.String()
}

func buildReduceStage1Instructions() string {
	return `You are Stage 1 of a host-orchestrated hierarchical semantic reduction pipeline.
Extract at most 12 structured event candidates from this batch of table rows.
Rules:
1. Assign each candidate to one of 4 pools: "hot" (high-activity discussions), "disagreement" (debates, corrections, counter-evidence), "low_freq_high_impact" (important rare announcements/decisions/incidents), or "evolving" (multi-day developments).
2. If rows inside the same cluster (C*) diverge into distinct sub-topics or tangents, split them into separate candidates with their respective R<n> rowRefs.
3. Preserve concrete numbers, conditions, counter-evidence/corrections, and current status/open questions. Keep keyFacts to at most 5 concise items (<= 200 characters each).
4. Cite ONLY exact R<n> row handles present in the batch input. Never invent handles or URIs.
5. Reply with one valid JSON object matching the output schema only.`
}

func buildReduceStage1Prompt(prompt string, batch reduceBatch) string {
	var sb strings.Builder
	sb.WriteString("SYNTHESIS_FOCUS:\n")
	sb.WriteString(prompt)
	sb.WriteString("\n\nBATCH_ROWS:\n")
	for _, seg := range batch.segments {
		sb.WriteString(renderClusterHeader(seg.cluster))
		for _, r := range seg.rows {
			sb.WriteString(renderReduceRowLine(r))
		}
	}
	return sb.String()
}

func buildReduceMergeInstructions() string {
	return `You are the intermediate merge stage of a hierarchical semantic reduction pipeline.
Merge overlapping or duplicate Stage 1 candidates into at most 12 merged candidates while preserving all 4 pools ("hot", "disagreement", "low_freq_high_impact", "evolving"), concrete numbers, disagreements/corrections, and current status.
Cite exact K<n> handles in candidateRefs (and optionally R<n> in rowRefs) from the input only. Never invent handles or URIs.
Keep keyFacts to at most 5 items (<= 200 characters each). Reply with valid JSON matching the schema only.`
}

func buildReduceMergePrompt(prompt string, candidates []reduceCandidate) string {
	var sb strings.Builder
	sb.WriteString("SYNTHESIS_FOCUS:\n")
	sb.WriteString(prompt)
	sb.WriteString("\n\nCANDIDATES_TO_MERGE:\n")
	for _, c := range candidates {
		sb.WriteString(renderCandidateBlock(c))
	}
	return sb.String()
}

func buildReduceConsolidateInstructions(fastPath bool, weightFieldName string) string {
	refGuidance := `Cite exact K<n> handles in candidateRefs (and/or R<n> in rowRefs) from the input only.`
	if fastPath {
		refGuidance = `Cite exact R<n> handles in rowRefs from the input only.`
	}
	weightRule := ""
	if weightFieldName != "" {
		weightRule = "\n4. When weight(" + weightFieldName + ")=<N> is shown on clusters, candidates, or TOP_CLUSTERS_TO_AUDIT, that number is the heat value from the \"" + weightFieldName + "\" column and may be cited directly.\n5. Reply with one valid JSON object matching the output schema only."
	} else {
		weightRule = "\n4. Reply with one valid JSON object matching the output schema only."
	}
	return `You are the final consolidation stage of a host-orchestrated hierarchical semantic reduction pipeline.
Synthesize the input into at most the requested effectiveMaxEvents Event Cards across the 4 pools ("hot", "disagreement", "low_freq_high_impact", "evolving").
Rules:
1. ` + refGuidance + ` Never invent handles or URIs.
2. Each Event Card must capture concrete numbers, applicability conditions, disagreements/corrections (in disagreementsOrCorrections), and currentStatus (including any open questions).
3. For every cluster in TOP_CLUSTERS_TO_AUDIT that is NOT represented by any Event Card's cited rows, add an entry in omittedTopClusters with its C<n> clusterRef and a brief reason.` + weightRule
}

func buildReduceFastPathConsolidatePrompt(prompt string, maxEvents int, batch reduceBatch, auditBlock string) string {
	var sb strings.Builder
	sb.WriteString("SYNTHESIS_FOCUS:\n")
	sb.WriteString(prompt)
	fmt.Fprintf(&sb, "\n\nTARGET_MAX_EVENTS: %d\n\nALL_TABLE_ROWS:\n", maxEvents)
	for _, seg := range batch.segments {
		sb.WriteString(renderClusterHeader(seg.cluster))
		for _, r := range seg.rows {
			sb.WriteString(renderReduceRowLine(r))
		}
	}
	if auditBlock != "" {
		sb.WriteString("\n")
		sb.WriteString(auditBlock)
	}
	return sb.String()
}

func buildReduceConsolidatePrompt(prompt string, maxEvents int, candidates []reduceCandidate, auditBlock string) string {
	var sb strings.Builder
	sb.WriteString("SYNTHESIS_FOCUS:\n")
	sb.WriteString(prompt)
	fmt.Fprintf(&sb, "\n\nTARGET_MAX_EVENTS: %d\n\nSTAGE1_CANDIDATES:\n", maxEvents)
	for _, c := range candidates {
		sb.WriteString(renderCandidateBlock(c))
	}
	if auditBlock != "" {
		sb.WriteString("\n")
		sb.WriteString(auditBlock)
	}
	return sb.String()
}
