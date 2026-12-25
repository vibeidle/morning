package channel

import (
	json "encoding/json/v2"
	"io"

	"github.com/vibeidle/morning/pkg/errors"
)

// WriteExitError prints one public diagnostic line for a supervising morning.
// Pass the executable's stderr; unknown errors use the safe public description.
func WriteExitError(stderr io.Writer, err error) error {
	description := errors.Describe(err)
	if description == nil {
		return nil
	}
	raw, marshalErr := json.Marshal(struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}{description.Code, description.Message})
	if marshalErr != nil {
		return marshalErr
	}
	_, writeErr := stderr.Write(append(raw, '\n'))
	return writeErr
}
