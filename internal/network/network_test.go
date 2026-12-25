package network

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestInspectRecordedHost(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	r := newFixtureReader(root, map[string][]netip.Prefix{
		"enp3s0": {
			netip.MustParsePrefix("192.168.1.50/24"),
			netip.MustParsePrefix("192.168.1.50/24"), // duplicate should be compacted
			netip.MustParsePrefix("::ffff:192.168.1.51/120"),
			netip.MustParsePrefix("fe80::aabb:ccff:fedd:eeff/64"),
			netip.MustParsePrefix("2001:db8::50/64"),
		},
		"wlan0": {
			netip.MustParsePrefix("10.0.0.12/24"),
		},
		"tailscale0": {
			netip.MustParsePrefix("100.64.0.5/32"),
			netip.MustParsePrefix("fd7a:115c:a1e0::5/128"),
		},
		"lo": {
			netip.MustParsePrefix("127.0.0.1/8"),
		},
		"veth1234abc": {
			netip.MustParsePrefix("172.17.0.2/16"),
		},
	})

	// Hostname and running Avahi responder.
	writeFixture(t, filepath.Join(r.procDir, "sys/kernel/hostname"), "homeserver.lan\n")
	writeFixture(t, filepath.Join(r.runDir, "avahi-daemon/socket"), "")

	// Regular file in /sys/class/net (e.g. bonding_masters) must not become a phantom interface.
	writeFixture(t, filepath.Join(r.sysDir, "class/net/bonding_masters"), "bond0\n")

	// Physical ethernet interface
	writeFixture(t, filepath.Join(r.sysDir, "class/net/enp3s0/type"), "1\n")
	writeFixture(t, filepath.Join(r.sysDir, "class/net/enp3s0/operstate"), "up\n")
	writeFixture(t, filepath.Join(r.sysDir, "class/net/enp3s0/carrier"), "1\n")
	writeFixture(t, filepath.Join(r.sysDir, "class/net/enp3s0/speed"), "2500\n")
	writeFixture(t, filepath.Join(r.sysDir, "class/net/enp3s0/mtu"), "1500\n")
	writeFixture(t, filepath.Join(r.sysDir, "class/net/enp3s0/address"), "AA:BB:CC:DD:EE:FF\n")
	mustMkdir(t, filepath.Join(r.sysDir, "class/net/enp3s0/device"))

	// Wireless interface (unknown speed: -1)
	writeFixture(t, filepath.Join(r.sysDir, "class/net/wlan0/type"), "1\n")
	writeFixture(t, filepath.Join(r.sysDir, "class/net/wlan0/uevent"), "DEVTYPE=wlan\nINTERFACE=wlan0\n")
	writeFixture(t, filepath.Join(r.sysDir, "class/net/wlan0/operstate"), "down\n")
	writeFixture(t, filepath.Join(r.sysDir, "class/net/wlan0/carrier"), "0\n")
	writeFixture(t, filepath.Join(r.sysDir, "class/net/wlan0/speed"), "-1\n")
	writeFixture(t, filepath.Join(r.sysDir, "class/net/wlan0/mtu"), "1500\n")
	writeFixture(t, filepath.Join(r.sysDir, "class/net/wlan0/address"), "11:22:33:44:55:66\n")

	// Tunnel interface (tailscale0: ARPHRD_NONE, bogus TUN 10000 speed must be omitted, 4-byte all-zero address)
	writeFixture(t, filepath.Join(r.sysDir, "class/net/tailscale0/type"), "65534\n")
	writeFixture(t, filepath.Join(r.sysDir, "class/net/tailscale0/operstate"), "unknown\n")
	writeFixture(t, filepath.Join(r.sysDir, "class/net/tailscale0/carrier"), "1\n")
	writeFixture(t, filepath.Join(r.sysDir, "class/net/tailscale0/speed"), "10000\n")
	writeFixture(t, filepath.Join(r.sysDir, "class/net/tailscale0/mtu"), "1280\n")
	writeFixture(t, filepath.Join(r.sysDir, "class/net/tailscale0/address"), "00:00:00:00\n")

	// Loopback and Docker veth should be skipped.
	writeFixture(t, filepath.Join(r.sysDir, "class/net/lo/type"), "772\n")
	writeFixture(t, filepath.Join(r.sysDir, "class/net/veth1234abc/type"), "1\n")

	// IPv4 routes: two valid default routes, one RTF_REJECT default route, one subnet route.
	gw1 := encodeProcIPv4(netip.MustParseAddr("192.168.1.1"))
	gw2 := encodeProcIPv4(netip.MustParseAddr("10.0.0.1"))
	gwRej := encodeProcIPv4(netip.MustParseAddr("192.0.2.1"))
	writeFixture(t, filepath.Join(r.procDir, "net/route"), fmt.Sprintf(
		"Iface\tDestination\tGateway\tFlags\tRefCnt\tUse\tMetric\tMask\tMTU\tWindow\tIRTT\n"+
			"wlan0\t00000000\t%s\t0003\t0\t0\t600\t00000000\t0\t0\t0\n"+
			"enp3s0\t00000000\t%s\t0003\t0\t0\t100\t00000000\t0\t0\t0\n"+
			"enp3s0\t00000000\t%s\t0203\t0\t0\t50\t00000000\t0\t0\t0\n"+
			"enp3s0\t0001A8C0\t00000000\t0001\t0\t0\t100\t00FFFFFF\t0\t0\t0\n",
		gw2, gw1, gwRej,
	))

	// IPv6 routes: valid default gateway, RTF_REJECT, RTF_NONEXTHOP with next hop, source-specific route, non-default prefix.
	writeFixture(t, filepath.Join(r.procDir, "net/ipv6_route"), ""+
		"00000000000000000000000000000000 00 00000000000000000000000000000000 00 fe800000000000000000000000000099 0000000a 00000001 00000000 00000203 enp3s0\n"+
		"00000000000000000000000000000000 00 00000000000000000000000000000000 00 fe800000000000000000000000000088 0000000b 00000001 00000000 00200003 enp3s0\n"+
		"00000000000000000000000000000000 00 20010db8000000000000000000000000 30 fe800000000000000000000000000002 00000010 00000001 00000000 00000003 enp3s0\n"+
		"00000000000000000000000000000000 00 00000000000000000000000000000000 00 fe800000000000000000000000000001 00000064 00000001 00000000 00000003 enp3s0\n"+
		"20010db8000000000000000000000000 40 00000000000000000000000000000000 00 00000000000000000000000000000000 00000100 00000001 00000000 00000001 enp3s0\n",
	)

	// DNS via systemd-resolved stub with "search ." sentinel, falling back to upstream resolv.conf.
	writeFixture(t, filepath.Join(r.etcDir, "resolv.conf"), ""+
		"# stub\n"+
		"nameserver 127.0.0.53\n"+
		"search .\n",
	)
	writeFixture(t, filepath.Join(r.runDir, "systemd/resolve/resolv.conf"), ""+
		"nameserver 1.1.1.1 # cloudflare\n"+
		"nameserver 2606:4700:4700::1111\n"+
		"nameserver 1.1.1.1\n"+
		"search home.arpa\n",
	)

	got, err := r.inspect(context.Background())
	if err != nil {
		t.Fatalf("inspect: %v", err)
	}

	if got.Hostname != "homeserver.lan" {
		t.Errorf("Hostname = %q, want homeserver.lan", got.Hostname)
	}
	if got.MDNSHostname != "homeserver.local" {
		t.Errorf("MDNSHostname = %q, want homeserver.local", got.MDNSHostname)
	}

	// Interfaces sorted alphabetically, skipping lo, veth* and bonding_masters.
	if len(got.Interfaces) != 3 {
		t.Fatalf("len(Interfaces) = %d, want 3: %+v", len(got.Interfaces), got.Interfaces)
	}

	eth := got.Interfaces[0]
	if eth.Name != "enp3s0" || eth.Kind != "ethernet" || eth.State != "up" || !eth.LinkUp {
		t.Errorf("eth = %+v", eth)
	}
	if eth.MAC != "aa:bb:cc:dd:ee:ff" || eth.MTU != 1500 {
		t.Errorf("eth MAC/MTU = %q/%d", eth.MAC, eth.MTU)
	}
	if eth.SpeedMbps == nil || *eth.SpeedMbps != 2500 {
		t.Errorf("eth SpeedMbps = %v, want 2500", eth.SpeedMbps)
	}
	wantEthV4 := []netip.Prefix{
		netip.MustParsePrefix("192.168.1.50/24"),
		netip.MustParsePrefix("192.168.1.51/24"),
	}
	if !slices.Equal(eth.IPv4, wantEthV4) {
		t.Errorf("eth IPv4 = %v, want %v", eth.IPv4, wantEthV4)
	}
	if len(eth.IPv6) != 2 {
		t.Errorf("eth IPv6 = %v", eth.IPv6)
	}

	ts := got.Interfaces[1]
	if ts.Name != "tailscale0" || ts.Kind != "tunnel" || !ts.LinkUp || ts.MAC != "" || ts.SpeedMbps != nil {
		t.Errorf("tailscale0 = %+v", ts)
	}

	wifi := got.Interfaces[2]
	if wifi.Name != "wlan0" || wifi.Kind != "wifi" || wifi.State != "down" || wifi.LinkUp || wifi.SpeedMbps != nil {
		t.Errorf("wlan0 = %+v", wifi)
	}

	// Gateways sorted by family then metric; rejected, nonexthop, and source-specific routes excluded.
	wantGateways := []Gateway{
		{Family: "ipv4", Address: netip.MustParseAddr("192.168.1.1"), Interface: "enp3s0", Metric: 100},
		{Family: "ipv4", Address: netip.MustParseAddr("10.0.0.1"), Interface: "wlan0", Metric: 600},
		{Family: "ipv6", Address: netip.MustParseAddr("fe80::1"), Interface: "enp3s0", Metric: 100},
	}
	if !slices.Equal(got.Gateways, wantGateways) {
		t.Errorf("Gateways = %+v, want %+v", got.Gateways, wantGateways)
	}

	// DNS resolved past stub, deduplicated; upstream search used because stub had "search .".
	wantDNS := []netip.Addr{
		netip.MustParseAddr("1.1.1.1"),
		netip.MustParseAddr("2606:4700:4700::1111"),
	}
	if !slices.Equal(got.DNS, wantDNS) {
		t.Errorf("DNS = %v, want %v", got.DNS, wantDNS)
	}
	if !slices.Equal(got.SearchDomains, []string{"home.arpa"}) {
		t.Errorf("SearchDomains = %v, want [home.arpa]", got.SearchDomains)
	}
}

func TestNoAvahiNoMDNSHostname(t *testing.T) {
	t.Parallel()

	r := newFixtureReader(t.TempDir(), nil)
	writeFixture(t, filepath.Join(r.procDir, "sys/kernel/hostname"), "server\n")

	got, err := r.inspect(context.Background())
	if err != nil {
		t.Fatalf("inspect: %v", err)
	}
	if got.Hostname != "server" {
		t.Errorf("Hostname = %q, want server", got.Hostname)
	}
	if got.MDNSHostname != "" {
		t.Errorf("MDNSHostname = %q, want empty when Avahi is not running", got.MDNSHostname)
	}
}

func TestInspectMissingFilesLeavesFieldsOut(t *testing.T) {
	t.Parallel()

	// Empty directory: every /proc, /sys, /etc and /run file is missing.
	r := newFixtureReader(t.TempDir(), nil)
	r.hostname = func() (string, error) { return "", errors.New("no hostname") }
	r.ifaceAddrs = func() (map[string][]netip.Prefix, error) { return nil, errors.New("netlink unavailable") }

	got, err := r.inspect(context.Background())
	if err != nil {
		t.Fatalf("inspect on empty host: %v", err)
	}
	if got.Hostname != "" || got.MDNSHostname != "" {
		t.Errorf("expected empty hostnames, got %q / %q", got.Hostname, got.MDNSHostname)
	}
	if got.Interfaces == nil || len(got.Interfaces) != 0 {
		t.Errorf("Interfaces = %#v, want empty non-nil slice", got.Interfaces)
	}
	if got.Gateways == nil || len(got.Gateways) != 0 {
		t.Errorf("Gateways = %#v, want empty non-nil slice", got.Gateways)
	}
	if got.DNS == nil || len(got.DNS) != 0 {
		t.Errorf("DNS = %#v, want empty non-nil slice", got.DNS)
	}
	if got.SearchDomains == nil || len(got.SearchDomains) != 0 {
		t.Errorf("SearchDomains = %#v, want empty non-nil slice", got.SearchDomains)
	}
}

func TestAvahiCustomHostnameAndDomainWithComments(t *testing.T) {
	t.Parallel()

	r := newFixtureReader(t.TempDir(), nil)
	writeFixture(t, filepath.Join(r.procDir, "sys/kernel/hostname"), "debian\n")
	writeFixture(t, filepath.Join(r.runDir, "avahi-daemon/pid"), "1234\n")
	writeFixture(t, filepath.Join(r.etcDir, "avahi/avahi-daemon.conf"), ""+
		"[wide-area]\n"+
		"host-name=ignored\n"+
		"[server] # trailing section comment\n"+
		"# host-name=commented\n"+
		"host-name=MyAcasa # inline comment\n"+
		"domain-name=.home.local.\n",
	)

	got, err := r.inspect(context.Background())
	if err != nil {
		t.Fatalf("inspect: %v", err)
	}
	if got.MDNSHostname != "myacasa.home.local" {
		t.Errorf("MDNSHostname = %q, want myacasa.home.local", got.MDNSHostname)
	}
}

func TestResolvConfMultiServerDoesNotReplaceWithStubUpstream(t *testing.T) {
	t.Parallel()

	r := newFixtureReader(t.TempDir(), nil)
	writeFixture(t, filepath.Join(r.etcDir, "resolv.conf"), ""+
		"nameserver 127.0.0.53\n"+
		"nameserver 8.8.8.8\n",
	)
	writeFixture(t, filepath.Join(r.runDir, "systemd/resolve/resolv.conf"), ""+
		"nameserver 1.1.1.1\n",
	)

	got, err := r.inspect(context.Background())
	if err != nil {
		t.Fatalf("inspect: %v", err)
	}
	want := []netip.Addr{netip.MustParseAddr("127.0.0.53"), netip.MustParseAddr("8.8.8.8")}
	if !slices.Equal(got.DNS, want) {
		t.Errorf("DNS = %v, want %v", got.DNS, want)
	}
}

func TestResolvConfDomainTakesSingleName(t *testing.T) {
	t.Parallel()

	r := newFixtureReader(t.TempDir(), nil)
	writeFixture(t, filepath.Join(r.etcDir, "resolv.conf"), ""+
		"nameserver 9.9.9.9\n"+
		"domain lan.example ignored.example\n",
	)

	got, err := r.inspect(context.Background())
	if err != nil {
		t.Fatalf("inspect: %v", err)
	}
	if !slices.Equal(got.SearchDomains, []string{"lan.example"}) {
		t.Errorf("SearchDomains = %v, want [lan.example]", got.SearchDomains)
	}
}

func TestReadBoundedDropsTruncatedLastLine(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "resolv.conf")
	padding := strings.Repeat("# comment padding line\n", maxFileBytes/23)
	// Place a valid line that gets split across the maxFileBytes boundary.
	content := padding + "nameserver 192.168.1.100\n"
	writeFixture(t, path, content)

	data, err := readBounded(path)
	if err != nil {
		t.Fatalf("readBounded: %v", err)
	}
	if strings.Contains(string(data), "nameserver") {
		t.Errorf("truncated trailing line should be dropped, got tail %q", string(data[max(0, len(data)-40):]))
	}
}

func TestLocalhostHasNoMDNSHostname(t *testing.T) {
	t.Parallel()

	r := newFixtureReader(t.TempDir(), nil)
	writeFixture(t, filepath.Join(r.procDir, "sys/kernel/hostname"), "localhost.localdomain\n")
	writeFixture(t, filepath.Join(r.runDir, "avahi-daemon/socket"), "")

	got, err := r.inspect(context.Background())
	if err != nil {
		t.Fatalf("inspect: %v", err)
	}
	if got.MDNSHostname != "" {
		t.Errorf("MDNSHostname = %q, want empty for localhost", got.MDNSHostname)
	}
}

func TestInterfaceKindsAndSentinels(t *testing.T) {
	t.Parallel()

	r := newFixtureReader(t.TempDir(), nil)
	// Bridge with bogus 65535 speed sentinel.
	writeFixture(t, filepath.Join(r.sysDir, "class/net/br0/type"), "1\n")
	mustMkdir(t, filepath.Join(r.sysDir, "class/net/br0/bridge"))
	writeFixture(t, filepath.Join(r.sysDir, "class/net/br0/speed"), "65535\n")

	// Bond.
	writeFixture(t, filepath.Join(r.sysDir, "class/net/bond0/type"), "1\n")
	mustMkdir(t, filepath.Join(r.sysDir, "class/net/bond0/bonding"))

	// VLAN.
	writeFixture(t, filepath.Join(r.sysDir, "class/net/eth0.10/type"), "1\n")
	writeFixture(t, filepath.Join(r.sysDir, "class/net/eth0.10/uevent"), "DEVTYPE=vlan\n")

	// WireGuard recognized via DEVTYPE=wireguard regardless of interface name, speed omitted.
	writeFixture(t, filepath.Join(r.sysDir, "class/net/vpn0/type"), "65534\n")
	writeFixture(t, filepath.Join(r.sysDir, "class/net/vpn0/uevent"), "DEVTYPE=wireguard\n")
	writeFixture(t, filepath.Join(r.sysDir, "class/net/vpn0/speed"), "10000\n")

	// WireGuard recognized via wg prefix fallback.
	writeFixture(t, filepath.Join(r.sysDir, "class/net/wg0/type"), "65534\n")

	// Virtual ethernet (e.g. docker0 without /device or /bridge).
	writeFixture(t, filepath.Join(r.sysDir, "class/net/dummy0/type"), "1\n")

	// Cellular modem.
	writeFixture(t, filepath.Join(r.sysDir, "class/net/wwan0/type"), "1\n")
	writeFixture(t, filepath.Join(r.sysDir, "class/net/wwan0/uevent"), "DEVTYPE=wwan\n")

	// Unknown hardware type with no uevent file.
	writeFixture(t, filepath.Join(r.sysDir, "class/net/card0/type"), "778\n")

	got, err := r.inspect(context.Background())
	if err != nil {
		t.Fatalf("inspect: %v", err)
	}
	kinds := map[string]string{}
	for _, iface := range got.Interfaces {
		kinds[iface.Name] = iface.Kind
		if (iface.Name == "br0" || iface.Name == "vpn0") && iface.SpeedMbps != nil {
			t.Errorf("%s speed should be nil, got %d", iface.Name, *iface.SpeedMbps)
		}
	}
	want := map[string]string{
		"bond0":   "bond",
		"br0":     "bridge",
		"card0":   "other",
		"dummy0":  "virtual",
		"eth0.10": "vlan",
		"vpn0":    "wireguard",
		"wg0":     "wireguard",
		"wwan0":   "cellular",
	}
	for name, wantKind := range want {
		if kinds[name] != wantKind {
			t.Errorf("interface %s kind = %q, want %q", name, kinds[name], wantKind)
		}
	}
}

func TestResolvConfIgnoresBadNameserverAndCommentsAndRepeatedSearch(t *testing.T) {
	t.Parallel()

	r := newFixtureReader(t.TempDir(), nil)
	writeFixture(t, filepath.Join(r.etcDir, "resolv.conf"), ""+
		"nameserver not-an-address\n"+
		"nameserver 9.9.9.9 ; ignored 8.8.8.8\n"+
		"search lan.example lan.example home.example ; ignored.example\n",
	)

	got, err := r.inspect(context.Background())
	if err != nil {
		t.Fatalf("inspect: %v", err)
	}
	if !slices.Equal(got.DNS, []netip.Addr{netip.MustParseAddr("9.9.9.9")}) {
		t.Errorf("DNS = %v, want [9.9.9.9]", got.DNS)
	}
	if !slices.Equal(got.SearchDomains, []string{"lan.example", "home.example"}) {
		t.Errorf("SearchDomains = %v, want [lan.example home.example]", got.SearchDomains)
	}
}

func TestInspectCancelledContext(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Inspect(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
}

func TestInspectLiveHostSmoke(t *testing.T) {
	t.Parallel()

	got, err := Inspect(context.Background())
	if err != nil {
		t.Fatalf("Inspect on live host: %v", err)
	}
	if got.Interfaces == nil || got.Gateways == nil || got.DNS == nil || got.SearchDomains == nil {
		t.Errorf("slices must never be nil: %+v", got)
	}
}

func newFixtureReader(root string, addrs map[string][]netip.Prefix) reader {
	return reader{
		procDir:  filepath.Join(root, "proc"),
		sysDir:   filepath.Join(root, "sys"),
		etcDir:   filepath.Join(root, "etc"),
		runDir:   filepath.Join(root, "run"),
		hostname: func() (string, error) { return "", nil },
		ifaceAddrs: func() (map[string][]netip.Prefix, error) {
			return addrs, nil
		},
	}
}

func writeFixture(t *testing.T, path, content string) {
	t.Helper()
	mustMkdir(t, filepath.Dir(path))
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func mustMkdir(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
}

func encodeProcIPv4(addr netip.Addr) string {
	b := addr.As4()
	return fmt.Sprintf("%08X", binary.NativeEndian.Uint32(b[:]))
}
