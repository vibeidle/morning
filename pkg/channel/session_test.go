package channel

import (
	json "encoding/json/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	channelhttp "github.com/vibeidle/morning/pkg/channel/http"
	"github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/id"
	"github.com/vibeidle/morning/pkg/tunnel"
)

type sessionRequest struct {
	path, token, finger string
}

// sessionTarget observes registration and restored authorization over real HTTP or Unix tunnels.
// A short temporary directory keeps the socket path within the macOS limit.
func sessionTarget(t *testing.T, socket bool) (string, <-chan sessionRequest) {
	t.Helper()
	requests := make(chan sessionRequest, 8)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		request := sessionRequest{path: r.URL.Path, token: r.Header.Get("Authorization"), finger: r.Header.Get("X-Finger")}
		switch r.URL.Path {
		case "/api/channel":
			var input model.RegisterReq
			if err := json.UnmarshalRead(r.Body, &input); err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			request.finger = input.Finger
			requests <- request
			channelhttp.Write(w, r, model.Registration{ChannelID: id.NewTypeID("ch"), HeartbeatIntervalSeconds: 30, HeartbeatTimeoutSeconds: 90}, nil)
		case "/api/channel/heartbeat":
			requests <- request
			channelhttp.Write(w, r, model.HeartbeatResponse{Alive: true}, nil)
		case "/api/channel/tunnel":
			requests <- request
			session, err := tunnel.Upgrade(w, r)
			if err != nil {
				t.Error(err)
				return
			}
			defer session.Close()
			<-session.Done()
		default:
			http.NotFound(w, r)
		}
	}))
	target := ""
	if socket {
		dir, err := os.MkdirTemp("", "session-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := os.RemoveAll(dir); err != nil {
				t.Error(err)
			}
		})
		path := filepath.Join(dir, "channel.sock")
		listener, err := net.Listen("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		server.Listener.Close()
		server.Listener = listener
		target = "unix://" + path
	}
	server.Start()
	t.Cleanup(server.Close)
	if !socket {
		target = server.URL
	}
	return target, requests
}

func runSession(t *testing.T, config Config, requests <-chan sessionRequest, previous sessionRequest) (*Service, sessionRequest) {
	t.Helper()
	service, err := New(config)
	if err != nil {
		t.Fatal(err)
	}
	runSavedSession(t, service)
	first := readSessionRequest(t, requests)
	second := readSessionRequest(t, requests)
	wantKey := ""
	if !strings.HasPrefix(config.MorningURL, "unix://") && config.Key != "" {
		wantKey = "Bearer " + config.Key
	}
	if previous.finger == "" {
		if first.path != "/api/channel" || first.token != wantKey || first.finger == "" {
			t.Fatalf("registration = %+v", first)
		}
		previous = first
	} else if first.path != "/api/channel/heartbeat" || first.token != wantKey || first.finger != previous.finger {
		t.Fatalf("resume = %+v, want token/finger %+v", first, previous)
	}
	if second.path != "/api/channel/tunnel" || second.token != wantKey || second.finger != previous.finger {
		t.Fatalf("tunnel = %+v, want token/finger %+v", second, previous)
	}
	select {
	case extra := <-requests:
		t.Fatalf("unexpected request: %+v", extra)
	default:
	}
	return service, previous
}

func readSessionRequest(t *testing.T, requests <-chan sessionRequest) sessionRequest {
	t.Helper()
	select {
	case request := <-requests:
		return request
	default:
		t.Fatal("completed Run did not send the expected session request")
		return sessionRequest{}
	}
}

func runSavedSession(t *testing.T, service *Service) {
	t.Helper()
	cancel, done := startRun(t, service)
	defer func() {
		cancel()
		if err := waitRun(t, done); err != nil {
			t.Error(err)
		}
	}()
	waitPhase(t, service, PhaseOnline, false)
	if err := service.Forget(); !errors.Is(err, errors.ErrConflict) {
		t.Fatalf("Forget during Run = %v, want conflict", err)
	}
}

func TestSessionDirectoryTargetsAndForget(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("integration test: SDK over yamux")
	}
	dir := t.TempDir()
	httpTarget, httpRequests := sessionTarget(t, false)
	socketTarget, socketRequests := sessionTarget(t, true)
	httpConfig := Config{Key: "synthetic-api-key", MorningURL: httpTarget, StateDir: dir, Info: model.Info{ChannelType: "fixture", AccountID: "one"}}
	socketConfig := httpConfig
	socketConfig.MorningURL = socketTarget
	_, httpSession := runSession(t, httpConfig, httpRequests, sessionRequest{})
	_, socketSession := runSession(t, socketConfig, socketRequests, sessionRequest{})
	httpConfig.MorningURL += "/"
	httpService, _ := runSession(t, httpConfig, httpRequests, httpSession)
	runSession(t, socketConfig, socketRequests, socketSession)
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 2 {
		t.Fatalf("session directory = %v, %v", entries, err)
	}
	for _, entry := range entries {
		raw, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil || strings.Contains(string(raw), "sessionToken") || strings.Contains(string(raw), httpConfig.Key) {
			t.Fatalf("persisted credential: %s %v", raw, err)
		}
		if entry.IsDir() || !regexp.MustCompile(`^[a-f0-9]{64}\.json$`).MatchString(entry.Name()) {
			t.Fatalf("session is not a flat, fixed-length safe file: %s", entry.Name())
		}
	}
	if err := httpService.Forget(); err != nil {
		t.Fatal(err)
	}
	if err := httpService.Forget(); err != nil {
		t.Fatalf("repeated Forget: %v", err)
	}
	if httpService.ChannelID() != "" {
		t.Fatal("Forget retained in-memory registration")
	}
	entries, err = os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("Forget did not remove exactly one file: %v, %v", entries, err)
	}
	runSession(t, socketConfig, socketRequests, socketSession)
	fresh, err := New(httpConfig)
	if err != nil || fresh.ChannelID() != "" {
		t.Fatalf("fresh service retained forgotten session: %v, %v", fresh, err)
	}
	runSavedSession(t, httpService)
	registration, connected := readSessionRequest(t, httpRequests), readSessionRequest(t, httpRequests)
	if registration.path != "/api/channel" || registration.finger != httpSession.finger || connected.path != "/api/channel/tunnel" || connected.token != registration.token {
		t.Fatalf("Run after Forget did not use a fresh registration: %+v, %+v", registration, connected)
	}
	runSession(t, httpConfig, httpRequests, registration)
}

func TestSessionDirectoryIdentities(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("integration test: SDK over yamux")
	}
	target, requests := sessionTarget(t, false)
	for range 2 {
		dir := t.TempDir()
		identities := []model.Info{{ChannelType: "fixture", AccountID: "one"}, {ChannelType: "fixture", AccountID: "two"}, {ChannelType: "other", AccountID: "one"}}
		sessions := make([]sessionRequest, len(identities))
		for i, info := range identities {
			_, sessions[i] = runSession(t, Config{Key: "synthetic-api-key", MorningURL: target, StateDir: dir, Info: info}, requests, sessionRequest{})
		}
		for i, info := range identities {
			runSession(t, Config{Key: "synthetic-api-key", MorningURL: target, StateDir: dir, Info: info}, requests, sessions[i])
		}
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) != len(identities) {
			t.Fatalf("identities overwrote sessions: %v, %v", entries, err)
		}
	}
}

func TestSessionRestoreSafety(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"wide mode", "existing mode", "symlink", "directory", "invalid JSON", "wrong target", "wrong type", "wrong account", "wrong finger"} {
		t.Run(kind, func(t *testing.T) {
			config := Config{MorningURL: "http://localhost:8080", StateDir: t.TempDir(), Info: model.Info{ChannelType: "fixture", AccountID: "one"}, Finger: "stable"}
			service, err := New(config)
			if err != nil {
				t.Fatal(err)
			}
			path := service.sessionFile()
			raw := `{"morningURL":"http://localhost:8080","channelType":"fixture","accountID":"one","finger":"stable","registration":{"channelID":"ch_0000000000e008000000000001","heartbeatIntervalSeconds":30,"heartbeatTimeoutSeconds":90}}`
			mode := os.FileMode(0o644)
			switch kind {
			case "existing mode":
				mode = 0o600
			case "wrong target":
				raw = strings.Replace(raw, "8080", "8081", 1)
			case "wrong type":
				raw = strings.Replace(raw, "fixture", "other", 1)
			case "wrong account":
				raw = strings.Replace(raw, "one", "other", 1)
			case "wrong finger":
				raw = strings.Replace(raw, "stable", "other", 1)
			case "invalid JSON":
				raw = "{"
			}
			switch kind {
			case "symlink":
				target := filepath.Join(t.TempDir(), "session.json")
				if err := os.WriteFile(target, []byte(raw), mode); err != nil {
					t.Fatal(err)
				}
				err = os.Symlink(target, path)
			case "directory":
				err = os.Mkdir(path, 0o755)
			default:
				err = os.WriteFile(path, []byte(raw), mode)
			}
			if err != nil {
				t.Fatal(err)
			}
			before, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			restored, err := New(config)
			if slices.Contains([]string{"symlink", "directory", "invalid JSON"}, kind) {
				if err == nil {
					t.Fatal("accepted unsafe or corrupt session")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			want := "ch_0000000000e008000000000001"
			if strings.HasPrefix(kind, "wrong ") {
				want = ""
			}
			if restored.ChannelID() != want {
				t.Fatalf("restored ChannelID = %q, want %q", restored.ChannelID(), want)
			}
			info, err := os.Stat(path)
			if err != nil || info.Mode().Perm() != before.Mode().Perm() {
				t.Fatalf("file permissions changed: %v, %v", info, err)
			}
			current, err := os.ReadFile(path)
			if err != nil || string(current) != raw {
				t.Fatalf("restore changed file: %s, %v", current, err)
			}
		})
	}
}

func TestForgetFailurePreservesSession(t *testing.T) {
	t.Parallel()
	service, err := New(Config{MorningURL: "http://localhost:8080", StateDir: t.TempDir(), Info: model.Info{ChannelType: "fixture", AccountID: "one"}})
	if err != nil {
		t.Fatal(err)
	}
	reg := model.Registration{ChannelID: "ch_0000000000e008000000000001", HeartbeatIntervalSeconds: 30, HeartbeatTimeoutSeconds: 90}
	if err := service.save(reg); err != nil {
		t.Fatal(err)
	}
	path := service.sessionFile()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "block-removal"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := service.Forget(); err == nil || service.ChannelID() != "ch_0000000000e008000000000001" {
		t.Fatalf("failed Forget lost registration: %v, %q", err, service.ChannelID())
	}
}

func TestSessionWithoutDirectory(t *testing.T) {
	t.Parallel()
	config := Config{MorningURL: "http://localhost:8080", Info: model.Info{ChannelType: "fixture", AccountID: "one"}}
	service, err := New(config)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.save(model.Registration{ChannelID: "ch_0000000000e008000000000001"}); err != nil {
		t.Fatal(err)
	}
	restarted, err := New(config)
	if err != nil || restarted.ChannelID() != "" {
		t.Fatalf("in-memory session persisted: %v, %v", restarted, err)
	}
	if err := service.Forget(); err != nil || service.ChannelID() != "" {
		t.Fatalf("Forget in-memory session: %v, %q", err, service.ChannelID())
	}
}
