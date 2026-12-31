// Package table owns the field and value semantics of a Library table definition snapshot.
package table

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"path"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/currency"
	"golang.org/x/text/unicode/norm"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

const (
	MaxDefinitionBytes    = model.MaxTableDefinitionBytes
	MaxFields             = 256
	MaxRowBytes           = 256 << 10
	MaxMembers            = 4096
	MaxAttachmentPerCell  = 20
	MaxRecordPageSections = 20
)

type field struct {
	model.TableField
	rule     kindRule
	options  map[string]int
	fullText bool
}

// Snapshot owns an immutable definition. Open it once per definition version.
type Snapshot struct {
	id         base.WorkspaceNodeID
	etag       string
	definition model.TableDefinition
	fields     []field
	byRef      map[string]int
}

func (s *Snapshot) ID() base.WorkspaceNodeID { return s.id }
func (s *Snapshot) ETag() string             { return s.etag }

func diagnostic(code, message string, at jsontext.Pointer) *model.TableDiagnostic {
	return &model.TableDiagnostic{Code: code, Message: message, FieldPath: at}
}

func exceeded(at jsontext.Pointer, layer, unit, message string, actual, limit int) *model.TableDiagnostic {
	d := diagnostic("limit_exceeded", message, at)
	d.Layer, d.Unit, d.Actual, d.Limit = layer, unit, &actual, &limit
	return d
}

func hostID[ID interface {
	~string
	Validate() error
}](supplied *ID, creating bool, allocate func() ID, at jsontext.Pointer) (ID, error) {
	if creating && supplied == nil {
		return allocate(), nil
	}
	if !creating && supplied != nil && (*supplied).Validate() == nil {
		return *supplied, nil
	}
	return "", diagnostic("invalid_config", "Identities are assigned by the host", at)
}

func inputError(err error, at jsontext.Pointer, code string) *model.TableDiagnostic {
	if syntax, ok := errors.AsType[*jsontext.SyntacticError](err); ok {
		if errors.Is(err, jsontext.ErrDuplicateName) && syntax.JSONPointer.Parent() == "" && code == "invalid_value" {
			return diagnostic("duplicate_field", "Supply each field only once", at+syntax.JSONPointer)
		}
		return diagnostic("invalid_json", "Expected one complete JSON value with unique object keys and valid Unicode", at+syntax.JSONPointer)
	}
	if semantic, ok := errors.AsType[*json.SemanticError](err); ok {
		at += semantic.JSONPointer
	}
	return diagnostic(code, "Unexpected property or value type", at)
}

func closed(raw jsontext.Value, dst any, at jsontext.Pointer) error {
	if err := json.Unmarshal(raw, dst, json.RejectUnknownMembers(true)); err != nil {
		return inputError(err, at, "invalid_config")
	}
	return nil
}

func cleanName(name string) (string, bool) {
	if !utf8.ValidString(name) {
		return "", false
	}
	name = norm.NFC.String(strings.TrimSpace(name))
	return name, name != "" && strings.IndexFunc(name, unicode.IsControl) < 0
}

// ViewName applies the same identity reservation and normalization as field and option names.
func ViewName(name string, at jsontext.Pointer) (string, error) {
	name, valid := cleanName(name)
	if !valid || base.WorkspaceViewID(name).Validate() == nil {
		return "", diagnostic("invalid_config", "Expected a view name, not a view ID", at)
	}
	return name, nil
}

func cloneField(f model.TableField) model.TableField {
	f.Config.Options = slices.Clone(f.Config.Options)
	f.Config.Decimals = f.Config.Decimals.Clone()
	return f
}

func cloneRecordPage(cfg *model.RecordPageConfig) *model.RecordPageConfig {
	if cfg == nil {
		return nil
	}
	cp := *cfg
	if cfg.Sections != nil {
		cp.Sections = make([]model.RecordPageSection, len(cfg.Sections))
		for i, sec := range cfg.Sections {
			sec.FieldIDs = slices.Clone(sec.FieldIDs)
			if sec.FieldIDs == nil {
				sec.FieldIDs = []base.WorkspaceFieldID{}
			}
			if sec.ShowTitle != nil {
				sec.ShowTitle = new(*sec.ShowTitle)
			}
			if sec.ShowFieldName != nil {
				sec.ShowFieldName = new(*sec.ShowFieldName)
			}
			if sec.ShowFieldIcon != nil {
				sec.ShowFieldIcon = new(*sec.ShowFieldIcon)
			}
			cp.Sections[i] = sec
		}
	}
	if cfg.ShowBacklinks != nil {
		cp.ShowBacklinks = new(*cfg.ShowBacklinks)
	}
	if cfg.ShowPlugins != nil {
		cp.ShowPlugins = new(*cfg.ShowPlugins)
	}
	return &cp
}

func (s *Snapshot) Definition() model.TableDefinition {
	d := s.definition
	d.Fields = make([]model.TableField, len(s.fields))
	for i, field := range s.fields {
		d.Fields[i] = cloneField(field.TableField)
	}
	d.FullText, d.Indexes = slices.Clone(d.FullText), slices.Clone(d.Indexes)
	for i := range d.Indexes {
		d.Indexes[i].Fields = slices.Clone(d.Indexes[i].Fields)
	}
	d.RecordPage = cloneRecordPage(d.RecordPage)
	return d
}

type recordPageSectionInput struct {
	ID            string   `json:"id"`
	Title         string   `json:"title"`
	ShowTitle     *bool    `json:"showTitle"`
	TitleSize     string   `json:"titleSize"`
	Direction     string   `json:"direction"`
	Align         string   `json:"align"`
	Columns       int      `json:"columns"`
	LabelPosition string   `json:"labelPosition"`
	ShowFieldName *bool    `json:"showFieldName"`
	ShowFieldIcon *bool    `json:"showFieldIcon"`
	Tone          string   `json:"tone"`
	Bordered      bool     `json:"bordered"`
	Collapsed     bool     `json:"collapsed"`
	FieldIDs      []string `json:"fieldIDs"`
}

type recordPageInput struct {
	Mode             string                   `json:"mode"`
	Preset           string                   `json:"preset"`
	TitleFieldID     string                   `json:"titleFieldID"`
	TitleSize        string                   `json:"titleSize"`
	FollowViewHidden bool                     `json:"followViewHidden"`
	ShowBacklinks    *bool                    `json:"showBacklinks"`
	ShowPlugins      *bool                    `json:"showPlugins"`
	Sections         []recordPageSectionInput `json:"sections"`
}

type fieldInput struct {
	ID          *base.WorkspaceFieldID `json:"id"`
	Name        string                 `json:"name"`
	Kind        string                 `json:"kind"`
	Description string                 `json:"description"`
	Primary     bool                   `json:"primary"`
	Config      jsontext.Value         `json:"config"`
}

type legacyRecordPageFields struct {
	ShowPluginPanels *bool
	BodyFieldID      string
	HeaderFieldIDs   []string
}

type storedRecordPageInput struct {
	recordPageInput
	ShowPluginPanels *bool    `json:"showPluginPanels"`
	BodyFieldID      string   `json:"bodyFieldID"`
	HeaderFieldIDs   []string `json:"headerFieldIDs"`
}

type storedDefinitionInput struct {
	Name       *string                `json:"name"`
	Fields     []fieldInput           `json:"fields"`
	Indexes    []model.TableIndex     `json:"indexes"`
	FullText   []string               `json:"fullText"`
	RecordPage *storedRecordPageInput `json:"recordPage"`
}

type definitionInput struct {
	Name       *string            `json:"name"`
	Fields     []fieldInput       `json:"fields"`
	Indexes    []model.TableIndex `json:"indexes"`
	FullText   []string           `json:"fullText"`
	RecordPage *recordPageInput   `json:"recordPage"`
}

// Create takes a Library path and an optional raw definition. Only the host assigns identities.
func Create(tablePath string, raw jsontext.Value, nodes Nodes) (*Snapshot, error) {
	if _, invalid := model.WorkspacePath(tablePath); invalid != nil || tablePath == "/" {
		return nil, diagnostic("invalid_reference", "Expected a Library table path", "/path")
	}
	if len(raw) == 0 {
		raw = jsontext.Value(`{"fields":[{"name":"Name","kind":"text","primary":true}]}`)
	}
	return compile(base.NewWorkspaceNodeID(), "", path.Base(tablePath), raw, true, nodes)
}

// Open accepts a host-owned definition and its version, not a caller's creation input.
func Open(id base.WorkspaceNodeID, etag string, raw jsontext.Value) (*Snapshot, error) {
	if id.Validate() != nil || etag == "" {
		return nil, diagnostic("invalid_config", "Expected a table identity and definition version", "")
	}
	return compile(id, etag, "", raw, false, nil)
}

func compile(id base.WorkspaceNodeID, etag, name string, raw jsontext.Value, creating bool, nodes Nodes) (*Snapshot, error) {
	if len(raw) > MaxDefinitionBytes {
		return nil, exceeded("", "definition", "bytes", "Submitted definition exceeds the byte limit", len(raw), MaxDefinitionBytes)
	}
	if err := validSettings(raw, ""); err != nil {
		return nil, err
	}
	var in definitionInput
	var legacyRecordPage *legacyRecordPageFields
	if creating {
		if err := closed(raw, &in, ""); err != nil {
			return nil, err
		}
	} else {
		var storedIn storedDefinitionInput
		if err := closed(raw, &storedIn, ""); err != nil {
			return nil, err
		}
		in = definitionInput{
			Name:     storedIn.Name,
			Fields:   storedIn.Fields,
			Indexes:  storedIn.Indexes,
			FullText: storedIn.FullText,
		}
		if storedIn.RecordPage != nil {
			rp := storedIn.RecordPage.recordPageInput
			in.RecordPage = &rp
			if storedIn.RecordPage.ShowPluginPanels != nil || storedIn.RecordPage.BodyFieldID != "" || len(storedIn.RecordPage.HeaderFieldIDs) > 0 {
				legacyRecordPage = &legacyRecordPageFields{
					ShowPluginPanels: storedIn.RecordPage.ShowPluginPanels,
					BodyFieldID:      storedIn.RecordPage.BodyFieldID,
					HeaderFieldIDs:   storedIn.RecordPage.HeaderFieldIDs,
				}
			}
		}
	}
	if !creating && in.Name != nil {
		name = *in.Name
	}
	name, valid := cleanName(name)
	if !valid {
		return nil, diagnostic("invalid_config", "Expected a nonempty table name", "/name")
	}
	if len(in.Fields) == 0 {
		return nil, diagnostic("invalid_config", "A table requires at least one field", "/fields")
	}
	if len(in.Fields) > MaxFields {
		return nil, exceeded("/fields", "definition", "fields", "Too many fields", len(in.Fields), MaxFields)
	}
	s := &Snapshot{id: id, etag: etag, definition: model.TableDefinition{Name: name}, byRef: map[string]int{}}
	primary := false
	for i, input := range in.Fields {
		at := jsontext.Pointer("/fields").AppendToken(strconv.Itoa(i))
		name, valid := cleanName(input.Name)
		if !valid || base.WorkspaceFieldID(name).Validate() == nil {
			return nil, diagnostic("invalid_config", "Expected a field name, not a field ID", at.AppendToken("name"))
		}
		if _, ok := s.byRef[name]; ok {
			return nil, diagnostic("duplicate_field", "Field names must be unique", at.AppendToken("name"))
		}
		rule, ok := kinds[input.Kind]
		if !ok {
			return nil, diagnostic("invalid_config", "Unknown field kind", at.AppendToken("kind"))
		}
		fieldID, err := hostID(input.ID, creating, base.NewWorkspaceFieldID, at.AppendToken("id"))
		if err != nil {
			return nil, err
		}
		if _, ok := s.byRef[string(fieldID)]; ok {
			return nil, diagnostic("duplicate_field", "Field identities must be unique", at.AppendToken("id"))
		}
		f := field{ID: fieldID, Name: name, Kind: input.Kind, Description: input.Description, Primary: input.Primary, rule: rule}
		if err := f.configure(input.Config, creating, nodes, at.AppendToken("config")); err != nil {
			return nil, err
		}
		if f.Primary && (primary || !f.primaryEligible()) {
			return nil, diagnostic("invalid_config", "Choose at most one eligible primary field", at.AppendToken("primary"))
		}
		primary = primary || f.Primary
		s.fields = append(s.fields, f)
		s.byRef[name], s.byRef[string(fieldID)] = i, i
	}
	var err error
	if creating && in.FullText == nil {
		for _, field := range s.fields {
			if field.Kind == "text" {
				in.FullText = append(in.FullText, field.Name)
			}
		}
	}
	if s.definition.FullText, err = s.selectIDs(in.FullText, "/fullText", func(f field) bool { return f.rule.textSearch }); err != nil {
		return nil, err
	}
	for _, key := range s.definition.FullText {
		s.fields[s.byRef[string(key)]].fullText = true
	}
	names := map[string]bool{}
	s.definition.Indexes = make([]model.TableIndex, len(in.Indexes))
	for i, index := range in.Indexes {
		at := jsontext.Pointer("/indexes").AppendToken(strconv.Itoa(i))
		index.Name, valid = cleanName(index.Name)
		if !valid || names[index.Name] {
			return nil, diagnostic("invalid_config", "Expected a unique index name", at.AppendToken("name"))
		}
		names[index.Name] = true
		if len(index.Fields) > 8 {
			return nil, exceeded(at.AppendToken("fields"), "index", "fields", "An ordered index supports at most eight fields", len(index.Fields), 8)
		}
		if len(index.Fields) < 1 {
			return nil, diagnostic("invalid_config", "An ordered index requires one to eight distinct fields", at.AppendToken("fields"))
		}
		refs := make([]string, len(index.Fields))
		for i, id := range index.Fields {
			refs[i] = string(id)
		}
		if index.Fields, err = s.selectIDs(refs, at.AppendToken("fields"), field.ordered); err != nil {
			return nil, err
		}
		s.definition.Indexes[i] = index
	}
	if in.RecordPage != nil {
		if s.definition.RecordPage, err = s.compileRecordPage(in.RecordPage, legacyRecordPage); err != nil {
			return nil, err
		}
	}
	stored, err := sqltype.EncodeJSON(s.Definition())
	if err != nil {
		return nil, err
	}
	canonical := stored.Bytes()
	if len(canonical) > MaxDefinitionBytes {
		return nil, exceeded("", "definition", "bytes", "Canonical definition exceeds the byte limit", len(canonical), MaxDefinitionBytes)
	}
	if etag == "" {
		sum := sha256.Sum256(append([]byte(id), canonical...))
		s.etag = hex.EncodeToString(sum[:])
	}
	return s, nil
}

func (s *Snapshot) resolve(ref string, at jsontext.Pointer) (*field, error) {
	name, valid := cleanName(ref)
	if i, ok := s.byRef[name]; valid && ok {
		return &s.fields[i], nil
	}
	d := diagnostic("unknown_field", "Expected a field ID or name in this table", at)
	d.TableID, d.DefinitionETag = s.id, s.etag
	return nil, d
}

func validSettings(raw jsontext.Value, at jsontext.Pointer) error {
	dec := jsontext.NewDecoder(bytes.NewReader(raw))
	for {
		token, err := dec.ReadToken()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return inputError(err, at, "invalid_config")
		}
		if token.Kind() == 'n' || token.Kind() == '"' && strings.ContainsRune(token.String(), 0) {
			return diagnostic("invalid_config", "Definition settings cannot be null or contain U+0000", at+dec.StackPointer())
		}
	}
}

func (s *Snapshot) selectIDs(refs []string, at jsontext.Pointer, eligible func(field) bool) ([]base.WorkspaceFieldID, error) {
	ids := make([]base.WorkspaceFieldID, 0, len(refs))
	seen := map[base.WorkspaceFieldID]bool{}
	for i, ref := range refs {
		item := at.AppendToken(strconv.Itoa(i))
		f, err := s.resolve(ref, item)
		if err != nil {
			return nil, err
		}
		if seen[f.ID] {
			return nil, diagnostic("duplicate_field", "Supply each field only once", item)
		}
		if eligible != nil && !eligible(*f) {
			return nil, diagnostic("invalid_config", "Field is not eligible for this declaration", item)
		}
		seen[f.ID] = true
		ids = append(ids, f.ID)
	}
	return ids, nil
}

func (s *Snapshot) FieldIDs(refs []string, at jsontext.Pointer) ([]base.WorkspaceFieldID, error) {
	return s.selectIDs(refs, at, nil)
}

func (f *field) configure(raw jsontext.Value, creating bool, nodes Nodes, at jsontext.Pointer) error {
	props := map[string]jsontext.Value{}
	if len(raw) != 0 {
		if err := closed(raw, &props, at); err != nil {
			return err
		}
	}
	for name := range props {
		if !slices.Contains(f.rule.settings, name) {
			return diagnostic("invalid_config", "This setting is not valid for the field kind", at.AppendToken(name))
		}
	}
	if f.Kind == "relation" {
		target, err := parseNode(props["table"], true, at.AppendToken("table"))
		if err != nil {
			return err
		}
		if creating {
			id, err := nodeID(nodes, target, true, at.AppendToken("table"))
			if err != nil {
				return err
			}
			f.Config.Table = id
		} else if target.Ref != nil && props["table"].Kind() == '"' {
			f.Config.Table = target.Ref.NodeID
		} else {
			return diagnostic("invalid_config", "Stored relations bind a table ID", at.AppendToken("table"))
		}
		delete(props, "table")
	}
	if f.rule.options {
		var inputs []struct {
			ID    *base.WorkspaceOptionID `json:"id"`
			Name  string                  `json:"name"`
			Color *string                 `json:"color"`
		}
		if options, ok := props["options"]; ok {
			if err := closed(options, &inputs, at.AppendToken("options")); err != nil {
				return err
			}
		}
		f.Config.Options = make([]model.TableOption, 0, len(inputs))
		f.options = map[string]int{}
		for i, input := range inputs {
			item := at.AppendToken("options").AppendToken(strconv.Itoa(i))
			name, valid := cleanName(input.Name)
			if !valid || base.WorkspaceOptionID(name).Validate() == nil {
				return diagnostic("invalid_config", "Expected an option name, not an option ID", item.AppendToken("name"))
			}
			if _, exists := f.options[name]; exists {
				return diagnostic("duplicate_value", "Option names must be unique", item.AppendToken("name"))
			}
			color := "default"
			if input.Color != nil {
				color = *input.Color
			}
			if !slices.Contains(optionColors, color) {
				d := diagnostic("invalid_config", "Unknown option color", item.AppendToken("color"))
				d.Expected = strings.Join(optionColors, ", ")
				return d
			}
			id, err := hostID(input.ID, creating, base.NewWorkspaceOptionID, item.AppendToken("id"))
			if err != nil {
				return err
			}
			if _, exists := f.options[string(id)]; exists {
				return diagnostic("duplicate_value", "Option identities must be unique", item.AppendToken("id"))
			}
			f.options[name], f.options[string(id)] = i, i
			f.Config.Options = append(f.Config.Options, model.TableOption{ID: id, Name: name, Color: color})
		}
		delete(props, "options")
	}
	for name, value := range props {
		var dst any
		switch name {
		case "multiple":
			dst = &f.Config.Multiple
		case "format":
			dst = &f.Config.Format
		case "currency":
			dst = &f.Config.Currency
		case "decimals":
			canonical, ok := exactDecimals(value)
			if !ok {
				return diagnostic("invalid_config", "Expected an exactly representable nonnegative integer", at.AppendToken(name))
			}
			f.Config.Decimals = canonical
			continue
		case "withTime":
			dst = &f.Config.WithTime
		case "timezone":
			dst = &f.Config.Timezone
		case "display":
			dst = &f.Config.Display
		}
		if err := closed(value, dst, at.AppendToken(name)); err != nil {
			return err
		}
	}
	if _, ok := props["display"]; ok {
		if f.Config.Display != "" && !slices.Contains([]string{"auto", "long", "short"}, f.Config.Display) {
			return diagnostic("invalid_config", "Expected auto, long, or short", at.AppendToken("display"))
		}
	}
	if f.Kind == "number" {
		if _, ok := props["format"]; !ok {
			f.Config.Format = "plain"
		}
		if !slices.Contains([]string{"plain", "integer", "percent", "currency"}, f.Config.Format) {
			return diagnostic("invalid_config", "Expected plain, integer, percent or currency", at.AppendToken("format"))
		}
		if f.Config.Format == "integer" && len(f.Config.Decimals) > 0 && string(f.Config.Decimals) != "0" {
			return diagnostic("invalid_config", "Integer display allows only zero decimals", at.AppendToken("decimals"))
		}
		if _, given := props["currency"]; given || f.Config.Format == "currency" {
			unit, err := currency.ParseISO(f.Config.Currency)
			if err != nil || f.Config.Format != "currency" {
				return diagnostic("invalid_config", "Currency format requires an ISO 4217 currency code", at.AppendToken("currency"))
			}
			f.Config.Currency = unit.String()
		}
	}
	if _, ok := props["timezone"]; ok {
		if !validZone(f.Config.Timezone) {
			return diagnostic("invalid_config", "Expected an IANA time zone", at.AppendToken("timezone"))
		}
	}
	return nil
}
