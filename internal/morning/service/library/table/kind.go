package table

import (
	"encoding/json/jsontext"
	"net/url"
	"slices"
	"strings"

	"github.com/vibeidle/morning/internal/morning/model"
)

type kindRule struct {
	settings                           []string
	ops                                []string
	options, textSearch, strong, audit bool
}

var (
	equalOps     = []string{"eq", "in"}
	compareOps   = []string{"eq", "in", "lt", "lte", "gt", "gte", "range"}
	optionColors = []string{"default", "gray", "brown", "orange", "yellow", "green", "blue", "purple", "pink", "red"}
	kinds        = map[string]kindRule{
		"text":        {settings: []string{"display"}, ops: []string{"eq", "in", "prefix", "contains"}, textSearch: true},
		"number":      {settings: []string{"format", "decimals", "currency"}, ops: compareOps},
		"checkbox":    {ops: []string{"eq"}},
		"date":        {settings: []string{"withTime", "timezone"}, ops: compareOps},
		"select":      {settings: []string{"options"}, ops: []string{"eq", "is", "isNot", "in"}, options: true, textSearch: true},
		"multiSelect": {settings: []string{"options"}, options: true, textSearch: true},
		"url":         {ops: []string{"eq", "in", "contains"}, textSearch: true},
		"file":        {settings: []string{"multiple"}, ops: equalOps, strong: true}, "relation": {settings: []string{"table", "multiple"}, ops: equalOps, strong: true},
		"attachment": {},
		"identity":   {settings: []string{"multiple"}, ops: equalOps},
		"message":    {settings: []string{"multiple"}, ops: equalOps},
		"session":    {settings: []string{"multiple"}, ops: equalOps},
		"createdAt":  {ops: compareOps, audit: true}, "updatedAt": {ops: compareOps, audit: true}, "createdBy": {ops: equalOps, audit: true}, "updatedBy": {ops: equalOps, audit: true},
	}
)

// Kinds returns the sorted list of all supported table field kinds.
func Kinds() []string {
	out := make([]string, 0, len(kinds))
	for name := range kinds {
		out = append(out, name)
	}
	slices.Sort(out)
	return out
}

func (f field) multiple() bool {
	return f.Config.Multiple || f.Kind == "multiSelect" || f.Kind == "attachment"
}
func (f field) ordered() bool { return !f.multiple() }
func (f field) primaryEligible() bool {
	return f.ordered() && f.Kind != "relation" && f.Kind != "identity" && f.Kind != "message" && f.Kind != "session"
}

func (f field) operators() []string {
	ops := []string{"exists", "isMissing", "isNull", "isEmpty", "isNotEmpty"}
	if f.multiple() {
		ops = append(ops, "hasAny", "hasAll")
	} else {
		ops = append(ops, f.rule.ops...)
	}
	if f.fullText {
		ops = append(ops, "text.search")
	}
	return ops
}

func (f field) info() model.TableFieldInfo {
	cloned := cloneField(f.TableField)
	return model.TableFieldInfo{
		ID:               cloned.ID,
		Name:             cloned.Name,
		Kind:             cloned.Kind,
		Description:      cloned.Description,
		Primary:          cloned.Primary,
		Config:           cloned.Config,
		Writable:         !f.rule.audit,
		Operators:        f.operators(),
		Sortable:         f.ordered(),
		Groupable:        f.ordered(),
		OrderedIndex:     f.ordered(),
		MembershipIndex:  f.multiple(),
		FullTextEligible: f.rule.textSearch,
		FullTextSelected: f.fullText,
	}
}

func (s *Snapshot) Field(ref string, at jsontext.Pointer) (model.TableFieldInfo, error) {
	f, err := s.resolve(ref, at)
	if err != nil {
		return model.TableFieldInfo{}, err
	}
	return f.info(), nil
}

func optionsPage(offset, count, total int) *model.TableOptionsPage {
	page := &model.TableOptionsPage{Offset: offset, Total: total, Complete: offset+count == total}
	if !page.Complete && count > 0 {
		page.NextOffset = new(offset + count)
	}
	return page
}

// FieldOptions returns one dictionary page without changing the configuration kept by the snapshot.
func (s *Snapshot) FieldOptions(ref string, offset, limit int, at jsontext.Pointer) (model.TableFieldInfo, error) {
	f, err := s.resolve(ref, at)
	if err != nil {
		return model.TableFieldInfo{}, err
	}
	if !f.rule.options {
		return model.TableFieldInfo{}, s.failure(f, "invalid_config", "Expected an option field", at)
	}
	if offset < 0 || offset > len(f.Config.Options) || limit <= 0 {
		return model.TableFieldInfo{}, s.failure(f, "out_of_range", "Expected a dictionary offset and positive page size", at)
	}
	page := *f
	count := min(limit, len(f.Config.Options)-offset)
	page.Config.Options = f.Config.Options[offset : offset+count]
	info := page.info()
	info.OptionsPage = optionsPage(offset, count, len(f.Config.Options))
	return info, nil
}

func (s *Snapshot) Fields() []model.TableFieldInfo {
	fields := make([]model.TableFieldInfo, len(s.fields))
	for i, f := range s.fields {
		fields[i] = f.info()
	}
	return fields
}

// FieldSegment decodes exactly one escaped path segment, never a nested cell path.
func (s *Snapshot) FieldSegment(segment string, at jsontext.Pointer) (model.TableFieldInfo, error) {
	ref, err := url.PathUnescape(segment)
	if err != nil || strings.Contains(segment, "/") {
		return model.TableFieldInfo{}, diagnostic("unknown_field", "Expected one encoded field segment", at)
	}
	return s.Field(ref, at)
}

func (s *Snapshot) CheckOperator(ref, op string, at jsontext.Pointer) error {
	f, err := s.resolve(ref, at)
	if err != nil {
		return err
	}
	ops := f.operators()
	if !slices.Contains(ops, op) {
		d := s.failure(f, "unsupported_operator", "Choose an operator supported by this field", at)
		d.AllowedOps = ops
		return d
	}
	return nil
}

func (s *Snapshot) failure(f *field, code, message string, at jsontext.Pointer) *model.TableDiagnostic {
	d := diagnostic(code, message, at)
	d.FieldID, d.TableID, d.DefinitionETag = f.ID, s.id, s.etag
	if expected, ok := strings.CutPrefix(message, "Expected "); ok {
		d.Expected = expected
	}
	return d
}
