package tool

import (
	"context"
	"errors"
)

type effectsKey struct{}

// EffectReport is a host-certified complete dynamic outcome, never decoded from tool output.
type EffectReport struct {
	Complete       bool
	WriteAttempted bool
}

// TrackEffects creates a private report for one invocation; nested calls get their own report.
func TrackEffects(ctx context.Context) (context.Context, *EffectReport) {
	report := &EffectReport{}
	return context.WithValue(ctx, effectsKey{}, report), report
}

// ReportEffects is used by composite executors only after their complete audited invocation tree ends.
func ReportEffects(ctx context.Context, write bool) {
	if report, ok := ctx.Value(effectsKey{}).(*EffectReport); ok {
		report.Complete = true
		report.WriteAttempted = write
	}
}

type writeCursorKey struct{}

// WriteCursor records whether a write implementation follows the pre-write protocol and whether it crossed into side effects.
type WriteCursor struct{ armed, started bool }

// TrackWrite creates the cursor for one write invocation; nested invocations get their own cursor.
func TrackWrite(ctx context.Context) (context.Context, *WriteCursor) {
	cursor := &WriteCursor{}
	return context.WithValue(ctx, writeCursorKey{}, cursor), cursor
}

// PreWrite declares that the implementation reports MarkWriteStarted before its first side effect.
// Only declared implementations get their unmarked validation failures certified as no-effect.
func PreWrite(ctx context.Context) {
	if cursor, ok := ctx.Value(writeCursorKey{}).(*WriteCursor); ok {
		cursor.armed = true
	}
}

// MarkWriteStarted is called by a write implementation immediately before its first side effect.
func MarkWriteStarted(ctx context.Context) {
	if cursor, ok := ctx.Value(writeCursorKey{}).(*WriteCursor); ok {
		cursor.started = true
	}
}

// BeforeWrite reports a declared implementation that failed before its first side effect.
func (c *WriteCursor) BeforeWrite() bool { return c != nil && c.armed && !c.started }

type preDispatchError struct {
	err error
}

func (e *preDispatchError) Error() string { return e.err.Error() }
func (e *preDispatchError) Unwrap() error { return e.err }

// PreDispatchError explicitly marks a failure that occurred strictly before any remote or external
// side effect was attempted (such as local offline check, fingerprint mismatch, or InsertToolCall conflict).
func PreDispatchError(err error) error {
	if err == nil {
		return nil
	}
	return &preDispatchError{err: err}
}

// IsPreDispatchError reports whether err was marked as a local pre-dispatch failure with guaranteed zero side effects.
func IsPreDispatchError(err error) bool {
	if err == nil {
		return false
	}
	_, ok := errors.AsType[*preDispatchError](err)
	return ok
}

type invalidEncodingHookKey struct{}

// WithInvalidEncodingHook attaches a callback invoked when an executor observes invalid UTF-8
// or raw NUL bytes in raw response bytes prior to UTF-8 normalization. Passing nil clears any
// inherited observer for the derived context.
func WithInvalidEncodingHook(ctx context.Context, fn func()) context.Context {
	return context.WithValue(ctx, invalidEncodingHookKey{}, fn)
}

// MarkInvalidEncoding notifies any invalid-encoding observer attached to ctx.
func MarkInvalidEncoding(ctx context.Context) {
	if fn, ok := ctx.Value(invalidEncodingHookKey{}).(func()); ok && fn != nil {
		fn()
	}
}
