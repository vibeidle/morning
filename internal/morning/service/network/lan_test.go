package network

import (
	"context"
	"maps"
	"net/netip"
	"slices"
	"testing"

	"github.com/vibeidle/morning/internal/morning/model"
)

func mustIfaceAddr(name, cidr string) ifaceAddr {
	return ifaceAddr{Name: name, Prefix: netip.MustParsePrefix(cidr)}
}

func TestLANHostsSelectionAndFiltering(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		addrs []ifaceAddr
		want  []string
	}{
		{
			name: "macos mixed ethernet tailscale surge tun and vm bridges",
			addrs: []ifaceAddr{
				mustIfaceAddr("utun5", "198.18.0.1/15"),
				mustIfaceAddr("en8", "10.0.0.23/22"),
				mustIfaceAddr("utun4", "100.64.2.15/32"),
				mustIfaceAddr("bridge100", "192.168.50.3/23"),
				mustIfaceAddr("bridge101", "192.168.61.0/24"),
				mustIfaceAddr("bridge102", "192.168.62.0/24"),
				mustIfaceAddr("bridge103", "192.168.63.0/24"),
			},
			want: []string{"10.0.0.23", "100.64.2.15"},
		},
		{
			name: "ordering private then cgnat then public with dedup",
			addrs: []ifaceAddr{
				mustIfaceAddr("eth0", "203.0.113.10/24"),
				mustIfaceAddr("utun4", "100.64.1.5/32"),
				mustIfaceAddr("en0", "192.168.1.20/24"),
				mustIfaceAddr("en8", "10.0.0.23/22"),
				mustIfaceAddr("en8", "10.0.0.23/22"),
				mustIfaceAddr("eth1", "8.8.4.4/24"),
			},
			want: []string{"192.168.1.20", "10.0.0.23", "100.64.1.5", "203.0.113.10", "8.8.4.4"},
		},
		{
			name: "bridge0 preserved alongside tailscale while bridge100 demoted",
			addrs: []ifaceAddr{
				mustIfaceAddr("utun4", "100.64.2.15/32"),
				mustIfaceAddr("bridge0", "192.168.2.1/24"),
				mustIfaceAddr("bridge100", "192.168.50.3/23"),
			},
			want: []string{"192.168.2.1", "100.64.2.15"},
		},
		{
			name: "windows wsl virtual switch demoted while external switch kept",
			addrs: []ifaceAddr{
				mustIfaceAddr("vEthernet (WSL (Hyper-V firewall))", "172.25.16.1/20"),
				mustIfaceAddr("vEthernet (Default Switch)", "172.20.0.1/20"),
				mustIfaceAddr("vEthernet (External)", "192.168.1.50/24"),
				mustIfaceAddr("VirtualBox Host-Only Network #2", "192.168.56.1/24"),
				mustIfaceAddr("VMware Network Adapter VMnet8", "192.168.100.1/24"),
			},
			want: []string{"192.168.1.50"},
		},
		{
			name: "docker and linux host bridges",
			addrs: []ifaceAddr{
				mustIfaceAddr("docker0", "172.17.0.1/16"),
				mustIfaceAddr("br-0123456789ab", "172.18.0.1/16"),
				mustIfaceAddr("virbr0", "192.168.122.1/24"),
				mustIfaceAddr("br0", "192.168.10.2/24"),
			},
			want: []string{"192.168.10.2"},
		},
		{
			name: "fallback to bridge addresses when no primary interface exists",
			addrs: []ifaceAddr{
				mustIfaceAddr("docker0", "172.17.0.1/16"),
				mustIfaceAddr("bridge100", "192.168.50.3/23"),
				mustIfaceAddr("bridge101", "192.168.61.0/24"),
				mustIfaceAddr("bridge101", "192.168.61.255/24"),
			},
			want: []string{"172.17.0.1", "192.168.50.3"},
		},
		{
			name: "filters fake ip loopback link-local ipv6 and subnet boundaries",
			addrs: []ifaceAddr{
				mustIfaceAddr("utun5", "198.18.0.1/15"),
				mustIfaceAddr("utun6", "198.19.255.254/15"),
				mustIfaceAddr("lo0", "127.0.0.1/8"),
				mustIfaceAddr("en0", "169.254.1.2/16"),
				mustIfaceAddr("en0", "fe80::1/64"),
				mustIfaceAddr("en0", "192.168.1.0/24"),
				mustIfaceAddr("en0", "192.168.1.255/24"),
				mustIfaceAddr("en1", "192.168.1.1/31"),
			},
			want: []string{"192.168.1.1"},
		},
		{
			name: "only fake ip returns empty",
			addrs: []ifaceAddr{
				mustIfaceAddr("utun5", "198.18.0.1/15"),
			},
			want: nil,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := lanHostsAt(tc.addrs)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("lanHostsAt = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestOfflineStartupToggleAndLiveRefresh(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	var currentAddrs []ifaceAddr
	settings := &inMemorySettings{values: map[string]string{
		"httpEnabled": "true",
		"lanSharing":  "true",
	}}

	s, err := New(ctx, settings, "127.0.0.1:5031", "", false, true)
	if err != nil {
		t.Fatalf("offline startup failed: %v", err)
	}
	s.hostAddrs = func() []ifaceAddr { return currentAddrs }
	ln := &fakeListener{listening: true}
	s.SetListener(ln)

	currentAddrs = []ifaceAddr{mustIfaceAddr("utun5", "198.18.0.1/15")}
	got := s.State()
	if !got.HTTPEnabled || !got.Enabled || len(got.LANURLs) != 0 || got.PublicURL != "http://127.0.0.1:5031" {
		t.Fatalf("offline state = %+v, want empty LANURLs and loopback PublicURL", got)
	}

	if err := s.SetEnabled(ctx, false); err != nil {
		t.Fatalf("disable LAN while offline: %v", err)
	}
	if err := s.SetEnabled(ctx, true); err != nil {
		t.Fatalf("enable LAN while offline: %v", err)
	}
	if got := s.State(); len(got.LANURLs) != 0 || got.PublicURL != "http://127.0.0.1:5031" {
		t.Fatalf("re-enabled offline state = %+v", got)
	}

	currentAddrs = []ifaceAddr{
		mustIfaceAddr("utun5", "198.18.0.1/15"),
		mustIfaceAddr("en8", "10.0.0.23/22"),
		mustIfaceAddr("utun4", "100.64.2.15/32"),
		mustIfaceAddr("bridge100", "192.168.50.3/23"),
	}
	got = s.State()
	wantURLs := []string{"http://10.0.0.23:5031", "http://100.64.2.15:5031"}
	if !slices.Equal(got.LANURLs, wantURLs) || got.PublicURL != wantURLs[0] {
		t.Fatalf("recovered state = %+v, want LANURLs=%v PublicURL=%q", got, wantURLs, wantURLs[0])
	}
}

func TestExplicitPublicURLAndHostVariants(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	t.Run("explicit loopback publicURL keeps LANURLs empty", func(t *testing.T) {
		t.Parallel()
		s, err := New(ctx, emptySettings{}, "0.0.0.0:5031", "http://127.0.0.1:5031", true, false)
		if err != nil {
			t.Fatal(err)
		}
		got := s.State()
		if got.PublicURL != "http://127.0.0.1:5031" || len(got.LANURLs) != 0 {
			t.Fatalf("loopback publicURL state = %+v", got)
		}
	})

	t.Run("explicit wildcard IPv6 zero form without publicURL derives LANURLs", func(t *testing.T) {
		t.Parallel()
		s, err := New(ctx, emptySettings{}, "[0:0:0:0:0:0:0:0]:5031", "", true, false)
		if err != nil {
			t.Fatal(err)
		}
		s.hostAddrs = func() []ifaceAddr {
			return []ifaceAddr{mustIfaceAddr("en8", "10.0.0.23/22")}
		}
		got := s.State()
		if !got.ReadOnly || !got.Enabled || got.PublicURL != "http://10.0.0.23:5031" || !slices.Equal(got.LANURLs, []string{"http://10.0.0.23:5031"}) {
			t.Fatalf("wildcard IPv6 state = %+v", got)
		}
	})

	t.Run("explicit concrete host skips interface scan", func(t *testing.T) {
		t.Parallel()
		s, err := New(ctx, emptySettings{}, "10.0.0.23:5031", "", true, false)
		if err != nil {
			t.Fatal(err)
		}
		scanned := false
		s.hostAddrs = func() []ifaceAddr {
			scanned = true
			return nil
		}
		got := s.State()
		if scanned || got.PublicURL != "http://10.0.0.23:5031" || !slices.Equal(got.LANURLs, []string{"http://10.0.0.23:5031"}) {
			t.Fatalf("concrete host state = %+v scanned=%v", got, scanned)
		}
	})

	t.Run("HTTP off and local scope skip interface scan", func(t *testing.T) {
		t.Parallel()
		s, err := New(ctx, emptySettings{}, "127.0.0.1:5031", "", false, true)
		if err != nil {
			t.Fatal(err)
		}
		scanned := false
		s.hostAddrs = func() []ifaceAddr {
			scanned = true
			return nil
		}
		s.SetListener(&fakeListener{})
		if got := s.State(); scanned || got.PublicURL != "" || len(got.LANURLs) != 0 {
			t.Fatalf("HTTP off state = %+v scanned=%v", got, scanned)
		}
		if err := s.SetConfig(ctx, model.NetworkPatch{HTTPEnabled: new(true), Enabled: new(false)}); err != nil {
			t.Fatal(err)
		}
		if got := s.State(); scanned || got.PublicURL != "http://127.0.0.1:5031" || len(got.LANURLs) != 0 {
			t.Fatalf("local scope state = %+v scanned=%v", got, scanned)
		}
	})
}

type inMemorySettings struct {
	values map[string]string
}

func (m *inMemorySettings) Get(ctx context.Context, key string) (string, error) {
	if v, ok := m.values[key]; ok {
		return v, nil
	}
	return emptySettings{}.Get(ctx, key)
}

func (m *inMemorySettings) GetBool(_ context.Context, key string, fallback bool) (bool, error) {
	v, ok := m.values[key]
	if !ok {
		return fallback, nil
	}
	return v == "true", nil
}

func (m *inMemorySettings) SetMany(_ context.Context, values map[string]string) error {
	if m.values == nil {
		m.values = make(map[string]string, len(values))
	}
	maps.Copy(m.values, values)
	return nil
}
