package model

import (
	"encoding/json/jsontext"
	"time"
)

// ChannelInfo is the mutable account profile returned by channel.info.
type ChannelInfo struct {
	// DisplayName is omitted when the source has no new display name.
	DisplayName *string `json:"displayName,omitzero"`
	// AvatarURL is omitted when the source has no new avatar.
	AvatarURL *string `json:"avatarURL,omitzero"`
	// SelfID is the native sender identity, not the registration account ID.
	SelfID *string `json:"selfID,omitzero"`
	// Icon is omitted when the source has no new icon specification.
	Icon *ChannelIcon `json:"icon,omitempty"`
	// Payload is an optional source extension object.
	Payload jsontext.Value `json:"payload,omitzero"`
}

// ContactGet identifies a native contact.
type ContactGet struct {
	// ContactID is scoped to the registered account.
	ContactID string `json:"contactID"`
}

// GroupGet identifies a native group.
type GroupGet struct {
	// GroupID is scoped to the registered account.
	GroupID string `json:"groupID"`
}

// SessionGet identifies a native session, including session.cancel arguments.
type SessionGet struct {
	// SessionID is scoped to the registered account.
	SessionID string `json:"sessionID"`
}

// SessionCreate supplies optional source-specific session settings.
type SessionCreate struct {
	// Name is the initial display name.
	Name string `json:"name,omitempty"`
	// Options is an optional source-specific object.
	Options jsontext.Value `json:"options,omitempty"`
}

// SessionCanceled reports whether an active reply was canceled.
type SessionCanceled struct {
	// Canceled is false when no reply was running.
	Canceled bool `json:"canceled"`
}

// MessageGet identifies one message within its native session.
type MessageGet struct {
	// SessionID is the parent session.
	SessionID string `json:"sessionID"`
	// MessageID is scoped to SessionID.
	MessageID string `json:"messageID"`
}

// SubmessageQuery pages the ordered blocks of one message.
type SubmessageQuery struct {
	// SessionID is the parent session.
	SessionID string `json:"sessionID"`
	// MessageID is the parent message.
	MessageID string `json:"messageID"`
	// After is an exclusive cursor, mutually exclusive with Before.
	After string `json:"after,omitempty"`
	// Before is an exclusive cursor; END selects the last page.
	Before string `json:"before,omitempty"`
	// Limit defaults to 100 and is at most 500.
	Limit int `json:"limit,omitzero"`
}

// SubmessagePage returns blocks ordered by position.
type SubmessagePage struct {
	// Items is an empty array when there are no blocks.
	Items []Submessage `json:"items"`
	// Pagination contains both continuation directions.
	Pagination Pagination `json:"pagination"`
	// Total is omitted when expensive to calculate.
	Total *int64 `json:"total,omitzero"`
}

// SubsessionGet identifies a native thread within a session.
type SubsessionGet struct {
	// SessionID is the parent session.
	SessionID string `json:"sessionID"`
	// SubsessionID is the native thread ID, not necessarily its anchor ID.
	SubsessionID string `json:"subsessionID"`
}

// Subsession is a thread summary; threads are not session.list items.
type Subsession struct {
	// ID is stable across source restarts.
	ID string `json:"id"`
	// SessionID is the parent session.
	SessionID string `json:"sessionID"`
	// AnchorMessageID identifies the message opening the thread in the root session.
	// It may belong to another thread of the same root session.
	AnchorMessageID string `json:"anchorMessageID"`
	// Name is the source-provided thread name.
	Name string `json:"name"`
	// ReplyCount is authoritative, not an incremental count.
	ReplyCount int `json:"replyCount"`
	// LastReplyTime is zero when unknown.
	LastReplyTime time.Time `json:"lastReplyTime,omitzero"`
	// Content is the latest reply preview.
	Content string `json:"content"`
	// Payload is an optional source extension object.
	Payload jsontext.Value `json:"payload,omitzero"`
}

// SubsessionSummary is one direct child of an anchor message.
// Sources emit them in stable creation order: known CreatedAt ascending,
// unknown timestamps last, ties by ID.
type SubsessionSummary struct {
	// ID identifies the native thread; unique within the anchor array.
	ID string `json:"id"`
	// Name is the source-provided thread name, at most 256 bytes.
	Name string `json:"name"`
	// ReplyCount is the complete source count.
	ReplyCount int `json:"replyCount"`
	// LastReplyTime is zero when unknown.
	LastReplyTime time.Time `json:"lastReplyTime,omitzero"`
	// CreatedAt orders siblings; zero when unknown.
	CreatedAt time.Time `json:"createdAt,omitzero"`
}

// Submessage represents either an inline forwarded item or an on-demand block.
type Submessage struct {
	// ID is required and stable for on-demand blocks; optional inline.
	ID string `json:"id,omitempty"`
	// Position orders on-demand blocks starting at zero; optional inline.
	Position int64 `json:"position"`
	// Step groups blocks from one model response; empty for inline items.
	Step string `json:"step,omitempty"`
	// SenderID may be empty when the source only provides a name.
	SenderID string `json:"senderID,omitempty"`
	// SenderName is a display snapshot.
	SenderName string `json:"senderName,omitempty"`
	// Time is zero when unknown.
	Time time.Time `json:"time,omitzero"`
	// Type is an IM type or text/reasoning/tool/compaction/notice.
	Type string `json:"type"`
	// Status is empty inline, otherwise the current block state.
	Status string `json:"status,omitempty"`
	// Content is standard plain text; tool blocks leave it empty.
	Content string `json:"content"`
	// Media contains this block's attachments.
	Media []Media `json:"media"`
	// Mentions contains this block's mentions.
	Mentions []Mention `json:"mentions"`
	// Data is an optional structured object, such as tool arguments/output.
	Data jsontext.Value `json:"data,omitempty"`
	// Payload contains standard payload keys and source extensions.
	Payload jsontext.Value `json:"payload,omitempty"`
	// Truncated records clipping of content, data, or children.
	Truncated bool `json:"truncated,omitzero"`
	// Submessages is permitted only for inline forwarded items.
	Submessages []Submessage `json:"submessages,omitempty"`
}

// UIManifest is the Channel UI manifest resource payload: an optional built-in view choice and an optional content-addressed custom view.
type UIManifest struct {
	// BuiltinView is "", "conversation" or "agent-turn".
	BuiltinView string `json:"builtinView,omitempty"`
	// UI declares a self-contained single-document HTML view.
	UI *CustomUI `json:"ui,omitempty"`
}

// CustomUIHeaderView selects view-owned header settling in CustomUI.Header.
const CustomUIHeaderView = "view"

// CustomUI references its document and assets by media:// reference and the lowercase hex SHA-256 of their bytes.
// morning rejects bytes that do not match; serve changed bytes under a new digest.
type CustomUI struct {
	// Document is the media:// reference of the HTML document.
	Document string `json:"document"`
	// SHA256 is the lowercase hex SHA-256 of the entry document bytes.
	SHA256 string `json:"sha256"`
	// Bundle enables multi-file bundling of Document and Assets via pluginview.BundleWeb.
	Bundle bool `json:"bundle,omitempty"`
	// BundleSHA256 is the lowercase hex SHA-256 snapshot digest when Bundle is true.
	BundleSHA256 string `json:"bundleSHA256,omitempty"`
	// Bridge is the view bridge version; use 1.
	Bridge int `json:"bridge"`
	// Title is an optional display title.
	Title string `json:"title,omitempty"`
	// Icon is an optional host icon name.
	Icon string `json:"icon,omitempty"`
	// Header controls host reveal timing: "" reveals on ready; "view" waits for first ui.setHeader or fallback.
	Header string `json:"header,omitempty"`
	// Assets names files the view reads through bridge.files.get or bundles when Bundle is true.
	Assets map[string]UIAsset `json:"assets,omitempty"`
	// Capabilities requests worker, WebAssembly, or media device support.
	Capabilities *UICapabilities `json:"capabilities,omitempty"`
}

// UIAsset is a content-addressed media:// file.
type UIAsset struct {
	// Ref is the media:// reference.
	Ref string `json:"ref"`
	// SHA256 is the lowercase hex SHA-256 of the bytes.
	SHA256 string `json:"sha256"`
}

// UICapabilities widens the view's content security policy and iframe permissions.
type UICapabilities struct {
	// Worker allows blob: workers.
	Worker bool `json:"worker,omitempty"`
	// WASM allows WebAssembly compilation.
	WASM bool `json:"wasm,omitempty"`
	// Media maps to iframe camera/microphone permissions policy.
	Media bool `json:"media,omitempty"`
}
