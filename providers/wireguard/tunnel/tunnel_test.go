package tunnel

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"strings"
	"testing"
	"time"

	"golang.zx2c4.com/wireguard/conn"
	"golang.zx2c4.com/wireguard/device"
	"golang.zx2c4.com/wireguard/tun/netstack"
)

const photos, films = 2, 3

var network = netip.MustParsePrefix("10.87.12.0/23")

func ok(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func newKey(t *testing.T) (PrivateKey, PublicKey) {
	t.Helper()
	private, err := NewPrivateKey()
	ok(t, err)
	public, err := private.Public()
	ok(t, err)
	return private, public
}

func open(t *testing.T) *Tunnel {
	t.Helper()
	key, _ := newKey(t)
	tunnel, err := Open(Config{PrivateKey: key, Network: network})
	ok(t, err)
	t.Cleanup(tunnel.Close)
	return tunnel
}

// phone is a second WireGuard in this process, set up only from the text of the
// QR code. sender is the address that it uses, which may be a lie.
func phone(t testing.TB, settings string, sender netip.Addr) *netstack.Net {
	t.Helper()
	v := map[string]string{}
	for line := range strings.Lines(settings) {
		if name, value, found := strings.Cut(strings.TrimSpace(line), " = "); found {
			v[name] = value
		}
	}
	toHex := func(text string) string {
		raw, err := base64.StdEncoding.DecodeString(text)
		ok(t, err)
		return hex.EncodeToString(raw)
	}
	tun, stack, err := netstack.CreateNetTUN([]netip.Addr{sender}, nil, mtu)
	ok(t, err)
	wg := device.NewDevice(tun, conn.NewDefaultBind(), &device.Logger{Verbosef: device.DiscardLogf, Errorf: device.DiscardLogf})
	t.Cleanup(wg.Close)
	ok(t, wg.IpcSet(fmt.Sprintf("private_key=%s\npublic_key=%s\nendpoint=%s\nallowed_ip=%s\n",
		toHex(v["PrivateKey"]), toHex(v["PublicKey"]), v["Endpoint"], v["AllowedIPs"])))
	ok(t, wg.Up())
	return stack
}

func (t *Tunnel) phone(test *testing.T, key PrivateKey, number uint8) *netstack.Net {
	test.Helper()
	settings, err := t.DeviceSettings(key, number, "127.0.0.1", t.Port())
	ok(test, err)
	return phone(test, settings, t.address(1, number))
}

// serve answers each line with the key of the caller.
func serve(t *testing.T, tunnel *Tunnel, app uint8) {
	t.Helper()
	ln, err := tunnel.Listen(app, 80)
	ok(t, err)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = c.Close() }()
				lines := bufio.NewScanner(c)
				for lines.Scan() {
					_, _ = fmt.Fprintln(c, c.(*Conn).Device)
				}
			}()
		}
	}()
}

func dial(tunnel *Tunnel, from *netstack.Net, app uint8, wait time.Duration) (net.Conn, error) {
	ctx, stop := context.WithTimeout(context.Background(), wait)
	defer stop()
	return from.DialContextTCPAddrPort(ctx, netip.AddrPortFrom(tunnel.AppAddress(app), 80))
}

func ask(c net.Conn) (string, error) {
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := fmt.Fprintln(c, "who am I?"); err != nil {
		return "", err
	}
	line, err := bufio.NewReader(c).ReadString('\n')
	return strings.TrimSpace(line), err
}

// timedOut also knows the errors of the network stack.
func timedOut(err error) bool {
	var known net.Error
	return errors.As(err, &known) && known.Timeout()
}

// meet connects a phone and returns both ends.
func meet(t *testing.T, tunnel *Tunnel, ln net.Listener, from *netstack.Net, app uint8) (here *Conn, there net.Conn) {
	t.Helper()
	got := make(chan net.Conn, 1)
	go func() {
		c, _ := ln.Accept()
		got <- c
	}()
	there, err := dial(tunnel, from, app, 10*time.Second)
	ok(t, err)
	c := <-got
	if c == nil {
		t.Fatal("nothing was accepted")
	}
	return c.(*Conn), there
}

func listen(t *testing.T, tunnel *Tunnel, app uint8) net.Listener {
	t.Helper()
	ln, err := tunnel.Listen(app, 80)
	ok(t, err)
	return ln
}

// fill writes until the connection ends.
func fill(c net.Conn) {
	block := make([]byte, 1<<16)
	for {
		if _, err := c.Write(block); err != nil {
			return
		}
	}
}

func whoAmI(tunnel *Tunnel, from *netstack.Net, app uint8) (string, error) {
	c, err := dial(tunnel, from, app, 10*time.Second)
	if err != nil {
		return "", err
	}
	defer func() { _ = c.Close() }()
	return ask(c)
}

func TestEachDeviceReachesOnlyItsOwnApps(t *testing.T) {
	t.Parallel()
	tunnel := open(t)
	serve(t, tunnel, photos)
	serve(t, tunnel, films)
	maria, mariaKey := newKey(t)
	ion, ionKey := newKey(t)
	ok(t, tunnel.SetDevices([]Device{
		{Key: mariaKey, Number: 1, Apps: []uint8{photos}},
		{Key: ionKey, Number: 2, Apps: []uint8{photos, films}},
	}))
	mariasPhone, ionsPhone := tunnel.phone(t, maria, 1), tunnel.phone(t, ion, 2)

	for _, c := range []struct {
		name string
		from *netstack.Net
		app  uint8
		want string
	}{
		{"Maria's photos", mariasPhone, photos, mariaKey.String()},
		{"Ion's photos", ionsPhone, photos, ionKey.String()},
		{"Ion's films", ionsPhone, films, ionKey.String()},
	} {
		if got, err := whoAmI(tunnel, c.from, c.app); err != nil || got != c.want {
			t.Errorf("%s: got %q and %v, want %q", c.name, got, err, c.want)
		}
	}
	if got, err := whoAmI(tunnel, mariasPhone, films); err == nil {
		t.Errorf("Maria reached the films as %q", got)
	}
}

func TestARemovedDeviceIsCutOff(t *testing.T) {
	t.Parallel()
	tunnel := open(t)
	serve(t, tunnel, photos)
	serve(t, tunnel, films)
	maria, mariaKey := newKey(t)
	all := Device{Key: mariaKey, Number: 1, Apps: []uint8{photos, films}}
	ok(t, tunnel.SetDevices([]Device{all}))
	from := tunnel.phone(t, maria, 1)

	openPhotos, err := dial(tunnel, from, photos, 10*time.Second)
	ok(t, err)
	openFilms, err := dial(tunnel, from, films, 10*time.Second)
	ok(t, err)
	for _, c := range []net.Conn{openPhotos, openFilms} {
		if _, err := ask(c); err != nil {
			t.Fatal(err)
		}
	}

	// Losing one app leaves the other alone.
	ok(t, tunnel.SetDevices([]Device{{Key: mariaKey, Number: 1, Apps: []uint8{photos}}}))
	if _, err := ask(openFilms); err == nil {
		t.Error("an open connection to the films goes on")
	}
	if _, err := ask(openPhotos); err != nil {
		t.Errorf("the photos ended too: %v", err)
	}

	ok(t, tunnel.SetDevices(nil))
	if _, err := ask(openPhotos); err == nil {
		t.Error("an open connection of a removed device goes on")
	}
	if c, err := dial(tunnel, from, photos, 2*time.Second); err == nil {
		_ = c.Close()
		t.Error("a removed device can connect again")
	}

	_, other := newKey(t)
	if err := tunnel.SetDevices([]Device{{Key: other, Number: 1}}); !errors.Is(err, ErrAddressUsed) {
		t.Errorf("got %v for a number that was somebody else's, want %v", err, ErrAddressUsed)
	}
	ok(t, tunnel.SetDevices([]Device{all}))
	// Turned off and on again. By itself, the phone would notice after 15 seconds.
	if _, err := whoAmI(tunnel, tunnel.phone(t, maria, 1), photos); err != nil {
		t.Errorf("the same device can't come back: %v", err)
	}
}

func TestNobodyCanBeSomebodyElse(t *testing.T) {
	t.Parallel()
	tunnel := open(t)
	serve(t, tunnel, photos)
	maria, mariaKey := newKey(t)
	ion, ionKey := newKey(t)
	stranger, _ := newKey(t)
	ok(t, tunnel.SetDevices([]Device{
		{Key: mariaKey, Number: 1, Apps: []uint8{photos}},
		{Key: ionKey, Number: 2},
	}))
	if _, err := whoAmI(tunnel, tunnel.phone(t, maria, 1), photos); err != nil {
		t.Fatal(err)
	}

	for name, key := range map[string]PrivateKey{"Ion": ion, "a stranger": stranger} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if c, err := dial(tunnel, tunnel.phone(t, key, 1), photos, 3*time.Second); err == nil {
				_ = c.Close()
				t.Errorf("%s connected with Maria's address", name)
			}
		})
	}
}

func TestDevicesReachNothingElse(t *testing.T) {
	t.Parallel()
	tunnel := open(t)
	maria, mariaKey := newKey(t)
	ion, ionKey := newKey(t)
	ok(t, tunnel.SetDevices([]Device{{Key: mariaKey, Number: 1, Apps: []uint8{photos}}, {Key: ionKey, Number: 2, Apps: []uint8{photos}}}))
	serve(t, tunnel, photos)
	from, other := tunnel.phone(t, maria, 1), tunnel.phone(t, ion, 2)
	if _, err := whoAmI(tunnel, from, photos); err != nil {
		t.Fatal(err)
	}
	theirs, err := other.ListenTCPAddrPort(netip.AddrPortFrom(tunnel.address(1, 2), 80))
	ok(t, err)
	defer func() { _ = theirs.Close() }()
	reached := make(chan struct{}, 1)
	go func() {
		if c, err := theirs.Accept(); err == nil {
			_ = c.Close()
			reached <- struct{}{}
		}
	}()
	// Now the server knows where Ion is, so it could pass something on.
	if _, err := whoAmI(tunnel, other, photos); err != nil {
		t.Fatal(err)
	}

	// This phone sends everything into the tunnel, unlike the QR code says.
	settings, err := tunnel.DeviceSettings(maria, 1, "127.0.0.1", tunnel.Port())
	ok(t, err)
	greedy := phone(t, strings.Replace(settings, "10.87.12.0/24", "0.0.0.0/0", 1), tunnel.address(1, 1))
	local, err := net.Listen("tcp4", "0.0.0.0:0") //nolint:noctx // a test
	ok(t, err)
	defer func() { _ = local.Close() }()
	port := local.Addr().(*net.TCPAddr).AddrPort().Port()
	for name, target := range map[string]netip.AddrPort{
		"another device":       netip.AddrPortFrom(tunnel.address(1, 2), 80),
		"a port of the server": netip.AddrPortFrom(hostAddress(t), port),
		"it at an app address": netip.AddrPortFrom(tunnel.AppAddress(photos), port),
	} {
		ctx, stop := context.WithTimeout(t.Context(), 2*time.Second)
		if c, err := greedy.DialContextTCPAddrPort(ctx, target); err == nil {
			_ = c.Close()
			t.Errorf("reached %s", name)
		}
		stop()
	}
	select {
	case <-reached:
		t.Error("something arrived at the other device")
	default:
	}
}

// hostAddress is an address of this computer that isn't only for itself.
func hostAddress(t *testing.T) netip.Addr {
	t.Helper()
	all, err := net.InterfaceAddrs()
	ok(t, err)
	for _, a := range all {
		if p, err := netip.ParsePrefix(a.String()); err == nil && p.Addr().Is4() && !p.Addr().IsLoopback() {
			return p.Addr()
		}
	}
	t.Skip("this computer has no network")
	return netip.Addr{}
}

func TestWrongInputIsRefused(t *testing.T) {
	t.Parallel()
	key, _ := newKey(t)
	for _, n := range []string{"10.0.0.0/24", "10.0.1.0/23", "8.8.8.0/23", "fd00::/23"} {
		if _, err := Open(Config{PrivateKey: key, Network: netip.MustParsePrefix(n)}); !errors.Is(err, ErrBadNetwork) {
			t.Errorf("%s: got %v, want %v", n, err, ErrBadNetwork)
		}
	}
	if _, err := Open(Config{Network: network}); err == nil {
		t.Error("an empty key was taken")
	}
	tunnel := open(t)
	_, a := newKey(t)
	_, b := newKey(t)
	for name, list := range map[string][]Device{
		"number 0":        {{Key: a}},
		"no key":          {{Number: 1}},
		"number 255":      {{Key: a, Number: 255}},
		"the same key":    {{Key: a, Number: 1}, {Key: a, Number: 2}},
		"the same number": {{Key: a, Number: 1}, {Key: b, Number: 1}},
		"our own key":     {{Key: tunnel.key, Number: 1}},
	} {
		if err := tunnel.SetDevices(list); !errors.Is(err, ErrBadDevice) {
			t.Errorf("%s: got %v, want %v", name, err, ErrBadDevice)
		}
	}
	for _, text := range []string{"", a.String() + "\n", "\r" + a.String(), " " + a.String()} {
		if _, err := ParsePublicKey(text); err == nil {
			t.Errorf("the key %q was taken", text)
		}
	}
	for _, host := range []string{"", "home.example\nPostUp = reboot", "a b", "a/b"} {
		if _, err := tunnel.DeviceSettings(key, 1, host, 1); err == nil {
			t.Errorf("the host %q was taken", host)
		}
	}
	tunnel.Close()
	tunnel.Close()
	if err := tunnel.SetDevices(nil); !errors.Is(err, ErrClosed) {
		t.Errorf("got %v, want %v", err, ErrClosed)
	}
	if _, err := tunnel.Listen(photos, 80); !errors.Is(err, ErrClosed) {
		t.Errorf("got %v, want %v", err, ErrClosed)
	}
}

func TestCloseEndsEverything(t *testing.T) {
	t.Parallel()
	tunnel := open(t)
	maria, mariaKey := newKey(t)
	ok(t, tunnel.SetDevices([]Device{{Key: mariaKey, Number: 1, Apps: []uint8{photos}}}))
	ln, err := tunnel.Listen(photos, 80)
	ok(t, err)
	go func() { _, _ = dial(tunnel, tunnel.phone(t, maria, 1), photos, 5*time.Second) }()
	c, err := ln.Accept()
	ok(t, err)
	tunnel.Close()
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.ReadAll(c); timedOut(err) {
		t.Error("the connection goes on")
	}
	if _, err := ln.Accept(); !errors.Is(err, net.ErrClosed) {
		t.Errorf("got %v from the listener, want %v", err, net.ErrClosed)
	}
}

func TestAPrivateKeyIsNeverPrinted(t *testing.T) {
	t.Parallel()
	key, public := newKey(t)
	asJSON, err := json.Marshal(map[string]any{"key": key})
	ok(t, err)
	for _, text := range []string{fmt.Sprint(key), fmt.Sprintf("%x %v %+v %#v %s %d", key, key, key, key, key, key), fmt.Sprintf("%+v", Config{PrivateKey: key}), string(asJSON)} {
		if !strings.Contains(text, "[secret]") || strings.Contains(text, hex.EncodeToString(key[:])) || strings.Contains(text, fmt.Sprint(key[0], key[1], key[2])) {
			t.Errorf("printed as %s", text)
		}
	}
	if again, err := ParsePublicKey(public.String()); err != nil || again != public {
		t.Errorf("got %v and %v", again, err)
	}
	if _, err := ParsePublicKey("abc"); err == nil {
		t.Error("a broken key was taken")
	}
}

// BenchmarkDownload is the speed from the server to one device, both here.
func BenchmarkDownload(b *testing.B) {
	key, err := NewPrivateKey()
	if err != nil {
		b.Fatal(err)
	}
	tunnel, err := Open(Config{PrivateKey: key, Network: network})
	if err != nil {
		b.Fatal(err)
	}
	defer tunnel.Close()
	mine, _ := NewPrivateKey()
	public, _ := mine.Public()
	if err := tunnel.SetDevices([]Device{{Key: public, Number: 1, Apps: []uint8{films}}}); err != nil {
		b.Fatal(err)
	}
	ln, err := tunnel.Listen(films, 80)
	if err != nil {
		b.Fatal(err)
	}
	const size = 1 << 20
	b.SetBytes(size)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		block := make([]byte, size)
		for {
			if _, err := c.Write(block); err != nil {
				return
			}
		}
	}()
	settings, err := tunnel.DeviceSettings(mine, 1, "127.0.0.1", tunnel.Port())
	if err != nil {
		b.Fatal(err)
	}
	c, err := dial(tunnel, phone(b, settings, tunnel.address(1, 1)), films, 10*time.Second)
	if err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	if _, err := io.CopyN(io.Discard, c, int64(b.N)*size); err != nil {
		b.Fatal(err)
	}
}
