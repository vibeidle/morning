package workspace

import (
	"context"
	"encoding/json/v2"
	"strings"
	"unicode"
	"unicode/utf8"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

const (
	maxNodeDescriptionRunes = 1000
	maxNodeTagsCount        = 16
	maxNodeTagRunes         = 32
)

// NormalizeNodeDescription validates and normalizes a node summary (<= 1000 runes, multiline allowed).
func NormalizeNodeDescription(raw string) (string, error) {
	if !utf8.ValidString(raw) {
		return "", model.WorkspaceFailure("invalid_field", "Description must be valid UTF-8")
	}
	normalized := strings.ReplaceAll(raw, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")
	var b strings.Builder
	b.Grow(len(normalized))
	for _, r := range normalized {
		if unicode.IsControl(r) && r != '\n' {
			continue
		}
		b.WriteRune(r)
	}
	out := strings.TrimSpace(b.String())
	if utf8.RuneCountInString(out) > maxNodeDescriptionRunes {
		return "", model.WorkspaceFailure("invalid_field", "Description must be at most 1000 characters")
	}
	return out, nil
}

// NormalizeNodeTags trims, validates, and case-sensitively deduplicates node tags (<= 16 tags, <= 32 runes each).
func NormalizeNodeTags(raw []string) ([]string, sqltype.JSON, error) {
	out := make([]string, 0, len(raw))
	seen := make(map[string]struct{}, len(raw))
	for _, item := range raw {
		if !utf8.ValidString(item) {
			return nil, sqltype.JSON{}, model.WorkspaceFailure("invalid_field", "Tag must be valid UTF-8")
		}
		if strings.ContainsAny(item, ",\n\r\t") {
			return nil, sqltype.JSON{}, model.WorkspaceFailure("invalid_field", "Tag must not contain commas, tabs, or newlines")
		}
		trimmed := strings.TrimSpace(item)
		if trimmed == "" {
			continue
		}
		for _, r := range trimmed {
			if unicode.IsControl(r) {
				return nil, sqltype.JSON{}, model.WorkspaceFailure("invalid_field", "Tag must not contain control characters")
			}
		}
		if utf8.RuneCountInString(trimmed) > maxNodeTagRunes {
			return nil, sqltype.JSON{}, model.WorkspaceFailure("invalid_field", "Each tag must be at most 32 characters")
		}
		if _, dup := seen[trimmed]; dup {
			continue
		}
		seen[trimmed] = struct{}{}
		out = append(out, trimmed)
		if len(out) > maxNodeTagsCount {
			return nil, sqltype.JSON{}, model.WorkspaceFailure("invalid_field", "At most 16 tags are allowed per node")
		}
	}
	encoded, err := json.Marshal(out)
	if err != nil {
		return nil, sqltype.JSON{}, err
	}
	parsed, err := sqltype.ParseJSON(encoded)
	if err != nil {
		return nil, sqltype.JSON{}, err
	}
	return out, parsed, nil
}

// UpdateNodeMeta updates a node's description and/or tags without incrementing revision or updated_at,
// and refreshes its lexical search index in the same transaction.
func (s *Service) UpdateNodeMeta(ctx context.Context, in model.WorkspaceNodeMetaUpdate) (model.WorkspaceNodeView, error) {
	var out model.WorkspaceNodeView
	if _, err := authorizeWrite(ctx); err != nil {
		return out, err
	}
	if in.Description == nil && in.Tags == nil {
		return out, model.WorkspaceFailure("invalid_field", "Supply description or tags to update")
	}
	target := model.WorkspaceTarget{Path: in.Path}
	if in.NodeID != "" {
		target.Ref = &model.WorkspaceBinding{NodeID: in.NodeID}
	}
	var (
		normalizedDesc string
		normalizedTags sqltype.JSON
	)
	if in.Description != nil {
		var err error
		normalizedDesc, err = NormalizeNodeDescription(*in.Description)
		if err != nil {
			return out, err
		}
	}
	if in.Tags != nil {
		var err error
		_, normalizedTags, err = NormalizeNodeTags(*in.Tags)
		if err != nil {
			return out, err
		}
	}
	err := s.store.WorkspaceWrite(ctx, func(w *db.WorkspaceTx) error {
		node, err := writableTarget(w, target)
		if err != nil {
			return err
		}
		if vs := model.ViewScopeFromContext(ctx); vs != nil {
			if node.Kind == "table" {
				if !vs.CanReadTable(node.ID) {
					return model.BindingRequiredError(node.ID)
				}
				if !vs.CanWriteTable(node.ID) {
					return errors.ErrPermissionDenied.New("View slot scope does not permit table writes")
				}
			} else if !vs.CanWriteWorkspace() {
				return errors.ErrPermissionDenied.New("View scope does not permit workspace writes")
			}
		}
		nextDesc := node.Description
		if in.Description != nil {
			nextDesc = normalizedDesc
		}
		nextTags := node.Tags
		if len(nextTags.Bytes()) == 0 {
			nextTags, _ = sqltype.ParseJSON([]byte("[]"))
		}
		if in.Tags != nil {
			nextTags = normalizedTags
		}
		if err := w.UpdateNodeMeta(node.ID, nextDesc, nextTags); err != nil {
			return err
		}
		node.Description = nextDesc
		node.Tags = nextTags
		switch node.Kind {
		case "document", "dashboard":
			if err := w.IndexDocument(node); err != nil {
				return err
			}
		case "table":
			u := transactionTables(w)
			t, err := u.load(node.ID)
			if err != nil {
				return err
			}
			if err := indexTableDescription(w, t.Snapshot); err != nil {
				return err
			}
		}
		nodePath, err := w.Path(node)
		if err != nil {
			return err
		}
		out = model.WorkspaceNodeView{
			Node: node,
			Path: nodePath,
		}
		switch node.Kind {
		case "directory", "table":
			out.ETag = db.WorkspaceETag(node)
			var dirIDs, tableIDs []base.WorkspaceNodeID
			if node.Kind == "directory" {
				dirIDs = []base.WorkspaceNodeID{node.ID}
			} else {
				tableIDs = []base.WorkspaceNodeID{node.ID}
			}
			if counts, cErr := w.WorkspaceNodeItemCounts(dirIDs, tableIDs); cErr == nil {
				out.ItemCount = new(counts[node.ID])
			}
		case "document", "dashboard":
			out.SizeBytes = new(int64(len(node.Content)))
		}
		return nil
	})
	return out, err
}

// Summary returns Library navigation counts and sorted tag counts.
func (s *Service) Summary(ctx context.Context) (model.WorkspaceSummary, error) {
	if _, err := authorizeRead(ctx); err != nil {
		return model.WorkspaceSummary{}, err
	}
	var out model.WorkspaceSummary
	err := s.store.WorkspaceRead(ctx, func(w *db.WorkspaceTx) error {
		var err error
		out, err = w.WorkspaceSummary()
		return err
	})
	return out, err
}

// ExtractMarkdownHeadings scans Markdown lines outside fenced code blocks for ATX and Setext headings.
func ExtractMarkdownHeadings(content string) (int, []model.MarkdownHeading) {
	return model.ExtractMarkdownHeadings(content)
}
