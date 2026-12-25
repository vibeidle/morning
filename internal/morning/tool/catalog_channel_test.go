package tool

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/agent"
	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/channelclient"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// Every standard protocol tool a Channel declares, plus an extension, all online.
func standardChannelTools(channelID base.ChannelID) []model.ChannelTool {
	names := []string{
		channelclient.ToolChannelInfo, channelclient.ToolContactGet, channelclient.ToolGroupGet, channelclient.ToolSessionList,
		channelclient.ToolSessionGet, channelclient.ToolSessionCreate, channelclient.ToolSessionCancel, channelclient.ToolMessageList,
		channelclient.ToolMessageEstimate, channelclient.ToolMessageSearch, channelclient.ToolMessageGet, channelclient.ToolMessageSend, channelclient.ToolSubmessageList,
		channelclient.ToolSubsessionGet, channelclient.ToolSyncPull, channelclient.ToolFileResolve,
	}
	out := []model.ChannelTool{}
	for _, name := range names {
		out = append(out, model.ChannelTool{ChannelID: channelID, Name: name, Online: true, Title: "Send message", Description: "Send a message to a session", InputSchema: jsontext.Value(`{"type":"object"}`)})
	}
	return append(out, model.ChannelTool{ChannelID: channelID, Name: "archive.list", Online: true, Description: "List archived messages", ReadOnly: true, InputSchema: jsontext.Value(`{"type":"object"}`)})
}

func TestCatalogHidesStandardChannelTools(t *testing.T) {
	t.Parallel()
	c, _, channels, ctx := newCatalogFixture(t)
	if err := c.registry.Register(outboxFixtureEntries(c.accounts, channels, nil)...); err != nil {
		t.Fatal(err)
	}
	channelID := base.NewChannelID()
	channels.items = standardChannelTools(channelID)
	for _, query := range []model.ToolQuery{{Q: "send message"}, {Q: "message"}, {Q: "session"}, {Channel: string(channelID)}, {Domain: "channel"}} {
		result, err := c.Search(ctx, query)
		if err != nil {
			t.Fatal(query, err)
		}
		names := []string{}
		for _, item := range result.Items {
			names = append(names, item.Name)
		}
		for _, item := range result.More {
			names = append(names, item.Name)
		}
		for _, name := range names {
			if channelclient.IsStandardTool(name) {
				t.Fatalf("search %+v surfaced standard tool %s: %v", query, name, names)
			}
		}
		if query.Q == "send message" && (len(names) == 0 || names[0] != "outbox.send") {
			t.Fatalf("search send message = %v, want morning's outbox.send first", names)
		}
		if query.Channel != "" && (len(names) != 1 || names[0] != "archive.list") {
			t.Fatalf("Channel filter = %v, want only the extension", names)
		}
	}
	exact, err := c.Search(ctx, model.ToolQuery{Names: []string{channelclient.ToolMessageSend, "archive.list"}})
	if err != nil || len(exact.Items) != 1 || exact.Items[0].Name != "archive.list" || len(exact.Missing) != 1 || exact.Missing[0] != channelclient.ToolMessageSend {
		t.Fatalf("exact names = %+v, %v", exact, err)
	}
	capabilities, err := c.CapabilityMap(ctx)
	if err != nil || len(capabilities.Channels) != 1 || strings.Join(capabilities.Channels[0].Tools, ",") != "archive.list" {
		t.Fatalf("capability map = %+v, %v", capabilities, err)
	}
	if _, err := c.Call(ctx, channelclient.ToolMessageSend, string(channelID), jsontext.Value(`{}`)); !errors.Is(err, errors.ErrInvalidArgument) || !agenttool.IsCorrectable(err) || !strings.Contains(err.Error(), "outbox.draft") {
		t.Fatalf("standard tool call = %v", err)
	}
	if _, err := c.Call(ctx, channelclient.ToolMessageSearch, string(channelID), jsontext.Value(`{"keyword":"hi"}`)); !errors.Is(err, errors.ErrInvalidArgument) || !agenttool.IsCorrectable(err) || !strings.Contains(err.Error(), "built-in message.search") {
		t.Fatalf("standard message.search call = %v", err)
	}
	if _, err := c.Call(ctx, "channel."+string(channelID)+".archive.list", "", jsontext.Value(`{}`)); !errors.Is(err, errors.ErrInvalidArgument) || !agenttool.IsCorrectable(err) {
		t.Fatalf("qualified name without channel = %v", err)
	}
	if len(channels.calls) != 0 {
		t.Fatal("rejected calls reached the Channel", channels.calls)
	}
	if out, err := c.Call(ctx, "archive.list", string(channelID), jsontext.Value(`{}`)); err != nil || out != `{"count":1}` || len(channels.calls) != 1 || channels.calls[0].Name != "archive.list" {
		t.Fatalf("extension call = %s %v %+v", out, err, channels.calls)
	}
}

func TestCatalogOfflineChannelIsUnavailable(t *testing.T) {
	t.Parallel()
	c, _, channels, ctx := newCatalogFixture(t)
	channelID := base.NewChannelID()
	channels.items = []model.ChannelTool{{ChannelID: channelID, Name: "archive.list", Online: false, Description: "List archived messages", ReadOnly: true, InputSchema: jsontext.Value(`{"type":"object"}`)}}
	result, err := c.Search(ctx, model.ToolQuery{Q: "archive"})
	if err != nil || len(result.Items)+len(result.More) != 0 {
		t.Fatalf("offline tool discovered: %+v %v", result, err)
	}
	if capabilities, err := c.CapabilityMap(ctx); err != nil || len(capabilities.Channels) != 0 {
		t.Fatalf("offline Channel in capability map: %+v %v", capabilities, err)
	}
	_, err = c.Call(ctx, "archive.list", string(channelID), jsontext.Value(`{}`))
	if errors.Describe(err).Kind != errors.Unavailable || agenttool.IsCorrectable(err) || !agenttool.IsPreDispatchError(err) {
		t.Fatalf("offline call = %v (correctable %v, preDispatch %v)", err, agenttool.IsCorrectable(err), agenttool.IsPreDispatchError(err))
	}
	tagged, ok := errors.AsType[interface {
		error
		Data() map[string]any
	}](err)
	if !ok || tagged.Data()["retryable"] != true {
		t.Fatalf("offline call is not retryable: %v", err)
	}

	wrapper, err := c.resources.ResolveTool(ctx, "call")
	if err != nil {
		t.Fatal(err)
	}
	args, err := json.Marshal(catalogCall{Name: "archive.list", Channel: string(channelID), Args: jsontext.Value(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	var seen string
	requests := 0
	generator := catalogModel(func(_ context.Context, request llm.Request, _ func(llm.Event) error) (llm.Response, error) {
		requests++
		if requests > 1 {
			return llm.Response{Status: "completed", Text: "Channel is offline", Message: llm.TextMessage(llm.RoleAssistant, "Channel is offline")}, nil
		}
		call := llm.ToolCall{ID: "offline", Name: "call", Arguments: args}
		return llm.Response{Status: "completed", ToolCalls: []llm.ToolCall{call}, Message: llm.Message{Role: llm.RoleAssistant, Parts: []llm.Part{{Type: llm.PartToolCall, ToolCall: &call}}}}, nil
	})
	runResult, err := agent.New(generator, c).Run(ctx, agent.Request{Model: llm.Request{Model: llm.ResolvedModel{Protocol: "openai-responses", Info: llm.ModelInfo{ContextWindow: 16000}}, Messages: []llm.Message{llm.TextMessage(llm.RoleUser, "list archive")}}, Tools: []agenttool.ResolvedTool{wrapper}, Management: true, MaxSteps: 3, Hooks: agent.Hooks{ToolResult: func(_ context.Context, projection agent.ToolProjection) { seen = projection.Error }}}, nil)
	if err != nil || runResult.WriteAttempted || requests != 2 {
		t.Fatalf("offline call through call: result=%+v err=%v after %d model requests", runResult, err, requests)
	}
	if !strings.Contains(seen, "offline") || !strings.Contains(seen, "temporarily unavailable") || strings.Contains(seen, "corrected call") {
		t.Fatalf("model saw %q", seen)
	}
	if len(channels.calls) != 0 {
		t.Fatal("offline call reached the Channel", channels.calls)
	}
}

func TestCatalogReadOnlyDisconnectRecoverableInRunnerWhileWrite503Uncertain(t *testing.T) {
	t.Parallel()
	c, _, channels, ctx := newCatalogFixture(t)
	channelID := base.NewChannelID()
	channels.items = []model.ChannelTool{
		{ChannelID: channelID, Name: "archive.read", Online: true, ReadOnly: true, InputSchema: jsontext.Value(`{"type":"object"}`)},
		{ChannelID: channelID, Name: "archive.write", Online: true, ReadOnly: false, InputSchema: jsontext.Value(`{"type":"object"}`)},
	}
	channels.callFn = func(context.Context, model.ToolInvocation) (jsontext.Value, error) {
		return nil, errors.ErrUnavailable.New("")
	}

	_, readErr := c.Call(ctx, "archive.read", string(channelID), jsontext.Value(`{}`))
	if readErr == nil || errors.Describe(readErr).Kind != errors.Unavailable || agenttool.IsCorrectable(readErr) {
		t.Fatalf("read-only channel disconnect should keep Unavailable without Correctable so direct JS still stops: %v", readErr)
	}

	wrapper, err := c.resources.ResolveTool(ctx, "call")
	if err != nil {
		t.Fatal(err)
	}
	readArgs, err := json.Marshal(catalogCall{Name: "archive.read", Channel: string(channelID), Args: jsontext.Value(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	requests := 0
	var seenReadError string
	generator := catalogModel(func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
		requests++
		if requests > 1 {
			seenReadError = req.Messages[len(req.Messages)-1].Text()
			return llm.Response{Status: "completed", Text: "Read unavailable handled", Message: llm.TextMessage(llm.RoleAssistant, "Read unavailable handled")}, nil
		}
		call := llm.ToolCall{ID: "ro_disc", Name: "call", Arguments: readArgs}
		return llm.Response{Status: "completed", ToolCalls: []llm.ToolCall{call}, Message: llm.Message{Role: llm.RoleAssistant, Parts: []llm.Part{{Type: llm.PartToolCall, ToolCall: &call}}}}, nil
	})
	runResult, err := agent.New(generator, c).Run(ctx, agent.Request{Model: llm.Request{Model: llm.ResolvedModel{Protocol: "openai-responses", Info: llm.ModelInfo{ContextWindow: 16000}}, Messages: []llm.Message{llm.TextMessage(llm.RoleUser, "read archive")}}, Tools: []agenttool.ResolvedTool{wrapper}, Management: true, MaxSteps: 3}, nil)
	if err != nil || runResult.WriteAttempted || requests != 2 {
		t.Fatalf("runner read-only disconnect should recover cleanly without writeAttempted: result=%+v err=%v requests=%d", runResult, err, requests)
	}
	if !strings.Contains(seenReadError, "temporarily unavailable") || strings.HasPrefix(seenReadError, "Note: this tool failed after execution started") {
		t.Fatalf("unexpected read-only disconnect message: %q", seenReadError)
	}

	_, writeErr := c.Call(ctx, "archive.write", string(channelID), jsontext.Value(`{}`))
	if writeErr == nil || agenttool.IsCorrectable(writeErr) || agenttool.IsPreDispatchError(writeErr) {
		t.Fatalf("post-dispatch write 503 must stay non-clean/uncertain: err=%v correctable=%v preDispatch=%v", writeErr, agenttool.IsCorrectable(writeErr), agenttool.IsPreDispatchError(writeErr))
	}
	if errors.Describe(writeErr).Kind != errors.Unavailable {
		t.Fatalf("write 503 kind = %v, want unavailable", errors.Describe(writeErr).Kind)
	}
}

type aliasResolver map[string][]model.Channel

func (r aliasResolver) ResolveChannel(_ context.Context, ref string, _ *auth.Principal) (model.Channel, error) {
	found := r[ref]
	switch len(found) {
	case 0:
		return model.Channel{}, errors.ErrNotFound.New("Channel not found")
	case 1:
		return found[0], nil
	}
	ids := []string{}
	for _, row := range found {
		ids = append(ids, string(row.ID))
	}
	return model.Channel{}, errors.ErrConflict.Newf("Channel reference is ambiguous: %s", strings.Join(ids, ", "))
}

func TestCatalogCallResolvesChannelReferences(t *testing.T) {
	t.Parallel()
	c, accounts, channels, ctx := newCatalogFixture(t)
	first, second := base.NewChannelID(), base.NewChannelID()
	channels.items = []model.ChannelTool{{ChannelID: first, Name: "archive.list", Online: true, ReadOnly: true, InputSchema: jsontext.Value(`{"type":"object"}`)}}
	c.accounts = WithChannelResolver(accounts, aliasResolver{
		"work":   {{ID: first, Alias: "work"}},
		"shared": {{ID: first, Name: "shared"}, {ID: second, Name: "shared"}},
	})
	if out, err := c.Call(ctx, "archive.list", "work", jsontext.Value(`{}`)); err != nil || out != `{"count":1}` || len(channels.calls) != 1 || channels.calls[0].ChannelID != first {
		t.Fatalf("alias call = %s %v %+v", out, err, channels.calls)
	}
	_, err := c.Call(ctx, "archive.list", "shared", jsontext.Value(`{}`))
	if !agenttool.IsCorrectable(err) || !errors.Is(err, errors.ErrConflict) {
		t.Fatalf("ambiguous alias = %v", err)
	}
	tagged, ok := errors.AsType[interface {
		error
		Data() map[string]any
	}](err)
	hint := ""
	if ok {
		hint, _ = tagged.Data()["hint"].(string)
	}
	if !strings.Contains(hint, string(first)) || !strings.Contains(hint, string(second)) {
		t.Fatalf("ambiguous alias hint = %q", hint)
	}
	if _, err := c.Call(ctx, "archive.list", "missing", jsontext.Value(`{}`)); !agenttool.IsCorrectable(err) || !errors.Is(err, errors.ErrNotFound) {
		t.Fatalf("missing Channel = %v", err)
	}
	if len(channels.calls) != 1 {
		t.Fatal("failed references reached the Channel", channels.calls)
	}
}

type stubInstalledFunctions struct {
	accounts *testAccounts
	tools    map[string]agenttool.ResolvedTool
	errs     map[string]error
}

func (s stubInstalledFunctions) SearchDocuments(context.Context) ([]model.SearchObject, error) {
	return nil, nil
}

func (s stubInstalledFunctions) CatalogDeclarations(context.Context, bool) ([]model.CatalogTool, error) {
	return nil, nil
}

func (s stubInstalledFunctions) Resolve(_ context.Context, name string) (agenttool.ResolvedTool, error) {
	if s.accounts != nil && !s.accounts.user.IsAdmin() {
		return agenttool.ResolvedTool{}, errors.ErrPermissionDenied
	}
	if err, ok := s.errs[name]; ok {
		return agenttool.ResolvedTool{}, err
	}
	if t, ok := s.tools[name]; ok {
		return t, nil
	}
	return agenttool.ResolvedTool{}, errors.ErrNotFound.New("Installed function not found: " + name)
}

func (s stubInstalledFunctions) ValidateCall(context.Context, agenttool.ResolvedTool, jsontext.Value) error {
	return nil
}

func (s stubInstalledFunctions) Execute(context.Context, agenttool.ResolvedTool, jsontext.Value) (string, error) {
	return `{"ok":true}`, nil
}

func TestCatalogResolveTargetIgnoresExtraneousChannelForBuiltins(t *testing.T) {
	t.Parallel()
	c, accounts, channels, ctx := newCatalogFixture(t)
	if err := c.registry.Register(WorkspaceEntries(accounts, nil)...); err != nil {
		t.Fatal(err)
	}
	if err := c.registry.Register(
		entry(accounts, builtin("message.read", "Read messages", "Read messages", true, false, 15, object("")), func(context.Context, Access, struct{}) (any, error) {
			return map[string]bool{"ok": true}, nil
		}),
		entry(accounts, builtin("message.search", "Search messages", "Search messages", true, false, 15, object("")), func(context.Context, Access, struct{}) (any, error) {
			return map[string]bool{"ok": true}, nil
		}),
	); err != nil {
		t.Fatal(err)
	}
	c.SetInstalledFunctions(stubInstalledFunctions{
		accounts: accounts,
		tools: map[string]agenttool.ResolvedTool{
			"acme.summarize": {ID: "acme.summarize", DefinitionID: "plugin", Name: "Summarize", ReadOnly: true},
		},
		errs: map[string]error{
			"acme.disabled": errors.ErrUnavailable.New("Plugin is disabled"),
		},
	})
	channelID := base.NewChannelID()
	channels.items = []model.ChannelTool{
		{ChannelID: channelID, Name: "archive.list", Online: true, ReadOnly: true, InputSchema: jsontext.Value(`{"type":"object"}`)},
		{ChannelID: channelID, Name: "acme.summarize", Online: true, ReadOnly: true, InputSchema: jsontext.Value(`{"type":"object"}`)},
	}
	c.accounts = WithChannelResolver(accounts, aliasResolver{
		string(channelID): {{ID: channelID, Name: "Discord"}},
		"work":            {{ID: channelID, Alias: "work"}},
	})

	for _, builtinName := range []string{"doc.search", "doc.list", "doc.read", "message.read", "message.search"} {
		resolved, err := c.ResolveTarget(ctx, builtinName, "commentary")
		if err != nil || resolved.ID != builtinName {
			t.Fatalf("ResolveTarget(%q, %q) = %+v, %v; want built-in resolved", builtinName, "commentary", resolved, err)
		}
	}

	for _, extraneousChannel := range []string{"commentary", string(channelID), "work"} {
		resolved, err := c.ResolveTarget(ctx, "acme.summarize", extraneousChannel)
		if err != nil || resolved.ID != "acme.summarize" || resolved.DefinitionID != "plugin" {
			t.Fatalf("ResolveTarget(acme.summarize, %q) = %+v, %v; want installed plugin resolved", extraneousChannel, resolved, err)
		}
	}

	if _, err := c.ResolveTarget(ctx, "archive.list", "commentary"); !agenttool.IsCorrectable(err) || !errors.Is(err, errors.ErrNotFound) {
		t.Fatalf("ResolveTarget(archive.list, commentary) = %v; want correctable not-found error", err)
	}

	resolved, err := c.ResolveTarget(ctx, "archive.list", string(channelID))
	if err != nil || resolved.DefinitionID != "channel" {
		t.Fatalf("ResolveTarget(archive.list, valid) = %+v, %v", resolved, err)
	}

	if _, err := c.ResolveTarget(ctx, channelclient.ToolMessageSearch, string(channelID)); !errors.Is(err, errors.ErrInvalidArgument) || !agenttool.IsCorrectable(err) || !strings.Contains(err.Error(), "built-in message.search") {
		t.Fatalf("ResolveTarget(message.search, validChannel) = %v; want standard-tool guidance", err)
	}

	if _, err := c.ResolveTarget(ctx, "acme.disabled", "commentary"); errors.Describe(err).Kind != errors.Unavailable || agenttool.IsCorrectable(err) {
		t.Fatalf("ResolveTarget(acme.disabled, commentary) = %v; want unavailable error", err)
	}

	accounts.user = auth.Principal{Subject: "key", Kind: auth.APIKey, APIKeyID: "key"}
	if _, err := c.ResolveTarget(ctx, "archive.list", string(channelID)); !errors.Is(err, errors.ErrPermissionDenied) {
		t.Fatalf("ResolveTarget(archive.list, validChannel without ACL) = %v; want permission denied", err)
	}
}
