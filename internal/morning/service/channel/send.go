package channel

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

var mediaContentTypes = []string{base.MessageTypeImage, base.MessageTypeVoice, base.MessageTypeVideo, base.MessageTypeFile, base.MessageTypeSticker}

// SendMessage calls message.send once, logs the call, and returns the sent result.
// Started sends survive caller disconnects; CallTool handles queueing, timeouts and results centrally.
func (service *Service) SendMessage(ctx context.Context, request model.DirectSend) (jsontext.Value, error) {
	arguments, err := sendArguments(request)
	if err != nil {
		return nil, err
	}
	raw, err := service.CallTool(ctx, model.ToolInvocation{
		CallID:     request.CallID,
		ChannelID:  request.ChannelID,
		Name:       channelclient.ToolMessageSend,
		Arguments:  arguments,
		Detach:     !request.CancelWithCaller,
		CallerKind: request.CallerKind,
		CallerID:   request.CallerID,
	}, nil)
	if err != nil {
		return raw, err
	}
	var result channelclient.SendResp
	if json.Unmarshal(raw, &result) != nil {
		return nil, errors.ErrUpstream.New("Invalid Channel message.send result.")
	}
	if err := channelclient.ValidateSendResult(request.SessionID, result); err != nil {
		return raw, err
	}
	return raw, nil
}

// SendMessageStream streams one message.send call, holding its send slot until the stream ends.
// Queued sends retain caller cancellation; started sends survive disconnects. The timer includes queueing and stops at sent to keep receiving replies.
func (service *Service) SendMessageStream(ctx context.Context, request model.DirectSend, emit func(model.ToolFrame) error) (jsontext.Value, error) {
	arguments, err := sendArguments(request)
	if err != nil {
		return nil, err
	}
	if request.CallID == "" {
		request.CallID = base.NewToolCallID()
	}
	callContext, cancel := context.WithCancelCause(context.WithoutCancel(ctx))
	defer cancel(nil)
	var timedOut atomic.Bool
	timer := time.AfterFunc(service.ToolCallTimeout(request.ChannelID, channelclient.ToolMessageSend), func() {
		timedOut.Store(true)
		cancel(context.DeadlineExceeded)
	})
	defer timer.Stop()
	var sent jsontext.Value
	result, failure := service.callTool(ctx, callContext, model.ToolInvocation{
		CallID:     request.CallID,
		ChannelID:  request.ChannelID,
		Name:       channelclient.ToolMessageSend,
		Arguments:  arguments,
		Stream:     true,
		CallerKind: request.CallerKind,
		CallerID:   request.CallerID,
	}, func(frame model.ToolFrame) error {
		if frame.ID == 0 {
			return nil
		}
		switch frame.Event {
		case "sent":
			timer.Stop()
			if sent != nil {
				return errors.ErrUpstream.New("Channel sent message.send result twice.")
			}
			var result channelclient.SendResp
			if json.Unmarshal(frame.Data, &result) != nil {
				return errors.ErrUpstream.New("Invalid Channel message.send result.")
			}
			if err := channelclient.ValidateSendResult(request.SessionID, result); err != nil {
				return err
			}
			sent = frame.Data
		case "done":
			if sent == nil {
				return errors.ErrUpstream.New("Channel ended message.send without a sent result.")
			}
		}
		if emit != nil {
			return emit(frame)
		}
		return nil
	})
	if sent != nil {
		return sent, nil
	}
	if failure != nil && timedOut.Load() {
		service.markToolCallTimeout(callContext, request.CallID)
		return result, errors.ErrUpstreamTimeout
	}
	if failure != nil {
		return result, failure
	}
	if sent == nil {
		return nil, errors.ErrUpstream.New("Channel ended message.send without a sent result.")
	}
	return sent, nil
}

// markToolCallTimeout marks the call log as timed out when the independent timer finishes first.
func (service *Service) markToolCallTimeout(ctx context.Context, callID base.ToolCallID) {
	finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	row, err := service.store.ToolCall(finish, callID)
	if err != nil {
		return
	}
	report := errors.Describe(errors.ErrUpstreamTimeout)
	row.Status, row.ErrorCode, row.Error = "failed", report.Code, cmp.Or(report.Detail, report.Message)
	_ = service.store.FinishToolCall(finish, row)
}

// sendArguments assembles and validates one message.send call's arguments, checking media references only for syntax.
func sendArguments(request model.DirectSend) (jsontext.Value, error) {
	if err := request.ChannelID.Validate(); err != nil {
		return nil, err
	}
	contents := make([]channelclient.SendContent, len(request.Contents))
	for index, content := range request.Contents {
		resolved, err := resolveSendContent(content)
		if err != nil {
			return nil, err
		}
		contents[index] = resolved
	}
	value := channelclient.SendReq{SessionID: request.SessionID, SubsessionID: request.SubsessionID, AnchorMessageID: request.AnchorMessageID, Contents: contents, Options: request.Options}
	if err := channelclient.ValidateSendRequest(value); err != nil {
		return nil, err
	}
	encoded, err := sqltype.EncodeJSON(value)
	if err != nil {
		return nil, errors.ErrInvalidArgument.New("Invalid message JSON.")
	}
	if len(encoded.Bytes()) > 1<<20 {
		return nil, errors.ErrInvalidArgument.New("Message contents exceed 1 MiB.")
	}
	return jsontext.Value(encoded.Bytes()), nil
}

// resolveSendContent preserves media:// references and public URLs, checking only syntax.
func resolveSendContent(content model.OutboxContentItem) (channelclient.SendContent, error) {
	resolved := channelclient.SendContent{Type: content.Type, Content: content.Content, Mentions: content.Mentions, ReplyToMessageID: content.ReplyToMessageID}
	if slices.Contains(mediaContentTypes, content.Type) && strings.HasPrefix(content.Content, "media://") {
		if base.ValidateMediaURL(content.Content) != nil {
			return resolved, errors.ErrInvalidArgument
		}
	}
	for _, item := range content.Media {
		if base.ValidateMediaURL(item.URL) != nil {
			return resolved, errors.ErrInvalidArgument
		}
		resolved.Media = append(resolved.Media, channelclient.SendMedia{URL: item.URL, Type: item.Type, Name: item.Name, MIMEType: item.MIMEType, Size: item.Size})
	}
	return resolved, nil
}
