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

	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/transcript"
)

const (
	shortSilenceGap              = 30 * time.Minute
	longSilenceGap               = 4 * time.Hour
	longHistoryWindow            = 7 * 24 * time.Hour
	minSplitFillRatio            = 0.60
	defaultChunkBudget           = 20000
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

// OpenRowHint aliases transcript.OpenRowHint for analyze callers.
type OpenRowHint = transcript.OpenRowHint

// TranscriptInput aliases transcript.TranscriptInput for analyze callers.
type TranscriptInput = transcript.TranscriptInput

// TranscriptMeta aliases transcript.TranscriptMeta for analyze callers.
type TranscriptMeta = transcript.TranscriptMeta

// TruncateText delegates to transcript.TruncateText.
func TruncateText(s string, maxRunes int) string {
	return transcript.TruncateText(s, maxRunes)
}

// FormatMessageMedia delegates to transcript.FormatMessageMedia.
func FormatMessageMedia(m model.Message) string {
	return transcript.FormatMessageMedia(m)
}

// FormatMessageBody delegates to transcript.FormatMessageBody.
func FormatMessageBody(m model.Message) string {
	return transcript.FormatMessageBody(m)
}

// BuildChunkTranscript delegates to transcript.BuildChunkTranscript.
func BuildChunkTranscript(in TranscriptInput) (string, TranscriptMeta) {
	return transcript.BuildChunkTranscript(in)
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
	return !transcript.HasStandardPayload(m)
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
// media/standard payload body, rendered Submessages summary lines, cross-chunk reply cue overhead
// when ReplyTo is set, and line metadata overhead.
func EstimateMessageTokens(m model.Message) int64 {
	tok := llm.EstimateTokens(FormatMessageBody(m)) + 12
	if subText := transcript.FormatMessageSubmessages(m); subText != "" {
		tok += llm.EstimateTokens(subText)
	}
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
	return partitionMessagesWithAnchors(msgs, budget, degraded, loc, nil, nil)
}

// partitionMessagesWithAnchors partitions msgs while accurately charging rendered cross-chunk reply cues
// (↩(speaker MM-DD HH:MM「snippet」)) against budget when replyAnchors is provided, using lookupContact
// to match BuildChunkTranscript's resolved display names.
func partitionMessagesWithAnchors(msgs []model.Message, budget int64, degraded bool, loc *time.Location, replyAnchors map[string]model.Message, lookupContact func(senderID string) string) []Chunk {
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

	resolveDisplay := func(m model.Message) string {
		if lookupContact != nil && strings.TrimSpace(m.SenderID) != "" {
			if resolved := strings.TrimSpace(lookupContact(m.SenderID)); resolved != "" {
				return resolved
			}
		}
		return cmp.Or(strings.TrimSpace(m.SenderName), strings.TrimSpace(m.SenderID), "unknown")
	}

	subTokens := func(m model.Message) int64 {
		if subText := transcript.FormatMessageSubmessages(m); subText != "" {
			return llm.EstimateTokens(subText)
		}
		return 0
	}

	estimateMsg := func(m model.Message) int64 {
		if m.ReplyTo == "" {
			return EstimateMessageTokens(m)
		}
		if _, inChunk := inChunkIDs[m.ReplyTo]; inChunk {
			return llm.EstimateTokens(transcript.FormatMessageBodyWithoutQuote(m)) + subTokens(m) + 12 + 6
		}
		if replyAnchors == nil {
			return EstimateMessageTokens(m)
		}
		if parent, ok := replyAnchors[m.ReplyTo]; ok {
			pLabel := resolveDisplay(parent)
			var cue string
			if _, shown := shownExternalReply[m.ReplyTo]; !shown {
				snippet := TruncateText(transcript.FormatMessageBodyWithoutQuote(parent), 30)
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
			return llm.EstimateTokens(transcript.FormatMessageBodyWithoutQuote(m)) + subTokens(m) + 12 + extra
		}
		return llm.EstimateTokens(FormatMessageBody(m)) + subTokens(m) + 12 + llm.EstimateTokens(" ↩"+m.ReplyTo)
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
