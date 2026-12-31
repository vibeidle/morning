package plugin

import (
	"context"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
)

func templateMap(tx *db.LibraryTx, pkg string, pool base.LibraryNodeID) (map[string]model.PluginTemplateBinding, error) {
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

func installedTemplates(tx *db.LibraryTx, pkg string, pool base.LibraryNodeID) (map[string]model.PluginTemplateBinding, error) {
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

func (s *Service) publishTemplates(ctx context.Context, b model.PluginBundle, boundPool base.LibraryNodeID, validateBound bool, publish func(*db.LibraryTx, base.LibraryNodeID) error) error {
	var existing map[string]model.PluginTemplateBinding
	if boundPool == "" {
		if err := s.store.LibraryRead(ctx, func(tx *db.LibraryTx) error {
			var err error
			boundPool, err = tx.PluginPool(b.Manifest.Name)
			return err
		}); err != nil {
			return err
		}
	}
	target := model.LibraryTarget{Path: model.PluginPoolPath(b.Manifest.Name)}
	if boundPool != "" {
		target = model.LibraryTarget{Ref: &model.LibraryBinding{NodeID: boundPool}}
	}
	err := s.library.InstallTemplates(ctx, target, bundleTemplates(b), validateBound, func(tx *db.LibraryTx, pool base.LibraryNodeID) (map[string]base.LibraryNodeID, error) {
		var err error
		existing, err = installedTemplates(tx, b.Manifest.Name, pool)
		if err != nil {
			return nil, err
		}
		targets := map[string]base.LibraryNodeID{}
		for name, binding := range existing {
			targets[name] = binding.TableNodeID
		}
		return targets, nil
	}, func(tx *db.LibraryTx, pool base.LibraryNodeID, nodes map[string]model.LibraryNode) error {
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
	if failure := model.LibraryBusinessError(err); failure != nil {
		return failure.ToolError()
	}
	return err
}
