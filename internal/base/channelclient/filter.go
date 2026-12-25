package channelclient

import (
	"encoding/json/jsontext"

	"github.com/santhosh-tekuri/jsonschema/v6"

	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
)

const (
	// MaxFilterBytes is the decoded JSON byte limit for a session.list filter, including whitespace.
	MaxFilterBytes = channelmodel.MaxFilterBytes
	// MaxFilterDepth counts containers: the root object is 1, each object or array adds 1, and scalars add nothing.
	MaxFilterDepth = channelmodel.MaxFilterDepth
)

// NormalizeFilter validates a session.list filter and returns canonical JSON:
// object keys sorted, array order preserved, number text preserved, and no whitespace. The caller handles omission and empty objects.
func NormalizeFilter(raw []byte) (string, error) {
	return channelmodel.NormalizeFilter(raw)
}

// FilterHash returns the lowercase hexadecimal SHA-256 digest of a canonical filter.
func FilterHash(raw []byte) (string, error) {
	return channelmodel.FilterHash(raw)
}

// SessionFilter retains validated source input. Its zero value omits the filter.
type SessionFilter struct {
	raw      string
	nonempty bool
}

// ParseSessionFilter checks the original bytes before transport compacts the JSON.
func ParseSessionFilter(raw string) (SessionFilter, error) {
	if raw == "" {
		return SessionFilter{}, nil
	}
	canonical, err := NormalizeFilter([]byte(raw))
	if err != nil {
		return SessionFilter{}, err
	}
	return SessionFilter{raw: raw, nonempty: canonical != "{}"}, nil
}

// Empty reports whether the source filter is omitted or an empty object.
func (filter SessionFilter) Empty() bool { return !filter.nonempty }

// ValidateSessionAssociations checks reserved association keys against the current session.list declaration.
func ValidateSessionAssociations(schema *jsonschema.Schema, raw jsontext.Value) error {
	return channelmodel.ValidateSessionFilter(schema, raw)
}
