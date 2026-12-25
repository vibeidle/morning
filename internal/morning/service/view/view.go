// Package view serves stateless single-document Channel views and the shared view state store.
// Every operation authorizes the caller's current principal; there are no view sessions.
package view

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	stderrors "errors"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/pluginview"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/mediaref"
)

const (
	documentCacheEntries = 32
	documentCacheBytes   = 64 << 20
	// MaxFileBytes bounds a digest-verified file read; unverified reads stream without a bound.
	MaxFileBytes = 64 << 20
)

var (
	// ErrViewChanged means the requested digest is not the Channel's current declaration.
	ErrViewChanged = errors.Define("view.changed", errors.Conflict, "The Channel view changed; reload it", "Read the Channel's current uiManifest and open its digest.")
	// ErrDigestMismatch means the Channel served bytes that does not match the declared digest; nothing is served or cached.
	ErrDigestMismatch = errors.Define("view.digest_mismatch", errors.Upstream, "The Channel served content that does not match its declared SHA-256", "The Channel must publish changed content under a new digest.")
	// ErrNoView means the Channel declares no custom view.
	ErrNoView = errors.Define("view.missing", errors.NotFound, "The Channel declares no custom view", "")
)

// Channels returns a Channel's current UI declaration and opens files through that Channel's own route.
type Channels interface {
	UIManifest(context.Context, base.ChannelID, bool) (*model.ChannelUIManifest, error)
	OpenFile(context.Context, base.ChannelID, mediaref.Reference) (*http.Response, error)
}

// Publisher publishes view state change notifications; without injection, no events are emitted.
type Publisher interface {
	Publish(context.Context, event.Event) (event.PublishResult, error)
}

// Service has no per-viewer state; the memory and disk caches hold verified content keyed by SHA-256 only.
type Service struct {
	store            *db.Store
	channels         Channels
	publisher        Publisher
	pluginVisibility func(context.Context, string) (string, error)
	cacheDir         string
	documents        *pluginview.Cache
	docFlight        singleflight.Group
	fileFlight       singleflight.Group
	maxScopeBytes    int64
	now              func() time.Time
}

// SetMaxScopeBytes overrides the per-scope KV byte quota when positive.
func (s *Service) SetMaxScopeBytes(limit int64) { s.maxScopeBytes = limit }

// SetPublisher connects the event hub for view.kv_changed notifications.
func (s *Service) SetPublisher(p Publisher) { s.publisher = p }

// SetPluginVisibility injects a lookup returning a plugin's effective visibility ("admin" or "workspace").
func (s *Service) SetPluginVisibility(fn func(context.Context, string) (string, error)) {
	s.pluginVisibility = fn
}

type verifiedBytes struct {
	data        []byte
	contentType string
}

// New creates a Channel view service. When cacheDir is non-empty, verified raw view bytes are cached on disk by SHA-256.
func New(store *db.Store, channels Channels, cacheDir string) *Service {
	return &Service{
		store:     store,
		channels:  channels,
		cacheDir:  cacheDir,
		documents: pluginview.NewCache(documentCacheEntries, documentCacheBytes),
		now:       time.Now,
	}
}

func canRead(ctx context.Context, id base.ChannelID) error {
	if p := auth.FromContext(ctx); p == nil || !p.CanReadChannel(string(id)) {
		return errors.ErrPermissionDenied.New("This channel is outside the credential scope.")
	}
	return nil
}

func digestMatches(data []byte, sha string) bool {
	sum := sha256.Sum256(data)
	return subtle.ConstantTimeCompare([]byte(hex.EncodeToString(sum[:])), []byte(sha)) == 1
}

func sameMediaFile(rawRef string, parsed mediaref.Reference) bool {
	other, err := mediaref.Parse(rawRef)
	return err == nil && other.FileID == parsed.FileID
}

const (
	maxCachedContentTypeBytes = 512
	singleflightTimeout       = 60 * time.Second
)

// doSingleflight deduplicates concurrent cold loads by key while honoring each caller's context cancellation
// independently of the shared detached upstream fetch.
func doSingleflight[T any](ctx context.Context, group *singleflight.Group, key string, fn func(context.Context) (T, error)) (T, error) {
	var zero T
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	ch := group.DoChan(key, func() (any, error) {
		flightCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), singleflightTimeout)
		defer cancel()
		return fn(flightCtx)
	})
	select {
	case <-ctx.Done():
		return zero, ctx.Err()
	case res := <-ch:
		if res.Err != nil {
			return zero, res.Err
		}
		return res.Val.(T), nil
	}
}

// readDiskCache returns raw cached bytes and their persisted Content-Type only after verifying both size bound and SHA-256 digest.
// Corrupt or oversized entries are removed immediately alongside their metadata sidecar.
func (s *Service) readDiskCache(sha string, limit int64) ([]byte, string, bool) {
	if s.cacheDir == "" || !model.ValidSHA256(sha) {
		return nil, "", false
	}
	path := filepath.Join(s.cacheDir, sha)
	typePath := path + ".type"
	file, err := os.Open(path)
	if err != nil {
		return nil, "", false
	}
	data, readErr := io.ReadAll(io.LimitReader(file, limit+1))
	_ = file.Close()
	if readErr != nil || int64(len(data)) > limit || !digestMatches(data, sha) {
		_ = os.Remove(path)
		_ = os.Remove(typePath)
		return nil, "", false
	}
	kind := ""
	if typeFile, err := os.Open(typePath); err == nil {
		rawType, err := io.ReadAll(io.LimitReader(typeFile, maxCachedContentTypeBytes+1))
		_ = typeFile.Close()
		if err != nil || len(rawType) > maxCachedContentTypeBytes {
			_ = os.Remove(path)
			_ = os.Remove(typePath)
			return nil, "", false
		}
		kind = strings.TrimSpace(string(rawType))
	} else if !stderrors.Is(err, os.ErrNotExist) {
		return nil, "", false
	}
	if kind == "" {
		kind = http.DetectContentType(data)
	}
	return data, kind, true
}

func writeAtomicCacheFile(dir, name string, data []byte) {
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return
	}
	tmpName := tmp.Name()
	_, writeErr := tmp.Write(data)
	closeErr := tmp.Close()
	if writeErr != nil || closeErr != nil {
		_ = os.Remove(tmpName)
		return
	}
	if err := os.Chmod(tmpName, 0o644); err != nil {
		_ = os.Remove(tmpName)
		return
	}
	if err := os.Rename(tmpName, filepath.Join(dir, name)); err != nil {
		_ = os.Remove(tmpName)
	}
}

// writeDiskCache persists verified raw bytes and their Content-Type atomically under 0755/0644 permissions without failing the response on disk errors.
func (s *Service) writeDiskCache(sha string, data []byte, contentType string) {
	if s.cacheDir == "" || !model.ValidSHA256(sha) || len(contentType) > maxCachedContentTypeBytes {
		return
	}
	if err := os.MkdirAll(s.cacheDir, 0o755); err != nil {
		return
	}
	if contentType != "" {
		writeAtomicCacheFile(s.cacheDir, sha+".type", []byte(contentType))
	}
	writeAtomicCacheFile(s.cacheDir, sha, data)
}

// PruneCache deletes leftover temp files and cached digests not referenced by any persisted Channel ui_manifest.
func (s *Service) PruneCache(ctx context.Context) error {
	if s.cacheDir == "" || s.store == nil {
		return nil
	}
	entries, err := os.ReadDir(s.cacheDir)
	if stderrors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	keep := map[string]struct{}{}
	after := ""
	for {
		rows, err := s.store.Channels(ctx, model.Page{After: after, Limit: 500}, nil)
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			break
		}
		for _, row := range rows {
			manifest, err := row.DecodeUIManifest()
			if err != nil || manifest == nil || manifest.UI == nil {
				continue
			}
			keep[manifest.UI.SHA256] = struct{}{}
			if manifest.UI.BundleSHA256 != "" {
				keep[manifest.UI.BundleSHA256] = struct{}{}
			}
			for _, asset := range manifest.UI.Assets {
				keep[asset.SHA256] = struct{}{}
			}
		}
		after = string(rows[len(rows)-1].ID)
		if len(rows) < 500 {
			break
		}
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if strings.HasPrefix(name, ".tmp-") {
			_ = os.Remove(filepath.Join(s.cacheDir, name))
			continue
		}
		key := strings.TrimSuffix(name, ".type")
		if _, ok := keep[key]; !ok {
			_ = os.Remove(filepath.Join(s.cacheDir, name))
		}
	}
	return nil
}

// manifest returns the current custom UI; a remote Channel is asked again when the request names another digest.
func (s *Service) manifest(ctx context.Context, id base.ChannelID, sha string) (*model.ChannelCustomUI, error) {
	current, err := s.channels.UIManifest(ctx, id, false)
	if err != nil {
		return nil, err
	}
	if current == nil || current.UI == nil || current.UI.ViewSHA256() != sha {
		if current, err = s.channels.UIManifest(ctx, id, true); err != nil {
			return nil, err
		}
	}
	if current == nil || current.UI == nil {
		return nil, ErrNoView
	}
	return current.UI, nil
}

// ChannelDocument returns the Channel's declared pre-split document when sha is its current digest.
// Single-file views verify raw bytes against ui.sha256; bundled views verify entry and every asset
// against their individual digests, double-verify the assembled snapshot against ui.bundleSHA256,
// and bundle via pluginview.BundleWeb.
func (s *Service) ChannelDocument(ctx context.Context, id base.ChannelID, sha string) (*pluginview.PreparedDocument, error) {
	if err := canRead(ctx, id); err != nil {
		return nil, err
	}
	if !model.ValidSHA256(sha) {
		return nil, errors.ErrInvalidArgument.New("The view digest must be 64 lowercase hex characters.")
	}
	ui, err := s.manifest(ctx, id, sha)
	if err != nil {
		return nil, err
	}
	if ui.ViewSHA256() != sha {
		return nil, ErrViewChanged
	}
	if cached, ok := s.documents.Get(sha); ok {
		return cached, nil
	}
	return doSingleflight(ctx, &s.docFlight, sha, func(flightCtx context.Context) (*pluginview.PreparedDocument, error) {
		if cached, ok := s.documents.Get(sha); ok {
			return cached, nil
		}
		if ui.Bundle {
			prepared, err := s.buildBundledChannelDocument(flightCtx, id, ui)
			if err != nil {
				return nil, err
			}
			s.documents.Add(sha, prepared)
			return prepared, nil
		}
		raw, _, err := s.verifiedRead(flightCtx, id, ui.Document, sha, pluginview.MaxOutput)
		if err != nil {
			return nil, err
		}
		prepared, err := pluginview.PrepareDocument(raw, pluginview.PrepareOptions{})
		if err != nil {
			return nil, errors.ErrUpstream.Wrap(err, "Cannot prepare the Channel view document.")
		}
		s.documents.Add(sha, prepared)
		return prepared, nil
	})
}

func (s *Service) buildBundledChannelDocument(ctx context.Context, id base.ChannelID, ui *model.ChannelCustomUI) (*pluginview.PreparedDocument, error) {
	entryRaw, _, err := s.verifiedRead(ctx, id, ui.Document, ui.SHA256, pluginview.MaxOutput)
	if err != nil {
		return nil, err
	}
	files := make(map[string][]byte, len(ui.Assets)+1)
	files[model.ChannelBundleEntry] = entryRaw
	var totalBytes int64 = int64(len(entryRaw))
	for _, name := range slices.Sorted(maps.Keys(ui.Assets)) {
		if name == model.ChannelBundleEntry {
			continue
		}
		asset := ui.Assets[name]
		data, _, err := s.verifiedRead(ctx, id, asset.Ref, asset.SHA256, pluginview.MaxOutput)
		if err != nil {
			return nil, err
		}
		totalBytes += int64(len(data))
		if totalBytes > MaxFileBytes {
			return nil, errors.ErrContentTooLarge.New("The Channel view bundle exceeds the size limit.")
		}
		files[name] = data
	}
	snapshot := pluginview.Snapshot{Entry: model.ChannelBundleEntry, Files: files}
	if subtle.ConstantTimeCompare([]byte(snapshot.Digest()), []byte(ui.BundleSHA256)) != 1 {
		return nil, ErrDigestMismatch
	}
	prepared, err := pluginview.BundleWeb(ctx, snapshot)
	if err != nil {
		return nil, errors.ErrUpstream.Wrap(err, "Cannot bundle the Channel view document.")
	}
	return prepared, nil
}

// verifiedRead reads at most limit bytes and returns them only when their SHA-256 equals sha.
func (s *Service) verifiedRead(ctx context.Context, id base.ChannelID, ref, sha string, limit int64) ([]byte, string, error) {
	parsed, err := mediaref.Parse(ref)
	if err != nil {
		return nil, "", errors.ErrInvalidArgument.New("ref must be a valid media:// reference.")
	}
	if cached, kind, ok := s.readDiskCache(sha, limit); ok {
		return cached, kind, nil
	}
	res, err := doSingleflight(ctx, &s.fileFlight, sha, func(flightCtx context.Context) (verifiedBytes, error) {
		if cached, kind, ok := s.readDiskCache(sha, limit); ok {
			return verifiedBytes{data: cached, contentType: kind}, nil
		}
		response, err := s.channels.OpenFile(flightCtx, id, parsed)
		if err != nil {
			return verifiedBytes{}, err
		}
		defer response.Body.Close()
		data, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
		if err != nil {
			return verifiedBytes{}, errors.ErrUpstream.Wrap(err, "Cannot read the Channel file.")
		}
		if int64(len(data)) > limit {
			return verifiedBytes{}, errors.ErrContentTooLarge.New("The Channel file exceeds the view size limit.")
		}
		if !digestMatches(data, sha) {
			return verifiedBytes{}, ErrDigestMismatch
		}
		kind := strings.TrimSpace(response.Header.Get("Content-Type"))
		if kind == "" {
			kind = http.DetectContentType(data)
		}
		s.writeDiskCache(sha, data, kind)
		return verifiedBytes{data: data, contentType: kind}, nil
	})
	if err != nil {
		return nil, "", err
	}
	return res.data, res.contentType, nil
}

// ChannelFile reads a media:// reference through the Channel's own file route. A declared asset must be requested with
// its declared digest; any supplied digest is verified before a byte is returned.
func (s *Service) ChannelFile(ctx context.Context, id base.ChannelID, ref, sha string) (model.ChannelViewFile, error) {
	if err := canRead(ctx, id); err != nil {
		return model.ChannelViewFile{}, err
	}
	parsed, err := mediaref.Parse(ref)
	if err != nil {
		return model.ChannelViewFile{}, errors.ErrInvalidArgument.New("ref must be a valid media:// reference.")
	}
	if sha != "" && !model.ValidSHA256(sha) {
		return model.ChannelViewFile{}, errors.ErrInvalidArgument.New("sha256 must be 64 lowercase hex characters.")
	}
	current, err := s.channels.UIManifest(ctx, id, false)
	if err != nil {
		return model.ChannelViewFile{}, err
	}
	if current != nil && current.UI != nil {
		for _, asset := range current.UI.Assets {
			if (asset.Ref == ref || sameMediaFile(asset.Ref, parsed)) && asset.SHA256 != sha {
				return model.ChannelViewFile{}, errors.ErrInvalidArgument.New("A declared asset must be requested with its declared sha256.")
			}
		}
		if (current.UI.Document == ref || sameMediaFile(current.UI.Document, parsed)) && current.UI.SHA256 != sha {
			return model.ChannelViewFile{}, errors.ErrInvalidArgument.New("The view document must be requested with its declared sha256.")
		}
	}
	if sha != "" {
		data, kind, err := s.verifiedRead(ctx, id, ref, sha, MaxFileBytes)
		if err != nil {
			return model.ChannelViewFile{}, err
		}
		return model.ChannelViewFile{Body: io.NopCloser(bytes.NewReader(data)), ContentType: kind, Size: int64(len(data))}, nil
	}
	response, err := s.channels.OpenFile(ctx, id, parsed)
	if err != nil {
		return model.ChannelViewFile{}, err
	}
	return model.ChannelViewFile{Body: response.Body, ContentType: response.Header.Get("Content-Type"), Size: response.ContentLength}, nil
}
