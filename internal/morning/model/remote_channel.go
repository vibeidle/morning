package model

import (
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
)

// RemoteChannel is an in-memory Channel declaration and its routing attributes.
// Link protocol adapters convert this business value to their own wire fields.
type RemoteChannel struct {
	// Channel contains owner metadata; local aliases, comments and registration credentials are never advertised.
	Channel Channel
	// MorningName is the owning instance name, independent of the next hop.
	MorningName string
	// Degree is the number of links to the owner; local Channels have degree zero.
	Degree int
	// Permission is the set of capabilities held on this route (read=1, write=2).
	Permission uint64
	// OwnerTimestamp is stamped by the owner and preserved by relays, never persisted.
	OwnerTimestamp time.Time
	// Tools is the complete set of tools granted by the link credential.
	Tools []ChannelTool
	// ToolsError is the owner's safe declaration-refresh failure, empty when healthy.
	ToolsError string
	// Online is the owner's current source state; link liveness is checked separately.
	Online bool
	// HasOwnerBackup indicates whether the owning instance has a readable message backup for this Channel.
	HasOwnerBackup bool
	// OwnerOffline is true in catalog offers when the relay knows the Channel but its owner is currently unreachable.
	OwnerOffline bool
	// Visited lists instances this catalog offer has already traversed, used for loop rejection.
	Visited []base.MorningID
	// DirectoryOwnerID, DirectorySyncEpoch, and DirectorySeq advertise the highest locally exportable L1 directory watermark.
	DirectoryOwnerID   base.MorningID
	DirectorySyncEpoch int64
	DirectorySeq       int64
}
