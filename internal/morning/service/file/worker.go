package file

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"math"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/rs/zerolog"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/publicnet"
	"github.com/vibeidle/morning/internal/base/storage"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/xlog"
)

// checkFileExistsWithRetry retries existence checks to handle S3 consistency delays or network instability.
// Wait n*500ms before retry n; both absence and errors are retryable, and only the final attempt's error is returned.
// ctx cancellation interrupts retry waits and returns ctx.Err(); the first attempt still calls the backend.
func (s *Service) checkFileExistsWithRetry(ctx context.Context, backend storage.Backend, objectID string, maxAttempts int) (bool, error) {
	for attempt := range maxAttempts {
		if attempt > 0 {
			delay := time.Duration(attempt) * 500 * time.Millisecond
			select {
			case <-ctx.Done():
				return false, ctx.Err()
			case <-time.After(delay):
			}
		}

		exists, err := backend.Exist(ctx, objectID)
		if err != nil {
			if attempt == maxAttempts-1 {
				return false, err
			}
			continue
		}
		if exists {
			return true, nil
		}
		if attempt < maxAttempts-1 {
			zerolog.Ctx(ctx).Debug().Str("object_id", objectID).Int("attempt", attempt+1).Msg("file not found, retrying")
		}
	}
	return false, nil
}

// initFile validates metadata and fills ID, time, extension, and MIME defaults.
func (s *Service) initFile(file *model.File) error {
	if file == nil {
		return errors.ErrInvalidArgument
	}
	if file.Size < 0 || file.Size > model.MaxFileSize || len(file.Name) > 255 || len(file.MimeType) > 255 || strings.ContainsAny(file.Name, "\x00/\\") {
		return errors.ErrInvalidArgument.New("Invalid file metadata.")
	}

	if file.ID == "" {
		file.ID = base.NewFileID()
	}
	if err := file.ID.Validate(); err != nil {
		return err
	}
	file.Role = model.FileRoleManaged
	file.ChannelID = ""
	file.OriginKind = model.FileOriginLocal
	file.OriginChannelID = ""
	file.InstanceID = s.instanceID
	now := sqltype.NormalizeTime(time.Now())
	if file.CreatedAt.IsZero() {
		file.CreatedAt = now
	}
	file.UpdatedAt = now

	if file.Name != "" && file.Ext == "" {
		file.Ext = filepath.Ext(file.Name)
	}
	if file.MimeType == "" {
		file.MimeType = mime.TypeByExtension(file.Ext)
		if file.MimeType == "" {
			file.MimeType = "application/octet-stream"
		}
	}
	if len(file.Ext) > 20 || strings.ContainsAny(file.Ext, "/\\") {
		return errors.ErrInvalidArgument
	}
	return nil
}

// uploadWorker consumes URL upload tasks and releases in-memory scheduling markers on completion.
func (s *Service) uploadWorker(id int) {
	zerolog.Ctx(s.ctx).Debug().Int("worker", id).Msg("file upload worker started")
	for {
		select {
		case task := <-s.uploadQueue:
			s.processUploadTask(task)
			s.mu.Lock()
			delete(s.scheduled, task.file.ID)
			s.mu.Unlock()
		case <-s.ctx.Done():
			zerolog.Ctx(s.ctx).Debug().Int("worker", id).Msg("file upload worker stopped")
			return
		}
	}
}

// recoverPending discovers persisted pending uploads by page; full queues defer them until the next scan.
func (s *Service) recoverPending(ctx context.Context) {
	var after base.FileID
	pageSize := cap(s.uploadQueue)
	for {
		files, err := s.db.PendingFiles(ctx, after, pageSize)
		if err != nil {
			if ctx.Err() == nil {
				xlog.WithError(zerolog.Ctx(ctx).Error(), err).Msg("recover pending files")
			}
			return
		}
		for _, f := range files {
			after = f.ID
			s.mu.Lock()
			already := s.scheduled[f.ID]
			if !already {
				s.scheduled[f.ID] = true
			}
			s.mu.Unlock()
			if already {
				continue
			}
			select {
			case s.uploadQueue <- &uploadTask{file: &f, urlStr: f.URL}:
			case <-ctx.Done():
				return
			default:
				s.mu.Lock()
				delete(s.scheduled, f.ID)
				s.mu.Unlock()
				return
			}
		}
		if len(files) < pageSize {
			break
		}
	}

	s.cleanupTimedOutFiles(ctx)
}

// cleanupTimedOutFiles removes timed-out pending and failed files, deleting storage objects and database records.
func (s *Service) cleanupTimedOutFiles(ctx context.Context) {
	if s.setting == nil {
		return
	}
	failedThisSweep := make(map[base.FileID]bool)
	cleanup := func(key string, defaultValue int, unit time.Duration, status int) {
		retention, err := s.setting.GetInt(ctx, key, defaultValue)
		if err == nil && int64(retention) > math.MaxInt64/int64(unit) {
			err = errors.ErrInternal.New("Retention exceeds the supported duration.")
		}
		if err != nil {
			if ctx.Err() == nil {
				xlog.WithError(zerolog.Ctx(ctx).Warn(), err).Str("setting", key).Msg("skipping file cleanup")
			}
			return
		}
		if retention > 0 {
			s.cleanupFiles(ctx, db.FileCleanupFilter{Status: status, Before: time.Now().Add(-time.Duration(retention) * unit)}, failedThisSweep)
		}
	}
	cleanup(model.SettingFileCleanupPendingHours, 24, time.Hour, model.FileStatusPending)
	cleanup(model.SettingFileCleanupFailedDays, 7, 24*time.Hour, model.FileStatusFailed)
	s.cleanupFiles(ctx, db.FileCleanupFilter{Status: model.FileStatusPending, Before: time.Now().Add(-time.Hour), EmptyURL: true}, failedThisSweep)
}

func (s *Service) cleanupFiles(ctx context.Context, filter db.FileCleanupFilter, failedThisSweep map[base.FileID]bool) {
	ids, err := s.db.CleanupFileIDs(ctx, filter, 100)
	if err != nil {
		if ctx.Err() == nil {
			xlog.WithError(zerolog.Ctx(ctx).Error(), err).Int("status", filter.Status).Msg("query timed out files")
		}
		return
	}

	count := 0
	for _, fileID := range ids {
		if ctx.Err() != nil {
			return
		}
		if failedThisSweep[fileID] {
			continue
		}
		if err := s.cleanupFile(ctx, fileID, filter); err == nil {
			count++
		} else if !errors.Is(err, errors.ErrNotFound) && ctx.Err() == nil {
			failedThisSweep[fileID] = true
			xlog.WithError(zerolog.Ctx(ctx).Warn(), err).Str("file_id", string(fileID)).Msg("clean up timed out file")
		}
	}
	if count > 0 {
		zerolog.Ctx(ctx).Info().Int("count", count).Int("status", filter.Status).Msg("cleaned up timed out files")
	}
}

func (s *Service) cleanupFile(ctx context.Context, fileID base.FileID, filter db.FileCleanupFilter) error {
	unlock := s.lock(fileID)
	defer unlock()
	file, err := s.db.CleanupFile(ctx, fileID, filter)
	if err != nil {
		return err
	}
	storageIDs, err := s.db.CleanupStorageIDs(ctx, file)
	if err != nil {
		return err
	}
	for _, storageID := range storageIDs {
		if err := s.storage.Delete(ctx, file, storageID); err != nil && !storage.IsObjectNotFound(err) {
			return err
		}
	}
	return s.db.DeleteCleanupFile(ctx, fileID, filter)
}

// processUploadTask locks the file and rechecks its status, persisting the result after upload; shutdown leaves it pending.
// A successful transfer clears the source URL; subsequent reads use storage.
func (s *Service) processUploadTask(task *uploadTask) {
	ctx := s.ctx
	unlock := s.lock(task.file.ID)
	defer unlock()
	file, err := s.Get(ctx, task.file.ID)
	if err != nil || file.Status != model.FileStatusPending {
		return
	}

	result, err := s.downloadAndUploadWithRetry(ctx, file, task.urlStr)
	if err != nil {
		xlog.WithError(zerolog.Ctx(ctx).Error(), err).Str("file_id", string(file.ID)).Msg("upload task failed")
		if ctx.Err() != nil {
			return
		}
		if writeErr := s.recordUploadFailure(ctx, file, err); writeErr != nil {
			xlog.WithError(zerolog.Ctx(ctx).Error(), writeErr).Msg("persist failed upload")
		}

		return
	}

	fields := map[string]any{
		"name":      result.Name,
		"size":      result.Size,
		"mime_type": result.MimeType,
		"hash":      result.Hash,
		"ext":       result.Ext,
		"url":       "",
	}
	if err := s.db.UpdateFileStatus(ctx, file.ID, model.FileStatusSuccess, fields); err != nil {
		xlog.WithError(zerolog.Ctx(ctx).Error(), err).Str("file_id", string(file.ID)).Msg("failed to update file after upload")
	}
}

// recordUploadFailure preserves extra source metadata and records failure reason and time, without saving raw errors that may contain URL credentials.
func (s *Service) recordUploadFailure(ctx context.Context, file *model.File, cause error) error {
	var extra map[string]any
	if !file.Extra.IsSQLNull() {
		var err error
		extra, err = file.Extra.Decode[map[string]any]()
		if err != nil {
			return err
		}
	}
	if extra == nil {
		extra = make(map[string]any)
	}
	extra["upload_error"] = errors.Describe(cause).Message
	extra["failed_at"] = sqltype.NormalizeTime(time.Now())
	value, err := sqltype.EncodeJSON(extra)
	if err != nil {
		return err
	}
	return s.db.UpdateFileStatus(ctx, file.ID, model.FileStatusFailed, map[string]any{"extra": value})
}

// downloadAndUploadWithRetry retries recoverable errors with exponential backoff, preserving cancellation and permission failures.
func (s *Service) downloadAndUploadWithRetry(ctx context.Context, file *model.File, urlStr string) (*model.File, error) {
	var lastErr error
	for attempt := 0; attempt <= s.maxRetries; attempt++ {
		if attempt > 0 {
			delay := time.Duration(math.Pow(2, float64(attempt-1))) * baseRetryDelay
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-s.stopChan:
				return nil, context.Canceled
			case <-time.After(delay):
			}
		}

		result, err := s.downloadAndUpload(ctx, file, urlStr)
		if err == nil {
			return result, nil
		}
		lastErr = err

		if !shouldRetry(err, attempt, s.maxRetries) {
			break
		}
		xlog.WithError(zerolog.Ctx(ctx).Warn(), err).Int("attempt", attempt+1).Msg("download failed, retrying")
	}
	return nil, lastErr
}

// downloadAndUpload downloads to a temporary file with a deadline, validates size, computes the hash, and uploads.
func (s *Service) downloadAndUpload(ctx context.Context, file *model.File, urlStr string) (*model.File, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", urlStr, nil)
	if err != nil {
		return nil, err
	}
	resp, err := publicnet.DoWithIdleTimeout(s.client, req, downloadTimeout)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download failed: %s", resp.Status)
	}

	if file.MimeType == "" || file.MimeType == "application/octet-stream" {
		ct := resp.Header.Get("Content-Type")
		if ct != "" && ct != "application/octet-stream" {
			file.MimeType = ct
		}
	}
	if resp.ContentLength > model.MaxFileSize {
		return nil, errors.ErrInvalidArgument.New("File exceeds 2 GiB.")
	}

	tmpFile, err := os.OpenFile(filepath.Join(os.TempDir(), "morning-download-"+rand.Text()), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	defer os.Remove(tmpFile.Name())
	defer tmpFile.Close()

	hasher := sha256.New()
	buffered := bufio.NewReaderSize(resp.Body, bufferSize)
	size, err := io.Copy(tmpFile, io.TeeReader(io.LimitReader(buffered, model.MaxFileSize+1), hasher))
	if err != nil {
		return nil, err
	}
	if size > model.MaxFileSize {
		return nil, errors.ErrInvalidArgument.New("File exceeds 2 GiB.")
	}
	file.Size = size
	file.Hash = hex.EncodeToString(hasher.Sum(nil))

	if file.MimeType == "" || file.MimeType == "application/octet-stream" {
		if _, err := tmpFile.Seek(0, 0); err == nil {
			buf := make([]byte, 512)
			if n, _ := tmpFile.Read(buf); n > 0 {
				file.MimeType = http.DetectContentType(buf[:n])
			}
		}
	}

	if _, err := tmpFile.Seek(0, 0); err != nil {
		return nil, err
	}
	if file.Ext == "" {
		if exts, err := mime.ExtensionsByType(file.MimeType); err == nil && len(exts) > 0 {
			file.Ext = exts[0]
		}
	}

	storageID := file.PrimaryStorageID
	if err := s.storage.Upload(ctx, file, storageID, tmpFile); err != nil {
		return nil, err
	}
	file.PrimaryStorageID = storageID
	return file, nil
}

// preloadFileInfo tries to fill metadata from the URL and HEAD; failure does not prevent background downloading.
func (s *Service) preloadFileInfo(ctx context.Context, file *model.File, urlStr string) {
	if file.Name == "" {
		if u, err := url.Parse(urlStr); err == nil {
			name := path.Base(u.Path)
			if name != "." && name != "/" {
				file.Name = name
				file.Ext = path.Ext(name)
			}
		}
	}
	headCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(headCtx, "HEAD", urlStr, nil)
	if err != nil {
		return
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return
	}
	if ct := resp.Header.Get("Content-Type"); ct != "" && (file.MimeType == "" || file.MimeType == "application/octet-stream") {
		file.MimeType = ct
	}
	if resp.ContentLength > 0 && resp.ContentLength <= model.MaxFileSize && file.Size == 0 {
		file.Size = resp.ContentLength
	}
}

// shouldRetry limits retries and excludes input and permission errors.
func shouldRetry(err error, attempt, maxRetries int) bool {
	return attempt < maxRetries && !errors.Is(err, errors.ErrInvalidArgument) && !errors.Is(err, errors.ErrPermissionDenied)
}
