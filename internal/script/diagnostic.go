package script

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"io"

	"github.com/MoeForge/moejs"
	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
)

type hostFailure struct {
	operation string
	value     any
}

func (failure *hostFailure) Error() string { return failure.operation }

func (failure *hostFailure) Unwrap() error {
	cause, _ := failure.value.(error)
	return cause
}

func internalFailure(operation string, value any) error {
	return errors.ErrInternal.Wrap(&hostFailure{operation, value}, operation)
}

// WithDiagnostic adds reviewed fields from a script failure to the owner's terminal log.
func WithDiagnostic(event *zerolog.Event, err error) *zerolog.Event {
	operation := "Script execution failed"
	var value any = err
	if failure, ok := errors.AsType[*hostFailure](err); ok {
		operation, value = failure.operation, failure.value
	}
	if cause, ok := value.(error); ok {
		if vm, ok := errors.AsType[*moejs.InternalError](cause); ok {
			value = vm.Value
		}
	}
	event.Str("operation", operation).Strs("stack", errors.Stack(err))
	cause, ok := value.(error)
	if !ok {
		return event.Str("causeType", fmt.Sprintf("%T", value))
	}
	event.Str("causeType", fmt.Sprintf("%T", errors.RootCause(cause)))
	if operation == "Script audit could not be saved" {
		database.WithErrorFields(event, cause)
	}
	for _, known := range []error{driver.ErrBadConn, sql.ErrConnDone, sql.ErrTxDone, io.ErrUnexpectedEOF, io.EOF, context.Canceled, context.DeadlineExceeded} {
		if errors.Is(cause, known) {
			return event.Str("cause", known.Error())
		}
	}
	if definition, ok := errors.AsType[*errors.Definition](cause); ok {
		return event.Str("cause", definition.Error())
	}
	if report := errors.Describe(cause); report.Kind != errors.Internal {
		return event.Str("cause", report.Message)
	}
	return event
}
