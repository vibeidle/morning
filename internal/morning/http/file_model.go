package http

import (
	"time"

	"github.com/vibeidle/morning/internal/morning/model"
)

// FileResp is global file metadata without upload authorization or internal versions.
type FileResp struct {
	// ID is the file TypeID (file prefix, UUIDv7).
	ID string `json:"id"`

	// ChannelID is the source Channel; empty for user uploads.
	ChannelID string `json:"channelID,omitempty"`

	// OriginKind records immutable upload/archive provenance ("local", "channel", or omitted when unknown).
	OriginKind string `json:"originKind,omitempty" enums:"local,channel"`

	// OriginChannelID records the source Channel for archived Channel media.
	OriginChannelID string `json:"originChannelID,omitempty"`

	// Name is the original name.
	Name string `json:"name"`

	// Ext is the object extension.
	Ext string `json:"ext"`

	// Size is the byte count.
	Size int64 `json:"size"`

	// MimeType is the MIME type.
	MimeType string `json:"mimeType"`

	// Hash is SHA-256; it may be empty for direct uploads.
	Hash string `json:"hash,omitempty"`

	// Status is the upload status.
	Status string `json:"status" enums:"success,pending,failed"`

	// Ref is the stable file reference (media://file_ID).
	Ref string `json:"ref"`
	// StorageID is the primary managed storage backend ID; empty when unassigned.
	StorageID string `json:"storageID,omitempty"`
	// DownloadURL is the download URL returned after a successful direct upload.
	DownloadURL string `json:"downloadURL,omitempty"`

	// CreatedAt is the creation time.
	CreatedAt time.Time `json:"createdAt"`
}

// FileQuery filters managed file listings by keyword, media kind, and provenance.
type FileQuery struct {
	// Keyword matches a literal case-insensitive substring of the filename.
	Keyword string `form:"keyword" binding:"max=4096"`
	// Kind filters by media category: image, video, audio, document, or other.
	Kind string `form:"kind"`
	// Source filters by provenance: local, channel, or unknown.
	Source string `form:"source"`
	// OriginChannelID filters archived Channel media from one specific Channel.
	OriginChannelID string `form:"originChannelID" binding:"max=100"`
}

// FilesResp paginates metadata.
type FilesResp struct {
	// Pagination describes available paging directions; cursors are omitted for directions with no more records.
	Pagination PaginationResp `json:"pagination" binding:"required"`
	// Items is the resource list for this page or operation.
	Items []FileResp `json:"items" binding:"required"`

	// Total is the total number of records matching the filters.
	Total int64 `json:"total"`
}

// FileURI is a file resource path.
type FileURI struct {
	// ID is the local resource identity.
	ID string `uri:"id" binding:"required"`
}

// FilePresignReq requests upload credentials; fileID can be used for idempotent retries.
type FilePresignReq struct {
	// SHA256 is an optional plaintext digest; if supplied, it must be checked against actual content before confirmation.
	SHA256 string `json:"sha256,omitempty"`
	// FileID is the global file TypeID (file prefix, UUIDv7).
	FileID string `json:"fileID,omitempty"`

	// Name is the resource's display name.
	Name string `json:"name" binding:"required"`

	// MimeType is the file MIME type; inferred from uploaded content if unknown.
	MimeType string `json:"mimeType,omitempty"`

	// Size is the file size in bytes; zero means an empty file or unspecified size.
	Size int64 `json:"size,omitempty" binding:"min=0,max=2147483648"`
}

// FileConfirmReq specifies the file to confirm.
type FileConfirmReq struct {
	// FileID is the global file TypeID (file prefix, UUIDv7).
	FileID string `json:"fileID" binding:"required"`
}

// FileURLReq persists a URL as a background upload task.
type FileURLReq struct {
	// URL is the operation's URL: the source, upload, or download URL depending on context.
	URL string `json:"url" binding:"required,max=8192"`

	// Name is the resource's display name.
	Name string `json:"name,omitempty"`
}

// FileUploadResp provides a presigned upload URL and stable media URL.
type FileUploadResp struct {
	// FileID is the file ID.
	FileID string `json:"fileID"`
	// Ref is the stable file reference (media://file_ID).
	Ref string `json:"ref"`

	// UploadURL is the operation's URL: the source, upload, or download URL depending on context.
	UploadURL string `json:"uploadURL"`

	// Method is the upload HTTP method and must be followed as described.
	Method string `json:"method,omitempty"`

	// Headers contains required upload request headers; no business credentials are added.
	Headers map[string]string `json:"headers,omitempty"`

	// Fields contains fields required for a form upload.
	Fields map[string]string `json:"fields,omitempty"`

	// FileField is the multipart file field name; omitted for uploads without a form.
	FileField string `json:"fileField,omitempty"`

	// ExpiresAt is the expiration time of the authorization or download URL.
	ExpiresAt time.Time `json:"expiresAt,omitzero"`
}

// FileDownloadReq uses the shared batch download entry point for one or more files.
type FileDownloadReq struct {
	// FileIDs contains up to 100 file identities for generating download URLs.
	FileIDs []string `json:"fileIDs" binding:"max=100,dive,required"`

	// ExpireSeconds is the download link lifetime in seconds; nonpositive values default to 3600.
	ExpireSeconds int64 `json:"expireSeconds,omitempty"`
}

// FileDownloadResp is a successful download URL.
type FileDownloadResp struct {
	// URL is the operation's URL: the source, upload, or download URL depending on context.
	URL string `json:"url"`

	// MimeType is the file MIME type; inferred from uploaded content if unknown.
	MimeType string `json:"mimeType"`
}

// FileDownloadsResp preserves partial success or failure for each file.
type FileDownloadsResp struct {
	// Files contains successfully generated file download descriptions.
	Files map[string]FileDownloadResp `json:"files"`

	// Errors contains per-file failures without blocking other files from being returned.
	Errors map[string]string `json:"errors,omitempty"`
}

// fileResp returns file metadata and public status labels.
func fileResp(f *model.File) FileResp {
	return FileResp{ID: string(f.ID), ChannelID: string(f.ChannelID), OriginKind: f.OriginKind, OriginChannelID: string(f.OriginChannelID), Name: f.Name, Ext: f.Ext, Size: f.Size, MimeType: f.MimeType, Hash: f.Hash, Status: model.FileStatusLabel(f.Status), Ref: "media://" + string(f.ID), StorageID: f.PrimaryStorageID, CreatedAt: f.CreatedAt}
}

// fileUploadResp returns the storage upload description, including method, headers, or form fields.
func fileUploadResp(f *model.FileUpload) FileUploadResp {
	return FileUploadResp{FileID: string(f.File.ID), Ref: "media://" + string(f.File.ID), UploadURL: f.URL, Method: f.Method, Headers: f.Headers, Fields: f.Fields, FileField: f.FileField, ExpiresAt: f.ExpiresAt}
}

// FileURLResp is the download URL for a public file with format=json.
type FileURLResp struct {
	// URL is an accessible download URL.
	URL string `json:"url"`
}

// FileResolveReq resolves current read URLs for media references in a batch.
type FileResolveReq struct {
	// Local requests an existing absolute file path; ignored on TCP, including authenticated TCP.
	Local bool `json:"local,omitzero"`
	// OwnerHint is an optional Channel to ask first during discovery.
	OwnerHint string `json:"ownerHint,omitempty"`

	// Refs contains 1 to 100 media://<fileID>[...] or http(s) URLs.
	Refs []string `json:"refs" binding:"required,min=1,max=100"`
}

// FileResolveItem contains either a reference's read URL or a failure reason, mutually exclusively.
type FileResolveItem struct {
	// LocalPath is a verified absolute path returned only over the local socket when local is true.
	LocalPath string `json:"localPath,omitempty"`

	// Ref echoes the request reference unchanged.
	Ref string `json:"ref" binding:"required"`
	// URL is the read URL; resolve paths starting with / against the morning URL. Fetch it only before use and never persist it as a reference.
	URL string `json:"url,omitempty"`
	// ExpiresAt is the signed URL's expiration time; omitted for long-lived URLs.
	ExpiresAt time.Time `json:"expiresAt,omitzero"`
	// Error is the failure reason: not_found for unregistered or missing files, pending for files not ready, offline for an offline provider without a backup, unavailable when a local file copy is temporarily unavailable, or invalid for invalid references.
	Error string `json:"error,omitempty" enums:"not_found,pending,offline,unavailable,invalid"`
}

// FileResolveResp has the same length and order as the request's Refs.
type FileResolveResp struct {
	// Items contains per-item results.
	Items []FileResolveItem `json:"items" binding:"required"`
}

// fileResolveResp returns resolution results in request order.
func fileResolveResp(addresses []model.FileAddress) FileResolveResp {
	items := make([]FileResolveItem, len(addresses))
	for i, a := range addresses {
		items[i] = FileResolveItem{LocalPath: a.LocalPath, Ref: a.Ref, URL: a.URL, ExpiresAt: a.ExpiresAt, Error: a.Error}
	}
	return FileResolveResp{Items: items}
}
