package db

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/lexical"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
)

// WorkspaceSQL builds backend-specific SQL fragments for workspace table queries and indexes.
type WorkspaceSQL struct {
	backend database.Backend
}

// FieldSQL holds the compiled SQL expressions for a single workspace table field.
type FieldSQL struct {
	Value   string
	State   string
	Empty   string
	Ordered string
	Index   string
	Prefix  bool
}

// WorkspaceIndex describes one logical ordered index with its resolved field metadata.
type WorkspaceIndex struct {
	Name   string
	Fields []model.TableFieldInfo
}

type orderedIndexSpec struct {
	ddl       string
	semantics string
}

// NewWorkspaceSQL returns a WorkspaceSQL helper for the given database backend.
func NewWorkspaceSQL(backend database.Backend) WorkspaceSQL {
	return WorkspaceSQL{backend: backend}
}

// SQL returns the backend-specific SQL fragment builder for this transaction.
func (w *WorkspaceTx) SQL() WorkspaceSQL {
	return WorkspaceSQL{backend: database.Backend(w.tx.Dialector.Name())}
}

func (s WorkspaceSQL) postgres() bool { return s.backend == database.PostgreSQL }

// IsPostgres reports whether this WorkspaceSQL targets PostgreSQL.
func (s WorkspaceSQL) IsPostgres() bool { return s.postgres() }

// BinaryCollation returns the SQL binary collation clause for the backend.
func (s WorkspaceSQL) BinaryCollation() string {
	if s.postgres() {
		return ` COLLATE "C"`
	}
	return " COLLATE BINARY"
}

// FloatCast wraps expr in a backend-appropriate floating-point CAST expression.
func (s WorkspaceSQL) FloatCast(expr string) string {
	if s.postgres() {
		return "CAST(" + expr + " AS DOUBLE PRECISION)"
	}
	return "CAST(" + expr + " AS REAL)"
}

// SubstringPos returns a 1-based substring position expression with one needle parameter placeholder.
func (s WorkspaceSQL) SubstringPos(haystackExpr string) string {
	if s.postgres() {
		return "strpos(" + haystackExpr + ",?)"
	}
	return "instr(" + haystackExpr + ",?)"
}

// JSONStringArraySubquery returns a subquery selecting text elements from one JSON array parameter.
func (s WorkspaceSQL) JSONStringArraySubquery() string {
	if s.postgres() {
		return "SELECT jsonb_array_elements_text(CAST(? AS jsonb))"
	}
	return "SELECT value FROM json_each(?)"
}

// SQLiteJSONSetFunc returns the SQLite JSON set function matching the workspace_rows.values binary JSONB storage format.
func (s WorkspaceSQL) SQLiteJSONSetFunc() string { return "jsonb_set" }

// SQLiteJSONRemoveFunc returns the SQLite JSON remove function matching the workspace_rows.values binary JSONB storage format.
func (s WorkspaceSQL) SQLiteJSONRemoveFunc() string { return "jsonb_remove" }

// FieldColumn compiles the value, presence state, emptiness, ordering, and index expressions for field on main alias "r".
func (s WorkspaceSQL) FieldColumn(field model.TableFieldInfo) FieldSQL {
	return s.FieldColumnAt("r", field)
}

// FieldColumnAt compiles the value, presence state, emptiness, ordering, and index expressions for field on SQL table alias.
func (s WorkspaceSQL) FieldColumnAt(alias string, field model.TableFieldInfo) FieldSQL {
	id := string(field.ID)
	column := alias + `."values"`
	key := "'$." + id + "'"
	kind := "json_type(" + column + "," + key + ")"
	value := "json_extract(" + column + "," + key + ")"
	empty := kind + " IS NULL OR " + kind + "='null' OR (" + kind + "='text' AND " + value + "='') OR (" + kind + "='array' AND " + value + "='[]') OR (" + kind + "='object' AND " + value + "='{}')"
	collation := s.BinaryCollation()
	if s.postgres() {
		obj := "(" + column + " -> '" + id + "')"
		kind = "jsonb_typeof(" + obj + ")"
		value = "(" + column + " ->> '" + id + "')"
		empty = obj + ` IS NULL OR ` + obj + ` IN ('null'::jsonb,'""'::jsonb,'[]'::jsonb,'{}'::jsonb)`
		if field.Kind == "number" {
			value = "CASE WHEN " + kind + "='number' THEN CAST(" + value + " AS DOUBLE PRECISION) END"
		}
		if field.Kind == "checkbox" {
			value = "CASE WHEN " + kind + "='boolean' THEN CAST(" + value + " AS BOOLEAN) END"
		}
	} else if field.Kind == "number" {
		value = "CASE WHEN " + kind + " IN ('integer','real') THEN CAST(" + value + " AS REAL) END"
	}
	state := "CASE WHEN " + kind + " IS NULL THEN 0 WHEN " + kind + "='null' THEN 1 ELSE 2 END"
	if !field.Writable {
		value = map[string]string{
			"createdAt": alias + ".created_at",
			"updatedAt": alias + ".updated_at",
			"createdBy": alias + ".created_by",
			"updatedBy": alias + ".updated_by",
		}[field.Kind]
		if alias == "r" {
			state = "CAST(2 AS INTEGER)"
			empty = "FALSE"
		} else {
			state = "CASE WHEN " + alias + ".id IS NULL THEN 0 ELSE 2 END"
			empty = alias + ".id IS NULL"
		}
	}
	text := field.Kind != "number" && field.Kind != "checkbox" && field.Kind != "createdAt" && field.Kind != "updatedAt"
	if text {
		value += collation
	}
	ordered := value
	if field.Kind == "select" {
		var builder strings.Builder
		if len(field.Config.Options) > 0 {
			builder.WriteString("CASE " + value)
			for index, opt := range field.Config.Options {
				fmt.Fprintf(&builder, " WHEN '%s' THEN %d", opt.ID, index)
			}
			builder.WriteString(" END")
			ordered = builder.String()
		} else {
			ordered = "CAST(NULL AS INTEGER)"
		}
	}
	prefix := text && field.Kind != "date" && field.Kind != "select" && field.Kind != "relation" && field.Kind != "file" && field.Kind != "attachment"
	indexed := ordered
	if field.Kind == "select" {
		indexed = value
	} else if prefix {
		indexed = "substr(" + ordered + ",1,64)" + collation
	}
	return FieldSQL{Value: value, State: state, Empty: "(" + empty + ")", Ordered: ordered, Index: indexed, Prefix: prefix}
}

// MultiValueExpandJoin returns a LEFT JOIN clause expanding a JSON array field into one row per element,
// and the SQL expression for the expanded text value.
func (s WorkspaceSQL) MultiValueExpandJoin(sourceAlias string, field model.TableFieldInfo, expandAlias string) (joinSQL, valExpr string) {
	id := string(field.ID)
	col := sourceAlias + `."values"`
	if s.postgres() {
		joinSQL = "LEFT JOIN LATERAL jsonb_array_elements_text(CASE WHEN jsonb_typeof(" + col + " -> '" + id + "') = 'array' THEN " + col + " -> '" + id + "' ELSE '[]'::jsonb END) AS " + expandAlias + "(val) ON TRUE"
		valExpr = expandAlias + ".val" + s.BinaryCollation()
		return joinSQL, valExpr
	}
	joinSQL = "LEFT JOIN json_each(CASE WHEN json_type(" + col + ", '$." + id + "') = 'array' THEN json_extract(" + col + ", '$." + id + "') ELSE '[]' END) AS " + expandAlias + " ON TRUE"
	valExpr = expandAlias + ".value" + s.BinaryCollation()
	return joinSQL, valExpr
}

// SearchMatch returns a host-compiled object predicate; paths and terms are parameters, never query syntax.
// A single fragment uses the native intersection. Split objects use per-term probes, materialized separately on PostgreSQL to preserve GIN index scans.
func (s WorkspaceSQL) SearchMatch(keyExpr string, terms []string, field string) (string, []any) {
	encoded := make([]string, len(terms))
	for i, term := range terms {
		encoded[i] = lexical.Encode(term)
	}
	match := func(alias, query string) (string, []any) {
		predicate := alias + ".id IN (SELECT rowid FROM search_fts WHERE search_fts MATCH ?)"
		if s.postgres() {
			predicate = alias + ".vector @@ to_tsquery('simple',?)"
		}
		args := []any{query}
		if field != "" {
			predicate += " AND " + alias + ".field = ?"
			args = append(args, field)
		}
		return predicate, args
	}
	join := " AND "
	if s.postgres() {
		join = " & "
	}
	predicate, args := match("f", strings.Join(encoded, join))
	objects := "SELECT f.object_key FROM search_fragments f WHERE " + predicate
	if len(terms) > 1 {
		first, values := match("f", encoded[0])
		split := "SELECT f.object_key FROM search_fragments f WHERE " + first + " AND EXISTS (SELECT 1 FROM search_fragments sibling WHERE sibling.object_key=f.object_key AND sibling.id<>f.id)"
		args = append(args, values...)
		if s.postgres() {
			ctes := []string{"split AS MATERIALIZED (" + split + ")"}
			filters := []string{}
			for i, term := range encoded[1:] {
				part, values := match("a", term)
				name := fmt.Sprintf("term_%d", i)
				ctes = append(ctes, name+" AS MATERIALIZED (SELECT a.object_key FROM search_fragments a WHERE EXISTS (SELECT 1 FROM split) AND "+part+")")
				filters = append(filters, "object_key IN (SELECT object_key FROM "+name+")")
				args = append(args, values...)
			}
			_, sameArgs := match("f", strings.Join(encoded, join))
			args = append(args[len(sameArgs):], sameArgs...)
			objects = "WITH " + strings.Join(ctes, ",") + " " + objects + " UNION SELECT object_key FROM split WHERE " + strings.Join(filters, " AND ")
		} else {
			for _, term := range encoded[1:] {
				part := "EXISTS (SELECT 1 FROM search_fts WHERE search_fts.rowid=a.id AND search_fts MATCH ?)"
				args = append(args, term)
				if field != "" {
					part += " AND a.field = ?"
					args = append(args, field)
				}
				split += " AND EXISTS (SELECT 1 FROM search_fragments a WHERE a.object_key=f.object_key AND " + part + ")"
			}
			objects += " UNION " + split
		}
	}
	return keyExpr + " IN (" + objects + ")", args
}

// WorkspaceIndexName returns the deterministic physical index name for a table index.
func WorkspaceIndexName(tableID base.WorkspaceNodeID, name string) string {
	return "wsi_" + workspaceNameDigest(string(tableID) + "\x00" + name)[:32]
}

func (s WorkspaceSQL) orderedIndexSpec(tableID base.WorkspaceNodeID, index WorkspaceIndex) (string, orderedIndexSpec) {
	parts := make([]string, 0, 2*len(index.Fields)+1)
	var meaning strings.Builder
	for _, field := range index.Fields {
		col := s.FieldColumn(field)
		fmt.Fprintf(&meaning, "%s:%t:%t:%s;", field.Kind, field.Config.Format == "integer", field.Config.WithTime, field.Config.Table)
		for _, expr := range []string{col.State, col.Index} {
			parts = append(parts, "("+strings.ReplaceAll(expr, "r.", "")+")")
		}
	}
	parts = append(parts, "id"+s.BinaryCollation())
	name := WorkspaceIndexName(tableID, index.Name)
	ddl := "CREATE INDEX " + name + " ON workspace_rows (" + strings.Join(parts, ",") + ") WHERE table_id = '" + string(tableID) + "'"
	return name, orderedIndexSpec{ddl: ddl, semantics: meaning.String()}
}

func (s WorkspaceSQL) orderedIndexSpecs(tableID base.WorkspaceNodeID, indexes []WorkspaceIndex) map[string]orderedIndexSpec {
	out := make(map[string]orderedIndexSpec, len(indexes))
	for _, index := range indexes {
		name, spec := s.orderedIndexSpec(tableID, index)
		out[name] = spec
	}
	return out
}

// OrderedIndexEqual reports whether two definitions of the same table index produce the same physical index and semantics.
func (s WorkspaceSQL) OrderedIndexEqual(tableID base.WorkspaceNodeID, before, after WorkspaceIndex) bool {
	oldName, oldSpec := s.orderedIndexSpec(tableID, before)
	newName, newSpec := s.orderedIndexSpec(tableID, after)
	return oldName == newName && oldSpec == newSpec
}

// SyncOrderedIndexes drops obsolete ordered indexes and creates new or changed ones inside the transaction.
func (w *WorkspaceTx) SyncOrderedIndexes(tableID base.WorkspaceNodeID, before, after []WorkspaceIndex) error {
	sql := w.SQL()
	old := sql.orderedIndexSpecs(tableID, before)
	next := sql.orderedIndexSpecs(tableID, after)
	for _, name := range slices.Sorted(maps.Keys(old)) {
		if next[name] != old[name] {
			if err := w.tx.Exec("DROP INDEX " + name).Error; err != nil {
				return err
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(next)) {
		if old[name] != next[name] {
			if err := w.tx.Exec(next[name].ddl).Error; err != nil {
				return err
			}
		}
	}
	return nil
}
