// Package empty provides an unavailable backend when storage is not configured.
package empty

import (
	"context"
	stderrors "errors"
	"io"

	"github.com/vibeidle/morning/pkg/errors"
)

var errNotConfigured = stderrors.New("storage not configured")

func notConfiguredError() error {
	return errors.ErrUnavailable.Wrap(errNotConfigured, "storage not configured")
}

type Storage struct {
	id   string
	info string
}

// New creates a placeholder backend for unconfigured storage; all object operations return unavailable.
func New(id, info string) (*Storage, error) {
	return &Storage{id: id, info: info}, nil
}

// Upload returns a storage-not-configured error without consuming upload content.
func (s *Storage) Upload(ctx context.Context, objectID, mimeType string, body io.Reader) error {
	return notConfiguredError()
}

// Delete returns a storage-not-configured error without claiming the object was deleted.
func (s *Storage) Delete(ctx context.Context, objectID string) error {
	return notConfiguredError()
}

// Exist returns a storage-not-configured error without inferring object state.
func (s *Storage) Exist(ctx context.Context, objectID string) (bool, error) {
	return false, notConfiguredError()
}

// DownloadURL returns a storage-not-configured error.
func (s *Storage) DownloadURL(ctx context.Context, objectID string, expireSeconds int64) (string, error) {
	return "", notConfiguredError()
}

// UploadPresignURL returns a storage-not-configured error.
func (s *Storage) UploadPresignURL(ctx context.Context, objectID string, expireSeconds int64) (string, error) {
	return "", notConfiguredError()
}

// ID returns the storage configuration identifier bound to file metadata.
func (s *Storage) ID() string { return s.id }

// Type returns the backend type name.
func (s *Storage) Type() string { return "empty" }

// Stat returns a storage-not-configured error.
func (s *Storage) Stat(context.Context, string) (int64, string, error) {
	return 0, "", notConfiguredError()
}
