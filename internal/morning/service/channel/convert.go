package channel

import (
	json "encoding/json/v2"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	channelclient "github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// withInfo converts source display metadata, preserving server registration identity and notes; the storage boundary checks persisted value ranges.
func withInfo(c model.Channel, d channelclient.InfoResp) (model.Channel, error) {
	if d.SelfID != nil {
		c.SelfID = *d.SelfID
	}
	if d.DisplayName != nil {
		c.DisplayName = *d.DisplayName
	}
	if d.AvatarURL != nil {
		c.AvatarURL = *d.AvatarURL
	}
	if d.Icon != nil {
		encoded, err := model.EncodeChannelIcon(&model.ChannelIcon{
			Name:    d.Icon.Name,
			Path:    d.Icon.Path,
			ViewBox: d.Icon.ViewBox,
			Mode:    d.Icon.Mode,
		})
		if err != nil {
			return model.Channel{}, err
		}
		c.IconJSON = encoded
	}
	if len(d.Payload) != 0 {
		payload, err := model.ParsePayload(d.Payload)
		if err != nil {
			return model.Channel{}, err
		}
		c.Payload = payload
	}
	return c, nil
}

// ContactValue validates and converts a source record, adding trusted Channel ownership.
func ContactValue(d channelclient.ContactResp, channelID base.ChannelID) (model.Contact, error) {
	if err := channelID.Validate(); err != nil {
		return model.Contact{}, err
	}
	payload, err := model.ParsePayload(d.Payload)
	if err != nil {
		return model.Contact{}, err
	}
	value := model.Contact{ChannelID: channelID, ID: d.ID, Name: d.Name, Remark: d.Remark, DisplayName: d.DisplayName, SortName: d.SortName, AvatarURL: d.AvatarURL, Phones: d.Phones, Emails: d.Emails, Company: d.Company, Department: d.Department, Job: d.Job, Signature: d.Signature, Country: d.Country, Province: d.Province, City: d.City, IsContact: d.IsContact, Labels: d.Labels, Payload: payload}
	return value, value.Validate()
}

// GroupValue validates and converts a source record, adding trusted Channel ownership.
func GroupValue(d channelclient.GroupResp, channelID base.ChannelID) (model.Group, error) {
	if err := channelID.Validate(); err != nil {
		return model.Group{}, err
	}
	payload, err := model.ParsePayload(d.Payload)
	if err != nil {
		return model.Group{}, err
	}
	value := model.Group{ChannelID: channelID, ID: d.ID, Name: d.Name, Remark: d.Remark, DisplayName: d.DisplayName, SortName: d.SortName, AvatarURL: d.AvatarURL, Announcement: d.Announcement, OwnerID: d.OwnerID, Payload: payload}
	return value, value.Validate()
}

// GroupMemberValue validates a source record and adds Channel and parent group ownership from verified context.
func GroupMemberValue(d channelclient.GroupMemberResp, channelID base.ChannelID, groupID string) (model.GroupMember, error) {
	if err := channelID.Validate(); err != nil {
		return model.GroupMember{}, err
	}
	payload, err := model.ParsePayload(d.Payload)
	if err != nil {
		return model.GroupMember{}, err
	}
	value := model.GroupMember{ChannelID: channelID, GroupID: groupID, ContactID: d.ContactID, Name: d.Name, Remark: d.Remark, DisplayName: d.DisplayName, SortName: d.SortName, NickName: d.NickName, Payload: payload}
	return value, value.Validate()
}

// SessionValue validates and converts a source record, adding trusted Channel ownership.
func SessionValue(d channelclient.SessionResp, channelID base.ChannelID) (model.Session, error) {
	if err := channelID.Validate(); err != nil {
		return model.Session{}, err
	}
	payload, err := model.ParsePayload(d.Payload)
	if err != nil {
		return model.Session{}, err
	}
	value := model.Session{IndexingState: d.IndexingState, ChannelID: channelID, ID: d.ID, Name: d.Name, AvatarURL: d.AvatarURL, ContactID: d.ContactID, GroupID: d.GroupID, LastMessageTime: sqltype.NormalizeTime(d.LastMessageTime), Content: d.Content, Payload: payload}
	return value, value.Validate()
}

// ConvertMessage lets consumers convert source messages through the domain interface, reusing list, detail, and event validation.
func (s *Service) ConvertMessage(d channelclient.MessageResp, channelID base.ChannelID, selfID string) (model.Message, error) {
	return MessageValue(d, channelID, selfID)
}

// MessageValue converts a source message and adds trusted Channel ownership without triggering message archival.
// Lists, details, events, and backups share this path; payload is at most base.MaxPayloadBytes.
func MessageValue(d channelclient.MessageResp, channelID base.ChannelID, selfID string) (model.Message, error) {
	if err := channelID.Validate(); err != nil {
		return model.Message{}, err
	}
	isSelf := d.IsSelf || (selfID != "" && d.SenderID == selfID)
	row := model.Message{ChannelID: channelID, ID: d.ID, SessionID: d.SessionID, SessionName: d.SessionName, SenderID: d.SenderID, SenderName: d.SenderName, IsSelf: isSelf, IsMentionSelf: d.IsMentionSelf, Time: d.Time, Type: d.Type, Content: d.Content, ReplyTo: d.ReplyTo, Status: d.Status, SubsessionID: d.SubsessionID, SubmessageCount: int64(d.SubmessageCount)}
	if err := validateMessageFields(&row); err != nil {
		return model.Message{}, err
	}
	if err := validateMessageTree(d); err != nil {
		return model.Message{}, err
	}
	d.Media = dropInvalidThumbnails(d.Media)
	if err := base.ValidateContent(d.Type, d.Content, d.Media, d.Mentions); err != nil {
		return model.Message{}, sourceField(err, "content, media or mentions")
	}
	payload, err := model.ParsePayload(d.Payload)
	if err != nil {
		return model.Message{}, sourceField(err, "payload")
	}
	media, err := sqltype.EncodeJSON(d.Media)
	if err != nil {
		return model.Message{}, err
	}
	mentions, err := sqltype.EncodeJSON(d.Mentions)
	if err != nil {
		return model.Message{}, err
	}
	var subsessions, submessages sqltype.JSON
	if d.Subsessions != nil {
		summaries := make([]model.SubsessionSummary, len(d.Subsessions))
		for index, item := range d.Subsessions {
			summaries[index] = model.SubsessionSummary{ID: item.ID, Name: item.Name, ReplyCount: int64(item.ReplyCount), LastReplyTime: sqltype.NormalizeTime(item.LastReplyTime), CreatedAt: sqltype.NormalizeTime(item.CreatedAt)}
		}
		model.SortSubsessionSummaries(summaries)
		if subsessions, err = sqltype.EncodeJSON(summaries); err != nil {
			return model.Message{}, err
		}
	}
	if d.Submessages != nil {
		if submessages, err = sqltype.EncodeJSON(d.Submessages); err != nil {
			return model.Message{}, err
		}
	}
	for _, mention := range d.Mentions {
		if !mention.All && (mention.IsSelf || selfID != "" && mention.ContactID == selfID) {
			d.IsMentionSelf = true
		}
	}
	row.Time, row.IsMentionSelf = sqltype.NormalizeTime(d.Time), d.IsMentionSelf
	row.Subsessions, row.Submessages = subsessions, submessages
	row.Media, row.Mentions, row.Payload = media, mentions, payload
	return row, nil
}

// validateMessageTree validates subsession summaries, inline trees, and media indexes in the existing wire protocol.
func validateMessageTree(d channelclient.MessageResp) error {
	if err := channelclient.ValidateSubsessions(d.Subsessions, d.SubsessionID); err != nil {
		return invalidSubsessionGraph(err)
	}
	if err := validateSubmessages(d.Submessages); err != nil {
		return sourceField(err, "submessages")
	}
	if len(d.Submessages) > 0 {
		if err := validateInlineMedia(d.Media, d.Submessages); err != nil {
			return sourceField(err, "media")
		}
		if err := validateInlineSize(d); err != nil {
			return sourceField(err, "submessages")
		}
	}
	return nil
}

// validateMessageFields shares message scalar value checks between source conversion and built-in writes.
func validateMessageFields(d *model.Message) error {
	if !validFields(d.SessionName, d.SenderName, d.Content, d.ReplyTo, d.SubsessionID) {
		return sourceField(fmt.Errorf("message text must be valid UTF-8 without NUL"), "text")
	}
	if d.ReplyTo != "" && !base.ValidKey(d.ReplyTo) || d.SubsessionID != "" && !base.ValidKey(d.SubsessionID) {
		return sourceField(fmt.Errorf("invalid message reference"), "identity")
	}
	if !model.ValidMessageStatus(d.Status) || d.SubmessageCount < 0 {
		return sourceField(fmt.Errorf("invalid message status or submessage count"), "status")
	}
	if !base.ValidKey(d.ID) || !base.ValidKey(d.SessionID) || d.SenderID != "" && !base.ValidKey(d.SenderID) {
		return sourceField(fmt.Errorf("invalid message identity"), "identity")
	}
	if err := base.ValidateTime(&d.Time); err != nil {
		return sourceField(err, "time")
	}
	return nil
}

// Inline subtree limits count the root message as depth 0 and bound both total nodes and the serialized size of the entire message.
const (
	maxSubmessageDepth    = 7
	maxSubmessageNodes    = 1000
	maxInlineMedia        = 100
	maxInlineMessageBytes = 1 << 20
)

// validateSubmessages validates inline subtree structure and fields; morning does not trim source data and reports violations as upstream errors.
func validateSubmessages(nodes []channelclient.SubmessageResp) error {
	nodesSeen := 0
	var walk func([]channelclient.SubmessageResp, int) error
	walk = func(rows []channelclient.SubmessageResp, depth int) error {
		if depth > maxSubmessageDepth {
			return fmt.Errorf("inline submessages exceed %d levels", maxSubmessageDepth+1)
		}
		for _, row := range rows {
			nodesSeen++
			if nodesSeen > maxSubmessageNodes {
				return fmt.Errorf("inline submessages exceed %d nodes", maxSubmessageNodes)
			}
			if row.ID != "" && !base.ValidKey(row.ID) || row.SenderID != "" && !base.ValidKey(row.SenderID) || row.Position < 0 {
				return fmt.Errorf("invalid inline submessage identity or position")
			}
			if !validFields(row.Step, row.SenderName, row.Content) || !model.ValidMessageStatus(row.Status) {
				return fmt.Errorf("invalid inline submessage text or status")
			}
			if err := base.ValidateTime(&row.Time); err != nil {
				return err
			}
			if err := base.ValidateContent(row.Type, row.Content, row.Media, row.Mentions); err != nil {
				return err
			}
			if len(row.Payload) > 0 {
				if _, err := model.ParsePayload(row.Payload); err != nil {
					return err
				}
			}
			if len(row.Submessages) > 0 {
				if row.Type != base.MessageTypeForward {
					return fmt.Errorf("only forward nodes may nest submessages")
				}
				if err := walk(row.Submessages, depth+1); err != nil {
					return err
				}
			}
		}
		return nil
	}
	return walk(nodes, 1)
}

// validateInlineMedia requires every inline node's media references to appear in the outer flat media index;
// backup and media proxying use only that index, so missing entries make attachments unreachable.
// The outer media index is the union of all node media, limited to 100 entries. When full, the source marks
// media_limit in payload.truncationReasons as contracted; missing node media is not a violation, and morning does not parse that field.
func validateInlineMedia(root []base.Media, nodes []channelclient.SubmessageResp) error {
	if len(root) >= maxInlineMedia {
		return nil
	}
	indexed := make(map[string]bool, len(root))
	for _, media := range root {
		indexed[media.URL] = true
	}
	found := true
	var walk func([]channelclient.SubmessageResp)
	walk = func(rows []channelclient.SubmessageResp) {
		for _, row := range rows {
			for _, media := range row.Media {
				if !indexed[media.URL] {
					found = false
				}
			}
			walk(row.Submessages)
		}
	}
	walk(nodes)
	if found {
		return nil
	}
	return fmt.Errorf("inline submessage media is missing from the top-level media index")
}

// validateInlineSize checks the entire message's 1 MiB limit using the source DTO's actual serialized length.
func validateInlineSize(d channelclient.MessageResp) error {
	value := d
	if len(value.Payload) == 0 {
		value.Payload = nil
	}
	value.Submessages = sizeSubmessages(d.Submessages)
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if len(raw) > maxInlineMessageBytes {
		return fmt.Errorf("inline message exceeds %d KiB", maxInlineMessageBytes>>10)
	}
	return nil
}

// sizeSubmessages copies the subtree and normalizes empty raw JSON to nil to avoid serialization errors without modifying caller data.
func sizeSubmessages(nodes []channelclient.SubmessageResp) []channelclient.SubmessageResp {
	if nodes == nil {
		return nil
	}
	out := make([]channelclient.SubmessageResp, len(nodes))
	for i, row := range nodes {
		out[i] = row
		if len(out[i].Payload) == 0 {
			out[i].Payload = nil
		}
		if len(out[i].Data) == 0 {
			out[i].Data = nil
		}
		out[i].Submessages = sizeSubmessages(row.Submessages)
	}
	return out
}

// dropInvalidThumbnails drops unparseable source thumbnail references; thumbnails are hints and do not cause rejection of the entire message.
// Return a copy without modifying attachments held by the caller.
func dropInvalidThumbnails(media []base.Media) []base.Media {
	var out []base.Media
	for i, m := range media {
		if m.Thumbnail == "" {
			continue
		}
		if base.ValidateMediaURL(m.Thumbnail) == nil {
			continue
		}
		if out == nil {
			out = slices.Clone(media)
		}
		out[i].Thumbnail = ""
	}
	if out == nil {
		return media
	}
	return out
}

// sourceField marks the category of an invalid source message field; detail contains only field names, while cause retains the reason.
func sourceField(err error, field string) error {
	return errors.ErrUpstream.Wrap(err, "Invalid Channel data: message "+field+" failed validation.")
}

// validFields rejects invalid UTF-8 and NUL characters that cannot be safely persisted.
func validFields(values ...string) bool {
	for _, v := range values {
		if !utf8.ValidString(v) || strings.ContainsRune(v, 0) {
			return false
		}
	}
	return true
}

// NormalizeMessage validates common message content and normalizes contracted fields without changing SQL NULL values.
func (s *Service) NormalizeMessage(row *model.Message, selfID string) error {
	if err := validateMessageFields(row); err != nil {
		return err
	}
	value := channelclient.MessageResp{ID: row.ID, SessionID: row.SessionID, SessionName: row.SessionName, SenderID: row.SenderID, SenderName: row.SenderName, IsSelf: row.IsSelf, IsMentionSelf: row.IsMentionSelf, Time: row.Time, Type: row.Type, Content: row.Content, ReplyTo: row.ReplyTo, Status: row.Status, SubsessionID: row.SubsessionID, SubmessageCount: int(row.SubmessageCount), Payload: row.Payload.Bytes()}
	var err error
	if !row.Media.IsSQLNull() {
		if value.Media, err = row.Media.Decode[[]base.Media](); err != nil {
			return sourceField(err, "media")
		}
	}
	if !row.Mentions.IsSQLNull() {
		if value.Mentions, err = row.Mentions.Decode[[]base.Mention](); err != nil {
			return sourceField(err, "mentions")
		}
	}
	if !row.Subsessions.IsSQLNull() {
		if value.Subsessions, err = row.Subsessions.Decode[[]channelclient.SubsessionSummary](); err != nil {
			return invalidSubsessionGraph(err)
		}
	}
	if !row.Submessages.IsSQLNull() {
		if value.Submessages, err = row.Submessages.Decode[[]channelclient.SubmessageResp](); err != nil {
			return sourceField(err, "submessages")
		}
	}
	if err := validateMessageTree(value); err != nil {
		return err
	}
	media := dropInvalidThumbnails(value.Media)
	if err := base.ValidateContent(row.Type, row.Content, media, value.Mentions); err != nil {
		return sourceField(err, "content, media or mentions")
	}
	if raw := value.Payload; len(raw) != 0 && (len(raw) > base.MaxPayloadBytes || raw[0] != '{') {
		return sourceField(fmt.Errorf("payload must be a JSON object of at most %d bytes", base.MaxPayloadBytes), "payload")
	}
	if !slices.Equal(media, value.Media) {
		if row.Media, err = sqltype.EncodeJSON(media); err != nil {
			return err
		}
	}
	if value.Subsessions != nil {
		summaries, err := row.DecodeSubsessions()
		if err != nil {
			return err
		}
		for i := range summaries {
			summaries[i].LastReplyTime = sqltype.NormalizeTime(summaries[i].LastReplyTime)
			summaries[i].CreatedAt = sqltype.NormalizeTime(summaries[i].CreatedAt)
		}
		model.SortSubsessionSummaries(summaries)
		if row.Subsessions, err = sqltype.EncodeJSON(summaries); err != nil {
			return err
		}
	}
	for _, mention := range value.Mentions {
		if !mention.All && (mention.IsSelf || selfID != "" && mention.ContactID == selfID) {
			row.IsMentionSelf = true
		}
	}
	row.Time = sqltype.NormalizeTime(row.Time)
	return nil
}
