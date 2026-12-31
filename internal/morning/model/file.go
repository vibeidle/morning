package model

import (
	"context"
	"mime"
	"strings"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

// MaxFileSize limits writes to managed storage; reads, caches, and inline model input have independent limits.
const MaxFileSize int64 = 2 << 30

const (
	FileStatusSuccess = 0
	FileStatusPending = 1
	FileStatusFailed  = 2
)

// FileStatusLabel converts a file status to its public label.
func FileStatusLabel(s int) string {
	switch s {
	case FileStatusSuccess:
		return "success"
	case FileStatusPending:
		return "pending"
	case FileStatusFailed:
		return "failed"
	default:
		return "unknown"
	}
}

// File roles distinguish responsibility from knowledge.
const (
	FileRoleManaged = "managed"
	FileRoleKnown   = "known"
)

// File media kinds partition managed files by MIME type for listing filters.
const (
	FileKindImage    = "image"
	FileKindVideo    = "video"
	FileKindAudio    = "audio"
	FileKindDocument = "document"
	FileKindOther    = "other"
)

// ValidFileKind reports whether kind is empty or a supported file media kind filter.
func ValidFileKind(kind string) bool {
	switch kind {
	case "", FileKindImage, FileKindVideo, FileKindAudio, FileKindDocument, FileKindOther:
		return true
	default:
		return false
	}
}

// ClassifyFileKind maps a file's MIME type (with extension fallback) to image, video, audio, document, or other.
func ClassifyFileKind(mimeType, ext string) string {
	media := strings.ToLower(strings.TrimSpace(mimeType))
	if semi := strings.IndexByte(media, ';'); semi >= 0 {
		media = strings.TrimSpace(media[:semi])
	}
	if (media == "" || media == "application/octet-stream") && ext != "" {
		if !strings.HasPrefix(ext, ".") {
			ext = "." + ext
		}
		if inferred := mime.TypeByExtension(ext); inferred != "" {
			media = strings.ToLower(inferred)
			if semi := strings.IndexByte(media, ';'); semi >= 0 {
				media = strings.TrimSpace(media[:semi])
			}
		}
	}
	switch {
	case strings.HasPrefix(media, "image/"):
		return FileKindImage
	case strings.HasPrefix(media, "video/"):
		return FileKindVideo
	case strings.HasPrefix(media, "audio/"):
		return FileKindAudio
	case media == "application/pdf",
		strings.HasPrefix(media, "text/"),
		media == "application/json",
		media == "application/xml",
		media == "application/javascript",
		media == "application/typescript",
		media == "application/yaml",
		media == "application/x-yaml",
		media == "application/toml",
		media == "application/rtf",
		media == "application/msword",
		media == "application/vnd.ms-excel",
		media == "application/vnd.ms-powerpoint",
		strings.HasPrefix(media, "application/vnd.openxmlformats-officedocument."),
		strings.HasPrefix(media, "application/vnd.oasis.opendocument."):
		return FileKindDocument
	default:
		return FileKindOther
	}
}

// File origin kinds record immutable provenance for managed files without altering channel_id ownership routing.
const (
	FileOriginUnknown = ""
	FileOriginLocal   = "local"
	FileOriginChannel = "channel"
)

// ValidFileSource reports whether source is empty or a supported file provenance filter.
func ValidFileSource(source string) bool {
	switch source {
	case "", "local", "channel", "unknown":
		return true
	default:
		return false
	}
}

// FileFilter filters managed files by literal filename substring, media kind, and origin provenance.
type FileFilter struct {
	// Keyword matches a literal case-insensitive substring of the filename.
	Keyword string
	// Kind selects a media category: image, video, audio, document, or other.
	Kind string
	// Source selects provenance: local, channel, or unknown.
	Source string
	// OriginChannelID filters archived channel media from one specific Channel.
	OriginChannelID base.ChannelID
}

// File records fixed content, its owner, managed replicas and disposable local cache.
type File struct {
	// RemoteID is a transient next hop discovered for this read, never persisted as ownership.
	RemoteID base.MorningID `json:"-" gorm:"-"`
	// Located marks a Channel owner found by discovery for this read only; such a row is never persisted, archived or cached.
	Located bool `json:"-" gorm:"-"`
	// LocatedFromCache marks a Located row served from the bounded in-memory read location cache so stale hits can be evicted and re-discovered once.
	LocatedFromCache bool `json:"-" gorm:"-"`
	// Role separates instance-managed objects from discovered files.
	Role string `json:"role" gorm:"column:role;type:text;not null;default:managed;index"`
	// InstanceID identifies the owning morning instance; ChannelID identifies a Channel owner instead.
	InstanceID base.MorningID `json:"instanceID" gorm:"column:instance_id;type:text;not null;default:''"`
	// URLDigest locates stable public URLs without storing transient resolved addresses.
	URLDigest string `json:"-" gorm:"column:url_digest;type:text;not null;default:'';index"`
	// CachePath is relative to the instance cache directory, never a storage object path.
	CachePath string `json:"-" gorm:"column:cache_path;type:text;not null;default:''"`
	// CacheSize is the byte count verified when the cached copy was recorded.
	CacheSize int64 `json:"-" gorm:"column:cache_size;type:bigint;not null;default:0"`
	// CacheUsedAt is the last persisted use time; writes are coalesced hourly.
	CacheUsedAt time.Time `json:"-" gorm:"column:cache_used_at;type:time"`

	// ID is the morning file ID.
	ID base.FileID `json:"id"          gorm:"column:id;type:varchar(32);primaryKey"`

	// CreatedAt is the initial creation time.
	CreatedAt time.Time `json:"createdAt"   gorm:"column:created_at;type:time;not null"`

	// UpdatedAt is the latest status or metadata update time.
	UpdatedAt time.Time `json:"updatedAt"   gorm:"column:updated_at;type:time;not null"`

	// ChannelID is the owning Channel, independent of where that Channel is connected.
	ChannelID base.ChannelID `json:"channelID"   gorm:"column:channel_id;type:varchar(100);index"`

	// OriginKind records immutable upload/archive provenance ("local", "channel", or "" for legacy unknown).
	OriginKind string `json:"originKind" gorm:"column:origin_kind;type:text;not null;default:''"`

	// OriginChannelID records the source Channel when a known Channel file was archived into managed storage.
	OriginChannelID base.ChannelID `json:"originChannelID" gorm:"column:origin_channel_id;type:text;not null;default:'';index"`

	// Name is the original filename, used only for display.
	Name string `json:"name"        gorm:"column:name;type:text"`

	// Ext is the object suffix, fixed after creation for direct uploads; URL downloads fill an omitted suffix from the media type.
	Ext string `json:"ext"         gorm:"column:ext;type:text"`

	// Size is the actual byte count, or -1 for an unknown discovered size; pending managed uploads use a declared upper limit, with 0 using the system limit.
	Size int64 `json:"size"        gorm:"column:size;type:bigint"`

	// MimeType is the media type.
	MimeType string `json:"mimeType"    gorm:"column:mime_type;type:text"`

	// ExpectedHash is the SHA-256 digest declared at creation for verification after upload completion; empty means not declared.
	ExpectedHash string `json:"-"           gorm:"column:expected_hash;type:text;not null;default:''"`

	// Hash is the SHA-256 digest of the actual content; it is empty until a direct upload completes.
	Hash string `json:"hash"        gorm:"column:hash;type:text;index"`

	// Status is the integer corresponding to success, pending, or failed.
	Status int `json:"status"      gorm:"column:status;type:integer;index"`

	// PrimaryStorageID is the preferred storage backend ID; reads prefer this backend, but a file may have copies on multiple backends.
	PrimaryStorageID string `json:"primaryStorageID" gorm:"column:primary_storage_id;type:text;not null;default:''"`

	// URL is the asynchronous fetch source; it can serve as a fallback download URL before completion.
	URL string `json:"url"         gorm:"column:url;type:text"`

	// Extra contains additional source information; its zero value is SQL NULL.
	Extra sqltype.JSON `json:"extra"       gorm:"column:extra;type:json"`
}

// TableName fixes the File persistence table name.
func (File) TableName() string { return "files" }

// ObjectID implements the storage.Object interface.
func (f *File) ObjectID() string {
	return string(f.ID) + f.Ext
}

// ObjectMimeType implements the storage.Object interface.
func (f *File) ObjectMimeType() string {
	return f.MimeType
}

// FileUpload contains actionable upload instructions; URL is empty for a completed file.
type FileUpload struct {
	// File is the file metadata.
	File File
	// URL is the operation address: a source, upload, or download URL depending on context.
	URL string
	// Method is the required HTTP upload method; it must be followed as specified.
	Method string
	// Headers contains required upload request headers, without added business credentials.
	Headers map[string]string
	// Fields contains required form upload fields.
	Fields map[string]string
	// FileField is the multipart file field name; it is omitted for non-form uploads.
	FileField string
	// ExpiresAt is the authorization or download URL expiration time.
	ExpiresAt time.Time
}

// FileDownloadInfo is a batch download result.
type FileDownloadInfo struct {
	// URL is the operation address: a source, upload, or download URL depending on context.
	URL string
	// MIMEType is the MIME type of the downloaded content.
	MIMEType string
}

// File address resolution failure reasons match the error values of public POST /files.
const (
	// FileErrorNotFound means the file is unregistered or the source confirmed it does not exist.
	FileErrorNotFound = "not_found"
	// FileErrorPending means the file is registered but its content is not ready and no source URL is available.
	FileErrorPending = "pending"
	// FileErrorOffline means the providing Channel is offline and no downloaded backup exists.
	FileErrorOffline = "offline"
	// FileErrorUnavailable means a local copy of an external URL file is temporarily unavailable.
	FileErrorUnavailable = "unavailable"
	// FileErrorInvalid means the reference syntax is invalid.
	FileErrorInvalid = "invalid"
)

// ResolveOptions controls local file materialization, relative URL preservation, and owner lookup hints.
type ResolveOptions struct {
	Local       bool
	RelativeURL bool
	OwnerHint   base.ChannelID
}

// FileAddress is a reference's current download URL or failure reason; the URL must not be persisted as a reference.
type FileAddress struct {
	// LocalPath is returned only to callers on the local socket.
	LocalPath string

	// Ref preserves the requested reference unchanged.
	Ref string
	// URL is the download address; local storage and proxy paths are relative paths starting with / when no public address is configured. It is empty when Error is nonempty.
	URL string
	// ExpiresAt is the signed URL expiration time; it is zero for permanent URLs or relative paths.
	ExpiresAt time.Time
	// Error is the failure reason from the FileError* constants; it is empty on success.
	Error string
	// Probed marks a positive answer from a HEAD probe of a Channel without file.resolve. A path fallback can answer 200
	// for any file, so it locates the file for one read and never proves ownership.
	Probed bool `json:"-"`
}

// FileStorage copy status constants.
const (
	FileStorageStatusPending = "pending"
	FileStorageStatusSuccess = "success"
)

// FileStorage records a file copy's status on a storage backend.
// A file can have copies on multiple backends to support fallback reads and fault tolerance across storage backends.
type FileStorage struct {
	// FileID is the file ID, referencing files.id as a foreign key.
	FileID base.FileID `json:"fileID" gorm:"column:file_id;type:varchar(32);primaryKey;not null"`

	// StorageID is the storage backend ID.
	StorageID string `json:"storageID" gorm:"column:storage_id;type:text;primaryKey;not null"`

	// Status is the copy status: pending/success/failed.
	Status string `json:"status" gorm:"column:status;type:text;not null;default:'pending';index:idx_file_storages_status"`

	// CreatedAt is the creation time.
	CreatedAt time.Time `json:"createdAt" gorm:"column:created_at;type:time;not null"`

	// UpdatedAt is the last update time.
	UpdatedAt time.Time `json:"updatedAt" gorm:"column:updated_at;type:time;not null"`

	// Error records the reason on failure.
	Error string `json:"error" gorm:"column:error;type:text;not null;default:''"`
}

// TableName fixes the FileStorage persistence table name.
func (FileStorage) TableName() string { return "file_storages" }

// FileOwner is a discovery answer; failures never imply absence.
type FileOwner struct {
	// URL is a transient discovery address, never persisted in the owner row.
	URL string
	// ExpiresAt is the transient address lifetime.
	ExpiresAt time.Time
	// ChannelID identifies the owner; empty means no positive answer.
	ChannelID base.ChannelID
	// Error is pending, not_found or offline; pending still has a positive owner.
	Error string
	// Probed copies FileAddress.Probed: the positive answer may come from a path fallback and is never recorded as ownership.
	Probed bool
}

// FileQuery carries one bounded discovery across all linked instances.
type FileQuery struct {
	ID       string           `json:"id"`
	Visited  []base.MorningID `json:"visited"`
	Deadline time.Time        `json:"deadline"`
	Refs     []string         `json:"refs"`
}

// FileLocation is a discovery result, not file content or an ownership claim.
type FileLocation struct {
	Found bool   `json:"found"`
	Error string `json:"error,omitempty"`
	// InstanceID is the responding next hop, set locally rather than accepted from the wire.
	InstanceID base.MorningID `json:"-"`
}

// FileDiscoveryAdmission acquires a concurrency slot before remote/broadcast file discovery fan-out.
// It returns a release callback or an error if admission times out or the context is canceled.
type FileDiscoveryAdmission func(context.Context) (func(), error)

type fileDiscoveryAdmissionKey struct{}

// WithFileDiscoveryAdmission attaches an optional admission gate invoked only before remote/broadcast file discovery.
func WithFileDiscoveryAdmission(ctx context.Context, admit FileDiscoveryAdmission) context.Context {
	if admit == nil {
		return ctx
	}
	return context.WithValue(ctx, fileDiscoveryAdmissionKey{}, admit)
}

// FileDiscoveryAdmissionFrom returns the discovery admission gate attached to ctx, if any.
func FileDiscoveryAdmissionFrom(ctx context.Context) FileDiscoveryAdmission {
	admit, _ := ctx.Value(fileDiscoveryAdmissionKey{}).(FileDiscoveryAdmission)
	return admit
}
