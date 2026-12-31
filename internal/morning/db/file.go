package db

import (
	"context"
	stderrors "errors"
	"time"

	"gorm.io/gorm"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

// CreateFile writes file metadata and converts unique-key errors.
func (r *Store) CreateFile(ctx context.Context, file *model.File) error {
	if err := r.handle.Write().WithContext(ctx).Create(file).Error; err != nil {
		return identityWriteError(err)
	}
	return nil
}

// File reads file metadata, returning the domain not-found error when absent.
func (r *Store) File(ctx context.Context, fileID base.FileID) (*model.File, error) {
	return readFile(r.handle.Write().WithContext(ctx), fileID)
}

func readFile(query *gorm.DB, fileID base.FileID) (*model.File, error) {
	var file model.File
	if err := query.First(&file, "id = ?", fileID).Error; err != nil {
		if stderrors.Is(err, gorm.ErrRecordNotFound) {
			return nil, errors.ErrNotFound
		}
		return nil, errors.Wrap(err, "get file by id")
	}
	return &file, nil
}

// FileByHash finds a completed file with the same hash across storages for content deduplication; no match returns nil.
func (r *Store) FileByHash(ctx context.Context, hash string) (*model.File, error) {
	var file model.File
	err := r.handle.Read().WithContext(ctx).
		Where("role = ? AND hash = ? AND status = ?", model.FileRoleManaged, hash, model.FileStatusSuccess).
		First(&file).Error
	if err != nil {
		if stderrors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, errors.Wrap(err, "get file by hash")
	}
	return &file, nil
}

// UpdateFileStatus updates status and additional metadata together, preserves zero values, and checks record existence.
func (r *Store) UpdateFileStatus(ctx context.Context, fileID base.FileID, status int, fields map[string]any) error {
	if fields == nil {
		fields = make(map[string]any)
	}
	fields["status"] = status
	result := r.handle.Write().WithContext(ctx).Model(&model.File{}).Where("id = ?", fileID).Updates(fields)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return errors.ErrNotFound
	}
	return nil
}

// DeleteFile deletes file metadata and all replica records; the domain service must delete physical objects first.
func (r *Store) DeleteFile(ctx context.Context, fileID base.FileID) error {
	return r.deleteFile(ctx, fileID, func(tx *gorm.DB) *gorm.DB {
		return tx.Where("role = ?", model.FileRoleManaged)
	})
}

func (r *Store) deleteFile(ctx context.Context, fileID base.FileID, eligible func(*gorm.DB) *gorm.DB) error {
	return r.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Delete(&model.FileStorage{}, "file_id = ?", fileID).Error; err != nil {
			return errors.Wrap(err, "delete file storages")
		}
		result := eligible(tx).Delete(&model.File{}, "id = ?", fileID)
		if result.Error != nil {
			return errors.Wrap(result.Error, "delete file")
		}
		if result.RowsAffected == 0 {
			return errors.ErrNotFound
		}
		return nil
	})
}

// PendingFiles paginates URL upload tasks needing recovery by ID.
func (r *Store) PendingFiles(ctx context.Context, after base.FileID, limit int) ([]model.File, error) {
	var list []model.File
	err := r.handle.Write().WithContext(ctx).
		Where("role = ? AND status = ? AND url <> ? AND id > ?", model.FileRoleManaged, model.FileStatusPending, "", after).Order("id").Limit(limit).
		Find(&list).Error
	if err != nil {
		return nil, errors.Wrap(err, "list pending files")
	}
	return list, nil
}

const fileDocumentMimeCondition = "(COALESCE(LOWER(mime_type), '') = 'application/pdf' OR COALESCE(LOWER(mime_type), '') LIKE 'application/pdf;%' OR COALESCE(LOWER(mime_type), '') LIKE 'text/%' OR COALESCE(LOWER(mime_type), '') = 'application/json' OR COALESCE(LOWER(mime_type), '') LIKE 'application/json;%' OR COALESCE(LOWER(mime_type), '') = 'application/xml' OR COALESCE(LOWER(mime_type), '') LIKE 'application/xml;%' OR COALESCE(LOWER(mime_type), '') = 'application/javascript' OR COALESCE(LOWER(mime_type), '') LIKE 'application/javascript;%' OR COALESCE(LOWER(mime_type), '') = 'application/typescript' OR COALESCE(LOWER(mime_type), '') LIKE 'application/typescript;%' OR COALESCE(LOWER(mime_type), '') = 'application/yaml' OR COALESCE(LOWER(mime_type), '') = 'application/x-yaml' OR COALESCE(LOWER(mime_type), '') = 'application/toml' OR COALESCE(LOWER(mime_type), '') = 'application/rtf' OR COALESCE(LOWER(mime_type), '') = 'application/msword' OR COALESCE(LOWER(mime_type), '') = 'application/vnd.ms-excel' OR COALESCE(LOWER(mime_type), '') = 'application/vnd.ms-powerpoint' OR COALESCE(LOWER(mime_type), '') LIKE 'application/vnd.openxmlformats-officedocument.%' OR COALESCE(LOWER(mime_type), '') LIKE 'application/vnd.oasis.opendocument.%')"

func (r *Store) filterFiles(q *gorm.DB, filter model.FileFilter) (*gorm.DB, error) {
	if !model.ValidFileKind(filter.Kind) {
		return nil, errors.ErrInvalidArgument.New("Unsupported file kind filter")
	}
	if !model.ValidFileSource(filter.Source) {
		return nil, errors.ErrInvalidArgument.New("Unsupported file source filter")
	}
	if filter.OriginChannelID != "" && (filter.Source == "local" || filter.Source == "unknown") {
		return nil, errors.ErrInvalidArgument.New("originChannelID conflicts with source filter")
	}
	if filter.Keyword != "" {
		if r.handle.Backend() == database.PostgreSQL {
			q = q.Where("strpos(LOWER(COALESCE(name, '')), LOWER(?)) > 0", filter.Keyword)
		} else {
			q = q.Where("instr(LOWER(COALESCE(name, '')), LOWER(?)) > 0", filter.Keyword)
		}
	}
	switch filter.Kind {
	case model.FileKindImage:
		q = q.Where("COALESCE(LOWER(mime_type), '') LIKE 'image/%'")
	case model.FileKindVideo:
		q = q.Where("COALESCE(LOWER(mime_type), '') LIKE 'video/%'")
	case model.FileKindAudio:
		q = q.Where("COALESCE(LOWER(mime_type), '') LIKE 'audio/%'")
	case model.FileKindDocument:
		q = q.Where(fileDocumentMimeCondition)
	case model.FileKindOther:
		q = q.Where("NOT (COALESCE(LOWER(mime_type), '') LIKE 'image/%' OR COALESCE(LOWER(mime_type), '') LIKE 'video/%' OR COALESCE(LOWER(mime_type), '') LIKE 'audio/%' OR " + fileDocumentMimeCondition + ")")
	}
	if filter.OriginChannelID != "" {
		q = q.Where("origin_channel_id = ?", filter.OriginChannelID)
	}
	switch filter.Source {
	case "local":
		q = q.Where("origin_kind = ?", model.FileOriginLocal)
	case "channel":
		q = q.Where("origin_kind = ?", model.FileOriginChannel)
	case "unknown":
		q = q.Where("COALESCE(origin_kind, '') = ''")
	}
	return q, nil
}

// Files lists instance-wide metadata with optional filters and a stable bidirectional ID cursor.
func (r *Store) Files(ctx context.Context, filter model.FileFilter, page model.Page) ([]model.File, int64, error) {
	q := r.handle.Read().WithContext(ctx).Model(&model.File{}).Where("role = ?", model.FileRoleManaged)
	q, err := r.filterFiles(q, filter)
	if err != nil {
		return nil, 0, err
	}
	var total int64
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	limit, err := page.PageSize()
	if err != nil {
		return nil, 0, err
	}
	rows, err := database.ReadKeyPage[model.File](q, "id", page.After, page.Before, limit)
	return rows, total, err
}

// FileCleanupFilter selects the same managed uploads at listing, object removal and record deletion.
type FileCleanupFilter struct {
	Status   int
	Before   time.Time
	EmptyURL bool
}

func (filter FileCleanupFilter) eligible(query *gorm.DB) *gorm.DB {
	if filter.Status != model.FileStatusPending && filter.Status != model.FileStatusFailed {
		return query.Where("1 = 0")
	}
	query = query.Where("role = ? AND status = ? AND updated_at < ?", model.FileRoleManaged, filter.Status, filter.Before)
	if filter.EmptyURL {
		return query.Where("url = ?", "")
	}
	return query.Where("(COALESCE(url, '') = '' OR ext <> '')")
}

// CleanupFileIDs lists expired candidates in ID order.
func (r *Store) CleanupFileIDs(ctx context.Context, filter FileCleanupFilter, limit int) ([]base.FileID, error) {
	var ids []base.FileID
	err := filter.eligible(r.handle.Write().WithContext(ctx)).Model(&model.File{}).Order("id").Limit(limit).Pluck("id", &ids).Error
	return ids, err
}

// CleanupFile reads a candidate only if it still matches the sweep's retention policy.
func (r *Store) CleanupFile(ctx context.Context, fileID base.FileID, filter FileCleanupFilter) (*model.File, error) {
	return readFile(filter.eligible(r.handle.Write().WithContext(ctx)), fileID)
}

// CleanupStorageIDs includes the primary even when the file has no replica rows.
func (r *Store) CleanupStorageIDs(ctx context.Context, file *model.File) ([]string, error) {
	var replicas []string
	err := r.handle.Write().WithContext(ctx).Model(&model.FileStorage{}).
		Where("file_id = ? AND storage_id <> ?", file.ID, file.PrimaryStorageID).Pluck("storage_id", &replicas).Error
	if err != nil {
		return nil, err
	}
	return append(replicas, file.PrimaryStorageID), nil
}

// DeleteCleanupFile removes a still-eligible file and its replicas in one transaction.
func (r *Store) DeleteCleanupFile(ctx context.Context, fileID base.FileID, filter FileCleanupFilter) error {
	return r.deleteFile(ctx, fileID, filter.eligible)
}

// CreateFileStorage creates a file replica record.
func (r *Store) CreateFileStorage(ctx context.Context, fs *model.FileStorage) error {
	if err := r.handle.Write().WithContext(ctx).Create(fs).Error; err != nil {
		return errors.Wrap(err, "create file storage")
	}
	return nil
}

// FileStorage queries one replica record, returning nil when absent.
func (r *Store) FileStorage(ctx context.Context, fileID base.FileID, storageID string) (*model.FileStorage, error) {
	var fs model.FileStorage
	err := r.handle.Read().WithContext(ctx).
		Where("file_id = ? AND storage_id = ?", fileID, storageID).
		Take(&fs).Error
	if stderrors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, errors.Wrap(err, "get file storage")
	}
	return &fs, nil
}

// FileStoragesByStatus queries a file's replicas with the specified status across all storages, ordered by descending creation time.
func (r *Store) FileStoragesByStatus(ctx context.Context, fileID base.FileID, status string) ([]model.FileStorage, error) {
	var list []model.FileStorage
	err := r.handle.Read().WithContext(ctx).
		Where("file_id = ? AND status = ?", fileID, status).
		Order("created_at DESC").
		Find(&list).Error
	if err != nil {
		return nil, errors.Wrap(err, "list file storages by status")
	}
	return list, nil
}

// UpdateFileStorageStatus updates replica status and error information.
func (r *Store) UpdateFileStorageStatus(ctx context.Context, fileID base.FileID, storageID, status, errorMsg string) error {
	result := r.handle.Write().WithContext(ctx).
		Model(&model.FileStorage{}).
		Where("file_id = ? AND storage_id = ?", fileID, storageID).
		Updates(map[string]any{
			"status":     status,
			"error":      errorMsg,
			"updated_at": sqltype.NormalizeTime(time.Now()),
		})
	if result.Error != nil {
		return errors.Wrap(result.Error, "update file storage status")
	}
	if result.RowsAffected == 0 {
		return errors.ErrNotFound
	}
	return nil
}

// CreateFileWithStorage atomically creates file and replica records.
func (r *Store) CreateFileWithStorage(ctx context.Context, file *model.File, storage *model.FileStorage) error {
	return r.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(file).Error; err != nil {
			return identityWriteError(err)
		}
		if err := tx.Create(storage).Error; err != nil {
			return errors.Wrap(err, "create file storage in transaction")
		}
		return nil
	})
}

// KnownURL finds a public URL by its digest; signed download addresses never enter this table.
func (r *Store) KnownURL(ctx context.Context, digest string) (*model.File, error) {
	var file model.File
	err := r.handle.Read().WithContext(ctx).Where("url_digest = ?", digest).First(&file).Error
	if stderrors.Is(err, gorm.ErrRecordNotFound) {
		return nil, errors.ErrNotFound
	}
	return &file, err
}

// CachedFiles reads cache metadata only; eviction never deletes a file record.
func (r *Store) CachedFiles(ctx context.Context) ([]model.File, error) {
	var rows []model.File
	err := r.handle.Read().WithContext(ctx).Where("cache_path <> ?", "").Order("cache_used_at, id").Find(&rows).Error
	return rows, err
}

// UpdateFileCache updates cache fields without changing ownership, role, or storage replicas.
func (r *Store) UpdateFileCache(ctx context.Context, id base.FileID, path string, size int64, used time.Time) error {
	return r.handle.Write().WithContext(ctx).Model(&model.File{}).Where("id = ?", id).Updates(map[string]any{"cache_path": path, "cache_size": size, "cache_used_at": used}).Error
}

// TouchFileCache coalesces last-used writes to at most once an hour.
func (r *Store) TouchFileCache(ctx context.Context, id base.FileID, at time.Time) error {
	return r.handle.Write().WithContext(ctx).Model(&model.File{}).Where("id = ? AND cache_used_at < ?", id, at.Add(-time.Hour)).Update("cache_used_at", at).Error
}

// ManageKnownFile publishes ownership only after the caller verified the stored bytes.
func (r *Store) ManageKnownFile(ctx context.Context, f *model.File) error {
	return r.handle.Write().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		now := sqltype.NormalizeTime(time.Now())
		result := tx.Model(&model.File{}).Where("id = ? AND role = ? AND (hash = ? OR hash = ?)", f.ID, model.FileRoleKnown, "", f.Hash).Updates(map[string]any{
			"role":               model.FileRoleManaged,
			"instance_id":        f.InstanceID,
			"channel_id":         "",
			"origin_kind":        model.FileOriginChannel,
			"origin_channel_id":  gorm.Expr("channel_id"),
			"primary_storage_id": f.PrimaryStorageID,
			"size":               f.Size,
			"hash":               f.Hash,
			"ext":                f.Ext,
			"mime_type":          f.MimeType,
			"status":             model.FileStatusSuccess,
			"updated_at":         now,
		})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return errors.ErrConflict
		}
		return tx.Create(&model.FileStorage{FileID: f.ID, StorageID: f.PrimaryStorageID, Status: model.FileStorageStatusSuccess, CreatedAt: now, UpdatedAt: now}).Error
	})
}

// FileBackupChannels includes disabled backups: disabling collection does not delete local copies.
func (r *Store) FileBackupChannels(ctx context.Context) ([]base.ChannelID, error) {
	var ids []base.ChannelID
	err := r.handle.Read().WithContext(ctx).Model(&model.Channel{}).Pluck("id", &ids).Error
	return ids, err
}
