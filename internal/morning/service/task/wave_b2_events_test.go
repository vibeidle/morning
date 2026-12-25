package task

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strconv"
	"strings"
	"testing"
	"time"

	agenttool "github.com/vibeidle/morning/internal/agent/tool"
	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/ai"
	eventsservice "github.com/vibeidle/morning/internal/morning/service/events"
	"github.com/vibeidle/morning/internal/morning/service/plugin"
	scriptservice "github.com/vibeidle/morning/internal/morning/service/script"
	viewservice "github.com/vibeidle/morning/internal/morning/service/view"
	"github.com/vibeidle/morning/internal/morning/service/workspace"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	scriptdb "github.com/vibeidle/morning/internal/script/db"
	"github.com/vibeidle/morning/pkg/database"
)

// TestWaveB2Probe5EventCycleGuardThroughRunStartAndChannellessTrial verifies Probe 5:
// - morning.events.emit triggers a plugin event automation rule;
// - the rule delegates via run.start to a child tool that re-emits the same event;
// - depth increments 0 -> 1 -> 2 -> 3 across event triggers AND preserves depth through run.start;
// - layer 4 (when eventDepth == 3) is rejected with event_depth_exceeded;
// - channel-less events default to coalesce="none" and succeed in Trial without constructing an empty source session.
func TestWaveB2Probe5EventCycleGuardThroughRunStartAndChannellessTrial(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		hub, err := eventsservice.New()
		if err != nil {
			t.Fatalf("events.New: %v", err)
		}
		defer hub.Close()
		hub.SetAdmission(store, nil)

		tasks := windowFixture(t, h, store, nil, nil, hub)
		ws := workspace.New(store, nil)
		entries := append([]agenttool.Entry{}, morningtool.WorkspaceEntries(tasks.accounts, ws)...)
		entries = append(entries, morningtool.AutomationEntries(tasks.accounts, tasks, nil)...)
		registry, err := agenttool.NewRegistry(entries)
		if err != nil {
			t.Fatal(err)
		}
		catalog := morningtool.NewCatalog(tasks.accounts, ai.New(store, nil, registry, nil), registry, nil)
		rt := scriptservice.New(catalog, nil, nil, fixtureAgents(t, h), scriptdb.New(h))
		rt.SetTables(ws)
		t.Cleanup(rt.Close)
		plugins := plugin.New(store, catalog, rt, ws, t.TempDir())
		plugins.SetAutoApprove(true)
		plugins.SetPublisher(hub)
		views := viewservice.New(store, nil, "")
		views.SetPublisher(hub)
		views.SetPluginVisibility(plugins.EffectiveVisibility)
		plugins.SetKV(views)
		plugins.SetRunAdmissions(tasks)
		rt.SetExecResolver(plugins)
		rt.SetRunStarter(plugins)
		catalog.SetInstalledFunctions(plugins)
		tasks.SetInstalledFunctions(plugins)
		tasks.SetScriptRunner(rt)

		ctx := morningtool.WithAccess(t.Context(), morningtool.Access{Subject: auth.LocalAdmin, Management: true})
		ctx = auth.WithPrincipal(ctx, &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})

		bundle := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "cycle-guard",
				Version:     "1.0.0",
				Description: "Plugin testing event chaining through run.start",
				Permissions: []string{model.PluginPermEventsWrite},
				Tools: map[string]model.PluginTool{
					"seed": {
						Description: "Emit initial ping event",
						Script:      "seed.js",
						InputSchema: jsontext.Value(`{"type":"object"}`),
					},
					"relay": {
						Description: "Triggered by event; spawns child run via run.start",
						Script:      "relay.js",
						InputSchema: jsontext.Value(`{"type":"object"}`),
					},
					"child_emit": {
						Description: "Child run tool that re-emits ping event and records outcome in KV",
						Script:      "child.js",
						InputSchema: jsontext.Value(`{"type":"object"}`),
					},
				},
				Automation: &model.PluginAutomationBundle{
					Rules: []model.PluginAutomationRule{
						{
							Key:            "on_ping",
							Name:           "On Ping",
							Trigger:        "event",
							Events:         []string{"plugin.cycle-guard.ping"},
							PermissionMode: model.ChatPermissionFullAccess,
							Action: model.PluginAutomationAction{
								Kind: "tool",
								Tool: "relay",
							},
						},
					},
				},
			},
			Files: map[string][]byte{
				"seed.js": []byte(`export default () => morning.events.emit("ping", { step: 0 })`),
				"relay.js": []byte(`export default () => {
					const ev = morning.context.invocation?.event || {};
					const step = Number(ev.data?.step || 0);
					const receipt = morning.call("run.start", {
						tool: "cycle-guard.child_emit",
						input: { step: step + 1 },
					});
					return { started: receipt.runID, step: step + 1 };
				}`),
				"child.js": []byte(`export default input => {
					const step = Number(input.step || 0);
					try {
						const r = morning.events.emit("ping", { step });
						morning.kv.set("emitted:" + step, String(r.depth));
						return { ok: true, depth: r.depth };
					} catch (e) {
						morning.kv.set("blocked:" + step, String(e));
						return { ok: false, blocked: String(e) };
					}
				}`),
			},
		}
		if _, err := plugins.Install(ctx, bundle, ""); err != nil {
			t.Fatalf("install cycle-guard: %v", err)
		}

		if err := tasks.Listen(ctx, hub); err != nil {
			t.Fatalf("tasks.Listen: %v", err)
		}
		t.Cleanup(tasks.Close)

		allAutos, err := store.ListAllAutomations(ctx)
		if err != nil {
			t.Fatalf("ListAllAutomations: %v", err)
		}
		var autos []model.Automation
		for _, a := range allAutos {
			if a.OwnerPlugin == "cycle-guard" {
				autos = append(autos, a)
			}
		}
		if len(autos) != 1 {
			t.Fatalf("expected 1 plugin automation, got %d", len(autos))
		}
		trialRes, err := tasks.Trial(ctx, auth.LocalAdmin, autos[0].ID, model.TrialInput{
			Event: &model.TrialEventInput{
				Type: "plugin.cycle-guard.ping",
				Data: jsontext.Value(`{"step":0}`),
			},
		})
		if err != nil {
			t.Fatalf("channel-less Trial failed: %v", err)
		}
		if !trialRes.Matched {
			t.Fatalf("expected channel-less Trial matched=true, got %+v", trialRes)
		}

		snap, err := plugins.Accept(ctx, "cycle-guard.seed", jsontext.Value(`{}`))
		if err != nil {
			t.Fatalf("accept seed: %v", err)
		}
		if _, err := plugins.Run(ctx, snap, nil); err != nil {
			t.Fatalf("run seed: %v", err)
		}

		deadline := time.Now().Add(15 * time.Second)
		var blockedVal string
		for time.Now().Before(deadline) {
			if entry, kErr := store.KVEntry(ctx, "plugin:cycle-guard:shared", "blocked:3"); kErr == nil {
				blockedVal = entry.Value
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		if blockedVal == "" {
			entries, _ := store.KVEntries(ctx, "plugin:cycle-guard:shared", 50)
			t.Fatalf("timed out waiting for layer 4 cycle block; KV=%+v", entries)
		}
		if !strings.Contains(blockedVal, "depth") && !strings.Contains(blockedVal, "event_depth_exceeded") {
			t.Fatalf("unexpected blocked:3 error message: %q", blockedVal)
		}

		e1, err := store.KVEntry(ctx, "plugin:cycle-guard:shared", "emitted:1")
		if err != nil || e1.Value != "2" {
			t.Fatalf("emitted:1 = %+v (err=%v), want depth 2", e1, err)
		}
		e2, err := store.KVEntry(ctx, "plugin:cycle-guard:shared", "emitted:2")
		if err != nil || e2.Value != "3" {
			t.Fatalf("emitted:2 = %+v (err=%v), want depth 3", e2, err)
		}
		if _, err := store.KVEntry(ctx, "plugin:cycle-guard:shared", "emitted:3"); err == nil {
			t.Fatal("layer 4 (emitted:3) must have been blocked")
		}

		evs, err := store.ListRecentPluginEvents(ctx, "cycle-guard", 20)
		if err != nil || len(evs) != 3 {
			t.Fatalf("expected exactly 3 persisted events (depths 1,2,3), got %d: %+v (err=%v)", len(evs), evs, err)
		}
		depths := []string{strconv.Itoa(evs[2].Depth), strconv.Itoa(evs[1].Depth), strconv.Itoa(evs[0].Depth)}
		if strings.Join(depths, ",") != "1,2,3" {
			t.Fatalf("event_log depths = %v, want [1 2 3]", depths)
		}
		for _, ev := range evs {
			execs, err := store.EventExecutionResults(ctx, "", ev.Sequence)
			if err != nil || len(execs) != 1 || execs[0].Coalesce != "none" {
				t.Fatalf("seq %d expected 1 execution with coalesce=none, got %+v err=%v", ev.Sequence, execs, err)
			}
			var rawInput jsontext.Value
			if len(execs[0].Input.Bytes()) > 0 {
				rawInput = jsontext.Value(execs[0].Input.Bytes())
			}
			var inv model.PluginInvocation
			if err := json.Unmarshal(rawInput, &inv); err == nil {
				if inv.Input.Source != nil || len(inv.Input.Sources) != 0 {
					t.Fatalf("channel-less event must not construct empty source session: %+v", inv.Input)
				}
			}
		}
	})
}

// TestWaveB2ChannellessNonStringSessionIDAndLongPluginEventName verifies M2 & M3 on SQLite + PG18:
// - M2: unrestricted channel-less plugin rules match Trial and execute cleanly when business data carries a non-string sessionID (e.g. 42), preserving original payload, while explicit sessionRules still reject non-string sessionID.
// - M3: 60-char package name + 64-char event short name (132 bytes total) installs, emits, matches Trial, and executes cleanly.
func TestWaveB2ChannellessNonStringSessionIDAndLongPluginEventName(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		hub, err := eventsservice.New()
		if err != nil {
			t.Fatalf("events.New: %v", err)
		}
		defer hub.Close()
		hub.SetAdmission(store, nil)

		tasks := windowFixture(t, h, store, nil, nil, hub)
		ws := workspace.New(store, nil)
		entries := append([]agenttool.Entry{}, morningtool.WorkspaceEntries(tasks.accounts, ws)...)
		entries = append(entries, morningtool.AutomationEntries(tasks.accounts, tasks, nil)...)
		registry, err := agenttool.NewRegistry(entries)
		if err != nil {
			t.Fatal(err)
		}
		catalog := morningtool.NewCatalog(tasks.accounts, ai.New(store, nil, registry, nil), registry, nil)
		rt := scriptservice.New(catalog, nil, nil, fixtureAgents(t, h), scriptdb.New(h))
		rt.SetTables(ws)
		t.Cleanup(rt.Close)
		plugins := plugin.New(store, catalog, rt, ws, t.TempDir())
		plugins.SetAutoApprove(true)
		plugins.SetPublisher(hub)
		views := viewservice.New(store, nil, "")
		views.SetPublisher(hub)
		views.SetPluginVisibility(plugins.EffectiveVisibility)
		plugins.SetKV(views)
		plugins.SetRunAdmissions(tasks)
		rt.SetExecResolver(plugins)
		rt.SetRunStarter(plugins)
		catalog.SetInstalledFunctions(plugins)
		tasks.SetInstalledFunctions(plugins)
		tasks.SetScriptRunner(rt)

		ctx := morningtool.WithAccess(t.Context(), morningtool.Access{Subject: auth.LocalAdmin, Management: true})
		ctx = auth.WithPrincipal(ctx, &auth.Principal{Subject: auth.LocalAdmin, Kind: auth.LocalAdmin})

		pkgName := strings.Repeat("p", 60)
		shortEvent := strings.Repeat("a", 64)
		fullEvent := "plugin." + pkgName + "." + shortEvent
		if len(fullEvent) != 132 {
			t.Fatalf("len(fullEvent) = %d, want 132", len(fullEvent))
		}

		bundle := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        pkgName,
				Version:     "1.0.0",
				Description: "Long plugin event + non-string sessionID regression test",
				Permissions: []string{model.PluginPermEventsWrite},
				Tools: map[string]model.PluginTool{
					"seed": {
						Description: "Emit long plugin event with numeric sessionID",
						Script:      "seed.js",
						InputSchema: jsontext.Value(`{"type":"object"}`),
					},
					"capture": {
						Description: "Capture received event data into KV",
						Script:      "capture.js",
						InputSchema: jsontext.Value(`{"type":"object"}`),
					},
				},
				Automation: &model.PluginAutomationBundle{
					Rules: []model.PluginAutomationRule{
						{
							Key:            "on_long_ping",
							Name:           "On Long Ping",
							Trigger:        "event",
							Events:         []string{fullEvent},
							PermissionMode: model.ChatPermissionStandard,
							Action: model.PluginAutomationAction{
								Kind: "tool",
								Tool: "capture",
							},
						},
					},
				},
			},
			Files: map[string][]byte{
				"seed.js": []byte(`export default () => morning.events.emit(` + strconv.Quote(shortEvent) + `, { step: 0, sessionID: 42 })`),
				"capture.js": []byte(`export default () => {
					const ev = morning.context.invocation?.event || {};
					morning.kv.set("captured", JSON.stringify({ type: ev.type, data: ev.data }));
					return { ok: true, sessionID: ev.data?.sessionID };
				}`),
			},
		}
		if _, err := plugins.Install(ctx, bundle, ""); err != nil {
			t.Fatalf("install 132-byte plugin event bundle failed: %v", err)
		}

		if err := tasks.Listen(ctx, hub); err != nil {
			t.Fatalf("tasks.Listen: %v", err)
		}
		t.Cleanup(tasks.Close)

		allAutos, err := store.ListAllAutomations(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var targetAuto *model.Automation
		for i := range allAutos {
			if allAutos[i].OwnerPlugin == pkgName {
				targetAuto = &allAutos[i]
				break
			}
		}
		if targetAuto == nil {
			t.Fatalf("missing synced automation for %s", pkgName)
		}

		trialRes, err := tasks.Trial(ctx, auth.LocalAdmin, targetAuto.ID, model.TrialInput{
			Event: &model.TrialEventInput{
				Type: fullEvent,
				Data: jsontext.Value(`{"step":0,"sessionID":42}`),
			},
		})
		if err != nil {
			t.Fatalf("Trial with 132-byte name & numeric sessionID failed: %v", err)
		}
		if !trialRes.Matched {
			t.Fatalf("Trial Matched = false, want true: %+v", trialRes)
		}

		ch, err := store.EnsureChannel(ctx, "discord", "restricted-scope-ch")
		if err != nil {
			t.Fatal(err)
		}
		restrictedAuto, err := tasks.Create(ctx, auth.LocalAdmin, model.AutomationChanges{
			Name:         new("Restricted scope rule"),
			Trigger:      new("event"),
			Events:       &[]string{fullEvent},
			SessionRules: &[]model.SessionRules{{ChannelID: ch.ID}},
			Enabled:      new(true),
			Action:       &model.AutomationAction{Kind: "script", Code: "export default () => ({ok:true})"},
		})
		if err != nil {
			t.Fatalf("create restricted automation for 132-byte event: %v", err)
		}
		if _, err := tasks.Trial(ctx, auth.LocalAdmin, restrictedAuto.ID, model.TrialInput{
			Event: &model.TrialEventInput{
				ChannelID: ch.ID,
				Type:      fullEvent,
				Data:      jsontext.Value(`{"step":0,"sessionID":42}`),
			},
		}); err == nil {
			t.Fatal("restricted rule with explicit sessionRules must still reject non-string sessionID in Trial")
		}

		snap, err := plugins.Accept(ctx, pkgName+".seed", jsontext.Value(`{}`))
		if err != nil {
			t.Fatalf("accept seed: %v", err)
		}
		if _, err := plugins.Run(ctx, snap, nil); err != nil {
			t.Fatalf("run seed: %v", err)
		}

		kvScope := "plugin:" + pkgName + ":shared"
		deadline := time.Now().Add(15 * time.Second)
		var captured string
		for time.Now().Before(deadline) {
			if entry, kErr := store.KVEntry(ctx, kvScope, "captured"); kErr == nil {
				captured = entry.Value
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		if captured == "" {
			t.Fatal("timed out waiting for captured KV entry from 132-byte plugin event execution")
		}
		var payload struct {
			Type string `json:"type"`
			Data struct {
				Step      int `json:"step"`
				SessionID int `json:"sessionID"`
			} `json:"data"`
		}
		if err := json.Unmarshal([]byte(captured), &payload); err != nil {
			t.Fatalf("unmarshal captured payload %q: %v", captured, err)
		}
		if payload.Type != fullEvent || payload.Data.Step != 0 || payload.Data.SessionID != 42 {
			t.Fatalf("captured payload = %+v, want type=%s step=0 sessionID=42", payload, fullEvent)
		}
	})
}
