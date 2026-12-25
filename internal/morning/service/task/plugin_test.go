package task

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/ai"
	"github.com/vibeidle/morning/internal/morning/service/plugin"
	scriptservice "github.com/vibeidle/morning/internal/morning/service/script"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	scriptdb "github.com/vibeidle/morning/internal/script/db"
	"github.com/vibeidle/morning/pkg/database"
)

func installedFixture(t *testing.T, h *database.Handle, store *db.Store, channels Channels, entry agenttool.Entry) (*Service, *plugin.Service, context.Context) {
	t.Helper()
	s := windowFixture(t, h, store, channels, nil, &recordingPublisher{})
	w := workspace.New(store, nil)
	registry, err := agenttool.NewRegistry(append(morningtool.WorkspaceEntries(s.accounts, w), entry))
	if err != nil {
		t.Fatal(err)
	}
	catalog := morningtool.NewCatalog(s.accounts, ai.New(store, nil, registry, nil), registry, nil)
	runtime := scriptservice.New(catalog, nil, nil, fixtureAgents(t, h), scriptdb.New(h))
	t.Cleanup(runtime.Close)
	p := plugin.New(store, catalog, runtime, w, t.TempDir())
	p.SetAutoApprove(true)
	catalog.SetInstalledFunctions(p)
	s.SetInstalledFunctions(p)
	ctx := morningtool.WithAccess(t.Context(), morningtool.Access{Subject: auth.LocalAdmin, Management: true})
	return s, p, ctx
}
func installedBundle(code, coalesce string) model.PluginBundle {
	return model.PluginBundle{Manifest: model.PluginManifest{Name: "local-todo", Version: "1.0.0", Permissions: []string{model.PluginPermLibraryRead, model.PluginPermLibraryWrite, model.PluginPermChannelsRead, model.PluginPermChannelsWrite}, Description: "Todo", Templates: []string{"items.data"}, Tools: map[string]model.PluginTool{"add": {Description: "Add", Script: "add.js", InputSchema: jsontext.Value(`{"type":"object"}`), OutputSchema: jsontext.Value(`{"type":"object"}`), Coalesce: coalesce}}}, Files: map[string][]byte{"add.js": []byte(code), "items.data": []byte(`{"name":"Items","fields":[{"name":"text","kind":"text","primary":true}]}`)}}
}
func pauseEntry(invoke func(context.Context) (string, error)) agenttool.Entry {
	return agenttool.Entry{Definition: agenttool.ToolDefinition{ID: "text.pause_read", Name: "Read test source", Description: "Controlled source read", ReadOnly: true, TimeoutSeconds: 10, InputSchema: jsontext.Value(`{"type":"object"}`)}, Execute: func(ctx context.Context, _ agenttool.ResolvedTool, _ jsontext.Value) (string, error) {
		return invoke(ctx)
	}}
}

func TestInstalledActionFIFOAndLatest(t *testing.T) {
	t.Parallel()
	for _, coalesce := range []string{"none", "latest"} {
		t.Run(coalesce, func(t *testing.T) {
			dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
				messages := sourceMessages("one", "two", "three")
				delivery := newMessageDelivery(t, store, messages...)
				entered := make(chan struct{})
				release := make(chan struct{})
				unblock := sync.OnceFunc(func() { close(release) })
				defer unblock()
				var once sync.Once
				s, p, ctx := installedFixture(t, h, store, delivery.channels, pauseEntry(func(ctx context.Context) (string, error) {
					blocked := false
					once.Do(func() { blocked = true; close(entered) })
					if blocked {
						select {
						case <-release:
						case <-ctx.Done():
							return "", ctx.Err()
						}
					}
					return `{}`, nil
				}))
				code := `export default () => {morning.call('text.pause_read',{});const c=morning.context;const path="/Plugins/local-todo/items.data";return morning.call("table.upsert",{table:path,requestID:c.requestID,rows:[{text:c.invocation.messageRef.messageID}]})}`
				bundle := installedBundle(code, coalesce)
				if _, err := p.Install(ctx, bundle, ""); err != nil {
					t.Fatal(err)
				}
				row, err := s.Create(ctx, auth.LocalAdmin, model.AutomationChanges{Name: new("Todo"), Trigger: new("message"), PermissionMode: new(model.ChatPermissionFullAccess), SessionRules: &[]model.SessionRules{{ChannelID: delivery.id, SessionIDs: []string{"room"}}}, Action: &model.AutomationAction{Kind: "tool", Tool: "local-todo.add", Input: jsontext.Value(`{}`)}})
				if err != nil {
					t.Fatal(err)
				}
				delivery.listen(t, s)
				first := delivery.deliver(t, messages[0])
				select {
				case <-entered:
				case <-time.After(3 * time.Second):
					t.Fatal("first installed call did not start")
				}
				second := delivery.deliver(t, messages[1])
				third := delivery.deliver(t, messages[2])
				delivery.waitOutcome(t, third, "queued")
				bundle.Files["add.js"] = []byte(strings.Replace(code, "text:c.invocation.messageRef.messageID", `text:"new "+c.invocation.messageRef.messageID`, 1))
				if _, err := p.Install(ctx, bundle, ""); err != nil {
					t.Fatal(err)
				}
				unblock()
				middleStatus := "succeeded"
				if coalesce == "latest" {
					middleStatus = "coalesced"
				}
				results := []model.EventExecution{delivery.waitOutcome(t, first, "canceled"), delivery.waitOutcome(t, second, middleStatus), delivery.waitOutcome(t, third, "succeeded")}
				q, err := workspace.New(store, nil).Rows(auth.WithPrincipal(ctx, &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin}), jsontext.Value(`"/Plugins/local-todo/items.data"`), jsontext.Value(`{"fields":["text"]}`))
				if err != nil {
					t.Fatal(err)
				}
				expected := []string{"new two", "new three"}
				if coalesce == "latest" {
					expected = []string{"new three"}
				}
				actual := []string{}
				if len(q.Fields) != 1 {
					t.Fatalf("text projection: %v", q.Fields)
				}
				for _, row := range q.Items {
					var text string
					if err := json.Unmarshal(row.Values[string(q.Fields[0].ID)], &text); err != nil {
						t.Fatal(err)
					}
					actual = append(actual, text)
				}
				if !slices.Equal(actual, expected) {
					t.Fatalf("%s persisted row order = %v, want %v", coalesce, actual, expected)
				}
				for _, r := range results {
					if r.AutomationID != row.ID {
						t.Fatalf("wrong automation outcome: %+v", r)
					}
					if strings.Contains(string(r.Input.Bytes()), `"files":`) || strings.Contains(string(r.Input.Bytes()), `"code":`) {
						t.Fatal("queue contains package bytes")
					}
					attempts, e := r.Attempts.Decode[[]model.EventAttempt]()
					if e != nil {
						t.Fatal(e)
					}
					for _, attempt := range attempts {
						if attempt.RunID != "" {
							run, e := s.records.Run(ctx, attempt.RunID)
							if e != nil {
								t.Fatal(e)
							}
							if strings.Contains(string(run.Config.Bytes()), `"files":`) || strings.Contains(string(run.Config.Bytes()), `"code":`) {
								t.Fatal("Run config contains package bytes")
							}
							if r.Status == "canceled" && (run.Status != "canceled" || !strings.Contains(run.Error, "plugin was updated")) {
								t.Fatalf("Run cancellation lost: %s %s", run.Status, run.Error)
							}
						}
					}
				}
				if !strings.Contains(results[0].Reason, "plugin was updated") {
					t.Fatalf("updated call must be visibly canceled: %+v", results)
				}
				restarted := db.New(h)
				if _, err := restarted.RecoverEventExecutions(ctx); err != nil {
					t.Fatal(err)
				}
				pending, err := restarted.PendingEventExecutions(ctx)
				if err != nil || len(pending) != 0 {
					t.Fatalf("settled invocation became retryable after restart: %d %v", len(pending), err)
				}
			})
		})
	}
}

func TestInstalledDisableCancelsAndDoesNotReplay(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		messages := sourceMessages("running", "queued")
		delivery := newMessageDelivery(t, store, messages...)
		entered := make(chan struct{})
		var once sync.Once
		s, p, ctx := installedFixture(t, h, store, delivery.channels, pauseEntry(func(ctx context.Context) (string, error) {
			once.Do(func() { close(entered) })
			<-ctx.Done()
			return "", ctx.Err()
		}))
		bundle := installedBundle(`export default () => {morning.call('text.pause_read',{});return {unexpected:"continued"}}`, "none")
		if _, err := p.Install(ctx, bundle, ""); err != nil {
			t.Fatal(err)
		}
		_, err := s.Create(ctx, auth.LocalAdmin, model.AutomationChanges{Name: new("cancel"), Trigger: new("message"), SessionRules: &[]model.SessionRules{{ChannelID: delivery.id, SessionIDs: []string{"room"}}}, Action: &model.AutomationAction{Kind: "tool", Tool: "local-todo.add", Input: jsontext.Value(`{}`)}})
		if err != nil {
			t.Fatal(err)
		}
		delivery.listen(t, s)
		first := delivery.deliver(t, messages[0])
		select {
		case <-entered:
		case <-time.After(3 * time.Second):
			t.Fatal("call did not start")
		}
		second := delivery.deliver(t, messages[1])
		delivery.waitOutcome(t, second, "queued")
		if err := p.SetEnabled(ctx, "local-todo", false); err != nil {
			t.Fatal(err)
		}
		delivery.waitOutcome(t, first, "failed", "canceled")
		delivery.waitOutcome(t, second, "canceled")
		if err := p.SetEnabled(ctx, "local-todo", true); err != nil {
			t.Fatal(err)
		}
		pending, err := store.PendingEventExecutions(ctx)
		if err != nil || len(pending) != 0 {
			t.Fatalf("replayable work after disable: %+v %v", pending, err)
		}
	})
}

func TestInstalledActionRemainsEditableAfterUninstall(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		s, p, ctx := installedFixture(t, h, store, windowSource{}, pauseEntry(func(context.Context) (string, error) { return `{}`, nil }))
		bundle := installedBundle(`export default input => input`, "none")
		if _, err := p.Install(ctx, bundle, ""); err != nil {
			t.Fatal(err)
		}
		row, err := s.Create(ctx, auth.LocalAdmin, model.AutomationChanges{Name: new("Original"), Action: &model.AutomationAction{Kind: "tool", Tool: "local-todo.add", Input: jsontext.Value(`{"text":"retained"}`)}})
		if err != nil {
			t.Fatal(err)
		}
		original := string(row.Action.Bytes())
		action, err := row.Action.Decode[model.AutomationAction]()
		if err != nil {
			t.Fatal(err)
		}
		for _, uninstall := range []bool{false, true} {
			if uninstall {
				err = p.Uninstall(ctx, "local-todo")
			} else {
				err = p.SetEnabled(ctx, "local-todo", false)
			}
			if err != nil {
				t.Fatal(err)
			}
			updated, err := s.Update(ctx, auth.LocalAdmin, row.ID, model.AutomationChanges{Name: new("Renamed"), Action: &action})
			if err != nil || string(updated.Action.Bytes()) != original {
				t.Fatalf("ordinary edit replaced/blocked installed action: %s %v", updated.Action.Bytes(), err)
			}
			if _, err := s.Start(ctx, auth.LocalAdmin, row.ID); err == nil {
				t.Fatal("inactive function executed after ordinary edit")
			}
		}
	})
}
