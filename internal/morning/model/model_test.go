package model

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"reflect"
	"strings"
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/pkg/database/sqltype"
)

func TestPersistenceTextDomain(t *testing.T) {
	t.Parallel()
	for _, value := range []interface{ Validate() error }{Channel{ChannelType: "mock", AccountID: "demo", Name: "a\x00b"}, Contact{ID: "alice", Name: "a\x00b"}, Group{ID: "room", Announcement: "a\x00b"}, GroupMember{GroupID: "room", ContactID: "alice", NickName: "a\x00b"}} {
		if err := value.Validate(); err == nil {
			t.Fatalf("accepted PostgreSQL-incompatible text: %#v", value)
		}
	}
}

func TestEntityPayloadShapeAndSize(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{`[]`, `null`, `"text"`, `{"text":"` + strings.Repeat("a", base.MaxPayloadBytes) + `"}`} {
		payload, err := sqltype.ParseJSON([]byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		for _, value := range []interface{ Validate() error }{
			Channel{ChannelType: "mock", AccountID: "demo", Payload: payload},
			Contact{ID: "c", Payload: payload},
			Group{ID: "g", Payload: payload},
			GroupMember{GroupID: "g", ContactID: "c", Payload: payload},
			Session{ID: "s", Payload: payload},
		} {
			if err := value.Validate(); err == nil {
				t.Fatalf("%T accepted non-object or oversized payload", value)
			}
		}
	}
}

func TestMessageSizeCountsJSONEscapes(t *testing.T) {
	t.Parallel()
	plain := Message{Content: strings.Repeat("x", 16)}
	escaped := Message{Content: strings.Repeat("\n", 16)}
	if escaped.Size() < plain.Size()+len(escaped.Content) {
		t.Fatalf("newline content must be counted with its escape bytes: plain=%d escaped=%d", plain.Size(), escaped.Size())
	}
	control := Message{Content: strings.Repeat("\x01", 16)}
	if control.Size() < plain.Size()+5*len(control.Content) {
		t.Fatalf("control characters must count six bytes each: control=%d", control.Size())
	}
	items := make([]Message, 6)
	for i := range items {
		items[i] = Message{ID: "message", Content: strings.Repeat("\x01", 128<<10)}
	}
	fit := MessagePageFit(items)
	if fit >= len(items) || fit < 1 {
		t.Fatalf("escaped page fit = %d", fit)
	}
	total := 0
	for _, item := range items[:fit] {
		total += item.Size()
	}
	if total > MaxPageBytes {
		t.Fatalf("page over budget: %d", total)
	}
}

func TestNoAnonymousStructEmbedding(t *testing.T) {
	t.Parallel()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, entry.Name(), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.TYPE {
				continue
			}
			for _, spec := range gen.Specs {
				ts := spec.(*ast.TypeSpec)
				st, ok := ts.Type.(*ast.StructType)
				if !ok {
					continue
				}
				for _, field := range st.Fields.List {
					if len(field.Names) == 0 {
						t.Errorf("%s:%d: struct %s has anonymous embedded field", entry.Name(), fset.Position(field.Pos()).Line, ts.Name.Name)
					}
				}
			}
		}
	}
}

func TestPersistedModelTagsAndStorageUsage(t *testing.T) {
	t.Parallel()
	usageType := reflect.TypeFor[StorageUsage]()
	for field := range usageType.Fields() {
		if tag, ok := field.Tag.Lookup("gorm"); ok {
			t.Errorf("non-persisted StorageUsage.%s must not declare gorm tag %q", field.Name, tag)
		}
	}
	for _, typ := range []reflect.Type{
		reflect.TypeFor[PluginPoolBinding](),
		reflect.TypeFor[RunAssignment](),
		reflect.TypeFor[ChatRunDelivery](),
		reflect.TypeFor[WorkspaceTableView](),
	} {
		for field := range typ.Fields() {
			if !field.IsExported() {
				continue
			}
			if tag := field.Tag.Get("json"); tag == "" {
				t.Errorf("persisted %s.%s missing json tag", typ.Name(), field.Name)
			}
		}
	}
	for _, tc := range []struct {
		typ   reflect.Type
		field string
	}{
		{reflect.TypeFor[APIKey](), "Admin"},
		{reflect.TypeFor[APIKey](), "ReadOnly"},
		{reflect.TypeFor[APIKey](), "ChannelAccess"},
		{reflect.TypeFor[APIKey](), "MorningAccess"},
		{reflect.TypeFor[RunAssignment](), "Recorded"},
	} {
		field, ok := tc.typ.FieldByName(tc.field)
		if !ok {
			t.Fatalf("missing field %s.%s", tc.typ.Name(), tc.field)
		}
		if gormTag := field.Tag.Get("gorm"); !strings.Contains(gormTag, "type:boolean") {
			t.Errorf("%s.%s gorm tag %q missing type:boolean", tc.typ.Name(), tc.field, gormTag)
		}
	}
}

func TestExpandedModelWireJSON(t *testing.T) {
	t.Parallel()
	assertKeys := func(t *testing.T, value any, want ...string) {
		t.Helper()
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		var obj map[string]jsontext.Value
		if err := json.Unmarshal(raw, &obj); err != nil {
			t.Fatal(err)
		}
		for _, key := range want {
			if _, ok := obj[key]; !ok {
				t.Errorf("%T JSON missing top-level key %q in %s", value, key, raw)
			}
		}
	}
	snap := PluginSnapshot{Package: "pkg", Name: "fn", Pool: WorkspaceBinding{NodeID: "node_1"}}
	assertKeys(t, snap, "package", "name", "pool")

	bound := BoundAutomationAction{}
	bound.Tool = "pkg.fn"
	bound.Kind = "tool"
	bound.Pool = WorkspaceBinding{NodeID: "node_1"}
	assertKeys(t, bound, "tool", "kind", "pool")

	sub := SubmessageData{Name: "tool"}
	sub.ScriptReceiptID = "call_1"
	assertKeys(t, sub, "name", "scriptReceiptID")

	fi := TableFieldInfo{Writable: true}
	fi.ID = "field_1"
	fi.Name = "Title"
	fi.Kind = "text"
	assertKeys(t, fi, "id", "name", "kind", "writable")

	imp := TableImpact{Kind: "preview"}
	imp.Action = "convertField"
	assertKeys(t, imp, "kind", "action", "counts")

	tv := TableView{ID: "view_1", Name: "All"}
	tv.Layout = "table"
	assertKeys(t, tv, "id", "name", "layout")

	opt := WorkspaceCreatedOption{FieldID: "field_1"}
	opt.ID = "opt_1"
	opt.Name = "Open"
	opt.Color = "blue"
	assertKeys(t, opt, "fieldID", "id", "name", "color")
}
