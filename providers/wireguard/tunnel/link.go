package tunnel

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"sync"
	"sync/atomic"

	"golang.zx2c4.com/wireguard/tun"
	"gvisor.dev/gvisor/pkg/buffer"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/link/channel"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
)

const (
	nic       = 1
	queueSize = 1024
	// maxBuffer limits what a device that stops reading can keep in memory, for
	// each connection and direction.
	maxBuffer = 1 << 20
	// maxRetries ends a connection after about five minutes without an answer.
	maxRetries = 10
)

// rules say which device may exchange packets with which app: rules[device][app].
type rules [256][256]bool

// link connects WireGuard to a TCP stack in this program. Only TCP between a
// device and its own apps gets through. In particular no ICMP: the stack would
// believe a message of one device about a connection of another.
//
// It is not netstack.CreateNetTUN, because that one can panic when it closes
// while packets arrive.
type link struct {
	apps, devices [3]byte // the first three bytes of their addresses

	stack    *stack.Stack
	endpoint *channel.Endpoint
	rules    atomic.Pointer[rules]
	events   chan tun.Event
	done     context.Context // ends Read
	stop     context.CancelFunc
	once     sync.Once
}

func newLink(apps []netip.Addr, devices netip.Addr) (*link, error) {
	l := &link{
		apps: firstThree(apps[0]), devices: firstThree(devices),
		stack: stack.New(stack.Options{
			NetworkProtocols:   []stack.NetworkProtocolFactory{ipv4.NewProtocol},
			TransportProtocols: []stack.TransportProtocolFactory{tcp.NewProtocol},
		}),
		endpoint: channel.New(queueSize, mtu, ""),
		events:   make(chan tun.Event, 1),
	}
	l.done, l.stop = context.WithCancel(context.Background())
	l.rules.Store(&rules{})
	if err := l.setUp(apps); err != nil {
		return nil, errors.Join(errors.New(err.String()), l.Close())
	}
	l.events <- tun.EventUp
	return l, nil
}

func (l *link) setUp(apps []netip.Addr) tcpip.Error {
	sack := tcpip.TCPSACKEnabled(true)
	send := tcpip.TCPSendBufferSizeRangeOption{Min: tcp.MinBufferSize, Default: maxBuffer, Max: maxBuffer}
	receive := tcpip.TCPReceiveBufferSizeRangeOption{Min: tcp.MinBufferSize, Default: maxBuffer, Max: maxBuffer}
	retries := tcpip.TCPMaxRetriesOption(maxRetries)
	for _, option := range []tcpip.SettableTransportProtocolOption{&sack, &send, &receive, &retries} {
		if err := l.stack.SetTransportProtocolOption(tcp.ProtocolNumber, option); err != nil {
			return err
		}
	}
	if err := l.stack.CreateNIC(nic, l.endpoint); err != nil {
		return err
	}
	for _, a := range apps {
		address := tcpip.ProtocolAddress{
			Protocol:          ipv4.ProtocolNumber,
			AddressWithPrefix: tcpip.AddrFrom4(a.As4()).WithPrefix(),
		}
		if err := l.stack.AddProtocolAddress(nic, address, stack.AddressProperties{}); err != nil {
			return err
		}
	}
	l.stack.AddRoute(tcpip.Route{Destination: header.IPv4EmptySubnet, NIC: nic})
	return nil
}

func firstThree(a netip.Addr) [3]byte {
	b := a.As4()
	return [3]byte(b[:3])
}

// mayEnter checks a packet from a device. WireGuard has already made sure that
// the sender's address belongs to its key.
func (l *link) mayEnter(packet []byte) bool {
	ip := header.IPv4(packet)
	if len(packet) < header.IPv4MinimumSize || !ip.IsValid(len(packet)) ||
		ip.TransportProtocol() != tcp.ProtocolNumber || ip.More() || ip.FragmentOffset() != 0 {
		return false
	}
	from, to := ip.SourceAddress().As4(), ip.DestinationAddress().As4()
	return [3]byte(from[:3]) == l.devices && [3]byte(to[:3]) == l.apps && l.rules.Load()[from[3]][to[3]]
}

// mayLeave stops what an app sent before a device lost it, and is still in the
// queue. Only the end of the connection goes out, which carries no data.
func (l *link) mayLeave(packet []byte) bool {
	ip := header.IPv4(packet)
	if len(packet) < header.IPv4MinimumSize || !ip.IsValid(len(packet)) {
		return false
	}
	from, to := ip.SourceAddress().As4(), ip.DestinationAddress().As4()
	if l.rules.Load()[to[3]][from[3]] {
		return true
	}
	segment := header.TCP(ip.Payload())
	return len(segment) >= header.TCPMinimumSize && segment.Flags().Contains(header.TCPFlagRst) &&
		int(segment.DataOffset()) == len(segment)
}

// Read gives WireGuard the next packet for a device.
func (l *link) Read(packets [][]byte, sizes []int, offset int) (int, error) {
	for {
		p := l.endpoint.ReadContext(l.done)
		if p == nil {
			return 0, os.ErrClosed
		}
		view := p.ToView()
		p.DecRef()
		n := copy(packets[0][offset:], view.AsSlice())
		view.Release()
		if l.mayLeave(packets[0][offset : offset+n]) {
			sizes[0] = n
			return 1, nil
		}
	}
}

// Write takes packets that WireGuard received from devices.
func (l *link) Write(packets [][]byte, offset int) (int, error) {
	for _, p := range packets {
		if !l.mayEnter(p[offset:]) {
			continue
		}
		in := stack.NewPacketBuffer(stack.PacketBufferOptions{Payload: buffer.MakeWithData(p[offset:])})
		l.endpoint.InjectInbound(header.IPv4ProtocolNumber, in)
		in.DecRef()
	}
	return len(packets), nil
}

// Close may run while packets come and go.
func (l *link) Close() error {
	l.once.Do(func() {
		l.rules.Store(&rules{})
		l.stop()
		l.stack.Close()
		l.endpoint.Close()
		close(l.events)
	})
	return nil
}

func (l *link) File() *os.File           { return nil }
func (l *link) MTU() (int, error)        { return mtu, nil }
func (l *link) Name() (string, error)    { return "acasa", nil }
func (l *link) Events() <-chan tun.Event { return l.events }
func (l *link) BatchSize() int           { return 1 }

var errStack = errors.New("the network inside the program refused")

func stackError(what string, err tcpip.Error) error {
	return fmt.Errorf("%w: %s: %s", errStack, what, err)
}
