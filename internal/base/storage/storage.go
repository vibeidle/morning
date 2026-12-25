// Package storage manages configured object storage backends and their credentials.
package storage

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	jsonv1 "encoding/json"
	json "encoding/json/v2"
	"io"
	"net/url"
	"path/filepath"
	"strings"

	"github.com/vibeidle/morning/pkg/errors"

	"github.com/vibeidle/morning/internal/base/conf"
	cosbackend "github.com/vibeidle/morning/internal/base/storage/cos"
	"github.com/vibeidle/morning/internal/base/storage/empty"
	"github.com/vibeidle/morning/internal/base/storage/local"
	ossbackend "github.com/vibeidle/morning/internal/base/storage/oss"
	qiniubackend "github.com/vibeidle/morning/internal/base/storage/qiniu"
	s3backend "github.com/vibeidle/morning/internal/base/storage/s3"
)

// DecodeConfig decodes a storage config object into a map that keeps numbers exactly as sent.
// Every admitting caller uses it, so HTTP and catalog writes accept the same configurations.
func DecodeConfig(raw []byte) (map[string]any, error) {
	decoder := jsonv1.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var out map[string]any
	if !bytes.HasPrefix(bytes.TrimSpace(raw), []byte("{")) || decoder.Decode(&out) != nil {
		return nil, errors.ErrInvalidArgument.New("Storage config must be a JSON object.")
	}
	return out, nil
}

const (
	TypeEmpty = "empty"
	TypeS3    = "s3"
	TypeOSS   = "oss"
	TypeCOS   = "cos"
	TypeQiniu = "qiniu"
	TypeLocal = "local"
)

// Object identifies a stored object.
type Object interface {
	ObjectID() string
	ObjectMimeType() string
}

// Backend is the storage backend interface.
type Backend interface {
	Upload(ctx context.Context, objectID, mimeType string, body io.Reader) error
	Delete(ctx context.Context, objectID string) error
	Exist(ctx context.Context, objectID string) (bool, error)
	DownloadURL(ctx context.Context, objectID string, expireSeconds int64) (string, error)
	UploadPresignURL(ctx context.Context, objectID string, expireSeconds int64) (string, error)
	Stat(ctx context.Context, objectID string) (size int64, mimeType string, err error)
	ID() string
	Type() string
}

// SecretFields returns credential fields for this configuration type; they must be redacted in public displays.
func SecretFields(kind string) []string {
	switch kind {
	case TypeS3:
		return []string{"secret_key", "session"}
	case TypeOSS, TypeCOS, TypeQiniu:
		return []string{"secret_key"}
	default:
		return nil
	}
}

// Normalize strictly parses configuration by type, rejecting unknown fields and mismatched values and filling all field zero values.
// The returned Config contains only keys declared for that type and can be compared or used to compute Hash directly.
func Normalize(item conf.StorageItem) (conf.StorageItem, error) {
	item.Type = strings.ToLower(strings.TrimSpace(item.Type))
	item.PublicDomain = strings.TrimSpace(item.PublicDomain)
	if item.PublicDomain != "" {
		u, err := url.Parse(item.PublicDomain)
		if err != nil || u.Host == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") || u.RawQuery != "" || u.Fragment != "" {
			return item, errors.ErrInvalidArgument.New("Invalid storage public domain.")
		}
		item.PublicDomain = strings.TrimRight(item.PublicDomain, "/")
	}
	typed, err := parseConfig(item)
	if err != nil {
		return item, err
	}
	data, err := jsonv1.Marshal(typed)
	if err != nil {
		return item, errors.ErrInvalidArgument.New("Invalid storage configuration.")
	}
	decoder := jsonv1.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var normalized map[string]any
	if err := decoder.Decode(&normalized); err != nil {
		return item, errors.ErrInvalidArgument.New("Invalid storage configuration.")
	}
	item.Config = normalized
	return item, nil
}

// Hash returns the hexadecimal SHA-256 digest of normalized type, public_domain, and config as JSON with sorted keys.
// The digest preserves the spelling of json.Number values.
func Hash(item conf.StorageItem) (string, error) {
	n, err := Normalize(item)
	if err != nil {
		return "", err
	}
	data, err := jsonv1.Marshal(map[string]any{"type": n.Type, "public_domain": n.PublicDomain, "config": n.Config})
	if err != nil {
		return "", errors.ErrInvalidArgument.New("Invalid storage configuration.")
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

// Probe writes a probe object using the given configuration, checks its size with Stat, then deletes it; it never enters a Service.
func Probe(ctx context.Context, item conf.StorageItem) error {
	backend, err := newBackendFromItem(item)
	if err != nil {
		return err
	}
	objectID := ".morning-probe-" + strings.ToLower(rand.Text())
	content := []byte("morning storage probe")
	if err := backend.Upload(ctx, objectID, "text/plain", bytes.NewReader(content)); err != nil {
		return errors.ErrUpstream.Wrap(err, "Storage write probe failed to upload the test object.")
	}
	size, _, statErr := backend.Stat(ctx, objectID)
	deleteErr := backend.Delete(ctx, objectID)
	if statErr != nil {
		return errors.ErrUpstream.Wrap(statErr, "Storage write probe could not read the test object.")
	}
	if size != int64(len(content)) {
		return errors.ErrUpstream.New("Storage write probe read a different object size.")
	}
	if deleteErr != nil {
		return errors.ErrUpstream.Wrap(deleteErr, "Storage write probe could not delete the test object.")
	}
	return nil
}

// decodeConfig preserves json.Number values as numbers and rejects unknown or mistyped fields without exposing configuration values.
func decodeConfig[T any](raw map[string]any) (T, error) {
	var cfg T
	if raw == nil {
		raw = map[string]any{}
	}
	data, err := jsonv1.Marshal(raw)
	if err != nil {
		return cfg, errors.ErrInvalidArgument.New("Invalid storage configuration.")
	}
	if err := json.Unmarshal(data, &cfg, json.RejectUnknownMembers(true)); err != nil {
		return cfg, errors.ErrInvalidArgument.New("Storage configuration contains unknown or mistyped fields.")
	}
	return cfg, nil
}

// parseConfig parses and validates connection parameters for the type, returning typed configuration.
func parseConfig(item conf.StorageItem) (any, error) {
	switch item.Type {
	case TypeS3:
		cfg, err := decodeConfig[conf.S3Config](item.Config)
		if err != nil {
			return nil, err
		}
		if cfg.BucketName == "" || cfg.Region == "" || (cfg.AccessKeyID == "") != (cfg.SecretKey == "") || !validExpiration(cfg.URLExpirationSeconds) || (cfg.Endpoint != "" && !validOrigin(cfg.Endpoint)) {
			return nil, errors.ErrInvalidArgument.New("Invalid S3 storage configuration.")
		}
		return cfg, nil
	case TypeOSS:
		cfg, err := decodeConfig[conf.OSSConfig](item.Config)
		if err != nil {
			return nil, err
		}
		if cfg.BucketName == "" || cfg.Endpoint == "" || cfg.AccessKeyID == "" || cfg.AccessKeySecret == "" || !validExpiration(cfg.URLExpirationSeconds) {
			return nil, errors.ErrInvalidArgument.New("Invalid OSS storage configuration.")
		}
		return cfg, nil
	case TypeCOS:
		cfg, err := decodeConfig[conf.COSConfig](item.Config)
		if err != nil {
			return nil, err
		}
		if cfg.BucketName == "" || cfg.AppID == "" || cfg.Region == "" || cfg.SecretID == "" || cfg.SecretKey == "" || !validExpiration(cfg.URLExpirationSeconds) {
			return nil, errors.ErrInvalidArgument.New("Invalid COS storage configuration.")
		}
		return cfg, nil
	case TypeQiniu:
		cfg, err := decodeConfig[conf.QiniuConfig](item.Config)
		if err != nil {
			return nil, err
		}
		if cfg.BucketName == "" || cfg.Domain == "" || cfg.AccessKey == "" || cfg.SecretKey == "" || !validExpiration(cfg.URLExpirationSeconds) {
			return nil, errors.ErrInvalidArgument.New("Invalid Qiniu storage configuration.")
		}
		return cfg, nil
	case TypeLocal:
		cfg, err := decodeConfig[conf.LocalConfig](item.Config)
		if err != nil {
			return nil, err
		}
		if cfg.BasePath == "" || !filepath.IsAbs(cfg.BasePath) {
			return nil, errors.ErrInvalidArgument.New("Local storage requires an absolute base_path.")
		}
		cfg.BasePath = filepath.Clean(cfg.BasePath)
		return cfg, nil
	case TypeEmpty:
		return struct{}{}, nil
	default:
		return nil, errors.ErrInvalidArgument.New("Unknown storage backend type.")
	}
}

// newBackendFromItem does not disguise configuration errors as unconfigured storage.
func newBackendFromItem(item conf.StorageItem) (Backend, error) {
	item.Type = strings.ToLower(strings.TrimSpace(item.Type))
	typed, err := parseConfig(item)
	if err != nil {
		return nil, err
	}
	switch cfg := typed.(type) {
	case conf.S3Config:
		return s3backend.New(item.ID, cfg)
	case conf.OSSConfig:
		return ossbackend.New(item.ID, cfg)
	case conf.COSConfig:
		return cosbackend.New(item.ID, cfg)
	case conf.QiniuConfig:
		return qiniubackend.New(item.ID, cfg)
	case conf.LocalConfig:
		return local.New(item.ID, cfg)
	default:
		return empty.New(item.ID, "")
	}
}

// validExpiration checks signature lifetimes in seconds; zero uses the backend default.
func validExpiration(seconds int64) bool { return seconds >= 0 && seconds <= 604800 }

// validOrigin checks HTTP(S) storage addresses without paths, credentials, queries, or fragments.
func validOrigin(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Host != "" && u.User == nil && (u.Scheme == "http" || u.Scheme == "https") && u.RawQuery == "" && u.Fragment == "" && (u.Path == "" || u.Path == "/")
}
