package sqltype

import "time"

// NormalizeTime normalizes to UTC microsecond precision and removes the monotonic clock without changing the business meaning of default values.
// Callers must use it for custom time fields and query bounds; GORM NowFunc handles only automatic timestamps.
func NormalizeTime(value time.Time) time.Time { return value.UTC().Truncate(time.Microsecond) }
