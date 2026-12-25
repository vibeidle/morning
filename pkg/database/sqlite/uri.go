package sqlite

import (
	"net/url"
	"path/filepath"
	"strings"
)

// FileURI builds an escaped SQLite file URI from a path and connection parameters.
// Relative paths are resolved against the working directory.
// A Windows drive letter stays in the URI path and leaves the authority empty.
func FileURI(path string, query url.Values) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	return fileURI(filepath.ToSlash(abs), query), nil
}

func fileURI(path string, query url.Values) string {
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	u := url.URL{Scheme: "file", Path: path, RawQuery: query.Encode()}
	return u.String()
}
