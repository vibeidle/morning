package store

import "time"

// Kind is the resource category stored with a durable identity in meta.db.
type Kind string

// KindFile identifies a controlled file derived from source media.
const KindFile Kind = "file"

// IdentityKey requests a durable file ID; NativeKey retains raw bytes and need not be valid UTF-8.
type IdentityKey struct {
	Kind       Kind
	Agent      string
	NativeKey  []byte
	NativeText string
	Scope      string
}

// EventBaseline marks an established source event baseline in meta.db; earlier messages enter history without replayed events.
type EventBaseline struct {
	Source        string
	Generation    int64
	EstablishedAt time.Time
}

// EventKind is the event type to publish for one message.
type EventKind uint8

const (
	// EventNone publishes no event.
	EventNone EventKind = iota
	// EventCreated publishes message.created.
	EventCreated
	// EventUpdated publishes message.updated.
	EventUpdated
)

// Diagnostics holds index diagnostic counts from sessions.db, without bodies.
type Diagnostics struct {
	Orphans        int
	ParseFailures  int
	StaleSources   int
	SkippedRecords int
	OrphanReasons  map[string]int
}

// SourceFile is a confirmed source file location and incremental read state in sessions.db.
type SourceFile struct {
	LogicalID      string
	Path           string
	Format         string // 'jsonl' | 'zstd' | 'json' | 'sqlite'
	NativeID       string
	Generation     int64
	Revision       int64
	Identity       string // dev:ino
	Size           int64
	ModifiedNS     int64
	AcceptedOffset int64
	HeadTailHash   []byte
	Fingerprint    string
	SkippedRecords int
	ParseError     string
}

// SourceRef locates content within an original source file or database without storing any body.
type SourceRef struct {
	FileID     string   `json:"fileID"`
	Generation int64    `json:"generation"`
	Offset     int64    `json:"offset,omitzero"`
	Ordinal    int      `json:"ordinal,omitzero"`
	Length     int64    `json:"length,omitzero"`
	NativeID   string   `json:"nativeID,omitempty"`
	Kind       string   `json:"kind,omitempty"`
	Digest     []byte   `json:"digest,omitempty"` // 8 raw digest bytes (M11)
	Role       string   `json:"role"`
	Selector   int      `json:"selector,omitzero"`
	Table      string   `json:"table,omitempty"`
	Keys       []string `json:"keys,omitempty"`
}

// BlockRef is one ordered on-demand block reference stored inside messages.block_refs (strictly zero body).
type BlockRef struct {
	ID         string
	NativeID   string
	Position   int64
	SourceTime time.Time
	Step       string
	Type       string
	Status     string
	SenderID   string
	SenderName string
	Usage      []byte
	Media      []byte
	SourceRefs []SourceRef
}

// MessageRefs is the decoded contents of messages.block_refs: message-level SourceRefs plus ordered BlockRefs.
type MessageRefs struct {
	MessageRefs []SourceRef
	Blocks      []BlockRef
}

// SessionPlaceholder is a lightweight Stage 1 discovery placeholder written with indexing_state='indexing'.
type SessionPlaceholder struct {
	ID              string
	NativeID        string
	CWD             string
	LastMessageTime time.Time
	Payload         []byte
	SourceRefs      []SourceRef
}

// SourceBase records the stored (Generation, Revision) observed for one source file before an incremental continuation (M13).
type SourceBase struct {
	Generation int64
	Revision   int64
}

// SessionWrite is a complete, typed owner-scoped projection produced by a provider for atomic replacement.
type SessionWrite struct {
	OwnerID         string
	NativeID        string
	CWD             string
	IndexingState   string
	LastMessageTime time.Time
	Content         string
	Payload         []byte
	SourceRefs      []SourceRef
	Messages        []MessageWrite
	Subsessions     []SubsessionWrite
	Sources         []SourceFile
	RemovedSources  []string
	AbsorbedOwners  []string
	RemoveOwner     bool
	OldArchive      bool
	// Incremental marks a verified pure-tail continuation where unchanged message rows may be skipped
	// ONLY IF every source file in Sources still matches its expected stored (Generation, Revision) in BaseRevisions.
	Incremental   bool
	BaseRevisions map[string]SourceBase
}

// MessageWrite is one typed message row inside SessionWrite.
// TransientSnapshot carries the full wire JSON in memory for live event emission and is NEVER written to sessions.db.
type MessageWrite struct {
	ID                string
	SubsessionID      string
	SourceTime        time.Time
	SenderID          string
	SenderName        string
	IsSelf            bool
	Type              string
	TextBytes         int64
	Status            string
	ReplyTo           string
	SubmessageCount   int
	ContentVersion    [8]byte
	TurnInfo          []byte
	Media             []byte
	Subsessions       []byte
	SourceRefs        []SourceRef
	Blocks            []BlockRef
	OldArchive        bool
	Orphan            bool
	TransientSnapshot []byte
}

// SubsessionWrite is one typed subagent subsession row inside SessionWrite.
type SubsessionWrite struct {
	ID              string
	NativeID        string
	ParentID        string
	AnchorMessageID string
	Name            string
	ReplyCount      int
	LastReplyTime   time.Time
	Depth           int
	Evidence        string
	OrphanReason    string
	Payload         []byte
	SourceRefs      []SourceRef
}

// MessageDiff reports the pre-commit version state of one message so the event sink can apply the M2 single rule.
type MessageDiff struct {
	OwnerID           string
	MessageID         string
	SourceTime        time.Time
	OldExists         bool
	OldVersion        [8]byte
	NewVersion        [8]byte
	OldArchive        bool
	Orphan            bool
	TransientSnapshot []byte
}

// SessionRow is a read projection from sessions.
type SessionRow struct {
	PK              int64
	Scope           string
	ID              string
	NativeID        string
	CWD             string
	IndexingState   string
	LastMessageTime time.Time
	Content         string
	Payload         []byte
	SourceRefs      []byte
}

// MessageRow is a read projection from messages.
type MessageRow struct {
	SessionPK       int64
	OwnerID         string
	ID              string
	SubsessionID    string
	SourceTime      time.Time
	SenderID        string
	SenderName      string
	IsSelf          bool
	Type            string
	TextBytes       int64
	Status          string
	ReplyTo         string
	SubmessageCount int
	ContentVersion  []byte
	TurnInfo        []byte
	Media           []byte
	Subsessions     []byte
	BlockRefs       []byte
}

// SubsessionRow is a read projection from subsessions.
type SubsessionRow struct {
	SessionPK       int64
	OwnerID         string
	ID              string
	NativeID        string
	ParentID        string
	AnchorMessageID string
	Name            string
	ReplyCount      int
	LastReplyTime   time.Time
	Depth           int
	Evidence        string
	OrphanReason    string
	Payload         []byte
	SourceRefs      []byte
}
