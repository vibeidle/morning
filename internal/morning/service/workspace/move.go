package workspace

import (
	"path"

	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
)

func validateMoveLocation(in model.WorkspaceMove) error {
	if in.ExpectedPath == nil || in.DestinationParentID == nil || in.DestinationParentID.Validate() != nil || in.Ref == nil || in.Ref.RowID != "" || in.Path != "" || in.IfMatch == "" {
		return model.WorkspaceFailure("invalid_field", "A confirmed move requires a node binding, ifMatch, expectedPath and destinationParentID")
	}
	for _, value := range []string{*in.ExpectedPath, in.Destination} {
		if _, failure := model.WorkspacePath(value); failure != nil {
			return failure
		}
	}
	if in.Ref.AdmissionPath != "" {
		if _, failure := model.WorkspacePath(in.Ref.AdmissionPath); failure != nil {
			return failure
		}
	}
	return nil
}

func confirmedMoveParent(tx *db.WorkspaceTx, source model.WorkspaceNode, in model.WorkspaceMove) (model.WorkspaceNode, error) {
	actual, err := tx.Path(source)
	if err != nil {
		return model.WorkspaceNode{}, err
	}
	if actual != *in.ExpectedPath {
		return model.WorkspaceNode{}, model.WorkspaceFailure("path_conflict", "The source moved; select its current location again")
	}
	parent, err := tx.Node(model.WorkspaceTarget{Path: path.Dir(in.Destination)})
	if err != nil {
		if failure := business(err); failure == nil || failure.Code != "not_found" {
			return parent, err
		}
		if _, err := tx.Node(model.WorkspaceTarget{Ref: &model.WorkspaceBinding{NodeID: *in.DestinationParentID}}); err != nil {
			return parent, err
		}
	}
	if parent.ID != *in.DestinationParentID {
		return parent, model.WorkspaceFailure("path_conflict", "The destination directory changed; select it again")
	}
	return parent, nil
}
