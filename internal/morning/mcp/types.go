package mcp

import "github.com/vibeidle/morning/internal/morningcli/platform"

// Pagination holds Morning's bidirectional cursor pagination metadata.
type Pagination struct {
	HasMoreBefore bool   `json:"has_more_before" jsonschema:"Whether records exist before the first returned item"`
	HasMoreAfter  bool   `json:"has_more_after" jsonschema:"Whether records exist after the last returned item"`
	BeforeCursor  string `json:"before_cursor,omitempty" jsonschema:"Opaque cursor for reading the page before the first returned item"`
	AfterCursor   string `json:"after_cursor,omitempty" jsonschema:"Opaque cursor for reading the page after the last returned item"`
}

// ChannelListInput holds parameters for channel.list.
type ChannelListInput struct {
	Limit  *int   `json:"limit,omitempty" jsonschema:"Maximum number of Channels to return (1-500, default 100)"`
	After  string `json:"after,omitempty" jsonschema:"Opaque cursor to read the page after this position; mutually exclusive with before"`
	Before string `json:"before,omitempty" jsonschema:"Opaque cursor to read the page before this position, or END for the last page; mutually exclusive with after"`
}

// Channel summarizes one Morning Channel visible to the caller.
type Channel struct {
	ID                   string         `json:"id"`
	MorningID            string         `json:"morningID"`
	MorningName          string         `json:"morningName,omitempty"`
	Remote               bool           `json:"remote,omitzero"`
	Type                 string         `json:"type"`
	Name                 string         `json:"name"`
	Alias                string         `json:"alias,omitempty"`
	DisplayName          string         `json:"displayName"`
	AccountID            string         `json:"accountID,omitempty"`
	SelfID               string         `json:"selfID,omitempty"`
	AvatarURL            string         `json:"avatarURL,omitempty"`
	Comment              string         `json:"comment,omitempty"`
	Online               bool           `json:"online"`
	Disabled             bool           `json:"disabled,omitzero"`
	MessageBackupEnabled bool           `json:"messageBackupEnabled"`
	ToolsError           string         `json:"toolsError,omitempty"`
	Payload              map[string]any `json:"payload,omitempty"`
}

// ChannelListOutput is the structured result of channel.list.
type ChannelListOutput struct {
	Items      []Channel  `json:"items"`
	Pagination Pagination `json:"pagination"`
	Total      *int64     `json:"total,omitempty"`
}

// SessionListInput holds parameters for session.list.
type SessionListInput struct {
	ChannelID string         `json:"channelID" jsonschema:"Morning Channel ID returned by channel.list"`
	Filter    map[string]any `json:"filter,omitempty" jsonschema:"Optional source-declared session.list filter object (for example contactID or groupID); requires an online Channel"`
	Limit     *int           `json:"limit,omitempty" jsonschema:"Maximum number of sessions to return (1-500, default 100)"`
	After     string         `json:"after,omitempty" jsonschema:"Opaque cursor to read the page after this position; mutually exclusive with before"`
	Before    string         `json:"before,omitempty" jsonschema:"Opaque cursor to read the page before this position, or END for the last page; mutually exclusive with after"`
}

// Session summarizes one conversation session within a Channel.
type Session struct {
	ID              string         `json:"id"`
	ChannelID       string         `json:"channelID"`
	IndexingState   string         `json:"indexingState,omitempty"`
	Name            string         `json:"name"`
	AvatarURL       string         `json:"avatarURL,omitempty"`
	ContactID       string         `json:"contactID,omitempty"`
	GroupID         string         `json:"groupID,omitempty"`
	LastMessageTime string         `json:"lastMessageTime,omitempty"`
	Content         string         `json:"content"`
	Payload         map[string]any `json:"payload,omitempty"`
}

// SessionListOutput is the structured result of session.list.
type SessionListOutput struct {
	ChannelID  string     `json:"channelID"`
	Items      []Session  `json:"items"`
	Pagination Pagination `json:"pagination"`
	Total      *int64     `json:"total,omitempty"`
	FromBackup bool       `json:"fromBackup,omitzero"`
}

// MessageListInput holds parameters for message.list.
type MessageListInput struct {
	ChannelID    string `json:"channelID" jsonschema:"Morning Channel ID returned by channel.list"`
	SessionID    string `json:"sessionID" jsonschema:"Source session ID returned by session.list"`
	SubsessionID string `json:"subsessionID,omitempty" jsonschema:"Optional subsession ID; omit to read the main timeline"`
	SenderID     string `json:"senderID,omitempty" jsonschema:"Optional exact source sender ID filter"`
	Start        string `json:"start,omitempty" jsonschema:"Optional inclusive lower time bound in RFC3339 or YYYY-MM-DD format"`
	End          string `json:"end,omitempty" jsonschema:"Optional exclusive upper time bound in RFC3339 or YYYY-MM-DD format"`
	Type         string `json:"type,omitempty" jsonschema:"Optional exact standard message type filter (for example text, image, file)"`
	Keyword      string `json:"keyword,omitempty" jsonschema:"Optional case-sensitive literal substring filter for backup reads (offline fallback or source=backup)"`
	Source       string `json:"source,omitempty" jsonschema:"Optional read target; set to backup to query local backup directly even while online"`
	Limit        *int   `json:"limit,omitempty" jsonschema:"Maximum number of messages to return (1-500, default 100)"`
	After        string `json:"after,omitempty" jsonschema:"Opaque cursor to read the page after this position; mutually exclusive with before"`
	Before       string `json:"before,omitempty" jsonschema:"Opaque cursor to read the page before this position, or END for the last page; mutually exclusive with after"`
}

// Media describes one attachment on a message or submessage.
type Media struct {
	URL        string `json:"url"`
	Type       string `json:"type"`
	Name       string `json:"name,omitempty"`
	MIMEType   string `json:"mimeType,omitempty"`
	Size       int64  `json:"size,omitzero"`
	Width      int    `json:"width,omitzero"`
	Height     int    `json:"height,omitzero"`
	DurationMs int64  `json:"durationMs,omitzero"`
	Thumbnail  string `json:"thumbnail,omitempty"`
}

// Mention describes one explicit mention on a message or submessage.
type Mention struct {
	ContactID string `json:"contactID,omitempty"`
	Name      string `json:"name,omitempty"`
	IsSelf    bool   `json:"isSelf,omitzero"`
	All       bool   `json:"all,omitzero"`
}

// SubsessionSummary summarizes a direct child thread anchored on a message.
type SubsessionSummary struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	ReplyCount    int    `json:"replyCount"`
	LastReplyTime string `json:"lastReplyTime,omitempty"`
	CreatedAt     string `json:"createdAt,omitempty"`
}

// Submessage represents an inline forwarded item or on-demand content block.
type Submessage struct {
	ID          string           `json:"id,omitempty"`
	Position    int64            `json:"position,omitzero"`
	Step        string           `json:"step,omitempty"`
	SenderID    string           `json:"senderID,omitempty"`
	SenderName  string           `json:"senderName,omitempty"`
	Time        string           `json:"time,omitempty"`
	Type        string           `json:"type"`
	Status      string           `json:"status,omitempty"`
	Content     string           `json:"content"`
	Media       []Media          `json:"media"`
	Mentions    []Mention        `json:"mentions"`
	Data        map[string]any   `json:"data,omitempty"`
	Payload     map[string]any   `json:"payload,omitempty"`
	Truncated   bool             `json:"truncated,omitzero"`
	Submessages []map[string]any `json:"submessages,omitempty"`
}

// Message is one source message record with its canonical Morning resource URI.
type Message struct {
	URI             string              `json:"uri"`
	ID              string              `json:"id"`
	ChannelID       string              `json:"channelID"`
	SessionID       string              `json:"sessionID"`
	SessionName     string              `json:"sessionName,omitempty"`
	SenderID        string              `json:"senderID,omitempty"`
	SenderName      string              `json:"senderName,omitempty"`
	IsSelf          bool                `json:"isSelf"`
	IsMentionSelf   bool                `json:"isMentionSelf"`
	Time            string              `json:"time,omitempty"`
	Type            string              `json:"type"`
	Content         string              `json:"content"`
	ReplyTo         string              `json:"replyTo,omitempty"`
	Status          string              `json:"status,omitempty"`
	SubsessionID    string              `json:"subsessionID,omitempty"`
	Subsessions     []SubsessionSummary `json:"subsessions,omitempty"`
	SubmessageCount int                 `json:"submessageCount,omitzero"`
	Submessages     []Submessage        `json:"submessages,omitempty"`
	Media           []Media             `json:"media"`
	Mentions        []Mention           `json:"mentions"`
	Payload         map[string]any      `json:"payload,omitempty"`
}

// MessageListOutput is the structured result of message.list.
type MessageListOutput struct {
	ChannelID  string     `json:"channelID"`
	SessionID  string     `json:"sessionID"`
	Items      []Message  `json:"items"`
	Pagination Pagination `json:"pagination"`
	Total      *int64     `json:"total,omitempty"`
	FromBackup bool       `json:"fromBackup,omitzero"`
}

// MessageGetInput holds parameters for message.get.
type MessageGetInput struct {
	ChannelID string `json:"channelID" jsonschema:"Morning Channel ID"`
	SessionID string `json:"sessionID" jsonschema:"Source session ID within the Channel"`
	MessageID string `json:"messageID" jsonschema:"Source message ID within the session"`
}

// MessageGetOutput is the structured result of message.get and resources/read.
type MessageGetOutput struct {
	Message    Message `json:"message"`
	FromBackup bool    `json:"fromBackup,omitzero"`
}

// SearchInput holds parameters for search backed by POST /api/v1/workspace/search.
type SearchInput struct {
	Query  string   `json:"query" jsonschema:"Plain lexical search text (1-32 analyzed terms, max 4096 characters); punctuation is treated as data"`
	Kinds  []string `json:"kinds,omitempty" jsonschema:"Optional category filter: subset of document, row, table, catalog, plugin"`
	Path   string   `json:"path,omitempty" jsonschema:"Optional workspace path prefix limiting results to that node or its descendants"`
	After  string   `json:"after,omitempty" jsonschema:"Opaque cursor to continue forward under unchanged query and corpus; mutually exclusive with before"`
	Before string   `json:"before,omitempty" jsonschema:"Opaque cursor to continue backward, or END for the last page; mutually exclusive with after"`
	Limit  *int     `json:"limit,omitempty" jsonschema:"Maximum number of items to return (1-500, default 100, subject to the 256 KiB result budget)"`
}

// SearchHit locates one matching field or indexed fragment in a workspace search item.
type SearchHit struct {
	Field   string   `json:"field"`
	FieldID string   `json:"fieldID,omitempty"`
	Terms   []string `json:"terms"`
	Snippet string   `json:"snippet"`
}

// SearchItem previews one matched Morning Workspace object.
type SearchItem struct {
	Kind      string      `json:"kind"`
	Title     string      `json:"title"`
	Path      string      `json:"path,omitempty"`
	RowID     string      `json:"rowID,omitempty"`
	Reference string      `json:"reference"`
	Hits      []SearchHit `json:"hits"`
}

// SearchOutput is the structured result of search.
type SearchOutput struct {
	Items      []SearchItem `json:"items"`
	Pagination Pagination   `json:"pagination"`
}

// DirectorySearchInput holds parameters for directory.search backed by GET /api/v1/directory.
type DirectorySearchInput struct {
	Kind           string `json:"kind,omitempty" jsonschema:"Optional entry kind filter: contact or group"`
	ChannelID      string `json:"channelID,omitempty" jsonschema:"Optional Morning Channel ID filter"`
	Keyword        string `json:"keyword,omitempty" jsonschema:"Optional literal case-insensitive substring matching directory names and remarks (and identity notes for administrators)"`
	IncludeMembers *bool  `json:"includeMembers,omitempty" jsonschema:"Optional flag to include zero-value non-contact group members when keyword is empty"`
	Recorded       *bool  `json:"recorded,omitempty" jsonschema:"Optional filter to entries with persisted value (note, Library references, or direct sessions)"`
	After          string `json:"after,omitempty" jsonschema:"Opaque cursor to read the page after this position; mutually exclusive with before"`
	Before         string `json:"before,omitempty" jsonschema:"Opaque cursor to read the page before this position, or END for the last page; mutually exclusive with after"`
	Limit          *int   `json:"limit,omitempty" jsonschema:"Maximum number of items to return (1-500, default 100)"`
}

// DirectoryItem summarizes one deduplicated person or group entry from GET /api/v1/directory.
type DirectoryItem struct {
	IdentityURI    string `json:"identityURI"`
	ChannelID      string `json:"channelID"`
	ChannelType    string `json:"channelType"`
	Kind           string `json:"kind"`
	SourceID       string `json:"sourceID"`
	Name           string `json:"name"`
	Remark         string `json:"remark,omitempty"`
	AvatarURL      string `json:"avatarURL,omitempty"`
	Summary        string `json:"summary,omitempty"`
	NotePreview    string `json:"notePreview,omitempty"`
	RefCount       int64  `json:"refCount"`
	LastActivityAt string `json:"lastActivityAt,omitempty"`
	Orphaned       bool   `json:"orphaned,omitzero"`
}

// DirectoryExcludedChannel discloses an authorized remote Channel omitted from local directory scanning.
type DirectoryExcludedChannel struct {
	ChannelID string `json:"channelID"`
	Reason    string `json:"reason"`
}

// DirectoryCoverage reports directory scan blind spots.
type DirectoryCoverage struct {
	ExcludedChannels []DirectoryExcludedChannel `json:"excludedChannels"`
}

// DirectorySearchOutput is the structured result of directory.search.
type DirectorySearchOutput struct {
	Items      []DirectoryItem   `json:"items"`
	Pagination Pagination        `json:"pagination"`
	Coverage   DirectoryCoverage `json:"coverage"`
}

// MessageSearchCursorInput locks single-source message search continuation to one Channel and mode.
type MessageSearchCursorInput struct {
	ChannelID string `json:"channelID" jsonschema:"Morning Channel ID to continue paging"`
	Mode      string `json:"mode" jsonschema:"Locked source mode from the previous page: live or backup"`
	After     string `json:"after" jsonschema:"Opaque afterCursor returned in groups[].pagination.afterCursor"`
}

// MessageSearchInput holds parameters for message.search backed by POST /api/v1/messages/search.
type MessageSearchInput struct {
	Keyword      string                    `json:"keyword" jsonschema:"Required case-sensitive literal substring (1-4096 characters)"`
	ChannelIDs   []string                  `json:"channelIDs,omitempty" jsonschema:"Optional list of Morning Channel IDs to restrict search"`
	SessionID    string                    `json:"sessionID,omitempty" jsonschema:"Optional source session ID filter"`
	SubsessionID string                    `json:"subsessionID,omitempty" jsonschema:"Optional subsession ID filter; requires a single channelID and sessionID"`
	SenderID     string                    `json:"senderID,omitempty" jsonschema:"Optional exact source sender ID filter"`
	Start        string                    `json:"start,omitempty" jsonschema:"Optional inclusive lower time bound in RFC3339 or YYYY-MM-DD format"`
	End          string                    `json:"end,omitempty" jsonschema:"Optional exclusive upper time bound in RFC3339 or YYYY-MM-DD format"`
	Type         string                    `json:"type,omitempty" jsonschema:"Optional exact standard message type filter"`
	Source       string                    `json:"source,omitempty" jsonschema:"Optional source mode: auto (default), live, or backup"`
	Limit        *int                      `json:"limit,omitempty" jsonschema:"Maximum number of items per Channel group (1-100, default 20)"`
	Cursor       *MessageSearchCursorInput `json:"cursor,omitempty" jsonschema:"Optional single-source continuation cursor locking channelID and mode"`
}

// MessageSearchPagination reports forward continuation state for one Channel group.
type MessageSearchPagination struct {
	AfterCursor string `json:"afterCursor,omitempty"`
	HasMore     bool   `json:"hasMore"`
}

// MessageSearchGroup holds matching messages from one Channel without cross-source score blending.
type MessageSearchGroup struct {
	ChannelID      string                  `json:"channelID"`
	Mode           string                  `json:"mode"`
	MatchSemantics string                  `json:"matchSemantics"`
	BackupAsOf     string                  `json:"backupAsOf,omitempty"`
	DegradedFrom   string                  `json:"degradedFrom,omitempty"`
	Items          []Message               `json:"items"`
	Pagination     MessageSearchPagination `json:"pagination"`
}

// UnsearchedChannel discloses an authorized Channel that could not be searched.
type UnsearchedChannel struct {
	ChannelID string `json:"channelID"`
	Reason    string `json:"reason"`
	Error     string `json:"error,omitempty"`
}

// MessageSearchCoverage discloses searched Channels and blind spots.
type MessageSearchCoverage struct {
	LiveSearchedChannels   []string            `json:"liveSearchedChannels"`
	BackupSearchedChannels []string            `json:"backupSearchedChannels"`
	UnsearchedChannels     []UnsearchedChannel `json:"unsearchedChannels"`
}

// MessageSearchOutput is the structured result of message.search.
type MessageSearchOutput struct {
	Groups   []MessageSearchGroup  `json:"groups"`
	Coverage MessageSearchCoverage `json:"coverage"`
}

// WorkspaceLink describes one link inside a Library document.
type WorkspaceLink struct {
	Input     string `json:"input"`
	Path      string `json:"path,omitempty"`
	Reference string `json:"reference,omitempty"`
	State     string `json:"state"`
}

// TableFieldHeader identifies one projected column in table.query results.
type TableFieldHeader = platform.WorkspaceTableFieldHeader

// WorkspaceRefs is the top-level deduplicated reference dictionary shared across doc.read and table.query.
type WorkspaceRefs = platform.WorkspaceRefs

// DocReadInput holds parameters for doc.read.
type DocReadInput struct {
	Path   string `json:"path,omitempty" jsonschema:"Absolute Library path (e.g. /collections/Slack/Engineering/ANALYZE); mutually exclusive with nodeID"`
	NodeID string `json:"nodeID,omitempty" jsonschema:"Stable Library node ID; mutually exclusive with path"`
}

// DocReadOutput is the structured result of doc.read.
type DocReadOutput struct {
	ID      string          `json:"id"`
	Path    string          `json:"path"`
	Kind    string          `json:"kind"`
	ETag    string          `json:"etag"`
	Content *string         `json:"content,omitempty"`
	Links   []WorkspaceLink `json:"links"`
	Refs    *WorkspaceRefs  `json:"refs,omitempty"`
}

// TableListInput holds parameters for table.list.
type TableListInput struct {
	Path      string `json:"path,omitempty" jsonschema:"Optional Library directory prefix (default /)"`
	Recursive *bool  `json:"recursive,omitempty" jsonschema:"Traverse nested Library directories (default true)"`
	Limit     *int   `json:"limit,omitempty" jsonschema:"Maximum number of tables to return (1-100, default 100)"`
}

// TableSummary describes one Library table discovered by table.list.
type TableSummary struct {
	ID   string `json:"id"`
	Path string `json:"path"`
	Name string `json:"name"`
	ETag string `json:"etag"`
}

// TableListOutput is the structured result of table.list.
type TableListOutput struct {
	Items     []TableSummary `json:"items"`
	Truncated bool           `json:"truncated,omitempty"`
}

// TableQueryInput holds parameters for table.query.
type TableQueryInput struct {
	Table  string           `json:"table" jsonschema:"Table node ID or absolute Library path (e.g. /collections/Slack/Engineering/Feedback)"`
	Fields []string         `json:"fields,omitempty" jsonschema:"Optional field IDs or names to return"`
	Filter map[string]any   `json:"filter,omitempty" jsonschema:"Optional Morning table filter object"`
	Sort   []map[string]any `json:"sort,omitempty" jsonschema:"Optional sort directives"`
	View   string           `json:"view,omitempty" jsonschema:"Optional view ID"`
	Keys   string           `json:"keys,omitempty" jsonschema:"Value map keys: name (default) or id"`
	Refs   *bool            `json:"refs,omitempty" jsonschema:"Include deduplicated top-level refs dictionary (default true)"`
	Limit  *int             `json:"limit,omitempty" jsonschema:"Maximum number of rows to return (1-500, default 100)"`
	After  string           `json:"after,omitempty" jsonschema:"Opaque cursor to read the page after this position; mutually exclusive with before"`
	Before string           `json:"before,omitempty" jsonschema:"Opaque cursor to read the page before this position, or END for the last page; mutually exclusive with after"`
}

// TableRow is one row returned by table.query.
type TableRow = platform.WorkspaceTableRow

// TableQueryOutput is the structured result of table.query.
type TableQueryOutput struct {
	TableID        string             `json:"tableID"`
	Path           string             `json:"path,omitempty"`
	DefinitionETag string             `json:"definitionETag"`
	ViewID         string             `json:"viewID,omitempty"`
	ViewETag       string             `json:"viewETag,omitempty"`
	Fields         []TableFieldHeader `json:"fields"`
	Items          []TableRow         `json:"items"`
	Refs           *WorkspaceRefs     `json:"refs,omitempty"`
	Total          *int64             `json:"total,omitempty"`
	Pagination     Pagination         `json:"pagination"`
}
