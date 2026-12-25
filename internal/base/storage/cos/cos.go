// Package cos provides object storage through Tencent Cloud COS.
package cos

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/tencentyun/cos-go-sdk-v5"

	"github.com/vibeidle/morning/internal/base/conf"
)

type Storage struct {
	id         string
	client     *cos.Client
	secretID   string
	secretKey  string
	expiration time.Duration
}

// New creates a storage client from configuration without performing object operations.
func New(id string, cfg conf.COSConfig) (*Storage, error) {
	var bucketURL *url.URL
	var err error

	if cfg.UseAccelerate {
		bucketURL, err = url.Parse(fmt.Sprintf("https://%s-%s.cos.accelerate.myqcloud.com", cfg.BucketName, cfg.AppID))
	} else {
		scheme := "https"
		if !cfg.UseHTTPS {
			scheme = "http"
		}
		bucketURL, err = url.Parse(fmt.Sprintf("%s://%s-%s.cos.%s.myqcloud.com", scheme, cfg.BucketName, cfg.AppID, cfg.Region))
	}
	if err != nil {
		return nil, fmt.Errorf("failed to parse COS URL: %w", err)
	}

	client := cos.NewClient(&cos.BaseURL{BucketURL: bucketURL}, &http.Client{
		Transport: &cos.AuthorizationTransport{
			SecretID:  cfg.SecretID,
			SecretKey: cfg.SecretKey,
		},
	})

	expiration := 7 * 24 * time.Hour
	if cfg.URLExpirationSeconds > 0 {
		expiration = time.Duration(cfg.URLExpirationSeconds) * time.Second
	}

	return &Storage{
		id:         id,
		client:     client,
		secretID:   cfg.SecretID,
		secretKey:  cfg.SecretKey,
		expiration: expiration,
	}, nil
}

// Upload writes a complete object to the backend, preserving the caller-provided media type.
func (st *Storage) Upload(ctx context.Context, objectID, mimeType string, body io.Reader) error {
	_, err := st.client.Object.Put(ctx, objectID, body, &cos.ObjectPutOptions{
		ObjectPutHeaderOptions: &cos.ObjectPutHeaderOptions{ContentType: mimeType},
	})
	return err
}

// Delete removes the specified object; storage errors are preserved unless the backend explicitly reports it missing.
func (st *Storage) Delete(ctx context.Context, objectID string) error {
	_, err := st.client.Object.Delete(ctx, objectID)
	return err
}

// Exist checks whether an object exists without treating permission or connection errors as absence.
func (st *Storage) Exist(ctx context.Context, objectID string) (bool, error) {
	_, err := st.client.Object.Head(ctx, objectID, nil)
	if err != nil {
		if cos.IsNotFoundError(err) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// DownloadURL generates a download URL; positive expireSeconds overrides the backend's default lifetime.
func (st *Storage) DownloadURL(ctx context.Context, objectID string, expireSeconds int64) (string, error) {
	exp := st.expiration
	if expireSeconds > 0 {
		exp = time.Duration(expireSeconds) * time.Second
	}
	u, err := st.client.Object.GetPresignedURL(ctx, http.MethodGet, objectID, st.secretID, st.secretKey, exp, nil)
	if err != nil {
		return "", err
	}
	return u.String(), nil
}

// UploadPresignURL issues upload authorization for the specified object; positive expireSeconds overrides the default lifetime.
func (st *Storage) UploadPresignURL(ctx context.Context, objectID string, expireSeconds int64) (string, error) {
	exp := st.expiration
	if expireSeconds > 0 {
		exp = time.Duration(expireSeconds) * time.Second
	}
	u, err := st.client.Object.GetPresignedURL(ctx, http.MethodPut, objectID, st.secretID, st.secretKey, exp, nil)
	if err != nil {
		return "", err
	}
	return u.String(), nil
}

// ID returns the storage configuration identifier bound to file metadata.
func (st *Storage) ID() string { return st.id }

// Type returns the backend type name.
func (st *Storage) Type() string { return "cos" }

// Stat reads actual object metadata.
func (st *Storage) Stat(ctx context.Context, objectID string) (int64, string, error) {
	response, err := st.client.Object.Head(ctx, objectID, nil)
	if err != nil {
		return 0, "", err
	}
	size, err := strconv.ParseInt(response.Header.Get("Content-Length"), 10, 64)
	return size, response.Header.Get("Content-Type"), err
}
