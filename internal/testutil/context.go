// Package testutil provides shared test lifecycle helpers.
package testutil

import (
	"context"
	"testing"
	"time"
)

// Context inherits test cancellation and reserves the smaller of 30s or half
// the remaining package budget for cleanup. With at least 60s remaining, the
// full 30s covers Channel shutdown (10s), process shutdown (15s), then other cleanup.
// Short budgets cannot guarantee that worst-case 25s shutdown; later calls get
// later deadlines, but never outlive the package deadline.
// With -timeout=0, waits are unbounded by explicit caller choice.
// Call only outside synctest bubbles, whose clock and deadlock detection differ.
func Context(t *testing.T) context.Context {
	t.Helper()
	ctx := t.Context()
	if deadline, ok := t.Deadline(); ok {
		margin := min(30*time.Second, max(0, time.Until(deadline)/2))
		ctx, cancel := context.WithDeadline(ctx, deadline.Add(-margin))
		t.Cleanup(cancel)
		return ctx
	}
	return ctx
}
