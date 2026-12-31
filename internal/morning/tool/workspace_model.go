package tool

import (
	"time"

	"github.com/vibeidle/morning/internal/morning/model"
)

type workspaceNodeView struct {
	ID          string                  `json:"id"`
	Path        string                  `json:"path"`
	Kind        string                  `json:"kind"`
	ETag        string                  `json:"etag,omitempty"`
	Description string                  `json:"description,omitempty"`
	Tags        []string                `json:"tags,omitempty"`
	UpdatedAt   time.Time               `json:"updatedAt,omitzero"`
	SizeBytes   *int64                  `json:"sizeBytes,omitempty"`
	ItemCount   *int64                  `json:"itemCount,omitempty"`
	Content     *string                 `json:"content,omitempty"`
	TotalLines  int                     `json:"totalLines,omitzero"`
	Headings    []model.MarkdownHeading `json:"headings,omitempty"`
	Definition  *model.TableRead        `json:"definition,omitempty"`
	Links       []model.WorkspaceLink   `json:"links,omitempty"`
	Refs        *model.WorkspaceRefs    `json:"refs,omitempty"`
}

func workspaceNodeOutput(v model.WorkspaceNodeView) workspaceNodeView {
	tags := model.DecodeWorkspaceTags(v.Node.Tags)
	if len(tags) == 0 {
		tags = nil
	}
	out := workspaceNodeView{
		ID:          string(v.Node.ID),
		Path:        v.Path,
		Kind:        v.Node.Kind,
		ETag:        v.ETag,
		Description: v.Node.Description,
		Tags:        tags,
		UpdatedAt:   v.Node.UpdatedAt,
		SizeBytes:   v.SizeBytes,
		ItemCount:   v.ItemCount,
		Definition:  v.Definition,
		Links:       v.Links,
		Refs:        model.StripRefAvatars(v.Refs),
	}
	if v.Node.Kind == "document" || v.Node.Kind == "dashboard" {
		out.Content = new(v.Node.Content)
	}
	return out
}
