// Package schema manages database schema versioning, pre-migration backups, and downgrade guards.
package schema

import (
	"slices"
	"time"

	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

// CurrentVersion is the schema revision expected and stamped by this build.
// Revision 1 is the implicit v0.0.1 schema before schema_meta existed.
// Revision 2 adds schema_meta.
// Revision 3 adds mcp_servers and mcp_bindings columns on bots and automations.
// Revision 4 adds plugin_services for plugin managed long-running subprocesses.
// Revision 5 adds icon_json on channels and peer_channel_offers and incoming_icon_json on channel_ownership_claims.
// Revision 6 adds description and tags on workspace_nodes, origin_kind and origin_channel_id on files,
// backfills workspace_nodes.updated_at for tables, and introduces TableFieldConfig.Display.
// Revision 7 renames workspace_* tables/indexes and apikeys.workspace_read to library_* / library_read,
// migrates kv_store people_groups_workspace_refs_v1 to people_groups_library_refs_v1,
// rewrites stored workspace:// links to library://, and migrates plugin replacementOrder["workspace"] to "library".
// Revision 8 rebuilds persisted search_fragments for the gse v1.3.4 lexical analyzer upgrade without DDL changes.
// Revision 9 adds notification_states and notification_deliveries tables for unified notifications.
const CurrentVersion int64 = 9

// Revision records the registered schema fingerprint for a numbered schema version.
type Revision struct {
	Version        int64
	SQLite         string
	Postgres       string
	DataOnlyReason string
}

// revisions is append-only. Never edit a line that has reached main.
var revisions = []Revision{
	{
		Version:  1,
		SQLite:   "6233b6edd21a5b3a05e239586e333e05bb751182d666ba620fda74e1696c1b6d",
		Postgres: "d2b95cf62035c547019089447951a6dc89ce8176afb8772fb10ff2562d8d1b32",
	},
	{
		Version:  2,
		SQLite:   "50acb43c5db459cc33e24c0a1e65f6fb5080ad7567f97bb82555df6218086de7",
		Postgres: "ec28749e2f5abf5b8307459740538f86cb6fed9126286da398e4e16ef242fbe0",
	},
	{
		Version:  3,
		SQLite:   "3348e760935e44e037572d7f1c1be05ad9591d906d7d1d23fb2f14302eb7de47",
		Postgres: "2e63ee03e5670ff8b4e174b74d0430792bb8d8cc7f1a78cbc1db5379c2b9ba3b",
	},
	{
		Version:  4,
		SQLite:   "0a0676bf222b07133d408798a0a0eba4525a23f8499218d415a87ae55d3b8f57",
		Postgres: "0f7b2cffbba337357051ef1848acc8472bbf3ac610e43d4bea853dfc8d6ca09f",
	},
	{
		Version:  5,
		SQLite:   "3b2369eedcd099d66a110c6c51afdd82000b2894163d095b90348402a8682f24",
		Postgres: "b141df937c76a33abd29cab089f1f63ce3d0d5bf1dff04d5c97c71fbfb38707c",
	},
	{
		Version:  6,
		SQLite:   "2de56d163b4657ec9d88e8fbaa12b3e73851505184d95f8b0850ab8527a36ae4",
		Postgres: "f4691105cc68562b532f7958fc9da549ab4e10479865f939ed6d8f7bf008924f",
	},
	{
		Version:  7,
		SQLite:   "c5d9a9a55ae1115119f9ba6672b355bbe2a218511f5a87af4ce3b556180f8d27",
		Postgres: "a6b0f81f6d912902e730b32a4066ea142b2846bb7a68f8d4e8f244889181bc5f",
	},
	{
		Version:        8,
		SQLite:         "c5d9a9a55ae1115119f9ba6672b355bbe2a218511f5a87af4ce3b556180f8d27",
		Postgres:       "a6b0f81f6d912902e730b32a4066ea142b2846bb7a68f8d4e8f244889181bc5f",
		DataOnlyReason: "gse v1.3.4 lexical analyzer version bump rebuilds persisted search_fragments on startup",
	},
	{
		Version:  9,
		SQLite:   "e86a2b0f727381d12118d4419bedda2daf2059392f73448fc1a3561e81fdcef1",
		Postgres: "97e8a445cdec3a82e273dfc04acf531c61d2da4f30f80404512ae5e401d3bce5",
	},
}

// Schema guard and backup error definitions.
var (
	// ErrDatabaseTooNew indicates a database was migrated by a newer morning schema version.
	ErrDatabaseTooNew = errors.Define(
		"schema.database_too_new",
		errors.Conflict,
		"Database schema is newer than this morning build supports",
		"Install the morning version that last migrated this database, or a later one. To stay on this version, restore a matching pre-migration backup from MORNING_HOME/backups.",
	)
	// ErrBackupFailed indicates pre-migration SQLite backup failed before any database writes occurred.
	ErrBackupFailed = errors.Define(
		"schema.backup_failed",
		errors.Internal,
		"Pre-migration database backup failed",
		"Check disk space and permissions for MORNING_HOME/backups, then start morning again.",
	)
	// ErrInvalidSchemaState indicates corrupted, unreadable, or invalid schema metadata.
	ErrInvalidSchemaState = errors.Define(
		"schema.invalid_state",
		errors.Conflict,
		"Database schema metadata is invalid or unreadable",
		"Verify that the configured database files are valid SQLite or PostgreSQL databases, or restore a matching backup.",
	)
	// ErrVersionRegression indicates stamping refused to overwrite a newer recorded schema version.
	ErrVersionRegression = errors.Define(
		"schema.version_regression",
		errors.Conflict,
		"Database schema version cannot move backward",
		"Install the morning version that last migrated this database, or restore a matching pre-migration backup.",
	)
)

// Meta stores the completed schema revision for a SQLite file or PostgreSQL schema.
type Meta struct {
	ID         int64     `json:"id" gorm:"column:id;type:bigint;primaryKey;autoIncrement:false"`
	Version    int64     `json:"version" gorm:"column:version;type:bigint;not null"`
	AppVersion string    `json:"appVersion" gorm:"column:app_version;type:text;not null"`
	SchemaHash string    `json:"schemaHash" gorm:"column:schema_hash;type:text;not null"`
	UpdatedAt  time.Time `json:"updatedAt" gorm:"column:updated_at;type:time;not null"`
}

// TableName returns the physical table name for schema metadata.
func (Meta) TableName() string { return "schema_meta" }

// Revisions returns a copy of the append-only schema revision table.
func Revisions() []Revision {
	return slices.Clone(revisions)
}

// RegisteredHash returns the registered fingerprint for version and backend, or empty if absent.
func RegisteredHash(version int64, backend database.Backend) string {
	for _, rev := range revisions {
		if rev.Version != version {
			continue
		}
		if backend == database.PostgreSQL {
			return rev.Postgres
		}
		return rev.SQLite
	}
	return ""
}

// CurrentHash returns the registered fingerprint for CurrentVersion and backend.
func CurrentHash(backend database.Backend) string {
	return RegisteredHash(CurrentVersion, backend)
}
