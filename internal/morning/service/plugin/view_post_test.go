package plugin

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/event"
	"github.com/vibeidle/morning/internal/llm"
	"github.com/vibeidle/morning/internal/morning/model"
	runtime "github.com/vibeidle/morning/internal/script"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestViewsPostFromReadOnlyFunctionAndHook(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		pub := &recordingPublisher{}
		f.service.SetPublisher(pub)
		bundle := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "local-push",
				Version:     "1.0.0",
				Description: "View push fixture",
				Tools: map[string]model.PluginTool{
					"notify": {
						Description:  "Push a view notification from a read-only function",
						Script:       "notify.js",
						ReadOnly:     true,
						InputSchema:  jsontext.Value(`{"type":"object","properties":{"event":{"type":"string"},"payload":{}}}`),
						OutputSchema: jsontext.Value(`{"type":"object"}`),
					},
				},
				Hooks: map[string]model.PluginHook{
					model.HookPrepare: {Script: "prepare.js"},
				},
				UI: &model.PluginUI{
					Pages:  []model.PluginUIPage{{ID: "main", Entry: "index.html", Title: "Push"}},
					Server: &model.PluginUIServer{Entry: "server.js", Handlers: map[string]model.PluginUIServerHandler{"notify": {ReadOnly: true}}},
				},
			},
			Files: map[string][]byte{
				"index.html": []byte(`<h1>Push</h1>`),
				"server.js":  []byte(`export function notify(input) { return morning.views.post(input.event, input.payload); }`),
				"notify.js":  []byte(`export default input => morning.views.post(input.event, input.payload)`),
				"prepare.js": []byte(`export default () => { morning.views.post("hook.fired", { step: 1 }); return {}; }`),
			},
		}
		install(t, f, bundle)
		_ = pub.take()

		out, err := f.service.CallView(f.ctx, "local-push", "notify", "", jsontext.Value(`{"event":"daemon.ready","payload":{"port":8080}}`))
		if err != nil {
			t.Fatalf("CallView views.post failed: %v", err)
		}
		if out != `{"ok":true}` {
			t.Fatalf("CallView output = %s, want {\"ok\":true}", out)
		}
		got := pub.take()
		if len(got) != 1 {
			t.Fatalf("got %d events, want 1", len(got))
		}
		if got[0].Type != event.PluginViewEvent || got[0].ChannelID != "" {
			t.Fatalf("event envelope = %+v, want type=%q empty channelID", got[0], event.PluginViewEvent)
		}
		var payload struct {
			Plugin string         `json:"plugin"`
			Event  string         `json:"event"`
			Data   jsontext.Value `json:"data"`
		}
		if err := json.Unmarshal(got[0].Data, &payload); err != nil {
			t.Fatal(err)
		}
		if payload.Plugin != "local-push" || payload.Event != "daemon.ready" || string(payload.Data) != `{"port":8080}` {
			t.Fatalf("payload = %+v", payload)
		}

		hooks := f.service.AgentHooks(true)
		if _, err := hooks.Prepare(f.ctx, llm.Request{Instructions: "base"}); err != nil {
			t.Fatalf("AgentHooks.Prepare failed: %v", err)
		}
		gotHook := pub.take()
		if len(gotHook) != 1 || gotHook[0].Type != event.PluginViewEvent {
			t.Fatalf("hook events = %+v, want 1 plugin.view_event", gotHook)
		}
		if err := json.Unmarshal(gotHook[0].Data, &payload); err != nil {
			t.Fatal(err)
		}
		if payload.Plugin != "local-push" || payload.Event != "hook.fired" || string(payload.Data) != `{"step":1}` {
			t.Fatalf("hook payload = %+v", payload)
		}

		if _, err := f.runtime.Run(f.ctx, runtime.Request{Code: `export default () => morning.views.post("bad", {})`}); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("ad-hoc views.post err = %v, want ErrPermissionDenied", err)
		}
	})
}

func TestViewsPostValidationAndRateLimit(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		pub := &recordingPublisher{}
		f.service.SetPublisher(pub)
		now := time.Date(2026, 12, 5, 1, 0, 0, 0, time.UTC)
		f.service.now = func() time.Time { return now }

		bundle := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "local-limit",
				Version:     "1.0.0",
				Description: "Rate limit fixture",
				Tools: map[string]model.PluginTool{
					"burst": {
						Description:  "Post N events",
						Script:       "burst.js",
						ReadOnly:     true,
						InputSchema:  jsontext.Value(`{"type":"object","properties":{"event":{"type":"string"},"count":{"type":"integer"},"size":{"type":"integer"}}}`),
						OutputSchema: jsontext.Value(`{"type":"object"}`),
					},
				},
				UI: &model.PluginUI{
					Pages:  []model.PluginUIPage{{ID: "main", Entry: "index.html", Title: "Push"}},
					Server: &model.PluginUIServer{Entry: "server.js", Handlers: map[string]model.PluginUIServerHandler{"burst": {ReadOnly: true}}},
				},
			},
			Files: map[string][]byte{
				"index.html": []byte(`<h1>Limit</h1>`),
				"burst.js":   []byte(`export default () => ({ok:true})`),
				"server.js": []byte(`export function burst(input) {
					const payload = input.size ? { pad: "x".repeat(input.size) } : { n: 1 };
					const count = input.count || 1;
					for (let i = 0; i < count; i++) {
						morning.views.post(input.event, payload);
					}
					return { sent: count };
				}`),
			},
		}
		install(t, f, bundle)
		_ = pub.take()

		for _, badEvent := range []string{"", "bad event", "a/b", strings.Repeat("a", 65), "event:colon"} {
			args, _ := json.Marshal(map[string]any{"event": badEvent})
			if _, err := f.service.CallView(f.ctx, "local-limit", "burst", "", args); !errors.Is(err, errors.ErrInvalidArgument) {
				t.Fatalf("event %q err = %v, want ErrInvalidArgument", badEvent, err)
			}
		}

		if _, err := f.service.CallView(f.ctx, "local-limit", "burst", "", jsontext.Value(`{"event":"big","size":262145}`)); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("oversized payload err = %v, want ErrInvalidArgument", err)
		}

		for range 4 {
			if _, err := f.service.CallView(f.ctx, "local-limit", "burst", "", jsontext.Value(`{"event":"tick","count":50}`)); err != nil {
				t.Fatalf("within-limit burst failed: %v", err)
			}
		}
		if got := len(pub.take()); got != 200 {
			t.Fatalf("published = %d, want 200", got)
		}

		if _, err := f.service.CallView(f.ctx, "local-limit", "burst", "", jsontext.Value(`{"event":"tick","count":1}`)); !errors.Is(err, errors.ErrResourceExhausted) {
			t.Fatalf("201st post err = %v, want ErrResourceExhausted", err)
		}

		now = now.Add(11 * time.Second)
		if _, err := f.service.CallView(f.ctx, "local-limit", "burst", "", jsontext.Value(`{"event":"tick","count":1}`)); err != nil {
			t.Fatalf("post after window reset failed: %v", err)
		}
	})
}

func TestSetConfigEmitsPluginConfigChanged(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		pub := &recordingPublisher{}
		f.service.SetPublisher(pub)
		install(t, f, configurableBundle("local-cfg", "1.0.0"))
		_ = pub.take()

		if _, err := f.service.SetConfig(f.ctx, "local-cfg", jsontext.Value(`{"endpoint":"http://updated"}`), false); err != nil {
			t.Fatal(err)
		}
		got := pub.take()
		if len(got) != 1 || got[0].Type != event.PluginConfigChanged || got[0].ChannelID != "" || string(got[0].Data) != `{"name":"local-cfg"}` {
			t.Fatalf("update config events = %+v", got)
		}

		if _, err := f.service.SetConfig(f.ctx, "local-cfg", nil, true); err != nil {
			t.Fatal(err)
		}
		got = pub.take()
		if len(got) != 1 || got[0].Type != event.PluginConfigChanged || got[0].ChannelID != "" || string(got[0].Data) != `{"name":"local-cfg"}` {
			t.Fatalf("reset config events = %+v", got)
		}
	})
}

func TestAllowViewPostPrunesExpiredPackages(t *testing.T) {
	t.Parallel()
	service := New(nil, nil, nil, nil, "")
	t.Cleanup(service.Close)
	start := time.Date(2026, 12, 5, 2, 0, 0, 0, time.UTC)
	for i := range viewPostPruneThreshold + 5 {
		pkg := fmt.Sprintf("local-pkg-%d", i)
		if !service.allowViewPost(pkg, start) {
			t.Fatalf("initial post for %s unexpectedly rejected", pkg)
		}
	}
	later := start.Add(viewPostWindow + time.Second)
	if !service.allowViewPost("local-active", later) {
		t.Fatal("active package post rejected")
	}
	service.viewPostMu.Lock()
	remaining := len(service.viewPosts)
	_, hasActive := service.viewPosts["local-active"]
	service.viewPostMu.Unlock()
	if remaining != 1 || !hasActive {
		t.Fatalf("viewPosts after prune = %d entries (hasActive=%v), want 1 active entry", remaining, hasActive)
	}
	service.clearViewPosts("local-active")
	service.viewPostMu.Lock()
	afterClear := len(service.viewPosts)
	service.viewPostMu.Unlock()
	if afterClear != 0 {
		t.Fatalf("viewPosts after clear = %d, want 0", afterClear)
	}
}
