package db

import (
	"slices"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

func (w *WorkspaceTx) PluginPool(pkg string) (base.WorkspaceNodeID, error) {
	var binding model.PluginPoolBinding
	err := w.tx.First(&binding, "package = ?", pkg).Error
	if err == gorm.ErrRecordNotFound {
		return "", nil
	}
	return binding.PoolNodeID, err
}

func (w *WorkspaceTx) SavePluginPool(pkg string, pool base.WorkspaceNodeID) error {
	binding := model.PluginPoolBinding{Package: pkg, PoolNodeID: pool}
	return w.tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "package"}}, DoUpdates: clause.AssignmentColumns([]string{"pool_node_id"})}).Create(&binding).Error
}

func (w *WorkspaceTx) PluginTemplates(pkg string, pool base.WorkspaceNodeID) ([]model.PluginTemplateBinding, error) {
	query := w.tx.Where("package = ?", pkg)
	if pool != "" {
		query = query.Where("pool_node_id = ?", pool)
	}
	var records []model.PluginTemplateRecord
	if err := query.Order("pool_node_id,template").Find(&records).Error; err != nil {
		return nil, err
	}
	result := make([]model.PluginTemplateBinding, len(records))
	for index, r := range records {
		result[index] = model.PluginTemplateBinding(r)
	}
	return result, nil
}

// PluginTemplatesByPackages loads template bindings for all named packages in batched queries.
func (w *WorkspaceTx) PluginTemplatesByPackages(packages []string) (map[string][]model.PluginTemplateBinding, error) {
	result := make(map[string][]model.PluginTemplateBinding, len(packages))
	for _, pkg := range packages {
		result[pkg] = []model.PluginTemplateBinding{}
	}
	for chunk := range slices.Chunk(packages, 500) {
		var records []model.PluginTemplateRecord
		if err := w.tx.Where("package IN ?", chunk).Order("package,pool_node_id,template").Find(&records).Error; err != nil {
			return nil, err
		}
		for _, r := range records {
			result[r.Package] = append(result[r.Package], model.PluginTemplateBinding(r))
		}
	}
	return result, nil
}

func (w *WorkspaceTx) SavePluginTemplate(binding model.PluginTemplateBinding) error {
	record := model.PluginTemplateRecord(binding)
	return w.tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "package"}, {Name: "pool_node_id"}, {Name: "template"}}, DoUpdates: clause.AssignmentColumns([]string{"table_node_id"})}).Create(&record).Error
}

// DeletePluginBindings removes persisted pool and template bindings for a plugin package.
func (w *WorkspaceTx) DeletePluginBindings(pkg string) error {
	if err := w.tx.Where("package = ?", pkg).Delete(&model.PluginPoolBinding{}).Error; err != nil {
		return err
	}
	return w.tx.Where("package = ?", pkg).Delete(&model.PluginTemplateRecord{}).Error
}

// DeletePluginPoolData removes a plugin's workspace pool subtree (tables and directories)
// and its persisted pool/template bindings in the same transaction so reinstall succeeds cleanly.
// Any external incoming reference into the pool blocks deletion with reference_in_use.
func (w *WorkspaceTx) DeletePluginPoolData(pkg string, poolNodeID base.WorkspaceNodeID) error {
	if poolNodeID == "" {
		var err error
		poolNodeID, err = w.PluginPool(pkg)
		if err != nil {
			return err
		}
	}
	if poolNodeID != "" {
		root, err := w.Node(model.WorkspaceTarget{Ref: &model.WorkspaceBinding{NodeID: poolNodeID}})
		if err != nil {
			if !errors.Is(err, errors.ErrNotFound) {
				return err
			}
		} else {
			_, referenced, err := w.WorkspaceSubtreeReferrer(root)
			if err != nil {
				return err
			}
			if referenced {
				return model.WorkspaceFailure("reference_in_use", "Unlink external references to plugin data before deleting it").ToolError()
			}
			if _, err := w.DeleteWorkspaceSubtree(root); err != nil {
				return err
			}
		}
	}
	return w.DeletePluginBindings(pkg)
}
