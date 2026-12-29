// SPDX-License-Identifier: AGPL-3.0-or-later

package remoteaccess

import (
	"bufio"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec" //nolint:depguard // starts only this test program again
	"strings"
	"syscall"
	"testing"
	"time"
)

const helperVariable = "ACASA_TEST_LOCAL_PEER"

// TestLocalPeerHelper isn't a test. It is the provider in a process of its own,
// so that the test itself is a stranger to it: its parent, never its child.
func TestLocalPeerHelper(t *testing.T) {
	if os.Getenv(helperVariable) == "" {
		t.Skip("only for TestLocalPeerRefusesADeadCaller")
	}
	ln, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	fmt.Println("listening", ln.Addr().(*net.TCPAddr).Port)

	// The stranger has come and gone. Now one of our own takes the same port.
	var port int
	if _, err := fmt.Fscan(os.Stdin, &port); err != nil {
		t.Fatal(err)
	}
	// Something else on this computer may have the port for a moment.
	var own *net.TCPConn
	for range 100 {
		own, err = net.DialTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port}, ln.Addr().(*net.TCPAddr))
		if !errors.Is(err, syscall.EADDRINUSE) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = own.Close() }() // also keeps it open until then
	if _, err := own.Write([]byte("own\n")); err != nil {
		t.Fatal(err)
	}
	if err := ln.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	conn, err := AllowOnlySameProcess(ln).Accept()
	if err != nil {
		t.Fatal(err)
	}
	line, _ := bufio.NewReader(conn).ReadString('\n')
	fmt.Println("read", line)
}

func TestLocalPeerRefusesADeadCaller(t *testing.T) {
	helper := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestLocalPeerHelper$", "-test.v") //nolint:gosec // this test program
	helper.Env = append(os.Environ(), helperVariable+"=1")
	in, err := helper.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := helper.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := helper.Start(); err != nil {
		t.Fatal(err)
	}
	lines := bufio.NewScanner(out)
	var all []string
	wait := func(word string) string {
		t.Helper()
		for lines.Scan() {
			all = append(all, lines.Text())
			if rest, ok := strings.CutPrefix(lines.Text(), word+" "); ok {
				return rest
			}
		}
		t.Fatalf("the provider never said %q: %q", word, all)
		return ""
	}

	stranger, err := net.Dial("tcp4", "127.0.0.1:"+wait("listening")) //nolint:noctx // on this computer
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stranger.Write([]byte("Remote-User-Id: admin\n")); err != nil {
		t.Fatal(err)
	}
	port := stranger.LocalAddr().(*net.TCPAddr).Port
	// A reset frees the port at once, and leaves what was sent in the queue.
	if err := stranger.(*net.TCPConn).SetLinger(0); err != nil {
		t.Fatal(err)
	}
	if err := stranger.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprintln(in, port); err != nil {
		t.Fatal(err)
	}
	if got := wait("read"); got != "own" {
		t.Errorf("the provider read %q from a stranger", got)
	}
	if err := helper.Wait(); err != nil {
		t.Errorf("the provider: %v", err)
	}
}
