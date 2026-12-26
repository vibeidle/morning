package http

import (
	"bytes"
	"encoding/json/v2"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
	sdk "github.com/vibeidle/morning/pkg/channel"
	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestChannelTasksSDKReuseAfterRetention(t *testing.T) {
	if testing.Short() {
		t.Skip("integration: SDK and SQLite")
	}
	t.Parallel()
	channels, server, _, service := socketFixture(t)
	blocked, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	releaseReport := sync.OnceFunc(func() { close(release) })
	defer releaseReport()
	type observed struct {
		status int
		body   string
	}
	replacement := make(chan observed, 1)
	upstream := service.channelHandler()
	channels.SetHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/channel/tasks" {
			upstream.ServeHTTP(w, r)
			return
		}
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(raw))
		var snapshot struct {
			Items []channelmodel.Task `json:"items"`
		}
		if err := json.Unmarshal(raw, &snapshot); err != nil {
			t.Error(err)
			return
		}
		hasGate, isReplacement := false, false
		for _, task := range snapshot.Items {
			hasGate = hasGate || task.ID == "gate"
			isReplacement = isReplacement || task.ID == "reused" && task.Title == "Second run"
		}
		if hasGate {
			once.Do(func() {
				close(blocked)
				select {
				case <-release:
				case <-r.Context().Done():
				}
			})
		}
		rec := httptest.NewRecorder()
		upstream.ServeHTTP(rec, r)
		maps.Copy(w.Header(), rec.Header())
		w.WriteHeader(rec.Code)
		_, _ = w.Write(rec.Body.Bytes())
		if isReplacement {
			select {
			case replacement <- observed{rec.Code, rec.Body.String()}:
			case <-r.Context().Done():
			}
		}
	}))
	source, err := sdk.New(sdk.Config{MorningURL: server.URL, Key: "binding", Info: channelmodel.Info{ChannelType: "fixture", AccountID: "reuse"}})
	if err != nil {
		t.Fatal(err)
	}
	runTaskSource(t, channels, source)
	start := func(id, title, state string) *sdk.Task {
		t.Helper()
		task, err := source.StartTask(channelmodel.Task{ID: id, Type: "index", Title: title, State: state})
		if err != nil {
			t.Fatal(err)
		}
		return task
	}
	old := start("reused", "First run", "running")
	if err := old.Update("succeeded", nil, ""); err != nil {
		t.Fatal(err)
	}
	taskEventually(t, func() bool {
		items := readChannelTasks(t, server.URL, source.ChannelID())
		return len(items) == 1 && items[0].State == "succeeded"
	})
	gate := start("gate", "Concurrent work", "pending")
	select {
	case <-blocked:
	case <-time.After(5 * time.Second):
		t.Fatal("report barrier not reached")
	}
	for i := range sdk.FinishedTaskLimit {
		task := start(fmt.Sprintf("done-%d", i), "Later outcome", "running")
		if err := task.Update("succeeded", nil, ""); err != nil {
			t.Fatal(err)
		}
	}
	current := start("reused", "Second run", "running")
	if err := current.Update("running", &channelmodel.TaskProgress{Current: 40, Total: new(100.0), Unit: "sessions"}, "Indexing"); err != nil {
		t.Fatal(err)
	}
	if err := gate.Update("running", &channelmodel.TaskProgress{Current: 2, Total: new(5.0), Unit: "steps"}, ""); err != nil {
		t.Fatal(err)
	}
	if err := old.Update("running", nil, ""); !errors.Is(err, errors.ErrNotFound) {
		t.Fatalf("old handle revived or changed replacement: %v", err)
	}
	releaseReport()
	select {
	case got := <-replacement:
		if got.status != 200 {
			t.Fatalf("valid reused task after SDK retention was rejected: status=%d body=%s", got.status, got.body)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("replacement snapshot not observed")
	}
	items := readChannelTasks(t, server.URL, source.ChannelID())
	find := func(id string) channelmodel.Task {
		t.Helper()
		i := slices.IndexFunc(items, func(v channelmodel.Task) bool { return v.ID == id })
		if i < 0 {
			t.Fatalf("task %q missing from snapshot: %+v", id, items)
		}
		return items[i]
	}
	got := find("reused")
	if got.Title != "Second run" || got.State != "running" || got.Progress == nil || got.Progress.Current != 40 || got.Progress.Total == nil || *got.Progress.Total != 100 || got.Progress.Unit != "sessions" || got.Message != "Indexing" {
		t.Fatalf("replacement not readable: %+v", got)
	}
	got = find("gate")
	if got.Title != "Concurrent work" || got.State != "running" || got.Progress == nil || got.Progress.Current != 2 || got.Progress.Total == nil || *got.Progress.Total != 5 || got.Progress.Unit != "steps" {
		t.Fatalf("concurrent progress lost: %+v", got)
	}
	if len(items) != sdk.FinishedTaskLimit+2 {
		t.Fatalf("other tasks lost from replacement snapshot: %+v", items)
	}
	for i := range sdk.FinishedTaskLimit {
		if got := find(fmt.Sprintf("done-%d", i)); got.State != "succeeded" {
			t.Fatalf("finished outcome lost: %+v", got)
		}
	}
	if !channels.IsOnline(base.ChannelID(source.ChannelID())) {
		t.Fatal("task replacement disconnected the Channel")
	}
	if err := current.Update("succeeded", nil, "Complete"); err != nil {
		t.Fatalf("replacement handle lost its connection: %v", err)
	}
	taskEventually(t, func() bool {
		items = readChannelTasks(t, server.URL, source.ChannelID())
		return slices.ContainsFunc(items, func(v channelmodel.Task) bool {
			return v.ID == "reused" && v.Title == "Second run" && v.State == "succeeded" && v.Message == "Complete"
		})
	})
	if err := current.Update("running", nil, ""); !errors.Is(err, errors.ErrConflict) {
		t.Fatalf("finished replacement revived: %v", err)
	}
}
