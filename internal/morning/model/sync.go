package model

// SyncDelta is a sync batch converted to morning records, not an HTTP request.
type SyncDelta struct {
	// Seq is the source directory sequence; only the next consecutive version applies, duplicates are idempotent, and gaps or regressions require full recovery.
	Seq int64
	// Contacts contains complete contact information.
	Contacts []Contact
	// Groups contains complete group information; every group in this batch has all its members replaced.
	Groups []Group
	// Members contains complete membership for this batch's groups, associated by GroupID.
	Members []GroupMember
	// RemovedContactIDs contains explicitly deleted source contact IDs.
	RemovedContactIDs []string
	// RemovedGroupIDs contains explicitly deleted source group IDs.
	RemovedGroupIDs []string
	// FullSyncRequired requires snapshot recovery without applying this batch's data.
	FullSyncRequired bool
}
