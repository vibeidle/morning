package main

import (
	"bytes"
	"encoding/json/v2"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morningcli/platform"
)

// TestRemoteCommands runs serially because it sets MORNING_HOME.
func TestRemoteCommands(t *testing.T) {
	home, err := os.MkdirTemp("", "mremote-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(home)
	t.Setenv("MORNING_HOME", home)
	if err := os.MkdirAll(filepath.Join(home, "run"), 0755); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("unix", filepath.Join(home, "run", "channel.sock"))
	if err != nil {
		t.Fatal(err)
	}
	row := platform.Remote{ID: "mo_01jpw64m90e9zvd2h3x8x2g9h7", Name: "fixture-B\n\x1b[31m", Alias: "nas", URL: "http://127.0.0.1:18002", Enabled: true, OutboundConnected: true, InboundConnected: true, Accessor: "key-fixture"}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "POST /api/v1/remotes":
			var request struct {
				URL   string `json:"url"`
				Key   string `json:"key"`
				Alias string `json:"alias"`
			}
			if err := json.UnmarshalRead(r.Body, &request); err != nil {
				t.Error(err)
				w.WriteHeader(400)
				return
			}
			if request.URL != row.URL || request.Key != "synthetic-secret" || request.Alias != "nas" {
				t.Errorf("unexpected add request: URL=%q alias=%q", request.URL, request.Alias)
				w.WriteHeader(400)
				return
			}
			_ = json.MarshalWrite(w, struct {
				Code string          `json:"code"`
				Data platform.Remote `json:"data"`
			}{Code: "ok", Data: row})
		case "PUT /api/v1/remotes/nas/shares":
			var input struct {
				ChannelPermissions []base.ChannelPermission `json:"channelPermissions"`
			}
			if err := json.UnmarshalRead(r.Body, &input); err != nil {
				t.Error(err)
				w.WriteHeader(400)
				return
			}
			row.SharedChannelPermissions = input.ChannelPermissions
			_ = json.MarshalWrite(w, struct {
				Code string          `json:"code"`
				Data platform.Remote `json:"data"`
			}{Code: "ok", Data: row})
		case "GET /api/v1/remotes":
			_ = json.MarshalWrite(w, struct {
				Code string `json:"code"`
				Data struct {
					Items []platform.Remote `json:"items"`
				} `json:"data"`
			}{Code: "ok", Data: struct {
				Items []platform.Remote `json:"items"`
			}{[]platform.Remote{row}}})
		case "DELETE /api/v1/remotes/nas":
			_, _ = w.Write([]byte(`{"code":"ok"}`))
		default:
			w.WriteHeader(404)
		}
	})}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	defer func() { server.Close(); <-done }()
	for _, args := range [][]string{
		{"remote", "add", row.URL, "synthetic-secret", "--alias", "nas"},
		{"remote", "add", row.URL, "synthetic-secret", "--alias", "nas", "--json"},
		{"remote", "share", "nas", "ch_01jpw64m90e9zvd2h3x8x2g9h7", "--read-only", "ch_01jpw64m90e9zvd2h3x8x2g9h8"},
		{"remote", "share", "nas", "ch_01jpw64m90e9zvd2h3x8x2g9h7", "--json"},
		{"remote", "list"},
		{"remote", "list", "--json"},
		{"remote", "share", "nas"},
		{"remote", "remove", "nas", "--json"},
		{"remote", "remove", "nas"},
	} {
		var out, diagnostic bytes.Buffer
		code := execute(t.Context(), args, nil, &out, &diagnostic)
		if code != 0 {
			t.Fatalf("%v: %d %s", args[:2], code, &diagnostic)
		}
		isJSON := args[len(args)-1] == "--json"
		if isJSON {
			var env struct {
				Code    string            `json:"code"`
				Data    []platform.Remote `json:"data"`
				Message string            `json:"message"`
			}
			if err := json.Unmarshal(out.Bytes(), &env); err != nil {
				t.Fatalf("%v invalid single JSON envelope: %v raw=%s", args, err, &out)
			}
			if env.Code != "ok" {
				t.Fatalf("%v code=%q want=ok raw=%s", args, env.Code, &out)
			}
			if args[1] == "remove" {
				if strings.TrimSpace(out.String()) != `{"code":"ok"}` {
					t.Fatalf("remote remove --json = %q, want {\"code\":\"ok\"}", strings.TrimSpace(out.String()))
				}
			} else if len(env.Data) != 1 || env.Data[0].ID != row.ID {
				t.Fatalf("%v data=%+v", args, env.Data)
			}
		}
		if args[1] == "share" && !isJSON && len(args) > 3 && !strings.Contains(out.String(), args[3]) {
			t.Fatalf("shared ID missing: %s", &out)
		}
		if args[1] == "share" && !isJSON && len(args) > 3 {
			if len(row.SharedChannelPermissions) != 2 || row.SharedChannelPermissions[0].ReadOnly || !row.SharedChannelPermissions[1].ReadOnly || !strings.Contains(out.String(), "read-write") || !strings.Contains(out.String(), "read-only") {
				t.Fatalf("mixed grants did not round-trip: %+v %s", row.SharedChannelPermissions, &out)
			}
		}
		if args[1] == "share" && len(args) == 3 && len(row.SharedChannelPermissions) != 0 {
			t.Fatal("empty selection not sent")
		}
		if strings.Contains(out.String(), "\x1b") {
			t.Fatal("remote name emitted terminal control characters")
		}
		if strings.Contains(out.String(), "synthetic-secret") || strings.Contains(diagnostic.String(), "synthetic-secret") {
			t.Fatal("secret printed")
		}
		if args[1] != "remove" && (!strings.Contains(out.String(), row.ID) || !strings.Contains(out.String(), "nas") || !strings.Contains(out.String(), "fixture-B")) {
			t.Fatalf("missing identity: %s", &out)
		}
		if args[1] == "list" && len(args) == 2 && (!strings.Contains(out.String(), "outbound") || !strings.Contains(out.String(), "inbound") || !strings.Contains(out.String(), "connected") || !strings.Contains(out.String(), row.Accessor)) {
			t.Fatalf("missing link states: %s", &out)
		}
	}
	for _, args := range [][]string{
		{"remote", "share", "nas", "ch_01jpw64m90e9zvd2h3x8x2g9h7", "--read-only", "ch_01jpw64m90e9zvd2h3x8x2g9h7"},
		{"remote", "share", "nas", "--read-only", "invalid", "--json"},
	} {
		var out, diagnostic bytes.Buffer
		if code := execute(t.Context(), args, nil, &out, &diagnostic); code == 0 {
			t.Fatal("invalid permission accepted")
		}
		if args[len(args)-1] == "--json" {
			var env struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			}
			if err := json.Unmarshal(out.Bytes(), &env); err != nil || env.Code != "common.invalid_argument" || env.Message == "" {
				t.Fatalf("remote failure --json envelope: err=%v env=%+v raw=%s", err, env, &out)
			}
		}
	}
	for _, tc := range []struct {
		name     string
		args     []string
		wantJSON bool
	}{
		{"json-after-unknown-flag", []string{"remote", "list", "--bad", "--json"}, true},
		{"json-before-unknown-flag", []string{"remote", "list", "--json", "--bad"}, true},
		{"json-false-after-unknown-flag", []string{"remote", "list", "--bad", "--json=false"}, false},
		{"json-after-dash-ignored", []string{"remote", "list", "--bad", "--", "--json"}, false},
	} {
		var out, diagnostic bytes.Buffer
		code := execute(t.Context(), tc.args, nil, &out, &diagnostic)
		if code != 2 {
			t.Fatalf("%s: code=%d want=2 stdout=%s stderr=%s", tc.name, code, &out, &diagnostic)
		}
		if !tc.wantJSON {
			if strings.TrimSpace(out.String()) != "" {
				t.Fatalf("%s: expected empty stdout, got %q", tc.name, out.String())
			}
			continue
		}
		var env struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		}
		if err := json.Unmarshal(out.Bytes(), &env); err != nil || env.Code != "common.invalid_argument" || env.Message == "" {
			t.Fatalf("%s: expected single invalid_argument envelope, err=%v env=%+v raw=%q", tc.name, err, env, out.String())
		}
	}

}
