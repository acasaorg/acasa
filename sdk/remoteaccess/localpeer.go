// SPDX-License-Identifier: AGPL-3.0-or-later

package remoteaccess

import (
	"bufio"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// LocalPeerAuth verifies that a connection to a provider's local listener came
// from the plugin's own process or a process it started. It uses SO_PEERCRED
// for Unix sockets and /proc/net/tcp, /proc/net/tcp6 plus socket inode owners
// for loopback TCP listeners. A same Linux user is not proof, because another
// container may share that user.
type LocalPeerAuth struct {
	// SelfPID is the plugin's process. Zero uses os.Getpid().
	SelfPID int
	// ProcRoot is /proc by default. Tests can point it at a fixture.
	ProcRoot string
	// ProcNetTCP and ProcNetTCP6 default to <ProcRoot>/net/tcp and tcp6.
	ProcNetTCP  string
	ProcNetTCP6 string

	peerPID  func(net.Conn) (int, error)
	tcpState func(net.Conn) (uint8, error)
}

// NewLocalPeerAuth returns a helper using the real process and /proc.
func NewLocalPeerAuth() *LocalPeerAuth {
	return &LocalPeerAuth{}
}

// Check refuses the connection unless the peer is this process or a child
// started by it. For TCP, both ends must be loopback and the callers's socket
// must appear exactly once in /proc/net/tcp or /proc/net/tcp6. A connection that
// the caller has closed is refused, even if it sent something before.
func (a *LocalPeerAuth) Check(conn net.Conn) error {
	if conn == nil {
		return errors.New("remoteaccess: connection is nil")
	}
	switch conn.RemoteAddr().(type) {
	case *net.UnixAddr:
		return a.checkUnix(conn)
	case *net.TCPAddr:
		return a.checkTCP(conn)
	default:
		return fmt.Errorf("remoteaccess: unsupported connection type %T", conn.RemoteAddr())
	}
}

func (a *LocalPeerAuth) checkUnix(conn net.Conn) error {
	peerPID := a.peerPID
	if peerPID == nil {
		peerPID = unixPeerPID
	}
	pid, err := peerPID(conn)
	if err != nil {
		return fmt.Errorf("remoteaccess: read peer credentials: %w", err)
	}
	if err := a.checkAllowedPID(pid); err != nil {
		return fmt.Errorf("remoteaccess: Unix peer pid %d: %w", pid, err)
	}
	return nil
}

func unixPeerPID(conn net.Conn) (int, error) {
	unix, ok := conn.(*net.UnixConn)
	if !ok {
		return 0, fmt.Errorf("%T is not a Unix connection", conn)
	}
	raw, err := unix.SyscallConn()
	if err != nil {
		return 0, err
	}
	var pid int
	var pidErr error
	if err := raw.Control(func(fd uintptr) {
		var ucred *syscall.Ucred
		ucred, pidErr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
		if pidErr == nil {
			pid = int(ucred.Pid)
		}
	}); err != nil {
		return 0, err
	}
	return pid, pidErr
}

func (a *LocalPeerAuth) checkTCP(conn net.Conn) error {
	local, ok := conn.LocalAddr().(*net.TCPAddr)
	if !ok {
		return errors.New("remoteaccess: TCP connection has no local TCP address")
	}
	remote, ok := conn.RemoteAddr().(*net.TCPAddr)
	if !ok {
		return errors.New("remoteaccess: TCP connection has no remote TCP address")
	}
	localAddr, err := netipAddr(local.IP)
	if err != nil {
		return err
	}
	remoteAddr, err := netipAddr(remote.IP)
	if err != nil {
		return err
	}
	if !localAddr.IsLoopback() {
		return fmt.Errorf("remoteaccess: listener address %s is not loopback", localAddr)
	}
	if !remoteAddr.IsLoopback() {
		return fmt.Errorf("remoteaccess: caller address %s is not loopback", remoteAddr)
	}

	localPort, err := portNumber(local.Port)
	if err != nil {
		return err
	}
	remotePort, err := portNumber(remote.Port)
	if err != nil {
		return err
	}
	matches, err := a.peerSockets(netip.AddrPortFrom(remoteAddr, remotePort), netip.AddrPortFrom(localAddr, localPort))
	if err != nil {
		return err
	}
	switch len(matches) {
	case 0:
		return errors.New("remoteaccess: no matching established loopback connection")
	case 1:
	default:
		return fmt.Errorf("remoteaccess: %d matching loopback connections, expected one", len(matches))
	}
	if matches[0].inode == "" || matches[0].inode == "0" {
		return errors.New("remoteaccess: matching connection has no socket inode")
	}
	pids, err := a.inodePIDs(matches[0].inode)
	if err != nil {
		return fmt.Errorf("remoteaccess: find socket owner: %w", err)
	}
	if len(pids) == 0 {
		return errors.New("remoteaccess: socket owner not found")
	}
	for _, pid := range pids {
		if err := a.checkAllowedPID(pid); err != nil {
			return fmt.Errorf("remoteaccess: loopback socket owner pid %d: %w", pid, err)
		}
	}
	// This has to come last. A stranger can send something and reset the
	// connection, which then waits to be accepted, while one of our own takes the
	// free port. The line above would be theirs. But the kernel lets nobody have
	// the port while our end is established, and a dead end never comes back. So if
	// it is established now, the line was about this connection.
	tcpState := a.tcpState
	if tcpState == nil {
		tcpState = realTCPState
	}
	state, err := tcpState(conn)
	if err != nil {
		return fmt.Errorf("remoteaccess: read the state of the connection: %w", err)
	}
	if state != tcpEstablished {
		return errors.New("remoteaccess: the caller has already gone")
	}
	return nil
}

// tcpEstablished is TCP_ESTABLISHED in the kernel, "01" in /proc/net/tcp.
const tcpEstablished = 1

func realTCPState(conn net.Conn) (uint8, error) {
	tcp, ok := conn.(*net.TCPConn)
	if !ok {
		return 0, fmt.Errorf("%T is not a TCP connection", conn)
	}
	raw, err := tcp.SyscallConn()
	if err != nil {
		return 0, err
	}
	var info *unix.TCPInfo
	var infoErr error
	if err := raw.Control(func(fd uintptr) {
		info, infoErr = unix.GetsockoptTCPInfo(int(fd), unix.IPPROTO_TCP, unix.TCP_INFO)
	}); err != nil {
		return 0, err
	}
	if infoErr != nil {
		return 0, infoErr
	}
	return info.State, nil
}

func netipAddr(ip net.IP) (netip.Addr, error) {
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return netip.Addr{}, errors.New("remoteaccess: connection has no IP address")
	}
	return addr.Unmap(), nil
}

func portNumber(port int) (uint16, error) {
	if port < 0 || port > 65535 {
		return 0, fmt.Errorf("remoteaccess: port %d is out of range", port)
	}
	return uint16(port), nil //nolint:gosec // checked against 0..65535 above
}

type procNetEntry struct {
	local  netip.AddrPort
	remote netip.AddrPort
	state  string
	inode  string
}

func (a *LocalPeerAuth) peerSockets(wantLocal, wantRemote netip.AddrPort) ([]procNetEntry, error) {
	tcpPath, tcp6Path := a.netPaths()
	var matches []procNetEntry
	for _, path := range []string{tcpPath, tcp6Path} {
		entries, err := readProcNet(path)
		if err != nil {
			return nil, fmt.Errorf("remoteaccess: read %s: %w", path, err)
		}
		for _, entry := range entries {
			if entry.state == "01" && entry.local == wantLocal && entry.remote == wantRemote {
				matches = append(matches, entry)
			}
		}
	}
	return matches, nil
}

func (a *LocalPeerAuth) procRoot() string {
	if a.ProcRoot != "" {
		return a.ProcRoot
	}
	return "/proc"
}

func (a *LocalPeerAuth) netPaths() (string, string) {
	root := a.procRoot()
	tcp := a.ProcNetTCP
	if tcp == "" {
		tcp = filepath.Join(root, "net", "tcp")
	}
	tcp6 := a.ProcNetTCP6
	if tcp6 == "" {
		tcp6 = filepath.Join(root, "net", "tcp6")
	}
	return tcp, tcp6
}

func readProcNet(path string) ([]procNetEntry, error) {
	file, err := os.Open(path) //nolint:gosec // reads fixed /proc/net paths or a test fixture root
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()

	var entries []procNetEntry
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 10 || fields[0] == "sl" {
			continue
		}
		local, err := parseProcNetAddr(fields[1])
		if err != nil {
			continue
		}
		remote, err := parseProcNetAddr(fields[2])
		if err != nil {
			continue
		}
		entries = append(entries, procNetEntry{
			local:  local,
			remote: remote,
			state:  fields[3],
			inode:  fields[9],
		})
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return entries, nil
}

func parseProcNetAddr(text string) (netip.AddrPort, error) {
	addrText, portText, found := strings.Cut(text, ":")
	if !found {
		return netip.AddrPort{}, fmt.Errorf("missing port in %q", text)
	}
	port, err := strconv.ParseUint(portText, 16, 16)
	if err != nil {
		return netip.AddrPort{}, err
	}
	raw, err := hex.DecodeString(addrText)
	if err != nil {
		return netip.AddrPort{}, err
	}
	var addr netip.Addr
	switch len(raw) {
	case 4:
		// /proc prints IPv4 in host byte order, which is reversed on this host.
		var b [4]byte
		b[0], b[1], b[2], b[3] = raw[3], raw[2], raw[1], raw[0]
		addr = netip.AddrFrom4(b)
	case 16:
		// /proc prints IPv6 as four 32-bit words, each in host byte order.
		var src [16]byte
		copy(src[:], raw)
		var b [16]byte
		b[0], b[1], b[2], b[3] = src[3], src[2], src[1], src[0]
		b[4], b[5], b[6], b[7] = src[7], src[6], src[5], src[4]
		b[8], b[9], b[10], b[11] = src[11], src[10], src[9], src[8]
		b[12], b[13], b[14], b[15] = src[15], src[14], src[13], src[12]
		addr = netip.AddrFrom16(b)
	default:
		return netip.AddrPort{}, fmt.Errorf("unexpected address length in %q", text)
	}
	return netip.AddrPortFrom(addr.Unmap(), uint16(port)), nil
}

func (a *LocalPeerAuth) selfPID() int {
	if a.SelfPID > 0 {
		return a.SelfPID
	}
	return os.Getpid()
}

func (a *LocalPeerAuth) checkAllowedPID(pid int) error {
	if pid <= 0 {
		return errors.New("not this process or a child (invalid pid)")
	}
	self := a.selfPID()
	if pid == self {
		return nil
	}
	seen := make(map[int]bool)
	current := pid
	for range 128 {
		if seen[current] {
			return errors.New("process tree has a cycle")
		}
		seen[current] = true
		parent, err := a.parentPID(current)
		if err != nil {
			return fmt.Errorf("not this process or a child: %w", err)
		}
		if parent == self {
			return nil
		}
		if parent <= 0 || parent == current {
			return errors.New("not this process or a child")
		}
		current = parent
	}
	return errors.New("process tree is too deep")
}

func (a *LocalPeerAuth) parentPID(pid int) (int, error) {
	if pid <= 0 {
		return 0, errors.New("invalid pid")
	}
	path := filepath.Join(a.procRoot(), strconv.Itoa(pid), "stat")
	data, err := os.ReadFile(path) //nolint:gosec // path is built from a numeric pid under ProcRoot
	if err != nil {
		return 0, err
	}
	text := string(data)
	end := strings.LastIndexByte(text, ')')
	if end < 0 || end+2 >= len(text) {
		return 0, fmt.Errorf("malformed %s", path)
	}
	fields := strings.Fields(text[end+1:])
	if len(fields) < 2 {
		return 0, fmt.Errorf("malformed %s", path)
	}
	parent, err := strconv.Atoi(fields[1])
	if err != nil {
		return 0, fmt.Errorf("malformed %s: %w", path, err)
	}
	return parent, nil
}

func (a *LocalPeerAuth) inodePIDs(inode string) ([]int, error) {
	root := a.procRoot()
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	target := "socket:[" + inode + "]"
	var pids []int
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid <= 0 {
			continue
		}
		fdDir := filepath.Join(root, entry.Name(), "fd")
		fds, err := os.ReadDir(fdDir)
		if err != nil {
			continue
		}
		for _, fd := range fds {
			link, err := os.Readlink(filepath.Join(fdDir, fd.Name()))
			if err != nil {
				continue
			}
			if link == target {
				pids = append(pids, pid)
				break
			}
		}
	}
	return pids, nil
}

// Listener wraps ln so it closes and skips connections that fail Check.
func (a *LocalPeerAuth) Listener(ln net.Listener) net.Listener {
	return &authListener{Listener: ln, auth: a}
}

// AllowOnlySameProcess wraps a local listener with the default LocalPeerAuth.
func AllowOnlySameProcess(ln net.Listener) net.Listener {
	return NewLocalPeerAuth().Listener(ln)
}

type authListener struct {
	net.Listener
	auth *LocalPeerAuth
}

func (l *authListener) Accept() (net.Conn, error) {
	for {
		conn, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		if err := l.auth.Check(conn); err != nil {
			_ = conn.Close()
			continue
		}
		return conn, nil
	}
}
