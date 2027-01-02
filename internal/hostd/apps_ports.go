package hostd

import (
	"bufio"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/acasaorg/acasa/internal/release"
)

const (
	firstAppHostPort uint16 = 20000
	lastAppHostPort  uint16 = 20999
)

func defaultAcasaPort() uint16 {
	p, err := release.At("/").Port()
	if err != nil || p <= 0 || p > 65535 {
		return 80
	}
	return uint16(p)
}

func defaultFreeSpace(path string) (uint64, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return 0, err
	}
	return st.Bavail * uint64(st.Bsize), nil //nolint:gosec,unconvert // Bsize is positive on Linux
}

// defaultListeningPorts returns local TCP LISTEN (state 0A) and bound UDP ports
// from /proc/net/{tcp,tcp6,udp,udp6} so apps never collide with live services.
func defaultListeningPorts() []uint16 {
	seen := map[uint16]bool{}
	for _, entry := range []struct {
		path   string
		listen bool
	}{
		{"/proc/net/tcp", true},
		{"/proc/net/tcp6", true},
		{"/proc/net/udp", false},
		{"/proc/net/udp6", false},
	} {
		readProcNetPorts(entry.path, entry.listen, seen)
	}
	out := make([]uint16, 0, len(seen))
	for p := range seen {
		out = append(out, p)
	}
	slices.Sort(out)
	return out
}

func readProcNetPorts(path string, onlyListen bool, seen map[uint16]bool) {
	f, err := os.Open(path) //nolint:gosec // fixed /proc/net paths
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	first := true
	for sc.Scan() {
		if first {
			first = false
			continue
		}
		fields := strings.Fields(sc.Text())
		if len(fields) < 4 {
			continue
		}
		if onlyListen && fields[3] != "0A" {
			continue
		}
		_, portHex, ok := strings.Cut(fields[1], ":")
		if !ok {
			continue
		}
		p, err := strconv.ParseUint(portHex, 16, 16)
		if err == nil && p > 0 {
			seen[uint16(p)] = true
		}
	}
}

// buildServerPorts returns all reserved server ports for apps.Check.
// Core server ports (22, 51820, acasa's port) and other apps' assigned ports
// are NEVER excluded; excludeListening only skips live /proc/net listeners
// already owned by this app (its own loopback hostPort, and its declared extra
// ports only when restarting an already-running app).
func (s *Server) buildServerPorts(otherAppPorts, excludeListening []uint16) []uint16 {
	acasaPortFn := s.appCfg.AcasaPort
	if acasaPortFn == nil {
		acasaPortFn = defaultAcasaPort
	}
	listenFn := s.appCfg.Listening
	if listenFn == nil {
		listenFn = defaultListeningPorts
	}
	excluded := make(map[uint16]bool, len(excludeListening))
	for _, p := range excludeListening {
		excluded[p] = true
	}

	seen := map[uint16]bool{}
	for _, p := range listenFn() {
		if p > 0 && !excluded[p] {
			seen[p] = true
		}
	}
	// Core server ports and other apps' ports are added unconditionally after
	// filtering /proc/net so an app manifest can never strip them.
	seen[22] = true
	seen[51820] = true
	if ap := acasaPortFn(); ap > 0 {
		seen[ap] = true
	}
	for _, p := range otherAppPorts {
		if p > 0 {
			seen[p] = true
		}
	}
	out := make([]uint16, 0, len(seen))
	for p := range seen {
		out = append(out, p)
	}
	slices.Sort(out)
	return out
}

// pickAppHostPort selects the first free loopback port in 20000..20999 not
// assigned to another app and not currently listening on the host.
func pickAppHostPort(assigned map[uint16]bool, listening []uint16) (uint16, bool) {
	busy := make(map[uint16]bool, len(assigned)+len(listening))
	for p := range assigned {
		busy[p] = true
	}
	for _, p := range listening {
		busy[p] = true
	}
	for p := firstAppHostPort; p <= lastAppHostPort; p++ {
		if busy[p] {
			continue
		}
		if loopbackPortFree(p) {
			return p, true
		}
	}
	return 0, false
}

func loopbackPortFree(port uint16) bool {
	ln, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: int(port)})
	if err != nil {
		return false
	}
	_ = ln.Close()
	return true
}
