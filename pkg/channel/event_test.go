package channel

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/tunnel"
)

func TestReportEventResults(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: SDK over yamux")
	}
	t.Parallel()
	for _, tc := range []struct {
		name, body string
		status     int
		delta      bool
		want       string
		count      int
		failed     bool
	}{
		{"accepted", `{"code":"ok","data":{"events":[{"notification":"accepted"}]}}`, 200, true, "accepted", 1, false},
		{"duplicate", `{"code":"ok","data":{"events":[{"notification":"duplicate"}]}}`, 200, true, "duplicate", 1, false},
		{"conflict", `{"code":"ok","data":{"events":[{"notification":"conflict"}]}}`, 200, true, "conflict", 1, false},
		{"rejected", `{"code":"ok","data":{"events":[{"notification":"rejected"}]}}`, 200, true, "rejected", 1, false},
		{"invalid sync notification", `{"code":"ok","data":{"events":[{"notification":"no_subscribers"}]}}`, 200, true, "", 1, true},
		{"partial", `{"code":"common.permission_denied","message":"identity mismatch","data":{"events":[{"notification":"accepted"}]}}`, 403, false, "", 1, true},
		{"missing result", `{"code":"ok","data":{"events":[]}}`, 200, false, "", 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ready := make(chan *tunnel.Session, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				session, err := tunnel.Upgrade(w, r)
				if err != nil {
					t.Error(err)
					return
				}
				ready <- session
			}))
			defer server.Close()
			session, err := tunnel.Dial(t.Context(), server.URL, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer session.Close()
			upstream := <-ready
			defer upstream.Close()
			handler := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req model.EventsReq
				if r.URL.Path != "/api/channel/events" || json.UnmarshalRead(r.Body, &req) != nil || len(req.Events) == 0 {
					t.Error("invalid event batch")
				}
				if tc.delta && (req.Events[0].Type != "sync.delta" || !strings.Contains(string(req.Events[0].Data), `"seq":7`)) {
					t.Error("invalid delta", req)
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			})}
			done := make(chan struct{})
			go func() { defer close(done); _ = upstream.Serve(handler) }()
			defer func() { _ = handler.Close(); _ = upstream.Close(); <-done }()
			runtime := &Service{session: session}
			if tc.delta {
				status, err := runtime.ReportSyncDelta(t.Context(), model.SyncDelta{Seq: 7})
				if string(status) != tc.want || (err != nil) != tc.failed {
					t.Fatal(status, err)
				}
			} else {
				events := []model.Event{{Type: "one", Data: []byte(`{}`)}, {Type: "two", Data: []byte(`{}`)}}
				results, err := runtime.ReportEvents(t.Context(), events)
				if len(results) != tc.count || (err != nil) != tc.failed {
					t.Fatal(results, err)
				}
				if len(results) > 0 && results[0].Notification != "accepted" {
					t.Fatal("partial result lost", results)
				}
			}
		})
	}
}

func TestEventConstructors(t *testing.T) {
	t.Parallel()
	omitted, err := ChannelUpdated(model.ChannelInfo{})
	if err != nil || string(omitted.Data) != "{}" {
		t.Fatal(omitted, err)
	}
	cleared, err := ChannelUpdated(model.ChannelInfo{DisplayName: new("")})
	if err != nil || string(cleared.Data) != `{"displayName":""}` {
		t.Fatal(cleared, err)
	}
	withIcon, err := ChannelUpdated(model.ChannelInfo{Icon: &model.ChannelIcon{Name: "radio"}})
	if err != nil || string(withIcon.Data) != `{"icon":"radio"}` {
		t.Fatal(withIcon, err)
	}
	withSVGIcon, err := ChannelUpdated(model.ChannelInfo{Icon: &model.ChannelIcon{Path: "M4 12h16", Mode: "fill"}})
	if err != nil || !strings.Contains(string(withSVGIcon.Data), `"viewBox":"0 0 24 24"`) || !strings.Contains(string(withSVGIcon.Data), `"mode":"fill"`) {
		t.Fatal(withSVGIcon, err)
	}
	if _, err := ChannelUpdated(model.ChannelInfo{Icon: &model.ChannelIcon{Path: `M0 0"><script>alert(1)</script>`}}); !errors.Is(err, errors.ErrInvalidArgument) {
		t.Fatalf("expected invalid icon error, got %v", err)
	}
	removed, err := MessageRemoved("session", "message")
	if err != nil || !strings.Contains(string(removed.Data), `"id":"message"`) || strings.Contains(string(removed.Data), `"messageID"`) {
		t.Fatal(removed, err)
	}
	for _, value := range []any{nil, []string{}, strings.Repeat("x", 1<<20), map[string]string{"large": strings.Repeat("x", 1<<20)}} {
		if _, err := NewEvent("custom", value); err == nil {
			t.Fatal("accepted non-object or oversized event")
		}
	}
	runtime := &Service{}
	if _, err := runtime.ReportEvents(context.Background(), nil); err == nil {
		t.Fatal("accepted empty batch")
	}
}

// TestServiceReportReturnsErrorOnRejectedEvent verifies M6 for Service.Report.
func TestServiceReportReturnsErrorOnRejectedEvent(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: SDK over yamux")
	}
	t.Parallel()
	ready := make(chan *tunnel.Session, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		session, err := tunnel.Upgrade(w, r)
		if err != nil {
			t.Error(err)
			return
		}
		ready <- session
	}))
	defer server.Close()
	session, err := tunnel.Dial(t.Context(), server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	upstream := <-ready
	defer upstream.Close()
	handler := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"code":"ok","data":{"events":[{"notification":"rejected","reason":"Event type is not allowed under a closed standard prefix."}]}}`))
	})}
	done := make(chan struct{})
	go func() { defer close(done); _ = upstream.Serve(handler) }()
	defer func() { _ = handler.Close(); _ = upstream.Close(); <-done }()

	runtime := &Service{session: session}
	err = runtime.Report(t.Context(), "message.create", nil, jsontext.Value(`{}`))
	if !errors.Is(err, errors.ErrInvalidArgument) || !strings.Contains(err.Error(), "closed standard prefix") {
		t.Fatalf("Service.Report err = %v, want ErrInvalidArgument containing reason", err)
	}
}
