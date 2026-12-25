package db_test

import (
	"crypto/sha256"
	"encoding/hex"
	"reflect"
	"strings"
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/lexical"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/database"
)

func TestWorkspaceSQLPrimitives(t *testing.T) {
	t.Parallel()
	sqlite := db.NewWorkspaceSQL(database.SQLite)
	pg := db.NewWorkspaceSQL(database.PostgreSQL)

	if got, want := sqlite.BinaryCollation(), " COLLATE BINARY"; got != want {
		t.Fatalf("sqlite BinaryCollation = %q, want %q", got, want)
	}
	if got, want := pg.BinaryCollation(), ` COLLATE "C"`; got != want {
		t.Fatalf("postgres BinaryCollation = %q, want %q", got, want)
	}
	if got, want := sqlite.FloatCast("x"), "CAST(x AS REAL)"; got != want {
		t.Fatalf("sqlite FloatCast = %q, want %q", got, want)
	}
	if got, want := pg.FloatCast("x"), "CAST(x AS DOUBLE PRECISION)"; got != want {
		t.Fatalf("postgres FloatCast = %q, want %q", got, want)
	}
	if got, want := sqlite.SubstringPos("r.title"), "instr(r.title,?)"; got != want {
		t.Fatalf("sqlite SubstringPos = %q, want %q", got, want)
	}
	if got, want := pg.SubstringPos("r.title"), "strpos(r.title,?)"; got != want {
		t.Fatalf("postgres SubstringPos = %q, want %q", got, want)
	}
	if got, want := sqlite.JSONStringArraySubquery(), "SELECT value FROM json_each(?)"; got != want {
		t.Fatalf("sqlite JSONStringArraySubquery = %q, want %q", got, want)
	}
	if got, want := pg.JSONStringArraySubquery(), "SELECT jsonb_array_elements_text(CAST(? AS jsonb))"; got != want {
		t.Fatalf("postgres JSONStringArraySubquery = %q, want %q", got, want)
	}
}

func TestWorkspaceSQLFieldColumn(t *testing.T) {
	t.Parallel()
	fid := base.WorkspaceFieldID("fld_01test00000000000000000000")
	optA := base.WorkspaceOptionID("opt_01a00000000000000000000000")
	optB := base.WorkspaceOptionID("opt_01b00000000000000000000000")

	sqlite := db.NewWorkspaceSQL(database.SQLite)
	pg := db.NewWorkspaceSQL(database.PostgreSQL)

	textField := model.TableFieldInfo{
		ID: fid, Kind: "text",
		Writable: true,
	}
	wantSQLiteText := db.FieldSQL{
		Value:   `json_extract(r."values",'$.fld_01test00000000000000000000') COLLATE BINARY`,
		State:   `CASE WHEN json_type(r."values",'$.fld_01test00000000000000000000') IS NULL THEN 0 WHEN json_type(r."values",'$.fld_01test00000000000000000000')='null' THEN 1 ELSE 2 END`,
		Empty:   `(json_type(r."values",'$.fld_01test00000000000000000000') IS NULL OR json_type(r."values",'$.fld_01test00000000000000000000')='null' OR (json_type(r."values",'$.fld_01test00000000000000000000')='text' AND json_extract(r."values",'$.fld_01test00000000000000000000')='') OR (json_type(r."values",'$.fld_01test00000000000000000000')='array' AND json_extract(r."values",'$.fld_01test00000000000000000000')='[]') OR (json_type(r."values",'$.fld_01test00000000000000000000')='object' AND json_extract(r."values",'$.fld_01test00000000000000000000')='{}'))`,
		Ordered: `json_extract(r."values",'$.fld_01test00000000000000000000') COLLATE BINARY`,
		Index:   `substr(json_extract(r."values",'$.fld_01test00000000000000000000') COLLATE BINARY,1,64) COLLATE BINARY`,
		Prefix:  true,
	}
	if got := sqlite.FieldColumn(textField); got != wantSQLiteText {
		t.Fatalf("sqlite text FieldColumn:\ngot:  %+v\nwant: %+v", got, wantSQLiteText)
	}
	wantPGText := db.FieldSQL{
		Value:   `(r."values" ->> 'fld_01test00000000000000000000') COLLATE "C"`,
		State:   `CASE WHEN jsonb_typeof((r."values" -> 'fld_01test00000000000000000000')) IS NULL THEN 0 WHEN jsonb_typeof((r."values" -> 'fld_01test00000000000000000000'))='null' THEN 1 ELSE 2 END`,
		Empty:   `((r."values" -> 'fld_01test00000000000000000000') IS NULL OR (r."values" -> 'fld_01test00000000000000000000') IN ('null'::jsonb,'""'::jsonb,'[]'::jsonb,'{}'::jsonb))`,
		Ordered: `(r."values" ->> 'fld_01test00000000000000000000') COLLATE "C"`,
		Index:   `substr((r."values" ->> 'fld_01test00000000000000000000') COLLATE "C",1,64) COLLATE "C"`,
		Prefix:  true,
	}
	if got := pg.FieldColumn(textField); got != wantPGText {
		t.Fatalf("postgres text FieldColumn:\ngot:  %+v\nwant: %+v", got, wantPGText)
	}

	numField := model.TableFieldInfo{
		ID: fid, Kind: "number",
		Writable: true,
	}
	if got, want := sqlite.FieldColumn(numField).Value, `CASE WHEN json_type(r."values",'$.fld_01test00000000000000000000') IN ('integer','real') THEN CAST(json_extract(r."values",'$.fld_01test00000000000000000000') AS REAL) END`; got != want {
		t.Fatalf("sqlite number Value = %q, want %q", got, want)
	}
	if got, want := pg.FieldColumn(numField).Value, `CASE WHEN jsonb_typeof((r."values" -> 'fld_01test00000000000000000000'))='number' THEN CAST((r."values" ->> 'fld_01test00000000000000000000') AS DOUBLE PRECISION) END`; got != want {
		t.Fatalf("postgres number Value = %q, want %q", got, want)
	}
	if sqlite.FieldColumn(numField).Prefix || pg.FieldColumn(numField).Prefix {
		t.Fatal("number field must not use prefix index")
	}

	checkField := model.TableFieldInfo{
		ID: fid, Kind: "checkbox",
		Writable: true,
	}
	if got, want := pg.FieldColumn(checkField).Value, `CASE WHEN jsonb_typeof((r."values" -> 'fld_01test00000000000000000000'))='boolean' THEN CAST((r."values" ->> 'fld_01test00000000000000000000') AS BOOLEAN) END`; got != want {
		t.Fatalf("postgres checkbox Value = %q, want %q", got, want)
	}
	if got, want := sqlite.FieldColumn(checkField).Value, `json_extract(r."values",'$.fld_01test00000000000000000000')`; got != want {
		t.Fatalf("sqlite checkbox Value = %q, want %q", got, want)
	}

	selectField := model.TableFieldInfo{
		ID:   fid,
		Kind: "select",
		Config: model.TableFieldConfig{
			Options: []model.TableOption{{ID: optA, Name: "A"}, {ID: optB, Name: "B"}},
		},
		Writable: true,
	}
	gotSelSQLite := sqlite.FieldColumn(selectField)
	wantSelSQLiteOrdered := `CASE json_extract(r."values",'$.fld_01test00000000000000000000') COLLATE BINARY WHEN 'opt_01a00000000000000000000000' THEN 0 WHEN 'opt_01b00000000000000000000000' THEN 1 END`
	wantSelSQLiteIndex := `json_extract(r."values",'$.fld_01test00000000000000000000') COLLATE BINARY`
	if gotSelSQLite.Ordered != wantSelSQLiteOrdered || gotSelSQLite.Index != wantSelSQLiteIndex || gotSelSQLite.Prefix {
		t.Fatalf("sqlite select FieldColumn = %+v", gotSelSQLite)
	}
	gotSelPG := pg.FieldColumn(selectField)
	wantSelPGOrdered := `CASE (r."values" ->> 'fld_01test00000000000000000000') COLLATE "C" WHEN 'opt_01a00000000000000000000000' THEN 0 WHEN 'opt_01b00000000000000000000000' THEN 1 END`
	wantSelPGIndex := `(r."values" ->> 'fld_01test00000000000000000000') COLLATE "C"`
	if gotSelPG.Ordered != wantSelPGOrdered || gotSelPG.Index != wantSelPGIndex || gotSelPG.Prefix {
		t.Fatalf("postgres select FieldColumn = %+v", gotSelPG)
	}

	emptySelect := model.TableFieldInfo{
		ID: fid, Kind: "select",
		Writable: true,
	}
	if got := sqlite.FieldColumn(emptySelect).Ordered; got != "CAST(NULL AS INTEGER)" {
		t.Fatalf("empty select Ordered = %q", got)
	}
	if got := pg.FieldColumn(emptySelect).Ordered; got != "CAST(NULL AS INTEGER)" {
		t.Fatalf("postgres empty select Ordered = %q", got)
	}

	for _, kind := range []string{"date", "relation", "file"} {
		f := model.TableFieldInfo{ID: fid, Kind: kind, Writable: true}
		if sqlite.FieldColumn(f).Prefix || pg.FieldColumn(f).Prefix {
			t.Fatalf("%s field must not use prefix index", kind)
		}
	}

	createdAt := model.TableFieldInfo{ID: fid, Kind: "createdAt", Writable: false}
	if got := sqlite.FieldColumn(createdAt); got.Value != "r.created_at" || got.State != "CAST(2 AS INTEGER)" || got.Empty != "(FALSE)" || got.Prefix {
		t.Fatalf("createdAt FieldColumn = %+v", got)
	}
	createdBy := model.TableFieldInfo{ID: fid, Kind: "createdBy", Writable: false}
	if got := pg.FieldColumn(createdBy); got.Value != `r.created_by COLLATE "C"` || got.State != "CAST(2 AS INTEGER)" || got.Empty != "(FALSE)" || !got.Prefix || got.Index != `substr(r.created_by COLLATE "C",1,64) COLLATE "C"` {
		t.Fatalf("postgres createdBy FieldColumn = %+v", got)
	}
}

func TestWorkspaceSQLSearchMatch(t *testing.T) {
	t.Parallel()
	sqlite := db.NewWorkspaceSQL(database.SQLite)
	pg := db.NewWorkspaceSQL(database.PostgreSQL)

	tokA := lexical.Encode("alpha")
	tokB := lexical.Encode("beta")

	sqlOne, argsOne := sqlite.SearchMatch("o.key", []string{"alpha"}, "")
	wantSQLiteOne := "o.key IN (SELECT f.object_key FROM search_fragments f WHERE f.id IN (SELECT rowid FROM search_fts WHERE search_fts MATCH ?))"
	if sqlOne != wantSQLiteOne || !reflect.DeepEqual(argsOne, []any{tokA}) {
		t.Fatalf("sqlite single SearchMatch:\nsql:  %s\nargs: %#v", sqlOne, argsOne)
	}

	pgOne, pgArgsOne := pg.SearchMatch("o.key", []string{"alpha"}, "fld_1")
	wantPGOne := "o.key IN (SELECT f.object_key FROM search_fragments f WHERE f.vector @@ to_tsquery('simple',?) AND f.field = ?)"
	if pgOne != wantPGOne || !reflect.DeepEqual(pgArgsOne, []any{tokA, "fld_1"}) {
		t.Fatalf("postgres single SearchMatch:\nsql:  %s\nargs: %#v", pgOne, pgArgsOne)
	}

	sqlMulti, argsMulti := sqlite.SearchMatch("r.id", []string{"alpha", "beta"}, "fld_1")
	if !strings.Contains(sqlMulti, " UNION ") || !reflect.DeepEqual(argsMulti, []any{tokA + " AND " + tokB, "fld_1", tokA, "fld_1", tokB, "fld_1"}) {
		t.Fatalf("sqlite multi SearchMatch:\nsql:  %s\nargs: %#v", sqlMulti, argsMulti)
	}

	pgMulti, pgArgsMulti := pg.SearchMatch("r.id", []string{"alpha", "beta"}, "fld_1")
	if !strings.HasPrefix(pgMulti, "r.id IN (WITH split AS MATERIALIZED (") || !strings.Contains(pgMulti, "term_0 AS MATERIALIZED (") {
		t.Fatalf("postgres multi SearchMatch missing materialized CTE: %s", pgMulti)
	}
	wantPGMultiArgs := []any{tokA, "fld_1", tokB, "fld_1", tokA + " & " + tokB, "fld_1"}
	if !reflect.DeepEqual(pgArgsMulti, wantPGMultiArgs) {
		t.Fatalf("postgres multi SearchMatch args = %#v, want %#v", pgArgsMulti, wantPGMultiArgs)
	}
}

func TestWorkspaceIndexNameAndEquality(t *testing.T) {
	t.Parallel()
	tableID := base.WorkspaceNodeID("wsn_01test00000000000000000000")
	sum := sha256.Sum256([]byte(string(tableID) + "\x00size"))
	wantName := "wsi_" + hex.EncodeToString(sum[:])[:32]
	if got := db.WorkspaceIndexName(tableID, "size"); got != wantName {
		t.Fatalf("WorkspaceIndexName = %q, want %q", got, wantName)
	}

	fid := base.WorkspaceFieldID("fld_01test00000000000000000000")
	optA := base.WorkspaceOptionID("opt_01a00000000000000000000000")
	optB := base.WorkspaceOptionID("opt_01b00000000000000000000000")

	baseSel := db.WorkspaceIndex{
		Name: "status",
		Fields: []model.TableFieldInfo{{
			ID: fid, Kind: "select", Config: model.TableFieldConfig{Options: []model.TableOption{{ID: optA, Name: "A"}, {ID: optB, Name: "B"}}},
			Writable: true,
		}},
	}
	reorderedSel := db.WorkspaceIndex{
		Name: "status",
		Fields: []model.TableFieldInfo{{
			ID: fid, Kind: "select", Config: model.TableFieldConfig{Options: []model.TableOption{{ID: optB, Name: "B"}, {ID: optA, Name: "A"}}},
			Writable: true,
		}},
	}
	numFloat := db.WorkspaceIndex{
		Name:   "score",
		Fields: []model.TableFieldInfo{{ID: fid, Kind: "number", Writable: true}},
	}
	numInt := db.WorkspaceIndex{
		Name:   "score",
		Fields: []model.TableFieldInfo{{ID: fid, Kind: "number", Config: model.TableFieldConfig{Format: "integer"}, Writable: true}},
	}

	for _, backend := range []database.Backend{database.SQLite, database.PostgreSQL} {
		sql := db.NewWorkspaceSQL(backend)
		if !sql.OrderedIndexEqual(tableID, baseSel, baseSel) {
			t.Fatalf("%s: identical index reported unequal", backend)
		}
		if !sql.OrderedIndexEqual(tableID, baseSel, reorderedSel) {
			t.Fatalf("%s: reordered select options must remain index-equal (zero DDL rebuild)", backend)
		}
		if sql.OrderedIndexEqual(tableID, numFloat, numInt) {
			t.Fatalf("%s: integer format change reported equal", backend)
		}
	}
}

func TestWorkspaceTxSyncOrderedIndexes(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		tableID := base.NewWorkspaceNodeID()
		fid := base.NewWorkspaceFieldID()
		optA := base.NewWorkspaceOptionID()
		optB := base.NewWorkspaceOptionID()

		idxName := db.WorkspaceIndexName(tableID, "status")
		indexDef := func(name string) string {
			t.Helper()
			query := "SELECT COALESCE(sql,'') FROM sqlite_master WHERE type='index' AND name=?"
			if h.Backend() == database.PostgreSQL {
				query = "SELECT COALESCE(indexdef,'') FROM pg_indexes WHERE schemaname=current_schema() AND indexname=?"
			}
			var def string
			if err := h.Read().Raw(query, name).Scan(&def).Error; err != nil {
				t.Fatal(err)
			}
			return def
		}
		indexExists := func(name string) bool {
			t.Helper()
			return indexDef(name) != ""
		}

		first := []db.WorkspaceIndex{{
			Name: "status",
			Fields: []model.TableFieldInfo{{
				ID: fid, Kind: "select", Config: model.TableFieldConfig{Options: []model.TableOption{{ID: optA, Name: "A"}, {ID: optB, Name: "B"}}},
				Writable: true,
			}},
		}}
		if err := store.WorkspaceWrite(t.Context(), func(tx *db.WorkspaceTx) error {
			if h.Backend() == database.PostgreSQL && tx.SQL().BinaryCollation() != ` COLLATE "C"` {
				t.Fatalf("unexpected postgres collation: %q", tx.SQL().BinaryCollation())
			}
			if h.Backend() == database.SQLite && tx.SQL().BinaryCollation() != " COLLATE BINARY" {
				t.Fatalf("unexpected sqlite collation: %q", tx.SQL().BinaryCollation())
			}
			return tx.SyncOrderedIndexes(tableID, nil, first)
		}); err != nil {
			t.Fatal(err)
		}
		initialDef := indexDef(idxName)
		if initialDef == "" || strings.Contains(initialDef, string(optA)) || strings.Contains(initialDef, string(optB)) {
			t.Fatalf("expected physical select index %s to index raw optionID without CASE option literals, got: %s", idxName, initialDef)
		}

		reordered := []db.WorkspaceIndex{{
			Name: "status",
			Fields: []model.TableFieldInfo{{
				ID: fid, Kind: "select", Config: model.TableFieldConfig{Options: []model.TableOption{{ID: optB, Name: "B"}, {ID: optA, Name: "A"}}},
				Writable: true,
			}},
		}}
		if err := store.WorkspaceWrite(t.Context(), func(tx *db.WorkspaceTx) error {
			return tx.SyncOrderedIndexes(tableID, first, reordered)
		}); err != nil {
			t.Fatal(err)
		}
		rebuiltDef := indexDef(idxName)
		if rebuiltDef != initialDef {
			t.Fatalf("expected select option reorder to preserve identical physical index %s, before=%s after=%s", idxName, initialDef, rebuiltDef)
		}

		if err := store.WorkspaceWrite(t.Context(), func(tx *db.WorkspaceTx) error {
			return tx.SyncOrderedIndexes(tableID, reordered, nil)
		}); err != nil {
			t.Fatal(err)
		}
		if indexExists(idxName) {
			t.Fatalf("expected physical index %s dropped", idxName)
		}
	})
}
