// Package qiniu provides object storage through Qiniu Cloud Kodo.
package qiniu

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/qiniu/go-sdk/v7/auth/qbox"
	"github.com/qiniu/go-sdk/v7/storage"
	"github.com/qiniu/go-sdk/v7/storagev2/credentials"
	"github.com/qiniu/go-sdk/v7/storagev2/uploader"

	"github.com/vibeidle/morning/internal/base/conf"
)

type Storage struct {
	id         string
	accessKey  string
	secretKey  string
	bucketName string
	domain     string
	region     string
	expiration time.Duration
}

// New creates a storage client from configuration without performing object operations.
func New(id string, cfg conf.QiniuConfig) (*Storage, error) {
	if cfg.AccessKey == "" || cfg.SecretKey == "" {
		return nil, fmt.Errorf("access_key and secret_key are required")
	}
	if cfg.BucketName == "" {
		return nil, fmt.Errorf("bucket_name is required")
	}
	if cfg.Domain == "" {
		return nil, fmt.Errorf("domain is required for qiniu")
	}

	domain := cfg.Domain
	if domain[len(domain)-1] == '/' {
		domain = domain[:len(domain)-1]
	}
	if len(domain) > 4 && domain[:4] != "http" {
		domain = "http://" + domain
	}

	expiration := 7 * 24 * time.Hour
	if cfg.URLExpirationSeconds > 0 {
		expiration = time.Duration(cfg.URLExpirationSeconds) * time.Second
	}

	return &Storage{
		id:         id,
		accessKey:  cfg.AccessKey,
		secretKey:  cfg.SecretKey,
		bucketName: cfg.BucketName,
		domain:     domain,
		region:     cfg.Region,
		expiration: expiration,
	}, nil
}

// Upload writes an object through the Qiniu upload manager; the platform infers the media type.
func (st *Storage) Upload(ctx context.Context, objectID, _ string, body io.Reader) error {
	mac := credentials.NewCredentials(st.accessKey, st.secretKey)
	mgr := uploader.NewUploadManager(&uploader.UploadManagerOptions{
		Credentials: mac,
	})
	return mgr.UploadReader(ctx, body, &uploader.ObjectOptions{
		BucketName: st.bucketName,
		ObjectName: &objectID,
		FileName:   objectID,
	}, nil)
}

// Delete removes an object; Qiniu 612 means it is already absent, and SDK management APIs do not accept context.
func (st *Storage) Delete(_ context.Context, objectID string) error {
	mac := qbox.NewMac(st.accessKey, st.secretKey)
	mgr := storage.NewBucketManager(mac, st.storageCfg())
	err := mgr.Delete(st.bucketName, objectID)
	if info, ok := errors.AsType[*storage.ErrorInfo](err); ok && info.Code == 612 {
		return nil
	}
	return err
}

// Exist queries an object; Qiniu 612 means absent, and SDK management APIs do not accept context.
func (st *Storage) Exist(_ context.Context, objectID string) (bool, error) {
	mac := qbox.NewMac(st.accessKey, st.secretKey)
	mgr := storage.NewBucketManager(mac, st.storageCfg())
	_, err := mgr.Stat(st.bucketName, objectID)
	if err != nil {
		if e, ok := err.(*storage.ErrorInfo); ok && e.Code == 612 {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// DownloadURL generates a download URL; positive expireSeconds overrides the backend's default lifetime.
func (st *Storage) DownloadURL(_ context.Context, objectID string, expireSeconds int64) (string, error) {
	mac := qbox.NewMac(st.accessKey, st.secretKey)
	exp := st.expiration
	if expireSeconds > 0 {
		exp = time.Duration(expireSeconds) * time.Second
	}
	return storage.MakePrivateURL(mac, st.domain, objectID, time.Now().Add(exp).Unix()), nil
}

// UploadPresignURL returns a form upload token scoped to the bucket and object name; UploadURL provides the address.
func (st *Storage) UploadPresignURL(_ context.Context, objectID string, expireSeconds int64) (string, error) {
	mac := qbox.NewMac(st.accessKey, st.secretKey)
	exp := st.expiration
	if expireSeconds > 0 {
		exp = time.Duration(expireSeconds) * time.Second
	}
	policy := storage.PutPolicy{
		Scope:   st.bucketName + ":" + objectID,
		Expires: uint64(exp.Seconds()),
	}
	return policy.UploadToken(mac), nil
}

// ID returns the storage configuration identifier bound to file metadata.
func (st *Storage) ID() string { return st.id }

// Type returns the backend type name.
func (st *Storage) Type() string { return "qiniu" }

// storageCfg selects the Qiniu management API region, defaulting to East China when unspecified.
func (st *Storage) storageCfg() *storage.Config {
	cfg := &storage.Config{UseHTTPS: true, UseCdnDomains: true}
	switch st.region {
	case "z0":
		cfg.Zone = &storage.ZoneHuadong
	case "z1":
		cfg.Zone = &storage.ZoneHuabei
	case "z2":
		cfg.Zone = &storage.ZoneHuanan
	case "na0":
		cfg.Zone = &storage.ZoneBeimei
	case "as0":
		cfg.Zone = &storage.ZoneXinjiapo
	default:
		cfg.Zone = &storage.ZoneHuadong
	}
	return cfg
}

// Stat reads the actual object size; SDK management APIs do not accept context.
func (st *Storage) Stat(ctx context.Context, objectID string) (int64, string, error) {
	if err := ctx.Err(); err != nil {
		return 0, "", err
	}
	mgr := storage.NewBucketManager(qbox.NewMac(st.accessKey, st.secretKey), st.storageCfg())
	info, err := mgr.Stat(st.bucketName, objectID)
	return info.Fsize, info.MimeType, err
}

// UploadURL returns the configured region's HTTPS form upload URL for use with the UploadPresignURL token.
func (st *Storage) UploadURL() string {
	switch st.region {
	case "z1":
		return "https://upload-z1.qiniup.com"
	case "z2":
		return "https://upload-z2.qiniup.com"
	case "na0":
		return "https://upload-na0.qiniup.com"
	case "as0":
		return "https://upload-as0.qiniup.com"
	default:
		return "https://upload.qiniup.com"
	}
}

// PresignFormUpload builds the multipart form upload instructions for direct client uploads to Qiniu.
func (st *Storage) PresignFormUpload(ctx context.Context, objectID string, expireSeconds int64) (string, map[string]string, string, error) {
	token, err := st.UploadPresignURL(ctx, objectID, expireSeconds)
	if err != nil {
		return "", nil, "", err
	}
	return st.UploadURL(), map[string]string{"key": objectID, "token": token}, "file", nil
}
