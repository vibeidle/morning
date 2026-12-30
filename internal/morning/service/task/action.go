package task

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	stderrors "errors"
	"reflect"
	"strings"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	runtime "github.com/vibeidle/morning/internal/script"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

var ErrTargetMissing = model.ErrTargetMissing

func actionValue(row model.Automation) (model.BoundAutomationAction, error) {
	if row.Action.IsSQLNull() {
		return model.BoundAutomationAction{}, errors.ErrInvalidArgument.New("An Automation action is required")
	}
	action, err := row.Action.Decode[model.BoundAutomationAction]()
	if err != nil {
		return action, errors.ErrInvalidArgument.New("Invalid Automation action")
	}
	switch action.Kind {
	case "tool":
		if action.Tool == "" {
			return action, errors.ErrInvalidArgument.New("An explicit installed tool action is required")
		}
	case "script":
		hasCode := strings.TrimSpace(action.Code) != ""
		hasPath := strings.TrimSpace(action.ScriptPath) != ""
		if hasCode == hasPath {
			return action, errors.ErrInvalidArgument.New("Script action requires either code or scriptPath, not both")
		}
		if action.Coalesce != "" && action.Coalesce != "latest" && action.Coalesce != "none" {
			return action, errors.ErrInvalidArgument.New("Script coalesce must be latest or none")
		}
		if len(action.Input) > 0 && !action.Input.IsValid() {
			return action, errors.ErrInvalidArgument.New("Script input must be valid JSON")
		}
	case "agent":
		if strings.TrimSpace(action.Prompt) == "" || strings.ContainsRune(action.Prompt, 0) {
			return action, errors.ErrInvalidArgument.New("Agent action requires a non-empty prompt")
		}
		if action.MaxSteps < 0 || action.MaxSteps > 256 {
			return action, errors.ErrInvalidArgument.New("Agent maxSteps must be between 0 and 256")
		}
	default:
		return action, errors.ErrInvalidArgument.New("Automation action kind must be script, agent, or tool")
	}
	return action, nil
}

func (s *Service) resolveScriptSource(ctx context.Context, action model.AutomationAction) (model.ScriptSnapshot, error) {
	if strings.TrimSpace(action.Code) != "" {
		if err := runtime.ValidateSource(ctx, "script.ts", action.Code); err != nil {
			return model.ScriptSnapshot{}, err
		}
		sum := sha256.Sum256([]byte(action.Code))
		return model.ScriptSnapshot{
			Filename: "script.ts",
			Digest:   hex.EncodeToString(sum[:]),
			Code:     action.Code,
		}, nil
	}
	scriptPath := strings.TrimSpace(action.ScriptPath)
	var docContent, currentPath string
	err := s.store.WorkspaceRead(ctx, func(w *db.WorkspaceTx) error {
		node, err := w.Node(model.WorkspaceTarget{Path: scriptPath})
		if err != nil {
			return err
		}
		if node.Kind != "document" {
			return errors.ErrInvalidArgument.New("Script path must refer to a Library document")
		}
		p, err := w.Path(node)
		if err != nil {
			return err
		}
		docContent = node.Content
		currentPath = p
		return nil
	})
	if err != nil {
		return model.ScriptSnapshot{}, err
	}
	code, filename, err := runtime.ExtractCodeBlock(docContent)
	if err != nil {
		return model.ScriptSnapshot{}, err
	}
	if err := runtime.ValidateSource(ctx, filename, code); err != nil {
		return model.ScriptSnapshot{}, err
	}
	sum := sha256.Sum256([]byte(code))
	return model.ScriptSnapshot{
		Filename:   filename,
		ScriptPath: currentPath,
		Digest:     hex.EncodeToString(sum[:]),
		Code:       code,
	}, nil
}

func (s *Service) bindAction(ctx context.Context, row *model.Automation, original *model.Automation) error {
	action, err := actionValue(*row)
	if err != nil {
		return err
	}
	switch action.Kind {
	case "script":
		snap, err := s.resolveScriptSource(ctx, action.Action())
		if err != nil {
			return err
		}
		clean := model.BoundAutomationAction{
			Kind:       "script",
			Code:       action.Code,
			ScriptPath: strings.TrimSpace(action.ScriptPath),
			Input:      action.Input,
			Coalesce:   action.Coalesce,
		}
		if clean.ScriptPath != "" && snap.ScriptPath != "" {
			clean.ScriptPath = snap.ScriptPath
		}
		if len(clean.Input) > 0 {
			clean.Input = jsontext.Value(bytes.TrimSpace(clean.Input))
		}
		row.ArgumentPaths = model.AutomationArgumentPaths{}
		raw, err := sqltype.EncodeJSON(clean)
		row.Action = raw
		return err
	case "agent":
		if strings.ContainsRune(action.Model, 0) {
			return errors.ErrInvalidArgument.New("Invalid model ID")
		}
		reasoning := strings.TrimSpace(action.Reasoning)
		if !llm.ValidReasoning(reasoning) {
			return errors.ErrInvalidArgument.New("Agent reasoning must be off, minimal, low, medium, high, xhigh or max")
		}
		clean := model.BoundAutomationAction{
			Kind:      "agent",
			Prompt:    action.Prompt,
			Model:     strings.TrimSpace(action.Model),
			Reasoning: reasoning,
			MaxSteps:  action.MaxSteps,
		}
		row.ArgumentPaths = model.AutomationArgumentPaths{}
		raw, err := sqltype.EncodeJSON(clean)
		row.Action = raw
		return err
	}
	var previous *model.BoundAutomationAction
	var unchanged bool
	if original != nil {
		if bytes.Equal(original.Action.Bytes(), row.Action.Bytes()) {
			return s.presentTargets(ctx, row)
		}
		saved, err := actionValue(*original)
		if err != nil {
			return err
		}
		if saved.Kind == "tool" {
			unchanged = reflect.DeepEqual(saved.Action(), action.Action())
			if unchanged {
				row.Action = original.Action
				return s.presentTargets(ctx, row)
			}
		}
	}
	if s.installed == nil {
		return errors.ErrUnavailable.New("Installed tools are unavailable")
	}
	snapshot, err := s.installed.BindAction(s.installedContext(ctx, row.Subject, ""), action.Tool, action.Input, previous)
	if err != nil {
		if unchanged && (errors.Is(err, errors.ErrUnavailable) || errors.Is(err, errors.ErrNotFound)) {
			row.Action = original.Action
			return s.presentTargets(ctx, row)
		}
		return err
	}
	action.Input = snapshot.Arguments
	action.Bindings = snapshot.Bindings
	action.CallerSelectors = snapshot.CallerSelectors
	action.Pool = snapshot.Pool
	paths, err := s.actionTargets(ctx, &action.Arguments, true, previous)
	if err != nil {
		return err
	}
	row.ArgumentPaths = paths
	raw, err := sqltype.EncodeJSON(action)
	row.Action = raw
	return err
}

// actionTargets resolves all arguments in one snapshot; an accepted ref never falls back to its path.
func (s *Service) actionTargets(ctx context.Context, args *model.AutomationArguments, accepting bool, prior *model.BoundAutomationAction) (model.AutomationArgumentPaths, error) {
	paths := model.AutomationArgumentPaths{}
	if args.File == nil && args.OutputDir == nil && args.Table == nil {
		return paths, nil
	}
	err := s.store.WorkspaceRead(ctx, func(w *db.WorkspaceTx) error {
		var missing error
		var saved model.AutomationArguments
		if prior != nil {
			saved = prior.Arguments
		}
		for _, field := range []struct {
			target   **model.WorkspaceTarget
			previous *model.WorkspaceTarget
			kind     string
			name     string
		}{{&args.File, saved.File, "document", "file"}, {&args.OutputDir, saved.OutputDir, "directory", "outputDir"}, {&args.Table, saved.Table, "table", "table"}} {
			if *field.target == nil {
				continue
			}
			target := **field.target
			if !accepting && target.Ref == nil {
				return errors.ErrInvalidArgument.New("Invocation target has no accepted identity")
			}
			if target.Ref != nil && target.Ref.RowID != "" {
				return errors.ErrInvalidArgument.New("Automation arguments bind nodes, not rows")
			}
			node, err := w.Node(target)
			if err != nil {
				if failure, ok := err.(*model.WorkspaceError); accepting && ok && failure.Code == "invalid_field" {
					return model.WorkspaceParameterError(field.name, field.kind, err)
				}
				if failure, ok := stderrors.AsType[*model.WorkspaceError](err); ok && failure.Code == "not_found" {
					if target.Ref != nil && reflect.DeepEqual(*field.target, field.previous) {
						continue
					}
					missing = ErrTargetMissing
					continue
				}
				return err
			}
			if node.Kind != field.kind {
				return errors.ErrInvalidArgument.New("Automation argument target has the wrong node kind")
			}
			current, err := w.Path(node)
			if err != nil {
				return err
			}
			if field.name != "file" {
				if err := db.CheckWorkspaceWritable(current); err != nil {
					return err
				}
			}
			switch field.name {
			case "file":
				paths.File = current
			case "outputDir":
				paths.OutputDir = current
			case "table":
				paths.Table = current
			}
			if target.Ref == nil {
				target = model.WorkspaceTarget{Ref: &model.WorkspaceBinding{NodeID: node.ID, AdmissionPath: current}}
			}
			*field.target = &target
		}
		return missing
	})
	return paths, err
}

func (s *Service) actionInput(ctx context.Context, row model.Automation) (*model.InvocationInput, error) {
	action, err := actionValue(row)
	if err != nil {
		return nil, err
	}
	var paths model.AutomationArgumentPaths
	if action.Kind == "tool" {
		paths, err = s.actionTargets(ctx, &action.Arguments, false, nil)
		if err != nil {
			return nil, err
		}
	}
	return &model.InvocationInput{Paths: paths, InvocationID: base.NewRunID(), AutomationID: row.ID, MatchedTriggers: []int{}, Sources: []model.InvocationSource{}, Arguments: action.Arguments}, nil
}

// presentTargets keeps deleted bindings readable so an administrator can replace them.
func (s *Service) presentTargets(ctx context.Context, row *model.Automation) error {
	action, err := actionValue(*row)
	if err != nil {
		return err
	}
	if action.Kind != "tool" {
		row.ArgumentPaths = model.AutomationArgumentPaths{}
		return nil
	}
	paths, err := s.actionTargets(ctx, &action.Arguments, false, nil)
	if errors.Is(err, ErrTargetMissing) {
		err = nil
	}
	row.ArgumentPaths = paths
	return err
}
