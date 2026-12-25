package channel

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/channelclient"
	"github.com/vibeidle/morning/internal/base/channelrpc"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	eventservice "github.com/vibeidle/morning/internal/morning/service/events"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/mediaref"
)

func TestStdioChildHelper(t *testing.T) {
	mode := os.Getenv("MORNING_TEST_STDIO_HELPER_MODE")
	if mode == "" {
		return
	}
	if mode == "bad_stdout" {
		_, _ = io.WriteString(os.Stdout, "not valid json on stdout\n")
		os.Exit(0)
	}
	if mode == "bad_init_secret" {
		_, _ = io.WriteString(os.Stderr, `{"code":"demo.auth","message":"failed with secret-token-xyz"}`+"\n")
		stream := channelrpc.NewStdioStream(os.Stdin, os.Stdout, nil)
		peer := channelrpc.NewPeer(stream, channelrpc.PeerOptions{
			Handler: func(_ context.Context, method string, _ jsontext.Value) (any, error) {
				if method == channelrpc.MethodInitialize {
					return map[string]any{"protocolVersion": "wrong.v99"}, nil
				}
				return map[string]any{}, nil
			},
		})
		<-peer.Done()
		os.Exit(1)
	}
	localFile := os.Getenv("MORNING_TEST_STDIO_FILE")
	fileID := os.Getenv("MORNING_TEST_STDIO_FILE_ID")
	outsideFile := os.Getenv("MORNING_TEST_STDIO_OUTSIDE_FILE")
	outsideID := os.Getenv("MORNING_TEST_STDIO_OUTSIDE_ID")
	uiDocID := os.Getenv("MORNING_TEST_STDIO_UI_DOC_ID")
	uiSHA1 := strings.Repeat("1", 64)
	uiSHA2 := strings.Repeat("2", 64)
	var uiVersion atomic.Int32
	uiVersion.Store(1)

	stream := channelrpc.NewStdioStream(os.Stdin, os.Stdout, nil)
	var peer *channelrpc.Peer
	peer = channelrpc.NewPeer(stream, channelrpc.PeerOptions{
		Handler: func(ctx context.Context, method string, params jsontext.Value) (any, error) {
			switch method {
			case channelrpc.MethodInitialize:
				return channelrpc.InitializeResult{
					ProtocolVersion: channelrpc.Subprotocol,
					ServerInfo:      channelrpc.PeerInfo{Name: "stdio-helper", Version: "1.0.0"},
				}, nil
			case channelrpc.MethodPing:
				return map[string]any{}, nil
			case channelrpc.MethodToolsList:
				return map[string]any{
					"tools": []map[string]any{
						{"name": channelclient.ToolChannelInfo},
						{"name": channelclient.ToolSyncPull},
						{
							"name":        "stdio.echo",
							"readOnly":    true,
							"inputSchema": map[string]any{"type": "object"},
						},
						{
							"name":        "stdio.trigger_resources",
							"readOnly":    true,
							"inputSchema": map[string]any{"type": "object"},
						},
						{
							"name":        "stdio.trigger",
							"readOnly":    true,
							"inputSchema": map[string]any{"type": "object"},
						},
					},
				}, nil
			case channelrpc.MethodResourcesList:
				if uiDocID == "" {
					return map[string]any{"resources": []map[string]any{}}, nil
				}
				return map[string]any{
					"resources": []map[string]any{{
						"uri":      channelclient.UIManifestResourceURI,
						"name":     "ui-manifest",
						"mimeType": channelclient.UIManifestMIMEType,
					}},
				}, nil
			case channelrpc.MethodResourcesRead:
				var req struct {
					URI string `json:"uri"`
				}
				_ = json.Unmarshal(params, &req)
				if uiDocID != "" && req.URI == channelclient.UIManifestResourceURI {
					sha := uiSHA1
					if uiVersion.Load() > 1 {
						sha = uiSHA2
					}
					manifestText, _ := json.Marshal(map[string]any{
						"builtinView": "conversation",
						"ui": map[string]any{
							"document": "media://" + uiDocID,
							"sha256":   sha,
							"bridge":   1,
						},
					})
					return map[string]any{
						"contents": []map[string]any{{
							"uri":      channelclient.UIManifestResourceURI,
							"mimeType": channelclient.UIManifestMIMEType,
							"text":     string(manifestText),
						}},
					}, nil
				}
				return nil, &channelrpc.RPCError{Code: channelrpc.CodeResourceNotFound, Message: "Resource not found."}
			case channelrpc.MethodChannelInfo:
				return map[string]any{"displayName": "Stdio Child", "selfID": "stdio-self"}, nil
			case channelrpc.MethodFileResolve:
				var req channelrpc.FileResolveParams
				_ = json.Unmarshal(params, &req)
				if req.FileID == fileID && localFile != "" {
					return channelrpc.FileResolveResult{
						LocalPath:   localFile,
						ContentType: "text/plain",
						ETag:        `"stdio-etag-1"`,
					}, nil
				}
				if req.FileID == outsideID && outsideFile != "" {
					return channelrpc.FileResolveResult{
						LocalPath:   outsideFile,
						ContentType: "text/plain",
					}, nil
				}
				return nil, &channelrpc.RPCError{Code: http.StatusNotFound, Message: "not found"}
			case channelrpc.MethodToolsCall:
				var req struct {
					Name        string         `json:"name"`
					Arguments   jsontext.Value `json:"arguments"`
					StreamToken string         `json:"streamToken"`
				}
				_ = json.Unmarshal(params, &req)
				switch req.Name {
				case "stdio.echo":
					return map[string]any{"data": req.Arguments}, nil
				case channelclient.ToolSyncPull:
					_ = peer.NotifyStreamChunk(ctx, channelrpc.StreamChunkParams{
						Stream: req.StreamToken, ID: 1, Event: "sync.header", Data: jsontext.Value(`{"seq":1}`),
					})
					_ = peer.NotifyStreamChunk(ctx, channelrpc.StreamChunkParams{
						Stream: req.StreamToken, ID: 2, Event: "sync.contact", Data: jsontext.Value(`{"id":"c1","name":"Carol","displayName":"Carol"}`),
					})
					_ = peer.NotifyStreamChunk(ctx, channelrpc.StreamChunkParams{
						Stream: req.StreamToken, ID: 3, Event: "sync.trailer", Data: jsontext.Value(`{"seq":1,"contacts":1,"groups":0,"memberRefs":0}`),
					})
					_ = peer.NotifyStreamEnd(ctx, channelrpc.StreamChunkParams{
						Stream: req.StreamToken, ID: 4, Event: "done", Data: jsontext.Value(`{}`),
					})
					return map[string]any{"streamed": true}, nil
				case "stdio.trigger_resources":
					uiVersion.Store(2)
					if err := peer.Notify(ctx, channelrpc.MethodResourcesListChanged, map[string]any{}); err != nil {
						return nil, err
					}
					return map[string]any{"data": map[string]any{"notified": true}}, nil
				case "stdio.trigger":
					evRes, err := peer.Call(ctx, channelrpc.MethodEventsReport, map[string]any{
						"events": []map[string]any{
							{"type": "channel.updated", "data": map[string]any{"displayName": "Stdio Updated"}},
							{"type": "stdio.custom", "data": map[string]any{"ok": true}},
						},
					})
					if err != nil {
						return nil, err
					}
					now := time.Now().UTC().Format(time.RFC3339Nano)
					if _, err := peer.Call(ctx, channelrpc.MethodTasksReplace, map[string]any{
						"items": []map[string]any{
							{
								"id":        "job-1",
								"type":      "collect",
								"title":     "Collecting stdio items",
								"state":     "running",
								"startedAt": now,
								"updatedAt": now,
							},
						},
					}); err != nil {
						return nil, err
					}
					if _, err := peer.Call(ctx, channelrpc.MethodToolsChanged, map[string]any{}); err != nil {
						return nil, err
					}
					return map[string]any{"data": map[string]any{"eventResult": jsonRaw(evRes)}}, nil
				}
			}
			return nil, &channelrpc.RPCError{Code: channelrpc.CodeMethodNotFound, Message: "unknown method"}
		},
	})
	<-peer.Done()
	os.Exit(0)
}

func jsonRaw(raw jsontext.Value) jsontext.Value {
	if len(bytes.TrimSpace(raw)) == 0 {
		return jsontext.Value("{}")
	}
	return raw
}

func TestTransportCStdioSupervisedChildEndToEnd(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		hub, err := eventservice.New()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = hub.Close() })
		svc, err := New(8, ToolConfig{
			Timeout:        5 * time.Second,
			TimeoutMax:     time.Minute,
			RetentionDays:  7,
			RetentionCount: 1000,
		}, store, nil, hub)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = svc.Close() })

		sub, err := hub.Subscribe("stdio.custom", "test-stdio-events")
		if err != nil {
			t.Fatal(err)
		}
		defer sub.Stop()

		dir := t.TempDir()
		filesDir := filepath.Join(dir, "files")
		if err := os.MkdirAll(filesDir, 0o700); err != nil {
			t.Fatal(err)
		}
		localFile := filepath.Join(filesDir, "media.txt")
		fileContent := []byte("zero-copy local stdio payload 0123456789")
		if err := os.WriteFile(localFile, fileContent, 0o600); err != nil {
			t.Fatal(err)
		}
		outsideFile := filepath.Join(t.TempDir(), "secret.txt")
		if err := os.WriteFile(outsideFile, []byte("host-secret"), 0o600); err != nil {
			t.Fatal(err)
		}
		fileID := string(base.NewFileID())
		outsideID := string(base.NewFileID())
		uiDocID := string(base.NewFileID())

		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		id, err := svc.StartLocal(t.Context(), LocalConfig{
			Info:         model.Channel{ChannelType: "stdioext", AccountID: "acct-1"},
			Command:      exe,
			Args:         []string{"-test.run=^TestStdioChildHelper$"},
			Dir:          dir,
			Transport:    "stdio",
			Backoff:      50 * time.Millisecond,
			Grace:        time.Second,
			PingInterval: 200 * time.Millisecond,
			Env: []string{
				"MORNING_TEST_STDIO_HELPER_MODE=ok",
				"MORNING_TEST_STDIO_FILE=" + localFile,
				"MORNING_TEST_STDIO_FILE_ID=" + fileID,
				"MORNING_TEST_STDIO_OUTSIDE_FILE=" + outsideFile,
				"MORNING_TEST_STDIO_OUTSIDE_ID=" + outsideID,
				"MORNING_TEST_STDIO_UI_DOC_ID=" + uiDocID,
			},
		})
		if err != nil {
			t.Fatalf("StartLocal stdio: %v", err)
		}

		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) && !svc.IsOnline(id) {
			time.Sleep(20 * time.Millisecond)
		}
		if !svc.IsOnline(id) {
			phase, failure := svc.LocalStatus(id)
			t.Fatalf("stdio child did not become online: phase=%q failure=%q", phase, failure)
		}
		if phase, _ := svc.LocalStatus(id); phase != "online" {
			t.Fatalf("LocalStatus phase = %q, want online", phase)
		}
		if manifest, err := svc.UIManifest(t.Context(), id, false); err != nil || manifest == nil || manifest.UI == nil || manifest.UI.SHA256 != strings.Repeat("1", 64) {
			t.Fatalf("initial stdio UIManifest = %+v, %v", manifest, err)
		}

		callCtx := model.WithToolCaller(t.Context(), "local_admin", "test")
		echoOut, err := svc.CallTool(callCtx, model.ToolInvocation{
			ChannelID: id,
			Name:      "stdio.echo",
			Arguments: jsontext.Value(`{"greeting":"hi"}`),
		}, nil)
		if err != nil || string(echoOut) != `{"greeting":"hi"}` {
			t.Fatalf("stdio.echo = %s, %v", string(echoOut), err)
		}

		if _, err := svc.CallTool(callCtx, model.ToolInvocation{
			ChannelID: id,
			Name:      "stdio.trigger_resources",
			Arguments: jsontext.Value(`{}`),
		}, nil); err != nil {
			t.Fatalf("stdio.trigger_resources failed: %v", err)
		}

		deadline = time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if manifest, err := svc.UIManifest(t.Context(), id, false); err == nil && manifest != nil && manifest.UI != nil && manifest.UI.SHA256 == strings.Repeat("2", 64) {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if manifest, err := svc.UIManifest(t.Context(), id, false); err != nil || manifest == nil || manifest.UI == nil || manifest.UI.SHA256 != strings.Repeat("2", 64) {
			t.Fatalf("notifications/resources/list_changed did not refresh UIManifest: %+v, %v", manifest, err)
		}

		if _, err := svc.CallTool(callCtx, model.ToolInvocation{
			ChannelID: id,
			Name:      "stdio.trigger",
			Arguments: jsontext.Value(`{}`),
		}, nil); err != nil {
			t.Fatalf("stdio.trigger failed: %v", err)
		}

		select {
		case ev := <-sub.Events():
			if ev.ChannelID != string(id) || ev.Type != "stdio.custom" {
				t.Fatalf("unexpected event: %+v", ev)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("did not receive child-initiated morning/events.report event")
		}

		if tasks := svc.ListTasks(id); len(tasks) != 1 || tasks[0].ID != "job-1" || tasks[0].State != "running" {
			t.Fatalf("ListTasks = %+v", tasks)
		}

		ref, _ := mediaref.Parse("media://" + fileID + ".txt")
		resp, err := svc.GetFile(t.Context(), id, http.MethodGet, ref, http.Header{"Range": {"bytes=0-8"}})
		if err != nil {
			t.Fatalf("stdio zero-copy Range GetFile: %v", err)
		}
		gotRange, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusPartialContent || string(gotRange) != "zero-copy" {
			t.Fatalf("stdio zero-copy status=%d body=%q", resp.StatusCode, string(gotRange))
		}

		outsideRef, _ := mediaref.Parse("media://" + outsideID + ".txt")
		if r, err := svc.GetFile(t.Context(), id, http.MethodGet, outsideRef, nil); err == nil {
			r.Body.Close()
			t.Fatal("stdio outside-root file unexpectedly succeeded")
		}

		if err := svc.StopLocal(t.Context(), id); err != nil {
			t.Fatalf("StopLocal: %v", err)
		}
		if phase, _ := svc.LocalStatus(id); phase != "stopped" {
			t.Fatalf("after StopLocal phase = %q, want stopped", phase)
		}

		secretID, err := svc.StartLocal(t.Context(), LocalConfig{
			Info:      model.Channel{ChannelType: "stdioext", AccountID: "acct-secret-fail"},
			Command:   exe,
			Args:      []string{"-test.run=^TestStdioChildHelper$"},
			Dir:       dir,
			Transport: "stdio",
			RedactEnv: true,
			Backoff:   10 * time.Millisecond,
			Grace:     500 * time.Millisecond,
			Env: []string{
				"MORNING_TEST_STDIO_HELPER_MODE=bad_init_secret",
				"TEST_SECRET=secret-token-xyz",
			},
		})
		if err != nil {
			t.Fatalf("StartLocal bad_init_secret: %v", err)
		}
		deadline = time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			phase, failure := svc.LocalStatus(secretID)
			if phase == "failed" {
				if strings.Contains(failure, "secret-token-xyz") {
					t.Fatalf("unredacted secret leaked into processError: %q", failure)
				}
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if phase, _ := svc.LocalStatus(secretID); phase != "failed" {
			t.Fatalf("bad_init_secret child did not fail on incompatible initialize protocolVersion: phase=%q", phase)
		}

		if err := svc.StopLocal(t.Context(), secretID); err != nil {
			t.Fatalf("StopLocal on failed child: %v", err)
		}
		if phase, failure := svc.LocalStatus(secretID); phase != "stopped" || failure != "" {
			t.Fatalf("after StopLocal on failed child: status=(%q, %q), want (\"stopped\", \"\")", phase, failure)
		}
		if restartedID, err := svc.StartLocal(t.Context(), LocalConfig{
			Info:      model.Channel{ChannelType: "stdioext", AccountID: "acct-secret-fail"},
			Command:   exe,
			Args:      []string{"-test.run=^TestStdioChildHelper$"},
			Dir:       dir,
			Transport: "stdio",
			Backoff:   10 * time.Millisecond,
			Grace:     500 * time.Millisecond,
			Env:       []string{"MORNING_TEST_STDIO_HELPER_MODE=ok"},
		}); err != nil || restartedID != secretID {
			t.Fatalf("StartLocal after stopping failed child: id=%q err=%v", restartedID, err)
		}
		deadline = time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if phase, _ := svc.LocalStatus(secretID); phase == "online" {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if phase, failure := svc.LocalStatus(secretID); phase != "online" || failure != "" {
			t.Fatalf("restarted child did not reach online state: status=(%q, %q)", phase, failure)
		}
		if err := svc.StopLocal(t.Context(), secretID); err != nil {
			t.Fatalf("StopLocal after restart: %v", err)
		}

		badID, err := svc.StartLocal(t.Context(), LocalConfig{
			Info:      model.Channel{ChannelType: "stdioext", AccountID: "acct-bad"},
			Command:   exe,
			Args:      []string{"-test.run=^TestStdioChildHelper$"},
			Dir:       dir,
			Transport: "stdio",
			Backoff:   10 * time.Millisecond,
			Grace:     500 * time.Millisecond,
			Env:       []string{"MORNING_TEST_STDIO_HELPER_MODE=bad_stdout"},
		})
		if err != nil {
			t.Fatalf("StartLocal bad_stdout: %v", err)
		}
		deadline = time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			phase, failure := svc.LocalStatus(badID)
			if phase == "failed" {
				if !strings.Contains(failure, "non-JSON output on stdout") {
					t.Fatalf("bad_stdout failure = %q, want protocol error diagnostic", failure)
				}
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		phase, failure := svc.LocalStatus(badID)
		t.Fatalf("bad_stdout child did not reach failed state: phase=%q failure=%q", phase, failure)
	})
}
