package table

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"math"
	"math/big"
	"regexp"
	"strconv"
	"strings"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

const fixedInstant = "2006-01-02T15:04:05.000000000Z"

var timedSyntax = regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d{1,9})?(Z|[+-]([01]\d|2[0-3]):[0-5]\d)$`)

func validZone(name string) bool {
	if name == "" || name == "Local" {
		return false
	}
	_, err := time.LoadLocation(name)
	return err == nil
}

func exactDecimals(raw jsontext.Value) (jsontext.Value, bool) {
	if raw.Kind() != '0' {
		return nil, false
	}
	value, err := sqltype.ParseJSON(raw)
	if err != nil {
		return nil, false
	}
	token := value.Bytes()
	num, err := strconv.ParseFloat(string(token), 64)
	if err != nil || num < 0 || math.Trunc(num) != num {
		return nil, false
	}
	rat, ok := new(big.Rat).SetString(string(token))
	return token, ok && rat.IsInt() && rat.Cmp(new(big.Rat).SetFloat64(num)) == 0
}

func number(raw jsontext.Value, integer bool) (jsontext.Value, bool) {
	decimal := string(bytes.TrimSpace(raw))
	if text, ok := stringOf(raw); ok {
		decimal = text
	}
	if decimal == "" || strings.TrimSpace(decimal) != decimal || jsontext.Value(decimal).Kind() != '0' {
		return nil, false
	}
	value, err := strconv.ParseFloat(decimal, 64)
	if err != nil || math.IsNaN(value) || math.IsInf(value, 0) || math.Trunc(value) == value && math.Abs(value) > 9007199254740991 || integer && math.Trunc(value) != value {
		return nil, false
	}
	if value == 0 {
		value = 0
	}
	short := strconv.FormatFloat(value, 'g', -1, 64)
	original, err := sqltype.ParseJSON([]byte(decimal))
	if err != nil {
		return nil, false
	}
	readback, err := sqltype.ParseJSON([]byte(short))
	if err != nil || !bytes.Equal(original.Bytes(), readback.Bytes()) {
		return nil, false
	}
	return jsontext.Value(short), true
}

func (s *Snapshot) dateValue(f *field, text string, at jsontext.Pointer) (jsontext.Value, error) {
	if !f.Config.WithTime {
		if _, err := time.Parse(time.DateOnly, text); err == nil {
			return json.Marshal(text)
		}
	} else if timedSyntax.MatchString(text) {
		if stamp, err := time.Parse(time.RFC3339Nano, text); err == nil {
			const maxOffset = 23*time.Hour + 59*time.Minute
			utc := stamp.UTC()
			if utc.Add(-maxOffset).Year() < 0 || utc.Add(maxOffset).Year() > 9999 {
				return nil, s.failure(f, "out_of_range", "Expected an instant representable at every RFC3339 offset", at)
			}
			return json.Marshal(utc.Format(fixedInstant))
		}
	}
	return nil, s.failure(f, "invalid_date", "Expected a real ISO date or RFC3339 with an offset", at)
}

// Cell admits a supplied writable cell into the same canonical representation as a persisted cell.
func (s *Snapshot) Cell(ref string, raw jsontext.Value, targets Targets, at jsontext.Pointer) (jsontext.Value, error) {
	f, err := s.resolve(ref, at)
	if err != nil {
		return nil, err
	}
	return s.canonicalCell(f, raw, targets, at, false)
}

func (s *Snapshot) ObservedCell(ref string, raw jsontext.Value, targets Targets, at jsontext.Pointer) (jsontext.Value, error) {
	f, err := s.resolve(ref, at)
	if err != nil {
		return nil, err
	}
	return s.canonicalCell(f, raw, targets, at, true)
}

func (s *Snapshot) canonicalCell(f *field, raw jsontext.Value, targets Targets, at jsontext.Pointer, observed bool) (jsontext.Value, error) {
	value, err := s.cell(f, raw, targets, at, observed)
	if err != nil {
		return nil, err
	}
	canonical, err := sqltype.ParseJSON(value)
	if err != nil {
		return nil, err
	}
	return canonical.Bytes(), nil
}

func (s *Snapshot) cell(f *field, raw jsontext.Value, targets Targets, at jsontext.Pointer, observed bool) (jsontext.Value, error) {
	if f.rule.audit && !observed {
		return nil, s.failure(f, "read_only_field", "Audit fields come from host metadata", at)
	}
	if !raw.IsValid() {
		return nil, s.failure(f, "invalid_json", "Expected one complete JSON value with unique keys and valid Unicode", at)
	}
	if raw.Kind() == 'n' {
		return jsontext.Value("null"), nil
	}
	if f.multiple() {
		var list []jsontext.Value
		if raw.Kind() != '[' || json.Unmarshal(raw, &list) != nil {
			return nil, s.failure(f, "invalid_value", "Expected an array", at)
		}
		maxLen := MaxMembers
		limitMsg := "Typed list exceeds the member limit"
		if f.Kind == "attachment" {
			maxLen = MaxAttachmentPerCell
			limitMsg = "Attachment list exceeds the member limit"
		}
		if len(list) > maxLen {
			d := exceeded(at, "cell", "elements", limitMsg, len(list), maxLen)
			d.FieldID, d.TableID = f.ID, s.id
			return nil, d
		}
		seen := map[string]bool{}
		var resolved map[string]jsontext.Value
		if f.rule.strong || f.Kind == "identity" || f.Kind == "attachment" {
			resolved = map[string]jsontext.Value{}
		}
		values := make([]jsontext.Value, 0, len(list))
		for i, item := range list {
			pos := at.AppendToken(strconv.Itoa(i))
			if item.Kind() == 'n' {
				return nil, s.failure(f, "invalid_value", "Array elements cannot be null", pos)
			}
			var value jsontext.Value
			if cached, ok := resolved[string(item)]; ok {
				value = cached
			} else {
				var err error
				value, err = s.scalar(f, item, targets, pos, observed)
				if err != nil {
					return nil, err
				}
				if resolved != nil {
					resolved[string(item)] = value
				}
			}
			key := string(value)
			if f.rule.options {
				if seen[key] {
					return nil, s.failure(f, "duplicate_value", "Select an option only once", pos)
				}
				seen[key] = true
			} else if f.Kind == "attachment" {
				if seen[key] {
					continue
				}
				seen[key] = true
			}
			values = append(values, value)
		}
		return json.Marshal(values)
	}
	return s.scalar(f, raw, targets, at, observed)
}

func (s *Snapshot) scalar(f *field, raw jsontext.Value, targets Targets, at jsontext.Pointer, observed bool) (jsontext.Value, error) {
	if observed {
		text, _ := stringOf(raw)
		switch f.Kind {
		case "select", "multiSelect":
			if base.WorkspaceOptionID(text).Validate() == nil {
				return json.Marshal(text)
			}
		case "file":
			if target, e := parseNode(raw, false, at); e == nil && target.Ref != nil {
				return json.Marshal(target.Ref.NodeID)
			}
		case "relation":
			if base.WorkspaceRowID(text).Validate() == nil {
				return json.Marshal(text)
			}
			if parts, ok := NativeReferenceParts("row-ref", text); ok && parts[0] == string(f.Config.Table) {
				return json.Marshal(parts[2])
			}
		case "identity":
			if canonical, _, err := uri.NormalizeIdentityURI(text); err == nil {
				return json.Marshal(canonical)
			}
		case "message":
			if ref, err := uri.ParseMessageURI(text); err == nil {
				return json.Marshal(uri.FormatMessageURI(ref.ChannelID, ref.SessionID, ref.MessageID))
			}
		case "session":
			if ref, err := uri.ParseSessionURI(text); err == nil {
				return json.Marshal(uri.FormatSessionURI(ref.ChannelID, ref.SessionID))
			}
		case "attachment":
			if id, ok := parseAttachmentFileID(text); ok {
				return json.Marshal(id)
			}
		case "createdAt", "updatedAt":
			stamp, err := time.Parse(time.RFC3339Nano, text)
			if err != nil {
				return nil, s.failure(f, "invalid_date", "Expected an observed instant", at)
			}
			return json.Marshal(stamp.UTC().Format(fixedInstant))
		case "createdBy", "updatedBy":
			if raw.Kind() != '"' {
				return nil, s.failure(f, "invalid_value", "Expected a principal", at)
			}
			return json.Marshal(text)
		}
	}
	switch f.Kind {
	case "number":
		if v, ok := number(raw, f.Config.Format == "integer"); ok {
			return v, nil
		}
		return nil, s.failure(f, "invalid_number", "Expected an exact finite number", at)
	case "checkbox":
		if raw.Kind() == 't' {
			return jsontext.Value("true"), nil
		}
		if raw.Kind() == 'f' {
			return jsontext.Value("false"), nil
		}
		return nil, s.failure(f, "invalid_value", "Expected true or false", at)
	case "text", "url":
		text, ok := stringOf(raw)
		if !ok {
			return nil, s.failure(f, "invalid_value", "Expected text", at)
		}
		if strings.ContainsRune(text, 0) {
			return nil, s.failure(f, "invalid_value", "Text cannot contain U+0000", at)
		}
		if len(text) > MaxRowBytes {
			d := exceeded(at, "cell", "bytes", "Text exceeds the cell byte limit", len(text), MaxRowBytes)
			d.FieldID, d.TableID = f.ID, s.id
			return nil, d
		}
		return json.Marshal(text)
	case "date":
		text, _ := stringOf(raw)
		return s.dateValue(f, text, at)
	case "select", "multiSelect":
		text, ok := stringOf(raw)
		if !ok {
			return nil, s.failure(f, "invalid_value", "Expected an option name or ID", at)
		}
		name, valid := cleanName(text)
		if i, ok := f.options[name]; valid && ok {
			return json.Marshal(f.Config.Options[i].ID)
		}
		d := s.failure(f, "unknown_option", "Choose an option from this field", at)
		d.ValidOptions = []string{}
		size := 0
		for _, option := range f.Config.Options {
			if len(d.ValidOptions) >= 32 || size+len(option.Name) > 4096 {
				break
			}
			d.ValidOptions = append(d.ValidOptions, option.Name)
			size += len(option.Name)
		}
		d.OptionsPage = optionsPage(0, len(d.ValidOptions), len(f.Config.Options))
		if !d.OptionsPage.Complete {
			d.Hint = "Read the full field definition using the table ID, field ID and definitionETag"
		}
		return nil, d
	default:
		ref, err := f.reference(raw, targets, at)
		if err != nil {
			if d, ok := errors.AsType[*model.TableDiagnostic](err); ok && d.FieldID == "" {
				d.FieldID, d.TableID, d.DefinitionETag = f.ID, s.id, s.etag
			}
			return nil, err
		}
		return json.Marshal(ref)
	}
}

// CheckClear checks a clear operation before applying it. ValidateRow enforces required fields on the final row.
func (s *Snapshot) CheckClear(ref string, at jsontext.Pointer) error {
	f, err := s.resolve(ref, at)
	if err != nil {
		return err
	}
	if f.rule.audit {
		return s.failure(f, "read_only_field", "Audit fields cannot be cleared", at)
	}
	return nil
}

// ValidateRow returns the complete canonical storage object, keyed solely by stable field IDs.
func (s *Snapshot) ValidateRow(raw jsontext.Value, targets Targets, at jsontext.Pointer) (sqltype.JSON, error) {
	if raw.Kind() != '{' {
		return sqltype.JSON{}, diagnostic("invalid_value", "Expected an object", at)
	}
	dec := jsontext.NewDecoder(bytes.NewReader(raw))
	if _, err := dec.ReadToken(); err != nil {
		return sqltype.JSON{}, inputError(err, at, "invalid_value")
	}
	values := map[base.WorkspaceFieldID]jsontext.Value{}
	for dec.PeekKind() != '}' {
		name, err := dec.ReadToken()
		if err != nil {
			return sqltype.JSON{}, inputError(err, at, "invalid_value")
		}
		pos := at.AppendToken(name.String())
		f, err := s.resolve(name.String(), pos)
		if err != nil {
			return sqltype.JSON{}, err
		}
		if _, ok := values[f.ID]; ok {
			return sqltype.JSON{}, s.failure(f, "duplicate_field", "Supply each field only once", pos)
		}
		input, err := dec.ReadValue()
		if err != nil {
			return sqltype.JSON{}, inputError(err, at, "invalid_value")
		}
		values[f.ID], err = s.cell(f, input, targets, pos, false)
		if err != nil {
			return sqltype.JSON{}, err
		}
	}
	if _, err := dec.ReadToken(); err != nil {
		return sqltype.JSON{}, inputError(err, at, "invalid_value")
	}
	if _, err := dec.ReadToken(); !errors.Is(err, io.EOF) {
		return sqltype.JSON{}, diagnostic("invalid_json", "Expected exactly one complete object", at)
	}
	return FinalValues(values, at)
}

// FinalValues checks the complete merged row after each supplied cell passed admission.
func FinalValues(values map[base.WorkspaceFieldID]jsontext.Value, at jsontext.Pointer) (sqltype.JSON, error) {
	stored, err := sqltype.EncodeJSON(values)
	if err != nil {
		return sqltype.JSON{}, err
	}
	if size := len(stored.Bytes()); size > MaxRowBytes {
		return sqltype.JSON{}, exceeded(at, "row", "bytes", "Canonical row exceeds the byte limit", size, MaxRowBytes)
	}
	return stored, nil
}

// ExtendOptions admits new names from a single supplied cell, in array order. It never treats an ID as a new name.
func (s *Snapshot) ExtendOptions(ref string, raw jsontext.Value, etag string, at jsontext.Pointer) (*Snapshot, []model.WorkspaceCreatedOption, error) {
	f, err := s.resolve(ref, at)
	if err != nil {
		return nil, nil, err
	}
	if !f.rule.options || raw.Kind() == 'n' {
		return s, nil, nil
	}
	inputs := []jsontext.Value{raw}
	if f.multiple() {
		if raw.Kind() != '[' || json.Unmarshal(raw, &inputs) != nil {
			return s, nil, nil
		}
		if len(inputs) > MaxMembers {
			return nil, nil, exceeded(at, "cell", "elements", "Typed list exceeds the member limit", len(inputs), MaxMembers)
		}
	}
	names := map[string]bool{}
	var added []model.WorkspaceCreatedOption
	for _, input := range inputs {
		text, ok := stringOf(input)
		name, valid := cleanName(text)
		if !ok || !valid || base.WorkspaceOptionID(name).Validate() == nil {
			continue
		}
		if _, exists := f.options[name]; exists || names[name] {
			continue
		}
		names[name] = true
		added = append(added, model.WorkspaceCreatedOption{FieldID: f.ID, ID: base.NewWorkspaceOptionID(), Name: name, Color: "default"})
	}
	if len(added) == 0 {
		return s, nil, nil
	}
	d := s.Definition()
	dictionary := &d.Fields[s.byRef[string(f.ID)]].Config
	for _, option := range added {
		dictionary.Options = append(dictionary.Options, model.TableOption{ID: option.ID, Name: option.Name, Color: option.Color})
	}
	encoded, err := json.Marshal(d)
	if err != nil {
		return nil, nil, err
	}
	next, err := Open(s.id, etag, encoded)
	return next, added, err
}
