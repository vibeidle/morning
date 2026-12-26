package http

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/base/auth"
	baseconf "github.com/vibeidle/morning/internal/base/conf"
	base "github.com/vibeidle/morning/internal/base/model"
	basestorage "github.com/vibeidle/morning/internal/base/storage"
	"github.com/vibeidle/morning/internal/morning/model"
	channelservice "github.com/vibeidle/morning/internal/morning/service/channel"
	"github.com/vibeidle/morning/internal/morning/service/events"
	fileservice "github.com/vibeidle/morning/internal/morning/service/file"
	"github.com/vibeidle/morning/internal/testutil/accounttest"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
	sdk "github.com/vibeidle/morning/pkg/channel"
	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/xlog"
)

const localMessage = `{"id":"m1","sessionID":"s1","senderID":"alice","senderName":"Alice","type":"text","content":"hello local and remote","media":[],"mentions":[]}`

func localSource(t *testing.T, config sdk.Config) *sdk.Service {
	t.Helper()
	source, err := sdk.New(config)
	if err != nil {
		t.Fatal(err)
	}
	for name, handler := range map[string]sdk.Handler{
		"fixture.echo": func(_ context.Context, call *sdk.Call) error { return call.JSON(map[string]string{"text": "hello"}) },
		"fixture.emit": func(ctx context.Context, call *sdk.Call) error {
			if err := source.Report(ctx, "message.created", nil, jsontext.Value(localMessage)); err != nil {
				return err
			}
			return call.JSON(map[string]bool{"sent": true})
		},
	} {
		if err := source.Tool(channelmodel.ToolSpec{Name: name, ReadOnly: true, InputSchema: jsontext.Value(`{"type":"object"}`)}, handler); err != nil {
			t.Fatal(err)
		}
	}
	if err := source.Handle("message.list", func(_ context.Context, call *sdk.Call) error {
		return call.JSON(map[string]any{"items": []jsontext.Value{jsontext.Value(localMessage)}, "pagination": channelmodel.Pagination{}})
	}); err != nil {
		t.Fatal(err)
	}
	if err := source.Files(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "fixture.txt", time.Time{}, strings.NewReader("fixture bytes"))
	})); err != nil {
		t.Fatal(err)
	}
	return source
}

func localFixture(t *testing.T) (*channelservice.Service, *httptest.Server) {
	channels, server, _, _ := socketFixture(t)
	return channels, server
}

type registrationKey struct{}

func (registrationKey) ChannelAccess(_ context.Context, header string) (*auth.Principal, error) {
	if header != "Bearer binding" {
		return nil, errors.ErrUnauthenticated
	}
	return &auth.Principal{Kind: auth.APIKey, APIKeyID: "fixture-key", ChannelAccess: true}, nil
}

func socketFixture(t *testing.T, paths ...string) (*channelservice.Service, *httptest.Server, string, *Service) {
	t.Helper()
	hub, err := events.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = hub.Close() })
	store := channeltest.Store(t)
	channels, err := channelservice.New(8, channelservice.ToolConfig{Timeout: 5 * time.Second, TimeoutMax: time.Minute, RetentionDays: 7, RetentionCount: 1000}, store, registrationKey{}, hub)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := channels.Close(); err != nil {
			t.Error(err)
		}
	})
	logs, err := xlog.Open(xlog.LogConfig{Level: "disabled"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = logs.Close() })
	authentication, err := auth.New(baseconf.AuthConfig{CookieName: "local-test"}, "", auth.Verifiers{Bearer: func(context.Context, string) (*auth.Principal, error) {
		return &auth.Principal{Kind: auth.LocalAdmin, Subject: "operator"}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	objects, err := basestorage.NewService(baseconf.StorageConfig{Items: []baseconf.StorageItem{{ID: "disk", Type: "local", Config: map[string]any{"base_path": t.TempDir()}}}})
	if err != nil {
		t.Fatal(err)
	}
	jwt, err := auth.NewJWT(accounttest.JWT(t))
	if err != nil {
		t.Fatal(err)
	}
	files := fileservice.New(store, objects, nil, jwt, "")
	files.SetResolver(channels, "", time.Second)
	service, err := New(Deps{Config: baseconf.HTTPConfig{Addr: "127.0.0.1:0", ReadHeaderTimeoutSeconds: 5, ReadTimeoutSeconds: 30, WriteTimeoutSeconds: 30, IdleTimeoutSeconds: 60, ShutdownTimeoutSeconds: 5, MaxHeaderBytes: 1048576}, Logs: logs, Auth: authentication, Channels: channels, Events: hub, CallTimeout: 5 * time.Second, JWT: jwt, Files: files})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(service.Handler())
	t.Cleanup(server.Close)
	path := os.Getenv("MORNING_LOCAL_TEST_SOCKET")
	if len(paths) > 0 {
		path = paths[0]
	}
	if path == "" {
		dir, err := os.MkdirTemp("", "mch-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.RemoveAll(dir) })
		path = filepath.Join(dir, "channel.sock")
	}
	if err := service.ListenChannel(t.Context(), path); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := service.CloseChannel(); err != nil {
			t.Error(err)
		}
	})
	return channels, server, path, service
}

func localCommand(t *testing.T, account, mode, observer string) channelservice.LocalConfig {
	t.Helper()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	return channelservice.LocalConfig{Info: model.Channel{ChannelType: "fixture", AccountID: account}, Command: binary, Args: []string{"-test.run=^TestLocalProcessHelper$"}, Env: []string{"MORNING_LOCAL_TEST_MODE=" + mode, "MORNING_LOCAL_TEST_ACCOUNT=" + account, "MORNING_LOCAL_TEST_OBSERVER=" + observer, "HOME=" + home, "MORNING_HOME=" + home, "TMPDIR=" + home, "GORACE=atexit_sleep_ms=0"}, Backoff: 10 * time.Millisecond, Grace: time.Second, Stdout: os.Stderr, Stderr: os.Stderr}
}

func localRequest(t *testing.T, origin, method, path, body string, headers http.Header, status int) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, origin+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header = headers.Clone()
	if req.Header == nil {
		req.Header = make(http.Header)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != status {
		t.Fatalf("%s %s: status %d want %d body %s error %v", method, path, response.StatusCode, status, raw, err)
	}
	return raw
}

func waitLocal(t *testing.T, channels *channelservice.Service, id base.ChannelID, phase string) {
	t.Helper()
	deadline := time.NewTimer(4 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		got, failure := channels.LocalStatus(id)
		if got == phase {
			return
		}
		if phase == "failed" && got == "online" {
			t.Fatal("incompatible or crashing child was reported online")
		}
		select {
		case <-deadline.C:
			t.Fatalf("process phase %q (%s), want %q", got, failure, phase)
		case <-ticker.C:
		}
	}
}

func TestLocalAndRemoteChannelHTTP(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: real Channel processes")
	}
	t.Parallel()
	channels, server := localFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ready := make(chan localNotice, 4)
	observer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ready" {
			var n localNotice
			json.UnmarshalRead(r.Body, &n)
			ready <- n
		}
		w.WriteHeader(204)
	}))
	t.Cleanup(observer.Close)
	defer channels.Close()
	startExternal(t, server.URL, "remote", observer.URL)
	var remoteNotice localNotice
	select {
	case remoteNotice = <-ready:
	case <-time.After(5 * time.Second):
		t.Fatal("remote child not ready")
	}
	id, err := channels.StartLocal(ctx, localCommand(t, "local", "channel", observer.URL))
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-ready:
	case <-time.After(4 * time.Second):
		phase, failure := channels.LocalStatus(id)
		t.Fatal("child not ready", phase, failure)
	}
	waitOnline(t, channels, base.ChannelID(remoteNotice.ID))
	waitLocal(t, channels, id, "online")
	headers := http.Header{"Authorization": {"Bearer operator"}}
	var results, catalogs, calls [][]byte
	for _, channelID := range []string{remoteNotice.ID, string(id)} {
		root := "/api/v1/channels/" + channelID
		tools := localRequest(t, server.URL, "GET", root+"/tools", "", headers, 200)
		if !bytes.Contains(tools, []byte(`"name":"fixture.echo"`)) || !bytes.Contains(tools, []byte(`"name":"message.list"`)) {
			t.Fatal(string(tools))
		}
		catalog := jsontext.Value(bytes.ReplaceAll(tools, []byte(channelID), []byte("CHANNEL")))
		if err := catalog.Canonicalize(); err != nil {
			t.Fatal(err)
		}
		catalogs = append(catalogs, catalog)
		result := localRequest(t, server.URL, "POST", root+"/call", `{"name":"fixture.echo","arguments":{}}`, headers, 200)
		if !bytes.Contains(result, []byte(`"text":"hello"`)) {
			t.Fatal(string(result))
		}
		calls = append(calls, result)
		messages := localRequest(t, server.URL, "GET", root+"/sessions/s1/messages", "", headers, 200)
		if !bytes.Contains(messages, []byte(`"content":"hello local and remote"`)) {
			t.Fatal(string(messages))
		}
		results = append(results, bytes.ReplaceAll(messages, []byte(channelID), []byte("CHANNEL")))
		file := localRequest(t, server.URL, "GET", "/files/"+routingFile, "", nil, 200)
		if string(file) != "fixture bytes" {
			t.Fatal(string(file))
		}
		ws, _, err := websocket.Dial(t.Context(), server.URL+"/api/v1/events?channelID="+channelID, &websocket.DialOptions{HTTPHeader: headers})
		if err != nil {
			t.Fatal(err)
		}
		localRequest(t, server.URL, "POST", root+"/call", `{"name":"fixture.emit","arguments":{}}`, headers, 200)
		eventCtx, stop := context.WithTimeout(t.Context(), 5*time.Second)
		_, raw, err := ws.Read(eventCtx)
		stop()
		_ = ws.CloseNow()
		if err != nil {
			t.Fatal(err)
		}
		var event events.CloudEvent
		if err := json.Unmarshal(raw, &event); err != nil {
			t.Fatal(err)
		}
		if event.Type != "message.created" || event.Source != "/channels/"+channelID || !bytes.Equal(event.Data, jsontext.Value(localMessage)) {
			t.Fatalf("event %s", raw)
		}
	}
	if !bytes.Equal(catalogs[0], catalogs[1]) || !bytes.Equal(calls[0], calls[1]) {
		t.Fatalf("different catalogs or calls: catalogs=%s / %s calls=%s / %s", catalogs[0], catalogs[1], calls[0], calls[1])
	}
	if !bytes.Equal(results[0], results[1]) {
		t.Fatalf("different message responses: %s / %s", results[0], results[1])
	}
}

type localNotice struct {
	PID      int    `json:"pid"`
	Endpoint string `json:"endpoint"`
	ID       string `json:"id"`
	Account  string `json:"account"`
}

func waitOnline(t *testing.T, channels *channelservice.Service, id base.ChannelID) {
	t.Helper()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for !channels.IsOnline(id) {
		select {
		case <-deadline.C:
			t.Fatal("Channel did not go online", id)
		case <-ticker.C:
		}
	}
}

func startExternal(t *testing.T, address, account, observer string) localNotice {
	t.Helper()
	config := localCommand(t, account, "external", observer)
	command := exec.Command(config.Command, config.Args...)
	command.Env = append(os.Environ(), config.Env...)
	command.Env = append(command.Env, "MORNING_CHANNEL_ADDRESS="+address, "MORNING_CHANNEL_SUPERVISED=0")
	command.Stdout, command.Stderr = os.Stderr, os.Stderr
	stdin, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- command.Wait() }()
	t.Cleanup(func() {
		stdin.Close()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			command.Process.Kill()
			<-done
		}
	})
	return localNotice{PID: command.Process.Pid, ID: account}
}

// TestLocalProcessHelper reexecutes this test binary as the actual Channel or its
// supervising morning process. No helper reads history or a real data directory.
func TestLocalProcessHelper(t *testing.T) {
	mode := os.Getenv("MORNING_LOCAL_TEST_MODE")
	if mode == "" {
		t.Parallel()
		return
	}
	observer := os.Getenv("MORNING_LOCAL_TEST_OBSERVER")
	notice := func(path string, value any) {
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		localRequest(t, observer, "POST", path, string(raw), nil, 204)
	}
	if mode == "parent" {
		channels, server := localFixture(t)
		id, err := channels.StartLocal(t.Context(), localCommand(t, "owned", "channel", observer))
		if err != nil {
			t.Fatal(err)
		}
		waitLocal(t, channels, id, "online")
		notice("/parent", localNotice{PID: os.Getpid(), Endpoint: server.URL, ID: string(id)})
		_, _ = io.Copy(io.Discard, os.Stdin)
		if err := channels.Close(); err != nil {
			t.Fatal(err)
		}
		return
	}
	if mode == "crash" {
		notice("/crash", localNotice{PID: os.Getpid()})
		os.Exit(7)
	}
	address := os.Getenv("MORNING_CHANNEL_ADDRESS")
	if address == "" {
		t.Fatal("missing morning address")
	}
	if mode == "diagnostic" || mode == "already-running" {
		if mode == "already-running" {
			notice("/crash", localNotice{PID: os.Getpid()})
			fmt.Fprintln(os.Stderr, `{"code":"example.already_running","message":"Another instance is running."}`)
			os.Exit(7)
		}
		fmt.Fprintln(os.Stderr, "plain stderr")
		fmt.Fprintln(os.Stderr, `{"code":7,"message":"malformed"}`)
		fmt.Fprintln(os.Stderr, `{"code":"example.failed","message":"Example failure."}`)
		fmt.Fprintln(os.Stderr, "last plain stderr")
		os.Exit(7)
	}
	account, kind := os.Getenv("MORNING_LOCAL_TEST_ACCOUNT"), "fixture"
	if os.Getenv("MORNING_CHANNEL_SUPERVISED") == "1" {
		account, kind = os.Getenv("MORNING_CHANNEL_ACCOUNT_ID"), os.Getenv("MORNING_CHANNEL_TYPE")
	}
	if mode == "wrong-identity" {
		account += "-wrong"
	}
	key := ""
	if strings.HasPrefix(address, "http") {
		key = "binding"
	}
	source := localSource(t, sdk.Config{MorningURL: address, Key: key, Info: channelmodel.Info{ChannelType: kind, AccountID: account}})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if mode == "external" {
		go func() { io.Copy(io.Discard, os.Stdin); cancel() }()
	}
	ready := make(chan struct{})
	go func() {
		defer close(ready)
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		online := false
		for {
			now := source.State().Phase == sdk.PhaseOnline
			if now && !online {
				notice("/ready", localNotice{PID: os.Getpid(), Endpoint: address, ID: source.ChannelID(), Account: account})
				if mode == "wrong-identity" {
					cancel()
					return
				}
			}
			online = now
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	err := source.Run(ctx)
	cancel()
	<-ready
	if err != nil && os.Getenv("MORNING_CHANNEL_SUPERVISED") != "1" {
		t.Fatal(err)
	}
	notice("/exited", localNotice{PID: os.Getpid(), Account: account})
}

func TestSocketAdministratorAndChannelAuthentication(t *testing.T) {
	t.Parallel()
	_, server, path, _ := socketFixture(t)
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", path)
	}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: time.Second}
	request := func(method, path, body string, want int) []byte {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, "http://socket"+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		response, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		raw, err := io.ReadAll(response.Body)
		if err != nil || response.StatusCode != want {
			t.Fatalf("%s %s: %d want %d: %s %v", method, path, response.StatusCode, want, raw, err)
		}
		return raw
	}
	localRequest(t, server.URL, "GET", "/api/v1/channels", "", http.Header{"Authorization": {"Bearer operator"}}, 200)
	request("GET", "/api/v1/channels", "", 200)

	body := `{"protocolVersion":1,"finger":"fixture","channelType":"fixture","accountID":"socket"}`
	raw := request("POST", "/api/channel", body, 200)
	var registration struct {
		Data channelmodel.Registration `json:"data"`
	}
	if err := json.Unmarshal(raw, &registration); err != nil {
		t.Fatal(err)
	}
	if registration.Data.ChannelID == "" {
		t.Fatal("socket registration missing Channel ID")
	}
	request("POST", "/api/channel/heartbeat", `{}`, 400)
	request("POST", "/api/channel/fixture-missing", `{}`, 404)
	localRequest(t, server.URL, "POST", "/api/channel", body, nil, 401)
	localRequest(t, server.URL, "POST", "/api/channel", strings.ReplaceAll(body, "socket", "http"), http.Header{"Authorization": {"Bearer binding"}}, 200)
	request("POST", "/api/channel", strings.ReplaceAll(body, `"protocolVersion":1`, `"protocolVersion":99`), 400)
	reserved := strings.ReplaceAll(body, `"channelType":"fixture"`, `"channelType":"morning"`)
	request("POST", "/api/channel", reserved, 403)
	localRequest(t, server.URL, "POST", "/api/channel", reserved, http.Header{"Authorization": {"Bearer binding"}}, 403)
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0666 {
		t.Fatalf("socket mode %v %v", info, err)
	}
}

func TestLocalCrashBackoffAndManualRecovery(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: real Channel processes")
	}
	t.Parallel()
	channels, server := localFixture(t)
	crashes := make(chan time.Time, 8)
	ready := make(chan struct{}, 1)
	observer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/crash":
			crashes <- time.Now()
		case "/ready":
			ready <- struct{}{}
		}
		w.WriteHeader(204)
	}))
	t.Cleanup(observer.Close)
	defer channels.Close()
	config := localCommand(t, "crashing", "crash", observer.URL)
	id, err := channels.StartLocal(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	var last time.Time
	for i := range 5 {
		select {
		case at := <-crashes:
			if i > 0 && at.Sub(last) < config.Backoff*time.Duration(1<<(i-1)) {
				t.Fatalf("restart %d had no required backoff: %s", i, at.Sub(last))
			}
			last = at
		case <-time.After(4 * time.Second):
			t.Fatal("child did not crash")
		}
	}
	waitLocal(t, channels, id, "failed")
	raw := localRequest(t, server.URL, "GET", "/api/v1/channels/"+string(id), "", http.Header{"Authorization": {"Bearer operator"}}, 200)
	if !bytes.Contains(raw, []byte(`"processState":"failed"`)) || !bytes.Contains(raw, []byte(`"online":false`)) || !bytes.Contains(raw, []byte("Local Channel exited unexpectedly.")) {
		t.Fatal(string(raw))
	}
	config = localCommand(t, "crashing", "channel", observer.URL)
	recovered, err := channels.StartLocal(t.Context(), config)
	if err != nil || recovered != id {
		t.Fatal(recovered, id, err)
	}
	select {
	case <-ready:
	case <-time.After(4 * time.Second):
		t.Fatal("manual start did not recover")
	}
	waitLocal(t, channels, id, "online")
	if !channels.IsOnline(id) {
		t.Fatal("recovered child is offline")
	}
}

func TestSelfManagedSocketReconnect(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: real Channel processes")
	}
	t.Parallel()
	channels, server, path, service := socketFixture(t)
	ready := make(chan localNotice, 8)
	exited := make(chan localNotice, 1)
	observer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var n localNotice
		if err := json.UnmarshalRead(r.Body, &n); err != nil {
			t.Error(err)
		}
		switch r.URL.Path {
		case "/ready":
			ready <- n
		case "/exited":
			exited <- n
		}
		w.WriteHeader(204)
	}))
	t.Cleanup(observer.Close)
	process := startExternal(t, "unix://"+path, "self", observer.URL)
	next := func() localNotice {
		t.Helper()
		select {
		case n := <-ready:
			return n
		case n := <-exited:
			t.Fatalf("self-managed process exited on disconnect: %+v", n)
		case <-time.After(2 * time.Second):
			t.Fatal("self-managed process did not reconnect")
		}
		return localNotice{}
	}
	first := next()
	waitOnline(t, channels, base.ChannelID(first.ID))
	if first.PID != process.PID {
		t.Fatal("wrong process")
	}
	raw := localRequest(t, server.URL, "GET", "/api/v1/channels/"+first.ID, "", http.Header{"Authorization": {"Bearer operator"}}, 200)
	if bytes.Contains(raw, []byte("processState")) {
		t.Fatalf("self-managed process was supervised: %s", raw)
	}
	localRequest(t, server.URL, "POST", "/api/v1/channels/"+first.ID+"/call", `{"name":"fixture.echo","arguments":{}}`, http.Header{"Authorization": {"Bearer operator"}}, 200)
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", path)
	}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: time.Second}
	req, err := http.NewRequestWithContext(t.Context(), "POST", "http://socket/api/channel", strings.NewReader(`{"protocolVersion":1,"finger":"other","channelType":"fixture","accountID":"self"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	response, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, response.Body)
	response.Body.Close()
	if response.StatusCode != 409 {
		t.Fatalf("duplicate identity got %d", response.StatusCode)
	}
	if !channels.IsOnline(base.ChannelID(first.ID)) {
		t.Fatal("duplicate displaced online Channel")
	}
	if err := service.CloseChannel(); err != nil {
		t.Fatal(err)
	}
	if err := channels.Close(); err != nil {
		t.Fatal(err)
	}
	restarted, _, _, _ := socketFixture(t, path)
	second := next()
	waitOnline(t, restarted, base.ChannelID(second.ID))
	if second.PID != first.PID {
		t.Fatalf("reconnect used another process: %d -> %d", first.PID, second.PID)
	}
}

func TestLocalStderrDiagnostic(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: real Channel processes")
	}
	t.Parallel()
	channels, server := localFixture(t)
	var log bytes.Buffer
	logger := zerolog.New(&log)
	config := localCommand(t, "diagnostic", "diagnostic", "")
	config.Backoff = time.Hour
	config.Stderr = nil
	id, err := channels.StartLocal(logger.WithContext(t.Context()), config)
	if err != nil {
		t.Fatal(err)
	}
	waitLocal(t, channels, id, "restarting")
	raw := localRequest(t, server.URL, "GET", "/api/v1/channels/"+string(id), "", http.Header{"Authorization": {"Bearer operator"}}, 200)
	if !bytes.Contains(raw, []byte(`"processError":"example.failed: Example failure."`)) || bytes.Contains(raw, []byte("malformed")) || bytes.Contains(raw, []byte("plain stderr")) {
		t.Fatalf("unsafe or missing diagnostic: %s", raw)
	}
	for _, text := range []string{"plain stderr", `{"code":7,"message":"malformed"}`, `{"code":"example.failed","message":"Example failure."}`, "last plain stderr"} {
		found := false
		for line := range strings.SplitSeq(strings.TrimSpace(log.String()), "\n") {
			var event struct {
				Message string `json:"message"`
			}
			if err := json.Unmarshal([]byte(line), &event); err != nil {
				t.Fatal(err)
			}
			if event.Message == "Channel "+string(id)+": "+text {
				found = true
			}
		}
		if !found {
			t.Fatalf("missing prefixed stderr %q: %s", text, log.String())
		}
	}
}
