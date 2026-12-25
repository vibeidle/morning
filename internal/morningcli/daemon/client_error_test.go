package daemon

import (
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/vibeidle/morning/internal/morningcli/ipc"
	"github.com/vibeidle/morning/internal/morningcli/platform"
	"github.com/vibeidle/morning/internal/morningcli/route"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestSocketCallsErrorText(t *testing.T) {
	t.Parallel()
	home, err := os.MkdirTemp("", "m549-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	s := &server{}
	fakeIPC(t, home, withProtocol(s.mux()))
	for _, tc := range []struct {
		name, want string
		call       func() error
	}{
		{"local route", "Service is unavailable: Internal error prevented completion: The local index reader is not available", func() error {
			_, err := Route(t.Context(), home, route.Request{Route: route.Route{Scope: route.ScopeLocal, Resource: route.ResourceSession, List: true}})
			return err
		}},
		{"channel route", "Service is unavailable: Missing platform credentials", func() error {
			_, err := Route(t.Context(), home, route.Request{Route: route.Route{Scope: route.ScopeChannel, Resource: route.ResourceSession, List: true}})
			return err
		}},
		{"unsupported route", "Operation is not implemented in this build", func() error {
			_, err := Route(t.Context(), home, route.Request{Route: route.Route{Scope: route.ScopeLocal, Resource: route.ResourceSession, Action: route.ActionCreate}})
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.call()
			if err == nil || err.Error() != tc.want {
				t.Fatalf("socket error: %v, want %q", err, tc.want)
			}
			t.Log(err)
		})
	}
}

func TestSocketErrorDescription(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, message, detail, want string
		failure                     error
		category                    *errors.Definition
		status                      int
	}{
		{
			name: "unavailable", failure: errors.ErrUnavailable.New("The collector is stopping"),
			message: "Service is unavailable: The collector is stopping", detail: "The collector is stopping",
			want: "Service is unavailable: The collector is stopping", category: errors.ErrUnavailable, status: 503,
		},
		{
			name: "invalid argument", failure: errors.ErrInvalidArgument.New("The cursor is invalid"),
			message: "One or more arguments are invalid: The cursor is invalid", detail: "The cursor is invalid",
			want: "One or more arguments are invalid: The cursor is invalid", category: errors.ErrInvalidArgument, status: 400,
		},
		{
			name: "empty detail", failure: errors.ErrUnavailable,
			message: "Service is unavailable", want: "Service is unavailable", category: errors.ErrUnavailable, status: 503,
		},
		{
			name: "reason", failure: &platform.RemoteError{Status: 503, Reason: "record_too_large", Err: errors.ErrUnavailable.New("Record exceeds the response limit")},
			message: "Service is unavailable: Record exceeds the response limit (reason: record_too_large)", detail: "Record exceeds the response limit (reason: record_too_large)",
			want: "Service is unavailable: Record exceeds the response limit (reason: record_too_large)", category: errors.ErrUnavailable, status: 503,
		},
		{
			name: "different category", failure: errors.ErrInternal.New("The index reader is unavailable"),
			message: "Internal error prevented completion: The index reader is unavailable", detail: "The index reader is unavailable",
			want: "Service is unavailable: Internal error prevented completion: The index reader is unavailable", category: errors.ErrUnavailable, status: 500,
		},
		{
			name: "different definition", failure: platform.ErrInvalid.New("The cursor is invalid"),
			message: "morning rejected the request: The cursor is invalid", detail: "The cursor is invalid",
			want: "One or more arguments are invalid: morning rejected the request: The cursor is invalid", category: errors.ErrInvalidArgument, status: 400,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			respondRouteError(w, tc.failure)
			var envelope ipc.Envelope
			if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil {
				t.Fatal(err)
			}
			if w.Code != tc.status || envelope.Code != tc.status || envelope.Message != tc.message || envelope.Detail != tc.detail || envelope.ErrorCode != errors.Describe(tc.failure).Code {
				t.Fatalf("socket response: HTTP %d, %s", w.Code, w.Body)
			}
			err := remoteError(w.Code, envelope)
			if !errors.Is(err, tc.category) || err.Error() != tc.want {
				t.Fatalf("client error: %v; want %q with category %v", err, tc.want, tc.category)
			}
			r := errors.Describe(err)
			shown := r.Message
			if r.Detail != "" {
				shown += ": " + r.Detail
			}
			if shown != tc.want {
				t.Fatalf("safe CLI description: %q; want %q", shown, tc.want)
			}
		})
	}
}

func TestSocketErrorLegacyEnvelope(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		status   int
		category *errors.Definition
	}{
		{http.StatusBadRequest, errors.ErrInvalidArgument},
		{http.StatusServiceUnavailable, errors.ErrUnavailable},
	} {
		message := tc.category.Error() + ": Legacy reason"
		err := remoteError(tc.status, ipc.Envelope{Code: tc.status, Message: message})
		if !errors.Is(err, tc.category) || err.Error() != tc.category.Error()+": "+message {
			t.Fatalf("legacy response changed: %v", err)
		}
	}
}
