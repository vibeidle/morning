package cli

import (
	"bytes"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/morningcli/daemon"
	"github.com/vibeidle/morning/internal/morningcli/ipc"
	"github.com/vibeidle/morning/internal/morningcli/platform"
	"github.com/vibeidle/morning/internal/morningcli/route"
)

func TestNextPageCommandChannelPaths(t *testing.T) {
	t.Parallel()
	limit := 20
	tests := []struct {
		name string
		inv  route.Invocation
		want []string
	}{
		{
			name: "channel list",
			inv: route.Invocation{
				Route: route.Route{Scope: route.ScopeChannel, Resource: route.ResourceChannel, List: true},
				Query: route.Query{Limit: 100},
			},
			want: []string{"morning channel --limit 100 --after 'CURSOR'"},
		},
		{
			name: "sessions",
			inv: route.Invocation{
				Route: route.Route{Scope: route.ScopeChannel, ChannelID: "ch 1", Resource: route.ResourceSession, List: true},
				Query: route.Query{Limit: limit, Filter: new(`{"agent":"claude"}`)},
			},
			want: []string{"morning channel --limit 20", `--filter '{"agent":"claude"}'`, "--after 'CURSOR' -- 'ch 1' session"},
		},
		{
			name: "contact list",
			inv: route.Invocation{
				Route: route.Route{Scope: route.ScopeChannel, ChannelID: "c1", Resource: route.ResourceContact, List: true},
				Query: route.Query{Limit: 100},
			},
			want: []string{"morning channel --limit 100 --after 'CURSOR' -- 'c1' contact"},
		},
		{
			name: "group list",
			inv: route.Invocation{
				Route: route.Route{Scope: route.ScopeChannel, ChannelID: "c1", Resource: route.ResourceGroup, List: true},
				Query: route.Query{Limit: 100},
			},
			want: []string{"morning channel --limit 100 --after 'CURSOR' -- 'c1' group"},
		},
		{
			name: "member list",
			inv: route.Invocation{
				Route: route.Route{Scope: route.ScopeChannel, ChannelID: "c1", Resource: route.ResourceMember, List: true, IDs: []string{"g1"}},
				Query: route.Query{Limit: 100},
			},
			want: []string{"morning channel --limit 100 --after 'CURSOR' -- 'c1' group 'g1' member"},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			command := nextPageCommand(test.inv, "after", "CURSOR")
			for _, part := range test.want {
				if !strings.Contains(command, part) {
					t.Fatalf("command %q missing %q", command, part)
				}
			}
		})
	}
}

func TestRenderChannelBackupAndEscaping(t *testing.T) {
	t.Parallel()
	invocation := route.Invocation{Route: route.Route{Scope: route.ScopeChannel, ChannelID: "c1", Resource: route.ResourceMessage, List: true, IDs: []string{"s1"}}}
	data := jsontext.Value(`{"items":[{"id":"m1","sessionID":"s1","type":"text","content":"line\u001b[31m"}],"pagination":{"has_more_before":false,"has_more_after":true,"after_cursor":"next"},"fromBackup":true}`)
	var output bytes.Buffer
	if err := renderChannelRoute(&output, invocation, ipc.Envelope{Code: ipc.CodeOK, Data: data}); err != nil {
		t.Fatal(err)
	}
	text := output.String()
	for _, part := range []string{"Source: backup", "m1", `\x1b[31m`, "Next page: morning channel --after 'next' -- 'c1' session 's1' message"} {
		if !strings.Contains(text, part) {
			t.Fatalf("output %q missing %q", text, part)
		}
	}
	if strings.ContainsRune(text, '\x1b') {
		t.Fatalf("output contains a raw terminal escape: %q", text)
	}
}

func TestRenderChannelDetailMarksBackup(t *testing.T) {
	t.Parallel()
	invocation := route.Invocation{Route: route.Route{Scope: route.ScopeChannel, ChannelID: "c1", Resource: route.ResourceSubsession, IDs: []string{"s1", "t1"}}}
	data := jsontext.Value(`{"id":"t1","sessionID":"s1","anchorMessageID":"m1","name":"thread","replyCount":2,"fromBackup":true}`)
	var output bytes.Buffer
	if err := renderChannelRoute(&output, invocation, ipc.Envelope{Code: ipc.CodeOK, Data: data}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "Source: backup") || !strings.Contains(output.String(), "thread") {
		t.Fatalf("output = %q", output.String())
	}
}

func TestRenderChannelDirectories(t *testing.T) {
	t.Parallel()
	var output bytes.Buffer
	if err := renderContacts(&output, []platform.Contact{{
		ID: "u1", DisplayName: "Alice", Remark: "a\x1b", Phones: []string{"123"},
	}}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "Alice") || strings.ContainsRune(output.String(), '\x1b') {
		t.Fatalf("contacts output = %q", output.String())
	}
	output.Reset()
	groups := []platform.ContactGroup{{GroupID: "g1", GroupName: "Team", NickName: "al"}}
	if err := renderContactDetail(&output, platform.Contact{ID: "u1", DisplayName: "Alice", Groups: &groups}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "g1") || !strings.Contains(output.String(), "Team") {
		t.Fatalf("contact detail = %q", output.String())
	}
	output.Reset()
	if err := renderGroups(&output, []platform.Group{{ID: "g1", DisplayName: "Team", OwnerID: "u1"}}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "Team") {
		t.Fatalf("groups output = %q", output.String())
	}
	output.Reset()
	if err := renderGroupMembers(&output, []platform.GroupMember{{ContactID: "u1", DisplayName: "Alice", NickName: "al"}}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "Alice") {
		t.Fatalf("members output = %q", output.String())
	}
}

func TestRenderChannelToolsWithoutPagination(t *testing.T) {
	t.Parallel()
	invocation := route.Invocation{Route: route.Route{Scope: route.ScopeChannel, ChannelID: "c1", Resource: route.ResourceTool, List: true}}
	data := jsontext.Value(`{"items":[{"name":"session.list","readOnly":true,"stream":false,"inputSchema":{"type":"object"}}],"online":true}`)
	var output bytes.Buffer
	if err := renderChannelRoute(&output, invocation, ipc.Envelope{Code: ipc.CodeOK, Data: data}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "session.list") || strings.Contains(output.String(), "Next page") {
		t.Fatalf("tool output = %q", output.String())
	}
}

// TestChannelFailureKeepsReasonInJSON runs serially because testHome sets MORNING_HOME.
func TestChannelFailureKeepsReasonInJSON(t *testing.T) {
	home := testHome(t)
	fakeRouteDaemon(t, home, http.StatusServiceUnavailable, ipc.Envelope{
		Code:      http.StatusServiceUnavailable,
		ErrorCode: "common.unavailable",
		Message:   "The Channel is unavailable (reason: query_budget_exceeded)",
		Detail:    "The Channel is unavailable (reason: query_budget_exceeded)",
		Data:      jsontext.Value(`{"reason":"query_budget_exceeded"}`),
	})
	code, out, errText := execute(t, "channel", "--json")
	if code != 1 {
		t.Fatalf("channel failure = code %d stderr %q", code, errText)
	}
	envelope := decodeSingleContainer(t, out)
	if envelope.Code != "common.unavailable" {
		t.Fatalf("envelope = %+v, want the daemon failure code", envelope)
	}
	if !strings.Contains(string(envelope.Data), "query_budget_exceeded") {
		t.Fatalf("failure data = %s, want the source reason", envelope.Data)
	}
	if !strings.Contains(errText, "query_budget_exceeded") {
		t.Fatalf("stderr = %q, want the reason in the diagnostic", errText)
	}
}

// fakeRouteDaemon returns a fixed route failure envelope on the HOME socket.
func fakeRouteDaemon(t *testing.T, home string, status int, envelope ipc.Envelope) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(home, "run"), 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	listener, err := net.Listen("unix", daemon.SocketPath(home))
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/status", func(w http.ResponseWriter, _ *http.Request) {
		raw, err := json.Marshal(ipc.Status{Daemon: ipc.DaemonStatus{State: ipc.DaemonRunning, PID: os.Getpid()}})
		if err != nil {
			t.Errorf("marshal status: %v", err)
			return
		}
		resp, err := json.Marshal(ipc.Envelope{Code: ipc.CodeOK, Data: raw})
		if err != nil {
			t.Errorf("marshal envelope: %v", err)
			return
		}
		w.Header().Set(ipc.Header, ipc.Version)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(resp)
	})
	mux.HandleFunc("POST /v1/route", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set(ipc.Header, ipc.Version)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		raw, err := json.Marshal(envelope)
		if err != nil {
			t.Errorf("marshal envelope: %v", err)
			return
		}
		_, _ = w.Write(raw)
	})
	server := &http.Server{Handler: mux}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() {
		_ = server.Close()
		_ = os.Remove(daemon.SocketPath(home))
	})
}

func TestRemoteChannelInstanceDisplay(t *testing.T) {
	var output bytes.Buffer
	row := platform.Channel{ID: "ch_remote", Name: "alice", MorningID: "mo_owner", MorningName: "NAS", Remote: true, Online: true}
	if err := renderChannels(&output, []platform.Channel{row}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"NAS", "mo_owner", "ch_remote"} {
		if !strings.Contains(output.String(), want) {
			t.Fatalf("missing %q: %s", want, output.String())
		}
	}
}

func TestRenderChannelLabel(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		item  platform.Channel
		label string
	}{
		{"alias and nickname", platform.Channel{Alias: "bj", Name: "alice", AccountID: "bob", DisplayName: "Robert"}, "bj · Robert"},
		{"same names", platform.Channel{Name: "alice", AccountID: "bob", DisplayName: "alice"}, "alice"},
		{"name and nickname", platform.Channel{Name: "alice", AccountID: "bob", DisplayName: "Robert"}, "alice · Robert"},
		{"same alias and nickname", platform.Channel{Alias: "bj", Name: "alice", DisplayName: "bj"}, "bj"},
		{"nickname equals owner name", platform.Channel{Alias: "bj", Name: "alice", DisplayName: "alice"}, "bj · alice"},
		{"no nickname", platform.Channel{Alias: "bj", Name: "alice"}, "bj"},
		{"account fallback", platform.Channel{AccountID: "bob", DisplayName: "Robert"}, "bob · Robert"},
		{"ID fallback", platform.Channel{}, "ch_example"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			test.item.ID, test.item.Type = "ch_example", "test"
			for _, list := range []bool{true, false} {
				name := "detail"
				data, err := json.Marshal(test.item)
				if err != nil {
					t.Fatal(err)
				}
				if list {
					name = "list"
					data = append(append([]byte(`{"items":[`), data...), ']', '}')
				}
				t.Run(name, func(t *testing.T) {
					var output bytes.Buffer
					invocation := route.Invocation{Route: route.Route{Scope: route.ScopeChannel, Resource: route.ResourceChannel, List: list}}
					if err := renderRoute(&output, invocation, ipc.Envelope{Code: ipc.CodeOK, Data: data}); err != nil {
						t.Fatal(err)
					}
					want := "[test]" + test.label + "(ch_example)"
					if header, _, _ := strings.Cut(output.String(), "\n"); header != want {
						t.Fatalf("header = %q, want %q", header, want)
					}
					if !list {
						for key, value := range map[string]string{"alias": test.item.Alias, "displayName": test.item.DisplayName} {
							if value == "" {
								if strings.Contains(output.String(), "\n"+key+":") {
									t.Fatalf("detail includes empty %s: %q", key, output.String())
								}
							} else if want := fmt.Sprintf("%-15s %s\n", key+":", value); !strings.Contains(output.String(), want) {
								t.Fatalf("detail %q missing %q", output.String(), want)
							}
						}
					}
				})
			}
		})
	}
}

// TestChannelLabelsKeepJSON runs serially because testHome sets MORNING_HOME.
func TestChannelLabelsKeepJSON(t *testing.T) {
	for _, list := range []bool{true, false} {
		name, args := "detail", []string{"channel", "ch_example", "--json"}
		data := jsontext.Value(`{"id":"ch_example","alias":"bj","name":"alice","accountID":"bob","displayName":"Robert","extra":"retained"}`)
		if list {
			name, args = "list", []string{"channel", "--json"}
			data = append(append(jsontext.Value(`{"items":[`), data...), ']', '}')
		}
		t.Run(name, func(t *testing.T) {
			home := testHome(t)
			fakeRouteDaemon(t, home, http.StatusOK, ipc.Envelope{Code: ipc.CodeOK, Data: data})
			code, out, errText := execute(t, args...)
			want := `{"code":"ok","data":` + string(data) + "}\n"
			if code != 0 || errText != "" || out != want {
				t.Fatalf("JSON = code %d stderr %q stdout %q, want %q", code, errText, out, want)
			}
		})
	}
}

// TestChannelMessageKeywordDisplaysRemoteRejection runs serially because testHome sets MORNING_HOME.
func TestChannelMessageKeywordDisplaysRemoteRejection(t *testing.T) {
	home := testHome(t)
	const message = "The source does not support keyword filtering; use the Channel's search tool."
	fakeRouteDaemon(t, home, http.StatusBadRequest, ipc.Envelope{Code: http.StatusBadRequest, ErrorCode: "common.invalid_argument", Message: message, Detail: message})
	code, out, stderr := execute(t, "channel", "ch_1", "session", "s", "message", "--keyword", "needle", "--json")
	envelope := decodeSingleContainer(t, out)
	if code != 1 || envelope.Code != "common.invalid_argument" || envelope.Message != message || !strings.Contains(stderr, message) {
		t.Fatalf("CLI keyword error: exit=%d envelope=%+v stderr=%q", code, envelope, stderr)
	}
}

// TestCLIJSONPublicShapeAndDaemonFallback runs serially because testHome sets MORNING_HOME.
func TestCLIJSONPublicShapeAndDaemonFallback(t *testing.T) {
	home := testHome(t)
	fakeRouteDaemon(t, home, http.StatusInternalServerError, ipc.Envelope{
		Code:    http.StatusInternalServerError,
		Message: "Internal daemon failure",
		Detail:  "private detail",
		Data:    jsontext.Value(`{"reason":"internal"}`),
	})
	code, out, _ := execute(t, "channel", "--json")
	if code != 1 {
		t.Fatalf("exit=%d, want 1", code)
	}
	var raw map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &raw); err != nil {
		t.Fatalf("decode stdout: %v (%s)", err, out)
	}
	if raw["code"] != "common.internal" || raw["message"] != "Internal daemon failure" {
		t.Fatalf("unexpected public CLI envelope: %#v", raw)
	}
	for _, forbidden := range []string{"errorCode", "detail"} {
		if _, exists := raw[forbidden]; exists {
			t.Fatalf("public CLI --json leaked IPC field %q: %s", forbidden, out)
		}
	}
}
