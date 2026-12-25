package agentchannel

import (
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"

	"github.com/vibeidle/morning/internal/morningcli/query"
	"github.com/vibeidle/morning/pkg/channel"
	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// sessionListFilterSchema declares the source filter for session.list, supporting exact working-directory filtering.
// Omission is equivalent to an empty object; the SDK preserves this subtree while fixing the remaining standard metadata.
const sessionListFilterSchema = `{
	"type": "object",
	"properties": {
		"filter": {
			"type": "object",
			"properties": {
				"cwd": {"type": "string", "minLength": 1, "title": "Working directory"}
			},
			"additionalProperties": false
		}
	}
}`

// toolset holds read-only queries and file routes; all tools reuse query instead of implementing separate queries.
type toolset struct {
	reader      *query.Reader
	displayName string
	selfID      string
	files       fileServer
}

// register declares this Channel's read-only tools, excluding write tools and directory sync.
func (t *toolset) register(service *channel.Service) error {
	handlers := []struct {
		name    string
		handler channel.Handler
	}{
		{channelmodel.ToolChannelInfo, t.channelInfo},
		{channelmodel.ToolSessionGet, t.sessionGet},
		{channelmodel.ToolMessageList, t.messageList},
		{channelmodel.ToolMessageEstimate, t.messageEstimate},
		{channelmodel.ToolMessageSearch, t.messageSearch},
		{channelmodel.ToolMessageGet, t.messageGet},
		{channelmodel.ToolSubmessageList, t.submessageList},
		{channelmodel.ToolSubsessionGet, t.subsessionGet},
		{channelmodel.ToolFileResolve, t.resolveFiles},
	}
	for _, item := range handlers {
		if err := service.Handle(item.name, item.handler); err != nil {
			return err
		}
	}
	return service.Tool(channelmodel.ToolSpec{
		Name:        channelmodel.ToolSessionList,
		InputSchema: jsontext.Value(sessionListFilterSchema),
	}, t.sessionList)
}

// pageInput holds the pagination parameters shared by the three list types.
type pageInput struct {
	After  string `json:"after"`
	Before string `json:"before"`
	Limit  int    `json:"limit"`
}

// pageOptions passes protocol parameters directly to query for validation; a zero limit uses query's default.
func (in pageInput) pageOptions() query.PageOptions {
	return query.PageOptions{Limit: in.Limit, After: in.After, Before: in.Before}
}

func (t *toolset) channelInfo(_ context.Context, call *channel.Call) error {
	name, self := t.displayName, t.selfID
	return call.JSON(channelmodel.ChannelInfo{DisplayName: &name, SelfID: &self})
}

func (t *toolset) sessionList(ctx context.Context, call *channel.Call) error {
	var in struct {
		pageInput
		Filter jsontext.Value `json:"filter"`
	}
	if err := decode(call, &in); err != nil {
		return err
	}
	value, err := t.reader.ListSessions(ctx, query.SessionOptions{
		PageOptions: in.pageOptions(),
		Filter:      string(in.Filter),
	})
	return respond(call, value, err)
}

func (t *toolset) sessionGet(ctx context.Context, call *channel.Call) error {
	var in struct {
		SessionID string `json:"sessionID"`
	}
	if err := decode(call, &in); err != nil {
		return err
	}
	value, err := t.reader.GetSession(ctx, in.SessionID)
	return respond(call, value, err)
}

func (t *toolset) messageList(ctx context.Context, call *channel.Call) error {
	var in struct {
		pageInput
		SessionID    string `json:"sessionID"`
		SubsessionID string `json:"subsessionID"`
		Start        string `json:"start"`
		End          string `json:"end"`
		Type         string `json:"type"`
		SenderID     string `json:"senderID"`
	}
	if err := decode(call, &in); err != nil {
		return err
	}
	value, err := t.reader.ListMessages(ctx, in.SessionID, query.MessageOptions{
		PageOptions: in.pageOptions(),
		Subsession:  in.SubsessionID,
		Sender:      in.SenderID,
		Start:       in.Start,
		End:         in.End,
		Type:        in.Type,
	})
	return respond(call, value, err)
}

func (t *toolset) messageGet(ctx context.Context, call *channel.Call) error {
	var in struct {
		SessionID string `json:"sessionID"`
		MessageID string `json:"messageID"`
	}
	if err := decode(call, &in); err != nil {
		return err
	}
	value, err := t.reader.GetMessage(ctx, in.SessionID, in.MessageID)
	return respond(call, value, err)
}

func (t *toolset) messageEstimate(ctx context.Context, call *channel.Call) error {
	var in channelmodel.MessageEstimateQuery
	if err := decode(call, &in); err != nil {
		return err
	}
	value, err := t.reader.EstimateMessages(ctx, in)
	return respond(call, value, err)
}

func (t *toolset) messageSearch(ctx context.Context, call *channel.Call) error {
	var in struct {
		pageInput
		SessionID    string `json:"sessionID"`
		SubsessionID string `json:"subsessionID"`
		Start        string `json:"start"`
		End          string `json:"end"`
		Type         string `json:"type"`
		SenderID     string `json:"senderID"`
		Keyword      string `json:"keyword"`
	}
	if err := decode(call, &in); err != nil {
		return err
	}
	value, err := t.reader.SearchMessages(ctx, in.SessionID, query.MessageOptions{
		PageOptions: in.pageOptions(),
		Subsession:  in.SubsessionID,
		Sender:      in.SenderID,
		Start:       in.Start,
		End:         in.End,
		Type:        in.Type,
		Keyword:     in.Keyword,
	})
	return respond(call, value, err)
}

func (t *toolset) submessageList(ctx context.Context, call *channel.Call) error {
	var in struct {
		pageInput
		SessionID string `json:"sessionID"`
		MessageID string `json:"messageID"`
	}
	if err := decode(call, &in); err != nil {
		return err
	}
	value, err := t.reader.ListSubmessages(ctx, in.SessionID, in.MessageID, in.pageOptions())
	return respond(call, value, err)
}

func (t *toolset) subsessionGet(ctx context.Context, call *channel.Call) error {
	var in struct {
		SessionID    string `json:"sessionID"`
		SubsessionID string `json:"subsessionID"`
	}
	if err := decode(call, &in); err != nil {
		return err
	}
	value, err := t.reader.GetSubsession(ctx, in.SessionID, in.SubsessionID)
	return respond(call, value, err)
}

// decode strictly decodes arguments already validated against their declaration; unknown fields still fail as user input errors.
func decode(call *channel.Call, value any) error {
	if err := json.Unmarshal(call.Arguments, value, json.RejectUnknownMembers(true)); err != nil {
		return errors.ErrInvalidArgument.New("Invalid tool arguments.")
	}
	return nil
}

// respond writes successful results; oversized records get the safe reason=record_too_large, and other query errors map by category.
func respond(call *channel.Call, value any, err error) error {
	if err == nil {
		return call.JSON(value)
	}
	var data any
	if errors.Is(err, query.ErrRecordTooLarge) {
		data = map[string]string{"reason": "record_too_large"}
	}
	return call.Fail(err, data)
}
