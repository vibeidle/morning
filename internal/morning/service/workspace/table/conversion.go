package table

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"math/big"
	"slices"
	"strconv"
	"strings"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

func NormalizeName(name string) string { normalized, _ := cleanName(name); return normalized }

func ExactOptionName(name string) bool {
	normalized, ok := cleanName(name)
	return ok && normalized == name && base.WorkspaceOptionID(name).Validate() != nil
}

func EditFieldConfig(input model.TableField, raw jsontext.Value, nodes Nodes, at jsontext.Pointer) (model.TableField, error) {
	if err := validSettings(raw, at); err != nil {
		return input, err
	}
	rule, ok := kinds[input.Kind]
	if !ok {
		return input, diagnostic("invalid_config", "Unknown field kind", at.Parent().AppendToken("kind"))
	}
	col := field{TableField: input, rule: rule}
	col.Config = model.TableFieldConfig{}
	if err := col.configure(raw, true, nodes, at); err != nil {
		return input, err
	}
	return col.TableField, nil
}

func PrimaryEligible(input model.TableField) bool {
	return (field{TableField: input}).primaryEligible()
}
func OrderedEligible(input model.TableField) bool { return (field{TableField: input}).ordered() }
func TextEligible(input model.TableField) bool    { return kinds[input.Kind].textSearch }
func AuditKind(kind string) bool                  { return kinds[kind].audit }

type Conversion struct {
	snap     *Snapshot
	from, to field
}

func conversionColumn(input model.TableField) field {
	col := field{TableField: input, rule: kinds[input.Kind]}
	if col.rule.options {
		col.options = map[string]int{}
		for i, opt := range input.Config.Options {
			col.options[opt.Name], col.options[string(opt.ID)] = i, i
		}
	}
	return col
}

func (s *Snapshot) Conversion(from, to model.TableField) *Conversion {
	return &Conversion{snap: s, from: conversionColumn(from), to: conversionColumn(to)}
}

func (c *Conversion) Before(values map[base.WorkspaceFieldID]jsontext.Value, row model.WorkspaceRow) (jsontext.Value, error) {
	return stored(c.from, values, rowMeta(row))
}

func (c *Conversion) AuditProjection(row model.WorkspaceRow, changed bool, actor string) (jsontext.Value, error) {
	if changed {
		if c.to.Kind == "updatedAt" {
			return jsontext.Value(`{"fromMeta":"updatedAt","atCommit":true}`), nil
		}
		if c.to.Kind == "updatedBy" {
			return json.Marshal(actor)
		}
	}
	return stored(c.to, nil, rowMeta(row))
}

func (c *Conversion) TextOption(raw jsontext.Value) (string, bool) {
	name, ok := stringOf(raw)
	return name, ok && ExactOptionName(name)
}

func formatNumberSnapshot(cfg model.TableFieldConfig, raw jsontext.Value, budget int) string {
	if budget <= 0 {
		return ""
	}
	value, err := sqltype.ParseJSON(raw)
	if err != nil {
		return ""
	}
	text := string(value.Bytes())
	_, exp, _ := strings.Cut(text, "e")
	power := 0
	if exp != "" {
		power, err = strconv.Atoi(exp)
		if err != nil {
			return ""
		}
	}
	prefix, suffix := "", ""
	if cfg.Format == "percent" {
		power += 2
		suffix = "%"
	}
	if cfg.Format == "currency" {
		prefix = cfg.Currency + " "
	}
	places := max(0, -power)
	if cfg.Decimals != nil {
		digits, err := strconv.ParseFloat(string(cfg.Decimals), 64)
		if err != nil || digits >= float64(budget) {
			return ""
		}
		places = int(digits)
	}
	rat, ok := new(big.Rat).SetString(text)
	if !ok {
		return ""
	}
	if cfg.Format == "percent" {
		rat.Mul(rat, big.NewRat(100, 1))
	}
	bound := len(rat.FloatString(0)) + len(prefix) + len(suffix)
	if places > 0 {
		bound += 1 + places
	}
	if bound > budget {
		return ""
	}
	return prefix + rat.FloatString(places) + suffix
}

func (c *Conversion) displayText(raw jsontext.Value, labels Labels) (jsontext.Value, error) {
	if c.from.Kind == "number" {
		label := formatNumberSnapshot(c.from.Config, raw, MaxRowBytes)
		if label == "" {
			failure := c.snap.failure(&c.from, "limit_exceeded", "Formatted number cannot fit in a text cell", "/to")
			failure.Layer, failure.Unit, failure.Limit = "cell", "bytes", new(MaxRowBytes)
			return nil, failure
		}
		return json.Marshal(label)
	}
	textOf := func(v jsontext.Value) (string, error) {
		text, err := c.from.cellPlainText(v, labels)
		if err != nil {
			return "", err
		}
		if text == "" {
			text, _ = stringOf(v)
		}
		return text, nil
	}
	if !c.from.multiple() {
		label, err := textOf(raw)
		if err != nil {
			return nil, err
		}
		return json.Marshal(label)
	}
	var list []jsontext.Value
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, err
	}
	labelsByPosition := make([]string, len(list))
	for i, v := range list {
		label, err := textOf(v)
		if err != nil {
			return nil, err
		}
		labelsByPosition[i] = label
	}
	encoded, err := json.Marshal(labelsByPosition)
	if err != nil {
		return nil, err
	}
	return json.Marshal(string(encoded))
}

func (c *Conversion) Value(raw jsontext.Value, targets Targets, labels Labels, at jsontext.Pointer) (jsontext.Value, string, error) {
	if raw == nil || raw.Kind() == 'n' {
		return raw, "", nil
	}
	from, to := c.from.Kind, c.to.Kind
	if to == "text" && from != "text" {
		out, err := c.displayText(raw, labels)
		return out, "display_snapshot", err
	}
	value := raw
	switch {
	case from == to || c.from.rule.options && c.to.rule.options:
		if from == "date" && c.from.Config.WithTime != c.to.Config.WithTime {
			return nil, "date_precision", nil
		}
		if c.from.multiple() && !c.to.multiple() {
			var list []jsontext.Value
			if err := json.Unmarshal(raw, &list); err != nil {
				return nil, "", err
			}
			if len(list) != 1 {
				return nil, "not_exactly_one", nil
			}
			value = list[0]
		} else if !c.from.multiple() && c.to.multiple() {
			var err error
			value, err = json.Marshal([]jsontext.Value{raw})
			if err != nil {
				return nil, "", err
			}
		}
	case from == "text" && to == "select":
		if _, ok := c.TextOption(raw); !ok {
			return nil, "invalid_option_name", nil
		}
	case from == "text" && to == "number":
	case (from == "text" || from == "url") && (to == "identity" || to == "message" || to == "session"):
		if c.to.multiple() {
			var err error
			value, err = json.Marshal([]jsontext.Value{raw})
			if err != nil {
				return nil, "", err
			}
		}
	default:
		return nil, "no_converter", nil
	}
	out, err := c.snap.canonicalCell(&c.to, value, targets, at, false)
	if d, ok := errors.AsType[*model.TableDiagnostic](err); ok && slices.Contains([]string{"invalid_number", "invalid_date", "not_found", "invalid_reference"}, d.Code) {
		return nil, d.Code, nil
	}
	return out, "", err
}
