package execution

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	stderrors "errors"
	"maps"
	"slices"
	"strings"

	agentmodel "github.com/vibeidle/morning/internal/agent/model"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/model"
	scriptmodel "github.com/vibeidle/morning/internal/script/model"
	"github.com/vibeidle/morning/internal/trace"
	workflowmodel "github.com/vibeidle/morning/internal/workflow/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

// WorkspaceReader reads a single Workspace node view for terminal Run primary-artifact previews.
type WorkspaceReader interface {
	Read(context.Context, model.WorkspaceTarget) (model.WorkspaceNodeView, error)
}

// SetActiveRunOutputs injects the read-only live committed-output lookup for active Runs.
func (s *Service) SetActiveRunOutputs(fn func(base.RunID) []model.RunOutput) {
	s.activeRunOutputs = fn
}

// SetWorkspaceReader injects the narrow read-only Workspace reader for terminal primary-artifact previews.
func (s *Service) SetWorkspaceReader(ws WorkspaceReader) { s.workspace = ws }

type pageBounds struct {
	hasMoreBefore bool
	hasMoreAfter  bool
	beforeKey     string
	afterKey      string
}

func applyRunViewFilter(filter workflowmodel.RunFilter, view string) (workflowmodel.RunFilter, error) {
	switch view {
	case "", "all":
		return filter, nil
	case "reports":
		filter.HasPrimaryReportOnly = true
		filter.PrimaryReportRunKinds = []string{model.RunKindAnalysis}
		return filter, nil
	case "bots":
		if filter.BotID == "" {
			filter.HasBotOnly = true
		}
		return filter, nil
	default:
		return workflowmodel.RunFilter{}, errors.ErrInvalidArgument.New("Invalid run view filter")
	}
}

func (s *Service) listRunsLegacyPage(ctx context.Context, filter workflowmodel.RunFilter, after base.RunID, before string, limit int) ([]workflowmodel.Run, pageBounds, error) {
	rows, err := s.Runs(ctx, filter, after, before, limit)
	if err != nil {
		return nil, pageBounds{}, err
	}
	first, last := string(after), string(after)
	if before != "" && before != database.KeyPageEnd {
		first, last = before, before
	}
	if len(rows) > 0 {
		first, last = string(rows[0].ID), string(rows[len(rows)-1].ID)
	}
	var bounds pageBounds
	if first != "" {
		more, err := s.Runs(ctx, filter, "", first, 1)
		if err != nil {
			return nil, pageBounds{}, err
		}
		if len(more) > 0 {
			bounds.hasMoreBefore = true
			bounds.beforeKey = first
		}
	}
	if last != "" {
		more, err := s.Runs(ctx, filter, base.RunID(last), "", 1)
		if err != nil {
			return nil, pageBounds{}, err
		}
		if len(more) > 0 {
			bounds.hasMoreAfter = true
			bounds.afterKey = last
		}
	}
	return rows, bounds, nil
}

// ListRuns fuses Workbench segments, legacy pagination, view filtering, and batch hydration.
func (s *Service) ListRuns(ctx context.Context, q model.RunListQuery) (model.RunListResult, error) {
	limit := cmp.Or(q.Limit, 100)
	if limit < 1 || limit > 500 {
		return model.RunListResult{}, errors.ErrInvalidArgument
	}
	filter, err := applyRunViewFilter(q.Filter, q.View)
	if err != nil {
		return model.RunListResult{}, err
	}

	if q.After == "" && q.Before == "" {
		res, err := s.RunsWorkbench(ctx, filter, q.View, q.Cursor, limit)
		if err != nil {
			return model.RunListResult{}, err
		}
		out := model.RunListResult{
			Queued:                   res.Queued,
			QueuedTotal:              res.QueuedTotal,
			Runs:                     res.Runs,
			RunsTotal:                res.RunsTotal,
			UnrecordedTerminals:      res.UnrecordedTerminals,
			UnrecordedTerminalsTotal: res.UnrecordedTerminalsTotal,
			NextCursor:               res.NextCursor,
			BotNames:                 res.BotNames,
			ProducedAttentionCounts:  res.ProducedAttentionCounts,
		}
		if q.Cursor == "" {
			var legacyRows []workflowmodel.Run
			if res.NextCursor == "" {
				var hasMoreAfter bool
				legacyRows, hasMoreAfter, err = s.legacyFirstPageFromWorkbench(ctx, filter, res, limit)
				if err != nil {
					return model.RunListResult{}, err
				}
				out.HasMoreAfter = hasMoreAfter
				if hasMoreAfter && len(legacyRows) > 0 {
					out.AfterKey = string(legacyRows[len(legacyRows)-1].ID)
				}
			} else {
				var bounds pageBounds
				legacyRows, bounds, err = s.listRunsLegacyPage(ctx, filter, "", "", limit)
				if err != nil {
					return model.RunListResult{}, err
				}
				out.HasMoreBefore = bounds.hasMoreBefore
				out.HasMoreAfter = bounds.hasMoreAfter
				out.BeforeKey = bounds.beforeKey
				out.AfterKey = bounds.afterKey
			}
			if len(legacyRows) > 0 {
				hydratedIDs := make(map[base.RunID]struct{}, len(res.Queued)+len(res.Runs)+len(res.UnrecordedTerminals))
				for _, row := range res.Queued {
					hydratedIDs[row.ID] = struct{}{}
				}
				for _, row := range res.Runs {
					hydratedIDs[row.ID] = struct{}{}
				}
				for _, row := range res.UnrecordedTerminals {
					hydratedIDs[row.ID] = struct{}{}
				}
				var missing []workflowmodel.Run
				for _, row := range legacyRows {
					if _, ok := hydratedIDs[row.ID]; !ok {
						missing = append(missing, row)
					}
				}
				if len(missing) > 0 {
					extraBots, extraCounts, hErr := s.hydrateRuns(ctx, missing)
					if hErr != nil {
						return model.RunListResult{}, hErr
					}
					if out.BotNames == nil {
						out.BotNames = make(map[string]string, len(extraBots))
					} else {
						out.BotNames = maps.Clone(out.BotNames)
					}
					maps.Copy(out.BotNames, extraBots)
					if out.ProducedAttentionCounts == nil {
						out.ProducedAttentionCounts = make(map[base.RunID]int64, len(extraCounts))
					} else {
						out.ProducedAttentionCounts = maps.Clone(out.ProducedAttentionCounts)
					}
					maps.Copy(out.ProducedAttentionCounts, extraCounts)
				}
			}
			out.Items = legacyRows
		} else {
			out.Items = slices.Clone(res.Runs)
			slices.SortFunc(out.Items, func(a, b workflowmodel.Run) int { return cmp.Compare(a.ID, b.ID) })
		}
		return out, nil
	}

	rows, bounds, err := s.listRunsLegacyPage(ctx, filter, q.After, q.Before, limit)
	if err != nil {
		return model.RunListResult{}, err
	}
	botNames, attentionCounts, err := s.hydrateRuns(ctx, rows)
	if err != nil {
		return model.RunListResult{}, err
	}
	return model.RunListResult{
		Items:                   rows,
		HasMoreBefore:           bounds.hasMoreBefore,
		HasMoreAfter:            bounds.hasMoreAfter,
		BeforeKey:               bounds.beforeKey,
		AfterKey:                bounds.afterKey,
		BotNames:                botNames,
		ProducedAttentionCounts: attentionCounts,
	}, nil
}

// ListSteps paginates workflow steps for a Run and attaches Agent session inputs to returned items.
func (s *Service) ListSteps(ctx context.Context, runID base.RunID, after base.StepRunID, before string, limit int) (model.StepListResult, error) {
	rows, err := s.Steps(ctx, runID, after, before, limit)
	if err != nil {
		return model.StepListResult{}, err
	}
	first, last := string(after), string(after)
	if before != "" && before != database.KeyPageEnd {
		first, last = before, before
	}
	if len(rows) > 0 {
		first, last = string(rows[0].ID), string(rows[len(rows)-1].ID)
	}
	out := model.StepListResult{Items: make([]model.StepDetail, 0, len(rows))}
	if first != "" {
		more, err := s.Steps(ctx, runID, "", first, 1)
		if err != nil {
			return model.StepListResult{}, err
		}
		if len(more) > 0 {
			out.HasMoreBefore = true
			out.BeforeKey = first
		}
	}
	if last != "" {
		more, err := s.Steps(ctx, runID, base.StepRunID(last), "", 1)
		if err != nil {
			return model.StepListResult{}, err
		}
		if len(more) > 0 {
			out.HasMoreAfter = true
			out.AfterKey = last
		}
	}
	for _, row := range rows {
		detail, err := s.buildStepDetail(ctx, row, false)
		if err != nil {
			return model.StepListResult{}, err
		}
		out.Items = append(out.Items, detail)
	}
	return out, nil
}

// StepDetail loads one workflow step, its attached Agent inputs, and optional read-step manifest pagination.
func (s *Service) StepDetail(ctx context.Context, id base.StepRunID, outputPage int) (model.StepDetail, error) {
	if err := id.Validate(); err != nil {
		return model.StepDetail{}, err
	}
	if outputPage < 0 {
		return model.StepDetail{}, errors.ErrInvalidArgument
	}
	row, err := s.store.Step(ctx, id)
	if err != nil {
		return model.StepDetail{}, err
	}
	detail, err := s.buildStepDetail(ctx, row, true)
	if err != nil {
		return model.StepDetail{}, err
	}
	if model.IsReadMessagesStep(row.Name) && len(detail.Output) > 0 {
		var manifest struct {
			Pages    []base.TraceContentID `json:"pages"`
			Messages int64                 `json:"messages"`
		}
		if err := json.Unmarshal(detail.Output, &manifest); err != nil {
			return model.StepDetail{}, err
		}
		page := cmp.Or(outputPage, 1)
		if page > max(1, len(manifest.Pages)) {
			return model.StepDetail{}, errors.ErrInvalidArgument.New("Output page is out of range")
		}
		msgPage := &model.StepMessagesPage{
			Messages:   manifest.Messages,
			Page:       page,
			TotalPages: len(manifest.Pages),
			Items:      jsontext.Value(`[]`),
		}
		if len(manifest.Pages) > 0 {
			msgPage.Items, err = s.runContent(ctx, row.RunID, manifest.Pages[page-1])
			if err != nil {
				return model.StepDetail{}, err
			}
		}
		detail.MessagesPage = msgPage
	}
	return detail, nil
}

func (s *Service) buildStepDetail(ctx context.Context, row workflowmodel.StepRun, body bool) (model.StepDetail, error) {
	detail := model.StepDetail{Step: row}
	if s.agents != nil {
		inputs, err := s.agents.Store().StepInputs(ctx, row.ID)
		if err != nil {
			return detail, err
		}
		detail.AgentInputs = make([]model.StepAgentInput, 0, len(inputs))
		for _, input := range inputs {
			x, err := input.Execution.Decode[agentmodel.Execution]()
			if err != nil {
				return detail, err
			}
			detail.AgentInputs = append(detail.AgentInputs, model.StepAgentInput{
				SessionID:    input.SessionID,
				InputEntryID: input.ID,
				Status:       x.Status,
			})
		}
	}
	if body {
		var err error
		detail.Input, err = s.runContent(ctx, row.RunID, row.InputContentID)
		if err != nil {
			return detail, err
		}
		detail.Output, err = s.runContent(ctx, row.RunID, row.OutputContentID)
		if err != nil {
			return detail, err
		}
	}
	return detail, nil
}

func (s *Service) runContent(ctx context.Context, runID base.RunID, id base.TraceContentID) (jsontext.Value, error) {
	if id == "" {
		return nil, nil
	}
	c, err := s.Content(ctx, runID, id)
	if err != nil {
		return nil, err
	}
	if c.Format == "text" {
		return json.Marshal(c.Data)
	}
	return jsontext.Value(c.Data), nil
}

// RunDetail loads the hydrated domain detail for a single Run, including authoritative facts, targets, and up to 200 steps.
func (s *Service) RunDetail(ctx context.Context, id base.RunID) (model.RunDetail, error) {
	row, err := s.Run(ctx, id)
	if err != nil {
		return model.RunDetail{}, err
	}
	var result jsontext.Value
	if row.ResultContentID != "" {
		content, err := s.Content(ctx, id, row.ResultContentID)
		if err != nil {
			return model.RunDetail{}, err
		}
		result = jsontext.Value(content.Data)
	}
	hydration, err := s.runHydration(ctx, id, row.BotID)
	if err != nil {
		return model.RunDetail{}, err
	}
	var cfg model.RunConfig
	var scriptReceiptID string
	var continuesRunID base.RunID
	if !row.Config.IsSQLNull() {
		if json.Unmarshal(row.Config.Bytes(), &cfg) == nil {
			scriptReceiptID = cfg.ScriptReceiptID
			continuesRunID = cfg.Origin.ContinuesRunID
		}
	}
	facts, _, err := s.loadRunFacts(ctx, id, cfg, result)
	if err != nil {
		return model.RunDetail{}, err
	}
	var usage *llm.Usage
	if facts != nil {
		usage = facts.Usage
	}
	agentLoopSessionID := s.resolveLooseAgentLoopSessionID(ctx, id, cfg, facts, nil)
	targets, err := model.RunExecutionTargets(row.Config)
	if err != nil {
		return model.RunDetail{}, err
	}
	input, err := s.runContent(ctx, id, row.InputContentID)
	if err != nil {
		return model.RunDetail{}, err
	}
	steps, err := s.Steps(ctx, id, "", "", 201)
	if err != nil {
		return model.RunDetail{}, err
	}
	hasMoreSteps := len(steps) > 200
	if hasMoreSteps {
		steps = steps[:200]
	}
	stepDetails := make([]model.StepDetail, 0, len(steps))
	for _, step := range steps {
		if scriptReceiptID == "" && step.Name == "installed_function" && step.OutputContentID != "" {
			content, err := s.Content(ctx, id, step.OutputContentID)
			if err != nil {
				return model.RunDetail{}, err
			}
			scriptReceiptID, err = model.StepScriptReceipt(content.Data)
			if err != nil {
				return model.RunDetail{}, err
			}
		}
		sd, err := s.buildStepDetail(ctx, step, false)
		if err != nil {
			return model.RunDetail{}, err
		}
		stepDetails = append(stepDetails, sd)
	}
	return model.RunDetail{
		Run:                row,
		Hydration:          hydration,
		ScriptReceiptID:    scriptReceiptID,
		ContinuesRunID:     continuesRunID,
		AgentLoopSessionID: agentLoopSessionID,
		Usage:              usage,
		Targets:            targets,
		Input:              input,
		Result:             result,
		Steps:              stepDetails,
		HasMoreSteps:       hasMoreSteps,
	}, nil
}

// RunTrace loads authoritative facts, projected artifacts, and raw execution records needed to build a Run timeline.
func (s *Service) RunTrace(ctx context.Context, id base.RunID) (model.RunTrace, error) {
	row, err := s.Run(ctx, id)
	if err != nil {
		return model.RunTrace{}, err
	}
	var cfg model.RunConfig
	if !row.Config.IsSQLNull() {
		_ = json.Unmarshal(row.Config.Bytes(), &cfg)
	}
	var result jsontext.Value
	if row.ResultContentID != "" {
		content, err := s.Content(ctx, id, row.ResultContentID)
		if err != nil {
			return model.RunTrace{}, err
		}
		result = normalizeTraceJSON(content.Data, content.Format == "text")
	}

	var rawSteps []workflowmodel.StepRun
	var afterStep base.StepRunID
	for len(rawSteps) < 1000 {
		batch, err := s.Steps(ctx, id, afterStep, "", 200)
		if err != nil {
			return model.RunTrace{}, err
		}
		rawSteps = append(rawSteps, batch...)
		if len(batch) < 200 {
			break
		}
		afterStep = batch[len(batch)-1].ID
	}

	scriptReceiptID := cfg.ScriptReceiptID
	steps := make([]model.TraceStep, 0, len(rawSteps))
	for _, step := range rawSteps {
		input, err := s.runContent(ctx, id, step.InputContentID)
		if err != nil {
			return model.RunTrace{}, err
		}
		output, err := s.runContent(ctx, id, step.OutputContentID)
		if err != nil {
			return model.RunTrace{}, err
		}
		if step.Name == "installed_function" && scriptReceiptID == "" && len(output) > 0 {
			if rid, parseErr := model.StepScriptReceipt(string(output)); parseErr == nil && rid != "" {
				scriptReceiptID = rid
			}
		}
		steps = append(steps, model.TraceStep{Step: step, Input: input, Output: output})
	}

	var agentEntries []agentmodel.Entry
	if s.agents != nil {
		agentEntries, err = s.agents.Store().RunEntries(ctx, id)
		if err != nil {
			return model.RunTrace{}, err
		}
	}

	scriptCallByInput := map[base.AgentEntryID]string{}
	for _, entry := range agentEntries {
		if entry.Source == "input" && !entry.Execution.IsSQLNull() {
			if callID := model.ScriptCallRefFromExecution(entry.Execution.Bytes()); callID != "" {
				scriptCallByInput[entry.ID] = callID
			}
		}
	}
	var contentIDs []base.TraceContentID
	var standaloneEntries []agentmodel.Entry
	for _, entry := range agentEntries {
		if scriptCallByInput[entry.InputEntryID] != "" || scriptCallByInput[entry.ID] != "" {
			continue
		}
		standaloneEntries = append(standaloneEntries, entry)
		if entry.ContentID != "" {
			contentIDs = append(contentIDs, entry.ContentID)
		}
		if entry.RequestContentID != "" {
			contentIDs = append(contentIDs, entry.RequestContentID)
		}
	}
	contents := map[base.TraceContentID]trace.Content{}
	if len(contentIDs) > 0 && s.agents != nil {
		contents, err = s.agents.Store().ContentsByIDs(ctx, contentIDs)
		if err != nil {
			return model.RunTrace{}, err
		}
	}

	scriptRecords := map[string][]scriptmodel.Record{}
	loadReceipt := func(rootID string) error {
		if rootID == "" || s.scripts == nil {
			return nil
		}
		if _, loaded := scriptRecords[rootID]; loaded {
			return nil
		}
		records, recErr := s.scripts.RecordsByRoot(ctx, rootID)
		if recErr != nil {
			return recErr
		}
		scriptRecords[rootID] = records
		return nil
	}
	if err := loadReceipt(scriptReceiptID); err != nil {
		return model.RunTrace{}, err
	}
	for _, entry := range standaloneEntries {
		if entry.Role == "tool" && entry.ToolID == "execute" {
			if subReceiptID := extractExecuteReceiptID(contentJSON(contents, entry.ContentID)); subReceiptID != "" {
				if err := loadReceipt(subReceiptID); err != nil {
					return model.RunTrace{}, err
				}
			}
		}
	}

	facts, persistedFacts, err := s.loadRunFacts(ctx, id, cfg, result)
	if err != nil {
		return model.RunTrace{}, err
	}
	var factOutputs []model.RunOutput
	if facts != nil {
		factOutputs = facts.Outputs
	}
	if !persistedFacts && len(factOutputs) == 0 && model.IsTerminalRunStatus(row.Status) && !isUserControlledResultRun(cfg) {
		factOutputs = legacyDocWriteOutput(agentEntries, contents)
	}
	artifacts := s.buildTraceArtifacts(ctx, id, row.Status, factOutputs)
	agentLoopSessionID := s.resolveLooseAgentLoopSessionID(ctx, id, cfg, facts, agentEntries)

	return model.RunTrace{
		Run:                row,
		Config:             cfg,
		Result:             result,
		ScriptReceiptID:    scriptReceiptID,
		AgentLoopSessionID: agentLoopSessionID,
		Facts:              facts,
		Artifacts:          artifacts,
		Steps:              steps,
		AgentEntries:       agentEntries,
		AgentContents:      contents,
		ScriptRecords:      scriptRecords,
	}, nil
}

// ResolveContinueTarget loads the target Run and optional RunAssignment and resolves its
// resumable Agent loop session and prompt cache key under strict continuation semantics.
func (s *Service) ResolveContinueTarget(ctx context.Context, runID base.RunID) (model.ContinueRunTarget, error) {
	if err := runID.Validate(); err != nil {
		return model.ContinueRunTarget{}, err
	}
	row, assignment, err := s.loadRunWithAssignment(ctx, runID)
	if err != nil {
		return model.ContinueRunTarget{}, err
	}
	out := model.ContinueRunTarget{Run: row, Assignment: assignment}
	if row.RunKind == model.RunKindTrial || !model.IsTerminalRunStatus(row.Status) {
		return out, nil
	}
	var cfg model.RunConfig
	if !row.Config.IsSQLNull() {
		parsed, decErr := row.Config.Decode[model.RunConfig]()
		if decErr != nil {
			return out, nil
		}
		cfg = parsed
	}
	if (cfg.Governance != nil && cfg.Governance.DryRun) || cfg.Action == nil || cfg.Action.Kind != "agent" {
		return out, nil
	}
	sessionID, cacheKey, err := s.resolveStrictAgentSession(ctx, runID, row.AutomationID, cfg)
	if err != nil {
		return model.ContinueRunTarget{}, err
	}
	out.SessionID = sessionID
	out.CacheKey = cacheKey
	return out, nil
}

func (s *Service) resolveStrictAgentSession(ctx context.Context, runID base.RunID, automationID string, cfg model.RunConfig) (base.AgentSessionID, string, error) {
	var sessionID base.AgentSessionID
	if factsContent, found, err := s.store.RunFacts(ctx, runID); err != nil {
		return "", "", err
	} else if found {
		var facts model.RunFacts
		if json.Unmarshal([]byte(factsContent.Data), &facts) == nil && facts.AgentLoopSessionID != "" {
			sessionID = base.AgentSessionID(facts.AgentLoopSessionID)
		}
	}
	if sessionID == "" && cfg.AgentLoopSessionID != "" {
		sessionID = cfg.AgentLoopSessionID
	}

	var entryCacheKey string
	if s.agents != nil && (sessionID == "" || cfg.CacheKey == "") {
		entries, err := s.agents.Store().RunEntries(ctx, runID)
		if err != nil {
			return "", "", err
		}
		for _, entry := range entries {
			if entry.Source != "input" || entry.Execution.IsSQLNull() {
				continue
			}
			var exec struct {
				Config struct {
					CacheKey   string `json:"cacheKey"`
					References []struct {
						Ref string `json:"ref"`
						ID  string `json:"id"`
					} `json:"references"`
				} `json:"config"`
			}
			if json.Unmarshal(entry.Execution.Bytes(), &exec) == nil {
				isScriptCall := false
				for _, ref := range exec.Config.References {
					if ref.Ref == "scriptCall" && ref.ID != "" {
						isScriptCall = true
						break
					}
				}
				if isScriptCall {
					continue
				}
				if sessionID == "" && entry.SessionID != "" {
					sessionID = entry.SessionID
				}
				if entryCacheKey == "" && exec.Config.CacheKey != "" {
					entryCacheKey = exec.Config.CacheKey
				}
				break
			}
		}
	}

	cacheKey := cmp.Or(cfg.CacheKey, entryCacheKey)
	if cacheKey == "" {
		switch {
		case automationID != "":
			cacheKey = "automation:" + automationID
		case sessionID != "":
			cacheKey = "agent-session:" + string(sessionID)
		}
	}
	return sessionID, cacheKey, nil
}

func (s *Service) resolveLooseAgentLoopSessionID(ctx context.Context, runID base.RunID, cfg model.RunConfig, facts *model.RunFacts, entries []agentmodel.Entry) string {
	if facts != nil && facts.AgentLoopSessionID != "" {
		return facts.AgentLoopSessionID
	}
	if cfg.AgentLoopSessionID != "" {
		return string(cfg.AgentLoopSessionID)
	}
	if cfg.Action == nil || cfg.Action.Kind != "agent" {
		return ""
	}
	if entries == nil && s.agents != nil {
		loaded, err := s.agents.Store().RunEntries(ctx, runID)
		if err == nil {
			entries = loaded
		}
	}
	for _, entry := range entries {
		if entry.Source != "input" || entry.SessionID == "" {
			continue
		}
		if !entry.Execution.IsSQLNull() && model.ScriptCallRefFromExecution(entry.Execution.Bytes()) != "" {
			continue
		}
		return string(entry.SessionID)
	}
	return ""
}

func isUserControlledResultRun(cfg model.RunConfig) bool {
	if cfg.Action != nil && cfg.Action.Kind == "script" {
		return true
	}
	if cfg.Plugin != nil {
		return true
	}
	return false
}

// loadRunFacts reads authoritative RunFacts persisted alongside FinishRun.
// Only legacy non-script/non-plugin (agent) records without run_facts fall back to result JSON;
// script and installed-function business return values can never spoof outputs or usage.
func (s *Service) loadRunFacts(ctx context.Context, runID base.RunID, cfg model.RunConfig, result jsontext.Value) (*model.RunFacts, bool, error) {
	content, found, err := s.store.RunFacts(ctx, runID)
	if err != nil {
		return nil, false, err
	}
	if found {
		var facts model.RunFacts
		if json.Unmarshal([]byte(content.Data), &facts) == nil {
			return &facts, true, nil
		}
		return &model.RunFacts{}, true, nil
	}
	if isUserControlledResultRun(cfg) || len(result) == 0 || result.Kind() != '{' {
		return nil, false, nil
	}
	var legacy model.RunFacts
	if json.Unmarshal(result, &legacy) != nil {
		return nil, false, nil
	}
	if len(legacy.Outputs) == 0 && legacy.Usage == nil && legacy.InsertedRows == 0 {
		return nil, false, nil
	}
	return &legacy, false, nil
}

// legacyDocWriteOutput recovers the last succeeded document write from agent entries for legacy Runs without run_facts.
func legacyDocWriteOutput(entries []agentmodel.Entry, contents map[base.TraceContentID]trace.Content) []model.RunOutput {
	var fallback *model.RunOutput
	for _, entry := range slices.Backward(entries) {
		if entry.Role != "tool" || entry.ToolID != "doc.write" || entry.Error != "" || (entry.Status != "" && entry.Status != "succeeded") {
			continue
		}
		var req struct {
			Path      string `json:"path"`
			Mkdir     bool   `json:"mkdir"`
			Arguments *struct {
				Path  string `json:"path"`
				Mkdir bool   `json:"mkdir"`
			} `json:"arguments"`
		}
		if rawReq := unwrapToolJSON(contentJSON(contents, entry.RequestContentID)); len(rawReq) > 0 && rawReq.Kind() == '{' {
			_ = json.Unmarshal(rawReq, &req)
		}
		if req.Mkdir || (req.Arguments != nil && req.Arguments.Mkdir) {
			continue
		}
		docPath := strings.TrimSpace(req.Path)
		if docPath == "" && req.Arguments != nil {
			docPath = strings.TrimSpace(req.Arguments.Path)
		}
		var nodeID base.WorkspaceNodeID
		if rawOut := unwrapToolJSON(contentJSON(contents, entry.ContentID)); len(rawOut) > 0 && rawOut.Kind() == '{' {
			var res struct {
				Status string `json:"status"`
				Items  []struct {
					NodeID base.WorkspaceNodeID `json:"nodeID"`
					Path   string               `json:"path"`
					Kind   string               `json:"kind"`
				} `json:"items"`
			}
			if json.Unmarshal(rawOut, &res) == nil {
				if res.Status != "" && res.Status != "committed" {
					continue
				}
				for _, item := range res.Items {
					if item.Kind == "directory" {
						continue
					}
					if item.NodeID != "" {
						nodeID = item.NodeID
					}
					if p := strings.TrimSpace(item.Path); p != "" {
						docPath = p
					}
				}
			}
		}
		if nodeID == "" && docPath == "" {
			continue
		}
		candidate := model.RunOutput{NodeID: nodeID, Kind: "document", Path: docPath}
		if !strings.EqualFold(model.ArtifactDisplayName(docPath, "document"), "ANALYZE") {
			return []model.RunOutput{candidate}
		}
		if fallback == nil {
			fallback = &candidate
		}
	}
	if fallback != nil {
		return []model.RunOutput{*fallback}
	}
	return nil
}

// buildTraceArtifacts projects authoritative Run outputs into trace artifacts.
// Active Runs read live metadata from ActiveRunOutputs (falling back to persisted facts) with 0 workspace reads.
func (s *Service) buildTraceArtifacts(ctx context.Context, runID base.RunID, status string, persistedOutputs []model.RunOutput) []model.RunArtifact {
	outputs := persistedOutputs
	if !model.IsTerminalRunStatus(status) && s.activeRunOutputs != nil {
		if live := s.activeRunOutputs(runID); len(live) > 0 {
			outputs = live
		}
	}
	if len(outputs) == 0 {
		return nil
	}

	out := make([]model.RunArtifact, 0, len(outputs))
	primaryOutputIdx := model.PrimaryReportIndex(outputs)
	primaryIdx := -1
	for origIdx, item := range outputs {
		if item.Kind != "document" && item.Kind != "table" && item.Kind != "dashboard" {
			continue
		}
		cleanPath := strings.TrimSpace(item.Path)
		nodeID := string(item.NodeID)
		if cleanPath == "" && nodeID == "" {
			continue
		}
		displayPath := cleanPath
		if displayPath == "" {
			displayPath = nodeID
		}
		art := model.RunArtifact{
			Kind:         item.Kind,
			NodeID:       nodeID,
			Path:         displayPath,
			Name:         model.ArtifactDisplayName(displayPath, item.Kind),
			RowCount:     item.Inserted + item.Updated,
			InsertedRows: item.Inserted,
			UpdatedRows:  item.Updated,
		}
		idx := len(out)
		out = append(out, art)
		if origIdx == primaryOutputIdx {
			primaryIdx = idx
		}
	}
	if len(out) == 0 {
		return nil
	}
	if primaryIdx >= 0 {
		out[primaryIdx].IsPrimary = true
	}

	if !model.IsTerminalRunStatus(status) || primaryIdx < 0 || s.workspace == nil {
		return out
	}

	primary := &out[primaryIdx]
	var (
		view    model.WorkspaceNodeView
		readErr error
		tried   bool
	)
	if primary.NodeID != "" {
		if base.WorkspaceNodeID(primary.NodeID).Validate() == nil {
			tried = true
			view, readErr = s.workspace.Read(ctx, model.WorkspaceTarget{
				Ref: &model.WorkspaceBinding{NodeID: base.WorkspaceNodeID(primary.NodeID)},
			})
			if readErr != nil {
				if failure, ok := stderrors.AsType[*model.WorkspaceError](readErr); ok && failure.Code == "not_found" {
					primary.Deleted = true
				}
			}
		}
	} else if primary.Path != "" {
		tried = true
		view, readErr = s.workspace.Read(ctx, model.WorkspaceTarget{Path: primary.Path})
	}
	if tried && readErr == nil {
		if view.Node.ID != "" {
			primary.NodeID = string(view.Node.ID)
		}
		if view.Path != "" {
			primary.Path = view.Path
			primary.Name = model.ArtifactDisplayName(view.Path, primary.Kind)
		}
		if view.Node.Kind == "document" {
			primary.Content = view.Node.Content
			primary.Links = view.Links
			primary.Refs = view.Refs
		}
	}
	return out
}

func normalizeTraceJSON(raw string, forceText bool) jsontext.Value {
	if raw == "" {
		return nil
	}
	if !forceText && jsontext.Value(raw).IsValid() {
		return jsontext.Value(raw)
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return nil
	}
	return encoded
}

func contentJSON(contents map[base.TraceContentID]trace.Content, id base.TraceContentID) jsontext.Value {
	if id == "" {
		return nil
	}
	c, ok := contents[id]
	if !ok {
		return nil
	}
	return normalizeTraceJSON(c.Data, c.Format == "text")
}

func unwrapToolJSON(raw jsontext.Value) jsontext.Value {
	switch raw.Kind() {
	case '[':
		var msgs []llm.Message
		if json.Unmarshal(raw, &msgs) == nil {
			for _, msg := range slices.Backward(msgs) {
				if text := strings.TrimSpace(msg.Text()); text != "" {
					if v := jsontext.Value(text); v.IsValid() {
						return v
					}
				}
			}
		}
	case '"':
		var s string
		if json.Unmarshal(raw, &s) == nil {
			s = strings.TrimSpace(s)
			if v := jsontext.Value(s); s != "" && v.IsValid() {
				return v
			}
		}
	case '{':
		return raw
	}
	return nil
}

func extractExecuteReceiptID(raw jsontext.Value) string {
	out := unwrapToolJSON(raw)
	if len(out) == 0 || out.Kind() != '{' {
		return ""
	}
	var res struct {
		ReceiptID string `json:"receiptID"`
	}
	if json.Unmarshal(out, &res) != nil {
		return ""
	}
	return strings.TrimSpace(res.ReceiptID)
}
