// Package platform accesses the connected morning instance's read-only /api/v1 endpoints.
// APIKey exists only in daemon memory, never in logs, errors, or data files.
package platform

import (
	stderrors "errors"

	"github.com/vibeidle/morning/pkg/errors"
)

// Platform errors describe only public state and corrections, excluding APIKey, request headers, and raw responses.
var (
	// ErrMissingAPIKey means platform credentials are missing from configuration; Channel browsing cannot fall back to local reads.
	ErrMissingAPIKey = errors.Define(
		"morningcli.missing_platform_credentials",
		errors.Unauthenticated,
		"Missing platform credentials",
		"Set MORNING_AGENT_SESSION_API_KEY in HOME/.env or the process environment, then stop and start the daemon.",
	)
	// ErrUnauthenticated means morning rejected the APIKey.
	ErrUnauthenticated = errors.Define(
		"morningcli.platform_unauthenticated",
		errors.Unauthenticated,
		"morning rejected the platform API key",
		"Update MORNING_AGENT_SESSION_API_KEY and restart the daemon with morning agent-session stop and morning agent-session start.",
	)
	// ErrForbidden means this account cannot read the target resource.
	ErrForbidden = errors.Define(
		"morningcli.platform_forbidden",
		errors.PermissionDenied,
		"morning denied access to the requested resource",
		"Use an API key whose user can read the target Channel.",
	)
	// ErrInvalid means morning rejected request parameters.
	ErrInvalid = errors.Define(
		"morningcli.platform_invalid_request",
		errors.InvalidArgument,
		"morning rejected the request",
		"Check the resource ID and flags; cursors are only valid with the same filters.",
	)
	// ErrNotFound means the target resource does not exist in morning.
	ErrNotFound = errors.Define(
		"morningcli.platform_not_found",
		errors.NotFound,
		"morning resource not found",
		"Check the Channel, session, message or directory ID.",
	)
	// ErrConflict means a source switch or binding conflict; cursors cannot be reused across sources.
	ErrConflict = errors.Define(
		"morningcli.platform_conflict",
		errors.Conflict,
		"morning reported a conflict",
		"Clear the cursor and query the first page again.",
	)
	// ErrResourceExhausted means morning's call quota or rate limit is exhausted.
	ErrResourceExhausted = errors.Define(
		"morningcli.platform_rate_limited",
		errors.ResourceExhausted,
		"morning rate limit reached",
		"Wait before retrying; requests are not retried automatically.",
	)
	// ErrUnavailable means the Channel is offline or morning is temporarily unavailable; 503 is preserved unchanged.
	ErrUnavailable = errors.Define(
		"morningcli.platform_unavailable",
		errors.Unavailable,
		"The Channel or morning instance is unavailable",
		"Wait for the Channel to reconnect; non-empty filters and on-demand blocks need an online source.",
	)
	// ErrUpstream means morning returned a failure or a response violating the contract.
	ErrUpstream = errors.Define(
		"morningcli.platform_failed",
		errors.Upstream,
		"morning request failed",
		"Check MORNING_AGENT_SESSION_SERVER and the morning instance; requests are not retried.",
	)
	// ErrUpstreamTimeout means a confirmed upstream timeout.
	ErrUpstreamTimeout = errors.Define(
		"morningcli.platform_timeout",
		errors.UpstreamTimeout,
		"morning did not answer in time",
		"The read may be retried manually; the CLI never retries automatically.",
	)
	// ErrInvalidResponse means the response is not the agreed JSON envelope or has inconsistent pagination metadata.
	ErrInvalidResponse = errors.Define(
		"morningcli.platform_invalid_response",
		errors.Upstream,
		"morning returned an invalid response",
		"Check that MORNING_AGENT_SESSION_SERVER points at a compatible morning instance.",
	)
	// ErrRemoteMissingAPIKey means an explicit --url remote CLI invocation lacked --api-key and MORNING_API_KEY.
	ErrRemoteMissingAPIKey = errors.Define(
		"morningcli.remote_missing_api_key",
		errors.Unauthenticated,
		"Missing API key for remote morning request",
		"Pass --api-key or set MORNING_API_KEY when using --url.",
	)
	// ErrRemoteUnauthenticated means the remote morning HTTP gateway rejected the provided Bearer API key.
	ErrRemoteUnauthenticated = errors.Define(
		"morningcli.remote_unauthenticated",
		errors.Unauthenticated,
		"morning rejected the API key",
		"Verify the administrator API key passed via --api-key or MORNING_API_KEY.",
	)
	// ErrRemoteForbidden means the provided API key lacks administrator permission for the remote CLI operation.
	ErrRemoteForbidden = errors.Define(
		"morningcli.remote_forbidden",
		errors.PermissionDenied,
		"morning denied access to the requested resource",
		"Use an administrator API key with permission for this operation.",
	)
	// ErrRemoteUpstream means the remote morning HTTP gateway failed or could not be reached.
	ErrRemoteUpstream = errors.Define(
		"morningcli.remote_failed",
		errors.Upstream,
		"morning request failed",
		"Check --url and confirm the target morning HTTP gateway is reachable; requests are not retried.",
	)
	// ErrRemoteInvalidResponse means the remote morning HTTP gateway returned a non-contract response.
	ErrRemoteInvalidResponse = errors.Define(
		"morningcli.remote_invalid_response",
		errors.Upstream,
		"morning returned an invalid response",
		"Check that --url points at a compatible morning HTTP gateway.",
	)
)

// RemoteError retains the failure status and safe source reason for the CLI to display unchanged.
// Its Err is a concrete pkg/errors instance; errors.Describe follows Unwrap to obtain the public category.
type RemoteError struct {
	// Status is the HTTP status returned by morning, or 0 for local contract errors.
	Status int
	// Code is the machine-readable error code returned by morning (such as plugin.approval_required).
	Code string
	// Reason is the safe reason defined by the source, such as record_too_large, and may be empty.
	Reason string
	// Err is an error instance with a public summary and safe detail.
	Err error
}

func (e *RemoteError) Error() string {
	if e == nil || e.Err == nil {
		return "morning request failed"
	}
	return e.Err.Error()
}

// Unwrap lets pkg/errors and standard-library error traversal reach the actual definition.
func (e *RemoteError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// ReasonOf returns the safe reason from the source or client contract, or empty when absent.
func ReasonOf(err error) string {
	if target, ok := stderrors.AsType[*RemoteError](err); ok {
		return target.Reason
	}
	return ""
}

// CodeOf returns the remote machine-readable error code returned by morning, or empty when absent.
func CodeOf(err error) string {
	if target, ok := stderrors.AsType[*RemoteError](err); ok {
		return target.Code
	}
	return ""
}

// StatusOf returns morning's HTTP status, or 0 and false for local contract errors.
func StatusOf(err error) (int, bool) {
	var target *RemoteError
	if stderrors.As(err, &target) && target.Status != 0 {
		return target.Status, true
	}
	return 0, false
}

// failure constructs a remote error with status and reason.
func failure(status int, reason string, definition *errors.Definition, detail string) error {
	return &RemoteError{Status: status, Reason: reason, Err: definition.New(detail)}
}

// invalidPagination labels all client-detected pagination contract violations as invalid_pagination.
func invalidPagination(detail string) error {
	return failure(0, "invalid_pagination", ErrInvalidResponse, detail)
}
