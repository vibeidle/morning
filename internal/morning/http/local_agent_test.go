package http

import (
	"context"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/vibeidle/morning/internal/base/auth"
	baseconf "github.com/vibeidle/morning/internal/base/conf"
	base "github.com/vibeidle/morning/internal/base/model"
	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	channelservice "github.com/vibeidle/morning/internal/morning/service/channel"
	settingservice "github.com/vibeidle/morning/internal/morning/service/setting"
	sdk "github.com/vibeidle/morning/pkg/channel"
	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/xlog"
)

type stubLocalAgents struct {
	items    []model.LocalAgentStatus
	disabled map[base.ChannelID]bool
	lastSet  string
	lastVal  bool
	setErr   error
}

func (s *stubLocalAgents) List(context.Context) ([]model.LocalAgentStatus, error) {
	return s.items, nil
}

func (s *stubLocalAgents) SetEnabled(_ context.Context, agent string, enabled bool) (model.LocalAgentStatus, error) {
	if _, ok := base.LookupLocalAgent(agent); !ok {
		return model.LocalAgentStatus{}, errors.ErrInvalidArgument.New("Agent must be claude, codex, pi, or agy.")
	}
	if s.setErr != nil {
		return model.LocalAgentStatus{}, s.setErr
	}
	s.lastSet = agent
	s.lastVal = enabled
	for i := range s.items {
		if s.items[i].Agent == agent {
			s.items[i].Enabled = enabled
			if s.items[i].ChannelID != "" {
				s.disabled[s.items[i].ChannelID] = !enabled
			}
			return s.items[i], nil
		}
	}
	return model.LocalAgentStatus{}, errors.ErrInvalidArgument
}

func (s *stubLocalAgents) IsChannelDisabled(id base.ChannelID) bool {
	return s.disabled[id]
}

func connectReadOnlySource(t *testing.T, serverURL string, channels *channelservice.Service, channelType, accountID string) (base.ChannelID, func()) {
	t.Helper()
	source, err := sdk.New(sdk.Config{
		MorningURL: serverURL,
		Key:        "binding",
		StateDir:   t.TempDir(),
		Info:       channelmodel.Info{ChannelType: channelType, AccountID: accountID, DisplayName: channelType},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := source.Handle("session.list", func(_ context.Context, call *sdk.Call) error {
		return call.JSON(map[string]any{"items": []jsontext.Value{}, "pagination": channelmodel.Pagination{}})
	}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- source.Run(ctx) }()
	stopped := false
	stop := func() {
		if stopped {
			return
		}
		stopped = true
		cancel()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Errorf("%s source did not stop", channelType)
		}
	}
	t.Cleanup(stop)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		id := base.ChannelID(source.ChannelID())
		if id != "" && channels.IsOnline(id) {
			return id, stop
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("%s source did not come online", channelType)
	return "", stop
}

func TestLocalAgentsHTTPAndChannelDisabledProjection(t *testing.T) {
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		channels, err := channelservice.New(8, channelservice.ToolConfig{Timeout: time.Second, TimeoutMax: time.Minute, RetentionDays: 7, RetentionCount: 1000}, store, registrationKey{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := channels.Close(); err != nil {
				t.Error(err)
			}
		})

		stub := &stubLocalAgents{
			items: []model.LocalAgentStatus{
				{Agent: "claude", ChannelType: "claude-code", Title: "Claude Code", Supported: true, Available: true, SourcePath: "/tmp/claude", Enabled: false, ProcessState: "stopped"},
				{Agent: "codex", ChannelType: "codex", Title: "Codex", Supported: true, Available: true, SourcePath: "/tmp/codex", Enabled: true, ProcessState: "online", Online: true},
				{Agent: "pi", ChannelType: "pi", Title: "Pi", Supported: true, Available: false, SourcePath: "/tmp/pi", Enabled: false, ProcessState: "stopped"},
				{Agent: "agy", ChannelType: "antigravity", Title: "Antigravity", Supported: true, Available: false, SourcePath: "/tmp/agy", Enabled: false, ProcessState: "stopped"},
			},
			disabled: make(map[base.ChannelID]bool),
		}

		logs, err := xlog.Open(xlog.LogConfig{Level: "disabled"})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = logs.Close() })
		authentication, err := auth.New(baseconf.AuthConfig{CookieName: "local-agents-test"}, "", auth.Verifiers{
			Bearer: func(_ context.Context, token string) (*auth.Principal, error) {
				switch token {
				case "admin-key":
					return &auth.Principal{Kind: auth.LocalAdmin, Subject: "admin"}, nil
				case "scoped-key":
					return auth.NewAPIKeyPrincipal(auth.APIKeyGrant{
						ID:                  "ak_scoped",
						AllChannels:         true,
						AllChannelsReadOnly: true,
					}), nil
				default:
					return nil, errors.ErrUnauthenticated
				}
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		service, err := New(Deps{
			Config:      baseconf.HTTPConfig{Addr: "127.0.0.1:0", ReadHeaderTimeoutSeconds: 5, ReadTimeoutSeconds: 30, WriteTimeoutSeconds: 30, IdleTimeoutSeconds: 60, ShutdownTimeoutSeconds: 5, MaxHeaderBytes: 1048576},
			Logs:        logs,
			Auth:        authentication,
			Channels:    channels,
			LocalAgents: stub,
			CallTimeout: time.Second,
		})
		if err != nil {
			t.Fatal(err)
		}
		handler := service.Handler()
		server := httptest.NewServer(handler)
		t.Cleanup(server.Close)

		claudeID, stopClaude := connectReadOnlySource(t, server.URL, channels, "claude-code", "alice@host")
		codexID, _ := connectReadOnlySource(t, server.URL, channels, "codex", "alice@host")
		stopClaude()
		stub.items[0].ChannelID = claudeID
		stub.items[1].ChannelID = codexID
		stub.disabled[claudeID] = true

		req := httptest.NewRequest(http.MethodGet, "/api/v1/local-agents", nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("unauth GET /api/v1/local-agents = %d, want 401", rec.Code)
		}

		req = httptest.NewRequest(http.MethodGet, "/api/v1/local-agents", nil)
		req.Header.Set("Authorization", "Bearer scoped-key")
		rec = httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("scoped GET /api/v1/local-agents = %d, want 403", rec.Code)
		}

		req = httptest.NewRequest(http.MethodGet, "/api/v1/local-agents", nil)
		req.Header.Set("Authorization", "Bearer admin-key")
		rec = httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("admin GET /api/v1/local-agents = %d (%s)", rec.Code, rec.Body.String())
		}
		var listEnv struct {
			Code string          `json:"code"`
			Data LocalAgentsResp `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &listEnv); err != nil || listEnv.Code != "ok" || len(listEnv.Data.Items) != 4 {
			t.Fatalf("decoded local agents = %+v, err = %v", listEnv, err)
		}
		if listEnv.Data.Items[0].Agent != "claude" || listEnv.Data.Items[0].ChannelType != "claude-code" || listEnv.Data.Items[0].ChannelID != string(claudeID) {
			t.Fatalf("first agent = %+v", listEnv.Data.Items[0])
		}

		for _, tc := range []struct {
			name, path, body string
			want             int
		}{
			{"invalid agent", "/api/v1/local-agents/bogus", `{"enabled":true}`, http.StatusBadRequest},
			{"retired opencode agent", "/api/v1/local-agents/opencode", `{"enabled":true}`, http.StatusBadRequest},
			{"missing enabled", "/api/v1/local-agents/claude", `{}`, http.StatusBadRequest},
			{"null enabled", "/api/v1/local-agents/claude", `{"enabled":null}`, http.StatusBadRequest},
			{"unknown field", "/api/v1/local-agents/claude", `{"enabled":true,"extra":1}`, http.StatusBadRequest},
		} {
			t.Run(tc.name, func(t *testing.T) {
				r := httptest.NewRequest(http.MethodPut, tc.path, strings.NewReader(tc.body))
				r.Header.Set("Authorization", "Bearer admin-key")
				r.Header.Set("Content-Type", "application/json")
				w := httptest.NewRecorder()
				handler.ServeHTTP(w, r)
				if w.Code != tc.want {
					t.Fatalf("%s = %d (%s), want %d", tc.name, w.Code, w.Body.String(), tc.want)
				}
			})
		}

		req = httptest.NewRequest(http.MethodPut, "/api/v1/local-agents/claude", strings.NewReader(`{"enabled":true}`))
		req.Header.Set("Authorization", "Bearer scoped-key")
		req.Header.Set("Content-Type", "application/json")
		rec = httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("scoped PUT /api/v1/local-agents/claude = %d, want 403", rec.Code)
		}

		for _, authHeader := range []string{"Bearer admin-key", "Bearer scoped-key"} {
			r := httptest.NewRequest(http.MethodGet, "/api/v1/channels", nil)
			r.Header.Set("Authorization", authHeader)
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if w.Code != http.StatusOK {
				t.Fatalf("GET /api/v1/channels (%s) = %d (%s)", authHeader, w.Code, w.Body.String())
			}
			var channelsEnv struct {
				Code string `json:"code"`
				Data struct {
					Items []map[string]any `json:"items"`
				} `json:"data"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &channelsEnv); err != nil {
				t.Fatalf("decode channels (%s): %v", authHeader, err)
			}
			foundClaude, foundCodex := false, false
			for _, item := range channelsEnv.Data.Items {
				switch item["id"] {
				case string(claudeID):
					foundClaude = true
					if item["disabled"] != true {
						t.Fatalf("channels list (%s) claude item = %+v, want disabled=true", authHeader, item)
					}
				case string(codexID):
					foundCodex = true
					if _, present := item["disabled"]; present {
						t.Fatalf("channels list (%s) codex item = %+v, want disabled omitted", authHeader, item)
					}
				}
			}
			if !foundClaude || !foundCodex {
				t.Fatalf("channels list (%s) missing expected rows: %+v", authHeader, channelsEnv.Data.Items)
			}

			r = httptest.NewRequest(http.MethodGet, "/api/v1/channels/"+string(claudeID), nil)
			r.Header.Set("Authorization", authHeader)
			w = httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if w.Code != http.StatusOK {
				t.Fatalf("GET /api/v1/channels/%s (%s) = %d (%s)", claudeID, authHeader, w.Code, w.Body.String())
			}
			var detailEnv struct {
				Code string         `json:"code"`
				Data map[string]any `json:"data"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &detailEnv); err != nil {
				t.Fatalf("decode channel detail (%s): %v", authHeader, err)
			}
			if detailEnv.Data["disabled"] != true {
				t.Fatalf("channel detail (%s) = %+v, want disabled=true", authHeader, detailEnv.Data)
			}
		}

		req = httptest.NewRequest(http.MethodPut, "/api/v1/local-agents/claude", strings.NewReader(`{"enabled":true}`))
		req.Header.Set("Authorization", "Bearer admin-key")
		req.Header.Set("Content-Type", "application/json")
		rec = httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || stub.lastSet != "claude" || !stub.lastVal {
			t.Fatalf("admin PUT /api/v1/local-agents/claude = %d (%s)", rec.Code, rec.Body.String())
		}

		noLocal, err := New(Deps{
			Config:      baseconf.HTTPConfig{Addr: "127.0.0.1:0", ReadHeaderTimeoutSeconds: 5, ReadTimeoutSeconds: 30, WriteTimeoutSeconds: 30, IdleTimeoutSeconds: 60, ShutdownTimeoutSeconds: 5, MaxHeaderBytes: 1048576},
			Logs:        logs,
			Auth:        authentication,
			Channels:    channels,
			CallTimeout: time.Second,
		})
		if err != nil {
			t.Fatal(err)
		}
		req = httptest.NewRequest(http.MethodGet, "/api/v1/local-agents", nil)
		req.Header.Set("Authorization", "Bearer admin-key")
		rec = httptest.NewRecorder()
		noLocal.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("nil localAgents GET = %d, want 503", rec.Code)
		}
	})
}

func TestLocalAgentsHTTPIgnoresLegacyOpenCodeConfig(t *testing.T) {
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		channels, err := channelservice.New(4, channelservice.ToolConfig{Timeout: time.Second, TimeoutMax: time.Minute, RetentionDays: 7, RetentionCount: 1000}, store, registrationKey{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := channels.Close(); err != nil {
				t.Error(err)
			}
		})
		ctx := t.Context()
		settings := settingservice.New(store)
		if err := settings.Set(ctx, "localAgents", `{"accountID":"alice@host","agents":{"opencode":{"enabled":true}}}`, "legacy seed"); err != nil {
			t.Fatal(err)
		}
		localAgents, err := channelservice.NewLocalAgents(ctx, channels, settings, func(_ context.Context, agent, _ string) (channelservice.LocalConfig, error) {
			t.Fatalf("unexpected local agent launch for %q", agent)
			return channelservice.LocalConfig{}, errors.ErrInvalidArgument
		}, func(agent string) (string, bool) {
			return "/synthetic/" + agent, false
		})
		if err != nil {
			t.Fatalf("NewLocalAgents with legacy opencode config: %v", err)
		}
		logs, err := xlog.Open(xlog.LogConfig{Level: "disabled"})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = logs.Close() })
		authentication, err := auth.New(baseconf.AuthConfig{CookieName: "local-agents-legacy-test"}, "", auth.Verifiers{
			Bearer: func(_ context.Context, token string) (*auth.Principal, error) {
				if token == "admin-key" {
					return &auth.Principal{Kind: auth.LocalAdmin, Subject: "admin"}, nil
				}
				return nil, errors.ErrUnauthenticated
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		service, err := New(Deps{
			Config:      baseconf.HTTPConfig{Addr: "127.0.0.1:0", ReadHeaderTimeoutSeconds: 5, ReadTimeoutSeconds: 30, WriteTimeoutSeconds: 30, IdleTimeoutSeconds: 60, ShutdownTimeoutSeconds: 5, MaxHeaderBytes: 1048576},
			Logs:        logs,
			Auth:        authentication,
			Channels:    channels,
			LocalAgents: localAgents,
			CallTimeout: time.Second,
		})
		if err != nil {
			t.Fatal(err)
		}
		handler := service.Handler()

		req := httptest.NewRequest(http.MethodGet, "/api/v1/local-agents", nil)
		req.Header.Set("Authorization", "Bearer admin-key")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/local-agents = %d (%s), want 200", rec.Code, rec.Body.String())
		}
		var env struct {
			Code string          `json:"code"`
			Data LocalAgentsResp `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil || env.Code != "ok" || len(env.Data.Items) != 4 {
			t.Fatalf("GET /api/v1/local-agents decoded = %+v, err = %v", env, err)
		}
		for i, want := range []string{"claude", "codex", "pi", "agy"} {
			if env.Data.Items[i].Agent != want {
				t.Fatalf("items[%d].Agent = %q, want %q", i, env.Data.Items[i].Agent, want)
			}
		}

		putReq := httptest.NewRequest(http.MethodPut, "/api/v1/local-agents/opencode", strings.NewReader(`{"enabled":true}`))
		putReq.Header.Set("Authorization", "Bearer admin-key")
		putReq.Header.Set("Content-Type", "application/json")
		putRec := httptest.NewRecorder()
		handler.ServeHTTP(putRec, putReq)
		if putRec.Code != http.StatusBadRequest {
			t.Fatalf("PUT /api/v1/local-agents/opencode = %d (%s), want 400", putRec.Code, putRec.Body.String())
		}
	})
}
