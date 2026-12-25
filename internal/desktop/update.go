package desktop

import (
	"context"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"

	"github.com/vibeidle/morning/internal/update"
	"github.com/vibeidle/morning/pkg/version"
)

// WebUpdateState describes the desktop updater state exposed to the trusted Web window.
type WebUpdateState struct {
	Status         string `json:"status"`
	CurrentVersion string `json:"currentVersion"`
	LatestVersion  string `json:"latestVersion,omitempty"`
	CheckedAt      string `json:"checkedAt,omitempty"`
	Error          string `json:"error,omitempty"`
	Supported      bool   `json:"supported"`
	CanRestart     bool   `json:"canRestart"`
}

type desktopUpdateCandidate struct {
	version string
	install func(context.Context) error
}

type desktopUpdateController struct {
	mu       sync.Mutex
	state    WebUpdateState
	inFlight bool
	done     chan struct{}
	now      func() time.Time
	check    func(context.Context) (*desktopUpdateCandidate, error)
	onReady  func()
	onError  func(error)
}

func newDesktopUpdateController(
	supported bool,
	currentVersion string,
	check func(context.Context) (*desktopUpdateCandidate, error),
	onReady func(),
	onError func(error),
) *desktopUpdateController {
	status := "idle"
	if !supported {
		status = "unsupported"
	}
	return &desktopUpdateController{
		state: WebUpdateState{
			Status:         status,
			CurrentVersion: currentVersion,
			Supported:      supported,
		},
		now:     time.Now,
		check:   check,
		onReady: onReady,
		onError: onError,
	}
}

func newLiveDesktopUpdateController(onError func(error)) *desktopUpdateController {
	target, err := update.Current()
	if runtime.GOOS == "windows" {
		return newWindowsDesktopUpdateController(target, err, update.NewClient, desktopUpdateTransport, version.Current(), onError)
	}
	supported := err == nil && target.Bundle != "" && mygo.Updater.Enabled()
	return newDesktopUpdateController(supported, version.Current(), func(ctx context.Context) (*desktopUpdateCandidate, error) {
		up, err := CheckUpdate(ctx)
		if err != nil || up == nil {
			return nil, err
		}
		return &desktopUpdateCandidate{
			version: up.Version,
			install: func(ctx context.Context) error { return up.Install(ctx, nil) },
		}, nil
	}, nil, onError)
}

func newWindowsDesktopUpdateController(
	target update.Target,
	resolveErr error,
	newClient func() *update.Client,
	transport func() http.RoundTripper,
	currentVersion string,
	onError func(error),
) *desktopUpdateController {
	client := newClient()
	supported := resolveErr == nil && client != nil && strings.TrimSpace(client.Key) != ""
	if supported && transport != nil {
		if tr := transport(); tr != nil {
			client.HTTP = &http.Client{Timeout: 10 * time.Minute, Transport: tr}
		}
	}
	return newDesktopUpdateController(supported, currentVersion, func(ctx context.Context) (*desktopUpdateCandidate, error) {
		rel, err := client.Check(ctx)
		if err != nil || rel == nil {
			return nil, err
		}
		return &desktopUpdateCandidate{
			version: rel.Version,
			install: func(ctx context.Context) error { return client.Install(ctx, rel, target) },
		}, nil
	}, nil, onError)
}

func (c *desktopUpdateController) setOnReady(fn func()) {
	c.mu.Lock()
	c.onReady = fn
	ready := c.state.CanRestart
	c.mu.Unlock()
	if ready && fn != nil {
		fn()
	}
}

func (c *desktopUpdateController) State() WebUpdateState {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.state
}

func (c *desktopUpdateController) CheckAndInstall(ctx context.Context) (WebUpdateState, bool, error) {
	c.mu.Lock()
	if !c.state.Supported {
		state := c.state
		c.mu.Unlock()
		return state, false, nil
	}
	if c.state.CanRestart {
		state := c.state
		c.mu.Unlock()
		return state, true, nil
	}
	if c.inFlight {
		wait := c.done
		c.mu.Unlock()
		select {
		case <-wait:
			c.mu.Lock()
			state := c.state
			c.mu.Unlock()
			return state, state.CanRestart, nil
		case <-ctx.Done():
			return c.State(), false, ctx.Err()
		}
	}
	prevStatus := c.state.Status
	c.inFlight = true
	done := make(chan struct{})
	c.done = done
	c.state.Status = "checking"
	c.state.Error = ""
	c.mu.Unlock()

	defer func() {
		c.mu.Lock()
		c.inFlight = false
		close(done)
		c.mu.Unlock()
	}()

	candidate, err := c.check(ctx)
	if err != nil {
		if ctx.Err() != nil {
			c.mu.Lock()
			c.state.Status = prevStatus
			state := c.state
			c.mu.Unlock()
			return state, false, err
		}
		c.mu.Lock()
		c.state.Status = "error"
		c.state.Error = err.Error()
		c.state.CheckedAt = c.now().UTC().Format(time.RFC3339)
		state := c.state
		onError := c.onError
		c.mu.Unlock()
		if onError != nil {
			onError(err)
		}
		return state, false, err
	}
	if candidate == nil {
		c.mu.Lock()
		c.state.Status = "up_to_date"
		c.state.LatestVersion = ""
		c.state.Error = ""
		c.state.CheckedAt = c.now().UTC().Format(time.RFC3339)
		state := c.state
		c.mu.Unlock()
		return state, false, nil
	}

	c.mu.Lock()
	c.state.Status = "installing"
	c.state.LatestVersion = candidate.version
	c.state.Error = ""
	c.state.CheckedAt = c.now().UTC().Format(time.RFC3339)
	c.mu.Unlock()

	if err := candidate.install(ctx); err != nil {
		if ctx.Err() != nil {
			c.mu.Lock()
			c.state.Status = prevStatus
			state := c.state
			c.mu.Unlock()
			return state, false, err
		}
		c.mu.Lock()
		c.state.Status = "error"
		c.state.Error = err.Error()
		c.state.CheckedAt = c.now().UTC().Format(time.RFC3339)
		state := c.state
		onError := c.onError
		c.mu.Unlock()
		if onError != nil {
			onError(err)
		}
		return state, false, err
	}

	c.mu.Lock()
	c.state.Status = "ready_to_restart"
	c.state.LatestVersion = candidate.version
	c.state.Error = ""
	c.state.CanRestart = true
	c.state.CheckedAt = c.now().UTC().Format(time.RFC3339)
	state := c.state
	onReady := c.onReady
	c.mu.Unlock()
	if onReady != nil {
		onReady()
	}
	return state, true, nil
}

// CheckUpdate uses mygo's signed bundle protocol, also outside the desktop event loop.
func CheckUpdate(ctx context.Context) (*mygo.Update, error) {
	mygo.App.SetVersion(version.Current())
	return mygo.Updater.Check(ctx)
}

func backgroundUpdates(ctx context.Context, controller *desktopUpdateController) {
	if controller == nil || !controller.State().Supported {
		return
	}
	runUpdateChecks(ctx, 6*time.Hour, func(ctx context.Context) (bool, error) {
		_, installed, err := controller.CheckAndInstall(ctx)
		return installed, err
	}, func() {}, func(error) {})
}

func runUpdateChecks(ctx context.Context, interval time.Duration, check func(context.Context) (bool, error), ready func(), report func(error)) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		attempt, cancel := context.WithTimeout(ctx, 10*time.Minute)
		installed, err := check(attempt)
		cancel()
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			report(err)
		}
		if installed {
			ready()
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
