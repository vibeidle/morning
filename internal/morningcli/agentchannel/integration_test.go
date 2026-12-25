package agentchannel

import (
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/morning"
	"github.com/vibeidle/morning/internal/morning/conf"
	"github.com/vibeidle/morning/internal/morningcli/provider"
	"github.com/vibeidle/morning/internal/morningcli/query"
	"github.com/vibeidle/morning/internal/morningcli/query/querytest"
	"github.com/vibeidle/morning/internal/morningcli/store"
	"github.com/vibeidle/morning/internal/testutil"
	"github.com/vibeidle/morning/internal/testutil/accounttest"
	"github.com/vibeidle/morning/pkg/channel"
	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/confm"
	"github.com/vibeidle/morning/pkg/xlog"
)

const testAdminKey = "test-admin-key"

// recordedEvent is the Channel event envelope received by a webhook.
type recordedEvent struct {
	Type string `json:"type"`
	Data struct {
		ID      string `json:"id"`
		Content string `json:"content"`
	} `json:"data"`
}

// MessageID returns the message ID in event data, or empty for other events.
func (e recordedEvent) MessageID() string { return e.Data.ID }

// startMorning starts a complete morning server and returns its public origin.
// Cleanup closes idle http.DefaultClient connections first so they cannot delay graceful shutdown.
func startMorning(t *testing.T) string {
	t.Helper()
	if testing.Short() {
		t.Skip("integration test: database")
	}
	home := t.TempDir()
	t.Setenv("MORNING_HOME", home)
	cfg, err := confm.Load[conf.Config]()
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	accounttest.Configure(t, cfg)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	cfg.HTTP.Addr = listener.Addr().String()
	_ = listener.Close()
	cfg.Log = xlog.LogConfig{Level: "disabled"}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- morning.Run(ctx, *cfg) }()
	t.Cleanup(func() {
		http.DefaultClient.CloseIdleConnections()
		cancel()
		if err := <-done; err != nil {
			t.Errorf("morning run: %v", err)
		}
	})
	origin := "http://" + cfg.HTTP.Addr
	waitFor(t, 10*time.Second, "morning health", func() bool {
		response, err := http.Get(origin + "/health")
		if err != nil {
			return false
		}
		response.Body.Close()
		return response.StatusCode == http.StatusOK
	})
	status, raw := apiDo(t, origin, bearer(testAdminKey), "POST", "/api/v1/apikeys", `{"name":"collector","allChannels":true,"allChannelsReadOnly":true,"channelAccess":true}`)
	var key struct {
		ID string `json:"id"`
	}
	if status != 201 || json.Unmarshal(raw, &key) != nil {
		t.Fatalf("create collector key: %d %s", status, raw)
	}
	status, raw = apiDo(t, origin, bearer(testAdminKey), "PUT", "/api/v1/apikeys/"+key.ID+"/key", `{"key":"api-key"}`)
	if status != 200 {
		t.Fatalf("set collector key: %d %s", status, raw)
	}
	status, _ = apiDo(t, origin, bearer("api-key"), "GET", "/api/v1/channels", "")
	if status != 200 {
		t.Fatalf("collector API access: %d", status)
	}
	return origin
}

// apiDo sends one business API request and returns its status and raw data.
func apiDo(t *testing.T, origin string, headers http.Header, method, path, body string) (int, jsontext.Value) {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), method, origin+path, strings.NewReader(body))
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	for name, values := range headers {
		for _, value := range values {
			request.Header.Add(name, value)
		}
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var envelope struct {
		Code *string        `json:"code"`
		Data jsontext.Value `json:"data"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil || envelope.Code == nil {
		t.Fatalf("invalid envelope %s %s: %s", method, path, raw)
	}
	return response.StatusCode, envelope.Data
}

func bearer(key string) http.Header { return http.Header{"Authorization": {"Bearer " + key}} }

// operatorKey returns the synthetic administrator credential configured by the fixture.
func operatorKey(t *testing.T, origin string) string { t.Helper(); return testAdminKey }

// channelID reads the morning resource ID of the only claude-code Channel.
// List success and record presence are synchronous results: a non-200 response or no matching Channel means
// this run is invalid and must fail immediately. Only online is asynchronous: after the tunnel handshake,
// morning must discover tools, persist information, and finish readiness work before marking the binding ready.
// Thus online in the list can briefly remain false after the SDK reports online. Wait only for the matching record's online value:
// the contract is the readiness marker, not simultaneous activation of both signals, so do not assert on the first snapshot.
func channelID(t *testing.T, origin, key string) string {
	t.Helper()
	const timeout = 10 * time.Second
	id := ""
	snapshot := ""
	ready := func() bool {
		status, data := apiDo(t, origin, bearer(key), http.MethodGet, "/api/v1/channels?limit=100", "")
		if status != http.StatusOK {
			t.Fatalf("list channels = %d (%s)", status, data)
		}
		var listed struct {
			Items []struct {
				ID        string `json:"id"`
				Type      string `json:"type"`
				AccountID string `json:"accountID"`
				Online    bool   `json:"online"`
			} `json:"items"`
		}
		if err := json.Unmarshal(data, &listed); err != nil {
			t.Fatalf("decode channels: %v", err)
		}
		snapshot = string(data)
		for _, item := range listed.Items {
			if item.Type != "claude-code" || item.AccountID != testScope {
				continue
			}
			id = item.ID
			return item.Online
		}
		t.Fatalf("claude-code channel not registered: %s", snapshot)
		return false
	}
	if waitUntil(timeout, ready) {
		return id
	}
	t.Fatalf("claude-code channel did not become online within %s: %s", timeout, snapshot)
	return ""
}

// waitFor waits for a condition with a deadline, returning only when it holds and failing the test on timeout.
func waitFor(t *testing.T, timeout time.Duration, what string, condition func() bool) {
	t.Helper()
	if !waitUntil(timeout, condition) {
		t.Fatalf("%s did not become true within %s", what, timeout)
	}
}

// waitUntil polls until the condition holds or timeout elapses, leaving the failure message to the caller:
// the same deadline can wait for downstream readiness and include the last observed state on failure.
func waitUntil(timeout time.Duration, condition func() bool) bool {
	deadline := time.Now().Add(timeout)
	for {
		if condition() {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// openIndex opens the index and the read-only projection for a Channel scope under the given HOME.
func openIndex(t *testing.T, home string) (*store.Store, *query.Reader) {
	if testing.Short() {
		t.Skip("integration test: database or subprocess")
	}

	t.Helper()
	local, err := store.Open(context.Background(), home, testScope, zerolog.Nop(), store.Options{})
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	reader, err := query.Open(context.Background(), local, fixtureSources(local), nil, zerolog.Nop())
	if err != nil {
		_ = local.Close()
		t.Fatalf("query.Open: %v", err)
	}
	t.Cleanup(func() {
		_ = reader.Close()
		_ = local.Close()
	})
	return local, reader
}

// messagePayload creates message JSON conforming to the Channel contract.
func messagePayload(t *testing.T, message channelmodel.Message) jsontext.Value {
	t.Helper()
	raw, err := json.Marshal(message)
	if err != nil {
		t.Fatalf("marshal message: %v", err)
	}
	return raw
}

// TestChannelRegistrationToolsAndEvents verifies registration, online status, tools, reads, events, and conflicts in order.
// It runs serially because startMorning sets MORNING_HOME.
func TestChannelRegistrationToolsAndEvents(t *testing.T) {
	origin := startMorning(t)
	key := operatorKey(t, origin)

	cliHome := t.TempDir()
	local, reader := openIndex(t, cliHome)
	at := time.Now().UTC()
	seedMsg := channelmodel.Message{ID: "message-seed", SessionID: "session-alpha", SenderID: "user", Type: "text", Content: "seed", Time: at}
	if _, err := querytest.CommitFixtures(t.Context(), local, querytest.FixtureSession{
		Agent:    "claude",
		ID:       "session-alpha",
		Payload:  []byte(`{"agent":"claude","nativeSessionID":"native","title":"Demo","updatedAt":"2026-01-01T00:00:00Z"}`),
		Messages: []channelmodel.Message{seedMsg},
	}); err != nil {
		t.Fatalf("seed projection: %v", err)
	}

	service, err := New(Options{Agent: "claude", Home: cliHome, Server: origin, APIKey: "api-key", AccountID: testScope, Reader: reader})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if service.State().Phase != channel.PhaseOffline {
		t.Fatalf("initial phase = %s", service.State().Phase)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- service.Run(ctx) }()
	stopped := false
	stopService := func() {
		if stopped {
			return
		}
		stopped = true
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("service run: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("channel service did not stop")
		}
	}
	t.Cleanup(stopService)
	waitFor(t, 10*time.Second, "channel online", func() bool { return service.State().Phase == channel.PhaseOnline })

	stateDir := filepath.Join(cliHome, "connections")
	entries, err := os.ReadDir(stateDir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("session files = %v, %v", entries, err)
	}
	statePath := filepath.Join(stateDir, entries[0].Name())
	saved, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	stateInfo, err := os.Stat(statePath)
	if err != nil {
		t.Fatalf("state file: %v", err)
	}
	if stateInfo.Mode().Perm() != testutil.DefaultPermissions(0o644) {
		t.Fatalf("state file mode = %04o, want 0644", stateInfo.Mode().Perm())
	}
	dirInfo, err := os.Stat(stateDir)
	if err != nil || dirInfo.Mode().Perm() != testutil.DefaultPermissions(0o755) {
		t.Fatalf("connections dir = %v, %v", dirInfo, err)
	}

	id := channelID(t, origin, key)

	status, data := apiDo(t, origin, bearer(key), http.MethodGet, "/api/v1/channels/"+id+"/tools", "")
	if status != http.StatusOK {
		t.Fatalf("tools = %d (%s)", status, data)
	}
	var tools struct {
		Online bool `json:"online"`
		Items  []struct {
			Name string `json:"name"`
		} `json:"items"`
	}
	if err := json.Unmarshal(data, &tools); err != nil || !tools.Online {
		t.Fatalf("tools = %s (%v)", data, err)
	}
	names := make([]string, 0, len(tools.Items))
	for _, item := range tools.Items {
		names = append(names, item.Name)
	}
	if len(names) != 10 ||
		!strings.Contains(strings.Join(names, ","), "session.list") ||
		!strings.Contains(strings.Join(names, ","), "message.estimate") ||
		!strings.Contains(strings.Join(names, ","), "message.search") {
		t.Fatalf("tool names = %v", names)
	}

	status, data = apiDo(t, origin, bearer(key), http.MethodGet, "/api/v1/channels/"+id+"/sessions?limit=10", "")
	if status != http.StatusOK {
		t.Fatalf("sessions = %d (%s)", status, data)
	}
	var sessions struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	if err := json.Unmarshal(data, &sessions); err != nil || len(sessions.Items) != 1 || sessions.Items[0].ID != "session-alpha" {
		t.Fatalf("sessions = %s (%v)", data, err)
	}
	status, data = apiDo(t, origin, bearer(key), http.MethodGet, "/api/v1/channels/"+id+"/sessions/session-alpha/messages?limit=10", "")
	if status != http.StatusOK {
		t.Fatalf("messages = %d (%s)", status, data)
	}
	var messages struct {
		Items []struct {
			ID      string `json:"id"`
			Content string `json:"content"`
		} `json:"items"`
	}
	if err := json.Unmarshal(data, &messages); err != nil || len(messages.Items) != 1 || messages.Items[0].ID != "message-seed" {
		t.Fatalf("messages = %s (%v)", data, err)
	}

	// The webhook directly observes events, subscribing only to message.created/updated.
	var eventsMu sync.Mutex
	var events []recordedEvent
	receiver := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		raw, err := io.ReadAll(request.Body)
		if err == nil {
			var recorded recordedEvent
			if json.Unmarshal(raw, &recorded) == nil {
				eventsMu.Lock()
				events = append(events, recorded)
				eventsMu.Unlock()
			}
		}
		writer.WriteHeader(http.StatusOK)
	}))
	defer receiver.Close()
	payload, _ := json.Marshal(map[string]any{"url": receiver.URL, "events": []string{"message.created", "message.updated"}})
	status, data = apiDo(t, origin, bearer(key), http.MethodPost, "/api/v1/webhooks", string(payload))
	if status != http.StatusOK {
		t.Fatalf("create webhook = %d (%s)", status, data)
	}
	recorded := func(eventType, messageID string) (recordedEvent, bool) {
		eventsMu.Lock()
		defer eventsMu.Unlock()
		for _, event := range events {
			if event.Type == eventType && event.MessageID() == messageID {
				return event, true
			}
		}
		return recordedEvent{}, false
	}

	online := func() bool { return service.State().Phase == channel.PhaseOnline }
	onlineAt := func() time.Time { return service.State().ChangedAt }
	sink := provider.NewSink(local, zerolog.Nop(), online, onlineAt, NewPublisher(service))
	msgsByID := map[string]channelmodel.Message{seedMsg.ID: seedMsg}
	order := []string{seedMsg.ID}
	apply := func(message channelmodel.Message) {
		t.Helper()
		token, err := sink.BeginPass(t.Context(), "claude")
		if err != nil {
			t.Fatalf("BeginPass: %v", err)
		}
		if _, exists := msgsByID[message.ID]; !exists {
			order = append(order, message.ID)
		}
		msgsByID[message.ID] = message
		all := make([]channelmodel.Message, 0, len(order))
		for _, id := range order {
			all = append(all, msgsByID[id])
		}
		diffs, err := querytest.CommitFixtures(t.Context(), local, querytest.FixtureSession{
			Agent:    "claude",
			ID:       message.SessionID,
			Payload:  []byte(`{"agent":"claude","nativeSessionID":"native","title":"Demo","updatedAt":"2026-01-01T00:00:00Z"}`),
			Messages: all,
		})
		if err != nil {
			t.Fatalf("CommitFixtures: %v", err)
		}
		sink.Emit(t.Context(), "claude", diffs)
		if err := sink.CompletePass(t.Context(), "claude", token, true); err != nil {
			t.Fatalf("CompletePass: %v", err)
		}
	}

	apply(channelmodel.Message{ID: "message-seed", SessionID: "session-alpha", SenderID: "user", Type: "text", Content: "seed", Time: at})
	createdAt := time.Now().UTC()
	apply(channelmodel.Message{ID: "message-realtime", SessionID: "session-alpha", SenderID: "assistant", Type: "text", Content: "first", Time: createdAt})
	waitFor(t, 10*time.Second, "message.created event", func() bool {
		event, found := recorded("message.created", "message-realtime")
		return found && event.Data.Content == "first"
	})
	updatedAt := createdAt.Add(time.Second)
	apply(channelmodel.Message{ID: "message-realtime", SessionID: "session-alpha", SenderID: "assistant", Type: "text", Content: "second", Time: updatedAt})
	waitFor(t, 10*time.Second, "message.updated event", func() bool {
		event, found := recorded("message.updated", "message-realtime")
		return found && event.Data.Content == "second"
	})
	if _, found := recorded("message.created", "message-seed"); found {
		t.Fatal("first scan published message.created")
	}

	otherHome := t.TempDir()
	second, err := channel.New(channel.Config{
		MorningURL: origin, Key: "api-key",
		Info:     channelmodel.Info{ChannelType: "claude-code", AccountID: testScope, DisplayName: "duplicate", SelfID: provider.UserSenderID(testScope)},
		StateDir: filepath.Join(otherHome, "connections"),
	})
	if err != nil {
		t.Fatalf("second channel: %v", err)
	}
	secondCtx, stopSecond := context.WithCancel(context.Background())
	secondDone := make(chan error, 1)
	go func() { secondDone <- second.Run(secondCtx) }()
	waitFor(t, 10*time.Second, "conflict", func() bool { return second.State().Phase == channel.PhaseConflict })
	stopSecond()
	if err := <-secondDone; err != nil {
		t.Fatalf("second run: %v", err)
	}

	stopService()
	apply(channelmodel.Message{ID: "message-offline", SessionID: "session-alpha", SenderID: "assistant", Type: "text", Content: "offline", Time: time.Now().UTC()})
	if _, found := recorded("message.created", "message-offline"); found {
		t.Fatal("offline message was published")
	}

	restarted, err := New(Options{Agent: "claude", Home: cliHome, Server: origin, APIKey: "api-key", AccountID: testScope, Reader: reader})
	if err != nil || restarted.ChannelID() != id {
		t.Fatalf("restore channel: %v, %v", restarted, err)
	}
	restartCtx, stopRestart := context.WithCancel(t.Context())
	restartDone := make(chan error, 1)
	go func() { restartDone <- restarted.Run(restartCtx) }()
	t.Cleanup(func() {
		stopRestart()
		if err := <-restartDone; err != nil {
			t.Errorf("restarted channel: %v", err)
		}
	})
	waitFor(t, 5*time.Second, "restored channel online", func() bool { return restarted.State().Phase == channel.PhaseOnline })
	current, err := os.ReadFile(statePath)
	if err != nil || string(current) != string(saved) {
		t.Fatalf("restart changed saved session: %v", err)
	}
}
