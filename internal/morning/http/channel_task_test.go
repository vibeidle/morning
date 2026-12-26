package http

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/vibeidle/morning/internal/base/auth"
	baseconf "github.com/vibeidle/morning/internal/base/conf"
	base "github.com/vibeidle/morning/internal/base/model"
	channelservice "github.com/vibeidle/morning/internal/morning/service/channel"
	sdk "github.com/vibeidle/morning/pkg/channel"
	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/errors"
)

func runTaskSource(t *testing.T, channels *channelservice.Service, source *sdk.Service) func() {
	t.Helper()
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
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(3 * time.Second):
			t.Error("SDK did not stop")
		}
	}
	t.Cleanup(stop)
	taskEventually(t, func() bool { return channels.IsOnline(base.ChannelID(source.ChannelID())) })
	return stop
}

func taskEventually(t *testing.T, ready func() bool) {
	t.Helper()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for !ready() {
		select {
		case <-timer.C:
			t.Fatal("task result not visible within the reporting window")
		case <-ticker.C:
		}
	}
}

func readChannelTasks(t *testing.T, origin, id string) []channelmodel.Task {
	t.Helper()
	raw := localRequest(t, origin, "GET", "/api/v1/channels/"+id+"/tasks", "", http.Header{"Authorization": {"Bearer operator"}}, 200)
	var response struct {
		Data struct {
			Items []channelmodel.Task `json:"items"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &response); err != nil {
		t.Fatal(err)
	}
	if response.Data.Items == nil {
		t.Fatalf("empty lists must be []: %s", raw)
	}
	return response.Data.Items
}

func TestChannelTasksSDKReportStatesAndDisconnect(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: real SDK Channel and SQLite")
	}
	t.Parallel()
	for _, socket := range []bool{false, true} {
		t.Run(fmt.Sprintf("socket=%v", socket), func(t *testing.T) {
			t.Parallel()
			channels, server, path, _ := socketFixture(t)
			address, key := server.URL, "binding"
			if socket {
				address, key = "unix://"+path, ""
			}
			source, err := sdk.New(sdk.Config{MorningURL: address, Key: key, Info: channelmodel.Info{ChannelType: "fixture", AccountID: "tasks"}})
			if err != nil {
				t.Fatal(err)
			}
			other, err := sdk.New(sdk.Config{MorningURL: address, Key: key, Info: channelmodel.Info{ChannelType: "fixture", AccountID: "other"}})
			if err != nil {
				t.Fatal(err)
			}
			stop := runTaskSource(t, channels, source)
			runTaskSource(t, channels, other)
			idx, err := source.StartTask(channelmodel.Task{ID: "idx", Type: "index", Title: "Index sessions", State: "running", Progress: &channelmodel.TaskProgress{Current: 10, Total: new(100.0), Unit: "sessions"}})
			if err != nil {
				t.Fatal(err)
			}
			send, err := source.StartTask(channelmodel.Task{ID: "send-1", Type: "send", Title: "Send reply", State: "pending"})
			if err != nil {
				t.Fatal(err)
			}
			var got []channelmodel.Task
			taskEventually(t, func() bool { got = readChannelTasks(t, server.URL, source.ChannelID()); return len(got) == 2 })
			if got[0].ID != "idx" || got[0].Type != "index" || got[0].Title != "Index sessions" || got[0].State != "running" || got[0].Progress == nil || got[0].Progress.Current != 10 || got[0].Progress.Total == nil || *got[0].Progress.Total != 100 || got[0].Progress.Unit != "sessions" || got[0].StartedAt.IsZero() || got[0].UpdatedAt.Before(got[0].StartedAt) || got[1].ID != "send-1" || got[1].State != "pending" || got[1].Progress != nil {
				t.Fatalf("task snapshot: %+v", got)
			}
			if err := idx.Update("running", &channelmodel.TaskProgress{Current: 40, Total: new(100.0), Unit: "sessions"}, ""); err != nil {
				t.Fatal(err)
			}
			taskEventually(t, func() bool {
				got = readChannelTasks(t, server.URL, source.ChannelID())
				return len(got) == 2 && got[0].Progress.Current == 40
			})
			if !got[0].UpdatedAt.After(got[0].StartedAt) {
				t.Fatal("update did not advance its source timestamp")
			}
			if len(readChannelTasks(t, server.URL, other.ChannelID())) != 0 {
				t.Fatal("another Channel's list changed")
			}
			for _, state := range []string{"running", "succeeded"} {
				if err := send.Update(state, nil, ""); err != nil {
					t.Fatal(err)
				}
				taskEventually(t, func() bool {
					got = readChannelTasks(t, server.URL, source.ChannelID())
					return len(got) == 2 && got[1].State == state
				})
			}
			if err := send.Update("running", nil, ""); !errors.Is(err, errors.ErrConflict) {
				t.Fatalf("finished task revived: %v", err)
			}
			failed, err := source.StartTask(channelmodel.Task{ID: "upload", Type: "send", Title: "Upload", State: "running"})
			if err != nil {
				t.Fatal(err)
			}
			if err := failed.Update("failed", nil, "upload rejected"); err != nil {
				t.Fatal(err)
			}
			taskEventually(t, func() bool {
				got = readChannelTasks(t, server.URL, source.ChannelID())
				return len(got) == 3 && got[2].State == "failed"
			})
			if got[2].Message != "upload rejected" {
				t.Fatalf("unexpected failure diagnostics: %q", got[2].Message)
			}
			for i := range sdk.FinishedTaskLimit {
				task, err := source.StartTask(channelmodel.Task{ID: fmt.Sprintf("done-%d", i), Type: "send", Title: "Done", State: "running"})
				if err != nil {
					t.Fatal(err)
				}
				if err := task.Update("cancelled", nil, ""); err != nil {
					t.Fatal(err)
				}
			}
			taskEventually(t, func() bool {
				got = readChannelTasks(t, server.URL, source.ChannelID())
				return len(got) == sdk.FinishedTaskLimit+1 && got[1].ID == "done-0"
			})
			stop()
			taskEventually(t, func() bool { return !channels.IsOnline(base.ChannelID(source.ChannelID())) })
			if got := readChannelTasks(t, server.URL, source.ChannelID()); len(got) != 0 {
				t.Fatalf("disconnected Channel retained tasks: %+v", got)
			}
			runTaskSource(t, channels, source)
			if got := readChannelTasks(t, server.URL, source.ChannelID()); len(got) != 0 {
				t.Fatalf("reconnect replayed tasks: %+v", got)
			}
			if err := idx.Update("running", nil, ""); !errors.Is(err, errors.ErrNotFound) {
				t.Fatalf("old task handle survived disconnect: %v", err)
			}
		})
	}
}

func TestChannelTasksAuthenticatedReportsAndLimits(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test: real SDK Channel and SQLite")
	}
	t.Parallel()
	for _, socket := range []bool{false, true} {
		t.Run(fmt.Sprintf("socket=%v", socket), func(t *testing.T) {
			t.Parallel()
			channels, server, path, _ := socketFixture(t)
			address, key := server.URL, "binding"
			if socket {
				address, key = "unix://"+path, ""
			}
			stateDir := t.TempDir()
			config := sdk.Config{MorningURL: address, Key: key, StateDir: stateDir, Finger: "task-source", Info: channelmodel.Info{ChannelType: "fixture", AccountID: "limits"}}
			source, err := sdk.New(config)
			if err != nil {
				t.Fatal(err)
			}
			runTaskSource(t, channels, source)
			if _, err := source.StartTask(channelmodel.Task{ID: "kept", Type: "index", Title: "Keep me", State: "running"}); err != nil {
				t.Fatal(err)
			}
			taskEventually(t, func() bool { return len(readChannelTasks(t, server.URL, source.ChannelID())) == 1 })
			other, err := sdk.New(sdk.Config{MorningURL: address, Key: key, Info: channelmodel.Info{ChannelType: "fixture", AccountID: "target"}})
			if err != nil {
				t.Fatal(err)
			}
			runTaskSource(t, channels, other)
			if _, err := other.StartTask(channelmodel.Task{ID: "other", Type: "send", Title: "Other", State: "pending"}); err != nil {
				t.Fatal(err)
			}
			taskEventually(t, func() bool { return len(readChannelTasks(t, server.URL, other.ChannelID())) == 1 })
			entries, err := os.ReadDir(stateDir)
			if err != nil || len(entries) != 1 {
				t.Fatalf("SDK session files: %v %v", entries, err)
			}
			raw, err := os.ReadFile(filepath.Join(stateDir, entries[0].Name()))
			if err != nil {
				t.Fatal(err)
			}
			var saved struct {
				Registration channelmodel.Registration `json:"registration"`
			}
			if err := json.Unmarshal(raw, &saved); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(raw), "Keep me") {
				t.Fatal("SDK persisted task data")
			}
			transport := http.DefaultTransport.(*http.Transport).Clone()
			origin := server.URL
			if socket {
				origin = "http://socket"
				transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
					return (&net.Dialer{}).DialContext(ctx, "unix", path)
				}
			}
			defer transport.CloseIdleConnections()
			client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
			post := func(body string, token, finger string, want int) {
				t.Helper()
				req, err := http.NewRequestWithContext(t.Context(), "POST", origin+"/api/channel/tasks", strings.NewReader(body))
				if err != nil {
					t.Fatal(err)
				}
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Authorization", "Bearer "+token)
				req.Header.Set("X-Finger", finger)
				req.Header.Set("X-Channel-ID", saved.Registration.ChannelID)
				resp, err := client.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				var response struct {
					Code string `json:"code"`
				}
				if err := json.UnmarshalRead(resp.Body, &response); err != nil {
					t.Fatal(err)
				}
				if resp.StatusCode != want || want == 400 && (response.Code == "" || response.Code == "ok") || want == 200 && response.Code != "ok" {
					t.Fatalf("report status/code %d/%q, want %d", resp.StatusCode, response.Code, want)
				}
			}
			before := readChannelTasks(t, server.URL, source.ChannelID())
			item := `{"id":"new","type":"rpa","title":"Step","state":"running","progress":{"current":0,"total":0},"startedAt":"2026-11-06T10:00:00Z","updatedAt":"2026-11-06T10:00:00Z"}`
			items := make([]string, 65)
			for i := range items {
				items[i] = strings.Replace(item, `"new"`, fmt.Sprintf(`"id-%d"`, i), 1)
			}
			invalid := []string{
				`{"items":[` + strings.Join(items, ",") + `]}`,
				`{"items":[` + strings.Replace(item, `"running"`, `"unknown"`, 1) + `]}`,
				`{"channelID":"` + other.ChannelID() + `","items":[` + item + `]}`,
				`{"items":[` + item + `,` + item + `]}`,
				`{"items":[` + strings.Replace(item, `"Step"`, `"`+strings.Repeat("x", 257)+`"`, 1) + `]}`,
				`{"items":[` + strings.Replace(item, `"current":0`, `"current":-1`, 1) + `]}`,
				`{"items":[` + strings.Replace(item, `"current":0,`, "", 1) + `]}`,
				`{"items":null}`, `{}`, `null`, `{"items":[]} {}`, `{"items":[]} garbage`,
				`{"items":[]}` + strings.Repeat(" ", 1<<20),
			}
			for _, body := range invalid {
				post(body, config.Key, config.Finger, 400)
				if got := readChannelTasks(t, server.URL, source.ChannelID()); !reflect.DeepEqual(got, before) {
					t.Fatalf("invalid report changed previous list: %+v", got)
				}
			}
			if !socket {
				post(`{"items":[]}`, "invalid", config.Finger, 401)
			}
			post(`{"items":[]}`, config.Key, "wrong-finger", 401)
			post(`{"items":[`+item+`]}`, config.Key, config.Finger, 200)
			got := readChannelTasks(t, server.URL, source.ChannelID())
			if len(got) != 1 || got[0].ID != "new" || got[0].Progress == nil || got[0].Progress.Current != 0 || got[0].Progress.Total == nil || *got[0].Progress.Total != 0 {
				t.Fatalf("valid zero progress: %+v", got)
			}
			if got := readChannelTasks(t, server.URL, other.ChannelID()); len(got) != 1 || got[0].ID != "other" {
				t.Fatalf("spoofed identity changed target: %+v", got)
			}
			post(`{"items":[`+strings.Replace(item, `"running"`, `"succeeded"`, 1)+`]}`, config.Key, config.Finger, 200)
			post(`{"items":[`+strings.Replace(item, `"running"`, `"succeeded"`, 1)+`]}`, config.Key, config.Finger, 200)
			post(`{"items":[`+item+`]}`, config.Key, config.Finger, 400)
			if got := readChannelTasks(t, server.URL, source.ChannelID()); got[0].State != "succeeded" {
				t.Fatal("finished report revived")
			}
			denied := &Service{channels: channels}
			deniedAuth, err := auth.New(baseconf.AuthConfig{CookieName: "denied-tasks"}, "", auth.Verifiers{Bearer: func(context.Context, string) (*auth.Principal, error) {
				return &auth.Principal{Kind: auth.APIKey, Subject: "denied", APIKeyID: "denied"}, nil
			}})
			if err != nil {
				t.Fatal(err)
			}
			for _, suffix := range []string{"/tasks"} {
				recorder := httptest.NewRecorder()
				request := httptest.NewRequest("GET", "/api/v1/channels/"+source.ChannelID()+suffix, nil)
				router := gin.New()
				request.Header.Set("Authorization", "Bearer denied")
				router.GET("/api/v1/channels/:channelID"+suffix, deniedAuth.Middleware(), func(c *gin.Context) {

					if suffix == "" {
						denied.handleChannel(c)
					} else {
						denied.handleChannelTasks(c)
					}
				})
				router.ServeHTTP(recorder, request)
				if recorder.Code != 403 {
					t.Fatalf("denied read %s: %d %s", suffix, recorder.Code, recorder.Body)
				}
			}
		})
	}
}
