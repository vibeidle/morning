package channel

import (
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	channelhttp "github.com/vibeidle/morning/pkg/channel/http"
	"github.com/vibeidle/morning/pkg/channel/model"
)

func TestRejectedRegistrationStops(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"", "x", "my password!", "密码!", strings.Repeat("k", 513)} {
		t.Run(key, func(t *testing.T) {
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				var request struct {
					AccountID string `json:"accountID"`
					SelfID    string `json:"selfID"`
				}
				if err := json.UnmarshalRead(r.Body, &request); err != nil || request.AccountID != "demo_ab12" || request.SelfID != "demo" {
					t.Error("registration lost account profile", request, err)
				}
				want := ""
				if key != "" {
					want = "Bearer " + key
				}
				if r.Header.Get("Authorization") != want {
					t.Error("registration credential was altered in transport")
				}
				channelhttp.WriteResponse(w, r, 401, channelhttp.Response{Code: "common.unauthenticated"})
			}))
			defer server.Close()
			runtime, err := New(Config{MorningURL: server.URL, Key: key, Info: model.Info{ChannelType: "mock", AccountID: "demo_ab12", SelfID: "demo"}})
			if err != nil {
				t.Fatal(err)
			}
			if err = runtime.Run(t.Context()); err == nil || calls != 1 {
				t.Fatal(err, calls)
			}
		})
	}
	for _, key := range []string{" padded", "padded ", "control\t", "control\n", "control\x7f"} {
		if _, err := New(Config{MorningURL: "http://localhost:8080", Key: key, Info: model.Info{ChannelType: "mock", AccountID: "demo"}}); err == nil {
			t.Fatal("accepted password that cannot be transported unchanged")
		}
	}
}

func TestStoredSessionRejectsInvalidHeartbeat(t *testing.T) {
	t.Parallel()
	config := Config{MorningURL: "http://localhost:8080", Info: model.Info{ChannelType: "mock", AccountID: "demo"}, StateDir: t.TempDir()}
	service, err := New(config)
	if err != nil {
		t.Fatal(err)
	}
	path := service.sessionFile()
	if err := os.WriteFile(path, []byte(`{"morningURL":"http://localhost:8080","channelType":"mock","accountID":"demo","finger":"stable","registration":{"channelID":"ch_0000000000e008000000000001","heartbeatIntervalSeconds":0,"heartbeatTimeoutSeconds":90}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := New(config); err == nil {
		t.Fatal("corrupt session can reach time.NewTicker")
	}
}

func TestInvalidSelfID(t *testing.T) {
	t.Parallel()
	for _, id := range []string{" ", "bad\x00id", strings.Repeat("s", 513)} {
		if _, err := New(Config{MorningURL: "http://localhost:8080", Info: model.Info{ChannelType: "mock", AccountID: "demo", SelfID: id}}); err == nil {
			t.Fatal("accepted invalid self ID")
		}
	}
}

func TestRegistrationRequiresValidChannelID(t *testing.T) {
	t.Parallel()
	for _, value := range []struct {
		id    string
		valid bool
	}{
		{"ch_0000000000e008000000000001", true},
		{"ch_a3k9m2", true},
		{"ch_a3k9m2p", true},
		{"ch_0000000000000", true},
		{"ch_abc", false},
		{"ch_a3k9", false},
		{"ch_a3k9m", false},
		{"ch_A3K9M2", false},
		{"ch_a3k9mo", false},
		{"mo_0000000000e008000000000001", false},
		{"ch_0123456789abcdefghjkmnpqrs", true},
		{"ch_0123456789abcdefghjkmnpqrst", false},
	} {
		reg := model.Registration{ChannelID: value.id, HeartbeatIntervalSeconds: 30, HeartbeatTimeoutSeconds: 90}
		if validRegistration(reg) != value.valid {
			t.Errorf("registration ID %s acceptance = %v, want %v", value.id, validRegistration(reg), value.valid)
		}
	}
}

func TestRunConnectionSendsRequestedChannelIDOnRecovery(t *testing.T) {
	t.Parallel()
	var gotRequested string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/channel/heartbeat":
			channelhttp.WriteResponse(w, r, 401, channelhttp.Response{Code: "common.unauthenticated"})
		case "/api/channel":
			var req struct {
				RequestedChannelID string `json:"requestedChannelID"`
			}
			if err := json.UnmarshalRead(r.Body, &req); err != nil {
				t.Errorf("decode register: %v", err)
			}
			gotRequested = req.RequestedChannelID
			channelhttp.WriteResponse(w, r, 401, channelhttp.Response{Code: "common.unauthenticated"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	stateDir := t.TempDir()
	svc, err := New(Config{MorningURL: server.URL, Key: "sk-test", Info: model.Info{ChannelType: "mock", AccountID: "demo"}, StateDir: stateDir})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.save(model.Registration{ChannelID: "ch_a3k9m2", HeartbeatIntervalSeconds: 30, HeartbeatTimeoutSeconds: 90}); err != nil {
		t.Fatal(err)
	}
	svc2, err := New(Config{MorningURL: server.URL, Key: "sk-test", Info: model.Info{ChannelType: "mock", AccountID: "demo"}, StateDir: stateDir})
	if err != nil {
		t.Fatal(err)
	}
	_ = svc2.Run(t.Context())
	if gotRequested != "ch_a3k9m2" {
		t.Fatalf("requestedChannelID = %q, want %q", gotRequested, "ch_a3k9m2")
	}
}

func TestReviewM8RestartAfterConflictPreservesRequestedChannelID(t *testing.T) {
	t.Parallel()
	var seen []string
	var mu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/channel/heartbeat":
			channelhttp.WriteResponse(w, r, http.StatusUnauthorized, channelhttp.Response{Code: "common.unauthenticated"})
		case "/api/channel":
			var req struct {
				RequestedChannelID string `json:"requestedChannelID"`
			}
			if err := json.UnmarshalRead(r.Body, &req); err != nil {
				t.Errorf("decode register: %v", err)
			}
			mu.Lock()
			seen = append(seen, req.RequestedChannelID)
			mu.Unlock()
			channelhttp.WriteResponse(w, r, http.StatusConflict, channelhttp.Response{Code: "channel.id_conflict"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	stateDir := t.TempDir()
	seed, err := New(Config{MorningURL: server.URL, Key: "sk-test", Info: model.Info{ChannelType: "mock", AccountID: "demo"}, StateDir: stateDir})
	if err != nil {
		t.Fatal(err)
	}
	if err := seed.save(model.Registration{ChannelID: "ch_a3k9m2", HeartbeatIntervalSeconds: 30, HeartbeatTimeoutSeconds: 90}); err != nil {
		t.Fatal(err)
	}

	svc1, err := New(Config{MorningURL: server.URL, Key: "sk-test", Info: model.Info{ChannelType: "mock", AccountID: "demo"}, StateDir: stateDir})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc1.runConnection(t.Context()); err == nil {
		t.Fatal("expected 409 conflict error on first registration attempt")
	}

	svc2, err := New(Config{MorningURL: server.URL, Key: "sk-test", Info: model.Info{ChannelType: "mock", AccountID: "demo"}, StateDir: stateDir})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc2.runConnection(t.Context()); err == nil {
		t.Fatal("expected 409 conflict error on restarted registration attempt")
	}

	if err := svc2.Forget(); err != nil {
		t.Fatal(err)
	}
	svc3, err := New(Config{MorningURL: server.URL, Key: "sk-test", Info: model.Info{ChannelType: "mock", AccountID: "demo"}, StateDir: stateDir})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = svc3.runConnection(t.Context())

	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 3 || seen[0] != "ch_a3k9m2" || seen[1] != "ch_a3k9m2" || seen[2] != "" {
		t.Fatalf("captured requestedChannelIDs = %v, want [ch_a3k9m2 ch_a3k9m2 \"\"]", seen)
	}
}
