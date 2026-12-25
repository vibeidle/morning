package provider

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	json "encoding/json/v2"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unicode"

	"github.com/vibeidle/morning/internal/morningcli/scan"
	"github.com/vibeidle/morning/internal/morningcli/store"
	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/errors"
)

const (
	// maxMediaBytes limits decoding of each source image (16 MiB -> ~21 MiB base64, matched by 64 MiB line cap D4/M14).
	maxMediaBytes  = 16 << 20
	mediaNameBytes = 128
)

// Media is an image decoded from a source; Data is held briefly during projection and never enters sessions.db.
type Media struct {
	NativeID string
	Name     string
	MIMEType string
	Data     []byte
}

// Base64Media decodes inline base64 source images, returning false for non-images or oversized data.
func Base64Media(nativeID, name, mimeType, payload string) (Media, bool) {
	payload = strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, payload)
	if payload == "" {
		return Media{}, false
	}
	data, err := base64.StdEncoding.DecodeString(payload)
	if err != nil {
		data, err = base64.RawStdEncoding.DecodeString(payload)
	}
	if err != nil {
		return Media{}, false
	}
	return decodeMedia(nativeID, name, mimeType, data)
}

// DataURLMedia decodes inline images of the form data:image/...;base64.
func DataURLMedia(nativeID, name, raw string) (Media, bool) {
	if !strings.HasPrefix(raw, "data:") {
		return Media{}, false
	}
	header, payload, found := strings.Cut(strings.TrimPrefix(raw, "data:"), ",")
	if !found || !strings.HasSuffix(header, ";base64") {
		return Media{}, false
	}
	return Base64Media(nativeID, name, strings.TrimSuffix(header, ";base64"), payload)
}

// FileMedia reads local images referenced by the source, accepting only absolute paths or file:// URLs.
func FileMedia(nativeID, name, raw string) (Media, bool) {
	path := raw
	if strings.HasPrefix(raw, "file://") {
		parsed, err := url.Parse(raw)
		if err != nil || parsed.Scheme != "file" || (parsed.Host != "" && parsed.Host != "localhost") {
			return Media{}, false
		}
		path = parsed.Path
	}
	if !filepath.IsAbs(path) {
		return Media{}, false
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxMediaBytes {
		return Media{}, false
	}
	file, err := scan.OpenSharedRead(path)
	if err != nil {
		return Media{}, false
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxMediaBytes+1))
	if err != nil || len(data) > maxMediaBytes {
		return Media{}, false
	}
	if normalizeImageMime(http.DetectContentType(data)) == "" {
		return Media{}, false
	}
	return decodeMedia(nativeID, name, "", data)
}

func decodeMedia(nativeID, name, declared string, data []byte) (Media, bool) {
	if len(data) == 0 || len(data) > maxMediaBytes {
		return Media{}, false
	}
	mimeType := normalizeImageMime(declared)
	if mimeType == "" {
		mimeType = normalizeImageMime(http.DetectContentType(data))
	}
	if mimeType == "" {
		return Media{}, false
	}
	return Media{NativeID: nativeID, Name: name, MIMEType: mimeType, Data: data}, true
}

func normalizeImageMime(value string) string {
	value = strings.ToLower(strings.TrimSpace(strings.SplitN(value, ";", 2)[0]))
	if strings.HasPrefix(value, "image/") {
		return value
	}
	return ""
}

// MediaResolver allocates KindFile IDs on meta.db and atomically writes HOME/files/<fileID>.
// It is invoked exclusively by the Single SQLite Writer (Section 0.3 #7), eliminating concurrent meta.db contention.
type MediaResolver struct {
	Store *store.Store

	mu    sync.Mutex
	known map[string]string // fileID -> sha256 hex of written file
}

// NewMediaResolver creates a single-writer MediaResolver backed by st.
func NewMediaResolver(st *store.Store) *MediaResolver {
	return &MediaResolver{Store: st, known: make(map[string]string)}
}

// ResolvePendingMedia allocates KindFile IDs in deterministic order inside a lazy meta.db batch,
// writes derived image bytes to HOME/files/<fileID>, and patches the SessionWrite's Media JSON,
// Message.Type, ContentVersion, and optional TransientSnapshot.
func (r *MediaResolver) ResolvePendingMedia(ctx context.Context, agent string, w *store.SessionWrite, pending []scan.PendingMedia, needSnapshots bool) error {
	if len(pending) == 0 || w == nil {
		return nil
	}
	msgMedia := make(map[int][]channelmodel.Media)
	type blockKey struct{ msgIdx, blockIdx int }
	blkMedia := make(map[blockKey][]channelmodel.Media)
	touchedMsgs := make(map[int]bool)

	err := r.Store.WithIdentityBatch(ctx, func(ctx context.Context) error {
		for _, item := range pending {
			saved, err := r.SaveMedia(ctx, agent, Media{
				NativeID: item.NativeID,
				Name:     item.Name,
				MIMEType: item.MIMEType,
				Data:     item.Data,
			})
			if err != nil {
				return err
			}
			touchedMsgs[item.MessageIndex] = true
			if item.BlockIndex < 0 {
				msgMedia[item.MessageIndex] = append(msgMedia[item.MessageIndex], saved)
			} else {
				k := blockKey{item.MessageIndex, item.BlockIndex}
				blkMedia[k] = append(blkMedia[k], saved)
			}
		}
		return nil
	})
	if err != nil {
		return err
	}

	for msgIdx := range touchedMsgs {
		if msgIdx < 0 || msgIdx >= len(w.Messages) {
			continue
		}
		m := &w.Messages[msgIdx]
		if items := msgMedia[msgIdx]; len(items) > 0 {
			raw, err := json.Marshal(items, json.Deterministic(true))
			if err != nil {
				return err
			}
			m.Media = raw
			if m.Type == channelmodel.MessageTypeText && m.TextBytes == 0 {
				m.Type = channelmodel.MessageTypeImage
			}
		}
		var blockMedias [][]byte
		for bi := range m.Blocks {
			if items := blkMedia[blockKey{msgIdx, bi}]; len(items) > 0 {
				raw, err := json.Marshal(items, json.Deterministic(true))
				if err != nil {
					return err
				}
				m.Blocks[bi].Media = raw
			}
			blockMedias = append(blockMedias, m.Blocks[bi].Media)
		}
		m.ContentVersion = mixMediaVersion(m.ContentVersion, m.Type, m.Media, blockMedias)

		if needSnapshots && len(m.TransientSnapshot) > 0 {
			var snap channelmodel.Message
			if json.Unmarshal(m.TransientSnapshot, &snap) == nil {
				snap.Type = m.Type
				if len(msgMedia[msgIdx]) > 0 {
					snap.Media = msgMedia[msgIdx]
				}
				if raw, err := json.Marshal(snap, utcTimes); err == nil {
					m.TransientSnapshot = raw
				}
			}
		}
	}
	return nil
}

// SaveMedia allocates a stable KindFile TypeID, writes HOME/files/<fileID>, and returns a media:// reference.
func (r *MediaResolver) SaveMedia(ctx context.Context, agent string, source Media) (channelmodel.Media, error) {
	native := source.NativeID
	if native == "" {
		sum := sha256.Sum256(source.Data)
		native = hex.EncodeToString(sum[:])
	}
	fileID, err := r.Store.AssignIdentity(ctx, store.IdentityKey{
		Kind:       store.KindFile,
		Agent:      agent,
		NativeKey:  []byte(native),
		NativeText: native,
		Scope:      r.Store.ChannelScope(),
	})
	if err != nil {
		return channelmodel.Media{}, err
	}
	sum := sha256.Sum256(source.Data)
	hash := hex.EncodeToString(sum[:])
	if !r.mediaCurrent(fileID, hash) {
		if err := writeMediaFile(r.Store.Home(), fileID, source.Data); err != nil {
			return channelmodel.Media{}, err
		}
		r.rememberMedia(fileID, hash)
	}
	ext := mediaExtension(source.MIMEType)
	name := mediaName(source.Name, fileID, ext)
	ref := "media://" + fileID
	if ext != "" {
		ref += "." + ext
	}
	if strings.TrimSpace(source.Name) != "" {
		ref += "/" + name
	}
	return channelmodel.Media{
		URL:      ref,
		Type:     channelmodel.MediaTypeImage,
		Name:     name,
		MIMEType: source.MIMEType,
		Size:     int64(len(source.Data)),
	}, nil
}

func (r *MediaResolver) mediaCurrent(fileID, hash string) bool {
	r.mu.Lock()
	known := r.known[fileID]
	r.mu.Unlock()
	if known != hash {
		return false
	}
	info, err := os.Lstat(filepath.Join(r.Store.Home(), "files", fileID))
	return err == nil && info.Mode().IsRegular()
}

func (r *MediaResolver) rememberMedia(fileID, hash string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.known == nil {
		r.known = make(map[string]string)
	}
	r.known[fileID] = hash
}

func writeMediaFile(home, fileID string, data []byte) error {
	dir := filepath.Join(home, "files")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return errors.ErrInternal.Wrap(err, "Cannot create HOME/files")
	}
	target := filepath.Join(dir, fileID)
	temp, err := os.OpenFile(filepath.Join(dir, ".media-"+rand.Text()), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o644)
	if err != nil {
		return errors.ErrInternal.Wrap(err, "Cannot create a derived media file")
	}
	name := temp.Name()
	cleanup := func() { _ = os.Remove(name) }
	if _, err := temp.Write(data); err != nil {
		_ = temp.Close()
		cleanup()
		return errors.ErrInternal.Wrap(err, "Cannot write a derived media file")
	}
	if err := temp.Close(); err != nil {
		cleanup()
		return errors.ErrInternal.Wrap(err, "Cannot close a derived media file")
	}
	if err := os.Rename(name, target); err != nil {
		cleanup()
		return errors.ErrInternal.Wrap(err, "Cannot publish a derived media file")
	}
	return nil
}

func mediaExtension(mimeType string) string {
	switch mimeType {
	case "image/png":
		return "png"
	case "image/jpeg":
		return "jpg"
	case "image/gif":
		return "gif"
	case "image/webp":
		return "webp"
	case "image/bmp":
		return "bmp"
	case "image/svg+xml":
		return "svg"
	}
	extensions, err := mime.ExtensionsByType(mimeType)
	if err != nil || len(extensions) == 0 {
		return ""
	}
	return strings.TrimPrefix(extensions[0], ".")
}

func mediaName(value, fileID, ext string) string {
	value = filepath.Base(strings.TrimSpace(value))
	if value == "." || value == string(filepath.Separator) || value == "" {
		value = fileID
		if ext != "" {
			value += "." + ext
		}
	}
	var builder strings.Builder
	for _, r := range value {
		if builder.Len() >= mediaNameBytes {
			break
		}
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '-', r == '_':
			builder.WriteRune(r)
		default:
			builder.WriteByte('_')
		}
	}
	return builder.String()
}
