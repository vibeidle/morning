package xlog

import (
	"bytes"
	"encoding/json/v2"
	stderrors "errors"
	"strings"
	"sync"
	"testing"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/pkg/errors"
)

func TestErrorPresentationSharesSafeInformation(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	base, err := New(&out, "info")
	if err != nil {
		t.Fatal(err)
	}
	ctx := newRequestLogger(base, "req_test").WithContext(t.Context())
	cause := stderrors.New("password=synthetic-secret")
	failure := errors.ErrInternal.Wrap(cause, "The operation could not finish.")
	r := ErrorReport(ctx, failure)
	if r.ReqID != "req_test" || !strings.Contains(r.Text(), "operation could not finish") {
		t.Fatal(r)
	}
	WithError(zerolog.Ctx(ctx).Error(), failure).Msg("operation failed")
	var got struct {
		ReqID     string        `json:"reqID"`
		Error     errors.Report `json:"error"`
		Stack     []string      `json:"stack"`
		CauseType string        `json:"causeType"`
	}
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.ReqID != r.ReqID || got.Error.Code != r.Code || got.Error.Detail != r.Detail || got.Error.Hint != r.Hint || len(got.Stack) == 0 || got.CauseType == "" {
		t.Fatalf("log=%+v", got)
	}
	if strings.Contains(out.String(), "synthetic-secret") {
		t.Fatal("raw cause logged")
	}
	if ErrorReport(ctx, nil) != nil || ErrorReport(t.Context(), failure).ReqID != "" {
		t.Fatal("invented report/request")
	}
	if WithError(nil, failure) != nil {
		t.Fatal("disabled event changed")
	}
	out.Reset()
	WithError(base.Info(), nil).Msg("ok")
	if strings.Contains(out.String(), `"error"`) {
		t.Fatal("nil error logged")
	}
}

func TestConcurrentErrorReportsDoNotShareRequestState(t *testing.T) {
	t.Parallel()
	shared := errors.ErrNotFound
	var wg sync.WaitGroup
	for _, reqID := range []string{"request_a", "request_b"} {
		wg.Go(func() {
			var out bytes.Buffer
			base, err := New(&out, "info")
			if err != nil {
				t.Error(err)
				return
			}
			ctx := newRequestLogger(base, reqID).WithContext(t.Context())
			r := ErrorReport(ctx, shared)
			if r.ReqID != reqID {
				t.Error("cross-request report")
			}
			WithError(zerolog.Ctx(ctx).Info(), shared).Msg("lookup finished")
			if !strings.Contains(out.String(), reqID) || strings.Contains(out.String(), `"stack"`) {
				t.Error("request or stack mismatch")
			}
		})
	}
	wg.Wait()
	if errors.Describe(shared).ReqID != "" {
		t.Fatal("mutated shared error")
	}
}
