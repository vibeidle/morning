// Package model defines shared server IDs, event containers, and JSON subvalues.
// It does not depend on morning, the SDK, or a database and performs no I/O. Slices and JSON bytes are read-only across consumers; copy them before modification.
package model
