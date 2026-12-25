package table

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strings"
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
)

func encode(t *testing.T, v any) jsontext.Value {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestExactScalarCells(t *testing.T) {
	s := create(t, `{"fields":[{"name":"price","kind":"number"},{"name":"won","kind":"checkbox"},{"name":"link","kind":"url"}]}`)
	for _, test := range []struct{ field, input, want string }{{"price", `"12"`, "12"}, {"price", `"3.50"`, "3.5"}, {"price", `-0`, "0"}, {"price", `-15`, "-15"}, {"won", "false", "false"}, {"link", `"mailto:sales@example.org"`, `"mailto:sales@example.org"`}, {"link", `"javascript:example"`, `"javascript:example"`}} {
		v, err := s.Cell(test.field, jsontext.Value(test.input), nil, "/set/value")
		if err == nil {
			v, err = s.PublicCell(test.field, v)
		}
		if err != nil || string(v) != test.want {
			t.Errorf("%s %s: %s %v", test.field, test.input, v, err)
		}
	}
	for _, bad := range []string{`"about 12"`, `9007199254740993`, `1e-400`, `0.10000000000000001`, `" 12"`, `"+12"`, `"0x12"`} {
		_, err := s.Cell("price", jsontext.Value(bad), nil, "/set/price")
		checkError(t, err, "invalid_number", "/set/price")
	}
	_, err := s.Cell("won", jsontext.Value(`"false"`), nil, "/set/won")
	checkError(t, err, "invalid_value", "/set/won")
}

func TestNoMethodSpecificRowLimits(t *testing.T) {
	s := create(t, `{"fields":[{"name":"title","kind":"text","primary":true},{"name":"note","kind":"text"},{"name":"refs","kind":"text"}]}`)
	message := "morning://channels/" + string(base.NewChannelID()) + "/sessions/room/messages/1"
	row, err := s.ValidateRow(encode(t, map[string]any{"title": "", "note": strings.Repeat("a", 201), "refs": message}), nil, "")
	if err != nil {
		t.Fatal(err)
	}
	rowID := base.NewWorkspaceRowID()
	title, err := s.Title(model.WorkspaceRow{ID: rowID, Values: row}, nil)
	if err != nil || title != string(rowID) {
		t.Fatalf("blank primary title: %q %v", title, err)
	}
}
