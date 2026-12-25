package morning

import (
	"bytes"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/vibeidle/morning/internal/base/auth"
	morninghttp "github.com/vibeidle/morning/internal/morning/http"
	"github.com/vibeidle/morning/internal/testutil"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/xlog"
)

func TestChannelAuthorizationBoundaries(t *testing.T) {
	t.Parallel()
	for _, controlled := range []bool{false, true} {
		t.Run(map[bool]string{false: "open", true: "custom"}[controlled], func(t *testing.T) {
			databasetest.RunConfig(t, func(t *testing.T, connection database.Config) {
				cfg := loadConfig(t)
				cfg.Database.Backend = string(connection.Backend)
				cfg.Database.SQLitePath = connection.SQLite.Path
				cfg.Database.PostgresDSN = connection.Postgres.DSN
				key := strings.Repeat("k", 40)
				if controlled {
					cfg.AdminKey = key
				}
				logs, err := xlog.Open(xlog.LogConfig{Level: "disabled"})
				if err != nil {
					t.Fatal(err)
				}
				defer logs.Close()
				app, err := New(t.Context(), *cfg, logs, auth.Verifiers{})
				if err != nil {
					t.Fatal(err)
				}
				defer app.Close()
				server := httptest.NewServer(app.http.Handler())
				defer server.Close()
				body := `{"protocolVersion":1,"finger":"device","channelType":"mock","accountID":"auth-test"}`
				apiCall(t, server.URL, "invalid", "POST", "/api/channel", body, 401)
				apiCall(t, server.URL, "", "POST", "/api/channel", body, 401)
				if !controlled {
					key = cfg.AdminKey
				}
				var reg morninghttp.RegistrationResp
				if err := json.Unmarshal(apiCall(t, server.URL, key, "POST", "/api/channel", body, 200), &reg); err != nil {
					t.Fatal(err)
				}
				for _, tc := range []struct {
					token, finger, path, body string
					status                    int
				}{
					{key, "", "/api/channel/heartbeat", "", 400},
					{key, "wrong", "/api/channel/heartbeat", "", 401},
					{key, "device", "/api/channel/heartbeat", "", 200},
					{key, "device", "/api/channel/events", `{"events":[]}`, 400},
					{key, "device", "/api/channel/events", `{"events":[{"channelType":"mock","accountID":"other","type":"channel.event","data":{}}]}`, 403},
					{key, "device", "/api/channel/events", `{"events":[{"type":"message.created","data":{"id":"x","sessionID":"source","type":"text","content":"fixture"}}]}`, 200},
				} {
					req := httptest.NewRequest("POST", tc.path, strings.NewReader(tc.body))
					req.Header.Set("Authorization", "Bearer "+tc.token)
					req.Header.Set("X-Finger", tc.finger)
					req.Header.Set("X-Channel-ID", reg.ChannelID)
					req.Header.Set("Content-Type", "application/json")
					w := httptest.NewRecorder()
					app.http.Handler().ServeHTTP(w, req)
					if w.Code != tc.status {
						t.Fatalf("%s: %d %s", tc.path, w.Code, w.Body.String())
					}
				}
				apiCall(t, server.URL, key, "POST", "/api/v1/channels", body, 405)
				apiCall(t, server.URL, key, "POST", "/api/v1/events", `{}`, 405)
			})
		})
	}
}

func apiCall(t *testing.T, origin, key, method, path, body string, status int) jsontext.Value {
	t.Helper()
	req, err := http.NewRequestWithContext(testutil.Context(t), method, origin+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != status {
		t.Fatalf("%s %s: status=%d want=%d body=%s err=%v", method, path, resp.StatusCode, status, raw, err)
	}
	if strings.HasPrefix(path, "/docs/") {
		return raw
	}
	var envelope struct {
		Code    *string        `json:"code"`
		Data    jsontext.Value `json:"data"`
		Message string         `json:"message"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil || envelope.Code == nil {
		t.Fatalf("invalid envelope: %s %v", raw, err)
	}
	if status == 200 && (*envelope.Code != "ok" || bytes.Contains(raw, []byte(`"message":""`))) {
		t.Fatalf("invalid success: %s", raw)
	}
	if status >= 400 && (*envelope.Code == "" || *envelope.Code == "ok") {
		t.Fatalf("invalid failure: %s", raw)
	}
	return envelope.Data
}
