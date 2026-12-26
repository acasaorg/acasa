// Package proxyproto parses exactly one HAProxy PROXY protocol v1 or v2 header
// on a Tailscale Service TCP connection (Danger 5 of
// docs/design/2026-12-24-more-remote-access-providers.md).
//
// If the header is missing, malformed, truncated, carries unspecified IPs, has
// invalid v2 TLV framing, or uses UNKNOWN/LOCAL transport without a real client
// address, ReadHeader fails closed immediately so a visitor can never smuggle a
// forged sender address.
package proxyproto

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"strconv"
	"strings"
)

const (
	// maxV1HeaderLen is the HAProxy spec maximum length of a PROXY v1 header line (107 bytes).
	maxV1HeaderLen = 107
	// maxV2ExtraLen bounds optional TLV payloads on PROXY v2 headers.
	maxV2ExtraLen = 4096
)

var (
	v1Prefix = []byte("PROXY ")
	v2Sig    = []byte{0x0d, 0x0a, 0x0d, 0x0a, 0x00, 0x0d, 0x0a, 0x51, 0x55, 0x49, 0x54, 0x0a}

	// ErrInvalidHeader is returned whenever a PROXY protocol header is missing,
	// malformed, oversized, or carries no valid TCP4/TCP6 peer address.
	ErrInvalidHeader = errors.New("invalid or missing PROXY protocol header")
)

// Header holds the parsed source and destination TCP endpoints from a single
// PROXY v1 or v2 header.
type Header struct {
	Version int // 1 or 2
	Source  netip.AddrPort
	Dest    netip.AddrPort
}

// ReadHeader reads and validates exactly ONE PROXY v1 or v2 header from r.
// Callers must pass a *bufio.Reader (with a read deadline set on the underlying
// net.Conn) and continue reading application bytes from that same *bufio.Reader.
func ReadHeader(r *bufio.Reader) (Header, error) {
	peek, err := r.Peek(len(v1Prefix))
	if err != nil {
		return Header{}, fmt.Errorf("%w: %w", ErrInvalidHeader, err)
	}
	if bytes.Equal(peek, v1Prefix) {
		return readV1(r)
	}
	// Fail fast on non-PROXY inputs (e.g. 7-byte "GET /\r\n") without blocking for 12 bytes.
	if !bytes.Equal(peek, v2Sig[:len(v1Prefix)]) {
		return Header{}, fmt.Errorf("%w: unrecognized signature", ErrInvalidHeader)
	}
	peekV2, err := r.Peek(len(v2Sig))
	if err != nil {
		return Header{}, fmt.Errorf("%w: %w", ErrInvalidHeader, err)
	}
	if bytes.Equal(peekV2, v2Sig) {
		return readV2(r)
	}
	return Header{}, fmt.Errorf("%w: unrecognized signature", ErrInvalidHeader)
}

func readV1(r *bufio.Reader) (Header, error) {
	var line []byte
	for len(line) <= maxV1HeaderLen {
		b, err := r.ReadByte()
		if err != nil {
			return Header{}, fmt.Errorf("%w: %w", ErrInvalidHeader, err)
		}
		line = append(line, b)
		if b == '\n' {
			break
		}
	}
	if len(line) < 2 || line[len(line)-2] != '\r' || line[len(line)-1] != '\n' || len(line) > maxV1HeaderLen {
		return Header{}, fmt.Errorf("%w: malformed v1 terminator or length", ErrInvalidHeader)
	}
	text := string(line[:len(line)-2])
	fields := strings.Split(text, " ")
	if len(fields) != 6 || fields[0] != "PROXY" {
		return Header{}, fmt.Errorf("%w: expected 6 fields in PROXY v1", ErrInvalidHeader)
	}
	proto := fields[1]
	if proto != "TCP4" && proto != "TCP6" {
		return Header{}, fmt.Errorf("%w: unsupported v1 protocol %q", ErrInvalidHeader, proto)
	}
	srcIP, err := netip.ParseAddr(fields[2])
	if err != nil || srcIP.Zone() != "" || srcIP.IsUnspecified() {
		return Header{}, fmt.Errorf("%w: invalid v1 source IP", ErrInvalidHeader)
	}
	dstIP, err := netip.ParseAddr(fields[3])
	if err != nil || dstIP.Zone() != "" || dstIP.IsUnspecified() {
		return Header{}, fmt.Errorf("%w: invalid v1 dest IP", ErrInvalidHeader)
	}
	if proto == "TCP4" && (!srcIP.Is4() || !dstIP.Is4()) {
		return Header{}, fmt.Errorf("%w: TCP4 requires IPv4 addresses", ErrInvalidHeader)
	}
	if proto == "TCP6" && (!srcIP.Is6() || srcIP.Is4In6() || !dstIP.Is6() || dstIP.Is4In6()) {
		return Header{}, fmt.Errorf("%w: TCP6 requires pure IPv6 addresses", ErrInvalidHeader)
	}
	srcPort, err := parseStrictPort(fields[4])
	if err != nil {
		return Header{}, err
	}
	dstPort, err := parseStrictPort(fields[5])
	if err != nil {
		return Header{}, err
	}
	return Header{
		Version: 1,
		Source:  netip.AddrPortFrom(srcIP, srcPort),
		Dest:    netip.AddrPortFrom(dstIP, dstPort),
	}, nil
}

func readV2(r *bufio.Reader) (Header, error) {
	var fixed [16]byte
	if _, err := io.ReadFull(r, fixed[:]); err != nil {
		return Header{}, fmt.Errorf("%w: %w", ErrInvalidHeader, err)
	}
	if !bytes.Equal(fixed[:12], v2Sig) {
		return Header{}, fmt.Errorf("%w: bad v2 signature", ErrInvalidHeader)
	}
	verCmd := fixed[12]
	if verCmd>>4 != 2 {
		return Header{}, fmt.Errorf("%w: bad v2 version nibble", ErrInvalidHeader)
	}
	if verCmd&0x0f != 0x01 {
		return Header{}, fmt.Errorf("%w: non-PROXY v2 command 0x%x", ErrInvalidHeader, verCmd&0x0f)
	}
	famProto := fixed[13]
	var minAddrLen int
	switch famProto {
	case 0x11: // AF_INET + STREAM
		minAddrLen = 12
	case 0x21: // AF_INET6 + STREAM
		minAddrLen = 36
	default:
		return Header{}, fmt.Errorf("%w: unsupported v2 family/protocol 0x%02x", ErrInvalidHeader, famProto)
	}
	payloadLen := int(binary.BigEndian.Uint16(fixed[14:16]))
	if payloadLen < minAddrLen || payloadLen > maxV2ExtraLen {
		return Header{}, fmt.Errorf("%w: invalid v2 payload length %d", ErrInvalidHeader, payloadLen)
	}

	payload := make([]byte, payloadLen)
	if _, err := io.ReadFull(r, payload); err != nil {
		return Header{}, fmt.Errorf("%w: %w", ErrInvalidHeader, err)
	}
	// Strictly validate optional TLV framing in payload[minAddrLen:].
	if err := validateV2TLVs(payload[minAddrLen:]); err != nil {
		return Header{}, err
	}

	if famProto == 0x11 {
		srcIP := netip.AddrFrom4([4]byte(payload[0:4]))
		dstIP := netip.AddrFrom4([4]byte(payload[4:8]))
		srcPort := binary.BigEndian.Uint16(payload[8:10])
		dstPort := binary.BigEndian.Uint16(payload[10:12])
		if srcIP.IsUnspecified() || dstIP.IsUnspecified() || srcPort == 0 || dstPort == 0 {
			return Header{}, fmt.Errorf("%w: invalid v2 IPv4 endpoint", ErrInvalidHeader)
		}
		return Header{
			Version: 2,
			Source:  netip.AddrPortFrom(srcIP, srcPort),
			Dest:    netip.AddrPortFrom(dstIP, dstPort),
		}, nil
	}

	srcIP := netip.AddrFrom16([16]byte(payload[0:16]))
	dstIP := netip.AddrFrom16([16]byte(payload[16:32]))
	if srcIP.Is4In6() || dstIP.Is4In6() || srcIP.IsUnspecified() || dstIP.IsUnspecified() {
		return Header{}, fmt.Errorf("%w: invalid v2 IPv6 address", ErrInvalidHeader)
	}
	srcPort := binary.BigEndian.Uint16(payload[32:34])
	dstPort := binary.BigEndian.Uint16(payload[34:36])
	if srcPort == 0 || dstPort == 0 {
		return Header{}, fmt.Errorf("%w: zero port in v2 IPv6 header", ErrInvalidHeader)
	}
	return Header{
		Version: 2,
		Source:  netip.AddrPortFrom(srcIP, srcPort),
		Dest:    netip.AddrPortFrom(dstIP, dstPort),
	}, nil
}

func validateV2TLVs(tlvs []byte) error {
	for len(tlvs) > 0 {
		if len(tlvs) < 3 {
			return fmt.Errorf("%w: truncated v2 TLV header", ErrInvalidHeader)
		}
		valLen := int(binary.BigEndian.Uint16(tlvs[1:3]))
		if 3+valLen > len(tlvs) {
			return fmt.Errorf("%w: truncated v2 TLV value", ErrInvalidHeader)
		}
		tlvs = tlvs[3+valLen:]
	}
	return nil
}

func parseStrictPort(s string) (uint16, error) {
	if s == "" || s[0] == '0' {
		return 0, fmt.Errorf("%w: invalid port %q", ErrInvalidHeader, s)
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return 0, fmt.Errorf("%w: invalid port %q", ErrInvalidHeader, s)
		}
	}
	v, err := strconv.ParseUint(s, 10, 16)
	if err != nil || v == 0 {
		return 0, fmt.Errorf("%w: port out of range %q", ErrInvalidHeader, s)
	}
	return uint16(v), nil
}
