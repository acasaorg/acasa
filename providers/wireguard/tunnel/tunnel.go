// Package tunnel is a WireGuard network inside this program. It needs no root
// and no network interface: a device in it reaches only the listeners made
// here, never the server itself or the home network.
// docs/design/2026-12-24-more-remote-access-providers.md says why.
package tunnel

import (
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"

	"golang.zx2c4.com/wireguard/conn"
	"golang.zx2c4.com/wireguard/device"
	"golang.zx2c4.com/wireguard/tun/netstack"
)

// mtu also fits through mobile networks and tunnels of the internet provider.
const mtu = 1280

// Errors that a caller can do something about.
var (
	ErrBadNetwork  = errors.New("the network must be a private IPv4 /23")
	ErrBadDevice   = errors.New("two devices share a key or a number, or a number is out of range")
	ErrAddressUsed = errors.New("another device had this number since the tunnel was opened")
	ErrBadApp      = errors.New("the number of the app is out of range")
	ErrClosed      = errors.New("the tunnel is closed")
)

// Config describes the server's side.
type Config struct {
	PrivateKey PrivateKey
	Port       uint16 // UDP. 0 picks a free one
	// Network is a private /23. Apps get the first half, devices the second.
	Network netip.Prefix
}

// Device is a phone or computer that may connect.
type Device struct {
	Key    PublicKey
	Number uint8   // 1 to 254, its address in the tunnel
	Apps   []uint8 // the numbers of the apps that it may reach
}

func (d Device) mayReach(app uint8) bool {
	for _, a := range d.Apps {
		if a == app {
			return true
		}
	}
	return false
}

// Tunnel is an open network.
type Tunnel struct {
	network netip.Prefix
	key     PublicKey
	port    uint16
	wg      *device.Device
	net     *netstack.Net

	mu        sync.Mutex
	closed    bool
	devices   map[netip.Addr]Device
	owners    map[netip.Addr]PublicKey // of every address since Open, also of removed devices
	conns     map[*Conn]struct{}
	listeners map[*listener]struct{}
}

// Open starts to listen. Until SetDevices, nobody can connect.
func Open(cfg Config) (*Tunnel, error) {
	if n := cfg.Network; !n.IsValid() || !n.Addr().Is4() || n.Bits() != 23 || n.Masked() != n || !n.Addr().IsPrivate() {
		return nil, ErrBadNetwork
	}
	key, err := cfg.PrivateKey.Public()
	if err != nil {
		return nil, err
	}
	t := &Tunnel{
		network: cfg.Network, key: key,
		devices: map[netip.Addr]Device{}, owners: map[netip.Addr]PublicKey{},
		conns: map[*Conn]struct{}{}, listeners: map[*listener]struct{}{},
	}
	// The stack can't get addresses later, so it has those of all apps now.
	apps := make([]netip.Addr, 0, 254)
	for i := 1; i <= 254; i++ {
		apps = append(apps, t.address(0, uint8(i)))
	}
	tun, stack, err := netstack.CreateNetTUN(apps, nil, mtu)
	if err != nil {
		return nil, fmt.Errorf("starting the network of the tunnel: %w", err)
	}
	t.net = stack
	t.wg = device.NewDevice(tun, conn.NewDefaultBind(), &device.Logger{
		Verbosef: device.DiscardLogf,
		Errorf:   func(format string, args ...any) { slog.Warn("wireguard: " + fmt.Sprintf(format, args...)) },
	})
	err = t.wg.IpcSet(fmt.Sprintf("private_key=%s\nlisten_port=%d\n", hex.EncodeToString(cfg.PrivateKey[:]), cfg.Port))
	if err == nil {
		err = t.wg.Up()
	}
	if err == nil {
		t.port, err = t.readPort()
	}
	if err != nil {
		t.wg.Close()
		return nil, fmt.Errorf("opening the WireGuard port: %w", err)
	}
	return t, nil
}

func (t *Tunnel) readPort() (uint16, error) {
	state, err := t.wg.IpcGet()
	if err != nil {
		return 0, err
	}
	for line := range strings.Lines(state) {
		if port, ok := strings.CutPrefix(strings.TrimSpace(line), "listen_port="); ok {
			n, err := strconv.ParseUint(port, 10, 16)
			return uint16(n), err
		}
	}
	return 0, errors.New("no port is open")
}

// address returns a number in one half of the network: 0 for apps, 1 for devices.
func (t *Tunnel) address(half, number uint8) netip.Addr {
	a := t.network.Addr().As4()
	a[2] += half
	a[3] = number
	return netip.AddrFrom4(a)
}

// Port is the open UDP port.
func (t *Tunnel) Port() uint16 { return t.port }

// AppAddress is where devices reach an app.
func (t *Tunnel) AppAddress(app uint8) netip.Addr { return t.address(0, app) }

// SetDevices replaces the list of devices. Whoever is no longer in it, or lost
// an app, is cut off before it returns.
//
// A number can't go to another device until the tunnel is opened again.
// Otherwise a connection of the old device could count as one of the new.
func (t *Tunnel) SetDevices(devices []Device) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return ErrClosed
	}
	next := make(map[netip.Addr]Device, len(devices))
	keys := make(map[PublicKey]bool, len(devices))
	for _, d := range devices {
		if d.Number < 1 || d.Number > 254 || d.Key == (PublicKey{}) || d.Key == t.key || keys[d.Key] {
			return ErrBadDevice
		}
		a := t.address(1, d.Number)
		if _, taken := next[a]; taken {
			return ErrBadDevice
		}
		if owner, ok := t.owners[a]; ok && owner != d.Key {
			return ErrAddressUsed
		}
		d.Apps = append([]uint8(nil), d.Apps...)
		next[a], keys[d.Key] = d, true
	}

	var set strings.Builder
	for _, d := range t.devices {
		if !keys[d.Key] {
			fmt.Fprintf(&set, "public_key=%s\nremove=true\n", hex.EncodeToString(d.Key[:]))
		}
	}
	for a, d := range next {
		// WireGuard drops every packet from this key that has another sender.
		fmt.Fprintf(&set, "public_key=%s\nreplace_allowed_ips=true\nallowed_ip=%s/32\n", hex.EncodeToString(d.Key[:]), a)
	}
	if err := t.wg.IpcSet(set.String()); err != nil {
		// Half a list could let in somebody who was removed.
		t.closeLocked()
		return fmt.Errorf("changing the devices, so the tunnel is closed: %w", err)
	}
	t.devices = next
	for a, d := range next {
		t.owners[a] = d.Key
	}
	for c := range t.conns {
		if d, ok := next[c.from]; !ok || d.Key != c.Device || !d.mayReach(c.app) {
			c.cut()
			delete(t.conns, c)
		}
	}
	return nil
}

// Close ends every connection.
func (t *Tunnel) Close() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.closeLocked()
}

func (t *Tunnel) closeLocked() {
	if t.closed {
		return
	}
	t.closed = true
	for c := range t.conns {
		c.cut()
	}
	clear(t.conns)
	for l := range t.listeners {
		_ = l.Listener.Close()
	}
	t.wg.Close()
}

// Listen waits for devices at the address of an app. It returns only
// connections, of type *Conn, from devices that may reach this app.
func (t *Tunnel) Listen(app uint8, port uint16) (net.Listener, error) {
	if app < 1 || app > 254 {
		return nil, ErrBadApp
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return nil, ErrClosed
	}
	inner, err := t.net.ListenTCPAddrPort(netip.AddrPortFrom(t.address(0, app), port))
	if err != nil {
		return nil, err
	}
	l := &listener{Listener: inner, tunnel: t, app: app}
	t.listeners[l] = struct{}{}
	return l, nil
}

type listener struct {
	net.Listener
	tunnel *Tunnel
	app    uint8
}

func (l *listener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		if known, ok := l.tunnel.admit(c, l.app); ok {
			return known, nil
		}
		_ = c.Close()
	}
}

func (l *listener) Close() error {
	l.tunnel.mu.Lock()
	delete(l.tunnel.listeners, l)
	l.tunnel.mu.Unlock()
	return l.Listener.Close()
}

func (t *Tunnel) admit(c net.Conn, app uint8) (*Conn, bool) {
	from, err := netip.ParseAddrPort(c.RemoteAddr().String())
	if err != nil {
		return nil, false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	d, ok := t.devices[from.Addr()]
	if !ok || t.closed || !d.mayReach(app) {
		return nil, false
	}
	known := &Conn{Conn: c, Device: d.Key, tunnel: t, from: from.Addr(), app: app}
	t.conns[known] = struct{}{}
	return known, true
}

// Conn is a connection from a known device.
type Conn struct {
	net.Conn
	// Device is who is calling. It proves the device, never the person.
	Device PublicKey

	tunnel *Tunnel
	from   netip.Addr
	app    uint8
}

// Close ends the connection.
func (c *Conn) Close() error {
	c.tunnel.mu.Lock()
	delete(c.tunnel.conns, c)
	c.tunnel.mu.Unlock()
	return c.Conn.Close()
}

// cut ends the connection without the lock, which the caller holds.
func (c *Conn) cut() { _ = c.Conn.Close() }
