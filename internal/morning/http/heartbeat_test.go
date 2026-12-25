package http

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/channel"
	"github.com/vibeidle/morning/internal/testutil/channeltest"
)

type heartbeatSource struct{}

func (heartbeatSource) Info(context.Context) (model.Channel, error) {
	return model.Channel{ChannelType: "mock", AccountID: "heartbeat"}, nil
}

func TestHeartbeatAuthenticatedTunnelAndPublicHTTP(t *testing.T) {
	t.Parallel()
	channels, err := channel.New(4, channel.ToolConfig{Timeout: time.Second, TimeoutMax: 600 * time.Second, RetentionDays: 7, RetentionCount: 100000}, channeltest.Store(t), registrationKey{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { channels.Close() })
	s := testService(t, "morning_session")
	s.channels, s.callTimeout = channels, time.Second
	channels.SetHandler(s.engine)
	session := channeltest.Connect(t, channels, heartbeatSource{}, nil)
	client := &http.Client{Transport: session.Transport(), Timeout: time.Second}
	req, _ := http.NewRequestWithContext(t.Context(), "POST", "http://morning.internal/api/channel/heartbeat", nil)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != 200 || !strings.Contains(string(raw), `"alive":true`) {
		t.Fatalf("status=%d body=%s err=%v", resp.StatusCode, raw, err)
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, httptest.NewRequest("POST", "/api/channel/heartbeat", nil))
	if w.Code != 401 {
		t.Fatalf("anonymous heartbeat: %d %s", w.Code, w.Body)
	}
	registration, err := channels.Register(t.Context(), "Bearer binding", false, model.Channel{Finger: "public", ChannelType: "mock", AccountID: "public"})
	if err != nil {
		t.Fatal(err)
	}
	public := httptest.NewRequest("POST", "/api/channel/heartbeat", nil)
	public.Header.Set("Authorization", "Bearer binding")
	public.Header.Set("X-Finger", "public")
	public.Header.Set("X-Channel-ID", registration.ChannelID)
	w = httptest.NewRecorder()
	s.Handler().ServeHTTP(w, public)
	if w.Code != 200 {
		t.Fatalf("API key heartbeat: %d %s", w.Code, w.Body)
	}
}
