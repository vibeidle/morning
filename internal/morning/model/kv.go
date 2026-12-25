package model

import "time"

// KV store bounds; values are opaque text up to 64 KiB.
const (
	KVMaxValueBytes      = 64 << 10
	KVMaxKeyBytes        = 256
	KVMaxScopeBytes      = 256
	KVListLimit          = 1000
	KVMaxBatchOps        = 200
	KVMaxScopeTotalBytes = 4 << 20
)

// KVListOptions controls prefix and cursor pagination when listing a scope.
type KVListOptions struct {
	Prefix string
	Limit  int
	Cursor string
}

// KVListResult is a paginated slice of KV entries within a scope.
type KVListResult struct {
	Items      []KVEntry
	NextCursor string
	Truncated  bool
}

// KVPatchOp describes one set or delete operation within a batch CAS patch.
type KVPatchOp struct {
	Op               string
	Key              string
	Value            string
	ExpectedRevision int64
}

// KVPatchItemResult reports the independent outcome for one key in a batch CAS patch.
type KVPatchItemResult struct {
	Key      string
	OK       bool
	Version  int64
	Conflict bool
	Current  *KVEntry
	Error    string
}

// KVEntry is one value in the single-table view state store. Revision starts at 1 and increases by one on every write.
type KVEntry struct {
	// Scope is "admin", "plugin:<name>" or "channel:<channelID>"; authorization is decided from it.
	Scope string `json:"scope" gorm:"column:scope;type:text;primaryKey;not null"`
	// Key is unique within Scope.
	Key string `json:"key" gorm:"column:key;type:text;primaryKey;not null"`
	// Value is opaque text of at most KVMaxValueBytes bytes.
	Value string `json:"value" gorm:"column:value;type:text;not null"`
	// Revision is the optimistic concurrency token.
	Revision int64 `json:"revision" gorm:"column:revision;type:bigint;not null"`
	// UpdatedAt is the time of the last write.
	UpdatedAt time.Time `json:"updatedAt" gorm:"column:updated_at;type:time;not null"`
}

// TableName fixes the physical table name.
func (KVEntry) TableName() string { return "kv_store" }
