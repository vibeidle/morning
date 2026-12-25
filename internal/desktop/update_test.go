package desktop

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json/v2"
	stderrors "errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/egoist/mygo"

	"github.com/vibeidle/morning/internal/update"
	"github.com/vibeidle/morning/pkg/version"
)

func TestCheckUpdateUsesBuildVersion(t *testing.T) {
	original := mygo.App.Version()
	t.Cleanup(func() { mygo.App.SetVersion(original) })
	mygo.App.SetVersion("v0.0.0-fixture")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := CheckUpdate(ctx); !stderrors.Is(err, mygo.ErrUpdatesDisabled) && !stderrors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if got, want := mygo.App.Version(), version.Current(); got != want {
		t.Fatalf("desktop update version = %q, want %q", got, want)
	}
}

func TestBackgroundUpdateSchedule(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		attempts := make(chan time.Time, 3)
		ready := make(chan struct{}, 1)
		reported := make(chan error, 1)
		done := make(chan struct{})
		start := time.Now()
		go func() {
			defer close(done)
			runUpdateChecks(ctx, 6*time.Hour, func(context.Context) (bool, error) {
				attempts <- time.Now()
				switch len(attempts) {
				case 1:
					return false, fmt.Errorf("offline")
				case 2:
					return false, nil
				default:
					return true, nil
				}
			}, func() { ready <- struct{}{} }, func(err error) { reported <- err })
		}()
		synctest.Wait()
		if len(attempts) != 1 || len(reported) != 1 {
			t.Fatal("missing startup check or failure")
		}
		time.Sleep(6 * time.Hour)
		synctest.Wait()
		if len(attempts) != 2 {
			t.Fatal("missing six-hour check")
		}
		time.Sleep(6 * time.Hour)
		<-done
		if len(ready) != 1 {
			t.Fatal("download not ready")
		}
		for i := range 3 {
			if got := (<-attempts).Sub(start); got != time.Duration(i)*6*time.Hour {
				t.Fatalf("check at %v", got)
			}
		}
	})
}

func TestBackgroundUpdateCancellation(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	started := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		runUpdateChecks(ctx, 6*time.Hour, func(ctx context.Context) (bool, error) { close(started); <-ctx.Done(); return false, ctx.Err() }, func() { t.Error("ready after cancellation") }, func(error) { t.Error("reported cancellation") })
	}()
	<-started
	cancel()
	<-done
}

func TestDesktopUpdateControllerTransitionsAndConcurrency(t *testing.T) {
	t.Parallel()

	t.Run("unsupported build stays unsupported without calling checker", func(t *testing.T) {
		called := false
		ctrl := newDesktopUpdateController(false, "(dev)", func(context.Context) (*desktopUpdateCandidate, error) {
			called = true
			return nil, nil
		}, nil, nil)
		state := ctrl.State()
		if state.Supported || state.Status != "unsupported" || state.CanRestart || state.CurrentVersion != "(dev)" {
			t.Fatalf("initial unsupported state = %+v", state)
		}
		got, installed, err := ctrl.CheckAndInstall(t.Context())
		if err != nil || installed || called || got.Status != "unsupported" {
			t.Fatalf("CheckAndInstall unsupported = (%+v, %v, %v), called=%v", got, installed, err, called)
		}
	})

	t.Run("up_to_date and error transitions", func(t *testing.T) {
		var reported error
		mode := "up_to_date"
		ctrl := newDesktopUpdateController(true, "v1.0.0", func(context.Context) (*desktopUpdateCandidate, error) {
			if mode == "error" {
				return nil, fmt.Errorf("offline")
			}
			return nil, nil
		}, nil, func(err error) { reported = err })

		state, installed, err := ctrl.CheckAndInstall(t.Context())
		if err != nil || installed || state.Status != "up_to_date" || state.CheckedAt == "" || state.CanRestart {
			t.Fatalf("up_to_date = (%+v, %v, %v)", state, installed, err)
		}

		mode = "error"
		state, installed, err = ctrl.CheckAndInstall(t.Context())
		if err == nil || installed || state.Status != "error" || state.Error != "offline" || reported == nil {
			t.Fatalf("error = (%+v, %v, %v) reported=%v", state, installed, err, reported)
		}
	})

	t.Run("concurrent clicks deduplicate install and enable restart once", func(t *testing.T) {
		var checks atomic.Int32
		var installs atomic.Int32
		var readies atomic.Int32
		entered := make(chan struct{})
		release := make(chan struct{})
		var observedInstalling atomic.Bool

		var ctrl *desktopUpdateController
		ctrl = newDesktopUpdateController(true, "v1.0.0", func(context.Context) (*desktopUpdateCandidate, error) {
			checks.Add(1)
			close(entered)
			<-release
			return &desktopUpdateCandidate{
				version: "v1.1.0",
				install: func(context.Context) error {
					installs.Add(1)
					if ctrl.State().Status == "installing" {
						observedInstalling.Store(true)
					}
					return nil
				},
			}, nil
		}, func() { readies.Add(1) }, nil)

		var wg sync.WaitGroup
		results := make([]WebUpdateState, 2)
		wg.Add(2)
		go func() {
			defer wg.Done()
			results[0], _, _ = ctrl.CheckAndInstall(t.Context())
		}()
		<-entered
		if got := ctrl.State().Status; got != "checking" {
			t.Fatalf("in-flight status = %q, want checking", got)
		}
		go func() {
			defer wg.Done()
			results[1], _, _ = ctrl.CheckAndInstall(t.Context())
		}()
		time.Sleep(15 * time.Millisecond)
		close(release)
		wg.Wait()

		if checks.Load() != 1 || installs.Load() != 1 || readies.Load() != 1 || !observedInstalling.Load() {
			t.Fatalf("counts checks=%d installs=%d readies=%d observedInstalling=%v", checks.Load(), installs.Load(), readies.Load(), observedInstalling.Load())
		}
		for i, state := range results {
			if state.Status != "ready_to_restart" || !state.CanRestart || state.LatestVersion != "v1.1.0" {
				t.Fatalf("result[%d] = %+v", i, state)
			}
		}

		again, installed, err := ctrl.CheckAndInstall(t.Context())
		if err != nil || !installed || again.Status != "ready_to_restart" || checks.Load() != 1 {
			t.Fatalf("second check after ready = (%+v, %v, %v) checks=%d", again, installed, err, checks.Load())
		}
	})
}

func TestWindowsDesktopUpdateController(t *testing.T) {
	t.Parallel()

	unsupported := newWindowsDesktopUpdateController(
		update.Target{Executable: filepath.Join(t.TempDir(), "morning.exe")},
		nil,
		func() *update.Client { return &update.Client{Key: ""} },
		nil,
		"v1.0.0",
		nil,
	)
	if unsupported.State().Supported || unsupported.State().Status != "unsupported" {
		t.Fatalf("empty key state = %+v, want unsupported", unsupported.State())
	}

	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	exe := filepath.Join(dir, "morning.exe")
	if err := os.WriteFile(exe, []byte("old-desktop-exe"), 0755); err != nil {
		t.Fatal(err)
	}
	payload := []byte("new-desktop-exe")
	sum := sha256.Sum256(payload)
	sums := fmt.Appendf(nil, "# morning v1.3.0\n%x  morning_windows_amd64.exe\n", sum)
	digest := sha256.Sum256(sums)
	sig := base64.StdEncoding.EncodeToString(ed25519.Sign(key, digest[:]))
	var base string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/latest":
			assets := []map[string]any{
				{"name": "SHA256SUMS", "browser_download_url": base + "/SHA256SUMS", "size": len(sums)},
				{"name": "SHA256SUMS.sig", "browser_download_url": base + "/SHA256SUMS.sig", "size": len(sig)},
				{"name": "morning_windows_amd64.exe", "browser_download_url": base + "/morning_windows_amd64.exe", "size": len(payload)},
			}
			if err := json.MarshalWrite(w, map[string]any{"tag_name": "v1.3.0", "assets": assets}); err != nil {
				t.Error(err)
			}
		case "/SHA256SUMS":
			_, _ = w.Write(sums)
		case "/SHA256SUMS.sig":
			_, _ = w.Write([]byte(sig))
		case "/morning_windows_amd64.exe":
			_, _ = w.Write(payload)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	base = server.URL

	transportUsed := false
	ctrl := newWindowsDesktopUpdateController(
		update.Target{Executable: exe},
		nil,
		func() *update.Client {
			return &update.Client{
				HTTP:    server.Client(),
				URL:     base + "/latest",
				Key:     base64.StdEncoding.EncodeToString(pub),
				Version: "v1.0.0",
				OS:      "windows",
				Arch:    "amd64",
			}
		},
		func() http.RoundTripper {
			transportUsed = true
			return server.Client().Transport
		},
		"v1.0.0",
		nil,
	)
	if !ctrl.State().Supported || !transportUsed {
		t.Fatalf("controller state=%+v transportUsed=%v", ctrl.State(), transportUsed)
	}
	state, installed, err := ctrl.CheckAndInstall(t.Context())
	if err != nil || !installed || state.Status != "ready_to_restart" || !state.CanRestart || state.LatestVersion != "v1.3.0" {
		t.Fatalf("CheckAndInstall = (%+v, %v, %v)", state, installed, err)
	}
	got, err := os.ReadFile(exe)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("updated exe = %q, %v", got, err)
	}
}
