package model

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"io"
	"slices"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/vibeidle/morning/pkg/errors"
)

const (
	// MaxFilterBytes is the maximum decoded JSON byte length of a session.list filter, including whitespace.
	MaxFilterBytes = 4096
	// MaxFilterDepth counts containers: the root object is 1, each nested object or array adds 1, and scalars add no depth.
	MaxFilterDepth = 4
)

// NormalizeFilter validates a session.list filter and returns canonical JSON:
// object keys sorted, array order preserved, number text preserved, and no whitespace. Callers handle omission and empty objects.
func NormalizeFilter(raw []byte) (string, error) {
	if len(raw) > MaxFilterBytes {
		return "", filterError("Filter exceeds 4096 bytes.")
	}
	decoder := jsontext.NewDecoder(bytes.NewReader(raw))
	if decoder.PeekKind() != '{' {
		return "", filterError("Filter must be a JSON object.")
	}
	canonical, err := normalizeFilterValue(decoder, 1)
	if err != nil {
		return "", err
	}
	if _, err := decoder.ReadToken(); err != io.EOF {
		return "", filterError("Filter must contain a single JSON value.")
	}
	if len(canonical) > MaxFilterBytes {
		return "", filterError("Filter exceeds 4096 bytes.")
	}
	return canonical, nil
}

// FilterHash returns the lowercase hexadecimal SHA-256 digest of a canonical filter.
func FilterHash(raw []byte) (string, error) {
	canonical, err := NormalizeFilter(raw)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(canonical))
	return hex.EncodeToString(sum[:]), nil
}

// FilterHash returns this query's filter digest; an omitted filter and an empty object have the same digest.
func (q PageQuery) FilterHash() (string, error) {
	if len(q.Filter) == 0 {
		return FilterHash([]byte(`{}`))
	}
	return FilterHash(q.Filter)
}

func normalizeFilterValue(decoder *jsontext.Decoder, depth int) (string, error) {
	switch decoder.PeekKind() {
	case '{':
		if depth > MaxFilterDepth {
			return "", filterError("Filter exceeds 4 container levels.")
		}
		if _, err := decoder.ReadToken(); err != nil {
			return "", filterError("Invalid filter JSON.")
		}
		members := make(map[string]string)
		keys := make([]string, 0, 4)
		for decoder.PeekKind() != '}' {
			token, err := decoder.ReadToken()
			if err != nil {
				return "", filterError("Invalid filter JSON.")
			}
			name := token.String()
			if _, exists := members[name]; exists {
				return "", filterError("Filter contains duplicate object keys.")
			}
			value, err := normalizeFilterValue(decoder, depth+1)
			if err != nil {
				return "", err
			}
			members[name] = value
			keys = append(keys, name)
		}
		if _, err := decoder.ReadToken(); err != nil {
			return "", filterError("Invalid filter JSON.")
		}
		slices.Sort(keys)
		var builder strings.Builder
		builder.WriteByte('{')
		for index, key := range keys {
			if index > 0 {
				builder.WriteByte(',')
			}
			quoted, err := json.Marshal(key)
			if err != nil {
				return "", filterError("Invalid filter JSON.")
			}
			builder.Write(quoted)
			builder.WriteByte(':')
			builder.WriteString(members[key])
		}
		builder.WriteByte('}')
		return builder.String(), nil
	case '[':
		if depth > MaxFilterDepth {
			return "", filterError("Filter exceeds 4 container levels.")
		}
		if _, err := decoder.ReadToken(); err != nil {
			return "", filterError("Invalid filter JSON.")
		}
		var builder strings.Builder
		builder.WriteByte('[')
		for index := 0; decoder.PeekKind() != ']'; index++ {
			value, err := normalizeFilterValue(decoder, depth+1)
			if err != nil {
				return "", err
			}
			if index > 0 {
				builder.WriteByte(',')
			}
			builder.WriteString(value)
		}
		if _, err := decoder.ReadToken(); err != nil {
			return "", filterError("Invalid filter JSON.")
		}
		builder.WriteByte(']')
		return builder.String(), nil
	case '"':
		token, err := decoder.ReadToken()
		if err != nil {
			return "", filterError("Invalid filter JSON.")
		}
		quoted, err := json.Marshal(token.String())
		if err != nil {
			return "", filterError("Invalid filter JSON.")
		}
		return string(quoted), nil
	default:
		token, err := decoder.ReadToken()
		if err != nil {
			return "", filterError("Invalid filter JSON.")
		}
		return token.String(), nil
	}
}

func filterError(message string) error {
	return errors.ErrInvalidArgument.New(message)
}

// ValidateSessionFilter checks filter bounds and explicit support for reserved association keys.
// schema is the compiled session.list input schema; ordinary schema validation follows this check.
func ValidateSessionFilter(schema *jsonschema.Schema, raw jsontext.Value) error {
	if _, err := NormalizeFilter(raw); err != nil {
		return err
	}
	var fields map[string]jsontext.Value
	if err := json.Unmarshal(raw, &fields); err != nil {
		return filterError("Invalid filter JSON.")
	}
	for _, key := range []string{"groupID", "contactID"} {
		value, present := fields[key]
		if !present {
			continue
		}
		declared := schema.Properties["filter"]
		if declared == nil || declared.Properties[key] == nil {
			return errors.ErrInvalidArgument.Newf("Unsupported session association filter: %s is not declared by this source.", key)
		}
		var id string
		if value.Kind() != '"' || json.Unmarshal(value, &id) != nil || id == "" {
			return errors.ErrInvalidArgument.Newf("Session association filter %s must be a nonempty string.", key)
		}
	}
	return nil
}
