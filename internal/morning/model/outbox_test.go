package model

import (
	"testing"
	"time"
)

func TestOutboxSendStatusAtBoundary(t *testing.T) {
	t.Parallel()
	now := time.Now()
	if got := OutboxSendStatus(&now, now); got != OutboxStatusPending {
		t.Fatalf("send at now: got %s, want pending", got)
	}
	if got := OutboxSendStatus(new(now.Add(time.Nanosecond)), now); got != OutboxStatusScheduled {
		t.Fatalf("send just after now: got %s, want scheduled", got)
	}
}
