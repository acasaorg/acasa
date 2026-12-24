// Package network inspects the host's network configuration without changing it.
// docs/architecture/diagnostics.md explains the rules.
package network

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

const (
	// maxFileBytes keeps a malformed or huge host file from using unbounded memory.
	maxFileBytes = 1 << 20

	// Linux /proc/net/route and /proc/net/ipv6_route flags.
	rtfUp        = 0x0001
	rtfGateway   = 0x0002
	rtfReject    = 0x0200
	rtfNoNextHop = 0x00200000

	// Linux ARP hardware types from /sys/class/net/<name>/type.
	arphrdEther    = 1
	arphrdLoopback = 772
	arphrdNone     = 65534

	// systemd-resolved local stub address.
	systemdResolvedStub = "127.0.0.53"
)

// Status describes how the host is connected to the network. Missing files or
// sensors leave their fields empty rather than failing the whole read.
type Status struct {
	Hostname      string
	MDNSHostname  string
	Interfaces    []Interface
	Gateways      []Gateway
	DNS           []netip.Addr
	SearchDomains []string
}

// Interface is one network interface on the host.
type Interface struct {
	Name      string
	Kind      string
	State     string
	LinkUp    bool
	MAC       string
	MTU       int
	SpeedMbps *int
	IPv4      []netip.Prefix
	IPv6      []netip.Prefix
}

// Gateway is a default route with a next-hop address for IPv4 or IPv6.
type Gateway struct {
	Family    string
	Address   netip.Addr
	Interface string
	Metric    uint32
}

type reader struct {
	procDir    string
	sysDir     string
	etcDir     string
	runDir     string
	hostname   func() (string, error)
	ifaceAddrs func() (map[string][]netip.Prefix, error)
}

func defaultReader() reader {
	return reader{
		procDir:    "/proc",
		sysDir:     "/sys",
		etcDir:     "/etc",
		runDir:     "/run",
		hostname:   os.Hostname,
		ifaceAddrs: systemAddrs,
	}
}

// Inspect reads the host's current network status. It never changes any host
// setting. An error is returned only when ctx is already cancelled.
func Inspect(ctx context.Context) (Status, error) {
	return defaultReader().inspect(ctx)
}

func (r reader) inspect(ctx context.Context) (Status, error) {
	if err := ctx.Err(); err != nil {
		return Status{}, err
	}
	hostname := r.readHostname()
	dns, search := r.readDNS()
	return Status{
		Hostname:      hostname,
		MDNSHostname:  r.readMDNSHostname(hostname),
		Interfaces:    r.readInterfaces(),
		Gateways:      r.readGateways(),
		DNS:           dns,
		SearchDomains: search,
	}, nil
}

func (r reader) readHostname() string {
	if data, err := readBounded(filepath.Join(r.procDir, "sys", "kernel", "hostname")); err == nil {
		if h := strings.TrimSpace(string(data)); h != "" {
			return h
		}
	}
	if r.hostname != nil {
		if h, err := r.hostname(); err == nil {
			return strings.TrimSpace(h)
		}
	}
	return ""
}

func (r reader) avahiRunning() bool {
	return pathExists(filepath.Join(r.runDir, "avahi-daemon", "socket")) ||
		pathExists(filepath.Join(r.runDir, "avahi-daemon", "pid"))
}

func (r reader) readMDNSHostname(hostname string) string {
	if !r.avahiRunning() {
		return ""
	}
	avahiHost, avahiDomain := r.readAvahiConfig()
	name := avahiHost
	if name == "" {
		name, _, _ = strings.Cut(hostname, ".")
	}
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" || name == "localhost" {
		return ""
	}
	domain := strings.ToLower(strings.Trim(strings.TrimSpace(avahiDomain), "."))
	if domain == "" {
		domain = "local"
	}
	return name + "." + domain
}

func (r reader) readAvahiConfig() (host, domain string) {
	data, err := readBounded(filepath.Join(r.etcDir, "avahi", "avahi-daemon.conf"))
	if err != nil {
		return "", ""
	}
	inServer := false
	sc := newLineScanner(data)
	for sc.Scan() {
		line := stripInlineComment(sc.Text())
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			inServer = strings.EqualFold(strings.TrimSpace(line[1:len(line)-1]), "server")
			continue
		}
		if !inServer {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "host-name":
			host = v
		case "domain-name":
			domain = v
		}
	}
	return host, domain
}

func (r reader) readInterfaces() []Interface {
	addrs := map[string][]netip.Prefix{}
	if r.ifaceAddrs != nil {
		got, err := r.ifaceAddrs()
		if err != nil {
			slog.Warn("could not read network interface addresses", "error", err)
		} else if got != nil {
			addrs = got
		}
	}

	netDir := filepath.Join(r.sysDir, "class", "net")
	entries, err := os.ReadDir(netDir)
	names := make([]string, 0, len(entries))
	if err == nil {
		for _, e := range entries {
			// Skip non-interface files such as /sys/class/net/bonding_masters.
			if dirExists(filepath.Join(netDir, e.Name())) {
				names = append(names, e.Name())
			}
		}
	} else {
		// /sys/class/net unavailable: fall back to interfaces seen via netlink.
		for name := range addrs {
			names = append(names, name)
		}
	}
	slices.Sort(names)

	out := make([]Interface, 0, len(names))
	for _, name := range names {
		if shouldSkipInterface(name, filepath.Join(netDir, name)) {
			continue
		}
		out = append(out, r.readInterface(name, filepath.Join(netDir, name), addrs[name]))
	}
	return out
}

func shouldSkipInterface(name, dir string) bool {
	if name == "" || name == "lo" || strings.HasPrefix(name, "veth") {
		return true
	}
	if typ, ok := readIntFile(filepath.Join(dir, "type")); ok && typ == arphrdLoopback {
		return true
	}
	return false
}

func (r reader) readInterface(name, dir string, prefixes []netip.Prefix) Interface {
	state := "unknown"
	if s, ok := readTrimmedFile(filepath.Join(dir, "operstate")); ok && s != "" {
		state = strings.ToLower(s)
	}

	var linkUp bool
	if c, ok := readTrimmedFile(filepath.Join(dir, "carrier")); ok {
		linkUp = c == "1"
	} else {
		linkUp = state == "up"
	}

	var mac string
	if m, ok := readTrimmedFile(filepath.Join(dir, "address")); ok && strings.Trim(m, "0:") != "" {
		mac = strings.ToLower(m)
	}

	var mtu int
	if m, ok := readIntFile(filepath.Join(dir, "mtu")); ok && m > 0 {
		mtu = m
	}

	kind := detectKind(name, dir)
	var speed *int
	// Linux TUN devices report a made-up 10000 Mbit/s; leave speed out for tunnels.
	if kind != "tunnel" && kind != "wireguard" {
		if s, ok := readIntFile(filepath.Join(dir, "speed")); ok && isValidSpeedMbps(s) {
			v := s
			speed = &v
		}
	}

	v4, v6 := splitPrefixes(prefixes)
	return Interface{
		Name:      name,
		Kind:      kind,
		State:     state,
		LinkUp:    linkUp,
		MAC:       mac,
		MTU:       mtu,
		SpeedMbps: speed,
		IPv4:      v4,
		IPv6:      v6,
	}
}

func isValidSpeedMbps(s int) bool {
	// Linux reports -1 (or 65535 on some drivers) when link speed is unknown.
	return s > 0 && s != 65535 && s < 1_000_000
}

func detectKind(name, dir string) string {
	if data, err := readBounded(filepath.Join(dir, "uevent")); err == nil {
		sc := newLineScanner(data)
		for sc.Scan() {
			k, v, ok := strings.Cut(sc.Text(), "=")
			if !ok || k != "DEVTYPE" {
				continue
			}
			switch strings.ToLower(strings.TrimSpace(v)) {
			case "wlan":
				return "wifi"
			case "bridge":
				return "bridge"
			case "bond":
				return "bond"
			case "vlan":
				return "vlan"
			case "wireguard":
				return "wireguard"
			case "wwan":
				return "cellular"
			}
		}
	}
	if dirExists(filepath.Join(dir, "wireless")) {
		return "wifi"
	}
	if dirExists(filepath.Join(dir, "bridge")) {
		return "bridge"
	}
	if dirExists(filepath.Join(dir, "bonding")) {
		return "bond"
	}

	typ, hasType := readIntFile(filepath.Join(dir, "type"))
	switch {
	case hasType && typ == arphrdNone:
		if strings.HasPrefix(name, "wg") {
			return "wireguard"
		}
		return "tunnel"
	case hasType && typ == arphrdEther:
		if pathExists(filepath.Join(dir, "device")) {
			return "ethernet"
		}
		return "virtual"
	default:
		return "other"
	}
}

func normalizePrefix(p netip.Prefix) (netip.Prefix, bool) {
	if !p.IsValid() {
		return netip.Prefix{}, false
	}
	addr := p.Addr()
	bits := p.Bits()
	if addr.Is4In6() {
		if bits < 96 {
			return netip.Prefix{}, false
		}
		addr = addr.Unmap()
		bits -= 96
	}
	clean := netip.PrefixFrom(addr.WithZone(""), bits)
	return clean, clean.IsValid()
}

func splitPrefixes(prefixes []netip.Prefix) (v4, v6 []netip.Prefix) {
	v4 = make([]netip.Prefix, 0)
	v6 = make([]netip.Prefix, 0)
	for _, p := range prefixes {
		clean, ok := normalizePrefix(p)
		if !ok {
			continue
		}
		if clean.Addr().Is4() {
			v4 = append(v4, clean)
		} else {
			v6 = append(v6, clean)
		}
	}
	v4 = sortAndCompactPrefixes(v4)
	v6 = sortAndCompactPrefixes(v6)
	return v4, v6
}

func sortAndCompactPrefixes(ps []netip.Prefix) []netip.Prefix {
	slices.SortFunc(ps, func(a, b netip.Prefix) int {
		if c := a.Addr().Compare(b.Addr()); c != 0 {
			return c
		}
		return a.Bits() - b.Bits()
	})
	return slices.Compact(ps)
}

func (r reader) readGateways() []Gateway {
	v4 := r.readIPv4Gateways()
	v6 := r.readIPv6Gateways()
	all := make([]Gateway, 0, len(v4)+len(v6))
	all = append(all, v4...)
	all = append(all, v6...)
	return deduplicateGateways(all)
}

func (r reader) readIPv4Gateways() []Gateway {
	data, err := readBounded(filepath.Join(r.procDir, "net", "route"))
	if err != nil {
		return nil
	}
	var out []Gateway
	sc := newLineScanner(data)
	first := true
	for sc.Scan() {
		if first {
			first = false
			continue
		}
		fields := strings.Fields(sc.Text())
		if len(fields) < 8 {
			continue
		}
		iface, dest, gwHex, flagsHex, metricStr, mask := fields[0], fields[1], fields[2], fields[3], fields[6], fields[7]
		if dest != "00000000" || mask != "00000000" {
			continue
		}
		flags, err := strconv.ParseUint(flagsHex, 16, 32)
		if err != nil || flags&rtfUp == 0 || flags&rtfGateway == 0 || flags&rtfReject != 0 {
			continue
		}
		addr, ok := parseProcIPv4(gwHex)
		if !ok || addr.IsUnspecified() {
			continue
		}
		metric, err := strconv.ParseUint(metricStr, 10, 32)
		if err != nil {
			continue
		}
		out = append(out, Gateway{
			Family:    "ipv4",
			Address:   addr,
			Interface: iface,
			Metric:    uint32(metric),
		})
	}
	return out
}

func parseProcIPv4(hexStr string) (netip.Addr, bool) {
	if len(hexStr) != 8 {
		return netip.Addr{}, false
	}
	v, err := strconv.ParseUint(hexStr, 16, 32)
	if err != nil {
		return netip.Addr{}, false
	}
	var b [4]byte
	// /proc/net/route prints 32-bit IPv4 addresses in host byte order.
	binary.NativeEndian.PutUint32(b[:], uint32(v))
	return netip.AddrFrom4(b), true
}

func (r reader) readIPv6Gateways() []Gateway {
	data, err := readBounded(filepath.Join(r.procDir, "net", "ipv6_route"))
	if err != nil {
		return nil
	}
	var out []Gateway
	sc := newLineScanner(data)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 10 {
			continue
		}
		dest, destPrefix, srcPrefix, nextHopHex, metricHex, flagsHex, iface := fields[0], fields[1], fields[3], fields[4], fields[5], fields[8], fields[9]
		if dest != "00000000000000000000000000000000" || destPrefix != "00" || srcPrefix != "00" {
			continue
		}
		flags, err := strconv.ParseUint(flagsHex, 16, 32)
		if err != nil || flags&rtfUp == 0 || flags&rtfGateway == 0 || flags&rtfReject != 0 || flags&rtfNoNextHop != 0 {
			continue
		}
		addr, ok := parseProcIPv6(nextHopHex)
		if !ok || addr.IsUnspecified() {
			continue
		}
		metric, err := strconv.ParseUint(metricHex, 16, 32)
		if err != nil {
			continue
		}
		out = append(out, Gateway{
			Family:    "ipv6",
			Address:   addr,
			Interface: iface,
			Metric:    uint32(metric),
		})
	}
	return out
}

func parseProcIPv6(hexStr string) (netip.Addr, bool) {
	if len(hexStr) != 32 {
		return netip.Addr{}, false
	}
	raw, err := hex.DecodeString(hexStr)
	if err != nil || len(raw) != 16 {
		return netip.Addr{}, false
	}
	return netip.AddrFrom16([16]byte(raw)), true
}

func deduplicateGateways(in []Gateway) []Gateway {
	type key struct {
		family string
		addr   netip.Addr
		iface  string
	}
	best := make(map[key]Gateway, len(in))
	for _, g := range in {
		k := key{family: g.Family, addr: g.Address, iface: g.Interface}
		if prev, ok := best[k]; !ok || g.Metric < prev.Metric {
			best[k] = g
		}
	}
	out := make([]Gateway, 0, len(best))
	for _, g := range best {
		out = append(out, g)
	}
	slices.SortFunc(out, func(a, b Gateway) int {
		if c := strings.Compare(a.Family, b.Family); c != 0 {
			return c
		}
		if a.Metric != b.Metric {
			if a.Metric < b.Metric {
				return -1
			}
			return 1
		}
		if c := strings.Compare(a.Interface, b.Interface); c != 0 {
			return c
		}
		return a.Address.Compare(b.Address)
	})
	return out
}

func (r reader) readDNS() (servers []netip.Addr, search []string) {
	servers, search = parseResolvConfFile(filepath.Join(r.etcDir, "resolv.conf"))
	if isOnlySystemdStub(servers) {
		upServers, upSearch := parseResolvConfFile(filepath.Join(r.runDir, "systemd", "resolve", "resolv.conf"))
		if len(upServers) > 0 {
			servers = upServers
		}
		if len(search) == 0 && len(upSearch) > 0 {
			search = upSearch
		}
	}
	if servers == nil {
		servers = []netip.Addr{}
	}
	if search == nil {
		search = []string{}
	}
	return servers, search
}

func isOnlySystemdStub(servers []netip.Addr) bool {
	return len(servers) == 1 && servers[0].String() == systemdResolvedStub
}

func parseResolvConfFile(path string) (servers []netip.Addr, search []string) {
	data, err := readBounded(path)
	if err != nil {
		return nil, nil
	}
	seenDNS := make(map[netip.Addr]bool)
	sc := newLineScanner(data)
	for sc.Scan() {
		line := stripInlineComment(sc.Text())
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		switch fields[0] {
		case "nameserver":
			addr, err := netip.ParseAddr(fields[1])
			if err != nil {
				continue
			}
			addr = addr.Unmap().WithZone("")
			if !seenDNS[addr] {
				seenDNS[addr] = true
				servers = append(servers, addr)
			}
		case "search":
			// Per resolv.conf(5), the last search or domain directive wins.
			search = cleanSearchDomains(fields[1:])
		case "domain":
			// Per resolv.conf(5), domain accepts a single name.
			search = cleanSearchDomains(fields[1:2])
		}
	}
	return servers, search
}

func cleanSearchDomains(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		// systemd-resolved writes "search ." when no search domain is set.
		if s == "" || s == "." || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

func stripInlineComment(s string) string {
	if i := strings.IndexAny(s, "#;"); i >= 0 {
		s = s[:i]
	}
	return strings.TrimSpace(s)
}

func systemAddrs() (map[string][]netip.Prefix, error) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	out := make(map[string][]netip.Prefix, len(ifaces))
	for _, iface := range ifaces {
		rawAddrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		var prefixes []netip.Prefix
		for _, a := range rawAddrs {
			ipNet, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			addr, ok := netip.AddrFromSlice(ipNet.IP)
			if !ok {
				continue
			}
			ones, bits := ipNet.Mask.Size()
			if bits == 0 {
				continue
			}
			if addr.Is4In6() && bits == 32 {
				addr = addr.Unmap()
			}
			if p := netip.PrefixFrom(addr, ones); p.IsValid() {
				prefixes = append(prefixes, p)
			}
		}
		out[iface.Name] = prefixes
	}
	return out, nil
}

func newLineScanner(data []byte) *bufio.Scanner {
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 64*1024), maxFileBytes)
	return sc
}

func readBounded(path string) ([]byte, error) {
	f, err := os.Open(path) //nolint:gosec // reads fixed host procfs/sysfs/etc paths
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxFileBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxFileBytes {
		data = data[:maxFileBytes]
		// Drop a trailing line cut off mid-way so parsers never read partial fields.
		if i := bytes.LastIndexByte(data, '\n'); i >= 0 {
			data = data[:i+1]
		} else {
			return nil, nil
		}
	}
	return data, nil
}

func readTrimmedFile(path string) (string, bool) {
	data, err := readBounded(path)
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(string(data)), true
}

func readIntFile(path string) (int, bool) {
	s, ok := readTrimmedFile(path)
	if !ok {
		return 0, false
	}
	v, err := strconv.Atoi(s)
	if err != nil {
		return 0, false
	}
	return v, true
}

func dirExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func pathExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}
