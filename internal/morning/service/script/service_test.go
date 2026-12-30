package script

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"gorm.io/gorm"

	"github.com/vibeidle/morning/internal/agent"
	agentdb "github.com/vibeidle/morning/internal/agent/db"
	agentmodel "github.com/vibeidle/morning/internal/agent/model"
	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/llm"
	morningdb "github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/admin"
	"github.com/vibeidle/morning/internal/morning/service/apikey"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	runtime "github.com/vibeidle/morning/internal/script"
	scriptdb "github.com/vibeidle/morning/internal/script/db"
	runtimemodel "github.com/vibeidle/morning/internal/script/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"
)

type accounts struct {
	principal auth.Principal
	revoked   bool
}

func (a *accounts) Get(_ context.Context, subject string) (*auth.Principal, error) {
	if a.revoked || a.principal.Subject != subject {
		return nil, errors.ErrUnauthenticated
	}
	return new(a.principal), nil
}

type resources struct{ registry *agenttool.Registry }

func (r resources) ResolveTool(_ context.Context, id base.ToolID) (agenttool.ResolvedTool, error) {
	return r.registry.Resolve(string(id), string(id), "", "", nil)
}
func (r resources) Tools(_ context.Context, page model.Page) ([]model.ToolResource, error) {
	rows := []model.ToolResource{}
	for _, d := range r.registry.Definitions() {
		if !d.RequiresConfig && d.ID > page.After {
			rows = append(rows, model.ToolResource{Tool: model.Tool{ID: base.ToolID(d.ID), Description: d.Description}, ReadOnly: d.ReadOnly, ManagementOnly: d.ManagementOnly, InputSchema: d.InputSchema, Kind: d.Kind})
		}
	}
	slices.SortFunc(rows, func(a, b model.ToolResource) int { return strings.Compare(string(a.Tool.ID), string(b.Tool.ID)) })
	return rows[:min(len(rows), page.Limit)], nil
}

type channels struct {
	tools    []model.ChannelTool
	calls    []model.ToolInvocation
	patches  []string
	id       base.ChannelID
	sent     []model.DirectSend
	searched func()
	sendErr  error
	callErr  error
}

func (c *channels) GetChannel(context.Context, string) (model.Channel, error) {
	return model.Channel{ID: c.id, ChannelType: "fixture"}, nil
}
func (c *channels) SearchTools(context.Context, base.ChannelID, string) ([]model.ChannelTool, error) {
	if c.searched != nil {
		c.searched()
	}
	return c.tools, nil
}
func (c *channels) ToolTimeoutMax() time.Duration { return time.Second }
func (c *channels) ListSubmessages(context.Context, base.ChannelID, model.SubmessageQuery) (model.SubmessagePage, error) {
	return model.SubmessagePage{}, nil
}
func (c *channels) EstimateSessionMessages(context.Context, base.ChannelID, model.MessageEstimateQuery) (model.MessageEstimateResult, error) {
	return model.MessageEstimateResult{}, errors.ErrUnavailable
}
func (c *channels) SearchMessages(context.Context, model.MessageSearchQuery) (model.MessageSearchResult, error) {
	return model.MessageSearchResult{}, errors.ErrUnavailable
}
func (c *channels) CallTool(_ context.Context, call model.ToolInvocation, _ func(model.ToolFrame) error) (jsontext.Value, error) {
	if len(c.tools) > 0 {
		c.calls = append(c.calls, call)
		if c.callErr != nil {
			return nil, c.callErr
		}
		return json.Marshal(call.ChannelID)
	}
	return nil, errors.ErrNotFound
}
func (c *channels) GetMessage(ctx context.Context, id base.ChannelID, session, message string) (model.Message, error) {
	if p := auth.FromContext(ctx); p != nil && !p.CanReadChannel(string(id)) {
		return model.Message{}, errors.ErrPermissionDenied
	}
	return model.Message{ID: message, ChannelID: id, SessionID: session, Content: "outside material", Type: "text"}, nil
}
func (c *channels) GetMessageContext(ctx context.Context, id, session, message string, _, _ int) (model.MessageContext, error) {
	msg, err := c.GetMessage(ctx, base.ChannelID(id), session, message)
	if err != nil {
		return model.MessageContext{}, err
	}
	return model.MessageContext{Target: msg, Items: []model.Message{msg}}, nil
}
func (c *channels) ListMessages(_ context.Context, id base.ChannelID, q model.MessageQuery) (model.MessagePage, error) {
	return model.MessagePage{Items: []model.Message{{ID: "m1", ChannelID: id, SessionID: q.SessionID, Content: "keep"}, {ID: "m2", ChannelID: id, SessionID: q.SessionID, Content: "drop"}}}, nil
}
func (c *channels) SendMessage(ctx context.Context, r model.DirectSend) (jsontext.Value, error) {
	c.sent = append(c.sent, r)
	return jsontext.Value(`{"messages":[{"id":"sent","sessionID":"room","type":"text","content":"ok"}]}`), c.sendErr
}

type scriptTestOutbox struct {
	c      *channels
	drafts []model.OutboxDraft
}

func (o *scriptTestOutbox) CreateTask(_ context.Context, draft model.OutboxDraft) (*model.Outbox, error) {
	o.drafts = append(o.drafts, draft)
	if len(draft.Targets) > 0 {
		o.c.sent = append(o.c.sent, model.DirectSend{
			ChannelID:        base.ChannelID(draft.Targets[0].ChannelID),
			SessionID:        draft.Targets[0].SessionID,
			CancelWithCaller: true,
		})
	}
	if o.c.sendErr != nil {
		return nil, o.c.sendErr
	}
	return &model.Outbox{ID: string(base.NewOutboxID()), Status: model.OutboxStatusPending}, nil
}

func (o *scriptTestOutbox) ApproveTask(context.Context, string, model.OutboxApproveInput) (*model.Outbox, error) {
	return nil, errors.ErrNotFound
}
func (o *scriptTestOutbox) DiscardTask(context.Context, string) (*model.Outbox, error) {
	return nil, errors.ErrNotFound
}
func (o *scriptTestOutbox) GetTaskWithTargets(context.Context, string) (model.OutboxDetail, error) {
	return model.OutboxDetail{}, errors.ErrNotFound
}
func (o *scriptTestOutbox) ListTasks(context.Context, model.OutboxFilter) ([]model.Outbox, int64, error) {
	return nil, 0, nil
}
func (o *scriptTestOutbox) CancelTask(context.Context, string) (int64, *model.Outbox, error) {
	return 0, nil, errors.ErrNotFound
}
func (o *scriptTestOutbox) RetryTask(context.Context, string) (*model.Outbox, error) {
	return nil, errors.ErrNotFound
}
func (o *scriptTestOutbox) AddCandidate(context.Context, string, []model.OutboxContentItem, string, string, string) (*model.OutboxCandidate, error) {
	return nil, errors.ErrNotFound
}
func (o *scriptTestOutbox) UpdateScheduledTask(context.Context, string, *time.Time, *string) error {
	return errors.ErrNotFound
}
func (o *scriptTestOutbox) ResolveTask(context.Context, string, model.OutboxResolveInput) (model.OutboxResolveResult, error) {
	return model.OutboxResolveResult{}, errors.ErrNotFound
}

type fixtureModel func(context.Context, llm.Request, func(llm.Event) error) (llm.Response, error)

func (f fixtureModel) Generate(ctx context.Context, r llm.Request, e func(llm.Event) error) (llm.Response, error) {
	return f(ctx, r, e)
}

type models struct{ contextWindow int64 }

func (fixture models) SelectModel(context.Context, string, llm.Requirements) (llm.ResolvedModel, error) {
	return llm.ResolvedModel{ModelID: "fixture", Protocol: "openai-responses", ForwardID: "fixture", Info: llm.ModelInfo{ContextWindow: cmp.Or(fixture.contextWindow, 32000)}}, nil
}
func fixture(t *testing.T, h *database.Handle, extra ...func(*agenttool.Registry, *morningtool.Catalog, *accounts)) (*Service, *morningtool.Catalog, *accounts, *channels, context.Context) {
	t.Helper()
	a := &accounts{principal: auth.Principal{Kind: auth.LocalAdmin, Subject: auth.LocalAdmin}}
	c := &channels{id: base.NewChannelID()}
	registry, err := agenttool.NewRegistry(append(agenttool.Builtins(&agenttool.HTTP{}), agenttool.Entry{Definition: agenttool.ToolDefinition{ID: "fixture_time", Name: "Fixture time", ReadOnly: true, TimeoutSeconds: 5, InputSchema: jsontext.Value(`{"type":"object","properties":{},"additionalProperties":false}`)}, Execute: func(context.Context, agenttool.ResolvedTool, jsontext.Value) (string, error) {
		return `"2026-12-03T00:00:00Z"`, nil
	}}))
	if err != nil {
		t.Fatal(err)
	}
	if err := registry.Register(morningtool.MessageEntries(a, c)...); err != nil {
		t.Fatal(err)
	}
	if err := registry.Register(morningtool.OutboxEntries(a, &scriptTestOutbox{c: c}, c)...); err != nil {
		t.Fatal(err)
	}
	if err := registry.Register(agenttool.Entry{Definition: agenttool.ToolDefinition{ID: "fixture_patch", Name: "Fixture patch", Kind: llm.ToolCustom, TimeoutSeconds: 5}, ParseInput: func(raw string) error {
		if !strings.HasPrefix(raw, "*** Begin Patch\n") {
			return errors.ErrInvalidArgument
		}
		return nil
	}, Execute: func(_ context.Context, _ agenttool.ResolvedTool, args jsontext.Value) (string, error) {
		var raw string
		if err := json.Unmarshal(args, &raw); err != nil {
			return "", err
		}
		c.patches = append(c.patches, raw)
		return `{"applied":["first"],"failed":["second"]}`, nil
	}}); err != nil {
		t.Fatal(err)
	}
	catalog := morningtool.NewCatalog(a, resources{registry}, registry, c)
	if err := registry.Register(catalog.Entries()...); err != nil {
		t.Fatal(err)
	}
	for _, add := range extra {
		add(registry, catalog, a)
	}
	agents := agent.NewService(agentdb.New(h))
	t.Cleanup(agents.Close)
	service := New(catalog, models{}, fixtureModel(func(context.Context, llm.Request, func(llm.Event) error) (llm.Response, error) {
		return answer("done"), nil
	}), agents, scriptdb.New(h))
	if err := registry.Register(service.Entries()...); err != nil {
		t.Fatal(err)
	}
	receipts := &morningtool.Late[morningtool.ScriptReceipts]{}
	receipts.Set(service)
	if err := registry.Register(morningtool.SystemEntries(a, morningtool.SystemServices{Scripts: receipts})...); err != nil {
		t.Fatal(err)
	}
	ctx := morningtool.WithAccess(t.Context(), morningtool.Access{Subject: auth.LocalAdmin, Management: true, Sessions: []model.SessionRef{{ChannelID: c.id, SessionID: "material"}}})
	return service, catalog, a, c, ctx
}
func answer(text string) llm.Response {
	return llm.Response{Text: text, Message: llm.TextMessage(llm.RoleAssistant, text), Status: "completed"}
}
func call(name string, args jsontext.Value) llm.Response {
	c := llm.ToolCall{ID: "provider-call", Name: name, Arguments: args}
	return llm.Response{Status: "completed", ToolCalls: []llm.ToolCall{c}, Message: llm.Message{Role: llm.RoleAssistant, Parts: []llm.Part{{Type: llm.PartToolCall, ToolCall: &c}}}}
}
func request(code string) runtime.Request { return runtime.Request{Filename: "fixture.ts", Code: code} }

func TestWorkerInputByteLimitStopsScript(t *testing.T) {
	t.Parallel()
	for _, scenario := range []struct{ name, call, receipt string }{
		{"ordinary", `morning.call("text.fold", {values:["x".repeat(1 << 20)]})`, "text.fold"},
		{"initial", `morning.llm.generate({prompt:"x".repeat((1 << 20) - 176), returnErrors:true, parallel:true})`, "llm.request"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			t.Parallel()
			databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
				service, _, _, _, ctx := fixture(t, handle)
				service.models = models{contextWindow: 1000000}
				req := request(`export default async () => { try { await ` + scenario.call + ` } catch {} return "script continued"; }`)
				req.Installed, req.RunOwned = true, true
				result, runErr := service.Run(ctx, req)
				rows, err := service.records.Receipt(ctx, result.ReceiptID, "principal:"+auth.LocalAdmin)
				if err != nil {
					t.Fatal(err)
				}
				var rejectedBytes int
				for _, row := range rows {
					if row.Name == scenario.receipt && row.Status == "failed" && !row.WriteAttempted {
						rejectedBytes = len(row.Input)
					}
				}
				if rejectedBytes <= 1<<20 {
					t.Fatalf("missing oversized %s rejection, recorded %d bytes", scenario.receipt, rejectedBytes)
				}
				if !errors.Is(runErr, errors.ErrResourceExhausted) || !strings.Contains(runErr.Error(), "Script budget exhausted: input bytes") || string(result.Output) == `"script continued"` {
					t.Fatalf("script after %d-byte rejection: output=%s error=%v", rejectedBytes, result.Output, runErr)
				}
			})
		})
	}
}

func TestWorkerCanCatchModelDeadline(t *testing.T) {
	t.Parallel()
	databasetest.RunSQLite(t, func(t *testing.T, h *database.Handle) {
		synctest.Test(t, func(t *testing.T) {
			service, _, _, _, _ := fixture(t, h)
			service.model = fixtureModel(func(ctx context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
				started := time.Now()
				<-ctx.Done()
				if elapsed := time.Since(started); elapsed != 600*time.Second {
					t.Errorf("model deadline after %s", elapsed)
				}
				return llm.Response{}, ctx.Err()
			})
			ctx := morningtool.WithAccess(t.Context(), morningtool.Access{Subject: auth.LocalAdmin, Management: true})
			req := request(`export default async ()=>{try{await morning.llm.generate({prompt:"wait",parallel:true})}catch(error){return {error:String(error),continued:morning.call("text.fold",{values:["YES"]})}}}`)
			req.Installed, req.RunOwned = true, true
			out, err := service.Run(ctx, req)
			if err != nil || !strings.Contains(string(out.Output), "600-second deadline") || !strings.Contains(string(out.Output), `"continued":["yes"]`) {
				t.Fatalf("timeout recovery: %s %v", out.Output, err)
			}
		})
	})
}

func TestRunOwnedCorrection(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		service, _, _, _, ctx := fixture(t, h)
		calls := 0
		service.model = fixtureModel(func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			calls++
			if calls == 1 {
				return answer("original output"), nil
			}
			if !strings.Contains(req.Instructions, "original instructions") || len(req.Messages) != 3 || req.Messages[0].Text() != "material M" || req.Messages[1].Role != llm.RoleAssistant || req.Messages[1].Text() != "original output" || req.Messages[2].Role != llm.RoleUser || req.Messages[2].Text() != "correction E" {
				t.Errorf("wrong correction turn: %+v", req)
			}
			return answer("corrected"), nil
		})
		req := request(`export default async ()=>{const first=morning.llm.generate({prompt:"material M",instructions:"original instructions"});return (await morning.llm.generate({continueFrom:first.callID,correction:"correction E",parallel:true})).text}`)
		req.Installed, req.RunOwned = true, true
		result, err := service.Run(ctx, req)
		if err != nil || calls != 2 || string(result.Output) != `"corrected"` {
			t.Fatalf("correction reached %d model requests, output %s: %v", calls, result.Output, err)
		}
		rows, err := service.records.Receipt(ctx, result.ReceiptID, "principal:"+auth.LocalAdmin)
		if err != nil {
			t.Fatal(err)
		}
		var origin, link string
		for _, row := range rows {
			if row.Name == "llm.generate" {
				var input struct {
					ContinueFrom string `json:"continueFrom"`
				}
				if err := json.Unmarshal([]byte(row.Input), &input); err != nil {
					t.Fatal(err)
				}
				if input.ContinueFrom == "" {
					origin = row.ID
				} else {
					link = input.ContinueFrom
				}
			}
		}
		if origin == "" || link != origin {
			t.Fatalf("receipt continuation %q of %q", link, origin)
		}
	})
}

func TestWorkerCorrectsSchemaInOriginalHistory(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		service, _, _, _, ctx := fixture(t, handle)
		calls := 0
		service.model = fixtureModel(func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			calls++
			if calls == 1 {
				return answer(`{"wrong":true}`), nil
			}
			if len(req.Messages) != 3 || req.Messages[0].Text() != "input" || req.Messages[1].Text() != `{"wrong":true}` || !strings.Contains(req.Messages[2].Text(), "missing ok") || len(req.OutputSchema) == 0 {
				t.Errorf("schema correction history: %+v", req)
			}
			return answer(`{"ok":true}`), nil
		})
		req := request(`export default async ()=>{const first=await morning.llm.generate({parallel:true,prompt:'input',schema:{type:'object',required:['ok']},returnErrors:true});if(first.failureKind!=='invalid_output'||!first.callID)throw Error('Invalid output is missing its continuation');return (await morning.llm.generate({parallel:true,continueFrom:first.callID,correction:first.error})).text}`)
		req.Installed, req.RunOwned = true, true
		result, err := service.Run(ctx, req)
		if err != nil || calls != 2 || string(result.Output) != `"{\"ok\":true}"` {
			t.Fatalf("schema correction: calls=%d output=%s err=%v", calls, result.Output, err)
		}
	})
}

func TestWorkerCorrectsStructuredNUL(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		service, _, _, _, ctx := fixture(t, handle)
		const original = `{"issues":[{"title":"\u0000private-title"}]}`
		service.model = fixtureModel(func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			if len(req.Messages) == 1 {
				return answer(original), nil
			}
			if len(req.Messages) != 3 || req.Messages[0].Text() != "Find issues" || req.Messages[1].Text() != original || !strings.Contains(req.Messages[2].Text(), "/issues/0/title") {
				t.Errorf("wrong conversation for correction: %+v", req.Messages)
			}
			return answer(`{"issues":[{"title":"corrected"}]}`), nil
		})
		req := request(`export default async () => {
			const first = await morning.llm.generate({prompt:'Find issues', schema:{type:'object',required:['issues']}, returnErrors:true, parallel:true});
			if (first.failureKind !== 'invalid_output' || !first.callID || !first.error.includes('U+0000') || first.error.includes('private-title')) return first;
			const next = await morning.llm.generate({continueFrom:first.callID, correction:first.error, parallel:true});
			return JSON.parse(next.text).issues[0].title;
		}`)
		req.Installed, req.RunOwned = true, true
		result, err := service.Run(ctx, req)
		if err != nil || string(result.Output) != `"corrected"` {
			t.Fatalf("worker correction returned %s, %v", result.Output, err)
		}
	})
}

func TestHookRejectsStructuredNUL(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		service, _, _, _, ctx := fixture(t, handle)
		service.model = fixtureModel(func(context.Context, llm.Request, func(llm.Event) error) (llm.Response, error) {
			return answer(`{"title":"\u0000private"}`), nil
		})
		_, err := service.RunHook(ctx, request(`export default () => morning.llm.generate({prompt:'Find issues',schema:{type:'object'}})`), service.records)
		if !errors.Is(err, llm.ErrOutputSchema) {
			t.Fatalf("hook output error: %v", err)
		}
	})
}

func TestChatParallelModelRunsSynchronouslyAndHookStillDeniesAgent(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		service, _, _, _, ctx := fixture(t, h)
		service.model = fixtureModel(func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			return answer("ok:" + req.Messages[0].Parts[0].Text), nil
		})
		result, err := service.Run(ctx, request(`export default async ()=>{const res=await Promise.all([morning.llm.generate({parallel:true,prompt:"a"}),morning.llm.generate({parallel:true,prompt:"b"})]);return res.map(r=>r.text)}`))
		if err != nil || string(result.Output) != `["ok:a","ok:b"]` {
			t.Fatalf("Chat parallel fallback %s %v", result.Output, err)
		}
		_, err = service.RunHook(ctx, request(`export default ()=>{morning.agent.run({parallel:true,prompt:"fixture",maxSteps:1});return false}`), service.records)
		if !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("hook rejection want permission denied, got %v", err)
		}
	})
}

func TestHookSyncAgentDenial(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, handle *database.Handle) {
		service, _, _, _, ctx := fixture(t, handle)
		result, err := service.RunHook(ctx, request(`export default ()=>{try{morning.agent.run({messages:[]})}catch(error){return "continued"}return "unexpected"}`), service.records)
		if err == nil || errors.Describe(err).Kind != errors.PermissionDenied {
			t.Fatalf("hook returned %s with error %v, want permission denial", result.Output, err)
		}
	})
}

func TestQualifiedSelectionAndExactChannelCalls(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		service, catalog, _, sources, ctx := fixture(t, h)
		service.models = nil
		if _, err := service.Resolve(ctx, "agent.run", jsontext.Value(`{"prompt":"fixture","tools":["recap.summarize"],"maxSteps":1}`)); errors.Describe(err).Kind != errors.NotFound {
			t.Fatalf("nested selection of an unknown function: %v", err)
		}
		second := base.NewChannelID()
		for _, source := range []string{"archive.list", "archive." + strings.Repeat("x", 55)} {
			for _, channel := range []base.ChannelID{sources.id, second} {
				sources.tools = append(sources.tools, model.ChannelTool{ChannelID: channel, Name: source, Online: true, ReadOnly: true, InputSchema: jsontext.Value(`{"type":"object"}`)})
			}
			matches, err := catalog.Search(ctx, model.ToolQuery{Q: source, Channel: string(second)})
			if err != nil || !slices.ContainsFunc(matches.Items, func(item model.CatalogTool) bool { return item.Name == source && item.Channel == string(second) }) {
				t.Fatalf("discovery of %s on %s: %+v %v", source, second, matches, err)
			}
			input, _ := json.Marshal(map[string]any{"name": source, "channel": string(second), "args": map[string]any{}})
			target, args, err := catalog.ResolveCall(ctx, agenttool.ResolvedTool{ID: "call"}, input)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := catalog.Execute(ctx, target, args); err != nil {
				t.Fatal(err)
			}
			if _, err := service.Run(ctx, request(`export default ()=>morning.call("`+source+`",{},{channel:"`+string(second)+`"})`)); err != nil {
				t.Fatal(err)
			}
			if len(sources.calls) != 2 {
				t.Fatalf("calls: %+v", sources.calls)
			}
			for _, call := range sources.calls {
				if call.ChannelID != second || call.Name != source {
					t.Fatalf("wrong target for %s: %+v", source, call)
				}
			}
			sources.calls = nil
		}
	})
}
func TestRuntimeMaterialFenceAndPrincipalRecheck(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		s, catalog, a, c, ctx := fixture(t, h)
		args := `{"channelID":"` + string(c.id) + `","sessionID":"outside","messageID":"m1"}`
		r, err := s.Run(ctx, request(`export default ()=>morning.call('message.read',`+args+`).content`))
		if err != nil || string(r.Output) != `"outside material"` {
			t.Fatal(r, err)
		}
		rows, err := s.records.Receipt(ctx, r.ReceiptID, "principal:"+auth.LocalAdmin)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(rows, func(r runtimemodel.Record) bool {
			return r.Name == "message.read" && strings.Contains(r.Output, "outside material") && r.ParentID != ""
		}) {
			t.Fatal("material read receipt missing", rows)
		}
		ordinary := morningtool.WithAccess(t.Context(), morningtool.Access{Subject: auth.LocalAdmin, Sessions: []model.SessionRef{{ChannelID: c.id, SessionID: "material"}}})
		if _, err := catalog.Call(ordinary, "message.read", "", jsontext.Value(args)); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatal("ordinary Automation fence removed", err)
		}
		allowed := strings.ReplaceAll(args, "outside", "material")
		if _, err := catalog.Call(ordinary, "message.read", "", jsontext.Value(allowed)); err != nil {
			t.Fatal("ordinary positive control", err)
		}
		missingSubject := morningtool.WithAccess(t.Context(), morningtool.Access{Management: true})
		if _, err := s.Run(missingSubject, request(`export default ()=>morning.call('message.read',`+args+`)`)); !errors.Is(err, errors.ErrUnauthenticated) {
			t.Fatal("empty subject acquired Channel authority", err)
		}
		c.searched = func() { a.revoked = true }
		r, err = s.Run(ctx, request(`export default function(){morning.call('search',{q:"message"});try{return morning.call('message.read',`+args+`)}catch(e){return "escaped"}}`))
		if !errors.Is(err, errors.ErrUnauthenticated) || string(r.Output) == `"escaped"` {
			t.Fatal("revocation swallowed", r, err)
		}
	})
}

func TestRuntimeAPIKeyGrantsAndForgedIdentity(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		s, catalog, a, c, _ := fixture(t, h)
		a.principal = auth.Principal{Kind: auth.APIKey, Subject: "limited", APIKeyID: "limited", ChannelPermissions: []base.ChannelPermission{{ChannelID: string(c.id), ReadOnly: true}}}
		ctx := morningtool.WithAccess(t.Context(), morningtool.Access{Subject: "limited"})
		code := `export default ()=>morning.call('message.read',{channelID:"` + string(c.id) + `",sessionID:"outside",messageID:"m"})`
		payload, err := json.Marshal(request(code))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := catalog.Call(ctx, "execute", "", payload); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatal("Channel read grant opened execution", err)
		}
		for _, name := range []string{"execute", "search", "call", "text.fold", "schema.validate", "method.lock", "llm.generate", "agent.run", "message.read", "system.audit"} {
			if _, err := s.Resolve(ctx, name, jsontext.Value(`{}`)); !errors.Is(err, errors.ErrPermissionDenied) {
				t.Fatalf("shared key reached script host %s: %v", name, err)
			}
		}
		if _, err := s.Run(ctx, request(code)); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatal("revoked Channel still read", err)
		}
		a.principal.Admin = true
		for _, field := range []string{"subject", "management", "pluginID", "sessionID", "agentSessionID"} {
			forged := jsontext.Value(`{"code":"export default ()=>1","` + field + `":"forged"}`)
			if _, err := catalog.Call(ctx, "execute", "", forged); !errors.Is(err, errors.ErrInvalidArgument) {
				t.Fatalf("%s accepted: %v", field, err)
			}
		}
	})
}

// A nested Agent granted message.read cannot widen its grant through call, and call itself is never grantable.
func TestRuntimeAgentCallStaysWithinGrant(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		s, _, _, c, ctx := fixture(t, h)
		var refused string
		s.model = fixtureModel(func(_ context.Context, r llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			for _, message := range r.Messages {
				if message.Role == llm.RoleTool {
					refused = message.Text()
					return answer("stopped"), nil
				}
			}
			return call("call", jsontext.Value(`{"name":"outbox.send","args":{"channelID":"`+string(c.id)+`","sessionID":"room","text":"widened"}}`)), nil
		})
		r, err := s.Run(ctx, request(`export default ()=>morning.agent.run({prompt:"send",tools:["message.read"],maxSteps:2}).text`))
		if err != nil || string(r.Output) != `"stopped"` || len(c.sent) != 0 || !strings.Contains(refused, "may call only: message.read") {
			t.Fatalf("widened grant: output=%s sent=%v refused=%q err=%v", r.Output, c.sent, refused, err)
		}
		for _, granted := range []string{"call", "search", "execute"} {
			if _, err := s.Run(ctx, request(`export default ()=>morning.agent.run({prompt:"x",tools:["`+granted+`"],maxSteps:1})`)); !errors.Is(err, errors.ErrPermissionDenied) {
				t.Fatalf("%s granted to a nested Agent: %v", granted, err)
			}
		}
	})
}

func TestRuntimeAgentLoopRecordsAndMaxSteps(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		s, _, _, c, ctx := fixture(t, h)
		s.model = fixtureModel(func(_ context.Context, r llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			for _, message := range r.Messages {
				if message.Role == llm.RoleTool {
					if !strings.Contains(message.Text(), "outside material") {
						t.Fatal("real tool result missing", message)
					}
					if !r.DisableTools {
						t.Error("final round still permits tools")
					}
					return answer("reasoned from original message"), nil
				}
			}
			if declared := r.Tools; len(declared) != 1 || declared[0].Name != "call" || !strings.Contains(declared[0].Description, "message.read") || strings.Contains(declared[0].Description, "outbox.send") {
				t.Errorf("nested Agent declarations: %+v", declared)
			}
			return call("call", jsontext.Value(`{"name":"message.read","args":{"channelID":"`+string(c.id)+`","sessionID":"outside","messageID":"m"}}`)), nil
		})
		code := `export default ()=>morning.agent.run({prompt:"read and reason",tools:["message.read"],maxSteps:2}).text`
		r, err := s.Run(ctx, request(code))
		if err != nil || string(r.Output) != `"reasoned from original message"` {
			t.Fatal(r, err)
		}
		rows, err := s.records.Receipt(ctx, r.ReceiptID, "principal:"+auth.LocalAdmin)
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"agent.run", "llm.request", "message.read"} {
			if !slices.ContainsFunc(rows, func(r runtimemodel.Record) bool { return r.Name == name && r.Output != "" && r.ParentID != "" }) {
				t.Fatal("missing call history", name, rows)
			}
		}
		inputs, err := gorm.G[agentmodel.Entry](h.Read()).Where("source = ?", "input").Find(ctx)
		if err != nil || len(inputs) != 1 {
			t.Fatal(inputs, err)
		}
		before := r.ReceiptID
		for range 2 {
			history, _, err := s.agents.Store().Messages(ctx, inputs[0].SessionID)
			if err != nil || len(history) != 4 {
				t.Fatal("history read", len(history), err)
			}
		}
		if r.ReceiptID != before || len(c.sent) != 0 {
			t.Fatal("history reexecuted effects")
		}
		s.model = fixtureModel(func(context.Context, llm.Request, func(llm.Event) error) (llm.Response, error) {
			return call("fixture_time", jsontext.Value(`{}`)), nil
		})
		if _, err := s.Run(ctx, request(`export default ()=>morning.agent.run({prompt:"loop",tools:["fixture_time"],maxSteps:2})`)); !errors.Is(err, errors.ErrResourceExhausted) {
			t.Fatal("maxSteps not enforced", err)
		}
		if _, err := s.Resolve(ctx, "agent.run", jsontext.Value(`{"prompt":"allowed","maxSteps":200}`)); err != nil {
			t.Fatalf("agent.run maxSteps=200 rejected: %v", err)
		}
		if _, err := s.Resolve(ctx, "agent.run", jsontext.Value(`{"prompt":"too-many","maxSteps":257}`)); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("agent.run maxSteps=257 error = %v, want ErrInvalidArgument", err)
		}
		for _, input := range []string{`{prompt:"ask",tools:["ask_user"],maxSteps:2}`, `{prompt:"reuse",sessionID:"` + string(inputs[0].SessionID) + `",maxSteps:2}`} {
			if _, err := s.Run(ctx, request(`export default ()=>morning.agent.run(`+input+`)`)); err == nil {
				t.Fatal("unsafe Agent input accepted", input)
			}
		}
	})
}

func TestRuntimeOuterAgentStickyEffectsAndRetryEligibility(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		for _, write := range []bool{false, true} {
			t.Run(map[bool]string{false: "read_only", true: "caught_after_write"}[write], func(t *testing.T) {
				s, catalog, _, c, ctx := fixture(t, h)
				code := `export default function(){const rows=morning.call('message.read',{channelID:"` + string(c.id) + `",sessionID:"outside",format:"json"}).items.filter(x=>x.content==="keep");return rows.length}`
				if write {
					code = `export default function(){morning.call('outbox.send',{channelID:"` + string(c.id) + `",sessionID:"room",contents:[{type:"text",content:"ok"}]});try{throw Error("caught")}catch(e){}return "done"}`
				}
				payload, err := json.Marshal(request(code))
				if err != nil {
					t.Fatal(err)
				}
				executor := fixtureModel(func(_ context.Context, r llm.Request, _ func(llm.Event) error) (llm.Response, error) {
					for _, m := range r.Messages {
						if m.Role == llm.RoleTool {
							return llm.Response{}, llm.ErrTransient
						}
					}
					return call("execute", payload), nil
				})
				selected, err := catalog.Resolve(ctx, "execute")
				if err != nil {
					t.Fatal(err)
				}
				res, err := agent.New(executor, catalog).Run(ctx, agent.Request{MaxSteps: 3, Tools: []agenttool.ResolvedTool{selected}, Management: true, Model: llm.Request{Model: llm.ResolvedModel{Protocol: "openai-responses", Info: llm.ModelInfo{ContextWindow: 32000}}, Messages: []llm.Message{llm.TextMessage(llm.RoleUser, "run")}}}, nil)
				if !errors.Is(err, llm.ErrTransient) || res.WriteAttempted != write {
					t.Fatalf("retry eligibility lost: %+v %v", res, err)
				}
				if write && (len(c.sent) != 1 || !c.sent[0].CancelWithCaller) {
					t.Fatal("write repeated or detached", c.sent)
				}
				if !write && len(c.sent) != 0 {
					t.Fatal("unexpected send")
				}
				_ = s
			})
		}
	})
}

func TestRuntimeRawCatalogPartialAndUnknownSendReceipts(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		s, catalog, _, c, ctx := fixture(t, h)
		patch := "*** Begin Patch\nline \"quoted\" \\ 中文\n*** End Patch"
		input, err := json.Marshal(patch)
		if err != nil {
			t.Fatal(err)
		}
		r, err := s.Run(ctx, runtime.Request{Code: `export default input=>morning.call("fixture_patch",input).failed`, Input: input})
		if err != nil || !r.WriteAttempted || string(r.Output) != `["second"]` || !slices.Equal(c.patches, []string{patch}) {
			t.Fatal(r, c.patches, err)
		}
		rows, err := s.records.Receipt(ctx, r.ReceiptID, "principal:"+auth.LocalAdmin)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(rows, func(r runtimemodel.Record) bool {
			return r.Name == "fixture_patch" && strings.Contains(r.Output, `"applied":["first"]`)
		}) {
			t.Fatal("full partial receipt missing", rows)
		}
		c.sendErr = context.DeadlineExceeded
		r, err = s.Run(ctx, request(`export default function(){try{morning.call('outbox.send',{channelID:"`+string(c.id)+`",sessionID:"room",contents:[{type:"text",content:"ok"}]})}catch(e){}return morning.call('outbox.send',{channelID:"`+string(c.id)+`",sessionID:"room",contents:[{type:"text",content:"again"}]})}`))
		if !errors.Is(err, context.DeadlineExceeded) || !r.WriteAttempted || len(c.sent) != 1 {
			t.Fatal("unknown send was retried", r, c.sent, err)
		}
		args, _ := json.Marshal(struct {
			Kind string `json:"kind"`
			ID   string `json:"id"`
		}{"script_receipt", r.ReceiptID})
		raw, err := catalog.Call(ctx, "system.audit", "", args)
		if err != nil || !strings.Contains(raw, `outbox.send`) || !strings.Contains(raw, `writeAttempted`) {
			t.Fatal("original send receipt unavailable", raw, err)
		}
		other := morningtool.WithAccess(t.Context(), morningtool.Access{Subject: "forged"})
		if _, err := catalog.Call(other, "system.audit", "", args); !errors.Is(err, errors.ErrUnauthenticated) {
			t.Fatal("forged receipt owner", err)
		}
	})
}

func TestRuntimeRealCredentialRevocationAfterDiscovery(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		s, _, _, c, _ := fixture(t, h)
		store := morningdb.New(h)
		keys := apikey.New(store)
		principal, err := admin.New(t.Context(), store, nil, keys, "script-test-bootstrap", "")
		if err != nil {
			t.Fatal(err)
		}
		key, err := keys.Create(t.Context(), &model.APIKey{Name: "script caller", Admin: true})
		if err != nil {
			t.Fatal(err)
		}
		registry, err := agenttool.NewRegistry(morningtool.MessageEntries(principal, c))
		if err != nil {
			t.Fatal(err)
		}
		catalog := morningtool.NewCatalog(principal, resources{registry}, registry, c)
		s.catalog = catalog
		ctx := morningtool.WithAccess(t.Context(), morningtool.Access{Subject: string(key.ID), Management: true})
		code := `export default ()=>morning.call('message.read',{channelID:"` + string(c.id) + `",sessionID:"outside",messageID:"m"}).content`
		if r, err := s.Run(ctx, request(code)); err != nil || string(r.Output) != `"outside material"` {
			t.Fatal("active credential positive control", r, err)
		}
		c.searched = func() {
			key.Status = model.APIKeyStatusDisabled
			if _, err := keys.Update(t.Context(), key); err != nil {
				t.Fatal(err)
			}
		}
		code = `export default function(){morning.call('search',{q:"message"});try{return morning.call('message.read',{channelID:"` + string(c.id) + `",sessionID:"outside",messageID:"m"})}catch(e){return "unauthorized"}}`
		r, err := s.Run(ctx, request(code))
		if !errors.Is(err, errors.ErrUnauthenticated) || len(r.Output) != 0 {
			t.Fatal("disabled real key retained discovery authority", r, err)
		}
		saved, err := keys.Get(t.Context(), key.ID)
		if err != nil || saved.IsActive() {
			t.Fatal("revocation was not persisted", err)
		}
	})
}

func TestRuntimeReceiptOwnershipAndInterruptedWrites(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		store := scriptdb.New(h)
		root := string(base.NewToolCallID())
		record := runtimemodel.Record{ID: root, RootID: root, Owner: "principal:one", Name: "execute", Status: "running", WriteAttempted: true, StartedAt: time.Now().UTC()}
		if err := store.Save(t.Context(), record); err != nil {
			t.Fatal(err)
		}
		if err := store.Migrate(t.Context()); err != nil {
			t.Fatal(err)
		}
		if _, err := store.Receipt(t.Context(), root, "principal:two"); !errors.Is(err, errors.ErrNotFound) {
			t.Fatal("receipt leaked", err)
		}
		if err := store.InterruptRunning(t.Context()); err != nil {
			t.Fatal(err)
		}
		rows, err := store.Receipt(t.Context(), root, "principal:one")
		if err != nil || len(rows) != 1 || rows[0].Status != "interrupted" || !rows[0].WriteAttempted {
			t.Fatal("unknown result cleared", rows, err)
		}
		record.Status = "succeeded"
		record.WriteAttempted = false
		record.Output = "null"
		if err := store.Save(t.Context(), record); err != nil {
			t.Fatal(err)
		}
		rows, err = store.Receipt(t.Context(), root, "principal:one")
		if err != nil || rows[0].WriteAttempted || rows[0].Status != "succeeded" || rows[0].Output != "null" {
			t.Fatal("zero value update", rows, err)
		}
	})
}

func TestRuntimeAgentSharesOuterBudget(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		s, catalog, _, c, ctx := fixture(t, h)
		ctx, _, err := catalog.RuntimeContext(ctx)
		if err != nil {
			t.Fatal(err)
		}
		s.model = fixtureModel(func(_ context.Context, r llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			for _, m := range r.Messages {
				if m.Role == llm.RoleTool {
					return answer("finished"), nil
				}
			}
			return call("call", jsontext.Value(`{"name":"message.read","args":{"channelID":"`+string(c.id)+`","sessionID":"outside","messageID":"m"}}`)), nil
		})
		limits := runtime.DefaultLimits()
		limits.ReadBytes = 1
		r, err := s.engine.Run(ctx, request(`export default function(){try{morning.agent.run({prompt:"read",tools:["message.read"],maxSteps:2})}catch(e){}return morning.call('outbox.send',{channelID:"`+string(c.id)+`",sessionID:"room",contents:[{type:"text",content:"late"}]})}`), "principal:"+auth.LocalAdmin, s, s.records, limits)
		if !errors.Is(err, errors.ErrResourceExhausted) || len(c.sent) != 0 || r.WriteAttempted {
			t.Fatal("Agent reset outer budget", r, c.sent, err)
		}
	})
}

type changedModels struct{}

func (changedModels) SelectModel(context.Context, string, llm.Requirements) (llm.ResolvedModel, error) {
	return llm.ResolvedModel{ModelID: "changed", Info: llm.ModelInfo{ContextWindow: 32000}}, nil
}
func TestModelPreparationFreezesEffectiveParameters(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		s, _, _, _, ctx := fixture(t, h)
		prepared, err := s.Run(ctx, request(`export default ()=>morning.llm.generate({prepare:true,configuration:{instructions:"collect",language:"English"}})`))
		if err != nil {
			t.Fatal(err)
		}
		reordered, err := s.Run(ctx, request(`export default ()=>morning.llm.generate({prepare:true,configuration:{language:"English",instructions:"collect"}})`))
		if err != nil {
			t.Fatal(err)
		}
		type digests struct {
			ModelDigest  string `json:"modelDigest"`
			ConfigDigest string `json:"configDigest"`
		}
		var frozen, equivalent digests
		if err := json.Unmarshal(prepared.Output, &frozen); err != nil {
			t.Fatal(err)
		}
		var limits struct {
			OutputLimit *int64 `json:"outputLimit"`
		}
		if err := json.Unmarshal(prepared.Output, &limits); err != nil || limits.OutputLimit == nil || *limits.OutputLimit != 0 {
			t.Fatalf("unknown provider limit must be returned as zero: %s (%v)", prepared.Output, err)
		}
		if err := json.Unmarshal(reordered.Output, &equivalent); err != nil {
			t.Fatal(err)
		}
		if frozen.ModelDigest == "" || frozen.ConfigDigest == "" || frozen != equivalent {
			t.Fatalf("equivalent configuration changed or omitted digest: %+v %+v", frozen, equivalent)
		}
		code := `export default ()=>morning.llm.generate({prompt:"Fictional material",ifModelDigest:"` + frozen.ModelDigest + `"})`
		if _, err := s.Run(ctx, request(code)); err != nil {
			t.Fatal(err)
		}
		s.models = changedModels{}
		if _, err := s.Run(ctx, request(code)); err == nil {
			t.Fatal("changed model parameters accepted")
		}
	})
}

type decisionModels struct {
	models
	decide func(context.Context, llm.ResolvedModel, string, map[string]string) (llm.Decision, error)
}

func (m decisionModels) DecideResolved(ctx context.Context, selected llm.ResolvedModel, instructions string, state map[string]string) (llm.Decision, error) {
	return m.decide(ctx, selected, instructions, state)
}

func TestDecisionAndAnalysisUsageBelongToActualRun(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		s, _, _, _, ctx := fixture(t, h)
		id := base.NewRunID()
		ctx = model.WithWorkspaceExecution(ctx, model.WorkspaceExecution{RunID: id})
		s.models = decisionModels{decide: func(_ context.Context, _ llm.ResolvedModel, instructions string, state map[string]string) (llm.Decision, error) {
			if !strings.Contains(instructions, "Assess fictional changes") || state["messages"] != "No changes" {
				t.Fatalf("decision material changed: %q %v", instructions, state)
			}
			return llm.Decision{Score: 0.1, Usage: &llm.Usage{Total: 7}}, nil
		}}
		s.model = fixtureModel(func(context.Context, llm.Request, func(llm.Event) error) (llm.Response, error) {
			r := answer("analyzed")
			r.Usage = &llm.Usage{Total: 13}
			return r, nil
		})
		got, err := s.Run(ctx, request(`export default ()=>{const d=morning.llm.generate({decision:true,instructions:"Assess fictional changes",state:{messages:"No changes"}});const a=morning.llm.generate({prompt:"Fictional task"});return {score:JSON.parse(d.text).score,text:a.text};}`))
		if err != nil || string(got.Output) != `{"score":0.1,"text":"analyzed"}` {
			t.Fatalf("model output=%s error=%v", got.Output, err)
		}
		tokens, err := agentdb.New(h).RunTokens(ctx, id)
		if err != nil || tokens != 20 {
			t.Fatalf("budget omitted recorded model usage: tokens=%d err=%v", tokens, err)
		}
	})
}

func TestRecoverableModelErrorsDoNotHideAuthorizationFailures(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		s, _, _, _, ctx := fixture(t, h)
		s.model = fixtureModel(func(context.Context, llm.Request, func(llm.Event) error) (llm.Response, error) {
			return llm.Response{}, errors.ErrUnavailable.New("fictional provider unavailable")
		})
		result, err := s.Run(ctx, request(`export default ()=>{const r=morning.llm.generate({prompt:"Fictional material",returnErrors:true});return {failed:!!r.error,retryable:r.retryable};}`))
		if err != nil || string(result.Output) != `{"failed":true,"retryable":true}` {
			t.Fatalf("failure cannot be inspected: %s %v", result.Output, err)
		}
		s.model = fixtureModel(func(context.Context, llm.Request, func(llm.Event) error) (llm.Response, error) {
			return llm.Response{}, errors.ErrPermissionDenied
		})
		result, err = s.Run(ctx, request(`export default ()=>{try{morning.llm.generate({prompt:"Fictional material",returnErrors:true})}catch(e){}return "unsafe continuation"}`))
		if err == nil || string(result.Output) == `"unsafe continuation"` {
			t.Fatalf("authorization failure swallowed: %s %v", result.Output, err)
		}
	})
}

func TestModelTimeoutSentinelCompatibility(t *testing.T) {
	t.Parallel()
	databasetest.RunSQLite(t, func(t *testing.T, h *database.Handle) {
		synctest.Test(t, func(t *testing.T) {
			service, _, _, _, _ := fixture(t, h)
			service.model = fixtureModel(func(ctx context.Context, _ llm.Request, _ func(llm.Event) error) (llm.Response, error) {
				<-ctx.Done()
				return llm.Response{}, ctx.Err()
			})
			ctx := morningtool.WithAccess(t.Context(), morningtool.Access{Subject: auth.LocalAdmin, Management: true})
			req := request(`export default async () => await morning.llm.generate({prompt:"wait",parallel:true})`)
			req.Installed, req.RunOwned = true, true
			_, err := service.Run(ctx, req)
			if err == nil {
				t.Fatal("expected model timeout error")
			}
			if !onlyModelTimeout(err) {
				t.Errorf("onlyModelTimeout(%v) = false, want true", err)
			}
			for _, tc := range []struct {
				name string
				err  error
			}{
				{"direct", err},
				{"wrapped", errors.Wrap(err, "script run")},
			} {
				if !errors.Is(tc.err, errors.ErrUpstreamTimeout) {
					t.Errorf("%s: errors.Is(ErrUpstreamTimeout) = false, got %v", tc.name, tc.err)
				}
				if !errors.Is(tc.err, errModelTimeout) {
					t.Errorf("%s: errors.Is(errModelTimeout) = false, got %v", tc.name, tc.err)
				}
				report := errors.Describe(tc.err)
				if report.Code != "common.upstream_timeout" || report.Kind != errors.UpstreamTimeout || report.Message != "An upstream operation exceeded its deadline" || report.Detail != "Model request exceeded its 600-second deadline" {
					t.Errorf("%s: unexpected report: %+v", tc.name, report)
				}
				stack := errors.Stack(tc.err)
				if len(stack) == 0 {
					t.Errorf("%s: expected runtime stack for UpstreamTimeout error", tc.name)
				}
				for _, frame := range stack {
					if strings.Contains(frame, ".init") {
						t.Errorf("%s: captured init() stack frame: %s", tc.name, frame)
					}
				}
			}
		})
	})
}

func TestExecuteRejectsAnalyzeMap(t *testing.T) {
	t.Parallel()
	databasetest.RunSQLite(t, func(t *testing.T, h *database.Handle) {
		var analyzeMapCalls int
		service, catalog, _, _, ctx := fixture(t, h, func(reg *agenttool.Registry, _ *morningtool.Catalog, _ *accounts) {
			if err := reg.Register(agenttool.Entry{
				Definition: agenttool.ToolDefinition{
					ID:             "analyze.map",
					Name:           "Analyze map",
					TimeoutSeconds: 600,
					InputSchema:    jsontext.Value(`{"type":"object","additionalProperties":true}`),
				},
				Execute: func(_ context.Context, _ agenttool.ResolvedTool, _ jsontext.Value) (string, error) {
					analyzeMapCalls++
					return `{"ok":true}`, nil
				},
			}); err != nil {
				t.Fatal(err)
			}
		})

		_, err := service.Run(ctx, request(`export default () => morning.call("analyze.map", {channelID:"ch",sessionID:"s"})`))
		if err == nil {
			t.Fatal("expected temporary execute calling analyze.map to fail")
		}
		if !agenttool.IsCorrectable(err) {
			t.Fatalf("expected Correctable error, got %v", err)
		}
		if !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("expected ErrInvalidArgument, got %v", err)
		}
		if !strings.Contains(err.Error(), "analyze.map cannot be called inside execute (240s deadline); call analyze.map directly via call") {
			t.Fatalf("unexpected error message: %v", err)
		}
		if analyzeMapCalls != 0 {
			t.Fatalf("analyze.map must not be invoked from temporary execute, got %d calls", analyzeMapCalls)
		}

		nestedReq := request(`export default () => morning.call("execute", {code: 'export default () => morning.call("analyze.map", {})'})`)
		nestedReq.Installed, nestedReq.RunOwned = true, true
		_, err = service.Run(ctx, nestedReq)
		if err == nil || !agenttool.IsCorrectable(err) || !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("expected nested execute calling analyze.map to fail with Correctable ErrInvalidArgument, got %v", err)
		}
		if analyzeMapCalls != 0 {
			t.Fatalf("analyze.map must not be invoked from nested execute, got %d calls", analyzeMapCalls)
		}

		installedReq := request(`export default () => morning.call("analyze.map", {})`)
		installedReq.Installed, installedReq.RunOwned = true, true
		res, err := service.Run(ctx, installedReq)
		if err != nil {
			t.Fatalf("expected installed function calling analyze.map to succeed, got %v", err)
		}
		if string(res.Output) != `{"ok":true}` || analyzeMapCalls != 1 {
			t.Fatalf("unexpected installed call result: output=%s calls=%d", res.Output, analyzeMapCalls)
		}

		resolved, callArgs, err := catalog.ResolveCall(ctx, agenttool.ResolvedTool{ID: "call"}, jsontext.Value(`{"name":"analyze.map","args":{}}`))
		if err != nil {
			t.Fatalf("ResolveCall(analyze.map): %v", err)
		}
		directOut, _, err := catalog.ExecuteWithReceipt(ctx, resolved, callArgs)
		if err != nil {
			t.Fatalf("direct call analyze.map failed: %v", err)
		}
		if directOut != `{"ok":true}` || analyzeMapCalls != 2 {
			t.Fatalf("unexpected direct call result: out=%s calls=%d", directOut, analyzeMapCalls)
		}
	})
}

func TestExecuteAnalyzeMapGuardsM1M2M3(t *testing.T) {
	t.Parallel()
	databasetest.RunSQLite(t, func(t *testing.T, h *database.Handle) {
		var analyzeMapCalls int
		var modelCalls int
		service, _, _, _, ctx := fixture(t, h, func(reg *agenttool.Registry, _ *morningtool.Catalog, _ *accounts) {
			if err := reg.Register(agenttool.Entry{
				Definition: agenttool.ToolDefinition{
					ID:             "analyze.map",
					Name:           "Analyze map",
					TimeoutSeconds: 600,
					InputSchema:    jsontext.Value(`{"type":"object","additionalProperties":true}`),
				},
				Execute: func(_ context.Context, _ agenttool.ResolvedTool, _ jsontext.Value) (string, error) {
					analyzeMapCalls++
					return `{"ok":true}`, nil
				},
			}); err != nil {
				t.Fatal(err)
			}
		})
		service.model = fixtureModel(func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			modelCalls++
			if len(req.Messages) == 1 {
				return call("call", jsontext.Value(`{"name":"analyze.map","args":{}}`)), nil
			}
			return answer("agent_done"), nil
		})

		assertRejected := func(label string, err error) {
			t.Helper()
			if err == nil {
				t.Fatalf("%s: expected rejection, got nil", label)
			}
			if !agenttool.IsCorrectable(err) {
				t.Fatalf("%s: expected Correctable error, got %v", label, err)
			}
			if !errors.Is(err, errors.ErrInvalidArgument) {
				t.Fatalf("%s: expected ErrInvalidArgument, got %v", label, err)
			}
			if !strings.Contains(err.Error(), "analyze.map cannot be called inside execute (240s deadline); call analyze.map directly via call") {
				t.Fatalf("%s: unexpected error message: %v", label, err)
			}
		}

		_, err := service.Run(ctx, request(`export default () => morning.agent.run({prompt:"extract",tools:["analyze.map"],maxSteps:2}).text`))
		assertRejected("M1 temp execute agent.run", err)
		if modelCalls != 0 || analyzeMapCalls != 0 {
			t.Fatalf("M1 temp execute agent.run leaked calls: modelCalls=%d analyzeMapCalls=%d", modelCalls, analyzeMapCalls)
		}

		nestedAgentReq := request(`export default () => morning.call("execute", {code: 'export default () => morning.agent.run({prompt:"extract",tools:["analyze.map"],maxSteps:2}).text'})`)
		nestedAgentReq.Installed, nestedAgentReq.RunOwned = true, true
		_, err = service.Run(ctx, nestedAgentReq)
		assertRejected("M1 nested execute agent.run", err)
		if modelCalls != 0 || analyzeMapCalls != 0 {
			t.Fatalf("M1 nested execute agent.run leaked calls: modelCalls=%d analyzeMapCalls=%d", modelCalls, analyzeMapCalls)
		}

		for _, tc := range []struct {
			name      string
			installed bool
			runOwned  bool
		}{
			{"installed_non_runowned", true, false},
			{"installed_runowned", true, true},
			{"automation_runowned", false, true},
		} {
			nestedChanReq := request(`export default () => morning.call("execute", {code: 'export default () => morning.call("analyze.map", {})'}, {channel: "x"})`)
			nestedChanReq.Installed, nestedChanReq.RunOwned = tc.installed, tc.runOwned
			runCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			_, err = service.Run(runCtx, nestedChanReq)
			cancel()
			assertRejected("M2 nested execute with channel ("+tc.name+")", err)
			if analyzeMapCalls != 0 {
				t.Fatalf("M2 (%s): analyze.map must not be invoked, got %d calls", tc.name, analyzeMapCalls)
			}
		}

		autoDirectReq := request(`export default () => morning.call("analyze.map", {})`)
		autoDirectReq.RunOwned = true
		res, err := service.Run(ctx, autoDirectReq)
		if err != nil {
			t.Fatalf("M3 RunOwned script calling analyze.map must succeed, got %v", err)
		}
		if string(res.Output) != `{"ok":true}` || analyzeMapCalls != 1 {
			t.Fatalf("M3 RunOwned direct output=%s calls=%d", res.Output, analyzeMapCalls)
		}

		autoAgentReq := request(`export default () => morning.agent.run({prompt:"extract",tools:["analyze.map"],maxSteps:2}).text`)
		autoAgentReq.RunOwned = true
		res, err = service.Run(ctx, autoAgentReq)
		if err != nil {
			t.Fatalf("M3 RunOwned script calling agent.run(analyze.map) must succeed, got %v", err)
		}
		if string(res.Output) != `"agent_done"` || analyzeMapCalls != 2 || modelCalls != 2 {
			t.Fatalf("M3 RunOwned agent.run output=%s mapCalls=%d modelCalls=%d", res.Output, analyzeMapCalls, modelCalls)
		}

		autoNestedReq := request(`export default () => morning.call("execute", {code: 'export default () => morning.call("analyze.map", {})'})`)
		autoNestedReq.RunOwned = true
		_, err = service.Run(ctx, autoNestedReq)
		assertRejected("M3 RunOwned nested execute", err)
		if analyzeMapCalls != 2 {
			t.Fatalf("M3 RunOwned nested execute leaked analyze.map call: %d", analyzeMapCalls)
		}

		installedAgentReq := request(`export default () => morning.agent.run({prompt:"extract",tools:["analyze.map"],maxSteps:2}).text`)
		installedAgentReq.Installed, installedAgentReq.RunOwned = true, true
		res, err = service.Run(ctx, installedAgentReq)
		if err != nil {
			t.Fatalf("installed function calling agent.run(analyze.map) must succeed, got %v", err)
		}
		if string(res.Output) != `"agent_done"` || analyzeMapCalls != 3 || modelCalls != 4 {
			t.Fatalf("installed agent.run output=%s mapCalls=%d modelCalls=%d", res.Output, analyzeMapCalls, modelCalls)
		}
	})
}

func TestExecuteRejectsAnalyzeReduce(t *testing.T) {
	t.Parallel()
	databasetest.RunSQLite(t, func(t *testing.T, h *database.Handle) {
		var reduceCalls int
		var modelCalls int
		service, catalog, _, _, ctx := fixture(t, h, func(reg *agenttool.Registry, _ *morningtool.Catalog, _ *accounts) {
			if err := reg.Register(agenttool.Entry{
				Definition: agenttool.ToolDefinition{
					ID:             "analyze.reduce",
					Name:           "Execute hierarchical table reduction",
					ReadOnly:       true,
					TimeoutSeconds: 1800,
					InputSchema:    jsontext.Value(`{"type":"object","additionalProperties":true}`),
				},
				Execute: func(_ context.Context, _ agenttool.ResolvedTool, _ jsontext.Value) (string, error) {
					reduceCalls++
					return `{"coverage":{"complete":true},"events":[],"omittedTopClusters":[]}`, nil
				},
			}); err != nil {
				t.Fatal(err)
			}
		})
		service.model = fixtureModel(func(_ context.Context, req llm.Request, _ func(llm.Event) error) (llm.Response, error) {
			modelCalls++
			if len(req.Messages) == 1 {
				return call("call", jsontext.Value(`{"name":"analyze.reduce","args":{}}`)), nil
			}
			return answer("reduce_done"), nil
		})

		assertRejected := func(label string, err error) {
			t.Helper()
			if err == nil {
				t.Fatalf("%s: expected rejection, got nil", label)
			}
			if !agenttool.IsCorrectable(err) || !errors.Is(err, errors.ErrInvalidArgument) {
				t.Fatalf("%s: expected Correctable ErrInvalidArgument, got %v (correctable=%v)", label, err, agenttool.IsCorrectable(err))
			}
			if !strings.Contains(err.Error(), "analyze.reduce cannot be called inside execute (240s deadline); call analyze.reduce directly via call") {
				t.Fatalf("%s: unexpected error message: %v", label, err)
			}
		}

		_, err := service.Run(ctx, request(`export default () => morning.call("analyze.reduce", {table:"/collections/x",prompt:"p"})`))
		assertRejected("temp execute direct", err)

		_, err = service.Run(ctx, request(`export default () => morning.agent.run({prompt:"reduce",tools:["analyze.reduce"],maxSteps:2}).text`))
		assertRejected("temp execute agent.run", err)

		nestedReq := request(`export default () => morning.call("execute", {code: 'export default () => morning.call("analyze.reduce", {})'}, {channel: "x"})`)
		nestedReq.Installed, nestedReq.RunOwned = true, true
		_, err = service.Run(ctx, nestedReq)
		assertRejected("nested execute with channel", err)

		nestedAgentReq := request(`export default () => morning.call("execute", {code: 'export default () => morning.agent.run({prompt:"reduce",tools:["analyze.reduce"],maxSteps:2}).text'})`)
		nestedAgentReq.Installed, nestedAgentReq.RunOwned = true, true
		_, err = service.Run(ctx, nestedAgentReq)
		assertRejected("nested execute agent.run", err)

		if reduceCalls != 0 || modelCalls != 0 {
			t.Fatalf("blocked execute paths leaked calls: reduceCalls=%d modelCalls=%d", reduceCalls, modelCalls)
		}

		autoReq := request(`export default () => morning.call("analyze.reduce", {})`)
		autoReq.RunOwned = true
		if _, err := service.Run(ctx, autoReq); err != nil {
			t.Fatalf("RunOwned script calling analyze.reduce must succeed, got %v", err)
		}

		installedReq := request(`export default () => morning.call("analyze.reduce", {})`)
		installedReq.Installed = true
		if _, err := service.Run(ctx, installedReq); err != nil {
			t.Fatalf("installed function calling analyze.reduce must succeed, got %v", err)
		}

		resolved, callArgs, err := catalog.ResolveCall(ctx, agenttool.ResolvedTool{ID: "call"}, jsontext.Value(`{"name":"analyze.reduce","args":{}}`))
		if err != nil {
			t.Fatalf("ResolveCall(analyze.reduce): %v", err)
		}
		if _, _, err := catalog.ExecuteWithReceipt(ctx, resolved, callArgs); err != nil {
			t.Fatalf("direct call analyze.reduce failed: %v", err)
		}
		if reduceCalls != 3 {
			t.Fatalf("expected 3 allowed analyze.reduce calls, got %d", reduceCalls)
		}
	})
}
