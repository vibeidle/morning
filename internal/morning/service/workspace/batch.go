package workspace

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// EditDocument replaces exact text in one document inside the receipt transaction, so a replayed request ID returns
// its original receipt before the document or ifMatch is checked again. Item Count is the number of replacements.
func (s *Service) EditDocument(ctx context.Context, in model.WorkspaceDocumentEdit) (model.WorkspaceWriteResult, error) {
	if _, err := authorizeWrite(ctx); err != nil {
		return model.WorkspaceWriteResult{}, err
	}
	if vs := model.ViewScopeFromContext(ctx); vs != nil && !vs.CanWriteWorkspace() {
		return model.WorkspaceWriteResult{}, errors.ErrPermissionDenied.New("View scope does not permit document writes")
	}
	hasEdits := len(in.Edits) > 0
	hasAppendPrepend := in.Append != "" || in.Prepend != ""
	if !hasEdits && !hasAppendPrepend {
		return model.WorkspaceWriteResult{}, model.WorkspaceFailure("invalid_field", "Supply edits, append, or prepend")
	}
	if hasEdits && hasAppendPrepend {
		return model.WorkspaceWriteResult{}, model.WorkspaceFailure("invalid_field", "edits is mutually exclusive with append and prepend")
	}
	if !utf8.ValidString(in.Append) || !utf8.ValidString(in.Prepend) {
		return model.WorkspaceWriteResult{}, model.WorkspaceFailure("invalid_field", "append and prepend must be valid UTF-8")
	}
	id, err := EffectiveRequestID(ctx, in.RequestID, "")
	if err != nil {
		return model.WorkspaceWriteResult{}, err
	}
	in.RequestID = id
	targetPath := in.Path
	if targetPath == "" && in.Ref != nil {
		targetPath = in.Ref.AdmissionPath
	}
	return s.atomic(ctx, "doc.edit", in.RequestID, in, []model.WorkspaceWriteItem{{Path: targetPath, Action: "update", Status: "not_executed"}}, func(w *db.WorkspaceTx, _ model.WorkspaceActor, r *model.WorkspaceWriteResult) error {
		item := &r.Items[0]
		item.Status = "failed"
		node, err := writableTarget(w, model.WorkspaceTarget{Path: in.Path, Ref: in.Ref})
		if err != nil {
			return err
		}
		if node.Kind != "document" {
			return model.WorkspaceFailure("unsupported_operation", targetPath+" is not a Markdown document")
		}
		view, err := presentNode(w, node)
		if err != nil {
			return err
		}
		item.Path = view.Path
		if in.IfMatch != "" && in.IfMatch != view.ETag {
			return &model.WorkspaceError{Code: "etag_conflict", Message: "The document changed since ifMatch was read; read it again and redo the edits", CurrentETag: view.ETag}
		}
		text, replacements := view.Node.Content, 0
		if hasAppendPrepend {
			if in.Prepend != "" {
				text = in.Prepend + text
				replacements++
			}
			if in.Append != "" {
				text = text + in.Append
				replacements++
			}
		} else {
			for index, edit := range in.Edits {
				count := strings.Count(text, edit.OldText)
				switch {
				case edit.OldText == "":
					return model.WorkspaceFailure("invalid_field", fmt.Sprintf("Edit %d: oldText must not be empty", index+1))
				case count == 0:
					return model.WorkspaceFailure("not_found", fmt.Sprintf("Edit %d: oldText does not occur in the document; copy it exactly from doc.read", index+1))
				case count > 1 && !edit.ReplaceAll:
					return model.WorkspaceFailure("invalid_field", fmt.Sprintf("Edit %d: oldText occurs %d times; include more surrounding text or set replaceAll", index+1, count))
				case edit.ReplaceAll:
					text = strings.ReplaceAll(text, edit.OldText, edit.NewText)
					replacements += count
				default:
					text = strings.Replace(text, edit.OldText, edit.NewText, 1)
					replacements++
				}
			}
		}
		item.Count = &replacements
		if _, err = finalizeDocumentSave(w, node, view.Path, text, node.Content, "", false, item); err != nil {
			return err
		}
		return nil
	})
}

// WriteFile is a guarded complete save; only this operation deliberately replaces final-newline state.
func (s *Service) WriteFile(ctx context.Context, in model.WorkspaceFileWrite) (model.WorkspaceWriteResult, error) {
	if _, err := authorizeWrite(ctx); err != nil {
		return model.WorkspaceWriteResult{}, err
	}
	if vs := model.ViewScopeFromContext(ctx); vs != nil && !vs.CanWriteWorkspace() {
		return model.WorkspaceWriteResult{}, errors.ErrPermissionDenied.New("View scope does not permit document writes")
	}
	id, err := EffectiveRequestID(ctx, in.RequestID, "")
	if err != nil {
		return model.WorkspaceWriteResult{}, err
	}
	in.RequestID = id
	if in.Kind != "" && in.Kind != "document" && in.Kind != "dashboard" {
		return model.WorkspaceWriteResult{}, invalid("Expected document or dashboard for kind")
	}
	if !utf8.ValidString(in.Content) {
		return model.WorkspaceWriteResult{}, invalid("Document must be valid UTF-8")
	}
	if in.Kind != "dashboard" && len(in.Content) > 4<<20 {
		return model.WorkspaceWriteResult{}, model.WorkspaceLimit("document", "bytes", len(in.Content), 4<<20)
	}
	return s.atomic(ctx, "fs_write", in.RequestID, in, []model.WorkspaceWriteItem{{Path: in.Path, Action: "write", Status: "not_executed"}}, func(w *db.WorkspaceTx, _ model.WorkspaceActor, r *model.WorkspaceWriteResult) error {
		item := &r.Items[0]
		item.Status = "failed"
		if in.IfNoneMatch != "" {
			if in.IfNoneMatch != "*" || in.IfMatch != "" || in.Ref != nil {
				return model.WorkspaceFailure("invalid_field", "Creation requires ifNoneMatch:* only")
			}
			if in.Kind == "dashboard" {
				_, canonical, err := model.CanonicalDashboardSpec(in.Content)
				if err != nil {
					return err
				}
				if err := w.EnsureParentDirectories(in.Path); err != nil {
					return err
				}
				node, err := w.CreateNode(in.Path, "dashboard", canonical)
				if err != nil {
					return err
				}
				item.NodeID = node.ID
				item.ETag = db.WorkspaceETag(node)
				item.Status = "applied"
				return nil
			}
			if err := w.EnsureParentDirectories(in.Path); err != nil {
				return err
			}
			_, err = finalizeDocumentSave(w, model.WorkspaceNode{}, in.Path, in.Content, "", "", true, item)
			return err
		}
		node, err := writableTarget(w, model.WorkspaceTarget{Path: in.Path, Ref: in.Ref})
		if err != nil {
			return err
		}
		switch node.Kind {
		case "dashboard":
			if in.Kind != "" && in.Kind != "dashboard" {
				return model.WorkspaceFailure("invalid_field", "Cannot change node kind")
			}
			if _, err := guardNode(w, node, in.IfMatch); err != nil {
				return err
			}
			_, canonical, err := model.CanonicalDashboardSpec(in.Content)
			if err != nil {
				return err
			}
			previous := node.Revision
			node, err = w.SaveNode(node, canonical, "")
			if err != nil {
				return err
			}
			item.NodeID = node.ID
			item.ETag = db.WorkspaceETag(node)
			item.Status = "applied"
			if node.Revision == previous {
				item.Status = "unchanged"
			}
			return nil
		case "document":
			if in.Kind != "" && in.Kind != "document" {
				return model.WorkspaceFailure("invalid_field", "Cannot change node kind")
			}
			view, err := guardNode(w, node, in.IfMatch)
			if err != nil {
				return err
			}
			_, err = finalizeDocumentSave(w, node, view.Path, in.Content, node.Content, "", false, item)
			return err
		default:
			return model.WorkspaceFailure("unsupported_operation", "Complete saves require a Markdown document or dashboard")
		}
	})
}

// Move preserves node, field, row and accepted-reference identities.
func (s *Service) Move(ctx context.Context, in model.WorkspaceMove) (model.WorkspaceWriteResult, error) {
	if _, err := authorizeWrite(ctx); err != nil {
		return model.WorkspaceWriteResult{}, err
	}
	id, err := EffectiveRequestID(ctx, in.RequestID, "")
	if err != nil {
		return model.WorkspaceWriteResult{}, err
	}
	in.RequestID = id
	return s.atomic(ctx, "fs_move", in.RequestID, in, []model.WorkspaceWriteItem{{Path: in.Path, Action: "move", Status: "not_executed"}}, func(w *db.WorkspaceTx, _ model.WorkspaceActor, r *model.WorkspaceWriteResult) error {
		r.Items[0].Status = "failed"
		guarded := in.ExpectedPath != nil || in.DestinationParentID != nil
		if guarded {
			if err := validateMoveLocation(in); err != nil {
				return err
			}
		}
		node, err := writableTarget(w, model.WorkspaceTarget{Path: in.Path, Ref: in.Ref})
		if err != nil {
			return err
		}
		var parent model.WorkspaceNode
		if guarded {
			parent, err = confirmedMoveParent(w, node, in)
			if err != nil {
				return err
			}
			r.Items[0].Path = *in.ExpectedPath
		}
		if _, err := guardNode(w, node, in.IfMatch); err != nil {
			return err
		}
		if guarded {
			node, err = w.MoveInto(node, in.Destination, parent)
		} else {
			node, err = w.SaveNode(node, node.Content, in.Destination)
		}
		if err != nil {
			return err
		}
		r.Items[0].NodeID = node.ID
		r.Items[0].Status = "applied"
		return finalizeDocuments(w, r)
	})
}
