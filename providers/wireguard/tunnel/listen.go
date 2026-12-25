package tunnel

import (
	"net"
	"net/netip"
	"sync"
	"time"

	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
	"gvisor.dev/gvisor/pkg/waiter"
)

const (
	backlog = 128
	// maxConns is for one device. A browser needs about six for each app.
	maxConns = 128
	// A silent connection is asked once in quietTime, so that a phone can sleep,
	// and ends after keepaliveCount questions without an answer.
	quietTime      = 5 * time.Minute
	keepaliveCount = 4
)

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
	l := &listener{tunnel: t, app: app, address: netip.AddrPortFrom(t.address(0, app), port)}
	var err tcpip.Error
	if l.endpoint, err = t.link.stack.NewEndpoint(tcp.ProtocolNumber, ipv4.ProtocolNumber, &l.events); err != nil {
		return nil, stackError("a new listener", err)
	}
	// Allow immediate rebind when a publication restarts on the same port.
	l.endpoint.SocketOptions().SetReuseAddress(true)
	err = l.endpoint.Bind(tcpip.FullAddress{NIC: nic, Addr: tcpip.AddrFrom4(l.address.Addr().As4()), Port: port})
	if err == nil {
		err = l.endpoint.Listen(backlog)
	}
	if err != nil {
		l.endpoint.Close()
		return nil, stackError("listening", err)
	}
	t.listeners[l] = struct{}{}
	return l, nil
}

type listener struct {
	tunnel   *Tunnel
	app      uint8
	address  netip.AddrPort
	endpoint tcpip.Endpoint
	events   waiter.Queue
	once     sync.Once
}

func (l *listener) Addr() net.Addr { return net.TCPAddrFromAddrPort(l.address) }

// Accept returns net.ErrClosed after Close, also when the tunnel closed.
func (l *listener) Accept() (net.Conn, error) {
	entry, ready := waiter.NewChannelEntry(waiter.ReadableEvents | waiter.EventHUp | waiter.EventErr)
	l.events.EventRegister(&entry)
	defer l.events.EventUnregister(&entry)
	for {
		var from tcpip.FullAddress
		endpoint, events, err := l.endpoint.Accept(&from)
		switch err.(type) {
		case nil:
			if c, ok := l.tunnel.admit(endpoint, events, from.Addr, l.app); ok {
				return c, nil
			}
			endpoint.Abort()
			endpoint.Close()
		case *tcpip.ErrWouldBlock:
			<-ready
		case *tcpip.ErrInvalidEndpointState:
			return nil, &net.OpError{Op: "accept", Net: "tcp", Addr: l.Addr(), Err: net.ErrClosed}
		default:
			return nil, stackError("accepting", err)
		}
	}
}

func (l *listener) Close() error {
	l.tunnel.mu.Lock()
	delete(l.tunnel.listeners, l)
	l.tunnel.mu.Unlock()
	l.stop()
	return nil
}

func (l *listener) stop() { l.once.Do(l.endpoint.Close) }

func (t *Tunnel) admit(endpoint tcpip.Endpoint, events *waiter.Queue, sender tcpip.Address, app uint8) (*Conn, bool) {
	from := netip.AddrFrom4(sender.As4())
	t.mu.Lock()
	defer t.mu.Unlock()
	d, ok := t.devices[from]
	if !ok || t.closed || !d.mayReach(app) {
		return nil, false
	}
	open := 0
	for c := range t.conns {
		if c.from == from {
			open++
		}
	}
	if open >= maxConns || keepAlive(endpoint, t.quiet) != nil {
		return nil, false
	}
	c := &Conn{Conn: gonet.NewTCPConn(events, endpoint), Device: d.Key, tunnel: t, endpoint: endpoint, from: from, app: app}
	t.conns[c] = struct{}{}
	return c, true
}

func keepAlive(endpoint tcpip.Endpoint, quiet time.Duration) tcpip.Error {
	idle, interval := tcpip.KeepaliveIdleOption(quiet), tcpip.KeepaliveIntervalOption(quiet/10)
	if err := endpoint.SetSockOpt(&idle); err != nil {
		return err
	}
	if err := endpoint.SetSockOpt(&interval); err != nil {
		return err
	}
	if err := endpoint.SetSockOptInt(tcpip.KeepaliveCountOption, keepaliveCount); err != nil {
		return err
	}
	endpoint.SocketOptions().SetKeepAlive(true) // last, because it starts the timer
	return nil
}

// Conn is a connection from a known device.
type Conn struct {
	net.Conn
	// Device is who is calling. It proves the device, never the person.
	Device PublicKey

	tunnel   *Tunnel
	endpoint tcpip.Endpoint
	from     netip.Addr
	app      uint8
}

// Close ends the connection. What was written before still arrives.
func (c *Conn) Close() error {
	c.tunnel.mu.Lock()
	delete(c.tunnel.conns, c)
	c.tunnel.mu.Unlock()
	return c.Conn.Close()
}

// cut ends the connection at once and drops what was written but not sent. It
// needs no lock, which the caller holds.
func (c *Conn) cut() { c.endpoint.Abort() }
