// Package analyze provides message chunking, Transcript v2 formatting, analyze.map structured extraction, one-off summary runs, and the built-in analyze-summary Skill.
package analyze

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"strings"
	"time"
	"unicode"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/model"
)

const (
	shortSilenceGap              = 30 * time.Minute
	longSilenceGap               = 4 * time.Hour
	longHistoryWindow            = 7 * 24 * time.Hour
	minSplitFillRatio            = 0.60
	turnBurstWindow              = 2 * time.Minute
	defaultChunkBudget           = 20000
	maxOverlapMessageRunes       = 200
	maxPayloadLinkRunes          = 120
	maxPayloadQuoteRunes         = 80
	estimatedExternalReplyTokens = 72
)

// Chunk holds one partitioned slice of messages and its deterministic bounds and content digest.
type Chunk struct {
	Messages    []model.Message
	RangeStart  time.Time
	RangeEnd    time.Time
	StartMsgID  string
	EndMsgID    string
	ContentHash string
	Degraded    bool
}

// OpenRowHint supplies compact existing row context to prompts so cross-chunk updates can reference existing rows.
type OpenRowHint struct {
	RowID  base.WorkspaceRowID
	Kind   string
	Title  string
	Status string
}

// TranscriptInput configures Transcript v2 rendering for one message chunk.
type TranscriptInput struct {
	ChannelID             base.ChannelID
	SessionID             string
	ChannelLabel          string
	SessionName           string
	Messages              []model.Message
	Overlap               []model.Message
	ReplyAnchors          map[string]model.Message
	OpenRows              []OpenRowHint
	UnitStats             string
	LookupContact         func(senderID string) string
	Location              *time.Location
	UseLocalAnchors       bool
	SuppressExternalQuote bool
}

// TranscriptMeta captures the grounded message set and participant roster for Transcript v2 verification.
type TranscriptMeta struct {
	ChannelID    base.ChannelID
	SessionID    string
	ChunkMsgs    map[string]model.Message
	LocalAnchors map[string]model.Message
	ChunkOrder   []model.Message
	Roster       map[string]string
	NameToIDs    map[string][]string
	SelfID       string
	LocalDate    string
	TimeRange    string
	SessionName  string
}

// standardMessagePayload decodes ONLY Channel Protocol v1 standard payload keys.
// Channel-private extension keys (e.g. payload.telegram.*) are never read by the host.
type standardMessagePayload struct {
	Quote *struct {
		MessageID  string `json:"messageID,omitempty"`
		SenderID   string `json:"senderID,omitempty"`
		SenderName string `json:"senderName,omitempty"`
		Time       string `json:"time,omitempty"`
		Type       string `json:"type,omitempty"`
		Content    string `json:"content,omitempty"`
	} `json:"quote,omitempty"`
	Link *struct {
		URL         string `json:"url,omitempty"`
		Title       string `json:"title,omitempty"`
		Description string `json:"description,omitempty"`
		Source      string `json:"source,omitempty"`
	} `json:"link,omitempty"`
	Location *struct {
		Latitude  float64 `json:"latitude,omitempty"`
		Longitude float64 `json:"longitude,omitempty"`
		Name      string  `json:"name,omitempty"`
		Address   string  `json:"address,omitempty"`
	} `json:"location,omitempty"`
	Contact *struct {
		ContactID string `json:"contactID,omitempty"`
		Name      string `json:"name,omitempty"`
	} `json:"contact,omitempty"`
	Forward *struct {
		Title string `json:"title,omitempty"`
	} `json:"forward,omitempty"`
	Transcript string `json:"transcript,omitempty"`
}

func decodeStandardPayload(m model.Message) *standardMessagePayload {
	if m.Payload.IsSQLNull() {
		return nil
	}
	raw := m.Payload.Bytes()
	if len(raw) == 0 {
		return nil
	}
	var p standardMessagePayload
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil
	}
	if p.Quote == nil && p.Link == nil && p.Location == nil && p.Contact == nil && p.Forward == nil && strings.TrimSpace(p.Transcript) == "" {
		return nil
	}
	return &p
}

// isStickerEmojiRune reports whether r is a standard Unicode Emoji character, modifier, joiner,
// variation selector, regional indicator, or flag tag per UTS #51 (excluding non-emoji symbols
// such as ✓ U+2713, ✗ U+2717, ⌘ U+2318, and squared Latin letters U+1F130..U+1F149).
func isStickerEmojiRune(r rune) bool {
	switch {
	case r == 0x200D, // ZWJ
		r == 0xFE0E, r == 0xFE0F, // Variation selectors
		r == 0x20E3,              // Combining enclosing keycap
		r == 0x00A9, r == 0x00AE, // © ®
		r == 0x203C, r == 0x2049, // ‼ ⁉
		r == 0x2122, r == 0x2139, // ™ ℹ
		r == 0x231A, r == 0x231B, r == 0x2328, r == 0x23CF, // ⌚ ⌛ ⌨ ⏏
		r == 0x24C2,              // Ⓜ
		r == 0x25B6, r == 0x25C0, // ▶ ◀
		r == 0x260E, r == 0x2611, r == 0x2618, r == 0x261D, r == 0x2620,
		r == 0x2626, r == 0x262A, r == 0x2640, r == 0x2642,
		r == 0x265F, r == 0x2660, r == 0x2663, r == 0x2665, r == 0x2666, r == 0x2668,
		r == 0x267B, r == 0x267E, r == 0x267F, r == 0x2699, r == 0x26A7,
		r == 0x26C8, r == 0x26D1, r == 0x26FD,
		r == 0x2702, r == 0x2705, r == 0x270F, r == 0x2712, r == 0x2714, r == 0x2716,
		r == 0x271D, r == 0x2721, r == 0x2728, r == 0x2744, r == 0x2747,
		r == 0x274C, r == 0x274E, r == 0x2757, r == 0x27A1, r == 0x27B0, r == 0x27BF,
		r == 0x2B50, r == 0x2B55,
		r == 0x3030, r == 0x303D, r == 0x3297, r == 0x3299,
		r == 0x1F004, r == 0x1F0CF, // 🀄 🃏
		r == 0x1F170, r == 0x1F171, r == 0x1F17E, r == 0x1F17F, r == 0x1F18E, // 🅰 🅱 🅾 🅿 🆎
		r == 0x1F201, r == 0x1F202, r == 0x1F21A, r == 0x1F22F, r == 0x1F250, r == 0x1F251,
		r == 0x1F7F0: // 🟰
		return true
	case (r >= 0x2194 && r <= 0x2199),
		(r >= 0x21A9 && r <= 0x21AA),
		(r >= 0x23E9 && r <= 0x23F3),
		(r >= 0x23F8 && r <= 0x23FA),
		(r >= 0x25AA && r <= 0x25AB),
		(r >= 0x25FB && r <= 0x25FE),
		(r >= 0x2600 && r <= 0x2604),
		(r >= 0x2614 && r <= 0x2615),
		(r >= 0x2622 && r <= 0x2623),
		(r >= 0x262E && r <= 0x262F),
		(r >= 0x2638 && r <= 0x263A),
		(r >= 0x2648 && r <= 0x2653),
		(r >= 0x2692 && r <= 0x2697),
		(r >= 0x269B && r <= 0x269C),
		(r >= 0x26A0 && r <= 0x26A1),
		(r >= 0x26AA && r <= 0x26AB),
		(r >= 0x26B0 && r <= 0x26B1),
		(r >= 0x26BD && r <= 0x26BE),
		(r >= 0x26C4 && r <= 0x26C5),
		(r >= 0x26CE && r <= 0x26CF),
		(r >= 0x26D3 && r <= 0x26D4),
		(r >= 0x26E9 && r <= 0x26EA),
		(r >= 0x26F0 && r <= 0x26F5),
		(r >= 0x26F7 && r <= 0x26FA),
		(r >= 0x2708 && r <= 0x270D),
		(r >= 0x2733 && r <= 0x2734),
		(r >= 0x2753 && r <= 0x2755),
		(r >= 0x2763 && r <= 0x2764),
		(r >= 0x2795 && r <= 0x2797),
		(r >= 0x2934 && r <= 0x2935),
		(r >= 0x2B05 && r <= 0x2B07),
		(r >= 0x2B1B && r <= 0x2B1C),
		(r >= 0x1F191 && r <= 0x1F19A), // 🆑..🆚
		(r >= 0x1F1E6 && r <= 0x1F1FF), // Regional Indicator Symbols (flags)
		(r >= 0x1F232 && r <= 0x1F23A), // 🈲..🈺
		(r >= 0x1F300 && r <= 0x1F5FF), // Misc Symbols & Pictographs (includes skin tones 1F3FB..1F3FF)
		(r >= 0x1F600 && r <= 0x1F64F), // Emoticons
		(r >= 0x1F680 && r <= 0x1F6FF), // Transport & Map Symbols
		(r >= 0x1F7E0 && r <= 0x1F7EB), // Emoji colored circles/squares
		(r >= 0x1F900 && r <= 0x1F9FF), // Supplemental Symbols & Pictographs
		(r >= 0x1FA70 && r <= 0x1FAFF), // Symbols & Pictographs Extended-A
		(r >= 0xE0020 && r <= 0xE007F): // Tag characters (subdivision flags)
		return true
	}
	return false
}

func isKeycapBase(r rune) bool {
	return (r >= '0' && r <= '9') || r == '#' || r == '*'
}

// stripStickerEmojis removes emoji, variation selectors (FE0E/FE0F), ZWJ (200D), keycap sequences, and whitespace.
func stripStickerEmojis(s string) string {
	runes := []rune(s)
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		if unicode.IsSpace(r) || isStickerEmojiRune(r) {
			continue
		}
		if isKeycapBase(r) {
			if i+1 < len(runes) && runes[i+1] == 0x20E3 {
				i++
				continue
			}
			if i+2 < len(runes) && (runes[i+1] == 0xFE0F || runes[i+1] == 0xFE0E) && runes[i+2] == 0x20E3 {
				i += 2
				continue
			}
		}
		b.WriteRune(r)
	}
	return b.String()
}

// IsNoiseMessage reports whether a message is a system notice, an emoji-only/empty sticker,
// or contains neither text, media, nor standard payload content.
func IsNoiseMessage(m model.Message) bool {
	if strings.EqualFold(m.Type, "system") {
		return true
	}
	if strings.EqualFold(m.Type, "sticker") {
		return stripStickerEmojis(m.Content) == ""
	}
	mediaBytes := strings.TrimSpace(string(m.Media.Bytes()))
	hasMedia := mediaBytes != "" && mediaBytes != "[]" && mediaBytes != "null"
	if strings.TrimSpace(m.Content) != "" || hasMedia {
		return false
	}
	return decodeStandardPayload(m) == nil
}

// CompareMessages orders messages chronologically by (Time, ID).
func CompareMessages(a, b model.Message) int {
	if !a.Time.Equal(b.Time) {
		if a.Time.Before(b.Time) {
			return -1
		}
		return 1
	}
	return strings.Compare(a.ID, b.ID)
}

// EstimateMessageTokens estimates the prompt token cost of a single message including its rendered
// media/standard payload body, cross-chunk reply cue overhead when ReplyTo is set, and line metadata overhead.
func EstimateMessageTokens(m model.Message) int64 {
	tok := llm.EstimateTokens(FormatMessageBody(m)) + 12
	if m.ReplyTo != "" {
		tok += estimatedExternalReplyTokens
	}
	return tok
}

// HashMessages computes a stable SHA-256 digest over a message slice.
func HashMessages(msgs []model.Message) string {
	h := sha256.New()
	for _, m := range msgs {
		_, _ = fmt.Fprintf(h, "%s|%s|%s|%s\n", m.ID, m.Time.UTC().Format(time.RFC3339Nano), m.SenderID, m.Content)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// PartitionMessages applies semantic + token budget chunking using time.Local day boundaries.
func PartitionMessages(msgs []model.Message, budget int64, degraded bool) []Chunk {
	return PartitionMessagesInLocation(msgs, budget, degraded, time.Local)
}

// PartitionMessagesInLocation applies semantic + token budget chunking:
//   - enforces the target token budget per chunk (defaults to 20000 when <= 0)
//   - prefers splitting at silence gaps (>=30m, or >=4h for >7d history) or day boundaries in loc once >=60% full
//   - splits cleanly between messages when adding the next message would exceed budget
func PartitionMessagesInLocation(msgs []model.Message, budget int64, degraded bool, loc *time.Location) []Chunk {
	return partitionMessagesWithAnchors(msgs, budget, degraded, loc, nil)
}

// partitionMessagesWithAnchors partitions msgs while accurately charging rendered cross-chunk reply cues
// (↩(speaker MM-DD HH:MM「snippet」)) against budget when replyAnchors is provided.
func partitionMessagesWithAnchors(msgs []model.Message, budget int64, degraded bool, loc *time.Location, replyAnchors map[string]model.Message) []Chunk {
	if len(msgs) == 0 {
		return nil
	}
	if budget <= 0 {
		budget = defaultChunkBudget
	}
	if loc == nil {
		loc = time.Local
	}
	gapThreshold := shortSilenceGap
	if msgs[len(msgs)-1].Time.Sub(msgs[0].Time) > longHistoryWindow {
		gapThreshold = longSilenceGap
	}
	softTarget := int64(float64(budget) * minSplitFillRatio)

	var chunks []Chunk
	startIdx := 0
	var accTokens int64
	inChunkIDs := make(map[string]struct{}, 64)
	shownExternalReply := make(map[string]struct{}, 16)
	rosterSeen := make(map[string]struct{}, 16)

	flush := func(endExclusive int) {
		if endExclusive <= startIdx {
			return
		}
		slice := msgs[startIdx:endExclusive]
		first := slice[0]
		last := slice[len(slice)-1]
		chunks = append(chunks, Chunk{
			Messages:    slice,
			RangeStart:  first.Time.UTC(),
			RangeEnd:    last.Time.UTC(),
			StartMsgID:  first.ID,
			EndMsgID:    last.ID,
			ContentHash: HashMessages(slice),
			Degraded:    degraded,
		})
		startIdx = endExclusive
		accTokens = 0
		clear(inChunkIDs)
		clear(shownExternalReply)
		clear(rosterSeen)
	}

	estimateMsg := func(m model.Message) int64 {
		if m.ReplyTo == "" {
			return EstimateMessageTokens(m)
		}
		if _, inChunk := inChunkIDs[m.ReplyTo]; inChunk {
			return llm.EstimateTokens(formatMessageBody(m, false)) + 12 + 6
		}
		if replyAnchors == nil {
			return EstimateMessageTokens(m)
		}
		if parent, ok := replyAnchors[m.ReplyTo]; ok {
			pLabel := cmp.Or(strings.TrimSpace(parent.SenderName), strings.TrimSpace(parent.SenderID), "unknown")
			var cue string
			if _, shown := shownExternalReply[m.ReplyTo]; !shown {
				snippet := TruncateText(formatMessageBody(parent, false), 30)
				cue = fmt.Sprintf(" ↩(%s 01-02 15:04「%s」)", pLabel, snippet)
			} else {
				cue = fmt.Sprintf(" ↩(%s 01-02 15:04)", pLabel)
			}
			extra := llm.EstimateTokens(cue) + 6
			if sid := strings.TrimSpace(parent.SenderID); sid != "" {
				if _, seen := rosterSeen[sid]; !seen {
					extra += llm.EstimateTokens("- "+pLabel+"="+sid+"\n") + 2
				}
			}
			return llm.EstimateTokens(formatMessageBody(m, false)) + 12 + extra
		}
		return llm.EstimateTokens(FormatMessageBody(m)) + 12
	}

	for i, m := range msgs {
		msgTok := estimateMsg(m)
		if i > startIdx {
			prev := msgs[i-1]
			gap := m.Time.Sub(prev.Time)
			dayChanged := m.Time.In(loc).Format(time.DateOnly) != prev.Time.In(loc).Format(time.DateOnly)

			if accTokens+msgTok > budget {
				flush(i)
				msgTok = estimateMsg(m)
			} else if accTokens >= softTarget && (gap >= gapThreshold || dayChanged) {
				flush(i)
				msgTok = estimateMsg(m)
			}
		}
		accTokens += msgTok
		if m.ID != "" {
			inChunkIDs[m.ID] = struct{}{}
		}
		if sid := strings.TrimSpace(m.SenderID); sid != "" {
			rosterSeen[sid] = struct{}{}
		}
		if m.ReplyTo != "" {
			if _, inChunk := inChunkIDs[m.ReplyTo]; !inChunk && replyAnchors != nil {
				if parent, ok := replyAnchors[m.ReplyTo]; ok {
					shownExternalReply[m.ReplyTo] = struct{}{}
					if psid := strings.TrimSpace(parent.SenderID); psid != "" {
						rosterSeen[psid] = struct{}{}
					}
				}
			}
		}
	}
	flush(len(msgs))
	return chunks
}

// DecodeStringOrSlice decodes a JSON value that may be either a single string or a string array.
// Empty strings and null/invalid values are ignored.
func DecodeStringOrSlice(raw jsontext.Value) []string {
	if len(raw) == 0 || raw.Kind() == 'n' {
		return nil
	}
	var one string
	if json.Unmarshal(raw, &one) == nil {
		if one == "" {
			return nil
		}
		return []string{one}
	}
	var list []string
	if json.Unmarshal(raw, &list) == nil {
		out := make([]string, 0, len(list))
		for _, item := range list {
			if item != "" {
				out = append(out, item)
			}
		}
		if len(out) == 0 {
			return nil
		}
		return out
	}
	return nil
}

// TruncateText normalizes whitespace and truncates s to at most maxRunes runes with an ellipsis.
func TruncateText(s string, maxRunes int) string {
	clean := strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
	runes := []rune(clean)
	if maxRunes <= 0 || len(runes) <= maxRunes {
		return clean
	}
	if maxRunes == 1 {
		return "…"
	}
	return string(runes[:maxRunes-1]) + "…"
}

func formatMessageAttachments(m model.Message) string {
	if m.Media.IsSQLNull() {
		return ""
	}
	items, err := m.Media.Decode[[]base.Media]()
	if err != nil || len(items) == 0 {
		return ""
	}
	parts := make([]string, 0, len(items))
	for _, item := range items {
		kind := strings.ToLower(strings.TrimSpace(item.Type))
		if kind == "" {
			kind = strings.ToLower(strings.TrimSpace(m.Type))
		}
		if kind == "" {
			kind = "attachment"
		}
		switch kind {
		case base.MediaTypeVoice:
			if item.DurationMilliseconds > 0 {
				secs := max(1, (item.DurationMilliseconds+500)/1000)
				parts = append(parts, fmt.Sprintf("[voice %ds]", secs))
			} else {
				parts = append(parts, "[voice]")
			}
		case base.MediaTypeFile:
			if name := strings.TrimSpace(item.Name); name != "" {
				parts = append(parts, fmt.Sprintf("[file: %s]", TruncateText(name, 60)))
			} else {
				parts = append(parts, "[file]")
			}
		default:
			if name := strings.TrimSpace(item.Name); name != "" && kind != base.MediaTypeImage && kind != base.MediaTypeSticker {
				parts = append(parts, fmt.Sprintf("[%s: %s]", kind, TruncateText(name, 60)))
			} else {
				parts = append(parts, fmt.Sprintf("[%s]", kind))
			}
		}
	}
	return strings.Join(parts, " ")
}

// FormatMessageMedia renders non-text media attachments as compact bracketed labels.
func FormatMessageMedia(m model.Message) string {
	if attached := formatMessageAttachments(m); attached != "" {
		return attached
	}
	if strings.TrimSpace(m.Content) == "" && m.Type != "" && !strings.EqualFold(m.Type, "text") {
		return fmt.Sprintf("[%s]", strings.ToLower(m.Type))
	}
	return ""
}

func formatMessageBody(m model.Message, includeQuote bool) string {
	text := strings.TrimSpace(m.Content)
	media := formatMessageAttachments(m)
	payload := decodeStandardPayload(m)

	var parts []string
	if payload != nil && payload.Forward != nil {
		if title := strings.TrimSpace(payload.Forward.Title); title != "" {
			parts = append(parts, fmt.Sprintf("[forwarded: %s]", TruncateText(title, 80)))
		} else {
			parts = append(parts, "[forwarded]")
		}
	}
	if includeQuote && payload != nil && payload.Quote != nil {
		qSender := TruncateText(payload.Quote.SenderName, 30)
		qContent := TruncateText(payload.Quote.Content, maxPayloadQuoteRunes)
		switch {
		case qSender != "" && qContent != "":
			parts = append(parts, fmt.Sprintf("[quote %s: %s]", qSender, qContent))
		case qContent != "":
			parts = append(parts, fmt.Sprintf("[quote: %s]", qContent))
		case qSender != "":
			parts = append(parts, fmt.Sprintf("[quote %s]", qSender))
		}
	}
	if text != "" {
		parts = append(parts, text)
	}
	if media != "" {
		parts = append(parts, media)
	}
	if payload != nil {
		if tr := strings.TrimSpace(payload.Transcript); tr != "" && (text == "" || !strings.Contains(text, tr)) {
			parts = append(parts, fmt.Sprintf("[transcript: %s]", tr))
		}
		if payload.Link != nil {
			title := strings.TrimSpace(payload.Link.Title)
			desc := strings.TrimSpace(payload.Link.Description)
			urlStr := strings.TrimSpace(payload.Link.URL)
			var linkSummary string
			switch {
			case title != "" && desc != "":
				linkSummary = TruncateText(title+" — "+desc, maxPayloadLinkRunes)
			case title != "":
				linkSummary = TruncateText(title, maxPayloadLinkRunes)
			case desc != "":
				linkSummary = TruncateText(desc, maxPayloadLinkRunes)
			case urlStr != "":
				linkSummary = TruncateText(urlStr, maxPayloadLinkRunes)
			}
			if linkSummary != "" {
				alreadyInText := text != "" && title != "" && strings.Contains(text, title) && (desc == "" || strings.Contains(text, desc))
				if !alreadyInText {
					parts = append(parts, fmt.Sprintf("[link: %s]", linkSummary))
				}
			}
		}
		if payload.Location != nil {
			name := strings.TrimSpace(payload.Location.Name)
			addr := strings.TrimSpace(payload.Location.Address)
			var locLabel string
			switch {
			case name != "" && addr != "" && addr != name:
				locLabel = TruncateText(name+", "+addr, 80)
			case name != "":
				locLabel = TruncateText(name, 80)
			case addr != "":
				locLabel = TruncateText(addr, 80)
			case payload.Location.Latitude != 0 || payload.Location.Longitude != 0:
				locLabel = fmt.Sprintf("%.4f,%.4f", payload.Location.Latitude, payload.Location.Longitude)
			}
			if locLabel != "" {
				parts = append(parts, fmt.Sprintf("[location: %s]", locLabel))
			} else {
				parts = append(parts, "[location]")
			}
		}
		if payload.Contact != nil {
			name := strings.TrimSpace(payload.Contact.Name)
			cid := strings.TrimSpace(payload.Contact.ContactID)
			switch {
			case name != "":
				parts = append(parts, fmt.Sprintf("[contact: %s]", TruncateText(name, 60)))
			case cid != "":
				parts = append(parts, fmt.Sprintf("[contact: %s]", TruncateText(cid, 60)))
			default:
				parts = append(parts, "[contact]")
			}
		}
	}

	body := strings.Join(parts, " ")
	if body == "" && m.Type != "" && !strings.EqualFold(m.Type, "text") {
		body = fmt.Sprintf("[%s]", strings.ToLower(m.Type))
	}
	body = strings.ReplaceAll(body, "\r\n", "\n")
	body = strings.ReplaceAll(body, "\r", "\n")
	body = strings.ReplaceAll(body, "\n", "\n  ")
	return body
}

// FormatMessageBody formats message text, media labels, and standard Channel v1 payload fields
// with continuation-line indentation.
func FormatMessageBody(m model.Message) string {
	return formatMessageBody(m, true)
}

func formatTimezoneOffset(t time.Time) string {
	_, offset := t.Zone()
	sign := "+"
	if offset < 0 {
		sign = "-"
		offset = -offset
	}
	hours := offset / 3600
	mins := (offset % 3600) / 60
	return fmt.Sprintf("%s%02d:%02d", sign, hours, mins)
}

func suffixLast4(id string) string {
	r := []rune(id)
	if len(r) <= 4 {
		return id
	}
	return string(r[len(r)-4:])
}

// BuildChunkTranscript renders Transcript v2 for LLM prompts:
//   - Hoists channel/session metadata and participant roster into <transcript v=2> header (zero morning:// URIs)
//   - Renders read-only overlap context WITHOUT message IDs
//   - Emits bare native msgIDs, local timezone/date dividers, 2-minute same-sender burst folding, mentions, media labels, and reply cues.
func BuildChunkTranscript(in TranscriptInput) (string, TranscriptMeta) {
	msgs := in.Messages
	meta := TranscriptMeta{
		ChannelID:    in.ChannelID,
		SessionID:    in.SessionID,
		ChunkMsgs:    make(map[string]model.Message, len(msgs)),
		LocalAnchors: make(map[string]model.Message, len(msgs)),
		ChunkOrder:   msgs,
		Roster:       map[string]string{},
		NameToIDs:    map[string][]string{},
	}
	msgIDToAnchor := make(map[string]string, len(msgs))
	for i, m := range msgs {
		meta.ChunkMsgs[m.ID] = m
		anchor := fmt.Sprintf("⟦%d⟧", i+1)
		meta.LocalAnchors[anchor] = m
		msgIDToAnchor[m.ID] = anchor
	}

	var overlapByID map[string]model.Message
	if len(in.Overlap) > 0 {
		overlapByID = make(map[string]model.Message, len(in.Overlap))
		for _, m := range in.Overlap {
			if m.ID != "" {
				overlapByID[m.ID] = m
			}
		}
	}
	lookupExternalAnchor := func(id string) (model.Message, bool) {
		if in.ReplyAnchors != nil {
			if m, ok := in.ReplyAnchors[id]; ok {
				return m, true
			}
		}
		if overlapByID != nil {
			if m, ok := overlapByID[id]; ok {
				return m, true
			}
		}
		return model.Message{}, false
	}

	rawNames := map[string]string{}
	rosterOrder := make([]string, 0, 16)
	addRosterID := func(id, fallbackName string) {
		id = strings.TrimSpace(id)
		if id == "" {
			return
		}
		if _, exists := rawNames[id]; !exists {
			rosterOrder = append(rosterOrder, id)
			rawNames[id] = strings.TrimSpace(fallbackName)
		} else if rawNames[id] == "" && strings.TrimSpace(fallbackName) != "" {
			rawNames[id] = strings.TrimSpace(fallbackName)
		}
	}

	decodedMentions := make(map[string][]base.Mention, len(msgs))
	for _, m := range msgs {
		if m.IsSelf && m.SenderID != "" && meta.SelfID == "" {
			meta.SelfID = m.SenderID
		}
		addRosterID(m.SenderID, m.SenderName)
		if !m.Mentions.IsSQLNull() {
			if ms, err := m.Mentions.Decode[[]base.Mention](); err == nil && len(ms) > 0 {
				decodedMentions[m.ID] = ms
				for _, mn := range ms {
					if mn.IsSelf && mn.ContactID != "" && meta.SelfID == "" {
						meta.SelfID = mn.ContactID
					}
					if mn.ContactID != "" {
						addRosterID(mn.ContactID, mn.Name)
					}
				}
			}
		}
		if m.ReplyTo != "" {
			if parent, ok := lookupExternalAnchor(m.ReplyTo); ok && parent.SenderID != "" {
				addRosterID(parent.SenderID, parent.SenderName)
			}
		}
	}

	if in.LookupContact != nil {
		for _, id := range rosterOrder {
			if resolved := strings.TrimSpace(in.LookupContact(id)); resolved != "" {
				rawNames[id] = resolved
			}
		}
	}

	nameCounts := map[string]int{}
	for _, id := range rosterOrder {
		name := rawNames[id]
		if name == "" {
			name = id
		}
		rawNames[id] = name
		nameCounts[strings.ToLower(name)]++
	}
	for _, id := range rosterOrder {
		display := rawNames[id]
		if nameCounts[strings.ToLower(display)] > 1 && display != id {
			display = display + "~" + suffixLast4(id)
		}
		meta.Roster[id] = display
		lowerDisplay := strings.ToLower(display)
		meta.NameToIDs[lowerDisplay] = append(meta.NameToIDs[lowerDisplay], id)
		lowerRaw := strings.ToLower(rawNames[id])
		if lowerRaw != lowerDisplay {
			meta.NameToIDs[lowerRaw] = append(meta.NameToIDs[lowerRaw], id)
		}
	}

	speakerLabel := func(m model.Message) string {
		if m.IsSelf || (meta.SelfID != "" && m.SenderID == meta.SelfID) {
			return "me"
		}
		if name, ok := meta.Roster[m.SenderID]; ok && name != "" {
			return name
		}
		if name := strings.TrimSpace(m.SenderName); name != "" {
			return name
		}
		if m.SenderID != "" {
			return m.SenderID
		}
		return "unknown"
	}

	channelLabel := strings.TrimSpace(in.ChannelLabel)
	sessionName := strings.TrimSpace(in.SessionName)
	if sessionName == "" && len(msgs) > 0 {
		sessionName = strings.TrimSpace(msgs[0].SessionName)
	}
	meta.SessionName = sessionName

	loc := in.Location
	if loc == nil {
		loc = time.Local
	}
	refTime := time.Now().In(loc)
	if len(msgs) > 0 {
		startLocal := msgs[0].Time.In(loc)
		endLocal := msgs[len(msgs)-1].Time.In(loc)
		refTime = endLocal
		meta.LocalDate = endLocal.Format(time.DateOnly)
		if startLocal.Format(time.DateOnly) == endLocal.Format(time.DateOnly) {
			meta.TimeRange = fmt.Sprintf("%s %s..%s", startLocal.Format(time.DateOnly), startLocal.Format("15:04"), endLocal.Format("15:04"))
		} else {
			meta.TimeRange = fmt.Sprintf("%s %s..%s %s", startLocal.Format(time.DateOnly), startLocal.Format("15:04"), endLocal.Format(time.DateOnly), endLocal.Format("15:04"))
		}
	}

	var sb strings.Builder
	sb.WriteString("<transcript v=2>\n")
	switch {
	case channelLabel != "" && sessionName != "":
		fmt.Fprintf(&sb, "source: %s · %s\n", channelLabel, sessionName)
	case sessionName != "":
		fmt.Fprintf(&sb, "source: %s\n", sessionName)
	case channelLabel != "":
		fmt.Fprintf(&sb, "source: %s\n", channelLabel)
	}
	fmt.Fprintf(&sb, "tz: %s\n", formatTimezoneOffset(refTime))
	if meta.TimeRange != "" {
		fmt.Fprintf(&sb, "range: %s\n", meta.TimeRange)
	}
	if stats := strings.TrimSpace(in.UnitStats); stats != "" {
		fmt.Fprintf(&sb, "unit_stats: %s\n", stats)
	}

	if len(rosterOrder) > 0 {
		sb.WriteString("people:\n")
		for _, id := range rosterOrder {
			display := meta.Roster[id]
			if id == meta.SelfID {
				if display != "" && display != id {
					fmt.Fprintf(&sb, "- me=%s (%s)\n", id, display)
				} else {
					fmt.Fprintf(&sb, "- me=%s\n", id)
				}
			} else {
				fmt.Fprintf(&sb, "- %s=%s\n", display, id)
			}
		}
	}

	if len(in.OpenRows) > 0 {
		sb.WriteString("\nopen_records (optional \"ref\" to update an existing row instead of creating a duplicate):\n")
		for _, row := range in.OpenRows {
			if row.Status != "" {
				fmt.Fprintf(&sb, "- %s | %s | %s\n", row.RowID, TruncateText(row.Title, 80), row.Status)
			} else {
				fmt.Fprintf(&sb, "- %s | %s\n", row.RowID, TruncateText(row.Title, 80))
			}
		}
	}

	if len(in.Overlap) > 0 {
		sb.WriteString("\ncontext (read-only, not citable):\n")
		for _, m := range in.Overlap {
			fmt.Fprintf(&sb, "%s %s: %s\n", m.Time.In(loc).Format("15:04"), speakerLabel(m), TruncateText(formatMessageBody(m, false), maxOverlapMessageRunes))
		}
	}

	sb.WriteString("\nmessages:\n")
	lastDate := ""
	var prevMsg *model.Message
	shownExternalReply := map[string]bool{}
	for i := range msgs {
		m := msgs[i]
		localT := m.Time.In(loc)
		dateStr := localT.Format("01-02")
		if dateStr != lastDate {
			fmt.Fprintf(&sb, "-- %s --\n", dateStr)
			lastDate = dateStr
			prevMsg = nil
		}

		speaker := speakerLabel(m)
		var mentionTags []string
		for _, mn := range decodedMentions[m.ID] {
			switch {
			case mn.All:
				mentionTags = append(mentionTags, "@all")
			case mn.IsSelf || (meta.SelfID != "" && mn.ContactID == meta.SelfID):
				mentionTags = append(mentionTags, "@me")
			case mn.ContactID != "" && meta.Roster[mn.ContactID] != "":
				mentionTags = append(mentionTags, "@"+meta.Roster[mn.ContactID])
			case strings.TrimSpace(mn.Name) != "":
				mentionTags = append(mentionTags, "@"+strings.TrimSpace(mn.Name))
			}
		}
		if len(mentionTags) == 0 && m.IsMentionSelf {
			mentionTags = append(mentionTags, "@me")
		}

		replyCue := ""
		replyResolved := false
		if m.ReplyTo != "" {
			if _, inChunk := meta.ChunkMsgs[m.ReplyTo]; inChunk {
				replyTarget := m.ReplyTo
				if in.UseLocalAnchors {
					replyTarget = msgIDToAnchor[m.ReplyTo]
				}
				replyCue = " ↩" + replyTarget
				replyResolved = true
			} else if parent, ok := lookupExternalAnchor(m.ReplyTo); ok {
				pLabel := speakerLabel(parent)
				if !shownExternalReply[m.ReplyTo] {
					shownExternalReply[m.ReplyTo] = true
					snippet := TruncateText(formatMessageBody(parent, false), 30)
					replyCue = fmt.Sprintf(" ↩(%s %s「%s」)", pLabel, parent.Time.In(loc).Format("01-02 15:04"), snippet)
				} else {
					replyCue = fmt.Sprintf(" ↩(%s %s)", pLabel, parent.Time.In(loc).Format("01-02 15:04"))
				}
				replyResolved = true
			}
		}

		canFold := prevMsg != nil &&
			speaker == speakerLabel(*prevMsg) &&
			m.Time.Sub(prevMsg.Time) <= turnBurstWindow &&
			len(mentionTags) == 0 &&
			replyCue == ""

		msgLabel := m.ID
		if in.UseLocalAnchors {
			msgLabel = msgIDToAnchor[m.ID]
		}
		includeQuote := !replyResolved && !in.SuppressExternalQuote
		body := formatMessageBody(m, includeQuote)
		if canFold {
			fmt.Fprintf(&sb, "%s ·· %s\n", msgLabel, body)
		} else {
			mentionStr := ""
			if len(mentionTags) > 0 {
				mentionStr = " " + strings.Join(mentionTags, " ")
			}
			fmt.Fprintf(&sb, "%s %s %s%s%s: %s\n", msgLabel, localT.Format("15:04"), speaker, mentionStr, replyCue, body)
		}
		prevMsg = &msgs[i]
	}
	sb.WriteString("</transcript>\n")
	return sb.String(), meta
}
