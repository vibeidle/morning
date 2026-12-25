package plugin

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"maps"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	"github.com/vibeidle/morning/pkg/errors"
)

type actionInputEdit struct {
	targets map[string]model.WorkspaceBinding
}

func retainActionInput(snapshot *model.PluginSnapshot, input map[string]jsontext.Value, previous *model.BoundAutomationAction) (actionInputEdit, error) {
	var edit actionInputEdit
	if previous == nil {
		return edit, nil
	}
	var old map[string]jsontext.Value
	if err := json.Unmarshal(previous.Input, &old); err != nil {
		return edit, err
	}
	unchanged := func(name string) bool { return bytes.Equal(input[name], old[name]) }
	snapshot.CallerSelectors = maps.Clone(previous.CallerSelectors)
	maps.DeleteFunc(snapshot.CallerSelectors, func(name string, _ jsontext.Value) bool { return !unchanged(name) })
	edit.targets = map[string]model.WorkspaceBinding{}
	for name := range snapshot.Tool.Parameters {
		if binding, ok := previous.Bindings[name]; ok && unchanged(name) {
			edit.targets[name] = binding
		}
	}
	if previous.Pool.NodeID != "" {
		snapshot.Pool = previous.Pool
	}
	return edit, nil
}

func (s *Service) checkLifecycle(ctx context.Context, tx *db.WorkspaceTx, snapshot model.PluginSnapshot) (model.PluginTool, bool, error) {
	var tool model.PluginTool
	if _, err := morningtool.Administrator(ctx, morningtool.APIKeyAccounts(tx.APIKey)); err != nil {
		return tool, false, err
	}
	active, reserved, _, err := s.builtins()
	if err != nil {
		return tool, false, err
	}
	var row model.PluginPackage
	if embedded, ok := active[snapshot.Package]; ok {
		row, err = mergeBuiltinTx(tx, embedded.row)
		if err != nil {
			return tool, false, err
		}
	} else if _, isReserved := reserved[snapshot.Package]; isReserved {
		return tool, false, errors.ErrUnavailable.New("Accepted plugin lifecycle is no longer active")
	} else {
		row, err = tx.PluginPackage(snapshot.Package)
		if err != nil {
			return tool, false, err
		}
	}
	if !row.Enabled || row.Epoch != snapshot.Epoch {
		return tool, false, errors.ErrUnavailable.New("Accepted plugin lifecycle is no longer active")
	}
	manifest, err := row.Manifest.Decode[model.PluginManifest]()
	if err != nil {
		return tool, false, err
	}
	if row.IsLiveDirectory() {
		manifest, err = readManifest(s.packageDirectory(row))
		if err != nil {
			return tool, false, err
		}
	}
	tool, err = acceptedTool(manifest, snapshot)
	return tool, packageRequiresPool(row, manifest), err
}

func boundNode(tx *db.WorkspaceTx, binding model.WorkspaceBinding, kind string) error {
	if binding.NodeID == "" {
		return ErrTargetMissing
	}
	node, err := tx.Node(model.WorkspaceTarget{Ref: &binding})
	if err != nil {
		return missingTarget(err)
	}
	if node.Kind != kind {
		return ErrTargetMissing
	}
	return nil
}

func checkBindings(tx *db.WorkspaceTx, snapshot *model.PluginSnapshot, tool model.PluginTool, requiresPool bool) error {
	if requiresPool || snapshot.Pool.NodeID != "" {
		if err := boundNode(tx, snapshot.Pool, "directory"); err != nil {
			return err
		}
	}
	var args map[string]jsontext.Value
	if err := json.Unmarshal(snapshot.Arguments, &args); err != nil {
		return err
	}
	for name, kind := range tool.Parameters {
		if args[name] == nil {
			continue
		}
		binding := snapshot.Bindings[name]
		if binding.NodeID == "" {
			return errors.ErrConflict.New("Current declaration needs a new admission for parameter " + name)
		}
		if err := boundNode(tx, binding, map[string]string{"file": "document", "table": "table", "outputDir": "directory"}[kind]); err != nil {
			return err
		}
		raw, err := json.Marshal(model.WorkspaceTarget{Ref: &binding})
		if err != nil {
			return err
		}
		args[name] = raw
	}
	snapshot.Tool = tool
	encoded, err := json.Marshal(args, json.Deterministic(true))
	if err != nil {
		return err
	}
	snapshot.Arguments = encoded
	return nil
}

func validateInputs(tool model.PluginTool, caller map[string]jsontext.Value) error {
	if len(bytes.TrimSpace(tool.InputSchema)) == 0 {
		return nil
	}
	schema, err := agenttool.CompileSchema(tool.InputSchema)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(caller)
	if err != nil {
		return err
	}
	return agenttool.ValidateJSON(schema, raw)
}

func (s *Service) BindDestinations(ctx context.Context, tx *db.WorkspaceTx, cfg *model.RunConfig) error {
	snapshot := cfg.Plugin
	if snapshot == nil {
		return errors.ErrInvalidArgument.New("Missing accepted function")
	}
	function, requiresPool, err := s.checkLifecycle(ctx, tx, *snapshot)
	if err != nil {
		return err
	}
	if err := checkBindings(tx, snapshot, function, requiresPool); err != nil {
		return err
	}
	if cfg.Invocation != nil {
		args := cfg.Invocation.Arguments
		for _, field := range []struct {
			target *model.WorkspaceTarget
			kind   string
		}{{args.File, "document"}, {args.Table, "table"}, {args.OutputDir, "directory"}} {
			if field.target == nil {
				continue
			}
			if field.target.Ref == nil {
				return ErrTargetMissing
			}
			if err := boundNode(tx, *field.target.Ref, field.kind); err != nil {
				return err
			}
		}
	}
	return nil
}
