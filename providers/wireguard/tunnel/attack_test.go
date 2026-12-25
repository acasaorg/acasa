package tunnel

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.zx2c4.com/wireguard/conn"
	"golang.zx2c4.com/wireguard/device"
	"golang.zx2c4.com/wireguard/tun/tuntest"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/header"
)

// rawPhone is an allowed device that sends any packet it wants.
func rawPhone(t *testing.T, tunnel *Tunnel, key PrivateKey) *tuntest.ChannelTUN {
	t.Helper()
	raw := tuntest.NewChannelTUN()
	wg := device.NewDevice(raw.TUN(), conn.NewDefaultBind(), &device.Logger{Verbosef: device.DiscardLogf, Errorf: device.DiscardLogf})
	t.Cleanup(wg.Close)
	server, err := base64.StdEncoding.DecodeString(tunnel.key.String())
	ok(t, err)
	ok(t, wg.IpcSet(fmt.Sprintf("private_key=%s\npublic_key=%s\nendpoint=127.0.0.1:%d\nallowed_ip=0.0.0.0/0\n",
		hex.EncodeToString(key[:]), hex.EncodeToString(server), tunnel.Port())))
	ok(t, wg.Up())
	return raw
}

func packet(from, to netip.Addr, protocol tcpip.TransportProtocolNumber, payload []byte) []byte {
	b := make([]byte, header.IPv4MinimumSize+len(payload))
	ip := header.IPv4(b)
	ip.Encode(&header.IPv4Fields{
		TotalLength: uint16(len(b)), TTL: 64, Protocol: uint8(protocol),
		SrcAddr: tcpip.AddrFrom4(from.As4()), DstAddr: tcpip.AddrFrom4(to.As4()),
	})
	ip.SetChecksum(^ip.CalculateChecksum())
	copy(b[header.IPv4MinimumSize:], payload)
	return b
}

func ping() []byte {
	p := header.ICMPv4(make([]byte, 64))
	p.SetType(header.ICMPv4Echo)
	p.SetChecksum(header.ICMPv4Checksum(p, 0))
	return p
}

// The network device of the library panics here. Each phone waits for an answer
// before it sends more, so that this test needs little memory.
func TestCloseWhilePacketsArrive(t *testing.T) {
	for range 40 { // the panic needs bad luck
		t.Run("", closeWhilePacketsArrive) // each one closes its phones
	}
}

func closeWhilePacketsArrive(t *testing.T) {
	const phones = 3
	key, _ := newKey(t)
	tunnel, err := Open(Config{PrivateKey: key, Network: network})
	ok(t, err)
	var list []Device
	var keys []PrivateKey
	for i := range phones {
		k, public := newKey(t)
		keys = append(keys, k)
		list = append(list, Device{Key: public, Number: uint8(i + 1), Apps: []uint8{films}})
	}
	ok(t, tunnel.SetDevices(list))
	stop := make(chan struct{})
	answers := make(chan struct{}, 1)
	var busy sync.WaitGroup
	for i, k := range keys {
		raw := rawPhone(t, tunnel, k)
		// To a port where nobody listens, so each one gets an answer.
		p := syn(tunnel.address(1, uint8(i+1)), tunnel.AppAddress(films), 81)
		busy.Go(func() {
			for {
				select {
				case raw.Outbound <- append([]byte(nil), p...):
				case <-stop:
					return
				}
				select {
				case <-raw.Inbound:
					select {
					case answers <- struct{}{}:
					default:
					}
				case <-time.After(10 * time.Millisecond):
				case <-stop:
					return
				}
				time.Sleep(200 * time.Microsecond)
			}
		})
	}
	select {
	case <-answers: // so packets really come and go
	case <-time.After(10 * time.Second):
		t.Fatal("no phone got an answer")
	}
	closed := make(chan struct{})
	go func() { tunnel.Close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(10 * time.Second):
		t.Fatal("Close hangs")
	}
	close(stop)
	busy.Wait()
}

func syn(from, to netip.Addr, port uint16) []byte {
	segment := header.TCP(make([]byte, header.TCPMinimumSize))
	segment.Encode(&header.TCPFields{SrcPort: 1000, DstPort: port, DataOffset: header.TCPMinimumSize, Flags: header.TCPFlagSyn, WindowSize: 1000})
	sum := header.PseudoHeaderChecksum(header.TCPProtocolNumber, tcpip.AddrFrom4(from.As4()), tcpip.AddrFrom4(to.As4()), header.TCPMinimumSize)
	segment.SetChecksum(^segment.CalculateChecksum(sum))
	return packet(from, to, header.TCPProtocolNumber, segment)
}

// The app closes each connection at once, but the phone never reads.
func TestClosedConnectionsCountUntilTheyEnd(t *testing.T) {
	t.Parallel()
	tunnel := open(t)
	tunnel.unread = 3 * time.Second
	maria, public := newKey(t)
	device := Device{Key: public, Number: 1, Apps: []uint8{films}}
	ok(t, tunnel.SetDevices([]Device{device}))
	ln := listen(t, tunnel, films)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				_ = c.SetWriteDeadline(time.Now().Add(500 * time.Millisecond))
				fill(c)
				_ = c.Close()
			}()
		}
	}()
	from := tunnel.phone(t, maria, 1)
	const tries = 20 // each keeps some memory on both sides
	for range tries {
		_, err := dial(tunnel, from, films, 10*time.Second)
		ok(t, err)
	}
	time.Sleep(time.Second)
	if n := tunnel.remembered(); n != tries {
		t.Errorf("the tunnel remembers %d connections, want %d", n, tries)
	}
	eventually(t, func() bool { return tunnel.inMemory() == 0 }) // after unread

	// Removing the device doesn't wait for that.
	tunnel.unread = time.Hour
	for range tries {
		_, err := dial(tunnel, from, films, 10*time.Second)
		ok(t, err)
	}
	time.Sleep(time.Second)
	ok(t, tunnel.SetDevices(nil))
	if n := tunnel.inMemory(); n != 0 {
		t.Errorf("%d connections of a removed device are still in memory", n)
	}
}

func (t *Tunnel) remembered() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.conns)
}

// inMemory counts the connections in the network stack.
func (t *Tunnel) inMemory() (n int) {
	for _, e := range t.link.stack.RegisteredEndpoints() {
		if known, isEndpoint := e.(tcpip.Endpoint); isEndpoint {
			if _, err := known.GetRemoteAddress(); err == nil {
				n++
			}
		}
	}
	return n
}

func TestNothingArrivesAfterAnAppIsLost(t *testing.T) {
	t.Parallel()
	tunnel := open(t)
	maria, public := newKey(t)
	ok(t, tunnel.SetDevices([]Device{{Key: public, Number: 1, Apps: []uint8{photos, films}}}))
	here, there := meet(t, tunnel, listen(t, tunnel, films), tunnel.phone(t, maria, 1), films)
	go fill(here)
	time.Sleep(time.Second) // the phone doesn't read, so everything is full
	ok(t, tunnel.SetDevices([]Device{{Key: public, Number: 1, Apps: []uint8{photos}}}))
	time.Sleep(200 * time.Millisecond) // for packets that were being encrypted
	before := sent(t, tunnel)

	_ = there.SetReadDeadline(time.Now().Add(3 * time.Second))
	_, err := io.Copy(io.Discard, there)
	if err == nil || timedOut(err) {
		t.Errorf("got %v on the phone, want a reset", err)
	}
	if n := sent(t, tunnel) - before; n > 2000 {
		t.Errorf("%d bytes went out after the phone lost the app", n)
	}
	if n := tunnel.inMemory(); n != 0 {
		t.Errorf("%d connections are still in memory", n)
	}
}

func sent(t *testing.T, tunnel *Tunnel) (n int) {
	t.Helper()
	state, err := tunnel.wg.IpcGet()
	ok(t, err)
	_, rest, _ := strings.Cut(state, "tx_bytes=")
	_, err = fmt.Sscan(rest, &n)
	ok(t, err)
	return n
}

// The phone gets an error in any case, because its key is gone. This looks at
// the end of the app.
func TestTheAppSeesTheEndAtOnce(t *testing.T) {
	t.Parallel()
	tunnel := open(t)
	maria, public := newKey(t)
	ok(t, tunnel.SetDevices([]Device{{Key: public, Number: 1, Apps: []uint8{photos}}}))
	here, _ := meet(t, tunnel, listen(t, tunnel, photos), tunnel.phone(t, maria, 1), photos)
	ended := make(chan error, 1)
	go func() { _, err := here.Read(make([]byte, 1)); ended <- err }()
	time.Sleep(100 * time.Millisecond)
	ok(t, tunnel.SetDevices(nil))
	select {
	case err := <-ended:
		if err == nil {
			t.Error("read something from a removed device")
		}
	case <-time.After(2 * time.Second):
		t.Error("the app still waits for a removed device")
	}
	_ = here.Close() // as every app does
}

// Ion tells the server that Maria's connection needs tiny packets.
func TestADeviceCantDisturbAnother(t *testing.T) {
	t.Parallel()
	tunnel := open(t)
	maria, mariaKey := newKey(t)
	ion, ionKey := newKey(t)
	ok(t, tunnel.SetDevices([]Device{{Key: mariaKey, Number: 1, Apps: []uint8{films}}, {Key: ionKey, Number: 2, Apps: []uint8{films}}}))
	here, there := meet(t, tunnel, listen(t, tunnel, films), tunnel.phone(t, maria, 1), films)
	go fill(here)
	_, err := io.CopyN(io.Discard, there, 10<<20)
	ok(t, err)

	ports := make([]byte, 8)
	binary.BigEndian.PutUint16(ports, 80)
	binary.BigEndian.PutUint16(ports[2:], here.RemoteAddr().(*net.TCPAddr).AddrPort().Port())
	inner := packet(tunnel.AppAddress(films), tunnel.address(1, 1), header.TCPProtocolNumber, ports)
	message := header.ICMPv4(append(make([]byte, header.ICMPv4MinimumSize), inner...))
	message.SetType(header.ICMPv4DstUnreachable)
	message.SetCode(header.ICMPv4FragmentationNeeded)
	message.SetMTU(68)
	message.SetChecksum(header.ICMPv4Checksum(message, 0))
	raw := rawPhone(t, tunnel, ion)
	for range 3 {
		raw.Outbound <- packet(tunnel.address(1, 2), tunnel.AppAddress(films), header.ICMPv4ProtocolNumber, message)
		time.Sleep(200 * time.Millisecond)
	}
	_ = there.SetReadDeadline(time.Now().Add(20 * time.Second))
	if n, err := io.CopyN(io.Discard, there, 20<<20); err != nil {
		t.Errorf("Maria's download stopped after %d bytes: %v", n, err)
	}
}

func TestOnlyTCPToOwnAppsEnters(t *testing.T) {
	t.Parallel()
	tunnel := open(t)
	_, public := newKey(t)
	ok(t, tunnel.SetDevices([]Device{{Key: public, Number: 1, Apps: []uint8{films}}}))
	maria, app := tunnel.address(1, 1), tunnel.AppAddress(films)
	segment := make([]byte, header.TCPMinimumSize)
	good := packet(maria, app, header.TCPProtocolNumber, segment)
	if !tunnel.link.mayEnter(good) {
		t.Fatal("a normal packet is refused")
	}
	piece := packet(maria, app, header.TCPProtocolNumber, segment)
	header.IPv4(piece).SetFlagsFragmentOffset(header.IPv4FlagMoreFragments, 0)
	last := packet(maria, app, header.TCPProtocolNumber, segment)
	header.IPv4(last).SetFlagsFragmentOffset(0, 8)
	six := append([]byte(nil), good...)
	six[0] = 0x65
	for name, p := range map[string][]byte{
		"nothing":            {},
		"half a header":      good[:10],
		"a cut packet":       good[:30],
		"IPv6":               six,
		"a ping":             packet(maria, app, header.ICMPv4ProtocolNumber, ping()),
		"UDP":                packet(maria, app, header.UDPProtocolNumber, segment),
		"a fragment":         piece,
		"the last fragment":  last,
		"another app":        packet(maria, tunnel.AppAddress(photos), header.TCPProtocolNumber, segment),
		"another device":     packet(maria, tunnel.address(1, films), header.TCPProtocolNumber, segment),
		"an unknown device":  packet(tunnel.address(1, 9), app, header.TCPProtocolNumber, segment),
		"an app as a sender": packet(tunnel.AppAddress(1), app, header.TCPProtocolNumber, segment),
		"the internet":       packet(maria, netip.MustParseAddr("9.9.9.9"), header.TCPProtocolNumber, segment),
	} {
		if tunnel.link.mayEnter(p) {
			t.Errorf("%s gets in", name)
		}
	}
}

func TestAfterALossOnlyTheEndLeaves(t *testing.T) {
	t.Parallel()
	tunnel := open(t)
	_, public := newKey(t)
	set := func(apps ...uint8) { ok(t, tunnel.SetDevices([]Device{{Key: public, Number: 1, Apps: apps}})) }
	from := func(flags header.TCPFlags, data int) []byte {
		segment := header.TCP(make([]byte, header.TCPMinimumSize+data))
		segment.Encode(&header.TCPFields{DataOffset: header.TCPMinimumSize, Flags: flags})
		return packet(tunnel.AppAddress(films), tunnel.address(1, 1), header.TCPProtocolNumber, segment)
	}
	data, end, both := from(header.TCPFlagAck, 100), from(header.TCPFlagRst|header.TCPFlagAck, 0), from(header.TCPFlagRst, 100)
	set(films)
	if !tunnel.link.mayLeave(data) {
		t.Error("an app can't answer")
	}
	set(photos)
	if tunnel.link.mayLeave(data) || tunnel.link.mayLeave(both) {
		t.Error("data that was already waiting still leaves")
	}
	if !tunnel.link.mayLeave(end) {
		t.Error("the device doesn't hear about the end")
	}
}

func TestADeviceThatDisappears(t *testing.T) {
	t.Parallel()
	tunnel := open(t)
	tunnel.quiet = time.Second
	maria, public := newKey(t)
	ok(t, tunnel.SetDevices([]Device{{Key: public, Number: 1, Apps: []uint8{photos}}}))
	ln := listen(t, tunnel, photos)
	from := tunnel.phone(t, maria, 1)
	here, there := meet(t, tunnel, ln, from, photos)

	// A quiet phone that is still there keeps its connection.
	_ = here.SetReadDeadline(time.Now().Add(4 * time.Second))
	if _, err := here.Read(make([]byte, 1)); !timedOut(err) {
		t.Fatalf("got %v from a quiet connection, want it to stay open", err)
	}
	_ = there

	// Without its key, WireGuard drops everything, like a phone without signal.
	ok(t, tunnel.wg.IpcSet(fmt.Sprintf("public_key=%s\nremove=true\n", hex.EncodeToString(public[:]))))
	_ = here.SetReadDeadline(time.Now().Add(10 * time.Second))
	if _, err := here.Read(make([]byte, 1)); err == nil || timedOut(err) {
		t.Errorf("got %v, want the connection to end", err)
	}
}

func TestADeviceHasALimitOfConnections(t *testing.T) {
	t.Parallel()
	tunnel := open(t)
	maria, mariaKey := newKey(t)
	ion, ionKey := newKey(t)
	ok(t, tunnel.SetDevices([]Device{{Key: mariaKey, Number: 1, Apps: []uint8{photos}}, {Key: ionKey, Number: 2, Apps: []uint8{photos}}}))
	serve(t, tunnel, photos)
	from := tunnel.phone(t, maria, 1)
	var last net.Conn
	for i := range maxConns {
		c, err := dial(tunnel, from, photos, 10*time.Second)
		ok(t, err)
		if _, err := ask(c); err != nil {
			t.Fatalf("connection %d: %v", i+1, err)
		}
		last = c
	}
	if _, err := whoAmI(tunnel, from, photos); err == nil {
		t.Error("there is no limit")
	}
	if _, err := whoAmI(tunnel, tunnel.phone(t, ion, 2), photos); err != nil {
		t.Errorf("Maria's limit counts for Ion: %v", err)
	}
	ok(t, last.Close())
	eventually(t, func() bool { _, err := whoAmI(tunnel, from, photos); return err == nil })
}

func eventually(t *testing.T, done func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if done() {
			return
		}
	}
	t.Error("it never happened")
}
