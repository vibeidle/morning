package workspace

import (
	"encoding/json/v2"
	"slices"
	"strings"

	base "github.com/vibeidle/morning/internal/base/model"

	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
)

func patchPreflight(w *db.WorkspaceTx, p model.WorkspacePatch) (err error) {
	var working int
	var line int
	defer func() {
		if failure := business(err); failure != nil && failure.PatchLine == 0 {
			failure.PatchLine = line
		}
	}()
	creates := map[string]bool{}
	for _, section := range p.Sections {
		if section.Action == "add" || section.Action == "mkdir" {
			creates[section.Path] = true
		}
		if section.MoveTo != "" {
			creates[section.MoveTo] = true
		}
	}
	for _, section := range p.Sections {
		var inserted strings.Builder
		line = section.Line
		inserted.WriteString(section.Added)
		for _, c := range section.Chunks {
			for _, line := range c.Lines {
				if line[0] == '+' {
					inserted.WriteString(line[1:] + "\n")
				}
			}
		}
		working += len(inserted.String())
		if section.Action != "add" && section.Action != "mkdir" {
			node, err := w.Node(model.WorkspaceTarget{Path: section.Path})
			if err != nil {
				if e := business(err); e == nil || e.Code != "not_found" {
					return err
				}
			} else {
				working += len(node.Content) * 2
			}
		}
		if working > 16<<20 {
			return model.WorkspaceLimit("patch_working_set", "bytes", working, 16<<20)
		}
		if p.Atomic == "file" {
			if err := patchDocumentBudget(w, section); err != nil {
				return err
			}
			resolver := newLinkResolver(w)
			spans, err := markdownHrefs(inserted.String(), func(candidate string) (bool, error) {
				if creates[candidate] {
					return true, nil
				}
				return resolver.pathExists(candidate)
			})
			if err != nil {
				return err
			}
			for _, span := range spans {
				target, err := relativePath(section.Path, span.Value)
				if err != nil {
					continue
				}
				if creates[target] && target != section.Path && target != section.MoveTo {
					return model.WorkspaceFailure("requires_atomic_patch", "A new link depends on another section's created target")
				}
			}
		}
	}
	return nil
}

// Check computable results before any section commits; ordinary section failures retain file atomicity.
func patchDocumentBudget(w *db.WorkspaceTx, section model.WorkspacePatchSection) error {
	content, existing := section.Added, ""
	var nodeID base.WorkspaceNodeID
	if section.Action != "add" {
		if section.Action != "update" {
			return nil
		}
		node, err := w.Node(model.WorkspaceTarget{Path: section.Path})
		if err != nil {
			if business(err) != nil {
				return nil
			}
			return err
		}
		view, err := guardNode(w, node, section.IfMatch)
		if err != nil || node.Kind != "document" {
			if err != nil && business(err) == nil {
				return err
			}
			return nil
		}
		edit, failure := section.Apply(view.Node.Content)
		if failure != nil {
			if failure.Code == "limit_exceeded" {
				return failure
			}
			return nil
		}
		content, existing = edit.Content, node.Content
		nodeID = node.ID
	}
	resolver := newLinkResolver(w)
	document := section.Path
	var displayed string
	var links []model.WorkspaceLink
	var err error
	if section.MoveTo == "" {
		_, displayed, _, links, _, err = resolver.transformBoth(section.Path, content, existing)
		if err != nil {
			if business(err) != nil {
				return nil
			}
			return err
		}
	} else {
		var canonical string
		canonical, _, _, err = resolver.transformLinks(section.Path, content, false, existing)
		if err != nil {
			if business(err) != nil {
				return nil
			}
			return err
		}
		document = section.MoveTo
		displayed, links, _, err = resolver.transformLinks(document, canonical, true)
		if err != nil {
			return err
		}
	}
	size := len(displayed)
	for _, link := range links {
		if section.MoveTo != "" && link.Reference == "morning://files/"+string(nodeID) {
			size += len(displayHref(document, "")) - len(displayHref(link.Path, ""))
		}
		if link.State == "unresolved" && !strings.Contains(link.Input, "#") {
			if target, err := relativePath(document, link.Input); err == nil && target == document {
				size += len(displayHref(document, "")) - len(link.Input)
			}
		}
	}
	if size > 4<<20 {
		return model.WorkspaceLimit("document", "bytes", size, 4<<20)
	}
	return nil
}

// patchReceiptPreflight bounds document patch receipt metadata without restricting set-based table row batches.
func patchReceiptPreflight(id string, items []model.WorkspaceWriteItem) error {
	preview := model.WorkspaceWriteResult{RequestID: id, Status: "in_progress", Atomicity: "patch", Items: slices.Clone(items)}
	for i := range preview.Items {
		v := &preview.Items[i]
		v.NodeID = base.WorkspaceNodeID(strings.Repeat("x", len(base.NewWorkspaceNodeID())))
		v.ETag = strings.Repeat("x", 64)
		v.MatchLevel = "normalized"
		v.Added = 1 << 20
		v.Deleted = 4 << 20
	}
	raw, err := json.Marshal(preview)
	if err != nil {
		return err
	}
	if len(raw) > model.MaxWorkspaceReceiptBytes {
		return model.WorkspaceLimit("receipt", "bytes", len(raw), model.MaxWorkspaceReceiptBytes)
	}
	return nil
}
