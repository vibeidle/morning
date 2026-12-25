package xlog

import (
	"context"
	"fmt"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/pkg/errors"
)

// ErrorReport associates a safe description with an existing reqID for HTTP, CLI, and MCP without generating request IDs.
// It returns an independent snapshot whose mutation affects neither the original error nor other requests; a nil error returns nil.
// Without request correlation in ctx, ReqID is empty and is not inferred from error text or other fields.
func ErrorReport(ctx context.Context, err error) *errors.Report {
	r := errors.Describe(err)
	if r != nil {
		r.ReqID = ReqID(ctx)
	}
	return r
}

// WithError adds a standard error object and existing stack to an event without submitting it or changing global zerolog settings.
// The error object uses [errors.Report]; reqID stays at the top level of the caller's context logger output,
// not in error.reqID or read from Event.Ctx. A nil event or nil error returns the input unchanged.
// Raw Error(), internal operation text, and causes are not emitted automatically, preventing database or SDK credential leaks.
// causeType is diagnostic only, not a stable business branch condition; ordinary layers return errors and the final responsible boundary calls this once.
func WithError(event *zerolog.Event, err error) *zerolog.Event {
	if event == nil || err == nil {
		return event
	}
	event.Interface("error", errors.Describe(err)).Str("causeType", fmt.Sprintf("%T", errors.RootCause(err)))
	if stack := errors.Stack(err); len(stack) != 0 {
		event.Strs("stack", stack)
	}
	return event
}
