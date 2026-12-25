// Package xlog constructs zerolog instances for explicit application injection and provides request correlation.
// It sets neither global loggers nor log levels; zerolog's process-wide filtering and error handling policies still apply.
//
// # Standard initialization
//
// Call [Open] once at application startup to obtain [Loggers] owning service and API log streams.
// A nonempty [LogConfig.Dir] writes service.log and api.log and emits service console logs;
// an empty directory writes both JSON streams to stderr for containers, distinguished by the log field.
// The startup layer chooses HOME paths, Debug-to-Level mapping, and CLI arguments, then supplies LogConfig.
// Use [New] for an injected writer only.
//
// Open closes created writers on failure. After success, stop ingress, cancel and wait for background tasks,
// then call [Loggers.Close] and handle close errors. Close does not wait for application goroutines,
// nor is it a completion barrier for rotation compression or expired-file cleanup. Multiple processes must not rotate the same log files.
// Prefer a main function that calls an error-returning run function, with defer Close inside run;
// do not use Fatal or os.Exit in that scope because deferred calls would not run.
// zerolog write failures use its ErrorHandler policy and do not accumulate in Close's return value.
//
// # Request and business logs
//
// With logs returned by [Open], propagate the context returned by [Loggers.WithRequest]:
//
//	ctx = logs.WithRequest(ctx, reqID)
//
// An empty or invalid reqID generates req_ plus a 26-character UUIDv7; inherit upstream IDs only from trusted sources.
// Input validation guarantees only safe header propagation, not identity or a trusted origin.
// Business code logs through zerolog.Ctx(ctx).Info(); entry points record access results through [Loggers.API],
// with both streams automatically sharing reqID. Access logs include only necessary metadata, never credentials, message bodies, or raw query strings.
//
// zerolog Event.Ctx(ctx) only supplies context to hooks; it does not copy request fields from it.
// Direct use of root or global loggers also does not automatically add reqID.
// Derive component loggers with zerolog.Ctx(ctx).With().Str("component", name).Logger(),
// then propagate with the derived logger.WithContext(ctx). [FromCtx] retains these derived fields.
//
// # Background tasks
//
// Startup and independent background logs use instances derived from Loggers.Service without fabricated request IDs.
// Request-derived tasks may retain correlation but must explicitly assign ownership of cancellation, timeouts, and waiting for exit.
// Derive log fields with With rather than concurrently calling UpdateContext on one logger.
//
// # Error presentation
//
// [ErrorReport] associates a safe description with an existing context reqID and returns an independent mutable snapshot.
// [WithError] attaches an error object with the same specification, cause type, and existing stack without submitting the event.
// reqID is at the top level of context logger output; WithError neither reads it back from the event nor generates request IDs.
package xlog
