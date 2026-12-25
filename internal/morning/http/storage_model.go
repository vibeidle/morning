package http

import (
	"encoding/json/jsontext"
	"time"
)

// StorageURI identifies a storage configuration by its reference name.
type StorageURI struct {
	// StorageID is the storage reference name.
	StorageID string `uri:"storageID" binding:"required"`
}

// CreateStorageReq creates storage managed through the page; connection parameters are strictly validated by type, without changing the write target.
type CreateStorageReq struct {
	// ID is the reference name: starts with a lowercase letter, contains only a-z, 0-9, _, and -, and is at most 64 bytes; immutable after creation.
	ID string `json:"id" binding:"required"`
	// Type is the backend type.
	Type string `json:"type" binding:"required" enums:"local,s3,oss,cos,qiniu"`
	// Name is the display name; an empty string uses ID.
	Name string `json:"name"`
	// PublicDomain is an optional public download domain; it must be an HTTP(S) URL without credentials, a query, or a fragment.
	PublicDomain string `json:"publicDomain"`
	// Config contains connection parameters for the type, with the same keys as config in MORNING_STORAGE_ITEMS; unknown fields are rejected.
	Config jsontext.Value `json:"config" swaggertype:"object" binding:"required"`
}

// UpdateStorageReq completely replaces storage managed through the page; credentials omitted or left masked in config retain their saved values.
type UpdateStorageReq struct {
	// Type is the backend type; it cannot change while files reference the storage.
	Type string `json:"type" binding:"required" enums:"local,s3,oss,cos,qiniu"`
	// Name is the display name; an empty string uses ID.
	Name string `json:"name"`
	// PublicDomain is an optional public download domain; an empty string clears it.
	PublicDomain string `json:"publicDomain"`
	// Config contains complete connection parameters; changing endpoint requires reentering credentials.
	Config jsontext.Value `json:"config" swaggertype:"object" binding:"required"`
}

// StorageTestResp is the latest write probe result, kept only in the process and cleared on restart.
type StorageTestResp struct {
	// OK indicates that uploading, reading, and deleting the probe object all succeeded.
	OK bool `json:"ok" binding:"required"`
	// Error is the failure reason without credentials; omitted on success.
	Error string `json:"error,omitempty"`
	// TestedAt is when the probe completed, in the server's local time zone.
	TestedAt time.Time `json:"testedAt" binding:"required" format:"date-time"`
}

// StorageResp contains storage configuration and runtime state; credential fields return masks only.
type StorageResp struct {
	// ID is the reference name used by a file's storageID.
	ID string `json:"id" binding:"required"`
	// Type is the backend type.
	Type string `json:"type" binding:"required" enums:"local,s3,oss,cos,qiniu"`
	// Name is the display name; empty means use ID.
	Name string `json:"name" binding:"required"`
	// PublicDomain is the public download domain; empty means the backend generates download URLs.
	PublicDomain string `json:"publicDomain" binding:"required"`
	// Config contains normalized connection parameters with credential fields (secret_key, session) masked.
	Config jsontext.Value `json:"config" swaggertype:"object" binding:"required"`
	// Source is env for read-only configuration injected from MORNING_STORAGE_ITEMS at startup, or web for configuration managed through the page or API.
	Source string `json:"source" binding:"required" enums:"env,web"`
	// Active indicates whether this storage is the write target for new files.
	Active bool `json:"active" binding:"required"`
	// Files is the number of files referencing this storage, including unfinished files.
	Files int64 `json:"files" binding:"required"`
	// Bytes is the total byte count of referenced files.
	Bytes int64 `json:"bytes" binding:"required"`
	// Test is the latest write probe; omitted if this process has not tested the storage.
	Test *StorageTestResp `json:"test,omitempty"`
	// CreatedAt is in the server's local time zone.
	CreatedAt time.Time `json:"createdAt" binding:"required" format:"date-time"`
	// UpdatedAt is in the server's local time zone.
	UpdatedAt time.Time `json:"updatedAt" binding:"required" format:"date-time"`
}

// StoragesResp lists storage configurations sorted by ID.
type StoragesResp struct {
	// Items contains all storage configurations.
	Items []StorageResp `json:"items" binding:"required"`
}

// StorageSettingsResp contains the write target.
type StorageSettingsResp struct {
	// ActiveStorageID is the storage ID for new file writes; existing files are still read from their respective storage.
	ActiveStorageID string `json:"activeStorageID" binding:"required"`
}

// UpdateStorageSettingsReq is a partial update; omitted fields preserve existing values.
type UpdateStorageSettingsReq struct {
	// ActiveStorageID is the new write target; a write probe runs before switching, returning 409 on failure.
	ActiveStorageID *string `json:"activeStorageID"`
}
