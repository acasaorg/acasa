package tunnel

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
)

// PublicKey names a device.
type PublicKey [32]byte

// String is the usual way to write a key.
func (k PublicKey) String() string { return base64.StdEncoding.EncodeToString(k[:]) }

// ParsePublicKey reads what String wrote.
func ParsePublicKey(text string) (PublicKey, error) {
	raw, err := base64.StdEncoding.Strict().DecodeString(text)
	// The decoder skips line breaks, so one key could have two texts.
	if err != nil || len(raw) != len(PublicKey{}) || strings.ContainsAny(text, "\r\n") {
		return PublicKey{}, errors.New("not a WireGuard key")
	}
	return PublicKey(raw), nil
}

// PrivateKey is a secret. Whoever has it is the device.
type PrivateKey [32]byte

// NewPrivateKey makes a random key.
func NewPrivateKey() (PrivateKey, error) {
	k, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return PrivateKey{}, err
	}
	return PrivateKey(k.Bytes()), nil
}

// Public returns the key that others may know.
func (k PrivateKey) Public() (PublicKey, error) {
	if k == (PrivateKey{}) {
		return PublicKey{}, errors.New("the private key is empty")
	}
	p, err := ecdh.X25519().NewPrivateKey(k[:])
	if err != nil {
		return PublicKey{}, err
	}
	return PublicKey(p.PublicKey().Bytes()), nil
}

// Format hides the key from every kind of printing and logging.
func (PrivateKey) Format(f fmt.State, _ rune) { _, _ = f.Write([]byte("[secret]")) }

// MarshalText hides the key from JSON, and from the logs that use it.
func (PrivateKey) MarshalText() ([]byte, error) { return []byte("[secret]"), nil }

// FormatDeviceSettings builds the text of the QR code for a new device without
// requiring an open tunnel. It holds the device's private key, so it is shown
// once and never saved or logged. The host is the public name or address of the
// home.
func FormatDeviceSettings(serverKey PublicKey, network netip.Prefix, key PrivateKey, number uint8, host string, port uint16) (string, error) {
	if serverKey == (PublicKey{}) {
		return "", errors.New("the server public key is empty")
	}
	if !network.IsValid() || !network.Addr().Is4() || network.Bits() != 23 || network.Masked() != network || !network.Addr().IsPrivate() {
		return "", ErrBadNetwork
	}
	if number < 1 || number > 254 {
		return "", ErrBadDevice
	}
	if _, err := key.Public(); err != nil {
		return "", err
	}
	// The format has a setting per line, so a line break could add one.
	if host == "" || strings.ContainsFunc(host, func(r rune) bool {
		return !strings.ContainsRune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789.-:", r)
	}) {
		return "", errors.New("not a name or an address")
	}
	addr := func(half, num uint8) netip.Addr {
		a := network.Addr().As4()
		a[2] += half
		a[3] = num
		return netip.AddrFrom4(a)
	}
	return fmt.Sprintf(`[Interface]
PrivateKey = %s
Address = %s/32
MTU = %d

[Peer]
PublicKey = %s
AllowedIPs = %s/24
Endpoint = %s
`, base64.StdEncoding.EncodeToString(key[:]), addr(1, number), mtu,
		serverKey, addr(0, 0), net.JoinHostPort(host, strconv.Itoa(int(port)))), nil
}

// DeviceSettings is the text of the QR code for a new device. It holds the
// device's private key, so it is shown once and never saved or logged.
// The host is the public name or address of the home.
func (t *Tunnel) DeviceSettings(key PrivateKey, number uint8, host string, port uint16) (string, error) {
	return FormatDeviceSettings(t.key, t.network, key, number, host, port)
}
