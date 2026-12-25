// Package local stores local objects; all object operations are restricted to the configured directory.
package local

import (
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/vibeidle/morning/internal/base/conf"
	"github.com/vibeidle/morning/pkg/errors"
)

type Storage struct{ id, basePath string }

// New creates the object directory; os.Root restricts file operations to that directory.
func New(id string, cfg conf.LocalConfig) (*Storage, error) {
	if cfg.BasePath == "" {
		return nil, errors.ErrInvalidArgument.New("Local storage requires base_path.")
	}
	if err := os.MkdirAll(cfg.BasePath, 0755); err != nil {
		return nil, err
	}
	return &Storage{id: id, basePath: cfg.BasePath}, nil
}

// root validates a single-component object name and opens the restricted storage directory.
func (s *Storage) root(objectID string) (*os.Root, error) {
	if objectID == "" || objectID == "." || filepath.Base(objectID) != objectID || strings.ContainsAny(objectID, "/\\") {
		return nil, errors.ErrInvalidArgument.New("Invalid object ID.")
	}
	return os.OpenRoot(s.basePath)
}

// Upload writes a temporary file before atomically replacing the object; read or close failures leave the existing object unchanged.
func (s *Storage) Upload(ctx context.Context, objectID, _ string, body io.Reader) error {
	root, err := s.root(objectID)
	if err != nil {
		return err
	}
	defer root.Close()
	temp := ".upload-" + rand.Text()
	f, err := root.OpenFile(temp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
	if err != nil {
		return err
	}
	defer root.Remove(temp)
	_, copyErr := io.Copy(f, body)
	closeErr := f.Close()
	if copyErr != nil {
		return copyErr
	}
	if closeErr != nil {
		return closeErr
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return root.Rename(temp, objectID)
}

// Delete removes a local object; a missing file is considered already deleted.
func (s *Storage) Delete(_ context.Context, objectID string) error {
	root, err := s.root(objectID)
	if err != nil {
		return err
	}
	defer root.Close()
	err = root.Remove(objectID)
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

// Open opens an object within the storage directory; the caller must close the returned file.
func (s *Storage) Open(ctx context.Context, objectID string) (*os.File, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	root, err := s.root(objectID)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return root.Open(objectID)
}

// Stat returns a regular file's actual size; file metadata stores the media type.
func (s *Storage) Stat(ctx context.Context, objectID string) (int64, string, error) {
	f, err := s.Open(ctx, objectID)
	if err != nil {
		return 0, "", err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return 0, "", err
	}
	if !st.Mode().IsRegular() {
		return 0, "", fmt.Errorf("object is not a regular file")
	}
	return st.Size(), "", nil
}

// Exist checks whether an object exists without treating permission or connection errors as absence.
func (s *Storage) Exist(ctx context.Context, objectID string) (bool, error) {
	_, _, err := s.Stat(ctx, objectID)
	if os.IsNotExist(err) {
		return false, nil
	}
	return err == nil, err
}

// DownloadURL refuses to generate a URL; morning serves local objects through the public /files path.
func (s *Storage) DownloadURL(context.Context, string, int64) (string, error) {
	return "", errors.ErrUnavailable.New("Local objects are served through morning file paths.")
}

// UploadPresignURL refuses direct local uploads; the file domain service provides upload authorization.
func (s *Storage) UploadPresignURL(context.Context, string, int64) (string, error) {
	return "", errors.ErrUnavailable.New("Local uploads use morning upload authorization.")
}

// ID returns the storage configuration identifier bound to file metadata.
func (s *Storage) ID() string { return s.id }

// Type returns the backend type name.
func (s *Storage) Type() string { return "local" }
