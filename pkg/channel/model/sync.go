package model

// SyncPull requests an optional source rescan before streaming its snapshot.
type SyncPull struct {
	// Refresh does not acknowledge pending deltas or alter platform state.
	Refresh bool `json:"refresh,omitzero"`
}

// SyncHeader starts the full snapshot stream exactly once.
type SyncHeader struct {
	// Seq is the positive snapshot checkpoint.
	Seq int64 `json:"seq"`
}

// SyncTrailer closes the snapshot with verifiable totals.
type SyncTrailer struct {
	// Seq must match the header.
	Seq int64 `json:"seq"`
	// Contacts counts all contact frames; omitted means zero.
	Contacts int `json:"contacts,omitzero"`
	// Groups counts all group frames; omitted means zero.
	Groups int `json:"groups,omitzero"`
	// MemberRefs counts members carried by all group frames.
	MemberRefs int `json:"memberRefs,omitzero"`
}

// SyncStatus is a sync.delta notification, never a transport failure.
type SyncStatus string

const (
	SyncAccepted  SyncStatus = "accepted"
	SyncDuplicate SyncStatus = "duplicate"
	SyncConflict  SyncStatus = "conflict"
	SyncRejected  SyncStatus = "rejected"
)

// SyncDelta replaces complete records; incremental Seq values must be strictly consecutive. FullSyncRequired requests full recovery.
type SyncDelta struct {
	// Seq is the positive sequence number for this delta and must be the acknowledged version plus one; duplicates are acknowledged, while gaps or regressions signal conflict and trigger full recovery.
	Seq int64 `json:"seq"`
	// Contacts lists complete contact records.
	Contacts []Contact `json:"contacts,omitempty"`
	// Groups lists complete group records, including all group members.
	Groups []Group `json:"groups,omitempty"`
	// RemovedContactIDs lists source contact IDs explicitly deleted.
	RemovedContactIDs []string `json:"removedContactIDs,omitempty"`
	// RemovedGroupIDs lists source group IDs explicitly deleted.
	RemovedGroupIDs []string `json:"removedGroupIDs,omitempty"`
	// FullSyncRequired requests full recovery and may omit other data; an already applied positive Seq is acknowledged directly, otherwise conflict is signaled and a full sync is scheduled.
	FullSyncRequired bool `json:"fullSyncRequired,omitzero"`
}
