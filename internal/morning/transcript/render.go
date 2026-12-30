package transcript

import (
	"cmp"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"strings"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

const (
	turnBurstWindow        = 2 * time.Minute
	maxOverlapMessageRunes = 200
	maxPayloadLinkRunes    = 120
	maxPayloadQuoteRunes   = 80
)

// OpenRowHint supplies compact existing row context to prompts so cross-chunk updates can reference existing rows.
type OpenRowHint struct {
	RowID  base.WorkspaceRowID
	Kind   string
	Title  string
	Status string
}

// TranscriptInput configures Transcript v2 rendering for one message chunk or session slice.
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
	// SubmessagesByMsgID supplies pre-projected submessages (e.g. from transcript.Read in material mode).
	// When absent for a message, inline model.Message.Submessages are projected on the fly.
	SubmessagesByMsgID map[string][]model.MessageSubmessage
	// SubmessagesTruncated records messages whose projected submessages are known to be truncated.
	SubmessagesTruncated map[string]bool
}

// MaterialTranscriptInput configures Transcript v2 rendering over projected Material messages.
type MaterialTranscriptInput struct {
	ChannelID     base.ChannelID
	SessionID     string
	ChannelLabel  string
	SessionName   string
	Messages      []model.MessageInput
	LookupContact func(senderID string) string
	Location      *time.Location
}

// MultiSessionTranscriptInput configures segmented Transcript v2 rendering across multiple sessions
// in one Channel search group.
type MultiSessionTranscriptInput struct {
	ChannelID     base.ChannelID
	ChannelLabel  string
	Messages      []model.Message
	LookupContact func(senderID string) string
	Location      *time.Location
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

// standardPayloadKeys is the Channel Protocol v1 payload whitelist (docs/channel/openapi.json).
var standardPayloadKeys = map[string]struct{}{
	"quote":      {},
	"link":       {},
	"location":   {},
	"contact":    {},
	"forward":    {},
	"transcript": {},
	"turn":       {},
}

// SanitizeStandardPayload returns a compact JSON object containing ONLY Channel Protocol v1
// standard payload keys (quote, link, location, contact, forward, transcript, turn).
// Channel-private keys (such as telegram.*) are stripped; returns nil when no standard keys remain.
func SanitizeStandardPayload(raw jsontext.Value) jsontext.Value {
	if len(raw) == 0 || raw.Kind() != '{' {
		return nil
	}
	var all map[string]jsontext.Value
	if err := json.Unmarshal(raw, &all); err != nil || len(all) == 0 {
		return nil
	}
	clean := make(map[string]jsontext.Value, len(all))
	for k, v := range all {
		if _, ok := standardPayloadKeys[k]; ok && len(v) > 0 && v.Kind() != 'n' {
			clean[k] = v
		}
	}
	if len(clean) == 0 {
		return nil
	}
	out, err := json.Marshal(clean, json.Deterministic(true))
	if err != nil {
		return nil
	}
	return jsontext.Value(out)
}

// SanitizeSubmessagesPayload recursively strips channel-private payload keys from every node
// in an inline Submessages JSON array (including nested forward submessages), preserving the
// tree structure, element order, standard payload keys, and all other node fields.
func SanitizeSubmessagesPayload(raw jsontext.Value) jsontext.Value {
	if len(raw) == 0 || raw.Kind() != '[' {
		return raw
	}
	var items []jsontext.Value
	if err := json.Unmarshal(raw, &items); err != nil || len(items) == 0 {
		return raw
	}
	out := make([]jsontext.Value, len(items))
	for i, elem := range items {
		if elem.Kind() != '{' {
			out[i] = elem
			continue
		}
		var node map[string]jsontext.Value
		if err := json.Unmarshal(elem, &node); err != nil {
			out[i] = elem
			continue
		}
		if payloadRaw, ok := node["payload"]; ok {
			if clean := SanitizeStandardPayload(payloadRaw); clean != nil {
				node["payload"] = clean
			} else {
				delete(node, "payload")
			}
		}
		if nestedRaw, ok := node["submessages"]; ok && len(nestedRaw) > 0 && nestedRaw.Kind() == '[' {
			node["submessages"] = SanitizeSubmessagesPayload(nestedRaw)
		}
		marshaled, err := json.Marshal(node, json.Deterministic(true))
		if err != nil {
			out[i] = elem
			continue
		}
		out[i] = jsontext.Value(marshaled)
	}
	marshaled, err := json.Marshal(out)
	if err != nil {
		return raw
	}
	return jsontext.Value(marshaled)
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

// HasStandardPayload reports whether m carries any renderable Channel Protocol v1 standard payload field.
func HasStandardPayload(m model.Message) bool {
	return decodeStandardPayload(m) != nil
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
	return indentMultiline(body, "  ")
}

// FormatMessageBody formats message text, media labels, and standard Channel v1 payload fields
// with continuation-line indentation.
func FormatMessageBody(m model.Message) string {
	return formatMessageBody(m, true)
}

// FormatMessageBodyWithoutQuote renders FormatMessageBody while suppressing payload.quote
// (used when ReplyTo already resolves to an in-chunk or ReplyAnchors parent).
func FormatMessageBodyWithoutQuote(m model.Message) string {
	return formatMessageBody(m, false)
}

// FormatMessageSubmessages renders the indented Submessages summary block that BuildChunkTranscript
// appends for m (using the same 512/3072 projection rules), or "" when m has no submessages.
func FormatMessageSubmessages(m model.Message) string {
	var subs []model.MessageSubmessage
	subTrunc := false
	if !m.Submessages.IsSQLNull() {
		subs, subTrunc = projectInlineSubmessages(m)
	}
	if len(subs) == 0 && !subTrunc && m.SubmessageCount <= 0 {
		return ""
	}
	var sb strings.Builder
	appendSubmessageLines(&sb, m.SenderID, subs, subTrunc, m.SubmessageCount)
	return sb.String()
}

func indentMultiline(s, indent string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return strings.ReplaceAll(s, "\n", "\n"+indent)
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

type rosterState struct {
	order           []string
	roster          map[string]string
	nameToIDs       map[string][]string
	selfID          string
	decodedMentions map[string][]base.Mention
}

func buildRoster(msgs []model.Message, lookupExternal func(string) (model.Message, bool), lookupContact func(string) string) rosterState {
	st := rosterState{
		order:           make([]string, 0, 16),
		roster:          map[string]string{},
		nameToIDs:       map[string][]string{},
		decodedMentions: make(map[string][]base.Mention, len(msgs)),
	}
	rawNames := map[string]string{}
	addRosterID := func(id, fallbackName string) {
		id = strings.TrimSpace(id)
		if id == "" {
			return
		}
		if _, exists := rawNames[id]; !exists {
			st.order = append(st.order, id)
			rawNames[id] = strings.TrimSpace(fallbackName)
		} else if rawNames[id] == "" && strings.TrimSpace(fallbackName) != "" {
			rawNames[id] = strings.TrimSpace(fallbackName)
		}
	}

	for _, m := range msgs {
		if m.IsSelf && m.SenderID != "" && st.selfID == "" {
			st.selfID = m.SenderID
		}
		addRosterID(m.SenderID, m.SenderName)
		if !m.Mentions.IsSQLNull() {
			if ms, err := m.Mentions.Decode[[]base.Mention](); err == nil && len(ms) > 0 {
				st.decodedMentions[m.ID] = ms
				for _, mn := range ms {
					if mn.IsSelf && mn.ContactID != "" && st.selfID == "" {
						st.selfID = mn.ContactID
					}
					if mn.ContactID != "" {
						addRosterID(mn.ContactID, mn.Name)
					}
				}
			}
		}
		if m.ReplyTo != "" && lookupExternal != nil {
			if parent, ok := lookupExternal(m.ReplyTo); ok && parent.SenderID != "" {
				addRosterID(parent.SenderID, parent.SenderName)
			}
		}
	}

	if lookupContact != nil {
		for _, id := range st.order {
			if resolved := strings.TrimSpace(lookupContact(id)); resolved != "" {
				rawNames[id] = resolved
			}
		}
	}

	nameCounts := map[string]int{}
	for _, id := range st.order {
		name := rawNames[id]
		if name == "" {
			name = id
		}
		rawNames[id] = name
		nameCounts[strings.ToLower(name)]++
	}
	for _, id := range st.order {
		display := rawNames[id]
		if nameCounts[strings.ToLower(display)] > 1 && display != id {
			display = display + "~" + suffixLast4(id)
		}
		st.roster[id] = display
		lowerDisplay := strings.ToLower(display)
		st.nameToIDs[lowerDisplay] = append(st.nameToIDs[lowerDisplay], id)
		lowerRaw := strings.ToLower(rawNames[id])
		if lowerRaw != lowerDisplay {
			st.nameToIDs[lowerRaw] = append(st.nameToIDs[lowerRaw], id)
		}
	}
	return st
}

func (st *rosterState) speakerLabel(m model.Message) string {
	if m.IsSelf || (st.selfID != "" && m.SenderID == st.selfID) {
		return "me"
	}
	if name, ok := st.roster[m.SenderID]; ok && name != "" {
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

func writePeopleSection(sb *strings.Builder, st *rosterState) {
	if len(st.order) == 0 {
		return
	}
	sb.WriteString("people:\n")
	for _, id := range st.order {
		display := st.roster[id]
		if id == st.selfID {
			if display != "" && display != id {
				fmt.Fprintf(sb, "- me=%s (%s)\n", id, display)
			} else {
				fmt.Fprintf(sb, "- me=%s\n", id)
			}
		} else {
			fmt.Fprintf(sb, "- %s=%s\n", display, id)
		}
	}
}

func writeMessagesSection(
	sb *strings.Builder,
	msgs []model.Message,
	chunkMsgs map[string]model.Message,
	msgIDToAnchor map[string]string,
	st *rosterState,
	lookupExternal func(string) (model.Message, bool),
	loc *time.Location,
	useLocalAnchors bool,
	suppressExternalQuote bool,
	submessagesByMsgID map[string][]model.MessageSubmessage,
	submessagesTruncated map[string]bool,
) {
	includeYear := !useLocalAnchors
	if !includeYear && len(msgs) > 1 {
		firstYear := msgs[0].Time.In(loc).Year()
		for i := 1; i < len(msgs); i++ {
			if msgs[i].Time.In(loc).Year() != firstYear {
				includeYear = true
				break
			}
		}
	}
	lastDate := ""
	var prevMsg *model.Message
	shownExternalReply := map[string]bool{}
	for i := range msgs {
		m := msgs[i]
		localT := m.Time.In(loc)
		fullDate := localT.Format(time.DateOnly)
		if fullDate != lastDate {
			dateLabel := fullDate
			if !includeYear {
				dateLabel = localT.Format("01-02")
			}
			fmt.Fprintf(sb, "-- %s --\n", dateLabel)
			lastDate = fullDate
			prevMsg = nil
		}

		speaker := st.speakerLabel(m)
		var mentionTags []string
		for _, mn := range st.decodedMentions[m.ID] {
			switch {
			case mn.All:
				mentionTags = append(mentionTags, "@all")
			case mn.IsSelf || (st.selfID != "" && mn.ContactID == st.selfID):
				mentionTags = append(mentionTags, "@me")
			case mn.ContactID != "" && st.roster[mn.ContactID] != "":
				mentionTags = append(mentionTags, "@"+st.roster[mn.ContactID])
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
			if _, inChunk := chunkMsgs[m.ReplyTo]; inChunk {
				replyTarget := m.ReplyTo
				if useLocalAnchors {
					replyTarget = msgIDToAnchor[m.ReplyTo]
				}
				replyCue = " ↩" + replyTarget
				replyResolved = true
			} else if lookupExternal != nil {
				if parent, ok := lookupExternal(m.ReplyTo); ok {
					pLabel := st.speakerLabel(parent)
					parentLocal := parent.Time.In(loc)
					parentTimeFmt := "01-02 15:04"
					if includeYear || parentLocal.Year() != localT.Year() {
						parentTimeFmt = "2006-01-02 15:04"
					}
					if !shownExternalReply[m.ReplyTo] {
						shownExternalReply[m.ReplyTo] = true
						snippet := TruncateText(formatMessageBody(parent, false), 30)
						replyCue = fmt.Sprintf(" ↩(%s %s「%s」)", pLabel, parentLocal.Format(parentTimeFmt), snippet)
					} else {
						replyCue = fmt.Sprintf(" ↩(%s %s)", pLabel, parentLocal.Format(parentTimeFmt))
					}
					replyResolved = true
				} else {
					replyCue = " ↩" + m.ReplyTo
				}
			} else {
				replyCue = " ↩" + m.ReplyTo
			}
		}

		var subs []model.MessageSubmessage
		subTrunc := false
		if submessagesByMsgID != nil {
			if pre, ok := submessagesByMsgID[m.ID]; ok {
				subs = pre
			}
		}
		if submessagesTruncated != nil && submessagesTruncated[m.ID] {
			subTrunc = true
		}
		if len(subs) == 0 && !m.Submessages.IsSQLNull() {
			inlineSubs, inlineTrunc := projectInlineSubmessages(m)
			subs = inlineSubs
			subTrunc = subTrunc || inlineTrunc
		}
		hasSubLines := len(subs) > 0 || subTrunc || m.SubmessageCount > 0

		canFold := prevMsg != nil &&
			speaker == st.speakerLabel(*prevMsg) &&
			len(mentionTags) == 0 &&
			replyCue == "" &&
			!hasSubLines
		if canFold {
			delta := m.Time.Sub(prevMsg.Time)
			canFold = delta >= 0 && delta <= turnBurstWindow
		}

		msgLabel := m.ID
		if useLocalAnchors {
			msgLabel = msgIDToAnchor[m.ID]
		}
		includeQuote := !replyResolved && !suppressExternalQuote
		body := formatMessageBody(m, includeQuote)
		if canFold {
			fmt.Fprintf(sb, "%s ·· %s\n", msgLabel, body)
		} else {
			mentionStr := ""
			if len(mentionTags) > 0 {
				mentionStr = " " + strings.Join(mentionTags, " ")
			}
			fmt.Fprintf(sb, "%s %s %s%s%s: %s\n", msgLabel, localT.Format("15:04"), speaker, mentionStr, replyCue, body)
		}

		if hasSubLines {
			appendSubmessageLines(sb, m.SenderID, subs, subTrunc, m.SubmessageCount)
			prevMsg = nil
		} else {
			prevMsg = &msgs[i]
		}
	}
}

func appendSubmessageLines(sb *strings.Builder, parentSenderID string, subs []model.MessageSubmessage, truncated bool, declaredCount int64) {
	if len(subs) == 0 {
		if declaredCount > 0 {
			fmt.Fprintf(sb, "  [submessages: %d blocks]\n", declaredCount)
		} else if truncated {
			sb.WriteString("  [submessages truncated]\n")
		}
		return
	}
	for _, sub := range subs {
		kind := strings.ToLower(strings.TrimSpace(sub.Type))
		if kind == "" {
			kind = "block"
		}
		tag := kind
		if name := strings.TrimSpace(sub.Name); name != "" {
			tag += " " + name
		}
		if status := strings.TrimSpace(sub.Status); status != "" {
			tag += " " + status
		}
		if sub.Truncated {
			tag += " truncated"
		}

		var headParts []string
		if sender := cmp.Or(strings.TrimSpace(sub.SenderName), strings.TrimSpace(sub.SenderID)); sender != "" && sub.SenderID != parentSenderID {
			headParts = append(headParts, sender+":")
		}
		content := strings.TrimSpace(sub.Content)
		if content != "" {
			headParts = append(headParts, indentMultiline(content, "    "))
		}
		args := strings.TrimSpace(sub.Arguments)
		if args != "" {
			if !strings.Contains(args, toolBodyFoldedMarker) {
				args = excerpt(Fold(args), maxSubmessageArgBytes)
			}
			headParts = append(headParts, "args: "+indentMultiline(args, "    "))
		}
		if len(headParts) > 0 {
			fmt.Fprintf(sb, "  [%s] %s\n", tag, strings.Join(headParts, " "))
		} else {
			fmt.Fprintf(sb, "  [%s]\n", tag)
		}

		outText := strings.TrimSpace(sub.Output)
		if outText != "" {
			if !strings.Contains(outText, toolBodyFoldedMarker) {
				outText = excerpt(Fold(outText), maxSubmessageOutputBytes)
			}
			fmt.Fprintf(sb, "    output: %s\n", indentMultiline(outText, "    "))
		}
		errText := strings.TrimSpace(sub.Error)
		if errText != "" {
			fmt.Fprintf(sb, "    error: %s\n", indentMultiline(errText, "    "))
		}
	}
	if truncated {
		sb.WriteString("  [submessages truncated]\n")
	}
}

// BuildChunkTranscript renders Transcript v2 for LLM prompts and tool responses:
//   - Hoists channel/session metadata and participant roster into <transcript v=2> header (zero morning:// URIs)
//   - Renders read-only overlap context WITHOUT message IDs
//   - Emits bare native msgIDs (or local ⟦n⟧ anchors), local timezone/date dividers, 2-minute same-sender
//     burst folding, mentions, media labels, standard payload fields, reply cues (including out-of-page ↩<id>),
//     and indented Submessages summary lines.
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

	st := buildRoster(msgs, lookupExternalAnchor, in.LookupContact)
	meta.Roster = st.roster
	meta.NameToIDs = st.nameToIDs
	meta.SelfID = st.selfID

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

	writePeopleSection(&sb, &st)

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
			fmt.Fprintf(&sb, "%s %s: %s\n", m.Time.In(loc).Format("15:04"), st.speakerLabel(m), TruncateText(formatMessageBody(m, false), maxOverlapMessageRunes))
		}
	}

	sb.WriteString("\nmessages:\n")
	writeMessagesSection(&sb, msgs, meta.ChunkMsgs, msgIDToAnchor, &st, lookupExternalAnchor, loc, in.UseLocalAnchors, in.SuppressExternalQuote, in.SubmessagesByMsgID, in.SubmessagesTruncated)
	sb.WriteString("</transcript>\n")
	return sb.String(), meta
}

// BuildMaterialTranscript renders projected Material messages (including projected Submessages)
// using the shared Transcript v2 renderer.
func BuildMaterialTranscript(in MaterialTranscriptInput) (string, TranscriptMeta) {
	msgs := make([]model.Message, 0, len(in.Messages))
	subsByID := make(map[string][]model.MessageSubmessage)
	truncByID := make(map[string]bool)
	for _, mi := range in.Messages {
		m := model.Message{
			ID:              mi.ID,
			ChannelID:       mi.ChannelID,
			SessionID:       mi.SessionID,
			SessionName:     mi.SessionName,
			SenderID:        mi.SenderID,
			SenderName:      mi.SenderName,
			IsSelf:          mi.IsSelf,
			IsMentionSelf:   mi.IsMentionSelf,
			Time:            mi.Time,
			Type:            mi.Type,
			Content:         mi.Content,
			ReplyTo:         mi.ReplyTo,
			SubmessageCount: int64(mi.SubmessageCount),
		}
		if len(mi.Media) > 0 && mi.Media.Kind() != 'n' {
			if parsed, err := sqltype.ParseJSON(mi.Media); err == nil {
				m.Media = parsed
			}
		}
		if len(mi.Mentions) > 0 && mi.Mentions.Kind() != 'n' {
			if parsed, err := sqltype.ParseJSON(mi.Mentions); err == nil {
				m.Mentions = parsed
			}
		}
		if len(mi.Payload) > 0 && mi.Payload.Kind() != 'n' {
			if parsed, err := sqltype.ParseJSON(mi.Payload); err == nil {
				m.Payload = parsed
			}
		}
		msgs = append(msgs, m)
		if mi.ID != "" {
			if len(mi.Submessages) > 0 {
				subsByID[mi.ID] = mi.Submessages
			}
			if mi.SubmessagesTruncated {
				truncByID[mi.ID] = true
			}
		}
	}
	return BuildChunkTranscript(TranscriptInput{
		ChannelID:            in.ChannelID,
		SessionID:            in.SessionID,
		ChannelLabel:         in.ChannelLabel,
		SessionName:          in.SessionName,
		Messages:             msgs,
		LookupContact:        in.LookupContact,
		Location:             in.Location,
		SubmessagesByMsgID:   subsByID,
		SubmessagesTruncated: truncByID,
	})
}

// BuildMultiSessionTranscript renders one Channel search group's hits as a segmented Transcript v2
// grouped by sessionID, with explicit sessionID, sessionName, and message URI base headers per segment.
func BuildMultiSessionTranscript(in MultiSessionTranscriptInput) string {
	loc := in.Location
	if loc == nil {
		loc = time.Local
	}
	refTime := time.Now().In(loc)
	if len(in.Messages) > 0 {
		refTime = in.Messages[0].Time.In(loc)
	}

	type sessionSegment struct {
		sessionID   string
		sessionName string
		messages    []model.Message
	}
	var segments []*sessionSegment
	bySession := map[string]*sessionSegment{}
	for _, m := range in.Messages {
		seg, ok := bySession[m.SessionID]
		if !ok {
			seg = &sessionSegment{
				sessionID:   m.SessionID,
				sessionName: strings.TrimSpace(m.SessionName),
			}
			bySession[m.SessionID] = seg
			segments = append(segments, seg)
		} else if seg.sessionName == "" && strings.TrimSpace(m.SessionName) != "" {
			seg.sessionName = strings.TrimSpace(m.SessionName)
		}
		seg.messages = append(seg.messages, m)
	}

	var sb strings.Builder
	sb.WriteString("<transcript v=2>\n")
	if label := strings.TrimSpace(in.ChannelLabel); label != "" && in.ChannelID != "" {
		fmt.Fprintf(&sb, "channel: %s (%s)\n", label, in.ChannelID)
	} else if in.ChannelID != "" {
		fmt.Fprintf(&sb, "channel: %s\n", in.ChannelID)
	} else if label := strings.TrimSpace(in.ChannelLabel); label != "" {
		fmt.Fprintf(&sb, "channel: %s\n", label)
	}
	fmt.Fprintf(&sb, "tz: %s\n", formatTimezoneOffset(refTime))

	for _, seg := range segments {
		sb.WriteString("\n")
		if seg.sessionName != "" {
			fmt.Fprintf(&sb, "== session: %s · %s ==\n", seg.sessionID, seg.sessionName)
		} else {
			fmt.Fprintf(&sb, "== session: %s ==\n", seg.sessionID)
		}
		chID := string(in.ChannelID)
		if chID == "" && len(seg.messages) > 0 {
			chID = string(seg.messages[0].ChannelID)
		}
		fmt.Fprintf(&sb, "uri_base: %s\n", uri.FormatMessageURI(chID, seg.sessionID, ""))

		chunkMsgs := make(map[string]model.Message, len(seg.messages))
		for _, m := range seg.messages {
			chunkMsgs[m.ID] = m
		}
		st := buildRoster(seg.messages, nil, in.LookupContact)
		writePeopleSection(&sb, &st)
		sb.WriteString("messages:\n")
		writeMessagesSection(&sb, seg.messages, chunkMsgs, nil, &st, nil, loc, false, false, nil, nil)
	}
	sb.WriteString("</transcript>\n")
	return sb.String()
}
