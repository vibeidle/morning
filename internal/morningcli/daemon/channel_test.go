package daemon

import (
	"testing"

	"github.com/vibeidle/morning/internal/morningcli/ipc"
	channelpkg "github.com/vibeidle/morning/pkg/channel"
)

// TestChannelComponentMapping verifies that SDK connection phases map directly to status components.
func TestChannelComponentMapping(t *testing.T) {
	t.Parallel()
	cases := []struct {
		state channelpkg.ConnectionState
		want  string
	}{
		{channelpkg.ConnectionState{Phase: channelpkg.PhaseConnecting}, ipc.ChannelConnecting},
		{channelpkg.ConnectionState{Phase: channelpkg.PhaseOnline}, ipc.ChannelOnline},
		{channelpkg.ConnectionState{Phase: channelpkg.PhaseConflict, Error: "conflict"}, ipc.ChannelConflict},
		{channelpkg.ConnectionState{Phase: channelpkg.PhaseAuthFailed, Error: "auth"}, ipc.ChannelAuthFailed},
		{channelpkg.ConnectionState{Phase: channelpkg.PhaseOffline, Error: "offline"}, ipc.ChannelOffline},
		{channelpkg.ConnectionState{}, ipc.ChannelOffline},
	}
	for _, item := range cases {
		component := channelComponent(item.state)
		if component.State != item.want {
			t.Fatalf("state %q => %q, want %q", item.state.Phase, component.State, item.want)
		}
		if component.Detail != item.state.Error {
			t.Fatalf("state %q detail = %q, want %q", item.state.Phase, component.Detail, item.state.Error)
		}
	}
}
