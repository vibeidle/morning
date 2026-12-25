package plugin

import (
	"context"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
)

func templateMap(tx *db.WorkspaceTx, pkg string, pool base.WorkspaceNodeID) (map[string]model.PluginTemplateBinding, error) {
	bindings, err := tx.PluginTemplates(pkg, pool)
	if err != nil {
		return nil, err
	}
	result := make(map[string]model.PluginTemplateBinding, len(bindings))
	for _, b := range bindings {
		result[b.Template] = b
	}
	return result, nil
}

func installedTemplates(tx *db.WorkspaceTx, pkg string, pool base.WorkspaceNodeID) (map[string]model.PluginTemplateBinding, error) {
	existing, err := templateMap(tx, pkg, pool)
	if err != nil || len(existing) > 0 {
		return existing, err
	}
	bindings, err := tx.PluginTemplates(pkg, "")
	if err == nil && len(bindings) > 0 {
		return nil, ErrTargetMissing.New("Package pool changed; explicitly reselect the template bindings")
	}
	return existing, err
}

func (s *Service) publishTemplates(ctx context.Context, b model.PluginBundle, boundPool base.WorkspaceNodeID, validateBound bool, publish func(*db.WorkspaceTx, base.WorkspaceNodeID) error) error {
	var existing map[string]model.PluginTemplateBinding
	if boundPool == "" {
		if err := s.store.WorkspaceRead(ctx, func(tx *db.WorkspaceTx) error {
			var err error
			boundPool, err = tx.PluginPool(b.Manifest.Name)
			return err
		}); err != nil {
			return err
		}
	}
	target := model.WorkspaceTarget{Path: model.PluginPoolPath(b.Manifest.Name)}
	if boundPool != "" {
		target = model.WorkspaceTarget{Ref: &model.WorkspaceBinding{NodeID: boundPool}}
	}
	err := s.workspace.InstallTemplates(ctx, target, bundleTemplates(b), validateBound, func(tx *db.WorkspaceTx, pool base.WorkspaceNodeID) (map[string]base.WorkspaceNodeID, error) {
		var err error
		existing, err = installedTemplates(tx, b.Manifest.Name, pool)
		if err != nil {
			return nil, err
		}
		targets := map[string]base.WorkspaceNodeID{}
		for name, binding := range existing {
			targets[name] = binding.TableNodeID
		}
		return targets, nil
	}, func(tx *db.WorkspaceTx, pool base.WorkspaceNodeID, nodes map[string]model.WorkspaceNode) error {
		if err := tx.SavePluginPool(b.Manifest.Name, pool); err != nil {
			return err
		}
		for _, name := range b.Manifest.Templates {
			if _, ok := existing[name]; ok {
				continue
			}
			binding := model.PluginTemplateBinding{Package: b.Manifest.Name, PoolNodeID: pool, Template: name, TableNodeID: nodes[name].ID}
			if err := tx.SavePluginTemplate(binding); err != nil {
				return err
			}
		}
		return publish(tx, pool)
	})
	if boundPool != "" {
		err = missingTarget(err)
	}
	if failure := model.WorkspaceBusinessError(err); failure != nil {
		return failure.ToolError()
	}
	return err
}
