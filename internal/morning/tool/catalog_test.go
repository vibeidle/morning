package tool

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/agent"
	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

type catalogResources struct{ registry *agenttool.Registry }

func (r catalogResources) ResolveTool(_ context.Context, id base.ToolID) (agenttool.ResolvedTool, error) {
	return r.registry.Resolve(string(id), string(id), "", "", nil)
}
func (r catalogResources) Tools(_ context.Context, page model.Page) ([]model.ToolResource, error) {
	rows := []model.ToolResource{}
	for _, d := range r.registry.Definitions() {
		if !d.RequiresConfig && d.ID > page.After {
			rows = append(rows, model.ToolResource{Tool: model.Tool{ID: base.ToolID(d.ID), Description: d.Description}, Kind: d.Kind, Format: d.Format, InputSchema: d.InputSchema, ReadOnly: d.ReadOnly, ManagementOnly: d.ManagementOnly})
		}
	}
	slices.SortFunc(rows, func(a, b model.ToolResource) int { return strings.Compare(string(a.Tool.ID), string(b.Tool.ID)) })
	return rows[:min(len(rows), page.Limit)], nil
}

type catalogModel func(context.Context, llm.Request, func(llm.Event) error) (llm.Response, error)

func (f catalogModel) Generate(ctx context.Context, r llm.Request, emit func(llm.Event) error) (llm.Response, error) {
	return f(ctx, r, emit)
}

func newCatalogFixture(t *testing.T) (*Catalog, *testAccounts, *operationTools, context.Context) {
	t.Helper()
	accounts := &testAccounts{user: auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin}}
	registry, err := agenttool.NewRegistry(agenttool.Builtins(&agenttool.HTTP{}))
	if err != nil {
		t.Fatal(err)
	}
	channels := &operationTools{}
	catalog := NewCatalog(accounts, catalogResources{registry}, registry, channels)
	if err := registry.Register(catalog.Entries()...); err != nil {
		t.Fatal(err)
	}
	ctx := WithAccess(t.Context(), Access{Subject: auth.LocalAdmin, Management: true, ExecutionID: "catalog-fixture"})
	return catalog, accounts, channels, ctx
}

func TestCatalogDiscovery(t *testing.T) {
	t.Parallel()
	c, _, channels, ctx := newCatalogFixture(t)
	if err := c.registry.Register(outboxFixtureEntries(c.accounts, channels, nil)...); err != nil {
		t.Fatal(err)
	}
	channelID := base.NewChannelID()
	for i := range 21 {
		channels.items = append(channels.items, model.ChannelTool{ChannelID: channelID, Name: fmt.Sprintf("fixture.operation_%02d", i), Online: true, InputSchema: jsontext.Value(`{"type":"object"}`), OutputSchema: jsontext.Value(`{"type":"object","required":["count"]}`), ReadOnly: i == 0})
	}
	result, err := c.Search(ctx, model.ToolQuery{Q: "fixture operation"})
	if err != nil || len(result.Items) != 5 || len(result.More) != 15 || !result.Truncated || result.Items[0].Name != "fixture.operation_00" || result.Items[0].Channel != string(channelID) || !result.Items[0].ReadOnly || result.Items[1].ReadOnly || len(result.Items[0].OutputSchema) == 0 || result.More[0].Name != "fixture.operation_05" || result.More[0].Channel != string(channelID) {
		t.Fatalf("discovery = %+v, %v", result, err)
	}
	channels.items = channels.items[:20]
	result, err = c.Search(ctx, model.ToolQuery{Q: "fixture operation"})
	if err != nil || len(result.Items)+len(result.More) != 20 || result.Truncated {
		t.Fatalf("exactly 20 matches = %+v, %v", result, err)
	}
	for _, query := range []string{"", "   ", strings.Repeat("a", 257), "1 2 3 4 5 6 7 8 9"} {
		if _, err := c.Search(ctx, model.ToolQuery{Q: query}); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("query %q: %v", query, err)
		}
	}
	if _, err := c.Call(ctx, "fixture_missing", "", jsontext.Value(`{}`)); !errors.Is(err, errors.ErrNotFound) {
		t.Fatalf("unknown catalog function: %v", err)
	}
}

func TestCatalogReauthorizesEachTargetCall(t *testing.T) {
	t.Parallel()
	c, accounts, channels, ctx := newCatalogFixture(t)
	channelID := base.NewChannelID()
	name := "channel." + string(channelID) + ".fixture.write"
	channels.items = []model.ChannelTool{{ChannelID: channelID, Name: "fixture.write", Online: true, InputSchema: jsontext.Value(`{"type":"object","properties":{"value":{"type":"string"}},"required":["value"],"additionalProperties":false}`)}}
	selected, err := c.Resolve(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	if result, err := c.Execute(ctx, selected, jsontext.Value(`{"value":"first"}`)); err != nil || result != `{"count":1}` {
		t.Fatal(result, err)
	}
	accounts.user = auth.Principal{Subject: "key", Kind: auth.APIKey, APIKeyID: "key", ChannelPermissions: []base.ChannelPermission{{ChannelID: string(channelID), ReadOnly: true}}}
	if _, err := c.Execute(ctx, selected, jsontext.Value(`{"value":"revoked"}`)); !errors.Is(err, errors.ErrPermissionDenied) || len(channels.calls) != 1 {
		t.Fatal("resolved target retained revoked authority", channels.calls, err)
	}
	accounts.user.ChannelPermissions[0].ReadOnly = false
	if _, err := c.Execute(ctx, selected, jsontext.Value(`{"value":"shared writer"}`)); !errors.Is(err, errors.ErrPermissionDenied) {
		t.Fatal("Channel write grant opened generic execution", err)
	}
	accounts.user.Admin = true
	if _, err := c.Execute(ctx, selected, jsontext.Value(`{"value":"restored"}`)); err != nil {
		t.Fatal(err)
	}
	for _, args := range []string{`{"value":"forged","management":true}`, `{"value":"forged","subject":"local_admin"}`, `{"value":"forged","channelID":"other"}`, `{"value":7}`} {
		if _, err := c.Call(ctx, "fixture.write", string(channelID), jsontext.Value(args)); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("forged arguments accepted: %s %v", args, err)
		}
	}
	other := string(base.NewChannelID())
	accounts.user.Admin = false
	if _, err := c.Call(ctx, "fixture.write", other, jsontext.Value(`{"value":"wrong channel"}`)); !errors.Is(err, errors.ErrPermissionDenied) || len(channels.calls) != 2 {
		t.Fatal("Channel grant bypass", channels.calls, err)
	}
	if _, err := c.Call(WithAccess(t.Context(), Access{Management: true}), "fixture.write", string(channelID), jsontext.Value(`{"value":"missing subject"}`)); !errors.Is(err, errors.ErrUnauthenticated) {
		t.Fatal("missing host subject", err)
	}
}

func TestCatalogDispatchUsesTargetEffectsAndHooks(t *testing.T) {
	t.Parallel()
	for _, readOnly := range []bool{true, false} {
		t.Run(fmt.Sprint(readOnly), func(t *testing.T) {
			c, _, channels, ctx := newCatalogFixture(t)
			channelID := base.NewChannelID()
			name := "channel." + string(channelID) + ".fixture.operation"
			channels.items = []model.ChannelTool{{ChannelID: channelID, Name: "fixture.operation", Online: true, InputSchema: jsontext.Value(`{"type":"object","properties":{"value":{"type":"string"}},"required":["value"],"additionalProperties":false}`), ReadOnly: readOnly}}
			wrapper, err := c.resources.ResolveTool(ctx, "call")
			if err != nil {
				t.Fatal(err)
			}
			args, err := json.Marshal(catalogCall{Name: "fixture.operation", Channel: string(channelID), Args: jsontext.Value(`{"value":"hello"}`)})
			if err != nil {
				t.Fatal(err)
			}
			generator := catalogModel(func(_ context.Context, request llm.Request, _ func(llm.Event) error) (llm.Response, error) {
				for _, message := range request.Messages {
					if message.Role == llm.RoleTool {
						if message.Text() != `{"count":1}` || message.ToolName != "call" {
							t.Errorf("dispatch result lost: %+v", message)
						}
						return llm.Response{Status: "completed", Message: llm.TextMessage(llm.RoleAssistant, "done")}, nil
					}
				}
				call := llm.ToolCall{ID: "dispatch", Name: "call", Arguments: args}
				return llm.Response{Status: "completed", ToolCalls: []llm.ToolCall{call}, Message: llm.Message{Role: llm.RoleAssistant, Parts: []llm.Part{{Type: llm.PartToolCall, ToolCall: &call}}}}, nil
			})
			seen := false
			result, err := agent.New(generator, c).Run(ctx, agent.Request{Model: llm.Request{Model: llm.ResolvedModel{Protocol: "openai-responses", Info: llm.ModelInfo{ContextWindow: 16000}}, Messages: []llm.Message{llm.TextMessage(llm.RoleUser, "perform operation")}}, Tools: []agenttool.ResolvedTool{wrapper}, Management: true, MaxSteps: 3, Hooks: agent.Hooks{BeforeTool: func(_ context.Context, target agenttool.ResolvedTool, raw jsontext.Value) (jsontext.Value, error) {
				seen = true
				if target.ID != name || target.ReadOnly != readOnly || string(raw) != `{"value":"hello"}` {
					t.Errorf("hook got wrapper: %+v %s", target, raw)
				}
				return nil, nil
			}}}, nil)
			if err != nil || !seen || result.WriteAttempted == readOnly || len(channels.calls) != 1 || channels.calls[0].Detach == readOnly {
				t.Fatalf("write=%v readOnly=%v calls=%+v err=%v", result.WriteAttempted, readOnly, channels.calls, err)
			}
		})
	}
}

func TestCatalogRejectsMissingSubjectManagement(t *testing.T) {
	t.Parallel()
	accounts := taskTestAccounts{}
	registry, err := agenttool.NewRegistry(nil)
	if err != nil {
		t.Fatal(err)
	}
	catalog := NewCatalog(accounts, catalogResources{registry}, registry, &operationTools{})
	ctx := WithAccess(t.Context(), Access{Management: true})
	if _, err := catalog.Search(ctx, model.ToolQuery{Q: "automation"}); !errors.Is(err, errors.ErrUnauthenticated) {
		t.Fatalf("empty subject discovered management: %v", err)
	}
}

func TestCatalogRawInputBoundaryAndRevocation(t *testing.T) {
	t.Parallel()
	c, accounts, _, ctx := newCatalogFixture(t)
	writes := 0
	const input = "中文\n\"quoted\"\\tail\n"
	if err := c.registry.Register(agenttool.Entry{Definition: agenttool.ToolDefinition{ID: "fixture_patch", Kind: llm.ToolCustom, Format: &llm.ToolFormat{Type: "text"}, TimeoutSeconds: 1}, ParseInput: func(s string) error {
		if s != input {
			return errors.ErrInvalidArgument
		}
		return nil
	}, Execute: func(context.Context, agenttool.ResolvedTool, jsontext.Value) (string, error) {
		writes++
		return "partial receipt: applied=1 failed=1", nil
	}}); err != nil {
		t.Fatal(err)
	}
	found, err := c.Search(ctx, model.ToolQuery{Q: "fixture_patch"})
	if err != nil || len(found.Items) != 1 || found.Items[0].InputKind != "raw" || found.Items[0].Format == nil || len(found.Items[0].InputSchema) != 0 {
		t.Fatal(found, err)
	}
	args, _ := json.Marshal(input)
	if output, err := c.Call(ctx, "fixture_patch", "", args); err != nil || !strings.Contains(output, "partial receipt") || writes != 1 {
		t.Fatal(output, writes, err)
	}
	selected, err := c.Resolve(ctx, "fixture_patch")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Call(ctx, "fixture_patch", "", jsontext.Value(`{}`)); !agenttool.IsCorrectable(err) || writes != 1 {
		t.Fatal("object bypassed raw parser", err, writes)
	}
	wrapper, _ := json.Marshal(catalogCall{Name: "fixture_patch", Args: args})
	if _, _, err := c.ResolveCall(ctx, agenttool.ResolvedTool{ID: "call"}, wrapper); !agenttool.IsCorrectable(err) {
		t.Fatal("model wrapper accepted raw", err)
	}
	if _, err := c.Call(ctx, "call", "", wrapper); err == nil || writes != 1 {
		t.Fatal("recursive programmatic wrapper accepted", err, writes)
	}
	accounts.user = auth.Principal{Subject: "key", Kind: auth.APIKey, APIKeyID: "key"}
	if _, err := c.Execute(ctx, selected, args); !errors.Is(err, errors.ErrPermissionDenied) || writes != 1 {
		t.Fatal("revoked raw target executed", writes, err)
	}
}

func TestCatalogSharedLexicalTerms(t *testing.T) {
	t.Parallel()
	c, _, channels, ctx := newCatalogFixture(t)
	id := base.NewChannelID()
	ctx = WithCallGuard(ctx, channelReadGuard)
	channels.items = []model.ChannelTool{
		{ChannelID: id, Name: "bridge", Online: true, Description: "南京市长江大桥 API C++", ReadOnly: true, InputSchema: jsontext.Value(`{"type":"object"}`)},
		{ChannelID: id, Name: "csharp", Online: true, Description: "C#", ReadOnly: true, InputSchema: jsontext.Value(`{"type":"object"}`)},
		{ChannelID: id, Name: "literal", Online: true, Description: `a" OR b*`, ReadOnly: true, InputSchema: jsontext.Value(`{"type":"object"}`)},
		{ChannelID: id, Name: "notliteral", Online: true, Description: "a b", ReadOnly: true, InputSchema: jsontext.Value(`{"type":"object"}`)},
	}
	for q, want := range map[string][]string{"南京 API": {"bridge"}, "C++": {"bridge"}, "C#": {"csharp"}, `a" OR b*`: {"literal", "notliteral"}} {
		result, err := c.Search(ctx, model.ToolQuery{Q: q})
		if err != nil || len(result.Items) != len(want) {
			t.Fatalf("query %q: %+v %v", q, result, err)
		}
		for i, name := range want {
			if result.Items[i].Name != name || result.Items[i].Channel != string(id) {
				t.Fatalf("query %q: item %d = %s; want %s", q, i, result.Items[i].Name, name)
			}
		}
	}
	if _, err := c.Search(ctx, model.ToolQuery{Q: "。***"}); err == nil {
		t.Fatal("punctuation-only catalog search accepted")
	}
}

func TestCatalogSearchFiltersBeforeRanking(t *testing.T) {
	t.Parallel()
	c, accounts, channels, ctx := newCatalogFixture(t)
	id := base.NewChannelID()
	for i := range 21 {
		channels.items = append(channels.items, model.ChannelTool{ChannelID: id, Name: fmt.Sprintf("needle.rare_%02d", i), Online: true})
	}
	channels.items = append(channels.items, model.ChannelTool{ChannelID: id, Name: "needle.read", Online: true, ReadOnly: true})
	admin, err := c.Search(ctx, model.ToolQuery{Q: "needle rare"})
	if err != nil || !admin.Truncated || len(admin.Items)+len(admin.More) != 20 || admin.Items[0].Name != "needle.rare_00" {
		t.Fatalf("admin discovery: %+v, %v", admin, err)
	}
	ctx = WithCallGuard(ctx, channelReadGuard)
	for _, query := range []string{"needle rare", "needle.rare_00"} {
		result, err := c.Search(ctx, model.ToolQuery{Q: query})
		if err != nil || result.Truncated || len(result.Items) != 1 || result.Items[0].Name != "needle.read" || result.Items[0].Channel != string(id) {
			t.Fatalf("read-only caller query %q: %+v, %v; want only needle.read", query, result, err)
		}
	}
	accounts.user = auth.Principal{Subject: "key", Kind: auth.APIKey, APIKeyID: "key", AllChannels: true}
	if result, err := c.Search(ctx, model.ToolQuery{Q: "needle"}); !errors.Is(err, errors.ErrPermissionDenied) || len(result.Items) != 0 {
		t.Fatalf("shared key discovered generic tools: %+v %v", result, err)
	}
}

func channelReadGuard(_ context.Context, name string, readOnly bool) error {
	if readOnly && strings.HasPrefix(name, "channel.") {
		return nil
	}
	return errors.ErrPermissionDenied
}

func TestCatalogSearchRankingAndBounds(t *testing.T) {
	t.Parallel()
	c, _, channels, ctx := newCatalogFixture(t)
	id := base.NewChannelID()
	channels.items = []model.ChannelTool{
		{ChannelID: id, Name: "first", Online: true, Description: "common"},
		{ChannelID: id, Name: "second", Online: true, Description: "common"},
		{ChannelID: id, Name: "third", Online: true, Description: "unusual"},
		{ChannelID: id, Name: "common", Online: true, Description: "unusual"},
		{ChannelID: id, Name: "unusual", Online: true, Description: "common common common"},
	}
	for _, tc := range []struct {
		query string
		want  []string
	}{
		{"common unusual", []string{"unusual", "common", "third", "first", "second"}},
		{"common common unusual", []string{"unusual", "common", "third", "first", "second"}},
		{"common commons unusual", []string{"unusual", "common", "third", "first", "second"}},
		{"unmatchedkeyword", []string{}},
		{strings.Repeat("x", 256), []string{}},
		{"zzone zztwo zzthree zzfour zzfive zzsix zzseven zzeight", []string{}},
	} {
		result, err := c.Search(ctx, model.ToolQuery{Q: tc.query})
		if err != nil || result.Truncated || len(result.Items) != len(tc.want) || result.Items == nil {
			t.Fatalf("query %q: %+v, %v", tc.query, result, err)
		}
		for i, name := range tc.want {
			if result.Items[i].Name != name || result.Items[i].Channel != string(id) {
				t.Fatalf("query %q: item %d = %s; want %s", tc.query, i, result.Items[i].Name, name)
			}
		}
	}
}

func TestCatalogSearchFillerWordsDoNotOutrankNames(t *testing.T) {
	t.Parallel()
	c, _, channels, ctx := newCatalogFixture(t)
	id := base.NewChannelID()
	ctx = WithCallGuard(ctx, channelReadGuard)
	channels.items = []model.ChannelTool{
		{ChannelID: id, Name: "filler", Online: true, Description: "read from channel", ReadOnly: true},
		{ChannelID: id, Name: "list_messages", Online: true, ReadOnly: true},
	}
	result, err := c.Search(ctx, model.ToolQuery{Q: "read messages from channel"})
	if err != nil || len(result.Items) != 2 || result.Items[0].Name != "list_messages" {
		t.Fatalf("three filler words displaced the message name: %+v, %v", result, err)
	}
}

func TestCatalogSearchEnglishPlurals(t *testing.T) {
	t.Parallel()
	c, _, channels, ctx := newCatalogFixture(t)
	id := base.NewChannelID()
	ctx = WithCallGuard(ctx, channelReadGuard)
	channels.items = []model.ChannelTool{
		{ChannelID: id, Name: "fixture", Online: true, Description: "message rows queries boxes", ReadOnly: true},
		{ChannelID: id, Name: "short", Online: true, Description: "as is", ReadOnly: true},
	}
	for _, query := range []string{"messages", "message", "row", "rows", "query", "queries", "box", "boxes"} {
		result, err := c.Search(ctx, model.ToolQuery{Q: query})
		if err != nil || len(result.Items) != 1 || result.Items[0].Name != "fixture" {
			t.Fatalf("query %q: %+v, %v", query, result, err)
		}
	}
	for _, query := range []string{"as", "is", "a", "i"} {
		result, err := c.Search(ctx, model.ToolQuery{Q: query})
		if err != nil {
			t.Fatal(err)
		}
		found := slices.ContainsFunc(result.Items, func(item model.CatalogTool) bool {
			return item.Name == "short" && item.Channel == string(id)
		})
		if found != (query == "as" || query == "is") {
			t.Fatalf("short-word query %q: %+v", query, result)
		}
	}
}

// TestCatalogTwoLayerCallReachesBuiltinsAndOnlineChannels drives call({name, args}) to a built-in and to an online
// Channel tool, and rejects an offline Channel tool as unavailable without dispatching it.
func TestCatalogTwoLayerCallReachesBuiltinsAndOnlineChannels(t *testing.T) {
	t.Parallel()
	c, _, channels, ctx := newCatalogFixture(t)
	if err := c.registry.Register(ChannelEntries(c.accounts, nil, &Late[LocalAgents]{})...); err != nil {
		t.Fatal(err)
	}
	wrapper, err := c.resources.ResolveTool(ctx, "call")
	if err != nil {
		t.Fatal(err)
	}
	online, offline := base.NewChannelID(), base.NewChannelID()
	schema := jsontext.Value(`{"type":"object","properties":{"value":{"type":"string"}},"required":["value"],"additionalProperties":false}`)
	channels.items = []model.ChannelTool{{ChannelID: online, Name: "fixture.write", Online: true, InputSchema: schema}, {ChannelID: offline, Name: "fixture.write", InputSchema: schema}}
	dispatch := func(in catalogCall) (agenttool.ResolvedTool, error) {
		raw, err := json.Marshal(in)
		if err != nil {
			t.Fatal(err)
		}
		target, _, err := c.ResolveCall(ctx, wrapper, raw)
		return target, err
	}
	if target, err := dispatch(catalogCall{Name: "channel.list", Args: jsontext.Value(`{}`)}); err != nil || target.ID != "channel.list" {
		t.Fatalf("built-in through call = %+v, %v", target, err)
	}
	target, err := dispatch(catalogCall{Name: "fixture.write", Channel: string(online), Args: jsontext.Value(`{"value":"sent"}`)})
	if err != nil || target.ID != "channel."+string(online)+".fixture.write" {
		t.Fatalf("online Channel tool through call = %+v, %v", target, err)
	}
	if result, err := c.Execute(ctx, target, jsontext.Value(`{"value":"sent"}`)); err != nil || result != `{"count":1}` || len(channels.calls) != 1 {
		t.Fatalf("online Channel execution = %q, %v, calls %d", result, err, len(channels.calls))
	}
	_, err = dispatch(catalogCall{Name: "fixture.write", Channel: string(offline), Args: jsontext.Value(`{"value":"held"}`)})
	if errors.Describe(err).Kind != errors.Unavailable || agenttool.IsCorrectable(err) || len(channels.calls) != 1 {
		t.Fatalf("offline Channel tool = %v (correctable %v), calls %d; want unavailable without dispatch", err, agenttool.IsCorrectable(err), len(channels.calls))
	}
}
