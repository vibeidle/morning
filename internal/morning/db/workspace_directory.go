package db

import (
	"path"
	"strings"

	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

func (w *WorkspaceTx) EnsureDirectory(p string) (model.WorkspaceBinding, error) {
	node, err := w.Node(model.WorkspaceTarget{Path: p})
	if failure, ok := errors.AsType[*model.WorkspaceError](err); ok && failure.Code == "not_found" {
		node, err = w.CreateNode(p, "directory", "")
	}
	if err == nil && node.Kind != "directory" {
		err = model.WorkspaceFailure("key_conflict", "Expected a directory at "+p)
	}
	return model.WorkspaceBinding{NodeID: node.ID, AdmissionPath: p}, err
}

// EnsureParentDirectories recursively creates any missing parent directories for targetPath.
func (w *WorkspaceTx) EnsureParentDirectories(targetPath string) error {
	clean, err := model.WorkspacePath(targetPath)
	if err != nil {
		return err
	}
	parentPath := path.Dir(clean)
	if parentPath == "/" || parentPath == "." {
		return nil
	}
	var current strings.Builder
	for seg := range strings.SplitSeq(strings.TrimPrefix(parentPath, "/"), "/") {
		if seg == "" {
			continue
		}
		current.WriteByte('/')
		current.WriteString(seg)
		dirPath := current.String()
		node, lookupErr := w.resolveExactPath(dirPath)
		if lookupErr != nil {
			if failure, ok := errors.AsType[*model.WorkspaceError](lookupErr); ok && failure.Code == "not_found" {
				if _, createErr := w.CreateNode(dirPath, "directory", ""); createErr != nil {
					return createErr
				}
				continue
			}
			return lookupErr
		}
		if node.Kind != "directory" {
			return model.WorkspaceFailure("invalid_field", "Parent is not a directory")
		}
	}
	return nil
}
