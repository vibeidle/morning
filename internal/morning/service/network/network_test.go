package network

import (
	"context"
	"maps"
	"os"
	"reflect"
	"slices"
	"testing"

	"gorm.io/gorm"

	"github.com/vibeidle/morning/internal/morning/db"
	"github.com/vibeidle/morning/internal/morning/db/dbtest"
	"github.com/vibeidle/morning/internal/morning/model"
	"github.com/vibeidle/morning/internal/morning/service/setting"
	"github.com/vibeidle/morning/pkg/database"
	"github.com/vibeidle/morning/pkg/database/databasetest"
	"github.com/vibeidle/morning/pkg/errors"
)

func TestMain(m *testing.M) {
	os.Exit(databasetest.Main(m, func(ctx context.Context, h *database.Handle) error { return db.New(h).Migrate(ctx) }))
}

type fakeListener struct {
	rebinds   []string
	stops     int
	rebindErr error
	stopErr   error
	listening bool
}

func (l *fakeListener) Rebind(_ context.Context, addr string, commit func() error) error {
	l.rebinds = append(l.rebinds, addr)
	if l.rebindErr != nil {
		return l.rebindErr
	}
	if err := commit(); err != nil {
		return err
	}
	l.listening = true
	return nil
}

func (l *fakeListener) StopListener(_ context.Context, commit func() error) error {
	l.stops++
	if l.stopErr != nil {
		return l.stopErr
	}
	if err := commit(); err != nil {
		return err
	}
	l.listening = false
	return nil
}

func (l *fakeListener) Listening() bool { return l.listening }

// Persistence and deployment precedence use real settings on both supported databases.
func TestSharingPersistence(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		settings := setting.New(store)
		open := func(explicit, desktopMode bool) (*Service, *fakeListener) {
			t.Helper()
			s, e := New(t.Context(), settings, "127.0.0.1:5031", "https://console.example", explicit, desktopMode)
			if e != nil {
				t.Fatal(e)
			}
			ln := &fakeListener{listening: s.State().HTTPEnabled}
			s.SetListener(ln)
			return s, ln
		}
		s, _ := open(false, false)
		if s.State().Enabled || !s.State().HTTPEnabled || s.State().CanToggleHTTP || s.State().Port != 5031 {
			t.Fatalf("server default state: %+v", s.State())
		}
		if err := s.SetConfig(t.Context(), model.NetworkPatch{HTTPEnabled: new(false)}); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("server allowed disabling HTTP: %v", err)
		}
		if err := s.SetEnabled(t.Context(), true); err != nil {
			t.Fatal(err)
		}
		s, _ = open(false, false)
		if !s.State().Enabled || s.Addr() != "0.0.0.0:5031" || s.PublicURL() != "https://console.example" {
			t.Fatalf("restart lost sharing: %+v %s", s.State(), s.Addr())
		}
		fixed, _ := open(true, false)
		if !fixed.State().ReadOnly || fixed.State().Enabled || !fixed.State().HTTPEnabled || fixed.State().CanToggleHTTP {
			t.Fatalf("explicit loopback lost precedence: %+v", fixed.State())
		}
		if err := fixed.SetEnabled(t.Context(), true); !errors.Is(err, errors.ErrConflict) {
			t.Fatalf("explicit override: %v", err)
		}
		if reopened, _ := open(false, false); !reopened.State().Enabled {
			t.Fatal("read-only operation changed saved preference")
		}
		if err := s.SetEnabled(t.Context(), false); err != nil {
			t.Fatal(err)
		}
		if reopened, _ := open(false, false); reopened.State().Enabled {
			t.Fatal("disabled state was not saved")
		}
		if err := h.Close(); err != nil {
			t.Fatal(err)
		}
		if err := s.SetEnabled(t.Context(), true); err == nil {
			t.Fatal("failed save reported success")
		}
		if s.State().Enabled {
			t.Fatal("failed save changed effective state")
		}
	})
}

func TestDesktopGatewayDefaultsPortAndRollbacks(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		settings := setting.New(store)
		openDesktop := func() (*Service, *fakeListener) {
			t.Helper()
			s, err := New(t.Context(), settings, "127.0.0.1:5031", "", false, true)
			if err != nil {
				t.Fatal(err)
			}
			ln := &fakeListener{listening: s.State().HTTPEnabled}
			s.SetListener(ln)
			return s, ln
		}

		s, ln := openDesktop()
		state := s.State()
		if state.HTTPEnabled || !state.CanToggleHTTP || state.Enabled || state.Port != 5031 || state.PublicURL != "" || state.ReadOnly {
			t.Fatalf("desktop default state = %+v", state)
		}

		for _, badPort := range []int{0, -1, 65536} {
			if err := s.SetConfig(t.Context(), model.NetworkPatch{Port: new(badPort)}); !errors.Is(err, errors.ErrInvalidArgument) {
				t.Fatalf("port %d: err = %v, want ErrInvalidArgument", badPort, err)
			}
		}

		if err := s.SetConfig(t.Context(), model.NetworkPatch{Port: new(5032), Enabled: new(true)}); err != nil {
			t.Fatalf("update while HTTP off: %v", err)
		}
		if len(ln.rebinds) != 0 || ln.stops != 0 {
			t.Fatalf("HTTP-off update touched listener: rebinds=%v stops=%d", ln.rebinds, ln.stops)
		}
		if got := s.State(); got.HTTPEnabled || !got.Enabled || got.Port != 5032 || got.PublicURL != "" {
			t.Fatalf("state after HTTP-off update = %+v", got)
		}

		s, ln = openDesktop()
		if got := s.State(); got.HTTPEnabled || !got.Enabled || got.Port != 5032 || got.PublicURL != "" {
			t.Fatalf("restarted desktop state = %+v", got)
		}

		ln.rebindErr = errors.ErrUnavailable.New("port busy")
		if err := s.SetConfig(t.Context(), model.NetworkPatch{HTTPEnabled: new(true), Enabled: new(false)}); !errors.Is(err, errors.ErrUnavailable) {
			t.Fatalf("failed bind error = %v", err)
		}
		if got := s.State(); got.HTTPEnabled || !got.Enabled || got.Port != 5032 {
			t.Fatalf("failed Rebind mutated state: %+v", got)
		}
		ln.rebindErr = nil

		if err := s.SetConfig(t.Context(), model.NetworkPatch{HTTPEnabled: new(true), Enabled: new(false)}); err != nil {
			t.Fatalf("enable HTTP: %v", err)
		}
		if len(ln.rebinds) != 2 || ln.rebinds[1] != "127.0.0.1:5032" {
			t.Fatalf("rebinds = %v", ln.rebinds)
		}
		if got := s.State(); !got.HTTPEnabled || got.Enabled || got.Port != 5032 || got.PublicURL != "http://127.0.0.1:5032" {
			t.Fatalf("enabled state = %+v", got)
		}

		s, ln = openDesktop()
		if got := s.State(); !got.HTTPEnabled || got.Enabled || got.Port != 5032 || got.PublicURL != "http://127.0.0.1:5032" || s.Addr() != "127.0.0.1:5032" {
			t.Fatalf("restarted enabled desktop state = %+v addr=%s", got, s.Addr())
		}

		if err := s.SetConfig(t.Context(), model.NetworkPatch{HTTPEnabled: new(false)}); err != nil {
			t.Fatalf("disable HTTP: %v", err)
		}
		if ln.stops != 1 || s.State().HTTPEnabled || s.State().PublicURL != "" {
			t.Fatalf("after disable: stops=%d state=%+v", ln.stops, s.State())
		}

		if err := s.SetConfig(t.Context(), model.NetworkPatch{HTTPEnabled: new(true)}); err != nil {
			t.Fatalf("re-enable HTTP: %v", err)
		}
		if err := h.Close(); err != nil {
			t.Fatal(err)
		}
		if err := s.SetConfig(t.Context(), model.NetworkPatch{HTTPEnabled: new(false)}); err == nil {
			t.Fatal("StopListener commit failure reported success")
		}
		if !s.State().HTTPEnabled || !ln.listening {
			t.Fatalf("StopListener commit failure altered state/listener: state=%+v listening=%v", s.State(), ln.listening)
		}
	})
}

// TestSetConfigMultiKeyAtomicPersistence verifies multi-key SetConfig persists atomically and rolls back all keys on partial DB write failure.
func TestSetConfigMultiKeyAtomicPersistence(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, h *database.Handle) {
		ctx := t.Context()
		settings := setting.New(store)
		keys := []string{"httpEnabled", "httpPort", "lanSharing"}
		openDesktop := func() (*Service, *fakeListener) {
			t.Helper()
			s, err := New(ctx, settings, "127.0.0.1:5031", "https://console.example", false, true)
			if err != nil {
				t.Fatal(err)
			}
			ln := &fakeListener{listening: s.State().HTTPEnabled}
			s.SetListener(ln)
			return s, ln
		}

		injected := errors.ErrInternal.New("second setting write failed")
		var writeCalls int
		failOnSecond := false
		if err := h.Write().Callback().Create().Before("gorm:create").Register("test:network-second-setting", func(tx *gorm.DB) {
			if tx.Statement.Table == "settings" && failOnSecond {
				writeCalls++
				if writeCalls == 2 {
					tx.AddError(injected)
				}
			}
		}); err != nil {
			t.Fatal(err)
		}

		s, ln := openDesktop()
		beforeState := s.State()
		writeCalls, failOnSecond = 0, true
		err := s.SetConfig(ctx, model.NetworkPatch{
			HTTPEnabled: new(true),
			Enabled:     new(true),
			Port:        new(5032),
		})
		failOnSecond = false
		if !errors.Is(err, injected) {
			t.Fatalf("rebind 2nd-key failure = %v, want %v (calls=%d)", err, injected, writeCalls)
		}
		if got, err := store.SettingValues(ctx, keys); err != nil || len(got) != 0 {
			t.Fatalf("rebind failure left partial DB settings: %v, err=%v", got, err)
		}
		if !reflect.DeepEqual(s.State(), beforeState) || ln.listening {
			t.Fatalf("rebind failure altered state/listener: state=%+v want=%+v listening=%v", s.State(), beforeState, ln.listening)
		}
		if restarted, _ := openDesktop(); !reflect.DeepEqual(restarted.State(), beforeState) {
			t.Fatalf("restart after rebind failure saw partial state: %+v want=%+v", restarted.State(), beforeState)
		}

		if err := s.SetConfig(ctx, model.NetworkPatch{
			HTTPEnabled: new(true),
			Enabled:     new(true),
			Port:        new(5032),
		}); err != nil {
			t.Fatalf("multi-key recovery failed: %v", err)
		}
		wantCommitted := map[string]string{
			"httpEnabled": "true",
			"httpPort":    "5032",
			"lanSharing":  "true",
		}
		if got, err := store.SettingValues(ctx, keys); err != nil || !maps.Equal(got, wantCommitted) {
			t.Fatalf("committed DB settings = %v, want %v, err=%v", got, wantCommitted, err)
		}
		if !ln.listening || len(ln.rebinds) != 2 || ln.rebinds[1] != "0.0.0.0:5032" {
			t.Fatalf("listener after recovery: listening=%v rebinds=%v", ln.listening, ln.rebinds)
		}
		s, ln = openDesktop()
		if got := s.State(); !got.HTTPEnabled || !got.Enabled || got.Port != 5032 || !ln.listening {
			t.Fatalf("restarted multi-key state = %+v listening=%v", got, ln.listening)
		}

		beforeStopState := s.State()
		writeCalls, failOnSecond = 0, true
		err = s.SetConfig(ctx, model.NetworkPatch{
			HTTPEnabled: new(false),
			Enabled:     new(false),
			Port:        new(5033),
		})
		failOnSecond = false
		if !errors.Is(err, injected) {
			t.Fatalf("stop 2nd-key failure = %v, want %v (calls=%d)", err, injected, writeCalls)
		}
		if got, err := store.SettingValues(ctx, keys); err != nil || !maps.Equal(got, wantCommitted) {
			t.Fatalf("stop failure left partial DB settings: %v, want %v, err=%v", got, wantCommitted, err)
		}
		if !reflect.DeepEqual(s.State(), beforeStopState) || !ln.listening {
			t.Fatalf("stop failure altered state/listener: state=%+v want=%+v listening=%v", s.State(), beforeStopState, ln.listening)
		}
		if restarted, _ := openDesktop(); !reflect.DeepEqual(restarted.State(), beforeStopState) {
			t.Fatalf("restart after stop failure saw partial state: %+v want=%+v", restarted.State(), beforeStopState)
		}

		if err := s.SetConfig(ctx, model.NetworkPatch{HTTPEnabled: new(false)}); err != nil {
			t.Fatalf("disable HTTP: %v", err)
		}
		wantOff := map[string]string{
			"httpEnabled": "false",
			"httpPort":    "5032",
			"lanSharing":  "true",
		}
		beforeOffState := s.State()
		rebindsBefore, stopsBefore := len(ln.rebinds), ln.stops
		writeCalls, failOnSecond = 0, true
		err = s.SetConfig(ctx, model.NetworkPatch{
			Enabled: new(false),
			Port:    new(5034),
		})
		failOnSecond = false
		if !errors.Is(err, injected) {
			t.Fatalf("http-off 2nd-key failure = %v, want %v (calls=%d)", err, injected, writeCalls)
		}
		if got, err := store.SettingValues(ctx, keys); err != nil || !maps.Equal(got, wantOff) {
			t.Fatalf("http-off failure left partial DB settings: %v, want %v, err=%v", got, wantOff, err)
		}
		if !reflect.DeepEqual(s.State(), beforeOffState) || ln.listening || len(ln.rebinds) != rebindsBefore || ln.stops != stopsBefore {
			t.Fatalf("http-off failure altered state/listener: state=%+v listening=%v rebinds=%d stops=%d", s.State(), ln.listening, len(ln.rebinds), ln.stops)
		}
		if restarted, _ := openDesktop(); !reflect.DeepEqual(restarted.State(), beforeOffState) {
			t.Fatalf("restart after http-off failure saw partial state: %+v want=%+v", restarted.State(), beforeOffState)
		}
	})
}

func TestExplicitWildcardStartsWithoutPublicURL(t *testing.T) {
	t.Parallel()
	settings := emptySettings{}
	dynamic, err := New(t.Context(), settings, "0.0.0.0:5031", "", true, false)
	if err != nil {
		t.Fatalf("wildcard listen without publicURL blocked startup: %v", err)
	}
	dynamic.hostAddrs = func() []ifaceAddr {
		return []ifaceAddr{mustIfaceAddr("en8", "10.0.0.23/22")}
	}
	if state := dynamic.State(); !state.ReadOnly || !state.Enabled || !state.HTTPEnabled || state.CanToggleHTTP || state.Port != 5031 || state.Reason == "" || state.PublicURL != "http://10.0.0.23:5031" || !slices.Equal(state.LANURLs, []string{"http://10.0.0.23:5031"}) {
		t.Fatalf("dynamic wildcard state: %+v", state)
	}
	s, err := New(t.Context(), settings, "0.0.0.0:5031", "https://console.example/", true, false)
	if err != nil {
		t.Fatal(err)
	}
	if state := s.State(); !state.ReadOnly || !state.Enabled || !state.HTTPEnabled || state.CanToggleHTTP || state.Port != 5031 || state.Reason == "" || state.PublicURL != "https://console.example" || !slices.Equal(state.LANURLs, []string{"https://console.example"}) {
		t.Fatalf("explicit publicURL state: %+v", state)
	}
}

type emptySettings struct{}

func (emptySettings) Get(context.Context, string) (string, error)         { return "", errors.ErrNotFound }
func (emptySettings) GetBool(context.Context, string, bool) (bool, error) { return false, nil }
func (emptySettings) SetMany(context.Context, map[string]string) error    { return nil }

type recordingSettings struct {
	calls []map[string]string
	err   error
}

func (r *recordingSettings) Get(context.Context, string) (string, error) {
	return "", errors.ErrNotFound
}
func (r *recordingSettings) GetBool(context.Context, string, bool) (bool, error) { return false, nil }
func (r *recordingSettings) SetMany(_ context.Context, values map[string]string) error {
	r.calls = append(r.calls, maps.Clone(values))
	return r.err
}

// TestSetConfigSingleSetManyCallAndStubFailure verifies SetConfig issues one SetMany batch for changed keys and preserves state/listener on stub failure.
func TestSetConfigSingleSetManyCallAndStubFailure(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	stub := &recordingSettings{}
	s, err := New(ctx, stub, "127.0.0.1:5031", "https://console.example", false, true)
	if err != nil {
		t.Fatal(err)
	}
	ln := &fakeListener{listening: false}
	s.SetListener(ln)

	if err := s.SetConfig(ctx, model.NetworkPatch{Port: new(5031)}); err != nil {
		t.Fatalf("no-op patch: %v", err)
	}
	if len(stub.calls) != 0 {
		t.Fatalf("no-op patch called SetMany: %v", stub.calls)
	}

	stubErr := errors.ErrInternal.New("batch persistence failed")
	stub.err = stubErr
	before := s.State()
	err = s.SetConfig(ctx, model.NetworkPatch{
		HTTPEnabled: new(true),
		Enabled:     new(true),
		Port:        new(5032),
	})
	if !errors.Is(err, stubErr) {
		t.Fatalf("stub failure = %v, want %v", err, stubErr)
	}
	wantBatch := map[string]string{
		"httpEnabled": "true",
		"httpPort":    "5032",
		"lanSharing":  "true",
	}
	if len(stub.calls) != 1 || !maps.Equal(stub.calls[0], wantBatch) {
		t.Fatalf("SetMany calls = %v, want single batch %v", stub.calls, wantBatch)
	}
	if !reflect.DeepEqual(s.State(), before) || ln.listening {
		t.Fatalf("stub failure altered state/listener: state=%+v want=%+v listening=%v", s.State(), before, ln.listening)
	}

	stub.err = nil
	if err := s.SetConfig(ctx, model.NetworkPatch{
		HTTPEnabled: new(true),
		Enabled:     new(true),
		Port:        new(5032),
	}); err != nil {
		t.Fatalf("stub recovery: %v", err)
	}
	if len(stub.calls) != 2 || !maps.Equal(stub.calls[1], wantBatch) {
		t.Fatalf("SetMany calls after recovery = %v", stub.calls)
	}
	if got := s.State(); !got.HTTPEnabled || !got.Enabled || got.Port != 5032 || !ln.listening {
		t.Fatalf("state after recovery = %+v listening=%v", got, ln.listening)
	}
}

// TestSetConfigRebindsWhenListenerNotListening verifies SetConfig does not short-circuit as a no-op when HTTP is enabled in state but the listener is not bound.
func TestSetConfigRebindsWhenListenerNotListening(t *testing.T) {
	t.Parallel()
	dbtest.Run(t, func(t *testing.T, store *db.Store, _ *database.Handle) {
		ctx := t.Context()
		settings := setting.New(store)
		initial, err := New(ctx, settings, "127.0.0.1:5031", "", false, true)
		if err != nil {
			t.Fatal(err)
		}
		initial.SetListener(&fakeListener{})
		if err := initial.SetConfig(ctx, model.NetworkPatch{HTTPEnabled: new(true), Port: new(5032)}); err != nil {
			t.Fatalf("enable HTTP: %v", err)
		}

		restarted, err := New(ctx, settings, "127.0.0.1:5031", "", false, true)
		if err != nil {
			t.Fatal(err)
		}
		ln := &fakeListener{listening: false}
		restarted.SetListener(ln)
		if state := restarted.State(); !state.HTTPEnabled || state.Enabled || state.Port != 5032 {
			t.Fatalf("restarted state = %+v, want HTTPEnabled=true Enabled=false Port=5032", state)
		}

		if err := restarted.SetConfig(ctx, model.NetworkPatch{HTTPEnabled: new(true)}); err != nil {
			t.Fatalf("recover unbound listener with same-value patch: %v", err)
		}
		if len(ln.rebinds) != 1 || ln.rebinds[0] != "127.0.0.1:5032" || !ln.listening {
			t.Fatalf("rebinds = %v listening=%v, want [127.0.0.1:5032] listening=true", ln.rebinds, ln.listening)
		}

		if err := restarted.SetConfig(ctx, model.NetworkPatch{HTTPEnabled: new(true)}); err != nil {
			t.Fatalf("no-op patch while already listening: %v", err)
		}
		if len(ln.rebinds) != 1 {
			t.Fatalf("already-listening same-value patch unexpectedly called Rebind: %v", ln.rebinds)
		}
	})
}
