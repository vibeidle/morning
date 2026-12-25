package model

import (
	"database/sql"
	"database/sql/driver"
	"fmt"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

// SearchGrams stores deduplicated lowercased 2-rune Unicode bigrams for zero-extension
// PostgreSQL GIN pre-filtering. On PostgreSQL it maps to TEXT[]; on SQLite it maps to TEXT
// and stays empty.
type SearchGrams []string

var (
	_ sql.Scanner   = (*SearchGrams)(nil)
	_ driver.Valuer = SearchGrams(nil)
)

// ExtractSearchGrams splits lowercased UTF-8 text into deduplicated 2-rune Unicode windows.
// It uses purely mechanical rune windowing with no language dictionary or domain semantics.
func ExtractSearchGrams(s string) SearchGrams {
	s = strings.ToLower(strings.ToValidUTF8(s, ""))
	if s == "" {
		return nil
	}
	runes := []rune(s)
	if len(runes) < 2 {
		return nil
	}
	capHint := min(len(runes)-1, 256)
	seen := make(map[string]struct{}, capHint)
	grams := make([]string, 0, capHint)
	var pair [2]rune
	for i := range len(runes) - 1 {
		r0, r1 := runes[i], runes[i+1]
		if r0 == 0 || r1 == 0 {
			continue
		}
		pair[0], pair[1] = r0, r1
		g := string(pair[:])
		if _, exists := seen[g]; exists {
			continue
		}
		seen[g] = struct{}{}
		grams = append(grams, g)
	}
	if len(grams) == 0 {
		return nil
	}
	return SearchGrams(grams)
}

// GormDataType declares the logical fallback type.
func (SearchGrams) GormDataType() string { return "text" }

// GormDBDataType maps PostgreSQL to native TEXT[] and SQLite to TEXT.
func (SearchGrams) GormDBDataType(db *gorm.DB, _ *schema.Field) string {
	if db != nil && db.Dialector != nil && db.Dialector.Name() == "postgres" {
		return "TEXT[]"
	}
	return "TEXT"
}

// Value encodes g as a PostgreSQL text[] literal ({} or {"ab","cd"}), safe for both
// simple and extended query protocols as well as SQLite TEXT storage.
func (g SearchGrams) Value() (driver.Value, error) {
	if len(g) == 0 {
		return "{}", nil
	}
	var b strings.Builder
	b.Grow(len(g)*8 + 2)
	b.WriteByte('{')
	for i, item := range g {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteByte('"')
		for j := range len(item) {
			switch item[j] {
			case '\\', '"':
				b.WriteByte('\\')
				b.WriteByte(item[j])
			default:
				b.WriteByte(item[j])
			}
		}
		b.WriteByte('"')
	}
	b.WriteByte('}')
	return b.String(), nil
}

// Scan decodes a PostgreSQL text[] literal or empty SQLite TEXT value into g.
func (g *SearchGrams) Scan(src any) error {
	*g = nil
	var raw string
	switch v := src.(type) {
	case nil:
		return nil
	case string:
		raw = v
	case []byte:
		raw = string(v)
	default:
		return fmt.Errorf("workflow: unsupported SearchGrams scan type %T", src)
	}
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "{}" {
		return nil
	}
	if len(raw) < 2 || raw[0] != '{' || raw[len(raw)-1] != '}' {
		return fmt.Errorf("workflow: invalid SearchGrams array literal")
	}
	inner := raw[1 : len(raw)-1]
	var out []string
	for i := 0; i < len(inner); {
		if inner[i] == '"' {
			i++
			var elem strings.Builder
			closed := false
			for i < len(inner) {
				if inner[i] == '\\' && i+1 < len(inner) {
					elem.WriteByte(inner[i+1])
					i += 2
					continue
				}
				if inner[i] == '"' {
					i++
					closed = true
					break
				}
				elem.WriteByte(inner[i])
				i++
			}
			if !closed {
				return fmt.Errorf("workflow: unterminated SearchGrams element")
			}
			out = append(out, elem.String())
			if i < len(inner) {
				if inner[i] != ',' {
					return fmt.Errorf("workflow: expected comma in SearchGrams array")
				}
				i++
			}
		} else {
			start := i
			for i < len(inner) && inner[i] != ',' {
				i++
			}
			out = append(out, inner[start:i])
			if i < len(inner) {
				i++
			}
		}
	}
	*g = SearchGrams(out)
	return nil
}
