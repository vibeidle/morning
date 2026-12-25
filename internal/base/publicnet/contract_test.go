package publicnet

import (
	"context"
	"encoding/binary"
	json "encoding/json/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vibeidle/morning/pkg/channel"
	channelhttp "github.com/vibeidle/morning/pkg/channel/http"
	channelmodel "github.com/vibeidle/morning/pkg/channel/model"
	"github.com/vibeidle/morning/pkg/errors"
)

// TestPublicNetworkContractParity locks the public-network download policy shared between
// publicnet.Client and channel.Service.OpenFile without exporting internal SDK helpers
// or touching any external network.
// Runs serially because it temporarily overrides net.DefaultResolver.
func TestPublicNetworkContractParity(t *testing.T) {
	ipVectors := []struct {
		name string
		addr string
		want bool
	}{
		{"ipv4_loopback_start", "127.0.0.1", false},
		{"ipv4_loopback_end", "127.255.255.254", false},
		{"ipv6_loopback", "::1", false},
		{"rfc1918_10_start", "10.0.0.1", false},
		{"rfc1918_10_end", "10.255.255.254", false},
		{"rfc1918_172_start", "172.16.0.1", false},
		{"rfc1918_172_end", "172.31.255.254", false},
		{"rfc1918_192_start", "192.168.0.1", false},
		{"rfc1918_192_end", "192.168.255.254", false},
		{"ipv6_ula_fc00", "fc00::1", false},
		{"ipv6_ula_fd00", "fd12:3456:789a::1", false},
		{"ipv4_link_local_metadata", "169.254.169.254", false},
		{"ipv4_link_local_start", "169.254.0.1", false},
		{"ipv6_link_local", "fe80::1", false},
		{"ipv6_link_local_zone", "fe80::1%eth0", false},
		{"cgnat_start", "100.64.0.1", false},
		{"cgnat_end", "100.127.255.254", false},
		{"mapped_loopback", "::ffff:127.0.0.1", false},
		{"mapped_rfc1918_10", "::ffff:10.0.0.1", false},
		{"mapped_rfc1918_192", "::ffff:192.168.1.1", false},
		{"mapped_cgnat", "::ffff:100.64.0.1", false},
		{"mapped_link_local", "::ffff:169.254.169.254", false},
		{"mapped_public_dns", "::ffff:8.8.8.8", true},
		{"mapped_public_cf", "::ffff:1.1.1.1", true},
		{"ipv4_unspecified", "0.0.0.0", false},
		{"ipv4_this_network", "0.1.2.3", false},
		{"ietf_protocol_assignments", "192.0.0.1", false},
		{"test_net_1", "192.0.2.1", false},
		{"6to4_relay_anycast", "192.88.99.1", false},
		{"benchmark_start", "198.18.0.1", false},
		{"benchmark_end", "198.19.255.254", false},
		{"test_net_2", "198.51.100.1", false},
		{"test_net_3", "203.0.113.1", false},
		{"ipv4_multicast", "224.0.0.1", false},
		{"ipv4_reserved", "240.0.0.1", false},
		{"ipv4_broadcast", "255.255.255.255", false},
		{"ipv6_unspecified", "::", false},
		{"nat64_well_known_loopback", "64:ff9b::7f00:1", false},
		{"nat64_well_known_public", "64:ff9b::8.8.8.8", false},
		{"ipv6_ietf_protocol", "2001::1", false},
		{"ipv6_documentation", "2001:db8::1", false},
		{"ipv6_6to4", "2002::1", false},
		{"ipv6_documentation_3fff", "3fff::1", false},
		{"ipv6_discard_only", "100::1", false},
		{"ipv6_multicast", "ff02::1", false},
		{"public_cloudflare_v4", "1.1.1.1", true},
		{"public_google_v4", "8.8.8.8", true},
		{"public_before_cgnat", "100.63.255.255", true},
		{"public_after_cgnat", "100.128.0.1", true},
		{"public_before_172_private", "172.15.255.255", true},
		{"public_after_172_private", "172.32.0.1", true},
		{"public_before_benchmark", "198.17.255.255", true},
		{"public_after_benchmark", "198.20.0.1", true},
		{"public_cloudflare_v6", "2606:4700:4700::1111", true},
		{"public_google_v6", "2001:4860:4860::8888", true},
		{"public_ripe_v6", "2a00:1450:4001:81f::200e", true},
	}

	hostVectors := []struct {
		name             string
		host             string
		addrs            []string
		wantDownload     bool
		wantPublishValid bool
	}{
		{"lowercase_public_v4", "s3.example.com", []string{"8.8.8.8"}, true, true},
		{"uppercase_public_v4", "S3.EXAMPLE.COM", []string{"8.8.8.8"}, true, true},
		{"mixed_case_public_v6", "Mixed.Case.Example.Test", []string{"2606:4700:4700::1111"}, true, true},
		{"trailing_dot_uppercase_public", "CDN.EXAMPLE.COM.", []string{"1.1.1.1"}, true, true},
		{"uppercase_resolving_private", "S3-PRIVATE.EXAMPLE.COM", []string{"10.0.0.1"}, false, true},
		{"mixed_dual_stack_leak", "Dual.Stack.Example.Test", []string{"8.8.8.8", "10.0.0.1"}, false, true},
		{"uppercase_resolving_nat64", "NAT64.EXAMPLE.COM", []string{"64:ff9b::8.8.8.8"}, false, true},
		{"uppercase_localhost", "LOCALHOST", []string{"127.0.0.1"}, false, false},
		{"mixed_case_sub_localhost", "Sub.LocalHost", []string{"127.0.0.1"}, false, false},
		{"trailing_dot_localhost", "LOCALHOST.", []string{"127.0.0.1"}, false, false},
	}

	dnsRecords := make(map[string][]netip.Addr)
	targetURLs := make(map[string]string)
	const fid = "file_0000000000e008000000000000"

	for _, tc := range ipVectors {
		ip := netip.MustParseAddr(tc.addr)
		ref := "media://" + fid + "/ip-" + tc.name
		if ip.Zone() != "" {
			escaped := strings.ReplaceAll(tc.addr, "%", "%25")
			targetURLs[ref] = "http://[" + escaped + "]:99999/file"
			continue
		}
		host := strings.ReplaceAll(tc.name, "_", "-") + ".ip.example.test"
		dnsRecords[host] = []netip.Addr{ip}
		targetURLs[ref] = "http://" + host + ":99999/file"
	}
	for _, tc := range hostVectors {
		key := strings.ToLower(strings.TrimSuffix(tc.host, "."))
		addrs := make([]netip.Addr, len(tc.addrs))
		for i, raw := range tc.addrs {
			addrs[i] = netip.MustParseAddr(raw)
		}
		dnsRecords[key] = addrs
		ref := "media://" + fid + "/host-" + tc.name
		targetURLs[ref] = "http://" + tc.host + ":99999/file"
	}

	dnsAddr := startTestDNSServer(t, dnsRecords)
	prevResolver := net.DefaultResolver
	net.DefaultResolver = &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: time.Second}).DialContext(ctx, "udp", dnsAddr)
		},
	}
	t.Cleanup(func() { net.DefaultResolver = prevResolver })

	morning := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/files" {
			http.NotFound(w, r)
			return
		}
		var req channelmodel.FileResolveRequest
		if err := json.UnmarshalRead(r.Body, &req); err != nil || len(req.Refs) != 1 {
			t.Errorf("bad resolve request: %v", err)
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		ref := req.Refs[0]
		target, ok := targetURLs[ref]
		if !ok {
			t.Errorf("unexpected file ref: %s", ref)
			http.NotFound(w, r)
			return
		}
		channelhttp.WriteResponse(w, r, http.StatusOK, channelhttp.Response{
			Code: channelhttp.CodeOK,
			Data: channelmodel.FileResolveResponse{
				Items: []channelmodel.FileResolveItem{{Ref: ref, URL: target}},
			},
		})
	}))
	defer morning.Close()

	sdk, err := channel.New(channel.Config{
		MorningURL: morning.URL,
		Info:       channelmodel.Info{ChannelType: "mock", AccountID: "contract"},
	})
	if err != nil {
		t.Fatal(err)
	}
	client := Client(2*time.Second, nil)
	defer client.CloseIdleConnections()

	assertDecision := func(t *testing.T, label string, err error, wantAllow bool) bool {
		t.Helper()
		if err == nil {
			t.Fatalf("%s: unexpectedly connected to offline invalid port", label)
		}
		denied := errors.Is(err, errors.ErrPermissionDenied)
		addrErr, isAddrErr := errors.AsType[*net.AddrError](err)
		allowedToDial := !denied && isAddrErr && addrErr.Err == "invalid port"
		if !denied && !allowedToDial {
			t.Fatalf("%s: unexpected error neither ErrPermissionDenied nor post-policy invalid-port dial: %v", label, err)
		}
		gotAllow := allowedToDial
		if gotAllow != wantAllow {
			t.Errorf("%s: allow=%v, want %v (err=%v)", label, gotAllow, wantAllow, err)
		}
		return gotAllow
	}

	checkParity := func(t *testing.T, ref, targetURL string, wantAllow bool) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, targetURL, nil)
		if err != nil {
			t.Fatalf("NewRequest(%q): %v", targetURL, err)
		}
		resp, internalErr := client.Do(req)
		if resp != nil {
			resp.Body.Close()
		}
		gotInternal := assertDecision(t, "publicnet.Client("+targetURL+")", internalErr, wantAllow)

		body, _, sdkErr := sdk.OpenFile(t.Context(), ref, nil)
		if body != nil {
			body.Close()
		}
		gotSDK := assertDecision(t, "channel.Service.OpenFile("+targetURL+")", sdkErr, wantAllow)

		if gotInternal != gotSDK {
			t.Errorf("parity drift for %s: publicnet.Client=%v vs channel.Service.OpenFile=%v", targetURL, gotInternal, gotSDK)
		}
	}

	for _, tc := range ipVectors {
		t.Run("ip/"+tc.name, func(t *testing.T) {
			ip := netip.MustParseAddr(tc.addr)
			if got := PublicAddress(ip); got != tc.want {
				t.Errorf("publicnet.PublicAddress(%s) = %v, want %v", tc.addr, got, tc.want)
			}
			ref := "media://" + fid + "/ip-" + tc.name
			checkParity(t, ref, targetURLs[ref], tc.want)
		})
	}

	for _, tc := range hostVectors {
		t.Run("host/"+tc.name, func(t *testing.T) {
			if got := ValidPublicHost(tc.host); got != tc.wantPublishValid {
				t.Errorf("ValidPublicHost(%q) = %v, want %v", tc.host, got, tc.wantPublishValid)
			}
			ref := "media://" + fid + "/host-" + tc.name
			checkParity(t, ref, targetURLs[ref], tc.wantDownload)
		})
	}
}

func startTestDNSServer(t *testing.T, records map[string][]netip.Addr) string {
	t.Helper()
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Go(func() {
		buf := make([]byte, 512)
		for {
			n, addr, err := conn.ReadFrom(buf)
			if err != nil {
				return
			}
			if resp := buildDNSResponse(buf[:n], records); len(resp) > 0 {
				_, _ = conn.WriteTo(resp, addr)
			}
		}
	})
	t.Cleanup(func() {
		_ = conn.Close()
		wg.Wait()
	})
	return conn.LocalAddr().String()
}

const (
	dnsTypeA         uint16 = 1
	dnsTypeAAAA      uint16 = 28
	dnsRCodeNXDomain uint16 = 3
)

func buildDNSResponse(req []byte, records map[string][]netip.Addr) []byte {
	if len(req) < 12 {
		return nil
	}
	pos := 12
	var labels []string
	for pos < len(req) {
		l := int(req[pos])
		pos++
		if l == 0 {
			break
		}
		if pos+l > len(req) {
			return nil
		}
		labels = append(labels, string(req[pos:pos+l]))
		pos += l
	}
	if pos+4 > len(req) {
		return nil
	}
	qType := binary.BigEndian.Uint16(req[pos : pos+2])
	qEnd := pos + 4
	qName := strings.ToLower(strings.Join(labels, "."))

	addrs, found := records[qName]
	var answers []byte
	var anCount uint16
	if found {
		for _, ip := range addrs {
			switch qType {
			case dnsTypeA:
				if ip.Is4() {
					raw := ip.As4()
					answers = append(answers, 0xc0, 0x0c, 0x00, 0x01, 0x00, 0x01, 0x00, 0x00, 0x00, 0x3c, 0x00, 0x04)
					answers = append(answers, raw[:]...)
					anCount++
				}
			case dnsTypeAAAA:
				if ip.Is6() {
					raw := ip.As16()
					answers = append(answers, 0xc0, 0x0c, 0x00, 0x1c, 0x00, 0x01, 0x00, 0x00, 0x00, 0x3c, 0x00, 0x10)
					answers = append(answers, raw[:]...)
					anCount++
				}
			}
		}
	}

	flags := uint16(0x8400) | (uint16(req[2]&0x01) << 8)
	if !found {
		flags |= dnsRCodeNXDomain
	}
	resp := make([]byte, 12, qEnd+len(answers))
	copy(resp[0:2], req[0:2])
	binary.BigEndian.PutUint16(resp[2:4], flags)
	binary.BigEndian.PutUint16(resp[4:6], 1)
	binary.BigEndian.PutUint16(resp[6:8], anCount)
	resp = append(resp, req[12:qEnd]...)
	resp = append(resp, answers...)
	return resp
}
