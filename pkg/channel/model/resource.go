package model

const (
	// UIManifestResourceURI is the default resource URI for a Channel's UI manifest.
	UIManifestResourceURI = "ui://manifest"
	// UIManifestMIMEType identifies a Channel UI manifest resource.
	UIManifestMIMEType = "application/vnd.morning.ui-manifest+json"
	// SkillMIMEType identifies a Markdown Skill resource.
	SkillMIMEType = "text/markdown"
	// MetaSHA256Key is the _meta key carrying a lowercase hex SHA-256 digest of resource content.
	MetaSHA256Key = "morning/sha256"
	// MaxChannelSkills is the maximum number of Skills a Channel may declare.
	MaxChannelSkills = 256
	// MaxChannelSkillBytes is the maximum byte length of a single Channel Skill document (256 KiB).
	MaxChannelSkillBytes = 256 << 10
)

// ResourceSpec describes one read-only resource exposed by a Channel.
type ResourceSpec struct {
	URI         string         `json:"uri"`
	Name        string         `json:"name"`
	Title       string         `json:"title,omitempty"`
	Description string         `json:"description,omitempty"`
	MIMEType    string         `json:"mimeType,omitempty"`
	Size        *int64         `json:"size,omitzero"`
	Meta        map[string]any `json:"_meta,omitempty"`
}

// ResourceListResult is one page of declared Channel resources.
type ResourceListResult struct {
	Resources  []ResourceSpec `json:"resources"`
	NextCursor string         `json:"nextCursor,omitempty"`
}

// ResourceContent is one content entry returned by reading a resource URI.
type ResourceContent struct {
	URI      string `json:"uri"`
	MIMEType string `json:"mimeType,omitempty"`
	Text     string `json:"text,omitempty"`
	Blob     string `json:"blob,omitempty"`
}

// ResourceReadResult is the payload returned when reading a Channel resource.
type ResourceReadResult struct {
	Contents []ResourceContent `json:"contents"`
}

// SkillSpec describes a Markdown Skill registered through the Go Channel SDK.
type SkillSpec struct {
	Name        string
	Title       string
	Description string
	Content     string
}
