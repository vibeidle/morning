package confm

import (
	stderrors "errors"
	"io/fs"
	"maps"
	"os"
	"strings"

	"github.com/joho/godotenv"

	"github.com/vibeidle/morning/pkg/errors"
)

// Values is a read-only snapshot at load time, safe for concurrent queries; its zero value means no configuration was provided.
// The application configuration layer owns defaults, type conversion, required fields, and business validation.
type Values struct {
	values map[string]string
}

// ReadEnv reads .env and overrides matching values with the process environment, including explicit empty strings.
// An empty path reads an optional .env in the current directory; an explicit path must exist.
// File syntax follows godotenv; variable references expand when the file is parsed,
// not again after process environment overrides. The function loads no JSON/YAML and creates no directories.
func ReadEnv(path string) (Values, error) {
	optional := path == ""
	if optional {
		path = ".env"
	}
	values, err := readEnvFile(path, optional)
	if err != nil {
		return Values{}, err
	}
	maps.Copy(values, processEnv())
	return Values{values: values}, nil
}

// readEnvFile reports syntax errors without exposing credential-bearing lines from the parser.
func readEnvFile(path string, optional bool) (map[string]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		missing := false
		if optional && stderrors.Is(err, fs.ErrNotExist) {
			_, statErr := os.Lstat(path)
			missing = stderrors.Is(statErr, fs.ErrNotExist)
		}
		if !missing {
			return nil, errors.ErrInvalidArgument.Wrap(err, "confm: read env file")
		}
	}
	values, err := godotenv.UnmarshalBytes(data)
	if err != nil {
		return nil, errors.ErrInvalidArgument.New("confm: invalid env file syntax")
	}
	return values, nil
}

func processEnv() map[string]string {
	values := make(map[string]string)
	for _, entry := range os.Environ() {
		key, value, found := strings.Cut(entry, "=")
		if found {
			values[key] = value
		}
	}
	return values
}

// Lookup returns the raw value and whether it was provided; an empty string is not considered absent.
func (v Values) Lookup(key string) (string, bool) {
	value, ok := v.values[key]
	return value, ok
}

// String uses the default only when the key is absent; it neither expands variables nor converts types.
func (v Values) String(key, fallback string) string {
	if value, ok := v.Lookup(key); ok {
		return value
	}
	return fallback
}
