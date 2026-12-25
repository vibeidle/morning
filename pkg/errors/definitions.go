package errors

// Public definitions can be returned directly or used to construct instances; do not reassign them.
// A hint describes an actionable next step; it neither promises that an operation was not committed nor authorizes automatic retries.
var (
	// ErrBadRequest indicates a request that cannot be understood.
	ErrBadRequest = Define("common.bad_request", BadRequest, "Request could not be understood", "Check the request format and supported operation before submitting it again.")
	// ErrInvalidArgument indicates a correctable argument or configuration problem.
	ErrInvalidArgument = Define("common.invalid_argument", InvalidArgument, "One or more arguments are invalid", "Correct the reported fields or constraints before submitting the operation again.")
	// ErrUnauthenticated indicates that this service requires caller authentication.
	ErrUnauthenticated = Define("common.unauthenticated", Unauthenticated, "Authentication is required", "Provide valid credentials for this service; do not include secrets in diagnostics.")
	// ErrPermissionDenied indicates that the caller cannot perform the operation.
	ErrPermissionDenied = Define("common.permission_denied", PermissionDenied, "Permission denied", "Check the required permissions or ask an authorized operator for access.")
	// ErrNotFound indicates that the requested resource does not exist.
	ErrNotFound = Define("common.not_found", NotFound, "Resource not found", "Verify the resource identifier and scope before requesting it again.")
	// ErrConflict indicates a resource state conflict.
	ErrConflict = Define("common.conflict", Conflict, "Operation conflicts with the current state", "Read the current resource state and resolve the conflict before submitting a new operation.")
	// ErrResourceExhausted indicates that the caller's quota is exhausted.
	ErrResourceExhausted = Define("common.resource_exhausted", ResourceExhausted, "Caller resource limit exceeded", "Check the applicable quota and any supplied retry delay; retry only when the operation is safe to repeat.")
	ErrContentTooLarge   = Define("common.content_too_large", ContentTooLarge, "Content exceeds the size limit", "Reduce the size of the request or result.")
	// ErrInternal indicates an internal or unknown failure.
	ErrInternal = Define("common.internal", Internal, "Internal error prevented completion", "Use the correlation identifier, if available, to inspect diagnostics. Verify the operation outcome before repeating a write.")
	// ErrUpstream indicates an upstream service failure.
	ErrUpstream = Define("common.upstream_error", Upstream, "An upstream service failed", "Check the upstream service and verify whether the operation completed before repeating it.")
	// ErrUnavailable indicates that the service is temporarily unavailable.
	ErrUnavailable = Define("common.unavailable", Unavailable, "Service is unavailable", "Check service readiness. Retry only if the operation is idempotent or its previous outcome has been verified.")
	// ErrDeadlineExceeded indicates that a local operation exceeded its time limit.
	ErrDeadlineExceeded = Define("common.deadline_exceeded", DeadlineExceeded, "Operation exceeded its deadline", "Check operation status before retrying; a timeout does not prove that a write failed.")
	// ErrUpstreamTimeout indicates an upstream operation timeout.
	ErrUpstreamTimeout = Define("common.upstream_timeout", UpstreamTimeout, "An upstream operation exceeded its deadline", "Check the upstream operation status before retrying; its outcome may be unknown.")
	// ErrCanceled indicates that an operation was canceled.
	ErrCanceled = Define("common.canceled", Canceled, "Operation was canceled", "Confirm whether cancellation was intended and check the operation outcome before starting it again.")
)
