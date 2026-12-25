package workspace

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"

	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/lexical"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/workspace/table"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

const unauthorizedChannelFilterSentinel = "morning://redacted/unauthorized"

func partialChannelPrincipal(principal *auth.Principal) bool {
	return principal != nil && !principal.IsAdmin() && !principal.AllChannels
}

func isChannelScopedField(kind string) bool {
	return kind == "identity" || kind == "message" || kind == "session"
}

func parseFieldChannelID(kind, raw string) (string, bool) {
	switch kind {
	case "identity":
		_, ref, err := uri.NormalizeIdentityURI(raw)
		return ref.ChannelID, err == nil
	case "message":
		ref, err := uri.ParseMessageURI(raw)
		return ref.ChannelID, err == nil
	case "session":
		ref, err := uri.ParseSessionURI(raw)
		return ref.ChannelID, err == nil
	default:
		return "", false
	}
}

// TablePredicate compiles the closed field predicate against a transaction-local snapshot, without creating options or rows.
func TablePredicate(raw jsontext.Value, snap *table.Snapshot, targets table.Targets, sql db.WorkspaceSQL) (string, []any, error) {
	return compilePredicate(raw, snap, targets, sql, false, nil, nil)
}

type filterAST struct {
	All    bool             `json:"all,omitzero"`
	Op     string           `json:"op,omitempty"`
	Field  string           `json:"field,omitempty"`
	Args   []jsontext.Value `json:"args,omitempty"`
	Value  jsontext.Value   `json:"value,omitzero"`
	Values []jsontext.Value `json:"values,omitempty"`
	Start  jsontext.Value   `json:"start,omitzero"`
	End    jsontext.Value   `json:"end,omitzero"`
}

func compilePredicate(raw jsontext.Value, snap *table.Snapshot, targets table.Targets, wsql db.WorkspaceSQL, stored bool, bound *jsontext.Value, principal *auth.Principal) (string, []any, error) {
	return compileScopedPredicate(raw, &queryScope{main: &writeTable{Snapshot: snap}}, targets, wsql, stored, bound, principal)
}

func compileScopedPredicate(raw jsontext.Value, scope *queryScope, targets table.Targets, wsql db.WorkspaceSQL, stored bool, bound *jsontext.Value, principal *auth.Principal) (string, []any, error) {
	nodes := 0
	var compile func(jsontext.Value, int, jsontext.Pointer, *jsontext.Value) (string, []any, error)
	compile = func(raw jsontext.Value, depth int, at jsontext.Pointer, output *jsontext.Value) (sql string, args []any, err error) {
		nodes++
		if nodes > 100 {
			return "", nil, model.WorkspaceLimit("filter", "nodes", nodes, 100)
		}
		if depth > 16 {
			return "", nil, model.WorkspaceLimit("filter", "depth", depth, 16)
		}
		var ast filterAST
		defer func() {
			if err == nil && output != nil {
				*output, err = json.Marshal(ast)
			}
		}()
		if err := decode(raw, &ast); err != nil {
			return "", nil, err
		}
		if ast.All {
			_, err := closedObject(raw, "all", "")
			return "1=1", nil, err
		}
		if ast.Op == "and" || ast.Op == "or" || ast.Op == "not" {
			if _, err := closedObject(raw, "op args", ""); err != nil {
				return "", nil, err
			}
			if len(ast.Args) == 0 || ast.Op == "not" && len(ast.Args) != 1 {
				return "", nil, invalid("Invalid Boolean filter arguments")
			}
			parts := []string{}
			args := []any{}
			for index, child := range ast.Args {
				sql, params, err := compile(child, depth+1, at+"/args/"+pointerIndex(index), &ast.Args[index])
				if err != nil {
					return "", nil, err
				}
				parts = append(parts, "("+sql+")")
				args = append(args, params...)
			}
			if ast.Op == "not" {
				return "NOT " + parts[0], args, nil
			}
			return strings.Join(parts, " "+strings.ToUpper(ast.Op)+" "), args, nil
		}
		if stored && base.WorkspaceFieldID(ast.Field).Validate() != nil {
			return "", nil, invalid("Stored predicates require a stable field ID")
		}
		rf, err := scope.resolveField(ast.Field, at+"/field")
		if err != nil {
			return "", nil, err
		}
		f := rf.field
		snap := rf.table.Snapshot
		if rf.sqlAlias != "r" && partialChannelPrincipal(principal) && isChannelScopedField(f.Kind) {
			return "", nil, errors.ErrPermissionDenied.New("Filtering on joined channel-scoped fields requires administrator or all-channel access")
		}
		ast.Field = rf.canonicalRef
		if err = snap.CheckOperator(string(f.ID), ast.Op, at+"/op"); err != nil {
			return "", nil, err
		}
		required := "op field"
		inputs := []jsontext.Value{}
		switch ast.Op {
		case "exists", "isMissing", "isNull", "isEmpty", "isNotEmpty":
		case "in", "hasAny", "hasAll":
			required += " values"
			inputs = slices.Clone(ast.Values)
			if err := checkCount("filter", "operands", len(inputs), 100); err != nil {
				return "", nil, err
			}
		case "range":
			required += " start end"
			inputs = []jsontext.Value{ast.Start, ast.End}
		default:
			required += " value"
			inputs = []jsontext.Value{ast.Value}
		}
		if _, err = closedObject(raw, required, ""); err != nil {
			return "", nil, err
		}
		field := string(f.ID)
		col := wsql.FieldColumnAt(rf.sqlAlias, f)
		value, empty := col.Value, col.Empty
		present, null, valid := col.State+"<>0", col.State+"=1", col.State+"=2"
		switch ast.Op {
		case "exists":
			return present, nil, nil
		case "isMissing":
			return "NOT (" + present + ")", nil, nil
		case "isNull":
			return "COALESCE((" + null + "),FALSE)", nil, nil
		case "isEmpty":
			return "(" + empty + ")", nil, nil
		case "isNotEmpty":
			return "NOT (" + empty + ")", nil, nil
		case "text.search":
			var text string
			if err = decode(ast.Value, &text); err != nil {
				return "", nil, err
			}
			terms, err := lexical.Query(text)
			if err != nil {
				return "", nil, err
			}
			clause, args := wsql.SearchMatch(rf.sqlAlias+".id", terms, field)
			return clause, args, nil
		}
		params := make([]any, 0, len(inputs))
		for index, input := range inputs {
			operandPath := at + "/value"
			if ast.Values != nil {
				operandPath = at + "/values/" + pointerIndex(index)
				first, kind := inputs[0].Kind(), input.Kind()
				if first != kind && !(first == 't' && kind == 'f' || first == 'f' && kind == 't') {
					return "", nil, invalid("Expected homogeneous operands")
				}
			} else if ast.Op == "range" {
				operandPath = at + "/start"
				if index == 1 {
					operandPath = at + "/end"
				}
			}
			if input.Kind() == 'n' {
				return "", nil, invalid("Filter operands must not be null")
			}
			if stored && !boundIdentity(f.Kind, input) {
				return "", nil, invalid("Stored predicate operand is not a bound identity")
			}
			var cell jsontext.Value
			redactedOperand := false
			if partialChannelPrincipal(principal) && isChannelScopedField(f.Kind) && input.Kind() == '"' {
				var rawText string
				if json.Unmarshal(input, &rawText) == nil {
					if chID, ok := parseFieldChannelID(f.Kind, rawText); ok && !principal.CanReadChannel(chID) {
						cell = jsontext.Value(`"` + unauthorizedChannelFilterSentinel + `"`)
						redactedOperand = true
					}
				}
			}
			if !redactedOperand {
				admit := snap.Cell
				if !f.Writable || f.Kind == "attachment" || stored && (f.Kind == "relation" || f.Kind == "file" || f.Kind == "identity") {
					admit = snap.ObservedCell
				}
				if f.MembershipIndex {
					list, err := json.Marshal([]jsontext.Value{input})
					if err != nil {
						return "", nil, err
					}
					result, err := admit(field, list, targets, operandPath)
					if err != nil {
						return "", nil, err
					}
					var one []jsontext.Value
					if err = json.Unmarshal(result, &one); err != nil {
						return "", nil, err
					}
					cell = one[0]
				} else {
					cell, err = admit(field, input, targets, operandPath)
				}
				if err != nil {
					return "", nil, err
				}
			}
			var v any
			if f.Kind == "createdAt" || f.Kind == "updatedAt" {
				var stamp time.Time
				if err = json.Unmarshal(cell, &stamp); err != nil {
					return "", nil, err
				}
				v = sqltype.NormalizeTime(stamp)
				cell, err = json.Marshal(v)
			} else {
				err = json.Unmarshal(cell, &v)
			}
			if err != nil {
				return "", nil, err
			}
			if ast.Values != nil {
				ast.Values[index] = cell
			} else if ast.Op == "range" {
				if index == 0 {
					ast.Start = cell
				} else {
					ast.End = cell
				}
			} else {
				ast.Value = cell
			}
			if f.Kind == "select" {
				value = col.Ordered
				id := v.(string)
				v = slices.IndexFunc(f.Config.Options, func(o model.TableOption) bool { return string(o.ID) == id })
			}
			params = append(params, v)
		}
		var predicate string
		switch ast.Op {
		case "eq", "is", "isNot", "lt", "lte", "gt", "gte":
			predicate = value + " " + map[string]string{"eq": "=", "is": "=", "isNot": "<>", "lt": "<", "lte": "<=", "gt": ">", "gte": ">="}[ast.Op] + " ?"
			if col.Prefix && ast.Op == "eq" {
				predicate = col.Index + " = substr(?,1,64) AND " + predicate
				params = append(params, params[0])
			}
		case "range":
			if !orderedOperands(params[0], params[1]) {
				return "", nil, invalid("Range start must precede end")
			}
			predicate = value + " >= ? AND " + value + " < ?"
		case "in":
			predicate = value + " IN (" + strings.TrimSuffix(strings.Repeat("?,", len(params)), ",") + ")"
			if col.Prefix {
				predicate = col.Index + " IN (" + strings.TrimSuffix(strings.Repeat("substr(?,1,64),", len(params)), ",") + ") AND " + predicate
				params = append(params, slices.Clone(params)...)
			}
		case "prefix", "contains":
			part := wsql.SubstringPos(value)
			if ast.Op == "prefix" {
				predicate = part + " = 1"
				text := []rune(params[0].(string))
				if len(text) >= 64 {
					predicate = col.Index + "=substr(?,1,64) AND " + predicate
					params = append(params, params[0])
				} else if len(text) > 0 {
					if upper := nextPrefix(text); upper != "" {
						predicate = col.Index + ">=? AND " + col.Index + "<? AND " + predicate
						params = []any{string(text), upper, string(text)}
					}
				}
			} else {
				predicate = part + " > 0"
			}
		case "hasAll", "hasAny":
			var expr []string
			var args []any
			for _, operand := range params {
				expr = append(expr, "EXISTS (SELECT 1 FROM workspace_members m WHERE m.table_id="+rf.sqlAlias+".table_id AND m.row_id="+rf.sqlAlias+".id AND m.field_id=? AND m.value_digest=?)")
				args = append(args, field, MemberDigest(operand.(string)))
			}
			join := " OR "
			if ast.Op == "hasAll" {
				join = " AND "
			}
			predicate = "(" + strings.Join(expr, join) + ")"
			params = args
		default:
			return "", nil, invalid("Unknown predicate")
		}
		return "(" + valid + " AND (" + predicate + "))", params, nil
	}
	return compile(raw, 1, "/filter", bound)
}

func boundIdentity(kind string, raw jsontext.Value) bool {
	var id string
	switch kind {
	case "select", "multiSelect":
		return json.Unmarshal(raw, &id) == nil && base.WorkspaceOptionID(id).Validate() == nil
	case "relation":
		return json.Unmarshal(raw, &id) == nil && base.WorkspaceRowID(id).Validate() == nil
	case "file":
		return json.Unmarshal(raw, &id) == nil && base.WorkspaceNodeID(id).Validate() == nil
	case "identity":
		return json.Unmarshal(raw, &id) == nil && uri.ValidateIdentityURI(id) == nil
	case "message":
		if json.Unmarshal(raw, &id) != nil {
			return false
		}
		ref, err := uri.ParseMessageURI(id)
		return err == nil && uri.FormatMessageURI(ref.ChannelID, ref.SessionID, ref.MessageID) == id
	case "session":
		if json.Unmarshal(raw, &id) != nil {
			return false
		}
		ref, err := uri.ParseSessionURI(id)
		return err == nil && uri.FormatSessionURI(ref.ChannelID, ref.SessionID) == id
	case "attachment":
		return json.Unmarshal(raw, &id) == nil && base.FileID(id).Validate() == nil
	}
	return true
}

func nextPrefix(prefix []rune) string {
	for index := len(prefix) - 1; index >= 0; index-- {
		if prefix[index] < 0x10ffff {
			next := slices.Clone(prefix[:index+1])
			next[index]++
			if next[index] == 0xd800 {
				next[index] = 0xe000
			}
			return string(next)
		}
	}
	return ""
}

func WherePredicate(snap *table.Snapshot, where jsontext.Value) (jsontext.Value, error) {
	var fields map[string]jsontext.Value
	if where.Kind() != '{' || decode(where, &fields) != nil || len(fields) == 0 {
		return nil, invalid("Expected a nonempty where object")
	}
	seen := map[string]bool{}
	args := []jsontext.Value{}
	for _, ref := range slices.Sorted(maps.Keys(fields)) {
		test := fields[ref]
		f, err := snap.Field(ref, jsontext.Pointer("/where").AppendToken(ref))
		if err != nil {
			return nil, err
		}
		field := string(f.ID)
		if seen[field] {
			return nil, invalid("Duplicate where field alias")
		}
		seen[field] = true
		var ops map[string]jsontext.Value
		switch test.Kind() {
		case '[':
			return nil, invalid("Use a named list operator")
		case '{':
			if err := decode(test, &ops); err != nil || len(ops) == 0 {
				return nil, invalid("Expected named operators")
			}
		case 'n':
			ops = map[string]jsontext.Value{"isNull": jsontext.Value("true")}
		default:
			op := "eq"
			if f.Kind == "select" {
				op = "is"
			}
			ops = map[string]jsontext.Value{op: test}
		}
		for _, op := range slices.Sorted(maps.Keys(ops)) {
			v := ops[op]
			leaf := filterAST{Field: field, Op: op}
			if err := snap.CheckOperator(field, op, jsontext.Pointer("/where").AppendToken(ref).AppendToken(op)); err != nil {
				return nil, err
			}
			switch op {
			case "exists", "isMissing", "isNull", "isEmpty", "isNotEmpty":
				if v.Kind() != 't' {
					return nil, invalid("Presence shorthand requires true")
				}
			case "in", "hasAny", "hasAll":
				if err := decode(v, &leaf.Values); err != nil {
					return nil, err
				}
			case "range":
				bounds, err := closedObject(v, "start end", "")
				if err != nil {
					return nil, err
				}
				leaf.Start, leaf.End = bounds["start"], bounds["end"]
			default:
				leaf.Value = v
			}
			raw, err := json.Marshal(leaf)
			if err != nil {
				return nil, err
			}
			args = append(args, raw)
		}
	}
	if len(args) == 1 {
		return args[0], nil
	}
	return json.Marshal(filterAST{Op: "and", Args: args})
}

func orderedOperands(lower, upper any) bool {
	switch value := lower.(type) {
	case string:
		return value < upper.(string)
	case float64:
		return value < upper.(float64)
	case time.Time:
		return value.Before(upper.(time.Time))
	}
	return false
}

func (u *writeUnit) deleteWhere(t *writeTable, op mutation, item *model.WorkspaceWriteItem) error {
	where, args, _, err := readWhere(u, t, readScope{Filter: op.Filter}, nil, nil)
	if err != nil {
		return err
	}
	rows, err := u.QueryWorkspaceRows(where, args, "r.position,r.id", op.MaxRows+1)
	if err != nil {
		return err
	}
	if len(rows) > op.MaxRows {
		return model.WorkspaceLimit("deleteWhere", "rows", len(rows), op.MaxRows)
	}
	if op.ExpectedCount != nil && *op.ExpectedCount != len(rows) {
		return model.WorkspaceFailure("count_mismatch", "Matching row count differs")
	}
	for _, row := range rows {
		item.RowIDs = append(item.RowIDs, row.ID)
	}
	if err := u.DeleteRows(t.ID(), item.RowIDs...); err != nil {
		return err
	}
	item.Count = new(len(rows))
	item.Status = "unchanged"
	if len(rows) > 0 {
		item.Status = "applied"
	}
	return nil
}
