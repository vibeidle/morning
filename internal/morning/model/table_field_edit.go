package model

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	stderrors "errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	base "github.com/vibeidle/morning/internal/base/model"
)

// TableFieldEdit is a validated table definition edit request.
type TableFieldEdit struct {
	Ops              []jsontext.Value `json:"ops"`
	IfDefinitionETag string           `json:"ifDefinitionETag"`
	IfTableMatch     *string          `json:"ifTableMatch"`
	ExpectedPath     string           `json:"expectedPath"`
	Preview          bool             `json:"preview"`
	Force            bool             `json:"force"`
	RequestID        string           `json:"requestID"`
}

// TableFieldOp is one validated operation inside a table definition edit batch.
type TableFieldOp struct {
	Op          string         `json:"op"`
	Field       jsontext.Value `json:"field"`
	Name        *string        `json:"name"`
	Description *string        `json:"description"`
	Config      jsontext.Value `json:"config"`
	Position    *struct {
		Before string `json:"before"`
		After  string `json:"after"`
	} `json:"position"`
	To *struct {
		Kind   string         `json:"kind"`
		Config jsontext.Value `json:"config"`
	} `json:"to"`
	ReplacementPrimary *string                 `json:"replacementPrimary"`
	OptionOps          []jsontext.Value        `json:"optionOps"`
	Primary            jsontext.Value          `json:"primary"`
	Indexes            []TableIndex            `json:"indexes"`
	FullText           []base.WorkspaceFieldID `json:"fullText"`
	RecordPage         jsontext.Value          `json:"recordPage"`
}

// TableOptionOp is one validated option dictionary operation.
type TableOptionOp struct {
	Op     string                 `json:"op"`
	ID     base.WorkspaceOptionID `json:"id"`
	Into   base.WorkspaceOptionID `json:"into"`
	Name   *string                `json:"name"`
	Color  *string                `json:"color"`
	Before jsontext.Value         `json:"before"`
}

// WorkspacePublicError preserves a field diagnostic at a transport boundary without turning storage failures into input errors.
func WorkspacePublicError(err error) error {
	if reason := WorkspaceBusinessError(err); reason != nil {
		return reason
	}
	return err
}

// WorkspaceBusinessError extracts or converts a domain workspace failure or table diagnostic into a public WorkspaceError.
func WorkspaceBusinessError(err error) *WorkspaceError {
	if e, ok := stderrors.AsType[*WorkspaceError](err); ok {
		return e
	}
	if d, ok := stderrors.AsType[*TableDiagnostic](err); ok {
		e := &WorkspaceError{
			Code:           d.Code,
			Message:        d.Message,
			FieldPath:      string(d.FieldPath),
			TableID:        d.TableID,
			FieldID:        d.FieldID,
			RowID:          d.RowID,
			CurrentETag:    d.CurrentETag,
			Expected:       d.Expected,
			Current:        d.Current,
			DefinitionETag: d.DefinitionETag,
			Hint:           d.Hint,
			AllowedOps:     d.AllowedOps,
			ValidOptions:   d.ValidOptions,
			Layer:          d.Layer,
			Unit:           d.Unit,
			Actual:         d.Actual,
			Limit:          d.Limit,
		}
		if d.OptionsPage != nil {
			page := *d.OptionsPage
			if !page.Complete {
				if next := page.NextOffset; next != nil {
					page.NextCursor = OptionPosition(e.TableID, e.FieldID, e.DefinitionETag, *next).Cursor()
					e.Hint = fmt.Sprintf("Showing options %d…%d of %d. Continue with table.schema using tableID as table, [fieldID] as fields and optionsPage.nextCursor as cursor.", page.Offset+1, *next, page.Total)
				} else {
					page.DetailsRef = "/api/v1/workspace/tables/" + string(e.TableID)
				}
			}
			e.OptionsPage = &page
		}
		return e
	}
	return nil
}

func fieldEditFailure(at jsontext.Pointer, message string) *WorkspaceError {
	return &WorkspaceError{Code: "invalid_field", Message: message, FieldPath: string(at)}
}

func closedEditObject(raw jsontext.Value, required, optional string) (map[string]jsontext.Value, error) {
	var obj map[string]jsontext.Value
	if raw.Kind() != '{' || json.Unmarshal(raw, &obj) != nil {
		return nil, WorkspaceFailure("invalid_field", "Expected an object with unique members")
	}
	names := strings.Fields(required + " " + optional)
	for key, v := range obj {
		if !slices.Contains(names, key) {
			return nil, WorkspaceFailure("invalid_field", "Unexpected member: "+key)
		}
		if v.Kind() == 'n' {
			return nil, WorkspaceFailure("invalid_field", "Unexpected or null member: "+key)
		}
		if key == "requestID" && (v.Kind() != '"' || string(v) == `""`) {
			return nil, WorkspaceFailure("invalid_field", "Expected a requestID")
		}
	}
	for key := range strings.FieldsSeq(required) {
		if len(obj[key]) == 0 {
			return nil, WorkspaceFailure("invalid_field", "Missing member: "+key)
		}
	}
	return obj, nil
}

// EditMembers validates an object's required, optional and nullable member names.
func EditMembers(raw jsontext.Value, required, optional, nullable string, at jsontext.Pointer) (map[string]jsontext.Value, error) {
	var members map[string]jsontext.Value
	if raw.Kind() != '{' || json.Unmarshal(raw, &members) != nil {
		return nil, fieldEditFailure(at, "Expected an object with unique members")
	}
	allowed := strings.Fields(required + " " + optional)
	nullableFields := strings.Fields(nullable)
	for k, v := range members {
		if !slices.Contains(allowed, k) || v.Kind() == 'n' && !slices.Contains(nullableFields, k) {
			return nil, fieldEditFailure(at.AppendToken(k), "Unexpected or null member")
		}
	}
	for k := range strings.FieldsSeq(required) {
		if members[k] == nil {
			return nil, fieldEditFailure(at.AppendToken(k), "Missing required member")
		}
	}
	return members, nil
}

// ParseTableOptionOp validates one option operation inside a table field edit.
func ParseTableOptionOp(raw jsontext.Value, at jsontext.Pointer) (TableOptionOp, error) {
	var op TableOptionOp
	if err := json.Unmarshal(raw, &op, json.RejectUnknownMembers(true)); err != nil {
		return op, fieldEditFailure(at, "Invalid option operation")
	}
	required, optional, nullable := "op", "", ""
	switch op.Op {
	case "add":
		required += " name"
		optional = "color before"
	case "patch":
		required += " id"
		optional = "name color"
	case "move":
		required += " id before"
		nullable = "before"
	case "remove":
		required += " id"
	case "merge":
		required += " id into"
	default:
		return op, fieldEditFailure(at.AppendToken("op"), "Unknown option operation")
	}
	_, err := EditMembers(raw, required, optional, nullable, at)
	return op, err
}

func parseTableFieldOp(raw jsontext.Value, at jsontext.Pointer) (TableFieldOp, error) {
	var op TableFieldOp
	if err := json.Unmarshal(raw, &op, json.RejectUnknownMembers(true)); err != nil {
		return op, fieldEditFailure(at, "Invalid definition operation")
	}
	required, optional, nullable := "op", "", ""
	switch op.Op {
	case "add":
		required += " field"
		optional = "position"
	case "rename", "configure":
		required += " field"
		optional = "name description config optionOps"
	case "convert":
		required += " field to"
		optional = "replacementPrimary"
	case "remove":
		required += " field"
		optional = "replacementPrimary"
	case "tableSettings":
		optional = "name description primary indexes fullText recordPage"
		nullable = "primary recordPage"
	case "dropTable":
	default:
		return op, fieldEditFailure(at.AppendToken("op"), "Unknown definition operation")
	}
	members, err := EditMembers(raw, required, optional, nullable, at)
	if err != nil {
		return op, err
	}
	if op.Op == "tableSettings" && len(members) == 1 || (op.Op == "configure" || op.Op == "rename") && len(members) == 2 {
		return op, fieldEditFailure(at, "Supply a setting to change")
	}
	if op.To != nil {
		if _, err := EditMembers(members["to"], "kind", "config", "", at.AppendToken("to")); err != nil {
			return op, err
		}
	}
	if op.ReplacementPrimary != nil && *op.ReplacementPrimary == "" {
		return op, fieldEditFailure(at.AppendToken("replacementPrimary"), "Expected an eligible field")
	}
	if op.Position != nil {
		pos, err := EditMembers(members["position"], "", "before after", "", at.AppendToken("position"))
		if err != nil {
			return op, err
		}
		if len(pos) != 1 || op.Position.Before == "" && op.Position.After == "" {
			return op, fieldEditFailure(at.AppendToken("position"), "Supply exactly one insertion neighbor")
		}
	}
	for index, raw := range op.OptionOps {
		if _, err := ParseTableOptionOp(raw, at.AppendToken("optionOps").AppendToken(strconv.Itoa(index))); err != nil {
			return op, err
		}
	}
	return op, nil
}

// ResolveFieldEdit parses and validates a table definition edit request without touching storage.
func ResolveFieldEdit(raw jsontext.Value) (req TableFieldEdit, ops []TableFieldOp, preview bool, err error) {
	if _, err := closedEditObject(raw, "ops ifDefinitionETag", "requestID ifTableMatch expectedPath preview force"); err != nil {
		return req, nil, false, err
	}
	if err := json.Unmarshal(raw, &req, json.RejectUnknownMembers(true)); err != nil {
		return req, nil, false, WorkspaceFailure("invalid_field", "Wrong member or value type")
	}
	if req.IfDefinitionETag == "" {
		return req, nil, false, fieldEditFailure("/ifDefinitionETag", "Explicit definition edits require a definition ETag")
	}
	compact, err := json.Marshal(req.Ops)
	if err != nil {
		return req, nil, false, err
	}
	if len(compact) > MaxTableDefinitionBytes {
		return req, nil, false, WorkspaceLimit("definition", "bytes", len(compact), MaxTableDefinitionBytes)
	}
	if len(req.Ops) < 1 {
		return req, nil, false, WorkspaceLimit("definition", "operations", len(req.Ops), 1)
	}
	if len(req.Ops) > 100 {
		return req, nil, false, WorkspaceLimit("definition", "operations", len(req.Ops), 100)
	}
	ops = make([]TableFieldOp, len(req.Ops))
	for i, input := range req.Ops {
		at := jsontext.Pointer("/ops").AppendToken(strconv.Itoa(i))
		op, err := parseTableFieldOp(input, at)
		if err != nil {
			return req, nil, false, err
		}
		ops[i] = op
		if op.Op == "dropTable" && len(ops) != 1 {
			return req, nil, false, fieldEditFailure(at, "dropTable must be standalone")
		}
	}
	drop := ops[0].Op == "dropTable"
	if drop && (req.IfTableMatch == nil || *req.IfTableMatch == "") || !drop && req.ExpectedPath != "" {
		return req, nil, false, fieldEditFailure("/ifTableMatch", "dropTable requires the whole-table guard; expectedPath is drop-only")
	}
	if req.Preview && req.Force {
		return req, nil, false, WorkspaceFailure("invalid_field", "A preview cannot force a destructive edit")
	}
	if req.Force && req.IfTableMatch == nil {
		return req, nil, false, fieldEditFailure("/ifTableMatch", "force:true requires the reviewed whole-table guard in ifTableMatch")
	}
	return req, ops, req.Preview, nil
}

// FieldEditWrites reports whether a field-edit body validates as a non-preview write.
func FieldEditWrites(raw jsontext.Value) bool {
	_, _, preview, err := ResolveFieldEdit(raw)
	return err == nil && !preview
}
