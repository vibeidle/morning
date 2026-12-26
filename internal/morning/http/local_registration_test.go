package http

import (
	"context"
	json "encoding/json/v2"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
)

func TestReviewPendingChildHelper(t *testing.T) {
	if os.Getenv("MORNING_LOCAL_TEST_MODE") != "pending-review" {
		return
	}
	path := strings.TrimPrefix(os.Getenv("MORNING_CHANNEL_ADDRESS"), "unix://")
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", path)
	}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: time.Second}
	body := `{"protocolVersion":1,"finger":"old-pending","channelType":"fixture","accountID":"pending"}`
	response, err := client.Post("http://socket/api/channel", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, response.Body)
	response.Body.Close()
	if response.StatusCode != 200 {
		t.Fatalf("registration: %d", response.StatusCode)
	}
	observer := os.Getenv("MORNING_LOCAL_TEST_OBSERVER")
	localRequest(t, observer, "POST", "/registered", fmt.Sprintf(`{"pid":%d}`, os.Getpid()), nil, 204)
	localRequest(t, observer, "GET", "/release", "", nil, 204)
}

func TestReviewOldPendingChildMustNotDisconnectReplacement(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: real Channel processes")
	}
	t.Parallel()
	channels, server, socket, _ := socketFixture(t)
	registered, release := make(chan struct{}), make(chan struct{})
	ready := make(chan localNotice, 4)
	observer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/registered":
			close(registered)
		case "/release":
			<-release
		case "/ready":
			var n localNotice
			if err := json.UnmarshalRead(r.Body, &n); err != nil {
				t.Error(err)
				return
			}
			ready <- n
		}
		w.WriteHeader(204)
	}))
	t.Cleanup(observer.Close)
	released := false
	defer func() {
		if !released {
			close(release)
		}
	}()
	config := localCommand(t, "pending", "pending-review", observer.URL)
	config.Args = []string{"-test.run=^TestReviewPendingChildHelper$"}
	config.Backoff = time.Hour
	id, err := channels.StartLocal(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-registered:
	case <-time.After(5 * time.Second):
		t.Fatal("old child did not register")
	}
	startExternal(t, "unix://"+socket, "pending", observer.URL)
	var replacement localNotice
	select {
	case replacement = <-ready:
	case <-time.After(5 * time.Second):
		t.Fatal("replacement did not connect")
	}
	if replacement.ID != string(id) {
		t.Fatalf("different identity: %s %s", replacement.ID, id)
	}
	waitOnline(t, channels, base.ChannelID(replacement.ID))
	headers := http.Header{"Authorization": {"Bearer operator"}}
	path := "/api/v1/channels/" + replacement.ID + "/call"
	localRequest(t, server.URL, "POST", path, `{"name":"fixture.echo","arguments":{}}`, headers, 200)
	phase, _ := channels.LocalStatus(id)
	close(release)
	released = true
	waitLocal(t, channels, id, "restarting")
	localRequest(t, server.URL, "POST", path, `{"name":"fixture.echo","arguments":{}}`, headers, 200)
	if phase != "starting" {
		t.Fatalf("replacement marked the pending child ready: %s", phase)
	}
	if err := channels.StopLocal(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	localRequest(t, server.URL, "POST", path, `{"name":"fixture.echo","arguments":{}}`, headers, 200)
}

func TestLocalBackoffMustNotClaimRegistration(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: real Channel processes")
	}
	t.Parallel()
	channels, server, socket, _ := socketFixture(t)
	ready := make(chan localNotice, 4)
	observer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ready" {
			var notice localNotice
			if err := json.UnmarshalRead(r.Body, &notice); err != nil {
				t.Error(err)
				return
			}
			ready <- notice
		}
		w.WriteHeader(204)
	}))
	t.Cleanup(observer.Close)
	config := localCommand(t, "backoff", "channel", observer.URL)
	config.Command = filepath.Join(t.TempDir(), "missing-executable")
	config.Backoff = time.Hour
	id, err := channels.StartLocal(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	waitLocal(t, channels, id, "restarting")
	startExternal(t, "unix://"+socket, "backoff", observer.URL)
	select {
	case notice := <-ready:
		if notice.ID != string(id) {
			t.Fatalf("different identity: %s %s", notice.ID, id)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("replacement did not connect")
	}
	waitOnline(t, channels, id)
	if phase, _ := channels.LocalStatus(id); phase != "restarting" {
		t.Fatalf("registration during backoff changed process state: %s", phase)
	}
	if err := channels.StopLocal(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	localRequest(t, server.URL, "POST", "/api/v1/channels/"+string(id)+"/call", `{"name":"fixture.echo","arguments":{}}`, http.Header{"Authorization": {"Bearer operator"}}, 200)
}
