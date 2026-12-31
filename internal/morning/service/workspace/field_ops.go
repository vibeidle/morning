package workspace

import (
	"bytes"
	"crypto/sha256"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"uuid"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/workspace/table"
	"github.com/vibeidle/morning/pkg/id"
)

func fieldFailure(at jsontext.Pointer, message string) *model.WorkspaceError {
	return &model.WorkspaceError{Code: "invalid_field", Message: message, FieldPath: string(at)}
}

type optionMerge struct {
	from, into base.WorkspaceOptionID
}

type fieldStep struct {
	action         string
	at             jsontext.Pointer
	from, to       model.TableField
	optionIDs      []base.WorkspaceOptionID
	removed        []base.WorkspaceOptionID
	merges         []optionMerge
	conversion     *table.Conversion
	changed        bool
	optionsAddOnly bool
}

type fieldPlan struct {
	unit                        *writeUnit
	node                        model.WorkspaceNode
	current                     *writeTable
	next                        *table.Snapshot
	definition                  model.TableDefinition
	rename                      string
	descriptionSet              bool
	description                 string
	steps                       []fieldStep
	insertions                  []ViewInsertion
	primary                     string
	titleChange                 bool
	definitionChanged           bool
	seed                        uuid.UUID
	issued                      int
	impact                      model.TableImpact
	indexSettings, textSettings int
	recordPageSettings          int
	o1DropOnly                  bool
	chunkedSQL                  bool
	needsBatchRewrite           bool
	rewritten                   bool
	clearRows                   int
}

func (p *fieldPlan) renames() bool {
	return p.rename != "" && p.rename != p.node.Name
}

func (p *fieldPlan) allocate(prefix string) string {
	p.issued++
	sum := sha256.Sum256(fmt.Appendf(nil, "%s/%s/%d", p.seed, prefix, p.issued))
	var value [16]byte
	copy(value[:], sum[:])
	copy(value[:6], p.seed[:6])
	value[6] = value[6]&15 | 0x70
	value[8] = value[8]&63 | 0x80
	return prefix + "_" + id.Encode128(value)
}

func (p *fieldPlan) index(ref string) int {
	name := table.NormalizeName(ref)
	return slices.IndexFunc(p.definition.Fields, func(f model.TableField) bool { return string(f.ID) == name || f.Name == name })
}
func (p *fieldPlan) bind(ref string) base.WorkspaceFieldID {
	if index := p.index(ref); index >= 0 {
		return p.definition.Fields[index].ID
	}
	return base.WorkspaceFieldID(ref)
}
func (p *fieldPlan) bindRefs(refs []base.WorkspaceFieldID) []base.WorkspaceFieldID {
	out := slices.Clone(refs)
	for index, ref := range out {
		out[index] = p.bind(string(ref))
	}
	return out
}

func (p *fieldPlan) applyOption(field *model.TableField, op model.TableOptionOp, at jsontext.Pointer, step *fieldStep) error {
	dict := field.Config.Options
	index := func(id base.WorkspaceOptionID) int {
		return slices.IndexFunc(dict, func(o model.TableOption) bool { return o.ID == id })
	}
	pos := index(op.ID)
	if op.Op != "add" && pos < 0 {
		return fieldFailure(at.AppendToken("id"), "Unknown option ID in this field")
	}
	var entry model.TableOption
	if op.Op == "add" {
		entry = model.TableOption{ID: base.WorkspaceOptionID(p.allocate("opt")), Color: "default"}
	} else {
		entry = dict[pos]
	}
	if op.Name != nil {
		entry.Name = table.NormalizeName(*op.Name)
	}
	if op.Color != nil {
		entry.Color = *op.Color
	}
	step.optionIDs = append(step.optionIDs, entry.ID)
	switch op.Op {
	case "remove":
		step.removed = append(step.removed, entry.ID)
		dict = slices.Delete(dict, pos, pos+1)
	case "merge":
		targetPos := index(op.Into)
		if targetPos < 0 {
			return fieldFailure(at.AppendToken("into"), "Unknown target option ID in this field")
		}
		if op.ID == op.Into {
			return fieldFailure(at.AppendToken("into"), "Cannot merge an option into itself")
		}
		step.merges = append(step.merges, optionMerge{from: op.ID, into: op.Into})
		dict = slices.Delete(dict, pos, pos+1)
	case "patch":
		dict[pos] = entry
	case "add", "move":
		var before base.WorkspaceOptionID
		if op.Before != nil && op.Before.Kind() != 'n' {
			if err := decode(op.Before, &before); err != nil || index(before) < 0 {
				return fieldFailure(at.AppendToken("before"), "Unknown option anchor")
			}
		}
		if before == entry.ID {
			return nil
		}
		if op.Op == "move" {
			dict = slices.Delete(dict, pos, pos+1)
		}
		dest := len(dict)
		if before != "" {
			dest = index(before)
		}
		dict = slices.Insert(dict, dest, entry)
	}
	field.Config.Options = dict
	return nil
}

func (p *fieldPlan) configure(input model.TableField, raw jsontext.Value, keepOptions bool, at jsontext.Pointer) (model.TableField, error) {
	if raw != nil && raw.Kind() != '{' {
		return input, fieldFailure(at, "Expected a config object")
	}
	if raw != nil {
		var settings map[string]jsontext.Value
		if err := json.Unmarshal(raw, &settings); err != nil {
			return input, err
		}
		if keepOptions && settings["options"] != nil {
			return input, fieldFailure(at.AppendToken("options"), "Edit individual options instead of replacing the dictionary")
		}
		for key, value := range settings {
			if value.Kind() == 'n' {
				return input, fieldFailure(at.AppendToken(key), "Configuration cannot be null")
			}
		}
	}
	configured, err := table.EditFieldConfig(input, raw, p.unit, at)
	if err != nil {
		return input, err
	}
	if keepOptions {
		configured.Config.Options = slices.Clone(input.Config.Options)
	} else {
		for index := range configured.Config.Options {
			configured.Config.Options[index].ID = base.WorkspaceOptionID(p.allocate("opt"))
		}
	}
	return configured, nil
}

func optionKind(kind string) bool { return kind == "select" || kind == "multiSelect" }

func (p *fieldPlan) addStep(op model.TableFieldOp, index int) error {
	at := jsontext.Pointer("/ops").AppendToken(strconv.Itoa(index))
	step := fieldStep{action: op.Op, at: at}
	fields := p.definition.Fields
	var ref string
	pos := -1
	if op.Field != nil && op.Op != "add" {
		if err := decode(op.Field, &ref); err != nil {
			return fieldFailure(at.AppendToken("field"), "Expected field ID or name")
		}
		pos = p.index(ref)
		if pos < 0 {
			return &model.WorkspaceError{Code: "unknown_field", FieldPath: string(at.AppendToken("field")), Message: "Field no longer exists"}
		}
		step.from = fields[pos]
		step.from.Primary = p.bind(p.primary) == step.from.ID
		step.to = step.from
		step.to.Config.Options = slices.Clone(step.from.Config.Options)
	}
	switch op.Op {
	case "add":
		var input model.TableField
		members, err := model.EditMembers(op.Field, "name kind", "primary config description", "", at.AppendToken("field"))
		if err != nil {
			return err
		}
		var header struct {
			Name        string         `json:"name"`
			Kind        string         `json:"kind"`
			Description string         `json:"description"`
			Primary     bool           `json:"primary"`
			Config      jsontext.Value `json:"config"`
		}
		if err := decode(op.Field, &header); err != nil {
			return fieldFailure(at.AppendToken("field"), "Invalid field input")
		}
		input = model.TableField{Kind: header.Kind, Name: header.Name, Description: header.Description, Primary: header.Primary}
		input.ID = base.WorkspaceFieldID(p.allocate("field"))
		input.Name = table.NormalizeName(input.Name)
		step.to, err = p.configure(input, members["config"], false, at.AppendToken("field").AppendToken("config"))
		if err != nil {
			return err
		}
		dest := len(fields)
		insertion := ViewInsertion{Field: input.ID}
		if op.Position != nil {
			neighbor := op.Position.Before
			if neighbor == "" {
				neighbor = op.Position.After
			}
			dest = p.index(neighbor)
			if dest < 0 {
				return fieldFailure(at.AppendToken("position"), "Unknown insertion neighbor")
			}
			if op.Position.Before != "" {
				insertion.Before = fields[dest].ID
			} else {
				insertion.After = fields[dest].ID
				dest++
			}
		}
		p.insertions = append(p.insertions, insertion)
		p.definition.Fields = slices.Insert(fields, dest, step.to)
		p.definition.FullText = p.bindRefs(p.definition.FullText)
		for i, idx := range p.definition.Indexes {
			p.definition.Indexes[i].Fields = p.bindRefs(idx.Fields)
		}
		p.primary = string(p.bind(p.primary))
		if input.Primary {
			p.primary = string(input.ID)
		}
		step.changed = true
	case "rename", "configure":
		if op.Name != nil {
			step.to.Name = table.NormalizeName(*op.Name)
		}
		if op.Description != nil {
			step.to.Description = *op.Description
		}
		if op.Config != nil {
			encoded, err := json.Marshal(step.from.Config)
			if err != nil {
				return err
			}
			var merged, patch map[string]jsontext.Value
			if err = json.Unmarshal(encoded, &merged); err != nil {
				return err
			}
			if err = json.Unmarshal(op.Config, &patch); err != nil || op.Config.Kind() != '{' {
				return fieldFailure(at.AppendToken("config"), "Expected a config object")
			}
			delete(merged, "options")
			if format, changed := patch["format"]; changed && !bytes.Equal(format, []byte(`"currency"`)) {
				delete(merged, "currency")
			}
			maps.Copy(merged, patch)
			raw, err := json.Marshal(merged)
			if err != nil {
				return err
			}
			next, err := p.configure(step.to, raw, optionKind(step.to.Kind), at.AppendToken("config"))
			if err != nil {
				return err
			}
			before, after := step.from.Config, next.Config
			if before.Multiple != after.Multiple || before.Table != after.Table || before.WithTime != after.WithTime {
				return fieldFailure(at.AppendToken("config"), "Use convert to change multiplicity, date precision or relation target")
			}
			step.to = next
		}
		if op.OptionOps != nil && !optionKind(step.to.Kind) {
			return fieldFailure(at.AppendToken("optionOps"), "Expected an option field")
		}
		for i, raw := range op.OptionOps {
			loc := at.AppendToken("optionOps").AppendToken(strconv.Itoa(i))
			option, err := model.ParseTableOptionOp(raw, loc)
			if err != nil {
				return err
			}
			if err = p.applyOption(&step.to, option, loc, &step); err != nil {
				return err
			}
		}
		if len(step.removed) > 0 {
			step.action = "removeOption"
		} else if len(step.merges) > 0 {
			step.action = "mergeOption"
		}
		fields[pos] = step.to
	case "convert":
		step.action = "convertField"
		step.to.Kind = op.To.Kind
		keep := optionKind(step.from.Kind) && optionKind(step.to.Kind)
		next, err := p.configure(step.to, op.To.Config, keep, at.AppendToken("to").AppendToken("config"))
		if err != nil {
			return err
		}
		step.to = next
		if step.from.Kind == "text" && next.Kind == "select" {
			if err = p.collectOptions(&step); err != nil {
				return err
			}
		}
		if step.from.Primary && !table.PrimaryEligible(step.to) {
			step.to.Primary = false
			p.primary = ""
		}
		fields[pos] = step.to
	case "remove":
		step.action = "removeField"
		step.to = model.TableField{}
		p.definition.Fields = slices.Delete(fields, pos, pos+1)
		if p.primary == string(step.from.ID) {
			p.primary = ""
		}
		step.changed = true
	case "tableSettings":
		prior, err := json.Marshal(p.definition)
		if err != nil {
			return err
		}
		oldPrimary := p.primary
		var renamed, descChanged bool
		if op.Name != nil {
			newName := table.NormalizeName(*op.Name)
			if strings.ContainsRune(newName, '/') {
				return fieldFailure(at.AppendToken("name"), "Table name must not contain '/'")
			}
			p.rename = newName
			renamed = newName != p.node.Name
			p.definition.Name = newName
		}
		if op.Description != nil {
			normalized, err := NormalizeNodeDescription(*op.Description)
			if err != nil {
				return fieldFailure(at.AppendToken("description"), err.Error())
			}
			p.descriptionSet = true
			p.description = normalized
			descChanged = normalized != p.node.Description
		}
		if op.Primary != nil {
			p.primary = ""
			if op.Primary.Kind() != 'n' {
				if err := decode(op.Primary, &ref); err != nil || ref == "" {
					return fieldFailure(at.AppendToken("primary"), "Expected a field or null")
				}
				p.primary = string(p.bind(ref))
			}
		}
		if op.FullText != nil {
			p.definition.FullText = p.bindRefs(op.FullText)
			p.textSettings = index + 1
		}
		if op.Indexes != nil {
			p.indexSettings = index + 1
			p.definition.Indexes = slices.Clone(op.Indexes)
			for idx := range p.definition.Indexes {
				p.definition.Indexes[idx].Fields = p.bindRefs(op.Indexes[idx].Fields)
			}
		}
		if op.RecordPage != nil {
			p.recordPageSettings = index + 1
			if op.RecordPage.Kind() == 'n' {
				p.definition.RecordPage = nil
			} else {
				var cfg model.RecordPageConfig
				if err := json.Unmarshal(op.RecordPage, &cfg, json.RejectUnknownMembers(true)); err != nil {
					return fieldFailure(at.AppendToken("recordPage"), "Invalid recordPage configuration")
				}
				if cfg.TitleFieldID != "" {
					cfg.TitleFieldID = p.bind(string(cfg.TitleFieldID))
				}
				for i := range cfg.Sections {
					if cfg.Sections[i].FieldIDs == nil {
						cfg.Sections[i].FieldIDs = []base.WorkspaceFieldID{}
					} else {
						cfg.Sections[i].FieldIDs = p.bindRefs(cfg.Sections[i].FieldIDs)
					}
				}
				p.definition.RecordPage = &cfg
			}
		}
		next, err := json.Marshal(p.definition)
		if err != nil {
			return err
		}
		step.changed = oldPrimary != p.primary || !bytes.Equal(prior, next) || renamed || descChanged
	case "dropTable":
		step.changed = true
	}
	if op.ReplacementPrimary != nil {
		if !step.from.Primary || op.Op == "convert" && table.PrimaryEligible(step.to) {
			return fieldFailure(at.AppendToken("replacementPrimary"), "The primary field is not being removed")
		}
		p.primary = string(p.bind(*op.ReplacementPrimary))
	}
	if step.from.ID != "" {
		step.conversion = p.current.Conversion(step.from, step.to)
		old, err := json.Marshal(step.from)
		if err != nil {
			return err
		}
		next, err := json.Marshal(step.to)
		if err != nil {
			return err
		}
		step.changed = !bytes.Equal(old, next)
		if step.changed && step.action == "configure" &&
			step.from.Name == step.to.Name &&
			step.from.Description == step.to.Description &&
			step.from.Kind == step.to.Kind &&
			step.from.Primary == step.to.Primary &&
			sameNonOptionConfig(step.from.Config, step.to.Config) &&
			len(step.to.Config.Options) > len(step.from.Config.Options) &&
			slices.Equal(step.from.Config.Options, step.to.Config.Options[:len(step.from.Config.Options)]) {
			step.optionsAddOnly = true
		}
	}
	p.steps = append(p.steps, step)
	return nil
}

// sameNonOptionConfig compares field config properties relevant to search indexing and option append checks.
// Display is intentionally excluded: it only controls frontend record detail layout and has no effect on
// full-text indexing, avoiding a full-table rescan when toggling text field display mode.
func sameNonOptionConfig(a, b model.TableFieldConfig) bool {
	return a.Format == b.Format &&
		bytes.Equal(a.Decimals, b.Decimals) &&
		a.Currency == b.Currency &&
		a.WithTime == b.WithTime &&
		a.Timezone == b.Timezone &&
		a.Multiple == b.Multiple &&
		a.Table == b.Table
}

func (p *fieldPlan) isOptionsAddOnly() bool {
	if len(p.steps) == 0 || p.titleChange || p.indexSettings > 0 || p.textSettings > 0 {
		return false
	}
	hasAdd := false
	for _, step := range p.steps {
		if !step.changed {
			continue
		}
		if !step.optionsAddOnly {
			return false
		}
		hasAdd = true
	}
	return hasAdd
}
