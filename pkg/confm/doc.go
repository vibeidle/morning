// Package confm provides HOME resolution, struct configuration initialization, environment reading, and type decoding.
// Loading is read-only: it neither changes the process environment nor writes configuration files or syncs database business configuration.
//
// # Startup flow
//
// Application configuration implements [Configurable] and calls [Load]: resolve HOME, call SetHome,
// run SetDefaults, load and decode inputs, set HOME again, then validate.
// Mark the HOME field with mapstructure:"-"; defaults can use it to form database or log paths.
// HOME comes from the process's {PREFIX}_HOME, defaulting to .{serviceName} under the user's home directory.
// An .env file cannot determine its own HOME; [WithDisableEnv] does not disable HOME resolution.
// Load creates no directories; call [EnsureDir] explicitly for runtime directories or let the resource initializer create them.
// Use [Decode] for structs without a HOME lifecycle and [ReadEnv] for read-only raw strings.
//
// # Inputs and overrides
//
// Precedence from lowest to highest is defaults, an explicit read-only JSON file, .env files in order, then process environment.
// Load reads HOME/.env by default; Decode reads .env in the current directory. Both default files are optional.
// Files specified by [WithEnvFiles] must exist; calling it without arguments disables .env reading.
// Explicit empty values override earlier values. Struct objects merge by field, with specific fields overriding parent objects within one source;
// maps and slices are replaced in full. Environment keys combine the prefix and field path, uppercased with dots replaced by underscores.
// Variable references in files follow godotenv's parse-time semantics and are not expanded again after environment overrides.
//
// Targets may implement FieldsProvided([]string) to receive sorted lower-case dotted field paths
// explicitly supplied by JSON, env files or process environment, excluding defaults. Load and Decode
// notify after decoding and before validation. Parent JSON objects report supplied leaf fields;
// values and secrets are never included.
//
// # Types and validation
//
// The configuration root must be a struct. Fields use mapstructure tags; nested pointers, squash,
// time.Duration, encoding.TextUnmarshaler, and JSON object or array inputs are supported.
// [GetStructKeys] inspects field paths; recursive struct schemas and conflicting field paths or environment keys return errors.
// JSON numbers retain precision as encoding/json.Number before range checks against the target numeric type;
// any retains Number. Typed numeric defaults must also fit the target range when converted between numeric fields.
//
// validate:"required" checks zero values; use pointers if false and 0 must count as provided.
// Optional nil objects and container elements are not recursively checked for required fields; range, element, and cross-field constraints
// belong in the configuration type's Validate() error method. Decode errors hide input values; Validate errors
// pass through unchanged, so implementations must not include credentials. Do not log entire configuration objects.
//
// # Ownership
//
// Each load creates independent configuration and copies maps, slices, pointers, and exported struct fields in defaults,
// including data inside any. Defaults should contain only configuration data; unexported fields of opaque types are copied by value,
// so their internal references must be immutable. Do not pass runtime resources such as locks, connections, or functions.
// Callers ensure defaults callbacks and external data are accessed safely under concurrency. Returned configuration is a startup snapshot
// and should remain read-only after publication to other goroutines. Persistence, updates, and upsert rules for mutable business configuration
// belong to its domain; do not reload through this package to overwrite running business state.
package confm
