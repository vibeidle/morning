package xlog

import (
	"bytes"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/pkg/id"
)

func TestRequestContextAndHeaders(t *testing.T) {
	t.Parallel()
	var output bytes.Buffer
	base, err := New(&output, "info")
	if err != nil {
		t.Fatal(err)
	}
	parent := newRequestLogger(base, "request-1")
	ctx := withLogger(t.Context(), parent)
	if FromCtx(ctx).ReqID() != parent.ReqID() || parent.ReqID() != "request-1" {
		t.Fatal("context lost request")
	}
	zerolog.Ctx(ctx).Info().Msg("context record")
	if !strings.Contains(output.String(), `"reqID":"request-1"`) {
		t.Fatal("zerolog context lost fields")
	}
	fallback := FromCtx(t.Context())
	if fallback == nil || fallback.ReqID() != "" || withLogger(ctx, nil) != ctx {
		t.Fatal("context fallback")
	}
	if http.CanonicalHeaderKey(HeaderReqID) != HeaderReqID {
		t.Fatal("noncanonical header constant")
	}
}

func TestRequestIDValidationAndGeneration(t *testing.T) {
	t.Parallel()
	l := newRequestLogger(zerolog.Nop(), "bad\r\nInjected: true")
	if !id.ValidTypeID(l.ReqID(), "req") {
		t.Fatalf("invalid replacement request ID %q", l.ReqID())
	}
	for _, reqID := range []string{"", strings.Repeat("x", 129), "with space"} {
		if got := newRequestLogger(zerolog.Nop(), reqID).ReqID(); !id.ValidTypeID(got, "req") {
			t.Fatalf("invalid request ID %q yielded %q", reqID, got)
		}
	}
	seen := sync.Map{}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 1000 {
				requestID := newReqID()
				if !id.ValidTypeID(requestID, "req") {
					t.Error("request ID format")
				}
				if _, loaded := seen.LoadOrStore(requestID, true); loaded {
					t.Error("duplicate request ID")
				}
			}
		})
	}
	wg.Wait()
}

func TestDerivedZerologContextKeepsRequestState(t *testing.T) {
	t.Parallel()
	var output bytes.Buffer
	base, err := New(&output, "info")
	if err != nil {
		t.Fatal(err)
	}
	request := newRequestLogger(base, "derived-request")
	ctx := withLogger(t.Context(), request)
	component := zerolog.Ctx(ctx).With().Str("component", "storage").Logger()
	ctx = component.WithContext(ctx)
	FromCtx(ctx).Info().Msg("component record")
	if !strings.Contains(output.String(), `"component":"storage"`) || ReqID(ctx) != "derived-request" {
		t.Fatal("derived context lost logging fields or request ID")
	}
	component = component.Level(zerolog.ErrorLevel)
	ctx = component.WithContext(ctx)
	before := output.Len()
	FromCtx(ctx).Info().Msg("hidden")
	if output.Len() != before {
		t.Fatal("derived level ignored")
	}
	bound := request.WithContext(t.Context())
	if ReqID(bound) != request.ReqID() || FromCtx(bound).ReqID() != request.ReqID() {
		t.Fatal("method binding lost request metadata")
	}
}
