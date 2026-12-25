package script

import (
	"bytes"
	"encoding/json/jsontext"
	"io"
	"math"
	"strconv"

	"github.com/vibeidle/morning/pkg/errors"
)

// JSON keeps integers exact at the VM boundary. Host results stringify large integers;
// script arguments must already use strings, since a rounded JS number is unrecoverable.
func JSON(raw []byte, fromHost bool) ([]byte, error) {
	var out bytes.Buffer
	d, e := jsontext.NewDecoder(bytes.NewReader(raw)), jsontext.NewEncoder(&out)
	for {
		token, err := d.ReadToken()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, errors.ErrInvalidArgument.New("Expected one JSON value")
		}
		if token.Kind() == '0' {
			number, err := strconv.ParseFloat(token.String(), 64)
			if err != nil || math.Abs(number) > 9007199254740991 {
				if !fromHost {
					return nil, errors.ErrInvalidArgument.New("Numbers outside the JavaScript safe range must be strings")
				}
				token = jsontext.String(token.String())
			}
		}
		if err := e.WriteToken(token); err != nil {
			return nil, err
		}
	}
	result := bytes.TrimSpace(out.Bytes())
	if !jsontext.Value(result).IsValid() {
		return nil, errors.ErrInvalidArgument.New("Expected one JSON value")
	}
	return result, nil
}
