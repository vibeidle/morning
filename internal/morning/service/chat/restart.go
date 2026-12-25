package chat

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"slices"
	"strings"
	"time"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/agent"
	agentmodel "github.com/vibeidle/morning/internal/agent/model"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/xlog"
)

type turnBinding struct {
	Config   model.RunConfig `json:"config"`
	TurnID   string          `json:"turnID"`
	Deferred bool            `json:"deferred,omitzero"`
}

type restartTurn struct {
	turnBinding
	entry      agentmodel.Entry
	receipt    agentmodel.Execution
	turnID     string
	replyTo    string
	batch      []agentmodel.Entry
	segmentSeq int64
	reason     string
	status     string
}

func replySegmentID(entryID base.AgentEntryID) string {
	_, suffix, _ := strings.Cut(string(entryID), "_")
	return "msg_" + suffix
}

func savedTurn(entry agentmodel.Entry) (restartTurn, error) {
	receipt, err := entry.Execution.Decode[agentmodel.Execution]()
	if err != nil {
		return restartTurn{}, err
	}
	if receipt.Checkpoint == nil {
		return restartTurn{}, errors.ErrInternal.New("Missing Chat checkpoint")
	}
	restart := restartTurn{entry: entry, receipt: receipt}
	if err := json.Unmarshal(receipt.Checkpoint.Host, &restart.turnBinding); err != nil {
		return restart, err
	}
	if restart.Config.TriggerMessage == nil || base.BuiltinMessageID(restart.TurnID).Validate() != nil {
		return restart, errors.ErrInternal.New("Invalid saved Chat binding")
	}
	restart.turnID, restart.replyTo = restart.TurnID, restart.Config.TriggerMessage.ID
	return restart, nil
}

// RecoverTurns reserves eligible Chat inputs before applying the ordinary process-exit repair.
func (s *Service) RecoverTurns(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	sessions, err := s.agents.Store().RecoverySessions(ctx)
	if err != nil {
		return err
	}
	keep := map[base.AgentEntryID]bool{}
	projected := map[string]bool{}
	var recoveries []restartTurn
	for _, session := range sessions {
		turns, err := s.reserveTurns(ctx, session, keep, projected)
		if err != nil {
			if err := sessionRecoveryError(ctx, string(session), err); err != nil {
				return err
			}
			continue
		}
		recoveries = append(recoveries, turns...)
	}
	if err := s.interruptTurns(ctx, keep, projected); err != nil {
		return err
	}
	if err := s.store.ReclaimUnconsumedChatDeliveries(ctx); err != nil {
		return err
	}
	for _, restart := range recoveries {
		if err := s.recoverTurn(ctx, restart); err != nil {
			if err := sessionRecoveryError(ctx, string(restart.entry.SessionID), err); err != nil {
				return err
			}
		}
	}
	return ctx.Err()
}

func sessionRecoveryError(ctx context.Context, session string, err error) error {
	if ctx.Err() != nil || database.Classify(err) == database.Connection {
		return err
	}
	xlog.WithError(zerolog.Ctx(ctx).Error(), err).Str("sessionID", session).Msg("Could not recover Chat session")
	return nil
}

func (s *Service) reserveTurns(ctx context.Context, session base.AgentSessionID, keep map[base.AgentEntryID]bool, projected map[string]bool) ([]restartTurn, error) {
	store := s.agents.Store()
	rows, err := store.RunningCheckpoints(ctx, session)
	if err != nil {
		return nil, err
	}
	var recoveries []restartTurn
	var keepIDs []base.AgentEntryID
	for _, row := range rows {
		if blocking, err := store.Blocking(ctx, row.SessionID); err == nil && blocking.InputEntryID == row.ID && !row.CancelRequested {
			continue
		} else if err != nil && !errors.Is(err, errors.ErrNotFound) {
			return nil, err
		}
		restart, err := savedTurn(row)
		if err != nil {
			return nil, err
		}
		if err := s.restoreSegmentBinding(ctx, &restart); err != nil {
			return nil, err
		}
		keepIDs = append(keepIDs, row.ID)
		projected[restart.turnID] = true
		switch {
		case row.CancelRequested:
			restart.status = model.MessageStatusCanceled
		case restart.receipt.Checkpoint.Phase == agentmodel.PhaseFinished && restart.receipt.Checkpoint.Outcome != "":
			restart.status, restart.reason = restart.receipt.Checkpoint.Outcome, restart.receipt.Checkpoint.Failure
		default:
			restart.reason, err = s.restartReason(ctx, restart)
			if err != nil {
				keep[row.ID] = true
				return nil, err
			}
			if restart.reason == "" {
				keep[row.ID] = true
			} else {
				restart.status = model.MessageStatusInterrupted
			}
		}
		recoveries = append(recoveries, restart)
	}
	return recoveries, store.InterruptExcept(ctx, session, keepIDs)
}

func (s *Service) recoverTurn(ctx context.Context, restart restartTurn) error {
	if restart.status == "" {
		_, err := s.launch(ctx, restart.Config, nil, "", &restart)
		return err
	}
	a := &access{s: s, cfg: restart.Config, handle: agent.Handle{InputEntryID: restart.entry.ID, SessionID: restart.entry.SessionID}, turnID: restart.turnID}
	if err := a.restoreTurn(ctx, &restart); err != nil {
		return err
	}
	if err := a.flushSegment(ctx, restart.status, restart.reason, 0); err != nil {
		return err
	}
	restart.receipt.Status, restart.receipt.Error = restart.status, restart.reason
	restart.receipt.FinishedAt = sqltype.NormalizeTime(time.Now())
	restart.receipt.Checkpoint.Phase = agentmodel.PhaseFinished
	restart.entry.Status, restart.entry.Error, restart.entry.FinishedAt = restart.status, restart.reason, restart.receipt.FinishedAt
	if restart.receipt.Checkpoint.ModelEntryID != "" {
		restart.receipt.OutputEntryIDs = []base.AgentEntryID{restart.receipt.Checkpoint.ModelEntryID}
	}
	receipt, err := sqltype.EncodeJSON(restart.receipt)
	if err != nil {
		return err
	}
	restart.entry.Execution = receipt
	return s.agents.Store().FinishStopped(ctx, restart.entry)
}

func (s *Service) restartReason(ctx context.Context, restart restartTurn) (string, error) {
	checkpoint := restart.receipt.Checkpoint
	switch {
	case checkpoint.Phase == agentmodel.PhaseFinished:
		return cmp.Or(checkpoint.Failure, "Execution had already stopped before restart"), nil
	case !checkpoint.Deadline.IsZero() && !checkpoint.Deadline.After(time.Now()):
		return "The original Chat deadline expired before restart", nil
	case checkpoint.Phase == agentmodel.PhaseInFlight && checkpoint.Retried:
		return "The same model step was interrupted twice", nil
	}
	ref := chatSessionRef(restart.Config)
	const noAccess = "The original Chat principal no longer has administrator access to this session"
	if restart.Config.Subject == "" || ref.ChannelID != "" || !base.ValidKey(ref.SessionID) {
		return noAccess, nil
	}
	if _, err := s.chatSession(ctx, restart.Config.Subject, ref); err != nil {
		if chatAccessUnavailable(err) {
			return noAccess, nil
		}
		return "", err
	}
	session, err := s.agents.Store().FindSession(ctx, "chat/"+string(ref.ChannelID), ref.SessionID)
	if err != nil && !errors.Is(err, errors.ErrNotFound) {
		return "", err
	}
	if err != nil || session.ID != restart.entry.SessionID || restart.entry.RunID != "" || restart.entry.StepRunID != "" {
		return "The original Chat session binding is unavailable", nil
	}
	available, err := s.resources.IsResolvedAvailable(ctx, restart.Config.Model, llm.Requirements{Kind: llm.KindLLM, Tools: len(restart.Config.Tools) > 0})
	if err != nil {
		return "", err
	}
	if !available {
		return "The original Chat model is no longer available", nil
	}
	return "", nil
}

func (s *Service) restoreSegmentBinding(ctx context.Context, restart *restartTurn) error {
	held, err := s.agents.Store().ReleasedNotifications(ctx, restart.entry.SessionID, restart.entry.ID)
	if err != nil {
		return err
	}
	restart.batch = held
	entries, err := s.runEntries(ctx, restart.entry.SessionID, restart.entry.ID, 0)
	if err != nil {
		return err
	}
	steers := map[base.AgentEntryID][]agentmodel.Entry{}
	for _, row := range entries {
		if (row.Source == "steer" || row.Source == "notification") && row.HostMessageID != "" && row.ConsumedBy != "" {
			steers[row.ConsumedBy] = append(steers[row.ConsumedBy], row)
		}
	}
	firstModel := true
	for index, row := range entries {
		batch, ok := steers[row.ID]
		if row.Role != "assistant" || row.Source != "model" {
			continue
		}
		if firstModel && ok {
			batch = append(append(slices.Clone(held), restart.entry), batch...)
		}
		firstModel = false
		if !ok {
			continue
		}
		keep, err := s.continueWakeReply(ctx, chatSessionRef(restart.Config).SessionID, restart.replyTo, row, batch)
		if err != nil {
			return err
		}
		if keep {
			restart.batch = append(restart.batch, batch...)
			continue
		}
		if err := s.finishSplitSegment(ctx, restart, entries[:index], row.Seq); err != nil {
			return err
		}
		steer := batch[len(batch)-1]
		restart.batch = batch[:len(batch)-1]
		restart.turnID, restart.replyTo, restart.segmentSeq = replySegmentID(row.ID), steer.HostMessageID, row.Seq-1
		if steer.Source == "notification" {
			reply, err := s.projectedWakeReply(ctx, chatSessionRef(restart.Config).SessionID, steer.HostMessageID)
			if err != nil {
				return err
			}
			if reply != nil {
				restart.turnID = reply.ID
			}
		}
	}
	return nil
}

func (s *Service) finishSplitSegment(ctx context.Context, restart *restartTurn, entries []agentmodel.Entry, before int64) error {
	turn, err := s.store.ChatMessage(ctx, chatSessionRef(restart.Config).SessionID, restart.turnID)
	if errors.Is(err, errors.ErrNotFound) {
		return nil
	}
	if err != nil || turn.Status != model.MessageStatusRunning {
		return err
	}
	a := &access{
		s: s, cfg: restart.Config, handle: agent.Handle{InputEntryID: restart.entry.ID, SessionID: restart.entry.SessionID},
		turnID: turn.ID, replyTo: turn.ReplyTo, batch: restart.batch, startedAt: turn.Time, segmentSeq: restart.segmentSeq, opened: true,
		toolKinds: toolKindsByName(restart.Config.Tools), taskIDs: []base.TaskID{},
	}
	a.resetSegment()
	if err := a.restoreSegment(ctx, entries); err != nil {
		return err
	}
	return a.flushSegment(ctx, model.MessageStatusSucceeded, "", before)
}

func (a *access) restoreTurn(ctx context.Context, restart *restartTurn) error {
	sessionID := chatSessionRef(a.cfg).SessionID
	a.inputID = a.cfg.TriggerMessage.ID
	a.inputAt = a.cfg.TriggerMessage.Time
	a.segmentSeq = restart.segmentSeq
	a.replyTo = restart.replyTo
	a.batch = restart.batch
	turn, err := a.s.store.ChatMessage(ctx, sessionID, a.turnID)
	if errors.Is(err, errors.ErrNotFound) {
		if _, err := a.s.store.ChatMessage(ctx, sessionID, a.inputID); errors.Is(err, errors.ErrNotFound) && !restart.Deferred {
			if _, err := a.saveTrigger(ctx); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
		reply, err := a.s.store.ChatMessage(ctx, sessionID, a.replyTo)
		if err != nil {
			return err
		}
		if err := a.startSegment(ctx, a.turnID, a.replyTo, reply.Time); err != nil {
			return err
		}
	} else if err != nil {
		return err
	} else {
		a.startedAt = turn.Time
		a.resetSegment()
	}
	a.opened = true
	entries, err := a.s.runEntries(ctx, a.handle.SessionID, a.handle.InputEntryID, 0)
	if err != nil {
		return err
	}
	if err := a.restoreSegment(ctx, entries); err != nil {
		return err
	}
	return nil
}

func (a *access) restoreSegment(ctx context.Context, entries []agentmodel.Entry) error {
	for _, entry := range entries {
		if entry.Role == "assistant" && entry.Seq > a.segmentSeq {
			a.modelName = cmp.Or(entry.ReportedModel, a.modelName)
			if !entry.Usage.IsSQLNull() {
				usage, err := entry.Usage.Decode[llm.Usage]()
				if err != nil {
					return err
				}
				a.addUsage(usage)
			}
		}
		if entry.Role != "tool" || entry.Status != "succeeded" && (entry.Status != "running" || entry.ContentID == "") {
			continue
		}
		switch entry.ToolID {
		case "search", "automation.list", "automation.save", "run.list":
			value, err := a.s.agents.Store().Content(ctx, entry.ContentID)
			if err != nil {
				return err
			}
			var text strings.Builder
			for _, part := range decodeParts(value) {
				if part.Type == llm.PartText {
					text.WriteString(part.Text)
				}
			}
			if err := a.recordToolMetadata(a.toolContext(ctx), entry.ToolID, text.String()); err != nil {
				return err
			}
		default:
			messages, err := a.s.agents.Store().EntryMessages(ctx, entry)
			if err != nil {
				return err
			}
			for _, message := range messages {
				if !message.IsError {
					if err := a.confirmReceipt(ctx, message); err != nil {
						return err
					}
				}
			}
		}
	}
	for len(entries) > 0 && entries[0].Seq <= a.segmentSeq {
		entries = entries[1:]
	}
	sessionID := chatSessionRef(a.cfg).SessionID
	rows, err := a.s.entryRows(ctx, sessionID, a.turnID, entries, a.toolKinds)
	if err != nil {
		return err
	}
	for _, row := range rows {
		switch row.Type {
		case model.SubmessageTypeText:
			a.segmentText = append(a.segmentText, row.Content)
			a.texts++
		case model.SubmessageTypeReasoning:
			a.reasoning++
		case model.SubmessageTypeTool:
			data, err := row.DecodeSubmessageData()
			if err != nil {
				return err
			}
			a.toolBlocks[toolKey(base.AgentEntryID(row.Step), data.CallID)] = row.ID
			if row.Status != model.MessageStatusRunning {
				a.tools++
				a.kinds[data.Kind]++
				if row.Status != model.MessageStatusSucceeded {
					a.failed++
				}
			}
		}
	}
	a.blocks = int64(len(rows))
	return a.s.store.ReplaceSubmessages(ctx, sessionID, a.turnID, rows)
}

// InterruptTurns repairs running turns left by the previous process at startup: rebuild blocks by entry, then mark segments and remaining nonterminal blocks interrupted.
func (s *Service) InterruptTurns(ctx context.Context) error {
	return s.interruptTurns(ctx, nil, nil)
}

func (s *Service) interruptTurns(ctx context.Context, keep map[base.AgentEntryID]bool, projected map[string]bool) error {
	if err := s.settleInputs(ctx, "", "", keep); err != nil {
		return err
	}
	rows, err := s.store.RunningChatTurns(ctx)
	if err != nil {
		return err
	}
	for _, m := range rows {
		if projected[m.ID] {
			continue
		}
		if err := s.interruptTurn(ctx, m); err != nil {
			if keep == nil {
				return err
			}
			if err := sessionRecoveryError(ctx, m.SessionID, err); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Service) interruptTurn(ctx context.Context, m model.ChatMessage) error {
	reconciled, ok := s.reconcileSegment(ctx, m)
	count := m.SubmessageCount
	var submessages []model.Submessage
	if ok {
		submessages = reconciled
		count = int64(len(reconciled))
	} else if m.Submessages.IsSQLNull() {
		var err error
		if submessages, err = s.readAllSubmessages(ctx, m.SessionID, m.ID); err != nil {
			return err
		}
		count = int64(len(submessages))
	}
	m.Status = model.MessageStatusInterrupted
	if blocking, found, e := s.blockingCard(ctx, model.SessionRef{SessionID: m.SessionID}); e != nil {
		return e
	} else if found {
		d, e := blocking.Deferred.Decode[agentmodel.Deferred]()
		if e != nil {
			return e
		}
		if d.HostMessageID == m.ID {
			m.Status = model.MessageStatusAwaitingInput
		}
	}
	if m.Submessages.IsSQLNull() && !m.Payload.IsSQLNull() {
		if data, e := m.Payload.Decode[model.BuiltinMessageData](); e == nil && data.Turn != nil {
			data.Notices, data.CallCards, data.ToolSummary = s.projectPayloadSummary(ctx, submessages)
			data.ProjectionVersion = model.ChatProjectionVersion
			if encoded, e := sqltype.EncodeJSON(data); e == nil {
				m.Payload = encoded
			}
		}
	}
	m.SubmessageCount = count
	_, err := s.updateMessage(ctx, m)
	return err
}

// settleInputs also covers a crash between saving a Chat message and accepting its Agent entry.
func (s *Service) settleInputs(ctx context.Context, input base.AgentEntryID, sessionID string, keep map[base.AgentEntryID]bool) error {
	rows, err := s.store.UnsettledChatInputs(ctx, input, sessionID)
	if err != nil {
		return err
	}
	var failures error
	for _, row := range rows {
		if keep[row.SteerInputID] {
			continue
		}
		err := s.settleInput(ctx, row)
		if err != nil && keep != nil {
			err = sessionRecoveryError(ctx, row.SessionID, err)
		}
		failures = errors.Join(failures, err)
	}
	return failures
}

func (s *Service) settleInput(ctx context.Context, row model.ChatMessage) error {
	entry, err := s.agents.Store().SteerEntry(ctx, row.SteerInputID, row.ID)
	if err != nil && !errors.Is(err, errors.ErrNotFound) {
		return err
	}
	if errors.Is(err, errors.ErrNotFound) || entry.Status == "unconsumed" {
		row.Status = model.MessageStatusUnconsumed
	}
	row.SteerInputID = ""
	if row.Status == model.MessageStatusUnconsumed {
		_, err = s.updateMessage(ctx, row)
	} else {
		err = s.store.ClearChatInput(ctx, row.SessionID, row.ID)
	}
	return err
}
