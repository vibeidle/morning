package workspace

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
)

// DeleteSubtree previews or atomically removes a directory and all descendants.
func (s *Service) DeleteSubtree(ctx context.Context, input model.WorkspaceSubtreeDelete, header string) (*model.WorkspaceSubtreePreview, model.WorkspaceWriteResult, error) {
	var zero model.WorkspaceWriteResult
	if _, err := authorizeWrite(ctx); err != nil {
		return nil, zero, err
	}
	if input.NodeID.Validate() != nil || !input.Preview && input.IfMatch == "" {
		return nil, zero, model.WorkspaceFailure("invalid_field", "Deletion requires a directory node ID and the preview ETag")
	}
	if err := db.CheckWorkspaceWritable(input.ExpectedPath); err != nil {
		return nil, zero, err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var preview model.WorkspaceSubtreePreview
	var deletedTables []base.WorkspaceNodeID
	run := func(tx *db.WorkspaceTx, result *model.WorkspaceWriteResult) error {
		root, err := tx.Node(model.WorkspaceTarget{Ref: &model.WorkspaceBinding{NodeID: input.NodeID}})
		if err != nil {
			return err
		}
		currentPath, err := tx.Path(root)
		if err != nil {
			return err
		}
		if currentPath != input.ExpectedPath {
			return model.WorkspaceFailure("path_conflict", "The folder moved; select its current location again")
		}
		if root.Kind != "directory" {
			return model.WorkspaceFailure("invalid_field", "Only directories can be deleted as subtrees")
		}
		nodes, err := tx.WorkspaceSubtree(root)
		if err != nil {
			return err
		}
		preview = model.WorkspaceSubtreePreview{NodeID: root.ID, Path: currentPath, Count: len(nodes), Samples: []model.WorkspaceSubtreeSample{}}
		version := sha256.New()
		for _, node := range nodes {
			fmt.Fprintln(version, db.WorkspaceETag(node))
			if node.ID != root.ID && len(preview.Samples) < 5 {
				preview.Samples = append(preview.Samples, model.WorkspaceSubtreeSample{Name: node.Name, Kind: node.Kind})
			}
		}
		preview.ETag = fmt.Sprintf("%s-subtree-%x", root.ID, version.Sum(nil))
		if result != nil && input.IfMatch != preview.ETag {
			return tagConflict(preview.ETag)
		}
		preview.Blocker, err = subtreeBlocker(tx, root, nodes)
		if err != nil || result == nil {
			return err
		}
		if ref := preview.Blocker; ref != nil {
			message := fmt.Sprintf("%s cannot be deleted: %s › %s links to it", ref.TargetName, strings.TrimSuffix(path.Base(ref.SourcePath), ".data"), ref.FieldName)
			return &model.WorkspaceError{Code: "reference_in_use", Message: message, SubtreeReference: ref}
		}
		unit := transactionTables(tx)
		deletedTables = deletedTables[:0]
		for _, node := range nodes {
			if node.Kind != "table" {
				continue
			}
			deletedTables = append(deletedTables, node.ID)
			stored, err := unit.load(node.ID)
			if err != nil {
				return err
			}
			if err := RefreshDefinitionReads(tx, stored.Snapshot, nil, nil); err != nil {
				return err
			}
		}
		count, err := tx.DeleteWorkspaceSubtree(root)
		if err != nil {
			return err
		}
		result.Items[0].Status, result.Items[0].NodeID, result.Items[0].Count = "applied", root.ID, new(count)
		return nil
	}
	if input.Preview {
		if err := s.store.WorkspaceSnapshot(ctx, func(tx *db.WorkspaceTx) error { return run(tx, nil) }); err != nil {
			return nil, zero, err
		}
		return &preview, zero, nil
	}
	request, err := EffectiveRequestID(ctx, "", header)
	if err != nil {
		return nil, zero, err
	}
	const operation = "deleteSubtree"
	items := []model.WorkspaceWriteItem{{Action: operation, Path: input.ExpectedPath, Status: "failed"}}
	result, err := s.atomic(ctx, operation, request, input, items, func(tx *db.WorkspaceTx, _ model.WorkspaceActor, result *model.WorkspaceWriteResult) error {
		return run(tx, result)
	})
	if err == nil && result.Status == "committed" && len(deletedTables) > 0 {
		tables := slices.Clone(deletedTables)
		db.RunAfterUnlock(ctx, func() {
			cleanCtx := db.WithoutTx(context.WithoutCancel(ctx))
			for _, tid := range tables {
				_ = s.DropTableAutoIndexes(cleanCtx, tid)
			}
		})
	}
	return nil, result, err
}

func subtreeBlocker(tx *db.WorkspaceTx, root model.WorkspaceNode, nodes []model.WorkspaceNode) (*model.WorkspaceSubtreeReference, error) {
	edge, found, err := tx.WorkspaceSubtreeReferrer(root)
	if err != nil || !found {
		return nil, err
	}
	source, err := tx.Node(model.WorkspaceTarget{Ref: &model.WorkspaceBinding{NodeID: edge.SourceTableID}})
	if err != nil {
		return nil, err
	}
	location, err := tx.Path(source)
	if err != nil {
		return nil, err
	}
	stored, err := tx.Definition(source.ID)
	if err != nil {
		return nil, err
	}
	definition, err := stored.Definition.Decode[model.TableDefinition]()
	if err != nil {
		return nil, err
	}
	var target model.WorkspaceNode
	for _, node := range nodes {
		if node.ID == edge.NodeID {
			target = node
			break
		}
	}
	for _, field := range definition.Fields {
		if field.ID == edge.FieldID {
			return &model.WorkspaceSubtreeReference{TargetName: target.Name, TargetKind: target.Kind, SourceNodeID: source.ID, SourcePath: location, FieldName: field.Name}, nil
		}
	}
	return nil, errors.New("workspace subtree: reference field is missing from the source definition")
}
