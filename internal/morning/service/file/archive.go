package file

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/rs/zerolog"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/publicnet"
	"github.com/vibeidle/morning/internal/base/storage"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/mediaref"
)

// ReadChannel passes an ordinary read through without following redirects. Object targets
// archive a local Channel's 200 stream independently of reader cancellation; Range starts a separate full read.
// Files held by another instance never enter an archive or cache path.
// It rechecks the file under lock only when remote archiving is enabled, and releases the lock before network I/O.
func (s *Service) ReadChannel(ctx context.Context, f *model.File, method string, ref mediaref.Reference, header http.Header) (*http.Response, error) {
	if remote, err := s.remoteFile(ctx, f); err != nil {
		return nil, err
	} else if remote {
		return s.readOwner(ctx, f, method, ref, header)
	}
	if s.channels == nil {
		return nil, errors.ErrUnavailable
	}
	var backend storage.Backend
	if s.storage != nil {
		backend = s.storage.GetBackend("")
	}
	needsArchive := !f.Located && method == http.MethodGet && backend != nil && backend.Type() != storage.TypeLocal && f.Size <= model.MaxFileSize
	if !needsArchive {
		return s.readLocalChannel(ctx, f, method, ref, header)
	}
	unlock := s.lock(f.ID)
	current, err := s.db.File(ctx, f.ID)
	if err != nil {
		unlock()
		return nil, err
	}
	f = current
	if f.Role == model.FileRoleManaged {
		unlock()
		if method == http.MethodHead {
			return &http.Response{StatusCode: 200, Body: http.NoBody, ContentLength: f.Size, Header: http.Header{"Content-Type": {f.MimeType}, "Content-Length": {strconv.FormatInt(f.Size, 10)}}}, nil
		}
		target, err := s.DownloadURL(ctx, f.ID, 3600)
		if err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: 302, Body: http.NoBody, Header: http.Header{"Location": {target}}}, nil
	}
	s.mu.Lock()
	if s.stopping || s.archiving[f.ID] {
		s.mu.Unlock()
		unlock()
		return s.readLocalChannel(ctx, f, method, ref, header)
	}
	if s.archiving == nil {
		s.archiving = map[base.FileID]bool{}
	}
	s.archiving[f.ID] = true
	s.wg.Add(1)
	s.mu.Unlock()
	unlock()
	finish := func() { s.mu.Lock(); delete(s.archiving, f.ID); s.mu.Unlock(); s.wg.Done() }
	work := context.WithoutCancel(ctx)
	if s.ctx != nil {
		work = s.ctx
	}
	if header.Get("Range") != "" {
		go func() {
			defer finish()
			response, err := s.channels.GetFile(work, f.ChannelID, http.MethodGet, ref, nil)
			if err != nil {
				return
			}
			defer response.Body.Close()
			if response.StatusCode == 200 && response.ContentLength <= model.MaxFileSize {
				s.archive(work, f, backend, response, nil)
			}
		}()
		return s.readLocalChannel(ctx, f, method, ref, header)
	}
	response, err := s.channels.GetFile(work, f.ChannelID, method, ref, header)
	if err != nil {
		finish()
		return nil, err
	}
	if response.StatusCode != 200 || response.ContentLength > model.MaxFileSize {
		finish()
		return response, nil
	}
	source := response.Body
	reader, writer := io.Pipe()
	stop := context.AfterFunc(ctx, func() { reader.CloseWithError(ctx.Err()) })
	response.Body = &archiveReader{PipeReader: reader, stop: stop}
	saved := *response
	saved.Body = source
	go func() {
		defer finish()
		defer source.Close()
		err := s.archive(work, f, backend, &saved, writer)
		writer.CloseWithError(err)
	}()
	return response, nil
}

func (s *Service) readLocalChannel(ctx context.Context, f *model.File, method string, ref mediaref.Reference, header http.Header) (*http.Response, error) {
	var resp *http.Response
	var err error
	handled := false
	if f.ChannelID != "" && method == http.MethodGet && header != nil && header.Get("Range") != "" {
		scope := "ch:" + string(f.ChannelID)
		resp, handled, err = s.rangeCache().tryRead(ctx, s.ctx, scope, f.ID, method, header, func(fetchCtx context.Context, fetchHeader http.Header) (*http.Response, error) {
			return s.channels.GetFile(fetchCtx, f.ChannelID, http.MethodGet, ref, fetchHeader)
		})
	}
	if !handled {
		resp, err = s.readOwner(ctx, f, method, ref, header)
	}
	if f.Located && f.ChannelID != "" && (errors.Is(err, errors.ErrNotFound) || errors.Is(err, errors.ErrUnavailable) || (resp != nil && resp.StatusCode == http.StatusNotFound)) {
		s.EvictLocatedOwner(f.ID, f.ChannelID)
	}
	return resp, err
}

type archiveReader struct {
	*io.PipeReader
	stop func() bool
}

func (r *archiveReader) Close() error { r.stop(); return r.PipeReader.Close() }

// archive does not turn a valid, complete source response into a read error when archival fails.
func (s *Service) archive(ctx context.Context, f *model.File, backend storage.Backend, response *http.Response, client *io.PipeWriter) error {
	if client != nil {
		return s.archiveFirstRead(ctx, f, backend, response, client)
	}
	upload, write := io.Pipe()
	var wg sync.WaitGroup
	var uploadErr error
	wg.Go(func() {
		uploadErr = backend.Upload(ctx, f.ObjectID(), response.Header.Get("Content-Type"), upload)
		upload.CloseWithError(uploadErr)
	})
	hash := sha256.New()
	var size int64
	buf := make([]byte, 64<<10)
	var readErr error
	uploading := true
	for {
		n, err := response.Body.Read(buf)
		if n > 0 {
			size += int64(n)
			hash.Write(buf[:n])
			if uploading {
				if size > model.MaxFileSize {
					write.CloseWithError(errors.ErrResourceExhausted)
					uploading = false
				} else if _, err := write.Write(buf[:n]); err != nil {
					uploading = false
				}
			}
		}
		if err != nil {
			if err != io.EOF {
				readErr = err
			}
			break
		}
	}
	write.CloseWithError(readErr)
	wg.Wait()
	digest := hex.EncodeToString(hash.Sum(nil))
	contentErr := readErr
	if (response.ContentLength >= 0 && size != response.ContentLength) || (f.Size >= 0 && size != f.Size) || (f.Hash != "" && digest != f.Hash) {
		contentErr = errors.ErrConflict.New("File content differs from its identity.")
	}
	err := contentErr
	if err == nil {
		err = uploadErr
	}
	if err == nil && size > model.MaxFileSize {
		err = errors.ErrResourceExhausted
	}
	if err == nil {
		err = s.verifyObject(ctx, backend, f.ObjectID(), size, digest)
	}
	if err == nil {
		next := *f
		next.Size = size
		next.Hash = digest
		next.MimeType = response.Header.Get("Content-Type")
		next.PrimaryStorageID = backend.ID()
		next.InstanceID = s.instanceID
		unlock := s.lock(f.ID)
		err = s.db.ManageKnownFile(ctx, &next)
		unlock()
		if err == nil {
			s.invalidateRangeCache(f.ID)
		}
	}
	if err != nil {
		if deleteErr := backend.Delete(ctx, f.ObjectID()); deleteErr != nil {
			zerolog.Ctx(ctx).Error().Str("fileID", string(f.ID)).Msg("Cannot remove incomplete archived file")
		}
		zerolog.Ctx(ctx).Warn().Str("fileID", string(f.ID)).Msg("First-read file archive failed; next read may retry")
	}
	return contentErr
}

const archiveTempPrefix = ".first-read-"

// archiveFirstRead finishes the reader before uploading, and uploads only a complete, verified copy.
func (s *Service) archiveFirstRead(ctx context.Context, f *model.File, backend storage.Backend, response *http.Response, client *io.PipeWriter) error {
	var tmp *os.File
	var copyErr error = errors.ErrUnavailable.New("File cache is not initialized.")
	if s.cacheDir != "" {
		tmp, copyErr = os.CreateTemp(s.cacheDir, archiveTempPrefix)
	}
	if tmp != nil {
		defer func() {
			tmp.Close()
			if err := os.Remove(tmp.Name()); err != nil && !os.IsNotExist(err) {
				zerolog.Ctx(ctx).Error().Str("fileID", string(f.ID)).Msg("Cannot remove first-read temporary file")
			}
		}()
	}
	source := verifyResponse(response, f).Body
	var size int64
	var contentErr error
	reader := client
	buf := make([]byte, bufferSize)
	for {
		n, err := source.Read(buf)
		if n > 0 {
			size += int64(n)
			if copyErr == nil {
				if size > model.MaxFileSize {
					copyErr = errors.ErrResourceExhausted
				} else {
					_, copyErr = tmp.Write(buf[:n])
				}
			}
			if reader != nil {
				if _, err := reader.Write(buf[:n]); err != nil {
					reader = nil
				}
			}
		}
		if err != nil {
			if err != io.EOF {
				contentErr = err
			}
			break
		}
	}
	if response.ContentLength >= 0 && size != response.ContentLength {
		contentErr = errors.ErrConflict.New("File content differs from its identity.")
	}
	client.CloseWithError(contentErr)
	if contentErr != nil {
		return contentErr
	}
	if copyErr == nil {
		_, copyErr = tmp.Seek(0, io.SeekStart)
	}
	if copyErr != nil {
		zerolog.Ctx(ctx).Warn().Str("fileID", string(f.ID)).Msg("First-read temporary copy failed; next read may retry")
		return nil
	}
	saved := *response
	saved.Body = tmp
	return s.archive(ctx, f, backend, &saved, nil)
}

func (s *Service) verifyObject(ctx context.Context, backend storage.Backend, key string, size int64, digest string) error {
	actual, _, err := backend.Stat(ctx, key)
	if err != nil {
		return err
	}
	if actual != size {
		return errors.ErrConflict
	}
	target, err := backend.DownloadURL(ctx, key, 300)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return err
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := publicnet.DoWithIdleTimeout(client, req, time.Minute)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != 200 {
		return errors.ErrUpstream
	}
	hash := sha256.New()
	n, err := io.Copy(hash, io.LimitReader(response.Body, size+1))
	if err != nil {
		return err
	}
	if n != size || hex.EncodeToString(hash.Sum(nil)) != digest {
		return errors.ErrConflict
	}
	return nil
}

func (s *Service) readOwner(ctx context.Context, f *model.File, method string, ref mediaref.Reference, header http.Header) (*http.Response, error) {
	var response *http.Response
	var err error
	if f.RemoteID != "" {
		if s.links == nil {
			return nil, errors.ErrUnavailable
		}
		response, err = s.links.GetFile(ctx, f.RemoteID, method, ref, header)
	} else {
		if s.channels == nil {
			return nil, errors.ErrUnavailable
		}
		response, err = s.channels.GetFile(ctx, f.ChannelID, method, ref, header)
	}
	if err != nil {
		return nil, err
	}
	return verifyResponse(response, f), nil
}
