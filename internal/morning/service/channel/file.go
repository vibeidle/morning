package channel

import (
	"context"
	"os"
	"path/filepath"
	"time"

	"github.com/rs/zerolog"
	"gorm.io/gorm"

	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/mediaref"
	"github.com/vibeidle/morning/pkg/xlog"
)

const fileResolveWarnWindow = 30 * time.Second

func (s *Service) warnFileResolveFailure(ctx context.Context, id base.ChannelID, op string, err error) {
	if err == nil || ctx.Err() != nil {
		return
	}
	now := time.Now()
	key := op + ":" + string(id)
	s.fileResolveWarnMu.Lock()
	if s.fileResolveWarn == nil {
		s.fileResolveWarn = make(map[string]time.Time)
	}
	if prev, ok := s.fileResolveWarn[key]; ok && now.Sub(prev) < fileResolveWarnWindow {
		s.fileResolveWarnMu.Unlock()
		return
	}
	if len(s.fileResolveWarn) > 1024 {
		clear(s.fileResolveWarn)
	}
	s.fileResolveWarn[key] = now
	s.fileResolveWarnMu.Unlock()
	xlog.WithError(zerolog.Ctx(ctx).Warn().Str("channelID", string(id)).Str("op", op), err).Msg("internal file.resolve failed")
}

// ResolveFiles returns current read URLs for references in one Channel, with the same length and order as refs.
//
// An online Channel declaring file.resolve resolves through one standard tool call; its URLs must be absolute HTTPS.
// Empty or invalid URLs, call failures, or missing declarations fall back to relative proxy paths /files/<fileID>.
// When offline, downloaded backup references fall back to proxy paths; others return offline. Callers complete relative paths.
func (s *Service) ResolveFiles(ctx context.Context, id base.ChannelID, refs []mediaref.Reference) ([]model.FileAddress, error) {
	ctx = model.WithToolCaller(ctx, "internal", "file.resolve")
	result := make([]model.FileAddress, len(refs))
	for i, ref := range refs {
		result[i] = model.FileAddress{Ref: ref.String()}
	}
	_, err := s.store.Channel(ctx, string(id))
	if errors.Is(err, errors.ErrNotFound) {
		for i := range result {
			result[i].Error = model.FileErrorNotFound
		}
		return result, nil
	}
	if err != nil {
		return nil, err
	}
	client, remote, err := s.fileClient(ctx, id, true)
	if err != nil {
		backed := s.backedUpFiles(ctx, id, refs)
		for i, ref := range refs {
			if backed[ref.FileID] {
				result[i].URL = proxyPath(id, ref)
			} else {
				result[i].Error = model.FileErrorOffline
			}
		}
		return result, ctx.Err()
	}
	var items []channelclient.FileResolveItem
	if remote || s.declares(id, channelclient.ToolFileResolve) {
		raws := make([]string, len(refs))
		for i := range refs {
			raws[i] = result[i].Ref
		}
		items, err = client.ResolveFiles(withSkipToolLog(ctx), raws)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err != nil {
			s.warnFileResolveFailure(ctx, id, "resolve", err)
		}
		if remote && errors.Is(err, errors.ErrUnavailable) {
			for i := range result {
				result[i].Error = model.FileErrorOffline
			}
			return result, nil
		}
		if err != nil {
			items = nil
		}
	}
	for i, ref := range refs {
		if items == nil {
			result[i].URL = proxyPath(id, ref)
			continue
		}
		switch item := items[i]; {
		case remote && item.Error == model.FileErrorOffline:
			result[i].Error = model.FileErrorOffline
		case item.Error == model.FileErrorNotFound || item.Error == model.FileErrorPending || item.Error == model.FileErrorInvalid:
			result[i].Error = item.Error
		case item.Error == "" && item.URL != "" && channelclient.ValidRedirect(item.URL):
			result[i].URL = item.URL
			if at, err := time.Parse(time.RFC3339, item.ExpiresAt); err == nil {
				result[i].ExpiresAt = at.UTC()
			}
		default:
			result[i].URL = proxyPath(id, ref)
		}
	}
	return result, nil
}

// proxyPath is morning's public relative proxy path for Channel files, preserving descriptive suffixes and query strings.
func proxyPath(id base.ChannelID, ref mediaref.Reference) string {
	return "/files/" + ref.FilePath()
}

// backedUpFiles returns file IDs fully downloaded into an offline Channel's backup; missing backups or read failures return empty.
func (s *Service) backedUpFiles(ctx context.Context, id base.ChannelID, refs []mediaref.Reference) map[string]bool {
	found := map[string]bool{}
	if s.backups == nil || len(refs) == 0 {
		return found
	}
	e, release, err := s.backups.read(ctx, id)
	if err != nil {
		return found
	}
	defer release()
	ids := make([]string, len(refs))
	for i, ref := range refs {
		ids[i] = ref.FileID
	}
	var rows []string
	if e.handle.Read().WithContext(ctx).Model(&model.BackupFile{}).Where("source_id IN ? AND downloaded = ?", ids, true).Pluck("source_id", &rows).Error != nil {
		return found
	}
	for _, v := range rows {
		found[v] = true
	}
	return found
}

// LocalFile finds a verified backup copy independently of its original message Channel.
// A missing copy invalidates only the backup's download marker so the worker can fetch it again.
func (s *Service) LocalFile(ctx context.Context, key string) (string, int64, string, error) {
	return s.LocalFileForChannel(ctx, "", key)
}

// LocalFileForChannel finds a verified backup copy, checking preferred first when present before scanning other local backups.
func (s *Service) LocalFileForChannel(ctx context.Context, preferred base.ChannelID, key string) (string, int64, string, error) {
	if s.backups == nil {
		return "", 0, "", nil
	}
	if preferred != "" && preferred.Validate() == nil {
		if path, size, mime, ok, err := s.localBackupFile(ctx, preferred, key); err != nil || ok {
			return path, size, mime, err
		}
	}
	entries, err := os.ReadDir(s.backups.home)
	if err != nil {
		if os.IsNotExist(err) {
			return "", 0, "", nil
		}
		return "", 0, "", err
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		chID := base.ChannelID(entry.Name())
		if chID.Validate() != nil || chID == preferred {
			continue
		}
		if path, size, mime, ok, err := s.localBackupFile(ctx, chID, key); err != nil || ok {
			return path, size, mime, err
		}
	}
	return "", 0, "", nil
}

func (s *Service) localBackupFile(ctx context.Context, chID base.ChannelID, key string) (string, int64, string, bool, error) {
	if _, statErr := os.Stat(filepath.Join(s.backups.home, string(chID), "db", "backup.db")); statErr != nil {
		return "", 0, "", false, nil
	}
	e, release, err := s.backups.read(ctx, chID)
	if errors.Is(err, errors.ErrNotFound) {
		return "", 0, "", false, nil
	}
	if err != nil {
		return "", 0, "", false, err
	}
	var file model.BackupFile
	err = e.handle.Read().WithContext(ctx).Where("source_id = ? AND downloaded = ?", key, true).First(&file).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		release()
		return "", 0, "", false, nil
	}
	if err != nil {
		release()
		return "", 0, "", false, err
	}
	path := filepath.Join(e.dir, file.Path)
	info, statErr := os.Stat(path)
	if !filepath.IsLocal(file.Path) || statErr != nil || !info.Mode().IsRegular() || info.Size() != file.Size {
		err = e.handle.Write().WithContext(ctx).Model(&model.BackupFile{}).Where("url = ?", file.URL).Updates(map[string]any{"downloaded": false, "path": ""}).Error
		release()
		return "", 0, "", false, err
	}
	release()
	path, err = filepath.Abs(path)
	if err != nil {
		return "", 0, "", false, err
	}
	return path, file.Size, file.MIMEType, true, nil
}
