package errhttp_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/errors/errhttp"
)

func TestStatus(t *testing.T) {
	t.Parallel()
	for kind, want := range map[errors.Kind]int{
		errors.BadRequest:        http.StatusBadRequest,
		errors.InvalidArgument:   http.StatusBadRequest,
		errors.Unauthenticated:   http.StatusUnauthorized,
		errors.PermissionDenied:  http.StatusForbidden,
		errors.NotFound:          http.StatusNotFound,
		errors.Conflict:          http.StatusConflict,
		errors.ResourceExhausted: http.StatusTooManyRequests,
		errors.ContentTooLarge:   http.StatusRequestEntityTooLarge,
		errors.Internal:          http.StatusInternalServerError,
		errors.Upstream:          http.StatusBadGateway,
		errors.Unavailable:       http.StatusServiceUnavailable,
		errors.DeadlineExceeded:  http.StatusServiceUnavailable,
		errors.Canceled:          http.StatusServiceUnavailable,
		errors.UpstreamTimeout:   http.StatusGatewayTimeout,
		"":                       http.StatusInternalServerError,
		"unknown":                http.StatusInternalServerError,
	} {
		if got := errhttp.Status(kind); got != want {
			t.Fatalf("Status(%q) = %d, want %d", kind, got, want)
		}
	}
}

func ExampleStatus() {
	report := errors.Describe(errors.ErrInvalidArgument.New("Use a page size between 1 and 100."))
	fmt.Println(errhttp.Status(report.Kind))
	// Output: 400
}
