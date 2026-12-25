//go:build windows

package main

import (
	"testing"
	"time"
)

func TestWindowsTimezoneDatabase(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"Asia/Shanghai", "America/New_York", "Europe/London", "UTC"} {
		loc, err := time.LoadLocation(name)
		if err != nil {
			t.Fatalf("time.LoadLocation(%q) failed: %v", name, err)
		}
		if loc == nil || loc.String() != name {
			t.Fatalf("time.LoadLocation(%q) = %v, want %q", name, loc, name)
		}
	}
}
