package agentchannel

import (
	"context"
	json "encoding/json/v2"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/vibeidle/morning/internal/morningcli/scan"
	"github.com/vibeidle/morning/internal/morningcli/store"
	"github.com/vibeidle/morning/pkg/channel"
	"github.com/vibeidle/morning/pkg/channel/model"
)

type indexSource struct {
	once    sync.Once
	entered chan struct{}
	release chan struct{}
}

func (*indexSource) Agent() string        { return "claude" }
func (*indexSource) WatchPaths() []string { return nil }
func (*indexSource) Discover(context.Context) (scan.DiscoveryResult, error) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	return scan.DiscoveryResult{
		Groups: []scan.Group{
			{Key: "g1", OwnerID: "claude:g1", ModTime: t0.Add(time.Second)},
			{Key: "g2", OwnerID: "claude:g2", ModTime: t0},
		},
	}, nil
}
func (*indexSource) DiscoverPlaceholder(context.Context, scan.Group) *store.SessionPlaceholder {
	return nil
}
func (*indexSource) ResolveFiles(context.Context, []string) ([]scan.Group, error) { return nil, nil }
func (*indexSource) ResolveOwner(context.Context, string) (scan.Group, bool, error) {
	return scan.Group{}, false, nil
}
func (s *indexSource) ParseGroup(ctx context.Context, g scan.Group, _ *scan.ParseContext) (scan.ParseResult, error) {
	if g.Key == "g2" {
		s.once.Do(func() { close(s.entered) })
		select {
		case <-ctx.Done():
			return scan.ParseResult{}, ctx.Err()
		case <-s.release:
		}
	}
	return scan.ParseResult{Unchanged: true}, nil
}
func (*indexSource) EvictGroup(string) {}

// TestIndexTaskTracksBackfillToReady runs serially because startMorning sets MORNING_HOME.
func TestIndexTaskTracksBackfillToReady(t *testing.T) {
	origin := startMorning(t)
	key := operatorKey(t, origin)
	home := t.TempDir()
	local, reader := openIndex(t, home)
	service, err := New(Options{Agent: "claude", Home: home, Server: origin, APIKey: "api-key", AccountID: testScope, Reader: reader})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- service.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	waitFor(t, 3*time.Second, "Channel online", func() bool { return service.State().Phase == channel.PhaseOnline })
	id := channelID(t, origin, key)
	source := &indexSource{entered: make(chan struct{}), release: make(chan struct{})}
	scheduler := scan.NewScheduler(local, []scan.Provider{source}, nil, nil, scan.RealClock{}, zerolog.Nop())
	scanned := make(chan error, 1)
	go func() { scanned <- scheduler.Poll(ctx, scan.ModeActive) }()
	<-source.entered
	reported := make(chan struct{})
	go func() { ReportIndex(ctx, service, scheduler, "Claude Code"); close(reported) }()
	check := func(state string, current float64) bool {
		status, raw := apiDo(t, origin, bearer(key), http.MethodGet, "/api/v1/channels/"+id+"/tasks", "")
		if status != 200 {
			t.Fatalf("tasks HTTP %d: %s", status, raw)
		}
		var response struct {
			Items []model.Task `json:"items"`
		}
		if err := json.Unmarshal(raw, &response); err != nil {
			t.Fatal(err)
		}
		for _, task := range response.Items {
			if task.Type == "index" && task.State == state && task.Progress != nil && task.Progress.Current == current && task.Progress.Total != nil && *task.Progress.Total == 2 {
				return true
			}
		}
		return false
	}
	waitFor(t, 3*time.Second, "running index progress", func() bool { return check("running", 1) })
	close(source.release)
	if err := <-scanned; err != nil {
		t.Fatal(err)
	}
	waitFor(t, 3*time.Second, "succeeded index progress", func() bool { return check("succeeded", 2) })
	<-reported
	if state, _ := scheduler.Status(); state != scan.StateReady {
		t.Fatalf("index state=%s", state)
	}
}
