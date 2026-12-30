package content

// PinnedMessage summarizes one pinned message in a session for the pinned bar.
type PinnedMessage struct {
	MessageID  string `json:"messageID"`
	SenderName string `json:"senderName,omitempty"`
	Type       string `json:"type,omitempty"`
	Content    string `json:"content,omitempty"`
	Time       string `json:"time,omitempty"`
}

// SessionPayload contains optional standard fields serialized into Session.Payload.
type SessionPayload struct {
	// CWD is the working directory for local coding-agent sessions.
	CWD string `json:"cwd,omitempty"`
	// ChatType is direct, group, channel, forum, or bot.
	ChatType    string `json:"chatType,omitempty"`
	Handle      string `json:"handle,omitempty"`
	Description string `json:"description,omitempty"`
	Pinned      bool   `json:"pinned,omitzero"`
	Muted       bool   `json:"muted,omitzero"`
	Archived    bool   `json:"archived,omitzero"`
	// UnreadCount is nil when unknown and distinct from zero.
	UnreadCount *int64 `json:"unreadCount,omitempty"`
	// UnreadMentionsCount is nil when unknown and distinct from zero.
	UnreadMentionsCount *int64 `json:"unreadMentionsCount,omitempty"`
	// LastReadMessageID is preferred over UnreadCount for placing the unread divider.
	LastReadMessageID string `json:"lastReadMessageID,omitempty"`
	// MemberCount is nil when unknown and distinct from zero.
	MemberCount *int64 `json:"memberCount,omitempty"`
	// OnlineCount is nil when unknown and distinct from zero.
	OnlineCount    *int64          `json:"onlineCount,omitempty"`
	Online         bool            `json:"online,omitzero"`
	PinnedMessages []PinnedMessage `json:"pinnedMessages,omitempty"`
	ReadOnlyReason string          `json:"readOnlyReason,omitempty"`
}
