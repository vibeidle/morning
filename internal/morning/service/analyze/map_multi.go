package analyze

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/transcript"
	"github.com/vibeidle/morning/internal/trace"
	"github.com/vibeidle/morning/internal/workflow"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

type multiUnitState struct {
	sessIdx        int
	unitIdx        int
	unit           workUnit
	chunkMsgCounts []int
	chunkGapMsgs   [][]model.RunGapMessage
	unitGapMsgs    []model.RunGapMessage
	filteredCount  int
	resolvedSet    map[string]any
	unitHeader     string
	chunkResults   []chunkExecResult
	chunkWrites    []writeCommitState
	chunksDone     int
	reduceResult   *chunkExecResult
	finalItem      map[string]jsontext.Value
	finalSummary   string
	finalErr       error
	commitOK       bool
	commitErr      error
	finished       bool
}

type multiPendingWrite struct {
	unit       *multiUnitState
	chunkIdx   int
	items      []map[string]jsontext.Value
	fallbackPC []bool
}

type multiSessionState struct {
	idx                int
	ref                model.MapSessionRef
	channelLabel       string
	sessionName        string
	sessionURI         string
	sessionIdentityURI string
	totalMessages      int
	filteredMessages   int
	coverage           model.RangeCoverage
	rawMsgIDs          []string
	noiseMsgIDs        []string
	prefetchedAll      []model.Message
	prefetchedMsgs     []model.Message
	hasPrefetched      bool
	contacts           map[string]contactProfile
	replyAnchors       map[string]model.Message
	threadIndex        map[string]threadSignal
	openRows           []OpenRowHint
	units              []*multiUnitState
	unitsDone          int
	totalChunks        int
	plannedUnits       int
	metaLoaded         bool
	fetchErr           error
	budgetErr          error
	pendingWrites      []multiPendingWrite
	loaded             bool
	finished           bool
}

func (s *Service) runMultiSessionMap(
	ctx context.Context,
	in MapInput,
	cfg *mapPreparedConfig,
	resolvedModel llm.ResolvedModel,
) (MapOutput, error) {
	fetchStart, fetchEnd := cfg.startTime, cfg.endTime
	if cfg.bucketizer != nil {
		fetchStart, fetchEnd = cfg.bucketizer.ExpandRange(cfg.startTime, cfg.endTime, cfg.loc)
	}

	chunkBudget := s.resolveEffectiveChunkBudget(resolvedModel, in.Prompt, cfg)
	sharedFetchBudget := transcript.NewRangeFetchBudget(ctx, s.rangeFetchPolicy)

	maxConc := resolveMapConcurrency(in.MaxConcurrency, max(len(cfg.sessions), 1))
	maxLoaded := maxConc
	flow := workflow.FlowFrom(ctx)
	parentID := parentTraceID(ctx)

	var completedSteps atomic.Int64
	var plannedSteps atomic.Int64
	var stageMu sync.Mutex
	recordProgress := func() {
		if flow == nil {
			return
		}
		stageMu.Lock()
		defer stageMu.Unlock()
		_ = flow.SetStage(context.WithoutCancel(ctx), "analyze.map", completedSteps.Add(1), plannedSteps.Load())
	}

	sessions := make([]*multiSessionState, len(cfg.sessions))
	for i, ref := range cfg.sessions {
		sessions[i] = &multiSessionState{
			idx:        i,
			ref:        ref,
			sessionURI: uri.FormatSessionURI(string(ref.ChannelID), ref.SessionID),
		}
	}

	releaseSessionBuffers := func(sess *multiSessionState) {
		if sess == nil {
			return
		}
		sess.contacts = nil
		sess.replyAnchors = nil
		sess.threadIndex = nil
		sess.openRows = nil
		sess.prefetchedAll = nil
		sess.prefetchedMsgs = nil
		sess.hasPrefetched = false
		for _, u := range sess.units {
			u.unit.allMsgs = nil
			u.unit.filteredMsgs = nil
			for ci := range u.unit.chunks {
				u.unit.chunks[ci].Messages = nil
			}
		}
	}

	fetchSessionMeta := func(sess *multiSessionState) error {
		if sess.metaLoaded {
			return nil
		}
		ref := sess.ref
		ch, err := s.channels.GetChannel(ctx, string(ref.ChannelID))
		if err != nil {
			return err
		}
		sess.channelLabel = cmp.Or(strings.TrimSpace(ch.Alias), strings.TrimSpace(ch.Name), strings.TrimSpace(ch.DisplayName), ch.AccountID, string(ch.ID))
		sess.sessionName = ref.SessionID
		var gotSess model.Session
		if sInfo, sErr := s.channels.GetSession(ctx, ref.ChannelID, ref.SessionID); sErr == nil {
			gotSess = sInfo
			if strings.TrimSpace(gotSess.Name) != "" {
				sess.sessionName = strings.TrimSpace(gotSess.Name)
			}
		}
		sess.sessionIdentityURI = s.resolveSessionIdentityURI(ctx, ref.ChannelID, ref.SessionID, gotSess, &sess.sessionName)
		sess.metaLoaded = true
		return nil
	}

	buildSessionUnits := func(sess *multiSessionState, allMsgs, msgs []model.Message, retain bool) (int, int, []*multiUnitState) {
		var contacts map[string]contactProfile
		replyAnchors := buildReplyAnchors(allMsgs)
		var lookupContact func(senderID string) string
		if retain {
			contacts = s.preloadContacts(ctx, sess.ref.ChannelID, allMsgs)
			sess.contacts = contacts
			sess.replyAnchors = replyAnchors
			lookupContact = func(senderID string) string { return contacts[senderID].preferred }
		}
		if cfg.bucketizer != nil {
			rawUnits := cfg.bucketizer.Bucketize(sess.ref.ChannelID, cfg.startTime, cfg.endTime, allMsgs, msgs, cfg.loc, contacts)
			if len(rawUnits) == 0 {
				sess.contacts = nil
				sess.replyAnchors = nil
				return 0, 0, nil
			}
			neededUnits := 0
			totalChunks := 0
			for ui := range rawUnits {
				rawUnits[ui].chunks = partitionMessagesWithAnchors(rawUnits[ui].filteredMsgs, chunkBudget, false, cfg.loc, replyAnchors, lookupContact)
				totalChunks += len(rawUnits[ui].chunks)
				neededUnits += len(rawUnits[ui].chunks)
				if len(rawUnits[ui].chunks) > 1 {
					neededUnits++
				}
			}
			if !retain {
				return neededUnits, totalChunks, nil
			}
			units := make([]*multiUnitState, len(rawUnits))
			for ui, u := range rawUnits {
				pctx := setPlaceholderContext{
					stats:              u.stats,
					bucketDate:         u.bucketDate,
					bucketStart:        u.bucketStart,
					loc:                cfg.loc,
					sessionURI:         sess.sessionURI,
					sessionIdentityURI: sess.sessionIdentityURI,
				}
				chunkCounts := make([]int, len(u.chunks))
				chunkGaps := make([][]model.RunGapMessage, len(u.chunks))
				for ci, ch := range u.chunks {
					chunkCounts[ci] = len(ch.Messages)
					chunkGaps[ci] = extractGapMessages(ch.Messages)
				}
				units[ui] = &multiUnitState{
					sessIdx:        sess.idx,
					unitIdx:        ui,
					unit:           u,
					chunkMsgCounts: chunkCounts,
					chunkGapMsgs:   chunkGaps,
					unitGapMsgs:    extractGapMessages(u.filteredMsgs),
					filteredCount:  len(u.filteredMsgs),
					resolvedSet:    resolveSetMap(cfg.setByFieldName, pctx),
					unitHeader:     formatUnitStatsHeader(u.stats),
					chunkResults:   make([]chunkExecResult, len(u.chunks)),
					chunkWrites:    make([]writeCommitState, len(u.chunks)),
				}
			}
			return neededUnits, totalChunks, units
		}

		chunks := partitionMessagesWithAnchors(msgs, chunkBudget, false, cfg.loc, replyAnchors, lookupContact)
		neededUnits := len(chunks)
		totalChunks := len(chunks)
		if !retain || neededUnits == 0 {
			if neededUnits == 0 {
				sess.contacts = nil
				sess.replyAnchors = nil
				sess.threadIndex = nil
			}
			return neededUnits, totalChunks, nil
		}
		if len(cfg.threadSetFields) > 0 {
			sess.threadIndex = buildThreadIndex(sess.ref.ChannelID, sess.ref.SessionID, allMsgs)
		}
		overallStats := computeUnitStats(sess.ref.ChannelID, allMsgs, contacts)
		pctx := setPlaceholderContext{
			stats:              overallStats,
			bucketDate:         cfg.startTime.In(cfg.loc).Format(time.DateOnly),
			bucketStart:        cfg.startTime.In(cfg.loc),
			loc:                cfg.loc,
			sessionURI:         sess.sessionURI,
			sessionIdentityURI: sess.sessionIdentityURI,
		}
		u := workUnit{
			key:          fmt.Sprintf("session_%d", sess.idx+1),
			bucketDate:   cfg.startTime.In(cfg.loc).Format(time.DateOnly),
			bucketStart:  cfg.startTime.In(cfg.loc),
			allMsgs:      allMsgs,
			filteredMsgs: msgs,
			stats:        overallStats,
			chunks:       chunks,
		}
		chunkCounts := make([]int, len(chunks))
		chunkGaps := make([][]model.RunGapMessage, len(chunks))
		for ci, ch := range chunks {
			chunkCounts[ci] = len(ch.Messages)
			chunkGaps[ci] = extractGapMessages(ch.Messages)
		}
		units := []*multiUnitState{{
			sessIdx:        sess.idx,
			unitIdx:        0,
			unit:           u,
			chunkMsgCounts: chunkCounts,
			chunkGapMsgs:   chunkGaps,
			unitGapMsgs:    extractGapMessages(msgs),
			filteredCount:  len(msgs),
			resolvedSet:    resolveSetMap(cfg.setByFieldName, pctx),
			unitHeader:     formatUnitStatsHeader(overallStats),
			chunkResults:   make([]chunkExecResult, len(chunks)),
			chunkWrites:    make([]writeCommitState, len(chunks)),
		}}
		return neededUnits, totalChunks, units
	}

	loadedSessions := 0
	totalPlannedUnits := 0
	for _, sess := range sessions {
		if err := ctx.Err(); err != nil {
			for _, cs := range sessions {
				releaseSessionBuffers(cs)
				cs.units = nil
				cs.loaded = false
			}
			return MapOutput{}, err
		}
		if err := fetchSessionMeta(sess); err != nil {
			sess.fetchErr = err
			sess.coverage = model.RangeCoverage{Complete: false, Reason: "meta_failed"}
			sess.finished = true
			continue
		}
		allMsgs, msgs, cov, err := s.fetchRangeMessagesWithBudget(ctx, sharedFetchBudget, sess.ref.ChannelID, sess.ref.SessionID, fetchStart, fetchEnd, "", "", "")
		sess.coverage = cov
		if err != nil {
			sess.fetchErr = err
			sess.finished = true
			continue
		}
		sess.totalMessages = len(allMsgs)
		sess.filteredMessages = len(msgs)
		sess.rawMsgIDs, sess.noiseMsgIDs = splitRawAndNoiseIDs(allMsgs)
		if len(msgs) == 0 {
			sess.finished = true
			continue
		}
		if sess.sessionName == sess.ref.SessionID && strings.TrimSpace(msgs[0].SessionName) != "" {
			sess.sessionName = strings.TrimSpace(msgs[0].SessionName)
		}

		cacheInRAM := loadedSessions < maxLoaded
		neededUnits, totalChunks, units := buildSessionUnits(sess, allMsgs, msgs, cacheInRAM)
		if neededUnits == 0 {
			sess.finished = true
			continue
		}
		sess.plannedUnits = neededUnits
		sess.totalChunks = totalChunks
		totalPlannedUnits += neededUnits
		if totalPlannedUnits > maxMapWorkUnits {
			for _, cs := range sessions {
				releaseSessionBuffers(cs)
				cs.units = nil
				cs.loaded = false
			}
			return MapOutput{}, errors.ErrInvalidArgument.Newf(
				"analyze.map work budget exceeded: planned %d work units exceeds limit %d; split the call into fewer sessions or smaller time windows",
				totalPlannedUnits, maxMapWorkUnits,
			)
		}
		if cacheInRAM {
			sess.units = units
			sess.loaded = true
			loadedSessions++
		} else if !cov.Complete {
			sess.prefetchedAll = allMsgs
			sess.prefetchedMsgs = msgs
			sess.hasPrefetched = true
		}
	}

	writeState := newTableWriteState(cfg.tbl, cfg.matchFields, cfg.matchFieldIDs, len(cfg.targetFieldIDs) > 0, fetchEnd)
	writeState.setParticipantCountFields(cfg.participantCountFields)

	workBudget := newWorkUnitBudget(totalPlannedUnits, maxMapWorkUnits)
	var strictDowngraded atomic.Bool
	plannedSteps.Store(int64(totalPlannedUnits))
	if flow != nil && totalPlannedUnits > 0 {
		stageMu.Lock()
		_ = flow.SetStage(context.WithoutCancel(ctx), "analyze.map", completedSteps.Load(), plannedSteps.Load())
		stageMu.Unlock()
	}

	type chunkTask struct {
		sessIdx  int
		unitIdx  int
		chunkIdx int
	}
	type reduceTask struct {
		sessIdx int
		unitIdx int
	}
	type taskCompletion struct {
		isReduce bool
		sessIdx  int
		unitIdx  int
		chunkIdx int
		res      chunkExecResult
	}

	var chunkQueue []chunkTask
	var reduceQueue []reduceTask
	doneCh := make(chan taskCompletion, maxConc*4+16)

	var firstWriteErr error
	flushSessionWrites := func(sess *multiSessionState, force bool) {
		if sess == nil || len(sess.pendingWrites) == 0 {
			return
		}
		if !force && len(sess.pendingWrites) < incrementalWriteStep {
			return
		}
		entries := sess.pendingWrites
		sess.pendingWrites = nil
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
		err := s.commitTableItemsWithFallback(ctx, writeState, sess.ref.ChannelID, batch, fallbackMask, sess.contacts)
		if err != nil {
			if firstWriteErr == nil {
				firstWriteErr = err
			}
			for _, e := range entries {
				if e.chunkIdx >= 0 {
					e.unit.chunkWrites[e.chunkIdx] = writeCommitState{committed: false, err: err}
				} else {
					e.unit.commitOK = false
					e.unit.commitErr = err
				}
			}
			return
		}
		for _, e := range entries {
			if e.chunkIdx >= 0 {
				e.unit.chunkWrites[e.chunkIdx] = writeCommitState{committed: true}
			} else {
				e.unit.commitOK = true
				e.unit.commitErr = nil
			}
		}
	}

	releaseSessionMemory := func(sess *multiSessionState) {
		if sess == nil {
			return
		}
		flushSessionWrites(sess, true)
		releaseSessionBuffers(sess)
		if sess.loaded {
			sess.loaded = false
			loadedSessions--
		}
		sess.finished = true
	}

	activateLoadedSession := func(sess *multiSessionState) {
		if cfg.bucketizer != nil && cfg.bucketizer.Name() == "session" && len(cfg.matchFields) > 0 && len(sess.units) == 1 {
			sess.openRows = s.lookupExistingSessionRowHint(ctx, cfg.tbl, cfg.matchFields, sess.units[0].resolvedSet, cfg.setFieldIDs)
		}
		for ui, u := range sess.units {
			for ci := range u.unit.chunks {
				chunkQueue = append(chunkQueue, chunkTask{sessIdx: sess.idx, unitIdx: ui, chunkIdx: ci})
			}
		}
	}

	for _, sess := range sessions {
		if sess.loaded {
			activateLoadedSession(sess)
		}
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

	finalizeBucketRow := func(sess *multiSessionState, u *multiUnitState, res chunkExecResult) {
		u.finished = true
		if res.err != nil {
			u.finalErr = res.err
			return
		}
		if len(res.subFailures) > 0 {
			u.finalErr = errors.ErrInvalidArgument.Newf("bucket %s has %d failed split sub-chunk(s)", u.unit.key, len(res.subFailures))
			return
		}
		if len(res.items) == 0 {
			u.finalErr = errors.ErrInvalidArgument.Newf("bucket %s produced 0 rows (expected strictly 1 row)", u.unit.key)
			return
		}
		item := maps.Clone(res.items[0])
		applySetToItem(item, cfg.tbl, u.resolvedSet)
		if countProjectableItems([]map[string]jsontext.Value{item}, sess.ref.ChannelID, cfg.tbl) == 0 {
			writeState.droppedItems += len(res.items)
			u.finalErr = errors.ErrInvalidArgument.Newf("0 of %d items matched target table columns", len(res.items))
			return
		}
		u.finalItem = item
		u.finalSummary = res.summary
		fallbackPC := len(res.fallbackParticipantMask) > 0 && res.fallbackParticipantMask[0]
		sess.pendingWrites = append(sess.pendingWrites, multiPendingWrite{
			unit:       u,
			chunkIdx:   -1,
			items:      []map[string]jsontext.Value{item},
			fallbackPC: []bool{fallbackPC},
		})
	}

	loadRemainingSession := func(sess *multiSessionState) {
		if err := fetchSessionMeta(sess); err != nil {
			workBudget.Release(sess.plannedUnits)
			sess.fetchErr = err
			sess.coverage = model.RangeCoverage{Complete: false, Reason: "meta_failed"}
			sess.finished = true
			return
		}
		var allMsgs, msgs []model.Message
		if sess.hasPrefetched {
			allMsgs = sess.prefetchedAll
			msgs = sess.prefetchedMsgs
			sess.prefetchedAll = nil
			sess.prefetchedMsgs = nil
			sess.hasPrefetched = false
		} else {
			var cov model.RangeCoverage
			var err error
			allMsgs, msgs, cov, err = s.fetchRangeMessagesWithBudget(ctx, sharedFetchBudget, sess.ref.ChannelID, sess.ref.SessionID, fetchStart, fetchEnd, "", "", "")
			sess.coverage = cov
			if err != nil {
				workBudget.Release(sess.plannedUnits)
				sess.fetchErr = err
				sess.finished = true
				return
			}
			sess.totalMessages = len(allMsgs)
			sess.filteredMessages = len(msgs)
			sess.rawMsgIDs, sess.noiseMsgIDs = splitRawAndNoiseIDs(allMsgs)
		}
		if len(msgs) == 0 {
			workBudget.Release(sess.plannedUnits)
			sess.totalChunks = 0
			sess.finished = true
			return
		}
		if sess.sessionName == sess.ref.SessionID && strings.TrimSpace(msgs[0].SessionName) != "" {
			sess.sessionName = strings.TrimSpace(msgs[0].SessionName)
		}

		actualUnits, totalChunks, units := buildSessionUnits(sess, allMsgs, msgs, true)
		if actualUnits == 0 {
			workBudget.Release(sess.plannedUnits)
			sess.totalChunks = 0
			sess.finished = true
			return
		}
		if delta := actualUnits - sess.plannedUnits; delta > 0 {
			if !workBudget.TryReserve(delta) {
				workBudget.Release(sess.plannedUnits)
				sess.contacts = nil
				sess.budgetErr = errors.ErrInvalidArgument.Newf(
					"analyze.map work budget exceeded: estimated %d + %d work units exceeds limit %d; split the call into fewer sessions or smaller time windows",
					workBudget.Used(), delta, maxMapWorkUnits,
				)
				sess.finished = true
				return
			}
			plannedSteps.Add(int64(delta))
		} else if delta < 0 {
			workBudget.Release(-delta)
			plannedSteps.Add(int64(delta))
		}
		sess.plannedUnits = actualUnits
		sess.totalChunks = totalChunks
		sess.units = units
		sess.loaded = true
		loadedSessions++
		activateLoadedSession(sess)
		if flow != nil {
			stageMu.Lock()
			_ = flow.SetStage(context.WithoutCancel(ctx), "analyze.map", completedSteps.Load(), plannedSteps.Load())
			stageMu.Unlock()
		}
	}

	type deferredPoisonTask struct {
		sessIdx     int
		unitIdx     int
		chunkIdx    int
		chSlice     Chunk
		contacts    map[string]contactProfile
		threadIndex map[string]threadSignal
		openRows    []OpenRowHint
	}

	nextSessionIdx := 0
	inFlight := 0
	anyPhase1Succeeded := false
	var deferredPoison []deferredPoisonTask
	for {
		for inFlight < maxConc && len(reduceQueue) > 0 && ctx.Err() == nil {
			rt := reduceQueue[0]
			reduceQueue = reduceQueue[1:]
			sess := sessions[rt.sessIdx]
			u := sess.units[rt.unitIdx]
			firstCh := u.unit.chunks[0]
			lastCh := u.unit.chunks[len(u.unit.chunks)-1]
			inFlight++
			inputObj := chunkStepInput{
				ParentID:     parentID,
				ChunkIndex:   rt.unitIdx + 1,
				TotalChunks:  len(sess.units),
				UnitKey:      u.unit.key,
				Phase:        "unit_reduce",
				ChannelID:    string(sess.ref.ChannelID),
				SessionID:    sess.ref.SessionID,
				Start:        firstCh.RangeStart.UTC().Format(time.RFC3339Nano),
				End:          lastCh.RangeEnd.UTC().Format(time.RFC3339Nano),
				StartMsgID:   firstCh.StartMsgID,
				EndMsgID:     lastCh.EndMsgID,
				MessageCount: len(u.unit.filteredMsgs),
				Table:        cfg.tablePath,
			}
			sIdx, uIdx := rt.sessIdx, rt.unitIdx
			submitLeaf(fmt.Sprintf("analyze.map/s%d_unit_reduce_%s", sIdx+1, u.unit.key), inputObj, func(stepCtx context.Context) chunkExecResult {
				return s.executeUnitReduce(stepCtx, resolvedModel, in.Prompt, cfg, u.unit, u.unitHeader, u.chunkResults, u.resolvedSet, sess.openRows, uIdx+1, workBudget, &strictDowngraded)
			}, func(res chunkExecResult) {
				doneCh <- taskCompletion{isReduce: true, sessIdx: sIdx, unitIdx: uIdx, res: res}
			})
		}

		for loadedSessions < maxLoaded && nextSessionIdx < len(sessions) && ctx.Err() == nil {
			sess := sessions[nextSessionIdx]
			nextSessionIdx++
			if sess.finished || sess.loaded {
				continue
			}
			loadRemainingSession(sess)
		}

		for inFlight < maxConc && len(chunkQueue) > 0 && ctx.Err() == nil {
			ct := chunkQueue[0]
			chunkQueue = chunkQueue[1:]
			sess := sessions[ct.sessIdx]
			u := sess.units[ct.unitIdx]
			chSlice := u.unit.chunks[ct.chunkIdx]
			var overlapMsgs []model.Message
			if ct.chunkIdx > 0 && cfg.overlap > 0 {
				prev := u.unit.chunks[ct.chunkIdx-1].Messages
				take := min(cfg.overlap, len(prev))
				overlapMsgs = prev[len(prev)-take:]
			}
			inFlight++
			inputObj := chunkStepInput{
				ParentID:     parentID,
				ChunkIndex:   ct.chunkIdx + 1,
				TotalChunks:  len(u.unit.chunks),
				UnitKey:      u.unit.key,
				Phase:        "chunk",
				ChannelID:    string(sess.ref.ChannelID),
				SessionID:    sess.ref.SessionID,
				Start:        chSlice.RangeStart.UTC().Format(time.RFC3339Nano),
				End:          chSlice.RangeEnd.UTC().Format(time.RFC3339Nano),
				StartMsgID:   chSlice.StartMsgID,
				EndMsgID:     chSlice.EndMsgID,
				MessageCount: len(chSlice.Messages),
				Table:        cfg.tablePath,
			}
			sIdx, uIdx, cIdx := ct.sessIdx, ct.unitIdx, ct.chunkIdx
			isBucketed := cfg.bucketizer != nil
			reserveReduceOnSplit := isBucketed && len(u.unit.chunks) == 1
			stepName := fmt.Sprintf("analyze.map/s%d_unit_%s_chunk_%d_%d", sIdx+1, u.unit.key, cIdx+1, len(u.unit.chunks))
			submitLeaf(stepName, inputObj, func(stepCtx context.Context) chunkExecResult {
				return s.executeChunkWithSplit(
					stepCtx,
					resolvedModel,
					in.Prompt,
					cfg.outputSchema,
					cfg.validationSchema,
					chSlice,
					overlapMsgs,
					sess.replyAnchors,
					sess.openRows,
					u.unitHeader,
					sess.ref.ChannelID,
					sess.ref.SessionID,
					sess.channelLabel,
					sess.sessionName,
					sess.contacts,
					cfg.loc,
					cfg.tbl,
					cfg.nonSetIdentityFlds,
					u.resolvedSet,
					cfg.anchorDateFields,
					cfg.threadSetFields,
					sess.threadIndex,
					activeBucketPCFields(cfg),
					cfg.selectOptionGuidance,
					isBucketed,
					cIdx+1,
					maxChunkAttempts,
					true,
					workBudget,
					&strictDowngraded,
					nil,
					reserveReduceOnSplit,
					false,
				)
			}, func(res chunkExecResult) {
				doneCh <- taskCompletion{isReduce: false, sessIdx: sIdx, unitIdx: uIdx, chunkIdx: cIdx, res: res}
			})
		}

		if inFlight == 0 {
			if ctx.Err() == nil && (len(reduceQueue) > 0 || len(chunkQueue) > 0 || (loadedSessions < maxLoaded && nextSessionIdx < len(sessions))) {
				continue
			}
			break
		}

		comp := <-doneCh
		inFlight--
		sess := sessions[comp.sessIdx]
		u := sess.units[comp.unitIdx]

		if cfg.bucketizer == nil {
			if comp.res.err == nil {
				anyPhase1Succeeded = true
			}
			if comp.res.err == nil && len(comp.res.items) > 0 {
				if countProjectableItems(comp.res.items, sess.ref.ChannelID, cfg.tbl) == 0 {
					writeState.droppedItems += len(comp.res.items)
					markZeroProjectionFailure(u.unit.chunks[comp.chunkIdx], &comp.res, comp.chunkIdx+1)
				} else {
					sess.pendingWrites = append(sess.pendingWrites, multiPendingWrite{
						unit:       u,
						chunkIdx:   comp.chunkIdx,
						items:      comp.res.items,
						fallbackPC: comp.res.fallbackParticipantMask,
					})
					flushSessionWrites(sess, false)
				}
			}
			u.chunkResults[comp.chunkIdx] = comp.res
			u.chunksDone++
			if u.chunksDone == len(u.unit.chunks) {
				for ci, chSlice := range u.unit.chunks {
					res := u.chunkResults[ci]
					if res.err == nil || len(res.subFailures) > 0 || !isPoisonSplittableErr(res.err) || len(chSlice.Messages) <= minPoisonSplitMessages {
						continue
					}
					chCopy := chSlice
					chCopy.Messages = append([]model.Message(nil), chSlice.Messages...)
					deferredPoison = append(deferredPoison, deferredPoisonTask{
						sessIdx:     comp.sessIdx,
						unitIdx:     comp.unitIdx,
						chunkIdx:    ci,
						chSlice:     chCopy,
						contacts:    sess.contacts,
						threadIndex: sess.threadIndex,
						openRows:    sess.openRows,
					})
				}
				u.finished = true
				sess.unitsDone++
				if sess.unitsDone == len(sess.units) {
					releaseSessionMemory(sess)
				}
			}
			continue
		}

		if comp.isReduce {
			resCopy := comp.res
			u.reduceResult = &resCopy
			finalizeBucketRow(sess, u, comp.res)
			sess.unitsDone++
			if sess.unitsDone == len(sess.units) {
				releaseSessionMemory(sess)
			} else {
				flushSessionWrites(sess, false)
			}
			continue
		}

		u.chunkResults[comp.chunkIdx] = comp.res
		u.chunksDone++
		if u.chunksDone == len(u.unit.chunks) {
			hasFailure := false
			for _, cr := range u.chunkResults {
				if cr.err != nil || len(cr.subFailures) > 0 {
					hasFailure = true
					break
				}
			}
			if hasFailure {
				for i := range u.chunkResults {
					if u.chunkResults[i].reduceReserved {
						workBudget.Release(1)
						u.chunkResults[i].reduceReserved = false
					}
				}
				u.finished = true
				if len(u.unit.chunks) == 1 && comp.res.err != nil {
					u.finalErr = comp.res.err
				}
				sess.unitsDone++
				if sess.unitsDone == len(sess.units) {
					releaseSessionMemory(sess)
				}
			} else if len(u.unit.chunks) == 1 {
				if len(comp.res.items) > 1 {
					canReduce := comp.res.reduceReserved
					if !canReduce {
						canReduce = workBudget.TryReserve(1)
					}
					if canReduce {
						plannedSteps.Add(1)
						reduceQueue = append(reduceQueue, reduceTask{sessIdx: comp.sessIdx, unitIdx: comp.unitIdx})
					} else {
						u.finished = true
						u.finalErr = errors.ErrInvalidArgument.Newf(
							"bucket %s requires unit_reduce after split recovery, but analyze.map work budget (%d units) is exhausted",
							u.unit.key, maxMapWorkUnits,
						)
						sess.unitsDone++
						if sess.unitsDone == len(sess.units) {
							releaseSessionMemory(sess)
						}
					}
				} else {
					if comp.res.reduceReserved {
						workBudget.Release(1)
					}
					finalizeBucketRow(sess, u, comp.res)
					sess.unitsDone++
					if sess.unitsDone == len(sess.units) {
						releaseSessionMemory(sess)
					} else {
						flushSessionWrites(sess, false)
					}
				}
			} else {
				anyItems := false
				for _, cr := range u.chunkResults {
					if len(cr.items) > 0 {
						anyItems = true
						break
					}
				}
				if anyItems {
					reduceQueue = append(reduceQueue, reduceTask{sessIdx: comp.sessIdx, unitIdx: comp.unitIdx})
				} else {
					u.finished = true
					u.finalErr = errors.ErrInvalidArgument.Newf("bucket %s produced 0 rows (expected strictly 1 row)", u.unit.key)
					sess.unitsDone++
					if sess.unitsDone == len(sess.units) {
						releaseSessionMemory(sess)
					}
				}
			}
		}
	}

	if cfg.bucketizer == nil && len(deferredPoison) > 0 && ctx.Err() == nil {
		slices.SortFunc(deferredPoison, func(a, b deferredPoisonTask) int {
			if c := cmp.Compare(a.sessIdx, b.sessIdx); c != 0 {
				return c
			}
			if c := cmp.Compare(a.unitIdx, b.unitIdx); c != 0 {
				return c
			}
			return cmp.Compare(a.chunkIdx, b.chunkIdx)
		})
		poisonState := &poisonSplitState{
			hasSuccess:     anyPhase1Succeeded,
			probeRemaining: maxZeroSuccessPoisonSplitRequests,
		}
		for _, task := range deferredPoison {
			if ctx.Err() != nil {
				break
			}
			sess := sessions[task.sessIdx]
			u := sess.units[task.unitIdx]
			origRes := u.chunkResults[task.chunkIdx]
			recovered := s.bisectPoisonChunk(
				ctx,
				resolvedModel,
				in.Prompt,
				cfg.outputSchema,
				cfg.validationSchema,
				task.chSlice,
				origRes,
				task.openRows,
				u.unitHeader,
				sess.ref.ChannelID,
				sess.ref.SessionID,
				sess.channelLabel,
				sess.sessionName,
				task.contacts,
				cfg.loc,
				cfg.tbl,
				cfg.nonSetIdentityFlds,
				u.resolvedSet,
				cfg.anchorDateFields,
				cfg.threadSetFields,
				task.threadIndex,
				activeBucketPCFields(cfg),
				cfg.selectOptionGuidance,
				task.chunkIdx+1,
				workBudget,
				&strictDowngraded,
				poisonState,
				0,
			)
			if recovered.err == nil && len(recovered.items) > 0 {
				if countProjectableItems(recovered.items, sess.ref.ChannelID, cfg.tbl) == 0 {
					writeState.droppedItems += len(recovered.items)
					markZeroProjectionFailure(task.chSlice, &recovered, task.chunkIdx+1)
				} else if err := s.commitTableItemsWithFallback(ctx, writeState, sess.ref.ChannelID, recovered.items, recovered.fallbackParticipantMask, task.contacts); err != nil {
					if firstWriteErr == nil {
						firstWriteErr = err
					}
					u.chunkWrites[task.chunkIdx] = writeCommitState{committed: false, err: err}
				} else {
					u.chunkWrites[task.chunkIdx] = writeCommitState{committed: true}
				}
			}
			u.chunkResults[task.chunkIdx] = recovered
		}
	}

	if ctx.Err() != nil {
		for _, ct := range chunkQueue {
			sessions[ct.sessIdx].units[ct.unitIdx].chunkResults[ct.chunkIdx] = chunkExecResult{err: ctx.Err()}
		}
		for _, rt := range reduceQueue {
			u := sessions[rt.sessIdx].units[rt.unitIdx]
			if !u.finished {
				u.finished = true
				u.finalErr = ctx.Err()
			}
		}
		for _, sess := range sessions {
			if !sess.finished && !sess.loaded {
				sess.fetchErr = ctx.Err()
				sess.finished = true
			}
		}
	}
	for _, sess := range sessions {
		if len(sess.pendingWrites) > 0 {
			flushSessionWrites(sess, true)
		}
		if sess.loaded {
			releaseSessionMemory(sess)
		}
	}

	out := MapOutput{
		Table:            cfg.tablePath,
		SessionCoverages: make([]MapSessionCoverage, 0, len(sessions)),
		Chunks:           []MapChunkSummary{},
		FailedChunks:     []MapFailedChunk{},
	}

	aggCov := model.RangeCoverage{Complete: len(sessions) > 0}
	var sessionObs []model.RunAnalyzeCoverageObservation
	chunkSeq := 0
	for _, sess := range sessions {
		out.Stats.TotalMessages += sess.totalMessages
		out.Stats.FilteredMessages += sess.filteredMessages
		out.Stats.TotalChunks += sess.totalChunks
		out.SessionCoverages = append(out.SessionCoverages, MapSessionCoverage{
			ChannelID: sess.ref.ChannelID,
			SessionID: sess.ref.SessionID,
			Coverage:  sess.coverage,
		})
		if !sess.coverage.Complete || sess.fetchErr != nil || sess.budgetErr != nil {
			aggCov.Complete = false
			if aggCov.Reason == "" {
				aggCov.Reason = sess.coverage.Reason
			}
		}

		if sess.fetchErr != nil || sess.budgetErr != nil {
			errVal := sess.fetchErr
			if errVal == nil {
				errVal = sess.budgetErr
			}
			errMsg := formatChunkError(errVal)
			out.FailedSessions = append(out.FailedSessions, MapFailedSession{
				ChannelID: sess.ref.ChannelID,
				SessionID: sess.ref.SessionID,
				Error:     errMsg,
			})
			sessionObs = append(sessionObs, model.RunAnalyzeCoverageObservation{
				ChannelID:   sess.ref.ChannelID,
				SessionID:   sess.ref.SessionID,
				RawMsgIDs:   sess.rawMsgIDs,
				NoiseMsgIDs: sess.noiseMsgIDs,
				FailedGaps: []model.RunGapObservation{{
					Gap: model.RunGap{
						ChannelID: sess.ref.ChannelID,
						SessionID: sess.ref.SessionID,
						Start:     fetchStart.UTC().Format(time.RFC3339Nano),
						End:       fetchEnd.UTC().Format(time.RFC3339Nano),
						Error:     errMsg,
					},
				}},
				Complete:   false,
				RangeStart: fetchStart,
				RangeEnd:   fetchEnd,
			})
			continue
		}

		sessFirstErr := ""
		var sessSucceededIDs []string
		var sessFailedGapObs []model.RunGapObservation
		for _, u := range sess.units {
			if u.reduceResult != nil && u.reduceResult.usage != nil {
				out.Stats.Usage = addLLMUsage(out.Stats.Usage, u.reduceResult.usage)
			}
			unitFailedLogged := false
			unitWriteFailed := cfg.bucketizer != nil && writeState != nil && u.finalItem != nil && (!u.commitOK || u.commitErr != nil)
			unitWriteErrMsg := ""
			if unitWriteFailed {
				unitWriteErrMsg = formatTableWriteError(u.commitErr)
			}
			var unitSucceededIDs []string
			unitSucceededCount := 0
			for ci, chSlice := range u.unit.chunks {
				chunkSeq++
				res := u.chunkResults[ci]
				startISO := chSlice.RangeStart.UTC().Format(time.RFC3339Nano)
				endISO := chSlice.RangeEnd.UTC().Format(time.RFC3339Nano)
				if res.usage != nil {
					out.Stats.Usage = addLLMUsage(out.Stats.Usage, res.usage)
				}
				if unitWriteFailed {
					unitFailedLogged = true
					if sessFirstErr == "" {
						sessFirstErr = unitWriteErrMsg
					}
					out.Stats.FailedChunks++
					out.Stats.FailedMessages += u.chunkMsgCounts[ci]
					out.Chunks = append(out.Chunks, MapChunkSummary{
						Index:        chunkSeq,
						ChannelID:    sess.ref.ChannelID,
						SessionID:    sess.ref.SessionID,
						Start:        startISO,
						End:          endISO,
						StartMsgID:   chSlice.StartMsgID,
						EndMsgID:     chSlice.EndMsgID,
						MessageCount: u.chunkMsgCounts[ci],
						Status:       "failed",
						Usage:        res.usage,
						Error:        unitWriteErrMsg,
					})
					out.FailedChunks = append(out.FailedChunks, MapFailedChunk{
						Index:        chunkSeq,
						ChannelID:    sess.ref.ChannelID,
						SessionID:    sess.ref.SessionID,
						Start:        startISO,
						End:          endISO,
						StartMsgID:   chSlice.StartMsgID,
						EndMsgID:     chSlice.EndMsgID,
						MessageCount: u.chunkMsgCounts[ci],
						Error:        unitWriteErrMsg,
					})
					var gapMsgs []model.RunGapMessage
					if ci < len(u.chunkGapMsgs) {
						gapMsgs = u.chunkGapMsgs[ci]
					}
					sessFailedGapObs = append(sessFailedGapObs, model.RunGapObservation{
						Gap: model.RunGap{
							ChannelID:  sess.ref.ChannelID,
							SessionID:  sess.ref.SessionID,
							Start:      startISO,
							End:        endISO,
							StartMsgID: chSlice.StartMsgID,
							EndMsgID:   chSlice.EndMsgID,
							Error:      unitWriteErrMsg,
						},
						Messages: gapMsgs,
					})
					continue
				}
				fcStart := len(out.FailedChunks)
				gapObsStart := len(sessFailedGapObs)
				subFailedMsgs := 0
				for si, sf := range res.subFailures {
					sf.Index = chunkSeq
					sf.ChannelID = sess.ref.ChannelID
					sf.SessionID = sess.ref.SessionID
					out.Stats.FailedChunks++
					out.Stats.FailedMessages += sf.MessageCount
					subFailedMsgs += sf.MessageCount
					out.FailedChunks = append(out.FailedChunks, sf)
					if sessFirstErr == "" {
						sessFirstErr = sf.Error
					}
					var gapMsgs []model.RunGapMessage
					if si < len(res.subFailureMsgs) {
						gapMsgs = res.subFailureMsgs[si]
					}
					sessFailedGapObs = append(sessFailedGapObs, model.RunGapObservation{
						Gap: model.RunGap{
							ChannelID:  sess.ref.ChannelID,
							SessionID:  sess.ref.SessionID,
							Start:      sf.Start,
							End:        sf.End,
							StartMsgID: sf.StartMsgID,
							EndMsgID:   sf.EndMsgID,
							Error:      sf.Error,
						},
						Messages: gapMsgs,
					})
				}
				chunkWriteFailed := cfg.bucketizer == nil && writeState != nil && res.err == nil && len(res.items) > 0 && (ci >= len(u.chunkWrites) || !u.chunkWrites[ci].committed || u.chunkWrites[ci].err != nil)
				if len(res.subFailures) > 0 {
					unitFailedLogged = true
					errMsg := formatSubFailureError(res.subFailures)
					if chunkWriteFailed {
						var commitErr error
						if ci < len(u.chunkWrites) {
							commitErr = u.chunkWrites[ci].err
						}
						writeErrMsg := formatTableWriteError(commitErr)
						if sessFirstErr == "" {
							sessFirstErr = writeErrMsg
						}
						var allChunkGaps []model.RunGapMessage
						if ci < len(u.chunkGapMsgs) {
							allChunkGaps = u.chunkGapMsgs[ci]
						}
						runs := splitContiguousUnpersistedRuns(allChunkGaps, res.subFailureMsgs, res.succeededMsgIDs)
						if len(runs) == 0 {
							unpersistedCount := max(u.chunkMsgCounts[ci]-subFailedMsgs, 0)
							out.Stats.FailedChunks++
							out.Stats.FailedMessages += unpersistedCount
							out.FailedChunks = append(out.FailedChunks, MapFailedChunk{
								Index:        chunkSeq,
								ChannelID:    sess.ref.ChannelID,
								SessionID:    sess.ref.SessionID,
								Start:        startISO,
								End:          endISO,
								StartMsgID:   chSlice.StartMsgID,
								EndMsgID:     chSlice.EndMsgID,
								MessageCount: unpersistedCount,
								Error:        writeErrMsg,
							})
							sessFailedGapObs = append(sessFailedGapObs, model.RunGapObservation{
								Gap: model.RunGap{
									ChannelID:  sess.ref.ChannelID,
									SessionID:  sess.ref.SessionID,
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
									Index:        chunkSeq,
									ChannelID:    sess.ref.ChannelID,
									SessionID:    sess.ref.SessionID,
									Start:        gapStart,
									End:          gapEnd,
									StartMsgID:   gapStartID,
									EndMsgID:     gapEndID,
									MessageCount: len(run),
									Error:        writeErrMsg,
								})
								sessFailedGapObs = append(sessFailedGapObs, model.RunGapObservation{
									Gap: model.RunGap{
										ChannelID:  sess.ref.ChannelID,
										SessionID:  sess.ref.SessionID,
										Start:      gapStart,
										End:        gapEnd,
										StartMsgID: gapStartID,
										EndMsgID:   gapEndID,
										Error:      writeErrMsg,
									},
									Messages: run,
								})
							}
							sortChunkFailureEntries(allChunkGaps, out.FailedChunks[fcStart:], sessFailedGapObs[gapObsStart:])
						}
						out.Chunks = append(out.Chunks, MapChunkSummary{
							Index:        chunkSeq,
							ChannelID:    sess.ref.ChannelID,
							SessionID:    sess.ref.SessionID,
							Start:        startISO,
							End:          endISO,
							StartMsgID:   chSlice.StartMsgID,
							EndMsgID:     chSlice.EndMsgID,
							MessageCount: u.chunkMsgCounts[ci],
							Status:       "failed",
							Usage:        res.usage,
							Error:        errMsg + "; " + writeErrMsg,
						})
						continue
					}
					if sessFirstErr == "" {
						sessFirstErr = errMsg
					}
					if res.err == nil {
						unitSucceededCount += max(u.chunkMsgCounts[ci]-subFailedMsgs, 0)
						unitSucceededIDs = append(unitSucceededIDs, res.succeededMsgIDs...)
					}
					status := "failed"
					itemCount := 0
					if cfg.bucketizer == nil && res.err == nil {
						status = "succeeded"
						itemCount = len(res.rawItems)
						out.Stats.SucceededChunks++
						out.Stats.ExtractedItems += len(res.rawItems)
					}
					out.Chunks = append(out.Chunks, MapChunkSummary{
						Index:        chunkSeq,
						ChannelID:    sess.ref.ChannelID,
						SessionID:    sess.ref.SessionID,
						Start:        startISO,
						End:          endISO,
						StartMsgID:   chSlice.StartMsgID,
						EndMsgID:     chSlice.EndMsgID,
						MessageCount: u.chunkMsgCounts[ci],
						ItemCount:    itemCount,
						Status:       status,
						Summary:      res.summary,
						Usage:        res.usage,
						Error:        errMsg,
					})
					continue
				}
				if chunkWriteFailed {
					var commitErr error
					if ci < len(u.chunkWrites) {
						commitErr = u.chunkWrites[ci].err
					}
					writeErrMsg := formatTableWriteError(commitErr)
					unitFailedLogged = true
					if sessFirstErr == "" {
						sessFirstErr = writeErrMsg
					}
					out.Stats.FailedChunks++
					out.Stats.FailedMessages += u.chunkMsgCounts[ci]
					out.Chunks = append(out.Chunks, MapChunkSummary{
						Index:        chunkSeq,
						ChannelID:    sess.ref.ChannelID,
						SessionID:    sess.ref.SessionID,
						Start:        startISO,
						End:          endISO,
						StartMsgID:   chSlice.StartMsgID,
						EndMsgID:     chSlice.EndMsgID,
						MessageCount: u.chunkMsgCounts[ci],
						Status:       "failed",
						Usage:        res.usage,
						Error:        writeErrMsg,
					})
					out.FailedChunks = append(out.FailedChunks, MapFailedChunk{
						Index:        chunkSeq,
						ChannelID:    sess.ref.ChannelID,
						SessionID:    sess.ref.SessionID,
						Start:        startISO,
						End:          endISO,
						StartMsgID:   chSlice.StartMsgID,
						EndMsgID:     chSlice.EndMsgID,
						MessageCount: u.chunkMsgCounts[ci],
						Error:        writeErrMsg,
					})
					var gapMsgs []model.RunGapMessage
					if ci < len(u.chunkGapMsgs) {
						gapMsgs = u.chunkGapMsgs[ci]
					}
					sessFailedGapObs = append(sessFailedGapObs, model.RunGapObservation{
						Gap: model.RunGap{
							ChannelID:  sess.ref.ChannelID,
							SessionID:  sess.ref.SessionID,
							Start:      startISO,
							End:        endISO,
							StartMsgID: chSlice.StartMsgID,
							EndMsgID:   chSlice.EndMsgID,
							Error:      writeErrMsg,
						},
						Messages: gapMsgs,
					})
					continue
				}
				chunkErr := res.err
				if chunkErr == nil && cfg.bucketizer != nil && len(u.unit.chunks) == 1 && u.finalErr != nil {
					chunkErr = u.finalErr
				}
				if chunkErr != nil {
					unitFailedLogged = true
					errMsg := formatChunkError(chunkErr)
					if sessFirstErr == "" {
						sessFirstErr = errMsg
					}
					out.Stats.FailedChunks++
					out.Stats.FailedMessages += u.chunkMsgCounts[ci]
					out.Chunks = append(out.Chunks, MapChunkSummary{
						Index:        chunkSeq,
						ChannelID:    sess.ref.ChannelID,
						SessionID:    sess.ref.SessionID,
						Start:        startISO,
						End:          endISO,
						StartMsgID:   chSlice.StartMsgID,
						EndMsgID:     chSlice.EndMsgID,
						MessageCount: u.chunkMsgCounts[ci],
						Status:       "failed",
						Usage:        res.usage,
						Error:        errMsg,
					})
					out.FailedChunks = append(out.FailedChunks, MapFailedChunk{
						Index:        chunkSeq,
						ChannelID:    sess.ref.ChannelID,
						SessionID:    sess.ref.SessionID,
						Start:        startISO,
						End:          endISO,
						StartMsgID:   chSlice.StartMsgID,
						EndMsgID:     chSlice.EndMsgID,
						MessageCount: u.chunkMsgCounts[ci],
						Error:        errMsg,
					})
					var gapMsgs []model.RunGapMessage
					if ci < len(u.chunkGapMsgs) {
						gapMsgs = u.chunkGapMsgs[ci]
					}
					sessFailedGapObs = append(sessFailedGapObs, model.RunGapObservation{
						Gap: model.RunGap{
							ChannelID:  sess.ref.ChannelID,
							SessionID:  sess.ref.SessionID,
							Start:      startISO,
							End:        endISO,
							StartMsgID: chSlice.StartMsgID,
							EndMsgID:   chSlice.EndMsgID,
							Error:      errMsg,
						},
						Messages: gapMsgs,
					})
					continue
				}
				out.Stats.SucceededChunks++
				unitSucceededCount += u.chunkMsgCounts[ci]
				if ci < len(u.chunkGapMsgs) {
					for _, gm := range u.chunkGapMsgs[ci] {
						unitSucceededIDs = append(unitSucceededIDs, gm.ID)
					}
				}
				itemCount := len(res.rawItems)
				chunkSummary := res.summary
				if cfg.bucketizer != nil {
					itemCount = 0
					if len(u.unit.chunks) == 1 && u.finalItem != nil {
						itemCount = 1
					} else if len(res.rawItems) > 0 {
						itemCount = 1
					}
					if len(u.unit.chunks) == 1 && u.finalSummary != "" {
						chunkSummary = u.finalSummary
					}
				} else {
					out.Stats.ExtractedItems += len(res.rawItems)
				}
				out.Chunks = append(out.Chunks, MapChunkSummary{
					Index:        chunkSeq,
					ChannelID:    sess.ref.ChannelID,
					SessionID:    sess.ref.SessionID,
					Start:        startISO,
					End:          endISO,
					StartMsgID:   chSlice.StartMsgID,
					EndMsgID:     chSlice.EndMsgID,
					MessageCount: u.chunkMsgCounts[ci],
					ItemCount:    itemCount,
					Status:       "succeeded",
					Summary:      chunkSummary,
					Usage:        res.usage,
				})
			}
			if cfg.bucketizer != nil {
				if unitWriteFailed {
					continue
				}
				if u.finalItem != nil {
					out.Stats.ExtractedItems++
					out.Stats.SucceededMessages += unitSucceededCount
					sessSucceededIDs = append(sessSucceededIDs, unitSucceededIDs...)
				} else if u.finalErr != nil && !unitFailedLogged && len(u.unit.chunks) > 1 {
					firstCh := u.unit.chunks[0]
					lastCh := u.unit.chunks[len(u.unit.chunks)-1]
					startISO := firstCh.RangeStart.UTC().Format(time.RFC3339Nano)
					endISO := lastCh.RangeEnd.UTC().Format(time.RFC3339Nano)
					errMsg := formatChunkError(u.finalErr)
					if sessFirstErr == "" {
						sessFirstErr = errMsg
					}
					out.Stats.FailedChunks++
					out.Stats.FailedMessages += u.filteredCount
					out.FailedChunks = append(out.FailedChunks, MapFailedChunk{
						Index:        chunkSeq,
						ChannelID:    sess.ref.ChannelID,
						SessionID:    sess.ref.SessionID,
						Start:        startISO,
						End:          endISO,
						StartMsgID:   firstCh.StartMsgID,
						EndMsgID:     lastCh.EndMsgID,
						MessageCount: u.filteredCount,
						Error:        errMsg,
					})
					sessFailedGapObs = append(sessFailedGapObs, model.RunGapObservation{
						Gap: model.RunGap{
							ChannelID:  sess.ref.ChannelID,
							SessionID:  sess.ref.SessionID,
							Start:      startISO,
							End:        endISO,
							StartMsgID: firstCh.StartMsgID,
							EndMsgID:   lastCh.EndMsgID,
							Error:      errMsg,
						},
						Messages: u.unitGapMsgs,
					})
				} else {
					out.Stats.SucceededMessages += unitSucceededCount
					sessSucceededIDs = append(sessSucceededIDs, unitSucceededIDs...)
				}
			} else {
				out.Stats.SucceededMessages += unitSucceededCount
				sessSucceededIDs = append(sessSucceededIDs, unitSucceededIDs...)
			}
		}
		if sessFirstErr != "" {
			out.FailedSessions = append(out.FailedSessions, MapFailedSession{
				ChannelID: sess.ref.ChannelID,
				SessionID: sess.ref.SessionID,
				Error:     sessFirstErr,
			})
		}
		sessionObs = append(sessionObs, model.RunAnalyzeCoverageObservation{
			ChannelID:    sess.ref.ChannelID,
			SessionID:    sess.ref.SessionID,
			RawMsgIDs:    sess.rawMsgIDs,
			NoiseMsgIDs:  sess.noiseMsgIDs,
			SucceededIDs: sessSucceededIDs,
			FailedGaps:   sessFailedGapObs,
			Complete:     sess.coverage.Complete,
			RangeStart:   fetchStart,
			RangeEnd:     fetchEnd,
		})
	}
	if !aggCov.Complete && aggCov.Reason == "" {
		aggCov.Reason = "partial_sessions"
	}
	out.Coverage = &aggCov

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
		for _, obs := range sessionObs {
			collector.RecordAnalyzeCoverage(obs)
		}
		out.RunTotals, out.NetGaps = collector.CoverageSnapshot()
	}

	applyWriteStateToOutput(&out, writeState)
	if firstWriteErr != nil {
		return out, firstWriteErr
	}
	return out, nil
}
