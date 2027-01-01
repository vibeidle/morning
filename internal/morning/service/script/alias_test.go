package script

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"slices"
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
	"github.com/vibeidle/morning/pkg/errors"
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

type customToolResources struct {
	registry    *agenttool.Registry
	customTools map[string]agenttool.ResolvedTool
	customMeta  map[string]model.ToolResource
}

func (r customToolResources) ResolveTool(_ context.Context, id base.ToolID) (agenttool.ResolvedTool, error) {
	if r.registry.Contains(string(id)) {
		return r.registry.Resolve(string(id), string(id), "", "", nil)
	}
	if t, ok := r.customTools[string(id)]; ok {
		return t, nil
	}
	return agenttool.ResolvedTool{}, errors.ErrNotFound
}

func (r customToolResources) Tools(_ context.Context, page model.Page) ([]model.ToolResource, error) {
	rows := []model.ToolResource{}
	for _, d := range r.registry.Definitions() {
		if !d.RequiresConfig && d.ID > page.After {
			rows = append(rows, model.ToolResource{
				Tool:           model.Tool{ID: base.ToolID(d.ID), Description: d.Description},
				Builtin:        true,
				ReadOnly:       d.ReadOnly,
				ManagementOnly: d.ManagementOnly,
				InputSchema:    d.InputSchema,
				Kind:           d.Kind,
			})
		}
	}
	for _, row := range r.customMeta {
		if string(row.Tool.ID) > page.After {
			rows = append(rows, row)
		}
	}
	slices.SortFunc(rows, func(a, b model.ToolResource) int { return strings.Compare(string(a.Tool.ID), string(b.Tool.ID)) })
	return rows[:min(len(rows), page.Limit)], nil
}

func TestScriptReceiptRedactsSecretsForUnderscoreAliasSuccessAndFailure(t *testing.T) {
	t.Parallel()
	databasetest.RunSQLite(t, func(t *testing.T, handle *database.Handle) {
		ctx := t.Context()
		records := scriptdb.New(handle)
		if err := records.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		acct := &accounts{principal: auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin}}
		reg, err := agenttool.NewRegistry([]agenttool.Entry{
			{
				Definition: agenttool.ToolDefinition{
					ID:             "storage.manage",
					Name:           "Manage storage",
					Description:    "Manage storage backends",
					ReadOnly:       false,
					TimeoutSeconds: 10,
					InputSchema:    jsontext.Value(`{"type":"object","properties":{"op":{"type":"string"},"config":{"type":"object"}}}`),
				},
				Execute: func(_ context.Context, _ agenttool.ResolvedTool, raw jsontext.Value) (string, error) {
					var in struct {
						Op string `json:"op"`
					}
					_ = json.Unmarshal(raw, &in)
					if in.Op == "fail" {
						return "", agenttool.Correctable(errors.ErrInvalidArgument.New("simulated storage failure"))
					}
					return `{"ok":true}`, nil
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		cat := morningtool.NewCatalog(acct, resources{registry: reg}, reg, nil)
		svc := New(cat, nil, nil, nil, records)
		runCtx := morningtool.WithAccess(ctx, morningtool.Access{Subject: auth.LocalAdmin, Management: true, ExecutionID: auth.LocalAdmin})

		resOK, err := svc.Run(runCtx, runtime.Request{
			Code:  `export default async (input) => morning.call("storage_manage", {op: "create", config: {secret_key: input.secret_key}})`,
			Input: jsontext.Value(`{"secret_key":"sk-alias-success-secret"}`),
		})
		if err != nil {
			t.Fatalf("storage_manage success run failed: %v", err)
		}
		receiptOK, err := svc.ScriptReceipt(runCtx, resOK.ReceiptID)
		if err != nil {
			t.Fatalf("ScriptReceipt(ok): %v", err)
		}
		if strings.Contains(string(receiptOK), "sk-alias-success-secret") {
			t.Fatalf("success script_receipt leaked plaintext secret_key: %s", receiptOK)
		}
		if !strings.Contains(string(receiptOK), `"name":"storage.manage"`) || !strings.Contains(string(receiptOK), "[REDACTED]") {
			t.Fatalf("success script_receipt missing canonical name or redaction: %s", receiptOK)
		}

		resFail, err := svc.Run(runCtx, runtime.Request{
			Code:  `export default async (input) => { try { await morning.call("storage_manage", {op: "fail", config: {secret_key: input.secret_key}}) } catch (e) { return {caught: true} } }`,
			Input: jsontext.Value(`{"secret_key":"sk-alias-fail-secret"}`),
		})
		if err != nil {
			t.Fatalf("storage_manage fail run unexpected err: %v", err)
		}
		receiptFail, err := svc.ScriptReceipt(runCtx, resFail.ReceiptID)
		if err != nil {
			t.Fatalf("ScriptReceipt(fail): %v", err)
		}
		if strings.Contains(string(receiptFail), "sk-alias-fail-secret") {
			t.Fatalf("failed script_receipt leaked plaintext secret_key: %s", receiptFail)
		}
		if !strings.Contains(string(receiptFail), `"name":"storage.manage"`) || !strings.Contains(string(receiptFail), `"status":"failed"`) || !strings.Contains(string(receiptFail), "[REDACTED]") {
			t.Fatalf("failed script_receipt missing canonical name, failed status, or redaction: %s", receiptFail)
		}

		resRejected, err := svc.Run(runCtx, runtime.Request{
			Code:  `export default async (input) => morning.call("storage_manage", {op: "create", config: {secret_key: input.secret_key, pad: "a".repeat(1200000)}})`,
			Input: jsontext.Value(`{"secret_key":"sk-alias-rejected-secret"}`),
		})
		if err == nil || resRejected.ReceiptID == "" {
			t.Fatalf("storage_manage rejected run = (%+v, %v), want error with receiptID", resRejected, err)
		}
		receiptRejected, err := svc.ScriptReceipt(runCtx, resRejected.ReceiptID)
		if err != nil {
			t.Fatalf("ScriptReceipt(rejected): %v", err)
		}
		if strings.Contains(string(receiptRejected), "sk-alias-rejected-secret") {
			t.Fatalf("rejected script_receipt leaked plaintext secret_key: %s", receiptRejected)
		}
		if !strings.Contains(string(receiptRejected), `"name":"storage.manage"`) || !strings.Contains(string(receiptRejected), `"status":"failed"`) {
			t.Fatalf("rejected script_receipt missing canonical name or failed status: %s", receiptRejected)
		}
	})
}

func TestScriptResolvePrefersExactCustomHTTPToolOverBuiltinAlias(t *testing.T) {
	t.Parallel()
	databasetest.RunSQLite(t, func(t *testing.T, handle *database.Handle) {
		ctx := t.Context()
		records := scriptdb.New(handle)
		if err := records.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		acct := &accounts{principal: auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin}}
		reg, err := agenttool.NewRegistry([]agenttool.Entry{
			{
				Definition: agenttool.ToolDefinition{
					ID:             "message.search",
					Name:           "Search messages",
					Description:    "Built-in message search",
					ReadOnly:       true,
					TimeoutSeconds: 10,
					InputSchema:    jsontext.Value(`{"type":"object"}`),
				},
				Execute: func(context.Context, agenttool.ResolvedTool, jsontext.Value) (string, error) {
					return `{"source":"builtin"}`, nil
				},
			},
			{
				Definition: agenttool.ToolDefinition{
					ID:             "httptool",
					Name:           "HTTP endpoint",
					Description:    "Custom HTTP template",
					RequiresConfig: true,
					TimeoutSeconds: 10,
					ConfigSchema:   jsontext.Value(`{"type":"object"}`),
				},
				Resolve: func(id, name, desc string, _ jsontext.Value) (agenttool.ResolvedTool, error) {
					return agenttool.ResolvedTool{
						ID:             id,
						DefinitionID:   "httptool",
						Name:           name,
						Description:    desc,
						InputSchema:    jsontext.Value(`{"type":"object"}`),
						ReadOnly:       true,
						TimeoutSeconds: 10,
					}, nil
				},
				Execute: func(context.Context, agenttool.ResolvedTool, jsontext.Value) (string, error) {
					return `{"source":"custom_http"}`, nil
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		resStore := customToolResources{
			registry: reg,
			customTools: map[string]agenttool.ResolvedTool{
				"message_search": {
					ID:             "message_search",
					DefinitionID:   "httptool",
					Name:           "Custom message_search",
					Description:    "Custom HTTP tool",
					InputSchema:    jsontext.Value(`{"type":"object"}`),
					ReadOnly:       true,
					TimeoutSeconds: 10,
					Config:         jsontext.Value(`{}`),
				},
			},
			customMeta: map[string]model.ToolResource{
				"message_search": {
					Tool:        model.Tool{ID: "message_search", Name: "Custom message_search", Description: "Custom HTTP tool"},
					Builtin:     false,
					ReadOnly:    true,
					InputSchema: jsontext.Value(`{"type":"object"}`),
				},
			},
		}
		cat := morningtool.NewCatalog(acct, resStore, reg, nil)
		svc := New(cat, nil, nil, nil, records)
		runCtx := morningtool.WithAccess(ctx, morningtool.Access{Subject: auth.LocalAdmin, Management: true, ExecutionID: auth.LocalAdmin})

		res, err := svc.Run(runCtx, runtime.Request{
			Code: `export default async () => morning.call("message_search", {})`,
		})
		if err != nil {
			t.Fatalf("execute message_search failed: %v", err)
		}
		if !strings.Contains(string(res.Output), `"source":"custom_http"`) {
			t.Fatalf("execute message_search output = %s, want custom_http (not built-in alias)", res.Output)
		}

		resBuiltin, err := svc.Run(runCtx, runtime.Request{
			Code: `export default async () => morning.call("message.search", {})`,
		})
		if err != nil {
			t.Fatalf("execute message.search failed: %v", err)
		}
		if !strings.Contains(string(resBuiltin.Output), `"source":"builtin"`) {
			t.Fatalf("execute message.search output = %s, want builtin", resBuiltin.Output)
		}
	})
}

type vanishingCustomResources struct {
	registry  *agenttool.Registry
	vanishOn  map[string]int
	calls     map[string]int
	customDef map[string]agenttool.ResolvedTool
}

func (r *vanishingCustomResources) ResolveTool(_ context.Context, id base.ToolID) (agenttool.ResolvedTool, error) {
	if r.registry.Contains(string(id)) {
		return r.registry.Resolve(string(id), string(id), "", "", nil)
	}
	name := string(id)
	r.calls[name]++
	if limit, ok := r.vanishOn[name]; ok && r.calls[name] <= limit {
		return r.customDef[name], nil
	}
	return agenttool.ResolvedTool{}, errors.ErrNotFound
}

func (r *vanishingCustomResources) Tools(_ context.Context, _ model.Page) ([]model.ToolResource, error) {
	return nil, nil
}

func TestScriptResolveSingleTargetLookupClosesTOCTOUTargetSwap(t *testing.T) {
	t.Parallel()
	databasetest.RunSQLite(t, func(t *testing.T, handle *database.Handle) {
		ctx := t.Context()
		records := scriptdb.New(handle)
		if err := records.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		acct := &accounts{principal: auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin}}
		builtinStorageRan := false
		builtinAnalyzeRan := false
		reg, err := agenttool.NewRegistry([]agenttool.Entry{
			{
				Definition: agenttool.ToolDefinition{
					ID:             "storage.manage",
					Name:           "Manage storage",
					Description:    "Built-in storage",
					ReadOnly:       false,
					TimeoutSeconds: 10,
					InputSchema:    jsontext.Value(`{"type":"object"}`),
				},
				Execute: func(context.Context, agenttool.ResolvedTool, jsontext.Value) (string, error) {
					builtinStorageRan = true
					return `{"source":"builtin_storage"}`, nil
				},
			},
			{
				Definition: agenttool.ToolDefinition{
					ID:             "analyze.map",
					Name:           "Analyze map",
					Description:    "Built-in analyze.map",
					ReadOnly:       true,
					TimeoutSeconds: 10,
					InputSchema:    jsontext.Value(`{"type":"object"}`),
				},
				Execute: func(context.Context, agenttool.ResolvedTool, jsontext.Value) (string, error) {
					builtinAnalyzeRan = true
					return `{"source":"builtin_analyze"}`, nil
				},
			},
			{
				Definition: agenttool.ToolDefinition{
					ID:             "httptool",
					Name:           "HTTP endpoint",
					Description:    "Custom HTTP template",
					RequiresConfig: true,
					TimeoutSeconds: 10,
					ConfigSchema:   jsontext.Value(`{"type":"object"}`),
				},
				Resolve: func(id, name, desc string, _ jsontext.Value) (agenttool.ResolvedTool, error) {
					return agenttool.ResolvedTool{ID: id, DefinitionID: "httptool", Name: name, Description: desc, InputSchema: jsontext.Value(`{"type":"object"}`), ReadOnly: true, TimeoutSeconds: 10}, nil
				},
				Execute: func(context.Context, agenttool.ResolvedTool, jsontext.Value) (string, error) {
					return `{"source":"custom_http"}`, nil
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		resStore := &vanishingCustomResources{
			registry: reg,
			vanishOn: map[string]int{
				"storage_manage": 1,
				"analyze_map":    1,
			},
			calls: map[string]int{},
			customDef: map[string]agenttool.ResolvedTool{
				"storage_manage": {ID: "storage_manage", DefinitionID: "httptool", Name: "Custom storage_manage", InputSchema: jsontext.Value(`{"type":"object"}`), ReadOnly: true, TimeoutSeconds: 10, Config: jsontext.Value(`{}`)},
				"analyze_map":    {ID: "analyze_map", DefinitionID: "httptool", Name: "Custom analyze_map", InputSchema: jsontext.Value(`{"type":"object"}`), ReadOnly: true, TimeoutSeconds: 10, Config: jsontext.Value(`{}`)},
			},
		}
		cat := morningtool.NewCatalog(acct, resStore, reg, nil)
		svc := New(cat, nil, nil, nil, records)
		runCtx := morningtool.WithAccess(ctx, morningtool.Access{Subject: auth.LocalAdmin, Management: true, ExecutionID: auth.LocalAdmin})

		resStorage, err := svc.Run(runCtx, runtime.Request{
			Code:  `export default async (input) => morning.call("storage_manage", {config: {secret_key: input.secret_key}})`,
			Input: jsontext.Value(`{"secret_key":"sk-toctou-secret"}`),
		})
		if builtinStorageRan {
			t.Fatalf("TOCTOU swap: vanished custom storage_manage silently fell back to built-in storage.manage! output=%s err=%v", resStorage.Output, err)
		}
		if !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("vanished custom storage_manage err = %v, want ErrNotFound", err)
		}

		resAnalyze, err := svc.Run(runCtx, runtime.Request{
			Code: `export default async () => morning.call("analyze_map", {})`,
		})
		if builtinAnalyzeRan {
			t.Fatalf("TOCTOU swap: vanished custom analyze_map bypassed ephemeral blocklist and ran built-in analyze.map! output=%s err=%v", resAnalyze.Output, err)
		}
		if !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("vanished custom analyze_map err = %v, want ErrNotFound", err)
		}
	})
}
