package chat

import (
	"cmp"
	"context"
	"maps"
	"strings"
	"time"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/agent"
	agentmodel "github.com/vibeidle/morning/internal/agent/model"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/xlog"
)

// openTurn saves the triggering user message and running turn message; neither is written again until terminal status.
func (a *access) openTurn(ctx context.Context) error {
	saved, err := a.saveTrigger(ctx)
	if err != nil {
		return err
	}
	a.inputID, a.inputAt = saved.ID, saved.Time
	if a.turnID == "" {
		a.turnID = string(base.NewBuiltinMessageID())
	}
	if err := a.startSegment(ctx, a.turnID, saved.ID, saved.Time); err != nil {
		return err
	}
	a.opened = true
	return nil
}

func (a *access) saveTrigger(ctx context.Context) (model.ChatMessage, error) {
	m := a.cfg.TriggerMessage
	payload, err := sqltype.EncodeJSON(model.BuiltinMessageData{TaskIDs: []base.TaskID{}, ResultFiles: []base.FileID{}})
	if err != nil {
		return model.ChatMessage{}, err
	}
	attachments := sqltype.JSON{}
	if len(m.Media) > 0 {
		if attachments, err = sqltype.ParseJSON(m.Media); err != nil {
			return model.ChatMessage{}, err
		}
	}
	from := sender{id: m.SenderID, name: m.SenderName}
	return a.s.appendMessage(ctx, model.ChatMessage{ID: m.ID, SessionID: chatSessionRef(a.cfg).SessionID, SenderID: from.id, SenderName: from.name, IsSelf: from.isSelf(), Type: m.Type, Content: m.Content, Media: attachments, Time: m.Time, Payload: payload})
}

func (a *access) turnMessage(replyTo, content, status string, count int64, turn *model.TurnSummary, notices []string, callCards []model.ProjectedCall, toolSummary *model.TurnToolSummary, projectionVersion int) (model.ChatMessage, error) {
	payload, err := sqltype.EncodeJSON(model.BuiltinMessageData{TaskIDs: a.taskIDs, RunIDs: a.runIDs, ResultFiles: []base.FileID{}, Turn: turn, Notices: notices, CallCards: callCards, ToolSummary: toolSummary, ProjectionVersion: projectionVersion})
	if err != nil {
		return model.ChatMessage{}, err
	}
	return model.ChatMessage{ID: a.turnID, SessionID: chatSessionRef(a.cfg).SessionID, ReplyTo: replyTo, SenderID: "assistant", SenderName: "morning", IsSelf: false, Status: status, Type: base.MessageTypeText, Content: content, SubmessageCount: count, Time: a.startedAt, Payload: payload}, nil
}

// finishTurn replaces the entire reply segment with terminal state; revoked permissions must still allow cleanup, so access is not rechecked.
func (a *access) finishTurn(ctx context.Context, callErr error) error {
	if !a.opened {
		return nil
	}
	status, message := model.MessageStatusSucceeded, ""
	if callErr != nil {
		status = model.MessageStatusFailed
		if errors.Is(callErr, agent.ErrInterrupted) {
			status = model.MessageStatusInterrupted
			message = cmp.Or(errors.Describe(callErr).Detail, errors.Describe(callErr).Message)
		} else if errors.Is(callErr, context.Canceled) {
			status = model.MessageStatusCanceled
		} else {
			message = errors.Describe(callErr).Message
		}
	}
	if err := a.flushSegment(ctx, status, message, 0); err != nil {
		if errors.Is(err, errors.ErrNotFound) {
			return nil
		}
		xlog.WithError(zerolog.Ctx(ctx).Error(), err).Str("messageID", a.turnID).Msg("Failed to finish chat turn")
		return err
	}
	if status == model.MessageStatusSucceeded {
		ref := chatSessionRef(a.cfg)
		if ref.ChannelID == "" && ref.SessionID != "" {
			a.s.scheduleTurnSidecar(ctx, ref.SessionID, a.turnID, a.replyTo, strings.Join(a.segmentText, "\n\n"), a.cfg.Model)
		}
	}
	return nil
}

// flushSegment writes the current reply segment's terminal state; after a split, the new segment continues this Run.
// The terminal write outlives cancellation, including shutdown. State and errors stay in status and payload.turn, not the body.
// Projection rebuilds are best effort: they may correct the public block count but never gate or retry the terminal write.
func (a *access) flushSegment(ctx context.Context, status, errText string, before int64) error {
	writeCtx := model.WithToolCaller(context.WithoutCancel(ctx), "agent_run", string(a.handle.SessionID))
	turn := &model.TurnSummary{StartedAt: a.startedAt.Local(), DurationMs: time.Since(a.startedAt).Milliseconds(), Model: a.modelName, Usage: a.usage, ChangedFileCount: 0, Error: errText}
	turn.Stats = &model.TurnStats{Steps: a.texts + a.reasoning + a.tools, Texts: a.texts, Reasoning: a.reasoning, Tools: a.tools, FailedTools: a.failed}
	if len(a.kinds) > 0 {
		turn.Stats.Kinds = maps.Clone(a.kinds)
	}
	sessionID := chatSessionRef(a.cfg).SessionID
	count := a.blocks
	var notices []string
	var callCards []model.ProjectedCall
	var toolSummary *model.TurnToolSummary
	if storedRows, err := a.s.readAllSubmessages(writeCtx, sessionID, a.turnID); err != nil {
		a.logProjection(ctx, err)
	} else {
		count = int64(len(storedRows))
		notices, callCards, toolSummary = a.s.projectPayloadSummary(writeCtx, storedRows)
	}
	value, err := a.turnMessage(a.replyTo, strings.Join(a.segmentText, "\n\n"), status, count, turn, notices, callCards, toolSummary, model.ChatProjectionVersion)
	if err != nil {
		return err
	}
	for _, notice := range a.batch {
		if notice.HostMessageID == "" || notice.Source != "notification" && !(notice.Source == "input" && isSystemWake(*a.cfg.TriggerMessage)) {
			continue
		}
		reply, err := a.s.projectedWakeReply(writeCtx, value.SessionID, notice.HostMessageID)
		if err != nil {
			return err
		}
		linked := value
		linked.ReplyTo, linked.SubmessageCount = notice.HostMessageID, 0
		if reply == nil {
			linked.ID = replySegmentID(notice.ID)
			_, err = a.s.appendMessage(writeCtx, linked)
		} else {
			linked.ID, linked.Time = reply.ID, reply.Time
			_, err = a.s.updateMessage(writeCtx, linked)
		}
		if err != nil {
			if errors.Is(err, errors.ErrNotFound) {
				return nil
			}
			return err
		}
		a.publish(model.ChatEvent{Type: "message", MessageID: linked.ID, Message: &linked})
	}
	saved, err := a.s.updateMessage(writeCtx, value)
	if err != nil {
		if errors.Is(err, errors.ErrNotFound) {
			return nil
		}
		return err
	}
	if rebuiltRows, ok := a.rebuildTurn(writeCtx, status, before); ok {
		rebuiltCount := int64(len(rebuiltRows))
		rebuiltNotices, rebuiltCards, rebuiltToolSummary := a.s.projectPayloadSummary(writeCtx, rebuiltRows)
		rebuiltMsg, err := a.turnMessage(a.replyTo, strings.Join(a.segmentText, "\n\n"), status, rebuiltCount, turn, rebuiltNotices, rebuiltCards, rebuiltToolSummary, model.ChatProjectionVersion)
		if err != nil {
			a.logProjection(ctx, err)
		} else if value.SubmessageCount != rebuiltCount || string(value.Payload.Bytes()) != string(rebuiltMsg.Payload.Bytes()) {
			if updated, err := a.s.updateMessage(writeCtx, rebuiltMsg); err != nil {
				if !errors.Is(err, errors.ErrNotFound) {
					a.logProjection(ctx, err)
				}
			} else {
				saved = updated
			}
		}
	}
	a.publish(model.ChatEvent{Type: "message", MessageID: saved.ID, Message: &saved})
	return nil
}

// onSteerConsumed completes the previous segment after the Chat request records consumption, then starts a reply to the last steer.
func (a *access) onSteerConsumed(ctx context.Context, batch []agentmodel.Entry) error {
	if !a.opened || a.turnID == "" {
		return nil
	}
	messageID := batch[len(batch)-1].HostMessageID
	steer, err := a.s.store.ChatMessage(ctx, chatSessionRef(a.cfg).SessionID, messageID)
	if err != nil {
		return err
	}
	entry, err := a.s.agents.Store().Entry(ctx, agent.EntryIDFrom(ctx))
	if err != nil {
		return err
	}
	if keep, err := a.s.continueWakeReply(ctx, steer.SessionID, a.replyTo, entry, batch); keep || err != nil {
		if keep {
			a.batch = append(a.batch, batch...)
		}
		return err
	}
	if err := a.flushSegment(ctx, model.MessageStatusSucceeded, "", entry.Seq); err != nil {
		return err
	}
	a.segmentSeq = entry.Seq - 1
	if batch[0].Source == "input" {
		a.batch = append(a.batch, batch[:len(batch)-1]...)
	} else {
		a.batch = batch[:len(batch)-1]
	}
	if steer.SenderID == systemSender.id {
		reply, err := a.s.projectedWakeReply(ctx, steer.SessionID, messageID)
		if err != nil {
			return err
		}
		if reply != nil {
			return a.reopenSegment(ctx, *reply)
		}
	}
	return a.startSegment(ctx, replySegmentID(entry.ID), messageID, steer.Time)
}

func (s *Service) projectedWakeReply(ctx context.Context, sessionID, inputID string) (*model.ChatMessage, error) {
	reply, err := s.store.FirstChatReply(ctx, sessionID, inputID)
	if errors.Is(err, errors.ErrNotFound) {
		return nil, nil
	}
	return &reply, err
}

func (s *Service) continueWakeReply(ctx context.Context, session, replyTo string, request agentmodel.Entry, batch []agentmodel.Entry) (bool, error) {
	for _, input := range batch {
		if input.Source != "notification" {
			return false, nil
		}
	}
	afterTool, err := s.agents.Store().FollowsToolResult(ctx, request)
	if err != nil || !afterTool {
		return false, err
	}
	input, err := s.store.ChatMessage(ctx, session, replyTo)
	return input.SenderID == systemSender.id, err
}

func (a *access) reopenSegment(ctx context.Context, reply model.ChatMessage) error {
	a.s.turnsMu.Lock()
	a.turnID = reply.ID
	a.s.turnsMu.Unlock()
	a.replyTo, a.startedAt = reply.ReplyTo, reply.Time
	a.resetSegment()
	reply.Status = model.MessageStatusRunning
	saved, err := a.s.updateMessage(ctx, reply)
	if err == nil {
		a.publish(model.ChatEvent{Type: "message", MessageID: saved.ID, Message: &saved})
	}
	return err
}

// startSegment creates this Run's next reply segment; its start time must be strictly later than replyTo.
func (a *access) startSegment(ctx context.Context, turnID, replyTo string, after time.Time) error {
	a.replyTo = replyTo
	a.startedAt = sqltype.NormalizeTime(time.Now())
	if !after.IsZero() && !a.startedAt.After(after) {
		a.startedAt = after.Add(time.Microsecond)
	}
	a.s.turnsMu.Lock()
	a.turnID = turnID
	a.s.turnsMu.Unlock()
	a.resetSegment()
	value, err := a.turnMessage(replyTo, "", model.MessageStatusRunning, 0, &model.TurnSummary{StartedAt: a.startedAt.Local()}, nil, nil, nil, 0)
	if err != nil {
		return err
	}
	turn, err := a.s.appendMessage(ctx, value)
	if err != nil {
		return err
	}
	a.publish(model.ChatEvent{Type: "message", MessageID: turn.ID, Message: &turn})
	return nil
}

// resetSegment clears segment statistics and projection positions, preserving Run-level references.
func (a *access) resetSegment() {
	a.blocks = 0
	a.toolBlocks = map[string]string{}
	a.started = map[base.AgentEntryID]map[int]bool{}
	a.segmentText = nil
	a.texts, a.reasoning, a.tools, a.failed = 0, 0, 0, 0
	a.kinds = map[string]int64{}
	a.usage = nil
	a.modelName = ""
}

// isSystemWake identifies locally generated system wake-up input; source messages cannot predict the newly generated ID.
func isSystemWake(message model.MessageInput) bool {
	return message.SenderID == systemSender.id && base.BuiltinMessageID(message.ID).Validate() == nil
}
