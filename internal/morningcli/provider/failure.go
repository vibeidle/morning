package provider

import (
	"context"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/pkg/errors"
)

// ErrSourceDecode distinguishes known field type errors from invalid JSON syntax.
var ErrSourceDecode = errors.Define("provider.source_decode", errors.Upstream, "The source record has invalid field types", "Keep the original source and retry after it is repaired.")

// ErrSourceChanged means the committed location no longer matches the current source, requiring single-session refresh and retry.
var ErrSourceChanged = errors.Define("provider.source_changed", errors.Upstream, "The indexed source changed", "Retry after the source has been indexed again.")

// ErrUnsupportedFormat describes a recognized source format that is currently unsupported, without source bodies.
var ErrUnsupportedFormat = errors.Define("provider.unsupported_format", errors.Upstream, "The source history format is not supported", "Keep the original source and use a supported history format.")

// ErrRecordTooLarge means one projection exceeds the 3.5 MiB protocol item limit.
var ErrRecordTooLarge = errors.Define("provider.record_too_large", errors.Internal, "A projected record exceeds the 3.5 MiB limit", "Reduce the source record size before importing it again.")

// ReadFailure identifies a failed source without retaining its contents or raw error.
type ReadFailure struct {
	Path     string
	NativeID string
	Category string
}

// Log records a safe structured warning without source bodies.
func (f ReadFailure) Log(ctx context.Context, agent string) {
	zerolog.Ctx(ctx).Warn().
		Str("event", "scan_source_failed").
		Str("agent", agent).
		Str("path", f.Path).
		Str("category", f.Category).
		Int("count", 1).
		Msg("Source records could not be read")
}
