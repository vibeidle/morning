// Package mediaref defines media reference addressing syntax; names and query parameters are descriptive only.
package mediaref

import (
	"fmt"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/vibeidle/morning/pkg/id"
)

// Reference identifies fixed content independently of its owner or storage.
type Reference struct {
	FileID   string
	Name     string
	Ext      string
	RawQuery string
}

// Key returns resource identity without descriptive information.
func (r Reference) Key() string {
	return "media://" + r.FileID
}

// String returns a canonical reference; callers use Parse to validate external input.
func (r Reference) String() string {
	result := r.Key()
	if r.Ext != "" {
		result += "." + url.PathEscape(r.Ext)
	}
	if r.Name != "" {
		result += "/" + url.PathEscape(r.Name)
	}
	if r.RawQuery != "" {
		result += "?" + r.RawQuery
	}
	return result
}

// Parse validates IDs and encoding without using names, extensions, or parameters to select resources.
// The descriptive extension must be safe to append to a local filename.
func Parse(raw string) (Reference, error) {
	var r Reference
	invalid := func() (Reference, error) { return Reference{}, fmt.Errorf("invalid media reference") }
	if len(raw) > 4096 || !utf8.ValidString(raw) || strings.ContainsFunc(raw, control) {
		return invalid()
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "media" || !strings.HasPrefix(raw, "media://") || u.Opaque != "" || u.User != nil || u.Host == "" || strings.ContainsAny(u.Host, ":%") || strings.Contains(raw, "#") || u.ForceQuery {
		return invalid()
	}
	parts := []string{}
	if u.EscapedPath() != "" {
		path, ok := strings.CutPrefix(u.EscapedPath(), "/")
		if !ok {
			return invalid()
		}
		for part := range strings.SplitSeq(path, "/") {
			if part == "" {
				return invalid()
			}
			parts = append(parts, part)
		}
	}

	r.FileID = u.Host
	if fileID, ext, found := strings.Cut(r.FileID, "."); found {
		if ext == "" || len(ext) > 255 || ext == "." || ext == ".." || strings.ContainsFunc(ext, func(c rune) bool {
			return !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("._-+", c))
		}) {
			return invalid()
		}
		r.FileID, r.Ext = fileID, ext
	}
	if !id.ValidTypeID(r.FileID, "file") || len(parts) > 1 {
		return invalid()
	}
	if len(parts) == 1 {
		r.Name, err = url.PathUnescape(parts[0])
		if err != nil || len(r.Name) > 255 || r.Name == "." || r.Name == ".." || !utf8.ValidString(r.Name) || strings.ContainsAny(r.Name, "/\\") || strings.ContainsFunc(r.Name, control) {
			return invalid()
		}
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return invalid()
	}
	for k, values := range q {
		if !utf8.ValidString(k) || strings.ContainsFunc(k, control) {
			return invalid()
		}
		for _, v := range values {
			if !utf8.ValidString(v) || strings.ContainsFunc(v, control) {
				return invalid()
			}
		}
	}
	r.RawQuery = u.RawQuery
	return r, nil
}

func control(r rune) bool { return r < 32 || r == 127 }

// FilePath retains descriptive information for the /files route.
func (r Reference) FilePath() string {
	return strings.TrimPrefix(r.String(), "media://")
}
