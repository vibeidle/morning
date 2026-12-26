package chat

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/agent"
	agentmodel "github.com/vibeidle/morning/internal/agent/model"
	"github.com/vibeidle/morning/internal/agent/tool"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/model"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/internal/trace"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/xlog"
)

// block is a content block before projection. Both streaming and rebuilt rows skip omitted parts before
// numbering IDs within an entry and positions across the message.
type block struct {
	entry  base.AgentEntryID
	index  int
	kind   string
	status string
	time   time.Time
	text   string
	data   model.SubmessageData
}

// projectEvent records a block's first appearance with a running row, replacing the whole row on completion.
// Streaming indexes may differ from final Parts indexes; final projection recalculates by entry and replaces all blocks for this step.
func (a *access) projectEvent(ctx context.Context, entryID base.AgentEntryID, event llm.Event) {
	if a.turnID == "" || entryID == "" || event.Kind == llm.PartToolCall {
		return
	}
	if a.started == nil {
		a.started = map[base.AgentEntryID]map[int]bool{}
	}
	indexes := a.started[entryID]
	if indexes == nil {
		indexes = map[int]bool{}
		a.started[entryID] = indexes
	}
	if indexes[event.Index] {
		return
	}
	indexes[event.Index] = true
	kind := model.SubmessageTypeText
	if event.Kind == llm.PartReasoning {
		kind = model.SubmessageTypeReasoning
	}
	row := model.Submessage{
		SessionID: chatSessionRef(a.cfg).SessionID, MessageID: a.turnID,
		Position: a.blocks + int64(event.Index), ID: blockID(entryID, event.Index), Step: string(entryID),
		Time: sqltype.NormalizeTime(time.Now()), Type: kind, Status: model.MessageStatusRunning,
	}
	if err := normalizeRow(&row); err != nil {
		a.logProjection(ctx, err)
		return
	}
	if err := a.s.store.SaveSubmessage(ctx, row); err != nil {
		a.logProjection(ctx, err)
		return
	}
	a.publishSubmessage(row)
}

func (a *access) publishSubmessage(row model.Submessage) {
	if a.turnID == "" {
		return
	}
	a.publish(model.ChatEvent{Type: "submessage", MessageID: a.turnID, Submessage: &row})
}

// projectModel replaces this call's blocks with final response Parts; empty bodies and redacted reasoning produce no blocks.
func (a *access) projectModel(ctx context.Context, entryID base.AgentEntryID, parts []llm.Part, usage *llm.Usage, callErr error, started time.Time) {
	if a.turnID == "" || entryID == "" {
		return
	}
	if a.toolBlocks == nil {
		a.toolBlocks = map[string]string{}
	}
	rows, err := a.modelRows(entryID, parts, usage, modelStatus(callErr), started, a.blocks)
	if err != nil {
		a.logProjection(ctx, err)
		return
	}
	if err := a.s.store.ReplaceSubmessagesStep(ctx, chatSessionRef(a.cfg).SessionID, a.turnID, string(entryID), rows); err != nil {
		a.logProjection(ctx, err)
		return
	}
	for _, row := range rows {
		a.publishSubmessage(row)
	}
	a.blocks += int64(len(rows))
}

// projectToolResult replaces the tool block identified by AssistantEntryID + ProviderCallID; it is called once after AfterTool.
func (a *access) projectToolResult(ctx context.Context, result agent.ToolProjection) {
	if a.turnID == "" {
		return
	}
	id := a.toolBlocks[toolKey(result.AssistantEntryID, result.ProviderCallID)]
	if id == "" {
		return
	}
	row, err := a.s.store.Submessage(ctx, chatSessionRef(a.cfg).SessionID, a.turnID, id)
	if err != nil {
		a.logProjection(ctx, err)
		return
	}
	data, err := row.DecodeSubmessageData()
	if err != nil {
		a.logProjection(ctx, err)
		return
	}
	data.Output, data.Error = redactProjectedOutput(cmp.Or(result.RawOutput, result.Error)), result.Error
	if len(result.Metadata) != 0 {
		var facts model.ExecutionFacts
		if err := json.Unmarshal(result.Metadata, &facts); err != nil {
			a.logProjection(ctx, err)
			return
		}
		data.ScriptReceiptID = facts.ScriptReceiptID
		data.Targets = facts.Targets
		data.Outcome = facts.Outcome
		data.TruncatedBytes = facts.TruncatedBytes
		if facts.TruncatedBytes > 0 {
			data.OutputTruncated = true
		}
	}
	if result.ToolID != "" {
		data.Name, data.Arguments = result.ToolID, redactProjectedJSON(result.Arguments)
		data.Title = toolTitle(data.Name, string(data.Arguments))
		if data.Kind == "" || data.Kind == "other" {
			if resolved := cmp.Or(a.toolKinds[data.Name], a.s.toolKindByName(ctx, data.Name)); resolved != "" {
				data.Kind = resolved
			}
		}
	}
	if result.DurationMs > 0 {
		data.DurationMs = result.DurationMs
	}
	row.Status = entryStatus(result.Status)
	if row.Data, err = model.EncodeSubmessageData(data); err != nil {
		a.logProjection(ctx, err)
		return
	}
	if err := normalizeRow(&row); err != nil {
		a.logProjection(ctx, err)
		return
	}
	if err := a.s.store.SaveSubmessage(ctx, row); err != nil {
		a.logProjection(ctx, err)
		return
	}
	a.publishSubmessage(row)
}

// modelRows converts one model call's output to blocks; usage attaches to the step's first block.
func (a *access) modelRows(entryID base.AgentEntryID, parts []llm.Part, usage *llm.Usage, status string, started time.Time, position int64) ([]model.Submessage, error) {
	candidates := make([]block, 0, len(parts))
	for index, part := range parts {
		item := block{entry: entryID, index: index, status: status, time: started}
		if err := blockFromPart(&item, part); err != nil || item.kind != model.SubmessageTypeTool && item.text == "" {
			continue
		}
		candidates = append(candidates, item)
	}
	rows := make([]model.Submessage, 0, len(candidates))
	for i, item := range candidates {
		if i == 0 && usage != nil {
			item.data.Usage = turnUsage(*usage)
		}
		if item.data.Kind == "" {
			item.data.Kind = a.toolKinds[item.data.Name]
		}
		item.index = i
		row, err := buildRow(chatSessionRef(a.cfg).SessionID, a.turnID, position+int64(i), item)
		if err != nil {
			return nil, err
		}
		if item.kind == model.SubmessageTypeTool && item.data.CallID != "" && item.data.Name != "" {
			a.toolBlocks[toolKey(entryID, item.data.CallID)] = row.ID
		}
		rows = append(rows, row)
	}
	return rows, nil
}

// projectCompaction writes the activated compaction summary as a separate reply segment with one compaction block.
func (a *access) projectCompaction(ctx context.Context, entry agentmodel.Entry, summary string) {
	if a.turnID == "" || !a.opened || strings.TrimSpace(summary) == "" {
		return
	}
	at := sqltype.NormalizeTime(time.Now())
	if !at.After(a.startedAt) {
		at = a.startedAt.Add(time.Microsecond)
	}
	turn := &model.TurnSummary{StartedAt: entry.StartedAt.Local(), DurationMs: entry.FinishedAt.Sub(entry.StartedAt).Milliseconds(), Model: entry.ReportedModel, ChangedFileCount: 0}
	if !entry.Usage.IsSQLNull() {
		if usage, err := entry.Usage.Decode[llm.Usage](); err == nil {
			turn.Usage = turnUsage(usage)
		}
	}
	payload, err := sqltype.EncodeJSON(model.BuiltinMessageData{TaskIDs: a.taskIDs, RunIDs: a.runIDs, ResultFiles: []base.FileID{}, Turn: turn, ProjectionVersion: model.ChatProjectionVersion})
	if err != nil {
		a.logProjection(ctx, err)
		return
	}
	value := model.ChatMessage{ID: string(base.NewBuiltinMessageID()), SessionID: chatSessionRef(a.cfg).SessionID, ReplyTo: a.inputID, SenderID: "assistant", SenderName: "morning", IsSelf: false, Status: model.MessageStatusSucceeded, Type: base.MessageTypeText, Content: "The context has been compacted.", Time: at, Payload: payload}
	saved, err := a.s.appendMessage(ctx, value)
	if err != nil {
		a.logProjection(ctx, err)
		return
	}
	row, err := buildRow(chatSessionRef(a.cfg).SessionID, saved.ID, 0, block{entry: entry.ID, kind: model.SubmessageTypeCompaction, status: model.MessageStatusSucceeded, time: entry.StartedAt, text: summary, data: model.SubmessageData{Usage: turn.Usage}})
	if err != nil {
		a.logProjection(ctx, err)
		return
	}
	if err := a.s.store.SaveSubmessage(ctx, row); err != nil {
		a.logProjection(ctx, err)
		return
	}
	a.publish(model.ChatEvent{Type: "submessage", MessageID: saved.ID, Submessage: &row})
	a.publish(model.ChatEvent{Type: "message", Message: &saved})
}

// reconcileSegment reconciles at startup: find execution records from remaining blocks' steps and rebuild whole groups by entry.
// InterruptRunning already marked entries interrupted, so rebuilt blocks have terminal state; without blocks there is nothing to rebuild.
func (s *Service) reconcileSegment(ctx context.Context, message model.ChatMessage) ([]model.Submessage, bool) {
	steps, err := s.store.SubmessageSteps(ctx, message.SessionID, message.ID)
	if err != nil {
		s.logProjection(ctx, err)
		return nil, false
	}
	for _, step := range steps {
		id := base.AgentEntryID(step)
		if id.Validate() != nil {
			continue
		}
		entry, err := s.agents.Store().Entry(ctx, id)
		if err != nil || entry.InputEntryID == "" {
			continue
		}
		boundary, err := s.segmentBoundary(ctx, entry.InputEntryID, message.ReplyTo)
		if err != nil {
			s.logProjection(ctx, err)
			return nil, false
		}
		entries, err := s.runEntries(ctx, entry.SessionID, entry.InputEntryID, boundary)
		if err != nil {
			s.logProjection(ctx, err)
			return nil, false
		}
		rows, err := s.entryRows(ctx, message.SessionID, message.ID, entries, nil)
		if err != nil {
			s.logProjection(ctx, err)
			return nil, false
		}
		if err := s.store.ReplaceSubmessages(ctx, message.SessionID, message.ID, rows); err != nil {
			s.logProjection(ctx, err)
			return nil, false
		}
		return rows, true
	}
	return nil, false
}

// rebuildTurn rebuilds all of this Run's blocks from execution records to compensate for projection failures during execution.
func (a *access) rebuildTurn(ctx context.Context, status string, before int64) ([]model.Submessage, bool) {
	if a.turnID == "" || !a.opened {
		return nil, false
	}
	entries, err := a.s.runEntries(ctx, a.handle.SessionID, a.handle.InputEntryID, a.segmentSeq)
	if err != nil {
		a.logProjection(ctx, err)
		return nil, false
	}
	if before > 0 {
		end, _ := slices.BinarySearchFunc(entries, before, func(entry agentmodel.Entry, seq int64) int { return cmp.Compare(entry.Seq, seq) })
		entries = entries[:end]
	}
	rows, err := a.s.entryRows(ctx, chatSessionRef(a.cfg).SessionID, a.turnID, entries, a.toolKinds)
	if err != nil {
		a.logProjection(ctx, err)
		return nil, false
	}
	for i := range rows {
		if rows[i].Status == model.SubmessageStatusPending || rows[i].Status == model.MessageStatusRunning {
			rows[i].Status = status
		}
	}
	if err := a.s.store.ReplaceSubmessages(ctx, chatSessionRef(a.cfg).SessionID, a.turnID, rows); err != nil {
		if !errors.Is(err, errors.ErrNotFound) {
			a.logProjection(ctx, err)
		}
		return nil, false
	}
	return rows, true
}

func (a *access) logProjection(ctx context.Context, err error) {
	xlog.WithError(zerolog.Ctx(ctx).Warn(), err).Str("messageID", a.turnID).Msg("submessage projection failed")
}

func (s *Service) logProjection(ctx context.Context, err error) {
	xlog.WithError(zerolog.Ctx(ctx).Warn(), err).Msg("submessage projection failed")
}

// buildRow constructs and normalizes a block row.
func buildRow(sessionID, messageID string, position int64, item block) (model.Submessage, error) {
	row := model.Submessage{
		SessionID: sessionID, MessageID: messageID, Position: position,
		ID: blockID(item.entry, item.index), Step: string(item.entry),
		Time: sqltype.NormalizeTime(item.time), Type: item.kind, Status: item.status, Content: item.text,
	}
	truncated, err := model.SanitizeSubmessageData(&item.data)
	if err != nil {
		return row, err
	}
	row.Truncated = truncated
	if row.Data, err = model.EncodeSubmessageData(item.data); err != nil {
		return row, err
	}
	if err := normalizeRow(&row); err != nil {
		return row, err
	}
	return row, nil
}

// runEntries reads one call's execution records after the given boundary in seq order.
func (s *Service) runEntries(ctx context.Context, id base.AgentSessionID, input base.AgentEntryID, after int64) ([]agentmodel.Entry, error) {
	var out []agentmodel.Entry
	for {
		rows, err := s.agents.Store().Entries(ctx, id, input, after, 0, entryPage)
		if err != nil {
			return nil, err
		}
		out = append(out, rows...)
		if len(rows) < entryPage {
			return out, nil
		}
		after = rows[len(rows)-1].Seq
	}
}

func (s *Service) segmentBoundary(ctx context.Context, input base.AgentEntryID, replyTo string) (int64, error) {
	steer, err := s.agents.Store().SteerEntry(ctx, input, replyTo)
	if errors.Is(err, errors.ErrNotFound) {
		return 0, nil
	}
	if err != nil || steer.ConsumedBy == "" {
		return 0, err
	}
	consumed, err := s.agents.Store().Entry(ctx, steer.ConsumedBy)
	if err != nil {
		return 0, err
	}
	return consumed.Seq - 1, nil
}

// entryRows rebuilds blocks by entry.Seq and part index, writing final results back from tool entries.
func (s *Service) entryRows(ctx context.Context, sessionID, messageID string, entries []agentmodel.Entry, kinds map[string]string) ([]model.Submessage, error) {
	var ids []base.TraceContentID
	for _, entry := range entries {
		if entry.ContentID != "" {
			ids = append(ids, entry.ContentID)
		}
		if entry.Role == "tool" && entry.RequestContentID != "" {
			ids = append(ids, entry.RequestContentID)
		}
	}
	var id base.AgentSessionID
	if len(entries) > 0 {
		id = entries[0].SessionID
	}
	values, err := s.agents.Store().Contents(ctx, id, ids)
	if err != nil {
		return nil, err
	}
	rows := []model.Submessage{}
	byTool := map[string]int{}
	order := map[string]int64{}
	before := map[base.AgentEntryID]int64{}
	lastNotice := int64(0)
	for _, entry := range entries {
		if entry.Source == "restart" && entry.AssistantEntryID != "" {
			before[entry.AssistantEntryID] = entry.Seq
		}
	}
	for _, entry := range entries {
		at := entry.StartedAt
		if at.IsZero() {
			at = entry.CreatedAt
		}
		if entry.Kind == "compaction" {
			continue
		}
		if entry.Kind == "notice" && entry.Source == "restart" {
			row, err := buildRow(sessionID, messageID, int64(len(rows)), block{entry: entry.ID, time: at, kind: model.SubmessageTypeNotice, status: model.MessageStatusSucceeded, text: "Resumed after restart"})
			if err != nil {
				return nil, err
			}
			order[row.ID] = entry.Seq * 2
			lastNotice = entry.Seq
			rows = append(rows, row)
			continue
		}
		switch entry.Role {
		case "assistant":
			if entry.Status == "running" {
				continue
			}
			parts := decodeParts(values[entry.ContentID])
			first := true
			index := 0
			for _, part := range parts {
				item := block{entry: entry.ID, time: at, status: entryStatus(entry.Status)}
				if blockFromPart(&item, part) != nil || item.kind != model.SubmessageTypeTool && item.text == "" {
					continue
				}
				if first && !entry.Usage.IsSQLNull() {
					if usage, e := entry.Usage.Decode[llm.Usage](); e == nil {
						item.data.Usage = turnUsage(usage)
					}
				}
				first = false
				if item.data.Kind == "" {
					item.data.Kind = kinds[item.data.Name]
				}
				item.index = index
				index++
				row, err := buildRow(sessionID, messageID, int64(len(rows)), item)
				if err != nil {
					return nil, err
				}
				if item.kind == model.SubmessageTypeTool {
					byTool[toolKey(entry.ID, item.data.CallID)] = len(rows)
				}
				rows = append(rows, row)
				order[row.ID] = max(entry.Seq*2, before[entry.ID]*2+1)
			}
		case "tool":
			index, ok := byTool[toolKey(entry.AssistantEntryID, entry.ProviderCallID)]
			if !ok {
				continue
			}
			row := &rows[index]
			order[row.ID] = entry.Seq * 2
			data, err := row.DecodeSubmessageData()
			if err != nil {
				return nil, err
			}
			data.Output, data.Error = toolOutput(values, entry)
			if !entry.Metadata.IsSQLNull() {
				facts, err := entry.Metadata.Decode[model.ExecutionFacts]()
				if err != nil {
					return nil, err
				}
				data.ScriptReceiptID = facts.ScriptReceiptID
				data.Targets = facts.Targets
				data.Outcome = facts.Outcome
				data.TruncatedBytes = facts.TruncatedBytes
				if facts.TruncatedBytes > 0 {
					data.OutputTruncated = true
				}
			}
			var accepted struct {
				Arguments jsontext.Value `json:"arguments"`
			}
			if entry.ToolID != "" && json.Unmarshal([]byte(values[entry.RequestContentID].Data), &accepted) == nil {
				data.Name = entry.ToolID
				if len(accepted.Arguments) > 0 {
					data.Arguments = redactProjectedJSON(accepted.Arguments)
				}
				data.Title = toolTitle(data.Name, string(data.Arguments))
			}
			if data.Kind == "" || data.Kind == "other" {
				if resolved := cmp.Or(kinds[entry.ToolID], s.toolKindByName(ctx, data.Name), toolKindFromRequest(values[entry.RequestContentID])); resolved != "" {
					data.Kind = resolved
				}
			}
			if !entry.StartedAt.IsZero() && !entry.FinishedAt.IsZero() && !entry.FinishedAt.Before(entry.StartedAt) {
				if d := entry.FinishedAt.Sub(entry.StartedAt); d > 0 {
					data.DurationMs = max(d.Milliseconds(), 1)
				}
			}
			row.Status = entryStatus(entry.Status)
			if row.Data, err = model.EncodeSubmessageData(data); err != nil {
				return nil, err
			}
			if err := normalizeRow(row); err != nil {
				return nil, err
			}
		}
	}
	if lastNotice > 0 {
		for _, row := range rows {
			if row.Type == model.SubmessageTypeTool && row.Status == model.MessageStatusRunning {
				order[row.ID] = max(order[row.ID], lastNotice*2+1)
			}
		}
		slices.SortStableFunc(rows, func(left, right model.Submessage) int { return cmp.Compare(order[left.ID], order[right.ID]) })
		for index := range rows {
			rows[index].Position = int64(index)
		}
	}
	return rows, nil
}

// blockFromPart fills projection fields by content block kind; unsupported blocks return an error to skip them.
func blockFromPart(item *block, part llm.Part) error {
	switch part.Type {
	case llm.PartText:
		item.kind, item.text = model.SubmessageTypeText, part.Text
	case llm.PartReasoning:
		item.kind, item.text = model.SubmessageTypeReasoning, part.Text
	case llm.PartToolCall:
		if part.ToolCall == nil {
			return errors.ErrInvalidArgument.New("Incomplete tool call")
		}
		item.kind = model.SubmessageTypeTool
		redactedArgs := redactProjectedJSON(part.ToolCall.CallArguments())
		item.data = model.SubmessageData{CallID: part.ToolCall.ID, Name: part.ToolCall.Name, Arguments: redactedArgs, ToolKind: part.ToolCall.Kind, Transport: part.ToolCall.Transport, Title: toolTitle(part.ToolCall.Name, string(redactedArgs))}
		if item.status == model.MessageStatusSucceeded {
			item.status = model.MessageStatusRunning
		}
	default:
		return errors.ErrInvalidArgument.New("Unsupported part")
	}
	return nil
}

// toolKindFromRequest reads the display kind from the tool execution record's definition snapshot; startup reconciliation has no runtime tool configuration.
func toolKindFromRequest(content trace.Content) string {
	if content.Data == "" || content.Format == "text" {
		return ""
	}
	var value struct {
		Tool tool.ResolvedTool `json:"tool"`
	}
	if json.Unmarshal([]byte(content.Data), &value) != nil || value.Tool.ID == "" {
		return ""
	}
	return toolKind(value.Tool)
}

// toolOutput returns the tool entry's original result and visible failure information with JSON secrets redacted.
func toolOutput(contents map[base.TraceContentID]trace.Content, entry agentmodel.Entry) (string, string) {
	var text []string
	for _, part := range decodeParts(contents[entry.ContentID]) {
		if part.Type == llm.PartText {
			text = append(text, part.Text)
		}
	}
	out := redactProjectedOutput(cmp.Or(strings.Join(text, ""), entry.Error))
	return out, entry.Error
}

func redactProjectedOutput(out string) string {
	if trimmed := strings.TrimSpace(out); trimmed != "" && jsontext.Value(trimmed).IsValid() {
		return string(morningtool.RedactSensitiveJSON(jsontext.Value(trimmed)))
	}
	return out
}

func redactProjectedJSON(raw jsontext.Value) jsontext.Value {
	if len(raw) == 0 {
		return raw
	}
	if raw.IsValid() {
		return morningtool.RedactSensitiveJSON(raw)
	}
	return raw
}

// decodeParts parses the model output body; non-JSON bodies (compaction summaries) have no blocks.
func decodeParts(content trace.Content) []llm.Part {
	if content.Data == "" || content.Format == "text" {
		return nil
	}
	var messages []llm.Message
	if json.Unmarshal([]byte(content.Data), &messages) != nil {
		return nil
	}
	var parts []llm.Part
	for _, message := range messages {
		parts = append(parts, message.Parts...)
	}
	return parts
}

// entryStatus maps execution record status to block status.
func entryStatus(status string) string {
	switch status {
	case model.MessageStatusSucceeded:
		return model.MessageStatusSucceeded
	case model.MessageStatusCanceled:
		return model.MessageStatusCanceled
	case model.MessageStatusInterrupted, "unknown":
		return model.MessageStatusInterrupted
	case "running", "guarding", agentmodel.DeferredStateDispatching:
		return model.MessageStatusRunning
	case model.SubmessageStatusPending:
		return model.MessageStatusAwaitingInput
	case "answered", "superseded", "expired":
		return model.MessageStatusSucceeded
	}
	return model.MessageStatusFailed
}

// modelStatus maps model call errors to reply segment status.
func modelStatus(err error) string {
	switch {
	case err == nil:
		return model.MessageStatusSucceeded
	case errors.Is(err, context.Canceled):
		return model.MessageStatusCanceled
	}
	return model.MessageStatusFailed
}

// turnUsage copies usage from one model call.
func turnUsage(usage llm.Usage) *model.TurnUsage {
	return &model.TurnUsage{Input: usage.Input, Output: usage.Output, CacheRead: usage.CacheRead, CacheWrite: usage.CacheWrite, Reasoning: usage.Reasoning, Total: usage.Total}
}

// normalizeRow enforces empty-collection and NUL semantics and applies block size limits.
func normalizeRow(row *model.Submessage) error {
	var err error
	if row.Media.IsSQLNull() {
		if row.Media, err = sqltype.EncodeJSON([]base.Media{}); err != nil {
			return err
		}
	}
	if row.Mentions.IsSQLNull() {
		if row.Mentions, err = sqltype.EncodeJSON([]base.Mention{}); err != nil {
			return err
		}
	}
	return row.Sanitize()
}

func blockID(entry base.AgentEntryID, index int) string { return fmt.Sprintf("%s.%d", entry, index) }

func toolKey(entry base.AgentEntryID, callID string) string {
	return string(entry) + "\x00" + callID
}

// toolKindsByName maps selected tool IDs to display kinds.
func toolKindsByName(tools []tool.ResolvedTool) map[string]string {
	out := make(map[string]string, len(tools))
	for _, item := range tools {
		out[item.ID] = toolKind(item)
	}
	return out
}

const (
	maxProjectedPayloadBytes = 256 << 10
	maxProjectedCardOutput   = 32 << 10
	maxProjectedCardArgs     = 32 << 10
	maxProjectedPrefixBytes  = 1024
)

func isWriteToolName(name string) bool {
	switch name {
	case "doc.write", "doc.edit", "doc.manage", "table.upsert", "table.delete", "table.create", "table.column", "table.view", "table.batch":
		return true
	}
	return false
}

func unwrapCall(name string, args jsontext.Value) (string, jsontext.Value) {
	if name != "call" || len(args) == 0 {
		return name, args
	}
	var wrapped struct {
		Name string         `json:"name"`
		Args jsontext.Value `json:"args"`
	}
	if json.Unmarshal(args, &wrapped) != nil || wrapped.Name == "" {
		return name, args
	}
	return wrapped.Name, wrapped.Args
}

func truncateUTF8Prefix(raw string, limit int) (string, bool) {
	if len(raw) <= limit {
		return raw, false
	}
	if limit <= 0 {
		return "", true
	}
	n := limit
	for n > 0 && (raw[n]&0xc0) == 0x80 {
		n--
	}
	return raw[:n], true
}

func projectCallCard(row model.Submessage, data model.SubmessageData) (model.ProjectedCall, bool) {
	name, args := unwrapCall(data.Name, data.Arguments)
	if name == "" {
		return model.ProjectedCall{}, false
	}
	isCompletedMCP := model.IsMCPServerTool(name) &&
		row.Status != model.MessageStatusRunning &&
		row.Status != model.MessageStatusAwaitingInput &&
		row.Status != model.SubmessageStatusPending &&
		row.Status != model.MessageStatusCanceled
	if data.Output == "" && data.Outcome == "" && data.ScriptReceiptID == "" && len(data.Targets) == 0 && !(row.Status == model.MessageStatusInterrupted && isWriteToolName(name)) && !isCompletedMCP {
		return model.ProjectedCall{}, false
	}
	card := model.ProjectedCall{
		BlockID:            row.ID,
		Step:               row.Step,
		CallID:             data.CallID,
		Name:               name,
		Status:             row.Status,
		Arguments:          args,
		ArgumentsTruncated: data.ArgumentsTruncated,
		Output:             data.Output,
		OutputTruncated:    data.OutputTruncated,
		Outcome:            data.Outcome,
		TruncatedBytes:     data.TruncatedBytes,
		ScriptReceiptID:    data.ScriptReceiptID,
		Targets:            data.Targets,
	}
	switch {
	case name == "run.list", name == "run.start", name == "execute", name == "bot.save", name == "automation.save", name == "analyze.summarize", name == "outbox.draft", name == "outbox.send":
	case name == "plugin.create", name == "plugin.edit", name == "plugin.fork":
		var rawOut struct {
			Package      string   `json:"package,omitempty"`
			Name         string   `json:"name,omitempty"`
			Epoch        string   `json:"epoch,omitempty"`
			Digest       string   `json:"digest,omitempty"`
			Title        string   `json:"title,omitempty"`
			PageID       string   `json:"pageID,omitempty"`
			PageURL      string   `json:"pageURL,omitempty"`
			Origin       string   `json:"origin,omitempty"`
			NeedsConfig  bool     `json:"needsConfig,omitempty"`
			ChangedFiles []string `json:"changedFiles,omitempty"`
		}
		if json.Unmarshal([]byte(data.Output), &rawOut) != nil || (rawOut.Package == "" && rawOut.Name == "") {
			return model.ProjectedCall{}, false
		}
		compact := struct {
			Package      string `json:"package,omitempty"`
			Name         string `json:"name,omitempty"`
			Epoch        string `json:"epoch,omitempty"`
			Digest       string `json:"digest,omitempty"`
			Title        string `json:"title,omitempty"`
			PageID       string `json:"pageID,omitempty"`
			PageURL      string `json:"pageURL,omitempty"`
			Origin       string `json:"origin,omitempty"`
			NeedsConfig  bool   `json:"needsConfig,omitempty"`
			ChangedFiles int    `json:"changedFiles,omitempty"`
		}{
			Package:      rawOut.Package,
			Name:         rawOut.Name,
			Epoch:        rawOut.Epoch,
			Digest:       rawOut.Digest,
			Title:        rawOut.Title,
			PageID:       rawOut.PageID,
			PageURL:      rawOut.PageURL,
			Origin:       rawOut.Origin,
			NeedsConfig:  rawOut.NeedsConfig,
			ChangedFiles: len(rawOut.ChangedFiles),
		}
		minimal, err := json.Marshal(compact)
		if err != nil {
			return model.ProjectedCall{}, false
		}
		card.Output = string(minimal)
		card.OutputTruncated = false
		card.Arguments = nil
		card.ArgumentsTruncated = false
	case isWriteToolName(name):
		if data.Output != "" {
			var preview struct {
				Kind string `json:"kind"`
			}
			if json.Unmarshal([]byte(data.Output), &preview) == nil && preview.Kind == "preview" {
				return model.ProjectedCall{}, false
			}
		}
	case name == "doc.read":
		var readOut struct {
			Kind string `json:"kind"`
			ID   string `json:"id"`
			Path string `json:"path"`
		}
		if json.Unmarshal([]byte(data.Output), &readOut) != nil || (readOut.Kind != "table" && readOut.Kind != "document" && readOut.Kind != "dashboard") {
			return model.ProjectedCall{}, false
		}
		minimal, err := json.Marshal(readOut)
		if err != nil {
			return model.ProjectedCall{}, false
		}
		card.Output = string(minimal)
		card.OutputTruncated = false
		card.Arguments = nil
		card.ArgumentsTruncated = false
	case name == "table.aggregate", name == "table.outputSchema":
		if len(data.Targets) == 0 {
			return model.ProjectedCall{}, false
		}
	case data.ScriptReceiptID != "", len(data.Targets) > 0, model.IsMCPServerTool(name), strings.Contains(name, ".") && !model.BuiltinToolNamespace(name):
	default:
		return model.ProjectedCall{}, false
	}
	if len(card.Arguments) > maxProjectedCardArgs {
		card.Arguments = nil
		card.ArgumentsTruncated = true
	}
	if trimmed, cut := truncateUTF8Prefix(card.Output, maxProjectedCardOutput); cut {
		card.Output = trimmed
		card.OutputTruncated = true
	}
	return card, true
}

func (s *Service) toolKindByName(ctx context.Context, name string) string {
	if name == "" {
		return ""
	}
	if name == "outbox.send" || name == "run.manage" || name == "model.check" || name == "channel.session_act" || model.IsMCPServerTool(name) {
		return "command"
	}
	if s != nil && s.tools != nil {
		if resolved, err := s.tools.Resolve(name, name, "", "", nil); err == nil {
			return toolKind(resolved)
		}
	}
	if s != nil && s.resources != nil && base.ToolID(name).Validate() == nil {
		if resolved, err := s.resources.ResolveTool(ctx, base.ToolID(name)); err == nil {
			return toolKind(resolved)
		}
	}
	if strings.HasPrefix(name, "channel.") && strings.Count(name, ".") >= 2 {
		return "command"
	}
	return ""
}

func (s *Service) projectToolSummary(ctx context.Context, rows []model.Submessage) *model.TurnToolSummary {
	var items []model.TurnToolSummaryItem
	indexByName := map[string]int{}
	totalTools := 0
	failedTools := 0
	sawTool := false
	for _, row := range rows {
		if row.Type != model.SubmessageTypeTool {
			continue
		}
		sawTool = true
		data, err := row.DecodeSubmessageData()
		if err != nil {
			continue
		}
		name, _ := unwrapCall(data.Name, data.Arguments)
		if name == "" || name == "ask_user" || name == "search" {
			continue
		}
		kind := data.Kind
		if kind == "" || kind == "other" {
			if resolved := s.toolKindByName(ctx, name); resolved != "" {
				kind = resolved
			}
		}
		idx, ok := indexByName[name]
		if !ok {
			idx = len(items)
			indexByName[name] = idx
			items = append(items, model.TurnToolSummaryItem{Kind: kind, Name: name})
		} else if (items[idx].Kind == "" || items[idx].Kind == "other") && kind != "" {
			items[idx].Kind = kind
		}
		items[idx].Count++
		totalTools++
		if row.Status == model.MessageStatusFailed {
			items[idx].Failed++
			failedTools++
		}
	}
	if totalTools == 0 {
		if sawTool {
			return &model.TurnToolSummary{Items: []model.TurnToolSummaryItem{}}
		}
		return nil
	}
	return &model.TurnToolSummary{Items: items, TotalTools: totalTools, FailedTools: failedTools}
}

func (s *Service) projectPayloadSummary(ctx context.Context, rows []model.Submessage) ([]string, []model.ProjectedCall, *model.TurnToolSummary) {
	var notices []string
	var cards []model.ProjectedCall
	used := 0
	for _, row := range rows {
		switch row.Type {
		case model.SubmessageTypeNotice:
			if row.Content != "" && used+len(row.Content) <= maxProjectedPayloadBytes {
				notices = append(notices, row.Content)
				used += len(row.Content)
			}
		case model.SubmessageTypeTool:
			data, err := row.DecodeSubmessageData()
			if err != nil {
				continue
			}
			card, ok := projectCallCard(row, data)
			if !ok {
				continue
			}
			raw, err := json.Marshal(card)
			if err != nil {
				continue
			}
			if used+len(raw) > maxProjectedPayloadBytes {
				if len(card.Arguments) > 0 {
					card.Arguments = nil
					card.ArgumentsTruncated = true
				}
				if trimmed, cut := truncateUTF8Prefix(card.Output, maxProjectedPrefixBytes); cut {
					card.Output = trimmed
					card.OutputTruncated = true
				}
				raw, err = json.Marshal(card)
				if err != nil || used+len(raw) > maxProjectedPayloadBytes {
					continue
				}
			}
			cards = append(cards, card)
			used += len(raw)
		}
	}
	return notices, cards, s.projectToolSummary(ctx, rows)
}

func (s *Service) readAllSubmessages(ctx context.Context, sessionID, messageID string) ([]model.Submessage, error) {
	var all []model.Submessage
	after := ""
	for {
		page, err := s.store.Submessages(ctx, model.SubmessageQuery{SessionID: sessionID, MessageID: messageID, After: after, Limit: 500})
		if err != nil {
			return nil, err
		}
		all = append(all, page.Items...)
		if !page.Pagination.HasMoreAfter || page.Pagination.AfterCursor == "" {
			return all, nil
		}
		after = page.Pagination.AfterCursor
	}
}

func (s *Service) ensureProjectionV2(ctx context.Context, row *model.ChatMessage) {
	if row.Status == "" || row.Status == model.MessageStatusRunning || row.Payload.IsSQLNull() {
		return
	}
	data, err := row.Payload.Decode[model.BuiltinMessageData]()
	if err != nil || data.Turn == nil {
		return
	}
	needsV2 := data.ProjectionVersion < model.ChatProjectionVersion
	needsToolSummary := data.ToolSummary == nil && data.Turn.Stats != nil && data.Turn.Stats.Tools > 0
	if !needsV2 && !needsToolSummary {
		return
	}
	var submessages []model.Submessage
	if row.Submessages.IsSQLNull() {
		submessages, err = s.readAllSubmessages(ctx, row.SessionID, row.ID)
		if err != nil {
			zerolog.Ctx(ctx).Warn().Str("sessionID", row.SessionID).Str("messageID", row.ID).Msg("Failed to project legacy turn summary")
			return
		}
	}
	notices, cards, toolSummary := s.projectPayloadSummary(ctx, submessages)
	var raw map[string]jsontext.Value
	if err := json.Unmarshal(row.Payload.Bytes(), &raw); err != nil || raw == nil {
		return
	}
	if needsV2 {
		versionRaw, err := json.Marshal(model.ChatProjectionVersion)
		if err != nil {
			return
		}
		raw["projectionVersion"] = versionRaw
		if len(notices) > 0 {
			if encoded, err := json.Marshal(notices); err == nil {
				raw["notices"] = encoded
			}
		}
		if len(cards) > 0 {
			if encoded, err := json.Marshal(cards); err == nil {
				raw["callCards"] = encoded
			}
		}
	}
	if toolSummary != nil {
		if encoded, err := json.Marshal(toolSummary); err == nil {
			raw["toolSummary"] = encoded
		}
	}
	encoded, err := sqltype.EncodeJSON(raw)
	if err != nil {
		return
	}
	row.Payload = encoded
}
