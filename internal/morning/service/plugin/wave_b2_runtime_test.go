package plugin

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	"github.com/vibeidle/morning/internal/base/event"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/model"
	eventsservice "github.com/vibeidle/morning/internal/morning/service/events"
	morningtool "github.com/vibeidle/morning/internal/morning/tool"
	runtime "github.com/vibeidle/morning/internal/script"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/database/sqltype"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestWaveB2Probe4HTTPFetchBoundsErrorsAndRedaction(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		f.service.SetAutoApprove(true)

		var (
			mu                  sync.Mutex
			crossHostAuthHeader string
			crossHostCookie     string
		)
		target2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			crossHostAuthHeader = r.Header.Get("Authorization")
			crossHostCookie = r.Header.Get("Cookie")
			mu.Unlock()
			w.Header().Set("Set-Cookie", "session=SUPER_SECRET_COOKIE_VALUE")
			_, _ = io.WriteString(w, "REDIRECTED_SECRET_BODY_MARKER")
		}))
		defer target2.Close()

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/exact-1m":
				w.Header().Set("Set-Cookie", "sid=COOKIE_SHOULD_NEVER_LOG")
				_, _ = w.Write([]byte(strings.Repeat("A", maxHTTPFetchResponseBytes)))
			case "/over-1m":
				_, _ = w.Write([]byte(strings.Repeat("B", maxHTTPFetchResponseBytes+1)))
			case "/status-404":
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, "not found body")
			case "/slow-post":
				select {
				case <-time.After(500 * time.Millisecond):
				case <-r.Context().Done():
					return
				}
				_, _ = io.WriteString(w, "slow")
			case "/redirect-cross":
				http.Redirect(w, r, target2.URL+"/final", http.StatusFound)
			case "/redirect-loop":
				http.Redirect(w, r, "/redirect-loop", http.StatusFound)
			case "/echo-secret":
				w.Header().Set("Set-Cookie", "sid=RESPONSE_COOKIE_SECRET")
				_, _ = io.WriteString(w, "SENSITIVE_RESPONSE_PAYLOAD_98765")
			default:
				_, _ = io.WriteString(w, "ok")
			}
		}))
		defer srv.Close()

		baseTr := newPluginHTTPTransport()
		baseTr.Proxy = nil
		origDial := baseTr.DialContext
		baseTr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, _, _ := net.SplitHostPort(addr)
			if strings.HasSuffix(host, ".invalid") {
				return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
			}
			return origDial(ctx, network, addr)
		}
		f.service.httpFetchTransport = baseTr

		bundle := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "net-probe",
				Version:     "1.0.0",
				Description: "HTTP fetch probe plugin",
				Permissions: []string{model.PluginPermNet},
				ConfigSchema: jsontext.Value(`{
					"type": "object",
					"properties": {
						"apiToken": { "type": "string", "writeOnly": true }
					}
				}`),
				Tools: map[string]model.PluginTool{
					"probe": {
						Description: "Run fetch probes",
						Script:      "probe.js",
						InputSchema: jsontext.Value(`{"type":"object"}`),
					},
					"readonly_probe": {
						Description: "Read-only fetch probe",
						Script:      "readonly.js",
						ReadOnly:    true,
						InputSchema: jsontext.Value(`{"type":"object"}`),
					},
				},
			},
			Files: map[string][]byte{
				"probe.js": []byte(`export default input => {
					if (input.mode === "bounds") {
						const exact = morning.http.fetch(input.base + "/exact-1m");
						const over = morning.http.fetch(input.base + "/over-1m");
						const notFound = morning.http.fetch(input.base + "/status-404");
						return {
							exactOK: exact.ok,
							exactStatus: exact.status,
							exactLen: exact.body.length,
							overOK: over.ok,
							overErr: over.error?.code,
							notFoundOK: notFound.ok,
							notFoundStatus: notFound.status,
							notFoundBody: notFound.body,
						};
					}
					if (input.mode === "post-timeout") {
						const res = morning.http.fetch(input.base + "/slow-post", { method: "POST", body: "hi", timeoutMs: 40 });
						return { ok: res.ok, status: res.status, code: res.error?.code };
					}
					if (input.mode === "dns-fail") {
						const res = morning.http.fetch("http://missing-host.invalid/path", { method: "POST", body: "x" });
						return { ok: res.ok, status: res.status, code: res.error?.code };
					}
					if (input.mode === "redirect") {
						const cross = morning.http.fetch(input.base + "/redirect-cross", {
							headers: { Authorization: "Bearer HEADER_TOKEN_SECRET", Cookie: "a=b" }
						});
						const loop = morning.http.fetch(input.base + "/redirect-loop");
						return { crossOK: cross.ok, crossBody: cross.body, loopOK: loop.ok, loopErr: loop.error?.code };
					}
					if (input.mode === "secret") {
						const tok = morning.context.config.apiToken;
						const dyn = ["CUSTOM", "HEADER", "SECRET"].join("_");
						const res = morning.http.fetch(input.base + "/echo-secret?token=" + tok, {
							headers: { Authorization: "Bearer " + tok, "X-Custom": dyn }
						});
						return { ok: res.ok, status: res.status, len: res.body.length };
					}
					if (input.mode === "oversized-req") {
						try {
							morning.http.fetch(input.base + "/ok", { method: "POST", body: "x".repeat(512 * 1024 + 1) });
							return { rejected: false };
						} catch (e) {
							return { rejected: true, msg: String(e) };
						}
					}
					return {};
				}`),
				"readonly.js": []byte(`export default input => {
					const g = morning.http.fetch(input.base + "/ok");
					let postDenied = false;
					try {
						morning.http.fetch(input.base + "/ok", { method: "POST", body: "x" });
					} catch (e) {
						postDenied = true;
					}
					return { getOK: g.ok, postDenied };
				}`),
			},
		}
		if _, err := f.service.Install(f.ctx, bundle, ""); err != nil {
			t.Fatalf("install net-probe: %v", err)
		}
		if _, err := f.service.SetConfig(f.ctx, "net-probe", jsontext.Value(`{"apiToken":"CFG_WRITEONLY_SECRET_42"}`), false); err != nil {
			t.Fatalf("set config: %v", err)
		}

		snap, err := f.service.Accept(f.ctx, "net-probe.probe", raw(t, map[string]any{"mode": "bounds", "base": srv.URL}))
		if err != nil {
			t.Fatalf("accept bounds: %v", err)
		}
		res, err := f.service.Run(f.ctx, snap, nil)
		if err != nil {
			t.Fatalf("run bounds: %v", err)
		}
		var boundsOut struct {
			ExactOK        bool   `json:"exactOK"`
			ExactStatus    int    `json:"exactStatus"`
			ExactLen       int    `json:"exactLen"`
			OverOK         bool   `json:"overOK"`
			OverErr        string `json:"overErr"`
			NotFoundOK     bool   `json:"notFoundOK"`
			NotFoundStatus int    `json:"notFoundStatus"`
			NotFoundBody   string `json:"notFoundBody"`
		}
		if err := json.Unmarshal(res.Output, &boundsOut); err != nil {
			t.Fatalf("unmarshal bounds: %v (%s)", err, res.Output)
		}
		if !boundsOut.ExactOK || boundsOut.ExactStatus != 200 || boundsOut.ExactLen != maxHTTPFetchResponseBytes {
			t.Fatalf("exact 1 MiB unexpected: %+v", boundsOut)
		}
		if boundsOut.OverOK || boundsOut.OverErr != "response_too_large" {
			t.Fatalf("over 1 MiB unexpected: %+v", boundsOut)
		}
		if boundsOut.NotFoundOK || boundsOut.NotFoundStatus != 404 || boundsOut.NotFoundBody != "not found body" {
			t.Fatalf("404 unexpected: %+v", boundsOut)
		}

		snap, err = f.service.Accept(f.ctx, "net-probe.probe", raw(t, map[string]any{"mode": "post-timeout", "base": srv.URL}))
		if err != nil {
			t.Fatalf("accept post-timeout: %v", err)
		}
		res, err = f.service.Run(f.ctx, snap, nil)
		if err != nil {
			t.Fatalf("run post-timeout: %v", err)
		}
		if res.WriteAttempted {
			t.Fatalf("POST timeout must not record WriteAttempted=true")
		}
		var errOut struct {
			OK     bool   `json:"ok"`
			Status int    `json:"status"`
			Code   string `json:"code"`
		}
		if err := json.Unmarshal(res.Output, &errOut); err != nil || errOut.OK || errOut.Status != 0 || errOut.Code != "timeout" {
			t.Fatalf("post-timeout output = %s, err=%v", res.Output, err)
		}

		snap, err = f.service.Accept(f.ctx, "net-probe.probe", raw(t, map[string]any{"mode": "dns-fail", "base": srv.URL}))
		if err != nil {
			t.Fatalf("accept dns-fail: %v", err)
		}
		res, err = f.service.Run(f.ctx, snap, nil)
		if err != nil {
			t.Fatalf("run dns-fail: %v", err)
		}
		if res.WriteAttempted {
			t.Fatalf("DNS failure must not record WriteAttempted=true")
		}
		if err := json.Unmarshal(res.Output, &errOut); err != nil || errOut.OK || errOut.Status != 0 || errOut.Code != "dns_error" {
			t.Fatalf("dns-fail output = %s, err=%v", res.Output, err)
		}

		snap, err = f.service.Accept(f.ctx, "net-probe.probe", raw(t, map[string]any{"mode": "redirect", "base": srv.URL}))
		if err != nil {
			t.Fatalf("accept redirect: %v", err)
		}
		res, err = f.service.Run(f.ctx, snap, nil)
		if err != nil {
			t.Fatalf("run redirect: %v", err)
		}
		mu.Lock()
		gotAuth, gotCookie := crossHostAuthHeader, crossHostCookie
		mu.Unlock()
		if gotAuth != "" || gotCookie != "" {
			t.Fatalf("cross-host redirect leaked sensitive headers: auth=%q cookie=%q", gotAuth, gotCookie)
		}
		if !strings.Contains(string(res.Output), `"loopErr":"too_many_redirects"`) {
			t.Fatalf("redirect loop output = %s", res.Output)
		}

		snap, err = f.service.Accept(f.ctx, "net-probe.probe", raw(t, map[string]any{"mode": "secret", "base": srv.URL}))
		if err != nil {
			t.Fatalf("accept secret: %v", err)
		}
		res, err = f.service.Run(f.ctx, snap, nil)
		if err != nil {
			t.Fatalf("run secret: %v", err)
		}
		receiptJSON, err := f.runtime.ScriptReceipt(f.ctx, res.ReceiptID)
		if err != nil {
			t.Fatalf("ScriptReceipt: %v", err)
		}
		receiptStr := string(receiptJSON)
		for _, forbidden := range []string{
			"CFG_WRITEONLY_SECRET_42",
			"CUSTOM_HEADER_SECRET",
			"RESPONSE_COOKIE_SECRET",
			"SENSITIVE_RESPONSE_PAYLOAD_98765",
		} {
			if strings.Contains(receiptStr, forbidden) {
				t.Fatalf("script audit receipt leaked %q: %s", forbidden, receiptStr)
			}
		}
		if !strings.Contains(receiptStr, `responseSha256`) || !strings.Contains(receiptStr, `[REDACTED]`) {
			t.Fatalf("expected responseSha256 and redacted headers in audit receipt: %s", receiptStr)
		}

		httpRecs, err := f.service.ListHTTPRecords(f.ctx, "net-probe", 50)
		if err != nil {
			t.Fatalf("ListHTTPRecords: %v", err)
		}
		recsJSON, _ := json.Marshal(httpRecs)
		for _, forbidden := range []string{
			"CFG_WRITEONLY_SECRET_42",
			"CUSTOM_HEADER_SECRET",
			"HEADER_TOKEN_SECRET",
			"RESPONSE_COOKIE_SECRET",
			"COOKIE_SHOULD_NEVER_LOG",
			"SUPER_SECRET_COOKIE_VALUE",
			"SENSITIVE_RESPONSE_PAYLOAD_98765",
		} {
			if strings.Contains(string(recsJSON), forbidden) {
				t.Fatalf("runtime HTTP records leaked %q: %s", forbidden, string(recsJSON))
			}
		}

		snap, err = f.service.Accept(f.ctx, "net-probe.probe", raw(t, map[string]any{"mode": "oversized-req", "base": srv.URL}))
		if err != nil {
			t.Fatalf("accept oversized-req: %v", err)
		}
		res, err = f.service.Run(f.ctx, snap, nil)
		if err != nil || !strings.Contains(string(res.Output), `"rejected":true`) {
			t.Fatalf("oversized request body = %s, err=%v", res.Output, err)
		}

		snap, err = f.service.Accept(f.ctx, "net-probe.readonly_probe", raw(t, map[string]any{"base": srv.URL}))
		if err != nil {
			t.Fatalf("accept readonlyProbe: %v", err)
		}
		res, err = f.service.Run(f.ctx, snap, nil)
		if err != nil || !strings.Contains(string(res.Output), `"getOK":true,"postDenied":true`) {
			t.Fatalf("readonlyProbe = %s, err=%v", res.Output, err)
		}

		if _, err := f.runtime.Run(f.ctx, runtime.Request{
			Code: fmt.Sprintf(`export default () => morning.http.fetch(%q)`, srv.URL+"/ok"),
		}); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("ad-hoc execute http.fetch err = %v, want ErrPermissionDenied", err)
		}
	})
}

func TestWaveB2Probe6KVOverwriteCrossPluginUninstallAndViewerScope(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		f.service.SetAutoApprove(true)

		pkgFoo := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "foo",
				Version:     "1.0.0",
				Description: "Plugin foo",
				Visibility:  model.PluginVisibilityWorkspace,
				Tools: map[string]model.PluginTool{
					"kv_ops": {
						Description: "Test KV ops",
						Script:      "kv.js",
						InputSchema: jsontext.Value(`{"type":"object"}`),
					},
					"call_b": {
						Description: "Call plugin foo-bar",
						Script:      "call_b.js",
						InputSchema: jsontext.Value(`{"type":"object"}`),
					},
				},
				UI: &model.PluginUI{
					Pages: []model.PluginUIPage{{ID: "main", Title: "Foo", Entry: "index.html"}},
					Server: &model.PluginUIServer{
						Entry: "server.js",
						Handlers: map[string]model.PluginUIServerHandler{
							"viewerKV": {ViewerCallable: true},
						},
					},
				},
			},
			Files: map[string][]byte{
				"index.html": []byte("<h1>Foo</h1>"),
				"kv.js": []byte(`export default () => {
					const missing = morning.kv.get("absent");
					const s1 = morning.kv.set("counter", "1");
					const s2 = morning.kv.set("counter", "2");
					const conflict = morning.kv.set("counter", "3", 1);
					const patched = morning.kv.patch([
						{ op: "set", key: "p1", value: "v1", expectedRevision: 0 },
						{ op: "set", key: "counter", value: "bad", expectedRevision: 1 },
					]);
					const listed = morning.kv.list({ prefix: "p" });
					const del = morning.kv.delete("p1");
					return { missing, s1Rev: s1.revision, s2Rev: s2.revision, conflictOK: conflict.ok, conflictCurRev: conflict.current?.revision, patch0OK: patched.items[0].ok, patch1Conflict: patched.items[1].conflict, listedCount: listed.items.length, delOK: del.ok, delDeleted: del.deleted };
				}`),
				"call_b.js": []byte(`export default () => {
					morning.kv.set("owner", "foo");
					const bRes = morning.call("foo-bar.read_own", {});
					const aVal = morning.kv.get("owner");
					return { aVal: aVal?.value, bVal: bRes.ownVal };
				}`),
				"server.js": []byte(`export function viewerKV() {
					const shared = morning.kv.get("counter");
					let sharedWriteDenied = false;
					try {
						morning.kv.set("counter", "tamper");
					} catch (e) {
						sharedWriteDenied = true;
					}
					const u1 = morning.kv.set("pref", "dark", { scope: "user" });
					const u2 = morning.kv.set("pref", "light", { scope: "user" });
					const uGet = morning.kv.get("pref", { scope: "user" });
					return { sharedVal: shared?.value, sharedWriteDenied, u1Rev: u1.revision, u2Rev: u2.revision, uVal: uGet?.value };
				}`),
			},
		}
		pkgFooBar := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "foo-bar",
				Version:     "1.0.0",
				Description: "Plugin foo-bar",
				Tools: map[string]model.PluginTool{
					"read_own": {
						Description: "Write and read own KV",
						Script:      "own.js",
						InputSchema: jsontext.Value(`{"type":"object"}`),
					},
				},
			},
			Files: map[string][]byte{
				"own.js": []byte(`export default () => {
					morning.kv.set("owner", "foo-bar");
					const v = morning.kv.get("owner");
					return { ownVal: v?.value };
				}`),
			},
		}
		if _, err := f.service.Install(f.ctx, pkgFoo, ""); err != nil {
			t.Fatalf("install foo: %v", err)
		}
		if _, err := f.service.Install(f.ctx, pkgFooBar, ""); err != nil {
			t.Fatalf("install foo-bar: %v", err)
		}

		snap, err := f.service.Accept(f.ctx, "foo.kv_ops", jsontext.Value(`{}`))
		if err != nil {
			t.Fatalf("accept foo.kvOps: %v", err)
		}
		res, err := f.service.Run(f.ctx, snap, nil)
		if err != nil {
			t.Fatalf("run foo.kvOps: %v", err)
		}
		var kvOut struct {
			Missing        any  `json:"missing"`
			S1Rev          int  `json:"s1Rev"`
			S2Rev          int  `json:"s2Rev"`
			ConflictOK     bool `json:"conflictOK"`
			ConflictCurRev int  `json:"conflictCurRev"`
			Patch0OK       bool `json:"patch0OK"`
			Patch1Conflict bool `json:"patch1Conflict"`
			ListedCount    int  `json:"listedCount"`
			DelOK          bool `json:"delOK"`
			DelDeleted     bool `json:"delDeleted"`
		}
		if err := json.Unmarshal(res.Output, &kvOut); err != nil {
			t.Fatalf("unmarshal kvOps: %v (%s)", err, res.Output)
		}
		if kvOut.Missing != nil || kvOut.S1Rev != 1 || kvOut.S2Rev != 2 || kvOut.ConflictOK || kvOut.ConflictCurRev != 2 || !kvOut.Patch0OK || !kvOut.Patch1Conflict || kvOut.ListedCount != 1 || !kvOut.DelOK || !kvOut.DelDeleted {
			t.Fatalf("unexpected kvOps result: %+v", kvOut)
		}

		snap, err = f.service.Accept(f.ctx, "foo.call_b", jsontext.Value(`{}`))
		if err != nil {
			t.Fatalf("accept foo.callB: %v", err)
		}
		res, err = f.service.Run(f.ctx, snap, nil)
		if err != nil {
			t.Fatalf("run foo.callB: %v", err)
		}
		if !strings.Contains(string(res.Output), `"aVal":"foo","bVal":"foo-bar"`) {
			t.Fatalf("cross-plugin KV isolation failed: %s", res.Output)
		}

		viewerPrincipal := &auth.Principal{
			Subject:       "fixture-workspace-viewer-key",
			Kind:          auth.APIKey,
			APIKeyID:      "fixture-workspace-viewer-key",
			WorkspaceRead: true,
		}
		viewerCtx := auth.WithPrincipal(context.Background(), viewerPrincipal)
		viewOut, err := f.service.CallView(viewerCtx, "foo", "viewerKV", "", jsontext.Value(`{}`))
		if err != nil {
			t.Fatalf("CallView(viewerKV) as non-admin failed: %v", err)
		}
		if !strings.Contains(viewOut, `"sharedVal":"2"`) || !strings.Contains(viewOut, `"sharedWriteDenied":true`) || !strings.Contains(viewOut, `"u1Rev":1,"u2Rev":2,"uVal":"light"`) {
			t.Fatalf("unexpected viewerKV output: %s", viewOut)
		}
		viewerKey := auth.ViewerKey(viewerPrincipal)

		if err := f.service.Uninstall(f.ctx, "foo"); err != nil {
			t.Fatalf("uninstall foo: %v", err)
		}
		if _, err := f.store.KVEntry(f.ctx, "plugin:foo:shared", "counter"); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("plugin:foo:shared should be deleted, got err=%v", err)
		}
		if _, err := f.store.KVEntry(f.ctx, "plugin:foo:u:"+viewerKey, "pref"); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("plugin:foo:u:%s should be deleted, got err=%v", viewerKey, err)
		}
		barEntry, err := f.store.KVEntry(f.ctx, "plugin:foo-bar:shared", "owner")
		if err != nil || barEntry.Value != "foo-bar" {
			t.Fatalf("uninstall foo damaged foo-bar KV: entry=%+v err=%v", barEntry, err)
		}

		if _, err := f.runtime.Run(f.ctx, runtime.Request{
			Code: `export default () => morning.kv.get("owner")`,
		}); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("ad-hoc execute kv.get err = %v, want ErrPermissionDenied", err)
		}
	})
}

func TestWaveB2EventsEmitListRateLimitDepthAndRuntimeOverview(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		f.service.SetAutoApprove(true)

		hub, err := eventsservice.New()
		if err != nil {
			t.Fatalf("events.New: %v", err)
		}
		defer hub.Close()
		hub.SetAdmission(f.store, nil)
		f.service.SetPublisher(hub)

		if !event.IsReservedSystemEvent("plugin.ev-demo.ping") || !event.IsReservedSystemEvent("plugin.anything") {
			t.Fatal("IsReservedSystemEvent must return true for all plugin.* prefixes")
		}

		bundle := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "ev-demo",
				Version:     "1.0.0",
				Description: "Events runtime demo",
				Permissions: []string{model.PluginPermEventsWrite},
				Tools: map[string]model.PluginTool{
					"emit": {
						Description: "Emit a plugin event",
						Script:      "emit.js",
						InputSchema: jsontext.Value(`{"type":"object"}`),
					},
					"list": {
						Description: "List events",
						Script:      "list.js",
						ReadOnly:    true,
						InputSchema: jsontext.Value(`{"type":"object"}`),
					},
					"burst": {
						Description: "Emit 61 events to test 60/min rate limit",
						Script:      "burst.js",
						InputSchema: jsontext.Value(`{"type":"object"}`),
					},
				},
			},
			Files: map[string][]byte{
				"emit.js": []byte(`export default input => {
					const r = morning.events.emit(input.name || "ping", input.data || { n: 1 });
					morning.kv.set("lastSeq", String(r.sequence));
					return r;
				}`),
				"list.js": []byte(`export default input => morning.events.list(input)`),
				"burst.js": []byte(`export default () => {
					let ok = 0;
					let rejected = 0;
					for (let i = 0; i < 61; i++) {
						try {
							morning.events.emit("tick", { i });
							ok++;
						} catch (e) {
							rejected++;
						}
					}
					return { ok, rejected };
				}`),
			},
		}
		if _, err := f.service.Install(f.ctx, bundle, ""); err != nil {
			t.Fatalf("install ev-demo: %v", err)
		}

		msgEv := model.EventLog{
			Type:      model.MessageCreated,
			ChannelID: base.NewChannelID(),
			SessionID: "s1",
			MessageID: "m1",
			SenderID:  "u1",
			Time:      time.Now().UTC(),
		}
		if err := f.store.AppendEvent(f.ctx, &msgEv); err != nil {
			t.Fatalf("append message.created: %v", err)
		}
		chEvData, _ := sqltype.EncodeJSON(map[string]any{"k": "v"})
		chEv := model.EventLog{
			Type:      "contact.updated",
			ChannelID: msgEv.ChannelID,
			SessionID: "s1",
			Data:      chEvData,
			Time:      time.Now().UTC(),
		}
		if err := f.store.AppendEvent(f.ctx, &chEv); err != nil {
			t.Fatalf("append channel event: %v", err)
		}

		snap, err := f.service.Accept(f.ctx, "ev-demo.emit", raw(t, map[string]any{"name": "hello", "data": map[string]any{"msg": "world"}}))
		if err != nil {
			t.Fatalf("accept emit: %v", err)
		}
		res, err := f.service.Run(f.ctx, snap, nil)
		if err != nil {
			t.Fatalf("run emit: %v", err)
		}
		var emitRes struct {
			OK       bool   `json:"ok"`
			Type     string `json:"type"`
			Sequence int64  `json:"sequence"`
			Depth    int    `json:"depth"`
		}
		if err := json.Unmarshal(res.Output, &emitRes); err != nil || !emitRes.OK || emitRes.Type != "plugin.ev-demo.hello" || emitRes.Depth != 1 || emitRes.Sequence <= 0 {
			t.Fatalf("unexpected emitRes: %s err=%v", res.Output, err)
		}
		select {
		case <-hub.Appended():
		default:
			t.Fatal("expected hub.Appended() wake signal after PublishPluginEvent")
		}

		depthCtx := morningtool.WithRunPolicy(f.ctx, morningtool.RunPolicy{
			IsBackground:   true,
			PermissionMode: model.ChatPermissionStandard,
			EventDepth:     3,
		})
		snapDepth, err := f.service.Accept(f.ctx, "ev-demo.emit", raw(t, map[string]any{"name": "too-deep"}))
		if err != nil {
			t.Fatalf("accept emit depth: %v", err)
		}
		if _, err := f.service.Run(depthCtx, snapDepth, nil); !errors.Is(err, ErrEventDepthExceeded) {
			t.Fatalf("depth=3 emit err = %v, want ErrEventDepthExceeded", err)
		}

		snap2, _ := f.service.Accept(f.ctx, "ev-demo.emit", raw(t, map[string]any{"name": "second", "data": map[string]any{"n": 2}}))
		if _, err := f.service.Run(f.ctx, snap2, nil); err != nil {
			t.Fatalf("run emit second: %v", err)
		}
		listSnap, _ := f.service.Accept(f.ctx, "ev-demo.list", raw(t, map[string]any{"limit": 1}))
		listRes1, err := f.service.Run(f.ctx, listSnap, nil)
		if err != nil {
			t.Fatalf("run list page 1: %v", err)
		}
		var page1 struct {
			Items []struct {
				Sequence int64  `json:"sequence"`
				Type     string `json:"type"`
			} `json:"items"`
			NextAfterSeq int64 `json:"nextAfterSeq"`
			HasMore      bool  `json:"hasMore"`
		}
		if err := json.Unmarshal(listRes1.Output, &page1); err != nil || len(page1.Items) != 1 || !page1.HasMore || page1.Items[0].Type != "plugin.ev-demo.hello" {
			t.Fatalf("unexpected list page 1: %s err=%v", listRes1.Output, err)
		}
		listSnap2, _ := f.service.Accept(f.ctx, "ev-demo.list", raw(t, map[string]any{"afterSeq": page1.NextAfterSeq, "limit": 10}))
		listRes2, err := f.service.Run(f.ctx, listSnap2, nil)
		if err != nil {
			t.Fatalf("run list page 2: %v", err)
		}
		var page2 struct {
			Items []struct {
				Sequence int64  `json:"sequence"`
				Type     string `json:"type"`
			} `json:"items"`
			HasMore bool `json:"hasMore"`
		}
		if err := json.Unmarshal(listRes2.Output, &page2); err != nil || len(page2.Items) != 1 || page2.HasMore || page2.Items[0].Type != "plugin.ev-demo.second" {
			t.Fatalf("unexpected list page 2: %s err=%v", listRes2.Output, err)
		}

		rt, err := f.service.GetPluginRuntime(f.ctx, "ev-demo", 20)
		if err != nil {
			t.Fatalf("GetPluginRuntime: %v", err)
		}
		if len(rt.Events) != 2 || len(rt.KV) != 1 || rt.KV[0].Key != "lastSeq" {
			t.Fatalf("unexpected runtime overview: %+v", rt)
		}

		burstSnap, _ := f.service.Accept(f.ctx, "ev-demo.burst", jsontext.Value(`{}`))
		burstRes, err := f.service.Run(f.ctx, burstSnap, nil)
		if err != nil {
			t.Fatalf("run burst: %v", err)
		}
		var burstOut struct {
			OK       int `json:"ok"`
			Rejected int `json:"rejected"`
		}
		if err := json.Unmarshal(burstRes.Output, &burstOut); err != nil || burstOut.OK != 58 || burstOut.Rejected != 3 {
			t.Fatalf("expected 58 ok and 3 rejected after 2 prior emits, got: %s (err=%v)", burstRes.Output, err)
		}
		logs, err := f.service.ListLogs(f.ctx, "ev-demo", 0, 200)
		if err != nil {
			t.Fatalf("ListLogs: %v", err)
		}
		sawEmitLog, sawRejectLog := false, false
		for _, entry := range logs {
			if entry.Source == "events" && strings.Contains(entry.Message, "Emitted plugin.ev-demo.hello") {
				sawEmitLog = true
			}
			if entry.Source == "events" && strings.Contains(entry.Message, "rate limit exceeded") {
				sawRejectLog = true
			}
		}
		if !sawEmitLog || !sawRejectLog {
			t.Fatalf("expected both emit and rejection logs in plugin logs: emit=%v reject=%v", sawEmitLog, sawRejectLog)
		}

		if _, err := f.runtime.Run(f.ctx, runtime.Request{
			Code: `export default () => morning.events.emit("fake", {})`,
		}); !errors.Is(err, errors.ErrPermissionDenied) {
			t.Fatalf("ad-hoc execute events.emit err = %v, want ErrPermissionDenied", err)
		}
	})
}

// TestWaveB2FetchRegressions verifies 512 KiB escaped body & catchable oversize handling,
// body-read timeout after response headers returning status 0 & clearing WriteAttempted,
// audit input stripping request body plaintext on both normal and early-rejected paths,
// and allowing 5 redirects while rejecting the 6th redirect.
func TestWaveB2FetchRegressions(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		f.service.SetAutoApprove(true)

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/echo-len":
				body, _ := io.ReadAll(r.Body)
				_, _ = fmt.Fprintf(w, "%d", len(body))
			case "/hang-body":
				w.Header().Set("X-Response", "header-before-hang")
				w.WriteHeader(http.StatusOK)
				if fl, ok := w.(http.Flusher); ok {
					fl.Flush()
				}
				<-r.Context().Done()
			case "/hop0":
				http.Redirect(w, r, "/hop1", http.StatusFound)
			case "/hop1":
				http.Redirect(w, r, "/hop2", http.StatusFound)
			case "/hop2":
				http.Redirect(w, r, "/hop3", http.StatusFound)
			case "/hop3":
				http.Redirect(w, r, "/hop4", http.StatusFound)
			case "/hop4":
				http.Redirect(w, r, "/hop5", http.StatusFound)
			case "/hop5":
				http.Redirect(w, r, "/hop6", http.StatusFound)
			case "/hop6":
				_, _ = io.WriteString(w, "arrived-hop6")
			default:
				_, _ = io.WriteString(w, "ok")
			}
		}))
		defer srv.Close()

		tr := newPluginHTTPTransport()
		tr.Proxy = nil
		f.service.httpFetchTransport = tr

		bundle := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "fetch-reg",
				Version:     "1.0.0",
				Description: "Fetch regression plugin",
				Permissions: []string{model.PluginPermNet},
				Tools: map[string]model.PluginTool{
					"run": {
						Description: "Run fetch regression cases",
						Script:      "run.js",
						InputSchema: jsontext.Value(`{"type":"object"}`),
					},
				},
			},
			Files: map[string][]byte{
				"run.js": []byte(`export default input => {
					if (input.mode === "m4-escaped") {
						const escaped512k = "\n".repeat(512 * 1024);
						const okRes = morning.http.fetch(input.base + "/echo-len", { method: "POST", body: escaped512k });
						let caught1m = false;
						try {
							morning.http.fetch(input.base + "/echo-len", { method: "POST", body: "a".repeat(1024 * 1024 + 1) });
						} catch (e) {
							caught1m = true;
						}
						let caught5m = false;
						try {
							morning.http.fetch(input.base + "/echo-len", { method: "POST", body: "b".repeat(5 * 1024 * 1024) });
						} catch (e) {
							caught5m = true;
						}
						return { ok: okRes.ok, status: okRes.status, echoed: okRes.body, caught1m, caught5m };
					}
					if (input.mode === "m4-cumulative") {
						const half = "x".repeat(512 * 1024);
						morning.http.fetch(input.base + "/echo-len", { method: "POST", body: half });
						morning.http.fetch(input.base + "/echo-len", { method: "POST", body: half });
						morning.http.fetch(input.base + "/echo-len", { method: "POST", body: "overflow" });
						return { ok: true };
					}
					if (input.mode === "m5-hang-body") {
						const res = morning.http.fetch(input.base + "/hang-body", { method: "POST", body: "hello", timeoutMs: 80 });
						return { ok: res.ok, status: res.status, headerKeys: Object.keys(res.headers || {}), body: res.body, code: res.error?.code };
					}
					if (input.mode === "m6-audit-body") {
						const bodyText = ["ordinary", "public", "text"].join("-");
						const res = morning.http.fetch(input.base + "/ok", { method: "POST", body: bodyText });
						let rejectedEarly = false;
						try {
							const earlyBody = ["early", "rejected", "payload"].join("-") + "x".repeat(512 * 1024);
							morning.http.fetch(input.base + "/ok", { method: "POST", body: earlyBody });
						} catch (e) {
							rejectedEarly = true;
						}
						return { ok: res.ok, rejectedEarly };
					}
					if (input.mode === "m11-redirects") {
						const five = morning.http.fetch(input.base + "/hop1");
						const six = morning.http.fetch(input.base + "/hop0");
						return { fiveOK: five.ok, fiveStatus: five.status, fiveBody: five.body, sixOK: six.ok, sixStatus: six.status, sixCode: six.error?.code };
					}
					return {};
				}`),
			},
		}
		if _, err := f.service.Install(f.ctx, bundle, ""); err != nil {
			t.Fatalf("install fetch-reg: %v", err)
		}

		snap, err := f.service.Accept(f.ctx, "fetch-reg.run", raw(t, map[string]any{"mode": "m4-escaped", "base": srv.URL}))
		if err != nil {
			t.Fatalf("accept m4-escaped: %v", err)
		}
		res, err := f.service.Run(f.ctx, snap, nil)
		if err != nil {
			t.Fatalf("run m4-escaped: %v", err)
		}
		var m4Out struct {
			OK       bool   `json:"ok"`
			Status   int    `json:"status"`
			Echoed   string `json:"echoed"`
			Caught1m bool   `json:"caught1m"`
			Caught5m bool   `json:"caught5m"`
		}
		if err := json.Unmarshal(res.Output, &m4Out); err != nil || !m4Out.OK || m4Out.Status != 200 || m4Out.Echoed != "524288" || !m4Out.Caught1m || !m4Out.Caught5m {
			t.Fatalf("unexpected m4-escaped output: %s err=%v", res.Output, err)
		}

		cumSnap, _ := f.service.Accept(f.ctx, "fetch-reg.run", raw(t, map[string]any{"mode": "m4-cumulative", "base": srv.URL}))
		if _, err := f.service.Run(f.ctx, cumSnap, nil); !errors.Is(err, errors.ErrResourceExhausted) {
			t.Fatalf("cumulative >1 MiB write budget err = %v, want ErrResourceExhausted", err)
		}

		m5Snap, _ := f.service.Accept(f.ctx, "fetch-reg.run", raw(t, map[string]any{"mode": "m5-hang-body", "base": srv.URL}))
		m5Res, err := f.service.Run(f.ctx, m5Snap, nil)
		if err != nil {
			t.Fatalf("run m5-hang-body: %v", err)
		}
		if m5Res.WriteAttempted {
			t.Fatalf("body-read timeout must clear WriteAttempted, got WriteAttempted=true")
		}
		var m5Out struct {
			OK         bool     `json:"ok"`
			Status     int      `json:"status"`
			HeaderKeys []string `json:"headerKeys"`
			Body       string   `json:"body"`
			Code       string   `json:"code"`
		}
		if err := json.Unmarshal(m5Res.Output, &m5Out); err != nil || m5Out.OK || m5Out.Status != 0 || len(m5Out.HeaderKeys) != 0 || m5Out.Body != "" || m5Out.Code != "timeout" {
			t.Fatalf("unexpected m5-hang-body output: %s err=%v", m5Res.Output, err)
		}

		m6Snap, _ := f.service.Accept(f.ctx, "fetch-reg.run", raw(t, map[string]any{"mode": "m6-audit-body", "base": srv.URL}))
		m6Res, err := f.service.Run(f.ctx, m6Snap, nil)
		if err != nil || !strings.Contains(string(m6Res.Output), `"ok":true,"rejectedEarly":true`) {
			t.Fatalf("run m6-audit-body: out=%s err=%v", m6Res.Output, err)
		}
		receiptJSON, err := f.runtime.ScriptReceipt(f.ctx, m6Res.ReceiptID)
		if err != nil {
			t.Fatalf("ScriptReceipt: %v", err)
		}
		receiptStr := string(receiptJSON)
		for _, forbidden := range []string{"ordinary-public-text", "early-rejected-payload"} {
			if strings.Contains(receiptStr, forbidden) {
				t.Fatalf("http.fetch audit receipt leaked request body %q: %s", forbidden, receiptStr)
			}
		}
		if !strings.Contains(receiptStr, "bodyBytes") || !strings.Contains(receiptStr, "bodySha256") {
			t.Fatalf("expected bodyBytes and bodySha256 metadata in http.fetch audit input: %s", receiptStr)
		}

		m11Snap, _ := f.service.Accept(f.ctx, "fetch-reg.run", raw(t, map[string]any{"mode": "m11-redirects", "base": srv.URL}))
		m11Res, err := f.service.Run(f.ctx, m11Snap, nil)
		if err != nil {
			t.Fatalf("run m11-redirects: %v", err)
		}
		var m11Out struct {
			FiveOK     bool   `json:"fiveOK"`
			FiveStatus int    `json:"fiveStatus"`
			FiveBody   string `json:"fiveBody"`
			SixOK      bool   `json:"sixOK"`
			SixStatus  int    `json:"sixStatus"`
			SixCode    string `json:"sixCode"`
		}
		if err := json.Unmarshal(m11Res.Output, &m11Out); err != nil || !m11Out.FiveOK || m11Out.FiveStatus != 200 || m11Out.FiveBody != "arrived-hop6" || m11Out.SixOK || m11Out.SixStatus != 0 || m11Out.SixCode != "too_many_redirects" {
			t.Fatalf("unexpected m11-redirects output: %s err=%v", m11Res.Output, err)
		}
	})
}

// TestWaveB2EventsListChannelFilterHasMore verifies that events.list scans past hidden channel rows
// before deciding hasMore so subsequent visible events are never dropped.
func TestWaveB2EventsListChannelFilterHasMore(t *testing.T) {
	t.Parallel()
	databasetest.RunBackends(t, func(t *testing.T, h *database.Handle) {
		f := setup(t, h)
		f.service.SetAutoApprove(true)

		bundle := model.PluginBundle{
			Manifest: model.PluginManifest{
				Name:        "ev-page",
				Version:     "1.0.0",
				Description: "Events pagination channel filter plugin",
				Visibility:  model.PluginVisibilityWorkspace,
				Permissions: []string{model.PluginPermEventsRead, model.PluginPermChannelsRead},
				UI: &model.PluginUI{
					Pages: []model.PluginUIPage{{ID: "main", Title: "Events", Entry: "index.html"}},
					Server: &model.PluginUIServer{
						Entry: "server.js",
						Handlers: map[string]model.PluginUIServerHandler{
							"listPage": {ReadOnly: true, ViewerCallable: true},
						},
					},
				},
			},
			Files: map[string][]byte{
				"index.html": []byte("<h1>Events</h1>"),
				"server.js": []byte(`export function listPage(input) {
					return morning.events.list({ limit: 1, afterSeq: input.afterSeq || 0 });
				}`),
			},
		}
		if _, err := f.service.Install(f.ctx, bundle, ""); err != nil {
			t.Fatalf("install ev-page: %v", err)
		}

		d1, _ := sqltype.EncodeJSON(map[string]any{"n": 1})
		ev1 := model.EventLog{Type: "plugin.ev-page.one", Data: d1, Time: time.Now().UTC()}
		if err := f.store.AppendEvent(f.ctx, &ev1); err != nil {
			t.Fatal(err)
		}
		d2, _ := sqltype.EncodeJSON(map[string]any{"n": 2})
		ev2 := model.EventLog{Type: "contact.updated", ChannelID: base.NewChannelID(), SessionID: "s1", Data: d2, Time: time.Now().UTC()}
		if err := f.store.AppendEvent(f.ctx, &ev2); err != nil {
			t.Fatal(err)
		}
		d3, _ := sqltype.EncodeJSON(map[string]any{"n": 3})
		ev3 := model.EventLog{Type: "plugin.ev-page.three", Data: d3, Time: time.Now().UTC()}
		if err := f.store.AppendEvent(f.ctx, &ev3); err != nil {
			t.Fatal(err)
		}

		viewerPrincipal := &auth.Principal{
			Subject:       "fixture-workspace-viewer-key",
			Kind:          auth.APIKey,
			APIKeyID:      "fixture-workspace-viewer-key",
			WorkspaceRead: true,
		}
		viewerCtx := auth.WithPrincipal(context.Background(), viewerPrincipal)

		out1, err := f.service.CallView(viewerCtx, "ev-page", "listPage", "", jsontext.Value(`{}`))
		if err != nil {
			t.Fatalf("CallView listPage 1: %v", err)
		}
		var page1 struct {
			Items []struct {
				Sequence int64  `json:"sequence"`
				Type     string `json:"type"`
			} `json:"items"`
			NextAfterSeq int64 `json:"nextAfterSeq"`
			HasMore      bool  `json:"hasMore"`
		}
		if err := json.Unmarshal([]byte(out1), &page1); err != nil || len(page1.Items) != 1 || page1.Items[0].Sequence != ev1.Sequence || page1.NextAfterSeq != ev1.Sequence || !page1.HasMore {
			t.Fatalf("page 1 must return ev1 with hasMore=true despite hidden ev2: %s err=%v", out1, err)
		}

		out2, err := f.service.CallView(viewerCtx, "ev-page", "listPage", "", raw(t, map[string]any{"afterSeq": page1.NextAfterSeq}))
		if err != nil {
			t.Fatalf("CallView listPage 2: %v", err)
		}
		var page2 struct {
			Items []struct {
				Sequence int64  `json:"sequence"`
				Type     string `json:"type"`
			} `json:"items"`
			HasMore bool `json:"hasMore"`
		}
		if err := json.Unmarshal([]byte(out2), &page2); err != nil || len(page2.Items) != 1 || page2.Items[0].Sequence != ev3.Sequence || page2.HasMore {
			t.Fatalf("page 2 must return ev3 with hasMore=false and skip hidden ev2: %s err=%v", out2, err)
		}
	})
}
