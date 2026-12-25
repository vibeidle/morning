package http

// SyncResp describes a committed sync round.
type SyncResp struct {
	// Kind is the sync category, always sync.
	Kind string `json:"kind" example:"sync"`

	// GroupID is the source group ID within its Channel.
	GroupID string `json:"groupID,omitempty"`

	// Mode is this sync's mode.
	Mode string `json:"mode"`

	// Complete indicates whether the source declares this batch a complete result.
	Complete bool `json:"complete"`

	// Items is the number of records committed in this round.
	Items int `json:"items"`

	// Removed is the number of records deleted in this round; omitted if not counted, since an unknown count must not be represented as zero.
	Removed *int `json:"removed,omitempty"`
}

// SyncReq requests a full sync, removing absent records after a successful commit.
type SyncReq struct {
	// Refresh indicates whether the source is asked to refresh the full sync.
	Refresh bool `json:"refresh"`
}
