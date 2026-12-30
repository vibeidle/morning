package content

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"unicode/utf16"
	"unicode/utf8"
)

// LinkAuthor describes the creator or publisher of a shared link or media card.
type LinkAuthor struct {
	// Name is the author display name.
	Name string `json:"name,omitempty"`
	// Handle is the author handle or username without requiring a leading @.
	Handle string `json:"handle,omitempty"`
	// Avatar is a media:// reference for the author avatar.
	Avatar string `json:"avatar,omitempty"`
}

// LinkMetrics carries optional engagement counts for a shared link or feed item.
// Nil fields indicate unknown or hidden counts and are distinct from zero.
type LinkMetrics struct {
	Views    *int64 `json:"views,omitempty"`
	Likes    *int64 `json:"likes,omitempty"`
	Comments *int64 `json:"comments,omitempty"`
	Shares   *int64 `json:"shares,omitempty"`
	Viewers  *int64 `json:"viewers,omitempty"`
	Sold     *int64 `json:"sold,omitempty"`
}

// Entity styles a UTF-16 code-unit range within plain-text message content or quote content.
type Entity struct {
	// Type is the entity kind: bold, italic, underline, strikethrough, code, pre, blockquote,
	// spoiler, link, mention, hashtag, command, or emoji.
	Type string `json:"type"`
	// Offset is the zero-based start offset in UTF-16 code units.
	Offset int `json:"offset"`
	// Length is the span length in UTF-16 code units.
	Length int `json:"length"`
	// URL is the HTTP(S) target for link entities.
	URL string `json:"url,omitempty"`
	// Language is the optional syntax language for pre entities.
	Language string `json:"language,omitempty"`
	// ContactID is the referenced contact ID for mention entities.
	ContactID string `json:"contactID,omitempty"`
	// Image is a media:// reference for custom emoji entities.
	Image string `json:"image,omitempty"`
}

// ForwardOrigin attributes a single forwarded message to its original sender or session.
type ForwardOrigin struct {
	SenderID     string `json:"senderID,omitempty"`
	SenderName   string `json:"senderName,omitempty"`
	SenderHandle string `json:"senderHandle,omitempty"`
	SessionID    string `json:"sessionID,omitempty"`
	SessionName  string `json:"sessionName,omitempty"`
	MessageID    string `json:"messageID,omitempty"`
	Time         string `json:"time,omitempty"`
}

// MediaHint carries optional presentation metadata aligned by index with Message.Media.
type MediaHint struct {
	// Presentation selects specialized attachment layouts: note (circular video note) or animation (GIF).
	Presentation string `json:"presentation,omitempty"`
	// Spoiler conceals the attachment behind a click-to-reveal veil.
	Spoiler bool `json:"spoiler,omitzero"`
	// Waveform holds integer amplitude samples in [0, 100] for voice or audio attachments.
	Waveform []int `json:"waveform,omitempty"`
	// Preview is a smaller media:// reference displayed before the full image loads.
	Preview string `json:"preview,omitempty"`
}

// Reaction represents an aggregated emoji or custom-image reaction on a message.
type Reaction struct {
	Emoji  string `json:"emoji,omitempty"`
	Image  string `json:"image,omitempty"`
	Name   string `json:"name,omitempty"`
	Count  int64  `json:"count"`
	Chosen bool   `json:"chosen,omitzero"`
}

// PollOption represents a single selectable option inside a Poll.
type PollOption struct {
	ID      string `json:"id"`
	Text    string `json:"text"`
	Votes   *int64 `json:"votes,omitempty"`
	Chosen  bool   `json:"chosen,omitzero"`
	Correct *bool  `json:"correct,omitempty"`
}

// Poll carries a read-only structured poll or quiz snapshot.
type Poll struct {
	ID          string       `json:"id,omitempty"`
	Question    string       `json:"question"`
	Options     []PollOption `json:"options"`
	Multiple    bool         `json:"multiple,omitzero"`
	Quiz        bool         `json:"quiz,omitzero"`
	Anonymous   bool         `json:"anonymous,omitzero"`
	Closed      bool         `json:"closed,omitzero"`
	ClosesAt    string       `json:"closesAt,omitempty"`
	TotalVoters *int64       `json:"totalVoters,omitempty"`
	Explanation string       `json:"explanation,omitempty"`
}

// KeyboardButton represents one button inside an inline keyboard row.
type KeyboardButton struct {
	Text string `json:"text"`
	// Kind is url, copy, or callback.
	Kind     string `json:"kind"`
	URL      string `json:"url,omitempty"`
	CopyText string `json:"copyText,omitempty"`
}

// NoticeField is one key-value metric row inside a Notice card.
type NoticeField struct {
	Label string `json:"label"`
	Value string `json:"value"`
	Unit  string `json:"unit,omitempty"`
}

// Notice represents an application or bot notification card with optional structured metrics.
type Notice struct {
	AppName string `json:"appName,omitempty"`
	Icon    string `json:"icon,omitempty"`
	// Level is info, success, warning, or error.
	Level    string        `json:"level,omitempty"`
	Title    string        `json:"title,omitempty"`
	Body     string        `json:"body,omitempty"`
	Fields   []NoticeField `json:"fields,omitempty"`
	URL      string        `json:"url,omitempty"`
	URLLabel string        `json:"urlLabel,omitempty"`
}

// Announcement represents a group or channel announcement card in the message timeline.
type Announcement struct {
	Title   string `json:"title,omitempty"`
	Content string `json:"content,omitempty"`
}

// Call represents a voice or video call record card.
type Call struct {
	// Kind is voice or video.
	Kind string `json:"kind"`
	// Status is completed, missed, declined, canceled, busy, or ongoing.
	Status       string `json:"status"`
	DurationMs   int64  `json:"durationMs,omitzero"`
	Participants *int64 `json:"participants,omitempty"`
}

// Payment represents a read-only red packet, transfer, payment request, or refund card.
type Payment struct {
	// Kind is red_packet, transfer, request, refund, or payment.
	Kind     string `json:"kind"`
	Amount   string `json:"amount,omitempty"`
	Currency string `json:"currency,omitempty"`
	Note     string `json:"note,omitempty"`
	// Status is pending, accepted, opened, refunded, or expired.
	Status string `json:"status,omitempty"`
}

// PostComments links a broadcast post to its discussion comments in another session.
type PostComments struct {
	Count     int64  `json:"count"`
	SessionID string `json:"sessionID,omitempty"`
	MessageID string `json:"messageID,omitempty"`
}

// Post carries broadcast or channel-post metadata.
type Post struct {
	Views    *int64        `json:"views,omitempty"`
	Forwards *int64        `json:"forwards,omitempty"`
	Author   string        `json:"author,omitempty"`
	Comments *PostComments `json:"comments,omitempty"`
}

// EventActor identifies a participant referenced in a structured system Event.
type EventActor struct {
	ID   string `json:"id,omitempty"`
	Name string `json:"name,omitempty"`
}

// Event is the structured form of a system message so clients can localize it.
type Event struct {
	// Kind is member_joined, member_left, member_removed, title_changed, photo_changed,
	// photo_removed, message_pinned, announcement_updated, group_created, call_started,
	// call_ended, ttl_changed, or custom.
	Kind       string       `json:"kind"`
	Actor      *EventActor  `json:"actor,omitempty"`
	Targets    []EventActor `json:"targets,omitempty"`
	Title      string       `json:"title,omitempty"`
	MessageID  string       `json:"messageID,omitempty"`
	DurationMs int64        `json:"durationMs,omitzero"`
}

// Sender carries optional per-message sender display metadata.
type Sender struct {
	Handle string `json:"handle,omitempty"`
	Avatar string `json:"avatar,omitempty"`
	// Role is owner or admin.
	Role  string `json:"role,omitempty"`
	Title string `json:"title,omitempty"`
	Bot   bool   `json:"bot,omitzero"`
}

// Meta carries optional message delivery, editing, pinning, album, and recall metadata.
type Meta struct {
	EditedAt string `json:"editedAt,omitempty"`
	Pinned   bool   `json:"pinned,omitzero"`
	// Delivery is sending, sent, delivered, read, or failed.
	Delivery string `json:"delivery,omitempty"`
	AlbumID  string `json:"albumID,omitempty"`
	Recalled bool   `json:"recalled,omitzero"`
}

// UTF16Range converts a UTF-8 byte range [start, end) of text to the UTF-16 code-unit offset
// and length expected by Entity. Out-of-range or mid-rune byte offsets return (0, 0).
func UTF16Range(text string, start, end int) (offset, length int) {
	if start < 0 || end <= start || end > len(text) {
		return 0, 0
	}
	if !utf8.RuneStart(text[start]) || (end < len(text) && !utf8.RuneStart(text[end])) {
		return 0, 0
	}
	for _, r := range text[:start] {
		offset += utf16.RuneLen(r)
	}
	for _, r := range text[start:end] {
		length += utf16.RuneLen(r)
	}
	return offset, length
}

// DecodePayload tolerantly decodes standard fields from a raw message payload JSON object.
// Each top-level field is decoded into a temporary value independently so a malformed field
// never discards valid sibling fields. Returns nil when raw is not an object or has no valid
// standard fields.
func DecodePayload(raw jsontext.Value) *Payload {
	if len(raw) == 0 || raw.Kind() != '{' {
		return nil
	}
	var fields map[string]jsontext.Value
	if json.Unmarshal(raw, &fields) != nil || len(fields) == 0 {
		return nil
	}
	var out Payload
	anyValid := false
	if v, ok := fields["quote"]; ok {
		var tmp Quote
		if v.Kind() == '{' && json.Unmarshal(v, &tmp) == nil {
			out.Quote = &tmp
			anyValid = true
		}
	}
	if v, ok := fields["link"]; ok {
		var tmp Link
		if v.Kind() == '{' && json.Unmarshal(v, &tmp) == nil {
			out.Link = &tmp
			anyValid = true
		}
	}
	if v, ok := fields["location"]; ok {
		var tmp Location
		if v.Kind() == '{' && json.Unmarshal(v, &tmp) == nil {
			out.Location = &tmp
			anyValid = true
		}
	}
	if v, ok := fields["contact"]; ok {
		var tmp Contact
		if v.Kind() == '{' && json.Unmarshal(v, &tmp) == nil {
			out.Contact = &tmp
			anyValid = true
		}
	}
	if v, ok := fields["forward"]; ok {
		var tmp Forward
		if v.Kind() == '{' && json.Unmarshal(v, &tmp) == nil {
			out.Forward = &tmp
			anyValid = true
		}
	}
	if v, ok := fields["transcript"]; ok {
		var tmp string
		if json.Unmarshal(v, &tmp) == nil && tmp != "" {
			out.Transcript = tmp
			anyValid = true
		}
	}
	if v, ok := fields["transcriptState"]; ok {
		var tmp string
		if json.Unmarshal(v, &tmp) == nil && tmp != "" {
			out.TranscriptState = tmp
			anyValid = true
		}
	}
	if v, ok := fields["entities"]; ok {
		var tmp []Entity
		if v.Kind() == '[' && json.Unmarshal(v, &tmp) == nil {
			if tmp == nil {
				tmp = []Entity{}
			}
			out.Entities = tmp
			anyValid = true
		}
	}
	if v, ok := fields["forwardOrigin"]; ok {
		var tmp ForwardOrigin
		if v.Kind() == '{' && json.Unmarshal(v, &tmp) == nil {
			out.ForwardOrigin = &tmp
			anyValid = true
		}
	}
	if v, ok := fields["mediaHints"]; ok {
		var tmp []MediaHint
		if v.Kind() == '[' && json.Unmarshal(v, &tmp) == nil {
			out.MediaHints = tmp
			anyValid = true
		}
	}
	if v, ok := fields["reactions"]; ok {
		var tmp []Reaction
		if v.Kind() == '[' && json.Unmarshal(v, &tmp) == nil {
			out.Reactions = tmp
			anyValid = true
		}
	}
	if v, ok := fields["poll"]; ok {
		var tmp Poll
		if v.Kind() == '{' && json.Unmarshal(v, &tmp) == nil {
			out.Poll = &tmp
			anyValid = true
		}
	}
	if v, ok := fields["inlineKeyboard"]; ok {
		var tmp [][]KeyboardButton
		if v.Kind() == '[' && json.Unmarshal(v, &tmp) == nil {
			out.InlineKeyboard = tmp
			anyValid = true
		}
	}
	if v, ok := fields["notice"]; ok {
		var tmp Notice
		if v.Kind() == '{' && json.Unmarshal(v, &tmp) == nil {
			out.Notice = &tmp
			anyValid = true
		}
	}
	if v, ok := fields["announcement"]; ok {
		var tmp Announcement
		if v.Kind() == '{' && json.Unmarshal(v, &tmp) == nil {
			out.Announcement = &tmp
			anyValid = true
		}
	}
	if v, ok := fields["call"]; ok {
		var tmp Call
		if v.Kind() == '{' && json.Unmarshal(v, &tmp) == nil {
			out.Call = &tmp
			anyValid = true
		}
	}
	if v, ok := fields["payment"]; ok {
		var tmp Payment
		if v.Kind() == '{' && json.Unmarshal(v, &tmp) == nil {
			out.Payment = &tmp
			anyValid = true
		}
	}
	if v, ok := fields["post"]; ok {
		var tmp Post
		if v.Kind() == '{' && json.Unmarshal(v, &tmp) == nil {
			out.Post = &tmp
			anyValid = true
		}
	}
	if v, ok := fields["event"]; ok {
		var tmp Event
		if v.Kind() == '{' && json.Unmarshal(v, &tmp) == nil {
			out.Event = &tmp
			anyValid = true
		}
	}
	if v, ok := fields["sender"]; ok {
		var tmp Sender
		if v.Kind() == '{' && json.Unmarshal(v, &tmp) == nil {
			out.Sender = &tmp
			anyValid = true
		}
	}
	if v, ok := fields["meta"]; ok {
		var tmp Meta
		if v.Kind() == '{' && json.Unmarshal(v, &tmp) == nil {
			out.Meta = &tmp
			anyValid = true
		}
	}
	if !anyValid {
		return nil
	}
	return &out
}
