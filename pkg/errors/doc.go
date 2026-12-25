// Package errors provides error definitions, cause chains, and safe descriptions using only the standard library.
// It accepts any Go error without requiring dependencies to use this package's types.
//
// Use [Define] to create sentinels with a stable code and [Kind]; [Definition.New] adds detail for an occurrence,
// and [Definition.Wrap] sets public semantics while retaining the cause. [Wrap] adds only internal operation context.
// [Is], [AsType], and related functions follow standard library cause matching; matching an inner cause does not change outer public semantics.
//
// [Describe] returns an independent [Report] snapshot; [Report.Text] produces readable text. Report can be serialized
// directly to JSON, and the errhttp subpackage maps [Kind] values to HTTP status codes.
// Unknown errors safely fall back to [Internal] without automatically exposing the original Error().
// Callers must ensure definitions, detail, and field violations are safe to expose; this package does not redact content.
//
// [Definition.New], [Definition.Newf], [Definition.Wrap], and [Wrap] use the final category
// to decide whether to capture a stack; [WithStack] captures one explicitly. [Stack] extracts stacks saved by this package,
// without reading third-party stack formats. Returning a shared definition directly does not record the current call site.
//
// This package stores no context, reqID, or logger, and does not log, decide retries, or exit the process.
// Output boundaries fill correlation IDs into Report; reusing definitions across requests does not share request information in reports.
package errors
