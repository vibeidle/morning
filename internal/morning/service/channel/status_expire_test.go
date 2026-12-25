package channel

import (
	"testing"
	"time"

	base "github.com/vibeidle/morning/internal/base/model"
)

// AgeReadyHeartbeatForTest only compresses the timeout window of a real ready connection;
// it does not bypass any state transition or change ready/online.
func AgeReadyHeartbeatForTest(t *testing.T, m *Service, id base.ChannelID) {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	b := m.bindings[id]
	if b == nil || !b.ready || b.session == nil || b.session.IsClosed() {
		t.Fatal("heartbeat aging requires a real ready connection")
	}
	b.heartbeat = time.Now().Add(-HeartbeatTimeout)
}

// ExpireForTest lets a test ticker compress the scan interval without bypassing state transitions.
func ExpireForTest(m *Service, now time.Time) { m.expire(now) }
