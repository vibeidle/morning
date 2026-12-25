package cli

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/vibeidle/morning/internal/morningcli/ipc"
	"github.com/vibeidle/morning/internal/morningcli/route"
	"github.com/vibeidle/morning/pkg/channel"
	"github.com/vibeidle/morning/pkg/channel/content"
	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// renderRoute decodes IPC data by resource type and writes blocks, followed by a total and a copyable next-page command for lists.
func renderRoute(w io.Writer, invocation route.Invocation, envelope ipc.Envelope) error {
	if invocation.Route.Scope == route.ScopeChannel {
		return renderChannelRoute(w, invocation, envelope)
	}
	switch invocation.Route.Resource {
	case route.ResourceSession:
		if invocation.Route.List {
			page, err := decodeData[channel.PageResult[channelmodel.Session]](envelope)
			if err != nil {
				return err
			}
			if err := renderSessions(w, page.Items); err != nil {
				return err
			}
			return renderListFooter(w, invocation, len(page.Items), page.Total, page.Pagination)
		}
		item, err := decodeData[channelmodel.Session](envelope)
		if err != nil {
			return err
		}
		return renderSessionDetail(w, item)
	case route.ResourceMessage:
		if invocation.Route.List {
			page, err := decodeData[channel.PageResult[channelmodel.Message]](envelope)
			if err != nil {
				return err
			}
			if err := renderMessages(w, invocation, page.Items); err != nil {
				return err
			}
			return renderListFooter(w, invocation, len(page.Items), page.Total, page.Pagination)
		}
		item, err := decodeData[channelmodel.Message](envelope)
		if err != nil {
			return err
		}
		return renderMessage(w, invocation, item, true)
	case route.ResourceSubmessage:
		page, err := decodeData[channel.PageResult[channelmodel.Submessage]](envelope)
		if err != nil {
			return err
		}
		if err := renderSubmessages(w, page.Items); err != nil {
			return err
		}
		return renderListFooter(w, invocation, len(page.Items), page.Total, page.Pagination)
	case route.ResourceSubsession:
		item, err := decodeData[channelmodel.Subsession](envelope)
		if err != nil {
			return err
		}
		return renderSubsession(w, invocation, item)
	default:
		_, err := fmt.Fprintln(w, "ok")
		return err
	}
}

// decodeData parses one success envelope; missing data is an internal error, not an empty result.
func decodeData[T any](envelope ipc.Envelope) (T, error) {
	var value T
	if len(envelope.Data) == 0 {
		return value, errors.ErrInternal.New("The daemon response did not include data")
	}
	if err := json.Unmarshal(envelope.Data, &value); err != nil {
		return value, errors.ErrInternal.Wrap(err, "The daemon returned data in an unexpected shape")
	}
	return value, nil
}

// renderSessions groups entries by day. Each heading shows name(ID), prefixed by [agent] when known,
// followed by the indexing state and HH:MM:SS when available.
func renderSessions(w io.Writer, items []channelmodel.Session) error {
	if len(items) == 0 {
		_, err := fmt.Fprintln(w, "No sessions.")
		return err
	}
	var days dayGroups
	for i, item := range items {
		info := sessionInfoFromPayload(item.Payload)
		if i > 0 {
			if _, err := fmt.Fprintln(w); err != nil {
				return err
			}
		}
		if day := days.next(item.LastMessageTime); day != "" {
			if _, err := fmt.Fprintln(w, day); err != nil {
				return err
			}
		}
		line := escapeText(truncateWidth(singleLine(item.Name), nameColumns)) + "(" + escapeText(item.ID) + ")"
		if item.IndexingState != "" {
			line += "  [" + escapeText(item.IndexingState) + "]"
		}
		if info.Agent != "" {
			line = "[" + escapeText(info.Agent) + "]" + line
		}
		if !item.LastMessageTime.IsZero() {
			line += "  " + clockTime(item.LastMessageTime)
		}
		if _, err := fmt.Fprintln(w, line); err != nil {
			return err
		}
		if err := writeBody(w, multilinePreview(item.Content, sessionPreviewChars)); err != nil {
			return err
		}
	}
	return nil
}

// multilinePreview truncates by Unicode code point, preserving line breaks and appending ... when truncated.
func multilinePreview(s string, maxChars int) string {
	runes := []rune(s)
	if len(runes) <= maxChars {
		return s
	}
	return string(runes[:maxChars]) + ellipsis
}

func renderSessionDetail(w io.Writer, item channelmodel.Session) error {
	info := sessionInfoFromPayload(item.Payload)
	if _, err := fmt.Fprintln(w, recordHeader(info.Agent, singleLine(item.Name), item.ID)); err != nil {
		return err
	}
	native := info.NativeSessionID
	if native == item.ID {
		native = ""
	}
	fields := []field{
		{"indexing", item.IndexingState},
		{"cwd", info.CWD},
		{"nativeID", native},
		{"group", item.GroupID},
		{"contact", item.ContactID},
		{"created", localTime(info.CreatedAt)},
		{"updated", localTime(info.UpdatedAt)},
		{"parent", info.ParentSession},
	}
	if info.Fork {
		fields = append(fields, field{"fork", "true"})
	}
	fields = append(fields, field{"last", dateTime(item.LastMessageTime)})
	if info.UnreadCount != nil {
		fields = append(fields, field{"unread", strconv.FormatInt(*info.UnreadCount, 10)})
	}
	fields = append(fields, field{"content", item.Content})
	return writeFields(w, fields)
}

func renderMessages(w io.Writer, invocation route.Invocation, items []channelmodel.Message) error {
	if len(items) == 0 {
		_, err := fmt.Fprintln(w, "No messages.")
		return err
	}
	var days dayGroups
	for index, item := range items {
		if index > 0 {
			if _, err := fmt.Fprintln(w); err != nil {
				return err
			}
		}
		if day := days.next(item.Time); day != "" {
			if _, err := fmt.Fprintln(w, day); err != nil {
				return err
			}
		}
		if err := renderMessage(w, invocation, item, false); err != nil {
			return err
		}
	}
	return nil
}

// renderMessage writes Name<senderID>(ID), time, status, a reply-segment summary, the full body, and subsession/submessage hints.
// When detail is true, it uses the full date and time; otherwise, it uses the list's hours, minutes, and seconds.
// As in the Web UI, only a non-self message with a status gets a reply-segment summary.
func renderMessage(w io.Writer, invocation route.Invocation, item channelmodel.Message, detail bool) error {
	stamp := clockTime
	if detail {
		stamp = dateTime
	}
	parts := []string{recordHeader("", senderLabel(item.SenderName, item.SenderID, true), item.ID)}
	if !item.Time.IsZero() {
		parts = append(parts, stamp(item.Time))
	}
	if item.Status != "" {
		parts = append(parts, escapeText(item.Status))
	}
	if _, err := fmt.Fprintln(w, strings.Join(parts, "  ")); err != nil {
		return err
	}
	if !item.IsSelf && item.Status != "" {
		if line := turnLine(item.Payload, item.Status, nowFunc()); line != "" {
			if _, err := fmt.Fprintln(w, line); err != nil {
				return err
			}
		}
		if detail {
			if usageLine := turnUsageDetail(item.Payload, item.Status); usageLine != "" {
				if _, err := fmt.Fprintln(w, usageLine); err != nil {
					return err
				}
			}
		}
	}
	if err := writeBody(w, messageBody(item)); err != nil {
		return err
	}
	sessionID := routeID(invocation, 0, item.SessionID)
	for _, child := range item.Subsessions {
		line := "↳ subsession " + escapeText(child.ID)
		if name := singleLine(child.Name); name != "" {
			line += "  " + escapeText(truncateWidth(name, nameColumns))
		}
		line += "  replies: " + strconv.Itoa(child.ReplyCount)
		if !child.LastReplyTime.IsZero() {
			line += "  " + stamp(child.LastReplyTime)
		}
		if _, err := fmt.Fprintln(w, line); err != nil {
			return err
		}
		command := copyableCommand(invocation.Route.ChannelID, nil,
			word("session"), idPart(sessionID), word("subsession"), idPart(child.ID))
		if _, err := fmt.Fprintf(w, "View: %s\n", escapeText(command)); err != nil {
			return err
		}
	}
	if item.SubmessageCount > 0 {
		command := copyableCommand(invocation.Route.ChannelID, nil,
			word("session"), idPart(sessionID), word("message"), idPart(item.ID), word("submessage"))
		if _, err := fmt.Fprintf(w, "Submessages (%d): %s\n", item.SubmessageCount, escapeText(command)); err != nil {
			return err
		}
	}
	return nil
}

// senderLabel returns an unescaped sender label, using Name<senderID> when the name differs from the ID,
// for copying into --sender; fixed coding agent session role IDs (user/assistant) are not repeated.
func senderLabel(name, id string, dash bool) string {
	name = truncateWidth(singleLine(name), nameColumns)
	if name != "" && (id == "user" || id == "assistant") {
		id = ""
	}
	switch {
	case id == "" && name == "":
		if dash {
			return "-"
		}
		return ""
	case id == "" || id == name:
		return name
	case name == "":
		return id
	default:
		return name + "<" + id + ">"
	}
}

// messageBody uses standard rendering only for references, media, and non-text types; plain text preserves the source body.
func messageBody(item channelmodel.Message) string {
	payload := messagePayload(item.Payload)
	plain := item.Type == "" || item.Type == channelmodel.MessageTypeText
	if plain && len(item.Media) == 0 && (payload == nil || payload.Quote == nil) {
		return item.Content
	}
	return content.Render(item, payload)
}

// messagePayload reads standard structured fields; malformed values count as absent, falling back to Content.
func messagePayload(raw jsontext.Value) *content.Payload {
	if len(raw) == 0 || raw.Kind() != '{' {
		return nil
	}
	var payload content.Payload
	if json.Unmarshal(raw, &payload) != nil {
		return nil
	}
	return &payload
}

// renderSubsession separates the full multiline body from the fields with a blank line.
func renderSubsession(w io.Writer, invocation route.Invocation, item channelmodel.Subsession) error {
	name := singleLine(item.Name)
	if name == "" {
		name = "subsession"
	}
	header := recordHeader("", name, item.ID)
	if !item.LastReplyTime.IsZero() {
		header += "  " + dateTime(item.LastReplyTime)
	}
	if _, err := fmt.Fprintln(w, header); err != nil {
		return err
	}
	if err := writeFields(w, []field{
		{"session", item.SessionID},
		{"anchor", item.AnchorMessageID},
		{"replies", strconv.Itoa(item.ReplyCount)},
	}); err != nil {
		return err
	}
	if item.Content != "" {
		if _, err := fmt.Fprintln(w); err != nil {
			return err
		}
		if err := writeBody(w, item.Content); err != nil {
			return err
		}
	}
	sessionID := routeID(invocation, 0, item.SessionID)
	command := copyableCommand(invocation.Route.ChannelID, []string{"--subsession", quoteArg(item.ID)},
		word("session"), idPart(sessionID), word("message"))
	_, err := fmt.Fprintf(w, "\nView messages: %s\n", escapeText(command))
	return err
}

// renderListFooter writes the total count when known, followed by the next-page command.
func renderListFooter(w io.Writer, invocation route.Invocation, count int, total *int64, pagination channelmodel.Pagination) error {
	if total != nil && count > 0 {
		if _, err := fmt.Fprintf(w, "\nTotal: %d\n", *total); err != nil {
			return err
		}
	}
	return renderNextPages(w, invocation, pagination)
}

// renderNextPages writes a next-page command only when has_more is true, retaining the original path, flags, and actual cursor.
func renderNextPages(w io.Writer, invocation route.Invocation, pagination channelmodel.Pagination) error {
	if pagination.HasMoreBefore && pagination.BeforeCursor != "" {
		if _, err := fmt.Fprintf(w, "\nNext page: %s\n", escapeText(nextPageCommand(invocation, "before", pagination.BeforeCursor))); err != nil {
			return err
		}
	}
	if pagination.HasMoreAfter && pagination.AfterCursor != "" {
		if _, err := fmt.Fprintf(w, "\nNext page: %s\n", escapeText(nextPageCommand(invocation, "after", pagination.AfterCursor))); err != nil {
			return err
		}
	}
	return nil
}

// nextPageCommand reconstructs a directly pasteable list command using actual IDs and the original filters.
// The top-level Channel list takes no ID; other Channel paths start with the Channel ID.
// Flags precede -- so even IDs that look like flags or actions are parsed as path arguments.
func nextPageCommand(inv route.Invocation, direction, cursor string) string {
	path := []string{"morning"}
	firstID := -1
	addID := func(id string) {
		if firstID < 0 {
			firstID = len(path)
		}
		path = append(path, shellQuote(id))
	}
	if inv.Route.Scope == route.ScopeChannel {
		path = append(path, "channel")
		if inv.Route.ChannelID != "" {
			addID(inv.Route.ChannelID)
		}
	}
	ids := inv.Route.IDs
	hasID := func(index int) bool { return index < len(ids) }
	switch inv.Route.Resource {
	case route.ResourceChannel:
	case route.ResourceSession:
		path = append(path, "session")
		if !inv.Route.List && hasID(0) {
			addID(ids[0])
		}
	case route.ResourceMessage:
		path = append(path, "session")
		if hasID(0) {
			addID(ids[0])
		}
		path = append(path, "message")
		if !inv.Route.List && hasID(1) {
			addID(ids[1])
		}
	case route.ResourceSubmessage:
		path = append(path, "session")
		if hasID(0) {
			addID(ids[0])
		}
		path = append(path, "message")
		if hasID(1) {
			addID(ids[1])
		}
		path = append(path, "submessage")
	case route.ResourceSubsession:
		path = append(path, "session")
		if hasID(0) {
			addID(ids[0])
		}
		path = append(path, "subsession")
		if hasID(1) {
			addID(ids[1])
		}
	case route.ResourceContact:
		path = append(path, "contact")
		if hasID(0) {
			addID(ids[0])
		}
	case route.ResourceGroup:
		path = append(path, "group")
		if hasID(0) {
			addID(ids[0])
		}
	case route.ResourceMember:
		path = append(path, "group")
		if hasID(0) {
			addID(ids[0])
		}
		path = append(path, "member")
	case route.ResourceTool:
		path = append(path, "tool")
		if hasID(0) {
			addID(ids[0])
		}
	}
	var flags []string
	if inv.Query.Limit > 0 {
		flags = append(flags, "--limit", fmt.Sprintf("%d", inv.Query.Limit))
	}
	for _, flag := range []struct {
		name  string
		value *string
	}{
		{"filter", inv.Query.Filter},
		{"subsession", inv.Query.Subsession},
		{"sender", inv.Query.Sender},
		{"start", inv.Query.Start},
		{"end", inv.Query.End},
		{"type", inv.Query.Type},
		{"keyword", inv.Query.Keyword},
	} {
		if flag.value != nil {
			flags = append(flags, "--"+flag.name, shellQuote(*flag.value))
		}
	}
	flags = append(flags, "--"+direction, shellQuote(cursor))
	parts := make([]string, 0, len(path)+len(flags)+1)
	if firstID < 0 {
		parts = append(parts, path...)
		return strings.Join(append(parts, flags...), " ")
	}
	parts = append(parts, path[:firstID]...)
	parts = append(parts, flags...)
	parts = append(parts, "--")
	parts = append(parts, path[firstID:]...)
	return strings.Join(parts, " ")
}

// cmdPart is one segment of a suggested command: a path word or an ID.
type cmdPart struct {
	text string
	id   bool
}

func word(text string) cmdPart   { return cmdPart{text: text} }
func idPart(text string) cmdPart { return cmdPart{text: text, id: true} }

// copyableCommand builds a suggested command. IDs containing only plain characters are joined directly; otherwise, as in nextPageCommand,
// all IDs are quoted, flags precede `--`, and path IDs follow it.
func copyableCommand(channelID string, flags []string, parts ...cmdPart) string {
	all := make([]cmdPart, 0, len(parts)+2)
	if channelID != "" {
		all = append(all, word("channel"), idPart(channelID))
	}
	all = append(all, parts...)
	dash := false
	for _, part := range all {
		if part.id && !plainArg(part.text) {
			dash = true
		}
	}
	out := []string{"morning"}
	if !dash {
		for _, part := range all {
			out = append(out, part.text)
		}
		return strings.Join(append(out, flags...), " ")
	}
	first := len(all)
	for i, part := range all {
		if part.id {
			first = i
			break
		}
	}
	for _, part := range all[:first] {
		out = append(out, part.text)
	}
	out = append(out, flags...)
	out = append(out, "--")
	for _, part := range all[first:] {
		text := part.text
		if part.id {
			text = shellQuote(text)
		}
		out = append(out, text)
	}
	return strings.Join(out, " ")
}

// reservedWords holds names treated as words by the path parser; as IDs, they must follow `--`.
var reservedWords = map[string]bool{
	"session": true, "message": true, "submessage": true, "subsession": true, "channel": true,
	"contact": true, "group": true, "member": true, "tool": true, "create": true, "send": true,
	"cancel": true, "status": true, "start": true, "stop": true, "help": true,
}

// plainArg reports whether a value can appear on the command line without quotes or `--`.
func plainArg(value string) bool {
	if value == "" || value[0] == '-' || reservedWords[value] {
		return false
	}
	for _, r := range value {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '.', r == '_', r == '-', r == ':', r == '@', r == '+', r == '=':
		default:
			return false
		}
	}
	return true
}

// quoteArg quotes flag values only when needed.
func quoteArg(value string) string {
	if plainArg(value) {
		return value
	}
	return shellQuote(value)
}

// routeID prefers the route's ID, falling back to the record's own field when absent.
func routeID(invocation route.Invocation, index int, fallback string) string {
	if index < len(invocation.Route.IDs) && invocation.Route.IDs[index] != "" {
		return invocation.Route.IDs[index]
	}
	return fallback
}

// shellQuote makes IDs and flag values containing spaces, quotes, or control characters safe to copy into a shell.
func shellQuote(value string) string {
	if value == "" {
		return "''"
	}
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

// localTime converts an RFC3339 string to local time in "2006-01-02 15:04:05" format, returning it unchanged on parse failure.
func localTime(s string) string {
	if s == "" {
		return ""
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return s
	}
	return t.Local().Format(dateTimeLayout)
}

// sessionInfo is a display subset of Session.payload, not an additional persistence contract.
type sessionInfo struct {
	Agent           string `json:"agent"`
	NativeSessionID string `json:"nativeSessionID"`
	CWD             string `json:"cwd"`
	Title           string `json:"title"`
	CreatedAt       string `json:"createdAt"`
	UpdatedAt       string `json:"updatedAt"`
	ParentSession   string `json:"parentSession"`
	Fork            bool   `json:"fork"`
	// UnreadCount is an optional unread count from an IM Channel; nil means absent.
	UnreadCount *int64 `json:"unreadCount"`
}

func sessionInfoFromPayload(raw []byte) sessionInfo {
	var info sessionInfo
	if len(raw) == 0 {
		return info
	}
	if err := json.Unmarshal(raw, &info); err != nil {
		return sessionInfo{}
	}
	return info
}
