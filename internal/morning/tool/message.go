package tool

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"time"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/transcript"
	"github.com/vibeidle/morning/pkg/errors"
)

// Channels provides real source reads without another proxy or implicit message archival.
type Channels interface {
	GetChannel(context.Context, string) (model.Channel, error)
	ListMessages(context.Context, base.ChannelID, model.MessageQuery) (model.MessagePage, error)
	GetMessage(context.Context, base.ChannelID, string, string) (model.Message, error)
}

// MessageChannels supplies source reads, searches, blocks and estimates under the same source read authority.
type MessageChannels interface {
	SubmessageChannels
	GetMessageContext(ctx context.Context, channelID, sessionID, messageID string, before, after int) (model.MessageContext, error)
	SearchMessages(context.Context, model.MessageSearchQuery) (model.MessageSearchResult, error)
	EstimateSessionMessages(context.Context, base.ChannelID, model.MessageEstimateQuery) (model.MessageEstimateResult, error)
}

// messageReadSchema leaves the root open; strict decoding still rejects unknown members.
const messageReadSchema = `{"type":"object","required":["channelID","sessionID"],"properties":{"channelID":{"type":"string"},"sessionID":{"type":"string"},"messageID":{"type":"string"},"messageIDs":{"type":"array"},"submessages":{"type":"boolean"},"subsessionID":{},"start":{},"end":{},"keyword":{},"senderID":{},"source":{"enum":["backup"]},"recent":{"type":"integer"},"after":{},"before":{},"limit":{"type":"integer"},"contextBefore":{"type":"integer"},"contextAfter":{"type":"integer"},"format":{"enum":["transcript","json"]}}}`

// messageSearchSchema uses compact JSON without $defs; strict decoding still rejects unknown members.
const messageSearchSchema = `{"type":"object","required":["keyword"],"properties":{"keyword":{"type":"string"},"channelIDs":{"type":"array"},"sessionID":{"type":"string"},"subsessionID":{"type":"string"},"senderID":{"type":"string"},"start":{"type":"string"},"end":{"type":"string"},"type":{"type":"string"},"source":{"enum":["auto","live","backup"]},"limit":{"type":"integer"},"cursor":{"type":"object","properties":{"channelID":{"type":"string"},"mode":{"enum":["live","backup"]},"after":{"type":"string"}}},"format":{"enum":["transcript","json"]}}}`

type messageSearchCursorInput struct {
	ChannelID base.ChannelID `json:"channelID"`
	Mode      string         `json:"mode"`
	After     string         `json:"after"`
}

type messageSearchInput struct {
	Keyword      string                    `json:"keyword"`
	ChannelIDs   []base.ChannelID          `json:"channelIDs"`
	SessionID    string                    `json:"sessionID"`
	SubsessionID string                    `json:"subsessionID"`
	SenderID     string                    `json:"senderID"`
	Start        string                    `json:"start"`
	End          string                    `json:"end"`
	Type         string                    `json:"type"`
	Source       string                    `json:"source"`
	Limit        int                       `json:"limit"`
	Cursor       *messageSearchCursorInput `json:"cursor"`
	Format       string                    `json:"format"`
}

// maxRecentMessages bounds a recent-material read.
const maxRecentMessages = 10000

// messageReadInput selects exactly one read mode; channelID and sessionID come from discovery, never from directory IDs.
type messageReadInput struct {
	ChannelID     base.ChannelID `json:"channelID"`
	SessionID     string         `json:"sessionID"`
	MessageID     string         `json:"messageID"`
	MessageIDs    []string       `json:"messageIDs"`
	Submessages   bool           `json:"submessages"`
	SubsessionID  string         `json:"subsessionID"`
	Start         string         `json:"start"`
	End           string         `json:"end"`
	Keyword       string         `json:"keyword"`
	SenderID      string         `json:"senderID"`
	Source        string         `json:"source"`
	Recent        int            `json:"recent"`
	After         string         `json:"after"`
	Before        string         `json:"before"`
	Limit         int            `json:"limit"`
	ContextBefore *int           `json:"contextBefore"`
	ContextAfter  *int           `json:"contextAfter"`
	Format        string         `json:"format"`
}

func parseMessageFormat(format string) (wantJSON bool, err error) {
	switch format {
	case "", "transcript":
		return false, nil
	case "json":
		return true, nil
	default:
		return false, agenttool.ArgumentFailure("format must be transcript or json")
	}
}

// MessageEntries exposes source message reads selectable in business Automations.
func MessageEntries(accounts Accounts, channels MessageChannels) []agenttool.Entry {
	read := builtin("message.read", "Read chat messages", "Read original messages of one session authorized for this execution. Modes: a page of messages (default the latest page, or the earliest when start is given; continue with pagination after_cursor/before_cursor as after/before; before=END selects the last page; filter by start/end RFC3339 [start,end), subsessionID, senderID, source (\"backup\" to read local backups while online), or keyword which works on local backups or offline backups); one message by messageID (optionally pass contextBefore/contextAfter 0..50 to attach surrounding messages, or submessages:true for its original blocks); material by recent message count (1 to 10000), frozen messageIDs or a start/end window including all submessages, with limitations when incomplete. Multi-message reads (page, context, material) default to format=\"transcript\" (compact <transcript v=2> envelope) and accept format=\"json\" for structured items/messages with only standard payload keys; single messageID (without context) and submessages:true always return structured JSON (ignoring format). Offline sources fall back to backups (fromBackup) or are unreadable. One page is not the entire history; an incomplete scan cannot establish absence.", true, false, 60, messageReadSchema, "history", "conversation", "chat", "transcript", "messages", "thread", "replies")
	search := builtin("message.search", "Search messages", "Channel-first literal substring search across authorized Channels (or frozen automation sessions for non-management executions). Prioritizes live online Channel search, falls back to local backup.db when enabled, and discloses all unsearched Channels in coverage. Defaults to format=\"transcript\" (multi-session <transcript v=2> per Channel group with sessionID and message URI base headers); pass format=\"json\" for structured items[] with standard payload keys only. Use cursor {channelID, mode, after} to continue paging one Channel group without switching source modes.", true, false, 60, messageSearchSchema, "search", "find", "keyword", "messages", "history", "transcript", "chat")
	estimate := builtin("message.estimate", "Estimate message volume", "Count a session's messages per hour or day (g) between start and end without reading bodies, to plan sampling of long sessions; requires source estimate support. probe:true instead reports only the latest message identity and time.", true, false, 15, object(`"channelID":{"type":"string"},"sessionID":{"type":"string"},"subsessionID":{"type":"string"},"start":{"type":"string"},"end":{"type":"string"},"g":`+enum("hour", "day")+`,"probe":{"type":"boolean"}`, "channelID", "sessionID"), "count", "volume", "density", "histogram", "latest", "probe")
	return []agenttool.Entry{
		entry(accounts, read, func(ctx context.Context, a Access, in messageReadInput) (any, error) {
			if err := a.readSession(ctx, channels, model.SessionRef{ChannelID: in.ChannelID, SessionID: in.SessionID}); err != nil {
				return nil, err
			}
			wantJSON, err := parseMessageFormat(in.Format)
			if err != nil {
				return nil, err
			}
			source := transcriptSource{accounts: accounts, channels: channels}
			window := in.Start != "" || in.End != ""
			paging := in.After != "" || in.Before != "" || in.Limit != 0
			listing := in.SubsessionID != "" || in.Keyword != "" || in.SenderID != "" || in.Source != "" || paging
			if in.Recent < 0 || in.Recent > maxRecentMessages {
				return nil, agenttool.ArgumentFailure("recent is 1 to 10000")
			}
			if in.Source != "" && in.Source != "backup" {
				return nil, agenttool.ArgumentFailure("source must be backup when provided")
			}
			hasContext := in.ContextBefore != nil || in.ContextAfter != nil
			switch {
			case in.MessageID != "":
				if in.MessageIDs != nil || in.Recent != 0 || window || in.SubsessionID != "" || in.Keyword != "" || in.SenderID != "" || in.Source != "" || in.Before != "" || !in.Submessages && paging || in.Submessages && hasContext {
					return nil, agenttool.ArgumentFailure("messageID reads one message; only submessages (with after/limit) or contextBefore/contextAfter apply")
				}
				return readMessage(ctx, channels, in, wantJSON)
			case hasContext:
				return nil, agenttool.ArgumentFailure("contextBefore and contextAfter require messageID")
			case in.Submessages:
				return nil, agenttool.ArgumentFailure("submessages requires messageID")
			case in.MessageIDs != nil || in.Recent != 0 || in.Start != "" && in.End != "" && !listing:
				if listing {
					return nil, agenttool.ArgumentFailure("Material reads take recent, messageIDs or a start/end window only")
				}
				return readMaterial(ctx, source, in, wantJSON)
			}
			return listMessages(ctx, channels, in, wantJSON)
		}),
		entry(accounts, search, func(ctx context.Context, a Access, in messageSearchInput) (any, error) {
			return searchMessages(ctx, a, channels, in)
		}),
		entry(accounts, estimate, func(ctx context.Context, a Access, in struct {
			ChannelID    base.ChannelID `json:"channelID"`
			SessionID    string         `json:"sessionID"`
			SubsessionID string         `json:"subsessionID"`
			Start        string         `json:"start"`
			End          string         `json:"end"`
			G            string         `json:"g"`
			Probe        bool           `json:"probe"`
		}) (any, error) {
			if err := a.readSession(ctx, channels, model.SessionRef{ChannelID: in.ChannelID, SessionID: in.SessionID}); err != nil {
				return nil, err
			}
			if in.Probe {
				if in.SubsessionID != "" || in.Start != "" || in.End != "" || in.G != "" {
					return nil, agenttool.ArgumentFailure("probe takes only channelID and sessionID")
				}
				return probeTranscript(ctx, transcriptSource{accounts: accounts, channels: channels}, in.ChannelID, in.SessionID)
			}
			return channels.EstimateSessionMessages(ctx, in.ChannelID, model.MessageEstimateQuery{SessionID: in.SessionID, SubsessionID: in.SubsessionID, Start: in.Start, End: in.End, G: in.G})
		}),
	}
}

func listMessages(ctx context.Context, channels Channels, in messageReadInput, wantJSON bool) (any, error) {
	q, err := messageQuery{ChannelID: in.ChannelID, SessionID: in.SessionID, SubsessionID: in.SubsessionID, Start: in.Start, End: in.End, After: in.After, Before: in.Before, Limit: in.Limit, Keyword: in.Keyword, SenderID: in.SenderID, Source: in.Source}.query()
	if err != nil {
		return nil, err
	}
	page, err := channels.ListMessages(ctx, in.ChannelID, q)
	if err != nil {
		return nil, err
	}
	if !wantJSON {
		tr, _ := transcript.BuildChunkTranscript(transcript.TranscriptInput{
			ChannelID: in.ChannelID,
			SessionID: in.SessionID,
			Messages:  page.Items,
			Location:  time.Local,
		})
		return messagePageTranscript{
			FromBackup: page.FromBackup,
			Transcript: tr,
			Count:      len(page.Items),
			Pagination: page.Pagination,
			Total:      page.Total,
		}, nil
	}
	result := messagePage{FromBackup: page.FromBackup, Items: make([]messageOutput, 0, len(page.Items)), Pagination: page.Pagination, Total: page.Total}
	for _, m := range page.Items {
		result.Items = append(result.Items, sanitizedMessageValue(m))
	}
	return result, nil
}

func readMessage(ctx context.Context, channels MessageChannels, in messageReadInput, wantJSON bool) (any, error) {
	if !base.ValidKey(in.MessageID) {
		return nil, errors.ErrInvalidArgument
	}
	if in.Submessages {
		return listSubmessages(ctx, channels, in)
	}
	if in.ContextBefore != nil || in.ContextAfter != nil {
		before, after := 0, 0
		if in.ContextBefore != nil {
			before = *in.ContextBefore
		}
		if in.ContextAfter != nil {
			after = *in.ContextAfter
		}
		if before < 0 || before > 50 || after < 0 || after > 50 {
			return nil, agenttool.ArgumentFailure("contextBefore and contextAfter must be between 0 and 50")
		}
		res, err := channels.GetMessageContext(ctx, string(in.ChannelID), in.SessionID, in.MessageID, before, after)
		if err != nil {
			return nil, err
		}
		if !wantJSON {
			tr, _ := transcript.BuildChunkTranscript(transcript.TranscriptInput{
				ChannelID: in.ChannelID,
				SessionID: in.SessionID,
				Messages:  res.Items,
				Location:  time.Local,
			})
			return struct {
				TargetID     string `json:"targetID"`
				Transcript   string `json:"transcript"`
				Count        int    `json:"count"`
				BeforeCursor string `json:"beforeCursor,omitempty"`
				AfterCursor  string `json:"afterCursor,omitempty"`
				FromBackup   bool   `json:"fromBackup,omitempty"`
			}{
				TargetID:     cmp.Or(res.Target.ID, in.MessageID),
				Transcript:   tr,
				Count:        len(res.Items),
				BeforeCursor: res.BeforeCursor,
				AfterCursor:  res.AfterCursor,
				FromBackup:   res.FromBackup,
			}, nil
		}
		items := make([]messageOutput, 0, len(res.Items))
		for _, m := range res.Items {
			items = append(items, sanitizedMessageValue(m))
		}
		return struct {
			Target       messageOutput   `json:"target"`
			Items        []messageOutput `json:"items"`
			BeforeCursor string          `json:"beforeCursor,omitempty"`
			AfterCursor  string          `json:"afterCursor,omitempty"`
			FromBackup   bool            `json:"fromBackup,omitempty"`
		}{
			Target:       sanitizedMessageValue(res.Target),
			Items:        items,
			BeforeCursor: res.BeforeCursor,
			AfterCursor:  res.AfterCursor,
			FromBackup:   res.FromBackup,
		}, nil
	}
	m, err := channels.GetMessage(ctx, in.ChannelID, in.SessionID, in.MessageID)
	if err != nil {
		return nil, err
	}
	return messageValue(m), nil
}

// readMaterial projects bounded transcript material, reporting an unreadable source as a limitation rather than a failure.
func readMaterial(ctx context.Context, source transcriptSource, in messageReadInput, wantJSON bool) (any, error) {
	var material transcript.Material
	var err error
	if in.MessageIDs != nil {
		if in.Start != "" || in.End != "" || in.Recent != 0 {
			return nil, errors.ErrInvalidArgument
		}
		material, err = source.selected(ctx, in.ChannelID, in.SessionID, in.MessageIDs)
	} else {
		material, err = transcript.Window(ctx, source, in.ChannelID, model.MessageQuery{SessionID: in.SessionID, Start: in.Start, End: in.End}, in.Recent)
	}
	status := "read"
	if err != nil {
		kind := errors.Describe(err).Kind
		if ctx.Err() != nil || kind == errors.PermissionDenied || kind == errors.Unauthenticated || kind == errors.InvalidArgument || kind == errors.Internal {
			return nil, err
		}
		status = "unreadable"
		material.Limitations = append(material.Limitations, errors.Describe(err).Message)
	}
	if !wantJSON {
		tr := ""
		if len(material.Messages) > 0 || status == "read" {
			tr, _ = transcript.BuildMaterialTranscript(transcript.MaterialTranscriptInput{
				ChannelID: in.ChannelID,
				SessionID: in.SessionID,
				Messages:  material.Messages,
				Location:  time.Local,
			})
		}
		return struct {
			Status              string               `json:"status"`
			Transcript          string               `json:"transcript"`
			Count               int                  `json:"count"`
			Limitations         []string             `json:"limitations"`
			FromBackup          bool                 `json:"fromBackup,omitempty"`
			PlanningLimitations []string             `json:"planningLimitations,omitempty"`
			Coverage            *model.RangeCoverage `json:"coverage,omitempty"`
		}{status, tr, len(material.Messages), material.Limitations, material.FromBackup, material.PlanningLimitations, material.Coverage}, nil
	}
	for i := range material.Messages {
		material.Messages[i].Payload = transcript.SanitizeStandardPayload(material.Messages[i].Payload)
	}
	return struct {
		Status              string               `json:"status"`
		Messages            []model.MessageInput `json:"messages"`
		Limitations         []string             `json:"limitations"`
		FromBackup          bool                 `json:"fromBackup"`
		PlanningLimitations []string             `json:"planningLimitations,omitempty"`
		Coverage            *model.RangeCoverage `json:"coverage,omitempty"`
	}{status, material.Messages, material.Limitations, material.FromBackup, material.PlanningLimitations, material.Coverage}, nil
}

func listSubmessages(ctx context.Context, channels SubmessageChannels, in messageReadInput) (any, error) {
	if in.Limit < 0 || in.Limit > 100 {
		return nil, errors.ErrInvalidArgument
	}
	page, err := channels.ListSubmessages(ctx, in.ChannelID, model.SubmessageQuery{SessionID: in.SessionID, MessageID: in.MessageID, After: in.After, Limit: in.Limit})
	if err != nil {
		return nil, err
	}
	items := make([]map[string]any, 0, len(page.Items))
	for _, item := range page.Items {
		value := map[string]any{"id": item.ID, "position": item.Position, "step": item.Step, "senderID": item.SenderID, "senderName": item.SenderName, "time": item.Time, "type": item.Type, "status": item.Status, "content": item.Content, "truncated": item.Truncated}
		for key, raw := range map[string]jsontext.Value{"media": item.Media.Bytes(), "mentions": item.Mentions.Bytes(), "data": item.Data.Bytes(), "payload": item.Payload.Bytes()} {
			if len(raw) > 0 && raw.Kind() != 'n' {
				value[key] = raw
			}
		}
		items = append(items, value)
	}
	return map[string]any{"items": items, "pagination": page.Pagination}, nil
}

type messageQuery struct {
	// ChannelID identifies the source Channel.
	ChannelID base.ChannelID `json:"channelID"`
	// SessionID identifies the source session.
	SessionID string `json:"sessionID"`
	// SubsessionID filters a subsession; omission reads only the main timeline.
	SubsessionID string `json:"subsessionID"`
	// Start is the inclusive RFC3339 lower bound; empty means unrestricted.
	Start string `json:"start"`
	// End is the exclusive RFC3339 upper bound; empty means unrestricted.
	End string `json:"end"`
	// After is the opaque lower-bound cursor returned by this query.
	After string `json:"after"`
	// Before is the opaque upper-bound cursor; END locates the last page.
	Before string `json:"before"`
	// Limit is the page size; omission uses the source default of 100.
	Limit int `json:"limit"`
	// Type filters message type; empty means unrestricted.
	Type string `json:"type"`
	// Keyword filters local history or offline backups; online Channels reject nonempty values.
	Keyword string `json:"keyword"`
	// SenderID filters the source sender; empty means unrestricted.
	SenderID string `json:"senderID"`
	// Source selects an explicit read source ("backup") instead of the live online Channel.
	Source string `json:"source"`
}

func (in messageQuery) query() (model.MessageQuery, error) {
	q := model.MessageQuery{SessionID: in.SessionID, SubsessionID: in.SubsessionID, Start: in.Start, End: in.End, After: in.After, Before: in.Before, Limit: in.Limit, Type: in.Type, Keyword: in.Keyword, SenderID: in.SenderID, Source: in.Source}
	var start, end time.Time
	for _, field := range []struct {
		raw string
		out *time.Time
	}{{in.Start, &start}, {in.End, &end}} {
		if field.raw == "" {
			continue
		}
		value, err := time.Parse(time.RFC3339Nano, field.raw)
		if err != nil || value.Year() < 1 || value.Year() > 9999 {
			return q, errors.ErrInvalidArgument.New("Message boundaries require RFC3339 with an offset")
		}
		*field.out = value
	}
	if in.Start != "" && in.End != "" && !start.Before(end) {
		return q, errors.ErrInvalidArgument.New("Message start must precede end")
	}
	return q, nil
}

type messagePageTranscript struct {
	// FromBackup marks a page from a potentially incomplete offline backup.
	FromBackup bool `json:"fromBackup,omitzero"`
	// Transcript contains the compact Transcript v2 rendering of this page's messages.
	Transcript string `json:"transcript"`
	// Count is the number of messages in this page.
	Count int `json:"count"`
	// Pagination contains both boundary positions and continuation flags, not sync checkpoints.
	Pagination base.Pagination `json:"pagination"`
	// Total is the source-reported count, omitted when unknown.
	Total *int64 `json:"total,omitempty"`
}

type messagePage struct {
	// FromBackup marks a page from a potentially incomplete offline backup.
	FromBackup bool `json:"fromBackup,omitzero"`
	// Items contains this page's messages.
	Items []messageOutput `json:"items"`
	// Pagination contains both boundary positions and continuation flags, not sync checkpoints.
	Pagination base.Pagination `json:"pagination"`
	// Total is the source-reported count, omitted when unknown.
	Total *int64 `json:"total,omitempty"`
}

type messageOutput struct {
	// FromBackup marks an item from an offline backup.
	FromBackup bool `json:"fromBackup,omitzero"`
	// ID is the source message ID.
	ID string `json:"id"`
	// ChannelID identifies the source Channel.
	ChannelID base.ChannelID `json:"channelID"`
	// SessionID identifies the source session.
	SessionID string `json:"sessionID"`
	// SessionName is the session name supplied by the source.
	SessionName string `json:"sessionName"`
	// SenderID is the source sender identity.
	SenderID string `json:"senderID"`
	// SenderName is the source sender name.
	SenderName string `json:"senderName"`
	// IsSelf indicates the Channel account sent the message, not necessarily a human reply.
	IsSelf bool `json:"isSelf"`
	// IsMentionSelf indicates an explicit mention of the account itself.
	IsMentionSelf bool `json:"isMentionSelf"`
	// Time is the source timestamp in the service TZ, omitted when unknown.
	Time time.Time `json:"time,omitzero"`
	// Type is the standard message kind.
	Type string `json:"type"`
	// Content is the original standard body.
	Content string `json:"content"`
	// ReplyTo is the ID of a replied-to or quoted message in the same session.
	ReplyTo string `json:"replyTo,omitempty"`
	// Status is the message status; empty means an ordinary message.
	Status string `json:"status,omitempty"`
	// SubsessionID is the containing subsession; empty means the main timeline.
	SubsessionID string `json:"subsessionID,omitempty"`
	// Subsessions contains direct child subsession summaries of the anchor message.
	Subsessions jsontext.Value `json:"subsessions,omitzero"`
	// SubmessageCount is the direct inline child count or total on-demand block count.
	SubmessageCount int64 `json:"submessageCount,omitzero"`
	// Submessages is the inline submessage tree.
	Submessages jsontext.Value `json:"submessages,omitempty"`
	// Media contains source media references; returning references does not mean attachment content has been read.
	Media jsontext.Value `json:"media,omitempty"`
	// Mentions contains source mentions.
	Mentions jsontext.Value `json:"mentions,omitempty"`
	// Payload is the source extension object, never execution authorization.
	Payload jsontext.Value `json:"payload,omitempty"`
}

func messageValue(m model.Message) messageOutput {
	return messageOutput{FromBackup: m.FromBackup, ID: m.ID, ChannelID: m.ChannelID, SessionID: m.SessionID, SessionName: m.SessionName, SenderID: m.SenderID, SenderName: m.SenderName, IsSelf: m.IsSelf, IsMentionSelf: m.IsMentionSelf, Time: m.Time.Local(), Type: m.Type, Content: m.Content, ReplyTo: m.ReplyTo, Status: m.Status, SubsessionID: m.SubsessionID, Subsessions: m.Subsessions.Bytes(), SubmessageCount: m.SubmessageCount, Submessages: m.Submessages.Bytes(), Media: m.Media.Bytes(), Mentions: m.Mentions.Bytes(), Payload: m.Payload.Bytes()}
}

func sanitizedMessageValue(m model.Message) messageOutput {
	out := messageValue(m)
	out.Payload = transcript.SanitizeStandardPayload(m.Payload.Bytes())
	out.Submessages = transcript.SanitizeSubmessagesPayload(m.Submessages.Bytes())
	return out
}

type messageSearchItemOutput struct {
	messageOutput
	URI string `json:"uri"`
}

type messageSearchPaginationOutput struct {
	AfterCursor string `json:"afterCursor,omitempty"`
	HasMore     bool   `json:"hasMore"`
}

type messageSearchGroupOutput struct {
	ChannelID      base.ChannelID                `json:"channelID"`
	Mode           string                        `json:"mode"`
	MatchSemantics string                        `json:"matchSemantics"`
	BackupAsOf     *time.Time                    `json:"backupAsOf,omitempty"`
	DegradedFrom   string                        `json:"degradedFrom,omitempty"`
	Items          []messageSearchItemOutput     `json:"items"`
	Pagination     messageSearchPaginationOutput `json:"pagination"`
}

type messageSearchTranscriptGroupOutput struct {
	ChannelID      base.ChannelID                `json:"channelID"`
	Mode           string                        `json:"mode"`
	MatchSemantics string                        `json:"matchSemantics"`
	BackupAsOf     *time.Time                    `json:"backupAsOf,omitempty"`
	DegradedFrom   string                        `json:"degradedFrom,omitempty"`
	Transcript     string                        `json:"transcript"`
	Count          int                           `json:"count"`
	Pagination     messageSearchPaginationOutput `json:"pagination"`
}

type messageSearchUnsearchedOutput struct {
	ChannelID base.ChannelID `json:"channelID"`
	Reason    string         `json:"reason"`
	Error     string         `json:"error,omitempty"`
}

type messageSearchCoverageOutput struct {
	LiveSearchedChannels   []base.ChannelID                `json:"liveSearchedChannels"`
	BackupSearchedChannels []base.ChannelID                `json:"backupSearchedChannels"`
	UnsearchedChannels     []messageSearchUnsearchedOutput `json:"unsearchedChannels"`
}

type messageSearchOutput struct {
	Groups   []messageSearchGroupOutput  `json:"groups"`
	Coverage messageSearchCoverageOutput `json:"coverage"`
}

type messageSearchTranscriptOutput struct {
	Groups   []messageSearchTranscriptGroupOutput `json:"groups"`
	Coverage messageSearchCoverageOutput          `json:"coverage"`
}

func searchMessages(ctx context.Context, a Access, channels MessageChannels, in messageSearchInput) (any, error) {
	wantJSON, err := parseMessageFormat(in.Format)
	if err != nil {
		return nil, err
	}
	var cursor *model.MessageSearchCursor
	if in.Cursor != nil {
		cursor = &model.MessageSearchCursor{
			ChannelID: in.Cursor.ChannelID,
			Mode:      in.Cursor.Mode,
			After:     in.Cursor.After,
		}
	}
	q := model.MessageSearchQuery{
		Keyword:         in.Keyword,
		ChannelIDs:      in.ChannelIDs,
		SessionID:       in.SessionID,
		SubsessionID:    in.SubsessionID,
		SenderID:        in.SenderID,
		Start:           in.Start,
		End:             in.End,
		Type:            in.Type,
		Source:          in.Source,
		Limit:           in.Limit,
		Cursor:          cursor,
		EnforceSessions: !a.Management,
		AllowedSessions: a.Sessions,
	}
	if a.principal != nil {
		ctx = auth.WithPrincipal(ctx, a.principal)
	}
	result, err := channels.SearchMessages(ctx, q)
	if err != nil {
		return nil, err
	}
	live := result.Coverage.LiveSearchedChannels
	if live == nil {
		live = []base.ChannelID{}
	}
	backup := result.Coverage.BackupSearchedChannels
	if backup == nil {
		backup = []base.ChannelID{}
	}
	unsearched := make([]messageSearchUnsearchedOutput, 0, len(result.Coverage.UnsearchedChannels))
	for _, u := range result.Coverage.UnsearchedChannels {
		unsearched = append(unsearched, messageSearchUnsearchedOutput{
			ChannelID: u.ChannelID,
			Reason:    u.Reason,
			Error:     u.Error,
		})
	}
	coverage := messageSearchCoverageOutput{
		LiveSearchedChannels:   live,
		BackupSearchedChannels: backup,
		UnsearchedChannels:     unsearched,
	}
	if !wantJSON {
		groups := make([]messageSearchTranscriptGroupOutput, 0, len(result.Groups))
		for _, g := range result.Groups {
			tr := transcript.BuildMultiSessionTranscript(transcript.MultiSessionTranscriptInput{
				ChannelID: g.ChannelID,
				Messages:  g.Items,
				Location:  time.Local,
			})
			groups = append(groups, messageSearchTranscriptGroupOutput{
				ChannelID:      g.ChannelID,
				Mode:           g.Mode,
				MatchSemantics: g.MatchSemantics,
				BackupAsOf:     g.BackupAsOf,
				DegradedFrom:   g.DegradedFrom,
				Transcript:     tr,
				Count:          len(g.Items),
				Pagination: messageSearchPaginationOutput{
					AfterCursor: g.Pagination.AfterCursor,
					HasMore:     g.Pagination.HasMore,
				},
			})
		}
		return messageSearchTranscriptOutput{
			Groups:   groups,
			Coverage: coverage,
		}, nil
	}
	groups := make([]messageSearchGroupOutput, 0, len(result.Groups))
	for _, g := range result.Groups {
		items := make([]messageSearchItemOutput, 0, len(g.Items))
		for _, m := range g.Items {
			items = append(items, messageSearchItemOutput{
				messageOutput: sanitizedMessageValue(m),
				URI:           uri.FormatMessageURI(string(m.ChannelID), m.SessionID, m.ID),
			})
		}
		groups = append(groups, messageSearchGroupOutput{
			ChannelID:      g.ChannelID,
			Mode:           g.Mode,
			MatchSemantics: g.MatchSemantics,
			BackupAsOf:     g.BackupAsOf,
			DegradedFrom:   g.DegradedFrom,
			Items:          items,
			Pagination: messageSearchPaginationOutput{
				AfterCursor: g.Pagination.AfterCursor,
				HasMore:     g.Pagination.HasMore,
			},
		})
	}
	return messageSearchOutput{
		Groups:   groups,
		Coverage: coverage,
	}, nil
}
