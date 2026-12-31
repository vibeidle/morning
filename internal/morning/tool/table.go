package tool

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"maps"
	"slices"
	"strings"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

type tableTools interface {
	TableSchema(context.Context, jsontext.Value, jsontext.Value) (model.SchemaPage, error)
	Rows(context.Context, jsontext.Value, jsontext.Value) (model.RowsPage, error)
	Exact(context.Context, jsontext.Value, jsontext.Value) (model.ExactResult, error)
	Stats(context.Context, jsontext.Value, jsontext.Value) (model.StatsPage, error)
	Insert(context.Context, jsontext.Value, jsontext.Value, string) (model.WorkspaceWriteResult, error)
	Update(context.Context, jsontext.Value, jsontext.Value, string) (model.WorkspaceWriteResult, error)
	Delete(context.Context, jsontext.Value, jsontext.Value, string) (model.WorkspaceWriteResult, error)
	ApplyBatch(context.Context, jsontext.Value, string) (model.WorkspaceWriteResult, error)
	EditField(context.Context, jsontext.Value, string, map[string]jsontext.Value, map[string]jsontext.Value, string) (*model.TableImpact, *model.WorkspaceWriteResult, error)
	CreateTable(context.Context, jsontext.Value, string) (model.WorkspaceWriteResult, error)
	CreateView(context.Context, jsontext.Value, jsontext.Value, string) (model.WorkspaceWriteResult, error)
	UpdateView(context.Context, jsontext.Value, base.WorkspaceViewID, jsontext.Value, string) (model.WorkspaceWriteResult, error)
	DeleteView(context.Context, jsontext.Value, base.WorkspaceViewID, string, string) (model.WorkspaceWriteResult, error)
}

type tableArguments = map[string]jsontext.Value

func takeMember(input tableArguments, name string) jsontext.Value {
	v := input[name]
	delete(input, name)
	return v
}

// normalizeCreateTableFieldOptions converts string shorthand elements inside fields[*].config.options
// (e.g. ["A", "B"]) into canonical option objects ([{"name": "A"}, {"name": "B"}]).
func normalizeCreateTableFieldOptions(args tableArguments) {
	rawFields := args["fields"]
	if len(rawFields) == 0 || rawFields.Kind() != '[' {
		return
	}
	var fields []jsontext.Value
	if json.Unmarshal(rawFields, &fields) != nil {
		return
	}
	fieldsChanged := false
	for i, rawField := range fields {
		if rawField.Kind() != '{' {
			continue
		}
		var fieldObj map[string]jsontext.Value
		if json.Unmarshal(rawField, &fieldObj) != nil {
			continue
		}
		rawConfig := fieldObj["config"]
		if len(rawConfig) == 0 || rawConfig.Kind() != '{' {
			continue
		}
		var configObj map[string]jsontext.Value
		if json.Unmarshal(rawConfig, &configObj) != nil {
			continue
		}
		rawOpts := configObj["options"]
		if len(rawOpts) == 0 || rawOpts.Kind() != '[' {
			continue
		}
		var opts []jsontext.Value
		if json.Unmarshal(rawOpts, &opts) != nil {
			continue
		}
		optsChanged := false
		for j, rawOpt := range opts {
			if rawOpt.Kind() != '"' {
				continue
			}
			var name string
			if json.Unmarshal(rawOpt, &name) == nil {
				if encoded, err := json.Marshal(map[string]string{"name": name}); err == nil {
					opts[j] = encoded
					optsChanged = true
				}
			}
		}
		if !optsChanged {
			continue
		}
		encodedOpts, err := json.Marshal(opts)
		if err != nil {
			continue
		}
		configObj["options"] = encodedOpts
		encodedConfig, err := json.Marshal(configObj)
		if err != nil {
			continue
		}
		fieldObj["config"] = encodedConfig
		encodedField, err := json.Marshal(fieldObj)
		if err != nil {
			continue
		}
		fields[i] = encodedField
		fieldsChanged = true
	}
	if fieldsChanged {
		if encodedFields, err := json.Marshal(fields); err == nil {
			args["fields"] = encodedFields
		}
	}
}

// tableRef is a table path or a stable {nodeID, admissionPath} binding.
const tableRef = `"table":{"type":["string","object"]}`

// writeGuards are the optional members shared by row writes.
const writeGuards = `"ifDefinitionETag":{"type":"string"},"createOptions":{"type":"boolean"},"returning":{"type":"object"},"requestID":{"type":"string"}`

// definitionGuards are the optional members shared by definition edits.
const definitionGuards = `"ifDefinitionETag":{"type":"string"},"ifTableMatch":{"type":"string"},"preview":{"type":"boolean"},"force":{"type":"boolean"},"requestID":{"type":"string"}`

var batchKinds = map[string]string{"insert": "table_insert", "update": "table_update", "delete": "table_delete", "check": "check", "checkRow": "checkRow", "patch": "patch"}

func validateTableTarget(target jsontext.Value) error {
	switch target.Kind() {
	case '"':
		var text string
		if json.Unmarshal(target, &text) != nil {
			return model.WorkspaceFailure("invalid_field", "Expected an absolute virtual path")
		}
		if strings.HasPrefix(text, "/") {
			return validateWorkspacePath(text)
		}
		if base.WorkspaceNodeID(text).Validate() != nil {
			return model.WorkspaceFailure("invalid_field", "Expected an absolute virtual path")
		}
	case '{':
		var binding struct {
			AdmissionPath string `json:"admissionPath"`
		}
		if json.Unmarshal(target, &binding) == nil {
			return validateWorkspacePath(binding.AdmissionPath)
		}
	}
	return nil
}

// tableEntries exposes fixed table capabilities over the shared workspace service; arguments keep its grammar.
func tableEntries(accounts Accounts, w Workspace) []agenttool.Entry {
	tableCall := func(definition agenttool.ToolDefinition, invoke func(context.Context, jsontext.Value, tableArguments) (any, error)) agenttool.Entry {
		return workspaceEntry(accounts, definition, func(ctx context.Context, a Access, args tableArguments) (any, error) {
			ctx = workspaceContext(ctx, a)
			target := takeMember(args, "table")
			if target == nil {
				return nil, model.WorkspaceFailure("invalid_field", "Expected a table reference")
			}
			if err := validateTableTarget(target); err != nil {
				return nil, err
			}
			return invoke(ctx, target, args)
		})
	}
	written := func(ctx context.Context, r model.WorkspaceWriteResult, err error) (any, error) {
		return workspaceWriteResult(ctx, r, err)
	}
	return []agenttool.Entry{
		tableCall(builtin("table.schema", "Describe table", "Describe a table's description, rowCount, typed fields, option IDs, views and definition ETag. Optional includeSample (0..5, first page only) includes 512B-truncated preview sample rows. Follow nextCursor as cursor until complete; full:true requires exactly one selected field.", true, false, 15, object(tableRef+`,"fields":`+strList+`,"view":{"type":"string"},"cursor":{"type":"string"},"full":{"type":"boolean"},"includeSample":{"type":"integer","minimum":0,"maximum":5}`, "table"), "columns", "fields", "structure", "definition"), func(ctx context.Context, target jsontext.Value, args tableArguments) (any, error) {
			body, err := json.Marshal(args)
			if err != nil {
				return nil, err
			}
			return w.TableSchema(ctx, target, body)
		}),
		tableCall(builtin("table.query", "Query table rows", "Read rows by view, typed filter, where (field equality), joins (up to 3 forward/backlink relation joins), titleContains, sort, or exact row IDs in rows. Projection with fields and expand; includeCount adds the total; keys defaults to name and refs defaults to true (false when compact:true unless refs:true); compact:true omits per-row rowID/etag and resolves select/multiSelect options, attachment filenames and identity URIs to readable names. Continue with the returned after cursor as cursor.", true, false, 15, object(`"table":{},"view":{"type":"string"},"where":{},"filter":{"type":"object"},"joins":{"type":"array"},"sort":{"type":"array"},"rows":{"type":"array"},"fields":{"type":"array"},"expand":{"type":"array"},"titleContains":{"type":"string"},"includeMeta":{"type":"boolean"},"includeCount":{"type":"boolean"},"cellOnly":{"type":"boolean"},"compact":{"type":"boolean"},"keys":`+enum("id", "name")+`,"refs":{"type":"boolean"},`+page, "table"), "rows", "records", "list", "filter", "select"), func(ctx context.Context, target jsontext.Value, args tableArguments) (any, error) {
			if cursor := takeMember(args, "cursor"); cursor != nil {
				args["after"] = cursor
			}
			if args["keys"] == nil && args["cellOnly"] == nil {
				args["keys"] = jsontext.Value(`"name"`)
			}
			body, err := json.Marshal(args)
			if err != nil {
				return nil, err
			}
			if args["rows"] != nil {
				res, err := w.Exact(ctx, target, body)
				if err != nil {
					return nil, err
				}
				res.Refs = model.StripRefAvatars(res.Refs)
				return res, nil
			}
			res, err := w.Rows(ctx, target, body)
			if err != nil {
				return nil, err
			}
			res.Refs = model.StripRefAvatars(res.Refs)
			return res, nil
		}),
		tableCall(builtin("table.aggregate", "Aggregate table rows", "Compute count, countDistinct, countEmpty, countNonEmpty, percentEmpty, percentNonEmpty, sum, avg, min or max (including date/text/audit min/max) over rows, with up to 3 forward/backlink relation joins, groupBy (field names or {field, dateTrunc, timezone}; multi-value fields expand), filter, having and orderBy Top-K. aggregate items are {name, op, field}. Read-only; no script needed.", true, false, 30, object(tableRef+`,"aggregate":{"type":"array","minItems":1,"items":{"type":"object"}},"groupBy":{"type":"array"},"joins":{"type":"array"},"filter":{"type":"object"},"having":{"type":"object"},"orderBy":{"type":"array"},"offset":{"type":"integer","minimum":0},`+page, "table", "aggregate"), "count", "sum", "average", "statistics", "group", "stats"), func(ctx context.Context, target jsontext.Value, args tableArguments) (any, error) {
			if cursor := takeMember(args, "cursor"); cursor != nil {
				args["after"] = cursor
			}
			body, err := json.Marshal(args)
			if err != nil {
				return nil, err
			}
			return w.Stats(ctx, target, body)
		}),
		tableCall(builtin("table.upsert", "Insert or update rows", "Insert new rows (rows: objects of field name to value, optional match and matchMode for in-transaction key-matched upsert/update_only, optional position) and/or update rows by ID (updates: [{row, set, unset, expect, expectMissing}]); both in one call commit atomically under one receipt. With match: [fieldNames], matching 1 existing row overwrites only provided columns (last-writer-wins), 0 inserts a new row (or returns unchanged when matchMode is update_only), >1 fails with ambiguous_match. Option names must exist unless createOptions is true. Inspect status and items in the receipt.", false, false, 30, object(tableRef+`,"rows":{"type":"array","items":{"type":"object"}},"match":`+strList+`,"matchMode":`+enum("upsert", "update_only")+`,"updates":{"type":"array","items":{"type":"object"}},"position":{"type":"object"},`+writeGuards, "table"), "insert", "add", "create", "update", "edit", "set", "record"), func(ctx context.Context, target jsontext.Value, args tableArguments) (any, error) {
			rows, updates := takeMember(args, "rows"), takeMember(args, "updates")
			if rows == nil && updates == nil {
				return nil, model.WorkspaceFailure("invalid_field", "Supply rows to insert or updates")
			}
			if rows == nil && (args["match"] != nil || args["matchMode"] != nil) {
				return nil, model.WorkspaceFailure("invalid_field", "match applies to rows")
			}
			if rows == nil || updates == nil {
				kind, write := "rows", w.Insert
				if rows == nil {
					kind, write, rows = "updates", w.Update, updates
				}
				args[kind] = rows
				body, err := json.Marshal(args)
				if err != nil {
					return nil, err
				}
				r, err := write(ctx, target, body, "")
				return written(ctx, r, err)
			}
			requestID := takeMember(args, "requestID")
			insert, update := maps.Clone(args), maps.Clone(args)
			delete(update, "position")
			delete(update, "match")
			delete(update, "matchMode")
			insert["kind"], insert["table"], insert["rows"] = jsontext.Value(`"table_insert"`), target, rows
			update["kind"], update["table"], update["updates"] = jsontext.Value(`"table_update"`), target, updates
			batch := tableArguments{}
			if requestID != nil {
				batch["requestID"] = requestID
			}
			var err error
			if batch["items"], err = json.Marshal([]tableArguments{insert, update}); err != nil {
				return nil, err
			}
			body, err := json.Marshal(batch)
			if err != nil {
				return nil, err
			}
			r, err := w.ApplyBatch(ctx, body, "")
			return written(ctx, r, err)
		}),
		tableCall(builtin("table.delete", "Delete table rows", "Delete exact rows guarded by their ETags (rows: [{row, etag}]) or every row matching a typed filter bounded by maxRows, optionally asserting expectedCount. Inspect the receipt before reporting deletion.", false, false, 30, object(tableRef+`,"rows":{"type":"array","items":{"type":"object"}},"filter":{"type":"object"},"maxRows":{"type":"integer","minimum":1,"maximum":500},"expectedCount":{"type":"integer","minimum":0},"requestID":{"type":"string"}`, "table"), "remove", "erase", "rows", "records"), func(ctx context.Context, target jsontext.Value, args tableArguments) (any, error) {
			body, err := json.Marshal(args)
			if err != nil {
				return nil, err
			}
			r, err := w.Delete(ctx, target, body, "")
			return written(ctx, r, err)
		}),
		tableCall(builtin("table.create", "Create, drop or configure table", "op create (default) makes a Library table at the path in table (missing parent directories are created automatically; table name equals node name) with optional description, fields [{name, kind, config}], primary, indexes, fullText, recordPage and initialView (e.g. {\"hidden\":[\"message\"]}); add more views with table.view. op drop deletes the table: needs ifDefinitionETag, ifTableMatch, and optionally expectedPath. op settings changes description, primary, indexes, fullText or recordPage under ifDefinitionETag. A lossy edit is refused with its impact; resend with force:true and previewed tableETag as ifTableMatch.", false, false, 15, object(`"op":`+enum("create", "drop", "settings")+`,`+tableRef+`,"description":{"type":"string"},"fields":{"type":"array"},"primary":{},"indexes":{"type":"array"},"fullText":{"type":"array"},"recordPage":{"type":["object","null"]},"initialView":{"type":"object"},"expectedPath":{"type":"string"},`+definitionGuards, "table"), "new", "schema", "drop", "settings", "primary"), func(ctx context.Context, target jsontext.Value, args tableArguments) (any, error) {
			var op string
			if raw := takeMember(args, "op"); raw != nil && json.Unmarshal(raw, &op) != nil {
				return nil, model.WorkspaceFailure("invalid_field", "Expected an operation name")
			}
			switch op {
			case "", "create":
				var tablePath string
				if target.Kind() != '"' || json.Unmarshal(target, &tablePath) != nil {
					return nil, model.WorkspaceFailure("invalid_field", "Supply the destination path in table")
				}
				if _, failure := model.WorkspacePath(tablePath); failure != nil {
					return nil, failure
				}
				normalizeCreateTableFieldOptions(args)
				args["path"] = target
				body, err := json.Marshal(args)
				if err != nil {
					return nil, err
				}
				r, err := w.CreateTable(ctx, body, "")
				return written(ctx, r, err)
			case "drop":
				return editDefinition(ctx, w, target, args, "dropTable")
			case "settings":
				return editDefinition(ctx, w, target, args, "tableSettings", "description", "primary", "indexes", "fullText", "recordPage")
			}
			return nil, invalidOp(op)
		}),
		tableCall(builtin("table.column", "Change table column", "One column change under ifDefinitionETag from table.schema. op add takes field {name, kind, config, description} and optional position {before|after}; op alter changes field with set {name, description, config, optionOps} (optionOps supports add, patch, move, remove, and lossless merge {op:\"merge\", id, into}); op convert changes field to {kind, config}; op drop removes field. replacementPrimary picks a new title field. preview:true reports impact without writing; a lossy edit needs force:true with the previewed tableETag as ifTableMatch.", false, false, 15, object(`"op":`+enum("add", "alter", "convert", "drop")+`,`+tableRef+`,"field":{},"set":{"type":"object"},"to":{"type":"object"},"position":{"type":"object"},"replacementPrimary":{"type":"string"},`+definitionGuards, "op", "table", "field"), "field", "rename", "convert", "option", "type"), func(ctx context.Context, target jsontext.Value, args tableArguments) (any, error) {
			var op string
			if json.Unmarshal(takeMember(args, "op"), &op) != nil {
				return nil, model.WorkspaceFailure("invalid_field", "Expected an operation name")
			}
			members := map[string][]string{"add": {"field", "position"}, "alter": {"field", "name", "description", "config", "optionOps"}, "convert": {"field", "to", "replacementPrimary"}, "drop": {"field", "replacementPrimary"}}[op]
			action := map[string]string{"add": "add", "alter": "configure", "convert": "convert", "drop": "remove"}[op]
			if action == "" {
				return nil, invalidOp(op)
			}
			if raw := takeMember(args, "set"); raw != nil {
				var set tableArguments
				if op != "alter" || json.Unmarshal(raw, &set) != nil || len(set) == 0 {
					return nil, &model.WorkspaceError{Code: "invalid_field", Message: "set is a non-empty object for op alter", FieldPath: "/set"}
				}
				for name, value := range set {
					if name != "name" && name != "description" && name != "config" && name != "optionOps" {
						return nil, &model.WorkspaceError{Code: "invalid_field", Message: "set accepts name, description, config and optionOps", FieldPath: "/set/" + name}
					}
					args[name] = value
				}
			}
			return editDefinition(ctx, w, target, args, action, members...)
		}),
		tableCall(builtin("table.view", "Change table view", "op create adds a view from config {name, layout, fieldOrder, hidden, widths, filter, sort}; op update patches view with the same config keys guarded by ifViewETag; op delete removes view guarded by ifViewETag. Views never change rows or columns.", false, false, 15, object(`"op":`+enum("create", "update", "delete")+`,`+tableRef+`,"view":{"type":"string"},"config":{"type":"object"},"ifViewETag":{"type":"string"},"requestID":{"type":"string"}`, "op", "table"), "layout", "sort", "filter", "hide", "grid"), func(ctx context.Context, target jsontext.Value, args tableArguments) (any, error) {
			var in struct {
				Op         string         `json:"op"`
				View       string         `json:"view"`
				Config     jsontext.Value `json:"config,omitzero"`
				IfViewETag string         `json:"ifViewETag"`
				RequestID  string         `json:"requestID"`
			}
			raw, err := json.Marshal(args)
			if err != nil {
				return nil, err
			}
			if err := json.Unmarshal(raw, &in, json.RejectUnknownMembers(true)); err != nil {
				return nil, model.WorkspaceFailure("invalid_field", "Wrong member or value type")
			}
			settings := tableArguments{}
			if len(in.Config) > 0 && json.Unmarshal(in.Config, &settings) != nil {
				return nil, model.WorkspaceFailure("invalid_field", "config is an object")
			}
			if in.RequestID != "" {
				settings["requestID"], _ = json.Marshal(in.RequestID)
			}
			id := base.WorkspaceViewID(in.View)
			if in.Op != "create" && id.Validate() != nil {
				return nil, model.WorkspaceFailure("invalid_field", "Expected view identity")
			}
			var r model.WorkspaceWriteResult
			switch in.Op {
			case "create":
				if in.View != "" || in.IfViewETag != "" {
					return nil, model.WorkspaceFailure("invalid_field", "A new view takes only config")
				}
				body, _ := json.Marshal(settings)
				r, err = w.CreateView(ctx, target, body, "")
			case "update":
				settings["ifViewETag"], _ = json.Marshal(in.IfViewETag)
				body, _ := json.Marshal(settings)
				r, err = w.UpdateView(ctx, target, id, body, "")
			case "delete":
				if in.IfViewETag == "" || len(in.Config) > 0 {
					return nil, model.WorkspaceFailure("invalid_field", "View deletion requires its observed version")
				}
				r, err = w.DeleteView(ctx, target, id, in.IfViewETag, in.RequestID)
			default:
				return nil, invalidOp(in.Op)
			}
			return written(ctx, r, err)
		}),
		workspaceEntry(accounts, builtin("table.batch", "Apply table batch", "Commit ordered items atomically under one receipt: kind insert {table, rows}, update {table, updates}, delete {table, rows|filter}, check {table, filter, expectedCount}, checkRow {table, row, etag} and patch {patch} for document edits. After an uncertain outcome read the receipt with system.audit kind receipt before retrying.", false, false, 30, object(`"items":{"type":"array","minItems":1,"maxItems":100,"items":{"type":"object","required":["kind"],"properties":{"kind":`+enum("insert", "update", "delete", "check", "checkRow", "patch")+`}}},"requestID":{"type":"string"}`, "items"), "transaction", "atomic", "bulk", "multi"), func(ctx context.Context, a Access, in struct {
			Items     []tableArguments `json:"items"`
			RequestID jsontext.Value   `json:"requestID,omitzero"`
		}) (any, error) {
			ctx = workspaceContext(ctx, a)
			for _, item := range in.Items {
				var kind string
				if json.Unmarshal(item["kind"], &kind) != nil || batchKinds[kind] == "" {
					return nil, model.WorkspaceFailure("invalid_field", "Unknown batch item kind")
				}
				if kind != "patch" && len(item["table"]) > 0 {
					if err := validateTableTarget(item["table"]); err != nil {
						return nil, err
					}
				}
				item["kind"], _ = json.Marshal(batchKinds[kind])
			}
			batch := tableArguments{}
			if len(in.RequestID) > 0 {
				batch["requestID"] = in.RequestID
			}
			var err error
			if batch["items"], err = json.Marshal(in.Items); err != nil {
				return nil, err
			}
			body, err := json.Marshal(batch)
			if err != nil {
				return nil, err
			}
			r, err := w.ApplyBatch(ctx, body, "")
			return workspaceWriteResult(ctx, r, err)
		}),
	}
}

// editDefinition sends one definition operation through the shared field-edit transaction; only the listed members join the operation.
// Diagnostics point into the submitted tool input: the service rebases them for the single operation, and configure members live under set.
func editDefinition(ctx context.Context, w Workspace, target jsontext.Value, args tableArguments, action string, members ...string) (any, error) {
	op := tableArguments{}
	for _, name := range members {
		if v := takeMember(args, name); v != nil {
			op[name] = v
		}
	}
	for name := range args {
		switch name {
		case "ifDefinitionETag", "ifTableMatch", "preview", "force", "requestID", "expectedPath":
		default:
			return nil, model.WorkspaceFailure("invalid_field", "Unexpected member for this operation: "+name)
		}
	}
	if raw := args["expectedPath"]; raw.Kind() == '"' {
		var expectedPath string
		if json.Unmarshal(raw, &expectedPath) == nil {
			if err := validateWorkspacePath(expectedPath); err != nil {
				return nil, err
			}
		}
	}
	impact, receipt, err := w.EditField(ctx, target, action, op, args, "")
	rebase := func(problem *model.WorkspaceError) {
		if problem == nil || action != "configure" {
			return
		}
		member, _, _ := strings.Cut(strings.TrimPrefix(problem.FieldPath, "/"), "/")
		if member != "" && member != "field" && !slices.Contains([]string{"ifDefinitionETag", "ifTableMatch", "preview", "force", "requestID"}, member) {
			problem.FieldPath = "/set" + problem.FieldPath
		}
	}
	if problem, ok := errors.AsType[*model.WorkspaceError](err); ok {
		rebase(problem)
	}
	if receipt != nil {
		rebase(receipt.Error)
		for i := range receipt.Items {
			rebase(receipt.Items[i].Error)
		}
		return workspaceWriteResult(ctx, *receipt, err)
	}
	return impact, err
}
