package tool

import (
	"maps"

	"github.com/vibeidle/morning/pkg/errors"
)

// Correctable marks a known no-effect failure at the boundary that can prove it.
// The caller must exclude identity failures before marking; permission, cancellation,
// deadline, internal and mixed-cause failures are never marked.
// Never use this on an attempted write or after merging record-store errors.
func Correctable(err error) error {
	if err == nil || IsCorrectable(err) {
		return err
	}
	switch errors.Describe(err).Kind {
	case errors.BadRequest, errors.InvalidArgument, errors.NotFound, errors.Conflict,
		errors.ResourceExhausted, errors.ContentTooLarge, errors.Upstream, errors.Unavailable, errors.UpstreamTimeout:
		return correctableError{err}
	default:
		return err
	}
}

// RemoteReadFailure marks a read-only failure reported by a remote source as correctable,
// including remote permission and authentication conditions after local authorization succeeded.
// Cancellation, deadlines and internal failures remain fatal.
func RemoteReadFailure(err error) error {
	if err == nil {
		return nil
	}
	switch errors.Describe(err).Kind {
	case errors.PermissionDenied, errors.Unauthenticated:
		return correctableError{err}
	default:
		return Correctable(err)
	}
}

type correctableError struct{ error }

// argumentError marks an argument combination that an implementation rejected before any effect.
type argumentError struct{ error }

func (e argumentError) Unwrap() error { return e.error }

// ArgumentFailure rejects an argument combination that the input schema cannot express. The implementation must
// raise it before its first side effect; the registry then reports it as a no-effect failure with the target's schema.
func ArgumentFailure(message string) error {
	return correctableError{argumentError{errors.ErrInvalidArgument.New(message)}}
}

// isArgumentFailure accepts only a complete marked outcome, so a nested call's failure keeps its own target schema.
func isArgumentFailure(err error) bool {
	marked, ok := err.(correctableError)
	if !ok {
		return false
	}
	_, ok = marked.error.(argumentError)
	return ok
}

type policyDenyError struct{ error }

func (e policyDenyError) Unwrap() error { return e.error }

func Deny(reason string) error {
	return correctableError{policyDenyError{errors.ErrPermissionDenied.New(reason)}}
}

// IsPolicyDenial reports a complete, unjoined policy denial (such as Chat permission mode or hook refusal).
func IsPolicyDenial(err error) bool {
	marked, ok := err.(correctableError)
	if !ok {
		return false
	}
	_, ok = marked.error.(policyDenyError)
	return ok
}

func (e correctableError) Unwrap() error { return e.error }

// IsCorrectable accepts only a complete marked outcome, never a marker buried in a joined failure.
func IsCorrectable(err error) bool { _, ok := err.(correctableError); return ok }

// dataError attaches model-visible structured hints without changing the public error kind.
type dataError struct {
	error
	data map[string]any
}

func (e dataError) Unwrap() error { return e.error }

// Data merges hints with any structured data carried by the cause.
func (e dataError) Data() map[string]any {
	out := map[string]any{}
	if inner, ok := errors.AsType[interface {
		error
		Data() map[string]any
	}](e.error); ok {
		maps.Copy(out, inner.Data())
	}
	maps.Copy(out, e.data)
	return out
}

// WithData attaches structured hints to an error; nil stays nil.
func WithData(err error, data map[string]any) error {
	if err == nil || len(data) == 0 {
		return err
	}
	return dataError{err, data}
}

// PreWriteFailure certifies a validation failure raised before a write started as correctable and attaches the target's compact schema.
// Identity, permission, cancellation and internal failures keep their original fatal classification.
func PreWriteFailure(err error, schema []byte) error {
	if err == nil {
		return nil
	}
	if IsCorrectable(err) {
		err = err.(correctableError).error
	}
	switch errors.Describe(err).Kind {
	case errors.BadRequest, errors.InvalidArgument, errors.NotFound:
	default:
		return err
	}
	if compact := CompactSchema(schema); compact != "" {
		err = WithData(err, map[string]any{"expectedInput": compact})
	}
	return correctableError{err}
}

// Unavailable marks a target that cannot run now; it is never correctable by changing arguments.
func Unavailable(err error) error {
	return WithData(err, map[string]any{"retryable": true})
}

type panicError struct{ err error }

func (e panicError) Error() string { return e.err.Error() }
func (e panicError) Unwrap() error { return e.err }

// PanicError constructs a safe, non-penetrating marker for a recovered tool panic.
func PanicError() error {
	return panicError{err: errors.ErrInternal.New("Tool panicked during execution")}
}

// IsPanicError reports a complete recovered tool panic, never a marker buried in a multi-branch Join.
func IsPanicError(err error) bool {
	_, ok := err.(panicError)
	return ok
}
