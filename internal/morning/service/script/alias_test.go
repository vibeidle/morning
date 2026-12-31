package script

import (
	"context"
	"encoding/json/jsontext"
	"strings"
	"testing"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	runtime "github.com/vibeidle/morning/internal/script"
	scriptdb "github.com/vibeidle/morning/internal/script/db"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
)

func TestScriptResolveNormalizesBuiltinAliasesBeforeBlocklist(t *testing.T) {
	t.Parallel()
	databasetest.RunSQLite(t, func(t *testing.T, handle *database.Handle) {
		ctx := t.Context()
		records := scriptdb.New(handle)
		if err := records.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		chID := base.NewChannelID()
		ch := &channels{
			id: chID,
			tools: []model.ChannelTool{
				{
					ChannelID:   chID,
					Name:        "local_agent_list",
					Title:       "Channel local_agent_list",
					Description: "Channel extension colliding with underscore alias",
					InputSchema: jsontext.Value(`{"type":"object"}`),
					ReadOnly:    true,
					Online:      true,
				},
			},
		}
		acct := &accounts{principal: auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin}}
		reg, err := agenttool.NewRegistry([]agenttool.Entry{
			{
				Definition: agenttool.ToolDefinition{
					ID:             "analyze.map",
					Name:           "Analyze map",
					Description:    "Map",
					ReadOnly:       true,
					TimeoutSeconds: 10,
					InputSchema:    jsontext.Value(`{"type":"object"}`),
				},
				Execute: func(context.Context, agenttool.ResolvedTool, jsontext.Value) (string, error) {
					return `{"ran":"analyze.map"}`, nil
				},
			},
			{
				Definition: agenttool.ToolDefinition{
					ID:             "local_agent.list",
					Name:           "List local agents",
					Description:    "List",
					ReadOnly:       true,
					TimeoutSeconds: 10,
					InputSchema:    jsontext.Value(`{"type":"object"}`),
				},
				Execute: func(context.Context, agenttool.ResolvedTool, jsontext.Value) (string, error) {
					return `{"source":"builtin"}`, nil
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		cat := morningtool.NewCatalog(acct, resources{registry: reg}, reg, ch)
		svc := New(cat, nil, nil, nil, records)
		runCtx := morningtool.WithAccess(ctx, morningtool.Access{Subject: auth.LocalAdmin, Management: true, ExecutionID: auth.LocalAdmin})

		_, err = svc.Run(runCtx, runtime.Request{
			Code: `export default async () => morning.call("analyze_map", {})`,
		})
		if err == nil || !strings.Contains(err.Error(), "cannot be called inside execute") {
			t.Fatalf("analyze_map inside execute err = %v, want ephemeral execute blocklist error", err)
		}

		res, err := svc.Run(runCtx, runtime.Request{
			Code: `export default async () => morning.call("local_agent_list", {})`,
		})
		if err != nil {
			t.Fatalf("local_agent_list inside execute failed: %v", err)
		}
		if !strings.Contains(string(res.Output), `"source":"builtin"`) {
			t.Fatalf("local_agent_list output = %s, want builtin output", res.Output)
		}

		res, err = svc.Run(runCtx, runtime.Request{
			Code: `export default async () => morning.call("local_agent_list", {}, {channel: "` + string(chID) + `"})`,
		})
		if err != nil {
			t.Fatalf("channel local_agent_list inside execute failed: %v", err)
		}
		if len(ch.calls) != 1 || ch.calls[0].Name != "local_agent_list" {
			t.Fatalf("channel call = %+v, want channel extension local_agent_list", ch.calls)
		}
		if !strings.Contains(string(res.Output), string(chID)) {
			t.Fatalf("channel local_agent_list output = %s, want channel ID", res.Output)
		}
	})
}
