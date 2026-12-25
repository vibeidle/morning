package db

import "github.com/vibeidle/morning/internal/morning/model"

const subtreeIDs = `WITH RECURSIVE subtree(id) AS (
    SELECT id FROM workspace_nodes WHERE id = ?
    UNION ALL
    SELECT node.id FROM workspace_nodes node JOIN subtree ON node.parent_id = subtree.id
) SELECT id FROM subtree`

const subtreeCondition = " IN (" + subtreeIDs + ")"

// WorkspaceSubtree lists the root and all descendants without loading document content.
func (w *WorkspaceTx) WorkspaceSubtree(root model.WorkspaceNode) ([]model.WorkspaceNode, error) {
	var nodes []model.WorkspaceNode
	err := w.tx.Select("id", "name", "kind", "revision").Where("id"+subtreeCondition, root.ID).Order("id").Find(&nodes).Error
	return nodes, err
}

// WorkspaceSubtreeReferrer finds the first structured reference coming from outside the selected tree.
func (w *WorkspaceTx) WorkspaceSubtreeReferrer(root model.WorkspaceNode) (model.WorkspaceRelation, bool, error) {
	var relation model.WorkspaceRelation
	result := w.tx.Where("node_id"+subtreeCondition+" AND source_table_id NOT"+subtreeCondition, root.ID, root.ID).
		Order("node_id, source_table_id, field_id, source_id, row_id").Limit(1).Find(&relation)
	return relation, result.RowsAffected != 0, result.Error
}

// DeleteWorkspaceSubtree removes an already guarded and reference-checked subtree in the same write transaction.
func (w *WorkspaceTx) DeleteWorkspaceSubtree(root model.WorkspaceNode) (int, error) {
	if err := w.deleteWorkspaceTableData(subtreeCondition, root.ID); err != nil {
		return 0, err
	}
	if err := w.tx.Delete(&model.WorkspaceRelation{}, "source_id"+subtreeCondition, root.ID).Error; err != nil {
		return 0, err
	}
	if err := w.DeleteSearchObjects("node_id"+subtreeCondition, root.ID); err != nil {
		return 0, err
	}
	removed := w.tx.Delete(&model.WorkspaceNode{}, "id"+subtreeCondition, root.ID)
	if removed.Error != nil {
		return 0, removed.Error
	}
	return int(removed.RowsAffected), w.touch(root.ParentID)
}
