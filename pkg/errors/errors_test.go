package errors_test

import (
	"context"
	"encoding/json/v2"
	stderrors "errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/vibeidle/morning/pkg/errors"
)

func TestDefinitionPreservesIdentityAndCause(t *testing.T) {
	t.Parallel()
	def := errors.Define("message.not_found", errors.NotFound, "Message not found", "Check the message identifier.")
	root := stderrors.New("private storage diagnostic")
	inner := def.Wrap(root, "The requested message does not exist in this conversation.")
	outer := errors.Wrap(fmt.Errorf("transaction: %w", inner), "message.load")
	for _, target := range []error{root, inner, def} {
		if !stderrors.Is(outer, target) {
			t.Fatalf("lost identity %T", target)
		}
	}
	duplicate := errors.Define("message.not_found", errors.NotFound, "Message not found", "Check the message identifier.")
	if stderrors.Is(outer, duplicate) || stderrors.Is(outer, errors.ErrNotFound) {
		t.Fatal("matched a different definition")
	}
	r := errors.Describe(outer)
	if r.Code != "message.not_found" || r.Kind != errors.NotFound || r.Detail == "" || r.Hint == "" {
		t.Fatalf("report = %+v", r)
	}
	if errors.RootCause(outer) != root || !strings.Contains(outer.Error(), "transaction:") {
		t.Fatal("lost diagnostic chain")
	}
	var instance *errors.Error
	if !errors.As(outer, &instance) {
		t.Fatal("As failed")
	}
	if got, ok := errors.AsType[*errors.Error](outer); !ok || got != instance || errors.Unwrap(outer) == nil {
		t.Fatal("typed traversal failed")
	}
	if !errors.Is(outer, root) {
		t.Fatal("Is failed")
	}
	if got := errors.Describe(def.Newf("Unknown %s.", "message identifier")); got.Detail != "Unknown message identifier." {
		t.Fatal(got)
	}
}

func TestDescribeSelectsOperationMeaning(t *testing.T) {
	t.Parallel()
	foreign := stderrors.New("secret")
	notFound := errors.ErrNotFound.New("Resource is absent.")
	joined := stderrors.Join(notFound, foreign)
	tests := []struct {
		name string
		err  error
		kind errors.Kind
	}{
		{"foreign", foreign, errors.Internal},
		{"opaque foreign", opaqueError{}, errors.Internal},
		{"wrapped opaque foreign", errors.Wrap(opaqueError{}, "storage.read"), errors.Internal},
		{"zero", &errors.Error{}, errors.Internal},
		{"zero definition", &errors.Definition{}, errors.Internal},
		{"invalid definition detail", new(errors.Definition).New("secret"), errors.Internal},
		{"sentinel", errors.ErrNotFound, errors.NotFound},
		{"transparent", fmt.Errorf("lookup: %w", notFound), errors.NotFound},
		{"joined", joined, errors.Internal},
		{"reverse joined", stderrors.Join(foreign, notFound), errors.Internal},
		{"wrapped joined", errors.Wrap(joined, "request"), errors.Internal},
		{"one branch", stderrors.Join(nil, notFound), errors.NotFound},
		{"explicit internal", errors.ErrInternal.Wrap(notFound, ""), errors.Internal},
		{"explicit unavailable", errors.ErrUnavailable.Wrap(joined, ""), errors.Unavailable},
		{"canceled", fmt.Errorf("operation: %w", context.Canceled), errors.Canceled},
		{"deadline", context.DeadlineExceeded, errors.DeadlineExceeded},
		{"canceled and rollback", stderrors.Join(context.Canceled, foreign), errors.Internal},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := errors.Describe(tc.err)
			if r.Kind != tc.kind {
				t.Fatalf("report = %+v", r)
			}
			data, err := json.Marshal(r)
			if err != nil || strings.Contains(string(data), "secret") {
				t.Fatalf("unsafe report: %s (%v)", data, err)
			}
		})
	}
	if errors.RootCause(fmt.Errorf("aggregate: %w", joined)) != joined {
		t.Fatal("invented a unique cause for Join")
	}
	if errors.Describe(nil) != nil || errors.RootCause(nil) != nil || errors.Join(nil, nil) != nil {
		t.Fatal("nil changed")
	}
	for _, fn := range []func() error{
		func() error { return errors.ErrInternal.Wrap(nil, "save") },
		func() error { return errors.Wrap(nil, "save") },
		func() error { return errors.WithStack(nil) },
		func() error { return errors.WithViolations(nil, errors.Violation{}) },
	} {
		if err := fn(); err != nil {
			t.Fatalf("typed nil: %T", err)
		}
	}
}

// opaqueError ensures safe projection never reads third-party diagnostics or calls custom matching methods.
type opaqueError struct{}

func (opaqueError) Error() string { panic("unexpected raw diagnostic access") }
func (opaqueError) Is(error) bool { panic("unexpected foreign error matching") }
func (opaqueError) As(any) bool   { panic("unexpected foreign type matching") }

func TestReportTextAndViolationsAreSafeSnapshots(t *testing.T) {
	t.Parallel()
	violations := []errors.Violation{{Path: "/port", Code: "out_of_range", Message: "Use an integer between 1 and 65535."}}
	cause := stderrors.New("dsn-password=synthetic-secret")
	err := errors.WithViolations(errors.ErrInvalidArgument.Wrap(cause, "The listen port is outside the supported range."), violations...)
	violations[0].Message = "changed"
	r := errors.Describe(err)
	r.ReqID = "req_example"
	text := r.Text()
	for _, want := range []string{"common.invalid_argument", "listen port", "/port", "out_of_range", "1 and 65535", "Hint:", "req_example"} {
		if !strings.Contains(text, want) {
			t.Fatalf("text lacks %q: %s", want, text)
		}
	}
	if strings.Contains(text, "synthetic-secret") || strings.Contains(text, "changed") {
		t.Fatal("leaked cause or mutable input")
	}
	data, errJSON := json.Marshal(r)
	if errJSON != nil || strings.Contains(string(data), "synthetic-secret") {
		t.Fatalf("json: %s %v", data, errJSON)
	}
	r.Violations[0].Message = "changed again"
	if got := errors.Describe(err); got.Violations[0].Message != "Use an integer between 1 and 65535." || got.ReqID != "" {
		t.Fatal("shared report state")
	}
	translated := errors.Describe(errors.ErrInternal.Wrap(err, ""))
	if len(translated.Violations) != 0 || translated.Detail != "" {
		t.Fatal("inner public data crossed translation boundary")
	}
	if !stderrors.Is(err, cause) {
		t.Fatal("lost private cause")
	}
	r.Detail = "line\n\x1b[31m\rforged"
	if got := r.Text(); strings.Contains(got, "\x1b") || strings.Contains(got, "\r") || strings.Contains(got, "\nforged") {
		t.Fatal("terminal controls survived")
	}
	var noError *errors.Report
	if noError.Text() != "" {
		t.Fatal("nil text")
	}
}

func TestStacksCaptureOriginOnceWithoutSharedMutation(t *testing.T) {
	t.Parallel()
	root := stderrors.New("private")
	for name, err := range map[string]error{
		"new":             errors.ErrInternal.New("Operation failed."),
		"newf":            errors.ErrInternal.Newf("Operation %s failed.", "save"),
		"definition wrap": errors.ErrUnavailable.Wrap(root, "Storage unavailable."),
		"wrap":            errors.Wrap(root, "storage.save"),
		"explicit":        errors.WithStack(root),
	} {
		stack := errors.Stack(err)
		if len(stack) == 0 || !strings.Contains(stack[0], "TestStacksCaptureOriginOnceWithoutSharedMutation") {
			t.Fatalf("%s stack: %v", name, stack)
		}
		if got := errors.Stack(errors.WithStack(err)); !slices.Equal(got, stack) {
			t.Fatalf("%s changed stack: %v", name, got)
		}
		wrapped := errors.Wrap(fmt.Errorf("outer: %w", err), "api")
		if got := errors.Stack(wrapped); got[0] != stack[0] {
			t.Fatalf("%s lost origin: %v", name, got)
		}
		stack[0] = "changed"
		if errors.Stack(err)[0] == "changed" {
			t.Fatal("mutable stack")
		}
	}
	if len(errors.Stack(errors.ErrNotFound.New("Missing."))) != 0 {
		t.Fatal("expected error collected a stack")
	}
	shared := errors.ErrNotFound
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			err := errors.WithStack(shared)
			if !stderrors.Is(err, shared) || err.Error() != shared.Error() || len(errors.Stack(err)) == 0 {
				t.Error("shared identity or stack changed")
			}
		})
	}
	wg.Wait()
	if len(errors.Stack(shared)) != 0 {
		t.Fatal("mutated definition")
	}
	if got := errors.Stack(stderrors.Join(root, errors.WithStack(shared))); len(got) == 0 {
		t.Fatal("lost joined stack")
	}
}

func TestDefinitionsValidateAndCommonCodesAreUnique(t *testing.T) {
	t.Parallel()
	for _, code := range []string{"", ".bad", "bad.", "a..b", "Bad.code", "1bad", "bad/code", strings.Repeat("a", 129)} {
		t.Run(code, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Error("invalid definition accepted")
				}
			}()
			errors.Define(code, errors.Internal, "Failure", "")
		})
	}
	for _, def := range []struct {
		kind    errors.Kind
		message string
	}{{"bogus", "Failure"}, {errors.Internal, " "}} {
		func() {
			defer func() {
				if recover() == nil {
					t.Error("invalid kind/message accepted")
				}
			}()
			errors.Define("example.error", def.kind, def.message, "")
		}()
	}
	seen := map[string]bool{}
	for _, def := range []*errors.Definition{
		errors.ErrBadRequest, errors.ErrInvalidArgument, errors.ErrUnauthenticated, errors.ErrPermissionDenied,
		errors.ErrNotFound, errors.ErrConflict, errors.ErrResourceExhausted, errors.ErrInternal, errors.ErrUpstream,
		errors.ErrUnavailable, errors.ErrDeadlineExceeded, errors.ErrUpstreamTimeout, errors.ErrCanceled,
	} {
		r := errors.Describe(def)
		if seen[r.Code] || r.Message == "" || r.Hint == "" {
			t.Fatalf("invalid common definition: %+v", r)
		}
		seen[r.Code] = true
	}
}

func TestDefineRejectsReservedOK(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Fatal("Define(\"ok\", ...) did not panic")
		}
	}()
	errors.Define("ok", errors.Internal, "Reserved", "")
}

func TestNewParamsSanitizationSinglePassAndClone(t *testing.T) {
	t.Parallel()
	def := errors.Define("file.too_large", errors.ContentTooLarge, "File exceeds the size limit.", "")
	input := map[string]any{
		"maxBytes": int64(2048),
		"name":     "{other}",
		"other":    "injected",
		"ratio":    1.5,
		"nan":      math.NaN(),
		"posInf":   math.Inf(1),
		"negInf":   math.Inf(-1),
		"flag":     true,
		"nested":   map[string]any{"x": 1},
		"slice":    []string{"a"},
		"1invalid": "drop",
		"a.b":      "drop",
	}
	err := def.NewParams("limit={maxBytes} name={name} ratio={ratio} missing={absent}", input)
	input["maxBytes"] = int64(9999)
	input["added"] = "later"

	r1 := errors.Describe(err)
	if r1.Code != "file.too_large" || r1.Kind != errors.ContentTooLarge {
		t.Fatalf("report = %+v", r1)
	}
	if r1.Detail != "limit=2048 name={other} ratio=1.5 missing={absent}" {
		t.Fatalf("single-pass detail = %q", r1.Detail)
	}
	if len(r1.Params) != 4 || r1.Params["maxBytes"] != int64(2048) || r1.Params["name"] != "{other}" || r1.Params["other"] != "injected" || r1.Params["ratio"] != 1.5 {
		t.Fatalf("sanitized params = %#v", r1.Params)
	}
	r1.Params["maxBytes"] = int64(1)
	r1.Params["mutated"] = "yes"

	r2 := errors.Describe(err)
	if r2.Params["maxBytes"] != int64(2048) {
		t.Fatalf("Describe did not clone params: %#v", r2.Params)
	}
	if _, leaked := r2.Params["mutated"]; leaked {
		t.Fatalf("Describe leaked mutation: %#v", r2.Params)
	}

	emptyTemplate := errors.Describe(def.NewParams("", map[string]any{"maxBytes": 4096}))
	if emptyTemplate.Detail != "" || emptyTemplate.Message != "File exceeds the size limit." || emptyTemplate.Params["maxBytes"] != 4096 {
		t.Fatalf("empty template report = %+v", emptyTemplate)
	}
}

func TestWithStackKeepsApplicationRuntimeDirectory(t *testing.T) {
	t.Parallel()
	for _, frame := range errors.Stack(stackFromApplicationRuntimeDirectory()) {
		if strings.Contains(frame, "runtime/caller.go:") && strings.Contains(frame, "stackFromApplicationRuntimeDirectory") {
			return
		}
	}
	t.Fatal("application runtime directory filtered")
}

//go:noinline
//line runtime/caller.go:1
func stackFromApplicationRuntimeDirectory() error { return errors.WithStack(errors.ErrInternal) }
