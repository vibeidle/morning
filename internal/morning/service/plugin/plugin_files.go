package plugin

import (
	"bytes"
	"context"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/plugin/scan"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/id"
)

const maxPluginFilePreviewBytes = 256 << 10

func isPreviewableUTF8(data []byte) bool {
	if bytes.IndexByte(data, 0) >= 0 {
		return false
	}
	return utf8.Valid(data)
}

func isValidInspectFilePath(relPath string) bool {
	if relPath == "" || strings.HasPrefix(relPath, "/") || strings.ContainsAny(relPath, "\\\x00\r\n") {
		return false
	}
	cleaned := path.Clean(relPath)
	if cleaned != relPath || cleaned == "." || strings.HasPrefix(cleaned, "../") || cleaned == ".." {
		return false
	}
	if scan.IsIgnoredPackagePath(cleaned) {
		return false
	}
	return true
}

// ListPluginFiles returns the non-ignored file manifest of a plugin directory for admin read-only source review.
// Works even when the plugin is disabled, pending approval, or has a loadError (as long as its directory exists).
func (s *Service) ListPluginFiles(ctx context.Context, name string) (model.PluginFileList, error) {
	ctx, err := s.manager(ctx)
	if err != nil {
		return model.PluginFileList{}, err
	}
	if !id.ValidPackageName(name) || strings.Contains(name, "/") {
		return model.PluginFileList{}, errors.ErrInvalidArgument.New("Invalid plugin name: " + name)
	}
	row, err := s.packageRow(ctx, name)
	if err != nil {
		return model.PluginFileList{}, err
	}

	entries := []model.PluginFileEntry{}
	if row.Builtin {
		active, _, _, bErr := s.builtins()
		if bErr != nil {
			return model.PluginFileList{}, bErr
		}
		embedded, ok := active[name]
		if !ok {
			return model.PluginFileList{}, errors.ErrNotFound.New("Built-in plugin not found: " + name)
		}
		if manifestBytes, mErr := marshalManifestForDisk(embedded.bundle.Manifest); mErr == nil {
			entries = append(entries, model.PluginFileEntry{
				Path:        "plugin.json",
				Size:        int64(len(manifestBytes)),
				Previewable: len(manifestBytes) <= maxPluginFilePreviewBytes && isPreviewableUTF8(manifestBytes),
			})
		}
		for _, p := range slices.Sorted(maps.Keys(embedded.bundle.Files)) {
			if scan.IsIgnoredPackagePath(p) {
				continue
			}
			data := embedded.bundle.Files[p]
			entries = append(entries, model.PluginFileEntry{
				Path:        p,
				Size:        int64(len(data)),
				Previewable: len(data) <= maxPluginFilePreviewBytes && isPreviewableUTF8(data),
			})
		}
		return model.PluginFileList{Name: name, Files: entries}, nil
	}

	dir := s.packageDirectory(row)
	root, err := os.OpenRoot(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return model.PluginFileList{}, errors.ErrNotFound.New("Plugin directory not found on disk: " + name)
		}
		return model.PluginFileList{}, err
	}
	defer root.Close()

	err = fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if p == "." {
			return nil
		}
		if scan.IsIgnoredPackagePath(p) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		info, iErr := d.Info()
		if iErr != nil || info.Mode()&fs.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return nil
		}
		size := info.Size()
		previewable := size <= maxPluginFilePreviewBytes
		if previewable && size > 0 {
			if f, oErr := root.Open(p); oErr == nil {
				data, rErr := io.ReadAll(io.LimitReader(f, maxPluginFilePreviewBytes+1))
				_ = f.Close()
				if rErr != nil || int64(len(data)) > maxPluginFilePreviewBytes || !isPreviewableUTF8(data) {
					previewable = false
				}
			} else {
				previewable = false
			}
		}
		entries = append(entries, model.PluginFileEntry{
			Path:        p,
			Size:        size,
			Previewable: previewable,
		})
		return nil
	})
	if err != nil {
		return model.PluginFileList{}, err
	}
	return model.PluginFileList{Name: name, Files: entries}, nil
}

// ReadPluginFile reads a single non-ignored file inside a plugin directory (<=256 KiB UTF-8).
// Returns previewable: false with reason "too_large" or "binary" without erroring on oversized/binary files.
func (s *Service) ReadPluginFile(ctx context.Context, name, relPath string) (model.PluginFileContent, error) {
	ctx, err := s.manager(ctx)
	if err != nil {
		return model.PluginFileContent{}, err
	}
	if !id.ValidPackageName(name) || strings.Contains(name, "/") {
		return model.PluginFileContent{}, errors.ErrInvalidArgument.New("Invalid plugin name: " + name)
	}
	if !isValidInspectFilePath(relPath) {
		return model.PluginFileContent{}, errors.ErrInvalidArgument.New("Invalid plugin file path: " + relPath)
	}
	row, err := s.packageRow(ctx, name)
	if err != nil {
		return model.PluginFileContent{}, err
	}

	if row.Builtin {
		active, _, _, bErr := s.builtins()
		if bErr != nil {
			return model.PluginFileContent{}, bErr
		}
		embedded, ok := active[name]
		if !ok {
			return model.PluginFileContent{}, errors.ErrNotFound.New("Built-in plugin not found: " + name)
		}
		var data []byte
		if relPath == "plugin.json" {
			data, err = marshalManifestForDisk(embedded.bundle.Manifest)
			if err != nil {
				return model.PluginFileContent{}, err
			}
		} else {
			var exists bool
			data, exists = embedded.bundle.Files[relPath]
			if !exists {
				return model.PluginFileContent{}, errors.ErrNotFound.New("Plugin file not found: " + relPath)
			}
		}
		return buildFileContentResult(name, relPath, int64(len(data)), data), nil
	}

	dir := s.packageDirectory(row)
	root, err := os.OpenRoot(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return model.PluginFileContent{}, errors.ErrNotFound.New("Plugin directory not found on disk: " + name)
		}
		return model.PluginFileContent{}, err
	}
	defer root.Close()

	nativePath := filepath.FromSlash(relPath)
	info, err := root.Lstat(nativePath)
	if err != nil {
		if os.IsNotExist(err) {
			return model.PluginFileContent{}, errors.ErrNotFound.New("Plugin file not found: " + relPath)
		}
		return model.PluginFileContent{}, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return model.PluginFileContent{}, errors.ErrInvalidArgument.New("Plugin path is not a regular file: " + relPath)
	}
	size := info.Size()
	if size > maxPluginFilePreviewBytes {
		return model.PluginFileContent{
			Name:        name,
			Path:        relPath,
			Size:        size,
			Previewable: false,
			Reason:      "too_large",
		}, nil
	}
	f, err := root.Open(nativePath)
	if err != nil {
		return model.PluginFileContent{}, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxPluginFilePreviewBytes+1))
	if err != nil {
		return model.PluginFileContent{}, err
	}
	return buildFileContentResult(name, relPath, size, data), nil
}

func buildFileContentResult(name, relPath string, size int64, data []byte) model.PluginFileContent {
	if int64(len(data)) > maxPluginFilePreviewBytes || size > maxPluginFilePreviewBytes {
		return model.PluginFileContent{
			Name:        name,
			Path:        relPath,
			Size:        max(size, int64(len(data))),
			Previewable: false,
			Reason:      "too_large",
		}
	}
	if !isPreviewableUTF8(data) {
		return model.PluginFileContent{
			Name:        name,
			Path:        relPath,
			Size:        size,
			Previewable: false,
			Reason:      "binary",
		}
	}
	return model.PluginFileContent{
		Name:        name,
		Path:        relPath,
		Size:        size,
		Previewable: true,
		Content:     string(data),
	}
}
