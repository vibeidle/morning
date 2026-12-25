package http

// SessionRule selects exact source sessions or label-matched sessions within a Channel without name or glob matching.
type SessionRule struct {
	// Self selects Automation trigger echoes on this binding only.
	Self string `json:"self,omitempty" enums:"exclude,include,only"`
	// ChannelID is the required local Channel ID.
	ChannelID string `json:"channelID" binding:"required"`
	// SessionIDs is an exact list of source session IDs; empty means all sessions in the Channel (optionally narrowed by labels).
	SessionIDs []string `json:"sessionIDs"`
	// Labels optionally narrows matched sessions within ChannelID to identities carrying all specified organizational labels.
	Labels []string `json:"labels,omitempty"`
}
