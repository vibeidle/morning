package errors_test

import (
	stderrors "errors"
	"fmt"

	"github.com/vibeidle/morning/pkg/errors"
)

func ExampleDefine() {
	missing := errors.Define("message.not_found", errors.NotFound, "Message not found", "Check the message identifier and conversation scope.")
	cause := stderrors.New("private storage diagnostic")
	err := missing.Wrap(cause, "The requested message is not available in this conversation.")
	fmt.Println(errors.Is(err, missing), errors.Is(err, cause))
	fmt.Println(errors.Describe(err).Text())
	// Output:
	// true true
	// error [message.not_found]: Message not found
	// Detail: The requested message is not available in this conversation.
	// Hint: Check the message identifier and conversation scope.
}

func ExampleWithViolations() {
	err := errors.WithViolations(errors.ErrInvalidArgument,
		errors.Violation{Path: "/limit", Code: "out_of_range", Message: "Use an integer between 1 and 100."})
	fmt.Println(errors.Describe(err).Text())
	// Output:
	// error [common.invalid_argument]: One or more arguments are invalid
	// Field /limit [out_of_range]: Use an integer between 1 and 100.
	// Hint: Correct the reported fields or constraints before submitting the operation again.
}

func ExampleWrap() {
	err := errors.Wrap(errors.ErrNotFound, "load resource")
	fmt.Println(errors.Is(err, errors.ErrNotFound))
	fmt.Println(errors.Describe(err).Code)
	var success error = errors.Wrap(nil, "load resource")
	fmt.Println(success == nil)
	// Output:
	// true
	// common.not_found
	// true
}

// ExampleDescribe reports invalid stored data as an internal fault while preserving its cause for inspection.
func ExampleDescribe() {
	inner := errors.ErrInvalidArgument.New("Stored data violates the expected schema.")
	err := errors.ErrInternal.Wrap(inner, "Stored data could not be read.")
	fmt.Println(errors.Is(err, errors.ErrInvalidArgument))
	fmt.Println(errors.Describe(err).Kind)
	// Output:
	// true
	// internal
}
