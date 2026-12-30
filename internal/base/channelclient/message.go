package channelclient

import (
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"unicode/utf8"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// GetMessage makes one call through the fixed account's reverse connection; the result does not trigger message archiving or automatic resending.
func (c *Client) GetMessage(ctx context.Context, sessionID, messageID string) (MessageResp, error) {
	if !base.ValidKey(sessionID) || !base.ValidKey(messageID) {
		return MessageResp{}, errors.ErrInvalidArgument
	}
	result, err := c.standard[MessageResp](ctx, ToolMessageGet, map[string]string{"sessionID": sessionID, "messageID": messageID})
	if err == nil {
		if result.ID != messageID || result.SessionID != sessionID {
			return result, errors.ErrUpstream.New("Invalid source message.")
		}
		if err = ValidateSubsessions(result.Subsessions, result.SubsessionID); err != nil {
			return result, err
		}
		if err = validateRecordSize(result); err != nil {
			return result, err
		}
	}
	return result, err
}

// ListMessages makes one call through the fixed account's reverse connection; the result does not trigger message archiving or automatic resending.
func (c *Client) ListMessages(ctx context.Context, request MessageQuery) (MessagePage, error) {
	if !base.ValidKey(request.SessionID) || !validPageBounds(request.After, request.Before) {
		return MessagePage{}, errors.ErrInvalidArgument
	}
	limit, err := normalizeLimit(request.Limit)
	if err != nil {
		return MessagePage{}, err
	}
	start, end, err := request.TimeRange()
	if err != nil {
		return MessagePage{}, errors.ErrInvalidArgument.New(err.Error())
	}
	request.Limit = limit
	result, err := c.callPage[MessagePage](ctx, ToolMessageList, request)
	if err == nil {
		if metaErr := validatePageWithOptions(result.Pagination, result.Total, len(result.Items), request.Limit, request.After, request.Before, currentDirection(result.Pagination, request.After, request.Before, request.Start != ""), true); metaErr != nil {
			return result, metaErr
		}
		for _, item := range result.Items {
			if !base.ValidKey(item.ID) || item.SessionID != request.SessionID || item.SubsessionID != request.SubsessionID {
				return result, errors.ErrUpstream.New("Channel returned a message from another session.")
			}
			if request.Start != "" && (item.Time.IsZero() || item.Time.Before(start)) || request.End != "" && (item.Time.IsZero() || !item.Time.Before(end)) {
				return result, errors.ErrUpstream.New("Channel returned a message outside the requested time range.")
			}
			if err = ValidateSubsessions(item.Subsessions, item.SubsessionID); err != nil {
				return result, err
			}
			if err = validateRecordSize(item); err != nil {
				return result, err
			}
		}
	}
	return result, err
}

// SearchMessages calls the optional standard message.search tool on an online Channel and validates the returned MessagePage.
func (c *Client) SearchMessages(ctx context.Context, request MessageSearchQuery) (MessagePage, error) {
	if request.Keyword == "" || utf8.RuneCountInString(request.Keyword) > 4096 || !validPageBounds(request.After, request.Before) {
		return MessagePage{}, errors.ErrInvalidArgument
	}
	if request.SessionID != "" && !base.ValidKey(request.SessionID) {
		return MessagePage{}, errors.ErrInvalidArgument
	}
	if request.SubsessionID != "" && (request.SessionID == "" || !base.ValidKey(request.SubsessionID)) {
		return MessagePage{}, errors.ErrInvalidArgument
	}
	if request.SenderID != "" && !base.ValidKey(request.SenderID) || request.Type != "" && !base.ValidKey(request.Type) {
		return MessagePage{}, errors.ErrInvalidArgument
	}
	limit, err := normalizeLimit(request.Limit)
	if err != nil {
		return MessagePage{}, err
	}
	start, end, err := request.TimeRange()
	if err != nil {
		return MessagePage{}, errors.ErrInvalidArgument.New(err.Error())
	}
	request.Limit = limit
	result, err := c.callPage[MessagePage](ctx, ToolMessageSearch, request)
	if err == nil {
		if metaErr := validatePage(result.Pagination, result.Total, len(result.Items), request.Limit, request.After, request.Before, currentDirection(result.Pagination, request.After, request.Before, request.Start != "")); metaErr != nil {
			return result, metaErr
		}
		for _, item := range result.Items {
			if !base.ValidKey(item.ID) || !base.ValidKey(item.SessionID) {
				return result, errors.ErrUpstream.New("Channel returned a message with invalid identity.")
			}
			if request.SessionID != "" && item.SessionID != request.SessionID {
				return result, errors.ErrUpstream.New("Channel returned a message from another session.")
			}
			if request.SubsessionID != "" && item.SubsessionID != request.SubsessionID {
				return result, errors.ErrUpstream.New("Channel returned a message from another subsession.")
			}
			if request.Start != "" && (item.Time.IsZero() || item.Time.Before(start)) || request.End != "" && (item.Time.IsZero() || !item.Time.Before(end)) {
				return result, errors.ErrUpstream.New("Channel returned a message outside the requested time range.")
			}
			if err = ValidateSubsessions(item.Subsessions, item.SubsessionID); err != nil {
				return result, err
			}
			if err = validateRecordSize(item); err != nil {
				return result, err
			}
		}
	}
	return result, err
}

// SendMessage calls message.send once through the fixed account's reverse connection; the result does not trigger message archiving or automatic resending.
func (c *Client) SendMessage(ctx context.Context, request SendReq) (SendResp, error) {
	if err := ValidateSendRequest(request); err != nil {
		return SendResp{}, err
	}
	arguments, marshalErr := json.Marshal(request)
	if marshalErr != nil {
		return SendResp{}, errors.ErrInvalidArgument
	}
	raw, err := c.standardCall(ctx, ToolMessageSend, arguments, false, nil)
	var result SendResp
	if len(raw) > 0 && json.Unmarshal(raw, &result) != nil {
		return SendResp{}, errors.ErrUpstream.New("Invalid Channel message.send result.")
	}
	if err != nil {
		return result, err
	}
	if err := ValidateSendResult(request.SessionID, result); err != nil {
		return result, err
	}
	return result, nil
}

// ValidateSendRequest checks message.send arguments; the source is responsible for media accessibility.
func ValidateSendRequest(request SendReq) error {
	if !base.ValidKey(request.SessionID) || len(request.Contents) == 0 || len(request.Contents) > 100 {
		return errors.ErrInvalidArgument.New("A session and 1 to 100 contents are required.")
	}
	if request.SubsessionID != "" && request.AnchorMessageID != "" {
		return errors.ErrInvalidArgument.New("subsessionID and anchorMessageID are mutually exclusive.")
	}
	if request.SubsessionID != "" && !base.ValidKey(request.SubsessionID) || request.AnchorMessageID != "" && !base.ValidKey(request.AnchorMessageID) {
		return errors.ErrInvalidArgument.New("Invalid thread reference.")
	}
	if len(request.Options) > 0 && !validToolObject(request.Options) {
		return errors.ErrInvalidArgument.New("options must be a JSON object.")
	}
	for _, content := range request.Contents {
		if content.ReplyToMessageID != "" && !base.ValidKey(content.ReplyToMessageID) {
			return errors.ErrInvalidArgument.New("Invalid replyToMessageID.")
		}
		media := make([]base.Media, len(content.Media))
		for index, item := range content.Media {
			media[index] = base.Media{URL: item.URL, Type: item.Type, Name: item.Name, MIMEType: item.MIMEType, Size: item.Size}
		}
		if err := base.ValidateContent(content.Type, content.Content, media, content.Mentions); err != nil {
			return err
		}
	}
	return nil
}

// ValidateSendResult checks messages and data in sent; message IDs may be empty.
func ValidateSendResult(sessionID string, result SendResp) error {
	if result.Messages == nil {
		return errors.ErrUpstream.New("Channel returned no sent messages.")
	}
	if len(result.Data) > 512<<10 || len(result.Data) > 0 && !validToolObject(result.Data) {
		return errors.ErrUpstream.New("Channel returned an invalid operation result.")
	}
	for _, message := range result.Messages {
		if message.SessionID != sessionID || message.ID != "" && !base.ValidKey(message.ID) || message.SenderID != "" && !base.ValidKey(message.SenderID) {
			return errors.ErrUpstream.New("Channel returned an invalid sent message identity.")
		}
		if message.ReplyTo != "" && !base.ValidKey(message.ReplyTo) || message.SubsessionID != "" && !base.ValidKey(message.SubsessionID) {
			return errors.ErrUpstream.New("Channel returned an invalid sent message reference.")
		}
		if err := base.ValidateContent(message.Type, message.Content, message.Media, message.Mentions); err != nil {
			return errors.ErrUpstream.New("Channel returned an invalid sent message.")
		}
		if err := ValidateSubsessions(message.Subsessions, message.SubsessionID); err != nil {
			return err
		}
	}
	return nil
}

// DecodeSendResult reads known messages/data from failure responses without requiring a complete result.
func DecodeSendResult(raw jsontext.Value) SendResp {
	var result SendResp
	if len(raw) == 0 || json.Unmarshal(raw, &result) != nil {
		return SendResp{}
	}
	return result
}
