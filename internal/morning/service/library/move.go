package library

import (
	"path"

	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
)

func validateMoveLocation(in model.LibraryMove) error {
	if in.ExpectedPath == nil || in.DestinationParentID == nil || in.DestinationParentID.Validate() != nil || in.Ref == nil || in.Ref.RowID != "" || in.Path != "" || in.IfMatch == "" {
		return model.LibraryFailure("invalid_field", "A confirmed move requires a node binding, ifMatch, expectedPath and destinationParentID")
	}
	for _, value := range []string{*in.ExpectedPath, in.Destination} {
		if _, failure := model.LibraryPath(value); failure != nil {
			return failure
		}
	}
	if in.Ref.AdmissionPath != "" {
		if _, failure := model.LibraryPath(in.Ref.AdmissionPath); failure != nil {
			return failure
		}
	}
	return nil
}

func confirmedMoveParent(tx *db.LibraryTx, source model.LibraryNode, in model.LibraryMove) (model.LibraryNode, error) {
	actual, err := tx.Path(source)
	if err != nil {
		return model.LibraryNode{}, err
	}
	if actual != *in.ExpectedPath {
		return model.LibraryNode{}, model.LibraryFailure("path_conflict", "The source moved; select its current location again")
	}
	parent, err := tx.Node(model.LibraryTarget{Path: path.Dir(in.Destination)})
	if err != nil {
		if failure := business(err); failure == nil || failure.Code != "not_found" {
			return parent, err
		}
		if _, err := tx.Node(model.LibraryTarget{Ref: &model.LibraryBinding{NodeID: *in.DestinationParentID}}); err != nil {
			return parent, err
		}
	}
	if parent.ID != *in.DestinationParentID {
		return parent, model.LibraryFailure("path_conflict", "The destination directory changed; select it again")
	}
	return parent, nil
}
