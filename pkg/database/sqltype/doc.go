// Package sqltype defines SQL value contracts for persistence models without owning domain schemas or performing I/O.
//
// # Choosing types
//
// Use string, bool, int64, float64, time.Time, and []byte for ordinary scalars;
// []byte is a binary column, not a direct JSON column type. Nullable scalars use pointers or database/sql's
// NullString, NullInt64, NullBool, and NullTime; no equivalent Scanner/Valuer types are needed.
// Money and durations use int64 with declared units and domain range validation; statuses use named strings and domain validation.
// Resource IDs are strings generated/validated by the ID package; Scan cannot replace validation at business entry points.
//
// Store objects, configuration maps, structured lists, and snapshots as [JSON]; use [StringList] for string lists.
// Domains define their own Go types, writing with [EncodeJSON] and reading with [JSON.Decode];
// StringList is backed by []string for direct iteration and append, with Scan/Value handling JSON arrays consistently.
// Use the JSON zero value for SQL NULL; domain constructors explicitly use non-nil values for known objects or arrays.
// EncodeJSON(nil) is JSON null, distinct from SQL NULL, {}, and [].
// No equivalent JSONMap/JSONRaw SQL types are needed; deferred protocol decoding uses standard library json.RawMessage
// or jsontext.Value, converted at the db boundary. This type provides no protocol Marshal/Unmarshal, so do not directly
// JSON-encode entire persistence models. Use domain-declared TEXT/BLOB for verbatim text; JSONB does not preserve it.
//
// # Model tags
//
// [JSON.GormDataType] and [JSON.GormDBDataType] declare JSON's logical and physical types,
// respectively: SQLite TEXT and PostgreSQL JSONB. Fields use standard GORM tags such as column and not null:
//
//	Payload sqltype.JSON `json:"payload" gorm:"column:payload;type:json;not null"`
//
// type:json declares the logical type; GormDBDataType decides physical mapping. Do not add serializer:json or anonymously embed models.
// not null excludes only SQL NULL, not JSON null, and does not guarantee object/array shapes; domains validate those.
// Without not null, the JSON zero value can store SQL NULL. Explicitly update zero values through map/Select
// so GORM struct Updates does not skip SQL NULL. Domains initialize JSON defaults; do not put PostgreSQL casts in tags.
// Times use time.Time, type:time, and [NormalizeTime], mapped to SQLite DATETIME / PostgreSQL TIMESTAMPTZ.
//
// # Scan and Value
//
// [JSON.Scan] accepts nil, string, and []byte, clears before parsing, assigns on success, and copies driver buffers.
// Invalid types, empty text, or invalid JSON return errors and retain the SQL NULL zero value, never previous data.
// [JSON.Value] returns nil or string, never JSON byte parameters, and performs no I/O or error suppression.
// Construction validates the common value range of both databases; content is normalized by value without preserving key order, duplicate keys, or number spelling.
// [JSON.Bytes] returns a copy; [JSON.Decode] creates a new result each time, retaining numbers as json.Number inside any.
// Decoding SQL NULL returns [ErrSQLNull]; business code may check [JSON.IsSQLNull] for absence first.
//
// Add custom storage types only when existing types cannot express actual SQL semantics; follow the same
// NULL/zero-value, clear-on-failure, buffer ownership, and error propagation contracts, and specify physical types for both dialects.
// database/sql Scanner allows nil, int64, float64, bool, []byte, string, and time.Time;
// each custom type accepts only its declared subset, and Valuer results must belong to driver.Value's value range.
// Do not require standard library types to change their native behavior or use SQL storage types directly as API DTOs.
package sqltype
