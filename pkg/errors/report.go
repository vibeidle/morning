package errors

import (
	"context"
	"fmt"
	"strings"
)

// Violation describes a correctable field problem, containing only safe schema information and no submitted values.
type Violation struct {
	// Path is a schema field path; HTTP may use JSON Pointer and configuration may use dotted paths.
	// Do not include dynamic map keys that may contain credentials or raw submitted values.
	Path string `json:"path"`
	// Code is a stable validation rule identifier, such as required or out_of_range.
	Code string `json:"code"`
	// Message explains the violated constraint or correction in safe English.
	Message string `json:"message"`
}

// Report is a safe error description snapshot shared by HTTP, CLI, MCP, and logs.
// [Describe] creates it; callers can modify their own snapshot but must not read and write the same Report concurrently.
// Safety depends on definitions and caller-provided fields; this type does not validate or redact manually populated data.
type Report struct {
	// Code is the stable error identity, distinct from HTTP status, process exit code, and request ID.
	Code string `json:"code"`
	// Kind is the public category for the whole operation, not every category in its cause chain.
	Kind Kind `json:"kind"`
	// Message is the definition's stable English summary, independent of the current request.
	Message string `json:"message"`
	// Detail is the safe, specific reason for this failure; it remains empty when absent and does not fall back to Message.
	Detail string `json:"detail,omitempty"`
	// Params carries safe scalar values (string or finite number) for UI-side localized rendering of Code.
	Params map[string]any `json:"messageParams,omitempty"`
	// Hint is a justified next-step suggestion and does not authorize automatic retries.
	Hint string `json:"hint,omitempty"`
	// Violations contains correctable field problems in insertion order from outermost to innermost.
	Violations []Violation `json:"violations,omitempty"`
	// ReqID is filled from the existing context by the output boundary; this package neither generates nor stores request IDs.
	ReqID string `json:"reqID,omitempty"`
}

// Describe extracts a safe description; nil returns nil, while unknown errors and multi-branch errors without explicit semantics return Internal.
// Ordinary wrappers are transparent; an explicit outer definition takes precedence and does not inherit public detail/violations from its cause.
// Single-branch Join is transparent. Multi-branch cancellation does not hide other failures; external Error() methods are not called and strings are not used for classification.
// Native context.Canceled/DeadlineExceeded and their transparent wrappers use the corresponding categories.
// Only actual definitions and Unwrap chains are read; third-party custom Is/As methods do not determine public semantics.
// The returned Report and Violations are independent of the original error; inputs must follow the Go error tree contract without cycles.
func Describe(err error) *Report {
	if err == nil {
		return nil
	}
	var violations []Violation
	for err != nil {
		switch e := err.(type) {
		case *Definition:
			return report(e, "", nil, violations)
		case *Error:
			if e == nil {
				return report(ErrInternal, "", nil, nil)
			}
			violations = append(violations, e.violations...)
			if e.definition != nil {
				return report(e.definition, e.detail, e.params, violations)
			}
		}
		switch e := err.(type) {
		case interface{ Unwrap() []error }:
			var only error
			for _, child := range e.Unwrap() {
				if child == nil {
					continue
				}
				if only != nil {
					return report(ErrInternal, "", nil, nil)
				}
				only = child
			}
			err = only
		case interface{ Unwrap() error }:
			err = e.Unwrap()
		default:
			switch err {
			case context.Canceled:
				return report(ErrCanceled, "", nil, violations)
			case context.DeadlineExceeded:
				return report(ErrDeadlineExceeded, "", nil, violations)
			}
			return report(ErrInternal, "", nil, nil)
		}
	}
	return report(ErrInternal, "", nil, nil)
}

func report(d *Definition, detail string, params map[string]any, violations []Violation) *Report {
	if !d.valid() {
		d, detail, params, violations = ErrInternal, "", nil, nil
	}
	return &Report{Code: d.code, Kind: d.kind, Message: d.message, Detail: detail, Params: cloneParams(params), Hint: d.hint, Violations: violations}
}

// Text creates readable CLI/MCP text from the same description, retaining reasons, field constraints, next steps, and correlation IDs.
// It excludes internal causes, operations, and stacks, and emits no ANSI control characters or forged multiline fields.
// Nil returns an empty string; callers write it to stderr or protocol text content, not as a process exit policy.
func (r *Report) Text() string {
	if r == nil {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "error [%s]: %s", cleanText(r.Code), cleanText(r.Message))
	if r.Detail != "" {
		fmt.Fprintf(&b, "\nDetail: %s", cleanText(r.Detail))
	}
	for _, v := range r.Violations {
		fmt.Fprintf(&b, "\nField %s [%s]: %s", cleanText(v.Path), cleanText(v.Code), cleanText(v.Message))
	}
	if r.Hint != "" {
		fmt.Fprintf(&b, "\nHint: %s", cleanText(r.Hint))
	}
	if r.ReqID != "" {
		fmt.Fprintf(&b, "\nRequest: %s", cleanText(r.ReqID))
	}
	return b.String()
}

func cleanText(s string) string {
	return strings.Map(func(r rune) rune {
		if r < ' ' || r >= 0x7f && r <= 0x9f || r == 0x2028 || r == 0x2029 {
			return ' '
		}
		return r
	}, s)
}
