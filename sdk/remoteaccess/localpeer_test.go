// SPDX-License-Identifier: AGPL-3.0-or-later

package remoteaccess

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type stubConn struct {
	local, remote net.Addr
	closed        bool
}

func (c *stubConn) Read([]byte) (int, error)         { return 0, nil }
func (c *stubConn) Write(b []byte) (int, error)      { return len(b), nil }
func (c *stubConn) Close() error                     { c.closed = true; return nil }
func (c *stubConn) LocalAddr() net.Addr              { return c.local }
func (c *stubConn) RemoteAddr() net.Addr             { return c.remote }
func (c *stubConn) SetDeadline(time.Time) error      { return nil }
func (c *stubConn) SetReadDeadline(time.Time) error  { return nil }
func (c *stubConn) SetWriteDeadline(time.Time) error { return nil }

type stubListener struct {
	conns []net.Conn
}

func (l *stubListener) Accept() (net.Conn, error) {
	if len(l.conns) == 0 {
		return nil, errors.New("no more connections")
	}
	conn := l.conns[0]
	l.conns = l.conns[1:]
	return conn, nil
}
func (l *stubListener) Close() error   { return nil }
func (l *stubListener) Addr() net.Addr { return &net.UnixAddr{Name: "test", Net: "unix"} }

func tcpAddr(ip string, port int) *net.TCPAddr {
	return &net.TCPAddr{IP: net.ParseIP(ip), Port: port}
}

func unixAddr(name string) *net.UnixAddr {
	return &net.UnixAddr{Name: name, Net: "unix"}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func writeStat(t *testing.T, root string, pid, ppid int) {
	t.Helper()
	writeFile(t, filepath.Join(root, fmt.Sprint(pid), "stat"),
		fmt.Sprintf("%d (proc %d) S %d 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0\n", pid, pid, ppid))
}

func writeOwner(t *testing.T, root, pid, inode string) {
	t.Helper()
	fdDir := filepath.Join(root, pid, "fd")
	if err := os.MkdirAll(fdDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("socket:["+inode+"]", filepath.Join(fdDir, "3")); err != nil {
		t.Fatal(err)
	}
}

func newProcFixture(t *testing.T) (string, *LocalPeerAuth) {
	t.Helper()
	root := t.TempDir()
	writeStat(t, root, 1000, 1)
	writeStat(t, root, 1001, 1000)
	writeStat(t, root, 1002, 1001)
	writeStat(t, root, 2000, 1)
	writeStat(t, root, 2001, 2000)
	return root, &LocalPeerAuth{
		SelfPID: 1000, ProcRoot: root,
		tcpState: func(net.Conn) (uint8, error) { return tcpEstablished, nil },
	}
}

func procV4(ip string, port int) string {
	raw := net.ParseIP(ip).To4()
	return fmt.Sprintf("%02X%02X%02X%02X:%04X", raw[3], raw[2], raw[1], raw[0], port)
}

func procV6(ip string, port int) string {
	raw := net.ParseIP(ip).To16()
	var text strings.Builder
	for off := 0; off < 16; off += 4 {
		fmt.Fprintf(&text, "%02X%02X%02X%02X", raw[off+3], raw[off+2], raw[off+1], raw[off])
	}
	return fmt.Sprintf("%s:%04X", text.String(), port)
}

func procLine(local, remote, state, inode string) string {
	return fmt.Sprintf("   0: %s %s %s 00000000:00000000 02:00000000 00000000 1000 0 %s 1 0000000000000000 20 4 30 10 -1\n",
		local, remote, state, inode)
}

func writeProc(t *testing.T, root, file string, lines ...string) {
	t.Helper()
	writeFile(t, filepath.Join(root, "net", file), strings.Join(lines, ""))
}

func TestLocalPeerAllowsTCPFromSelfAndChildren(t *testing.T) {
	for _, pid := range []string{"1000", "1001", "1002"} {
		t.Run("pid "+pid, func(t *testing.T) {
			root, auth := newProcFixture(t)
			writeOwner(t, root, pid, "4242")
			writeProc(t, root, "tcp", procLine(
				procV4("127.0.0.1", 40000), procV4("127.0.0.1", 8080), "01", "4242"))
			conn := &stubConn{local: tcpAddr("127.0.0.1", 8080), remote: tcpAddr("127.0.0.1", 40000)}
			if err := auth.Check(conn); err != nil {
				t.Fatalf("allowed owner pid %s was refused: %v", pid, err)
			}
		})
	}
}

func TestLocalPeerRejectsForeignTCPOwner(t *testing.T) {
	root, auth := newProcFixture(t)
	writeOwner(t, root, "2000", "4242")
	writeProc(t, root, "tcp", procLine(
		procV4("127.0.0.1", 40000), procV4("127.0.0.1", 8080), "01", "4242"))
	conn := &stubConn{local: tcpAddr("127.0.0.1", 8080), remote: tcpAddr("127.0.0.1", 40000)}
	err := auth.Check(conn)
	if err == nil || !strings.Contains(err.Error(), "2000") {
		t.Fatalf("foreign owner error is %v", err)
	}

	root2, auth2 := newProcFixture(t)
	writeOwner(t, root2, "2001", "4242")
	writeProc(t, root2, "tcp", procLine(
		procV4("127.0.0.1", 40000), procV4("127.0.0.1", 8080), "01", "4242"))
	if err := auth2.Check(conn); err == nil {
		t.Fatal("child of a foreign process was allowed")
	}
}

func TestLocalPeerRejectsMissingAmbiguousAndUnestablishedTCP(t *testing.T) {
	conn := &stubConn{local: tcpAddr("127.0.0.1", 8080), remote: tcpAddr("127.0.0.1", 40000)}

	t.Run("no line", func(t *testing.T) {
		_, auth := newProcFixture(t)
		if err := auth.Check(conn); err == nil {
			t.Fatal("connection with no /proc line was allowed")
		}
	})
	t.Run("no owner", func(t *testing.T) {
		root, auth := newProcFixture(t)
		writeProc(t, root, "tcp", procLine(
			procV4("127.0.0.1", 40000), procV4("127.0.0.1", 8080), "01", "4242"))
		if err := auth.Check(conn); err == nil {
			t.Fatal("socket with no owner was allowed")
		}
	})
	t.Run("two matching lines", func(t *testing.T) {
		root, auth := newProcFixture(t)
		writeOwner(t, root, "1001", "4242")
		writeProc(t, root, "tcp",
			procLine(procV4("127.0.0.1", 40000), procV4("127.0.0.1", 8080), "01", "4242"),
			procLine(procV4("127.0.0.1", 40000), procV4("127.0.0.1", 8080), "01", "4243"),
		)
		if err := auth.Check(conn); err == nil {
			t.Fatal("two matching /proc lines were allowed")
		}
	})
	t.Run("not established", func(t *testing.T) {
		root, auth := newProcFixture(t)
		writeOwner(t, root, "1001", "4242")
		writeProc(t, root, "tcp", procLine(
			procV4("127.0.0.1", 40000), procV4("127.0.0.1", 8080), "02", "4242"))
		if err := auth.Check(conn); err == nil {
			t.Fatal("non-established line was accepted")
		}
	})
	t.Run("already closed", func(t *testing.T) {
		root, auth := newProcFixture(t)
		writeOwner(t, root, "1001", "4242")
		writeProc(t, root, "tcp", procLine(
			procV4("127.0.0.1", 40000), procV4("127.0.0.1", 8080), "01", "4242"))
		for _, state := range []uint8{0, 7, 8} { // none, CLOSE, CLOSE_WAIT
			auth.tcpState = func(net.Conn) (uint8, error) { return state, nil }
			if err := auth.Check(conn); err == nil {
				t.Errorf("a connection in state %d was allowed", state)
			}
		}
		auth.tcpState = func(net.Conn) (uint8, error) { return tcpEstablished, errors.New("boom") }
		if err := auth.Check(conn); err == nil {
			t.Error("an unknown state was allowed")
		}
	})
	t.Run("wrong endpoint", func(t *testing.T) {
		root, auth := newProcFixture(t)
		writeOwner(t, root, "1001", "4242")
		writeProc(t, root, "tcp", procLine(
			procV4("127.0.0.1", 40001), procV4("127.0.0.1", 8080), "01", "4242"))
		if err := auth.Check(conn); err == nil {
			t.Fatal("line for another caller port was accepted")
		}
	})
}

func TestLocalPeerRejectsNonLoopbackTCP(t *testing.T) {
	_, auth := newProcFixture(t)
	if err := auth.Check(&stubConn{
		local: tcpAddr("127.0.0.1", 8080), remote: tcpAddr("203.0.113.5", 40000),
	}); err == nil || !strings.Contains(err.Error(), "not loopback") {
		t.Fatalf("non-loopback caller error is %v", err)
	}
	for _, local := range []string{"0.0.0.0", "192.168.1.10"} {
		if err := auth.Check(&stubConn{
			local: tcpAddr(local, 8080), remote: tcpAddr("127.0.0.1", 40000),
		}); err == nil || !strings.Contains(err.Error(), "not loopback") {
			t.Fatalf("listener %s error is %v", local, err)
		}
	}
}

func TestLocalPeerMatchesIPv6AndIPv4MappedLines(t *testing.T) {
	t.Run("ipv6", func(t *testing.T) {
		root, auth := newProcFixture(t)
		writeOwner(t, root, "1001", "4242")
		writeProc(t, root, "tcp6", procLine(
			procV6("::1", 50000), procV6("::1", 8080), "01", "4242"))
		conn := &stubConn{local: tcpAddr("::1", 8080), remote: tcpAddr("::1", 50000)}
		if err := auth.Check(conn); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("ipv4-mapped in tcp6", func(t *testing.T) {
		root, auth := newProcFixture(t)
		writeOwner(t, root, "1001", "4242")
		writeProc(t, root, "tcp6", procLine(
			procV6("::ffff:127.0.0.1", 40000), procV6("::ffff:127.0.0.1", 8080), "01", "4242"))
		conn := &stubConn{local: tcpAddr("127.0.0.1", 8080), remote: tcpAddr("127.0.0.1", 40000)}
		if err := auth.Check(conn); err != nil {
			t.Fatal(err)
		}
	})
}

func TestLocalPeerUnixSO_PEERCRED(t *testing.T) {
	_, auth := newProcFixture(t)
	conn := &stubConn{local: unixAddr("local"), remote: unixAddr("remote")}
	auth.peerPID = func(net.Conn) (int, error) { return 1001, nil }
	if err := auth.Check(conn); err != nil {
		t.Fatalf("child process over Unix socket was refused: %v", err)
	}
	auth.peerPID = func(net.Conn) (int, error) { return 1002, nil }
	if err := auth.Check(conn); err != nil {
		t.Fatalf("grandchild process over Unix socket was refused: %v", err)
	}
	auth.peerPID = func(net.Conn) (int, error) { return 2000, nil }
	if err := auth.Check(conn); err == nil {
		t.Fatal("foreign process over Unix socket was allowed")
	}
	auth.peerPID = func(net.Conn) (int, error) { return 0, errors.New("boom") }
	if err := auth.Check(conn); err == nil {
		t.Fatal("peer credential error was ignored")
	}
}

func TestAllowOnlySameProcessRealUnixSocket(t *testing.T) {
	path := filepath.Join(t.TempDir(), "local.sock")
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	wrapped := AllowOnlySameProcess(ln)
	accepted := make(chan net.Conn, 1)
	errs := make(chan error, 1)
	go func() {
		conn, acceptErr := wrapped.Accept()
		if acceptErr != nil {
			errs <- acceptErr
			return
		}
		accepted <- conn
	}()
	client, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	select {
	case serverConn := <-accepted:
		_ = serverConn.Close()
	case err := <-errs:
		t.Fatal(err)
	case <-time.After(5 * time.Second):
		t.Fatal("same process connection was not accepted")
	}
}

func TestLocalPeerListenerSkipsRejectedConnections(t *testing.T) {
	_, auth := newProcFixture(t)
	foreign := &stubConn{local: unixAddr("a"), remote: unixAddr("b")}
	child := &stubConn{local: unixAddr("a"), remote: unixAddr("b")}
	calls := 0
	auth.peerPID = func(net.Conn) (int, error) {
		calls++
		if calls == 1 {
			return 2000, nil
		}
		return 1001, nil
	}
	ln := &stubListener{conns: []net.Conn{foreign, child}}
	wrapped := auth.Listener(ln)
	conn, err := wrapped.Accept()
	if err != nil {
		t.Fatal(err)
	}
	if conn != child {
		t.Fatal("listener returned the wrong connection")
	}
	if !foreign.closed {
		t.Fatal("rejected connection was not closed")
	}
	if child.closed {
		t.Fatal("accepted connection was closed")
	}
}

func TestLocalPeerProcessTree(t *testing.T) {
	root, auth := newProcFixture(t)
	for _, pid := range []int{1000, 1001, 1002} {
		if err := auth.checkAllowedPID(pid); err != nil {
			t.Errorf("pid %d should be allowed: %v", pid, err)
		}
	}
	for _, pid := range []int{0, -1, 2000, 2001, 3000} {
		if err := auth.checkAllowedPID(pid); err == nil {
			t.Errorf("pid %d should be refused", pid)
		}
	}
	writeStat(t, root, 4000, 4001)
	writeStat(t, root, 4001, 4000)
	if err := auth.checkAllowedPID(4000); err == nil {
		t.Fatal("process tree cycle was allowed")
	}
}

func TestLocalPeerRejectsNilAndUnknownConnection(t *testing.T) {
	auth := NewLocalPeerAuth()
	if err := auth.Check(nil); err == nil {
		t.Fatal("nil connection was accepted")
	}
	conn := &stubConn{
		local:  &net.IPAddr{IP: net.ParseIP("127.0.0.1")},
		remote: &net.IPAddr{IP: net.ParseIP("127.0.0.1")},
	}
	if err := auth.Check(conn); err == nil {
		t.Fatal("unsupported connection address was accepted")
	}
}
