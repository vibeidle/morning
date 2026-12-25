// Package oss provides object storage through Alibaba Cloud OSS.
package oss

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"time"

	"github.com/aliyun/aliyun-oss-go-sdk/oss"

	"github.com/vibeidle/morning/internal/base/conf"
)

type Storage struct {
	id         string
	bucket     *oss.Bucket
	expiration time.Duration
}

// New creates a storage client from configuration without performing object operations.
func New(id string, cfg conf.OSSConfig) (*Storage, error) {
	client, err := oss.New(cfg.Endpoint, cfg.AccessKeyID, cfg.AccessKeySecret)
	if err != nil {
		return nil, fmt.Errorf("failed to create OSS client: %w", err)
	}
	bucket, err := client.Bucket(cfg.BucketName)
	if err != nil {
		return nil, fmt.Errorf("failed to get OSS bucket: %w", err)
	}
	expiration := 7 * 24 * time.Hour
	if cfg.URLExpirationSeconds > 0 {
		expiration = time.Duration(cfg.URLExpirationSeconds) * time.Second
	}
	return &Storage{id: id, bucket: bucket, expiration: expiration}, nil
}

// Upload writes a complete object to the backend, preserving the caller-provided media type.
func (st *Storage) Upload(ctx context.Context, objectID, mimeType string, body io.Reader) error {
	return st.bucket.PutObject(objectID, body, oss.ContentType(mimeType), oss.WithContext(ctx))
}

// Delete removes the specified object; storage errors are preserved unless the backend explicitly reports it missing.
func (st *Storage) Delete(ctx context.Context, objectID string) error {
	return st.bucket.DeleteObject(objectID, oss.WithContext(ctx))
}

// Exist checks whether an object exists without treating permission or connection errors as absence.
func (st *Storage) Exist(ctx context.Context, objectID string) (bool, error) {
	return st.bucket.IsObjectExist(objectID, oss.WithContext(ctx))
}

// DownloadURL generates a download URL; positive expireSeconds overrides the backend's default lifetime.
func (st *Storage) DownloadURL(_ context.Context, objectID string, expireSeconds int64) (string, error) {
	exp := st.expiration
	if expireSeconds > 0 {
		exp = time.Duration(expireSeconds) * time.Second
	}
	return st.bucket.SignURL(objectID, oss.HTTPGet, int64(exp.Seconds()))
}

// UploadPresignURL issues upload authorization for the specified object; positive expireSeconds overrides the default lifetime.
func (st *Storage) UploadPresignURL(_ context.Context, objectID string, expireSeconds int64) (string, error) {
	exp := st.expiration
	if expireSeconds > 0 {
		exp = time.Duration(expireSeconds) * time.Second
	}
	return st.bucket.SignURL(objectID, oss.HTTPPut, int64(exp.Seconds()))
}

// ID returns the storage configuration identifier bound to file metadata.
func (st *Storage) ID() string { return st.id }

// Type returns the backend type name.
func (st *Storage) Type() string { return "oss" }

// Stat reads actual object metadata.
func (st *Storage) Stat(ctx context.Context, objectID string) (int64, string, error) {
	header, err := st.bucket.GetObjectDetailedMeta(objectID, oss.WithContext(ctx))
	if err != nil {
		return 0, "", err
	}
	size, err := strconv.ParseInt(header.Get("Content-Length"), 10, 64)
	return size, header.Get("Content-Type"), err
}
