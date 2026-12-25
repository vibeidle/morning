package file

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/publicnet"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/mediaref"
)

const cacheTempPrefix = ".cache-download-"

// Initialize establishes the instance identity and cache location before accepting requests.
func (s *Service) Initialize(ctx context.Context, home string) error {
	instance, err := s.db.EnsureMorning(ctx)
	if err != nil {
		return err
	}
	s.instanceID = instance.ID
	s.cacheDir, err = filepath.Abs(filepath.Join(home, "cache"))
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.cacheDir, 0755); err != nil {
		return err
	}
	entries, err := os.ReadDir(s.cacheDir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasPrefix(entry.Name(), archiveTempPrefix) {
			if err := os.Remove(filepath.Join(s.cacheDir, entry.Name())); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
	}
	return nil
}

func validLocal(path string, size int64) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && info.Size() == size
}

// LocalPath returns a verified existing file, coalescing downloads of the same ID.
// A caller's cancellation stops its wait, not the shared transfer.
func (s *Service) LocalPath(ctx context.Context, f *model.File, raw string) (string, error) {
	if remote, err := s.remoteFile(ctx, f); err != nil {
		return "", err
	} else if remote {
		return "", errors.ErrUnavailable
	}

	if s.cacheDir == "" {
		return "", errors.ErrUnavailable.New("File cache is not initialized.")
	}
	result := s.cacheFlights.DoChan(string(f.ID), func() (any, error) {
		s.mu.Lock()
		if s.stopping {
			s.mu.Unlock()
			return "", errors.ErrUnavailable
		}
		s.wg.Add(1)
		s.mu.Unlock()
		defer s.wg.Done()
		work := context.WithoutCancel(ctx)
		if s.ctx != nil {
			work = s.ctx
		}
		unlock := s.lock(f.ID)
		defer unlock()
		row, err := s.db.File(work, f.ID)
		if err != nil {
			return "", err
		}
		if local, err := s.OpenLocal(work, row); err != nil {
			return "", err
		} else if local != nil {
			path, err := filepath.Abs(local.Name())
			local.Close()
			return path, err
		}
		response, err := s.open(work, row, raw)
		if err != nil {
			return "", err
		}
		defer response.Body.Close()
		reader := bufio.NewReader(response.Body)
		first, _ := reader.Peek(512)
		ext := cacheExtension(row, raw, response.Header.Get("Content-Type"), first)
		tmp, err := os.OpenFile(filepath.Join(s.cacheDir, cacheTempPrefix+rand.Text()), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
		if err != nil {
			return "", err
		}
		defer os.Remove(tmp.Name())
		hash := sha256.New()
		size, copyErr := io.Copy(io.MultiWriter(tmp, hash), reader)
		closeErr := tmp.Close()
		if copyErr != nil {
			return "", copyErr
		}
		if closeErr != nil {
			return "", closeErr
		}
		digest := hex.EncodeToString(hash.Sum(nil))
		if row.Size >= 0 && size != row.Size || response.ContentLength >= 0 && size != response.ContentLength || row.Hash != "" && row.Hash != digest || row.ExpectedHash != "" && row.ExpectedHash != digest {
			return "", errors.ErrConflict.New("File content differs from its identity.")
		}
		name := string(row.ID) + "-" + rand.Text() + ext
		path := filepath.Join(s.cacheDir, name)
		fields := map[string]any{"hash": digest, "size": size}
		if row.Ext == "" && row.Role == model.FileRoleKnown {
			fields["ext"] = ext
		}
		if row.MimeType == "" {
			fields["mime_type"] = response.Header.Get("Content-Type")
		}
		if err := s.db.UpdateFileStatus(work, row.ID, row.Status, fields); err != nil {
			return "", err
		}
		if err := s.db.UpdateFileCache(work, row.ID, name, size, sqltype.NormalizeTime(time.Now())); err != nil {
			return "", err
		}
		if err := os.Rename(tmp.Name(), path); err != nil {
			return "", errors.Join(err, s.db.UpdateFileCache(work, row.ID, "", 0, time.Time{}))
		}
		if !validLocal(path, size) {
			return "", errors.ErrUnavailable.New("Cached file disappeared.")
		}
		row.CachePath = name
		s.invalidateRangeCache(row.ID)
		return path, s.touch(work, row)
	})
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case r := <-result:
		if r.Err != nil {
			return "", r.Err
		}
		return r.Val.(string), nil
	}
}

func (s *Service) touch(ctx context.Context, f *model.File) error {
	now := sqltype.NormalizeTime(time.Now())
	s.mu.Lock()
	if s.used == nil {
		s.used = map[base.FileID]time.Time{}
	}
	s.used[f.ID] = now
	s.mu.Unlock()
	return s.db.TouchFileCache(ctx, f.ID, now)
}

func usableExtension(ext string) string {
	ext = strings.TrimPrefix(ext, ".")
	if ext == "" {
		return ""
	}
	if _, err := mediaref.Parse("media://file_0000000000e008000000000000." + ext); err != nil {
		return ""
	}
	return "." + ext
}

// cacheExtension prefers the source suffix, then conventional media-player suffixes over MIME aliases.
func cacheExtension(f *model.File, raw, contentType string, first []byte) string {
	if ext := usableExtension(f.Ext); ext != "" {
		return ext
	}
	if ref, err := mediaref.Parse(raw); err == nil {
		if ext := usableExtension(ref.Ext); ext != "" {
			return ext
		}
		if ext := usableExtension(filepath.Ext(ref.Name)); ext != "" {
			return ext
		}
	}
	for _, typ := range []string{contentType, http.DetectContentType(first)} {
		typ, _, _ = mime.ParseMediaType(typ)
		switch typ {
		case "video/mp4":
			return ".mp4"
		case "audio/mpeg":
			return ".mp3"
		case "image/jpeg":
			return ".jpg"
		}
		extensions, _ := mime.ExtensionsByType(typ)
		for _, ext := range extensions {
			if ext = usableExtension(ext); ext != "" {
				return ext
			}
		}
	}
	return ""
}

// Open reads full content for local consumers and backups, following redirects only on this path.
// source is the Channel whose message carried the reference; see Lookup.
func (s *Service) Open(ctx context.Context, raw string, source base.ChannelID) (*http.Response, error) {
	f, err := s.Lookup(ctx, raw, source)
	if err != nil {
		return nil, err
	}
	return s.open(ctx, f, raw)
}
func (s *Service) open(ctx context.Context, f *model.File, raw string) (*http.Response, error) {
	if local, err := s.OpenLocal(ctx, f); err != nil {
		return nil, err
	} else if local != nil {
		return &http.Response{StatusCode: 200, Body: local, ContentLength: f.Size, Header: http.Header{"Content-Type": {f.MimeType}}}, nil
	}
	if f.RemoteID != "" {
		ref, err := mediaref.Parse(raw)
		if err != nil {
			return nil, err
		}
		response, err := s.readOwner(ctx, f, http.MethodGet, ref, nil)
		if err != nil {
			return nil, err
		}
		client := *s.client
		client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		for redirects := 0; response.StatusCode == http.StatusFound; redirects++ {
			target := response.Header.Get("Location")
			response.Body.Close()
			if redirects >= 5 || !channelclient.ValidRedirect(target) {
				return nil, errors.ErrUpstream.New("Invalid file redirect.")
			}
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
			if err != nil {
				return nil, err
			}
			response, err = publicnet.DoWithIdleTimeout(&client, req, time.Minute)
			if err != nil {
				return nil, err
			}
		}
		if response.StatusCode != http.StatusOK {
			response.Body.Close()
			return nil, errors.ErrUpstream
		}
		return response, nil
	}
	if f.Role == model.FileRoleKnown && f.ChannelID != "" {
		if s.channels == nil {
			return nil, errors.ErrUnavailable
		}
		ref, err := mediaref.Parse(raw)
		if err != nil {
			return nil, err
		}
		response, err := s.channels.OpenFile(ctx, f.ChannelID, ref)
		if err != nil {
			return nil, err
		}
		return verifyResponse(response, f), nil
	}
	target := f.URL
	client := s.client
	if f.Role == model.FileRoleManaged && f.Status == model.FileStatusSuccess {
		var err error
		target, err = s.DownloadURL(ctx, f.ID, 3600)
		if err != nil {
			return nil, err
		}
		if strings.HasPrefix(target, "/") || target == s.publicOrigin()+"/files/"+string(f.ID) {
			return nil, errors.ErrUnavailable
		}
		client = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	if target == "" {
		return nil, errors.ErrUnavailable
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	response, err := publicnet.DoWithIdleTimeout(client, req, time.Minute)
	if err != nil {
		return nil, err
	}
	if response.StatusCode != 200 {
		response.Body.Close()
		return nil, errors.ErrUpstream
	}
	return verifyResponse(response, f), nil
}

// SweepCache removes recorded cache copies and stale cache temporaries, retaining all rows and owners.
// It leaves temporaries less than an hour old for active downloads.
func (s *Service) SweepCache(ctx context.Context, capBytes int64, expiry time.Duration) error {
	if s.cacheDir == "" {
		return nil
	}
	rows, err := s.db.CachedFiles(ctx)
	if err != nil {
		return err
	}
	now := time.Now()
	s.mu.Lock()
	for i := range rows {
		rows[i].CacheUsedAt = maxTime(rows[i].CacheUsedAt, s.used[rows[i].ID])
	}
	s.mu.Unlock()
	slices.SortFunc(rows, func(a, b model.File) int { return a.CacheUsedAt.Compare(b.CacheUsedAt) })
	var total int64
	for _, f := range rows {
		total += f.CacheSize
	}
	for _, f := range rows {
		unlock := s.lock(f.ID)
		current, err := s.db.File(ctx, f.ID)
		if err != nil {
			unlock()
			return err
		}
		if current.CachePath != f.CachePath {
			unlock()
			continue
		}
		path := filepath.Join(s.cacheDir, f.CachePath)
		s.mu.Lock()
		used := s.used[f.ID]
		s.mu.Unlock()
		used = maxTime(used, f.CacheUsedAt)
		missing := !filepath.IsLocal(f.CachePath) || !validLocal(path, f.CacheSize)
		evict := now.Sub(used) > 5*time.Minute && (now.Sub(used) > expiry || total > capBytes)
		if missing || evict {
			if !missing {
				if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
					unlock()
					return err
				}
			}
			if err := s.db.UpdateFileCache(ctx, f.ID, "", 0, time.Time{}); err != nil {
				unlock()
				return err
			}
			total -= f.CacheSize
			s.mu.Lock()
			delete(s.used, f.ID)
			s.mu.Unlock()
		}
		unlock()
	}
	entries, err := os.ReadDir(s.cacheDir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), cacheTempPrefix) || entry.IsDir() {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if now.Sub(info.ModTime()) < time.Hour {
			continue
		}
		if err := os.Remove(filepath.Join(s.cacheDir, entry.Name())); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}
func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}
