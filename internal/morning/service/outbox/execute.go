package outbox

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"time"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/xlog"
)

// execute calls message.send for one claimed target (status=running), writes terminal state, and recomputes aggregates.
// Each target has independent timing and writes. A cancellation observed before sending keeps the claim's call ID without calling the source.
func (s *Service) execute(ctx context.Context, target model.OutboxTarget) {
	ctx = model.WithToolCaller(ctx, "internal", "outbox")
	finish := func(t model.OutboxTarget) {
		writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		commit, err := s.store.FinishOutboxTarget(writeCtx, t)
		cancel()
		if err != nil {
			if !errors.Is(err, errors.ErrConflict) {
				s.queue.finishPending(ctx, t)
			}
			return
		}
		if commit.Terminal {
			s.publishFinished(ctx, commit.Task)
		}
	}

	fail := func(t model.OutboxTarget, err error) {
		xlog.WithError(zerolog.Ctx(ctx).Warn(), err).Str("outboxID", t.OutboxID).Int64("position", t.Position).Msg("outbox target execution failed")
		t.Status = model.OutboxTargetStatusFailed
		t.ErrorCode, t.Error = describeError(err)
		finish(t)
	}

	task, err := s.store.OutboxTask(ctx, target.OutboxID)
	if err != nil {
		fail(target, err)
		return
	}
	if task.CancelRequested {
		target.Status = model.OutboxTargetStatusCanceled
		finish(target)
		return
	}

	contents, err := s.selectedContents(ctx, task)
	if err != nil {
		fail(target, err)
		return
	}
	options := task.Options.Bytes()
	resolved := make([]channelclient.SendContent, 0, len(contents))
	for _, content := range contents {
		value, resolveErr := s.resolveMedia(ctx, content)
		if resolveErr != nil {
			fail(target, resolveErr)
			return
		}
		resolved = append(resolved, value)
	}

	request := channelclient.SendReq{
		SessionID:       target.SessionID,
		SubsessionID:    target.SubsessionID,
		AnchorMessageID: target.AnchorMessageID,
		Contents:        resolved,
		Options:         options,
	}
	if err := channelclient.ValidateSendRequest(request); err != nil {
		fail(target, err)
		return
	}
	arguments, err := json.Marshal(request)
	if err != nil {
		fail(target, err)
		return
	}

	callCtx := model.WithOutboxID(ctx, target.OutboxID)
	callCtx = model.WithBeforeSendFreeze(callCtx, func(freezeCtx context.Context, finalContents jsontext.Value, hookRevision string) error {
		parsed, parseErr := sqltype.ParseJSON(finalContents)
		if parseErr != nil {
			return errors.ErrInvalidArgument.Wrap(parseErr, "Invalid frozen outbox contents.")
		}
		writeCtx, cancel := context.WithTimeout(context.WithoutCancel(freezeCtx), 5*time.Second)
		defer cancel()
		return s.store.FreezeOutboxTarget(writeCtx, target.OutboxID, target.Position, parsed, hookRevision)
	})
	if s.timeout > 0 {
		var cancel context.CancelFunc
		callCtx, cancel = context.WithTimeout(callCtx, s.timeout)
		defer cancel()
	}
	if task.AutomationID != "" && task.AuthorKind == model.OutboxAuthorRun {
		if s.accounts == nil {
			fail(target, errors.ErrPermissionDenied)
			return
		}
		principal, err := s.accounts.Get(ctx, task.Subject)
		if err != nil {
			fail(target, err)
			return
		}
		if principal == nil || !principal.CanWriteChannel(target.ChannelID) {
			fail(target, errors.ErrPermissionDenied)
			return
		}
	}

	if s.channels == nil || !s.channels.IsOnline(base.ChannelID(target.ChannelID)) {
		fail(target, errors.ErrUnavailable.New("Channel is offline."))
		return
	}

	raw, callErr := s.channels.CallTool(callCtx, model.ToolInvocation{
		CallID: base.ToolCallID(target.CallID), ChannelID: base.ChannelID(target.ChannelID),
		Name: channelclient.ToolMessageSend, Arguments: arguments,
	}, nil)
	var result channelclient.SendResp
	if len(raw) > 0 && json.Unmarshal(raw, &result) != nil {
		result = channelclient.SendResp{}
		callErr = errors.ErrUpstream.New("Invalid Channel message.send result.")
		target.OutcomeUnknown = true
	} else if callErr == nil {
		if valErr := channelclient.ValidateSendResult(target.SessionID, result); valErr != nil {
			callErr = valErr
			target.OutcomeUnknown = true
		}
	}
	messageIDs := make([]string, 0, len(result.Messages))
	for _, message := range result.Messages {
		messageIDs = append(messageIDs, message.ID)
	}
	target.MessageIDs = messageIDs
	target.Data = outboxData(result.Data)
	if callErr != nil {
		if errors.Is(callErr, model.ErrPluginSendDenied) {
			xlog.WithError(zerolog.Ctx(ctx).Warn(), callErr).Str("outboxID", target.OutboxID).Int64("position", target.Position).Msg("outbox target denied by plugin")
			target.Status = model.OutboxTargetStatusDeniedByPlugin
			target.OutcomeUnknown = false
			target.ErrorCode, target.Error = describePluginDenyError(callErr)
			finish(target)
			return
		}
		if !target.OutcomeUnknown && !isPreSendLocalRejection(callErr, len(messageIDs)) {
			target.OutcomeUnknown = true
		}
		fail(target, callErr)
		return
	}
	target.Status = model.OutboxTargetStatusDone
	target.OutcomeUnknown = false
	finish(target)
}

// isPreSendLocalRejection reports whether a CallTool error definitely rejected the send locally before touching the remote platform.
func isPreSendLocalRejection(err error, messageIDCount int) bool {
	if messageIDCount > 0 {
		return false
	}
	return errors.Is(err, errors.ErrBadRequest) || errors.Is(err, errors.ErrInvalidArgument) || errors.Is(err, errors.ErrPermissionDenied) || errors.Is(err, errors.ErrNotFound)
}

// selectedContents reads the candidate identified by selected_candidate; no selection or a missing candidate fails directly, without guessing.
func (s *Service) selectedContents(ctx context.Context, task *model.Outbox) ([]model.OutboxContentItem, error) {
	if task.SelectedCandidate == nil {
		return nil, errors.ErrInternal.New("Outbox has no selected candidate.")
	}
	candidate, err := s.store.OutboxCandidate(ctx, task.ID, *task.SelectedCandidate)
	if err != nil {
		return nil, err
	}
	if candidate == nil {
		return nil, errors.ErrInternal.New("Outbox candidate is missing.")
	}
	contents, err := candidate.Contents.Decode[[]model.OutboxContentItem]()
	if err != nil {
		return nil, errors.ErrInternal.Wrap(err, "Invalid outbox candidate contents.")
	}
	return contents, nil
}

// describePluginDenyError preserves the safe plugin deny detail ("denied by <pkg>: <reason>").
func describePluginDenyError(err error) (string, string) {
	report := errors.Describe(err)
	if report == nil {
		return errors.Describe(model.ErrPluginSendDenied).Code, "Message send denied by plugin"
	}
	return report.Code, cmp.Or(report.Detail, report.Message)
}

// describeError extracts a stable error code and safe message.
func describeError(err error) (string, string) {
	report := errors.Describe(err)
	if report == nil {
		return "", ""
	}
	return report.Code, report.Message
}

// outboxData saves source result JSON; empty or invalid results are not written.
func outboxData(raw []byte) sqltype.JSON {
	if len(raw) == 0 {
		return sqltype.JSON{}
	}
	value, err := sqltype.ParseJSON(raw)
	if err != nil {
		return sqltype.JSON{}
	}
	return value
}
