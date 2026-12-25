package channel

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"math"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	channelhttp "github.com/vibeidle/morning/pkg/channel/http"
	"github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/errors"
	"github.com/vibeidle/morning/pkg/tunnel"
)

func TestTaskValidationAndRetention(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		service, err := New(Config{MorningURL: "http://localhost", Info: model.Info{ChannelType: "fixture", AccountID: "tasks"}})
		if err != nil {
			t.Fatal(err)
		}
		task, err := service.StartTask(model.Task{ID: "done", Type: "send", Title: "Send", State: "pending"})
		if err != nil {
			t.Fatal(err)
		}
		if err := task.Update("running", nil, ""); err != nil {
			t.Fatal(err)
		}
		if err := task.Update("pending", nil, ""); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("running regressed: %v", err)
		}
		if err := task.Update("succeeded", nil, ""); err != nil {
			t.Fatal(err)
		}
		if _, err := service.StartTask(model.Task{ID: "done", Type: "send", Title: "Send", State: "pending"}); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("finished ID reused before retention: %v", err)
		}
		time.Sleep(FinishedTaskRetention)
		if _, err := service.StartTask(model.Task{ID: "done", Type: "send", Title: "Next send", State: "pending"}); err != nil {
			t.Fatalf("expired outcome retained: %v", err)
		}
		if err := task.Update("running", nil, ""); !errors.Is(err, errors.ErrNotFound) {
			t.Fatalf("expired handle changed replacement: %v", err)
		}
	})
}

func TestTaskInputLimits(t *testing.T) {
	t.Parallel()
	source, err := New(Config{MorningURL: "http://localhost", Info: model.Info{ChannelType: "fixture", AccountID: "tasks"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*model.Task){
		func(v *model.Task) { v.ID = strings.Repeat("x", 129) }, func(v *model.Task) { v.Type = strings.Repeat("x", 65) },
		func(v *model.Task) { v.Title = strings.Repeat("界", 86) }, func(v *model.Task) { v.Message = strings.Repeat("x", 1025) },
		func(v *model.Task) { v.State = "unknown" }, func(v *model.Task) { v.Progress = &model.TaskProgress{Current: -1} },
		func(v *model.Task) { v.Progress = &model.TaskProgress{Current: math.NaN()} }, func(v *model.Task) { v.Progress = &model.TaskProgress{Total: new(math.Inf(1))} },
		func(v *model.Task) { v.Progress = &model.TaskProgress{Unit: strings.Repeat("x", 33)} },
	} {
		v := model.Task{ID: "id", Type: "index", Title: "Index", State: "running"}
		change(&v)
		if _, err := source.StartTask(v); !errors.Is(err, errors.ErrInvalidArgument) {
			t.Fatalf("invalid task accepted: %+v %v", v, err)
		}
	}
	for i := range MaxTasks {
		if _, err := source.StartTask(model.Task{ID: fmt.Sprintf("task-%d", i), Type: strings.Repeat("x", 64), Title: strings.Repeat("x", 256), Message: strings.Repeat("x", 1024), State: "pending", Progress: &model.TaskProgress{Current: 0, Total: new(0.0), Unit: strings.Repeat("x", 32)}}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := source.StartTask(model.Task{ID: "overflow", Type: "index", Title: "Index", State: "running"}); !errors.Is(err, errors.ErrInvalidArgument) {
		t.Fatalf("list limit ignored: %v", err)
	}
}

// taskPipeListener keeps SDK transport timers inside the virtual-clock bubble.
type taskPipeListener struct {
	incoming chan net.Conn
	closed   chan struct{}
}

func (l *taskPipeListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.incoming:
		return conn, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}
func (l *taskPipeListener) Close() error {
	select {
	case <-l.closed:
	default:
		close(l.closed)
	}
	return nil
}
func (l *taskPipeListener) Addr() net.Addr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 80} }

func TestTaskReportsCoalesceAndExpireWithoutNewUpdates(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		reports := make(chan []model.Task, 8)
		incoming := &taskPipeListener{incoming: make(chan net.Conn), closed: make(chan struct{})}
		var streams sync.WaitGroup
		server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/channel":
				channelhttp.Write(w, r, model.Registration{ChannelID: "ch_0000000000e008000000000001", HeartbeatIntervalSeconds: 30, HeartbeatTimeoutSeconds: 90}, nil)
			case "/api/channel/heartbeat":
				channelhttp.Write(w, r, model.HeartbeatResponse{Alive: true}, nil)
			case "/api/channel/tunnel":
				session, err := tunnel.Upgrade(w, r)
				if err != nil {
					t.Error(err)
					return
				}
				upstream := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var snapshot struct {
						Items []model.Task `json:"items"`
					}
					if r.URL.Path != "/api/channel/tasks" {
						t.Errorf("unexpected upstream path %s", r.URL.Path)
					}
					if err := json.UnmarshalRead(r.Body, &snapshot); err != nil {
						t.Error(err)
					}
					reports <- snapshot.Items
					channelhttp.Write(w, r, nil, nil)
				})}
				streams.Go(func() { defer session.Close(); defer upstream.Close(); _ = session.Serve(upstream) })
			default:
				http.NotFound(w, r)
			}
		})}
		serving := make(chan struct{})
		go func() { defer close(serving); _ = server.Serve(incoming) }()
		source, err := New(Config{MorningURL: "http://fixture", Info: model.Info{ChannelType: "fixture", AccountID: "tasks"}})
		if err != nil {
			t.Fatal(err)
		}
		source.http.Transport = &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			a, b := net.Pipe()
			select {
			case incoming.incoming <- a:
				return b, nil
			case <-ctx.Done():
				a.Close()
				b.Close()
				return nil, ctx.Err()
			}
		}}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- source.Run(ctx) }()
		defer func() {
			cancel()
			if err := <-done; err != nil {
				t.Error(err)
			}
			server.Close()
			<-serving
			streams.Wait()
		}()
		synctest.Wait()
		task, err := source.StartTask(model.Task{ID: "idx", Type: "index", Title: "Index", State: "running"})
		if err != nil {
			t.Fatal(err)
		}
		for i := range 40 {
			if err := task.Update("running", &model.TaskProgress{Current: float64(i + 1), Total: new(100.0)}, ""); err != nil {
				t.Fatal(err)
			}
		}
		synctest.Wait()
		select {
		case <-reports:
			t.Fatal("progress was sent before the coalescing window")
		default:
		}
		time.Sleep(TaskReportDelay)
		synctest.Wait()
		got := <-reports
		if len(got) != 1 || got[0].Progress.Current != 40 {
			t.Fatalf("latest coalesced progress: %+v", got)
		}
		select {
		case <-reports:
			t.Fatal("progress burst produced redundant snapshots")
		default:
		}
		if err := task.Update("succeeded", nil, ""); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		time.Sleep(TaskReportDelay)
		synctest.Wait()
		got = <-reports
		if len(got) != 1 || got[0].State != "succeeded" {
			t.Fatalf("outcome not reported: %+v", got)
		}
		time.Sleep(FinishedTaskRetention - TaskReportDelay - time.Millisecond)
		if _, err := source.StartTask(model.Task{ID: "next", Type: "send", Title: "Next", State: "pending"}); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		time.Sleep(time.Millisecond)
		synctest.Wait()
		got = <-reports
		if len(got) != 1 || got[0].ID != "next" {
			t.Fatalf("new work postponed the earlier expiry: %+v", got)
		}
		quiet, err := source.StartTask(model.Task{ID: "quiet", Type: "send", Title: "Quiet", State: "running"})
		if err != nil {
			t.Fatal(err)
		}
		if err := quiet.Update("succeeded", nil, ""); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		time.Sleep(TaskReportDelay)
		synctest.Wait()
		got = <-reports
		if len(got) != 2 || got[1].State != "succeeded" {
			t.Fatalf("quiet outcome missing: %+v", got)
		}
		time.Sleep(FinishedTaskRetention)
		synctest.Wait()
		got = <-reports
		if len(got) != 1 || got[0].ID != "next" {
			t.Fatalf("finished outcome retained without updates: %+v", got)
		}
	})
}
