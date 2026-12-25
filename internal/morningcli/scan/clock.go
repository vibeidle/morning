package scan

import "time"

// Clock supplies time and periodic signals for scheduling; tests can inject a manually advanced clock.
type Clock interface {
	// Now returns the current time, used only for observation.
	Now() time.Time
	// NewTicker creates a periodic signal; the caller must Stop it.
	NewTicker(d time.Duration) Ticker
}

// Ticker is a periodic signal created by Clock.
type Ticker interface {
	// C returns the read-only channel carrying periodic signals.
	C() <-chan time.Time
	// Stop stops the signal and releases resources.
	Stop()
}

// RealClock uses standard-library time and is used by the production daemon.
type RealClock struct{}

// Now returns the current local time.
func (RealClock) Now() time.Time { return time.Now() }

// NewTicker adapts a standard-library ticker.
func (RealClock) NewTicker(d time.Duration) Ticker { return realTicker{ticker: time.NewTicker(d)} }

type realTicker struct{ ticker *time.Ticker }

func (t realTicker) C() <-chan time.Time { return t.ticker.C }
func (t realTicker) Stop()               { t.ticker.Stop() }
