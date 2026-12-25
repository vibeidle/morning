package model

import base "github.com/vibeidle/morning/internal/base/model"

// TableFieldHeader identifies one projected column in RowsPage and ExactResult.
type TableFieldHeader struct {
	ID   base.WorkspaceFieldID `json:"id"`
	Name string                `json:"name"`
	Kind string                `json:"kind"`
}

// WorkspaceRefs is the deduplicated top-level reference dictionary shared across
// table queries, exact row reads, document reads, run primary reports, and POST /api/v1/refs.
// Unauthorized URIs remain morning://redacted/{hmac} in values/content and never appear here.
type WorkspaceRefs struct {
	Identities  map[string]IdentityRefSummary           `json:"identities,omitempty"`
	Sessions    map[string]SessionRefSummary            `json:"sessions,omitempty"`
	Files       map[base.WorkspaceNodeID]FileRefSummary `json:"files,omitempty"`
	Attachments map[base.FileID]AttachmentRefSummary    `json:"attachments,omitempty"`
	Rows        map[base.WorkspaceRowID]RowRefSummary   `json:"rows,omitempty"`
	Options     map[base.WorkspaceOptionID]TableOption  `json:"options,omitempty"`
	Principals  map[string]PrincipalRefSummary          `json:"principals,omitempty"`
}

// Empty reports whether no reference entries are present.
func (r *WorkspaceRefs) Empty() bool {
	return r == nil ||
		(len(r.Identities) == 0 &&
			len(r.Sessions) == 0 &&
			len(r.Files) == 0 &&
			len(r.Attachments) == 0 &&
			len(r.Rows) == 0 &&
			len(r.Options) == 0 &&
			len(r.Principals) == 0)
}

// IdentityRefSummary holds compact identity metadata. HTTP responses include avatarURL so Web/Desktop
// render avatars directly; Agent tools and MCP strip avatarURL via StripRefAvatars to avoid token bloat.
type IdentityRefSummary struct {
	Kind        string         `json:"kind"`
	Name        string         `json:"name"`
	ChannelID   base.ChannelID `json:"channelID"`
	ChannelName string         `json:"channelName,omitempty"`
	SourceID    string         `json:"sourceID"`
	AvatarURL   string         `json:"avatarURL,omitempty"`
}

// StripRefAvatars returns a shallow copy of refs with IdentityRefSummary.AvatarURL cleared
// so Agent tool outputs and MCP responses omit avatar URLs.
func StripRefAvatars(refs *WorkspaceRefs) *WorkspaceRefs {
	if refs == nil || len(refs.Identities) == 0 {
		return refs
	}
	hasAvatar := false
	for _, item := range refs.Identities {
		if item.AvatarURL != "" {
			hasAvatar = true
			break
		}
	}
	if !hasAvatar {
		return refs
	}
	cp := *refs
	cp.Identities = make(map[string]IdentityRefSummary, len(refs.Identities))
	for k, v := range refs.Identities {
		v.AvatarURL = ""
		cp.Identities[k] = v
	}
	return &cp
}

// SessionRefSummary holds compact session metadata shared by session and message references.
type SessionRefSummary struct {
	ChannelID   string `json:"channelID"`
	SessionID   string `json:"sessionID"`
	Name        string `json:"name,omitempty"`
	ChannelName string `json:"channelName,omitempty"`
}

// FileRefSummary holds a resolved workspace node's current path and kind.
// Missing entries indicate broken references.
type FileRefSummary struct {
	Path string `json:"path"`
	Kind string `json:"kind"`
}

// AttachmentRefSummary holds resolved file metadata for an attachment cell.
// Deleted files degrade gracefully to {id, status: "missing", kind: "other", url}.
type AttachmentRefSummary struct {
	ID       base.FileID `json:"id"`
	Name     string      `json:"name,omitempty"`
	Ext      string      `json:"ext,omitempty"`
	MimeType string      `json:"mimeType,omitempty"`
	Size     int64       `json:"size,omitzero"`
	Status   string      `json:"status"`
	Kind     string      `json:"kind"`
	URL      string      `json:"url"`
	ThumbURL string      `json:"thumbUrl,omitempty"`
}

// RowRefSummary holds a resolved relation target row's table and title.
// Missing entries indicate broken references.
type RowRefSummary struct {
	TableID base.WorkspaceNodeID `json:"tableID"`
	Title   string               `json:"title"`
}

// PrincipalRefSummary holds a resolved principal display name.
type PrincipalRefSummary struct {
	Name string `json:"name"`
}
