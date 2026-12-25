// Package uri formats, parses, and validates canonical morning:// resource URIs.
package uri

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"unicode"

	base "github.com/vibeidle/morning/internal/base/model"
)

// MessageResourceTemplate is the RFC 6570 URI template for Morning message resources.
const MessageResourceTemplate = "morning://channels/{channelId}/sessions/{sessionId}/messages/{messageId}"

// ErrInvalidURI reports a malformed or syntactically invalid morning:// URI.
var ErrInvalidURI = errors.New("invalid morning URI")

// RowRef holds the decoded table node and row identifiers of a row resource URI.
type RowRef struct {
	NodeID base.WorkspaceNodeID
	RowID  base.WorkspaceRowID
}

// IdentityRef holds the decoded Channel, kind ("contact" or "group"), and source identifiers of an identity resource URI.
type IdentityRef struct {
	ChannelID string
	Kind      string
	SourceID  string
}

// SessionRef holds the decoded Channel and session identifiers of a session resource URI.
type SessionRef struct {
	ChannelID string
	SessionID string
}

// MessageRef holds the decoded Channel, session, and message identifiers of a message resource URI.
type MessageRef struct {
	ChannelID string
	SessionID string
	MessageID string
}

// FormatFileURI builds the canonical morning://files/{nodeId} URI.
func FormatFileURI(nodeID base.WorkspaceNodeID) string {
	return "morning://files/" + escapeURIComponent(string(nodeID))
}

// FormatRowURI builds the canonical morning://tables/{nodeId}/rows/{rowId} URI.
func FormatRowURI(nodeID base.WorkspaceNodeID, rowID base.WorkspaceRowID) string {
	return "morning://tables/" + escapeURIComponent(string(nodeID)) +
		"/rows/" + escapeURIComponent(string(rowID))
}

// FormatIdentityURI builds the canonical morning://channels/{channelId}/(contacts|groups)/{sourceId} URI.
// kind must be "contact" or "group".
func FormatIdentityURI(channelID, kind, sourceID string) string {
	var segment string
	switch kind {
	case "contact":
		segment = "contacts"
	case "group":
		segment = "groups"
	default:
		return ""
	}
	return "morning://channels/" + escapeURIComponent(channelID) +
		"/" + segment + "/" + escapeURIComponent(sourceID)
}

// FormatSessionURI builds the canonical morning:// session URI with each component RFC 6570 percent-encoded.
func FormatSessionURI(channelID, sessionID string) string {
	return "morning://channels/" + escapeURIComponent(channelID) +
		"/sessions/" + escapeURIComponent(sessionID)
}

// FormatMessageURI builds the canonical morning:// message URI with each component RFC 6570 percent-encoded.
func FormatMessageURI(channelID, sessionID, messageID string) string {
	return "morning://channels/" + escapeURIComponent(channelID) +
		"/sessions/" + escapeURIComponent(sessionID) +
		"/messages/" + escapeURIComponent(messageID)
}

// ParseFileURI strictly validates a morning://files/{nodeId} URI.
func ParseFileURI(raw string) (base.WorkspaceNodeID, error) {
	parts, err := parseMorningParts(raw, "files", "URI must use morning://files/{nodeId}")
	if err != nil {
		return "", err
	}
	if len(parts) != 1 {
		return "", fmt.Errorf("%w: URI must have the exact form morning://files/{nodeId}", ErrInvalidURI)
	}
	id, ok := decodeResourceSegment(parts[0], false)
	if !ok || base.WorkspaceNodeID(id).Validate() != nil {
		return "", fmt.Errorf("%w: invalid nodeId segment in file URI", ErrInvalidURI)
	}
	return base.WorkspaceNodeID(id), nil
}

// ParseRowURI strictly validates a morning://tables/{nodeId}/rows/{rowId} URI.
func ParseRowURI(raw string) (RowRef, error) {
	parts, err := parseMorningParts(raw, "tables", "URI must use morning://tables/{nodeId}/rows/{rowId}")
	if err != nil {
		return RowRef{}, err
	}
	if len(parts) != 3 || parts[1] != "rows" {
		return RowRef{}, fmt.Errorf("%w: URI must have the exact form morning://tables/{nodeId}/rows/{rowId}", ErrInvalidURI)
	}
	nodeID, ok := decodeResourceSegment(parts[0], false)
	if !ok || base.WorkspaceNodeID(nodeID).Validate() != nil {
		return RowRef{}, fmt.Errorf("%w: invalid nodeId segment in row URI", ErrInvalidURI)
	}
	rowID, ok := decodeResourceSegment(parts[2], false)
	if !ok || base.WorkspaceRowID(rowID).Validate() != nil {
		return RowRef{}, fmt.Errorf("%w: invalid rowId segment in row URI", ErrInvalidURI)
	}
	return RowRef{NodeID: base.WorkspaceNodeID(nodeID), RowID: base.WorkspaceRowID(rowID)}, nil
}

// ParseIdentityURI strictly validates a morning://channels/{channelId}/(contacts|groups)/{sourceId} URI.
// channelID rejects encoded slashes while sourceID permits encoded slashes (matching session IDs).
func ParseIdentityURI(raw string) (IdentityRef, error) {
	parts, err := parseMorningParts(raw, "channels", "URI must use morning://channels/{channelId}/(contacts|groups)/{sourceId}")
	if err != nil {
		return IdentityRef{}, err
	}
	if len(parts) != 3 {
		return IdentityRef{}, fmt.Errorf("%w: URI must have the exact form morning://channels/{channelId}/(contacts|groups)/{sourceId}", ErrInvalidURI)
	}
	var kind string
	switch parts[1] {
	case "contacts":
		kind = "contact"
	case "groups":
		kind = "group"
	default:
		return IdentityRef{}, fmt.Errorf("%w: identity URI segment must be contacts or groups", ErrInvalidURI)
	}
	channelID, ok := decodeResourceSegment(parts[0], false)
	if !ok {
		return IdentityRef{}, fmt.Errorf("%w: invalid channelId segment in identity URI", ErrInvalidURI)
	}
	sourceID, ok := decodeResourceSegment(parts[2], true)
	if !ok {
		return IdentityRef{}, fmt.Errorf("%w: invalid sourceId segment in identity URI", ErrInvalidURI)
	}
	return IdentityRef{ChannelID: channelID, Kind: kind, SourceID: sourceID}, nil
}

// NormalizeIdentityURI parses raw and returns its canonical percent-encoded URI string along with the parsed components.
func NormalizeIdentityURI(raw string) (string, IdentityRef, error) {
	ref, err := ParseIdentityURI(raw)
	if err != nil {
		return "", IdentityRef{}, err
	}
	return FormatIdentityURI(ref.ChannelID, ref.Kind, ref.SourceID), ref, nil
}

// ParseSessionURI strictly validates a morning://channels/{channelId}/sessions/{sessionId} URI.
func ParseSessionURI(raw string) (SessionRef, error) {
	parts, err := parseMorningParts(raw, "channels", "URI must use morning://channels/{channelId}/sessions/{sessionId}")
	if err != nil {
		return SessionRef{}, err
	}
	if len(parts) != 3 || parts[1] != "sessions" {
		return SessionRef{}, fmt.Errorf("%w: URI must have the exact form morning://channels/{channelId}/sessions/{sessionId}", ErrInvalidURI)
	}
	channelID, ok := decodeResourceSegment(parts[0], false)
	if !ok {
		return SessionRef{}, fmt.Errorf("%w: invalid channelId segment in session URI", ErrInvalidURI)
	}
	sessionID, ok := decodeResourceSegment(parts[2], true)
	if !ok {
		return SessionRef{}, fmt.Errorf("%w: invalid sessionId segment in session URI", ErrInvalidURI)
	}
	return SessionRef{ChannelID: channelID, SessionID: sessionID}, nil
}

// ParseMessageURI strictly validates a morning://channels/{channelId}/sessions/{sessionId}/messages/{messageId} URI.
func ParseMessageURI(raw string) (MessageRef, error) {
	parts, err := parseMorningParts(raw, "channels", "URI must use morning://channels/{channelId}/sessions/{sessionId}/messages/{messageId}")
	if err != nil {
		return MessageRef{}, err
	}
	if len(parts) != 5 || parts[1] != "sessions" || parts[3] != "messages" {
		return MessageRef{}, fmt.Errorf("%w: URI must have the exact form morning://channels/{channelId}/sessions/{sessionId}/messages/{messageId}", ErrInvalidURI)
	}
	channelID, ok := decodeResourceSegment(parts[0], false)
	if !ok {
		return MessageRef{}, fmt.Errorf("%w: invalid channelId segment in message URI", ErrInvalidURI)
	}
	sessionID, ok := decodeResourceSegment(parts[2], true)
	if !ok {
		return MessageRef{}, fmt.Errorf("%w: invalid sessionId segment in message URI", ErrInvalidURI)
	}
	messageID, ok := decodeResourceSegment(parts[4], true)
	if !ok {
		return MessageRef{}, fmt.Errorf("%w: invalid messageId segment in message URI", ErrInvalidURI)
	}
	return MessageRef{ChannelID: channelID, SessionID: sessionID, MessageID: messageID}, nil
}

// ValidateFileURI checks whether raw is a valid file-ref URI.
func ValidateFileURI(raw string) error {
	_, err := ParseFileURI(raw)
	return err
}

// ValidateRowURI checks whether raw is a valid row-ref URI.
func ValidateRowURI(raw string) error {
	_, err := ParseRowURI(raw)
	return err
}

// ValidateIdentityURI checks whether raw is a valid identity-ref URI.
func ValidateIdentityURI(raw string) error {
	_, err := ParseIdentityURI(raw)
	return err
}

// ValidateSessionURI checks whether raw is a valid session-ref URI.
func ValidateSessionURI(raw string) error {
	_, err := ParseSessionURI(raw)
	return err
}

// ValidateMessageURI checks whether raw is a valid message-ref URI.
func ValidateMessageURI(raw string) error {
	_, err := ParseMessageURI(raw)
	return err
}

// ValidateFormat checks whether raw matches one of the 5 canonical morning reference formats.
func ValidateFormat(format, raw string) error {
	switch format {
	case "file-ref":
		return ValidateFileURI(raw)
	case "row-ref":
		return ValidateRowURI(raw)
	case "identity-ref":
		return ValidateIdentityURI(raw)
	case "session-ref":
		return ValidateSessionURI(raw)
	case "message-ref":
		return ValidateMessageURI(raw)
	default:
		return fmt.Errorf("%w: unsupported format %q", ErrInvalidURI, format)
	}
}

func escapeURIComponent(s string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	b.Grow(len(s))
	for i := range len(s) {
		c := s[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '.' || c == '_' || c == '~' {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hex[c>>4])
		b.WriteByte(hex[c&0x0f])
	}
	return b.String()
}

func parseMorningParts(raw, host, shapeMsg string) ([]string, error) {
	if raw == "" || strings.ContainsAny(raw, "?#\\<>\"{}|^`") || strings.IndexFunc(raw, unicode.IsSpace) >= 0 || strings.IndexFunc(raw, unicode.IsControl) >= 0 {
		return nil, fmt.Errorf("%w: URI contains forbidden characters, query, fragment, or whitespace", ErrInvalidURI)
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "morning" || u.Host != host || u.User != nil || u.Opaque != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil, fmt.Errorf("%w: %s", ErrInvalidURI, shapeMsg)
	}
	escaped := u.EscapedPath()
	if !strings.HasPrefix(escaped, "/") {
		return nil, fmt.Errorf("%w: URI path is missing", ErrInvalidURI)
	}
	return strings.Split(strings.TrimPrefix(escaped, "/"), "/"), nil
}

func decodeResourceSegment(raw string, allowEncodedSlash bool) (string, bool) {
	if raw == "" || raw == "." || raw == ".." {
		return "", false
	}
	decoded, err := url.PathUnescape(raw)
	if err != nil || !base.ValidKey(decoded) || strings.IndexFunc(decoded, unicode.IsControl) >= 0 {
		return "", false
	}
	if decoded == "." || decoded == ".." || strings.ContainsRune(decoded, '\\') {
		return "", false
	}
	if !allowEncodedSlash && strings.ContainsRune(decoded, '/') {
		return "", false
	}
	for part := range strings.SplitSeq(decoded, "/") {
		if part == "." || part == ".." {
			return "", false
		}
	}
	return decoded, true
}
