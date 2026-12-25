package workspace

import (
	"encoding/json/jsontext"
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/service/workspace/table"
)

func TestWorkspaceSchemaLocalDefinitionsAndPointers(t *testing.T) {
	t.Parallel()
	schema, err := CompileValueSchema(jsontext.Value(`{"$defs":{"status":{"$anchor":"status","$ref":"#source"}},"properties":{"source":{"$anchor":"source","type":"string"},"alias":{"$ref":"#status"}}}`))
	if err != nil || schema.Validate(map[string]any{"alias": "valid"}) != nil || schema.Validate(map[string]any{"alias": false}) == nil {
		t.Fatal("standalone local transitive reference", err)
	}
	if _, err := CompileValueSchema(jsontext.Value(`{"$ref":"https://example.invalid/other"}`)); err == nil {
		t.Fatal("external schema reference accepted")
	}
	snap, err := table.Create("/data/typed.data", jsontext.Value(`{"fields":[{"name":"id","kind":"text"},{"name":"nested","kind":"text"}]}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{`{"id":"x","unknown":1}`, `{"id":"x","_meta":{}}`, `{"id":"x","/nested/value":0}`, `{"id":"x","nested/0":false}`, `{"id":"x","nested":{"value":0}}`} {
		if _, err := snap.ValidateRow(jsontext.Value(raw), nil, ""); err == nil {
			t.Fatal("invalid field or unsafe nested write accepted", raw)
		}
	}
	if _, err := snap.ValidateRow(jsontext.Value(`{"id":null,"nested":"plain"}`), nil, ""); err != nil {
		t.Fatal(err)
	}
	if _, err = table.Create("/data/invalid.data", jsontext.Value(`{"fields":[{"name":"id","schema":{"$ref":"#source"}}]}`), nil); err == nil {
		t.Fatal("table admitted JSON Schema")
	}
}

func TestWorkspaceSchemaMorningReferenceFormats(t *testing.T) {
	t.Parallel()
	nodeID := base.NewWorkspaceNodeID()
	rowID := base.NewWorkspaceRowID()
	channelID := base.NewChannelID()

	cases := []struct {
		format  string
		valid   []string
		invalid []string
	}{
		{
			format:  "file-ref",
			valid:   []string{"morning://files/" + string(nodeID)},
			invalid: []string{"morning://files/not-a-node", "morning://files/" + string(nodeID) + "/extra", "https://files/" + string(nodeID)},
		},
		{
			format:  "row-ref",
			valid:   []string{"morning://tables/" + string(nodeID) + "/rows/" + string(rowID)},
			invalid: []string{"morning://tables/" + string(nodeID) + "/rows/bad", "morning://files/" + string(nodeID)},
		},
		{
			format:  "identity-ref",
			valid:   []string{"morning://channels/" + string(channelID) + "/contacts/alice", "morning://channels/" + string(channelID) + "/groups/team%2Fcore"},
			invalid: []string{"morning://channels/" + string(channelID) + "/contacts/", "morning://channels/" + string(channelID) + "/unknown/alice", "morning://channels/" + string(channelID) + "/contacts/alice?q=1", "morning://entities/ent_old"},
		},
		{
			format:  "session-ref",
			valid:   []string{"morning://channels/" + string(channelID) + "/sessions/12345678%40group", "morning://channels/" + string(channelID) + "/sessions/room%2Fmain"},
			invalid: []string{"morning://channels/" + string(channelID) + "/sessions/", "morning://channels/" + string(channelID) + "/sessions/%2e%2e", "morning://channels/" + string(channelID) + "/sessions/s1/messages/m1"},
		},
		{
			format:  "message-ref",
			valid:   []string{"morning://channels/" + string(channelID) + "/sessions/12345678%40group/messages/msg%3A42%2F1"},
			invalid: []string{"morning://channels/" + string(channelID) + "/sessions/s1/messages/m1?x=1", "morning://channels/" + string(channelID) + "/sessions/s1/messages/", "morning://channels/" + string(channelID) + "/sessions/s1"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.format, func(t *testing.T) {
			schema, err := CompileValueSchema(jsontext.Value(`{"type":"string","format":"` + tc.format + `"}`))
			if err != nil {
				t.Fatalf("CompileValueSchema(%s): %v", tc.format, err)
			}
			for _, v := range tc.valid {
				if err := schema.Validate(v); err != nil {
					t.Errorf("format %s rejected valid URI %q: %v", tc.format, v, err)
				}
			}
			for _, v := range tc.invalid {
				if err := schema.Validate(v); err == nil {
					t.Errorf("format %s accepted invalid URI %q", tc.format, v)
				}
			}
		})
	}
}
