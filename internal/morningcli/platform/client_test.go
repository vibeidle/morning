package platform

import (
	"context"
	json "encoding/json/v2"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/vibeidle/morning/internal/morningcli/config"
	"github.com/vibeidle/morning/pkg/errors"
)

const testKey = "mc_test_secret_key"

// envelope writes morning's code/data/message envelope.
func envelope(w http.ResponseWriter, status int, code, data, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	body := fmt.Sprintf(`{"code":%q`, code)
	if data != "" {
		body += `,"data":` + data
	}
	if message != "" {
		body += `,"message":` + fmt.Sprintf("%q", message)
	}
	body += "}"
	_, _ = w.Write([]byte(body))
}

func TestNewValidatesOriginAndCredential(t *testing.T) {
	t.Parallel()
	invalid := []string{
		"",
		"ftp://127.0.0.1:1",
		"http://user:pass@127.0.0.1:1",
		"http://127.0.0.1:1/path",
		"https://example.com/path",
		"http://127.0.0.1:1?query=1",
		"http://127.0.0.1:1#fragment",
		" http://127.0.0.1:1",
		"http://127.0.0.1:0",
		"http://127.0.0.1:65536",
		"http://127.0.0.1:70000",
		"unix:///tmp/morning.sock",
	}
	for _, origin := range invalid {
		if _, err := New(origin, testKey); err == nil {
			t.Fatalf("New(%q) succeeded, want origin rejection", origin)
		}
	}
	if _, err := New("http://127.0.0.1:1", ""); !errors.Is(err, ErrMissingAPIKey) {
		t.Fatalf("New without API key = %v, want ErrMissingAPIKey", err)
	}
	if _, err := New("http://127.0.0.1:1", testKey); err != nil {
		t.Fatalf("New(valid) = %v", err)
	}
}

// TestValidateOriginAcceptsPlainHTTP documents plaintext http support for all hosts: the normalized
// origin retains the original scheme and host, without rewriting to https.
func TestValidateOriginAcceptsPlainHTTP(t *testing.T) {
	t.Parallel()
	tests := []struct {
		raw  string
		want string
	}{
		{raw: "http://morning:8080", want: "http://morning:8080"},
		{raw: "http://192.168.1.10:8080", want: "http://192.168.1.10:8080"},
		{raw: "http://example.com", want: "http://example.com"},
		{raw: "http://example.com:65535", want: "http://example.com:65535"},
	}
	for _, tt := range tests {
		got, err := config.ValidateOrigin(tt.raw)
		if err != nil {
			t.Fatalf("config.ValidateOrigin(%q) error = %v", tt.raw, err)
		}
		if got != tt.want {
			t.Fatalf("config.ValidateOrigin(%q) = %q, want %q", tt.raw, got, tt.want)
		}
		client, err := New(tt.raw, testKey)
		if err != nil {
			t.Fatalf("New(%q) error = %v", tt.raw, err)
		}
		if client.origin != tt.want {
			client.Close()
			t.Fatalf("New(%q).origin = %q, want %q", tt.raw, client.origin, tt.want)
		}
		client.Close()
	}
}

func TestChannelsSendsExplicitLimitAndCredential(t *testing.T) {
	t.Parallel()
	var gotAuth, gotLimit string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotLimit = r.URL.Query().Get("limit")
		envelope(w, http.StatusOK, "ok", `{"items":[{"id":"ch_1","type":"morning-cli","name":"cli"}],"pagination":{"has_more_before":false,"has_more_after":false}}`, "")
	}))
	defer server.Close()
	client, err := New(server.URL, testKey)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	page, err := client.Channels(context.Background(), PageOptions{Limit: 100})
	if err != nil || len(page.Items) != 1 || page.Items[0].ID != "ch_1" {
		t.Fatalf("Channels = %+v, %v", page, err)
	}
	if gotAuth != "Bearer "+testKey {
		t.Fatalf("Authorization = %q, want bearer credential", gotAuth)
	}
	if gotLimit != "100" {
		t.Fatalf("limit = %q, want explicit 100", gotLimit)
	}
}

func TestSessionsPassesFilterAsSingleEncodedParameter(t *testing.T) {
	t.Parallel()
	var gotFilter, gotLimit string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		values := r.URL.Query()
		gotFilter = values.Get("filter")
		gotLimit = values.Get("limit")
		if len(values["filter"]) != 1 {
			t.Errorf("filter parameters = %d, want 1", len(values["filter"]))
		}
		envelope(w, http.StatusOK, "ok", `{"items":[],"pagination":{"has_more_before":false,"has_more_after":false}}`, "")
	}))
	defer server.Close()
	client, _ := New(server.URL, testKey)
	defer client.Close()
	filter := `{"agent":"claude"}`
	if _, err := client.Sessions(context.Background(), "ch_1", PageOptions{Limit: 20}, filter); err != nil {
		t.Fatal(err)
	}
	if gotFilter != filter || gotLimit != "20" {
		t.Fatalf("filter/limit = %q/%q, want %q/20", gotFilter, gotLimit, filter)
	}
}

func TestMessageFiltersMapToSourceNames(t *testing.T) {
	t.Parallel()
	var query url.Values
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query = r.URL.Query()
		envelope(w, http.StatusOK, "ok", `{"items":[],"pagination":{"has_more_before":false,"has_more_after":false}}`, "")
	}))
	defer server.Close()
	client, _ := New(server.URL, testKey)
	defer client.Close()
	_, err := client.Messages(context.Background(), "ch_1", "s 1", MessageOptions{
		Limit: 20, Before: "END",
		SubsessionID: "sub 1",
		SenderID:     "user-1",
		Start:        "2026-01-01T00:00:00Z",
		End:          "2026-01-02T00:00:00Z",
		Type:         "text",
		Keyword:      "hello",
	})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"limit": "20", "before": "END", "subsessionID": "sub 1",
		"senderID": "user-1", "start": "2026-01-01T00:00:00Z",
		"end": "2026-01-02T00:00:00Z", "type": "text", "keyword": "hello",
	}
	for key, value := range want {
		if got := query.Get(key); got != value {
			t.Fatalf("%s = %q, want %q", key, got, value)
		}
	}
}

func TestToolListHasNoPaginationParameters(t *testing.T) {
	t.Parallel()
	var query url.Values
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query = r.URL.Query()
		envelope(w, http.StatusOK, "ok", `{"items":[{"name":"session.list","readOnly":true,"inputSchema":{"type":"object"}}],"online":true}`, "")
	}))
	defer server.Close()
	client, _ := New(server.URL, testKey)
	defer client.Close()
	list, err := client.Tools(context.Background(), "ch_1")
	if err != nil || !list.Online || len(list.Items) != 1 || list.Items[0].Name != "session.list" {
		t.Fatalf("Tools = %+v, %v", list, err)
	}
	if len(query) != 0 {
		t.Fatalf("tool list sent pagination parameters: %v", query)
	}
}

func TestCredentialIsNotEchoed(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		envelope(w, http.StatusUnauthorized, "common.unauthenticated", "", "invalid key "+testKey)
	}))
	defer server.Close()
	client, _ := New(server.URL, testKey)
	defer client.Close()
	_, err := client.Channels(context.Background(), PageOptions{Limit: 1})
	if err == nil {
		t.Fatal("Channels succeeded, want authentication failure")
	}
	if strings.Contains(err.Error(), testKey) {
		t.Fatalf("error leaked the API key: %v", err)
	}
	report := errors.Describe(err)
	if report == nil || strings.Contains(report.Text(), testKey) {
		t.Fatalf("public report leaked the API key: %+v", report)
	}
	if !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("error = %v, want ErrUnauthenticated", err)
	}
}

func TestRedirectIsNotFollowed(t *testing.T) {
	t.Parallel()
	var targetHits int
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		targetHits++
		envelope(w, http.StatusOK, "ok", `{"items":[],"pagination":{"has_more_before":false,"has_more_after":false}}`, "")
	}))
	defer target.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", target.URL+"/leak")
		w.WriteHeader(http.StatusFound)
	}))
	defer server.Close()
	client, _ := New(server.URL, testKey)
	defer client.Close()
	_, err := client.Channels(context.Background(), PageOptions{Limit: 1})
	if err == nil {
		t.Fatal("Channels followed a redirect, want failure")
	}
	if targetHits != 0 {
		t.Fatalf("redirect target was reached %d times", targetHits)
	}
	if _, ok := StatusOf(err); !ok {
		t.Fatalf("redirect error lost the HTTP status: %v", err)
	}
}

func TestFailureStatusAndReason(t *testing.T) {
	t.Parallel()
	tests := []struct {
		status int
		code   string
		reason string
		want   error
	}{
		{400, "common.invalid_argument", "invalid_pagination", ErrInvalid},
		{401, "common.unauthenticated", "", ErrUnauthenticated},
		{403, "common.permission_denied", "", ErrForbidden},
		{404, "channel.tool_not_found", "", ErrNotFound},
		{409, "common.conflict", "", ErrConflict},
		{502, "common.upstream_error", "record_too_large", ErrUpstream},
		{503, "common.unavailable", "", ErrUnavailable},
		{504, "common.upstream_timeout", "", ErrUpstreamTimeout},
	}
	for _, test := range tests {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			data := ""
			if test.reason != "" {
				data = `{"reason":"` + test.reason + `"}`
			}
			envelope(w, test.status, test.code, data, "source failure")
		}))
		client, _ := New(server.URL, testKey)
		_, err := client.Channels(context.Background(), PageOptions{Limit: 1})
		if !errors.Is(err, test.want) {
			t.Fatalf("status %d = %v, want %v", test.status, err, test.want)
		}
		if status, ok := StatusOf(err); !ok || status != test.status {
			t.Fatalf("status %d reported %d/%v", test.status, status, ok)
		}
		if got := ReasonOf(err); got != test.reason {
			t.Fatalf("status %d reason = %q, want %q", test.status, got, test.reason)
		}
		client.Close()
		server.Close()
	}
}

func TestResponseTooLarge(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(strings.Repeat("x", maxResponseBytes+1)))
	}))
	defer server.Close()
	client, _ := New(server.URL, testKey)
	defer client.Close()
	_, err := client.Channels(context.Background(), PageOptions{Limit: 1})
	if ReasonOf(err) != "response_too_large" {
		t.Fatalf("error = %v, want response_too_large", err)
	}
}

func TestFromBackupMarker(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Morning-Source", "backup")
		envelope(w, http.StatusOK, "ok", `{"items":[{"id":"s1","content":""}],"pagination":{"has_more_before":false,"has_more_after":false}}`, "")
	}))
	defer server.Close()
	client, _ := New(server.URL, testKey)
	defer client.Close()
	page, err := client.Sessions(context.Background(), "ch_1", PageOptions{Limit: 20}, "")
	if err != nil || !page.FromBackup {
		t.Fatalf("Sessions = %+v, %v; want fromBackup", page, err)
	}
	detailServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Morning-Source", "backup")
		envelope(w, http.StatusOK, "ok", `{"id":"s1","content":""}`, "")
	}))
	defer detailServer.Close()
	detailClient, _ := New(detailServer.URL, testKey)
	defer detailClient.Close()
	_, fromBackup, err := detailClient.Session(context.Background(), "ch_1", "s1")
	if err != nil || !fromBackup {
		t.Fatalf("Session backup marker = %v, %v", fromBackup, err)
	}
}

func TestPaginationValidation(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		page string
	}{
		{"missing flags", `{"items":[{"id":"s1","content":""}],"pagination":{}}`},
		{"missing cursor", `{"items":[{"id":"s1","content":""}],"pagination":{"has_more_before":false,"has_more_after":true}}`},
		{"cursor without more", `{"items":[{"id":"s1","content":""}],"pagination":{"has_more_before":false,"has_more_after":false,"after_cursor":"x"}}`},
		{"same cursor", `{"items":[{"id":"s1","content":""}],"pagination":{"has_more_before":false,"has_more_after":true,"after_cursor":"C"}}`},
		{"total below page", `{"items":[{"id":"s1","content":""},{"id":"s2","content":""}],"total":1,"pagination":{"has_more_before":false,"has_more_after":false}}`},
		{"over limit", `{"items":[{"id":"s1","content":""},{"id":"s2","content":""}],"pagination":{"has_more_before":false,"has_more_after":false}}`},
		{"empty with more", `{"items":[],"pagination":{"has_more_before":false,"has_more_after":true,"after_cursor":"next"}}`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				envelope(w, http.StatusOK, "ok", test.page, "")
			}))
			defer server.Close()
			client, _ := New(server.URL, testKey)
			defer client.Close()
			opts := PageOptions{Limit: 1}
			if test.name == "same cursor" {
				opts.After = "C"
			}
			_, err := client.Sessions(context.Background(), "ch_1", opts, "")
			if ReasonOf(err) != "invalid_pagination" {
				t.Fatalf("error = %v, want invalid_pagination", err)
			}
		})
	}
}

func TestPageContinuesWithCursor(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		envelope(w, http.StatusOK, "ok", `{"items":[{"id":"s1","content":""}],"total":5,"pagination":{"has_more_before":false,"has_more_after":true,"after_cursor":"next"}}`, "")
	}))
	defer server.Close()
	client, _ := New(server.URL, testKey)
	defer client.Close()
	page, err := client.Sessions(context.Background(), "ch_1", PageOptions{Limit: 20}, "")
	if err != nil || !page.Pagination.HasMoreAfter || page.Pagination.AfterCursor != "next" {
		t.Fatalf("page = %+v, %v", page, err)
	}
	if page.Total == nil || *page.Total != 5 {
		t.Fatalf("total = %v, want 5", page.Total)
	}
}

func TestVerifyStates(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		status int
		want   VerifyState
	}{
		{"verified", http.StatusOK, VerifyVerified},
		{"invalid", http.StatusUnauthorized, VerifyInvalid},
		{"forbidden", http.StatusForbidden, VerifyInvalid},
		{"unavailable", http.StatusInternalServerError, VerifyUnknown},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if test.status == http.StatusOK {
					if r.URL.Query().Get("limit") != "1" {
						t.Errorf("verify limit = %q, want 1", r.URL.Query().Get("limit"))
					}
					envelope(w, http.StatusOK, "ok", `{"items":[],"pagination":{"has_more_before":false,"has_more_after":false}}`, "")
					return
				}
				envelope(w, test.status, "common.internal", "", "failure")
			}))
			defer server.Close()
			client, _ := New(server.URL, testKey)
			defer client.Close()
			state, detail := client.Verify(context.Background())
			if state != test.want {
				t.Fatalf("Verify = %s (%q), want %s", state, detail, test.want)
			}
		})
	}
}

func TestInvalidResponseKeepsSafeMessage(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<html>bad gateway</html>"))
	}))
	defer server.Close()
	client, _ := New(server.URL, testKey)
	defer client.Close()
	_, err := client.Channels(context.Background(), PageOptions{Limit: 1})
	if !errors.Is(err, ErrInvalidResponse) {
		t.Fatalf("error = %v, want ErrInvalidResponse", err)
	}
	report := errors.Describe(err)
	if report.Message != "morning returned an invalid response" || report.Detail != "morning returned an invalid or incomplete JSON container" {
		t.Fatalf("unsafe or misleading response report: %+v", report)
	}
}

func TestDetailPathsArePercentEncoded(t *testing.T) {
	t.Parallel()
	var gotPath string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.EscapedPath()
		envelope(w, http.StatusOK, "ok", `{"id":"a/b","sessionID":"s/1","type":"text","content":""}`, "")
	}))
	defer server.Close()
	client, _ := New(server.URL, testKey)
	defer client.Close()
	if _, _, err := client.Message(context.Background(), "ch/1", "s/1", "m/1"); err != nil {
		t.Fatal(err)
	}
	if gotPath != "/api/v1/channels/ch%2F1/sessions/s%2F1/messages/m%2F1" {
		t.Fatalf("path = %q, want each ID escaped as one segment", gotPath)
	}
}

func TestPageOptionsRejectInvalidBounds(t *testing.T) {
	t.Parallel()
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		envelope(w, http.StatusOK, "ok", `{"items":[],"pagination":{"has_more_before":false,"has_more_after":false}}`, "")
	}))
	defer server.Close()
	client, err := New(server.URL, testKey)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	for _, opts := range []PageOptions{
		{Limit: 0},
		{Limit: 501},
		{Limit: 1, After: "END"},
		{Limit: 1, After: "a", Before: "b"},
		{Limit: 1, After: strings.Repeat("x", 8193)},
		{Limit: 1, Before: strings.Repeat("x", 8193)},
	} {
		if _, err := client.Channels(t.Context(), opts); !errors.Is(err, ErrInvalid) {
			t.Fatalf("Channels(%+v) error = %v, want ErrInvalid", opts, err)
		}
	}
	if got := requests.Load(); got != 0 {
		t.Fatalf("invalid options sent %d requests", got)
	}
	for _, opts := range []PageOptions{
		{Limit: 1}, {Limit: 500}, {Limit: 1, Before: "END"},
		{Limit: 1, After: strings.Repeat("x", 8192)},
		{Limit: 1, Before: strings.Repeat("x", 8192)},
	} {
		before := requests.Load()
		if _, err := client.Channels(t.Context(), opts); err != nil {
			t.Fatalf("valid Channels(%+v): %v", opts, err)
		}
		if got := requests.Load(); got != before+1 {
			t.Fatalf("valid options sent %d requests, want 1", got-before)
		}
	}
}

func TestMissingItemsDecodesAsEmpty(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		envelope(w, http.StatusOK, "ok", `{"pagination":{"has_more_before":false,"has_more_after":false}}`, "")
	}))
	defer server.Close()
	client, _ := New(server.URL, testKey)
	defer client.Close()
	page, err := client.Sessions(context.Background(), "ch_1", PageOptions{Limit: 20}, "")
	if err != nil || page.Items == nil || len(page.Items) != 0 {
		t.Fatalf("empty items = %+v, %v; want an empty array", page.Items, err)
	}
}

// Local administration never needs a credential or an HTTP proxy.
func TestLocalAdministratorTransport(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("local Unix socket administration is unavailable on Windows")
	}
	dir, err := os.MkdirTemp("", "mka-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	socket := filepath.Join(dir, "m.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("local request sent a credential")
		}
		switch r.URL.Path {
		case "/api/v1/channels":
			envelope(w, 200, "ok", `{"items":[],"pagination":{"has_more_before":false,"has_more_after":false}}`, "")
		case "/api/v1/apikeys":
			if r.Method != "POST" {
				t.Errorf("create method = %s", r.Method)
			}
			var body struct {
				Admin bool   `json:"admin"`
				Name  string `json:"name"`
			}
			if err := json.UnmarshalRead(r.Body, &body); err != nil || !body.Admin || body.Name != "recovery" {
				t.Errorf("create body: %+v %v", body, err)
			}
			envelope(w, 201, "ok", `{"id":"key_fixture","key":"synthetic-admin-key"}`, "")
		case "/api/v1/apikeys/key_fixture/key":
			if r.Method != "PUT" {
				t.Errorf("rotation method = %s", r.Method)
			}
			envelope(w, 200, "ok", `{"key":"synthetic-new-key"}`, "")
		default:
			t.Errorf("unexpected route %s", r.URL.Path)
			w.WriteHeader(404)
		}
	})}
	go func() { _ = server.Serve(listener) }()
	defer server.Close()
	client := NewLocal(socket)
	defer client.Close()
	if proxy := client.http.Transport.(*http.Transport).Proxy; proxy != nil {
		t.Fatal("local transport inherited an HTTP proxy")
	}
	if _, err := client.Channels(t.Context(), PageOptions{Limit: 1}); err != nil {
		t.Fatal(err)
	}
	if key, err := client.CreateAPIKey(t.Context(), CreateAPIKeyRequest{Name: "recovery", Admin: true}); err != nil || key.ID != "key_fixture" || key.Key != "synthetic-admin-key" {
		t.Fatalf("create = %+v, %v", key, err)
	}
	if key, err := client.RotateAPIKey(t.Context(), "key_fixture"); err != nil || key.Key != "synthetic-new-key" {
		t.Fatalf("rotation = %q, %v", key, err)
	}
}

func TestNewRemoteGuidanceAndSearchNames(t *testing.T) {
	t.Parallel()
	if _, err := NewRemote("http://127.0.0.1:5031/", ""); !errors.Is(err, ErrRemoteMissingAPIKey) {
		t.Fatalf("NewRemote missing key = %v, want ErrRemoteMissingAPIKey", err)
	} else if text := errors.Describe(err).Text(); strings.Contains(text, "MORNING_AGENT_SESSION") || strings.Contains(text, "daemon") {
		t.Fatalf("remote missing key hint leaked daemon text: %s", text)
	}
	if _, err := NewRemote("not-a-url", testKey); err == nil {
		t.Fatal("NewRemote invalid origin succeeded")
	} else if text := errors.Describe(err).Text(); strings.Contains(text, "MORNING_AGENT_SESSION") {
		t.Fatalf("remote invalid origin leaked daemon text: %s", text)
	}
	var gotNames []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testKey {
			envelope(w, http.StatusUnauthorized, "common.unauthenticated", "", "bad key")
			return
		}
		if r.URL.Path == "/api/v1/toolcatalog" {
			gotNames = append([]string(nil), r.URL.Query()["names"]...)
			envelope(w, http.StatusOK, "ok", `{"items":[],"truncated":false}`, "")
			return
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<html>bad</html>"))
	}))
	defer server.Close()

	client, err := NewRemote(server.URL+"///", testKey)
	if err != nil {
		t.Fatalf("NewRemote with trailing slash: %v", err)
	}
	defer client.Close()
	if _, err := client.SearchTools(t.Context(), "", "", "doc.read", "message.search"); err != nil {
		t.Fatalf("SearchTools with names: %v", err)
	}
	if strings.Join(gotNames, ",") != "doc.read,message.search" {
		t.Fatalf("names query = %v", gotNames)
	}

	badClient, err := NewRemote(server.URL+"/", "wrong-key")
	if err != nil {
		t.Fatal(err)
	}
	defer badClient.Close()
	if _, err := badClient.SearchTools(t.Context(), "x", ""); !errors.Is(err, ErrRemoteUnauthenticated) {
		t.Fatalf("401 err = %v, want ErrRemoteUnauthenticated", err)
	} else if text := errors.Describe(err).Text(); strings.Contains(text, "MORNING_AGENT_SESSION") || strings.Contains(text, "agent-session") {
		t.Fatalf("remote 401 hint leaked collector daemon text: %s", text)
	}

	if _, err := client.Channels(t.Context(), PageOptions{Limit: 1}); !errors.Is(err, ErrRemoteInvalidResponse) {
		t.Fatalf("invalid html err = %v, want ErrRemoteInvalidResponse", err)
	} else if text := errors.Describe(err).Text(); strings.Contains(text, "MORNING_AGENT_SESSION") {
		t.Fatalf("remote invalid response leaked collector daemon text: %s", text)
	}
}
