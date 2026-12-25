package sqltype

import (
	"bytes"
	"database/sql"
	"database/sql/driver"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"strings"
	"unicode/utf8"

	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

// StringList is a string list supporting direct indexing, iteration, and append, stored as a JSON array.
// Nil, empty lists, SQL NULL, and JSON null all mean an empty list; writes normalize to [].
type StringList []string

var (
	_ sql.Scanner   = (*StringList)(nil)
	_ driver.Valuer = StringList(nil)
)

// Value returns JSON text compatible with PostgreSQL's simple protocol, rejecting strings not supported by both databases.
func (l StringList) Value() (driver.Value, error) {
	for _, v := range l {
		if !utf8.ValidString(v) || strings.ContainsRune(v, 0) {
			return nil, invalid("invalid string list element")
		}
	}
	data, err := json.Marshal([]string(l))
	if err != nil {
		return nil, err
	}
	return string(data), nil
}

// Scan accepts SQL NULL, string, or []byte; it clears on failure and successful results never share driver buffers.
// A JSON null represents a nil list. A null element inside a list is invalid.
func (l *StringList) Scan(src any) error {
	*l = nil
	var data []byte
	switch v := src.(type) {
	case nil:
		return nil
	case string:
		data = []byte(v)
	case []byte:
		data = v
	default:
		return invalid("unsupported SQL string list value")
	}
	data = bytes.TrimSpace(data)
	if bytes.Equal(data, []byte("null")) {
		return nil
	}
	var values []string
	rejectNull := json.UnmarshalFromFunc(func(dec *jsontext.Decoder, dst *string) error {
		if dec.PeekKind() != '"' {
			return invalid("string list elements must be strings")
		}
		token, err := dec.ReadToken()
		if err != nil {
			return err
		}
		*dst = token.String()
		return nil
	})
	if err := json.Unmarshal(data, &values, json.WithUnmarshalers(rejectNull)); err != nil {
		return err
	}
	for _, v := range values {
		if strings.ContainsRune(v, 0) {
			return invalid("invalid string list element")
		}
	}
	*l = values
	return nil
}

// GormDataType declares the JSON logical type; fields may explicitly use type:json.
func (StringList) GormDataType() string { return "json" }

// GormDBDataType shares JSON's dialect mapping: SQLite TEXT and PostgreSQL JSONB.
func (StringList) GormDBDataType(db *gorm.DB, field *schema.Field) string {
	return (JSON{}).GormDBDataType(db, field)
}
