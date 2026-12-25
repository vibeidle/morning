package llm

import (
	"encoding/json/jsontext"
	"io"

	"github.com/vibeidle/morning/pkg/errors"
)

// ErrStructuredOutputStalled marks generation of whitespace without JSON progress.
// Callers may use their existing bounded output correction; it is not truncation.
var ErrStructuredOutputStalled = errors.Define("llm.structured_output_stalled", errors.Upstream, "Structured output stalled on whitespace", "Return one complete compact JSON value without trailing whitespace.")

// readStructuredStream validates JSON while it arrives. A repeated member is
// already invalid; stop the provider instead of waiting for its output limit.
// read is the protocol's stream decoder; only public text deltas are checked.
// The whitespace limit counts consecutive formatting outside strings and resets at each token.
// Syntax errors allow output correction. Transport truncation keeps its own error. Terminal-only output is validated by the Agent.
func readStructuredStream(body io.ReadCloser, emit func(Event) error, read func(io.Reader, func(Event) error) (Response, error)) (Response, error) {
	reader, writer := io.Pipe()
	checked := make(chan error, 1)
	go func() {
		decoder := jsontext.NewDecoder(reader)
		_, err := decoder.ReadValue()
		if err == nil {
			_, err = decoder.ReadToken()
			if err == io.EOF {
				err = nil
			} else if err == nil {
				err = &jsontext.SyntacticError{ByteOffset: decoder.InputOffset(), Err: ErrOutputSchema.New("Structured output contains multiple JSON values")}
			}
		}
		checked <- err
		_ = reader.CloseWithError(err)
		if err != nil {
			_ = body.Close()
		}
	}()
	spaces := 0
	quoted, escaped := false, false
	response, err := read(body, func(event Event) error {
		if event.Type == EventTextDelta {
			for i := range len(event.Delta) {
				c := event.Delta[i]
				if quoted {
					if escaped {
						escaped = false
					} else if c == '\\' {
						escaped = true
					} else if c == '"' {
						quoted = false
					}
					continue
				}
				if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
					spaces++
					if spaces >= 4096 {
						_ = body.Close()
						return ErrStructuredOutputStalled.New("Repeated whitespace outside JSON strings; return one complete compact JSON value and stop.")
					}
				} else {
					spaces = 0
					quoted = c == '"'
				}
			}
			if _, e := io.WriteString(writer, event.Delta); e != nil {
				return ErrOutputSchema.New("Invalid structured output JSON")
			}
		}
		if emit != nil {
			return emit(event)
		}
		return nil
	})
	_ = writer.Close()
	checkErr := <-checked
	if errors.Is(checkErr, jsontext.ErrDuplicateName) {
		return response, ErrOutputSchema.Wrap(checkErr, "Structured output contains a duplicate JSON object member; return each field exactly once")
	}
	if _, syntax := errors.AsType[*jsontext.SyntacticError](checkErr); syntax && !errors.Is(checkErr, io.ErrUnexpectedEOF) {
		return response, ErrOutputSchema.Wrap(checkErr, "Invalid structured output JSON")
	}
	if err == nil && checkErr != nil && checkErr != io.EOF {
		return response, ErrOutputSchema.New("Invalid structured output JSON")
	}
	return response, err
}
