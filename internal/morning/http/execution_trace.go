package http

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"

	agentmodel "github.com/vibeidle/morning/internal/agent/model"
	basehttp "github.com/vibeidle/morning/internal/base/http"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/model"
	scriptmodel "github.com/vibeidle/morning/internal/script/model"
	"github.com/vibeidle/morning/internal/trace"
	executionmodel "github.com/vibeidle/morning/internal/workflow/model"
)

// handleRunTrace gets a unified execution trace across steps, script calls, and agent entries.
//
//	@Summary		Get unified execution trace
//	@Description	Administrator only. Merges workflow step_runs, script_call_records (including morning.log and in-flight calls via pre-generated scriptReceiptID), and agent_session_entries (folding scriptCall-referenced entries to prevent duplicate LLM nodes) into a single chronologically ordered timeline with frozen originSummary.
//	@ID				getRunTrace
//	@Tags			Run
//	@Produce		json
//	@Param			runID	path		string	true	"Run TypeID"
//	@Success		200		{object}	SuccessResp[RunTraceResp]
//	@Failure		400		{object}	basehttp.Response	"Invalid input or ID"
//	@Failure		401		{object}	basehttp.Response	"Invalid credentials"
//	@Failure		403		{object}	basehttp.Response	"Valid user identity required"
//	@Failure		404		{object}	basehttp.Response	"Execution or record not found"
//	@Failure		default	{object}	basehttp.Response	"Storage or service error"
//	@Security		BearerAuth
//	@Security		CookieAuth
//	@Router			/api/v1/runs/{runID}/trace [get]
func (s *Service) handleRunTrace(c *gin.Context) {
	id, ok := runPath(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	tr, err := s.executions.RunTrace(ctx, id)
	if err != nil {
		basehttp.Fail(c, err)
		return
	}

	row := tr.Run
	cfg := tr.Config
	var installedStepID string
	timeline := make([]TraceNodeResp, 0, len(tr.Steps)+16)
	for _, st := range tr.Steps {
		if st.Step.Name == "installed_function" {
			installedStepID = string(st.Step.ID)
		}
		timeline = append(timeline, TraceNodeResp{
			ID:         string(st.Step.ID),
			ParentID:   extractParentID(st.Input),
			Kind:       "step",
			Name:       st.Step.Name,
			Status:     st.Step.Status,
			StartedAt:  localNonZero(st.Step.StartedAt),
			FinishedAt: localNonZero(st.Step.FinishedAt),
			DurationMs: computeDurationMs(st.Step.StartedAt, st.Step.FinishedAt),
			Usage:      extractUsageFromJSON(string(st.Output)),
			Input:      st.Input,
			Output:     st.Output,
			Error:      st.Step.Error,
		})
	}

	scriptCallByInput := map[base.AgentEntryID]string{}
	foldedUsageByScriptCall := map[string]*AgentUsageResp{}
	for _, entry := range tr.AgentEntries {
		if entry.Source == "input" && !entry.Execution.IsSQLNull() {
			if callID := model.ScriptCallRefFromExecution(entry.Execution.Bytes()); callID != "" {
				scriptCallByInput[entry.ID] = callID
			}
		}
	}
	for _, entry := range tr.AgentEntries {
		callID := scriptCallByInput[entry.InputEntryID]
		if callID == "" {
			continue
		}
		if entry.Role == "assistant" && entry.Source == "model" && !entry.Usage.IsSQLNull() {
			if u := decodeUsageResp(entry.Usage.Bytes()); u != nil {
				foldedUsageByScriptCall[callID] = addUsage(foldedUsageByScriptCall[callID], u)
			}
		}
	}

	seenReceiptIDs := map[string]bool{}
	seenTimelineIDs := map[string]bool{}
	for _, node := range timeline {
		seenTimelineIDs[node.ID] = true
	}
	appendScriptReceipt := func(rootReceiptID, attachParentID string, skipRootExecute bool) {
		if rootReceiptID == "" || seenReceiptIDs[rootReceiptID] {
			return
		}
		seenReceiptIDs[rootReceiptID] = true
		records := tr.ScriptRecords[rootReceiptID]
		recordByID := make(map[string]scriptmodel.Record, len(records))
		for _, rec := range records {
			recordByID[rec.ID] = rec
		}
		foldedLLMRequestUsage := map[string]*AgentUsageResp{}
		skippedRecords := map[string]bool{}
		for _, rec := range records {
			if rec.Name == "llm.request" && rec.ParentID != "" {
				if parent, ok := recordByID[rec.ParentID]; ok && parent.Name == "llm.generate" {
					skippedRecords[rec.ID] = true
					if u := extractUsageFromJSON(rec.Output); u != nil {
						foldedLLMRequestUsage[parent.ID] = addUsage(foldedLLMRequestUsage[parent.ID], u)
					}
				}
			}
		}
		for _, rec := range records {
			if skippedRecords[rec.ID] || seenTimelineIDs[rec.ID] {
				continue
			}
			if skipRootExecute && rec.ID == rootReceiptID && rec.Name == "execute" {
				seenTimelineIDs[rec.ID] = true
				continue
			}
			kind := scriptRecordKind(rec.Name)
			parentID := rec.ParentID
			if skipRootExecute && parentID == rootReceiptID && attachParentID != "" {
				parentID = attachParentID
			} else if parentID == "" && rec.ID == rec.RootID && attachParentID != "" {
				parentID = attachParentID
			}
			usage := extractUsageFromJSON(rec.Output)
			if usage == nil {
				usage = foldedLLMRequestUsage[rec.ID]
			}
			if usage == nil && rec.Name != "agent.run" {
				usage = foldedUsageByScriptCall[rec.ID]
			}
			seenTimelineIDs[rec.ID] = true
			timeline = append(timeline, TraceNodeResp{
				ID:         rec.ID,
				ParentID:   parentID,
				Kind:       kind,
				Name:       rec.Name,
				Status:     rec.Status,
				StartedAt:  localNonZero(rec.StartedAt),
				FinishedAt: localNonZero(rec.FinishedAt),
				DurationMs: computeDurationMs(rec.StartedAt, rec.FinishedAt),
				Usage:      usage,
				Input:      normalizeTraceJSON(rec.Input, false),
				Output:     normalizeTraceJSON(rec.Output, false),
				Error:      rec.Error,
			})
		}
	}

	if tr.ScriptReceiptID != "" {
		appendScriptReceipt(tr.ScriptReceiptID, installedStepID, false)
	}

	var standaloneEntries []agentmodel.Entry
	for _, entry := range tr.AgentEntries {
		if scriptCallByInput[entry.InputEntryID] != "" || scriptCallByInput[entry.ID] != "" {
			continue
		}
		standaloneEntries = append(standaloneEntries, entry)
	}
	contents := tr.AgentContents
	entryByID := make(map[base.AgentEntryID]agentmodel.Entry, len(standaloneEntries))
	for _, entry := range standaloneEntries {
		entryByID[entry.ID] = entry
	}
	for _, entry := range standaloneEntries {
		switch {
		case entry.Source == "input" && !entry.Execution.IsSQLNull():
			var exec agentmodel.Execution
			_ = json.Unmarshal(entry.Execution.Bytes(), &exec)
			started := cmp.Or(exec.StartedAt, entry.StartedAt, entry.CreatedAt)
			finished := cmp.Or(exec.FinishedAt, entry.FinishedAt)
			var out jsontext.Value
			if len(exec.OutputEntryIDs) > 0 {
				if finalEntry, ok := entryByID[exec.OutputEntryIDs[len(exec.OutputEntryIDs)-1]]; ok {
					out = contentJSON(contents, finalEntry.ContentID)
				}
			}
			timeline = append(timeline, TraceNodeResp{
				ID:         string(entry.ID),
				ParentID:   string(entry.StepRunID),
				Kind:       "agent_turn",
				Name:       "agent",
				Status:     cmp.Or(exec.Status, entry.Status, "running"),
				StartedAt:  localNonZero(started),
				FinishedAt: localNonZero(finished),
				DurationMs: computeDurationMs(started, finished),
				Input:      contentJSON(contents, entry.ContentID),
				Output:     out,
				Error:      cmp.Or(exec.Error, entry.Error),
			})
		case entry.Role == "assistant" && entry.Source == "model":
			started := cmp.Or(entry.StartedAt, entry.CreatedAt)
			var usage *AgentUsageResp
			if !entry.Usage.IsSQLNull() {
				usage = decodeUsageResp(entry.Usage.Bytes())
			}
			timeline = append(timeline, TraceNodeResp{
				ID:         string(entry.ID),
				ParentID:   string(entry.InputEntryID),
				Kind:       "llm",
				Name:       cmp.Or(entry.ReportedModel, entry.ModelID, "llm"),
				Status:     cmp.Or(entry.Status, "succeeded"),
				StartedAt:  localNonZero(started),
				FinishedAt: localNonZero(entry.FinishedAt),
				DurationMs: computeDurationMs(started, entry.FinishedAt),
				Usage:      usage,
				Input:      contentJSON(contents, entry.RequestContentID),
				Output:     contentJSON(contents, entry.ContentID),
				Error:      entry.Error,
			})
		case entry.Role == "tool":
			started := cmp.Or(entry.StartedAt, entry.CreatedAt)
			parentID := cmp.Or(string(entry.AssistantEntryID), string(entry.InputEntryID))
			toolOut := contentJSON(contents, entry.ContentID)
			seenTimelineIDs[string(entry.ID)] = true
			timeline = append(timeline, TraceNodeResp{
				ID:         string(entry.ID),
				ParentID:   parentID,
				Kind:       "tool",
				Name:       cmp.Or(entry.ToolID, "tool"),
				Status:     cmp.Or(entry.Status, "succeeded"),
				StartedAt:  localNonZero(started),
				FinishedAt: localNonZero(entry.FinishedAt),
				DurationMs: computeDurationMs(started, entry.FinishedAt),
				Input:      contentJSON(contents, entry.RequestContentID),
				Output:     toolOut,
				Error:      entry.Error,
			})
			if entry.ToolID == "execute" {
				if subReceiptID := extractExecuteReceiptID(toolOut); subReceiptID != "" {
					appendScriptReceipt(subReceiptID, string(entry.ID), true)
				}
			}
		}
	}

	slices.SortStableFunc(timeline, func(a, b TraceNodeResp) int {
		if !a.StartedAt.Equal(b.StartedAt) {
			if a.StartedAt.IsZero() {
				return 1
			}
			if b.StartedAt.IsZero() {
				return -1
			}
			if a.StartedAt.Before(b.StartedAt) {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.ID, b.ID)
	})

	originSummary := s.buildOriginSummary(ctx, row, cfg)
	var runUsage *AgentUsageResp
	var runGaps []RunGapResp
	if tr.Facts != nil {
		runUsage = usageRespFromLLM(tr.Facts.Usage)
		if len(tr.Facts.Gaps) > 0 {
			runGaps = make([]RunGapResp, 0, len(tr.Facts.Gaps))
			for _, g := range tr.Facts.Gaps {
				runGaps = append(runGaps, RunGapResp{
					ChannelID:  string(g.ChannelID),
					SessionID:  g.SessionID,
					Start:      g.Start,
					End:        g.End,
					StartMsgID: g.StartMsgID,
					EndMsgID:   g.EndMsgID,
					Error:      g.Error,
				})
			}
		}
	}
	artifacts := traceArtifactsResp(tr.Artifacts)
	basehttp.Success(c, RunTraceResp{
		Run: RunTraceRunResp{
			ID:                 string(row.ID),
			AutomationID:       row.AutomationID,
			ChannelID:          row.ChannelID,
			SessionID:          row.SessionID,
			OriginKind:         row.OriginKind,
			Status:             row.Status,
			Stage:              row.Stage,
			CompletedSteps:     row.CompletedSteps,
			TotalSteps:         row.TotalSteps,
			Error:              row.Error,
			Title:              row.Title,
			Summary:            row.Summary,
			InsertedRows:       row.InsertedRows,
			Usage:              runUsage,
			Gaps:               runGaps,
			AgentLoopSessionID: tr.AgentLoopSessionID,
			ContinuesRunID:     string(cfg.Origin.ContinuesRunID),
			ScriptReceiptID:    tr.ScriptReceiptID,
			DeadlineAt:         localNonZero(row.DeadlineAt),
			StartedAt:          localNonZero(row.StartedAt),
			FinishedAt:         localNonZero(row.FinishedAt),
			Result:             tr.Result,
			OriginSummary:      originSummary,
		},
		Timeline:  timeline,
		Artifacts: artifacts,
	})
}

func traceArtifactsResp(items []model.RunArtifact) []TraceArtifactResp {
	if len(items) == 0 {
		return nil
	}
	out := make([]TraceArtifactResp, 0, len(items))
	for _, item := range items {
		art := TraceArtifactResp{
			Kind:         item.Kind,
			NodeID:       item.NodeID,
			Path:         item.Path,
			Name:         item.Name,
			RowCount:     item.RowCount,
			InsertedRows: item.InsertedRows,
			UpdatedRows:  item.UpdatedRows,
			IsPrimary:    item.IsPrimary,
			Deleted:      item.Deleted,
			Content:      item.Content,
			Refs:         workspaceRefsResponse(item.Refs),
		}
		if len(item.Links) > 0 {
			art.Links = make([]WorkspaceLinkResp, 0, len(item.Links))
			for _, link := range item.Links {
				art.Links = append(art.Links, workspaceoutWorkspaceLink(link))
			}
		}
		out = append(out, art)
	}
	return out
}

func (s *Service) buildOriginSummary(ctx context.Context, row executionmodel.Run, cfg model.RunConfig) RunOriginSummaryResp {
	summary := RunOriginSummaryResp{
		AutomationName: cmp.Or(strings.TrimSpace(cfg.Name), strings.TrimSpace(row.Title)),
		AutomationID:   row.AutomationID,
		OriginKind:     cmp.Or(cfg.Origin.Kind, row.OriginKind),
		ChannelID:      cmp.Or(string(cfg.Origin.ChannelID), row.ChannelID),
		SessionID:      cmp.Or(cfg.Origin.SessionID, row.SessionID),
		MessageID:      cfg.Origin.MessageID,
		ContinuesRunID: string(cfg.Origin.ContinuesRunID),
	}
	if cfg.Action != nil {
		summary.ActionKind = cfg.Action.Kind
	} else if cfg.Plugin != nil {
		summary.ActionKind = "function"
	}
	if cfg.TriggerMessage != nil {
		summary.ChannelID = cmp.Or(string(cfg.TriggerMessage.ChannelID), summary.ChannelID)
		summary.SessionID = cmp.Or(cfg.TriggerMessage.SessionID, summary.SessionID)
		summary.MessageID = cmp.Or(cfg.TriggerMessage.ID, summary.MessageID)
		summary.SenderName = cfg.TriggerMessage.SenderName
		summary.MessageSnippet = truncateSnippet(cfg.TriggerMessage.Content, 160)
	}
	if s.channels != nil && summary.ChannelID != "" {
		if ch, err := s.channels.GetChannel(ctx, summary.ChannelID); err == nil {
			summary.ChannelName = cmp.Or(ch.Alias, ch.Name, ch.AccountID)
		}
		if summary.SessionID != "" {
			if sess, err := s.channels.GetSession(ctx, base.ChannelID(summary.ChannelID), summary.SessionID); err == nil {
				summary.SessionName = sess.Name
			}
		}
	}
	return summary
}

func truncateSnippet(text string, maxRunes int) string {
	clean := strings.TrimSpace(text)
	if clean == "" || utf8.RuneCountInString(clean) <= maxRunes {
		return clean
	}
	runes := []rune(clean)
	return string(runes[:maxRunes]) + "…"
}

func scriptRecordKind(name string) string {
	switch name {
	case "log":
		return "log"
	case "llm.generate", "llm.request":
		return "llm"
	case "agent.run":
		return "agent_turn"
	case "execute", "installed_function":
		return "script_call"
	default:
		return "tool"
	}
}

func extractParentID(raw jsontext.Value) string {
	if len(raw) == 0 {
		return ""
	}
	var obj struct {
		ParentID string `json:"parentID"`
	}
	if json.Unmarshal(raw, &obj) == nil {
		return obj.ParentID
	}
	return ""
}

func extractUsageFromJSON(raw string) *AgentUsageResp {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var envelope struct {
		Usage *llm.Usage `json:"usage"`
	}
	if json.Unmarshal([]byte(raw), &envelope) != nil || envelope.Usage == nil {
		return nil
	}
	u := envelope.Usage
	return &AgentUsageResp{
		Input:      u.Input,
		Output:     u.Output,
		CacheRead:  u.CacheRead,
		CacheWrite: u.CacheWrite,
		Reasoning:  u.Reasoning,
		Total:      u.Total,
	}
}

func decodeUsageResp(raw []byte) *AgentUsageResp {
	var u llm.Usage
	if json.Unmarshal(raw, &u) != nil {
		return nil
	}
	return &AgentUsageResp{
		Input:      u.Input,
		Output:     u.Output,
		CacheRead:  u.CacheRead,
		CacheWrite: u.CacheWrite,
		Reasoning:  u.Reasoning,
		Total:      u.Total,
	}
}

func addUsage(dst, src *AgentUsageResp) *AgentUsageResp {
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

func localNonZero(t time.Time) time.Time {
	if t.IsZero() {
		return t
	}
	return t.Local()
}

func computeDurationMs(start, finish time.Time) int64 {
	if start.IsZero() || finish.IsZero() {
		return 0
	}
	ms := finish.Sub(start).Milliseconds()
	if ms < 0 {
		return 0
	}
	return ms
}

func usageRespFromLLM(u *llm.Usage) *AgentUsageResp {
	if u == nil {
		return nil
	}
	return &AgentUsageResp{
		Input:      u.Input,
		Output:     u.Output,
		CacheRead:  u.CacheRead,
		CacheWrite: u.CacheWrite,
		Reasoning:  u.Reasoning,
		Total:      u.Total,
	}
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
