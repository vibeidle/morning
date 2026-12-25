package sqltype

import (
	"bytes"
	"database/sql"
	"database/sql/driver"
	jsonv1 "encoding/json"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	stderrors "errors"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"gorm.io/gorm"
	"gorm.io/gorm/schema"

	"github.com/vibeidle/morning/pkg/errors"
)

// JSON stores JSON values supported by both SQLite TEXT and PostgreSQL JSONB.
// Its zero value means SQL NULL; JSON null, {}, and [] are distinct non-SQL-NULL values.
// Content is normalized by value without preserving duplicate keys, key order, number spelling, or original whitespace; it is not for verbatim signed content.
// Use it in internal and persistence models; external protocols convert through Bytes or Decode into their own DTOs.
type JSON struct{ data []byte }

var (
	_ sql.Scanner   = (*JSON)(nil)
	_ driver.Valuer = JSON{}
)

// ErrSQLNull indicates Decode on SQL NULL; callers can check IsSQLNull first.
var ErrSQLNull = errors.Define("sqltype.sql_null", errors.InvalidArgument, "Cannot decode SQL NULL as a JSON value", "Check IsSQLNull before Decode; SQL NULL and JSON null are different values.")

// Retain the approved v1 empty-collection and duplicate-key semantics while using v2's standard extension to preserve decimal numbers.
// These compatibility options are intentional; do not follow v2 defaults that change nil slices/maps into []/{}.
var numberUnmarshalers = json.UnmarshalFromFunc(func(dec *jsontext.Decoder, dst *any) error {
	if dec.PeekKind() == '0' {
		value, err := dec.ReadValue()
		if err != nil {
			return err
		}
		*dst = jsonv1.Number(string(value))
		return nil
	}
	return stderrors.ErrUnsupported
})

// ParseJSON validates and copies JSON. The last duplicate key wins; unpaired surrogates become U+FFFD through the standard library.
// It rejects invalid UTF-8, U+0000, and nonzero numbers outside PostgreSQL numeric's range without converting through float64.
func ParseJSON(data []byte) (JSON, error) {
	encoded, err := canonicalJSON(data, true)
	return JSON{data: encoded}, err
}

// CanonicalJSON normalizes JSON for semantic identity without admitting it to SQL storage.
func CanonicalJSON(data []byte) ([]byte, error) { return canonicalJSON(data, false) }

func canonicalJSON(data []byte, storage bool) ([]byte, error) {
	if !utf8.Valid(data) {
		return nil, invalid("invalid UTF-8")
	}
	var value any
	if err := json.Unmarshal(data, &value, jsonv1.DefaultOptionsV1(), json.WithUnmarshalers(numberUnmarshalers)); err != nil {
		return nil, errors.ErrInvalidArgument.Wrap(err, "sqltype: invalid JSON")
	}
	value, err := normalize(value, storage)
	if err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(value, jsonv1.DefaultOptionsV1())
	if err != nil {
		return nil, errors.ErrInvalidArgument.Wrap(err, "sqltype: encode JSON")
	}
	return encoded, nil
}

// EncodeJSON encodes Go values and validates the common value range. Nil and nil maps/slices encode as JSON null.
func EncodeJSON(value any) (JSON, error) {
	data, err := json.Marshal(value, jsonv1.DefaultOptionsV1())
	if err != nil {
		return JSON{}, errors.ErrInvalidArgument.Wrap(err, "sqltype: encode JSON")
	}
	return ParseJSON(data)
}

// Decode decodes into a fresh T, preventing old data from remaining in reused maps, slices, or structs.
// Numbers inside any in T use encoding/json.Number; SQL NULL returns ErrSQLNull.
func (j JSON) Decode[T any]() (T, error) {
	var value T
	if j.IsSQLNull() {
		return value, ErrSQLNull
	}
	err := json.Unmarshal(j.data, &value, jsonv1.DefaultOptionsV1(), json.WithUnmarshalers(numberUnmarshalers))
	if err != nil {
		var zero T
		return zero, errors.ErrInvalidArgument.Wrap(err, "sqltype: decode JSON")
	}
	return value, nil
}

// IsSQLNull checks for SQL NULL, not JSON null.
func (j JSON) IsSQLNull() bool { return j.data == nil }

// Bytes returns a copy of the content; SQL NULL returns nil.
func (j JSON) Bytes() []byte { return bytes.Clone(j.data) }

// Value returns nil for SQL NULL and string for other JSON, supporting PostgreSQL's simple protocol.
// JSON can only come from validated construction/Scan, so Value never discovers invalid JSON late.
// This method performs no I/O, does not modify the receiver, and never converts JSON null or empty collections to SQL NULL.
func (j JSON) Value() (driver.Value, error) {
	if j.IsSQLNull() {
		return nil, nil
	}
	return string(j.data), nil
}

// Scan accepts nil, string, and []byte; nil means SQL NULL. Empty strings or bytes are not valid JSON.
// Each scan resets first and assigns only after successful parsing, so failures retain no previous value; []byte never shares driver buffers.
// JSON text null stays non-SQL-NULL. Other source types return errors without implicit conversion or silent omission.
func (j *JSON) Scan(value any) error {
	*j = JSON{}
	var data []byte
	switch value := value.(type) {
	case nil:
		return nil
	case string:
		data = []byte(value)
	case []byte:
		data = value
	default:
		return invalid("unsupported SQL JSON value")
	}
	parsed, err := ParseJSON(data)
	if err != nil {
		return err
	}
	*j = parsed
	return nil
}

// GormDataType returns the logical type; fields may explicitly use type:json without adding serializer:json.
func (JSON) GormDataType() string { return "json" }

// GormDBDataType maps the two supported physical types. Other dialects return empty so GORM uses the logical type, without a compatibility guarantee.
func (JSON) GormDBDataType(db *gorm.DB, _ *schema.Field) string {
	switch db.Dialector.Name() {
	case "postgres":
		return "JSONB"
	case "sqlite":
		return "TEXT"
	}
	return ""
}

func invalid(message string) error {
	return errors.ErrInvalidArgument.New("sqltype: " + message)
}

func normalize(value any, storage bool) (any, error) {
	switch v := value.(type) {
	case string:
		if storage && strings.ContainsRune(v, 0) {
			return nil, invalid("JSON string contains U+0000")
		}
	case jsonv1.Number:
		return normalizeNumber(string(v), storage)
	case []any:
		for i, item := range v {
			normalized, err := normalize(item, storage)
			if err != nil {
				return nil, err
			}
			v[i] = normalized
		}
	case map[string]any:
		for key, item := range v {
			if storage && strings.ContainsRune(key, 0) {
				return nil, invalid("JSON key contains U+0000")
			}
			normalized, err := normalize(item, storage)
			if err != nil {
				return nil, err
			}
			v[key] = normalized
		}
	}
	return value, nil
}

// normalizeNumber validates PostgreSQL numeric's integer/fractional digit limits after removing trailing zeros, without expanding exponents.
// Integers of up to 20 decimal digits stay in decimal form for int64 and uint64 decoding.
func normalizeNumber(text string, storage bool) (jsonv1.Number, error) {
	negative := strings.HasPrefix(text, "-")
	text = strings.TrimPrefix(text, "-")
	mantissa, exponent := text, "0"
	if i := strings.IndexAny(text, "eE"); i >= 0 {
		mantissa, exponent = text[:i], text[i+1:]
	}
	whole, fraction, _ := strings.Cut(mantissa, ".")
	digits := strings.TrimLeft(whole+fraction, "0")
	if digits == "" {
		return "0", nil
	}
	trimmed := strings.TrimRight(digits, "0")
	shift := int64(len(digits) - len(trimmed) - len(fraction))
	exp, err := strconv.ParseInt(exponent, 10, 32)
	if err == nil {
		exp += shift
	} else {
		if storage {
			return "", invalid("JSON number exceeds PostgreSQL numeric range")
		}
		exponent = shiftExponent(exponent, shift)
		exp, err = strconv.ParseInt(exponent, 10, 32)
		if err != nil {
			if negative {
				trimmed = "-" + trimmed
			}
			return jsonv1.Number(trimmed + "e" + exponent), nil
		}
	}
	if storage && (int64(len(trimmed))+exp > 131072 || exp < -16383) {
		return "", invalid("JSON number exceeds PostgreSQL numeric range")
	}
	if exp >= 0 && int64(len(trimmed))+exp <= 20 {
		trimmed += strings.Repeat("0", int(exp))
		exp = 0
	}
	if negative {
		trimmed = "-" + trimmed
	}
	if exp != 0 {
		trimmed += "e" + strconv.FormatInt(exp, 10)
	}
	return jsonv1.Number(trimmed), nil
}

// shiftExponent adds a bounded digit offset in decimal, without expanding the value or parsing an unbounded integer.
func shiftExponent(exponent string, shift int64) string {
	digits := strings.TrimLeft(exponent, "+-0")
	negative := exponent[0] == '-'
	carry := shift
	if negative {
		carry = -carry
	}
	reversed := make([]byte, 0, len(digits)+1)
	for index := len(digits) - 1; index >= 0 || carry > 0; index-- {
		digit := carry % 10
		carry /= 10
		if index >= 0 {
			digit += int64(digits[index] - '0')
		}
		switch {
		case digit < 0:
			digit += 10
			carry--
		case digit >= 10:
			digit -= 10
			carry++
		}
		reversed = append(reversed, byte('0'+digit))
	}
	if carry < 0 {
		original, _ := strconv.ParseInt(exponent, 10, 64)
		return strconv.FormatInt(original+shift, 10)
	}
	slices.Reverse(reversed)
	digits = strings.TrimLeft(string(reversed), "0")
	if digits == "" {
		return "0"
	}
	if negative {
		return "-" + digits
	}
	return digits
}
