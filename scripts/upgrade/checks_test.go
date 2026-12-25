package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	json "encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/vibeidle/morning/internal/testutil"
	"github.com/vibeidle/morning/internal/update"
)

func checkFixture(t *testing.T, fail string) (*operation, *atomic.Int64) {
	requireUpgrade(t)
	t.Helper()
	var sends atomic.Int64
	var sourceReads atomic.Int64
	var messageReads atomic.Int64
	var content string
	cli := filepath.Join(t.TempDir(), "morning-cli")
	mux := http.NewServeMux()
	respond := func(w http.ResponseWriter, v any) {
		t.Helper()
		w.Header().Set("Content-Type", "application/json")
		if err := json.MarshalWrite(w, map[string]any{"code": 0, "data": v}); err != nil {
			t.Error(err)
		}
	}
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		status := "ok"
		if fail == "health" {
			status = "bad"
		}
		respond(w, map[string]string{"status": status})
	})
	mux.HandleFunc("/docs/openapi.json", func(w http.ResponseWriter, r *http.Request) {
		paths := map[string]any{}
		for _, p := range []string{"/api/v1/login", "/api/v1/events", "/api/v1/outbox", "/api/v1/runs", "/api/v1/channels/{channelID}/sessions/{sessionID}/messages/{messageID}"} {
			paths[p] = map[string]any{}
		}
		v := "v1.2.3"
		if fail == "version/spec" {
			v = "v0.0.0"
		}
		if err := json.MarshalWrite(w, map[string]any{"info": map[string]string{"version": v}, "paths": paths}); err != nil {
			t.Error(err)
		}
	})
	mux.HandleFunc("/api/v1/login", func(w http.ResponseWriter, r *http.Request) {
		if fail == "login" {
			w.WriteHeader(401)
			return
		}
		var login struct {
			Key string `json:"key"`
		}
		if err := json.UnmarshalRead(r.Body, &login); err != nil || login.Key != "synthetic-admin-key" {
			t.Errorf("login credential = %q (%v)", login.Key, err)
			w.WriteHeader(401)
			return
		}
		respond(w, map[string]any{"kind": "apikey", "admin": true})
	})
	mux.HandleFunc("/api/v1/channels/cli/sessions/s/messages/m", func(w http.ResponseWriter, r *http.Request) {
		text := "fixed content"
		if fail == "message read" {
			text = "wrong content"
			if messageReads.Add(1) == 2 {
				if err := os.WriteFile(cli+".entered", nil, 0o600); err != nil {
					t.Error(err)
				}
			}
		}
		respond(w, map[string]string{"id": "m", "content": text})
	})
	mux.HandleFunc("/api/v1/events", func(w http.ResponseWriter, r *http.Request) {
		if fail == "WebSocket reconnect" {
			w.WriteHeader(503)
			return
		}
		ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer ws.CloseNow()
		for {
			if _, _, err := ws.Read(r.Context()); err != nil {
				return
			}
		}
	})
	mux.HandleFunc("/api/v1/channels/mock", func(w http.ResponseWriter, r *http.Request) {
		kind := "mock"
		if fail == "source" {
			kind = "morning-cli"
		}
		online := sourceReads.Add(1) > 1 || fail != "source-reconnect"
		respond(w, map[string]any{"type": kind, "accountID": "testsource@e2e", "online": online})
	})
	mux.HandleFunc("POST /api/v1/outbox", func(w http.ResponseWriter, r *http.Request) {
		sends.Add(1)
		var body struct {
			Candidates []struct {
				Contents []struct {
					Content string `json:"content"`
				} `json:"contents"`
			} `json:"candidates"`
		}
		if err := json.UnmarshalRead(r.Body, &body); err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		content = body.Candidates[0].Contents[0].Content
		respond(w, map[string]string{"id": "out1"})
	})
	mux.HandleFunc("/api/v1/outbox/out1", func(w http.ResponseWriter, r *http.Request) {
		respond(w, map[string]any{"status": "done", "doneCount": 1, "totalCount": 1})
	})
	mux.HandleFunc("/api/v1/channels/mock/sessions/room/messages", func(w http.ResponseWriter, r *http.Request) {
		text := content
		if fail == "persistent queue" {
			text = "not delivered"
		}
		respond(w, map[string]any{"items": []any{map[string]string{"id": "sent", "content": text}}})
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	state := "online"
	notify := ""
	if fail == "morning-cli reconnect/read" {
		state = "offline"
		notify = fmt.Sprintf("if [ -f %q ]; then touch %q; else touch %q; fi\n", cli+".checked", cli+".entered", cli+".checked")
	}
	writeTest(t, cli, fmt.Sprintf("#!/bin/sh\nif [ \"$1\" = agent-session ] && [ \"$2\" = status ]; then\n%secho '{\"code\":0,\"data\":{\"channel\":{\"state\":\"%s\"},\"platform\":{\"state\":\"verified\"}}}'; else echo '{\"code\":0,\"data\":{\"id\":\"m\",\"content\":\"fixed content\"}}'; fi\n", notify, state))
	c := config{URL: server.URL, AdminKeyEnv: "UPGRADE_ADMIN_KEY_TEST", CLI: []string{cli}, CLIChannelID: "cli", CLISessionID: "s", CLIMessageID: "m", MessageContent: "fixed content", TestChannelID: "mock", TestSessionID: "room"}
	t.Setenv(c.AdminKeyEnv, "synthetic-admin-key")
	a, err := newAPI(c)
	if err != nil {
		t.Fatal(err)
	}
	return &operation{cfg: c, api: a}, &sends
}

// TestPostChecks runs serially because it sets UPGRADE_ACCOUNT_TEST and UPGRADE_PASSWORD_TEST via checkFixture.
func TestPostChecks(t *testing.T) {
	requireIntegration(t)
	for _, fail := range []string{"", "source-reconnect", "health", "version/spec", "login", "message read", "WebSocket reconnect", "morning-cli reconnect/read", "persistent queue", "source"} {
		t.Run(fail, func(t *testing.T) {
			o, sends := checkFixture(t, fail)
			ctx, cancel := context.WithCancel(testutil.Context(t))
			var monitor sync.WaitGroup
			defer func() { cancel(); monitor.Wait() }()
			if fail == "message read" || fail == "morning-cli reconnect/read" {
				monitor.Go(func() {
					ticker := time.NewTicker(time.Millisecond)
					defer ticker.Stop()
					for {
						if _, err := os.Stat(o.cfg.CLI[0] + ".entered"); err == nil {
							cancel()
							return
						} else if !os.IsNotExist(err) {
							t.Error(err)
							cancel()
							return
						}
						select {
						case <-ticker.C:
						case <-ctx.Done():
							return
						}
					}
				})
			}
			err := o.postChecks(ctx, "v1.2.3")
			if fail == "" || fail == "source-reconnect" {
				if err != nil || sends.Load() != 1 {
					t.Fatalf("positive control failed: %v sends=%d", err, sends.Load())
				}
				return
			}
			if err == nil {
				t.Fatalf("failed %s check was accepted", fail)
			}
			if fail != "source" && !strings.Contains(err.Error(), "post check "+fail) {
				t.Fatalf("wrong failure stage: %v", err)
			}
			if fail != "persistent queue" && sends.Load() != 0 {
				t.Fatalf("sent after failed %s check", fail)
			}
		})
	}
}

func TestAPIBacklog(t *testing.T) {
	t.Parallel()
	for _, busy := range []string{"", "/api/v1/runs", "/api/v1/outbox", "/api/v1/toolcalls"} {
		t.Run(busy, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				wantStatus := map[string]string{
					"/api/v1/runs":      "running",
					"/api/v1/outbox":    "pending,running,scheduled",
					"/api/v1/toolcalls": "running",
				}
				if want, ok := wantStatus[r.URL.Path]; !ok || r.Method != http.MethodGet || r.URL.Query().Get("status") != want || r.URL.Query().Get("limit") != "1" {
					t.Errorf("backlog request = %s %s, want GET with live statuses and limit=1", r.Method, r.URL)
				}
				items := "[]"
				if r.URL.Path == busy {
					items = `[{"id":"in-flight"}]`
				}
				fmt.Fprintf(w, `{"code":0,"data":{"items":%s}}`, items)
			}))
			defer server.Close()
			a, err := newAPI(config{URL: server.URL})
			if err != nil {
				t.Fatal(err)
			}
			if err := a.quiet(t.Context()); (err == nil) != (busy == "") {
				t.Fatalf("in-flight API decision %s: %v", busy, err)
			}
		})
	}
}

func TestLoginRequiresExplicitAdministration(t *testing.T) {
	for _, admin := range []bool{false, true} {
		t.Run(fmt.Sprint(admin), func(t *testing.T) {
			t.Setenv("UPGRADE_SYNTHETIC_ADMIN_KEY", "synthetic-key")
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if err := json.MarshalWrite(w, map[string]any{"code": 0, "data": map[string]any{"kind": "apikey", "admin": admin, "allChannels": true, "read": true, "write": true}}); err != nil {
					t.Error(err)
				}
			}))
			defer server.Close()
			a, err := newAPI(config{URL: server.URL, AdminKeyEnv: "UPGRADE_SYNTHETIC_ADMIN_KEY"})
			if err != nil {
				t.Fatal(err)
			}
			if err := a.login(t.Context()); (err == nil) != admin {
				t.Fatalf("admin=%v: %v", admin, err)
			}
		})
	}
}

func TestDecodeEnvelopeDualFormatAndCLIAgentFlag(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		raw  string
		ok   bool
		want string
	}{
		{"legacy-zero", `{"code":0,"data":{"status":"ok"}}`, true, "ok"},
		{"string-ok", `{"code":"ok","data":{"status":"ok"}}`, true, "ok"},
		{"missing-code", `{"data":{"status":"ok"}}`, false, ""},
		{"nonzero-int", `{"code":500,"message":"fail"}`, false, ""},
		{"error-string", `{"code":"common.internal","message":"fail"}`, false, ""},
		{"empty-string", `{"code":"","data":{"status":"ok"}}`, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var dst struct {
				Status string `json:"status"`
			}
			err := decodeEnvelope([]byte(tc.raw), &dst)
			if (err == nil) != tc.ok {
				t.Fatalf("decodeEnvelope(%s) err=%v, want ok=%v", tc.raw, err, tc.ok)
			}
			if tc.ok && dst.Status != tc.want {
				t.Fatalf("status=%q, want %q", dst.Status, tc.want)
			}
		})
	}

	t.Run("standalone-v0.0.1-morning-cli", func(t *testing.T) {
		dir := t.TempDir()
		argsLog := filepath.Join(dir, "args.log")
		cli := writeFakeCLI(t, filepath.Join(dir, "morning-cli"), fakeCLISpec{
			ArgsLog:             argsLog,
			StandaloneStatusOut: `{"code":0,"data":{"channel":{"state":"online"},"platform":{"state":"verified"}}}`,
			ChannelOut:          `{"code":0,"data":{"id":"m1","content":"hello"}}`,
		})
		a, err := newAPI(config{
			URL:            "http://127.0.0.1:8080",
			CLI:            []string{cli},
			CLIChannelID:   "ch_1",
			CLISessionID:   "s1",
			CLIMessageID:   "m1",
			MessageContent: "hello",
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := a.cli(t.Context()); err != nil {
			t.Fatalf("standalone morning-cli probe failed: %v", err)
		}
		recorded, _ := os.ReadFile(argsLog)
		if !strings.Contains(string(recorded), "status --json") {
			t.Fatalf("expected status --json args, got %q", string(recorded))
		}
	})

	t.Run("legacy-v0.0.2-agent-session-without-agent-flag", func(t *testing.T) {
		dir := t.TempDir()
		argsLog := filepath.Join(dir, "args.log")
		cli := writeFakeCLI(t, filepath.Join(dir, "morning"), fakeCLISpec{
			ArgsLog:             argsLog,
			HasHelp:             true,
			HelpOut:             "Usage:\n  morning agent-session status [flags]\n\nAvailable flags:\n  --json\n",
			RequireExactNoAgent: true,
			AgentStatusOut:      `{"code":0,"data":{"channel":{"state":"online"},"platform":{"state":"verified"}}}`,
			ChannelOut:          `{"code":0,"data":{"id":"m1","content":"hello"}}`,
		})
		a, err := newAPI(config{
			URL:            "http://127.0.0.1:8080",
			CLI:            []string{cli},
			CLIAgent:       "codex",
			CLIChannelID:   "ch_1",
			CLISessionID:   "s1",
			CLIMessageID:   "m1",
			MessageContent: "hello",
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := a.cli(t.Context()); err != nil {
			t.Fatalf("legacy morning agent-session probe failed: %v", err)
		}
		recorded, _ := os.ReadFile(argsLog)
		if strings.Contains(string(recorded), "--agent") {
			t.Fatalf("legacy CLI should not receive --agent: %q", string(recorded))
		}
	})

	t.Run("multi-agent-cli-with-agent-both-code-formats", func(t *testing.T) {
		for _, codeLiteral := range []string{`0`, `"ok"`} {
			dir := t.TempDir()
			argsLog := filepath.Join(dir, "args.log")
			cli := writeFakeCLI(t, filepath.Join(dir, "morning"), fakeCLISpec{
				ArgsLog:        argsLog,
				HasHelp:        true,
				HelpOut:        "Usage:\n  morning agent-session status [flags]\n\nAvailable flags:\n  --agent string\n  --json\n",
				RequireAgent:   "codex",
				AgentStatusOut: fmt.Sprintf(`{"code":%s,"data":{"channel":{"state":"online"},"platform":{"state":"verified"}}}`, codeLiteral),
				ChannelOut:     fmt.Sprintf(`{"code":%s,"data":{"id":"m1","content":"hello"}}`, codeLiteral),
			})
			a, err := newAPI(config{
				URL:            "http://127.0.0.1:8080",
				CLI:            []string{cli},
				CLIAgent:       "codex",
				CLIChannelID:   "ch_1",
				CLISessionID:   "s1",
				CLIMessageID:   "m1",
				MessageContent: "hello",
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := a.cli(t.Context()); err != nil {
				t.Fatalf("multi-agent probe (%s) failed: %v", codeLiteral, err)
			}
			recorded, _ := os.ReadFile(argsLog)
			if !strings.Contains(string(recorded), "agent-session status --json --agent codex") {
				t.Fatalf("missing --agent codex in args: %q", string(recorded))
			}
		}
	})

	t.Run("multi-agent-cli-missing-cliAgent-fails-actionably", func(t *testing.T) {
		dir := t.TempDir()
		cliHelp := writeFakeCLI(t, filepath.Join(dir, "morning-help"), fakeCLISpec{
			HasHelp: true,
			HelpOut: "Usage:\n  morning agent-session status [flags]\n\nAvailable flags:\n  --agent string\n",
		})
		a, err := newAPI(config{
			URL:            "http://127.0.0.1:8080",
			CLI:            []string{cliHelp},
			CLIChannelID:   "ch_1",
			CLISessionID:   "s1",
			CLIMessageID:   "m1",
			MessageContent: "hello",
		})
		if err != nil {
			t.Fatal(err)
		}
		err = a.cli(t.Context())
		if err == nil || !strings.Contains(err.Error(), "cliAgent") {
			t.Fatalf("expected actionable cliAgent error via --help, got %v", err)
		}

		cliList := writeFakeCLI(t, filepath.Join(dir, "morning-list"), fakeCLISpec{
			HasHelp:              true,
			HelpExit:             1,
			AlwaysAgentStatusOut: `{"code":"ok","data":{"items":[{"agent":"codex","online":true}]}}`,
		})
		aList, err := newAPI(config{
			URL:            "http://127.0.0.1:8080",
			CLI:            []string{cliList},
			CLIChannelID:   "ch_1",
			CLISessionID:   "s1",
			CLIMessageID:   "m1",
			MessageContent: "hello",
		})
		if err != nil {
			t.Fatal(err)
		}
		err = aList.cli(t.Context())
		if err == nil || !strings.Contains(err.Error(), "cliAgent") {
			t.Fatalf("expected actionable cliAgent error via data.items, got %v", err)
		}
	})
}

func TestPreparedTargetCLIAgentPreflight(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	assets := filepath.Join(dir, "assets")
	if err := os.MkdirAll(assets, 0o755); err != nil {
		t.Fatal(err)
	}
	assetName := update.AssetName(runtime.GOOS, runtime.GOARCH)
	assetPath := writeFakeCLI(t, filepath.Join(assets, assetName), fakeCLISpec{
		VersionOut: "morning version v1.2.3 deadbeef",
		HasHelp:    true,
		HelpOut:    "Usage:\n  morning agent-session status [flags]\n\nAvailable flags:\n  --agent string\n  --json\n",
	})
	assetBytes, err := os.ReadFile(assetPath)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(assetBytes)
	if err := os.WriteFile(filepath.Join(assets, "SHA256SUMS"), []byte(hex.EncodeToString(sum[:])+"  "+assetName+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	oldBin := writeFakeCLI(t, filepath.Join(dir, "morning"), fakeCLISpec{
		VersionOut:     "morning version v1.2.2 deadbeef",
		HasHelp:        true,
		HelpOut:        "Usage:\n  morning agent-session status [flags]\n\nAvailable flags:\n  --json\n",
		AgentStatusOut: `{"code":0,"data":{"channel":{"state":"online"},"platform":{"state":"verified"}}}`,
		ChannelOut:     `{"code":0,"data":{"id":"m1","content":"hello"}}`,
	})

	makeOp := func(cliPath, cliAgent string) *operation {
		opDir := t.TempDir()
		return &operation{
			cfg: config{
				Mode:     "binary",
				State:    t.TempDir(),
				Binary:   oldBin,
				CLI:      []string{cliPath},
				CLIAgent: cliAgent,
			},
			dir:            opDir,
			target:         "v1.2.3",
			localArtifacts: assets,
			rec:            record{OldVersion: "v1.2.2", NewVersion: "v1.2.3"},
		}
	}

	opMissing := makeOp(oldBin, "")
	if err := opMissing.prepare(t.Context()); err != nil {
		t.Fatalf("prepare shared binary: %v", err)
	}
	err = opMissing.checkPreparedCLI(t.Context())
	if err == nil || !strings.Contains(err.Error(), "cliAgent") {
		t.Fatalf("shared binary upgrade without cliAgent must fail before stop/install, got %v", err)
	}

	opConfigured := makeOp(oldBin, "codex")
	if err := opConfigured.prepare(t.Context()); err != nil {
		t.Fatalf("prepare configured binary: %v", err)
	}
	if err := opConfigured.checkPreparedCLI(t.Context()); err != nil {
		t.Fatalf("shared binary upgrade with cliAgent unexpectedly failed: %v", err)
	}

	independentCLI := writeFakeCLI(t, filepath.Join(dir, "separate-cli"), fakeCLISpec{AlwaysExitZero: true})
	opIndependent := makeOp(independentCLI, "")
	if err := opIndependent.prepare(t.Context()); err != nil {
		t.Fatalf("prepare with independent CLI: %v", err)
	}
	if err := opIndependent.checkPreparedCLI(t.Context()); err != nil {
		t.Fatalf("independent probe CLI should not be blocked by target binary: %v", err)
	}
}
