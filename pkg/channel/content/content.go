// Package content renders recommended plain text for messages consumed by Agents, CLIs, and other text-based callers.
//
// A message has two representations: Content is human-readable Markdown and Payload contains structured fields for the same message.
// This package offers a shared rendering with selectable fixed labels; Channels may also render their own Content following the message content wire contract in docs/channel/openapi.json.
//
// Rendering rules:
//   - Each line is independently readable; link syntax is used only for real URLs or media:// references.
//   - Media targets are media:// references or stable public HTTP(S) URLs, never temporary signed URLs, private network addresses, or local paths.
//     This package only escapes targets without parsing or rewriting them; consumers resolve accessible URLs as needed.
//   - Images, stickers, videos, and voice are inline media using image syntax ![label](target); files are attachments using link syntax.
//   - Quotes use blockquotes; merged forwards are a separate message type using indentation for record hierarchy. The two are not mixed.
//
// This package belongs to the client SDK and depends only on the standard library and this module's types, with no network or file access. The server does not depend on it.
package content

import (
	"encoding/json/jsontext"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/vibeidle/morning/pkg/channel/model"
)

// Quote is the standard view of a quoted message; MessageID is empty when unknown, and other fields are display snapshots.
type Quote struct {
	// MessageID is the quoted message's ID within the source; empty when unknown.
	MessageID string `json:"messageID,omitempty"`
	// SenderID is the quoted message's sender ID; empty when unknown.
	SenderID string `json:"senderID,omitempty"`
	// SenderName is a snapshot of the quoted message's sender display name.
	SenderName string `json:"senderName,omitempty"`
	// Time is the quoted message's source timestamp in RFC3339 format; empty when unknown.
	Time string `json:"time,omitempty"`
	// Type is the quoted message's standard category, using a model MessageType constant; empty when unknown.
	Type string `json:"type,omitempty"`
	// Content is the quoted message's fully rendered text for nested display.
	Content string `json:"content,omitempty"`
	// SessionID is the source session ID when the quoted message lives in another session.
	SessionID string `json:"sessionID,omitempty"`
	// SessionName is a display snapshot of the quoted session name.
	SessionName string `json:"sessionName,omitempty"`
	// Excerpt indicates Content is a partial passage selected by the author.
	Excerpt bool `json:"excerpt,omitzero"`
	// Entities styles Content with UTF-16 offsets relative to Quote.Content.
	Entities []Entity `json:"entities,omitzero"`
	// Thumbnail is a media:// reference for a quoted attachment preview.
	Thumbnail string `json:"thumbnail,omitempty"`
	// Deleted indicates the original quoted message was deleted at the source.
	Deleted bool `json:"deleted,omitzero"`
}

// Link is shared content such as a link, article, feed item, or application item.
type Link struct {
	// URL is the target address and must be HTTP(S) when nonempty; empty when no address can be opened, such as a source item without a public address, without placeholder URLs.
	URL string `json:"url"`
	// Title is the title.
	Title string `json:"title,omitempty"`
	// Description is the summary.
	Description string `json:"description,omitempty"`
	// Source is a source label, such as Article, Feed, or App; empty means an ordinary link.
	Source string `json:"source,omitempty"`
	// Thumbnail is a stable media reference for the cover image; empty when absent.
	Thumbnail string `json:"thumbnail,omitempty"`
	// Kind selects the card layout: article, video, live, product, post, music, or app.
	Kind string `json:"kind,omitempty"`
	// Author identifies the creator of the shared item.
	Author *LinkAuthor `json:"author,omitempty"`
	// Icon is a media:// reference for the source or app icon.
	Icon string `json:"icon,omitempty"`
	// DurationMs is the media duration in milliseconds for video or music links.
	DurationMs int64 `json:"durationMs,omitzero"`
	// AspectRatio is cover width divided by height; values below 1 indicate portrait media.
	AspectRatio float64 `json:"aspectRatio,omitzero"`
	// Price is a formatted display price including currency symbol for product links.
	Price string `json:"price,omitempty"`
	// Status is live, ended, or scheduled for live links.
	Status string `json:"status,omitempty"`
	// Metrics carries optional engagement counters for feed, video, live, or product links.
	Metrics *LinkMetrics `json:"metrics,omitempty"`
}

// Location is a shared location. Coordinates retain source values without declaring a coordinate system or converting datums.
type Location struct {
	// Latitude is the latitude.
	Latitude float64 `json:"latitude"`
	// Longitude is the longitude.
	Longitude float64 `json:"longitude"`
	// Name is the place name.
	Name string `json:"name,omitempty"`
	// Address is the full address.
	Address string `json:"address,omitempty"`
	// Scale is the map zoom level from the source; zero means absent.
	Scale int `json:"scale,omitzero"`
	// LiveUntil is the RFC3339 expiration time of a live location share.
	LiveUntil string `json:"liveUntil,omitempty"`
}

// Contact is a shared contact card.
type Contact struct {
	// ContactID is the shared contact's source ID; empty when unknown.
	ContactID string `json:"contactID,omitempty"`
	// Name is the shared contact's display name.
	Name string `json:"name,omitempty"`
	// Avatar is a media reference or HTTP(S) URL for the avatar; empty when absent.
	Avatar string `json:"avatar,omitempty"`
	// Handle is the optional username or handle.
	Handle string `json:"handle,omitempty"`
	// Description is an optional bio or subtitle.
	Description string `json:"description,omitempty"`
	// Kind is user, bot, group, channel, or organization.
	Kind string `json:"kind,omitempty"`
}

// Forward is a merged forward; record nodes are stored in Message.Submessages, while payload retains title and optional total count.
type Forward struct {
	// Title is the record title, such as "Group chat history".
	Title string `json:"title,omitempty"`
	// Count is the total record count when Submessages is truncated; nil means unknown.
	Count *int64 `json:"count,omitempty"`
}

// Payload contains standard structured message fields and is serialized into payload in the message JSON.
//
// The payload root permits only these standard fields and Channel-specific extension fields; Channels must not give standard field names
// different meanings. Consumers treat unreadable fields as absent and use Content as the display fallback.
type Payload struct {
	// Quote is the quoted message; empty when there is no quote.
	Quote *Quote `json:"quote,omitempty"`
	// Link is the shared link, used when type is link or as a link preview on text messages.
	Link *Link `json:"link,omitempty"`
	// Location is the shared location, used when type is location.
	Location *Location `json:"location,omitempty"`
	// Contact is the shared contact card, used when type is contact.
	Contact *Contact `json:"contact,omitempty"`
	// Forward is the merged forward, used when type is forward.
	Forward *Forward `json:"forward,omitempty"`
	// Transcript is the voice transcription, used when type is voice.
	Transcript string `json:"transcript,omitempty"`
	// TranscriptState is pending or failed when transcription is in progress or failed.
	TranscriptState string `json:"transcriptState,omitempty"`
	// Entities styles Content as plain text; nil means Content is Markdown and a non-nil empty slice means unstyled plain text.
	Entities []Entity `json:"entities,omitzero"`
	// ForwardOrigin attributes a single forwarded message.
	ForwardOrigin *ForwardOrigin `json:"forwardOrigin,omitempty"`
	// MediaHints carries per-attachment presentation metadata aligned by index with Message.Media.
	MediaHints []MediaHint `json:"mediaHints,omitempty"`
	// Reactions lists aggregated reactions on the message.
	Reactions []Reaction `json:"reactions,omitempty"`
	// Poll carries a read-only poll or quiz snapshot.
	Poll *Poll `json:"poll,omitempty"`
	// InlineKeyboard carries rows of inline action buttons.
	InlineKeyboard [][]KeyboardButton `json:"inlineKeyboard,omitempty"`
	// Notice carries an app or bot notification card.
	Notice *Notice `json:"notice,omitempty"`
	// Announcement carries a group or channel announcement card.
	Announcement *Announcement `json:"announcement,omitempty"`
	// Call carries a voice or video call record card.
	Call *Call `json:"call,omitempty"`
	// Payment carries a read-only red packet, transfer, payment request, or refund card.
	Payment *Payment `json:"payment,omitempty"`
	// Post carries broadcast or channel-post metadata.
	Post *Post `json:"post,omitempty"`
	// Event carries a structured system event for localization.
	Event *Event `json:"event,omitempty"`
	// Sender carries optional per-message sender display metadata.
	Sender *Sender `json:"sender,omitempty"`
	// Meta carries delivery, edit, pin, album, and recall metadata.
	Meta *Meta `json:"meta,omitempty"`
}

// Render returns the complete message text for an Agent with English fixed labels.
//
// message.Content is fallback text: structured fields take precedence when they render content; otherwise Content is returned unchanged,
// keeping custom source formatting readable. message.Media remains the sole attachment index; this function renders reference lists
// for media types and messages containing multiple media items.
func Render(message model.Message, payload *Payload) string {
	return RenderWithLanguage(message, payload, English)
}

// RenderWithLanguage renders a message with fixed labels in language. Empty or unknown languages use English.
// Source bodies, names, file names, and link sources are never translated.
func RenderWithLanguage(message model.Message, payload *Payload, language Language) string {
	l, ok := labelTables[language]
	if !ok {
		l = labelTables[English]
	}
	return l.render(message, payload)
}

func (l *labels) render(message model.Message, payload *Payload) string {
	switch message.Type {
	case model.MessageTypeText, "":
		return l.renderWithMedia(message, payload)
	case model.MessageTypeImage, model.MessageTypeVideo, model.MessageTypeVoice:
		return l.renderMediaMessage(message, payload)
	case model.MessageTypeFile:
		return l.renderMediaMessage(message, payload)
	case model.MessageTypeSticker:
		return l.renderMediaMessage(message, payload)
	case model.MessageTypeLink:
		if payload != nil && payload.Link != nil {
			return l.renderLink(*payload.Link)
		}
		return l.fallback(message)
	case model.MessageTypeLocation:
		if payload != nil && payload.Location != nil {
			return l.renderLocation(*payload.Location)
		}
		return l.fallback(message)
	case model.MessageTypeContact:
		if payload != nil && payload.Contact != nil {
			return l.renderContact(*payload.Contact)
		}
		return l.fallback(message)
	case model.MessageTypeForward:
		if len(message.Submessages) > 0 {
			return l.renderForward(forwardPayloadTitle(payload), message.Submessages)
		}
		return l.fallback(message)
	case model.MessageTypeMixed:
		return l.renderWithMedia(message, payload)
	case model.MessageTypeSystem:
		if payload != nil && payload.Event != nil {
			if rendered := l.renderEvent(*payload.Event); rendered != "" {
				return rendered
			}
		}
		return l.fallback(message)
	default:
		if payload != nil {
			if rendered := l.renderRichCards(payload); rendered != "" {
				return rendered
			}
		}
		if text := strings.TrimSpace(message.Content); text != "" {
			return text
		}
		return "[" + l.typeLabel(message.Type) + "]"
	}
}

func (l *labels) renderRichCards(payload *Payload) string {
	var blocks []string
	if payload.Poll != nil {
		if rendered := l.renderPoll(*payload.Poll); rendered != "" {
			blocks = append(blocks, rendered)
		}
	}
	if payload.Notice != nil {
		if rendered := l.renderNotice(*payload.Notice); rendered != "" {
			blocks = append(blocks, rendered)
		}
	}
	if payload.Announcement != nil {
		if rendered := l.renderAnnouncement(*payload.Announcement); rendered != "" {
			blocks = append(blocks, rendered)
		}
	}
	if payload.Call != nil {
		if rendered := l.renderCall(*payload.Call); rendered != "" {
			blocks = append(blocks, rendered)
		}
	}
	if payload.Payment != nil {
		if rendered := l.renderPayment(*payload.Payment); rendered != "" {
			blocks = append(blocks, rendered)
		}
	}
	return strings.Join(blocks, "\n\n")
}

func (l *labels) renderPoll(poll Poll) string {
	question := strings.TrimSpace(poll.Question)
	if question == "" || len(poll.Options) == 0 {
		return ""
	}
	var lines []string
	lines = append(lines, "["+l.poll+"|"+singleLineLabel(question)+"]")
	idx := 0
	for _, opt := range poll.Options {
		text := strings.TrimSpace(opt.Text)
		if opt.ID == "" || text == "" {
			continue
		}
		idx++
		lines = append(lines, strconv.Itoa(idx)+". "+text)
	}
	if idx == 0 {
		return ""
	}
	return strings.Join(lines, "\n")
}

func (l *labels) renderNotice(notice Notice) string {
	title := strings.TrimSpace(notice.Title)
	body := strings.TrimSpace(notice.Body)
	appName := strings.TrimSpace(notice.AppName)
	var validFields []NoticeField
	for _, f := range notice.Fields {
		if strings.TrimSpace(f.Label) != "" || strings.TrimSpace(f.Value) != "" {
			validFields = append(validFields, f)
		}
	}
	if title == "" && body == "" && appName == "" && len(validFields) == 0 {
		return ""
	}
	label := l.notice
	if appName != "" {
		label = appName
	}
	header := "[" + markdownLabel(label)
	if title != "" {
		header += "|" + singleLineLabel(title)
	}
	header += "]"
	if safeURL := safeHTTPURL(notice.URL); safeURL != "" {
		header += "(" + markdownTarget(safeURL) + ")"
	}
	lines := []string{header}
	if body != "" {
		lines = append(lines, body)
	}
	for _, f := range validFields {
		val := strings.TrimSpace(f.Value)
		if unit := strings.TrimSpace(f.Unit); unit != "" {
			val = strings.TrimSpace(val + " " + unit)
		}
		if lbl := strings.TrimSpace(f.Label); lbl != "" {
			lines = append(lines, lbl+": "+val)
		} else if val != "" {
			lines = append(lines, val)
		}
	}
	return strings.Join(lines, "\n")
}

func (l *labels) renderAnnouncement(ann Announcement) string {
	title := strings.TrimSpace(ann.Title)
	body := strings.TrimSpace(ann.Content)
	if title == "" && body == "" {
		return ""
	}
	header := "[" + l.announcement + "]"
	if title != "" {
		header = "[" + l.announcement + "|" + singleLineLabel(title) + "]"
	}
	if body == "" {
		return header
	}
	return header + "\n" + body
}

func (l *labels) renderCall(call Call) string {
	var kindLabel string
	switch call.Kind {
	case "voice":
		kindLabel = l.voiceCall
	case "video":
		kindLabel = l.videoCall
	default:
		return ""
	}
	var statusLabel string
	switch call.Status {
	case "completed":
		statusLabel = l.callCompleted
	case "missed":
		statusLabel = l.callMissed
	case "declined":
		statusLabel = l.callDeclined
	case "canceled":
		statusLabel = l.callCanceled
	case "busy":
		statusLabel = l.callBusy
	case "ongoing":
		statusLabel = l.callOngoing
	default:
		return ""
	}
	detail := statusLabel
	if call.DurationMs > 0 {
		detail += durationSuffix(model.Media{DurationMilliseconds: call.DurationMs})
	}
	return "[" + kindLabel + "|" + singleLineLabel(detail) + "]"
}

func (l *labels) renderPayment(payment Payment) string {
	var kindLabel string
	switch payment.Kind {
	case "red_packet":
		kindLabel = l.redPacket
	case "transfer":
		kindLabel = l.transfer
	case "request":
		kindLabel = l.paymentRequest
	case "refund":
		kindLabel = l.refund
	case "payment":
		kindLabel = l.payment
	default:
		return ""
	}
	parts := []string{}
	if amount := strings.TrimSpace(payment.Amount); amount != "" {
		if cur := strings.TrimSpace(payment.Currency); cur != "" {
			parts = append(parts, amount+" "+cur)
		} else {
			parts = append(parts, amount)
		}
	}
	if note := strings.TrimSpace(payment.Note); note != "" {
		parts = append(parts, note)
	}
	if len(parts) == 0 {
		return "[" + kindLabel + "]"
	}
	return "[" + kindLabel + "|" + singleLineLabel(strings.Join(parts, " ")) + "]"
}

func (l *labels) renderEvent(ev Event) string {
	actor := ""
	if ev.Actor != nil {
		actor = strings.TrimSpace(ev.Actor.Name)
		if actor == "" {
			actor = strings.TrimSpace(ev.Actor.ID)
		}
	}
	var targetNames []string
	for _, target := range ev.Targets {
		if name := strings.TrimSpace(target.Name); name != "" {
			targetNames = append(targetNames, name)
		} else if id := strings.TrimSpace(target.ID); id != "" {
			targetNames = append(targetNames, id)
		}
	}
	title := strings.TrimSpace(ev.Title)
	var action string
	switch ev.Kind {
	case "member_joined":
		if len(targetNames) > 0 {
			action = fmt.Sprintf(l.eventInvited, strings.Join(targetNames, l.listSep))
		} else {
			action = l.eventJoined
		}
	case "member_left":
		action = l.eventLeft
	case "member_removed":
		if len(targetNames) > 0 {
			action = fmt.Sprintf(l.eventRemoved, strings.Join(targetNames, l.listSep))
		} else {
			action = l.eventLeft
		}
	case "title_changed":
		if title != "" {
			action = fmt.Sprintf(l.eventTitleChanged, title)
		} else {
			return ""
		}
	case "photo_changed":
		action = l.eventPhotoChanged
	case "photo_removed":
		action = l.eventPhotoRemoved
	case "message_pinned":
		action = l.eventMessagePinned
	case "announcement_updated":
		action = l.eventAnnouncement
	case "group_created":
		if title != "" {
			action = fmt.Sprintf(l.eventGroupCreated, title)
		} else {
			return ""
		}
	case "call_started":
		action = l.eventCallStarted
	case "call_ended":
		if ev.DurationMs > 0 {
			return l.eventCallEnded + durationSuffix(model.Media{DurationMilliseconds: ev.DurationMs})
		}
		return l.eventCallEnded
	case "ttl_changed":
		if ev.DurationMs <= 0 {
			action = l.eventTTLDisabled
		} else {
			action = fmt.Sprintf(l.eventTTLChanged, formatEventDuration(ev.DurationMs))
		}
	default:
		return ""
	}
	if actor != "" {
		return actor + " " + action
	}
	return action
}

func formatEventDuration(ms int64) string {
	secs := ms / 1000
	if secs >= 86400 && secs%86400 == 0 {
		return strconv.FormatInt(secs/86400, 10) + "d"
	}
	if secs >= 3600 && secs%3600 == 0 {
		return strconv.FormatInt(secs/3600, 10) + "h"
	}
	if secs >= 60 && secs%60 == 0 {
		return strconv.FormatInt(secs/60, 10) + "m"
	}
	return strconv.FormatInt(secs, 10) + "s"
}

// fallback returns the source body when structured fields are unavailable; an empty body shows the category to avoid empty output.
func (l *labels) fallback(message model.Message) string {
	if text := strings.TrimSpace(message.Content); text != "" {
		return text
	}
	return "[" + l.typeLabel(message.Type) + "]"
}

// renderWithMedia renders a body and its attachment references without repeating references already present in the body.
func (l *labels) renderWithMedia(message model.Message, payload *Payload) string {
	text := strings.TrimSpace(message.Content)
	var lines []string
	if text != "" {
		lines = append(lines, text)
	}
	for _, m := range message.Media {
		if m.URL != "" && strings.Contains(text, m.URL) {
			continue
		}
		lines = append(lines, l.mediaLine(m))
	}
	return l.withQuote(lines, message, payload)
}

// renderMediaMessage renders media references with an optional description and a transcript for voice messages.
func (l *labels) renderMediaMessage(message model.Message, payload *Payload) string {
	if len(message.Media) == 0 {
		return l.fallback(message)
	}
	var lines []string
	for _, m := range message.Media {
		lines = append(lines, l.mediaLine(m))
	}
	if caption := strings.TrimSpace(message.Content); caption != "" && !isMediaReference(caption, message.Media) {
		lines = append(lines, caption)
	}
	if payload != nil {
		if transcript := strings.TrimSpace(payload.Transcript); transcript != "" {
			lines = append(lines, l.transcript+transcript)
		}
	}
	return l.withQuote(lines, message, payload)
}

// withQuote puts the quoted message before the body so context precedes the reply. Leave a blank line after the quote block,
// otherwise Markdown lazy continuation incorporates the following body into the blockquote.
func (l *labels) withQuote(lines []string, message model.Message, payload *Payload) string {
	quote := l.quoteLines(payload)
	if len(lines) == 0 {
		if len(quote) == 0 {
			return "[" + l.typeLabel(message.Type) + "]"
		}
		return strings.Join(quote, "\n")
	}
	if len(quote) != 0 {
		lines = append(append(quote, ""), lines...)
	}
	return strings.Join(lines, "\n")
}

// isMediaReference checks whether the body is only a reference to an attachment in this message, avoiding duplication with the attachment list.
// Only media:// references qualify; image syntax targeting external URLs remains source description text and must not be discarded.
//
// Always retain multiline bodies as descriptions: they may contain both attachment references and actual descriptions (such as "Today's weather" followed by
// an image reference), so discarding the entire body would lose information.
// Source caption detection uses the default labels regardless of the selected language.
func isMediaReference(text string, media []model.Media) bool {
	if strings.Contains(text, "\n") {
		return false
	}
	for _, m := range media {
		if text == labelTables[English].mediaLine(m) {
			return true
		}
	}
	for _, candidate := range referenceTargets(text) {
		for _, m := range media {
			if candidate == m.URL && strings.HasPrefix(candidate, "media://") {
				return true
			}
		}
	}
	return strings.HasPrefix(strings.TrimSpace(text), "media://")
}

// referenceTargets collects target URLs from Markdown links and image syntax in text.
func referenceTargets(text string) []string {
	var targets []string
	for i := 0; i < len(text); i++ {
		if text[i] != '(' {
			continue
		}
		if i == 0 || text[i-1] != ']' {
			continue
		}
		end := strings.IndexByte(text[i:], ')')
		if end < 0 {
			continue
		}
		target := strings.TrimSpace(text[i+1 : i+end])
		if target != "" {
			targets = append(targets, target)
		}
		i += end
	}
	return targets
}

// quoteLines renders a quoted message as a blockquote to distinguish it from the body.
func (l *labels) quoteLines(payload *Payload) []string {
	if payload == nil || payload.Quote == nil {
		return nil
	}
	quote := payload.Quote
	header := strings.TrimSpace(quote.SenderName + " " + quote.Time)
	if header == "" {
		header = l.quote
	}
	lines := []string{"> [" + l.quote + "|" + singleLineLabel(header) + "]"}
	text := strings.TrimSpace(quote.Content)
	if text == "" {
		text = "[" + l.typeLabel(quote.Type) + "]"
	}
	for line := range strings.SplitSeq(text, "\n") {
		lines = append(lines, "> "+line)
	}
	return lines
}

// mediaLine renders one attachment reference.
//
// Inline media (images, stickers, videos, and voice) use image syntax ![label](target): ! is the only marker consumers have to distinguish content
// from attachments. Pages use it for inline previews and Agents to decide whether to view or fetch. Files are attachments and use link syntax.
func (l *labels) mediaLine(m model.Media) string {
	label := markdownLabel(l.mediaLabel(m))
	switch m.Type {
	case model.MediaTypeImage, model.MediaTypeSticker:
		if m.URL == "" {
			return "[" + label + "]"
		}
		return "![" + label + "](" + markdownTarget(m.URL) + ")"
	case model.MediaTypeVideo:
		if m.URL == "" {
			return "[" + l.video + "|" + l.coverOnly + "]"
		}
		return "![" + l.video + durationSuffix(m) + "](" + markdownTarget(m.URL) + ")"
	case model.MediaTypeVoice:
		if m.URL == "" {
			return "[" + l.voice + "]"
		}
		return "![" + l.voice + durationSuffix(m) + "](" + markdownTarget(m.URL) + ")"
	default:
		if m.URL == "" {
			return "[" + l.file + "|" + markdownLabel(l.fileLabel(m)) + " " + l.unavailable + "]"
		}
		return "[" + l.file + "|" + markdownLabel(l.fileLabel(m)) + "](" + markdownTarget(m.URL) + ")"
	}
}

func (l *labels) mediaLabel(m model.Media) string {
	if m.Name != "" {
		return m.Name
	}
	switch m.Type {
	case model.MediaTypeImage:
		return l.image
	case model.MediaTypeSticker:
		return l.sticker
	case model.MediaTypeVideo:
		return l.video
	case model.MediaTypeVoice:
		return l.voice
	default:
		return l.file
	}
}

// fileLabel combines filename and size into a label so Agents can judge whether to download it.
func (l *labels) fileLabel(m model.Media) string {
	name := l.mediaLabel(m)
	if m.Size <= 0 {
		return name
	}
	return name + " " + humanSize(m.Size)
}

func humanSize(size int64) string {
	const unit = 1024
	if size < unit {
		return strconv.FormatInt(size, 10) + " B"
	}
	value := float64(size)
	for _, suffix := range []string{"KB", "MB", "GB"} {
		value /= unit
		if value < unit {
			return strconv.FormatFloat(value, 'f', 1, 64) + " " + suffix
		}
	}
	return strconv.FormatFloat(value, 'f', 1, 64) + " TB"
}

func durationSuffix(m model.Media) string {
	if m.DurationMilliseconds <= 0 {
		return ""
	}
	total := m.DurationMilliseconds / 1000
	return fmt.Sprintf(" %d:%02d", total/60, total%60)
}

// renderLink includes the cover's media reference in the body so Agents reading only content can fetch it.
func (l *labels) renderLink(link Link) string {
	title := strings.TrimSpace(link.Title)
	if title == "" {
		title = link.URL
	}
	label := l.link
	if link.Source != "" {
		label = link.Source
	}
	var builder strings.Builder
	builder.WriteString("[" + markdownLabel(label) + "|" + markdownLabel(title) + "]")
	if link.URL != "" {
		builder.WriteString("(" + markdownTarget(link.URL) + ")")
	}
	if description := strings.TrimSpace(link.Description); description != "" {
		builder.WriteString("\n" + description)
	}
	if link.Thumbnail != "" {
		builder.WriteString("\n" + l.mediaLine(model.Media{Type: model.MediaTypeImage, Name: l.cover, URL: link.Thumbnail}))
	}
	return builder.String()
}

// renderLocation shows the address once and appends coordinates in the source datum for copying and lookup.
func (l *labels) renderLocation(location Location) string {
	name := strings.TrimSpace(location.Name)
	address := strings.TrimSpace(location.Address)
	label := name
	if label == "" {
		label = address
	} else if address != "" && address != name {
		label += ", " + address
	}
	line := "[" + l.location + "]"
	if label != "" {
		line = "[" + l.location + "|" + markdownLabel(label) + "]"
	}
	if location.Latitude != 0 || location.Longitude != 0 {
		line += " " + strconv.FormatFloat(location.Latitude, 'f', 6, 64) + "," + strconv.FormatFloat(location.Longitude, 'f', 6, 64)
	}
	return line
}

func (l *labels) renderContact(contact Contact) string {
	line := "[" + l.contact + "|" + markdownLabel(strings.TrimSpace(contact.Name)) + "]"
	if contact.ContactID != "" {
		line += " " + l.id + contact.ContactID
	}
	return line
}

// forwardIndent is the number of spaces per forwarded record level. Two spaces are ordinary indentation for consecutive Markdown lines,
// without becoming a code block (which requires four), allowing readable nested records.
const forwardIndent = 2

// maxForwardDepth limits forward rendering depth; beyond it, only the number of remaining levels is shown.
// Rendering only concatenates plain text, but source nesting depth is unbounded and must not determine output length.
const maxForwardDepth = 8

// renderForward renders a merged forward as a title line followed by records, using indentation for hierarchy.
//
// A merged forward is a message type, not a quote: record lines omit blockquote prefixes so consumers do not interpret forwarded content
// as another quoted message. Indentation expresses hierarchy; the title is unindented and records start one level deeper.
func (l *labels) renderForward(title string, items []model.Submessage) string {
	lines := []string{"[" + l.forward + "|" + singleLineLabel(l.forwardTitle(title)) + "]"}
	return strings.Join(append(lines, l.forwardItemLines(items, 1)...), "\n")
}

// forwardItemLines derives record lines in chronological order; each record starts with sender and time, followed by content.
// Each record uses depth levels of indentation; recursive nested forward content adds another level.
func (l *labels) forwardItemLines(items []model.Submessage, depth int) []string {
	indent := strings.Repeat(" ", depth*forwardIndent)
	if depth > maxForwardDepth {
		return []string{indent + fmt.Sprintf(l.omittedRecords, len(items))}
	}
	var lines []string
	for _, item := range items {
		header := strings.TrimSpace(item.SenderName)
		if !item.Time.IsZero() {
			header = strings.TrimSpace(header + " " + item.Time.Format(time.RFC3339))
		}
		if header != "" {
			lines = append(lines, indent+singleLineLabel(header))
		}
		payload := submessagePayload(item.Payload)
		if item.Type == model.MessageTypeForward && len(item.Submessages) > 0 {
			lines = append(lines, indent+"["+l.forward+"|"+singleLineLabel(l.forwardTitle(forwardPayloadTitle(payload)))+"]")
			lines = append(lines, l.forwardItemLines(item.Submessages, depth+1)...)
			continue
		}
		for line := range strings.SplitSeq(l.forwardItemText(item, payload), "\n") {
			lines = append(lines, indent+line)
		}
	}
	return lines
}

// forwardItemText renders non-forward record text; forwardItemLines handles forwards.
// With a missing body it renders the item's structured payload or attachments, falling back to the type label.
func (l *labels) forwardItemText(item model.Submessage, payload *Payload) string {
	if text := strings.TrimSpace(item.Content); text != "" {
		return text
	}
	return l.render(model.Message{Type: item.Type, Media: item.Media}, payload)
}

// submessagePayload parses a node's standard payload fields; invalid JSON or malformed fields are treated as absent.
func submessagePayload(raw jsontext.Value) *Payload {
	return DecodePayload(raw)
}

func (l *labels) forwardTitle(title string) string {
	if title = strings.TrimSpace(title); title != "" {
		return title
	}
	return l.chatHistory
}

// forwardPayloadTitle reads the optional forward title; records themselves are in submessages, so absent payload does not affect recursive rendering.
func forwardPayloadTitle(payload *Payload) string {
	if payload == nil || payload.Forward == nil {
		return ""
	}
	return payload.Forward.Title
}

func (l *labels) typeLabel(kind string) string {
	switch kind {
	case model.MessageTypeText:
		return l.text
	case model.MessageTypeImage:
		return l.image
	case model.MessageTypeVideo:
		return l.video
	case model.MessageTypeVoice:
		return l.voice
	case model.MessageTypeFile:
		return l.file
	case model.MessageTypeSticker:
		return l.sticker
	case model.MessageTypeLink:
		return l.link
	case model.MessageTypeLocation:
		return l.location
	case model.MessageTypeContact:
		return l.contact
	case model.MessageTypeForward:
		return l.forward
	case model.MessageTypeMixed:
		return l.mixed
	case model.MessageTypeSystem:
		return l.system
	case model.MessageTypeRecall:
		return l.recall
	default:
		return l.message
	}
}

// safeHTTPURL validates that raw is an absolute http or https URL with a non-empty host.
func safeHTTPURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return ""
	}
	scheme := strings.ToLower(parsed.Scheme)
	if (scheme != "http" && scheme != "https") || parsed.Host == "" {
		return ""
	}
	return trimmed
}

// markdownTarget preserves HTTP, media, and local paths while escaping Markdown target delimiters.
// Spaces and parentheses end link targets early; local paths are valid targets in Channel output for an Agent on the same machine.
func markdownTarget(target string) string {
	return strings.NewReplacer(" ", "%20", "(", "%28", ")", "%29", "<", "%3C", ">", "%3E", "\n", "%0A", "\r", "%0D", "\\", "%5C").Replace(target)
}

// markdownLabel escapes square brackets and backslashes in labels to prevent premature closure of link syntax.
func markdownLabel(label string) string {
	return strings.NewReplacer("\\", "\\\\", "[", "\\[", "]", "\\]").Replace(label)
}

// singleLineLabel prevents newlines in quote titles and forward attributions from escaping their blocks.
func singleLineLabel(label string) string {
	return markdownLabel(strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ").Replace(label))
}
