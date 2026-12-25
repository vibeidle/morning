package table_test

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/base/uri"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/workspace/table"
)

type nativeTargets struct {
	table.Targets
	allowedChannels map[string]bool
	identities      map[string]table.IdentityLabel
	redactChannels  map[string]string
}

func (n nativeTargets) ResolveIdentityURI(canonicalURI string) (string, bool, error) {
	canonical, ref, err := uri.NormalizeIdentityURI(canonicalURI)
	if err != nil {
		return "", false, nil
	}
	if !n.allowedChannels[ref.ChannelID] {
		return "", false, nil
	}
	return canonical, true, nil
}

func (n nativeTargets) FilePath(base.WorkspaceNodeID) (string, bool, error) {
	return "", false, nil
}

func (n nativeTargets) RowTitle(base.WorkspaceNodeID, base.WorkspaceRowID) (string, bool, error) {
	return "", false, nil
}

func (n nativeTargets) PrincipalName(string) (string, bool, error) {
	return "", false, nil
}

func (n nativeTargets) IdentityInfo(canonicalURI string) (table.IdentityLabel, bool, error) {
	info, ok := n.identities[canonicalURI]
	return info, ok, nil
}

func (n nativeTargets) SessionLabel(string, string) (string, string, bool, error) {
	return "", "", false, nil
}

func (n nativeTargets) RedactChannelURI(channelID, rawURI string) (string, bool) {
	if redacted, ok := n.redactChannels[channelID]; ok {
		return redacted, true
	}
	return rawURI, false
}

func TestNativePipelineFieldKinds(t *testing.T) {
	t.Parallel()
	chID := base.NewChannelID()
	secretChID := base.NewChannelID()
	unknownChID := base.NewChannelID()
	id1 := uri.FormatIdentityURI(string(chID), model.IdentityKindContact, "org/u_1")
	id2 := uri.FormatIdentityURI(string(secretChID), model.IdentityKindGroup, "g_2")
	missing := uri.FormatIdentityURI(string(unknownChID), model.IdentityKindContact, "u_missing")

	targets := nativeTargets{
		allowedChannels: map[string]bool{string(chID): true, string(secretChID): true},
		identities: map[string]table.IdentityLabel{
			id1: {URI: id1, Kind: model.IdentityKindContact, ChannelID: chID, SourceID: "org/u_1", Name: "Alice"},
			id2: {URI: id2, Kind: model.IdentityKindGroup, ChannelID: secretChID, SourceID: "g_2", Name: "Core Group"},
		},
	}

	for _, kind := range []string{"identity", "message", "session"} {
		_, err := table.Create("/data/Primary.data", jsontext.Value(fmt.Sprintf(`{"fields":[{"name":"P","kind":%q,"primary":true}]}`, kind)), nil)
		d, ok := errors.AsType[*model.TableDiagnostic](err)
		if !ok || d.Code != "invalid_config" {
			t.Fatalf("kind %s allowed primary=true: err=%v", kind, err)
		}
	}

	def := `{
		"fields": [
			{"name": "Name", "kind": "text", "primary": true},
			{"name": "Owner", "kind": "identity"},
			{"name": "Owners", "kind": "identity", "config": {"multiple": true}},
			{"name": "SourceMsg", "kind": "message"},
			{"name": "SourceMsgs", "kind": "message", "config": {"multiple": true}},
			{"name": "SourceSess", "kind": "session"},
			{"name": "SourceSesses", "kind": "session", "config": {"multiple": true}}
		]
	}`
	snap, err := table.Create("/data/Pipeline.data", jsontext.Value(def), nil)
	if err != nil {
		t.Fatalf("create pipeline table: %v", err)
	}
	fields := snap.Fields()
	if !slices.Contains(fields[1].Operators, "eq") || !slices.Contains(fields[1].Operators, "in") || slices.Contains(fields[1].Operators, "hasAny") {
		t.Fatalf("single identity operators: %v", fields[1].Operators)
	}
	if !slices.Contains(fields[2].Operators, "hasAny") || !slices.Contains(fields[2].Operators, "hasAll") || !fields[2].MembershipIndex {
		t.Fatalf("multi identity capabilities: %+v", fields[2])
	}

	variant1 := strings.ReplaceAll(id1, "%2F", "%2f")
	variant2 := "MoRnInG://" + strings.TrimPrefix(id2, "morning://")
	multiRaw, err := json.Marshal([]string{variant1, variant2})
	if err != nil {
		t.Fatal(err)
	}
	canonicalOwners, err := snap.Cell("Owners", multiRaw, targets, "/values/Owners")
	if err != nil {
		t.Fatalf("multi identity cell: %v", err)
	}
	wantOwners, _ := json.Marshal([]string{id1, id2})
	if string(canonicalOwners) != string(wantOwners) {
		t.Fatalf("canonical Owners = %s, want %s", canonicalOwners, wantOwners)
	}

	missingRaw, _ := json.Marshal(missing)
	_, err = snap.Cell("Owner", missingRaw, targets, "/values/Owner")
	if d, ok := errors.AsType[*model.TableDiagnostic](err); !ok || d.Code != "not_found" || d.FieldPath != "/values/Owner" {
		t.Fatalf("unknown channel identity diagnostic = %v", err)
	}

	_, err = snap.Cell("Owner", jsontext.Value(`"not_an_identity"`), targets, "/values/Owner")
	if d, ok := errors.AsType[*model.TableDiagnostic](err); !ok || d.Code != "invalid_reference" {
		t.Fatalf("malformed identity diagnostic = %v", err)
	}

	rawMsgVariant := fmt.Sprintf("morning://channels/%s/sessions/room:1@group/messages/msg:9@group", chID)
	wantMsg := uri.FormatMessageURI(string(chID), "room:1@group", "msg:9@group")
	rawMsgJSON, _ := json.Marshal(rawMsgVariant)
	gotMsg, err := snap.Cell("SourceMsg", rawMsgJSON, nil, "/values/SourceMsg")
	if err != nil || string(gotMsg) != fmt.Sprintf("%q", wantMsg) {
		t.Fatalf("message normalize = %s, %v; want %q", gotMsg, err, wantMsg)
	}
	_, err = snap.Cell("SourceMsg", jsontext.Value(`"https://example.com/msg"`), nil, "/values/SourceMsg")
	if d, ok := errors.AsType[*model.TableDiagnostic](err); !ok || d.Code != "invalid_reference" {
		t.Fatalf("bad message URI diagnostic = %v", err)
	}

	rawSessVariant := fmt.Sprintf("morning://channels/%s/sessions/room:1@group", chID)
	wantSess := uri.FormatSessionURI(string(chID), "room:1@group")
	rawSessJSON, _ := json.Marshal(rawSessVariant)
	gotSess, err := snap.Cell("SourceSess", rawSessJSON, nil, "/values/SourceSess")
	if err != nil || string(gotSess) != fmt.Sprintf("%q", wantSess) {
		t.Fatalf("session normalize = %s, %v; want %q", gotSess, err, wantSess)
	}
	_, err = snap.Cell("SourceSess", jsontext.Value(`"morning://channels/ch_1/sessions/a/b"`), nil, "/values/SourceSess")
	if d, ok := errors.AsType[*model.TableDiagnostic](err); !ok || d.Code != "invalid_reference" {
		t.Fatalf("bad session URI diagnostic = %v", err)
	}

	rowInput, _ := json.Marshal(map[string]any{
		"Name":         "Record 1",
		"Owner":        variant1,
		"Owners":       []string{variant1, variant2, id1},
		"SourceMsg":    rawMsgVariant,
		"SourceMsgs":   []string{rawMsgVariant},
		"SourceSess":   rawSessVariant,
		"SourceSesses": []string{rawSessVariant},
	})
	stored, err := snap.ValidateRow(rowInput, targets, "/values")
	if err != nil {
		t.Fatalf("validate row: %v", err)
	}
	row := model.WorkspaceRow{ID: base.NewWorkspaceRowID(), TableID: snap.ID(), Values: stored}
	indexes, err := snap.Indexes(row)
	if err != nil {
		t.Fatalf("indexes: %v", err)
	}
	for _, f := range fields[1:] {
		ix := indexes[f.ID]
		if len(ix.Edges) != 0 {
			t.Fatalf("field %s (%s) must not emit workspace_relations edges: %+v", f.Name, f.Kind, ix.Edges)
		}
	}
	if !slices.Equal(indexes[fields[1].ID].IdentityRefs, []string{id1}) {
		t.Fatalf("Owner IdentityRefs = %v, want [%s]", indexes[fields[1].ID].IdentityRefs, id1)
	}
	if !slices.Equal(indexes[fields[2].ID].IdentityRefs, []string{id1, id2}) {
		t.Fatalf("Owners IdentityRefs = %v, want [%s %s]", indexes[fields[2].ID].IdentityRefs, id1, id2)
	}
	if !slices.Equal(indexes[fields[2].ID].Members, []string{id1, id2}) {
		t.Fatalf("Owners Members = %v", indexes[fields[2].ID].Members)
	}
	if !slices.Equal(indexes[fields[4].ID].Members, []string{wantMsg}) {
		t.Fatalf("SourceMsgs Members = %v, want [%s]", indexes[fields[4].ID].Members, wantMsg)
	}
	if !slices.Equal(indexes[fields[6].ID].Members, []string{wantSess}) {
		t.Fatalf("SourceSesses Members = %v, want [%s]", indexes[fields[6].ID].Members, wantSess)
	}

	projected, _, err := snap.ProjectRow(row, nil, false, "id", targets)
	if err != nil {
		t.Fatalf("project row: %v", err)
	}
	if string(projected.Values[string(fields[1].ID)]) != fmt.Sprintf("%q", id1) {
		t.Fatalf("Owner value = %s, want %q", projected.Values[string(fields[1].ID)], id1)
	}
	if string(projected.Values[string(fields[3].ID)]) != fmt.Sprintf("%q", wantMsg) {
		t.Fatalf("SourceMsg value = %s, want %q", projected.Values[string(fields[3].ID)], wantMsg)
	}
	if string(projected.Values[string(fields[5].ID)]) != fmt.Sprintf("%q", wantSess) {
		t.Fatalf("SourceSess value = %s, want %q", projected.Values[string(fields[5].ID)], wantSess)
	}

	const redactedPlaceholder = "morning://redacted/0123456789abcdef"
	redactedTargets := nativeTargets{
		identities: map[string]table.IdentityLabel{
			id1: {URI: id1, Kind: model.IdentityKindContact, ChannelID: chID, SourceID: "org/u_1", Name: "Alice"},
			id2: {URI: redactedPlaceholder, Redacted: true},
		},
		redactChannels: map[string]string{
			string(secretChID): redactedPlaceholder,
		},
	}
	redactedRow, _, err := snap.ProjectRow(row, []string{"Owners"}, false, "id", redactedTargets)
	if err != nil {
		t.Fatalf("project redacted row: %v", err)
	}
	var ownersVals []string
	if err := json.Unmarshal(redactedRow.Values[string(fields[2].ID)], &ownersVals); err != nil {
		t.Fatalf("unmarshal redacted Owners values: %v", err)
	}
	if !slices.Equal(ownersVals, []string{id1, redactedPlaceholder, id1}) {
		t.Fatalf("redacted Owners values = %v", ownersVals)
	}

	validator, _ := schema(t, snap, []string{"Owner", "Owners", "SourceMsg", "SourceMsgs", "SourceSess", "SourceSesses"}, false)
	validProposal, _ := json.Marshal(map[string]any{
		"Owner":        id1,
		"Owners":       []string{id1, id2},
		"SourceMsg":    wantMsg,
		"SourceMsgs":   []string{wantMsg},
		"SourceSess":   wantSess,
		"SourceSesses": []string{wantSess},
	})
	if err := agenttool.ValidateJSON(validator, validProposal); err != nil {
		t.Fatalf("valid proposal rejected: %v", err)
	}
	for name, bad := range map[string]any{
		"Owner":      "bad_id",
		"Owners":     []string{"morning://files/bad"},
		"SourceMsg":  wantSess,
		"SourceSess": wantMsg,
	} {
		raw, _ := json.Marshal(map[string]any{name: bad})
		if err := agenttool.ValidateJSON(validator, raw); err == nil {
			t.Errorf("output schema accepted invalid %s=%v", name, bad)
		}
	}
}

func TestNativeRefConversions(t *testing.T) {
	t.Parallel()
	chID := base.NewChannelID()
	unknownChID := base.NewChannelID()
	idURI := uri.FormatIdentityURI(string(chID), model.IdentityKindContact, "u_1")
	missingURI := uri.FormatIdentityURI(string(unknownChID), model.IdentityKindContact, "u_missing")
	wantMsg := uri.FormatMessageURI(string(chID), "room:1@group", "msg:9@group")
	legacyMsg := fmt.Sprintf("morning://channels/%s/sessions/room:1@group/messages/msg:9@group", chID)
	wantSess := uri.FormatSessionURI(string(chID), "room:1@group")
	legacySess := fmt.Sprintf("morning://channels/%s/sessions/room:1@group", chID)

	targets := nativeTargets{
		allowedChannels: map[string]bool{string(chID): true},
		identities: map[string]table.IdentityLabel{
			idURI: {URI: idURI, Kind: model.IdentityKindContact, ChannelID: chID, SourceID: "u_1", Name: "Alice"},
		},
	}
	snap, err := table.Create("/data/Convert.data", jsontext.Value(`{"fields":[{"name":"Title","kind":"text","primary":true}]}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	fid := snap.Definition().Fields[0].ID

	cases := []struct {
		name       string
		from       model.TableField
		to         model.TableField
		input      string
		want       string
		wantReason string
	}{
		{
			name:  "text identity uri to identity",
			from:  model.TableField{ID: fid, Kind: "text"},
			to:    model.TableField{ID: fid, Kind: "identity"},
			input: fmt.Sprintf("%q", idURI),
			want:  fmt.Sprintf("%q", idURI),
		},
		{
			name:  "url identity uri to identity",
			from:  model.TableField{ID: fid, Kind: "url"},
			to:    model.TableField{ID: fid, Kind: "identity"},
			input: fmt.Sprintf("%q", idURI),
			want:  fmt.Sprintf("%q", idURI),
		},
		{
			name:  "text identity uri to multi identity",
			from:  model.TableField{ID: fid, Kind: "text"},
			to:    model.TableField{ID: fid, Kind: "identity", Config: model.TableFieldConfig{Multiple: true}},
			input: fmt.Sprintf("%q", idURI),
			want:  fmt.Sprintf("[%q]", idURI),
		},
		{
			name:       "text unknown channel identity returns not_found",
			from:       model.TableField{ID: fid, Kind: "text"},
			to:         model.TableField{ID: fid, Kind: "identity"},
			input:      fmt.Sprintf("%q", missingURI),
			wantReason: "not_found",
		},
		{
			name:       "text invalid identity returns invalid_reference",
			from:       model.TableField{ID: fid, Kind: "text"},
			to:         model.TableField{ID: fid, Kind: "identity"},
			input:      `"not-an-identity"`,
			wantReason: "invalid_reference",
		},
		{
			name:  "url legacy message to message",
			from:  model.TableField{ID: fid, Kind: "url"},
			to:    model.TableField{ID: fid, Kind: "message"},
			input: fmt.Sprintf("%q", legacyMsg),
			want:  fmt.Sprintf("%q", wantMsg),
		},
		{
			name:  "text legacy session to multi session",
			from:  model.TableField{ID: fid, Kind: "text"},
			to:    model.TableField{ID: fid, Kind: "session", Config: model.TableFieldConfig{Multiple: true}},
			input: fmt.Sprintf("%q", legacySess),
			want:  fmt.Sprintf("[%q]", wantSess),
		},
		{
			name:       "text invalid message returns invalid_reference",
			from:       model.TableField{ID: fid, Kind: "text"},
			to:         model.TableField{ID: fid, Kind: "message"},
			input:      fmt.Sprintf("%q", wantSess),
			wantReason: "invalid_reference",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, reason, err := snap.Conversion(tc.from, tc.to).Value(jsontext.Value(tc.input), targets, targets, "")
			if err != nil {
				t.Fatalf("Conversion.Value error: %v", err)
			}
			if reason != tc.wantReason {
				t.Fatalf("reason = %q, want %q (out=%s)", reason, tc.wantReason, out)
			}
			if string(out) != tc.want {
				t.Fatalf("out = %s, want %s", out, tc.want)
			}
		})
	}
}
