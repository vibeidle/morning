package http

import (
	"bytes"
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
)

func TestInstalledChannelWrongIdentity(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: real Channel processes")
	}
	t.Parallel()
	channels, server := localFixture(t)
	notices := make(chan localNotice, 8)
	released := make(chan struct{}, 8)
	observer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ready" {
			var notice localNotice
			if err := json.UnmarshalRead(r.Body, &notice); err != nil {
				t.Error(err)
			}
			notices <- notice
			select {
			case <-released:
			case <-r.Context().Done():
			}
		}
		w.WriteHeader(204)
	}))
	t.Cleanup(observer.Close)
	defer channels.Close()
	config := localCommand(t, "expected", "wrong-identity", observer.URL)
	config.Grace = 10 * time.Millisecond
	id, err := channels.StartLocal(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	for range 5 {
		select {
		case notice := <-notices:
			if notice.Account != "expected-wrong" {
				t.Fatal("wrong identity fixture registered expected identity")
			}
			waitOnline(t, channels, base.ChannelID(notice.ID))
			phase, _ := channels.LocalStatus(id)
			released <- struct{}{}
			if phase == "online" {
				t.Fatal("wrong identity satisfied configured readiness")
			}
		case <-time.After(5 * time.Second):
			t.Fatal("wrong identity child did not register")
		}
	}
	waitLocal(t, channels, id, "failed")
	raw := localRequest(t, server.URL, "GET", "/api/v1/channels/"+string(id), "", http.Header{"Authorization": {"Bearer operator"}}, 200)
	if !bytes.Contains(raw, []byte(`"processState":"failed"`)) || !bytes.Contains(raw, []byte(`"online":false`)) || !bytes.Contains(raw, []byte("Local Channel exited unexpectedly.")) {
		t.Fatalf("wrong identity readiness: %s", raw)
	}
}

func TestInstalledChannelAlreadyRunning(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: real Channel processes")
	}
	t.Parallel()
	channels, server := localFixture(t)
	ready := make(chan localNotice, 1)
	attempts := make(chan time.Time, 8)
	observer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ready":
			var notice localNotice
			if err := json.UnmarshalRead(r.Body, &notice); err != nil {
				t.Error(err)
			}
			ready <- notice
		case "/crash":
			attempts <- time.Now()
		}
		w.WriteHeader(204)
	}))
	t.Cleanup(observer.Close)
	defer channels.Close()
	startExternal(t, server.URL, "existing-instance", observer.URL)
	var external localNotice
	select {
	case external = <-ready:
	case <-time.After(5 * time.Second):
		t.Fatal("external instance did not start")
	}
	config := localCommand(t, "rejected-instance", "already-running", observer.URL)
	id, err := channels.StartLocal(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	var previous time.Time
	for attempt := range 5 {
		select {
		case at := <-attempts:
			if attempt > 0 && at.Sub(previous) < config.Backoff*time.Duration(1<<(attempt-1)) {
				t.Fatal("already-running failure bypassed backoff")
			}
			previous = at
		case <-time.After(5 * time.Second):
			t.Fatal("missing supervised attempt")
		}
	}
	waitLocal(t, channels, id, "failed")
	headers := http.Header{"Authorization": {"Bearer operator"}}
	raw := localRequest(t, server.URL, "GET", "/api/v1/channels/"+string(id), "", headers, 200)
	if !bytes.Contains(raw, []byte(`"processState":"failed"`)) || !bytes.Contains(raw, []byte("example.already_running: Another instance is running.")) {
		t.Fatalf("lost single-instance diagnostic: %s", raw)
	}
	if err := channels.StopLocal(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	select {
	case <-attempts:
		t.Fatal("unexpected sixth attempt")
	default:
	}
	raw = localRequest(t, server.URL, "GET", "/api/v1/channels/"+string(id), "", headers, 200)
	if !bytes.Contains(raw, []byte(`"processState":"stopped"`)) || bytes.Contains(raw, []byte("example.already_running")) {
		t.Fatalf("stop did not clear failed diagnostic: %s", raw)
	}
	raw = localRequest(t, server.URL, "POST", "/api/v1/channels/"+external.ID+"/call", `{"name":"fixture.echo","arguments":{}}`, headers, 200)
	if !bytes.Contains(raw, []byte(`"text":"hello"`)) {
		t.Fatal(string(raw))
	}
}
