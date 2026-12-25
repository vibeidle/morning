package network

import (
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

var (
	fakeIPRange = netip.MustParsePrefix("198.18.0.0/15")
	cgnatRange  = netip.MustParsePrefix("100.64.0.0/10")
)

type ifaceAddr struct {
	Name   string
	Prefix netip.Prefix
}

func systemInterfaceAddrs() []ifaceAddr {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var out []ifaceAddr
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, raw := range addrs {
			ipNet, ok := raw.(*net.IPNet)
			if !ok {
				continue
			}
			addr, ok := netip.AddrFromSlice(ipNet.IP)
			if !ok {
				continue
			}
			addr = addr.Unmap()
			if !addr.Is4() {
				continue
			}
			ones, bits := ipNet.Mask.Size()
			if bits == 128 && ones >= 96 {
				ones -= 96
				bits = 32
			}
			if bits != 32 {
				continue
			}
			out = append(out, ifaceAddr{Name: iface.Name, Prefix: netip.PrefixFrom(addr, ones)})
		}
	}
	return out
}

func lanHostsAt(addrs []ifaceAddr) []string {
	primary := make([]ifaceAddr, 0, len(addrs))
	for _, a := range addrs {
		if !hostOnlyBridge(a.Name) {
			primary = append(primary, a)
		}
	}
	if hosts := lanHostsOf(primary); len(hosts) > 0 {
		return hosts
	}
	return lanHostsOf(addrs)
}

func lanHostsOf(addrs []ifaceAddr) []string {
	seen := make(map[netip.Addr]struct{}, len(addrs))
	var home, near, far []string
	for _, a := range addrs {
		if !a.Prefix.IsValid() {
			continue
		}
		ip := a.Prefix.Addr().Unmap()
		if !ip.Is4() || !ip.IsGlobalUnicast() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || fakeIPRange.Contains(ip) {
			continue
		}
		if isSubnetBoundary(ip, a.Prefix.Bits()) {
			continue
		}
		if _, dup := seen[ip]; dup {
			continue
		}
		seen[ip] = struct{}{}
		switch {
		case ip.IsPrivate():
			home = append(home, ip.String())
		case cgnatRange.Contains(ip):
			near = append(near, ip.String())
		default:
			far = append(far, ip.String())
		}
	}
	return slices.Concat(home, near, far)
}

func isSubnetBoundary(ip netip.Addr, bits int) bool {
	if bits < 0 || bits >= 31 {
		return false
	}
	raw := ip.As4()
	v := uint32(raw[0])<<24 | uint32(raw[1])<<16 | uint32(raw[2])<<8 | uint32(raw[3])
	hostMask := uint32(1)<<(32-bits) - 1
	host := v & hostMask
	return host == 0 || host == hostMask
}

func hostOnlyBridge(name string) bool {
	switch name {
	case "docker0", "docker_gwbridge", "cni0", "kube-bridge", "vEthernet (Default Switch)":
		return true
	}
	if id, ok := strings.CutPrefix(name, "br-"); ok {
		return len(id) == 12 && strings.Trim(id, "0123456789abcdef") == ""
	}
	if rawNum, ok := strings.CutPrefix(name, "bridge"); ok && rawNum != "" && strings.Trim(rawNum, "0123456789") == "" {
		n, err := strconv.Atoi(rawNum)
		return err == nil && n >= 100
	}
	for _, prefix := range []string{"cni-podman", "podman", "virbr", "lxcbr", "lxdbr", "incusbr", "vboxnet", "vmnet", "flannel."} {
		if n, ok := strings.CutPrefix(name, prefix); ok && n != "" && strings.Trim(n, "0123456789") == "" {
			return true
		}
	}
	for _, prefix := range []string{"VirtualBox Host-Only Network", "VMware Network Adapter VMnet", "vEthernet (WSL"} {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

func isWildcardHost(host string) bool {
	if host == "" {
		return true
	}
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.IsUnspecified()
}

func isLoopbackOrigin(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if host == "localhost" {
		return true
	}
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.IsLoopback()
}
