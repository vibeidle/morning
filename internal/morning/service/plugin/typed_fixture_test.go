package plugin

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"testing"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
)

func fixtureAdmin(t *testing.T) context.Context {
	t.Helper()
	return auth.WithPrincipal(t.Context(), &auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin})
}

func fixtureTable(t *testing.T, fixture fixture, path string) model.TableRead {
	t.Helper()
	definition, err := fixture.workspace.ReadTable(fixtureAdmin(t), raw(t, path))
	if err != nil {
		t.Fatal(err)
	}
	return definition
}

func namedCells(t *testing.T, definition model.TableRead, row model.TableRowValue) map[string]any {
	t.Helper()
	out := map[string]any{}
	for _, field := range definition.Fields {
		cell, ok := row.Values[string(field.ID)]
		if !ok {
			continue
		}
		var value any
		if err := json.Unmarshal(cell, &value); err != nil {
			t.Fatal(err)
		}
		optionName := func(id any) any {
			for _, option := range field.Config.Options {
				if string(option.ID) == id {
					return option.Name
				}
			}
			t.Fatalf("%s has unknown stored option %v", field.ID, id)
			return nil
		}
		if value != nil && field.Kind == "select" {
			value = optionName(value)
		}
		if items, ok := value.([]any); ok && field.Kind == "multiSelect" {
			for index, id := range items {
				items[index] = optionName(id)
			}
		}
		out[field.Name] = value
	}
	return out
}

func editFixtureFields(ctx context.Context, writer *workspace.Service, definition model.TableRead, ops jsontext.Value) (*model.WorkspaceWriteResult, error) {
	req := map[string]any{"ifDefinitionETag": definition.DefinitionETag, "ops": ops}
	var actions []struct {
		Op string `json:"op"`
	}
	if err := json.Unmarshal(ops, &actions); err != nil {
		return nil, err
	}
	if len(actions) == 1 && actions[0].Op == "dropTable" {
		req["ifTableMatch"] = definition.TableETag
	}
	target, err := json.Marshal(definition.ID)
	if err != nil {
		return nil, err
	}
	input, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	impact, result, err := writer.EditFields(ctx, target, input, "")
	if err != nil || impact == nil {
		return result, err
	}
	req["force"] = impact.RequiresClear
	if impact.RequiresClear {
		req["ifTableMatch"] = impact.TableETag
	}
	input, err = json.Marshal(req)
	if err != nil {
		return nil, err
	}
	_, result, err = writer.EditFields(ctx, target, input, "")
	return result, err
}
