// Package s3 provides object storage through S3-compatible services.
package s3

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/vibeidle/morning/internal/base/conf"
)

type Storage struct {
	id         string
	client     *s3.Client
	bucketName string
	expiration time.Duration
}

// New creates a storage client from configuration without performing object operations.
func New(id string, cfg conf.S3Config) (*Storage, error) {
	var optFns []func(*config.LoadOptions) error
	optFns = append(optFns, config.WithRegion(cfg.Region))
	optFns = append(optFns, config.WithRequestChecksumCalculation(0))
	optFns = append(optFns, config.WithResponseChecksumValidation(0))

	if cfg.AccessKeyID != "" && cfg.SecretKey != "" {
		optFns = append(optFns, config.WithCredentialsProvider(
			credentials.NewStaticCredentialsProvider(cfg.AccessKeyID, cfg.SecretKey, cfg.Session),
		))
	}

	awsCfg, err := config.LoadDefaultConfig(context.TODO(), optFns...)
	if err != nil {
		return nil, fmt.Errorf("failed to load AWS config: %w", err)
	}

	s3Opts := s3.Options{
		Region:           cfg.Region,
		Credentials:      awsCfg.Credentials,
		RetryMaxAttempts: 1,
		UsePathStyle:     cfg.UsePathStyle,
	}
	if cfg.Endpoint != "" {
		s3Opts.BaseEndpoint = aws.String(cfg.Endpoint)
		if strings.Contains(cfg.Endpoint, "r2.cloudflarestorage.com") {
			s3Opts.UsePathStyle = true
		}
	}

	expiration := 7 * 24 * time.Hour
	if cfg.URLExpirationSeconds > 0 {
		expiration = time.Duration(cfg.URLExpirationSeconds) * time.Second
	}

	return &Storage{
		id:         id,
		client:     s3.New(s3Opts),
		bucketName: cfg.BucketName,
		expiration: expiration,
	}, nil
}

// Upload writes a complete object to the backend, preserving the caller-provided media type.
func (st *Storage) Upload(ctx context.Context, objectID, mimeType string, body io.Reader) error {
	_, err := st.client.PutObject(ctx, &s3.PutObjectInput{
		Bucket:      aws.String(st.bucketName),
		Key:         aws.String(objectID),
		Body:        body,
		ContentType: aws.String(mimeType),
	}, s3.WithAPIOptions(v4.SwapComputePayloadSHA256ForUnsignedPayloadMiddleware))
	return err
}

// Delete removes the specified object; storage errors are preserved unless the backend explicitly reports it missing.
func (st *Storage) Delete(ctx context.Context, objectID string) error {
	_, err := st.client.DeleteObject(ctx, &s3.DeleteObjectInput{
		Bucket: aws.String(st.bucketName),
		Key:    aws.String(objectID),
	})
	return err
}

// Exist checks whether an object exists without treating permission or connection errors as absence.
func (st *Storage) Exist(ctx context.Context, objectID string) (bool, error) {
	_, err := st.client.HeadObject(ctx, &s3.HeadObjectInput{
		Bucket: aws.String(st.bucketName),
		Key:    aws.String(objectID),
	})
	if err != nil {
		if _, ok := errors.AsType[*types.NotFound](err); ok {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// DownloadURL generates a download URL; positive expireSeconds overrides the backend's default lifetime.
func (st *Storage) DownloadURL(ctx context.Context, objectID string, expireSeconds int64) (string, error) {
	presignClient := s3.NewPresignClient(st.client, func(po *s3.PresignOptions) {
		po.ClientOptions = append(po.ClientOptions, func(o *s3.Options) {
			o.HTTPSignerV4 = &v4.Signer{}
		})
	})
	exp := st.expiration
	if expireSeconds > 0 {
		exp = time.Duration(expireSeconds) * time.Second
	}
	req, err := presignClient.PresignGetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(st.bucketName),
		Key:    aws.String(objectID),
	}, func(opts *s3.PresignOptions) {
		opts.Expires = exp
	})
	if err != nil {
		return "", err
	}
	return req.URL, nil
}

// UploadPresignURL issues upload authorization for the specified object; positive expireSeconds overrides the default lifetime.
func (st *Storage) UploadPresignURL(ctx context.Context, objectID string, expireSeconds int64) (string, error) {
	presignClient := s3.NewPresignClient(st.client)
	exp := st.expiration
	if expireSeconds > 0 {
		exp = time.Duration(expireSeconds) * time.Second
	}
	req, err := presignClient.PresignPutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String(st.bucketName),
		Key:    aws.String(objectID),
	}, func(opts *s3.PresignOptions) {
		opts.Expires = exp
	})
	if err != nil {
		return "", err
	}
	return req.URL, nil
}

// ID returns the storage configuration identifier bound to file metadata.
func (st *Storage) ID() string { return st.id }

// Type returns the backend type name.
func (st *Storage) Type() string { return "s3" }

// Stat reads actual object size and MIME type; upload confirmation does not trust client declarations.
func (st *Storage) Stat(ctx context.Context, objectID string) (int64, string, error) {
	result, err := st.client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String(st.bucketName), Key: aws.String(objectID)})
	if err != nil {
		return 0, "", err
	}
	return aws.ToInt64(result.ContentLength), aws.ToString(result.ContentType), nil
}
