package xlog

import (
	"context"
	"io"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/pkg/id"
)

const (
	// HeaderReqID propagates the request correlation ID; HTTP header names are case-insensitive.
	HeaderReqID = "X-Reqid"
	// FieldReqID unifies the correlation field in both JSON log streams; HTTP header case does not affect protocol semantics.
	FieldReqID = "reqID"
)

// newReqID returns req_ plus a 26-character UUIDv7 suffix using pkg/id's standard long ID encoding.
// Request IDs are for diagnostic correlation only, not credentials or database uniqueness guarantees.
func newReqID() string { return id.NewTypeID("req") }

type ctxKey struct{}

// Logger carries a request ID alongside a zerolog logger; obtain it through Loggers.WithRequest or FromCtx.
// Do not copy it or reassign the embedded logger after construction.
type Logger struct {
	zerolog.Logger
	reqID string
}

// newRequestLogger derives a request instance from an injected base logger.
// It accepts non-whitespace printable ASCII IDs of 1-128 bytes and regenerates all other input; upstream IDs need not be UUIDs.
// base should not already contain reqID; pass only trusted upstream IDs, otherwise an empty string.
func newRequestLogger(base zerolog.Logger, reqID string) *Logger {
	if !validReqID(reqID) {
		reqID = newReqID()
	}
	return &Logger{Logger: base.With().Str(FieldReqID, reqID).Logger(), reqID: reqID}
}

func validReqID(value string) bool {
	if len(value) == 0 || len(value) > 128 {
		return false
	}
	for i := range len(value) {
		if value[i] < 33 || value[i] > 126 {
			return false
		}
	}
	return true
}

// withLogger sets both the request instance and zerolog context so both access paths agree.
// Binding a disabled logger to an empty context must keep it from falling back to the global logger.
func withLogger(ctx context.Context, logger *Logger) context.Context {
	if logger == nil {
		return ctx
	}
	if logger.GetLevel() == zerolog.Disabled {
		ctx = zerolog.New(io.Discard).WithContext(ctx)
	}
	return context.WithValue(logger.Logger.WithContext(ctx), ctxKey{}, logger)
}

// WithContext binds both request state and native zerolog to ctx.
func (l *Logger) WithContext(ctx context.Context) context.Context { return withLogger(ctx, l) }

// FromCtx uses the latest zerolog fields in context and retains the bound request ID.
// When absent, it follows zerolog.Ctx's fallback without generating a request ID.
func FromCtx(ctx context.Context) *Logger {
	if logger, ok := ctx.Value(ctxKey{}).(*Logger); ok && logger != nil {
		return &Logger{Logger: *zerolog.Ctx(ctx), reqID: logger.reqID}
	}
	return &Logger{Logger: *zerolog.Ctx(ctx)}
}

// ReqID returns the request ID already bound to context, or empty if unbound; it does not invent requests for background logs.
func ReqID(ctx context.Context) string {
	if logger, ok := ctx.Value(ctxKey{}).(*Logger); ok && logger != nil {
		return logger.reqID
	}
	return ""
}

// ReqID returns the current request's correlation ID.
func (l *Logger) ReqID() string { return l.reqID }
