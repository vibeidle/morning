package http

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"time"
	"unicode/utf8"

	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// MessagesResp contains source query results and does not republish them as real-time events.
type MessagesResp struct {
	// ChannelID is the Channel ID allocated by morning; source data does not determine this ownership.
	ChannelID string `json:"channelID"`

	// Items contains records returned by the current page or operation.
	Items []MessageResp `json:"items" binding:"required"`

	// Pagination describes available paging directions; cursors are omitted for directions with no more records.
	Pagination PaginationResp `json:"pagination" binding:"required"`

	// Total is the exact total under the current filters, unaffected by the cursor; omitted if counting is expensive.
	Total *int64 `json:"total,omitempty"`
}

// MessageResp is the morning API output schema; Payload preserves the JSON object.
type MessageResp struct {
	// ID is the source record ID, unique within its Channel and parent resource.
	ID string `json:"id" binding:"required"`

	// ChannelID is the trusted Channel ownership assigned by morning.
	ChannelID string `json:"channelID" binding:"required"`

	// SessionID is the source session ID within its Channel.
	SessionID string `json:"sessionID" binding:"required"`

	// SessionName is the session display name snapshot carried by the message.
	SessionName string `json:"sessionName"`

	// SenderID is the source sender ID; empty if unknown.
	SenderID string `json:"senderID"`

	// SenderName is the sender display name snapshot carried by the message.
	SenderName string `json:"senderName"`

	// IsSelf indicates whether the source confirms the current account sent the message.
	IsSelf bool `json:"isSelf"`

	// IsMentionSelf indicates an explicit mention of the current account; false means unconfirmed, and mentions of all members do not count.
	IsMentionSelf bool `json:"isMentionSelf"`

	// Time is when the event occurred at the source; omitted if unknown, never replaced with the receipt time.
	Time time.Time `json:"time,omitzero" format:"date-time"`

	// Type is the message or resource category, interpreted according to the endpoint contract.
	Type string `json:"type" binding:"required"`

	// Content is the message body, with meaning determined by Type.
	Content string `json:"content"`

	// ReplyTo is the replied-to or quoted message ID in the same session; empty if only a quote snapshot is available.
	ReplyTo string `json:"replyTo,omitempty"`

	// Status is the message status; empty for ordinary messages, otherwise the status of an Agent input or reply segment.
	Status string `json:"status,omitempty"`

	// SubsessionID is the containing subsession; omission means the main timeline.
	SubsessionID string `json:"subsessionID,omitempty"`

	// Subsessions contains direct child subsession summaries on the anchor message; the subsessions table is authoritative.
	Subsessions []SubsessionSummaryResp `json:"subsessions,omitzero"`

	// SubmessageCount is the number of direct inline children or total on-demand blocks; omitted when 0.
	SubmessageCount int `json:"submessageCount,omitzero"`

	// Submessages is the inline submessage tree; on-demand blocks are read through submessage.list.
	Submessages []SubmessageResp `json:"submessages,omitempty"`

	// Media lists message attachments; JSON subvalues do not have separate tables.
	Media []base.Media `json:"media"`

	// Mentions lists message mentions; JSON subvalues do not have separate tables.
	Mentions []base.Mention `json:"mentions"`

	// Payload is the source extension JSON object, preserving original fields.
	Payload jsontext.Value `json:"payload,omitzero" swaggertype:"object"`
}

// SubsessionSummaryResp summarizes a direct child subsession of an anchor message; it does not replace the subsessions table snapshot.
type SubsessionSummaryResp struct {
	// ID is the source subsession ID, unique within the anchor array.
	ID string `json:"id"`

	// Name is the source subsession name, at most 256 bytes.
	Name string `json:"name"`

	// ReplyCount is the source subsession reply count, without local accumulation.
	ReplyCount int `json:"replyCount"`

	// LastReplyTime is the last reply time; omitted if unknown.
	LastReplyTime time.Time `json:"lastReplyTime,omitzero" format:"date-time"`

	// CreatedAt provides stable creation order; if unknown, it is omitted and sorts after known times.
	CreatedAt time.Time `json:"createdAt,omitzero" format:"date-time"`
}

// SubsessionResp is a source subsession snapshot; offline reads may use the backup table or anchor summary.
type SubsessionResp struct {
	// ID is the source subsession ID and need not equal the anchor message ID.
	ID string `json:"id" binding:"required"`

	// SessionID is the source session ID.
	SessionID string `json:"sessionID" binding:"required"`

	// AnchorMessageID is the root session message ID opening the subsession; the message may be in another subsession.
	AnchorMessageID string `json:"anchorMessageID" binding:"required"`

	// Name is the source subsession name.
	Name string `json:"name"`

	// ReplyCount is the source subsession reply count, without local accumulation.
	ReplyCount int `json:"replyCount"`

	// LastReplyTime is the last reply time; omitted if unknown.
	LastReplyTime time.Time `json:"lastReplyTime,omitzero" format:"date-time"`

	// Content is the last reply preview.
	Content string `json:"content"`

	// Payload is the source extension JSON object, preserving original fields.
	Payload jsontext.Value `json:"payload,omitzero" swaggertype:"object"`
}

// SubmessageResp is an inline forward node or an on-demand content block.
type SubmessageResp struct {
	// ID is optional for inline nodes; on-demand blocks have stable IDs unique within the message.
	ID string `json:"id,omitempty"`

	// Position is the sequence number of an on-demand block; optional for inline nodes.
	Position int64 `json:"position"`

	// Step groups parts of the same model response; empty for inline nodes.
	Step string `json:"step,omitempty"`

	// SenderID is the source sender ID; empty when only a name is available.
	SenderID string `json:"senderID,omitempty"`

	// SenderName is a snapshot of the sender's display name.
	SenderName string `json:"senderName,omitempty"`

	// Time is the source time; omitted if unknown.
	Time time.Time `json:"time,omitzero" format:"date-time"`

	// Type is the IM message type for inline nodes, or text/reasoning/tool/compaction/notice for on-demand blocks.
	Type string `json:"type"`

	// Status is the on-demand block status; empty for inline nodes.
	Status string `json:"status,omitempty"`

	// Content is standard plain text; empty for tool blocks.
	Content string `json:"content"`

	// Media lists this node's attachments.
	Media []base.Media `json:"media"`

	// Mentions lists this node's mentions.
	Mentions []base.Mention `json:"mentions"`

	// Data contains structured fields, such as tool arguments and output.
	Data jsontext.Value `json:"data,omitempty" swaggertype:"object"`

	// Payload contains standard payload fields and source extensions.
	Payload jsontext.Value `json:"payload,omitempty" swaggertype:"object"`

	// Truncated indicates content or child nodes trimmed by the source.
	Truncated bool `json:"truncated,omitzero"`

	// SubmessageCount is the direct child count or total block count; omitted when 0.
	SubmessageCount int `json:"submessageCount,omitzero"`

	// Submessages contains nested children carried only by inline forward nodes.
	Submessages []SubmessageResp `json:"submessages,omitempty"`
}

// SubmessagesResp lists on-demand blocks from the built-in Channel or forwarded from an external Channel.
type SubmessagesResp struct {
	// Items is the current page, sorted by position ascending.
	Items []SubmessageResp `json:"items" binding:"required"`

	// Pagination describes available paging directions; cursors are omitted for directions with no more records.
	Pagination PaginationResp `json:"pagination" binding:"required"`
}

// NewSubmessageResp parses block media and structured fields at the output boundary; empty collections are returned as [].
func NewSubmessageResp(v model.Submessage) (SubmessageResp, error) {
	media := []base.Media{}
	if !v.Media.IsSQLNull() {
		decoded, err := v.Media.Decode[[]base.Media]()
		if err != nil {
			return SubmessageResp{}, err
		}
		media = decoded
	}
	mentions := []base.Mention{}
	if !v.Mentions.IsSQLNull() {
		decoded, err := v.Mentions.Decode[[]base.Mention]()
		if err != nil {
			return SubmessageResp{}, err
		}
		mentions = decoded
	}
	var data, payload jsontext.Value
	if !v.Data.IsSQLNull() {
		data = v.Data.Bytes()
	}
	if !v.Payload.IsSQLNull() {
		payload = v.Payload.Bytes()
	}
	return SubmessageResp{ID: v.ID, Position: v.Position, Step: v.Step, SenderID: v.SenderID, SenderName: v.SenderName, Time: v.Time.Local(), Type: v.Type, Status: v.Status, Content: v.Content, Media: media, Mentions: mentions, Data: data, Payload: payload, Truncated: v.Truncated}, nil
}

// SubmessageResps preserves the stored order of blocks.
func SubmessageResps(values []model.Submessage) ([]SubmessageResp, error) {
	out := make([]SubmessageResp, len(values))
	for i, v := range values {
		item, err := NewSubmessageResp(v)
		if err != nil {
			return nil, err
		}
		out[i] = item
	}
	return out, nil
}

// NewMessageResp parses message attachments and inline subtrees at the output boundary; SQL NULL attachments and mentions are returned as [], and Payload preserves the original JSON.
func NewMessageResp(v model.Message) (MessageResp, error) {
	media := []base.Media{}
	if !v.Media.IsSQLNull() {
		decoded, err := v.Media.Decode[[]base.Media]()
		if err != nil {
			return MessageResp{}, err
		}
		media = decoded
	}
	mentions := []base.Mention{}
	if !v.Mentions.IsSQLNull() {
		decoded, err := v.Mentions.Decode[[]base.Mention]()
		if err != nil {
			return MessageResp{}, err
		}
		mentions = decoded
	}
	var subsessions []SubsessionSummaryResp
	if !v.Subsessions.IsSQLNull() {
		value, err := v.Subsessions.Decode[[]SubsessionSummaryResp]()
		if err != nil {
			return MessageResp{}, err
		}
		subsessions = value
	}
	var submessages []SubmessageResp
	if !v.Submessages.IsSQLNull() {
		value, err := v.Submessages.Decode[[]SubmessageResp]()
		if err != nil {
			return MessageResp{}, err
		}
		submessages = value
	}
	return MessageResp{ID: v.ID, ChannelID: string(v.ChannelID), SessionID: v.SessionID, SessionName: v.SessionName, SenderID: v.SenderID, SenderName: v.SenderName, IsSelf: v.IsSelf, IsMentionSelf: v.IsMentionSelf, Time: v.Time.Local(), Type: v.Type, Content: v.Content, ReplyTo: v.ReplyTo, Status: v.Status, SubsessionID: v.SubsessionID, Subsessions: subsessions, SubmessageCount: int(v.SubmessageCount), Submessages: submessages, Media: media, Mentions: mentions, Payload: v.Payload.Bytes()}, nil
}

// MessageResps preserves the source order of internal messages.
func MessageResps(values []model.Message) ([]MessageResp, error) {
	out := make([]MessageResp, len(values))
	for i, v := range values {
		item, err := NewMessageResp(v)
		if err != nil {
			return nil, err
		}
		out[i] = item
	}
	return out, nil
}

// MessageHistoryQuery uses a [start,end) time range; dates are interpreted as local midnight.
type MessageHistoryQuery struct {
	// SessionID is the original session ID scoped to the current Channel.
	SessionID string `form:"sessionID"`

	// SubsessionID filters by subsession; omission reads only the main timeline.
	SubsessionID string `form:"subsessionID"`

	// Start is the inclusive time lower bound, accepting RFC3339 or YYYY-MM-DD; omission means unbounded.
	Start string `form:"start"`

	// End is the exclusive time upper bound, accepting RFC3339 or YYYY-MM-DD; omission means unbounded.
	End string `form:"end"`

	// After is the source's opaque cursor, reading records after that position.
	After string `form:"after"`
	// Before is the exclusive upper bound; END locates the last page.
	Before string `form:"before"`

	// Limit is the page size; zero uses 100, with a maximum of 500.
	Limit int `form:"limit,default=100" binding:"min=1,max=500"`

	// Type matches the message category exactly; omission means unrestricted.
	Type string `form:"type"`

	// Keyword filters offline backup content by case-sensitive literal substring; online sources reject nonempty values.
	Keyword string `form:"keyword"`

	// SenderID matches the source sender ID exactly; omission means unrestricted.
	SenderID string `form:"senderID"`

	// Source selects the read target; specify backup to query local backups directly even while the Channel is online.
	Source string `form:"source" enums:"backup"`
}

// ToQuery validates external parameters and converts them to an internal query without mixing in SDK inputs.
// Time bounds include their UTC offset so a Channel in a different time zone cannot reinterpret a date.
func (q MessageHistoryQuery) ToQuery(sessionID string) (model.MessageQuery, error) {
	value := model.MessageQuery{SessionID: sessionID, SubsessionID: q.SubsessionID, After: q.After, Before: q.Before, Limit: q.Limit, Type: q.Type, Keyword: q.Keyword, SenderID: q.SenderID, Source: q.Source}
	if err := (HistoryQuery{After: q.After, Before: q.Before, Limit: q.Limit}).Validate(); err != nil {
		return value, err
	}
	if !base.ValidKey(sessionID) || q.SessionID != "" && q.SessionID != sessionID || q.SubsessionID != "" && !base.ValidKey(q.SubsessionID) || q.SenderID != "" && !base.ValidKey(q.SenderID) || q.Type != "" && !base.ValidKey(q.Type) || utf8.RuneCountInString(q.Keyword) > 4096 || q.Source != "" && q.Source != "backup" {
		return value, errors.ErrInvalidArgument
	}
	start, end, err := q.TimeRange()
	if err != nil {
		return value, errors.ErrInvalidArgument.New(err.Error())
	}

	if q.Start != "" {
		value.Start = start.Format(time.RFC3339Nano)
	}
	if q.End != "" {
		value.End = end.Format(time.RFC3339Nano)
	}
	return value, nil
}

// TimeRange parses time boundaries; zero time means unspecified and is not automatically filled with the current time.
func (q MessageHistoryQuery) TimeRange() (start, end time.Time, err error) {
	return (channelclient.MessageQuery{Start: q.Start, End: q.End}).TimeRange()
}

// MessageEstimateQuery selects a session timeline window and bucket granularity.
type MessageEstimateQuery struct {
	// SubsessionID filters by subsession; omission reads only the main timeline.
	SubsessionID string `form:"subsessionID"`

	// Start is the inclusive lower time bound, accepting RFC3339 or YYYY-MM-DD; omission starts at the earliest message.
	Start string `form:"start"`

	// End is the exclusive upper time bound, accepting RFC3339 or YYYY-MM-DD; omission clamps to the current hour.
	End string `form:"end"`

	// G selects the bucket granularity: day or hour.
	G string `form:"g" enums:"day,hour"`
}

// ToQuery validates estimate query parameters without rewriting source-local date strings.
func (q MessageEstimateQuery) ToQuery(sessionID string) (model.MessageEstimateQuery, error) {
	if !base.ValidKey(sessionID) || q.SubsessionID != "" && !base.ValidKey(q.SubsessionID) {
		return model.MessageEstimateQuery{}, errors.ErrInvalidArgument
	}
	if q.G != "" && q.G != "day" && q.G != "hour" {
		return model.MessageEstimateQuery{}, errors.ErrInvalidArgument.New("g must be day or hour.")
	}
	return model.MessageEstimateQuery{SessionID: sessionID, SubsessionID: q.SubsessionID, Start: q.Start, End: q.End, G: q.G}, nil
}

// MessageEstimateCountsResp counts top-level messages with known times in a range or bucket.
type MessageEstimateCountsResp struct {
	// Messages counts each top-level message once.
	Messages int64 `json:"messages"`

	// TextBytes counts UTF-8 bytes of top-level text messages' own text.
	TextBytes int64 `json:"textBytes"`

	// Tokens estimates text tokens when supported by the source; omitted when unavailable.
	Tokens *int64 `json:"tokens,omitempty"`

	// Types maps standard message types to positive counts summing to messages.
	Types map[string]int64 `json:"types"`
}

// MessageEstimateItemResp describes one nonempty time bucket within the effective estimate range.
type MessageEstimateItemResp struct {
	// Start is the inclusive bucket start timestamp.
	Start time.Time `json:"start" format:"date-time"`

	// End is the exclusive bucket end timestamp.
	End time.Time `json:"end" format:"date-time"`

	// Messages counts each top-level message once.
	Messages int64 `json:"messages"`

	// TextBytes counts UTF-8 bytes of top-level text messages' own text.
	TextBytes int64 `json:"textBytes"`

	// Tokens estimates text tokens when supported by the source; omitted when unavailable.
	Tokens *int64 `json:"tokens,omitempty"`

	// Types maps standard message types to positive counts summing to messages.
	Types map[string]int64 `json:"types"`
}

// MessageEstimateResp reports bucketed message counts from online message.estimate or local backup.db.
type MessageEstimateResp struct {
	// Declared is true when the online source declared and served message.estimate.
	Declared bool `json:"declared"`

	// FromBackup is true when the estimate buckets were aggregated from the local backup database.
	FromBackup bool `json:"fromBackup,omitzero"`

	// G is the effective granularity: day or hour; omitted when neither source estimates nor backups exist.
	G string `json:"g,omitempty" enums:"day,hour"`

	// Start is the effective inclusive bound after alignment; omitted when no estimate source is available.
	Start time.Time `json:"start,omitzero" format:"date-time"`

	// End is the effective exclusive bound after alignment; omitted when no estimate source is available.
	End time.Time `json:"end,omitzero" format:"date-time"`

	// Total sums all returned buckets; omitted when no estimate source is available.
	Total *MessageEstimateCountsResp `json:"total,omitempty"`

	// Items contains nonempty buckets in ascending start order.
	Items []MessageEstimateItemResp `json:"items" binding:"required"`
}

// NewMessageEstimateResp converts an internal estimate result into the HTTP response schema.
func NewMessageEstimateResp(result model.MessageEstimateResult) MessageEstimateResp {
	resp := MessageEstimateResp{
		Declared:   result.Declared,
		FromBackup: result.FromBackup,
		Items:      []MessageEstimateItemResp{},
	}
	if !result.Declared && !result.FromBackup {
		return resp
	}
	est := result.Estimate
	types := est.Total.Types
	if types == nil {
		types = map[string]int64{}
	}
	resp.G = est.G
	resp.Start = est.Start
	resp.End = est.End
	resp.Total = &MessageEstimateCountsResp{
		Messages:  est.Total.Messages,
		TextBytes: est.Total.TextBytes,
		Tokens:    est.Total.Tokens,
		Types:     types,
	}
	resp.Items = make([]MessageEstimateItemResp, len(est.Items))
	for i, item := range est.Items {
		itemTypes := item.Types
		if itemTypes == nil {
			itemTypes = map[string]int64{}
		}
		resp.Items[i] = MessageEstimateItemResp{
			Start:     item.Start,
			End:       item.End,
			Messages:  item.Messages,
			TextBytes: item.TextBytes,
			Tokens:    item.Tokens,
			Types:     itemTypes,
		}
	}
	return resp
}

// SendReq directly requests message.send; stream is an explicit switch, independent of Accept.
type SendReq struct {
	// SessionID is the source session ID; required for external Channels.
	SessionID string `json:"sessionID"`

	// SubsessionID replies in an existing subsession; mutually exclusive with AnchorMessageID.
	SubsessionID string `json:"subsessionID,omitempty"`

	// AnchorMessageID opens a subsession anchored at this message or replies in its subsession.
	AnchorMessageID string `json:"anchorMessageID,omitempty"`

	// Contents contains 1..100 messages to send in order.
	Contents []OutboxContentItemReq `json:"contents" binding:"required,min=1,max=100,dive"`

	// Options is a JSON object of source-specific send options.
	Options jsontext.Value `json:"options,omitempty" swaggertype:"object"`

	// Stream requests SSE frames to be forwarded individually; it is the only streaming switch, independent of the client's Accept.
	Stream bool `json:"stream"`
}

// ContentItems converts to internal send content and rejects incomplete input.
func (r SendReq) ContentItems() ([]model.OutboxContentItem, error) {
	if len(r.Contents) == 0 {
		return nil, errors.ErrInvalidArgument.New("At least one content is required.")
	}
	return outgoingContents(r.Contents), nil
}

// OutboxContentItemReq describes one message; all content is validated together before sending.
type OutboxContentItemReq struct {
	// Type is the standard message type.
	Type string `json:"type" binding:"required"`

	// Content is the message body.
	Content string `json:"content"`

	// Media contains directly usable global media references.
	Media []base.Media `json:"media,omitempty"`

	// Mentions contains mentioned source accounts.
	Mentions []base.Mention `json:"mentions,omitempty"`

	// ReplyToMessageID is the source message ID being replied to.
	ReplyToMessageID string `json:"replyToMessageID,omitempty"`
}

// outgoingContents converts public content DTOs in their original order, preserving attachments, mentions, and replies.
func outgoingContents(values []OutboxContentItemReq) []model.OutboxContentItem {
	result := make([]model.OutboxContentItem, len(values))
	for i, v := range values {
		result[i] = model.OutboxContentItem(v)
	}
	return result
}

// SendDirectResp is the completion result of message.send, with the same shape as sent frame data.
type SendDirectResp struct {
	// Messages contains input messages actually produced by this call; for IM, it matches contents in length and order, and id may be empty.
	Messages []SendDirectMessageResp `json:"messages" binding:"required"`

	// Data is the source operation result, at most 512 KiB.
	Data jsontext.Value `json:"data,omitempty" swaggertype:"object"`
}

// SendDirectMessageResp is an input message confirmed by the source, without adding morning's local Channel ownership.
type SendDirectMessageResp struct {
	// ID is the source message ID; empty if the source cannot locate it.
	ID string `json:"id"`

	// SessionID is the source session ID.
	SessionID string `json:"sessionID"`

	// SessionName is the session display name snapshot supplied by the source.
	SessionName string `json:"sessionName"`

	// SenderID is the source sender ID.
	SenderID string `json:"senderID"`

	// SenderName is the sender display name snapshot supplied by the source.
	SenderName string `json:"senderName"`

	// IsSelf indicates whether the source confirms the current account sent the message.
	IsSelf bool `json:"isSelf"`

	// IsMentionSelf indicates an explicit mention of the current account; mentions of all members do not count.
	IsMentionSelf bool `json:"isMentionSelf"`

	// Time is when it occurred at the source; omitted if unknown.
	Time time.Time `json:"time,omitzero" format:"date-time"`

	// Type is the standard message category.
	Type string `json:"type"`

	// Content is the standard message body.
	Content string `json:"content"`

	// ReplyTo is the replied-to or quoted message ID in the same session.
	ReplyTo string `json:"replyTo,omitempty"`

	// Status is the message status; empty for ordinary messages.
	Status string `json:"status,omitempty"`

	// SubsessionID is the containing subsession; omission means the main timeline.
	SubsessionID string `json:"subsessionID,omitempty"`

	// Subsessions contains direct child subsession summaries on the anchor message.
	Subsessions []SubsessionSummaryResp `json:"subsessions,omitzero"`

	// SubmessageCount is the number of direct inline children or total on-demand blocks.
	SubmessageCount int `json:"submessageCount,omitzero"`

	// Submessages is the inline submessage tree.
	Submessages []SubmessageResp `json:"submessages,omitempty"`

	// Media lists message attachments.
	Media []base.Media `json:"media"`

	// Mentions lists message mentions.
	Mentions []base.Mention `json:"mentions"`

	// Payload is the source extension JSON object.
	Payload jsontext.Value `json:"payload,omitzero" swaggertype:"object"`
}

// sendDirectResp parses the sent result; an empty result returns an empty message list.
func sendDirectResp(raw jsontext.Value) SendDirectResp {
	var result SendDirectResp
	if len(raw) == 0 || json.Unmarshal(raw, &result) != nil {
		return SendDirectResp{Messages: []SendDirectMessageResp{}}
	}
	if result.Messages == nil {
		result.Messages = []SendDirectMessageResp{}
	}
	return result
}
