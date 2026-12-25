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
	json "encoding/json/v2"
	"fmt"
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
}

// Link is shared content such as a link, article, or application item.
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
}

// Contact is a shared contact card.
type Contact struct {
	// ContactID is the shared contact's source ID; empty when unknown.
	ContactID string `json:"contactID,omitempty"`
	// Name is the shared contact's display name.
	Name string `json:"name,omitempty"`
	// Avatar is a media reference or HTTP(S) URL for the avatar; empty when absent.
	Avatar string `json:"avatar,omitempty"`
}

// Forward is a merged forward; record nodes are stored in Message.Submessages, while payload retains only the title.
type Forward struct {
	// Title is the record title, such as "Group chat history".
	Title string `json:"title,omitempty"`
}

// Payload contains standard structured message fields and is serialized into payload in the message JSON.
//
// The payload root permits only these standard fields and Channel-specific extension fields; Channels must not give standard field names
// different meanings. Consumers treat unreadable fields as absent and use Content as the display fallback.
type Payload struct {
	// Quote is the quoted message; empty when there is no quote.
	Quote *Quote `json:"quote,omitempty"`
	// Link is the shared link, used when type is link.
	Link *Link `json:"link,omitempty"`
	// Location is the shared location, used when type is location.
	Location *Location `json:"location,omitempty"`
	// Contact is the shared contact card, used when type is contact.
	Contact *Contact `json:"contact,omitempty"`
	// Forward is the merged forward, used when type is forward.
	Forward *Forward `json:"forward,omitempty"`
	// Transcript is the voice transcription, used when type is voice.
	Transcript string `json:"transcript,omitempty"`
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
	default:
		if text := strings.TrimSpace(message.Content); text != "" {
			return text
		}
		return "[" + l.typeLabel(message.Type) + "]"
	}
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

// submessagePayload parses a node's standard payload fields; invalid JSON is treated as absent structured fields.
func submessagePayload(raw jsontext.Value) *Payload {
	if len(raw) == 0 {
		return nil
	}
	var payload Payload
	if json.Unmarshal(raw, &payload) != nil {
		return nil
	}
	return &payload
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
