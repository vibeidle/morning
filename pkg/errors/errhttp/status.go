// Package errhttp maps [errors.Kind] values to HTTP status codes.
package errhttp

import (
	"net/http"

	"github.com/vibeidle/morning/pkg/errors"
)

// Status returns the default protocol mapping. Caller quota exhaustion maps to 429; insufficient server capacity should use Unavailable.
// Local timeouts map to 503 and only upstream timeouts to 504; whether cancellation needs a response depends on the active request and operation contract.
// Internal, empty, and unknown Kind values all map to 500.
func Status(kind errors.Kind) int {
	switch kind {
	case errors.BadRequest, errors.InvalidArgument:
		return http.StatusBadRequest
	case errors.Unauthenticated:
		return http.StatusUnauthorized
	case errors.PermissionDenied:
		return http.StatusForbidden
	case errors.NotFound:
		return http.StatusNotFound
	case errors.Conflict:
		return http.StatusConflict
	case errors.ResourceExhausted:
		return http.StatusTooManyRequests
	case errors.ContentTooLarge:
		return http.StatusRequestEntityTooLarge
	case errors.Upstream:
		return http.StatusBadGateway
	case errors.Unavailable, errors.DeadlineExceeded, errors.Canceled:
		return http.StatusServiceUnavailable
	case errors.UpstreamTimeout:
		return http.StatusGatewayTimeout
	default:
		return http.StatusInternalServerError
	}
}
