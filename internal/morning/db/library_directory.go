package db

import (
	"path"
	"strings"

	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

func (w *LibraryTx) EnsureDirectory(p string) (model.LibraryBinding, error) {
	node, err := w.Node(model.LibraryTarget{Path: p})
	if failure, ok := errors.AsType[*model.LibraryError](err); ok && failure.Code == "not_found" {
		node, err = w.CreateNode(p, "directory", "")
	}
	if err == nil && node.Kind != "directory" {
		err = model.LibraryFailure("key_conflict", "Expected a directory at "+p)
	}
	return model.LibraryBinding{NodeID: node.ID, AdmissionPath: p}, err
}

// EnsureParentDirectories recursively creates any missing parent directories for targetPath.
func (w *LibraryTx) EnsureParentDirectories(targetPath string) error {
	clean, err := model.LibraryPath(targetPath)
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
			if failure, ok := errors.AsType[*model.LibraryError](lookupErr); ok && failure.Code == "not_found" {
				if _, createErr := w.CreateNode(dirPath, "directory", ""); createErr != nil {
					return createErr
				}
				continue
			}
			return lookupErr
		}
		if node.Kind != "directory" {
			return model.LibraryFailure("invalid_field", "Parent is not a directory")
		}
	}
	return nil
}
