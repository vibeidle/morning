package channel

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"

	channelhttp "github.com/vibeidle/morning/pkg/channel/http"
	"github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestSocketTargetValidation(t *testing.T) {
	t.Parallel()
	for _, target := range []string{"unix://relative", "unix:relative", "unix:///", "unix:///socket?query", "unix://user@/socket", "http://host/path"} {
		if _, err := New(Config{MorningURL: target, Info: model.Info{ChannelType: "fixture", AccountID: "one"}}); err == nil {
			t.Fatalf("accepted %q", target)
		}
	}
}

func TestLocalMediaCredentials(t *testing.T) {
	t.Parallel()
	parent := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/files":
			channelhttp.Write(w, r, model.FileResolveResponse{Items: []model.FileResolveItem{{Ref: "media://" + "file_0000000000e008000000000000", URL: "/files/" + "file_0000000000e008000000000000"}}}, nil)
		case "/files/" + "file_0000000000e008000000000000":
			_, _ = io.WriteString(w, "hello")
		default:
			t.Error("unexpected local path", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	dir, err := os.MkdirTemp("", "socket-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "channel.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	parent.Listener.Close()
	parent.Listener = listener
	parent.Start()
	defer parent.Close()
	source, err := New(Config{MorningURL: "unix://" + path, Info: model.Info{ChannelType: "fixture", AccountID: "one"}})
	if err != nil {
		t.Fatal(err)
	}
	defer source.http.CloseIdleConnections()
	body, _, err := source.OpenFile(t.Context(), "media://"+"file_0000000000e008000000000000", func(context.Context, string) (io.ReadCloser, string, error) { return nil, "", ErrFileNotFound })
	if err != nil {
		t.Fatal(err)
	}
	defer body.Close()
	data, err := io.ReadAll(body)
	if err != nil || string(data) != "hello" {
		t.Fatal(string(data), err)
	}
}

type failedConnection struct{ attempts int }

func (f *failedConnection) RoundTrip(*http.Request) (*http.Response, error) {
	f.attempts++
	return nil, errors.ErrUnavailable
}

func TestSupervisedStartupFailure(t *testing.T) {
	t.Setenv("MORNING_CHANNEL_SUPERVISED", "1")
	synctest.Test(t, func(t *testing.T) {
		service, err := New(Config{MorningURL: "unix://" + filepath.Join(t.TempDir(), "missing.sock"), Info: model.Info{ChannelType: "fixture", AccountID: "startup"}})
		if err != nil {
			t.Fatal(err)
		}
		connection := &failedConnection{}
		service.http.Transport = connection
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- service.Run(ctx) }()
		synctest.Wait()
		if connection.attempts != 1 {
			t.Errorf("supervised child retried %d connection attempts", connection.attempts)
		}
		select {
		case err := <-done:
			if err == nil {
				t.Error("startup connection failure was hidden")
			}
		default:
			cancel()
			<-done
			t.Error("supervised Run remained active after startup failure")
		}
	})
}

func TestWriteExitError(t *testing.T) {
	t.Parallel()
	var output bytes.Buffer
	if err := WriteExitError(&output, errors.ErrUnavailable.New("Example failure.")); err != nil {
		t.Fatal(err)
	}
	if output.String() != `{"code":"common.unavailable","message":"Service is unavailable"}`+"\n" {
		t.Fatalf("diagnostic %q", output.String())
	}
}
