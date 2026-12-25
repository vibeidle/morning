package channel

import (
	"net/netip"
	"testing"
)

func TestFileRedirectAddresses(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"127.0.0.1", "::1", "::ffff:127.0.0.1", "10.0.0.1", "169.254.169.254", "100.64.1.1", "192.0.2.1", "198.18.0.1", "2001:db8::1", "64:ff9b::7f00:1", "fe80::1%eth0", "2606:4700:4700::1111%eth0", "ff02::1"} {
		if publicFileIP(netip.MustParseAddr(raw)) {
			t.Errorf("accepted %s", raw)
		}
	}
	if !publicFileIP(netip.MustParseAddr("8.8.8.8")) {
		t.Fatal("public address rejected")
	}
}
