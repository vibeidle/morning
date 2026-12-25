package channel

import "github.com/vibeidle/morning/pkg/errors"

// sourceDataError adds safe output data to source contract violations; the category still comes from the inner error.
type sourceDataError struct {
	err  error
	data map[string]any
}

func (e *sourceDataError) Error() string        { return e.err.Error() }
func (e *sourceDataError) Unwrap() error        { return e.err }
func (e *sourceDataError) Data() map[string]any { return e.data }

func invalidSubsessionGraph(cause error) error {
	return &sourceDataError{
		err:  errors.ErrUpstream.Wrap(cause, "Invalid Channel data: subsession graph failed validation."),
		data: map[string]any{"reason": "invalid_subsession_graph"},
	}
}

// SourceData returns safe response data for source contract violations, or nil when no contracted fields exist.
func SourceData(err error) map[string]any {
	if tagged, ok := errors.AsType[interface {
		error
		Data() map[string]any
	}](err); ok {
		return tagged.Data()
	}
	return nil
}
