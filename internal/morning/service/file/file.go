// Package file manages shared file uploads, storage, media reference resolution, and pending upload recovery.
package file

import (
	"container/list"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"hash/crc32"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"
	"golang.org/x/sync/singleflight"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/publicnet"
	"github.com/vibeidle/morning/internal/base/storage"
	apidb "github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

const (
	defaultQueueSize   = 1000
	defaultWorkerCount = 3
	defaultMaxRetries  = 5
	baseRetryDelay     = 3 * time.Second
	downloadTimeout    = 60 * time.Second
	bufferSize         = 64 * 1024
)

type uploadTask struct {
	file   *model.File
	urlStr string
}

// SettingService provides settings reads.
type SettingService interface {
	GetInt(context.Context, string, int) (int, error)
}

type channelLocality struct {
	remote    bool
	expiresAt time.Time
}

type channelLocalFiles interface {
	LocalFileForChannel(context.Context, base.ChannelID, string) (string, int64, string, error)
}

type channelInvalidationObserver interface {
	OnChannelInvalidated(func(base.ChannelID))
}

type Service struct {
	links         LinkedFiles
	seenQueries   map[string]time.Time
	stopping      bool
	cacheDir      string
	instanceID    base.MorningID
	channelRemote map[base.ChannelID]channelLocality
	ranges        *rangeCache
	located       *locatedCache
	locateFlights singleflight.Group
	cacheFlights  singleflight.Group
	thumbFlights  singleflight.Group
	misses        *list.List
	missingIDs    map[string]*list.Element
	used          map[base.FileID]time.Time
	archiving     map[base.FileID]bool

	workerCount int
	maxRetries  int
	maxFileSize int64
	db          *apidb.Store
	storage     *storage.Service
	setting     SettingService
	client      *http.Client
	uploadQueue chan *uploadTask
	ctx         context.Context
	cancel      context.CancelFunc
	once        sync.Once
	startOnce   sync.Once
	mu          sync.Mutex
	locks       [64]sync.Mutex
	scheduled   map[base.FileID]bool
	jwt         *auth.JWT
	origin      string
	currentURL  func() string
	// publicURL is the explicitly configured public URL (MORNING_PUBLIC_URL); when empty, Resolve retains relative paths.
	publicURL string
	// channels resolves Channel references; nil makes Channel references offline.
	channels ChannelFiles
	// channelTimeout limits resolution of one Channel group; timeouts fall back to proxy paths.
	channelTimeout time.Duration
	stopChan       chan struct{}
	wg             sync.WaitGroup
}

// New creates the upload queue and injects storage, signer, and public URL without starting workers.
func New(db *apidb.Store, st *storage.Service, setting SettingService, jwt *auth.JWT, origin string) *Service {
	return &Service{
		db:      db,
		storage: st,
		setting: setting,
		client:  safeDownloadClient(),
		jwt:     jwt, origin: strings.TrimRight(origin, "/"), scheduled: map[base.FileID]bool{},
		uploadQueue: make(chan *uploadTask, defaultQueueSize),
		workerCount: defaultWorkerCount,
		maxRetries:  defaultMaxRetries,
		stopChan:    make(chan struct{}),
	}
}

// SetResolver injects Channel reference resolution, the public URL, and call timeout; call it before handling requests.
func (s *Service) SetResolver(channels ChannelFiles, publicURL string, channelTimeout time.Duration) {
	s.channels, s.publicURL, s.channelTimeout = channels, strings.TrimRight(publicURL, "/"), channelTimeout
	if obs, ok := channels.(channelInvalidationObserver); ok {
		obs.OnChannelInvalidated(s.InvalidateChannel)
	}
}

// Start starts workers and scans persisted pending tasks without dropping them when the queue is full.
func (s *Service) Start(ctx context.Context) {
	s.startOnce.Do(func() {
		s.ctx, s.cancel = context.WithCancel(ctx)
		s.wg.Go(func() {
			ticker := time.NewTicker(time.Hour)
			defer ticker.Stop()
			for {
				if err := s.SweepCache(s.ctx, 5<<30, 30*24*time.Hour); err != nil && s.ctx.Err() == nil {
					zerolog.Ctx(s.ctx).Error().Msg("File cache sweep failed")
				}
				select {
				case <-s.ctx.Done():
					return
				case <-ticker.C:
				}
			}
		})
		for worker := range s.workerCount {
			s.wg.Go(func() { s.uploadWorker(worker) })
		}
		s.wg.Go(func() {
			ticker := time.NewTicker(3 * time.Second)
			defer ticker.Stop()
			for {
				s.recoverPending(s.ctx)
				select {
				case <-s.ctx.Done():
					return
				case <-ticker.C:
				}
			}
		})
	})
}

// Stop cancels network requests and waits for all workers, preserving unfinished tasks for restart recovery.
func (s *Service) Stop() {
	s.once.Do(func() {
		s.mu.Lock()
		s.stopping = true
		s.mu.Unlock()
		if s.cancel != nil {
			s.cancel()
		}
		close(s.stopChan)
		s.wg.Wait()
	})
}

// MaxFileSize returns the effective global single-file upload limit in bytes.
func (s *Service) MaxFileSize() int64 {
	if s.maxFileSize > 0 {
		return s.maxFileSize
	}
	return model.MaxFileSize
}

// SetMaxFileSizeForTest overrides the global single-file upload limit for deterministic tests.
func (s *Service) SetMaxFileSizeForTest(limit int64) {
	s.maxFileSize = limit
}

// Upload limits size and computes a hash; it reuses completed files or uploads and records metadata.
func (s *Service) Upload(ctx context.Context, file *model.File, body io.Reader) (*model.File, error) {
	if err := s.initFile(file); err != nil {
		return nil, err
	}

	hasher := sha256.New()
	tee := io.TeeReader(body, hasher)

	tmpFile, err := os.OpenFile(filepath.Join(os.TempDir(), "morning-upload-"+rand.Text()), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o644)
	if err != nil {
		return nil, errors.Wrap(err, "create temp file")
	}
	defer os.Remove(tmpFile.Name())
	defer tmpFile.Close()

	limit := s.MaxFileSize()
	size, err := io.Copy(tmpFile, io.LimitReader(tee, limit+1))
	if err != nil {
		return nil, errors.Wrap(err, "buffer upload data")
	}
	if size > limit {
		return nil, model.FileTooLarge(limit)
	}
	file.Size = size
	file.Hash = hex.EncodeToString(hasher.Sum(nil))

	storageID := s.storage.ActiveID()
	existing, err := s.db.FileByHash(ctx, file.Hash)
	if err != nil {
		return nil, err
	}
	if existing != nil {
		return existing, nil
	}

	if _, err := tmpFile.Seek(0, 0); err != nil {
		return nil, errors.Wrap(err, "seek temp file")
	}

	if err := s.storage.Upload(ctx, file, storageID, tmpFile); err != nil {
		return nil, errors.Wrap(err, "upload to storage")
	}

	file.PrimaryStorageID = storageID
	file.Status = model.FileStatusSuccess

	now := sqltype.NormalizeTime(time.Now())
	fs := &model.FileStorage{
		FileID:    file.ID,
		StorageID: storageID,
		Status:    model.FileStorageStatusSuccess,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := s.db.CreateFileWithStorage(ctx, file, fs); err != nil {
		return nil, err
	}
	return file, nil
}

// UploadByURL validates the URL and persists a pending download task for background upload.
// Workers discover persisted tasks, so admission does not depend on in-memory queue capacity.
func (s *Service) UploadByURL(ctx context.Context, file *model.File, urlStr string) (*model.File, error) {
	if err := validateDownloadURL(urlStr); err != nil {
		return nil, err
	}
	if err := s.initFile(file); err != nil {
		return nil, err
	}
	file.URL = urlStr
	file.Status = model.FileStatusPending
	file.PrimaryStorageID = s.storage.ActiveID()
	s.preloadFileInfo(ctx, file, urlStr)
	if err := s.initFile(file); err != nil {
		return nil, err
	}
	if err := s.db.CreateFile(ctx, file); err != nil {
		return nil, err
	}
	return file, nil
}

// PresignUploadIdempotent issues upload instructions only for managed file IDs.
// A pending upload needs a replica on active storage. Local upload URLs are relative to the caller's configured morning address, not the public URL.
func (s *Service) PresignUploadIdempotent(ctx context.Context, f *model.File) (*model.FileUpload, error) {
	if f.ExpectedHash != "" {
		b, err := hex.DecodeString(f.ExpectedHash)
		if err != nil || len(b) != sha256.Size {
			return nil, errors.ErrInvalidArgument.New("Invalid SHA-256.")
		}
		f.ExpectedHash = strings.ToLower(f.ExpectedHash)
	}
	if err := s.initFile(f); err != nil {
		return nil, err
	}
	unlock := s.lock(f.ID)
	defer unlock()
	existing, err := s.db.File(ctx, f.ID)
	if errors.Is(err, errors.ErrNotFound) {
		storageID := s.storage.ActiveID()
		f.PrimaryStorageID = storageID
		f.Status = model.FileStatusPending

		now := sqltype.NormalizeTime(time.Now())
		fs := &model.FileStorage{
			FileID:    f.ID,
			StorageID: storageID,
			Status:    model.FileStorageStatusPending,
			CreatedAt: now,
			UpdatedAt: now,
		}
		if err = s.db.CreateFileWithStorage(ctx, f, fs); err != nil {
			return nil, err
		}
		existing = f
	} else if err != nil {
		return nil, err
	}
	if existing.Role != model.FileRoleManaged {
		return nil, errors.ErrPermissionDenied
	}
	if f.ExpectedHash != existing.ExpectedHash || f.Name != existing.Name || (existing.Status != model.FileStatusSuccess && f.MimeType != existing.MimeType) || (existing.Status != model.FileStatusSuccess && f.Size != existing.Size) || (f.ExpectedHash != "" && f.Size != existing.Size) {
		return nil, errors.ErrConflict.New("File ID already identifies a different upload.")
	}
	f = existing
	result := &model.FileUpload{File: *f}
	if f.Status == model.FileStatusSuccess {
		return result, nil
	}
	if f.URL != "" {
		return nil, errors.ErrConflict.New("URL upload cannot be replaced by a direct upload.")
	}
	if f.Status == model.FileStatusFailed {
		if err := s.db.UpdateFileStatus(ctx, f.ID, model.FileStatusPending, nil); err != nil {
			return nil, err
		}
		f.Status = model.FileStatusPending
		result.File = *f
	}

	activeStorageID := s.storage.ActiveID()
	replica, err := s.db.FileStorage(ctx, f.ID, activeStorageID)
	if err != nil {
		return nil, err
	}
	if replica == nil {
		now := sqltype.NormalizeTime(time.Now())
		fs := &model.FileStorage{
			FileID:    f.ID,
			StorageID: activeStorageID,
			Status:    model.FileStorageStatusPending,
			CreatedAt: now,
			UpdatedAt: now,
		}
		if err := s.db.CreateFileStorage(ctx, fs); err != nil {
			return nil, err
		}
	}

	plan, err := s.storage.PresignUpload(ctx, f, activeStorageID, 3600)
	if err != nil {
		return nil, err
	}
	result.ExpiresAt = time.Now().Add(time.Hour)
	if plan.Local {
		token, err := s.jwt.SignWithID(string(f.ID), uploadScope(f, result.ExpiresAt.Unix()))
		if err != nil {
			return nil, err
		}
		result.URL = "/api/v1/fileaction/upload"
		result.Method = "POST"
		result.Headers = map[string]string{"Authorization": "Bearer " + token, "Content-Type": f.MimeType}
		return result, nil
	}
	result.URL = plan.URL
	result.Method = plan.Method
	result.Fields = plan.Fields
	result.FileField = plan.FileField
	return result, nil
}

// uploadScope binds the operation, deadline, and immutable creation identity; microsecond precision works with both databases.
func uploadScope(file *model.File, expiry int64) string {
	return "upload:" + strconv.FormatInt(expiry, 10) + ":" + strconv.FormatInt(file.CreatedAt.UnixMicro(), 10) + ":" + string(file.ChannelID)
}

// UploadAuthorized accepts only tickets bound to file, operation, and deadline; it shares the ordinary upload HTTP entry point.
func (s *Service) UploadAuthorized(ctx context.Context, token string, body io.Reader) (*model.File, error) {
	claims, err := s.jwt.Verify(token)
	if err != nil {
		return nil, err
	}
	fid := base.FileID(claims.Subject)
	if err := fid.Validate(); err != nil {
		return nil, errors.ErrUnauthenticated
	}
	parts := strings.Split(claims.ID, ":")
	if len(parts) != 4 || parts[0] != "upload" {
		return nil, errors.ErrUnauthenticated
	}
	expiry, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || time.Now().Unix() >= expiry {
		return nil, errors.ErrUnauthenticated
	}
	unlock := s.lock(fid)
	defer unlock()
	f, err := s.Get(ctx, fid)
	if err != nil {
		return nil, err
	}
	if f.Role != model.FileRoleManaged || claims.ID != uploadScope(f, expiry) {
		return nil, errors.ErrUnauthenticated
	}
	if f.Status == model.FileStatusSuccess {
		return f, nil
	}
	if !s.storage.IsLocal(f.PrimaryStorageID) {
		return nil, errors.ErrPermissionDenied
	}
	globalLimit := s.MaxFileSize()
	limit := globalLimit
	usingGlobalLimit := true
	if f.Size > 0 && f.Size < globalLimit {
		limit = f.Size
		usingGlobalLimit = false
	}
	tmp, err := os.OpenFile(filepath.Join(os.TempDir(), "morning-ticket-"+rand.Text()), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	hasher := sha256.New()
	size, err := io.Copy(tmp, io.TeeReader(io.LimitReader(body, limit+1), hasher))
	if err != nil {
		return nil, err
	}
	if size > limit {
		if usingGlobalLimit {
			return nil, model.FileTooLarge(globalLimit)
		}
		return nil, errors.ErrInvalidArgument.New("Upload exceeds authorized size.")
	}
	actualHash := hex.EncodeToString(hasher.Sum(nil))
	if f.ExpectedHash != "" && (actualHash != f.ExpectedHash || size != f.Size) {
		return nil, errors.ErrConflict.New("Upload content differs from its declaration.")
	}
	if _, err := tmp.Seek(0, 0); err != nil {
		return nil, err
	}
	if err := s.storage.Upload(ctx, f, f.PrimaryStorageID, tmp); err != nil {
		return nil, err
	}
	f.Size = size
	f.Hash = hex.EncodeToString(hasher.Sum(nil))
	if err := s.db.UpdateFileStatus(ctx, f.ID, model.FileStatusPending, map[string]any{"size": size, "hash": f.Hash}); err != nil {
		return nil, err
	}
	return f, nil
}

// ConfirmUpload verifies the stored object before completing a managed upload.
// Verification may read a privately addressed backend from trusted configuration; user-supplied download URLs still require public addresses.
func (s *Service) ConfirmUpload(ctx context.Context, fileID base.FileID) (*model.File, error) {
	unlock := s.lock(fileID)
	defer unlock()
	file, err := s.Get(ctx, fileID)
	if err != nil {
		return nil, err
	}
	if file.Role != model.FileRoleManaged {
		return nil, errors.ErrNotFound
	}
	if file.URL != "" {
		return nil, errors.ErrConflict.New("URL uploads are confirmed by the background worker.")
	}
	if file.Status == model.FileStatusSuccess {
		return file, nil
	}

	st := s.storage.GetBackend(file.PrimaryStorageID)
	if st == nil {
		return nil, storage.ErrStorageNotFound
	}

	exists, err := s.checkFileExistsWithRetry(ctx, st, file.ObjectID(), 3)
	if err != nil {
		return nil, errors.Wrap(err, "check file existence")
	}
	if !exists {
		return nil, errors.ErrNotFound.New("File is not present in storage.")
	}

	size, mimeType, err := st.Stat(ctx, file.ObjectID())
	if err != nil {
		return nil, err
	}
	if size > model.MaxFileSize || size < 0 || (file.Size > 0 && size > file.Size) {
		return nil, errors.ErrInvalidArgument.New("Object exceeds authorized size.")
	}
	if file.ExpectedHash != "" {
		if size != file.Size {
			return nil, errors.ErrConflict.New("Upload size differs from its declaration.")
		}
		if file.Hash == "" {
			target, err := st.DownloadURL(ctx, file.ObjectID(), 300)
			if err != nil {
				return nil, err
			}
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
			if err != nil {
				return nil, err
			}
			client := &http.Client{Timeout: downloadTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
			defer client.CloseIdleConnections()
			resp, err := publicnet.DoWithIdleTimeout(client, req, downloadTimeout)
			if err != nil {
				return nil, err
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				return nil, errors.ErrUpstream.New("Cannot verify uploaded content.")
			}
			hash := sha256.New()
			n, err := io.Copy(hash, io.LimitReader(resp.Body, size+1))
			if err != nil {
				return nil, err
			}
			if n != size {
				return nil, errors.ErrConflict.New("Upload size changed during verification.")
			}
			file.Hash = hex.EncodeToString(hash.Sum(nil))
		}
		if file.Hash != file.ExpectedHash {
			return nil, errors.ErrConflict.New("Upload checksum mismatch.")
		}
	}
	if mimeType != "" {
		file.MimeType = mimeType
	}
	file.Size = size
	if err := s.db.UpdateFileStatus(ctx, fileID, model.FileStatusSuccess, map[string]any{"size": size, "mime_type": file.MimeType, "hash": file.Hash}); err != nil {
		return nil, err
	}
	file.Status = model.FileStatusSuccess

	if err := s.db.UpdateFileStorageStatus(ctx, fileID, file.PrimaryStorageID, model.FileStorageStatusSuccess, ""); err != nil {
		return nil, err
	}
	s.invalidateRangeCache(fileID)

	return file, nil
}

// DownloadURL generates a currently valid URL for a completed file; local files use the instance's public path.
// Prefer primary storage, falling back to any available replica on failure.
// For a pending source URL it returns the URL only after public-network validation; otherwise it returns the file proxy path.
func (s *Service) DownloadURL(ctx context.Context, fileID base.FileID, expireSeconds int64) (string, error) {
	file, err := s.db.File(ctx, fileID)
	if err != nil {
		return "", err
	}

	if file.Status == model.FileStatusPending && file.URL != "" {
		if err := validateSourceURL(file.URL); err != nil {
			return s.publicOrigin() + "/files/" + string(file.ID), nil
		}
		return file.URL, nil
	}
	if file.Status != model.FileStatusSuccess {
		return "", errors.ErrNotFound.New("File is not available.")
	}

	if st := s.storage.GetBackend(file.PrimaryStorageID); st != nil {
		if st.Type() == storage.TypeLocal {
			return s.publicOrigin() + "/files/" + string(file.ID), nil
		}
		url, err := s.storage.DownloadURL(ctx, file, file.PrimaryStorageID, expireSeconds)
		if err == nil {
			return url, nil
		}
	}

	replicas, err := s.db.FileStoragesByStatus(ctx, fileID, model.FileStorageStatusSuccess)
	if err != nil {
		return "", err
	}
	for _, replica := range replicas {
		if replica.StorageID == file.PrimaryStorageID {
			continue
		}
		st := s.storage.GetBackend(replica.StorageID)
		if st == nil {
			continue
		}
		if st.Type() == storage.TypeLocal {
			return s.publicOrigin() + "/files/" + string(file.ID), nil
		}
		url, err := s.storage.DownloadURL(ctx, file, replica.StorageID, expireSeconds)
		if err == nil {
			return url, nil
		}
	}

	return "", errors.ErrNotFound.New("No available storage replica found.")
}

// BatchDownloadURLs fetches file download URLs and MIME types in bulk; partial failures do not interrupt the batch.
func (s *Service) BatchDownloadURLs(ctx context.Context, fileIDs []base.FileID, expireSeconds int64) (infos map[string]model.FileDownloadInfo, errs map[string]string) {
	infos = make(map[string]model.FileDownloadInfo, len(fileIDs))
	errs = make(map[string]string)
	for _, fid := range fileIDs {
		file, err := s.db.File(ctx, fid)
		if err != nil {
			errs[string(fid)] = errors.Describe(err).Message
			continue
		}
		u, err := s.DownloadURL(ctx, fid, expireSeconds)
		if err != nil {
			errs[string(fid)] = errors.Describe(err).Message
			continue
		}
		infos[string(fid)] = model.FileDownloadInfo{URL: u, MIMEType: file.MimeType}
	}
	return
}

// Get validates the file ID and reads metadata.
func (s *Service) Get(ctx context.Context, fileID base.FileID) (*model.File, error) {
	if err := fileID.Validate(); err != nil {
		return nil, err
	}
	return s.db.File(ctx, fileID)
}

// Delete deletes a global file, removing storage objects before metadata.
func (s *Service) Delete(ctx context.Context, fileID base.FileID) error {
	unlock := s.lock(fileID)
	defer unlock()
	file, err := s.Get(ctx, fileID)
	if err != nil {
		return err
	}
	if file.Role != model.FileRoleManaged {
		return errors.ErrNotFound
	}
	if err := s.storage.Delete(ctx, file, file.PrimaryStorageID); err != nil {
		return err
	}
	s.removeThumbnails(fileID)
	s.invalidateRangeCache(fileID)
	return s.db.DeleteFile(ctx, fileID)
}

// List paginates shared file metadata with optional keyword and media kind filters.
func (s *Service) List(ctx context.Context, filter model.FileFilter, page model.Page) ([]model.File, int64, error) {
	if _, err := page.PageSize(); err != nil {
		return nil, 0, errors.ErrInvalidArgument
	}
	if !model.ValidFileKind(filter.Kind) || len(filter.Keyword) > 4096 {
		return nil, 0, errors.ErrInvalidArgument
	}
	return s.db.Files(ctx, filter, page)
}

// OpenLocal opens only completed local files; remote files redirect through DownloadURL.
func (s *Service) OpenLocal(ctx context.Context, f *model.File) (*os.File, error) {
	if remote, err := s.remoteFile(ctx, f); err != nil || remote {
		return nil, err
	}
	open := func(path string, size int64) (*os.File, error) {
		reader, err := os.Open(path)
		if os.IsNotExist(err) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		info, err := reader.Stat()
		if err != nil {
			reader.Close()
			return nil, err
		}
		if !info.Mode().IsRegular() || info.Size() != size {
			reader.Close()
			return nil, nil
		}
		return reader, nil
	}
	if f.Role == model.FileRoleManaged && f.Status == model.FileStatusSuccess {
		reader, ok, err := s.storage.OpenLocal(ctx, f, f.PrimaryStorageID)
		if err != nil && !os.IsNotExist(err) {
			return nil, err
		}
		if ok && reader != nil {
			info, e := reader.Stat()
			if e == nil && info.Mode().IsRegular() && info.Size() == f.Size {
				return reader, nil
			}
			reader.Close()
			if e != nil {
				return nil, e
			}
		}
	}
	if s.channels != nil {
		var path string
		var size int64
		var err error
		if scoped, ok := s.channels.(channelLocalFiles); ok {
			path, size, _, err = scoped.LocalFileForChannel(ctx, f.ChannelID, string(f.ID))
		} else {
			path, size, _, err = s.channels.LocalFile(ctx, string(f.ID))
		}
		if err != nil {
			return nil, err
		}
		if path != "" {
			if reader, err := open(path, size); err != nil || reader != nil {
				return reader, err
			}
		}
	}
	if f.CachePath != "" && s.cacheDir != "" {
		if filepath.IsLocal(f.CachePath) {
			reader, err := open(filepath.Join(s.cacheDir, f.CachePath), f.CacheSize)
			if err != nil {
				return nil, err
			}
			if reader != nil {
				if err := s.touch(ctx, f); err != nil {
					reader.Close()
					return nil, err
				}
				return reader, nil
			}
		}
		if err := s.db.UpdateFileCache(ctx, f.ID, "", 0, time.Time{}); err != nil {
			return nil, err
		}
	}
	return nil, nil
}

// 64 fixed lock slots bound lock memory; hash collisions only reduce concurrency.
func (s *Service) lock(id base.FileID) func() {
	m := &s.locks[crc32.ChecksumIEEE([]byte(id))%64]
	m.Lock()
	return m.Unlock
}

// validateSourceURL rejects private-network and local-host source URLs; only public HTTPS is allowed.
func validateSourceURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return errors.ErrInvalidArgument.New("Invalid source URL.")
	}
	hostname := u.Hostname()
	if !publicnet.ValidPublicHost(hostname) {
		return errors.ErrPermissionDenied.New("Source URL must point to a public address.")
	}
	return nil
}

// SetPublicURL injects the current origin before requests start.
func (s *Service) SetPublicURL(current func() string) {
	s.currentURL = current
}

// SetRangeCacheLimit configures the in-memory range read-ahead byte cap; non-positive values restore the default.
func (s *Service) SetRangeCacheLimit(maxBytes int64) {
	s.rangeCache().setMaxBytes(maxBytes)
}

func (s *Service) rangeCache() *rangeCache {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ranges == nil {
		s.ranges = newRangeCache(defaultRangeCacheMaxBytes)
	}
	return s.ranges
}

func (s *Service) invalidateRangeCache(fileID base.FileID) {
	s.mu.Lock()
	rc := s.ranges
	s.mu.Unlock()
	if rc != nil {
		rc.evictFile(fileID)
	}
}

// InvalidateChannel clears cached channel locality, read-only location entries, and range chunks for a disconnected, removed, or replaced Channel.
func (s *Service) InvalidateChannel(channelID base.ChannelID) {
	if channelID == "" {
		return
	}
	s.mu.Lock()
	delete(s.channelRemote, channelID)
	rc := s.ranges
	lc := s.located
	s.mu.Unlock()
	if rc != nil {
		rc.evictScope("ch:" + string(channelID))
	}
	if lc != nil {
		lc.evictChannel(channelID)
	}
}

func (s *Service) publicOrigin() string {
	if s.currentURL != nil {
		return s.currentURL()
	}
	return s.origin
}
