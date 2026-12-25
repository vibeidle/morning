package table

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
)

func TestTimedCellsPortableAcrossHostZones(t *testing.T) {
	s := create(t, `{"fields":[{"name":"Expiry","kind":"date","config":{"withTime":true}}]}`)
	fieldID := s.Fields()[0].ID
	shanghai, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	previous := time.Local
	t.Cleanup(func() { time.Local = previous })
	for _, test := range []struct {
		input string
		zone  *time.Location
	}{
		{"0000-01-01T23:59:00Z", time.FixedZone("west", -23*3600-59*60)},
		{"9999-12-31T00:00:59.999999999Z", time.FixedZone("east", 23*3600+59*60)},
		{"1800-01-01T00:00:00.123456789Z", shanghai},
	} {
		time.Local = time.UTC
		stored, err := s.ValidateRow(encode(t, map[string]string{"Expiry": test.input}), nil, "/values")
		if err != nil {
			t.Errorf("portable instant %s rejected: %v", test.input, err)
			continue
		}
		time.Local = test.zone
		read, _, err := s.ProjectRow(model.WorkspaceRow{Values: stored}, nil, false, "id", nil)
		if err != nil {
			t.Errorf("stored %s cannot be read in %s: %v", test.input, test.zone, err)
			continue
		}
		var got time.Time
		if err := json.Unmarshal(read.Values[string(fieldID)], &got); err != nil {
			t.Fatal(err)
		}
		want, err := time.Parse(time.RFC3339Nano, test.input)
		if err != nil {
			t.Fatal(err)
		}
		_, publicOffset := got.Zone()
		_, localOffset := want.In(test.zone).Zone()
		if !got.Equal(want) || publicOffset != localOffset/60*60 {
			t.Errorf("%s in %s read as %s; expected the same instant at its local minute offset", test.input, test.zone, read.Values[string(fieldID)])
		}
	}
	time.Local = shanghai
	for _, outside := range []string{"9999-12-31T16:00:00Z", "9999-12-31T00:01:00Z", "0000-01-01T23:58:59.999999999Z"} {
		stored, err := s.ValidateRow(encode(t, map[string]string{"Expiry": outside}), nil, "/values")
		if err == nil {
			_, _, readErr := s.ProjectRow(model.WorkspaceRow{Values: stored}, nil, false, "id", nil)
			t.Errorf("admitted nonportable %s; Shanghai projection: %v", outside, readErr)
			continue
		}
		checkError(t, err, "out_of_range", "/values/Expiry")
	}
}

func TestTypedTimeProjection(t *testing.T) {
	local, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	previous := time.Local
	time.Local = local
	t.Cleanup(func() { time.Local = previous })
	s := create(t, `{"fields":[{"name":"instant","kind":"date","config":{"withTime":true,"timezone":"America/New_York"}},{"name":"day","kind":"date"},{"name":"verbatim","kind":"text"},{"name":"plain","kind":"text"},{"name":"created","kind":"createdAt"},{"name":"updated","kind":"updatedAt"},{"name":"author","kind":"createdBy"},{"name":"editor","kind":"updatedBy"}]}`)
	f := s.Definition().Fields
	const utc = "2026-11-21T01:00:00.123456789Z"
	const public = "2026-11-21T09:00:00.123456789+08:00"
	for _, input := range []string{utc, public} {
		raw, err := s.Cell("instant", encode(t, input), nil, "/instant")
		if err != nil || string(raw) != `"`+utc+`"` {
			t.Fatalf("canonical %s: %s %v", input, raw, err)
		}
	}
	v, err := s.ValidateRow(encode(t, map[string]any{"instant": utc, "day": "2026-11-21", "verbatim": utc, "plain": utc}), nil, "")
	if err != nil {
		t.Fatal(err)
	}
	stamp, err := time.Parse(time.RFC3339Nano, utc)
	if err != nil {
		t.Fatal(err)
	}
	row := model.WorkspaceRow{ID: base.NewWorkspaceRowID(), Values: v, CreatedAt: stamp, CreatedBy: "principal-1", UpdatedBy: "principal-2"}
	read, _, err := s.ProjectRow(row, nil, true, "id", nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{public, "2026-11-21", utc, utc, "2026-11-21T09:00:00.123456+08:00", "0001-01-01T00:00:00Z", "principal-1", "principal-2"}
	for i, v := range want {
		if string(read.Values[string(f[i].ID)]) != string(encode(t, v)) {
			t.Errorf("field %s: %s, want %s", f[i].Name, read.Values[string(f[i].ID)], v)
		}
	}
	metadata := string(encode(t, read.Meta))
	if !strings.Contains(metadata, `"createdAt":"2026-11-21T09:00:00.123456+08:00"`) || strings.Contains(metadata, "createdFunction") || strings.Contains(string(row.Values.Bytes()), string(f[4].ID)) {
		t.Fatalf("audit projection: %s, stored %s", metadata, row.Values.Bytes())
	}
	if strings.Contains(string(encode(t, read)), `"display"`) {
		t.Fatalf("row JSON must not contain display: %s", encode(t, read))
	}
	for _, invalid := range []string{"2026-11-21T01:00:00", "2026-11-21T01:00:00.1234567890Z", "2026-11-21T01:00:00+24:00", "2026-11-21T01:00:00+08:60", "2026-11-21T1:00:00Z"} {
		_, err := s.Cell("instant", encode(t, invalid), nil, "/set/instant")
		checkError(t, err, "invalid_date", "/set/instant")
	}
	_, err = s.Cell("day", encode(t, "2026-02-29"), nil, "/day")
	checkError(t, err, "invalid_date", "/day")
	for _, audit := range f[4:] {
		_, err = s.Cell(audit.Name, jsontext.Value("null"), nil, "/set")
		checkError(t, err, "read_only_field", "/set")
		checkError(t, s.CheckClear(audit.Name, "/clear"), "read_only_field", "/clear")
	}
}

func TestNumberDisplayAndEmptyStates(t *testing.T) {
	s := create(t, `{"fields":[{"name":"ratio","kind":"number","config":{"format":"percent"}},{"name":"price","kind":"number","config":{"format":"currency","currency":"USD","decimals":2}},{"name":"huge","kind":"number","config":{"decimals":1073741824}},{"name":"title","kind":"text"},{"name":"other","kind":"text"},{"name":"unasked","kind":"text"},{"name":"set","kind":"multiSelect"},{"name":"check","kind":"checkbox"},{"name":"f","kind":"text"}]}`)
	fields := s.Definition().Fields
	v, err := s.ValidateRow(jsontext.Value(`{"ratio":0.125,"price":1.239,"huge":0,"title":" ","other":"","set":[],"check":false,"f":null}`), nil, "")
	if err != nil {
		t.Fatal(err)
	}
	row := model.WorkspaceRow{Values: v}
	read, ids, err := s.ProjectRow(row, []string{"ratio", "price", "huge", "title", "other", "unasked", "f"}, false, "id", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 7 || len(read.Values) != 6 || string(read.Values[string(fields[8].ID)]) != "null" || string(read.Values[string(fields[2].ID)]) != "0" {
		t.Fatalf("canonical projections: %s, %v", encode(t, read), ids)
	}
	named, _, err := s.ProjectRow(row, []string{"ratio", "price", "huge"}, false, "name", nil)
	if err != nil || string(named.Values["ratio"]) != "0.125" || string(named.Values["price"]) != "1.239" || string(named.Values["huge"]) != "0" {
		t.Fatalf("name-keyed projections: %s, %v", encode(t, named), err)
	}
	indexes, err := s.Indexes(row)
	if err != nil {
		t.Fatal(err)
	}
	for i, empty := range []bool{false, false, false, false, true, true, true, false, true} {
		if ix := indexes[fields[i].ID]; ix.Empty != empty || i == 5 && ix.Presence != "missing" || i == 8 && ix.Presence != "null" {
			t.Errorf("%s: %+v", fields[i].Name, ix)
		}
	}
}

func TestCapabilitiesAndSelectionOrder(t *testing.T) {
	s := create(t, `{"fields":[{"name":"phase","kind":"select","config":{"options":[{"name":"Z"},{"name":"A"}]}},{"name":"tags","kind":"multiSelect"},{"name":"plain","kind":"text"},{"name":"author","kind":"createdBy"},{"name":"website","kind":"url"},{"name":"source","kind":"text"}],"fullText":["phase"],"indexes":[{"name":"Sort","fields":["phase","website"]}]}`)
	fields := s.Fields()
	if !fields[0].OrderedIndex || !fields[0].FullTextSelected || !slices.Contains(fields[0].Operators, "isNot") || !slices.Contains(fields[0].Operators, "text.search") || fields[1].Sortable || !fields[1].MembershipIndex || !fields[1].FullTextEligible || slices.Contains(fields[1].Operators, "text.search") || !fields[2].Sortable || fields[3].Writable || !fields[5].Groupable {
		t.Fatalf("kind capabilities: %s", encode(t, fields))
	}
	d := checkError(t, s.CheckOperator("author", "prefix", "/op"), "unsupported_operator", "/op")
	if !slices.Equal(d.AllowedOps, fields[3].Operators) {
		t.Fatal(d)
	}
	v, err := s.ValidateRow(jsontext.Value(`{"phase":"A","website":"https://example.org"}`), nil, "")
	if err != nil {
		t.Fatal(err)
	}
	row := model.WorkspaceRow{Values: v}
	ix, err := s.Indexes(row)
	if err != nil {
		t.Fatal(err)
	}
	if string(ix[fields[0].ID].Ordered) != "1" || !slices.Equal(ix[fields[0].ID].FullText, []string{"A"}) || len(ix[fields[4].ID].FullText) != 0 {
		t.Fatalf("sort or search: %v", ix)
	}
	dfn := s.Definition()
	option := dfn.Fields[0].Config.Options[1]
	dfn.Fields[0].Config.Options[1].Name = "Renamed"
	dfn.Fields[0].Config.Options[0], dfn.Fields[0].Config.Options[1] = dfn.Fields[0].Config.Options[1], dfn.Fields[0].Config.Options[0]
	next, err := Open(s.ID(), "v2", encode(t, dfn))
	if err != nil {
		t.Fatal(err)
	}
	read, _, err := next.ProjectRow(row, []string{"phase"}, false, "id", nil)
	if err != nil || string(read.Values[string(fields[0].ID)]) != fmt.Sprintf(`"%s"`, option.ID) {
		t.Fatalf("renamed option: %v %v", read, err)
	}
}

func TestCanonicalNumberProjectionWithoutDisplayBudget(t *testing.T) {
	s := create(t, `{"fields":[{"name":"a","kind":"number","config":{"decimals":250}},{"name":"b","kind":"number","config":{"decimals":250}}]}`)
	data, err := s.ValidateRow(jsontext.Value(`{"a":1,"b":2}`), nil, "")
	if err != nil {
		t.Fatal(err)
	}
	row := model.WorkspaceRow{ID: base.NewWorkspaceRowID(), Values: data}
	read, _, err := s.ProjectRow(row, nil, false, "id", nil)
	if err != nil {
		t.Fatal(err)
	}
	encoded := string(encode(t, read))
	if len(read.Values) != 2 || strings.Contains(encoded, `"display"`) || len(encoded) > 200 {
		t.Fatalf("unexpected row projection: %s", encoded)
	}
}
