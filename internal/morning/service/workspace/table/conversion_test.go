package table

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
)

func TestConversionMatrix(t *testing.T) {
	t.Parallel()
	snap := create(t, "")
	lib := library{target: snap, row: base.NewWorkspaceRowID(), file: base.NewWorkspaceNodeID()}
	fid := snap.Definition().Fields[0].ID
	option := model.TableOption{ID: base.NewWorkspaceOptionID(), Name: "12", Color: "red"}
	dict := model.TableFieldConfig{Options: []model.TableOption{option}}
	stamp := "2026-01-02T00:00:00.000000000Z"
	kinds := []string{"text", "number", "checkbox", "date", "select", "multiSelect", "url", "file", "relation", "createdAt", "updatedAt", "createdBy", "updatedBy"}
	values := []any{"12", 12, true, "2026-01-02", option.ID, []any{option.ID}, "/not/a/URL", lib.file, lib.row, stamp, stamp, "actor", "actor"}
	labels := []string{"12", "12.00", "true", "2026-01-02", "12", `["12"]`, "/not/a/URL", "/data/note.md", "Customer 1", "", "", "actor", "actor"}
	fields := make([]model.TableField, len(kinds))
	for i, k := range kinds {
		fields[i] = model.TableField{ID: fid, Kind: k}
		switch k {
		case "select", "multiSelect":
			fields[i].Config = dict
		case "number":
			fields[i].Config = model.TableFieldConfig{Format: "plain", Decimals: jsontext.Value("2")}
		case "relation":
			fields[i].Config.Table = snap.ID()
		}
	}
	for source, from := range fields {
		input, err := json.Marshal(values[source])
		if err != nil {
			t.Fatal(err)
		}
		for target, to := range fields {
			if AuditKind(to.Kind) {
				continue
			}
			c := snap.Conversion(from, to)
			out, reason, err := c.Value(input, lib, lib, "")
			if err != nil {
				t.Errorf("%s to %s: %v", from.Kind, to.Kind, err)
				continue
			}
			exists := source == target || to.Kind == "text" || from.Kind == "text" && (to.Kind == "number" || to.Kind == "select") || from.Kind == "select" && to.Kind == "multiSelect" || from.Kind == "multiSelect" && to.Kind == "select"
			if (out != nil) != exists {
				t.Errorf("%s to %s: %s (%s)", from.Kind, to.Kind, out, reason)
			}
			if to.Kind == "text" && labels[source] != "" {
				want, err := json.Marshal(labels[source])
				if err != nil || !bytes.Equal(out, want) {
					t.Errorf("%s display: %s, want %s", from.Kind, out, want)
				}
			}
		}
	}
	for _, tc := range []struct {
		from, to model.TableField
		input    string
		missing  bool
	}{{model.TableField{Kind: "number"}, model.TableField{Kind: "number", Config: model.TableFieldConfig{Format: "integer"}}, "3.5", true}, {model.TableField{Kind: "date"}, model.TableField{Kind: "date", Config: model.TableFieldConfig{WithTime: true}}, `"2026-01-02"`, true}, {fields[8], model.TableField{Kind: "relation", Config: model.TableFieldConfig{Table: base.NewWorkspaceNodeID()}}, `"` + string(lib.row) + `"`, true}, {model.TableField{Kind: "relation", Config: model.TableFieldConfig{Table: snap.ID(), Multiple: true}}, fields[8], `["` + string(lib.row) + `","` + string(lib.row) + `"]`, true}, {model.TableField{Kind: "relation", Config: model.TableFieldConfig{Table: snap.ID(), Multiple: true}}, fields[8], `[]`, true}, {fields[8], model.TableField{Kind: "relation", Config: model.TableFieldConfig{Table: snap.ID(), Multiple: true}}, `"` + string(lib.row) + `"`, false}} {
		out, _, err := snap.Conversion(tc.from, tc.to).Value(jsontext.Value(tc.input), lib, lib, "")
		if err != nil || (out == nil) != tc.missing {
			t.Fatalf("config conversion %+v: %s %v", tc, out, err)
		}
	}
}
