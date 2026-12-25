package proxyproto

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"net/netip"
	"strings"
	"testing"
)

func TestReadHeaderV1IPv4AndIPv6(t *testing.T) {
	raw4 := "PROXY TCP4 100.64.0.5 100.64.0.1 54321 443\r\nGET / HTTP/1.1\r\n"
	br4 := bufio.NewReader(bytes.NewBufferString(raw4))
	h4, err := ReadHeader(br4)
	if err != nil {
		t.Fatalf("ReadHeader v1 IPv4: %v", err)
	}
	if h4.Version != 1 || h4.Source != netip.MustParseAddrPort("100.64.0.5:54321") || h4.Dest != netip.MustParseAddrPort("100.64.0.1:443") {
		t.Fatalf("unexpected header: %+v", h4)
	}
	rest, _ := io.ReadAll(br4)
	if string(rest) != "GET / HTTP/1.1\r\n" {
		t.Fatalf("remaining stream = %q", string(rest))
	}

	raw6 := "PROXY TCP6 fd7a:115c:a1e0::5 fd7a:115c:a1e0::1 54321 443\r\n"
	h6, err := ReadHeader(bufio.NewReader(bytes.NewBufferString(raw6)))
	if err != nil {
		t.Fatalf("ReadHeader v1 IPv6: %v", err)
	}
	if h6.Version != 1 || h6.Source != netip.MustParseAddrPort("[fd7a:115c:a1e0::5]:54321") {
		t.Fatalf("unexpected v1 IPv6 header: %+v", h6)
	}
}

func TestReadHeaderV2IPv4IPv6AndTLVs(t *testing.T) {
	// v2 IPv4 with valid TLV (type=0x20, len=3, val="abc")
	var buf4 bytes.Buffer
	buf4.Write(v2Sig)
	buf4.WriteByte(0x21)
	buf4.WriteByte(0x11)
	_ = binary.Write(&buf4, binary.BigEndian, uint16(12+6))
	buf4.Write([]byte{100, 64, 1, 9, 100, 64, 1, 1})
	_ = binary.Write(&buf4, binary.BigEndian, uint16(41234))
	_ = binary.Write(&buf4, binary.BigEndian, uint16(8443))
	buf4.Write([]byte{0x20, 0x00, 0x03, 'a', 'b', 'c'})
	buf4.WriteString("HELLO")

	br4 := bufio.NewReader(&buf4)
	h4, err := ReadHeader(br4)
	if err != nil || h4.Version != 2 || h4.Source != netip.MustParseAddrPort("100.64.1.9:41234") {
		t.Fatalf("ReadHeader v2 IPv4+TLV = %+v, err=%v", h4, err)
	}
	rest, _ := io.ReadAll(br4)
	if string(rest) != "HELLO" {
		t.Fatalf("rest = %q, want HELLO", string(rest))
	}

	// v2 IPv6 (0x21)
	var buf6 bytes.Buffer
	buf6.Write(v2Sig)
	buf6.WriteByte(0x21)
	buf6.WriteByte(0x21)
	_ = binary.Write(&buf6, binary.BigEndian, uint16(36))
	src6 := netip.MustParseAddr("fd7a:115c:a1e0::9").As16()
	dst6 := netip.MustParseAddr("fd7a:115c:a1e0::1").As16()
	buf6.Write(src6[:])
	buf6.Write(dst6[:])
	_ = binary.Write(&buf6, binary.BigEndian, uint16(50000))
	_ = binary.Write(&buf6, binary.BigEndian, uint16(443))

	h6, err := ReadHeader(bufio.NewReader(&buf6))
	if err != nil || h6.Version != 2 || h6.Source != netip.MustParseAddrPort("[fd7a:115c:a1e0::9]:50000") || h6.Dest != netip.MustParseAddrPort("[fd7a:115c:a1e0::1]:443") {
		t.Fatalf("ReadHeader v2 IPv6 = %+v, err=%v", h6, err)
	}
}

func TestReadHeaderRejectsForgedMissingMalformedAndBadTLVs(t *testing.T) {
	// v2 with truncated TLV (1 trailing byte)
	var badTLV bytes.Buffer
	badTLV.Write(v2Sig)
	badTLV.Write([]byte{0x21, 0x11, 0x00, 13})
	badTLV.Write([]byte{100, 64, 1, 9, 100, 64, 1, 1, 0x10, 0x00, 0x01, 0xbb, 0xff})

	// v2 with unspecified IPv4 0.0.0.0
	var unspecV2 bytes.Buffer
	unspecV2.Write(v2Sig)
	unspecV2.Write([]byte{0x21, 0x11, 0x00, 12})
	unspecV2.Write([]byte{0, 0, 0, 0, 100, 64, 1, 1, 0x10, 0x00, 0x01, 0xbb})

	// v2 oversized (> 4096)
	var bigV2 bytes.Buffer
	bigV2.Write(v2Sig)
	bigV2.Write([]byte{0x21, 0x11, 0x20, 0x00})

	bad := [][]byte{
		[]byte("GET /\r\n"),                                       // short 7-byte non-PROXY (must fail fast!)
		[]byte("GET / HTTP/1.1\r\n\r\n"),                          // missing PROXY header
		[]byte("PROXY UNKNOWN\r\n"),                               // UNKNOWN refused
		[]byte("PROXY TCP4 100.64.0.5 100.64.0.1 54321 443\n"),    // missing CR
		[]byte("PROXY TCP4 0.0.0.0 100.64.0.1 54321 443\r\n"),     // unspecified v1 IPv4
		[]byte("PROXY TCP6 :: fd7a:115c:a1e0::1 54321 443\r\n"),   // unspecified v1 IPv6
		[]byte("PROXY TCP4 100.64.00.5 100.64.0.1 54321 443\r\n"), // leading-zero IPv4
		[]byte("PROXY TCP4 100.64.0.5 100.64.0.1 0443 443\r\n"),   // leading-zero port
		[]byte("PROXY TCP4 100.64.0.5 100.64.0.1 0 443\r\n"),      // port 0
		[]byte("PROXY TCP4 100.64.0.5 100.64.0.1 +443 443\r\n"),   // signed port
		[]byte("PROXY TCP4 ::1 ::2 1234 443\r\n"),                 // IPv6 in TCP4
		[]byte("PROXY TCP6 ::ffff:100.64.0.5 ::1 1234 443\r\n"),   // 4-in-6 in TCP6
		[]byte("PROXY TCP4 100.64.0.5 100.64.0.1 54321 " + strings.Repeat("9", 80) + "\r\n"),
		append(append([]byte(nil), v2Sig...), 0x20, 0x11, 0, 0),       // v2 LOCAL
		append(append([]byte(nil), v2Sig...), 0x21, 0x12, 0, 12),      // v2 UDP
		append(append([]byte(nil), v2Sig...), 0x21, 0x11, 0, 4, 1, 2), // truncated v2
		badTLV.Bytes(),
		unspecV2.Bytes(),
		bigV2.Bytes(),
	}
	for i, tc := range bad {
		if _, err := ReadHeader(bufio.NewReader(bytes.NewReader(tc))); !errors.Is(err, ErrInvalidHeader) {
			t.Fatalf("case[%d] (%q) err = %v, want ErrInvalidHeader", i, string(tc), err)
		}
	}
}
