package storage

import (
	"context"
	"io"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/aliyun/aliyun-oss-go-sdk/oss"
	"github.com/aws/smithy-go"
	"github.com/tencentyun/cos-go-sdk-v5"

	"github.com/vibeidle/morning/internal/base/conf"
	"github.com/vibeidle/morning/pkg/errors"
)

var ErrStorageNotFound = errors.Define("storage.not_found", errors.Unavailable, "storage not found", "")

// PresignedUpload describes how a client uploads an object directly to a storage backend.
type PresignedUpload struct {
	URL       string
	Method    string
	Fields    map[string]string
	FileField string
	Local     bool
}

// formUploadBackend is implemented by backends that accept multipart POST form uploads.
type formUploadBackend interface {
	PresignFormUpload(ctx context.Context, objectID string, expireSeconds int64) (url string, fields map[string]string, fileField string, err error)
}

// localFileBackend is implemented by local backends that serve objects directly from disk.
type localFileBackend interface {
	Open(ctx context.Context, objectID string) (*os.File, error)
}

// Service manages multiple storage backends; callers provide configuration, and Reload atomically replaces the entire set.
// Each call reads one snapshot; operations in progress during replacement continue using the old backend.
type Service struct {
	current atomic.Pointer[snapshot]
}

// snapshot is a validated set of configurations, backends, and the current write target, read-only after construction.
type snapshot struct {
	activeID string
	configs  map[string]conf.StorageItem
	backends map[string]Backend
}

// NewService creates a storage service; Default selects the write target, or the first item when omitted.
func NewService(cfg conf.StorageConfig) (*Service, error) {
	s := &Service{}
	if err := s.Reload(cfg); err != nil {
		return nil, err
	}
	return s, nil
}

// Reload validates and constructs all backends before atomic replacement; any failure preserves the original snapshot.
func (s *Service) Reload(cfg conf.StorageConfig) error {
	if len(cfg.Items) == 0 {
		return errors.ErrUnavailable.New("storage config not found")
	}
	next := &snapshot{configs: make(map[string]conf.StorageItem, len(cfg.Items)), backends: make(map[string]Backend, len(cfg.Items))}
	for _, item := range cfg.Items {
		if item.ID == "" {
			return errors.ErrInvalidArgument.New("Storage ID is required.")
		}
		if _, ok := next.configs[item.ID]; ok {
			return errors.ErrInvalidArgument.New("Duplicate storage ID.")
		}
		normalized, err := Normalize(item)
		if err != nil {
			return err
		}
		backend, err := newBackendFromItem(normalized)
		if err != nil {
			return err
		}
		next.configs[item.ID] = normalized
		next.backends[item.ID] = backend
	}
	next.activeID = cfg.Default
	if next.activeID == "" {
		next.activeID = cfg.Items[0].ID
	}
	if _, ok := next.configs[next.activeID]; !ok {
		return ErrStorageNotFound
	}
	s.current.Store(next)
	return nil
}

// GetBackend returns a validated backend; empty ID uses the current write target, and unknown IDs do not fall back.
func (s *Service) GetBackend(configID string) Backend {
	snap := s.current.Load()
	if configID == "" {
		configID = snap.activeID
	}
	return snap.backends[configID]
}

// ActiveID returns the write target ID for new files.
func (s *Service) ActiveID() string { return s.current.Load().activeID }

// Upload writes an object to the specified storage; unknown storage IDs return an error.
func (s *Service) Upload(ctx context.Context, obj Object, storageID string, body io.Reader) error {
	st := s.GetBackend(storageID)
	if st == nil {
		return ErrStorageNotFound
	}
	return st.Upload(ctx, obj.ObjectID(), obj.ObjectMimeType(), body)
}

// Delete removes an object from the specified storage, preserving deletion errors for the caller.
func (s *Service) Delete(ctx context.Context, obj Object, storageID string) error {
	st := s.GetBackend(storageID)
	if st == nil {
		return ErrStorageNotFound
	}
	return st.Delete(ctx, obj.ObjectID())
}

// IsObjectNotFound recognizes explicit cloud object absence. Local and Qiniu deletes already succeed for absent objects.
func IsObjectNotFound(err error) bool {
	if api, ok := errors.AsType[smithy.APIError](err); ok {
		return api.ErrorCode() == "NoSuchKey"
	}
	if api, ok := errors.AsType[oss.ServiceError](err); ok {
		return api.Code == "NoSuchKey"
	}
	api, ok := errors.AsType[*cos.ErrorResponse](err)
	return ok && api.Code == "NoSuchKey"
}

// Exist queries an object in the specified storage; unknown storage IDs return an error.
func (s *Service) Exist(ctx context.Context, obj Object, storageID string) (bool, error) {
	st := s.GetBackend(storageID)
	if st == nil {
		return false, ErrStorageNotFound
	}
	return st.Exist(ctx, obj.ObjectID())
}

// DownloadURL prefers a public domain; otherwise, the object's owning storage generates the download URL.
func (s *Service) DownloadURL(ctx context.Context, obj Object, storageID string, expireSeconds int64) (string, error) {
	snap := s.current.Load()
	if storageID == "" {
		storageID = snap.activeID
	}
	if item, ok := snap.configs[storageID]; ok && item.PublicDomain != "" {
		return strings.TrimRight(item.PublicDomain, "/") + "/" + obj.ObjectID(), nil
	}
	st := snap.backends[storageID]
	if st == nil {
		return "", ErrStorageNotFound
	}
	return st.DownloadURL(ctx, obj.ObjectID(), expireSeconds)
}

// DownloadAddress behaves like DownloadURL and includes the signed URL's expiry time; public domains are permanent with zero expiry.
// expireSeconds must be positive, and the signature lifetime must match the returned expiry time.
func (s *Service) DownloadAddress(ctx context.Context, obj Object, storageID string, expireSeconds int64) (string, time.Time, error) {
	if expireSeconds <= 0 {
		return "", time.Time{}, errors.ErrInvalidArgument
	}
	snap := s.current.Load()
	if storageID == "" {
		storageID = snap.activeID
	}
	if item, ok := snap.configs[storageID]; ok && item.PublicDomain != "" {
		return strings.TrimRight(item.PublicDomain, "/") + "/" + obj.ObjectID(), time.Time{}, nil
	}
	st := snap.backends[storageID]
	if st == nil {
		return "", time.Time{}, ErrStorageNotFound
	}
	expires := time.Now().Add(time.Duration(expireSeconds) * time.Second).UTC().Truncate(time.Second)
	target, err := st.DownloadURL(ctx, obj.ObjectID(), expireSeconds)
	return target, expires, err
}

// UploadPresignURL returns upload authorization from the object's owning storage without changing backends.
func (s *Service) UploadPresignURL(ctx context.Context, obj Object, storageID string, expireSeconds int64) (string, error) {
	st := s.GetBackend(storageID)
	if st == nil {
		return "", ErrStorageNotFound
	}
	return st.UploadPresignURL(ctx, obj.ObjectID(), expireSeconds)
}

// PresignUpload returns backend-specific upload instructions without leaking concrete backend types to callers.
func (s *Service) PresignUpload(ctx context.Context, obj Object, storageID string, expireSeconds int64) (PresignedUpload, error) {
	st := s.GetBackend(storageID)
	if st == nil {
		return PresignedUpload{}, ErrStorageNotFound
	}
	if st.Type() == TypeLocal {
		return PresignedUpload{Local: true}, nil
	}
	if form, ok := st.(formUploadBackend); ok {
		target, fields, fileField, err := form.PresignFormUpload(ctx, obj.ObjectID(), expireSeconds)
		if err != nil {
			return PresignedUpload{}, err
		}
		return PresignedUpload{URL: target, Method: "POST", Fields: fields, FileField: fileField}, nil
	}
	target, err := st.UploadPresignURL(ctx, obj.ObjectID(), expireSeconds)
	if err != nil {
		return PresignedUpload{}, err
	}
	return PresignedUpload{URL: target, Method: "PUT"}, nil
}

// IsLocal reports whether storageID refers to a local disk-backed storage backend.
func (s *Service) IsLocal(storageID string) bool {
	_, ok := s.GetBackend(storageID).(localFileBackend)
	return ok
}

// OpenLocal opens an object directly from a local storage backend. It returns ok=false when storageID is absent or non-local.
func (s *Service) OpenLocal(ctx context.Context, obj Object, storageID string) (*os.File, bool, error) {
	opener, ok := s.GetBackend(storageID).(localFileBackend)
	if !ok {
		return nil, false, nil
	}
	file, err := opener.Open(ctx, obj.ObjectID())
	return file, true, err
}
