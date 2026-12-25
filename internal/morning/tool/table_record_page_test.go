package tool

import (
	"context"
	"encoding/json/jsontext"
	"testing"

	"github.com/vibeidle/morning/internal/morning/model"
)

type captureEditFieldWorkspace struct {
	Workspace
	gotAction string
	gotArgs   map[string]jsontext.Value
}

func (c *captureEditFieldWorkspace) EditField(_ context.Context, _ jsontext.Value, action string, args map[string]jsontext.Value, _ map[string]jsontext.Value, _ string) (*model.TableImpact, *model.WorkspaceWriteResult, error) {
	c.gotAction = action
	c.gotArgs = args
	return nil, &model.WorkspaceWriteResult{Status: "committed"}, nil
}

func TestTableCreateSettingsRecordPagePassthrough(t *testing.T) {
	t.Parallel()
	catalog, accounts, _, ctx := newCatalogFixture(t)
	stub := &captureEditFieldWorkspace{}
	if err := catalog.registry.Register(WorkspaceEntries(accounts, stub)...); err != nil {
		t.Fatal(err)
	}
	_, err := catalog.Call(ctx, "table.create", "", jsontext.Value(`{"op":"settings","table":"/CRM/Deals","ifDefinitionETag":"etag_1","recordPage":{"mode":"side_peek","showPluginPanels":true}}`))
	if err != nil {
		t.Fatalf("table.create op=settings recordPage failed: %v", err)
	}
	if stub.gotAction != "tableSettings" {
		t.Fatalf("got action %q, want tableSettings", stub.gotAction)
	}
	if len(stub.gotArgs["recordPage"]) == 0 {
		t.Fatalf("expected recordPage to be forwarded to EditField, got %+v", stub.gotArgs)
	}
}
