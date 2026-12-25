package errors

import (
	stderrors "errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
)

// Kind is a finite, transport-independent error category; a Definition's code identifies the specific error.
type Kind string

const (
	// BadRequest indicates an unrecognized request format or operation.
	BadRequest Kind = "bad_request"
	// InvalidArgument indicates that arguments or configuration violate constraints.
	InvalidArgument Kind = "invalid_argument"
	// Unauthenticated indicates that this service has not authenticated the caller.
	Unauthenticated Kind = "unauthenticated"
	// PermissionDenied indicates that the caller lacks the required permission.
	PermissionDenied Kind = "permission_denied"
	// NotFound indicates that the domain target does not exist.
	NotFound Kind = "not_found"
	// Conflict indicates that the operation conflicts with the resource's current state.
	Conflict Kind = "conflict"
	// ResourceExhausted indicates exhaustion of the caller's quota or rate limit, not insufficient global server capacity.
	ResourceExhausted Kind = "resource_exhausted"
	ContentTooLarge   Kind = "content_too_large"
	// Internal indicates an internal fault or a failure without an explicit category.
	Internal Kind = "internal"
	// Upstream indicates an external service call failure, not a caller authentication or argument error.
	Upstream Kind = "upstream"
	// Unavailable indicates temporary service unavailability, including insufficient server capacity.
	Unavailable Kind = "unavailable"
	// DeadlineExceeded indicates that a local operation exceeded its time limit; it does not imply that a write was not committed.
	DeadlineExceeded Kind = "deadline_exceeded"
	// UpstreamTimeout indicates a timeout confirmed to originate from an upstream call.
	UpstreamTimeout Kind = "upstream_timeout"
	// Canceled indicates cancellation; the operation owner decides whether it counts as failure.
	Canceled Kind = "canceled"
)

// Definition is an immutable sentinel that can be returned directly. Definitions belong to their owning packages and store no request or runtime state.
// Distinct definitions remain distinct Go sentinels even with identical codes; use codes for matching across protocols.
// Construct it with [Define]; [Describe] treats a zero or nil definition as [Internal].
// Returning a definition directly captures no stack; use [Definition.New] or [Definition.Wrap] for an occurrence.
type Definition struct {
	code    string
	kind    Kind
	message string
	hint    string
}

// Define declares a stable code, category, English summary, and optional correction hint.
// code is a 1-128 byte lowercase dotted identifier; each segment allows digits and underscores and must start with a letter.
// All text is a safe public contract. Use only for static definitions in code; invalid definitions panic, so do not use external input.
// There is no global registry; the owning package ensures code uniqueness and must not reuse a published code with different semantics.
func Define(code string, kind Kind, message, hint string) *Definition {
	if !validCode(code) || !validKind(kind) || strings.TrimSpace(message) == "" {
		panic("errors: invalid error definition")
	}
	return &Definition{code: code, kind: kind, message: message, hint: hint}
}

func validCode(code string) bool {
	if len(code) == 0 || len(code) > 128 || code == "ok" {
		return false
	}
	for part := range strings.SplitSeq(code, ".") {
		if len(part) == 0 || part[0] < 'a' || part[0] > 'z' {
			return false
		}
		for i := range len(part) {
			c := part[i]
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_') {
				return false
			}
		}
	}
	return true
}

func validKind(kind Kind) bool {
	switch kind {
	case BadRequest, InvalidArgument, Unauthenticated, PermissionDenied, NotFound, Conflict,
		ResourceExhausted, ContentTooLarge, Internal, Upstream, Unavailable, DeadlineExceeded, UpstreamTimeout, Canceled:
		return true
	}
	return false
}

func (d *Definition) valid() bool {
	return d != nil && validCode(d.code) && validKind(d.kind) && d.message != ""
}

// Error returns the definition's safe summary without an occurrence location.
// A zero or nil definition returns generic internal error text.
func (d *Definition) Error() string {
	if !d.valid() {
		return "Internal error"
	}
	return d.message
}

// New creates an error occurrence. detail must be a specific reason safe to expose, without credentials, raw input, or internal error text.
// An empty detail stays empty; [Report.Message] provides the summary. Text is not automatically redacted.
// Internal, Upstream, Unavailable, DeadlineExceeded, and UpstreamTimeout capture stacks automatically; other categories do not.
func (d *Definition) New(detail string) *Error {
	e := &Error{definition: d, detail: detail}
	e.capture(3)
	return e
}

// Newf formats safe detail; interpolate only reviewed field names, constraints, and similar metadata, never input values or causes.
// Other behavior matches [Definition.New].
func (d *Definition) Newf(format string, args ...any) *Error {
	e := &Error{definition: d, detail: fmt.Sprintf(format, args...)}
	e.capture(3)
	return e
}

// NewParams creates an error occurrence with safe scalar parameters formatted once into template via {name} placeholders.
// Only string and finite numeric values are retained; invalid or nested values are dropped.
func (d *Definition) NewParams(template string, params map[string]any) *Error {
	clean := sanitizeParams(params)
	e := &Error{definition: d, detail: formatTemplate(template, clean), params: clean}
	e.capture(3)
	return e
}

func sanitizeParams(params map[string]any) map[string]any {
	if len(params) == 0 {
		return nil
	}
	var out map[string]any
	for k, v := range params {
		if !validParamKey(k) {
			continue
		}
		if !validParamScalar(v) {
			continue
		}
		if out == nil {
			out = make(map[string]any, len(params))
		}
		out[k] = v
	}
	return out
}

func validParamKey(k string) bool {
	if len(k) == 0 {
		return false
	}
	for i := range len(k) {
		c := k[i]
		if i == 0 {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '_') {
				return false
			}
			continue
		}
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_') {
			return false
		}
	}
	return true
}

func validParamScalar(v any) bool {
	switch x := v.(type) {
	case string, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
		return true
	case float32:
		f := float64(x)
		return !math.IsNaN(f) && !math.IsInf(f, 0)
	case float64:
		return !math.IsNaN(x) && !math.IsInf(x, 0)
	default:
		return false
	}
}

func formatTemplate(tmpl string, params map[string]any) string {
	if len(params) == 0 || !strings.ContainsRune(tmpl, '{') {
		return tmpl
	}
	var b strings.Builder
	b.Grow(len(tmpl))
	for i := 0; i < len(tmpl); {
		if tmpl[i] == '{' {
			end := strings.IndexByte(tmpl[i+1:], '}')
			if end > 0 {
				key := tmpl[i+1 : i+1+end]
				if validParamKey(key) {
					if val, ok := params[key]; ok {
						fmt.Fprint(&b, val)
						i += end + 2
						continue
					}
				}
			}
		}
		b.WriteByte(tmpl[i])
		i++
	}
	return b.String()
}

func cloneParams(params map[string]any) map[string]any {
	if len(params) == 0 {
		return nil
	}
	return maps.Clone(params)
}

// Wrap sets a definition at a boundary with a real semantic change, retaining the complete cause. detail is safe public information.
// Nil input returns a true nil error; detail and stack rules match [Definition.New], without recapturing stacks already saved by this package in a cause.
// [Describe] does not inherit the cause's detail/violations, but [Is] and [AsType] can still match inner causes.
func (d *Definition) Wrap(cause error, detail string) error {
	if cause == nil {
		return nil
	}
	e := &Error{definition: d, detail: detail, cause: cause}
	e.capture(3)
	return e
}

// Error is an immutable error occurrence or transparent diagnostic wrapper; do not serialize it directly as a response.
// Its zero value is an internal error; field violations and stacks are stored separately, and the original cause is retained without copying.
type Error struct {
	definition *Definition
	detail     string
	params     map[string]any
	operation  string
	cause      error
	stack      []uintptr
	violations []Violation
}

// Error returns internal diagnostic text that may contain sensitive causes; use Describe for public output and default logs.
func (e *Error) Error() string {
	if e == nil {
		return "Internal error"
	}
	text := e.operation
	if e.definition != nil {
		text = e.definition.Error()
		if e.detail != "" {
			text += ": " + e.detail
		}
	}
	if e.cause != nil {
		if text == "" {
			return e.cause.Error()
		}
		return text + ": " + e.cause.Error()
	}
	if text == "" {
		return "Internal error"
	}
	return text
}

// Unwrap returns the original cause, supporting standard library error tree traversal.
func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.cause
}

// Is matches this level's definition; the standard library continues traversing causes, without matching text or categories.
func (e *Error) Is(target error) bool {
	if e == nil || e.definition == nil {
		return false
	}
	d, ok := target.(*Definition)
	return ok && d == e.definition
}

// Wrap adds only internal operation context without changing the public description or skipping cause nodes.
// operation appears only in [Error.Error], not in [Report] or default error logs.
// It applies [Definition.New]'s stack rules using [Describe]'s final category and does not recapture a stack already saved by this package.
// Nil input returns nil; non-nil input adds a wrapper even when operation is empty.
func Wrap(err error, operation string) error {
	if err == nil {
		return nil
	}
	e := &Error{operation: operation, cause: err}
	e.capture(3)
	return e
}

// WithViolations attaches safe field problems while preserving identity; input and returned descriptions share no mutable slices.
// Fields are appended from outermost to innermost without deduplication. A nil error or empty violations returns the input unchanged.
// Field problems before a semantic conversion are not exposed across the new Definition; unknown or multi-branch error fallbacks expose no field problems.
func WithViolations(err error, violations ...Violation) error {
	if err == nil || len(violations) == 0 {
		return err
	}
	return &Error{cause: err, violations: slices.Clone(violations)}
}

// RootCause follows a single cause chain and stops at a multi-cause node because there is no unique root cause.
// It does not traverse single-branch Join nodes as [Describe] does; nil returns nil.
func RootCause(err error) error {
	for err != nil {
		next := stderrors.Unwrap(err)
		if next == nil {
			return err
		}
		err = next
	}
	return nil
}

// Is matches an error chain or tree using standard library rules.
// This includes inner causes converted by an outer definition; use [Describe] to select the final public semantics.
func Is(err, target error) bool { return stderrors.Is(err, target) }

// As extracts a type using standard library rules; target must be a valid non-nil pointer.
func As(err error, target any) bool { return stderrors.As(err, target) }

// AsType extracts an error type through the standard library's generic interface.
// It returns the first match in preorder depth-first traversal, or E's zero value and false if none matches.
func AsType[E error](err error) (E, bool) { return stderrors.AsType[E](err) }

// Unwrap returns a single cause; multi-cause nodes return nil.
func Unwrap(err error) error { return stderrors.Unwrap(err) }

// Join combines independent causes while preserving Is/As; multi-branch errors without an explicit definition are exposed as Internal.
// Nil arguments are ignored and all-nil input returns nil; even one non-nil cause produces a multi-cause wrapper node.
func Join(errs ...error) error { return stderrors.Join(errs...) }
