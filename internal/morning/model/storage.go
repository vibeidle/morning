package model

import (
	"time"

	"github.com/vibeidle/morning/pkg/database/sqltype"
)

const (
	// StorageSourceEnv denotes storage overwritten from environment variables at every startup and read-only on the page.
	StorageSourceEnv = "env"
	// StorageSourceWeb denotes storage maintained through the page or API.
	StorageSourceWeb = "web"
)

// Storage is an object storage backend configuration; Config stores plaintext credentials, but only masks are returned publicly.
type Storage struct {
	// ID is the storage reference name, immutable after creation; file storage_id references it.
	ID string `json:"id" gorm:"column:id;type:varchar(64);primaryKey"`

	// Type is local, s3, oss, cos, or qiniu; it cannot change while files reference the storage.
	Type string `json:"type" gorm:"column:type;type:text;not null"`

	// Name is the display name; an empty string uses ID.
	Name string `json:"name" gorm:"column:name;type:text;not null;default:''"`

	// PublicDomain is an optional public download domain; empty lets the backend generate download URLs.
	PublicDomain string `json:"publicDomain" gorm:"column:public_domain;type:text;not null;default:''"`

	// Config contains normalized connection parameters for the type, including plaintext credentials; it must never be returned directly to clients.
	Config sqltype.JSON `json:"-" gorm:"column:config;type:json;not null"`

	// Source is env for read-only configuration injected from environment variables at startup, or web for maintenance through the page or API.
	Source string `json:"source" gorm:"column:source;type:text;not null"`

	// ConfigHash is the SHA-256 of normalized type, public_domain, and config, used to detect environment configuration changes.
	ConfigHash string `json:"-" gorm:"column:config_hash;type:text;not null"`

	// CreatedAt is the creation time in UTC.
	CreatedAt time.Time `json:"createdAt" gorm:"column:created_at;type:time;not null"`

	// UpdatedAt is the last modification time in UTC.
	UpdatedAt time.Time `json:"updatedAt" gorm:"column:updated_at;type:time;not null"`
}

// TableName fixes the storage table name.
func (Storage) TableName() string { return "storages" }

// StorageUsage contains file reference statistics for one storage backend.
type StorageUsage struct {
	// StorageID is the referenced storage ID.
	StorageID string
	// Files counts referencing files.
	Files int64
	// Bytes is the total byte size of referencing files.
	Bytes int64
}

// StorageInput is the complete input for creating or replacing storage; Config contains connection parameters for the type.
type StorageInput struct {
	// Type is the backend type.
	Type string
	// Name is the display name; empty uses ID.
	Name string
	// PublicDomain is an optional public download domain.
	PublicDomain string
	// Config contains connection parameters; omitted credentials or unchanged masks preserve existing values during updates.
	Config map[string]any
}

// StorageTest is the latest write probe result, stored only in process memory.
type StorageTest struct {
	// OK means upload, read, and deletion all succeeded.
	OK bool
	// Error is the failure reason without credentials; it is empty on success.
	Error string
	// TestedAt is the probe time.
	TestedAt time.Time
}

// StorageInfo contains redacted storage information and runtime state.
type StorageInfo struct {
	// Storage is the persisted record; its Config contains plaintext credentials and must not be output directly.
	Storage Storage
	// Config contains redacted connection parameters.
	Config map[string]any
	// Active reports whether this is the write target for new files.
	Active bool
	// Files counts referencing files.
	Files int64
	// Bytes is the total byte size of referencing files.
	Bytes int64
	// Test is the latest probe result; nil means no probe has run.
	Test *StorageTest
}

// StorageSettings contains the write target.
type StorageSettings struct {
	// ActiveStorageID is the write target for new files.
	ActiveStorageID string
}
