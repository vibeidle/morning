package table

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strconv"

	"github.com/vibeidle/morning/internal/morning/model"
)

// OutputSchema derives a sparse name-keyed proposal and its field identities from this snapshot.
func (s *Snapshot) OutputSchema(refs []string, ifDefinitionETag string, createOptions bool) (model.TableOutputSchema, error) {
	if ifDefinitionETag != "" && ifDefinitionETag != s.etag {
		d := diagnostic("etag_conflict", "Read the current definition before deriving a schema", "/ifDefinitionETag")
		d.TableID, d.DefinitionETag = s.id, s.etag
		return model.TableOutputSchema{}, d
	}
	if refs == nil {
		return model.TableOutputSchema{}, diagnostic("invalid_value", "Explicitly select fields", "/fields")
	}
	ids, err := s.selectIDs(refs, "/fields", nil)
	if err != nil {
		return model.TableOutputSchema{}, err
	}
	properties := make(map[string]any, len(ids))
	fields := make([]model.TableOutputField, len(ids))
	for i, id := range ids {
		f := &s.fields[s.byRef[string(id)]]
		if f.rule.audit {
			return model.TableOutputSchema{}, s.failure(f, "read_only_field", "Select only writable fields", jsontext.Pointer("/fields").AppendToken(strconv.Itoa(i)))
		}
		properties[f.Name] = f.output(createOptions)
		fields[i] = model.TableOutputField{Name: f.Name, FieldID: id}
	}
	raw, err := json.Marshal(map[string]any{"type": "object", "additionalProperties": false, "properties": properties}, json.Deterministic(true))
	if err != nil {
		return model.TableOutputSchema{}, err
	}
	return model.TableOutputSchema{TableID: s.id, DefinitionETag: s.etag, Fields: fields, Schema: raw}, nil
}

func (f field) output(open bool) map[string]any {
	value := map[string]any{"type": "string"}
	switch f.Kind {
	case "number":
		kind := "number"
		if f.Config.Format == "integer" {
			kind = "integer"
		}
		value["type"] = kind
	case "checkbox":
		value["type"] = "boolean"
	case "date":
		format := "date"
		if f.Config.WithTime {
			format = "date-time"
			value["pattern"] = timedSyntax.String()
		}
		value["format"] = format
	case "select", "multiSelect":
		if !open {
			if len(f.Config.Options) == 0 {
				value["not"] = map[string]any{}
			} else {
				names := make([]string, len(f.Config.Options))
				for i, option := range f.Config.Options {
					names[i] = option.Name
				}
				value["enum"] = names
			}
		}
	case "file", "relation":
		const scheme = "^[mM][oO][rR][nN][iI][nN][gG]://"
		prefix, format, uri := "node", "file-ref", scheme+"files/"
		if f.Kind == "file" {
			prefix, format, uri = "node", "file-ref", scheme+"files/"
		}
		if f.Kind == "relation" {
			prefix, format, uri = "row", "row-ref", scheme+"tables/"+string(f.Config.Table)+"/rows/"
		}
		pattern := "^" + prefix + "_[0-7][0-9a-hjkmnp-tv-z]{9}[ef][0-9a-hjkmnp-tv-z]{2}[89abrstv][0-9a-hjkmnp-tv-z]{12}$"
		value["anyOf"] = []any{map[string]string{"pattern": pattern}, map[string]string{"pattern": uri, "format": format}}
	case "identity":
		value["format"] = "identity-ref"
	case "message":
		value["format"] = "message-ref"
	case "session":
		value["format"] = "session-ref"
	case "attachment":
		pattern := "^file_[0-7][0-9a-hjkmnp-tv-z]{9}[ef][0-9a-hjkmnp-tv-z]{2}[89abrstv][0-9a-hjkmnp-tv-z]{12}$"
		value["anyOf"] = []any{
			map[string]string{"pattern": pattern},
			map[string]string{"pattern": "^[mM][eE][dD][iI][aA]://"},
		}
	}
	if f.multiple() {
		value = map[string]any{"type": "array", "items": value}
		if f.rule.options {
			value["uniqueItems"] = true
		}
		if f.Kind == "attachment" {
			value["maxItems"] = MaxAttachmentPerCell
		}
	}
	value = map[string]any{"anyOf": []any{value, map[string]string{"type": "null"}}}
	value["title"], value["description"] = f.Name, f.Description
	return value
}
