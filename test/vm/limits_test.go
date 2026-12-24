package vm

import (
	"crypto/ed25519"
	"crypto/rand"
	"net"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// While a system shuts down, it can still let somebody in and then never answer.
// That once held up two systems for 50 minutes.
func TestASystemThatNeverAnswers(t *testing.T) {
	_, key, err := ed25519.GenerateKey(rand.Reader)
	must(t, err)
	signer, err := ssh.NewSignerFromKey(key)
	must(t, err)
	server := &ssh.ServerConfig{NoClientAuth: true}
	server.AddHostKey(signer)
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	must(t, err)
	defer func() { _ = ln.Close() }()
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		_, channels, requests, err := ssh.NewServerConn(conn, server)
		if err != nil {
			return
		}
		go ssh.DiscardRequests(requests)
		<-channels // somebody asks, and nobody answers
	}()

	m := &machine{t: t, ctx: t.Context(), addr: ln.Addr().String(), login: &ssh.ClientConfig{HostKeyCallback: ssh.FixedHostKey(signer.PublicKey())}}
	m.client, err = m.dial()
	must(t, err)
	ended := make(chan error, 1)
	go func() {
		_, err := m.within(100*time.Millisecond, "true", nil)
		ended <- err
	}()
	select {
	case err := <-ended:
		if err == nil {
			t.Error("a command without an answer worked")
		}
	case <-time.After(5 * time.Second):
		t.Error("it waits forever")
	}
}
